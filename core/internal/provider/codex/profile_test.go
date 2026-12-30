package codex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
)

func TestProfileOwnership(t *testing.T) {
	home := t.TempDir()
	p, err := acquire(home, "one", "openai")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(home, "one", "openai"); !errors.Is(err, ErrProfileBusy) {
		t.Fatalf("concurrent writer: %v", err)
	}
	if err := p.unlock(); err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(home, "two", "openai"); !errors.Is(err, ErrIsolation) {
		t.Fatalf("wrong account: %v", err)
	}
	if _, err := acquire(home, "one", "fixture"); !errors.Is(err, ErrIsolation) {
		t.Fatalf("wrong backend: %v", err)
	}
	if err := os.WriteFile(p.index, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(home, "one", "openai"); !errors.Is(err, ErrIsolation) {
		t.Fatalf("bad index: %v", err)
	}
}

func TestPreservesUnmanagedConfig(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	if err := os.WriteFile(path, []byte("# existing profile"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := acquire(home, "test", "openai"); !errors.Is(err, ErrIsolation) {
		t.Fatal("accepted existing config", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "# existing profile" {
		t.Fatal("modified existing config", err)
	}
}

func TestUnknownCLIAndModel(t *testing.T) {
	if err := checkVersion(t.Context(), filepath.Join(t.TempDir(), "absent")); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	r := adapter.Request{AccountID: "label", Model: "unverified", SessionID: "s"}
	_, err := (&Provider{account: r.AccountID}).threadParams(r)
	if !errors.Is(err, ErrUnknownModel) {
		t.Fatal(err)
	}
}

func TestFailedReceiptCannotLeakIntoNextSave(t *testing.T) {
	home := t.TempDir()
	p, err := acquire(home, "one", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	key := digest([]byte("original"))
	pending := binding{Config: digest([]byte("model")), Thread: "thread"}
	pending.Begin("interrupted", time.Now(), "prompt")
	if err := p.record(key, pending); err != nil {
		t.Fatal(err)
	}
	committed := pending
	committed.Commit(provider.Result{RunID: "interrupted", FinalSequence: 1})
	original := p.index
	p.index = filepath.Join(home, "missing", "sessions.json")
	if err := p.record(key, committed); err == nil {
		t.Fatal("write unexpectedly succeeded")
	}
	p.index = original
	if err := p.record(digest([]byte("other")), binding{Config: pending.Config, Thread: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := p.unlock(); err != nil {
		t.Fatal(err)
	}
	p, err = acquire(home, "one", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer p.unlock()
	b := p.lookup(key)
	if !b.Pending || b.Interrupted == nil || b.Interrupted.RunID != "interrupted" || b.LastCommitted != nil {
		t.Fatal("uncommitted run leaked", b)
	}
}
