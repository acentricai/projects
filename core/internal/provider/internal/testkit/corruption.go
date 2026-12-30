//go:build e2e

package testkit

import (
	"bytes"
	"errors"
	"os"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
)

// Corruption tests both torn data and valid JSON with a changed attempt ID.
// Codex validates the shared index on open. The other adapters validate on access.
func Corruption(t *testing.T, r provider.Request, path string, open func() (provider.Provider, error)) {
	t.Helper()
	ctx := t.Context()
	start := func() provider.Provider {
		p, err := open()
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	p := start()
	r.RunID = "original-receipt"
	if _, err := p.Run(ctx, r, noTools()); err != nil {
		t.Fatal(err)
	}
	before, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || before.LastCommitted == nil {
		t.Fatal(err)
	}
	_, index := p.(provider.RestoreProvider)
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	changed := bytes.Replace(saved, []byte(r.RunID), []byte("modified-receipt"), 1)
	if bytes.Equal(changed, saved) {
		t.Fatal("missing receipt")
	}
	for _, data := range [][]byte{saved[:len(saved)/2], changed, nil} {
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		if index {
			if bad, err := open(); !errors.Is(err, provider.ErrIsolation) {
				if err == nil {
					bad.Close()
				}
				t.Fatal("opened corrupt index", err)
			}
		} else {
			p = start()
			check := func(err error) {
				t.Helper()
				if !errors.Is(err, provider.ErrSessionLost) {
					t.Fatal("accepted corrupt session", err)
				}
			}
			_, err := p.SessionStatus(ctx, r.SessionID)
			check(err)
			_, err = p.InspectRecovery(ctx, r.SessionID)
			check(err)
			_, err = p.Adopt(ctx, r.AccountID, r.SessionID, provider.Adoption{})
			check(err)
			check(p.Rollback(ctx, r.AccountID, r.SessionID))
			_, err = p.Run(ctx, r, noTools())
			check(err)
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
			t.Fatal("overwrote corrupt checkpoint", err)
		}
	}
	if err := os.WriteFile(path, saved, 0600); err != nil {
		t.Fatal(err)
	}
	p = start()
	defer p.Close()
	after, err := p.SessionStatus(ctx, r.SessionID)
	if err != nil || after.LastCommitted == nil || after.LastCommitted.RunID != r.RunID {
		t.Fatal("could not reopen original receipt", err)
	}
}
