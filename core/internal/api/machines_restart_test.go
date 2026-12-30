package api

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestRestartAuthority(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, machines.Schema)
	log := events.New()
	model := scripted.New(func(*scripted.Turn) {})
	ac := accounts.New(db, log, map[string]accounts.Factory{scripted.Model: model.Open})
	defer ac.Close()
	account, err := ac.Register(t.Context(), scripted.Model, "Test", storetest.Dir(t))
	check(t, err)
	ms := machines.New(db, log, commandRegistry{&linktest.Machine{}})
	var owner team.Subject
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		m, err := ms.Attach(tx, "personal")
		if err != nil {
			return err
		}
		owner, err = team.New(log).CreateProject(tx, team.NewProject{Name: "One", Grants: accounts.Grants{account.ID: {scripted.Model: {}}}, Manager: team.NewMember{Machine: m, Choice: accounts.Choice{Account: account.ID, Model: scripted.Model}, Cwd: "~/repo"}})
		if err != nil {
			return err
		}
		return ms.Assign(tx, m, owner.Project)
	}))
	handlers := MachineRestart(db, ms)
	var routes []api.Route
	for _, route := range api.Routes {
		if handlers[route.Pattern()] != nil {
			routes = append(routes, route)
		}
	}
	server, err := build(routes, handlers)
	check(t, err)
	client, operator := start(t, server)
	request := func(c *http.Client, path, key, body string, want int) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "POST", "http://core/v1/"+path, strings.NewReader(body))
		check(t, err)
		r.Header.Set(api.KeyHeader, key)
		res, err := c.Do(r)
		check(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != want {
			t.Fatalf("want %d got %d: %s", want, res.StatusCode, data)
		}
		return string(data)
	}
	route := "projects/" + string(owner.Project) + "/members/" + string(owner.Member) + "/machine/restart"
	op := "machines/" + string(owner.Machine) + "/restart"
	const yes = `{"confirm":true}`
	request(client, op, "k", yes, 404)
	request(operator, op, "k", yes, 400)
	request(client, route, "", yes, 400)
	request(client, route, "k", "{}", 400)
	request(client, strings.Replace(route, string(owner.Project), string(id.New[id.Project]()), 1), "k", yes, 404)
	if !strings.Contains(request(client, route, "k", yes, 400), "Boat") {
		t.Fatal("wrong reason for personal Manager")
	}
}
