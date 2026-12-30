package adaptertest

import (
	"context"
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

// Upgrade checks that another version of the native program keeps the sessions of
// a profile: it settles an interrupted run and continues the conversation. Call it
// in both directions, because a failed release goes back to the previous version.
// The scripted model must check that the last request has the history of the first
// run, and nothing of the interrupted one.
func Upgrade(t *testing.T, from, to func() Provider, r adapter.Request) {
	t.Helper()
	ctx := t.Context()
	p := from()
	r.RunID, r.Input = "before", "input-before"
	if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup}); err != nil {
		t.Fatal(err)
	}
	r.RunID, r.Input = "interrupted", "input-interrupted"
	stop := errors.New("stop")
	if _, err := p.Run(ctx, r, provider.Handlers{OnToolCall: Lookup, OnEvent: func(context.Context, provider.Event) error { return stop }}); !errors.Is(err, stop) || !errors.Is(err, provider.ErrSessionLost) {
		t.Fatal("expected interruption", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}

	p = to()
	s, err := p.OpenSession(ctx, r.SessionID)
	if err != nil {
		t.Fatal("the other version cannot open the session", err)
	}
	status, err := s.Status(ctx)
	if err != nil || status.State != provider.SessionRecoveryRequired || status.LastCommitted == nil || status.LastCommitted.RunID != "before" {
		t.Fatal("lost the state of the session", status, err)
	}
	report, err := s.InspectRecovery(ctx)
	if err != nil || report.RunID != "interrupted" || !report.CanRollback {
		t.Fatal("cannot recover the session", report, err)
	}
	if err := s.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if result, err := s.Run(ctx, provider.RunRequest{RunID: "after", Input: "input-after"}, noTools()); err != nil || result.RunID != "after" {
		t.Fatal("cannot continue the session", result, err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
}
