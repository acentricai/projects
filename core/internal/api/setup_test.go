package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json/v2"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/linktest"
)

// together holds each check of a model until two run. Both requests then have
// found no receipt, and neither has written one.
type together struct {
	provider.Provider
	both *sync.WaitGroup
}

func (p together) ValidateSettings(ctx context.Context, model string, x provider.Settings) error {
	p.both.Done()
	p.both.Wait()
	return p.Provider.ValidateSettings(ctx, model, x)
}

// Two tabs finish setup at the same moment. There is one project on one Machine,
// whether they chose the same or not.
func TestFirstProjectTwice(t *testing.T) {
	for name, same := range map[string]bool{"same choice": true, "different Machines": false} {
		t.Run(name, func(t *testing.T) {
			db := storetest.Open(t, events.Schema, accounts.Schema, github.Schema, hosts.Schema, places.Schema, machines.Schema, team.Schema)
			log := events.New()
			var both sync.WaitGroup
			both.Add(2)
			model := scripted.New(func(*scripted.Turn) {})
			ac := accounts.New(db, log, map[string]accounts.Factory{scripted.Model: func(ctx context.Context, profile provider.Profile) (provider.Provider, error) {
				p, err := model.Open(ctx, profile)
				return together{p, &both}, err
			}})
			t.Cleanup(ac.Close)
			links, err := hosts.New(db, storetest.Dir(t))
			check(t, err)
			ms := machines.New(db, log, commandRegistry{&linktest.Machine{}}, placestest.Config())

			handlers := Setup(db, log, ac, ms)
			for pattern, h := range Projects(db, log, ac, ms, team.New(log)) {
				handlers[pattern] = h
			}
			var routes []api.Route
			for _, r := range api.Routes {
				if handlers[r.Pattern()] != nil {
					routes = append(routes, r)
				}
			}
			server, err := build(routes, handlers)
			check(t, err)
			client, _ := start(t, server)
			setup := func() (out api.Setup) {
				t.Helper()
				res, err := client.Get("http://core/v1/setup")
				check(t, err)
				defer res.Body.Close()
				if res.StatusCode != http.StatusOK {
					t.Fatal(res.Status)
				}
				if res.Header.Get(api.ChangeHeader) == "" {
					t.Fatalf("GET /v1/setup missing %s header", api.ChangeHeader)
				}
				check(t, json.UnmarshalRead(res.Body, &out))
				return out
			}
			if got := setup(); got != (api.Setup{}) {
				t.Fatal("a new installation has", got)
			}

			account, err := ac.Register(t.Context(), scripted.Model, "Test", storetest.Dir(t))
			check(t, err)
			var free []id.Machine
			check(t, db.Write(t.Context(), func(tx *store.Tx) error {
				for range 2 {
					key, _, err := ed25519.GenerateKey(nil)
					if err != nil {
						return err
					}
					h, err := links.Register(tx, key)
					if err != nil {
						return err
					}
					m, err := ms.Attach(tx, h)
					if err != nil {
						return err
					}
					free = append(free, m)
				}
				return nil
			}))
			if got := setup(); got != (api.Setup{Accounts: true}) {
				t.Fatal("before the first project", got)
			}

			type answer struct {
				status  int
				project api.Project
				err     error
			}
			answers := make(chan answer, 2)
			for i := range 2 {
				m := free[0]
				if !same {
					m = free[i]
				}
				body, err := json.Marshal(api.CreateProject{Name: "First", Machine: m, Manager: api.Choice{Account: account.ID, Model: scripted.Model, Reasoning: "high"},
					Grants: api.Grants{account.ID: {scripted.Model: {}}}})
				check(t, err)
				req, err := http.NewRequestWithContext(t.Context(), "POST", "http://core/v1/projects", bytes.NewReader(body))
				check(t, err)
				req.Header.Set(api.KeyHeader, "first-project")
				go func() {
					var a answer
					defer func() { answers <- a }()
					res, err := client.Do(req)
					if err != nil {
						a.err = err
						return
					}
					defer res.Body.Close()
					if a.status = res.StatusCode; a.status == http.StatusOK {
						a.err = json.UnmarshalRead(res.Body, &a.project)
					}
				}()
			}
			a, b := <-answers, <-answers
			check(t, a.err)
			check(t, b.err)
			if a.status > b.status {
				a, b = b, a
			}
			if a.status != http.StatusOK || same && b.project.ID != a.project.ID || !same && b.status != http.StatusConflict {
				t.Fatal("answers", a, b)
			}

			var projects []team.Project
			var used []id.Machine
			check(t, db.Read(t.Context(), func(tx *store.Tx) (err error) {
				for _, m := range free {
					if _, err := team.OnMachine(tx, m); err == nil {
						used = append(used, m)
					}
				}
				projects, err = team.Projects(tx)
				return err
			}))
			if len(projects) != 1 || projects[0].ID != a.project.ID || len(used) != 1 || !slices.Contains(free, used[0]) {
				t.Fatal("projects", projects, "on", used)
			}
			want := api.Setup{Accounts: true, FirstProject: a.project.ID}
			if got := setup(); got != want {
				t.Fatal("after the first project", got)
			}
			// Setup must not create it again after someone deleted it.
			check(t, db.Write(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM projects`)
				return err
			}))
			if got := setup(); got != want {
				t.Fatal("after deleting it", got)
			}
		})
	}
}
