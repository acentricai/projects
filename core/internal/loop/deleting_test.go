package loop

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

type unexpectedRepair struct {
	Accounts
	t *testing.T
}

func (a unexpectedRepair) WithRecovery(context.Context, id.Account, string, func(context.Context, accounts.Repair) error) error {
	a.t.Error("opened a session after deletion")
	return nil
}

func TestDeleteDuringRecovery(t *testing.T) {
	w := newWorld(t, nil)
	w.send(w.manager, "start", team.Direct)
	x, _, err := w.begin(w.manager, id.New[id.Run]())
	check(t, err)
	guard := func(tx *store.Tx) error { return w.loop.CheckDeleting(tx, []id.Agent{x.Agent}) }
	want(t, w.db.Write(t.Context(), guard), problem.Busy)
	w.write(func(tx *store.Tx) error { return w.loop.uncertain(tx, x) })
	w.write(guard) // An uncertain outcome by itself does not prevent deletion.

	// Race a scan that has already found the repair but takes its slot just
	// after the deletion checks. It must not reach the provider.
	var work sync.WaitGroup
	done := make(chan id.Agent, 1)
	w.loop.accounts = unexpectedRepair{w.process, t}
	w.write(func(tx *store.Tx) error {
		if err := guard(tx); err != nil {
			return err
		}
		w.loop.start(t.Context(), &work, done, x.Agent, Recovering, func(slot *slot) error { return w.loop.recover(t.Context(), x.run, slot) })
		// Had it taken the slot first, deletion would have waited.
		if err := guard(tx); !errors.Is(err, problem.Busy) {
			return errors.New("deletion did not wait for a repair")
		}
		p, err := team.ProjectByID(tx, x.Project)
		if err != nil {
			return err
		}
		return w.team.DeleteProject(tx, p)
	})
	work.Wait()
}
