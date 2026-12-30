package claude

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func TestHandoffInspection(t *testing.T) {
	home := t.TempDir()
	url, n := fixtureEndpoint(t, func(i int, r wire) string {
		if strings.Contains(string(r.System), "earlier summary") || strings.Count(string(r.Messages), "previous question") != 2 || strings.Count(string(r.Messages), "earlier result") != 2 || strings.Count(string(r.Messages), "earlier summary") != 1 {
			t.Error("unexpected history on request", i)
		}
		if i == 1 {
			return lookup
		}
		return "answer"
	})
	open := func() adaptertest.Provider {
		return openFixture(t, Options{Profile: provider.Profile{Home: home, AccountID: "demo"}}, url)
	}
	p := open()
	req := example("inspect", "lookup")
	req.Handoff = adaptertest.Prepare(t, p, req)
	if n.Load() != 0 || req.Handoff.Report().Format != provider.HandoffText {
		t.Fatal("bad text plan")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	adaptertest.CompletedInspection(t, open, req, filepath.Join(session.Dir(home), session.Digest(req.SessionID)+".json"), n.Load)
}

func TestHandoffRollback(t *testing.T) {
	open, _ := fixture(t, func(int, wire) string { return "answer" })
	adaptertest.HandoffRollback(t, func() adaptertest.Provider { return open() }, example("switch", "try"))
}

func TestReturn(t *testing.T) {
	open, _ := fixture(t, func(i int, r wire) string {
		raw := string(r.Messages)
		if strings.Count(raw, "first local question") != 1 || i > 1 && strings.Count(raw, "previous question") != 1 {
			t.Errorf("wrong request history %d", i)
		}
		return "answer"
	})
	adaptertest.Return(t, func() adaptertest.Provider { return open() }, example("return", "first"))
}
