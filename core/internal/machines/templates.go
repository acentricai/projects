package machines

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Project verifies existence and returns the size at this place and the
// project setup script. Notice commits with settlement; it should return
// nil for a deleted project.
type TemplateHandlers struct {
	Project     func(*store.Tx, id.Project, id.Place) (size, setup string, err error)
	Environment func(context.Context) (map[string]string, error)
	Notice      func(tx *store.Tx, project id.Project, place id.Place, key, text string) error
}

type Template struct {
	Revision  int64     `json:"revision"`
	Script    string    `json:"script"`
	State     string    `json:"state"` // idle, queued, building, saving, cleaning, ready, failed or clearing
	Busy      bool      `json:"busy"`
	Active    bool      `json:"active"`
	Changed   bool      `json:"changed"` // The draft differs from the active script.
	BuiltAt   time.Time `json:"built_at,omitzero"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Logs      string    `json:"logs,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type TemplateAction struct {
	Action   string
	Revision int64
	Script   *string
	Place    id.Place `json:",omitzero"` // Omission preserves old request digests.
}

type templateKey struct {
	project id.Project
	place   id.Place
}

// Token names both the builder and its immutable snapshot. Name is the
// active snapshot. Replacing it leaves a receipt for cleanup, including
// when an allocation still holds a lease on the old name.
type templateRecord struct {
	Deleting bool
	Template
	ActiveHash                 [32]byte
	Name, Builder, Token, Size string
	Retiring                   []string
	SavingAt                   time.Time
}

func loadTemplate(tx *store.Tx, k templateKey) (t templateRecord, err error) {
	var data string
	err = tx.QueryRow(`SELECT body FROM templates WHERE project=? AND place=?`, k.project, k.place).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		t.Revision, t.State = 1, "idle"
		return t, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &t)
	}
	return t, err
}

func (s *Service) saveTemplate(tx *store.Tx, k templateKey, t *templateRecord) error {
	t.Active = t.Name != ""
	t.Changed = (!t.Active && t.Script != "") || (t.Active && sha256.Sum256([]byte(t.Script)) != t.ActiveHash)
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO templates(project,place,pending,body) VALUES(?,?,?,?)
 ON CONFLICT(project,place) DO UPDATE SET pending=excluded.pending,body=excluded.body`,
		k.project, k.place, t.Busy || len(t.Retiring) > 0, string(data))
	if err != nil || t.Deleting {
		return err
	}
	return s.log.Touch(tx, events.Project, string(k.project))
}

// A project can keep a draft before connecting its first sandbox account.
// Discover capabilities from the connection, without contacting the place.
func (s *Service) templateConnection(tx *store.Tx, place id.Place) (places.Connection, error) {
	if place == "" {
		var err error
		place, err = s.defaultPlace(tx)
		if errors.Is(err, problem.NotFound) {
			return places.Connection{}, nil
		}
		if err != nil {
			return places.Connection{}, err
		}
	}
	c, err := s.registry.Get(tx, place)
	if err != nil {
		return c, err
	}
	if _, ok := c.Service.(places.Templates); !ok {
		return c, problem.Invalid.Errorf("this place does not support templates")
	}
	return c, nil
}

func (s *Service) SupportsTemplates(tx *store.Tx, place id.Place) bool {
	_, err := s.templateConnection(tx, place)
	return err == nil
}

func (s *Service) Template(tx *store.Tx, p id.Project) (Template, error) {
	return s.TemplateAt(tx, p, "")
}

func (s *Service) TemplateAt(tx *store.Tx, p id.Project, place id.Place) (Template, error) {
	if s.handlers.Templates.Project == nil {
		return Template{}, problem.Unavailable
	}
	c, err := s.templateConnection(tx, place)
	if err != nil {
		return Template{}, err
	}
	if _, _, err := s.handlers.Templates.Project(tx, p, c.ID); err != nil {
		return Template{}, err
	}
	t, err := loadTemplate(tx, templateKey{p, c.ID})
	return t.Template, err
}

// ChangeTemplate commits the request receipt and any work intent together.
// A replay returns the current view, never another build or clear.
func (s *Service) ChangeTemplate(tx *store.Tx, p id.Project, in TemplateAction, actor, key string) (Template, error) {
	data, err := json.Marshal(in)
	if err != nil {
		return Template{}, problem.Invalid
	}
	req := store.Request{Scope: string(p), Actor: actor, Operation: "templates.change", Key: key, Digest: sha256.Sum256(data)}
	result, found, err := store.Replay(tx, req)
	if err != nil {
		return Template{}, err
	}
	if found {
		// Older receipts stored just the project and used the first place.
		if result == string(p) {
			return s.Template(tx, p)
		}
		return s.TemplateAt(tx, p, id.Place(result))
	}
	if s.handlers.Templates.Project == nil {
		return Template{}, problem.Unavailable
	}
	place := in.Place
	if place == "" {
		place, err = s.ensureDefaultPlace(tx)
		if err != nil {
			return Template{}, err
		}
	}
	c, err := s.templateConnection(tx, place)
	if err != nil {
		return Template{}, err
	}
	size, _, err := s.handlers.Templates.Project(tx, p, place)
	if err != nil {
		return Template{}, err
	}
	k := templateKey{p, place}
	t, err := loadTemplate(tx, k)
	if err != nil {
		return Template{}, err
	}
	if in.Revision <= 0 || (in.Action == "update") != (in.Script != nil) {
		return Template{}, problem.Invalid
	}
	if t.Busy || in.Revision != t.Revision {
		return t.Template, problem.Conflict.Errorf("template is busy or has changed")
	}
	switch in.Action {
	case "update":
		if len(*in.Script) > 1<<20 || !utf8.ValidString(*in.Script) || strings.ContainsRune(*in.Script, 0) {
			return Template{}, problem.Invalid.Errorf("expected a UTF-8 script of at most 1 MiB without NUL")
		}
		t.Script = *in.Script
	case "build":
		if strings.TrimSpace(t.Script) == "" {
			return Template{}, problem.Invalid.Errorf("expected a nonempty draft")
		}
		if c.State != "connected" {
			return Template{}, problem.Unavailable.Errorf("connect a sandbox account before building a template")
		}
		t.Size, err = s.size(tx, place, size)
		if err != nil {
			return Template{}, err
		}
		t.State, t.Busy, t.Logs, t.Error = "queued", true, "", ""
		t.Token = "build-" + strings.ToLower(rand.Text())
		t.StartedAt = time.Now().UTC()
	case "clear":
		if t.Active {
			if err := checkTemplateLease(tx, p, t.Name, false); err != nil {
				return t.Template, err
			}
			t.State, t.Busy, t.Error = "clearing", true, ""
		} else {
			t = templateRecord{Template: Template{State: "idle", Revision: t.Revision}, Retiring: t.Retiring}
		}
	default:
		return Template{}, problem.Invalid
	}
	t.Revision++
	if err := s.saveTemplate(tx, k, &t); err != nil {
		return Template{}, err
	}
	if err := store.Save(tx, req, string(place)); err != nil {
		return Template{}, err
	}
	if t.Busy {
		tx.AfterCommit(s.signalTemplates)
	}
	return t.Template, nil
}

var errClearing = errors.New("template clearing")

func activeTemplate(tx *store.Tx, _ id.Machine, p id.Project, place id.Place) (string, error) {
	t, err := loadTemplate(tx, templateKey{p, place})
	if err != nil || !t.Active {
		return "", err
	}
	if t.State == "clearing" {
		return "", errClearing
	}
	return t.Name, nil
}

// Only recording the project's cleanup intent may ignore its own retiring
// Machines. A provider call must wait for every lease, even a retiring one.
func checkTemplateLease(tx *store.Tx, p id.Project, name string, retiring bool) error {
	var leased bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM machines WHERE snapshot=? AND snapshot!=''
 AND NOT (? AND project=? AND state='removing'))`, name, retiring, p).Scan(&leased); err != nil {
		return err
	}
	if leased {
		return problem.Conflict.Errorf("a Machine is being created from this template")
	}
	return nil
}

// DeleteTemplate joins project removal. No provider work happens in the
// transaction, and no new build can race cleanup after the project is gone.
func (s *Service) DeleteTemplate(tx *store.Tx, p id.Project) error {
	rows, err := tx.Query(`SELECT place FROM templates WHERE project=?`, p)
	if err != nil {
		return err
	}
	defer rows.Close()
	var places []id.Place
	for rows.Next() {
		var place id.Place
		if err := rows.Scan(&place); err != nil {
			return err
		}
		places = append(places, place)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, place := range places {
		if err := s.deleteTemplate(tx, templateKey{p, place}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) deleteTemplate(tx *store.Tx, k templateKey) error {
	t, err := loadTemplate(tx, k)
	if err != nil || t.Deleting {
		return err
	}
	if t.Busy {
		return problem.Conflict.Errorf("template in use")
	}
	if !t.Active && len(t.Retiring) == 0 {
		_, err := tx.Exec(`DELETE FROM templates WHERE project=? AND place=?`, k.project, k.place)
		return err
	}
	for _, name := range append(t.Retiring, t.Name) {
		if err := checkTemplateLease(tx, k.project, name, true); err != nil {
			return err
		}
	}
	t.State, t.Busy, t.Deleting = "clearing", true, true
	t.Logs, t.Script = "", ""
	tx.AfterCommit(s.signalTemplates)
	return s.saveTemplate(tx, k, &t)
}
