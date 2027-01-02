package automations

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

type office struct {
	t *testing.T
	*Service
	people                 *team.Service
	loop                   *loop.Service
	manager, member, child team.Subject
}

func fixture(t *testing.T) *office {
	t.Helper()
	log := events.New()
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema, messages.Schema, places.Schema, machines.Schema, commands.Schema, Schema)
	l, err := loop.New(t.Context(), db, log, nil)
	must(t, err)
	ms := machines.New(db, log, nil, placestest.Config())
	o := &office{t: t, Service: New(db, log, messages.New(log, l), commands.New(db, ms), ms.Ready), people: team.New(log), loop: l}
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	a, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	must(t, err)
	must(t, db.Write(t.Context(), func(tx *store.Tx) error {
		choice := accounts.Choice{Account: a.ID, Model: "test-model"}
		member := func(name string) team.NewMember {
			m, err := ms.Attach(tx, id.New[id.Host]())
			must(t, err)
			return team.NewMember{Name: name, Machine: m, Choice: choice}
		}
		o.manager, err = o.people.CreateProject(tx, team.NewProject{Name: "Test", Timezone: "America/New_York", Manager: member(""), Grants: accounts.Grants{choice.Account: {choice.Model: {}}}})
		if err != nil {
			return err
		}
		o.member, err = o.people.CreateMember(tx, o.manager, member("Ada"))
		if err != nil {
			return err
		}
		o.child, err = o.people.CreateSubagent(tx, o.member, team.NewSubagent{Name: "helper"})
		return err
	}))
	return o
}

func (o *office) write(who team.Caller, fn func(Access) error) error {
	return o.db.Write(o.t.Context(), func(tx *store.Tx) error {
		a, err := o.Access(tx, who)
		if err != nil {
			return err
		}
		return fn(a)
	})
}

func (o *office) owner(fn func(Access) error) {
	o.t.Helper()
	must(o.t, o.write(team.Owner(o.manager.Project), fn))
}

func (o *office) archive(archived bool) {
	o.t.Helper()
	o.owner(func(a Access) error {
		if err := o.people.SetArchived(a.tx, o.member.Agent, archived); err != nil {
			return err
		}
		return o.SetArchived(a.tx, o.member.Member, archived)
	})
}

func TestAutomationAccess(t *testing.T) {
	o := fixture(t)
	var key id.Automation
	o.owner(func(a Access) error {
		d, err := a.Create(Create{Name: " test ", Action: Action{Bash: "exit 0"}, When: When{Cron: "0 12 * * *"}})
		if err != nil {
			return err
		}
		if d.Name != "test" || d.MemberID != o.manager.Member || d.When.Timezone != "America/New_York" || d.Overlap != "skip" {
			t.Fatal("wrong defaults")
		}
		key = d.ID
		updated, err := a.Update(key, Patch{When: &When{}, IfRevision: &d.Revision})
		if err != nil {
			return err
		}
		if updated.Revision != 2 || updated.Overlap != "skip" || !updated.NextAt.IsZero() {
			t.Fatal("trigger edit reset the policy")
		}
		if _, err = a.Update(key, Patch{Name: &d.Name, IfRevision: &d.Revision}); !errors.Is(err, ErrConflict) {
			t.Fatal("stale revision accepted")
		}
		return nil
	})
	must(t, o.write(team.Agent(o.member.Agent), func(a Access) error {
		if _, err := a.Get(key); !errors.Is(err, ErrMissing) {
			t.Fatal("peer read")
		}
		list, err := a.List(o.manager.Member)
		if len(list) > 0 || err != nil {
			t.Fatal("peer list")
		}
		return nil
	}))
	if err := o.write(team.Agent(o.manager.Agent), func(a Access) error {
		_, err := a.Create(Create{MemberID: o.member.Member, Name: "x", Action: Action{Wake: "x"}, When: When{Events: []events.Type{events.MemberIdle}, MemberID: o.manager.Member}})
		return err
	}); !errors.Is(err, ErrMissing) {
		t.Fatal("owner can't see this member's events")
	}
	o.archive(true)
	for _, who := range []team.Subject{o.child, o.member} {
		if err := o.write(team.Agent(who.Agent), func(Access) error { return nil }); !errors.Is(err, ErrMissing) {
			t.Fatal("inactive or child has access")
		}
	}
}

func TestAutomationGeneratedCredentials(t *testing.T) {
	o := fixture(t)
	o.owner(func(a Access) error {
		d, err := a.Create(Create{Name: "test", Action: Action{Wake: "x"}, When: When{Webhook: "bearer"}})
		if err != nil {
			return err
		}
		var cred []byte
		if err = a.tx.QueryRow("SELECT credential FROM triggers WHERE automation=?", d.ID).Scan(&cred); err != nil {
			return err
		}
		digest := sha256.Sum256([]byte(d.GeneratedSecret))
		if d.GeneratedSecret == "" || !bytes.Equal(cred, digest[:]) {
			t.Fatal("bearer not digested")
		}
		same, err := a.Update(d.ID, Patch{When: &d.When})
		if err != nil {
			return err
		}
		if same.GeneratedSecret != "" || same.Revision != d.Revision {
			t.Fatal("unchanged definition rotated or leaked a secret")
		}
		rotated, err := a.Update(d.ID, Patch{RotateSecret: true})
		if err != nil {
			return err
		}
		if rotated.GeneratedSecret == "" || rotated.GeneratedSecret == d.GeneratedSecret || rotated.WebhookPath != d.WebhookPath {
			t.Fatal("bad rotation")
		}
		secret := rand.Text()
		supplied, err := a.Update(d.ID, Patch{When: &When{Webhook: "github"}, WebhookSecret: &secret})
		if err != nil {
			return err
		}
		if supplied.GeneratedSecret != "" || supplied.WebhookPath == d.WebhookPath || !strings.HasPrefix(supplied.WebhookPath, WebhookPrefix) {
			t.Fatal("bad replacement")
		}
		for _, bad := range []string{strings.Repeat("a", 15), secret + " ", strings.Repeat("a", 4097)} {
			if _, err = a.Update(d.ID, Patch{WebhookSecret: &bad}); !errors.Is(err, ErrInvalid) {
				t.Fatal("bad credential accepted")
			}
		}
		_, err = a.Update(d.ID, Patch{When: &When{}})
		if err != nil {
			return err
		}
		var count int
		if err = a.tx.QueryRow("SELECT count(*) FROM triggers").Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Fatal("binding survived removal")
		}
		return nil
	})
}
