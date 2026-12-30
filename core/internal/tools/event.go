package tools

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Register the Host operations separately so the HelpFor callback can tailor
// both text and JSON help to the current caller.
func registerEvents(registry *Registry, db *store.DB, log *events.Log, scope func(*store.Tx, id.Host, string) (events.Scope, error)) error {
	lookup := func(ctx context.Context, h id.Host) (events.Scope, error) {
		var s events.Scope
		err := db.Read(ctx, func(tx *store.Tx) error {
			var err error
			s, err = scope(tx, h, Invocation(ctx))
			return err
		})
		return s, err
	}
	for _, cmd := range []Command{
		{Path: "event types", Summary: "List supported events, their meanings and data fields."},
		{Path: "event list", Summary: "Read recent events or the next page after an event ID."},
		{Path: "event watch", Summary: "Stream new events as JSON lines. Use --once for one match."},
	} {
		cmd.Allowed = func(ctx context.Context, h id.Host) bool { _, err := lookup(ctx, h); return err == nil }
		cmd.HelpFor = func(ctx context.Context, h id.Host, c *Command) {
			if c.Path == "event types" {
				return
			}
			s, err := lookup(ctx, h)
			filters := "[--type TYPE]..."
			description := "Only your own events are visible."
			if err == nil && s.Member == "" {
				filters += " [--member ID]"
				description = "Events cover the project."
			}
			c.Args = filters + " [--after EVENT_ID]"
			c.Details = "Repeat --type to match any selected type. Use --after e42 to resume or --after e0 to start from the beginning. " + description
			if c.Path == "event list" {
				c.Args += " [--limit N]"
				c.Details = "Returns events in chronological order and a cursor for --after. Default 20, maximum 500. " + c.Details
			} else {
				c.Args += " [--once]"
				c.Details += "\n\nA running Bash watcher keeps you busy. Use an event automation for persistent monitoring or your own idle transition."
			}
		}
		cmd.Run = func(ctx context.Context, c Call) (protocol.Result, error) {
			value, err := eventOperation(ctx, db, log, func(tx *store.Tx) (events.Scope, error) { return scope(tx, c.Host, Invocation(ctx)) }, cmd.Path, c.Args)
			switch {
			case errors.Is(err, events.ErrInvalid):
				return usage("invalid event filter. Run 'tools help " + cmd.Path + "'."), nil
			case errors.Is(err, problem.Denied), errors.Is(err, problem.NotFound):
				return unavailable(), nil
			case err != nil:
				return protocol.Result{}, err
			}
			data, err := json.Marshal(value)
			return protocol.Result{Stdout: append(data, '\n')}, err
		}
		if err := registry.Register(cmd); err != nil {
			return err
		}
	}
	return nil
}

// The Host prints a watch page itself and presents its numeric cursor on
// the next request. Only watch accepts this internal numeric form.
func parseEvents(args []string, watch bool) (events.Filter, time.Duration, error) {
	var q events.Filter
	var once bool
	f := flag.NewFlagSet("event", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.Func("type", "", func(kind string) error {
		t := events.Type(kind)
		if !events.ValidType(t) {
			return events.ErrInvalid
		}
		if !slices.Contains(q.Types, t) {
			q.Types = append(q.Types, t)
		}
		return nil
	})
	f.Func("member", "", func(member string) error {
		if strings.TrimSpace(member) == "" {
			return events.ErrInvalid
		}
		q.Member = id.Member(member)
		return nil
	})
	q.Live = watch
	q.Recent = !watch
	f.Func("after", "", func(after string) error {
		q.Live, q.Recent = false, false
		var err error
		if watch && !strings.HasPrefix(after, "e") {
			q.After, err = strconv.ParseInt(after, 10, 64)
		} else {
			q.After, err = events.Position(after)
		}
		return err
	})
	if watch {
		f.BoolVar(&once, "once", false, "")
	} else {
		f.IntVar(&q.Limit, "limit", 20, "")
	}
	if f.Parse(args) != nil || f.NArg() != 0 || !watch && q.Limit == 0 {
		return q, 0, events.ErrInvalid
	}
	if once {
		q.Limit = 1
	}
	if watch && !q.Live {
		return q, 15 * time.Second, nil
	}
	return q, 0, nil
}

func eventOperation(ctx context.Context, db *store.DB, log *events.Log, scope func(*store.Tx) (events.Scope, error), path string, args []string) (any, error) {
	if path == "event types" {
		if len(args) != 0 {
			return nil, events.ErrInvalid
		}
		return events.Types(), nil
	}
	watch := path == "event watch"
	q, wait, err := parseEvents(args, watch)
	if err != nil {
		return nil, err
	}
	p, err := log.Follow(ctx, db, scope, q, wait)
	if err != nil || watch {
		return p, err
	}
	return map[string]any{"events": p.Events, "cursor": events.Ref(p.Cursor)}, nil
}

// RegisterEvents exposes the project journal to active primary agents only.
func RegisterEvents(registry *Registry, c Callers, log *events.Log) error {
	return registerEvents(registry, c.DB, log, func(tx *store.Tx, h id.Host, inv string) (events.Scope, error) {
		who, err := c.Resolve(tx, h, inv)
		if err != nil {
			return events.Scope{}, err
		}
		switch who.Role {
		case team.Manager:
			return events.Scope{Project: who.Project}, nil
		case team.Member:
			if who.Member != "" {
				return events.Scope{Project: who.Project, Member: who.Member}, nil
			}
		}
		return events.Scope{}, problem.Denied
	})
}
