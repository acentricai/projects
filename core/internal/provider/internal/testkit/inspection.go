//go:build e2e

package testkit

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// CompletedInspection reproduces the gap between native completion and
// SDK commit deterministically. Restore only the SDK's pending marker,
// leaving the actual native transcript untouched.
func CompletedInspection(t *testing.T, open func() provider.Provider, req provider.Request, path string, calls func() int32) {
	t.Helper()
	InspectToolResult(t, open, req, path, calls, provider.ToolResult{Text: "saved"})
}

func InspectToolResult(t *testing.T, open func() provider.Provider, req provider.Request, path string, calls func() int32, output provider.ToolResult) {
	t.Helper()
	ctx := t.Context()
	p := open()
	req.RunID = "candidate"
	var pending []byte
	_, err := p.Run(ctx, req, provider.Handlers{
		OnToolCall: func(context.Context, provider.ToolCall) (provider.ToolResult, error) {
			return output, nil
		},
		OnEvent: func(_ context.Context, e provider.Event) error {
			if _, ok := e.Item.(provider.AssistantMessage); ok {
				var err error
				pending, err = os.ReadFile(path)
				return err
			}
			return nil
		},
	})
	if err != nil || len(pending) == 0 {
		t.Fatal("missing pending record", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pending, 0600); err != nil {
		t.Fatal(err)
	}
	p = open()
	defer p.Close()
	before := calls()
	report, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || report.RunID != req.RunID || report.NativeState != provider.NativeRunCompleted || report.ItemsPartial || !report.CanAdopt || report.EvidenceID == "" || len(report.Items) != 4 {
		t.Fatalf("unexpected native evidence %+v, %v", report, err)
	}
	call, ok := report.Items[1].(provider.ToolCall)
	if report.Items[0] != (provider.UserMessage{Text: req.Input}) || !ok || call.Name != "lookup" || call.ID == "" ||
		!reflect.DeepEqual(report.Items[2], provider.ToolFinished{CallID: call.ID, ImageDigest: provider.DigestImages(output.Images), Result: provider.ToolResult{Text: output.Text}}) ||
		report.Items[3] != (provider.AssistantMessage{Text: "answer"}) {
		t.Fatal("incorrect projection", report)
	}
	again, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || !reflect.DeepEqual(report, again) {
		t.Fatal("unstable reads", again, err)
	}
	if _, err := p.Run(ctx, req, noTools()); !errors.Is(err, provider.ErrSessionLost) || calls() != before {
		t.Fatal("inspection triggered recovery", err)
	}

	ack := provider.Adoption{RunID: report.RunID, EvidenceID: report.EvidenceID, FinalSequence: 17, Reconciled: true}
	for _, bad := range []struct {
		edit func(*provider.Adoption)
		want error
	}{
		{func(a *provider.Adoption) { a.Reconciled = false }, provider.ErrInvalidRequest},
		{func(a *provider.Adoption) { a.FinalSequence = 0 }, provider.ErrInvalidRequest},
		{func(a *provider.Adoption) { a.RunID = "other" }, provider.ErrRecoveryChanged},
		{func(a *provider.Adoption) { a.EvidenceID += "stale" }, provider.ErrRecoveryChanged},
	} {
		wrong := ack
		bad.edit(&wrong)
		if got, err := p.Adopt(ctx, req.AccountID, req.SessionID, wrong); !errors.Is(err, bad.want) || got != (provider.Result{}) {
			t.Fatal("invalid adoption", got, err)
		}
	}
	report.Items[3] = provider.AssistantMessage{Text: "mutated"}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	result, err := p.Adopt(ctx, req.AccountID, req.SessionID, ack)
	if err != nil || result != (provider.Result{RunID: req.RunID, Text: "answer", FinalSequence: 17}) || calls() != before {
		t.Fatal("adoption", result, err)
	}
	if _, err := p.Adopt(ctx, req.AccountID, req.SessionID, ack); !errors.Is(err, provider.ErrNoRecoveryRequired) {
		t.Fatal("duplicate adoption", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p = open()
	status, err := p.SessionStatus(ctx, req.SessionID)
	if err != nil || status.State != provider.SessionIdle || status.Interrupted != nil || status.LastCommitted == nil || !status.LastCommitted.Adopted || status.LastCommitted.RunID != ack.RunID || status.LastCommitted.FinalSequence != 17 || status.LastCommitted.Usage != nil {
		t.Fatal("lost adopted receipt", status, err)
	}

	// A matching UUID in older history must never authorize adopting
	// it over a newer native turn.
	if req.Handoff != nil {
		if _, err := p.Run(ctx, req, noTools()); !errors.Is(err, provider.ErrHandoffRequiresFreshSession) {
			t.Fatal("accepted duplicate handoff", err)
		}
		req.Handoff = nil
	}
	req.RunID = "later"
	req.Input = "unrelated"
	next, err := p.Run(ctx, req, noTools())
	if err != nil || calls() != before+1 {
		t.Fatal("followup", err)
	}
	if _, isCodex := p.(provider.RestoreProvider); isCodex && next.Usage != nil && *next.Usage != (provider.Usage{}) {
		t.Fatal("usage charged twice", next.Usage)
	}
	req.RunID = "one-more"
	final, err := p.Run(ctx, req, noTools())
	if err != nil || final.Usage == nil || final.Usage.InputTokens == nil || *final.Usage.InputTokens <= 0 {
		t.Fatal("usage baseline did not recover", err)
	}

	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, pending, 0600); err != nil {
		t.Fatal(err)
	}
	p = open()
	defer p.Close()
	before = calls()
	stale, err := p.InspectRecovery(ctx, req.SessionID)
	if err != nil || stale.RunID != "candidate" || stale.NativeState != provider.NativeRunUnknown || len(stale.Items) != 0 || stale.CanAdopt || calls() != before {
		t.Fatal("stale evidence", stale, err)
	}
	if _, err := p.Adopt(ctx, req.AccountID, req.SessionID, ack); !errors.Is(err, provider.ErrCannotAdopt) || calls() != before {
		t.Fatal("adopted stale history", err)
	}
}
