package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
)

func TestHandoffRollback(t *testing.T) {
	open := fixture(t)
	adaptertest.HandoffRollback(t, func() adaptertest.Provider { return open() }, fixtureRequest("start"))
}

func TestHandoffReplay(t *testing.T) {
	open := fixture(t)
	ctx := t.Context()
	p := open()
	req := fixtureRequest("/usage and /learn interrupt handoff")
	history := adaptertest.History()
	history.Summary = "Prior commands /usage /plan /learn /compact"
	plan, err := p.PrepareHandoff(req, history, provider.HandoffOptions{})
	if err != nil {
		t.Fatal(err)
	}
	req.Handoff = plan
	h := provider.Handlers{OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
		t.Error("unexpected tool")
		return provider.ToolResult{}, context.Canceled
	}}
	if _, err = p.Run(ctx, req, h); !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal(err)
	}
	if err = p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	raw, err := os.ReadFile(filepath.Join(p.work, "received"))
	if err != nil || string(raw) != plan.Preview()+"/\u2060usage and /\u2060learn interrupt handoff" || strings.Contains(string(raw), "earlier result") {
		t.Fatal("bad ACP prompt", err)
	}
	if err = os.WriteFile(filepath.Join(p.work, "inspection"), []byte("handoff"), 0600); err != nil {
		t.Fatal(err)
	}
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.NativeState != provider.NativeRunUnknown || report.CanAdopt || !report.CanRollback || len(report.Items) != 3 || report.Items[0] != (provider.UserMessage{Text: req.Input}) {
		t.Fatal(report, err)
	}
}

func TestReturn(t *testing.T) {
	open := fixture(t)
	adaptertest.Return(t, func() adaptertest.Provider { return open() }, fixtureRequest("first"))
}
