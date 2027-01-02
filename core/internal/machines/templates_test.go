package machines

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
)

type templateProvider struct {
	places.Service
	notices              []string
	failNotice           bool
	runs, deleted, saves int
	snap                 boat.SavedSnapshot
	failCleanup          bool
}

func (b *templateProvider) Create(_ context.Context, r places.Ref, o places.Options) (string, error) {
	if o.Size != "small" {
		return "", problem.Invalid
	}
	return "bx_" + r.Key, nil
}
func (b *templateProvider) RunBuild(_ context.Context, _, _, script string, env map[string]string, output func(string) error) error {
	b.runs++
	if env["GH_TOKEN"] != "secret" {
		return link.ErrDenied
	}
	if err := output(script + "\n"); err != nil {
		return err
	}
	if script == "exit 3" {
		return errors.New("exit status 3")
	}
	return nil
}
func (b *templateProvider) SaveSnapshot(ctx context.Context, name, id, _ string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.saves++
	b.snap = boat.SavedSnapshot{Name: name, Status: "ready", SourceSandboxID: id, SnapshotID: "s-" + id}
	return link.ErrUnavailable // lost the response
}
func (b *templateProvider) Snapshot(_ context.Context, name string) (boat.SavedSnapshot, error) {
	if b.snap.Name != name {
		return boat.SavedSnapshot{}, link.ErrNotFound
	}
	return b.snap, nil
}
func (b *templateProvider) DeleteSnapshot(_ context.Context, name string) error {
	if b.snap.Name != name {
		return link.ErrNotFound
	}
	b.snap = boat.SavedSnapshot{}
	return nil
}
func (b *templateProvider) Delete(ctx context.Context, _ places.Ref) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if b.failCleanup {
		return problem.Unavailable
	}
	b.deleted++
	return nil
}

const sampleProject id.Project = "pr-aaaaaaaaaaaaaaaaaaaaaaaaaa"

func templateService(db *store.DB, b *templateProvider) *Service {
	s := New(db, events.New(), nil)
	s.place = b
	s.keys.env = "test"
	s.handlers.Templates = TemplateHandlers{
		Project:     func(*store.Tx, id.Project) (string, error) { return "small", nil },
		Environment: func(context.Context) (map[string]string, error) { return map[string]string{"GH_TOKEN": "secret"}, nil },
		Notice: func(tx *store.Tx, p id.Project, key, text string) error {
			if b.failNotice {
				return link.ErrUnavailable
			}
			tx.AfterCommit(func() { b.notices = append(b.notices, text) })
			return nil
		},
	}
	return s
}

func readDraft(t *testing.T, s *Service) (v Template) {
	t.Helper()
	check(t, s.db.Read(t.Context(), func(tx *store.Tx) error { var err error; v, err = s.Template(tx, sampleProject); return err }))
	return v
}
func editDraft(t *testing.T, s *Service, rev int64, action, script, key string, want error) Template {
	t.Helper()
	in := TemplateAction{Revision: rev, Action: action}
	if action == "update" {
		in.Script = &script
	}
	var v Template
	err := s.db.Write(t.Context(), func(tx *store.Tx) error {
		var err error
		v, err = s.ChangeTemplate(tx, sampleProject, in, "owner", key)
		return err
	})
	if !errors.Is(err, want) {
		t.Fatalf("%s: %v, want %v", action, err, want)
	}
	return v
}
func TestTemplateLifecycle(t *testing.T) {
	ctx := t.Context()
	b := new(templateProvider)
	s := templateService(storetest.Open(t, events.Schema, Schema), b)
	change := func(action, script string, want error) Template {
		t.Helper()
		rev := readDraft(t, s).Revision
		return editDraft(t, s, rev, action, script, fmt.Sprintf("%s-%d", action, rev), want)
	}
	first := readDraft(t, s)
	change("build", "", problem.Invalid)
	change("update", "bad\x00", problem.Invalid)
	change("update", strings.Repeat("x", 1<<20+1), problem.Invalid)
	change("update", strings.Repeat("x", 1<<20), nil)
	change("update", "", nil)
	draft := change("update", "echo hello", nil)
	if !draft.Changed || draft.Active || b.runs != 0 {
		t.Fatal("editing built a template")
	}
	editDraft(t, s, first.Revision, "clear", "", "stale", problem.Conflict)
	change("build", "", nil)
	change("build", "", problem.Conflict)
	change("clear", "", problem.Conflict)
	change("update", "another script", problem.Conflict)
	run := func() error { return s.runTemplate(ctx, sampleProject) }
	b.failCleanup = true
	if err := run(); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	b.failCleanup = false
	b.failNotice = true
	if err := run(); !errors.Is(err, link.ErrUnavailable) || !readDraft(t, s).Busy {
		t.Fatal("notice did not roll back settlement", err)
	}
	b.failNotice = false
	check(t, run())
	v := readDraft(t, s)
	if v.Busy || !v.Active || v.Changed || v.BuiltAt.IsZero() || b.runs != 1 || b.saves != 1 || v.Logs != "echo hello\n" {
		t.Fatal("failed to reconcile save", v)
	}
	replay := editDraft(t, s, draft.Revision, "build", "", fmt.Sprintf("build-%d", draft.Revision), nil)
	if replay.Busy || replay.Revision != v.Revision {
		t.Fatal("duplicate build")
	}
	change("update", "exit 3", nil)
	change("build", "", nil)
	check(t, run())
	w := readDraft(t, s)
	if !w.Active || w.State != "failed" || !w.Changed || !w.BuiltAt.Equal(v.BuiltAt) || b.saves != 1 {
		t.Fatal("failed build disturbed active template")
	}
	if len(b.notices) != 2 || !strings.Contains(b.notices[1], "failed") {
		t.Fatal("missing notices")
	}
	// The allocation lease survives a failed create, until a disk ID or
	// confirmed cleanup is committed. A reset cannot steal it.
	var m id.Machine
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		m, err = s.Reserve(tx, Spec{Project: sampleProject})
		if err != nil {
			return err
		}
		name, err := activeTemplate(tx, m, sampleProject)
		if err != nil {
			return err
		}
		if name != b.snap.Name {
			t.Error("wrong snapshot")
		}
		_, err = tx.Exec(`UPDATE machines SET snapshot=? WHERE id=?`, name, m)
		return err
	}))
	change("clear", "", problem.Conflict)
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, m) }))
	change("clear", "", nil)
	if err := s.db.Read(ctx, func(tx *store.Tx) error { _, err := activeTemplate(tx, "new", sampleProject); return err }); !errors.Is(err, errClearing) {
		t.Fatal("allocation raced clear", err)
	}
	check(t, run())
	if w := readDraft(t, s); w.Active || w.Script != "" || b.snap.Name != "" || w.Changed || len(b.notices) != 2 {
		t.Fatal("reset failed")
	}
}

func TestTemplateRecovery(t *testing.T) {
	for _, point := range []string{"build/claimed", "build/allocated", "build/ran", "save/before-request", "save/after-request", "cleanup/before-delete", "finish/before-commit"} {
		t.Run(point, func(t *testing.T) {
			dir := storetest.Dir(t)
			b := new(templateProvider)
			open := func() *Service {
				db, err := store.Open(t.Context(), dir, events.Schema, Schema)
				check(t, err)
				return templateService(db, b)
			}
			s := open()
			v := editDraft(t, s, 1, "update", "echo once", "a", nil)
			editDraft(t, s, v.Revision, "build", "", "b", nil)
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			at, release := faulttest.Block(t, "templates/"+point)
			defer release()
			done := make(chan error, 1)
			go func() { done <- s.runTemplate(ctx, sampleProject) }()
			select {
			case <-at:
			case err := <-done:
				t.Fatal("stopped early", err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			stop()
			release()
			<-done
			check(t, s.db.Close())
			s = open()
			defer s.db.Close()
			if point == "save/before-request" {
				check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
					r, err := loadTemplate(tx, sampleProject)
					if err != nil {
						return err
					}
					r.SavingAt = time.Now().Add(-time.Minute)
					return s.saveTemplate(tx, sampleProject, &r)
				}))
			}
			runs, saves := b.runs, b.saves
			check(t, s.runTemplate(t.Context(), sampleProject))
			v = readDraft(t, s)
			if point == "save/before-request" {
				if saves != 0 {
					t.Fatal("request was sent before the interruption")
				}
				saves = 1 // recover by publishing the same builder, never rerunning the script
			}
			if v.Busy || v.Active != (saves == 1) || b.runs != runs || b.saves != saves || len(b.notices) != 1 || b.deleted < 1 {
				t.Fatalf("repeated or lost build: %+v", v)
			}
			if v.Active {
				b.snap.SnapshotID = "external"
				check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.DeleteTemplate(tx, sampleProject) }))
				check(t, s.runTemplate(t.Context(), sampleProject))
				if b.snap.Name == "" {
					t.Fatal("deleted a foreign snapshot")
				}
			}
		})
	}
}

// A fresh reservation captures its setup and size immediately, but the
// snapshot is selected later, after any in-flight clear finishes.
type watchAllocation struct {
	*templateProvider
	from chan string
}

func (b watchAllocation) Create(_ context.Context, _ places.Ref, o places.Options) (string, error) {
	b.from <- o.Template
	return "", problem.Unavailable
}

func TestAllocationWaitsForClear(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b := new(templateProvider)
	s := templateService(storetest.Open(t, events.Schema, Schema), b)
	v := editDraft(t, s, 1, "update", "echo draft", "edit", nil)
	editDraft(t, s, v.Revision, "build", "", "build", nil)
	check(t, s.runTemplate(ctx, sampleProject))
	var r record
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		m, err := s.Reserve(tx, Spec{Project: sampleProject})
		if err != nil {
			return err
		}
		if err := s.Provision(tx, m); err != nil {
			return err
		}
		r, err = load(tx, m)
		return err
	}))
	editDraft(t, s, readDraft(t, s).Revision, "clear", "", "clear", nil)
	waiting, from := make(chan struct{}, 1), make(chan string, 1)
	s.place = watchAllocation{b, from}
	s.handlers.Installer = newSandbox(t)
	s.handlers.Template = func(tx *store.Tx, m id.Machine, p id.Project) (string, error) {
		name, err := activeTemplate(tx, m, p)
		if errors.Is(err, errClearing) {
			waiting <- struct{}{}
		}
		return name, err
	}
	done := make(chan struct{})
	go func() { defer close(done); s.prepare(ctx, &r) }()
	select {
	case <-waiting:
	case <-done:
		t.Fatal("did not wait")
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	check(t, s.runTemplate(ctx, sampleProject))
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case snapshot := <-from:
		if snapshot != "" {
			t.Fatal("used a cleared template")
		}
	default:
		t.Fatal("allocation did not resume")
	}
}

func TestTemplateSavingOverPriorSnapshot(t *testing.T) {
	for _, tc := range []struct {
		name, artifact, source, status string
		saves                          int
		ready                          bool
	}{
		{"previous", "old", "previous", "ready", 1, true},
		{"foreign", "external", "another", "ready", 0, false},
		{"failed", "", "builder", "failed", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			b := &templateProvider{snap: boat.SavedSnapshot{Name: templateName(sampleProject), SnapshotID: tc.artifact, SourceSandboxID: tc.source, Status: tc.status}}
			s := templateService(storetest.Open(t, events.Schema, Schema), b)
			rec := templateRecord{Template: Template{State: "saving", Revision: 3, Busy: true, Script: "true"}, Builder: "builder", Token: "owned", SnapshotID: "old", SavingAt: time.Now().Add(-time.Minute)}
			check(t, s.checkpointTemplate(ctx, sampleProject, &rec))
			check(t, s.runTemplate(ctx, sampleProject))
			v := readDraft(t, s)
			if !v.Active || v.Busy || (v.State == "ready") != tc.ready || b.runs != 0 || b.saves != tc.saves || b.deleted != 1 {
				t.Fatalf("unexpected save recovery: %+v saves=%d", v, b.saves)
			}
		})
	}
}
