package checkpoint

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

func TestReceiptOwnershipAndPersistence(t *testing.T) {
	r := Record{}
	result := provider.Result{RunID: "one", FinalSequence: 5, Text: "PRIVATE RESPONSE", Usage: &provider.Usage{InputTokens: new(int64(13)), CachedInputTokens: new(int64(0)), CacheWriteTokens: new(int64(7))}}
	result.Context = &provider.ContextUsage{Basis: provider.ContextSessionEstimate, UsedTokens: 12, WindowTokens: 100, AutoCompactAt: new(int64(90))}
	r.Commit(result)
	result.Context.UsedTokens = 80
	*result.Context.AutoCompactAt = 81
	*result.Usage.InputTokens = 99
	*result.Usage.CacheWriteTokens = 91
	r.Begin("two", time.Now().UTC(), UUID())
	s := r.Status("a", "model")
	s.LastCommitted.Context.UsedTokens = 80
	*s.LastCommitted.Context.AutoCompactAt = 82
	*s.LastCommitted.Usage.InputTokens = 100
	*s.LastCommitted.Usage.CacheWriteTokens = 92
	s.Interrupted.RunID = "mutated"
	if !r.Valid() || r.Interrupted.RunID != "two" || *r.LastCommitted.Usage.InputTokens != 13 {
		t.Fatal("aliased receipt")
	}
	path := filepath.Join(t.TempDir(), "receipt")
	if err := Write(path, r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), result.Text) {
		t.Fatal("checkpoint contained response or was unreadable", err)
	}
	var read Record
	if err := Decode(path, data, &read); err != nil {
		t.Fatal(err)
	}
	if !read.Valid() || read.PromptID != r.PromptID || read.LastCommitted.Usage.OutputTokens != nil || *read.LastCommitted.Usage.CachedInputTokens != 0 || *read.LastCommitted.Usage.CacheWriteTokens != 7 {
		t.Fatal(read)
	}
	if c := read.LastCommitted.Context; c == nil || c.UsedTokens != 12 || c.AutoCompactAt == nil || *c.AutoCompactAt != 90 {
		t.Fatal("aliased or lost context", c)
	}
	read.ClearPending()
	if read.LastCommitted.RunID != "one" || read.Interrupted != nil || read.Pending || read.PromptID != "" {
		t.Fatal(read)
	}
	if err := Write(path, read); err != nil {
		t.Fatal(err)
	}
	if err := Write(path, make(chan int)); err == nil {
		t.Fatal("accepted unserializable receipt")
	}
	if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "two") {
		t.Fatal("failed to replace the prior receipt", err)
	}
	if err := Remove(path); err != nil {
		t.Fatal(err)
	}
	if files, err := os.ReadDir(filepath.Dir(path)); err != nil || len(files) > 0 {
		t.Fatal(files, err)
	}
}

func TestContextFollowsReceipt(t *testing.T) {
	var r Record
	result := provider.Result{RunID: "first", FinalSequence: 1, Context: &provider.ContextUsage{Basis: provider.ContextLastResponse, UsedTokens: 8, WindowTokens: 10}}
	r.Commit(result)
	r.LastCommitted.Context.WindowTokens = 0
	if r.Valid() {
		t.Fatal("accepted malformed context")
	}
	r.Commit(result)
	r.Commit(provider.Result{RunID: "second", FinalSequence: 1})
	if !r.Valid() || r.LastCommitted.Context != nil {
		t.Fatal("reused stale measurement")
	}
	r.Adopt(result)
	if !r.Valid() || r.LastCommitted.Context != nil {
		t.Fatal("adopted a measurement from replay")
	}
}

func TestInvalidAndLegacyReceipts(t *testing.T) {
	for _, r := range []Record{
		{Interrupted: &provider.InterruptedRun{RunID: "one", StartedAt: time.Now()}},
		{Pending: true, Interrupted: &provider.InterruptedRun{}},
		{LastCommitted: &provider.RunCheckpoint{RunID: "one", CompletedAt: time.Now()}},
		{PromptID: UUID()},
	} {
		if r.Valid() {
			t.Fatalf("accepted %+v", r)
		}
	}
	for _, pending := range []bool{false, true} {
		r := Record{Pending: pending}
		s := r.Status("old", "")
		if !r.Valid() || s.Interrupted != nil || s.LastCommitted != nil || (s.State == provider.SessionRecoveryRequired) != pending {
			t.Fatal(s)
		}
	}
}

func TestCheckpointCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "binding.json")
	var r Record
	r.Begin("pending", time.Now(), UUID())
	if err := Write(path, r); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, broken := range [][]byte{
		nil, data[:len(data)/2],
		bytes.Replace(data, []byte("pending"), []byte("changed"), 1),
		bytes.Replace(data, []byte(`"Version":1`), []byte(`"Version":2`), 1),
		append([]byte(`{"Version":1,`), data[1:]...),
	} {
		if Decode(path, broken, &Record{}) == nil {
			t.Fatal("accepted corrupt checkpoint")
		}
	}
	if Decode("another.json", data, &Record{}) == nil {
		t.Fatal("accepted a swapped checkpoint")
	}
}

func TestSteerReceiptOwnership(t *testing.T) {
	var r Record
	r.Begin("run", time.Now(), "prompt")
	r.SteerLog = []SteerIntent{{Receipt: provider.SteerReceipt{MessageID: "m", AttemptID: "a", State: provider.SteerAccepted}, Digest: TextDigest("private"), ClientID: "native"}}
	if !r.Valid() {
		t.Fatal("pending intent rejected")
	}
	r.SteerLog = append(r.SteerLog, r.SteerLog[0])
	if r.Valid() {
		t.Fatal("duplicated intent accepted")
	}
	r.SteerLog = r.SteerLog[:1]
	r.SteerLog[0].Receipt.State = provider.SteerRecorded
	r.Commit(provider.Result{RunID: "run", FinalSequence: 2})
	if !r.Valid() || len(r.SteerLog) != 0 || len(r.LastCommitted.Steers) != 1 {
		t.Fatal(r)
	}
	s := r.Status("session", "model")
	s.LastCommitted.Steers[0].State = provider.SteerAccepted
	if r.LastCommitted.Steers[0].State != provider.SteerRecorded {
		t.Fatal("status mutated durable receipt")
	}
	if (Record{LastCommitted: s.LastCommitted}).Valid() {
		t.Fatal("unresolved intent on committed receipt")
	}
}

func TestCompactionReceipts(t *testing.T) {
	attempt := &provider.CompactionAttempt{OperationID: "m1", StartedAt: time.Now()}
	r := Record{Pending: true, Compaction: attempt}
	if r.Valid() {
		t.Fatal("accepted compaction without a committed run")
	}
	r.Commit(provider.Result{RunID: "r", FinalSequence: 1})
	r.Compaction = attempt
	if r.Valid() {
		t.Fatal("accepted compaction without pending marker")
	}
	r.Pending = true
	r.LastCompaction = &provider.CompactResult{OperationID: "m0", CompletedAt: time.Now(), Usage: &provider.Usage{InputTokens: new(int64(40))}, Context: &provider.ContextUsage{Basis: provider.ContextSessionEstimate, WindowTokens: 200, AutoCompactAt: new(int64(120))}}
	s := r.Status("session", "model")
	s.Compaction.OperationID = ""
	*s.LastCompaction.Usage.InputTokens = 50
	*s.LastCompaction.Context.AutoCompactAt = 150
	if !r.Valid() || *r.LastCompaction.Usage.InputTokens != 40 || *r.LastCompaction.Context.AutoCompactAt != 120 {
		t.Fatal("aliased status")
	}
	r.Begin("next", time.Now(), UUID())
	if r.Valid() {
		t.Fatal("simultaneous run and compaction")
	}
}

func TestAdoptionPreservesOnlyRequestedSettings(t *testing.T) {
	r := Record{}
	req := provider.Request{ConfigRevision: 4, Settings: provider.Settings{Speed: provider.SpeedFast, Reasoning: provider.ReasoningHigh}}
	r.BeginRequest(req, "recover", time.Now().UTC(), UUID())
	res := r.Adopt(provider.Result{RunID: "recover", FinalSequence: 1, EffectiveSettings: &provider.EffectiveSettings{Speed: provider.SpeedFast}})
	if !r.Valid() || r.LastCommitted.EffectiveSettings != nil || res.EffectiveSettings != nil || res.ConfigRevision != 4 || res.Settings != req.Settings || r.LastCommitted.Settings != req.Settings {
		t.Fatal("adoption lost requested settings or invented confirmation")
	}
}
