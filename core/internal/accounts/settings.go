package accounts

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

var ErrStale = problem.Conflict.Errorf("the account was changed meanwhile")

func validName(name string) error {
	if name == "" || len(name) > 160 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return problem.Invalid.Errorf("an account needs a name of up to 160 bytes")
	}
	return nil
}

// Create publishes a named profile without signing in. The directory is
// private to this operation until the account and its receipt commit together.
func (s *Service) Create(ctx context.Context, req store.Request, kind, name string) (Account, error) {
	var result Account
	var found bool
	replay := func(tx *store.Tx) error {
		k, ok, err := store.Replay(tx, req)
		found = ok
		if err == nil && ok {
			result, err = Get(tx, id.Account(k))
		}
		return err
	}
	if err := s.db.Read(ctx, replay); err != nil || found {
		return result, err
	}
	if s.auth[kind] == nil {
		return Account{}, errRuntime
	}
	name = strings.TrimSpace(name)
	if err := validName(name); err != nil {
		return Account{}, err
	}
	a, err := s.beginCreation(ctx, kind, name)
	if err != nil {
		return Account{}, err
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		if err := replay(tx); err != nil || found {
			return err
		}
		if err := s.promote(tx, a.ID, Observation{State: "signed_out"}); err != nil {
			return err
		}
		result = a
		return store.Save(tx, req, string(a.ID))
	})
	if found || err != nil {
		// A concurrent retry won, or publication failed. Only a still-hidden
		// creation can be erased, even if the outcome of commit is unknown.
		_ = s.abandon(context.Background(), a.ID)
	}
	return result, err
}

func (s *Service) Rename(ctx context.Context, k id.Account, revision int64, name string) (Account, error) {
	return s.edit(ctx, k, revision, func(a *Account) error {
		a.Name = strings.TrimSpace(name)
		return validName(a.Name)
	})
}

func (s *Service) SetCompaction(ctx context.Context, k id.Account, revision, tokens int64) (Account, error) {
	return s.edit(ctx, k, revision, func(a *Account) error {
		if tokens < 0 || tokens >= 1<<53 || tokens != 0 && !(a.Provider == "codex" || a.Provider == "claude" && tokens >= 100000) {
			return problem.Invalid.Errorf("invalid compaction setting for this provider")
		}
		a.Compaction = tokens
		return nil
	})
}

func (a Account) policy() provider.CompactionSettings {
	switch a.Provider {
	case "claude":
		return provider.CompactionSettings{ClaudeAutoCompactWindow: a.Compaction}
	case "codex":
		return provider.CompactionSettings{CodexAutoCompactAt: a.Compaction}
	}
	return provider.CompactionSettings{}
}

func (s *Service) edit(ctx context.Context, k id.Account, revision int64, apply func(*Account) error) (a Account, err error) {
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		a, err = Get(tx, k)
		if err != nil {
			return err
		}
		if revision != a.Revision {
			return ErrStale
		}
		before := a
		if err := apply(&a); err != nil {
			return err
		}
		if before == a {
			return nil
		}
		a.Revision++
		if _, err := tx.Exec(`UPDATE accounts SET name=?,compaction=?,revision=? WHERE id=?`, a.Name, a.Compaction, a.Revision, k); err != nil {
			return err
		}
		return s.log.Touch(tx, events.Account, string(k))
	})
	return
}
