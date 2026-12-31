package commands

import (
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestActive(t *testing.T) {
	ctx := t.Context()
	host := &linktest.Machine{}
	f := open(t, host, Handlers{Deliver: func(*store.Tx, Status, Notice) error { return nil }})
	start := func(a id.Agent, key string, kind Kind) Status {
		t.Helper()
		st, err := f.s.Start(ctx, Spec{Key: key, Kind: kind, Machine: f.m, Agent: a, Script: "true"}, allow)
		check(t, err)
		return st
	}
	start("other", "foreign", AgentBash)
	start("a", "script", Automation)
	done := start("a", "done", AgentBash)
	host.Finish(done.Command.ID, 0, "")
	f.wait(t, done.ID)
	live := start("a", "live", AgentBash)
	for _, bg := range []bool{false, true} {
		if bg {
			_, err := f.s.ResolveTool(live.ID, Immediate)
			check(t, err)
		}
		check(t, f.db.Read(ctx, func(tx *store.Tx) error {
			jobs, err := Active(tx, []id.Agent{"a"})
			if err != nil {
				return err
			}
			since, err := Background(tx, "a")
			if err != nil {
				return err
			}
			if since.IsZero() == bg || bg && !since.Equal(live.SubmittedAt) {
				t.Fatal(bg, since)
			}
			if len(jobs) != 1 || jobs[0].Key != "live" || jobs[0].Agent != "a" || jobs[0].Background != bg || !jobs[0].StartedAt.Equal(live.SubmittedAt) {
				t.Fatal(jobs)
			}
			return nil
		}))
	}
}
