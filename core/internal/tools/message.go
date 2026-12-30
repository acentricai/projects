package tools

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/protocol"
)

func RegisterMessages(r *Registry, c Callers, mail workflows.Mail) error {
	return r.Register(Command{
		Path: "message send", Args: "TO [--reply-to ID] [--idempotency-key KEY] [CONTENT]", Stdin: true, Summary: "Send Markdown to one recipient. Returns a message ID.",
		Allowed: func(ctx context.Context, h id.Host) bool { _, err := c.Lookup(ctx, h); return err == nil },
		HelpFor: func(ctx context.Context, h id.Host, cmd *Command) {
			who, err := c.Lookup(ctx, h)
			if err != nil {
				return
			}
			switch who.Role {
			case team.Subagent:
				cmd.Details = "Use parent. Your message is a notice."
			case team.Manager:
				cmd.Details = "Use human, a member ID or self. Messages to members resume them and release tool waits. Use self for a notice."
			case team.Member:
				cmd.Details = "Use human, manager, a subagent name or ID (ag-...), or self. Messages to manager or self are notices."
			}
			cmd.Details += " Pass one quoted argument or pipe Markdown with --stdin. Reuse an idempotency key only to retry the same send."
		},
		Run: func(ctx context.Context, call Call) (protocol.Result, error) {
			draft, ok := parseSend(call)
			if !ok {
				return cliFailure(problem.Invalid), nil
			}
			var m messages.Message
			var denied bool
			err := c.DB.Write(ctx, func(tx *store.Tx) error {
				from, err := c.Resolve(tx, call.Host, Invocation(ctx))
				if err != nil {
					denied = true
					return err
				}
				draft.From = from
				m, err = mail.Deliver(tx, draft)
				return err
			})
			if denied {
				return unavailable(), nil
			}
			if err != nil {
				return cliFailure(err), nil
			}
			return jsonResult(map[string]string{"id": m.Ref()})
		},
	})
}

func parseSend(c Call) (messages.Draft, bool) {
	var d messages.Draft
	if len(c.Args) == 0 {
		return d, false
	}
	d.To = c.Args[0]
	f := flag.NewFlagSet("message send", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&d.ReplyTo, "reply-to", "", "")
	key := f.String("idempotency-key", rand.Text(), "")
	if f.Parse(c.Args[1:]) != nil || len(*key) > 256 || strings.TrimSpace(*key) == "" {
		return d, false
	}
	valid := true
	f.Visit(func(arg *flag.Flag) {
		if arg.Value.String() == "" {
			valid = false
		}
	})
	switch {
	case f.NArg() == 1 && c.Stdin == nil:
		d.Content = f.Arg(0)
	case f.NArg() == 0 && c.Stdin != nil:
		d.Content = string(c.Stdin)
	default:
		return d, false
	}
	d.Key = "cli:" + *key
	return d, valid
}

func jsonResult(v any) (protocol.Result, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return protocol.Result{}, err
	}
	if len(data) >= protocol.MaxData {
		return cliFailure(problem.TooLarge), nil
	}
	return protocol.Result{Stdout: append(data, '\n')}, nil
}

func cliFailure(err error) protocol.Result {
	return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + messageError(err) + "\n")}
}

func messageError(err error) string {
	switch {
	case errors.Is(err, problem.Invalid):
		return "Invalid arguments. Check tools help."
	case errors.Is(err, problem.TooLarge):
		return "Message or output too large."
	case errors.Is(err, problem.Conflict):
		return "Conflicting request. Check the recipient, original message and idempotency key."
	case errors.Is(err, problem.Denied), errors.Is(err, problem.NotFound):
		return "Unknown or unavailable destination or message."
	default:
		return "Message outcome unknown. Check before retrying."
	}
}
