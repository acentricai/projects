package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/protocol"
)

func TestEventCLIHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := storetest.Open(t, events.Schema)
		log := events.New()
		ctx := t.Context()
		r := New()
		if err := registerEvents(r, db, log, func(tx *store.Tx, h id.Host, inv string) (events.Scope, error) {
			if h == "host" {
				switch inv {
				case "mgr":
					return events.Scope{Project: "private-project"}, nil
				case "member":
					return events.Scope{Project: "private-project", Member: "left"}, nil
				}
			}
			return events.Scope{}, problem.Denied
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.Write(ctx, func(tx *store.Tx) error {
			if err := log.Record(tx, events.Event{Project: "private-project", Member: "manager", Type: events.MemberCreated, Data: json.RawMessage(`{"name":"Manager","creator":"human"}`)}); err != nil {
				return err
			}
			for range 23 {
				if err := log.Record(tx, events.Event{Project: "private-project", Member: "left", Sender: "private-sender", Type: events.MessageSent, Data: json.RawMessage(`{"id":"m1","from":"human","to":"left"}`)}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		execute := func(who string, args ...string) protocol.Result {
			t.Helper()
			result, err := r.Execute(ctx, "host", protocol.Request{Invocation: who, Args: args})
			if err != nil {
				t.Fatal(err)
			}
			for _, private := range []string{"private", "sender", "automation", "member_id", "project_id", "position"} {
				if args[0] == "event" && strings.Contains(string(result.Stdout), private) {
					t.Fatal("unexpected field", private)
				}
			}
			return result
		}
		call := func(who string, args ...string) []byte {
			t.Helper()
			result := execute(who, args...)
			if result.ExitCode != 0 {
				t.Fatal(args, string(result.Stderr))
			}
			return result.Stdout
		}
		var catalog []events.Definition
		if err := json.Unmarshal(call("mgr", "event", "types"), &catalog); err != nil || len(catalog) != 11 {
			t.Fatal("incomplete catalog", err)
		}
		if !strings.Contains(string(call("mgr", "help", "event", "watch")), "--member") || strings.Contains(string(call("member", "help", "event", "watch")), "--member") {
			t.Fatal("help does not honor scope")
		}
		for _, path := range []string{"list", "types", "watch"} {
			if execute("child", "event", path).ExitCode == 0 {
				t.Fatal("unauthorized command", path)
			}
		}
		type envelope struct {
			ID, Type, Member string
			Time             time.Time
		}
		list := func(who string, args ...string) ([]envelope, string) {
			t.Helper()
			var p struct {
				Events []envelope
				Cursor string
			}
			if err := json.Unmarshal(call(who, append([]string{"event", "list"}, args...)...), &p); err != nil {
				t.Fatal(err)
			}
			return p.Events, p.Cursor
		}
		recent, head := list("mgr")
		if len(recent) != 20 || recent[0].ID != "e5" || head != recent[19].ID || recent[0].Time.IsZero() || recent[0].Time.Nanosecond() != 0 {
			t.Fatal(recent, head)
		}
		first, c := list("mgr", "--after", "e0", "--limit", "2", "--type", "member.created", "--type", "message.sent", "--type", "message.sent")
		if len(first) != 2 || first[0].Type != "member.created" || first[1].Type != "message.sent" || c != first[1].ID {
			t.Fatal(first, c)
		}
		rest, end := list("mgr", "--after", c, "--limit", "500")
		if len(rest) != 22 || rest[2].ID != recent[0].ID || end != head {
			t.Fatal(rest, end)
		}
		if more, next := list("mgr", "--after", head); more == nil || len(more) != 0 || next != head {
			t.Fatal(more, next)
		}
		if mine, _ := list("member", "--member", "manager"); mine == nil || len(mine) != 0 {
			t.Fatal("scope widened")
		}
		for _, args := range [][]string{{"--type", "agent.failed"}, {"--type", "member.created", "--type", "command.started"}, {"--agent", "self"}, {"--wait", "5s"}, {"--member", ""}, {"--limit", "0"}, {"--limit", "501"}, {"--after", "2"}, {"--after", "e-1"}, {"--after", "e01"}, {"--after", "now"}} {
			if execute("mgr", append([]string{"event", "list"}, args...)...).ExitCode == 0 {
				t.Fatal("accepted", args)
			}
		}
		watch := func(args ...string) ([]envelope, int64) {
			t.Helper()
			var p struct {
				Events []envelope
				Cursor int64
			}
			if err := json.Unmarshal(call("mgr", append([]string{"event", "watch"}, args...)...), &p); err != nil {
				t.Fatal(err)
			}
			return p.Events, p.Cursor
		}
		start := time.Now()
		if p, n := watch(); p == nil || len(p) != 0 || n != 24 || time.Since(start) != 0 {
			t.Fatal("wrong live start", p, n)
		}
		if p, n := watch("--after=e0", "--once"); len(p) != 1 || n != 1 {
			t.Fatal(p, n)
		}
		if p, n := watch("--after=e0", "--once", "--after=1"); len(p) != 1 || n != 2 {
			t.Fatal(p, n)
		}
		if p, n := watch("--after=24"); len(p) != 0 || n != 24 || time.Since(start) != 15*time.Second {
			t.Fatal("wrong poll", p, n)
		}
	})
}
