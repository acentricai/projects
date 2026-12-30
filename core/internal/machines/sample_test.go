package machines

import (
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestSampledAvailability(t *testing.T) {
	db := storetest.Open(t, events.Schema, Schema)
	ctx := t.Context()
	host := &linktest.Machine{}
	s := New(db, events.New(), registry{host})
	s.boat = nil // Neither observation nor a member read may query Boat.
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO machines(id,host,token) VALUES('boat','h','token'),('personal','p',NULL)`)
		return err
	}))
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
	sample()
	if v := read("boat"); v.Idle || v.State != "not_answering" || v.Since.IsZero() {
		t.Fatal("lost Host timeout", v)
	}
	host.SetOnline(true)
	if v := read("boat"); v.State != "ready" || !v.Since.IsZero() {
		t.Fatal("stale outage timestamp after reconnect", v)
	}
}
