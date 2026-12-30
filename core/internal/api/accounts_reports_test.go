package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

type limitProbe struct{ modelProbe }

func (p *limitProbe) Limits(context.Context) (provider.Limits, error) {
	return provider.Limits{Provider: "test", AccountID: p.profile.AccountID, Plan: "private", CheckedAt: time.Now(), ZeroSpendCap: true,
		Pools: []provider.LimitPool{{ID: "private", IndividualLimit: &provider.SpendLimit{Unit: "private"}}},
		Windows: []provider.LimitWindow{
			{ID: "shared", PoolID: "private"},
			{ID: "granted", ModelPrefixes: []string{"ma"}, UsedPercent: 100, ResetsAt: time.Now().Add(time.Hour)},
			{ID: "hidden", ModelPrefixes: []string{"oth"}},
		}}, nil
}

func reportServer(db *store.DB, ac *accounts.Service) *http.ServeMux {
	mux := http.NewServeMux()
	for pattern, h := range AccountReports(db, ac) {
		mux.HandleFunc(pattern, h)
	}
	return mux
}

func TestLimitControl(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema)
	p := new(limitProbe)
	ac := accounts.New(db, events.New(), map[string]accounts.Factory{"test": func(_ context.Context, profile provider.Profile) (provider.Provider, error) {
		p.profile = profile
		return p, nil
	}})
	defer ac.Close()
	a, err := ac.Register(t.Context(), "test", "A", storetest.Dir(t))
	check(t, err)
	mux := reportServer(db, ac)
	path := "/v1/accounts/" + string(a.ID) + "/limits"
	p.during = func() { t.Error("unexpected model read") }
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
	var full api.Limits
	check(t, json.Unmarshal(w.Body.Bytes(), &full))
	if w.Code != 200 || full.Account != a.ID || full.CheckedAt.IsZero() || full.Plan != "private" || len(full.Windows) != 3 || len(full.Pools) != 1 || full.Pools[0].IndividualLimit == nil || !full.ZeroSpendCap {
		t.Fatal("wrong owner limits")
	}
}
