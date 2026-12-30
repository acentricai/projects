package accounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
)

func TestNamedAccountRetry(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	req := store.Request{Actor: "owner", Operation: "accounts/create", Key: "one"}
	for _, name := range []string{" ", "bad\nname", strings.Repeat("é", 81)} {
		if _, err := s.Create(ctx, req, "claude", name); !errors.Is(err, problem.Invalid) {
			t.Fatal("bad name accepted", err)
		}
	}
	var wg sync.WaitGroup
	var results [10]Account
	for i := range results {
		wg.Go(func() {
			a, err := s.Create(ctx, req, "claude", " First ")
			if err != nil {
				t.Error(err)
			}
			results[i] = a
		})
	}
	wg.Wait()
	a := results[0]
	for _, next := range results {
		if next != a || next.Name != "First" {
			t.Fatal("retry changed the account")
		}
	}
	if files, err := os.ReadDir(s.dir); err != nil || len(files) != 1 {
		t.Fatal("duplicate native profile", err)
	}
	req.Digest[0]++
	if _, err := s.Create(ctx, req, "claude", "Another"); !errors.Is(err, store.ErrConflict) {
		t.Fatal("changed request was accepted", err)
	}
	edited, err := s.Rename(ctx, a.ID, a.Revision, "  Second ")
	check(t, err)
	if edited.Name != "Second" {
		t.Fatal("name not trimmed")
	}
	if current, err := s.SetCompaction(ctx, a.ID, a.Revision, 110000); !errors.Is(err, ErrStale) || current != edited {
		t.Fatal("stale revision accepted", err)
	}
}

func TestAccountCompaction(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	for _, tc := range []struct {
		kind   string
		tokens int64
		policy provider.CompactionSettings
	}{
		{"codex", 42000, provider.CompactionSettings{CodexAutoCompactAt: 42000}},
		{"claude", 100000, provider.CompactionSettings{ClaudeAutoCompactWindow: 100000}},
		{"antigravity", 0, provider.CompactionSettings{}},
	} {
		a, err := s.beginCreation(ctx, tc.kind, tc.kind)
		check(t, err)
		check(t, s.finishCreation(ctx, a.ID, true, Observation{State: "signed_out"}))
		for _, bad := range []int64{-5, 1 << 53, 99999, 100000} {
			if bad > 0 && bad < 1<<53 && (tc.kind == "codex" || tc.kind == "claude" && bad >= 100000) {
				continue
			}
			if _, err := s.SetCompaction(ctx, a.ID, a.Revision, bad); !errors.Is(err, problem.Invalid) {
				t.Fatal("invalid policy accepted", tc.kind, bad, err)
			}
		}
		a, err = s.SetCompaction(ctx, a.ID, a.Revision, tc.tokens)
		check(t, err)
		if a.policy() != tc.policy {
			t.Fatal("wrong native policy", tc.kind, a.policy())
		}
	}
	s.Close()
	next, err := Open(ctx, s.db, s.log, filepath.Dir(s.dir), "")
	check(t, err)
	defer next.Close()
	var all []Account
	check(t, s.db.Read(ctx, func(tx *store.Tx) error { var err error; all, err = List(tx); return err }))
	if len(all) != 3 || all[0].Compaction != 42000 || all[1].Compaction != 100000 || all[2].Compaction != 0 {
		t.Fatal("policy lost after restart")
	}
	for _, a := range all {
		reset, err := next.SetCompaction(ctx, a.ID, a.Revision, 0)
		check(t, err)
		if reset.policy() != (provider.CompactionSettings{}) {
			t.Fatal("reset failed")
		}
	}
}

type claudeScript struct{ provider.Provider }

func (p claudeScript) Account(ctx context.Context) (provider.Account, error) {
	v, err := p.Provider.Account(ctx)
	v.Provider = "claude"
	return v, err
}

func TestCompactionOnNextLease(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	p := scripted.New(nil)
	s.providers["claude"] = func(ctx context.Context, profile provider.Profile) (provider.Provider, error) {
		runtime, err := p.Open(ctx, profile)
		return claudeScript{runtime}, err
	}
	a, err := s.Create(ctx, store.Request{Key: "one"}, "claude", "Test")
	check(t, err)
	choice := Choice{Account: a.ID, Model: scripted.Model}
	for i, tokens := range []int64{140000, 180000, 0} {
		a, err = s.SetCompaction(ctx, a.ID, a.Revision, tokens)
		check(t, err)
		check(t, s.WithSelection(ctx, owner, choice, Grants{a.ID: {scripted.Model: {}}}, func(ctx context.Context, l Sessions) error {
			var session provider.Session
			var err error
			if i == 0 {
				session, err = l.Create(ctx, provider.SessionConfig{ID: "one"})
			} else {
				session, err = l.Open(ctx, "one")
			}
			check(t, err)
			config, err := session.Config(ctx)
			check(t, err)
			if config.Compaction.ClaudeAutoCompactWindow != tokens {
				t.Fatal("ignored policy change")
			}
			return nil
		}))
	}
}
