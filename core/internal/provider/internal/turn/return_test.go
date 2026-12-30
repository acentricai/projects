package turn_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/adaptertest"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

type snapshot struct {
	adapter.Adapter
	status provider.SessionStatus
}

func (s snapshot) SessionStatus(context.Context, string) (provider.SessionStatus, error) {
	return s.status, nil
}

func TestReturnLongPrefix(t *testing.T) {
	ctx := t.Context()
	target := turn.Target{Adapter: "claude", Account: "demo", Profile: "test"}
	req := adapter.Request{AccountID: "demo", SessionID: "prior", Model: "model", RunID: "local", Input: "local question"}
	history := provider.History{Summary: "Earlier decisions"}
	for range 500 {
		history.Turns = append(history.Turns, adaptertest.History().Turns[0])
	}
	call := &history.Turns[0].Events[2]
	call.Item = provider.ToolCall{ID: "private-a", Name: "bash", Arguments: []byte(`{ "command":"echo ok && echo done > out.txt", "n":9007199254740993 }`)}
	opts := provider.HandoffOptions{MaxBytes: 1 << 20}
	h, err := target.Prepare(req, history, opts)
	if err != nil {
		t.Fatal(err)
	}
	commit := func(plan *provider.Handoff) provider.HistoryAnchor {
		req.Handoff = plan
		b, err := turn.New(req, provider.Handlers{})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.Message(ctx, "local answer"); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Finish(ctx, provider.Result{Text: "local answer"}); err != nil {
			t.Fatal(err)
		}
		a := b.Anchor(req, true, nil)
		req.Handoff = nil
		return a
	}
	full := commit(h)
	// Core returns events read from storage. HTML escaping and compaction
	// must not change the provider's anchor for this prefix.
	raw, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, call); err != nil {
		t.Fatal(err)
	}
	if full.Turns != 501 {
		t.Fatal(full)
	}
	trimmed, err := target.Prepare(req, history, provider.HandoffOptions{AllowTrim: true, MaxBytes: 1024})
	if err != nil || trimmed.Report().OmittedTurns == 0 || commit(trimmed) != (provider.HistoryAnchor{}) {
		t.Fatal("trimmed coverage", err)
	}
	history.Turns = append(history.Turns, provider.HistoryTurn{FinalSequence: 1, Events: []provider.Event{
		{RunID: "local", Item: provider.UserMessage{Text: "local question"}},
		{RunID: "local", Sequence: 1, Item: provider.AssistantMessage{Text: "local answer"}},
	}})
	p := snapshot{status: provider.SessionStatus{State: provider.SessionIdle, Model: "model", LastCommitted: &provider.RunCheckpoint{History: full}}}
	req.Input = "fresh"
	req.RunID = "again"
	opts.MaxBytes = 512
	foreign := adaptertest.History().Turns[0]
	foreign.Events[0].Item = provider.UserMessage{Text: "new from elsewhere"}
	history.Turns = append(history.Turns, foreign)
	ret, err := target.Return(ctx, p, req, history, opts)
	if err != nil {
		t.Fatal(err)
	}
	report := ret.Report()
	if report.ReusedTurns != 501 || report.IncludedTurns != 1 || report.EncodedBytes > 512 || !strings.Contains(ret.Preview(), "new from elsewhere") || strings.Contains(ret.Preview(), "Earlier decisions") || strings.Contains(ret.Preview(), "local question") {
		t.Fatal(report)
	}
	// Even data excluded by the transfer policy participates in branch identity.
	history.Turns[212].Events[4].Item = provider.ToolFinished{CallID: "private-b", Result: provider.ToolResult{Text: "edited"}}
	if _, err := target.Return(ctx, p, req, history, opts); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("edited hidden tool result accepted", err)
	}
	if err := turn.CheckHead(ret, false, nil); !errors.Is(err, provider.ErrHistoryDiverged) {
		t.Fatal("return created a new session")
	}
}

func TestReturnRequiresHealthyAnchor(t *testing.T) {
	target := turn.Target{Adapter: "claude", Account: "demo", Profile: "test"}
	req := adapter.Request{AccountID: "demo", SessionID: "prior", Model: "model", RunID: "local", Input: "new"}
	for _, tc := range []struct {
		state provider.SessionState
		want  error
	}{
		{provider.SessionRecoveryRequired, provider.ErrSessionLost},
		{provider.SessionRecovering, provider.ErrSessionBusy},
		{provider.SessionWaitingForTools, provider.ErrSessionBusy},
		{provider.SessionIdle, provider.ErrReturnUnavailable},
	} {
		p := snapshot{status: provider.SessionStatus{State: tc.state, LastCommitted: &provider.RunCheckpoint{Adopted: true}}}
		if _, err := target.Return(t.Context(), p, req, adaptertest.History(), provider.HandoffOptions{}); !errors.Is(err, tc.want) {
			t.Fatal(tc, err)
		}
	}
}
