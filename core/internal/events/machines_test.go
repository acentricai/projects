package events

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/core/internal/store"
)

func TestEventMachineSignals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db, log := open(t)
		scope := Scope{Project: "p"}
		provision := func(reason string) {
			check(t, db.Write(t.Context(), func(tx *store.Tx) error { return log.SetOutage(tx, "p", "m", reason) }))
		}
		provision("setup")
		provision("")
		if p := page(t, db, log, scope, Filter{}); p.Cursor != 0 {
			t.Fatal("first setup produced an outage", p)
		}
		provision("provisioning")
		provision("provisioning")
		provision("")
		sample := func(steps ...MachineSample) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			n := 0
			go log.ObserveMachines(ctx, db, func(*store.Tx) ([]MachineSample, error) {
				s := steps[n]
				n++
				s.Project, s.Member = "p", "m"
				return []MachineSample{s}, nil
			})
			synctest.Wait()
			time.Sleep(time.Duration(len(steps)) * time.Second)
			synctest.Wait()
			cancel()
			synctest.Wait()
			if n != len(steps) {
				t.Fatal(n)
			}
		}
		offline := MachineSample{Machine: "personal", Existing: true}
		sleep := MachineSample{Machine: "managed"}
		power := MachineSample{Machine: "managed", PowerProblem: true, Problem: "other"}
		ready := MachineSample{Machine: "managed", Ready: true}
		sample(offline, ready, sleep, sleep, power, offline, offline, offline)
		// The outage persists across a monitor restart. Sleep does not close it.
		sample(offline, offline, sleep, ready, power, power, ready)
		p := page(t, db, log, scope, Filter{})
		if len(p.Events) != 6 {
			t.Fatal(p)
		}
		for i, reason := range []string{"provisioning", "offline", "power"} {
			down, up := p.Events[2*i], p.Events[2*i+1]
			if down.Type != MachineUnavailable || !strings.Contains(string(down.Data), reason) || up.Type != MachineRecovered {
				t.Fatal(down, up)
			}
		}
	})
}

func TestEventActivityAndRecovery(t *testing.T) {
	db, log := open(t)
	ctx := t.Context()
	work := func(source string, active bool) {
		check(t, db.Write(ctx, func(tx *store.Tx) error { return log.SetWork(tx, "p", "m", source, active) }))
	}
	work("loop:a", true)
	work("automation:watch", true)
	log = New()
	work("loop:a", false)
	work("automation:watch", false)
	work("automation:watch", false)
	work("command:never-started", false)
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		for _, reset := range []time.Time{time.Time{}, time.Unix(0, 0), time.Unix(10, 55)} {
			if err := log.LimitReached(tx, "p", "m", "a", "model", "usage", reset); err != nil {
				return err
			}
		}
		return nil
	}))
	p := page(t, db, log, Scope{Project: "p"}, Filter{})
	if len(p.Events) != 5 || p.Events[0].Type != MemberWorking || p.Events[0].Automation || p.Events[1].Type != MemberIdle || !p.Events[1].Automation {
		t.Fatal(p)
	}
	data, err := json.Marshal(p)
	check(t, err)
	if strings.Contains(string(data), "automation") || strings.Count(string(data), "resets_at") != 1 || !strings.Contains(string(data), `"resets_at":"1970-01-01T00:00:10Z"`) {
		t.Fatal(string(data))
	}
}
