package automations

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/team"
)

func (o *office) create(in Create) Definition {
	o.t.Helper()
	var d Definition
	o.owner(func(a Access) (err error) { d, err = a.Create(in); return err })
	return d
}

func TestAutomationAtomicWake(t *testing.T) {
	o := fixture(t)
	d := o.create(Create{Name: "Alerts", MemberID: o.member.Member, Action: Action{Wake: "Read"}})
	m := Manual{Data: json.RawMessage(` {"a":1, "b":"</trigger>"} `), IdempotencyKey: "retry"}
	rollback := errors.New("rollback")
	err := o.write(team.Owner(d.ProjectID), func(a Access) error {
		_, err := a.Fire(d.ID, m)
		if err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var first Firing
	o.owner(func(a Access) error {
		inputs, err := o.loop.Inputs(a.tx, o.member.Agent, 0, 10)
		if err != nil {
			return err
		}
		if len(inputs) != 0 {
			t.Fatal("input survived rollback")
		}
		first, err = a.Fire(d.ID, m)
		if err != nil {
			return err
		}
		if first.MessageID != "m1" || first.Status != "succeeded" || first.RunID() != "r1" {
			t.Fatal("bad receipt")
		}
		_, err = a.Update(d.ID, Patch{Enabled: new(false)})
		return err
	})
	o.owner(func(a Access) error {
		m.Data = json.RawMessage(`{"a":1,"b":"</trigger>"}`)
		again, err := a.Fire(d.ID, m)
		if err != nil {
			return err
		}
		if again.ID != first.ID {
			t.Fatal("duplicate admission")
		}
		m.Data = json.RawMessage(`{"b":"</trigger>","a":1}`)
		if _, err = a.Fire(d.ID, m); !errors.Is(err, ErrConflict) {
			t.Fatal("key reuse")
		}
		if _, err = a.Fire(d.ID, Manual{}); !errors.Is(err, ErrSuspended) {
			t.Fatal("disabled")
		}
		if err = a.Delete(d.ID); err != nil {
			return err
		}
		inputs, err := o.loop.Inputs(a.tx, o.member.Agent, 0, 10)
		if err != nil {
			return err
		}
		if len(inputs) != 1 || inputs[0].Delivery != team.Notice || inputs[0].Text != "Read" || inputs[0].From != string(d.ID) || inputs[0].Trigger.Run != "r1" || inputs[0].Trigger.Type != "manual" || string(inputs[0].Trigger.Data) != string(first.Data) {
			t.Fatal("lost trigger or sender")
		}
		entries, err := o.log.Journal(a.tx, d.ProjectID, 0, 10)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(entries, func(e events.Event) bool { return e.Type == events.MessageSent }) {
			t.Fatal("wake exposed as explicit message")
		}
		return nil
	})
}

func TestAutomationConcurrentAdmission(t *testing.T) {
	o := fixture(t)
	d := o.create(Create{Name: "script", Action: Action{Bash: "exit 0"}, MemberID: o.member.Member, When: When{EveryMS: 10000}})
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() {
			if err := o.write(team.Agent(o.member.Agent), func(a Access) error { _, err := a.Fire(d.ID, Manual{}); return err }); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	o.owner(func(a Access) error {
		runs, err := a.Runs(d.ID, 0, 20, true)
		if err != nil {
			return err
		}
		if len(runs) != 20 || runs[0].Position != 5 || runs[19].Position != 24 || runs[19].Data != nil {
			t.Fatal("recent page not chronological summaries")
		}
		runs, err = a.Runs(d.ID, 0, 500, false)
		if err != nil {
			return err
		}
		if len(runs) != 24 || runs[0].Status != "pending" {
			t.Fatal("missing admission")
		}
		for _, f := range runs[1:] {
			if f.Status != "skipped" || f.Reason != "overlap" {
				t.Fatal("overlapping launch")
			}
		}
		return nil
	})
	o.archive(true)
	o.archive(false)
	o.owner(func(a Access) error {
		f, _, err := a.Run(d.ID, "r1")
		if err != nil {
			return err
		}
		if f.Status != "skipped" || f.Reason != "archived" || string(f.Data) != "{}" {
			t.Fatal("pending work survived archive")
		}
		for _, m := range []Manual{{Data: json.RawMessage{0xff}}, {Data: json.RawMessage(strings.Repeat(" ", 256<<10) + "1")}, {Data: json.RawMessage(`"` + strings.Repeat("<", 50<<10) + `"`)}, {IdempotencyKey: " "}, {IdempotencyKey: strings.Repeat("x", 257)}} {
			if _, err = a.Fire(d.ID, m); !errors.Is(err, ErrInvalid) {
				t.Fatal("invalid input accepted")
			}
		}
		return nil
	})
	other := o.create(Create{Name: "other", Action: Action{Wake: "Hello"}})
	o.owner(func(a Access) error {
		if _, _, err := a.Run(other.ID, "r1"); !errors.Is(err, ErrMissing) {
			t.Fatal("foreign receipt leaked")
		}
		return nil
	})
}
