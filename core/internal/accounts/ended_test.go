package accounts

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
)

// lingering is a provider that may still run something of an interrupted turn.
type lingering struct {
	provider.Provider
	ended atomic.Bool
}

func (p *lingering) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	session, err := p.Provider.OpenSession(ctx, id)
	return lingeringSession{session, p}, err
}

type lingeringSession struct {
	provider.Session
	p *lingering
}

func (s lingeringSession) InspectRecovery(ctx context.Context) (provider.RecoveryReport, error) {
	report, err := s.Session.InspectRecovery(ctx)
	report.Ended = s.p.ended.Load()
	return report, err
}

// Without other borrowers the runtime is closed, and nobody can start a new one until
// the caller has finished. Otherwise only the provider can say that the turn is over.
func TestWithEnded(t *testing.T) {
	ctx, p := t.Context(), &lingering{}
	model := scripted.New(func(x *scripted.Turn) { x.Lose(provider.NativeRunUnknown, "") })
	s, _ := newAccounts(t, func(ctx context.Context, x provider.Profile) (_ provider.Provider, err error) {
		p.Provider, err = model.Open(ctx, x)
		return p, err
	})
	a := register(t, s, "scripted")
	c, g := Choice{Account: a, Model: scripted.Model}, Grants{a: {scripted.Model: {}}}
	err := s.WithSelection(ctx, owner, c, g, func(ctx context.Context, l Sessions) error {
		session, err := l.Create(ctx, provider.SessionConfig{ID: "s"})
		check(t, err)
		return run(ctx, s, owner, l, session, "s", "run-1")
	})
	if !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	borrow := func(use func()) error {
		return s.WithSelection(ctx, agent("ag-2"), c, g, func(context.Context, Sessions) error { use(); return nil })
	}
	ended := func(session string) (used bool, err error) {
		err = s.WithEnded(ctx, a, session, func(context.Context) error { used = true; return nil })
		return used, err
	}

	old := model.Stats()
	failed := errors.New("not saved")
	err = s.WithEnded(ctx, a, "s", func(context.Context) error {
		if st := model.Stats(); st.ShuttingDown == old.ShuttingDown {
			t.Error("the runtime is still open")
		}
		if err := borrow(func() {}); !errors.Is(err, ErrBusy) {
			t.Error("another agent could use the account meanwhile", err)
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatal(err)
	}
	check(t, borrow(func() {
		if used, err := ended("s"); used || !errors.Is(err, ErrBusy) {
			t.Error("the turn may still run", used, err)
		}
		if used, err := ended("other"); used || err == nil {
			t.Error("nothing is known about this session", used, err)
		}
		p.ended.Store(true)
		if used, err := ended("s"); !used || err != nil {
			t.Error("the turn is over", used, err)
		}
		p.ended.Store(false)
		check(t, s.WithRecovery(ctx, a, "s", func(ctx context.Context, r Repair) error { return r.Rollback(ctx) }))
		if used, err := ended("s"); !used || err != nil {
			t.Error("the provider knows of no turn", used, err)
		}
	}))
}
