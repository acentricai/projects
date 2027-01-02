package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func TestAutomationWebhooks(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, places.Schema, machines.Schema, automations.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "test", storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	ms := machines.New(db, log, nil, placestest.Config())
	rules := automations.New(db, log, nil, nil, ms.Ready)
	var d automations.Definition
	err = db.Write(t.Context(), func(tx *store.Tx) error {
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		choice := accounts.Choice{Account: account.ID, Model: scripted.Model}
		mgr, err := team.New(log).CreateProject(tx, team.NewProject{Name: "test", Manager: team.NewMember{Machine: m, Choice: choice}, Grants: accounts.Grants{choice.Account: {choice.Model: {}}}})
		if err != nil {
			return err
		}
		a, err := rules.Access(tx, team.Owner(mgr.Project))
		if err != nil {
			return err
		}
		d, err = a.Create(automations.Create{Name: "test", Action: automations.Action{Bash: "exit 0"}, When: automations.When{Webhook: "bearer"}})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	webhookRoute(mux, rules)
	for _, tc := range []struct {
		method, body, extra string
		status              int
	}{
		{"GET", "", "", 405}, {"POST", "{}", "Content-Type", 415}, {"POST", "{}", "Content-Encoding", 415},
		{"POST", strings.Repeat("a", automations.MaxWebhookBody+1), "", 413},
		{"POST", "{}", "Authorization", 404}, {"POST", "bad", "", 400}, {"POST", "{}", "", 202},
		{"POST", " {} ", "", 202}, {"POST", "null", "", 409},
	} {
		req := httptest.NewRequest(tc.method, d.WebhookPath, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("Authorization", "Bearer "+d.GeneratedSecret)
		req.Header.Set("Idempotency-Key", "delivery")
		if tc.extra != "" {
			req.Header.Add(tc.extra, "extra")
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s got %d want %d", tc.method, tc.extra, w.Code, tc.status)
		}
	}
}
