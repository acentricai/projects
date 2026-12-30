package automations

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

func (o *office) history(d Definition) (runs []Firing) {
	o.t.Helper()
	o.owner(func(a Access) (err error) { runs, err = a.Runs(d.ID, 0, 500, false); return err })
	return runs
}

func TestAutomationSchedulesAcrossDowntime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := fixture(t)
		start := now()
		add := func(w When) Definition { return o.create(Create{Name: "test", Action: Action{Wake: "x"}, When: w}) }
		timer := add(When{AfterMS: 1})
		interval := add(When{EveryMS: 2000})
		cron := add(When{Cron: "* * * * *"})
		suspended := add(When{AfterMS: 1})
		o.owner(func(a Access) error { _, err := a.Update(suspended.ID, Patch{Enabled: new(false)}); return err })
		time.Sleep(185 * time.Second)
		o.owner(func(a Access) error {
			d, err := a.Update(suspended.ID, Patch{Enabled: new(true)})
			if !d.NextAt.IsZero() {
				t.Fatal("expired timer revived")
			}
			return err
		})
		// The first attempt rolls back after writing a receipt.
		rollback := errors.New("rollback")
		err := o.db.Write(t.Context(), func(tx *store.Tx) error {
			if err := o.process(tx, candidate{timer.ProjectID, timer.ID}); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatal(err)
		}
		for range 2 {
			must(t, o.poll(t.Context()))
		}
		for _, d := range []Definition{timer, interval, cron} {
			runs := o.history(d)
			if len(runs) != 1 {
				t.Fatalf("got %d %s firings", len(runs), d.Name)
			}
			o.owner(func(a Access) error {
				f, _, err := a.Run(d.ID, runs[0].RunID())
				if err != nil {
					return err
				}
				var data struct {
					At time.Time `json:"scheduled_at"`
				}
				if err = json.Unmarshal(f.Data, &data); err != nil {
					return err
				}
				if data.At != d.NextAt {
					t.Fatal("missed first occurrence")
				}
				current, err := a.Get(d.ID)
				if err != nil {
					return err
				}
				want := map[string]time.Time{"timer": {}, "interval": start.Add(186 * time.Second), "cron": start.Add(240 * time.Second)}[f.Trigger]
				if current.NextAt != want {
					t.Fatalf("%s: %v, want %v", f.Trigger, current.NextAt, want)
				}
				return nil
			})
		}
		if len(o.history(suspended)) != 0 {
			t.Fatal("expired one-shot fired")
		}
	})
}

func TestAutomationEventReplay(t *testing.T) {
	o := fixture(t)
	record := func(n int) {
		o.owner(func(a Access) error {
			for range n {
				if err := o.log.Record(a.tx, events.Event{Project: o.member.Project, Member: o.member.Member, Type: events.MemberFailed}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	record(3)
	d := o.create(Create{Name: "Events", Action: Action{Wake: "check"}, MemberID: o.member.Member, When: When{Events: []events.Type{events.MemberFailed, events.MemberIdle}, MemberID: "self"}})
	record(35)
	o.owner(func(a Access) error {
		updated, err := a.Update(d.ID, Patch{When: &When{Events: []events.Type{events.MemberIdle, events.MemberFailed, events.MemberFailed}, MemberID: d.MemberID}})
		if err != nil {
			return err
		}
		if updated.Revision != d.Revision || updated.cursor != d.cursor {
			t.Fatal("equivalent events changed progress")
		}
		return nil
	})
	rollback := errors.New("rollback")
	err := o.db.Write(t.Context(), func(tx *store.Tx) error {
		if err := o.process(tx, candidate{d.ProjectID, d.ID}); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if len(o.history(d)) != 0 {
		t.Fatal("receipt survived rollback")
	}
	must(t, o.poll(t.Context()))
	if len(o.history(d)) != 32 {
		t.Fatal("wrong batch size")
	}
	must(t, o.poll(t.Context()))
	if len(o.history(d)) != 35 {
		t.Fatal("lost or repeated events")
	}
	o.archive(true)
	record(1)
	o.archive(false)
	must(t, o.poll(t.Context()))
	if len(o.history(d)) != 35 {
		t.Fatal("archive gap replayed")
	}
}

func TestAutomationEventScopeAndFeedback(t *testing.T) {
	o := fixture(t)
	add := func(action Action) Definition {
		return o.create(Create{Name: "Feedback", Action: action, MemberID: o.member.Member, When: When{Events: []events.Type{events.MessageSent, events.MemberWorking}}})
	}
	wake, script := add(Action{Wake: "hey"}), add(Action{Bash: "exit 0"})
	must(t, o.write(team.Agent(o.manager.Agent), func(a Access) error {
		for _, event := range []events.Event{
			{Member: o.manager.Member, Type: events.MessageSent},
			{Member: o.member.Member, Type: events.MessageSent, Sender: o.member.Agent},
			{Member: o.member.Member, Type: events.MessageSent, Sender: o.manager.Agent},
			{Member: o.member.Member, Type: events.MemberWorking},
			{Member: o.member.Member, Type: events.MemberWorking, Automation: true},
		} {
			event.Project = o.member.Project
			if err := o.log.Record(a.tx, event); err != nil {
				return err
			}
		}
		return nil
	}))
	must(t, o.poll(t.Context()))
	if len(o.history(wake)) != 1 || len(o.history(script)) != 2 {
		t.Fatal("scope or feedback")
	}
	o.owner(func(a Access) error {
		d, err := a.Get(script.ID)
		all, e := o.log.Journal(a.tx, o.member.Project, 0, 100)
		if e != nil || d.cursor != all[len(all)-1].Number {
			t.Fatal("ignored work did not advance cursor")
		}
		return err
	})
}

func TestAutomationScheduleWakesOnDeadlineAndEvents(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := fixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			o.Run(ctx)
		}()
		synctest.Wait()

		// Idle with no automations stays silent cleanly.
		time.Sleep(5 * time.Second)
		synctest.Wait()

		// Create a timer due in 3s: Run wakes via s.sched and fires at the deadline.
		due := now().Add(3 * time.Second)
		timer := o.create(Create{Name: "Timer", Action: Action{Wake: "ding"}, When: When{At: due}})
		synctest.Wait()
		if len(o.history(timer)) != 0 {
			t.Fatal("timer fired early")
		}
		time.Sleep(3 * time.Second)
		synctest.Wait()
		if len(o.history(timer)) != 1 {
			t.Fatalf("timer did not fire on deadline: got %d", len(o.history(timer)))
		}

		// Event automation: non-matching events skip cursor writes (< batch), matching event fires immediately.
		failed := o.create(Create{Name: "Failures", Action: Action{Wake: "fix"}, MemberID: o.member.Member, When: When{Events: []events.Type{events.MemberFailed}}})
		startCursor := failed.cursor
		synctest.Wait()

		o.owner(func(a Access) error {
			for range 5 {
				if err := o.log.Record(a.tx, events.Event{Project: o.member.Project, Member: o.member.Member, Type: events.MessageSent}); err != nil {
					return err
				}
			}
			return nil
		})
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		if len(o.history(failed)) != 0 {
			t.Fatal("non-matching events fired automation")
		}
		o.owner(func(a Access) error {
			cur, err := a.Get(failed.ID)
			if err != nil {
				return err
			}
			if cur.cursor != startCursor {
				t.Fatalf("non-matching events needlessly wrote cursor: %d -> %d", startCursor, cur.cursor)
			}
			return nil
		})

		// Matching event wakes schedule via NextJournal and fires immediately.
		o.owner(func(a Access) error {
			return o.log.Record(a.tx, events.Event{Project: o.member.Project, Member: o.member.Member, Type: events.MemberFailed})
		})
		synctest.Wait()
		if len(o.history(failed)) != 1 {
			t.Fatalf("matching event did not wake and fire immediately: got %d", len(o.history(failed)))
		}

		cancel()
		synctest.Wait()
		<-done
	})
}

func TestAutomationScheduleFiresAfterClockJump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		o := fixture(t)
		var jump atomic.Int64
		var ticks atomic.Int64
		o.clock = func() time.Time {
			ticks.Add(1)
			return time.Now().Add(time.Duration(jump.Load()))
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		go func() {
			defer close(done)
			o.Run(ctx)
		}()
		synctest.Wait()

		// Schedule a timer due in 1 hour.
		d := o.create(Create{Name: "due", Action: Action{Wake: "x"}, When: When{AfterMS: time.Hour.Milliseconds()}})
		synctest.Wait()

		// Advance monotonic time by 1 second: still not due.
		time.Sleep(time.Second)
		synctest.Wait()
		if len(o.history(d)) != 0 {
			t.Fatal("timer fired before jump")
		}

		// Jump only the wall clock forward by 2 hours (simulating suspend/resume,
		// where Go monotonic timers do not advance).
		jump.Store(int64(2 * time.Hour))

		// Within the 30-second cap, schedule wakes, re-checks the clock and fires.
		time.Sleep(maxTimerSleep)
		synctest.Wait()
		if len(o.history(d)) != 1 {
			t.Fatalf("timer did not fire within %v after clock jump: got %d", maxTimerSleep, len(o.history(d)))
		}

		// Once no timer is pending, schedule must stay completely idle (no polling).
		ticks.Store(0)
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		if got := ticks.Load(); got != 0 {
			t.Fatalf("polled %d times with no pending timer", got)
		}

		cancel()
		synctest.Wait()
		<-done
	})
}
