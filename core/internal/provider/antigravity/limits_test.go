package antigravity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

const usageFixture = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
  {"name":"Claude and GPT models","buckets":[
    {"id":"3p-weekly","window":"weekly","remaining_fraction":0.625,"reset_time":"2030-01-02T03:00:00+03:00"},
    {"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]},
  {"name":" Gemini Models ","buckets":[
    {"id":"gemini-weekly","window":"weekly","remaining_fraction":0.8,"reset_time":"invalid"},
    {"id":"gemini-5h","window":"5h","remaining_fraction":0,"reset_time":"2030-01-01T01:02:03Z"},
    {"id":"not-measured","remaining_fraction":null}]}]}}}`

func TestQuotaGroups(t *testing.T) {
	report, err := parseLimits([]byte(usageFixture), provider.Account{Provider: "antigravity", ID: "a"})
	if err != nil || report.Unavailable != "" || len(report.Windows) != 4 || report.CheckedAt.IsZero() || report.AccountID != "a" {
		t.Fatalf("unexpected snapshot: %+v %v", report, err)
	}
	for i, id := range []string{"gemini-5h", "gemini-weekly", "3p-5h", "3p-weekly"} {
		if report.Windows[i].ID != id {
			t.Fatalf("wrong order: %+v", report.Windows)
		}
	}
	gemini := report.ForModel("gemini-4-carbon")
	third := report.ForModel("claude-future")
	if len(gemini) != 2 || len(third) != 2 || len(report.ForModel("gpt-future")) != 2 {
		t.Fatal("family filter")
	}
	if gemini[0].Group != "Gemini" || gemini[0].Label != "Session" || gemini[0].Kind != provider.LimitSession || gemini[0].WindowMinutes != 300 || gemini[0].RemainingPercent() != 0 || !gemini[0].Exhausted(gemini[0].ResetsAt.Add(-time.Second)) || gemini[0].Exhausted(gemini[0].ResetsAt) {
		t.Fatalf("exhaustion: %+v", gemini)
	}
	if gemini[1].UsedPercent != 20 || gemini[1].WindowMinutes != 10080 || !gemini[1].ResetsAt.IsZero() {
		t.Fatalf("weekly: %+v", gemini[1])
	}
	if third[0].Label != "Claude and GPT session" || third[0].UsedPercent != 0 || third[1].RemainingPercent() != 62.5 || third[1].ResetsAt.Format(time.RFC3339) != "2030-01-02T00:00:00Z" {
		t.Fatalf("third-party: %+v", third)
	}
	raw, err := json.Marshal(third[0])
	if err != nil || strings.Contains(string(raw), "resetsAt") {
		t.Fatalf("epoch sentinel leaked: %s", raw)
	}
}

func TestQuotaFallbacks(t *testing.T) {
	report, err := parseLimits([]byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
    {"buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":2},{"id":"gemini-weekly","window":"weekly","remaining_fraction":-0.1}]},
    {"name":"Future","buckets":[{"id":"new","window":"special","name":"Daily","remaining_fraction":0.5}]}]}}}`), provider.Account{})
	if err != nil || len(report.Windows) != 3 || report.Windows[0].UsedPercent != 100 || report.Windows[1].UsedPercent != 0 || report.Windows[2].Kind != provider.LimitOther || report.Windows[2].Label != "Future Daily" {
		t.Fatalf("unexpected buckets: %+v %v", report, err)
	}
	empty, err := parseLimits([]byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`), provider.Account{})
	if err != nil || empty.Unavailable != provider.LimitsNotReported || len(empty.Windows) != 0 {
		t.Fatal(empty, err)
	}
	for _, doc := range []string{"broken", `{"status":"ERROR"}`, `{"status":"SUCCESS","command":{"name":"other","data":{"groups":[]}}}`} {
		if _, err := parseLimits([]byte(doc), provider.Account{}); !errors.Is(err, provider.ErrProtocol) {
			t.Fatal("accepted invalid report")
		}
	}
}

func TestUsageCommandIsolation(t *testing.T) {
	home := t.TempDir()
	bin := filepath.Join(home, "agy")
	script := `#!/bin/sh
set -eu
test "$AGY_CLI_FORCE_FILE_TOKEN_STORAGE" = 1
case "$*" in
 --version) echo ` + provider.AntigravityVersion + ` ;;
 'login --status') exit 0 ;;
 'usage --json')
 case "$(cat "$HOME/mode")" in
    old) echo 'unexpected argument "usage"' >&2; exit 1 ;;
    expired) echo 'Please sign in' >&2; exit 1 ;;
    failure) echo 'sensitive output' >&2; exit 1 ;;
    large) head -c 300000 /dev/zero ;;
    ok) cat <<'JSON'
` + usageFixture + `
JSON
    ;;
 esac ;;
 *) exit 2 ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	p, err := New(ctx, Options{Profile: provider.Profile{AccountID: "test", Home: home}, BinaryPath: bin})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, tc := range []struct {
		mode string
		want error
	}{
		{"old", nil}, {"expired", provider.ErrNotSignedIn}, {"failure", provider.ErrLimitsUnavailable}, {"large", provider.ErrProtocol}, {"ok", nil},
	} {
		if err := os.WriteFile(filepath.Join(home, "mode"), []byte(tc.mode), 0600); err != nil {
			t.Fatal(err)
		}
		l, err := p.Limits(ctx)
		if !errors.Is(err, tc.want) || err != nil && strings.Contains(err.Error(), "sensitive") {
			t.Fatal("unexpected error or leaked diagnostic", tc.mode)
		}
		if tc.mode == "old" && l.Unavailable != provider.LimitsUnsupported {
			t.Fatal("missing unsupported state")
		}
		if tc.mode == "ok" && (len(l.Windows) != 4 || l.AccountID != "test") {
			t.Fatal("usage lookup did not recover")
		}
	}
}
