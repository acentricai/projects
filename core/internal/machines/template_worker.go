package machines

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

type templatePlace interface {
	places.Service
	places.Templates
}

func (s *Service) signalTemplates() {
	select {
	case s.templateWake <- struct{}{}:
	default:
	}
}

func (s *Service) pendingTemplates(ctx context.Context) (ids []templateKey, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT project,place FROM templates WHERE pending=1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k templateKey
			if err := rows.Scan(&k.project, &k.place); err != nil {
				return err
			}
			ids = append(ids, k)
		}
		return rows.Err()
	})
	return ids, err
}

// A single supervisor owns each pending template until its worker exits.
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

func (s *Service) checkpointTemplate(ctx context.Context, k templateKey, t *templateRecord) error {
	return s.db.Write(ctx, func(tx *store.Tx) error { return s.saveTemplate(tx, k, t) })
}

func (s *Service) runTemplate(ctx context.Context, k templateKey) error {
	var t templateRecord
	err := s.db.Read(ctx, func(tx *store.Tx) (err error) {
		t, err = loadTemplate(tx, k)
		return err
	})
	if err != nil || !t.Busy && len(t.Retiring) == 0 {
		return err
	}
	service, err := s.connection(ctx, k.place)
	if err != nil {
		return err
	}
	place, ok := service.(templatePlace)
	if !ok {
		return problem.Invalid.Errorf("this place cannot build templates")
	}
	if !t.Busy {
		return s.retireSnapshots(ctx, k, place, t.Retiring)
	}
	switch t.State {
	case "clearing":
		if t.Active {
			if err := s.forgetSnapshot(ctx, k, place, t.Name); err != nil {
				return err
			}
		}
		if t.Deleting {
			if err := s.retireSnapshots(ctx, k, place, t.Retiring); err != nil {
				return err
			}
			return s.db.Write(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM templates WHERE project=? AND place=?`, k.project, k.place)
				return err
			})
		}
		t = templateRecord{Template: Template{State: "idle", Revision: t.Revision}, Retiring: t.Retiring}
		return s.finishTemplate(ctx, k, &t, false)
	case "queued":
		t.State = "building"
		if err := s.checkpointTemplate(ctx, k, &t); err != nil {
			return err
		}
		fault.Point("templates/build/claimed")
		if err := s.buildTemplate(ctx, k, place, &t); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			t.Error = err.Error()
		}
	case "building":
		if t.Error == "" {
			t.Error = "Core restarted during the build. The script was not rerun."
		}
	}
	if t.State == "saving" {
		if err := waitForSnapshot(ctx, place, &t); err != nil {
			return err
		}
	}
	if t.State != "cleaning" {
		t.State = "cleaning"
		if err := s.checkpointTemplate(ctx, k, &t); err != nil {
			return err
		}
	}
	fault.Point("templates/cleanup/before-delete")
	if t.Token != "" {
		if err := place.Delete(ctx, t.ref()); err != nil {
			return err
		}
	}
	t.Token, t.Builder, t.Size = "", "", ""
	t.State = "ready"
	if t.Error != "" {
		t.State = "failed"
	}
	if err := s.finishTemplate(ctx, k, &t, true); err != nil {
		return err
	}
	return s.retireSnapshots(ctx, k, place, t.Retiring)
}

func (t templateRecord) ref() places.Ref {
	return places.Ref{ID: t.Builder, Key: t.Token, Asked: t.StartedAt}
}

// Build timeout does not include reconciliation or cleanup. Only fixed
// diagnostics and an exit status may cross from a place into the project log.
func (s *Service) buildTemplate(ctx context.Context, k templateKey, place templatePlace, t *templateRecord) error {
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
	t.Builder, err = place.Create(ctx, t.ref(), places.Options{Size: t.Size})
	if err != nil {
		if errors.Is(err, problem.Denied) || errors.Is(err, problem.Invalid) {
			t.Token = ""
		}
		return errors.New("Could not start the template builder.")
	}
	fault.Point("templates/build/allocated")
	if err := s.checkpointTemplate(ctx, k, t); err != nil {
		return errors.New("Could not checkpoint the template builder.")
	}
	err = place.Run(ctx, t.ref(), t.Script, env, func(logs string) error {
		if t.Logs == logs {
			return nil
		}
		t.Logs = logs
		return s.checkpointTemplate(ctx, k, t)
	})
	if err != nil {
		var exit places.ExitError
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
	if err := s.checkpointTemplate(ctx, k, t); err != nil {
		t.State = "building"
		return errors.New("Could not record the save request.")
	}
	return nil
}

// A stop after checkpointing "saving" may precede the request or lose its
// reply. Reconcile this build's private name before asking to save it.
// Never allocate a second builder or repeat the script.
func waitForSnapshot(ctx context.Context, place places.Templates, t *templateRecord) error {
	requested := false
	for {
		progress, err := place.Saved(ctx, t.Token)
		switch {
		case errors.Is(err, problem.NotFound):
			if !requested {
				requested = true
				t.SavingAt = time.Now().UTC()
				fault.Point("templates/save/before-request")
				err = place.Save(ctx, t.ref(), t.Token)
				fault.Point("templates/save/after-request")
				switch {
				case errors.Is(err, problem.NotFound):
					t.Error = "The template builder is no longer available. Build again."
					return nil
				case errors.Is(err, problem.Denied), errors.Is(err, problem.Invalid), errors.Is(err, problem.Conflict):
					t.Error = "Could not save the snapshot."
					return nil
				}
				// A lost response may still settle.
				continue
			}
			if time.Since(t.SavingAt) > 30*time.Second {
				t.Error = "The place did not publish the new snapshot."
				t.Retiring = append(t.Retiring, t.Token)
				return nil
			}
		case err != nil:
			return err
		case progress == places.Saved:
			if t.Name != "" {
				t.Retiring = append(t.Retiring, t.Name)
			}
			t.Name, t.ActiveHash = t.Token, sha256.Sum256([]byte(t.Script))
			t.BuiltAt, t.Error = time.Now().UTC(), ""
			return nil
		case progress == places.Failed:
			t.Error = "Could not save the snapshot."
			t.Retiring = append(t.Retiring, t.Token)
			return nil
		case progress == places.Saving:
			requested = true
		default:
			return problem.Unavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// Only clearing or replaced names reach here. Neither can acquire another
// lease after the check. Lost allocation replies keep theirs until cleanup.
func (s *Service) forgetSnapshot(ctx context.Context, k templateKey, place places.Templates, name string) error {
	if err := s.db.Read(ctx, func(tx *store.Tx) error {
		return checkTemplateLease(tx, k.project, name, false)
	}); err != nil {
		return err
	}
	return place.Forget(ctx, name)
}

// Only this worker changes the retirement list. A long-lived lease on one
// name must not hold up the others, a new build, or new allocations.
func (s *Service) retireSnapshots(ctx context.Context, k templateKey, place places.Templates, names []string) error {
	var pending []string
	var first error
	for _, name := range names {
		if err := s.forgetSnapshot(ctx, k, place, name); err != nil {
			pending = append(pending, name)
			if first == nil {
				first = err
			}
		}
	}
	if len(pending) == len(names) {
		return first
	}
	fault.Point("templates/retire/after-forget")
	// The draft or next request may have changed during Forget.
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		t, err := loadTemplate(tx, k)
		if err != nil {
			return err
		}
		t.Retiring = pending
		return s.saveTemplate(tx, k, &t)
	})
	return errors.Join(first, err)
}

func (s *Service) finishTemplate(ctx context.Context, k templateKey, t *templateRecord, notify bool) error {
	t.Busy = false
	t.Revision++
	fault.Point("templates/finish/before-commit")
	return s.db.Write(ctx, func(tx *store.Tx) error {
		if err := s.saveTemplate(tx, k, t); err != nil {
			return err
		}
		if !notify || s.handlers.Templates.Notice == nil {
			return nil
		}
		msg := fmt.Sprintf("Project template built at %s. Future sandboxes there will start from it.", k.place)
		if t.Error != "" {
			msg = fmt.Sprintf("Project template build failed. %s See: tools project template logs --place %s", t.Error, k.place)
		}
		return s.handlers.Templates.Notice(tx, k.project, k.place, fmt.Sprintf("template:%s:%s:%d", k.project, k.place, t.Revision), msg)
	})
}
