package tools

import (
	"context"
	"flag"
	"strings"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterSubagents(r *Registry, c Callers, members workflows.Members) error {
	const selection = "[--model MODEL] [--reasoning LEVEL] [--cwd DIR]"
	commands := []Command{
		{Path: "subagent create", Args: "[--name NAME] [--message TEXT] " + selection, Stdin: true, Summary: "Start a fresh subagent with a brief. Returns immediately after creation.", Details: "Supply a brief with --message or --stdin. Include file paths directly. The child shares your Machine and account and starts without your conversation history. It inherits your model, reasoning and working directory by default. A different model prefers high when available. Use --reasoning persistent where supported. Use an existing directory for --cwd."},
		{Path: "subagent list", Args: "[--archived]", Summary: "List your subagents and activity. Use --archived for archived children only."},
		{Path: "subagent get", Args: "CHILD", Summary: "Inspect a subagent by name or ID, including activity, command previews, waits and errors."},
		{Path: "subagent update", Args: "CHILD [--name NAME] " + selection, Summary: "Rename a subagent or edit its next turn settings. Changing directory requires an idle child.", Details: "Names must be unique among all your subagents, including archived ones. A different model prefers high when available."},
		{Path: "subagent pause", Args: "CHILD", Summary: "Interrupt this child. Dispatched commands continue."},
		{Path: "subagent resume", Args: "CHILD", Summary: "Resume a child with its pending inputs."},
		{Path: "subagent abandon", Args: "CHILD --turn RUN", Summary: "Continue a child without a turn that Core cannot settle.", Details: "Use the stuck_turn that subagent get shows. Its messages are delivered again, and the agent hears what the turn did, so that it can check before it repeats anything. The turn may have finished after all, and then its answer is lost. So wait or fix the account first if you can. Refused while something of the turn may still run."},
		{Path: "subagent archive", Args: "CHILD", Summary: "Interrupt the subagent and block messages. Keep its transcript and dispatched commands."},
		{Path: "subagent unarchive", Args: "CHILD", Summary: "Restore the subagent. Preserve any prior pause or provider wait."},
	}
	for _, cmd := range commands {
		cmd.Allowed = func(ctx context.Context, h id.Host) bool {
			who, err := c.Lookup(ctx, h)
			return err == nil && who.Role == team.Member
		}
		cmd.Run = func(ctx context.Context, call Call) (protocol.Result, error) {
			d := workflows.Delegation{Members: members, Resolve: func(tx *store.Tx) (team.Subject, error) { return c.Resolve(tx, call.Host, Invocation(ctx)) }}
			result, err := subagent(ctx, d, cmd.Path, call)
			if err != nil {
				return refused(err), nil
			}
			return jsonResult(result)
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func subagent(ctx context.Context, d workflows.Delegation, path string, call Call) (any, error) {
	args := call.Args
	if path == "subagent list" {
		f := newFlags()
		archived := f.Bool("archived", false, "")
		if err := f.read(args); err != nil {
			return nil, err
		}
		return readChildren(ctx, d, "", *archived, false)
	}
	var ref string
	var err error
	if path != "subagent create" {
		if ref, args, err = target(args); err != nil {
			return nil, err
		}
	}
	var child team.Subject
	switch path {
	case "subagent create", "subagent update":
		opts, brief, e := childOptions(args, call.Stdin, path == "subagent create")
		if e != nil {
			return nil, e
		}
		if path == "subagent create" {
			child, err = d.CreateChild(ctx, opts, brief)
		} else {
			child, err = d.UpdateChild(ctx, ref, opts)
		}
	case "subagent abandon":
		_, run, e := stuckTurn(call.Args)
		if e != nil {
			return nil, e
		}
		err = d.Abandon(ctx, func(tx *store.Tx) (team.Subject, error) {
			parent, err := d.Resolve(tx)
			if err == nil {
				child, err = team.Child(tx, parent, ref)
			}
			return child, err
		}, run)
	default:
		if len(args) != 0 {
			return nil, errUsage
		}
		if path == "subagent get" {
			return readChildren(ctx, d, ref, false, true)
		}
		err = d.DB.Write(ctx, func(tx *store.Tx) error {
			parent, err := d.Resolve(tx)
			if err != nil {
				return err
			}
			if child, err = team.Child(tx, parent, ref); err != nil {
				return err
			}
			switch path {
			case "subagent pause":
				return d.Pause(tx, child)
			case "subagent resume":
				return d.Resume(tx, child)
			case "subagent archive":
				return d.Archive(tx, child)
			case "subagent unarchive":
				return d.Reopen(tx, child)
			}
			return errUsage
		})
	}
	if err != nil {
		return nil, err
	}
	return readChildren(ctx, d, string(child.Agent), false, false)
}

func childOptions(args []string, stdin []byte, create bool) (workflows.ChildOptions, string, error) {
	var o workflows.ChildOptions
	f := newFlags()
	var brief *string
	if create {
		f.Func("message", "", func(value string) error {
			if brief != nil || stdin != nil {
				return errUsage
			}
			brief = &value
			return nil
		})
	}
	name := f.String("name", "", "")
	cwd := f.String("cwd", "", "")
	f.StringVar(&o.Model, "model", "", "")
	level := f.String("reasoning", "", "")
	// Unlike member flags, --cwd= is valid: clear the working directory.
	if f.Parse(args) != nil || f.NArg() != 0 {
		return o, "", errUsage
	}
	f.Visit(func(v *flag.Flag) { f.set[v.Name] = true })
	if f.set["model"] && o.Model == "" || f.set["reasoning"] && *level == "" || f.set["name"] && *name == "" {
		return o, "", errUsage
	}
	if f.set["name"] {
		o.Name = name
	}
	if f.set["cwd"] {
		o.Cwd = cwd
	}
	if f.set["reasoning"] {
		o.Reasoning = func(c accounts.Choice) accounts.Choice { return withReasoning(c, *level) }
	}
	if !create {
		if f.NFlag() == 0 {
			return o, "", errUsage
		}
		return o, "", nil
	}
	if stdin != nil {
		brief = new(string(stdin))
	}
	if brief == nil || strings.TrimSpace(*brief) == "" {
		return o, "", errUsage
	}
	if len(*brief) > 2<<20 {
		return o, "", problem.TooLarge.Errorf("a brief can have up to 2 MiB of text")
	}
	return o, *brief, nil
}
