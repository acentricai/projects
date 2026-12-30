package accounts

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func tokens(n int64) *int64 { return &n }

func by(member id.Member) Owner { return Owner{Project: "pr-1", Member: member, Agent: "ag-1"} }

func turn(a id.Account, session string, run id.Run) Operation {
	return Operation{Choice: Choice{Account: a, Model: "test", Reasoning: "low"}, Session: session, Run: run}
}

func usageOf(t *testing.T, s *Service, member id.Member) (all Totals, shares []Share) {
	t.Helper()
	check(t, s.db.Read(t.Context(), func(tx *store.Tx) (err error) { all, shares, err = MemberUsage(tx, member); return err }))
	return all, shares
}

func TestUsageSwitches(t *testing.T) {
	dir := storetest.Dir(t)
	db, err := store.Open(t.Context(), dir, events.Schema, Schema)
	check(t, err)
	s := New(db, events.New(), map[string]Factory{"test": func(context.Context, provider.Profile) (provider.Provider, error) { return nil, nil }})
	a, b := register(t, s, "test"), register(t, s, "test")
	record := func(o Owner, op Operation, u *provider.Usage) {
		t.Helper()
		write(t, s, func(tx *store.Tx) error { return errors.Join(BeginUsage(tx, o, op), FinishUsage(tx, op, u)) })
	}
	first := turn(a, "one", "r")
	u := &provider.Usage{InputTokens: tokens(40), CachedInputTokens: tokens(12), CacheWriteTokens: tokens(7), OutputTokens: tokens(5)}
	record(by("member"), first, u)
	// The same session and run names on another account, then the session of a
	// subagent on the first one.
	record(by("member"), turn(b, "one", "r"), &provider.Usage{InputTokens: tokens(60), CachedInputTokens: tokens(0), OutputTokens: tokens(6)})
	child := by("member")
	child.Agent = "ag-child"
	record(child, turn(a, "child", "r"), nil)
	record(by("unrelated"), turn(a, "three", "r"), u)
	s.Close()
	check(t, db.Close())
	db, err = store.Open(t.Context(), dir, events.Schema, Schema)
	check(t, err)
	defer db.Close()
	s.db = db

	write(t, s, func(tx *store.Tx) error {
		if err := FinishUsage(tx, first, u); err != nil {
			t.Error("not repeatable", err)
		}
		if err := DiscardUsage(tx, first); err != nil {
			t.Error(err)
		}
		changed := *u
		changed.CacheWriteTokens = nil
		if err := FinishUsage(tx, first, &changed); !errors.Is(err, errUsage) {
			t.Error("accepted different numbers", err)
		}
		level, model := first, first
		level.Choice.Reasoning, model.Choice.Model = "high", "other"
		for _, op := range []Operation{level, model} {
			if err := FinishUsage(tx, op, u); !errors.Is(err, errUsage) {
				t.Error("accepted the same numbers for another choice", err)
			}
		}
		if err := BeginUsage(tx, by("member"), first); !errors.Is(err, ErrRecorded) {
			t.Error("ran a turn twice", err)
		}
		other := first
		other.Run, other.Choice.Model = "next", "other"
		if err := BeginUsage(tx, by("member"), other); !errors.Is(err, errOwner) {
			t.Error("a session changed its model", err)
		}
		if err := BeginUsage(tx, by("new"), turn(a, "one", "next")); !errors.Is(err, errOwner) {
			t.Error("a session changed its owner", err)
		}
		return nil
	})
	all, shares := usageOf(t, s, "member")
	if all.Runs != 3 || all.Pending != 0 || *all.InputTokens != 100 || *all.CachedInputTokens != 12 || *all.CacheWriteTokens != 7 || *all.OutputTokens != 11 {
		t.Error("wrong totals of a member", all)
	}
	if m := all.Missing; m.Input != 1 || m.Cached != 1 || m.Writes != 2 || m.Output != 1 {
		t.Error("wrong number of missing values", m)
	}
	if len(shares) != 3 || shares[0].Provider != "test" || shares[0].Model != "test" {
		t.Error("wrong shares", shares)
	}
	check(t, db.Read(t.Context(), func(tx *store.Tx) error {
		one, err := AccountUsage(tx, a)
		if err != nil || one.Runs != 3 || *one.InputTokens != 80 || *one.CacheWriteTokens != 14 {
			t.Error("wrong totals of an account", one, err)
		}
		one, err = SessionUsage(tx, b, "one")
		if err != nil || one.Runs != 1 || *one.InputTokens != 60 || *one.CachedInputTokens != 0 || one.CacheWriteTokens != nil || one.Missing.Writes != 1 {
			t.Error("missing became zero", one, err)
		}
		return nil
	}))
	if all, shares := usageOf(t, s, "unseen"); all != (Totals{}) || shares != nil {
		t.Error("invented usage", all)
	}
}

func TestUsageConcurrentReceipts(t *testing.T) {
	s, a := newAccounts(t, func(context.Context, provider.Profile) (provider.Provider, error) { return nil, nil })
	const sessions = 10
	var wg sync.WaitGroup
	for i := range sessions {
		wg.Go(func() {
			op := turn(a, fmt.Sprint(i), "first")
			if err := s.db.Write(t.Context(), func(tx *store.Tx) error { return BeginUsage(tx, by("t"), op) }); err != nil {
				t.Error(err)
			}
			if err := s.db.Write(t.Context(), func(tx *store.Tx) error { return BeginUsage(tx, by("t"), turn(a, fmt.Sprint(i), "second")) }); !errors.Is(err, ErrPending) {
				t.Error("started a turn before the last one was settled", err)
			}
			for range 3 {
				wg.Go(func() {
					if err := s.db.Write(t.Context(), func(tx *store.Tx) error {
						return FinishUsage(tx, op, &provider.Usage{OutputTokens: tokens(3)})
					}); err != nil {
						t.Error(err)
					}
				})
			}
		})
	}
	wg.Wait()
	if all, _ := usageOf(t, s, "t"); all.Runs != sessions || all.Pending != 0 || *all.OutputTokens != 3*sessions {
		t.Fatal("counted more than once", all)
	}
}

func TestUsageInvalid(t *testing.T) {
	s, a := newAccounts(t, func(context.Context, provider.Profile) (provider.Provider, error) { return nil, nil })
	write(t, s, func(tx *store.Tx) error {
		for _, op := range []Operation{turn("", "s", "r"), turn(a, " ", "r"), turn(a, "s", "")} {
			if err := BeginUsage(tx, by("t"), op); !errors.Is(err, problem.Invalid) {
				t.Error("accepted", op, err)
			}
		}
		if err := BeginUsage(tx, Owner{}, turn(a, "s", "r")); !errors.Is(err, problem.Invalid) {
			t.Error("no owner", err)
		}
		if err := BeginUsage(tx, by("t"), turn("a-unknown", "s", "r")); !errors.Is(err, ErrMissing) {
			t.Error(err)
		}
		if err := FinishUsage(tx, turn(a, "s", "never began"), nil); !errors.Is(err, errUsage) {
			t.Error(err)
		}
		for _, run := range []id.Run{"one", "two"} {
			op := turn(a, "s", run)
			check(t, BeginUsage(tx, by("t"), op))
			if err := FinishUsage(tx, op, &provider.Usage{CacheWriteTokens: tokens(-1)}); !errors.Is(err, problem.Invalid) {
				t.Error("negative usage", err)
			}
			check(t, FinishUsage(tx, op, &provider.Usage{InputTokens: tokens(math.MaxInt64)}))
		}
		if _, _, err := MemberUsage(tx, "t"); err == nil {
			t.Error("an overflow went unnoticed")
		}
		return nil
	})
}
