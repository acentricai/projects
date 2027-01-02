package machines

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/linktest"
)

func addSampleMachines(t *testing.T, s *Service) {
	t.Helper()
	// Neither observation nor a member read may query the place.
	place := s.usePlace(t, struct{ places.Service }{})
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO machines(id,host,token,place) VALUES('boat','h','token',?)`, place); err != nil {
			return err
		}
		return s.AttachAt(tx, "personal", "p")
	}))
}

func TestSampledAvailability(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx := t.Context()
	host := &linktest.Machine{}
	s := New(db, events.New(), registry{host}, placestest.Config())
	addSampleMachines(t, s)
	sample := func() {
		t.Helper()
		check(t, db.Write(ctx, func(tx *store.Tx) error {
			v, _, err := s.Sample(tx, "boat")
			if err != nil {
				return err
			}
			s.ObserveHealth(tx, []events.MachineSample{v})
			return nil
		}))
	}
	read := func(m id.Machine) (v Health) {
		t.Helper()
		check(t, db.Read(ctx, func(tx *store.Tx) error { var err error; v, err = s.Health(tx, m); return err }))
		return v
	}
	sample()
	if v := read("boat"); v.State != "ready" || !v.Since.IsZero() {
		t.Fatal(v)
	}
	host.SetOnline(false)
	start := time.Now()
	sample()
	idle := read("boat")
	if idle.State != "offline" || !idle.Idle || idle.Since.Before(start) || idle.Since.After(time.Now()) || read("personal").Idle {
		t.Fatal(idle)
	}
	sample()
	if v := read("boat"); v.Since != idle.Since {
		t.Fatal("timestamp drift", v)
	}
	s.leases["boat"] = 1
	if v := read("boat"); v.Idle || !v.Since.IsZero() {
		t.Fatal("stale idle reading while waking", v)
	}
	delete(s.leases, "boat")
	s.hosts = sleepingRegistry{registry{host}}
	status := func(m id.Machine, want string) {
		t.Helper()
		st, err := s.Status(ctx, m)
		check(t, err)
		if st.Problem != want {
			t.Fatalf("%s: got problem %q, want %q", m, st.Problem, want)
		}
	}
	status("boat", "")
	status("personal", "host_timeout")
	sample()
	if v := read("boat"); !v.Idle || v.State != "offline" || v.Reason != "" {
		t.Fatal("sleep incorrectly reported as a fault", v)
	}
	if v := read("personal"); v.State != "not_answering" {
		t.Fatal("personal timeout hidden", v)
	}
	s.leases["boat"] = 1
	if v := read("boat"); v.Idle || v.State != "not_answering" {
		t.Fatal("active timeout hidden", v)
	}
	status("boat", "host_timeout")
	s.wakes["boat"] = wakeAttempt{}
	status("boat", "")
	delete(s.leases, "boat")
	s.wakes["boat"] = wakeAttempt{failed: true}
	status("boat", "host_timeout")
	delete(s.wakes, "boat")
	s.powerProblems["boat"] = true
	status("boat", "host_timeout")
	delete(s.powerProblems, "boat")
	host.SetOnline(true)
	if v := read("boat"); v.State != "ready" || !v.Since.IsZero() {
		t.Fatal("stale outage timestamp after reconnect", v)
	}
}

type versionRegistry struct {
	registry
	status hosts.Status
}

func (r versionRegistry) Status(id.Host) (hosts.Status, error) { return r.status, nil }
func TestUpdateAdvice(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx := t.Context()
	r := &versionRegistry{registry: registry{&linktest.Machine{}}}
	s := New(db, events.New(), r, placestest.Config())
	s.bundled = "v1.10.0"
	addSampleMachines(t, s)
	expect := func(m id.Machine, state string) {
		t.Helper()
		check(t, db.Read(ctx, func(tx *store.Tx) error {
			h, err := s.Health(tx, m)
			if err != nil {
				return err
			}
			if h.State != state || state == "update_needed" && h.Reason == "" {
				t.Fatalf("want %s, got %+v", state, h)
			}
			return nil
		}))
	}
	r.status.Version = "v1.9.9"
	expect("personal", "update_needed")
	expect("boat", "ready")
	r.status.Version = "v1.11.0"
	expect("personal", "ready")
	r.status = hosts.Status{Problem: hosts.Outdated}
	expect("personal", "update_needed")
	expect("boat", "update_needed")
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET updating=1,update_target=? WHERE id='boat'`, s.bundled)
		return err
	}))
	expect("boat", "updating")
}

func addBatchMachines(t *testing.T, s *Service) {
	t.Helper()
	place := s.usePlace(t, struct{ places.Service }{})
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(id,state,host,token,place) VALUES
			('ready','attached','h1','tok1',?1),
			('starting','provisioning',NULL,'tok2',?1),
			('restarting','restarting','h3','tok3',?1),
			('removing','removing','h4','tok4',?1)`, place)
		return err
	}))
}

func TestHealthsBatch(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx := t.Context()
	host := &linktest.Machine{}
	s := New(db, events.New(), registry{host}, placestest.Config())
	addBatchMachines(t, s)
	check(t, db.Read(ctx, func(tx *store.Tx) error {
		empty, err := s.Healths(tx, nil)
		if err != nil || len(empty) != 0 {
			t.Fatalf("empty Healths: %v %v", empty, err)
		}
		ids := []id.Machine{"ready", "starting", "restarting", "removing", "missing", "ready"}
		got, err := s.Healths(tx, ids)
		if err != nil {
			return err
		}
		if len(got) != 3 {
			t.Fatalf("got %d entries, want 3: %+v", len(got), got)
		}
		for _, m := range []id.Machine{"ready", "starting", "restarting"} {
			want, err := s.Health(tx, m)
			if err != nil || got[m] != want {
				t.Fatalf("machine %s: got %+v, want %+v (err=%v)", m, got[m], want, err)
			}
		}
		if _, ok := got["removing"]; ok {
			t.Fatal("removing machine included")
		}
		if _, ok := got["missing"]; ok {
			t.Fatal("missing machine included")
		}
		return nil
	}))
}

func TestSamplesBatchAndRecordHealth(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, Schema)
	ctx := t.Context()
	host := &linktest.Machine{}
	s := New(db, events.New(), registry{host}, placestest.Config())
	addBatchMachines(t, s)
	var batched map[id.Machine]events.MachineSample
	check(t, db.Read(ctx, func(tx *store.Tx) error {
		var err error
		batched, err = s.Samples(tx, []id.Machine{"ready", "starting", "restarting", "removing", "missing", "ready"})
		if err != nil {
			return err
		}
		if len(batched) != 2 {
			t.Fatalf("got %d samples, want 2: %+v", len(batched), batched)
		}
		for _, m := range []id.Machine{"ready", "restarting"} {
			want, ok, err := s.Sample(tx, m)
			if err != nil || !ok || batched[m] != want {
				t.Fatalf("machine %s: got %+v, want %+v (ok=%v err=%v)", m, batched[m], want, ok, err)
			}
		}
		return nil
	}))
	s.RecordHealth([]events.MachineSample{batched["ready"]})
	first := s.observed["ready"]
	if first.State != "ready" || !first.Since.IsZero() {
		t.Fatalf("unexpected first RecordHealth: %+v", first)
	}
	// Unchanged steady sample keeps observed map untouched.
	s.RecordHealth([]events.MachineSample{batched["ready"]})
	if s.observed["ready"] != first {
		t.Fatalf("steady RecordHealth drifted: %+v", s.observed["ready"])
	}
	// State transition sets Since timestamp.
	off := batched["ready"]
	off.Ready = false
	off.Idle = true
	s.RecordHealth([]events.MachineSample{off})
	second := s.observed["ready"]
	if second.State != "offline" || !second.Idle || second.Since.IsZero() {
		t.Fatalf("transition RecordHealth failed: %+v", second)
	}
}
