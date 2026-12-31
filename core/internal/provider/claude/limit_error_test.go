package claude

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

func bridgeFixture(t *testing.T, sdk string) *Provider {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	host, err := os.ReadFile("host.mjs")
	if err != nil {
		t.Fatal(err)
	}
	probe, err := os.ReadFile("models.mjs")
	if err != nil {
		t.Fatal(err)
	}
	opts := testProfile(t)
	opts.NodePath = node
	for file, content := range map[string]string{
		"host.mjs":   string(host),
		"models.mjs": string(probe),
		"node_modules/@anthropic-ai/claude-agent-sdk/index.js":   sdk,
		"node_modules/@modelcontextprotocol/sdk/server/index.js": "exports.Server = class {};",
		"node_modules/@modelcontextprotocol/sdk/types.js":        "exports.CallToolRequestSchema = exports.ListToolsRequestSchema = {};",
	} {
		path := filepath.Join(opts.SDKDir, file)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := open(t.Context(), opts, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.Close() })
	return p
}

// Exercise the real JS bridge, worker and session wrapper without a login.
func TestTurnLimitError(t *testing.T) {
	const rejected = `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","resetsAt":1900000000}},`
	const refusal = `{"type":"assistant","error":"rate_limit"}`
	for _, tc := range []struct {
		name, events string
		want         provider.LimitReason
		window       string
		reset        time.Time
	}{
		{"usage", rejected + refusal, provider.UsageLimit, "five_hour", time.Unix(1900000000, 0).UTC()},
		{"no time", `{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour"}},` + refusal, provider.UsageLimit, "five_hour", time.Time{}},
		{"retry", `{"type":"system","subtype":"api_retry","usage_limit":{"rate_limit_type":"seven_day","resets_at":1900000000}},` + refusal, provider.UsageLimit, "seven_day", time.Unix(1900000000, 0).UTC()},
		{"warning", `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","rateLimitType":"five_hour","resetsAt":1900000000}},` + refusal, provider.RateLimit, "", time.Time{}},
		{"bare", refusal, provider.RateLimit, "", time.Time{}},
		{"allowed", rejected + `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}},` + refusal, provider.RateLimit, "", time.Time{}},
		{"other", rejected + `{"type":"assistant","error":"server_error"}`, "", "", time.Time{}},
		{"signed out", `{"type":"assistant","error":"authentication_failed"}`, "", "", time.Time{}},
		{"on hold", `{"type":"assistant","error":"account_on_hold"}`, "", "", time.Time{}},
		{"unverified", `{"type":"assistant","error":"verification_required"}`, "", "", time.Time{}},
		{"not allowed", `{"type":"assistant","error":"oauth_org_not_allowed"}`, "", "", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := bridgeFixture(t, `
exports.importSessionToStore = exports.forkSession = exports.getSessionMessages = () => {};
exports.query = () => ({
  initializationResult() { return { fast_mode_state: "off", models: [{ value: "claude-test" }] }; },
  async *[Symbol.asyncIterator]() { yield* JSON.parse(process.env.TEST_EVENTS); },
  close() {}
});`)
			p.env = append(p.env, "TEST_EVENTS=["+tc.events+"]")
			_, err := managed(p).Run(t.Context(), adapter.Request{AccountID: "a", SessionID: "one", Model: "claude-test", Input: "test"}, provider.Handlers{})
			limit, ok := errors.AsType[*provider.LimitError](err)
			if !errors.Is(err, provider.ErrSessionLost) || !errors.Is(err, ErrTurn) || ok != (tc.want != "") || ok && (limit.Kind != tc.want || limit.WindowID != tc.window || limit.ResetsAt != tc.reset) {
				t.Fatalf("%v, limit %+v", err, limit)
			}
			want, refused := map[string]provider.Refusal{"signed out": "", "on hold": provider.OnHold, "unverified": provider.Unverified, "not allowed": provider.NotAllowed}[tc.name]
			var got provider.Refusal
			if e, ok := errors.AsType[*provider.RefusedError](err); ok {
				got = e.Refusal
			}
			// Claude does not say why it did not take the login.
			unclear := tc.name == "signed out"
			if errors.Is(err, provider.ErrLoginRefused) != unclear || errors.Is(err, ErrLogin) != (refused && !unclear) || got != want {
				t.Fatal(err, got)
			}
		})
	}
}
