package codex

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestLimitsRead(t *testing.T) {
	home := t.TempDir()
	profile, err := acquire(home, "local", "openai")
	if err != nil {
		t.Fatal(err)
	}
	defer profile.lock.Close()
	p := &Provider{account: "local", modelProvider: "openai", profile: profile}
	const a = `{"account":{"type":"chatgpt","email":"test@example.invalid","planType":"pro"},"workspaceRouting":{"chatgptAccountId":"native"}}`
	const report = `{"accountId":"native","ordinaryUsageAllowed":false,
 "rateLimits":{"primary":{"usedPercent":11}},
 "rateLimitsByLimitId":{
 "future":{"spendControlReached":true,"rateLimitReachedType":"workspace_member_usage_limit_reached","individualLimit":{"limit":"unlimited","remainingPercent":100}},
 "codex":{"primary":{"usedPercent":12.5,"windowDurationMins":300,"resetsAt":1900000000},"secondary":{"usedPercent":100,"windowDurationMins":10080},"credits":{"hasCredits":true,"balance":"3.25"},"spendControlReached":false,"individualLimit":{"unit":"usd","used":"2","limit":"10","remainingPercent":80,"resetsAt":1900000000}}}}`
	l, err := p.readLimits(t.Context(), rpcScript(t, a, report))
	if err != nil || l.Provider != "codex" || l.Plan != "pro" || l.AccountID != "local" || l.OrdinaryUsageAllowed == nil || *l.OrdinaryUsageAllowed || len(l.Windows) != 2 || len(l.Pools) != 2 {
		t.Fatal(l, err)
	}
	if w := l.Windows[0]; w.PoolID != "codex" || w.RemainingPercent() != 87.5 || w.Kind != provider.LimitSession || w.ResetsAt != time.Unix(1900000000, 0).UTC() || l.Windows[1].Kind != provider.LimitWeekly {
		t.Fatal(l.Windows)
	}
	if x := l.Pools[0]; x.Credits == nil || x.Credits.Balance != "3.25" || x.SpendControlReached == nil || *x.SpendControlReached || x.IndividualLimit == nil || *x.IndividualLimit.RemainingPercent != 80 {
		t.Fatal(x)
	}
	if x := l.Pools[1]; x.IndividualLimit.RemainingPercent != nil || !*x.SpendControlReached || x.ReachedType == "" {
		t.Fatal(x)
	}
	if _, err = p.readLimits(t.Context(), rpcScript(t, a, `{"accountId":"other"}`)); !errors.Is(err, provider.ErrLogin) {
		t.Fatal("accepted mismatched workspace")
	}
	for _, raw := range []string{`{"rateLimits":null}`, `{"rateLimitsByLimitId":{"unknown":{"primary":{}}}}`} {
		l, err = p.readLimits(t.Context(), rpcScript(t, a, raw))
		if err != nil || l.Unavailable != provider.LimitsNotReported || l.OrdinaryUsageAllowed != nil || len(l.Windows) != 0 {
			t.Fatal(l, err)
		}
	}
	l, err = p.readLimits(t.Context(), rpcScript(t, a, `{"rateLimits":{"primary":{"usedPercent":0}}}`))
	if err != nil || len(l.Windows) != 1 || l.Windows[0].RemainingPercent() != 100 {
		t.Fatal(l, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = p.readLimits(ctx, rpcScript(t)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTurnLimitError(t *testing.T) {
	for code, want := range map[string]provider.LimitReason{
		"usageLimitExceeded":             provider.UsageLimit,
		"rateLimitExceeded":              provider.RateLimit,
		"apiKeySpendLimitExceeded":       provider.SpendLimitReached,
		"projectSpendLimitExceeded":      provider.SpendLimitReached,
		"organizationSpendLimitExceeded": provider.SpendLimitReached,
		"gatewaySpendLimitExceeded":      provider.SpendLimitReached,
		"contextWindowExceeded":          "", "unauthorized": "", "unknown": "",
	} {
		var turn nativeTurn
		if err := json.Unmarshal([]byte(`{"status":"failed","error":{"message":"private usageLimitExceeded","codexErrorInfo":"`+code+`"}}`), &turn); err != nil {
			t.Fatal(err)
		}
		err := turn.failure()
		limit, ok := errors.AsType[*provider.LimitError](err)
		if ok != (want != "") || ok && (limit.Kind != want || !limit.ResetsAt.IsZero() || limit.WindowID != "") ||
			strings.Contains(err.Error(), "private") || (code == "unauthorized") != errors.Is(err, provider.ErrLogin) {
			t.Errorf("%s: %v, limit %+v", code, err, limit)
		}
	}
}
