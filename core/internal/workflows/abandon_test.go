package workflows

import (
	"context"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// While a turn is open, its agent keeps its account. Whoever may give it up can then
// choose another one.
func TestAbandonAndMove(t *testing.T) {
	d := newDesk(t)
	d.has(d.b, "uncertain")
	check(t, d.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO loops(agent,problem) VALUES(?,?) ON CONFLICT(agent) DO UPDATE SET problem=excluded.problem`, d.b.Agent, loop.AuthenticationRequired)
		if err == nil { // Core has tried.
			_, err = tx.Exec(`INSERT INTO repairs(run,attempts) VALUES(?,5)`, "r-"+d.b.Agent)
		}
		return err
	}))
	// Only so that the loop has its tools. It starts nothing.
	stopped, stop := context.WithCancel(t.Context())
	stop()
	check(t, d.Loop.Run(stopped, silent{}))
	move := func(target error) {
		t.Helper()
		_, _, err := d.members().Update(t.Context(), d.as(team.Member), Edit{Account: d.two, Model: "both"})
		want(t, err, target)
	}
	abandon := func(find Who) error { return d.members().Abandon(t.Context(), find, id.Run("r-"+d.b.Agent)) }
	is := func(who team.Subject) Who { return func(*store.Tx) (team.Subject, error) { return who, nil } }

	move(problem.Busy)
	for _, who := range []team.Subject{d.a, d.manager(t)} {
		want(t, abandon(is(who)), problem.NotFound)
	}
	want(t, abandon(func(*store.Tx) (team.Subject, error) { return d.member, problem.Denied }), problem.Denied)
	move(problem.Busy)
	check(t, abandon(d.as(team.Member))) // The turn is of its subagent.
	move(nil)
	check(t, abandon(is(d.b))) // Settled by now.
}
