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
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

// errCaller hides from a command without an agent that there is anything here.
var errCaller = errors.New("the caller is unknown")

// RegisterMessages adds the commands with which agents write and read messages.
func RegisterMessages(r *Registry, c Callers, mail workflows.Mail) error {
	allowed := func(ctx context.Context, h id.Host) bool { _, err := c.Lookup(ctx, h); return err == nil }
	caller := func(ctx context.Context, h id.Host) func(*store.Tx) (team.Subject, error) {
		return func(tx *store.Tx) (team.Subject, error) {
			who, err := c.Resolve(tx, h, Invocation(ctx))
			if err != nil {
				err = errors.Join(errCaller, err)
			}
			return who, err
		}
	}
	answer := func(v any, err error) (protocol.Result, error) {
		switch {
		case errors.Is(err, errCaller):
			return unavailable(), nil
		case err != nil:
			return cliFailure(err), nil
		}
		return jsonResult(v)
	}
	// read runs a query as the caller.
	read := func(ctx context.Context, h id.Host, query func(*store.Tx, team.Subject) error) error {
		return c.DB.Read(ctx, func(tx *store.Tx) error {
			who, err := caller(ctx, h)(tx)
			if err != nil {
				return err
			}
			return query(tx, who)
		})
	}
	for _, cmd := range []Command{
		{
			Path: "message send", Args: "TO [--reply-to ID] [--idempotency-key KEY] [--attach PATH]... [CONTENT]", Stdin: true, Summary: "Send Markdown to one recipient. Returns a message ID.",
			HelpFor: func(ctx context.Context, h id.Host, cmd *Command) {
				if who, err := c.Lookup(ctx, h); err == nil {
					cmd.Details = recipients(who.Role) + " Pass one quoted argument or pipe Markdown with --stdin. Use absolute or ~/ paths for attachments. Reuse an idempotency key only to retry the same send."
				}
			},
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				draft, ok := parseSend(call)
				if !ok {
					return cliFailure(problem.Invalid), nil
				}
				m, err := mail.SendAgent(ctx, caller(ctx, call.Host), draft)
				return answer(map[string]string{"id": m.Ref()}, err)
			},
		},
		{
			Path: "message download", Args: "ID --output NEW_DIRECTORY", Summary: "Download a fresh copy of all attachments. Use an unused absolute or ~/ path with an existing parent.",
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				if len(call.Args) != 3 || call.Args[1] != "--output" {
					return cliFailure(problem.Invalid), nil
				}
				var who team.Subject
				err := read(ctx, call.Host, func(_ *store.Tx, caller team.Subject) error { who = caller; return nil })
				if err != nil {
					return answer(nil, err)
				}
				paths, err := mail.Messages.Fetch(ctx, who, call.Args[0], call.Args[2])
				return answer(paths, err)
			},
		},
		{
			Path: "message get", Args: "ID", Summary: "Read the full Markdown and attachment details of a message you sent or received.",
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				if len(call.Args) != 1 {
					return cliFailure(problem.Invalid), nil
				}
				var out messageEntry
				err := read(ctx, call.Host, func(tx *store.Tx, who team.Subject) error {
					m, err := messages.Get(tx, who, call.Args[0])
					out = entry(m, who, true)
					return err
				})
				return answer(out, err)
			},
		},
		{
			Path: "message list", Args: "[--with ADDRESS] [--from ADDRESS] [--to ADDRESS] [--last N] [--after ID] [--full]", Summary: "Preview your latest 20 messages, oldest first.",
			Details: "Use --with for both directions of a conversation. Filters combine. Use --last N for the newest matches (1–1000). With --after m42, read the next 20 matches or add --last N for the newest N since m42. Use --full for the same details as message get.",
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				filter, ok := parseList(call.Args)
				if !ok {
					return cliFailure(problem.Invalid), nil
				}
				out := []messageEntry{}
				err := read(ctx, call.Host, func(tx *store.Tx, who team.Subject) error {
					list, err := messages.List(tx, who, filter)
					for _, m := range list {
						out = append(out, entry(m, who, filter.Full))
					}
					return err
				})
				return answer(out, err)
			},
		},
	} {
		cmd.Allowed = allowed
		if err := r.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

func recipients(r team.Role) string {
	switch r {
	case team.Subagent:
		return "Use parent. Your message is a notice."
	case team.Manager:
		return "Use human, a member ID or self. Messages to members resume them and release tool waits. Use self for a notice."
	}
	return "Use human, manager, a subagent name or ID (ag-...), or self. A direct message resumes a paused subagent and releases tool waits. Unarchive an archived subagent first. Messages to manager or self are notices."
}

func parse(f *flag.FlagSet, args []string) bool {
	f.SetOutput(io.Discard)
	if f.Parse(args) != nil {
		return false
	}
	ok := true
	f.Visit(func(arg *flag.Flag) { ok = ok && strings.TrimSpace(arg.Value.String()) != "" })
	return ok
}

// paths collects the values of a flag that can be repeated, not only paths.
type paths []string

func (p *paths) String() string { return strings.Join(*p, " ") }
func (p *paths) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return errors.New("empty path")
	}
	*p = append(*p, v)
	return nil
}

func parseSend(c Call) (d messages.Draft, ok bool) {
	if len(c.Args) == 0 {
		return d, false
	}
	d.To = c.Args[0]
	f := flag.NewFlagSet("message send", flag.ContinueOnError)
	f.StringVar(&d.ReplyTo, "reply-to", "", "")
	f.Var((*paths)(&d.Attachments), "attach", "")
	key := f.String("idempotency-key", rand.Text(), "")
	if !parse(f, c.Args[1:]) || len(*key) > 256 || strings.TrimSpace(*key) == "" {
		return d, false
	}
	switch {
	case f.NArg() == 1 && c.Stdin == nil:
		d.Content = f.Arg(0)
	case f.NArg() == 0 && c.Stdin != nil:
		d.Content = string(c.Stdin)
	default:
		return d, false
	}
	d.Key = "cli:" + *key
	return d, true
}

func parseList(args []string) (q messages.Filter, ok bool) {
	f := flag.NewFlagSet("message list", flag.ContinueOnError)
	f.StringVar(&q.With, "with", "", "")
	f.StringVar(&q.From, "from", "", "")
	f.StringVar(&q.To, "to", "", "")
	f.IntVar(&q.Limit, "last", 20, "")
	f.BoolVar(&q.Full, "full", false, "")
	after := f.String("after", "", "")
	if !parse(f, args) || f.NArg() != 0 || q.Limit < 1 || q.Limit > 1000 {
		return q, false
	}
	// A script that polls with only --after must not skip anything in a burst.
	q.Newest = *after == ""
	f.Visit(func(arg *flag.Flag) { q.Newest = q.Newest || arg.Name == "last" })
	if *after != "" {
		if q.After, ok = messages.Number(*after); !ok {
			return q, false
		}
	}
	return q, true
}

type messageEntry struct {
	ID          string `json:"id"`
	From        string `json:"from"`
	To          string `json:"to"`
	Time        string `json:"time"`
	Preview     string `json:"preview,omitempty"`
	Content     string `json:"content,omitempty"`
	ReplyTo     string `json:"reply_to,omitempty"`
	Attachments any    `json:"attachments,omitempty"` // Their number in a preview, otherwise []messageFile.
}

type messageFile struct {
	Name string                  `json:"name"`
	Path string                  `json:"path,omitempty"` // Only for the recipient, on whose Machine it is.
	Size int64                   `json:"size"`
	Kind messages.AttachmentKind `json:"kind"`
}

// entry shows a message with the addresses that the reader uses.
func entry(m messages.Message, who team.Subject, full bool) messageEntry {
	e := messageEntry{ID: m.Ref(), From: m.From, To: m.To, Time: m.At.UTC().Format("2006-01-02 15:04 UTC"), ReplyTo: m.ReplyRef()}
	incoming := m.To == who.Address()
	switch {
	case m.From == m.To:
		e.From = "self"
	case who.Role == team.Subagent && incoming:
		e.From = "parent"
	case who.Role == team.Subagent:
		e.To = "parent"
	}
	if !full {
		e.Preview = m.Content
		if n := len(m.Attachments); n > 0 {
			e.Attachments = n
		}
		return e
	}
	e.Content = m.Content
	var files []messageFile
	for i, a := range m.Attachments {
		f := messageFile{Name: a.Name, Size: a.Size, Kind: a.Kind}
		if incoming {
			f.Path = m.Paths()[i]
		}
		files = append(files, f)
	}
	if files != nil {
		e.Attachments = files
	}
	return e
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
	case errors.Is(err, messages.ErrCapture):
		return "Could not capture attachment. Use a readable absolute or ~/ path, without links or special files."
	case errors.Is(err, messages.ErrDestination):
		return "Use a new output directory. Existing files were left intact."
	case errors.Is(err, link.ErrOffline), errors.Is(err, link.ErrUnavailable), errors.Is(err, problem.Unavailable):
		return "Machine unavailable."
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
