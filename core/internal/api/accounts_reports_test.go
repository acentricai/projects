package api

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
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
	preview := func(model string, status int) api.Limits {
		t.Helper()
		w := httptest.NewRecorder()
		body := `{"grants":{"` + string(a.ID) + `":{"main":{}}},"model":"` + model + `"}`
		mux.ServeHTTP(w, httptest.NewRequest("POST", path+"/preview", strings.NewReader(body)))
		if w.Code != status || strings.Contains(w.Body.String(), "private") || strings.Contains(w.Body.String(), "hidden") {
			t.Fatal("incorrect preview", w.Code)
		}
		var result api.Limits
		if status == 200 {
			check(t, json.Unmarshal(w.Body.Bytes(), &result))
		}
		return result
	}
	preview("other", 403)
	p.during = func() {}
	l := preview("main", 200)
	if l.ZeroSpendCap || len(l.Windows) != 2 || l.Windows[0].RemainingPercent != 100 || !l.Windows[1].Exhausted || !slices.Equal(l.Windows[1].Models, []string{"main"}) {
		t.Fatal("wrong shared or scoped limits")
	}
}

func TestUsageControl(t *testing.T) {
	ctx := t.Context()
	db := storetest.Open(t, events.Schema, accounts.Schema)
	ac, err := accounts.Open(ctx, db, events.New(), storetest.Dir(t), t.TempDir())
	check(t, err)
	defer ac.Close()
	a, err := ac.Create(ctx, store.Request{Actor: "owner", Operation: "create", Key: "test"}, "claude", "Test")
	check(t, err)
	owner := accounts.Owner{Project: id.New[id.Project](), Member: id.New[id.Member](), Agent: id.New[id.Agent]()}
	op := accounts.Operation{Choice: accounts.Choice{Account: a.ID, Model: "test"}, Session: "one", Run: id.New[id.Run]()}
	check(t, db.Write(ctx, func(tx *store.Tx) error {
		if err := accounts.BeginUsage(tx, owner, op); err != nil {
			return err
		}
		if err := accounts.FinishUsage(tx, op, &provider.Usage{InputTokens: new(int64(50)), CachedInputTokens: new(int64(0))}); err != nil {
			return err
		}
		op.Run = id.New[id.Run]()
		return accounts.BeginUsage(tx, owner, op)
	}))
	mux := reportServer(db, ac)
	get := func(path string, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/"+path+"/usage", nil))
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
		check(t, json.Unmarshal(w.Body.Bytes(), out))
	}
	path := "accounts/" + string(a.ID)
	var account, session api.Usage
	var member api.MemberUsage
	get(path, &account)
	get(path+"/sessions/one", &session)
	get("members/"+string(owner.Member), &member)
	if account.Pending != 1 || account.Runs != 1 || *account.InputTokens != 50 || *account.CachedInputTokens != 0 || account.OutputTokens != nil || account.Missing.Output != 1 || !reflect.DeepEqual(account, session) || !reflect.DeepEqual(member.Total, account) || len(member.Shares) != 1 || member.Shares[0].Agent != owner.Agent || !reflect.DeepEqual(member.Shares[0].Usage, account) {
		t.Fatal("missing, zero or pending counters lost")
	}
}
