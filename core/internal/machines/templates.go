package machines

import (
	"cmp"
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
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Project verifies existence and returns the current sandbox size. Notice
// commits with settlement; it should return nil for a deleted project.
type TemplateHandlers struct {
	Project     func(*store.Tx, id.Project) (string, error)
	Environment func(context.Context) (map[string]string, error)
	Notice      func(tx *store.Tx, project id.Project, key, text string) error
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
}

// The previous snapshot remains authoritative until Boat confirms the
// builder's own save. Private receipts never enter the public view.
type templateRecord struct {
	Deleting bool
	Template
	ActiveHash                       [32]byte
	SnapshotID, Builder, Token, Size string
	SavingAt                         time.Time
}

func templateName(p id.Project) string { return "harness-" + string(p) }

func loadTemplate(tx *store.Tx, p id.Project) (t templateRecord, err error) {
	var data string
	err = tx.QueryRow(`SELECT body FROM templates WHERE project=?`, p).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		t.Revision, t.State = 1, "idle"
		return t, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(data), &t)
	}
	return t, err
}

func (s *Service) saveTemplate(tx *store.Tx, p id.Project, t *templateRecord) error {
	t.Active = t.SnapshotID != ""
	t.Changed = (!t.Active && t.Script != "") || (t.Active && sha256.Sum256([]byte(t.Script)) != t.ActiveHash)
	data, err := json.Marshal(t)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO templates(project,pending,body) VALUES(?,?,?) ON CONFLICT(project) DO UPDATE SET pending=excluded.pending,body=excluded.body`, p, t.Busy, string(data))
	if err != nil {
		return err
	}
	return s.log.Touch(tx, events.Project, string(p))
}

func (s *Service) Template(tx *store.Tx, p id.Project) (Template, error) {
	if s.handlers.Templates.Project == nil {
		return Template{}, problem.Unavailable
	}
	if _, err := s.handlers.Templates.Project(tx, p); err != nil {
		return Template{}, err
	}
	t, err := loadTemplate(tx, p)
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
	_, found, err := store.Replay(tx, req)
	if err != nil {
		return Template{}, err
	}
	if s.handlers.Templates.Project == nil {
		return Template{}, problem.Unavailable
	}
	size, err := s.handlers.Templates.Project(tx, p)
	if err != nil {
		return Template{}, err
	}
	t, err := loadTemplate(tx, p)
	if err != nil || found {
		return t.Template, err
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
		if strings.TrimSpace(t.Script) == "" || !boat.ValidSize(size) {
			return Template{}, problem.Invalid.Errorf("expected a nonempty draft and sandbox size")
		}
		connected, err := s.Connected(tx)
		if err != nil {
			return Template{}, err
		}
		if !connected && s.keys.env == "" {
			return Template{}, problem.Unavailable.Errorf("connect Boat before building a template")
		}
		t.State, t.Busy, t.Logs, t.Error = "queued", true, "", ""
		t.Size = cmp.Or(size, "small")
		t.Token = "build-" + strings.ToLower(rand.Text())
		t.StartedAt = time.Now().UTC()
	case "clear":
		if t.Active {
			if err := checkTemplateLease(tx, p, false); err != nil {
				return t.Template, err
			}
			t.State, t.Busy, t.Error = "clearing", true, ""
		} else {
			t = templateRecord{Template: Template{State: "idle", Revision: t.Revision}}
		}
	default:
		return Template{}, problem.Invalid
	}
	t.Revision++
	if err := s.saveTemplate(tx, p, &t); err != nil {
		return Template{}, err
	}
	if err := store.Save(tx, req, string(p)); err != nil {
		return Template{}, err
	}
	if t.Busy {
		tx.AfterCommit(s.signalTemplates)
	}
	return t.Template, nil
}

var errClearing = errors.New("template clearing")

func activeTemplate(tx *store.Tx, _ id.Machine, p id.Project) (string, error) {
	t, err := loadTemplate(tx, p)
	if err != nil || !t.Active {
		return "", err
	}
	if t.State == "clearing" {
		return "", errClearing
	}
	return templateName(p), nil
}

// Only recording the project's cleanup intent may ignore its own retiring
// Machines. A provider call must wait for every lease, even a retiring one.
func checkTemplateLease(tx *store.Tx, p id.Project, retiring bool) error {
	var leased bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM machines WHERE snapshot=? AND snapshot!=''
 AND NOT (? AND project=? AND state='removing'))`, templateName(p), retiring, p).Scan(&leased); err != nil {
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
	t, err := loadTemplate(tx, p)
	if err != nil || t.Deleting {
		return err
	}
	if t.Busy {
		return problem.Conflict.Errorf("template in use")
	}
	if err := checkTemplateLease(tx, p, true); err != nil {
		return err
	}
	if !t.Active {
		_, err := tx.Exec(`DELETE FROM templates WHERE project=?`, p)
		return err
	}
	t.State, t.Busy, t.Deleting = "clearing", true, true
	t.Logs, t.Script = "", ""
	tx.AfterCommit(s.signalTemplates)
	return s.saveTemplate(tx, p, &t)
}
