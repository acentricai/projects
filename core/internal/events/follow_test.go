package events

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

func page(t *testing.T, db *store.DB, log *Log, scope Scope, f Filter) Page {
	t.Helper()
	p, err := log.Follow(t.Context(), db, func(*store.Tx) (Scope, error) { return scope, nil }, f, 0)
	check(t, err)
	return p
}

func TestEventScopesAndMessages(t *testing.T) {
	db, log := open(t)
	left := Scope{Project: "private-project", Member: "left"}
	all := Scope{Project: left.Project}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		for _, e := range []Event{
			{Project: left.Project, Member: left.Member, Type: MemberCreated, Data: json.RawMessage(`{"name":"Left","creator":"manager"}`)},
			{Project: left.Project, Member: left.Member, Type: MessageSent, Sender: "private-sender", Data: json.RawMessage(`{"id":"m1","from":"manager","to":"left"}`)},
			{Project: left.Project, Member: "right", Type: MemberArchived},
			{Project: "other", Member: "outside", Type: MemberWorking},
		} {
			if err := log.Record(tx, e); err != nil {
				return err
			}
		}
		return nil
	}))
	mine := page(t, db, log, left, Filter{Types: []Type{MessageSent}})
	if mine.Cursor != 2 || len(mine.Events) != 1 || mine.Events[0].Sender != "private-sender" {
		t.Fatal(mine)
	}
	data, err := json.Marshal(mine)
	check(t, err)
	if strings.Contains(string(data), "private") || !strings.Contains(string(data), `"id":"e2"`) {
		t.Fatal("wrong public envelope")
	}
	for _, f := range []Filter{{Member: "right"}, {Live: true}, {Types: []Type{MemberArchived}}} {
		if p := page(t, db, log, left, f); p.Cursor != 2 || len(p.Events) != 0 {
			t.Fatal("filter widened access", p)
		}
	}
	if p := page(t, db, log, all, Filter{Member: "left", Live: true}); p.Cursor != 3 || len(p.Events) != 0 {
		t.Fatal(p)
	}
	if p := page(t, db, log, all, Filter{After: 3, Types: []Type{MessageSent}}); p.Cursor != 3 || len(p.Events) != 0 {
		t.Fatal(p)
	}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		return log.Record(tx, Event{Project: left.Project, Member: left.Member, Type: MemberDeleted, Data: json.RawMessage(`{"name":"Left"}`)})
	}))
	if p := page(t, db, log, all, Filter{}); len(p.Events) != 4 || p.Cursor != 5 {
		t.Fatal(p)
	}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error { return log.DropProject(tx, left.Project) }))
	if p := page(t, db, log, all, Filter{}); len(p.Events) != 0 || p.Cursor != 0 {
		t.Fatal(p)
	}
	if p := page(t, db, log, Scope{Project: "other"}, Filter{}); len(p.Events) != 1 {
		t.Fatal("cross-project deletion")
	}
	if err := db.Write(t.Context(), func(tx *store.Tx) error {
		return log.Record(tx, Event{Project: "other", Member: "outside", Type: MessageSent, Data: json.RawMessage(`{"text":"private-body"}`)})
	}); err == nil {
		t.Fatal("accepted private message body")
	}
}

func TestEventSubscriptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, log := open(t)
		ctx := t.Context()
		scope := Scope{Project: "p"}
		var revoked atomic.Bool
		authorize := func(*store.Tx) (Scope, error) {
			if revoked.Load() {
				return Scope{}, problem.Denied
			}
			return scope, nil
		}
		type result struct {
			p   Page
			err error
		}
		read := func() <-chan result {
			ch := make(chan result, 1)
			go func() {
				p, err := log.Follow(ctx, db, authorize, Filter{Live: true, Limit: 1, Types: []Type{MemberArchived}}, 3*time.Second)
				ch <- result{p, err}
			}()
			synctest.Wait()
			return ch
		}
		first, second := read(), read()
		record := func(tx *store.Tx) error {
			return log.Record(tx, Event{Project: "p", Member: "m", Type: MemberArchived})
		}
		rollback := errors.New("rollback")
		if err := db.Write(ctx, func(tx *store.Tx) error { check(t, record(tx)); return rollback }); !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		if p := page(t, db, log, scope, Filter{Live: true}); p.Cursor != 0 {
			t.Fatal("rollback leaked")
		}
		check(t, db.Write(ctx, func(tx *store.Tx) error { return errors.Join(record(tx), record(tx)) }))
		synctest.Wait()
		for _, ch := range []<-chan result{first, second} {
			r := <-ch
			check(t, r.err)
			if len(r.p.Events) != 1 || r.p.Cursor != 1 {
				t.Fatal(r)
			}
		}
		// A revocation does not have to wake this log. The next check is bounded.
		waiting := read()
		revoked.Store(true)
		start := time.Now()
		if r := <-waiting; !errors.Is(r.err, problem.Denied) || time.Since(start) > 200*time.Millisecond {
			t.Fatal("missed revocation", r)
		}
		revoked.Store(false)
		child, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
		defer cancel()
		if _, err := log.Follow(child, db, authorize, Filter{Live: true}, time.Second); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	})
}

func TestJournalRestart(t *testing.T) {
	dir := storetest.Dir(t)
	ctx := t.Context()
	db, err := store.Open(ctx, dir, Schema)
	check(t, err)
	log := New()
	scope := Scope{Project: "p"}
	record := func(tx *store.Tx) error {
		return log.Record(tx, Event{Project: "p", Member: "m", Type: MemberArchived})
	}
	check(t, db.Write(ctx, func(tx *store.Tx) error { return errors.Join(record(tx), record(tx)) }))
	first := page(t, db, log, scope, Filter{Limit: 1})
	check(t, db.Close())
	db, err = store.Open(ctx, dir, Schema)
	check(t, err)
	defer db.Close()
	log = New()
	check(t, db.Write(ctx, record))
	if replay := page(t, db, log, scope, Filter{Limit: 1}); !reflect.DeepEqual(replay, first) {
		t.Fatal("same cursor changed after restart")
	}
	if rest := page(t, db, log, scope, Filter{After: first.Cursor}); len(rest.Events) != 2 || rest.Events[0].Number != 2 || rest.Events[1].Number != 3 || rest.Cursor != 3 {
		t.Fatal("gap or replay", rest)
	}
}

func TestEventFilter(t *testing.T) {
	db, log := open(t)
	scope := Scope{Project: "p"}
	read := func(f Filter, d time.Duration) error {
		_, err := log.Follow(t.Context(), db, func(*store.Tx) (Scope, error) { return scope, nil }, f, d)
		return err
	}
	for _, f := range []Filter{{After: -1}, {After: 1, Live: true}, {Live: true, Recent: true}, {Recent: true, After: 1}, {Limit: -1}, {Limit: 501}, {Types: []Type{MemberIdle, "private"}}} {
		if !errors.Is(read(f, 0), ErrInvalid) {
			t.Fatal(f)
		}
	}
	if !errors.Is(read(Filter{Recent: true}, time.Second), ErrInvalid) || !errors.Is(read(Filter{}, -1), ErrInvalid) || !errors.Is(read(Filter{}, 31*time.Second), ErrInvalid) {
		t.Fatal("accepted invalid wait")
	}
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		for i := range 23 {
			kind := MemberWorking
			if i%2 != 0 {
				kind = MemberIdle
			}
			if err := log.Record(tx, Event{Project: "p", Member: "m", Type: kind}); err != nil {
				return err
			}
		}
		return nil
	}))
	p := page(t, db, log, scope, Filter{Recent: true, Limit: 3, Types: []Type{MemberIdle}})
	var ids []int64
	for _, e := range p.Events {
		ids = append(ids, e.Number)
	}
	if !slices.Equal(ids, []int64{18, 20, 22}) || p.Cursor != 22 {
		t.Fatal(p)
	}
	if q := page(t, db, log, scope, Filter{After: p.Cursor, Types: []Type{MemberIdle}}); len(q.Events) != 0 || q.Cursor != 23 {
		t.Fatal(q)
	}
}
