package tools

import (
	"context"
	"errors"

	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/protocol"
)

// RegisterAutomations gives the Manager and members different help text.
// A command must still prove its identity again inside the operation.
func RegisterAutomations(r *Registry, c Callers, s *automations.Service, origin string) error {
	cli := automationCLI{origin: origin}
	member := automationCommands(true)
	for i, cmd := range automationCommands(false) {
		cmd.Allowed = func(ctx context.Context, h id.Host) bool {
			who, err := c.Lookup(ctx, h)
			return err == nil && (who.Role == team.Manager || who.Role == team.Member)
		}
		cmd.HelpFor = func(ctx context.Context, h id.Host, out *Command) {
			who, err := c.Lookup(ctx, h)
			if err != nil || who.Role != team.Manager {
				out.Args, out.Details, out.Summary = member[i].Args, member[i].Details, member[i].Summary
			}
		}
		cmd.Run = func(ctx context.Context, call Call) (protocol.Result, error) {
			transact := c.DB.Write
			switch cmd.Path {
			case "automation list", "automation get", "automation history":
				transact = c.DB.Read
			}
			var value any
			err := transact(ctx, func(tx *store.Tx) error {
				who, err := c.Resolve(tx, call.Host, Invocation(ctx))
				if err != nil {
					return problem.Denied
				}
				access, err := s.Access(tx, team.Agent(who.Agent))
				if err != nil {
					return err
				}
				value, err = cli.run(access, cmd.Path, call.Args, call.Stdin)
				return err
			})
			switch {
			case err == nil:
				return jsonResult(value)
			case errors.Is(err, problem.Denied):
				return unavailable(), nil
			case errors.Is(err, automations.ErrInvalid):
				return usage("invalid arguments. Run 'tools help " + cmd.Path + "'."), nil
			case errors.Is(err, automations.ErrConflict), errors.Is(err, automations.ErrSuspended), errors.Is(err, automations.ErrMissing):
				return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + err.Error() + "\n")}, nil
			default:
				return protocol.Result{}, err
			}
		}
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}
