package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Members is what the Manager can do with members.
type Members struct {
	Callers
	Work workflows.Members
}

// RegisterMembers adds the member commands. Everybody else does not see them.
func RegisterMembers(r *Registry, m Members) error {
	add := func(path, args, summary, details string, stdin bool, run func(context.Context, workflows.Who, Call) (any, error)) error {
		return r.Register(Command{
			Path: path, Args: args, Summary: summary, Details: details, Stdin: stdin,
			Allowed: func(ctx context.Context, h id.Host) bool {
				who, err := m.Lookup(ctx, h)
				return err == nil && who.Role == team.Manager
			},
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				out, err := run(ctx, m.manager(ctx, call.Host), call)
				if errors.Is(err, errManager) {
					return unavailable(), nil
				}
				if err != nil {
					return refused(err), nil
				}
				if text, ok := out.(string); ok {
					return protocol.Result{Stdout: []byte(text)}, nil
				}
				return jsonResult(out)
			},
		})
	}
	return errors.Join(
		add("place list", "", "Show the places available for members and where you work.",
			"Use the ID of a place with for_members=true. Computer memory and disk are bytes. Load is the last minute's average in cores. Members and active model turns are from this project only. Model turns run on Core, not on the member's Machine. Inspection does not wake Machines.", false, m.listPlaces),
		add("member create", "--name NAME --account ID --model ID [--reasoning LEVEL] [--place ID] [--folder PATH] [--machine-size SIZE] [--resource NAME]... [--message TEXT] [--attach PATH]... [--topic] [--idempotency-key KEY]",
			"Start an independent member on a fresh Machine.",
			"Choose a granted account and model with tools account list and tools account models ACCOUNT. Reasoning prefers high when available. Use --reasoning persistent where supported. Use tools place list to choose --place when more than one place is granted. On a computer, --folder selects a relative folder under Acentric or an absolute path; omit it for a new folder. For a sandbox, --machine-size overrides the project setting with one of its listed sizes. Repeat --resource to grant resources that you may delegate. Pass the brief with --message or pipe it using --stdin. Omit both for an idle member. Repeat --attach to send files or directories of yours with the brief, by their absolute or ~/ paths. The member gets no prior conversation. Use --topic if the human wants to work with the member directly. Provisioning runs concurrently with inference. Repeat the same request and idempotency key to recover a lost response.",
			true, m.create),
		add("member list", "[--active] [--paused] [--archived] [--error] [--after CURSOR] [--limit N]",
			"List unarchived members or use --archived for archived members only.",
			"Returns members in creation order. The active array can include agent (primary loop), subagents (child loops) and background_commands. An empty array means idle. A paused member can still have active work. Use --active=false to find idle members. topic says whether the human works with the member directly. --error matches failures, including a subagent or Machine failure. Automatic waits are separate. Combine filters. Pass next_cursor as --after for the next page (default 100, maximum 1000).",
			false, m.list),
		add("member get", "ID", "Inspect a member's assignment, Machine, subagents and current activity.",
			"Includes running Bash command previews, waits and failures when present. waiting_for manual_resume means that the choice has changed since a limit stopped the agent: a message or member resume continues it.", false, m.get),
		add("member usage", "ID", "Show token totals for a member and its subagents, broken down by agent, provider, model and account.",
			"Accepts archived members and your own member ID. A null count means no measurements. Missing counts finished turns without that measurement. Pending turns are separate.", false, m.usage),
		add("member update", "ID [--name NAME] [--topic] [--account ID] [--model ID] [--reasoning LEVEL]", "Edit a member or choose its next account and model.",
			"--topic puts the member on the human's list of topics, and --topic=false takes it off. That changes nothing else about the member. Changing accounts requires --model. Subagents keep compatible settings or inherit the member's new selection. A new model prefers high when available. Use --reasoning persistent where supported. Active turns finish on their original selection. Resume separately after a pause or a limit.",
			false, m.update),
		add("member pause", "ID", "Pause the primary agent. Subagents and dispatched commands continue.", "", false, m.control("paused", true, m.Work.Pause)),
		add("member resume", "ID", "Resume pending work in the primary agent.",
			"Retries a provider wait immediately. If there is no pending work the agent stays idle. A direct message also clears a pause.", false, m.control("paused", false, m.Work.Resume)),
		add("member abandon", "ID --turn RUN", "Continue without a turn that Core cannot settle.",
			"Use the stuck_turn that member get shows for the member or one of its subagents. Its messages are delivered again, and the agent hears what the turn did, so that it can check before it repeats anything. The turn may have finished after all, and then its answer is lost. So wait or fix the account first if you can. Refused while something of the turn may still run.", false, m.abandon),
		add("member archive", "ID", "Interrupt the member and its subagents and suspend automations. Keep the Machine and dispatched commands.",
			"", false, m.control("archived", true, m.Work.Archive)),
		add("member unarchive", "ID", "Reopen the member and its automations. Preserve individual pauses and provider waits.",
			"", false, m.control("archived", false, m.Work.Reopen)),
		add("member setup logs", "ID", "Read the member's latest setup command output.", "", false, m.setupLogs),
		add("member setup retry", "ID [--latest]", "Retry failed provisioning on the same Machine.",
			"Reuse the saved setup script. After a script failure, use --latest to retry with the current project machine-setup script.", false, m.setupRetry),
	)
}

// errManager is for a caller that is no Manager any more.
var errManager = problem.Denied.Errorf("only the Manager can do this")

func (m Members) manager(ctx context.Context, h id.Host) workflows.Who {
	return func(tx *store.Tx) (team.Subject, error) {
		who, err := m.Resolve(tx, h, Invocation(ctx))
		if err != nil || who.Role != team.Manager {
			return team.Subject{}, errManager
		}
		return who, nil
	}
}

// find returns a member of the project of the caller. The Manager is not a member.
func find(tx *store.Tx, who workflows.Who, member string) (team.Subject, error) {
	by, err := who(tx)
	if err != nil {
		return team.Subject{}, err
	}
	m, err := team.Primary(tx, by.Project, id.Member(member))
	if err != nil || member == "" || m.Role != team.Member {
		return team.Subject{}, problem.NotFound.Errorf("There is no member %s.", member)
	}
	return m, nil
}

func (m Members) create(ctx context.Context, who workflows.Who, call Call) (any, error) {
	n, key, err := parseNewMember(call)
	if err != nil {
		return nil, err
	}
	member, err := m.Work.Create(ctx, who, key, n)
	if err != nil {
		return nil, err
	}
	st, err := m.Machines.Status(ctx, member.Machine)
	state, _ := machineState(st, err)
	// Creation has committed. Even on replay, inspect only the actual
	// assignment and never turn a failed inspection into a failed hire.
	var place *placeDetail
	if st.Place != "" {
		if details, err := m.placeDetails(ctx, who, st.Place); err == nil && len(details) == 1 {
			place = &details[0]
		}
	}
	return struct {
		ID    id.Member    `json:"id"`
		Name  string       `json:"name"`
		State string       `json:"machine_state"`
		Place *placeDetail `json:"place,omitempty"`
	}{member.Member, member.Name, state, place}, nil
}

func parseNewMember(call Call) (n workflows.NewMember, key string, err error) {
	f := newFlags()
	f.StringVar(&n.Name, "name", "", "")
	account := f.String("account", "", "")
	f.StringVar(&n.Choice.Model, "model", "", "")
	level := f.String("reasoning", "", "")
	place := f.String("place", "", "")
	f.StringVar(&n.Folder, "folder", "", "")
	f.StringVar(&n.Size, "machine-size", "", "")
	f.Var((*paths)(&n.Resources), "resource", "")
	f.StringVar(&n.Message, "message", "", "")
	f.Var((*paths)(&n.Attach), "attach", "")
	f.BoolVar(&n.Topic, "topic", false, "")
	f.StringVar(&key, "idempotency-key", rand.Text(), "")
	if err := f.read(call.Args); err != nil {
		return n, "", err
	}
	if !f.set["name"] || !f.set["account"] || !f.set["model"] || f.set["message"] && call.Stdin != nil {
		return n, "", errUsage
	}
	if f.set["place"] {
		n.Place, err = id.Parse[id.Place](*place)
		if err != nil {
			return n, "", err
		}
	}
	n.Name = strings.TrimSpace(n.Name)
	n.Choice.Account = id.Account(*account)
	if n.Prefer = !f.set["reasoning"]; !n.Prefer {
		n.Choice = withReasoning(n.Choice, *level)
	}
	if len(call.Stdin) > 0 {
		n.Message = string(call.Stdin)
	}
	return n, key, nil
}

func (m Members) update(ctx context.Context, who workflows.Who, call Call) (any, error) {
	name, rest, err := target(call.Args)
	if err != nil {
		return nil, err
	}
	var e workflows.Edit
	f := newFlags()
	f.StringVar(&e.Name, "name", "", "")
	topic := f.Bool("topic", false, "")
	account := f.String("account", "", "")
	f.StringVar(&e.Model, "model", "", "")
	level := f.String("reasoning", "", "")
	if err := f.read(rest); err != nil || len(f.set) == 0 {
		return nil, errUsage
	}
	e.Account = id.Account(*account)
	if f.set["topic"] {
		e.Topic = topic
	}
	if f.set["reasoning"] {
		e.Reasoning = func(c accounts.Choice) accounts.Choice { return withReasoning(c, *level) }
	}
	member, choice, err := m.Work.Update(ctx, func(tx *store.Tx) (team.Subject, error) { return find(tx, who, name) }, e)
	if err != nil {
		return nil, err
	}
	out := struct {
		ID    id.Member `json:"id"`
		Name  string    `json:"name,omitempty"`
		Topic *bool     `json:"topic,omitempty"`
		*assignment
	}{ID: member.Member, Topic: e.Topic}
	if f.set["name"] {
		out.Name = member.Name
	}
	if f.set["account"] || f.set["model"] || f.set["reasoning"] {
		out.assignment = new(assigned(choice))
	}
	return out, nil
}

// control returns a command that changes how a member works, and that then says how
// the field of its receipt is.
func (m Members) control(field string, value bool, change func(*store.Tx, team.Subject) error) func(context.Context, workflows.Who, Call) (any, error) {
	return func(ctx context.Context, who workflows.Who, call Call) (any, error) {
		name, rest, err := target(call.Args)
		if err != nil || len(rest) > 0 {
			return nil, errUsage
		}
		err = m.DB.Write(ctx, func(tx *store.Tx) error {
			member, err := find(tx, who, name)
			if err != nil {
				return err
			}
			return change(tx, member)
		})
		return map[string]any{"id": name, field: value}, err
	}
}

func (m Members) abandon(ctx context.Context, who workflows.Who, call Call) (any, error) {
	name, run, err := stuckTurn(call.Args)
	if err != nil {
		return nil, err
	}
	err = m.Work.Abandon(ctx, func(tx *store.Tx) (team.Subject, error) { return find(tx, who, name) }, run)
	return map[string]any{"id": name, "abandoned": run}, err
}

// stuckTurn reads the arguments of a command that abandons a turn.
func stuckTurn(args []string) (name string, run id.Run, err error) {
	name, rest, err := target(args)
	if err != nil {
		return "", "", err
	}
	f := newFlags()
	turn := f.String("turn", "", "")
	if err := f.read(rest); err != nil {
		return "", "", err
	}
	if *turn == "" {
		return "", "", errUsage
	}
	return name, id.Run(*turn), nil
}

// one reads the member that is the only argument.
func (m Members) one(ctx context.Context, who workflows.Who, args []string) (member team.Subject, err error) {
	name, rest, err := target(args)
	if err != nil || len(rest) > 0 {
		return member, errUsage
	}
	err = m.DB.Read(ctx, func(tx *store.Tx) (err error) { member, err = find(tx, who, name); return err })
	return member, err
}

func (m Members) setupLogs(ctx context.Context, who workflows.Who, call Call) (any, error) {
	member, err := m.one(ctx, who, call.Args)
	if err != nil {
		return nil, err
	}
	text, err := m.Machines.SetupLogs(ctx, member.Machine)
	if err == nil && len(text) >= protocol.MaxData {
		err = problem.TooLarge.Errorf("The output is too large.")
	}
	return text, err
}

func (m Members) setupRetry(ctx context.Context, who workflows.Who, call Call) (any, error) {
	name, rest, err := target(call.Args)
	if err != nil {
		return nil, err
	}
	f := newFlags()
	latest := f.Bool("latest", false, "")
	if err := f.read(rest); err != nil {
		return nil, err
	}
	member, err := m.Work.RetrySetup(ctx, func(tx *store.Tx) (team.Subject, error) { return find(tx, who, name) }, "", *latest)
	if err != nil {
		return nil, err
	}
	state, _ := machineState(m.Machines.Status(ctx, member.Machine))
	return struct {
		ID    id.Member `json:"id"`
		State string    `json:"machine_state"`
	}{member.Member, state}, nil
}

// assignment is what an agent works with.
type assignment struct {
	Account   id.Account `json:"account"`
	Model     string     `json:"model"`
	Reasoning string     `json:"reasoning,omitempty"`
}

func assigned(c accounts.Choice) assignment {
	return assignment{c.Account, c.Model, reasoning(c)}
}
