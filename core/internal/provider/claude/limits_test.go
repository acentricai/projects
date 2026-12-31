package claude

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// Run the bundled probe without a login. Claude returns a null usage
// report when the broad traffic switch prevents refreshing its cache.
func TestLimitsProbeTraffic(t *testing.T) {
	p := bridgeFixture(t, `
exports.query = ({ options: { env, persistSession } }) => {
  const blocked = env.CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC === "1";
  if (persistSession || !env.CLAUDE_CONFIG_DIR || env.DISABLE_AUTOUPDATER !== "1")
    throw Error("unsafe probe");
  return {
    initializationResult() {
      if (process.argv[3] === "models" && !blocked) throw Error("model discovery traffic");
      return { models: [{ value: "claude-test" }] };
    },
    usage_EXPERIMENTAL_MAY_CHANGE_DO_NOT_RELY_ON_THIS_API_YET({ skipBehaviors }) {
      if (!blocked && (!skipBehaviors || env.DISABLE_TELEMETRY !== "1" || env.DISABLE_ERROR_REPORTING !== "1"))
        throw Error("unexpected data collection");
      return { rate_limits_available: true, rate_limits: blocked ? null :
        { five_hour: { utilization: 21 }, seven_day: { utilization: 17 } } };
    },
    close() {}
  };
};`)
	ctx := t.Context()
	report, err := p.Limits(ctx)
	if err != nil || report.Unavailable != "" || len(report.Windows) != 2 ||
		report.Windows[0].RemainingPercent() != 79 || report.Windows[1].RemainingPercent() != 83 {
		t.Fatalf("usage probe: %+v, %v", report, err)
	}
	if models, err := p.Models(ctx); err != nil || len(models) != 1 {
		t.Fatalf("model discovery: %v, %v", models, err)
	}
	if !slices.Contains(p.env, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1") {
		t.Fatal("limits changed the shared worker environment")
	}
}

func TestPlanLimits(t *testing.T) {
	const raw = `{"subscription_type":"max","rate_limits_available":true,"rate_limits":{
      "five_hour":{"utilization":100,"utilization_precise":99.8,"resets_at":"2030-02-01T10:00:00+02:00"},
      "seven_day":{"utilization":0,"resets_at":null},
      "seven_day_opus":{"utilization":66},
      "seven_day_sonnet":{"utilization":45.5},
      "seven_day_oauth_apps":{"utilization":7},
      "model_scoped":[{"display_name":"Opus","utilization":31},{"display_name":"Fable 5","utilization":0.25},{"display_name":"Unknown","utilization":null}],
      "spend":{"enabled":true,"used":{"amount_minor":75,"currency":"USD","exponent":2},"limit":{"amount_minor":500,"currency":"USD","exponent":2}},
      "extra_usage":{"is_enabled":true,"monthly_limit":1000,"used_credits":500}
    }}`
	report, err := parseLimits([]byte(raw), provider.Account{Provider: "claude", ID: "example"})
	if err != nil || report.Plan != "max" || len(report.Windows) != 7 || report.Unavailable != "" {
		t.Fatalf("read: %+v %v", report, err)
	}
	for i, want := range []struct {
		id   string
		used float64
	}{
		{"five_hour", 100}, {"seven_day", 0}, {"seven_day_oauth_apps", 7}, {"seven_day_opus", 31}, {"seven_day_fable_5", 0.25}, {"seven_day_sonnet", 45.5}, {"monthly_spend", 15},
	} {
		w := report.Windows[i]
		if w.ID != want.id || w.UsedPercent != want.used {
			t.Errorf("window %d: %+v", i, w)
		}
	}
	opus := report.ForModel("claude-opus-5-5")
	if len(opus) != 5 || opus[3].ID != "seven_day_opus" {
		t.Fatal("wrong model scope", opus)
	}
	if report.Windows[0].ResetsAt.Format(time.RFC3339) != "2030-02-01T08:00:00Z" || report.Windows[6].Kind != provider.LimitMonthly {
		t.Fatal(report.Windows)
	}
}

func TestUsageAvailability(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		reason  provider.LimitUnavailable
		zero    bool
		monthly float64
	}{
		{`{"rate_limits_available":false}`, provider.LimitsUnsupported, false, 0},
		{`{"rate_limits_available":true,"rate_limits":null}`, provider.LimitsNotReported, false, 0},
		{`{"rate_limits_available":true,"rate_limits":{"extra_usage":{"is_enabled":true,"monthly_limit":0}}}`, provider.LimitsNotReported, true, 0},
		{`{"rate_limits_available":true,"rate_limits":{"extra_usage":{"is_enabled":false,"monthly_limit":0,"utilization":100}}}`, provider.LimitsNotReported, false, 0},
		{`{"rate_limits_available":true,"rate_limits":{"spend":{"enabled":true,"used":{"amount_minor":40,"currency":"USD","exponent":2},"limit":{"amount_minor":100,"currency":"EUR","exponent":2}},"extra_usage":{"is_enabled":true,"monthly_limit":100,"used_credits":12,"utilization":99}}}`, "", false, 12},
		{`{"rate_limits_available":true,"rate_limits":{"extra_usage":{"is_enabled":true,"utilization":107}}}`, "", false, 100},
	} {
		report, err := parseLimits([]byte(tc.raw), provider.Account{})
		if err != nil || report.Unavailable != tc.reason || report.ZeroSpendCap != tc.zero {
			t.Errorf("availability: %+v %v", report, err)
		}
		if tc.reason == "" && (len(report.Windows) != 1 || report.Windows[0].UsedPercent != tc.monthly) {
			t.Errorf("spend: %+v", report)
		}
	}
	if _, err := parseLimits([]byte(`{}`), provider.Account{}); !errors.Is(err, provider.ErrProtocol) {
		t.Fatal("invalid report accepted")
	}
}
