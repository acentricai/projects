package accounts

import (
	"context"
	"database/sql"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Sessions are the conversations of one owner on one account, for one checked
// choice. They are valid until the function that received them returns. Keep
// session IDs between leases, never the sessions themselves.
type Sessions interface {
	// Choice is what was checked, with the default reasoning filled in when the
	// grant forbids some levels. Store it on the turn.
	Choice() Choice
	// Create and Open return a session with the model and settings of the choice,
	// and with the compaction policy of the account.
	// A different model in the configuration is refused.
	Create(context.Context, provider.SessionConfig) (provider.Session, error)
	// Open also settles the usage of an earlier turn that ended without a record.
	// Call it before BeginUsage for the next turn.
	Open(ctx context.Context, session string) (provider.Session, error)
}

// Repair is a session that may be settled but not continued. It cannot run a
// model or call a tool.
type Repair interface {
	Config(context.Context) (provider.SessionConfig, error)
	Status(context.Context) (provider.SessionStatus, error)
	InspectRecovery(context.Context) (provider.RecoveryReport, error)
	Adopt(context.Context, provider.Adoption) (provider.Result, error)
	Rollback(context.Context) error
}

type key struct {
	account id.Account
	session string
}

// WithSelection checks the choice against the grants and the current model list,
// and lends sessions for it. Do this for every turn with the current grants.
//
// The lease lasts until use returns. Cancelling ctx, or stopping Core, cancels the
// context of use, but the sessions keep working under context.WithoutCancel. So
// after a cancelled run, read the status and settle the turn before returning.
// Return provider errors as they are: some of them mean that the account needs a
// new runtime.
func (s *Service) WithSelection(ctx context.Context, o Owner, c Choice, g Grants, use func(context.Context, Sessions) error) error {
	if err := o.check(); err != nil {
		return err
	}
	return s.withChoice(ctx, c, g, func(ctx context.Context, p provider.Provider, c Choice) error {
		a, err := s.get(ctx, c.Account)
		if err != nil {
			return err
		}
		l := &lease{s: s, p: p, owner: o, choice: c, compaction: a.policy()}
		defer l.end()
		return use(ctx, l)
	})
}

// WithRecovery lends one session to settle its interrupted turn, even if the
// grant has been removed since.
func (s *Service) WithRecovery(ctx context.Context, account id.Account, session string, use func(context.Context, Repair) error) error {
	return s.with(ctx, account, func(ctx context.Context, p provider.Provider) error {
		l := &lease{s: s, p: p}
		defer l.end()
		l.hold(key{account, session})
		native, err := p.OpenSession(ctx, session)
		if err != nil {
			return err
		}
		return use(ctx, repair{native})
	})
}

// hold is a session that at least one lease has open. The first one to open it
// reconciles its usage. Others wait for that, since a turn that they begin would
// not be in the status that the first one has read.
type hold struct {
	refs    int           // Service.mu protects it.
	gate    chan struct{} // Has room for the one lease that is opening the session.
	settled bool          // Only the lease in the gate uses it.
}

type lease struct {
	s          *Service
	p          provider.Provider
	owner      Owner
	choice     Choice
	compaction provider.CompactionSettings
	keys       []key // Service.mu protects it.
}

// hold marks a session as open until the lease ends.
func (l *lease) hold(k key) *hold {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	h := l.s.held[k]
	if h == nil {
		h = &hold{gate: make(chan struct{}, 1)}
		l.s.held[k] = h
	}
	h.refs++
	l.keys = append(l.keys, k)
	return h
}

// enter waits until no other lease is opening the session.
func (h *hold) enter(ctx context.Context) error {
	select {
	case h.gate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *hold) leave() { <-h.gate }

func (l *lease) end() {
	l.s.mu.Lock()
	defer l.s.mu.Unlock()
	for _, k := range l.keys {
		if l.s.held[k].refs--; l.s.held[k].refs == 0 {
			delete(l.s.held, k)
		}
	}
}

func (l *lease) Choice() Choice { return l.choice }

func (l *lease) Create(ctx context.Context, c provider.SessionConfig) (provider.Session, error) {
	if c.Model != "" && c.Model != l.choice.Model {
		return nil, ErrDenied
	}
	c.Model, c.Settings, c.Compaction = l.choice.Model, l.choice.settings(), l.compaction
	h := l.hold(key{l.choice.Account, c.ID})
	if err := h.enter(ctx); err != nil {
		return nil, err
	}
	defer h.leave()
	session, err := l.p.CreateSession(ctx, c)
	h.settled = h.settled || err == nil // A new session has no earlier turn.
	return session, err
}

func (l *lease) Open(ctx context.Context, id string) (provider.Session, error) {
	k := key{l.choice.Account, id}
	h := l.hold(k)
	if err := h.enter(ctx); err != nil {
		return nil, err
	}
	defer h.leave()
	session, err := l.p.OpenSession(ctx, id)
	if err != nil {
		return nil, err
	}
	c, err := session.Config(ctx)
	if err != nil {
		return nil, err
	}
	if c.Model != l.choice.Model {
		return nil, provider.ErrConfigChanged
	}
	status, err := session.Status(ctx)
	if errors.Is(err, provider.ErrSessionNotFound) {
		status, err = provider.SessionStatus{State: provider.SessionIdle}, nil // Rolled back to before its first turn.
	}
	if err != nil {
		return nil, err
	}
	var needSettle bool
	err = l.s.db.Read(ctx, func(tx *store.Tx) error {
		if err := checkOwner(tx, k, l.owner, l.choice.Model); err != nil || h.settled {
			return err
		}
		var run string
		err := tx.QueryRow(`SELECT run FROM usage WHERE account=? AND session=? AND completed_at IS NULL`, k.account, k.session).Scan(&run)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		needSettle = (status.LastCommitted != nil && status.LastCommitted.RunID == run) || status.State == provider.SessionIdle
		return nil
	})
	if err != nil {
		return nil, err
	}
	if needSettle {
		err = l.s.db.Write(ctx, func(tx *store.Tx) error {
			if err := checkOwner(tx, k, l.owner, l.choice.Model); err != nil || h.settled {
				return err
			}
			return settleUsage(tx, k, l.choice.Model, status)
		})
		if err != nil {
			return nil, err
		}
	}
	h.settled = true
	if want := l.choice.settings(); status.State == provider.SessionIdle && c.Settings != want {
		patch := provider.SettingsPatch{Reasoning: want.Reasoning, Persistent: &want.Persistent}
		if !want.Persistent && want.Reasoning == "" {
			patch.Reasoning = provider.ReasoningDefault
		}
		if err := session.UpdateSettings(ctx, patch); err != nil {
			return nil, err
		}
	}
	if status.State == provider.SessionIdle && c.Compaction != l.compaction {
		if err := session.UpdateCompaction(ctx, l.compaction); err != nil {
			return nil, err
		}
	}
	return session, nil
}

// repair hides the rest of the session, also from a type assertion.
type repair struct{ session provider.Session }

func (r repair) Config(ctx context.Context) (provider.SessionConfig, error) {
	return r.session.Config(ctx)
}
func (r repair) Status(ctx context.Context) (provider.SessionStatus, error) {
	return r.session.Status(ctx)
}
func (r repair) InspectRecovery(ctx context.Context) (provider.RecoveryReport, error) {
	return r.session.InspectRecovery(ctx)
}
func (r repair) Adopt(ctx context.Context, a provider.Adoption) (provider.Result, error) {
	return r.session.Adopt(ctx, a)
}
func (r repair) Rollback(ctx context.Context) error { return r.session.Rollback(ctx) }
