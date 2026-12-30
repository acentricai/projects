package scripted

import (
	"errors"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestReopen(t *testing.T) {
	ctx := t.Context()
	turns := make(chan *Turn, 1)
	profile := provider.Profile{AccountID: "test", Home: t.TempDir()}
	open := func() *Provider {
		p, err := OpenDisk(profile, func(turn *Turn) { turns <- turn })
		check(t, err)
		t.Cleanup(func() { p.Close() })
		return p
	}
	c := provider.SessionConfig{ID: "s", Model: Model}
	reopen := func() provider.Session {
		p := open()
		if _, err := p.CreateSession(ctx, c); !errors.Is(err, provider.ErrSessionExists) {
			t.Fatal(err)
		}
		s, err := p.OpenSession(ctx, c.ID)
		check(t, err)
		return s
	}
	s, err := open().CreateSession(ctx, c)
	check(t, err)
	x, _, out := start(t, ctx, s, turns, "one")
	x.Finish("ok")
	check(t, (<-out).err)
	s = reopen()
	x, _, out = start(t, ctx, s, turns, "two")
	// Read what a restart would see, before any callbacks.
	st, err := reopen().Status(ctx)
	check(t, err)
	if st.State != provider.SessionRecoveryRequired || st.LastCommitted.RunID != "one" || st.Interrupted.RunID != "two" || st.RunRef != nil {
		t.Fatal(st)
	}
	x.Call(provider.ToolCall{ID: "a", Name: "bash"})
	x.Lose(provider.NativeRunCompleted, "complete")
	if !errors.Is((<-out).err, provider.ErrSessionLost) {
		t.Fatal("expected interruption")
	}
	s = reopen()
	r, err := s.InspectRecovery(ctx)
	check(t, err)
	if !r.CanAdopt || len(r.Items) != 4 || r.Items[1].(provider.ToolCall).ID != "a" || r.Items[3].(provider.AssistantMessage).Text != "complete" {
		t.Fatal(r)
	}
	_, err = s.Adopt(ctx, provider.Adoption{RunID: "two", EvidenceID: r.EvidenceID, FinalSequence: 3, Reconciled: true})
	check(t, err)
	s = reopen()
	x, _, out = start(t, ctx, s, turns, "three")
	x.Lose(provider.NativeRunInterrupted, "")
	<-out
	check(t, reopen().Rollback(ctx))
	st, err = reopen().Status(ctx)
	check(t, err)
	if st.State != provider.SessionIdle || !st.LastCommitted.Adopted || st.LastCommitted.RunID != "two" {
		t.Fatal(st)
	}
}
