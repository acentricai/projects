package machines

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// Existing templates reuse one snapshot name. Until receipts include a
// unique name per build we must also verify the builder and snapshot IDs.
type snapshots interface {
	RunBuild(context.Context, string, string, string, map[string]string, func(string) error) error
	SaveSnapshot(context.Context, string, string, string) error
	Snapshot(context.Context, string) (boat.SavedSnapshot, error)
	DeleteSnapshot(context.Context, string) error
}

func (s *Service) signalTemplates() {
	select {
	case s.templateWake <- struct{}{}:
	default:
	}
}

func (s *Service) pendingTemplates(ctx context.Context) (ids []id.Project, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT project FROM templates WHERE pending=1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p id.Project
			if err := rows.Scan(&p); err != nil {
				return err
			}
			ids = append(ids, p)
		}
		return rows.Err()
	})
	return ids, err
}

// A single supervisor owns each pending project until its worker exits.
// On restart an interrupted script is never executed a second time.
func (s *Service) serveTemplates() {
	ctx := s.life
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	var running sync.Map
	for ctx.Err() == nil {
		ids, _ := s.pendingTemplates(ctx)
		for _, p := range ids {
			if _, busy := running.LoadOrStore(p, true); busy {
				continue
			}
			s.workers.Go(func() {
				err := s.runTemplate(ctx, p)
				running.Delete(p)
				if err == nil {
					s.signalTemplates()
				}
			})
		}
		select {
		case <-ctx.Done():
			return
		case <-s.templateWake:
		case <-ticker.C:
		}
	}
}

func (s *Service) checkpointTemplate(ctx context.Context, p id.Project, t *templateRecord) error {
	return s.db.Write(ctx, func(tx *store.Tx) error { return s.saveTemplate(tx, p, t) })
}

func (s *Service) runTemplate(ctx context.Context, p id.Project) error {
	var t templateRecord
	err := s.db.Read(ctx, func(tx *store.Tx) (err error) {
		t, err = loadTemplate(tx, p)
		if err != nil || t.State != "clearing" {
			return err
		}
		// Clearing prevents new leases. An allocation whose outcome was
		// lost keeps the old lease until cleanup confirms its Machine gone.
		return checkTemplateLease(tx, p, false)
	})
	if err != nil || !t.Busy {
		return err
	}
	switch t.State {
	case "clearing":
		err := s.removeSnapshot(ctx, p, t)
		if t.Deleting {
			if err != nil && !errors.Is(err, errForeignSnapshot) {
				return err
			}
			return s.db.Write(ctx, func(tx *store.Tx) error { _, err := tx.Exec(`DELETE FROM templates WHERE project=?`, p); return err })
		}
		if err == nil {
			t = templateRecord{Template: Template{State: "idle", Revision: t.Revision}}
		} else {
			t.State, t.Error = "failed", "Could not remove the project snapshot. Check Boat and retry."
		}
		return s.finishTemplate(ctx, p, &t, false)
	case "queued":
		t.State = "building"
		if err := s.checkpointTemplate(ctx, p, &t); err != nil {
			return err
		}
		fault.Point("templates/build/claimed")
		if err := s.buildTemplate(ctx, p, &t); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Error = err.Error()
		}
	case "building":
		t.Error = "Core restarted during the build. The script was not rerun."
	}
	if t.State == "saving" {
		if err := s.waitForSnapshot(ctx, p, &t); err != nil {
			return err
		}
	}
	if t.State != "cleaning" {
		t.State = "cleaning"
		if err := s.checkpointTemplate(ctx, p, &t); err != nil {
			return err
		}
	}
	fault.Point("templates/cleanup/before-delete")
	if t.Token != "" {
		if err := s.place.Delete(ctx, places.Ref{ID: t.Builder, Key: t.Token, Asked: t.StartedAt}); err != nil {
			return err
		}
	}
	t.Token, t.Builder, t.Size = "", "", ""
	t.State = "ready"
	if t.Error != "" {
		t.State = "failed"
	}
	return s.finishTemplate(ctx, p, &t, true)
}

// Build timeout does not include reconciliation or cleanup. Only fixed
// diagnostics and an exit status may cross from Boat into the project log.
func (s *Service) buildTemplate(ctx context.Context, p id.Project, t *templateRecord) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	var env map[string]string
	var err error
	if prepare := s.handlers.Templates.Environment; prepare != nil {
		env, err = prepare(ctx)
		if err != nil {
			t.Token = ""
			return errors.New("Could not prepare GitHub access.")
		}
	}
	t.Builder, err = s.place.Create(ctx, places.Ref{Key: t.Token, Asked: t.StartedAt}, places.Options{Size: t.Size})
	if err != nil {
		if errors.Is(err, problem.Denied) || errors.Is(err, problem.Invalid) {
			t.Token = ""
		}
		return errors.New("Could not start the Boat builder.")
	}
	fault.Point("templates/build/allocated")
	if err := s.checkpointTemplate(ctx, p, t); err != nil {
		return errors.New("Could not checkpoint the Boat builder.")
	}
	err = s.place.(snapshots).RunBuild(ctx, t.Builder, t.Token, t.Script, env, func(logs string) error {
		if t.Logs == logs {
			return nil
		}
		t.Logs = logs
		return s.checkpointTemplate(ctx, p, t)
	})
	if err != nil {
		var exit boat.BuildFailure
		if errors.As(err, &exit) {
			return exit
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("Build timed out.")
		}
		return errors.New("Build failed.")
	}
	fault.Point("templates/build/ran")
	t.State, t.SavingAt = "saving", time.Now().UTC()
	if err := s.checkpointTemplate(ctx, p, t); err != nil {
		t.State = "building"
		return errors.New("Could not record the save request.")
	}
	return nil
}

// A stop after checkpointing "saving" may precede the POST or lose its
// reply. Boat makes the name unique, reports the source builder even while
// saving, and rejects concurrent saves under that name. Reconcile first on
// both paths. Never allocate a second builder or repeat the script.
func (s *Service) waitForSnapshot(ctx context.Context, p id.Project, t *templateRecord) error {
	name := templateName(p)
	requested := false
	for {
		snap, err := s.place.(snapshots).Snapshot(ctx, name)
		if err != nil && !errors.Is(err, link.ErrNotFound) {
			return err
		}
		if err == nil && snap.SourceSandboxID == t.Builder {
			requested = true
			switch snap.Status {
			case "ready":
				if snap.SnapshotID == "" {
					return link.ErrUnavailable
				}
				t.SnapshotID, t.ActiveHash = snap.SnapshotID, sha256.Sum256([]byte(t.Script))
				t.BuiltAt, t.Error = time.Now().UTC(), ""
				return nil
			case "failed":
				t.Error = "Boat failed to save the snapshot."
				return nil
			}
		}
		if !requested {
			// Only the project's prior artifact or a vacant name may be used.
			if err == nil && (snap.SnapshotID != t.SnapshotID || snap.Status == "saving" || (t.SnapshotID == "" && snap.Status != "failed")) {
				t.Error = "The Boat snapshot changed outside this project."
				return nil
			}
			requested = true
			t.SavingAt = time.Now().UTC()
			fault.Point("templates/save/before-request")
			// SaveSnapshot verifies that this exact builder is still ours.
			err = s.place.(snapshots).SaveSnapshot(ctx, name, t.Builder, t.Token)
			fault.Point("templates/save/after-request")
			if errors.Is(err, link.ErrNotFound) {
				t.Error = "The template builder is no longer available. Build again."
				return nil
			}
			if err != nil {
				t.Error = "Could not save the Boat snapshot."
				if errors.Is(err, link.ErrDenied) {
					return nil
				}
				// A lost response or save_in_progress conflict may still settle.
			}
			continue
		}
		if snap.Status != "saving" && time.Since(t.SavingAt) > 30*time.Second {
			if t.Error == "" {
				t.Error = "Boat did not publish the new snapshot."
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

var errForeignSnapshot = problem.Conflict.Errorf("snapshot changed outside the project")

func (s *Service) removeSnapshot(ctx context.Context, p id.Project, t templateRecord) error {
	if !t.Active {
		return nil
	}

	name := templateName(p)
	snap, err := s.place.(snapshots).Snapshot(ctx, name)
	if errors.Is(err, link.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if snap.SnapshotID != t.SnapshotID {
		return errForeignSnapshot
	}
	if snap.Status != "ready" {
		return link.ErrUnavailable
	}
	return s.place.(snapshots).DeleteSnapshot(ctx, name)
}

func (s *Service) finishTemplate(ctx context.Context, p id.Project, t *templateRecord, notify bool) error {
	t.Busy = false
	t.Revision++
	fault.Point("templates/finish/before-commit")
	return s.db.Write(ctx, func(tx *store.Tx) error {
		if err := s.saveTemplate(tx, p, t); err != nil {
			return err
		}
		if !notify || s.handlers.Templates.Notice == nil {
			return nil
		}
		msg := "Project template built. Future sandboxes will start from it."
		if t.Error != "" {
			msg = "Project template build failed. " + t.Error + " See tools project template logs."
		}
		return s.handlers.Templates.Notice(tx, p, fmt.Sprintf("template:%s:%d", p, t.Revision), msg)
	})
}
