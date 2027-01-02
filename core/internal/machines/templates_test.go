package machines

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
)

type templateProvider struct {
	places.Service
	notices              []string
	failNotice           bool
	runs, deleted, saves int
	snaps                map[string]places.Progress
	last                 string
	failForget           bool
	failCleanup          bool
}

func (b *templateProvider) Create(_ context.Context, r places.Ref, o places.Options) (string, error) {
	if o.Size != "small" {
		return "", problem.Invalid
	}
	return "bx_" + r.Key, nil
}
func (b *templateProvider) Run(_ context.Context, _ places.Ref, script string, env map[string]string, output func(string) error) error {
	b.runs++
	if env["GH_TOKEN"] != "secret" {
		return problem.Denied
	}
	if err := output(script + "\n"); err != nil {
		return err
	}
	if script == "exit 3" {
		return places.ExitError{Code: 3}
	}
	return nil
}
func (b *templateProvider) Save(ctx context.Context, r places.Ref, name string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.saves++
	if b.snaps == nil {
		b.snaps = make(map[string]places.Progress)
	}
	if b.snaps[name] != "" || r.ID != "bx_"+r.Key {
		return problem.Conflict
	}
	b.last = name
	b.snaps[name] = places.Saved
	return problem.Unavailable // lost the response
}
func (b *templateProvider) Saved(_ context.Context, name string) (places.Progress, error) {
	if progress, ok := b.snaps[name]; ok {
		return progress, nil
	}
	return "", problem.NotFound
}
func (b *templateProvider) Forget(_ context.Context, name string) error {
	if b.failForget {
		return problem.Unavailable
	}
	delete(b.snaps, name)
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

func templateService(t *testing.T, db *store.DB, b *templateProvider) (*Service, templateKey) {
	t.Helper()
	s := New(db, events.New(), nil, placestest.Config())
	place := s.usePlace(t, b)
	s.handlers.Templates = TemplateHandlers{
		Project:     func(*store.Tx, id.Project, id.Place) (string, string, error) { return "small", "", nil },
		Environment: func(context.Context) (map[string]string, error) { return map[string]string{"GH_TOKEN": "secret"}, nil },
		Notice: func(tx *store.Tx, p id.Project, place id.Place, key, text string) error {
			if b.failNotice {
				return problem.Unavailable
			}
			tx.AfterCommit(func() { b.notices = append(b.notices, text) })
			return nil
		},
	}
	return s, templateKey{sampleProject, place}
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
	s, k := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), b)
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
	run := func() error { return s.runTemplate(ctx, k) }
	b.failCleanup = true
	if err := run(); !errors.Is(err, problem.Unavailable) {
		t.Fatal(err)
	}
	b.failCleanup = false
	b.failNotice = true
	if err := run(); !errors.Is(err, problem.Unavailable) || !readDraft(t, s).Busy {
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
		name, err := activeTemplate(tx, m, sampleProject, k.place)
		if err != nil {
			return err
		}
		if name != b.last || b.snaps[name] != places.Saved {
			t.Error("wrong snapshot")
		}
		_, err = tx.Exec(`UPDATE machines SET snapshot=? WHERE id=?`, name, m)
		return err
	}))
	change("clear", "", problem.Conflict)
	check(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.Remove(tx, m) }))
	change("clear", "", nil)
	if err := s.db.Read(ctx, func(tx *store.Tx) error { _, err := activeTemplate(tx, "new", sampleProject, k.place); return err }); !errors.Is(err, errClearing) {
		t.Fatal("allocation raced clear", err)
	}
	check(t, run())
	if w := readDraft(t, s); w.Active || w.Script != "" || len(b.snaps) != 0 || w.Changed || len(b.notices) != 2 {
		t.Fatal("reset failed")
	}
}

func TestTemplateRecovery(t *testing.T) {
	for _, point := range []string{"build/claimed", "build/allocated", "build/ran", "save/before-request", "save/after-request", "cleanup/before-delete", "finish/before-commit"} {
		t.Run(point, func(t *testing.T) {
			dir := storetest.Dir(t)
			b := new(templateProvider)
			open := func() (*Service, templateKey) {
				db, err := store.Open(t.Context(), dir, events.Schema, places.Schema, Schema)
				check(t, err)
				return templateService(t, db, b)
			}
			s, k := open()
			v := editDraft(t, s, 1, "update", "echo once", "a", nil)
			editDraft(t, s, v.Revision, "build", "", "b", nil)
			ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
			defer stop()
			at, release := faulttest.Block(t, "templates/"+point)
			defer release()
			done := make(chan error, 1)
			go func() { done <- s.runTemplate(ctx, k) }()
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
			s, k = open()
			defer s.db.Close()
			if point == "save/before-request" {
				check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
					r, err := loadTemplate(tx, k)
					if err != nil {
						return err
					}
					r.SavingAt = time.Now().Add(-time.Minute)
					return s.saveTemplate(tx, k, &r)
				}))
			}
			runs, saves := b.runs, b.saves
			check(t, s.runTemplate(t.Context(), k))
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
				b.snaps["unrelated"] = places.Saved
				check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.DeleteTemplate(tx, sampleProject) }))
				check(t, s.runTemplate(t.Context(), k))
				if len(b.snaps) != 1 || b.snaps["unrelated"] != places.Saved {
					t.Fatal("project cleanup did not remove exactly its own snapshot")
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
	s, k := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), b)
	v := editDraft(t, s, 1, "update", "echo draft", "edit", nil)
	editDraft(t, s, v.Revision, "build", "", "build", nil)
	check(t, s.runTemplate(ctx, k))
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
	s.usePlace(t, watchAllocation{b, from})
	s.handlers.Installer = newSandbox(t)
	s.handlers.Template = func(tx *store.Tx, m id.Machine, p id.Project, place id.Place) (string, error) {
		name, err := activeTemplate(tx, m, p, place)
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
	check(t, s.runTemplate(ctx, k))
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
	for _, progress := range []places.Progress{places.Saved, places.Failed} {
		t.Run(string(progress), func(t *testing.T) {
			ctx := t.Context()
			old := "harness-" + string(sampleProject)
			b := &templateProvider{snaps: map[string]places.Progress{old: places.Saved, "build-new": progress}}
			s, k := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), b)
			rec := templateRecord{Template: Template{State: "saving", Revision: 3, Busy: true, Script: "true"}, Builder: "builder", Token: "build-new", Name: old}
			check(t, s.checkpointTemplate(ctx, k, &rec))
			check(t, s.runTemplate(ctx, k))
			v := readDraft(t, s)
			want := old
			if progress == places.Saved {
				want = rec.Token
			}
			if !v.Active || v.Busy || (v.State == "ready") != (progress == places.Saved) || len(b.snaps) != 1 || b.snaps[want] != places.Saved || b.runs != 0 || b.saves != 0 || b.deleted != 1 {
				t.Fatalf("unexpected save recovery: %+v snapshots=%v", v, b.snaps)
			}
		})
	}
}

// A Machine that lost its allocation reply keeps the original name. Further
// builds and new allocations need not wait for that Machine to recover.
func TestTemplateRetiresLeasedLegacyName(t *testing.T) {
	ctx := t.Context()
	old := "harness-" + string(sampleProject)
	b := &templateProvider{snaps: map[string]places.Progress{old: places.Saved}}
	dir := storetest.Dir(t)
	open := func() (*Service, templateKey) {
		db, err := store.Open(ctx, dir, events.Schema, places.Schema, Schema)
		check(t, err)
		return templateService(t, db, b)
	}
	s, k := open()
	check(t, s.checkpointTemplate(ctx, k, &templateRecord{Template: Template{State: "ready", Revision: 2, Script: "true"}, Name: old}))
	current := func() (name string) {
		t.Helper()
		check(t, s.db.Read(ctx, func(tx *store.Tx) (err error) {
			name, err = activeTemplate(tx, "new", sampleProject, k.place)
			return err
		}))
		return name
	}
	if current() != old {
		t.Fatal("lost the legacy snapshot")
	}
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		m, err := s.Reserve(tx, Spec{Project: sampleProject})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE machines SET snapshot=? WHERE id=?`, old, m)
		return err
	}))
	valid := regexp.MustCompile(`^build-[a-z0-9-]{1,57}$`)
	var first string
	for _, key := range []string{"first", "second"} {
		editDraft(t, s, readDraft(t, s).Revision, "build", "", key, nil)
		if err := s.runTemplate(ctx, k); !errors.Is(err, problem.Conflict) {
			t.Fatal("expected the old lease to block retirement", err)
		}
		if readDraft(t, s).Busy || !valid.MatchString(b.last) || first == b.last || current() != b.last || b.snaps[old] != places.Saved || b.snaps[b.last] != places.Saved || len(b.snaps) != 2 {
			t.Fatalf("replacement failed: %v", b.snaps)
		}
		first = b.last
	}
	check(t, s.db.Close())
	s, k = open()
	defer s.db.Close()
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machines SET snapshot='' WHERE snapshot=?`, old)
		return err
	}))
	b.failForget = true
	if err := s.runTemplate(ctx, k); !errors.Is(err, problem.Unavailable) {
		t.Fatal("missing cleanup retry", err)
	}
	b.failForget = false
	pending, err := s.pendingTemplates(ctx)
	check(t, err)
	if len(pending) != 1 || pending[0] != k {
		t.Fatal("lost retirement intent")
	}
	at, release := faulttest.Block(t, "templates/retire/after-forget")
	defer release()
	done := make(chan error, 1)
	go func() { done <- s.runTemplate(ctx, k) }()
	select {
	case <-at:
	case err := <-done:
		t.Fatal("missing retirement", err)
	}
	editDraft(t, s, readDraft(t, s).Revision, "update", "echo edited", "edit", nil)
	release()
	check(t, <-done)
	pending, err = s.pendingTemplates(ctx)
	check(t, err)
	if len(pending) != 0 || readDraft(t, s).Script != "echo edited" || current() != b.last || len(b.snaps) != 1 || b.snaps[b.last] != places.Saved || b.saves != 2 || len(b.notices) != 2 {
		t.Fatal("retirement disturbed the new template or lost an edit")
	}
}

func TestTemplateBeforeConnection(t *testing.T) {
	s := New(storetest.Open(t, events.Schema, places.Schema, Schema), events.New(), nil, placestest.Config())
	s.handlers.Templates.Project = func(*store.Tx, id.Project, id.Place) (string, string, error) { return "", "", nil }
	if v := readDraft(t, s); v.State != "idle" || v.Revision != 1 {
		t.Fatal("missing initial draft")
	}
	v := editDraft(t, s, 1, "update", "echo test", "edit", nil)
	editDraft(t, s, v.Revision, "build", "", "offline", problem.Unavailable)
	b := new(templateProvider)
	place := s.usePlace(t, b)
	if readDraft(t, s).Script != v.Script {
		t.Fatal("connecting lost the draft")
	}
	editDraft(t, s, v.Revision, "build", "", "connected", nil)
	s.handlers.Templates.Environment = func(context.Context) (map[string]string, error) { return map[string]string{"GH_TOKEN": "secret"}, nil }
	check(t, s.runTemplate(t.Context(), templateKey{sampleProject, place}))
	if !readDraft(t, s).Active {
		t.Fatal("build with default size failed")
	}
}

func TestTemplateSelection(t *testing.T) {
	ctx := t.Context()
	first, second := new(templateProvider), new(templateProvider)
	s, k := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), first)
	other := id.New[id.Place]()
	var unsupported id.Place
	check(t, s.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO places(id,provider,name,credential) VALUES(?,'test','Other','second')`, other); err != nil {
			return err
		}
		var err error
		unsupported, err = s.registry.Enroll(tx, id.New[id.Machine](), id.New[id.Host]())
		return err
	}))
	s.registry.Open = func(key string) places.Service {
		if key == "second" {
			return second
		}
		return first
	}
	s.handlers.Templates.Project = func(_ *store.Tx, _ id.Project, at id.Place) (string, string, error) {
		if at == other {
			return "small", "", nil
		}
		return "large", "", nil
	}
	change := func(in TemplateAction, key string, want error) {
		t.Helper()
		err := s.db.Write(ctx, func(tx *store.Tx) error {
			_, err := s.ChangeTemplate(tx, k.project, in, "owner", key)
			return err
		})
		if !errors.Is(err, want) {
			t.Fatalf("%s: %v, want %v", key, err, want)
		}
	}
	editDraft(t, s, 1, "update", "echo first", "first", nil)
	in := TemplateAction{Place: other, Action: "update", Revision: 1, Script: new("echo second")}
	change(in, "second", nil)
	in.Place = k.place
	change(in, "second", store.ErrConflict)
	in.Place = unsupported
	change(in, "unsupported", problem.Invalid)
	build := TemplateAction{Place: other, Action: "build", Revision: 2}
	change(build, "build", nil)
	check(t, s.runTemplate(ctx, templateKey{k.project, other}))
	change(build, "build", nil)
	v := readDraft(t, s)
	if first.runs != 0 || v.Script != "echo first" || v.Active || v.Revision != 2 {
		t.Fatal("wrong place modified")
	}
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		if s.SupportsTemplates(tx, unsupported) {
			t.Error("exposed templates on an unsupported place")
		}
		if _, err := s.TemplateAt(tx, k.project, unsupported); !errors.Is(err, problem.Invalid) {
			t.Error("read unsupported template", err)
		}
		v, err := s.TemplateAt(tx, k.project, other)
		if err == nil && (!v.Active || v.Busy || v.Logs != "echo second\n" || second.runs != 1 || second.saves != 1) {
			t.Errorf("wrong build result: %+v", v)
		}
		return err
	}))
}

func TestTemplateLegacyReceipt(t *testing.T) {
	s, k := templateService(t, storetest.Open(t, events.Schema, places.Schema, Schema), new(templateProvider))
	// Requests before place selection had only these three fields and
	// stored the project ID as their result.
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		r := store.Request{Scope: string(k.project), Actor: "owner", Operation: "templates.change", Key: "old",
			Digest: sha256.Sum256([]byte(`{"Action":"update","Revision":1,"Script":"echo old"}`))}
		return store.Save(tx, r, string(k.project))
	}))
	current := editDraft(t, s, 1, "update", "echo current", "new", nil)
	if editDraft(t, s, 1, "update", "echo old", "old", nil) != current {
		t.Fatal("legacy replay overwrote the current draft")
	}
}
