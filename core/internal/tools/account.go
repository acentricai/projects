package tools

import (
	"context"
	"errors"
	"flag"
	"io"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterAccounts(r *Registry, c Callers, ac *accounts.Service, engine *loop.Service) error {
	return registerAccounts(r, c.DB, ac, engine, c.Resolve)
}

func registerAccounts(r *Registry, db *store.DB, ac *accounts.Service, engine *loop.Service, resolve func(*store.Tx, id.Host, string) (team.Subject, error)) error {
	for _, cmd := range []Command{
		{Path: "account list", Summary: "List accounts granted to this project and their last observed connection states.", Details: "Reads local state. An unverified account may still be connected."},
		{Path: "account current", Summary: "Show your assigned account, provider, model and reasoning.", Details: "During a switch, active_choice shows the assignment still finishing a turn."},
		{Path: "account models", Summary: "List permitted models and reasoning levels.", Details: "Use the model ID for assignment. default_reasoning is the preferred level for a new selection when known. A null reasoning list means unknown. An empty list means no selectable levels."},
		{Path: "account limits", Args: "[--model MODEL]", Summary: "Check remaining allowances and reset times.", Details: "Limits may overlap. A model filter includes shared and unscoped limits. Missing or stale readings do not establish available capacity."},
	} {
		// Help and invocation use the same policy. Sharing the Machine does
		// not grant a subagent access to its parent's subscription.
		caller := func(tx *store.Tx, h id.Host, invocation string) (team.Subject, error) {
			who, err := resolve(tx, h, invocation)
			if err != nil || who.Archived {
				return team.Subject{}, problem.Denied
			}
			if who.Role == team.Manager || who.Role == team.Member && cmd.Path != "account list" {
				return who, nil
			}
			return team.Subject{}, problem.Denied
		}
		lookup := func(ctx context.Context, h id.Host) (who team.Subject, err error) {
			err = db.Read(ctx, func(tx *store.Tx) (err error) { who, err = caller(tx, h, Invocation(ctx)); return err })
			return
		}
		cmd.Allowed = func(ctx context.Context, h id.Host) bool { _, err := lookup(ctx, h); return err == nil }
		if cmd.Path == "account models" || cmd.Path == "account limits" {
			cmd.HelpFor = func(ctx context.Context, h id.Host, c *Command) {
				if who, err := lookup(ctx, h); err == nil && who.Role == team.Manager {
					c.Args = strings.TrimSpace("[ACCOUNT] " + c.Args)
					c.Summary += " Defaults to your assigned account."
				} else {
					c.Summary += " Only your assigned account is available."
				}
			}
		}
		cmd.Run = func(ctx context.Context, c Call) (protocol.Result, error) {
			lookup := func(tx *store.Tx) (team.Subject, error) { return caller(tx, c.Host, Invocation(ctx)) }
			out, err := accountOperation(ctx, db, ac, engine, lookup, cmd.Path, c.Args)
			switch {
			case err == nil:
				return jsonResult(out)
			case errors.Is(err, problem.Invalid):
				return usage("invalid arguments. Run 'tools help " + cmd.Path + "'."), nil
			case errors.Is(err, problem.Denied), errors.Is(err, problem.NotFound):
				return unavailable(), nil
			default:
				// Never log or return a native authentication or probe error.
				return protocol.Result{ExitCode: 1, Stderr: []byte("tools: account information is unavailable. Try again later.\n")}, nil
			}
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func accountArgs(path string, args []string) (id.Account, string, error) {
	var k id.Account
	if path == "account models" || path == "account limits" {
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			var err error
			k, err = id.Parse[id.Account](args[0])
			if err != nil {
				return "", "", err
			}
			args = args[1:]
		}
	}
	if len(args) == 0 {
		return k, "", nil
	}
	if path != "account limits" {
		return "", "", problem.Invalid
	}
	f := flag.NewFlagSet(path, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	model := f.String("model", "", "")
	if f.Parse(args) != nil || f.NArg() != 0 || strings.TrimSpace(*model) == "" {
		return "", "", problem.Invalid
	}
	return k, *model, nil
}

func accountOperation(ctx context.Context, db *store.DB, ac *accounts.Service, engine *loop.Service, caller func(*store.Tx) (team.Subject, error), path string, args []string) (any, error) {
	k, model, err := accountArgs(path, args)
	if err != nil {
		return nil, err
	}
	var who team.Subject
	var choice accounts.Choice
	var grants accounts.Grants
	var rev int64
	var result any
	err = db.Read(ctx, func(tx *store.Tx) (err error) {
		who, err = caller(tx)
		if err != nil {
			return err
		}
		choice, grants, rev, err = team.Assignment(tx, who.Agent)
		if err != nil {
			return err
		}
		switch path {
		case "account list":
			result, err = projectAccounts(tx, ac, grants)
		case "account current":
			status, e := engine.Status(tx, []id.Agent{who.Agent})
			if e != nil {
				return e
			}
			result, err = currentAccount(tx, choice, status[who.Agent])
		default:
			if k == "" {
				k = choice.Account
			}
			if who.Role != team.Manager && k != choice.Account || len(grants[k]) == 0 {
				return problem.Denied
			}
		}
		return err
	})
	if err != nil || result != nil {
		return result, err
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	switch path {
	case "account models":
		rows, err := ac.Choices(ctx, k, grants)
		if err != nil {
			return nil, err
		}
		result = accountModels(rows)
	case "account limits":
		report, err := ac.PreviewLimits(ctx, k, grants, model)
		if err != nil {
			return nil, err
		}
		result = limitView(report)
	default:
		return nil, problem.Invalid
	}
	// A native read can outlive the command that started it, a member's
	// assignment, or a grant. Assignment's revision covers all project grants.
	err = db.Read(ctx, func(tx *store.Tx) error {
		now, err := caller(tx)
		if err != nil || now != who {
			return problem.Denied
		}
		current, _, revision, err := team.Assignment(tx, who.Agent)
		if err != nil {
			return err
		}
		if revision != rev || current != choice {
			return problem.Conflict
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}
