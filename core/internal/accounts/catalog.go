package accounts

import (
	"context"
	"errors"
	"reflect"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Catalog is an immutable display snapshot, never admission to a turn. Grants
// are applied at read time, not cached alongside provider data.
type Catalog struct {
	account id.Account
	rows    provider.Catalog
}

func (c Catalog) All() []Model {
	return filterModels(c.rows, func(string) *ModelGrant { return &ModelGrant{} })
}

func (c Catalog) Choices(g Grants) []Model {
	return filterModels(c.rows, func(model string) *ModelGrant { return g[c.account][model] })
}

type listing struct {
	current *Catalog
	updated time.Time
	loading chan struct{}
	err     error
}

// Catalog waits only for the first read. Later requests serve the saved list
// and trigger at most one background refresh per account every five minutes.
func (s *Service) Catalog(ctx context.Context, k id.Account) (Catalog, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return Catalog{}, store.ErrClosed
	}
	if s.exclusive[k] {
		s.mu.Unlock()
		return Catalog{}, ErrBusy
	}
	l := s.catalogs[k]
	if l == nil {
		l = &listing{}
		s.catalogs[k] = l
	}
	if l.loading == nil && time.Since(l.updated) >= 5*time.Minute {
		l.loading = make(chan struct{})
		s.ops.Go(func() { s.refreshCatalog(k, l) })
	}
	current, done := l.current, l.loading
	s.mu.Unlock()
	if current != nil {
		return *current, nil
	}
	select {
	case <-ctx.Done():
		return Catalog{}, ctx.Err()
	case <-done:
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if l.err != nil {
		return Catalog{}, l.err
	}
	if s.catalogs[k] != l {
		return Catalog{}, ErrBusy
	}
	return *l.current, nil
}

func (s *Service) refreshCatalog(k id.Account, l *listing) {
	ctx, cancel := context.WithTimeout(s.life, 25*time.Second)
	defer cancel()
	var rows provider.Catalog
	err := s.with(ctx, k, func(ctx context.Context, p provider.Provider) error {
		var err error
		rows, err = p.Models(ctx)
		if errors.Is(err, provider.ErrLogin) {
			_ = s.observe(k, observation(Account{}, provider.Account{}, err))
		}
		return err
	})
	s.mu.Lock()
	close(l.loading)
	l.loading = nil
	l.err = err
	if s.catalogs[k] != l {
		s.mu.Unlock()
		return
	}
	changed := l.current != nil && (err != nil || !reflect.DeepEqual(l.current.rows, rows))
	if err == nil {
		l.current = &Catalog{k, rows}
		l.updated = time.Now()
	} else {
		delete(s.catalogs, k)
	}
	s.mu.Unlock()
	if changed {
		_ = s.db.Write(s.life, func(tx *store.Tx) error { return s.log.Touch(tx, events.Account, string(k)) })
	}
}
