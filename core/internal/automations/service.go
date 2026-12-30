package automations

import (
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "automations", Files: files}

type Service struct {
	db       *store.DB
	log      *events.Log
	messages *messages.Service
	jobs     *commands.Service
	ready    func(*store.Tx, id.Machine) (bool, error)
	changed  chan struct{}
	sched    chan struct{}
	clock    func() time.Time
}

// ready reports provisioning, not whether the Machine is awake. A failed
// setup is problem.Unavailable, an unfinished one is false without an error.
func New(db *store.DB, log *events.Log, m *messages.Service, jobs *commands.Service, ready func(*store.Tx, id.Machine) (bool, error)) *Service {
	return &Service{db: db, log: log, messages: m, jobs: jobs, ready: ready, changed: make(chan struct{}, 1), sched: make(chan struct{}, 1)}
}

func (s *Service) wakeSchedule() {
	select {
	case s.sched <- struct{}{}:
	default:
	}
}

func now() time.Time { return time.Now().UTC().Truncate(time.Millisecond) }

func (s *Service) now() time.Time {
	if s.clock != nil {
		return s.clock().UTC().Truncate(time.Millisecond)
	}
	return now()
}

type Create struct {
	WebhookSecret *string
	When          When
	MemberID      id.Member
	Name          string
	Enabled       *bool
	Overlap       string
	Action        Action
}
type Patch struct {
	RotateSecret  bool
	WebhookSecret *string
	When          *When
	Name          *string
	Enabled       *bool
	Overlap       *string
	Action        *Action
	IfRevision    *int64
}
type Summary struct {
	ID          id.Automation
	ProjectID   id.Project
	MemberID    id.Member
	Revision    int64
	Name        string
	Enabled     bool
	Archived    bool
	Overlap     string
	Kind        string
	When        When
	NextAt      time.Time
	WebhookPath string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type Definition struct {
	Summary
	// Only populated in the response that issued a new credential.
	GeneratedSecret string
	Action          Action
	owner           team.Subject
	cursor          int64
}

func (d *Definition) normalize() bool {
	d.Name = strings.TrimSpace(d.Name)
	d.Kind = d.Action.kind()
	return text(d.Name, 256) && (d.Overlap == "allow" || d.Overlap == "skip") && d.Action.normalize()
}

// Access lasts for one transaction. Re-resolve the caller for each operation.
type Access struct {
	s          *Service
	tx         *store.Tx
	project    id.Project
	home, only id.Member
	actor      string
}

func (s *Service) Access(tx *store.Tx, c team.Caller) (Access, error) {
	sub, err := team.Resolve(tx, c)
	if err != nil {
		return Access{}, err
	}
	if sub.Archived || sub.Role == team.Subagent {
		return Access{}, ErrMissing
	}
	mgr, err := team.Primary(tx, sub.Project, "")
	if err != nil {
		return Access{}, err
	}
	a := Access{s: s, tx: tx, project: sub.Project, home: sub.Member, actor: string(sub.Agent)}
	if sub.Role == team.Human {
		a.home = mgr.Member
		a.actor = "human"
		return a, nil
	}
	if err = s.available(tx, mgr); err != nil {
		return Access{}, err
	}
	if sub.Role != team.Manager {
		a.only = sub.Member
	}
	return a, nil
}

func (s *Service) available(tx *store.Tx, mgr team.Subject) error {
	ready, err := s.ready(tx, mgr.Machine)
	if errors.Is(err, problem.Unavailable) || err == nil && !ready {
		return ErrMissing
	}
	return err
}

func (a Access) target(m id.Member) id.Member {
	if m == "" || m == "self" {
		return a.home
	}
	return m
}

func missing(err error) error {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, problem.NotFound) {
		return ErrMissing
	}
	return err
}

const definitions = `SELECT d.id,d.project,d.member,d.name,d.revision,d.enabled,d.overlap,d.action,d.created,d.updated,x.spec,x.next_at,coalesce(x.cursor,0),coalesce(x.path,'')
 FROM automations d LEFT JOIN triggers x ON x.automation=d.id`

func scan(row interface{ Scan(...any) error }) (Definition, error) {
	var d Definition
	var action, spec []byte
	var next sql.NullInt64
	var created, updated int64
	err := row.Scan(&d.ID, &d.ProjectID, &d.MemberID, &d.Name, &d.Revision, &d.Enabled, &d.Overlap, &action, &created, &updated, &spec, &next, &d.cursor, &d.WebhookPath)
	if err != nil {
		return Definition{}, missing(err)
	}
	if err = json.Unmarshal(action, &d.Action); err != nil {
		return Definition{}, err
	}
	if spec != nil {
		if err = json.Unmarshal(spec, &d.When); err != nil {
			return Definition{}, err
		}
	}
	if next.Valid {
		d.NextAt = time.UnixMilli(next.Int64).UTC()
	}
	d.Kind = d.Action.kind()
	d.CreatedAt = time.UnixMilli(created).UTC()
	d.UpdatedAt = time.UnixMilli(updated).UTC()
	return d, nil
}

func (a Access) Get(key id.Automation) (Definition, error) {
	d, err := scan(a.tx.QueryRow(definitions+` WHERE d.id=? AND d.project=? AND (?='' OR d.member=?)`, key, a.project, a.only, a.only))
	if err != nil {
		return Definition{}, err
	}
	d.owner, err = team.Primary(a.tx, d.ProjectID, d.MemberID)
	d.Archived = d.owner.Archived
	return d, missing(err)
}

func (a Access) List(member id.Member) ([]Summary, error) {
	if member != "" {
		member = a.target(member)
	}
	rows, err := a.tx.Query(definitions+` WHERE d.project=? AND (?='' OR d.member=?) AND (?='' OR d.member=?) ORDER BY d.created,d.id`, a.project, a.only, a.only, member, member)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Summary{}
	archived := map[id.Member]bool{}
	for rows.Next() {
		d, err := scan(rows)
		if err != nil {
			return nil, err
		}
		if _, ok := archived[d.MemberID]; !ok {
			owner, err := team.Primary(a.tx, d.ProjectID, d.MemberID)
			if err != nil {
				return nil, err
			}
			archived[d.MemberID] = owner.Archived
		}
		d.Archived = archived[d.MemberID]
		out = append(out, d.Summary)
	}
	return out, rows.Err()
}

func (a Access) Create(in Create) (Definition, error) {
	d := Definition{Summary: Summary{ID: id.New[id.Automation](), ProjectID: a.project, MemberID: a.target(in.MemberID), Name: in.Name, Enabled: in.Enabled == nil || *in.Enabled, Overlap: in.Overlap, Revision: 1}, Action: in.Action}
	if d.Overlap == "" {
		d.Overlap = "allow"
		if in.When.Cron != "" || in.When.EveryMS > 0 {
			d.Overlap = "skip"
		}
	}
	if !d.normalize() {
		return Definition{}, ErrInvalid
	}
	if a.only != "" && a.only != d.MemberID {
		return Definition{}, ErrMissing
	}

	owner, err := team.Primary(a.tx, a.project, d.MemberID)
	if err != nil {
		return Definition{}, missing(err)
	}
	d.owner, d.Archived = owner, owner.Archived
	d.CreatedAt = a.s.now()
	d.UpdatedAt = d.CreatedAt
	data, err := json.Marshal(d.Action)
	if err != nil {
		return Definition{}, err
	}
	_, err = a.tx.Exec(`INSERT INTO automations(id,project,member,name,revision,enabled,overlap,action,created,updated) VALUES(?,?,?,?,?,?,?,?,?,?)`, d.ID, a.project, d.MemberID, d.Name, d.Revision, d.Enabled, d.Overlap, data, d.CreatedAt.UnixMilli(), d.UpdatedAt.UnixMilli())
	if err != nil {
		return Definition{}, err
	}
	if err = a.configure(&d, in.When, in.WebhookSecret, false, d.CreatedAt); err != nil {
		return Definition{}, err
	}
	a.tx.AfterCommit(a.s.wakeSchedule)
	return d, nil
}

func (a Access) Update(key id.Automation, in Patch) (Definition, error) {
	if in.Name == nil && in.Enabled == nil && in.Overlap == nil && in.Action == nil && in.When == nil && in.WebhookSecret == nil && !in.RotateSecret {
		return Definition{}, ErrInvalid
	}
	d, err := a.Get(key)
	if err != nil {
		return Definition{}, err
	}
	if in.IfRevision != nil && *in.IfRevision != d.Revision {
		return Definition{}, ErrConflict
	}
	old := d
	if in.Name != nil {
		d.Name = *in.Name
	}
	if in.Enabled != nil {
		d.Enabled = *in.Enabled
	}
	if in.Overlap != nil {
		d.Overlap = *in.Overlap
	}
	if in.Action != nil {
		d.Action = *in.Action
	}
	if !d.normalize() {
		return Definition{}, ErrInvalid
	}
	now := a.s.now()
	when := d.When
	if in.When != nil {
		when = *in.When
	}

	if err = a.configure(&d, when, in.WebhookSecret, in.RotateSecret, now); err != nil {
		return Definition{}, err
	}
	if !old.Enabled && d.Enabled && d.When.equal(old.When) {
		if err = a.resume(&d, now); err != nil {
			return Definition{}, err
		}
	}
	if old.Enabled && !d.Enabled {
		if err = a.skip(d.ID, "disabled", now); err != nil {
			return Definition{}, err
		}
	}
	if reflect.DeepEqual(d, old) && in.WebhookSecret == nil {
		return d, nil
	}
	d.Revision++
	d.UpdatedAt = now
	data, err := json.Marshal(d.Action)
	if err != nil {
		return Definition{}, err
	}
	_, err = a.tx.Exec("UPDATE automations SET name=?,revision=?,enabled=?,overlap=?,action=?,updated=? WHERE id=?", d.Name, d.Revision, d.Enabled, d.Overlap, data, d.UpdatedAt.UnixMilli(), d.ID)
	if err != nil {
		return Definition{}, err
	}
	a.tx.AfterCommit(a.s.wakeSchedule)
	return d, nil
}

func (a Access) Delete(key id.Automation) error {
	if _, err := a.Get(key); err != nil {
		return err
	}
	res, err := a.tx.Exec(`DELETE FROM automations WHERE id=? AND NOT EXISTS(
 SELECT 1 FROM firings WHERE automation=? AND status IN ('dispatching','running'))`, key, key)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrConflict
	}
	if err == nil {
		a.tx.AfterCommit(a.s.wakeSchedule)
	}
	return err
}
