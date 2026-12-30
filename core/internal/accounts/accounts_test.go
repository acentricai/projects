package accounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// newAccounts returns a service with one account of the provider "test".
func newAccounts(t *testing.T, open Factory) (*Service, id.Account) {
	t.Helper()
	db := storetest.Open(t, events.Schema, Schema)
	s := New(db, events.New(), map[string]Factory{"test": open, "scripted": open})
	t.Cleanup(s.Close)
	return s, register(t, s, "test")
}

func register(t *testing.T, s *Service, kind string) id.Account {
	t.Helper()
	a, err := s.Register(t.Context(), kind, "Test", storetest.Dir(t))
	check(t, err)
	return a.ID
}

func write(t *testing.T, s *Service, fn func(*store.Tx) error) {
	t.Helper()
	check(t, s.db.Write(t.Context(), fn))
}

func TestRegister(t *testing.T) {
	s, first := newAccounts(t, func(context.Context, provider.Profile) (provider.Provider, error) { return nil, nil })
	home := storetest.Dir(t)
	a, err := s.Register(t.Context(), "test", " Second ", home)
	check(t, err)
	again, err := s.Register(t.Context(), "test", "Second", home)
	if err != nil || again != a || a.Name != "Second" {
		t.Fatal("not repeatable", a, again, err)
	}
	link := filepath.Join(storetest.Dir(t), "link")
	check(t, os.Symlink(home, link))
	if _, err := s.Register(t.Context(), "test", "Other", link); !errors.Is(err, problem.Conflict) {
		t.Fatal("one profile for two accounts", err)
	}
	open := storetest.Dir(t)
	check(t, os.Chmod(open, 0755))
	for _, bad := range [][3]string{{"none", "x", home}, {"test", " ", home}, {"test", "a\nb", home}, {"test", "x", "profile"}, {"test", "x", open}, {"test", "x", home + "/missing"}} {
		if _, err := s.Register(t.Context(), bad[0], bad[1], bad[2]); !errors.Is(err, problem.Invalid) {
			t.Error("accepted", bad, err)
		}
	}
	check(t, s.db.Read(t.Context(), func(tx *store.Tx) error {
		all, err := List(tx)
		if err != nil || len(all) != 2 || all[0].ID != first || all[1] != a {
			t.Error(all, err)
		}
		return nil
	}))
}
