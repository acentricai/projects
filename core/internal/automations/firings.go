package automations

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

type Manual struct {
	Data           json.RawMessage
	IdempotencyKey string
}

type Firing struct {
	Position     int64
	ID           id.Firing
	AutomationID id.Automation
	MemberID     id.Member
	Revision     int64
	Trigger      string
	Actor        string
	Kind         string
	Status       string
	Reason       string
	machine      id.Machine
	MessageID    string
	ExitCode     *int
	CreatedAt    time.Time
	StartedAt    time.Time
	FinishedAt   time.Time
	Data         json.RawMessage
}

// ScriptInput is the entire stdin document. Untrusted data never becomes shell source.
type ScriptInput struct {
	AutomationID id.Automation   `json:"automation"`
	RunID        string          `json:"run"`
	Trigger      string          `json:"trigger"`
	Time         time.Time       `json:"time"`
	Data         json.RawMessage `json:"data,omitempty"`
}

func (f Firing) RunID() string { return runRef(f.Position) }

func runRef(n int64) string { return "r" + strconv.FormatInt(n, 10) }

func RunPosition(id string) (int64, error) {
	n, err := strconv.ParseInt(strings.TrimPrefix(id, "r"), 10, 64)
	if err != nil || n < 0 || runRef(n) != id {
		return 0, ErrInvalid
	}
	return n, nil
}

func (f Firing) input() ([]byte, error) {
	return json.Marshal(ScriptInput{AutomationID: f.AutomationID, RunID: f.RunID(), Trigger: f.Trigger, Time: f.CreatedAt.Truncate(time.Second), Data: f.Data})
}

const columns = `position,id,automation,revision,trigger,actor,kind,status,reason,coalesce(machine,''),message_id,exit_code,created,started,finished`

func receipt(row interface{ Scan(...any) error }, member id.Member) (Firing, error) {
	var f Firing
	var created int64
	var start, end sql.NullInt64
	var data []byte
	err := row.Scan(&f.Position, &f.ID, &f.AutomationID, &f.Revision, &f.Trigger, &f.Actor, &f.Kind, &f.Status, &f.Reason, &f.machine, &f.MessageID, &f.ExitCode, &created, &start, &end, &data)
	if err != nil {
		return Firing{}, missing(err)
	}
	f.MemberID = member
	f.Data = data
	f.CreatedAt = time.UnixMilli(created).UTC()
	if start.Valid {
		f.StartedAt = time.UnixMilli(start.Int64).UTC()
	}
	if end.Valid {
		f.FinishedAt = time.UnixMilli(end.Int64).UTC()
	}
	return f, nil
}

// Run resolves a short reference within its definition. A log path is
// available only through the original owner's matching local command receipt.
func (a Access) Run(key id.Automation, ref string) (Firing, string, error) {
	pos, err := RunPosition(ref)
	if err != nil || pos == 0 {
		return Firing{}, "", ErrInvalid
	}
	d, err := a.Get(key)
	if err != nil {
		return Firing{}, "", err
	}
	f, err := receipt(a.tx.QueryRow("SELECT "+columns+",data FROM firings WHERE automation=? AND position=?", key, pos), d.MemberID)
	if err != nil || f.machine == "" {
		return f, "", err
	}
	st, err := a.s.jobs.Lookup(a.tx, string(f.ID))
	if errors.Is(err, problem.NotFound) {
		return f, "", nil
	}
	if err != nil || !f.matches(d.owner.Agent, st) {
		return f, "", err
	}
	return f, st.Command.LogPath, nil
}

func (f Firing) matches(owner id.Agent, st commands.Status) bool {
	return st.Kind == commands.Automation && st.Machine == f.machine && st.Agent == owner
}

func (a Access) Runs(key id.Automation, after int64, limit int, recent bool) ([]Firing, error) {
	if after < 0 || limit < 1 || limit > 500 {
		return nil, ErrInvalid
	}
	d, err := a.Get(key)
	if err != nil {
		return nil, err
	}
	order := " ASC"
	if recent {
		order = " DESC"
	}
	rows, err := a.tx.Query("SELECT "+columns+",NULL FROM firings WHERE automation=? AND position>? ORDER BY position"+order+" LIMIT ?", key, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Firing{}
	for rows.Next() {
		f, err := receipt(rows, d.MemberID)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	if recent {
		slices.Reverse(out)
	}
	return out, rows.Err()
}

func (a Access) Fire(key id.Automation, in Manual) (Firing, error) {
	if in.IdempotencyKey != "" && !text(in.IdempotencyKey, 256) {
		return Firing{}, ErrInvalid
	}
	if in.Data == nil {
		in.Data = json.RawMessage("{}")
	}
	if len(in.Data) > 256<<10 || !utf8.Valid(in.Data) || !json.Valid(in.Data) {
		return Firing{}, ErrInvalid
	}
	data, err := json.Marshal(in.Data)
	if err != nil || len(data) > 256<<10 {
		return Firing{}, ErrInvalid
	}

	d, err := a.Get(key)
	if err != nil {
		return Firing{}, err
	}
	return a.submit(d, "manual", a.actor, in.IdempotencyKey, data)
}

// Manual callers and authenticated webhooks share retry and suspension rules.
func (a Access) submit(d Definition, trigger, actor, key string, data []byte) (Firing, error) {
	// Check a previous acceptance before testing today's revision and
	// suspension state. A lost response is never a second firing.
	if key != "" {
		f, err := receipt(a.tx.QueryRow("SELECT "+columns+",data FROM firings WHERE automation=? AND trigger=? AND actor=? AND request_key=?", d.ID, trigger, actor, key), d.MemberID)
		if err == nil {
			if !bytes.Equal(data, f.Data) {
				return Firing{}, ErrConflict
			}
			return f, nil
		}
		if !errors.Is(err, ErrMissing) {
			return Firing{}, err
		}
	}
	if !d.Enabled || d.Archived {
		return Firing{}, ErrSuspended
	}

	f := newFiring(d, trigger, actor, data, a.s.now())
	err := a.s.admit(a.tx, d, &f, key)
	return f, err
}

func newFiring(d Definition, trigger, actor string, data []byte, now time.Time) Firing {
	return Firing{ID: id.New[id.Firing](), AutomationID: d.ID, MemberID: d.MemberID, Revision: d.Revision, Kind: d.Kind, Trigger: trigger, Actor: actor, Status: "pending", CreatedAt: now, Data: data}
}

func (s *Service) signal() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// Admission, overlap checks, action snapshot and (for a wake) the inbox
// entry share one write transaction. No Machine or model work happens here.
func (s *Service) admit(tx *store.Tx, d Definition, f *Firing, key string) error {
	var busy bool
	if d.Overlap == "skip" {
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM firings WHERE automation=? AND status IN ('pending','dispatching','running'))`, d.ID).Scan(&busy); err != nil {
			return err
		}
	}
	var started, finished *int64
	now := f.CreatedAt.UnixMilli()
	switch {
	case busy:
		f.Status, f.Reason = "skipped", "overlap"
		finished = &now
		f.FinishedAt = f.CreatedAt
	case d.Kind == "wake":
		f.Status = "succeeded"
		started, finished = &now, &now
		f.StartedAt, f.FinishedAt = f.CreatedAt, f.CreatedAt

	}
	// Only pending scripts need an executable snapshot. Other receipts
	// retain the revision, not another copy of the definition body.
	var action []byte
	if f.Status == "pending" {
		var err error
		action, err = json.Marshal(d.Action)
		if err != nil {
			return err
		}
	}

	err := tx.QueryRow(`INSERT INTO firings
 (id,automation,revision,trigger,actor,kind,request_key,data,action,status,reason,created,started,finished)
 VALUES(?,?,?,?,?,?,nullif(?,''),?,?,?,?,?,?,?) RETURNING position`, f.ID, d.ID, d.Revision, f.Trigger, f.Actor, f.Kind, key, []byte(f.Data), action, f.Status, f.Reason, now, started, finished).Scan(&f.Position)
	if err != nil || busy {
		return err
	}
	if d.Kind != "wake" {
		tx.AfterCommit(s.signal)
		return nil
	}
	// Allocate the public run reference before saving its notice. A failure
	// rolls the receipt, the message and the inbox input back together.
	trigger, err := json.Marshal(struct {
		Type string          `json:"type"`
		Run  string          `json:"run"`
		Data json.RawMessage `json:"data"`
	}{f.Trigger, f.RunID(), f.Data})
	if err != nil {
		return err
	}
	m, err := s.messages.Wake(tx, d.owner, d.ID, d.Name, "automation:"+string(f.ID), d.Action.Wake, trigger)
	if err != nil {
		return err
	}
	f.MessageID = m.Ref()
	_, err = tx.Exec(`UPDATE firings SET message_id=? WHERE id=?`, f.MessageID, f.ID)
	return err
}
