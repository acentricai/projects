package commands

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "commands", Files: files}

type Kind string

const (
	AgentBash  Kind = "bash"
	Automation Kind = "automation"
	Setup      Kind = "setup"
	Startup    Kind = "startup"
	Owner      Kind = "owner"
)

// ID is Core's ID. Command.ID is the independent Host key; never expose
// that key in an API response.
type Status struct {
	ID                      id.Command
	Kind                    Kind
	Machine                 id.Machine
	Agent                   id.Agent
	Number                  int64
	SubmittedAt, FinishedAt time.Time
	StopRequested           bool
	Problem                 string
	Command                 link.Command
	Mode                    Delivery
	Acked                   bool
}

const (
	OutcomeUnknown                   = "outcome_unknown"
	Dispatching    link.CommandState = "dispatching"
	Failed         link.CommandState = "failed"
)

func (st Status) Done() bool { return st.Command.State == Failed || st.Command.State.Done() }

type Delivery string

const (
	Inline      Delivery = "inline"
	Immediate   Delivery = "immediate"
	WaitElapsed Delivery = "elapsed"
	Interrupted Delivery = "interrupted"
	Recovered   Delivery = "recovered"
)

func (st Status) Background() bool { return st.Mode != "" && st.Mode != Inline }

func (st Status) pending() bool {
	return st.Kind == AgentBash && st.Done() && st.Background() && !st.Acked
}

func (st Status) removable() bool {
	return st.Done() && !st.pending() && (st.Kind != AgentBash || st.Mode != "")
}

const columns = `SELECT id,kind,machine,agent,number,submitted,finished,stopping,problem,snapshot,delivery,acked FROM commands `

func scan(row interface{ Scan(...any) error }) (Status, error) {
	var st Status
	var submitted, finished int64
	var data []byte
	err := row.Scan(&st.ID, &st.Kind, &st.Machine, &st.Agent, &st.Number, &submitted, &finished, &st.StopRequested, &st.Problem, &data, &st.Mode, &st.Acked)
	if errors.Is(err, sql.ErrNoRows) {
		return Status{}, problem.NotFound.Errorf("no such command")
	}
	if err != nil {
		return Status{}, err
	}
	st.SubmittedAt = time.Unix(0, submitted).UTC()
	if finished != 0 {
		st.FinishedAt = time.Unix(0, finished).UTC()
	}
	if err := json.Unmarshal(data, &st.Command); err != nil {
		return Status{}, err
	}
	return st, nil
}

func get(tx *store.Tx, c id.Command) (Status, error) {
	return scan(tx.QueryRow(columns+`WHERE id=?`, c))
}

// Lookup is for recovery. Unlike Start it can't cause an execution.
func (s *Service) Lookup(tx *store.Tx, key string) (Status, error) {
	return scan(tx.QueryRow(columns+`WHERE key=?`, key))
}

func (s *Service) read(ctx context.Context, c id.Command) (st Status, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		st, err = get(tx, c)
		return err
	})
	return st, err
}

func (s *Service) List(ctx context.Context, m id.Machine) (out []Status, err error) {
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(columns+`WHERE machine=? OR ?='' ORDER BY submitted,id`, m, m)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			st, err := scan(rows)
			if err != nil {
				return err
			}
			out = append(out, st)
		}
		return rows.Err()
	})
	return out, err
}

// Running returns the unfinished commands of all agents, in the order they started.
func Running(tx *store.Tx) (out []Status, err error) {
	rows, err := tx.Query(columns + `WHERE finished=0 AND kind='bash' ORDER BY submitted,id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		st, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Service) insert(tx *store.Tx, req store.Request, st *Status) error {
	if st.Agent != "" {
		err := tx.QueryRow(`INSERT INTO command_numbers(machine,agent,number) VALUES(?,?,1)
   ON CONFLICT(machine,agent) DO UPDATE SET number=number+1 RETURNING number`, st.Machine, st.Agent).Scan(&st.Number)
		if err != nil {
			return err
		}
	}
	data, err := json.Marshal(st.Command)
	if err != nil {
		return err
	}
	_, err = tx.Exec(`INSERT INTO commands(id,key,kind,machine,agent,number,submitted,snapshot) VALUES(?,?,?,?,?,?,?,?)`, st.ID, req.Key, st.Kind, st.Machine, st.Agent, st.Number, st.SubmittedAt.UnixNano(), string(data))
	if err != nil {
		return err
	}
	if err := store.Save(tx, req, string(st.ID)); err != nil {
		return err
	}
	return s.activity(tx, *st)
}

func (s *Service) prune(ctx context.Context, cutoff time.Time) error {
	return s.db.Write(ctx, func(tx *store.Tx) error {
		if err := s.pruneSetup(tx, cutoff.UnixNano()); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM commands WHERE kind!='setup' AND finished>0 AND finished<? AND (kind!='bash' OR delivery='inline' OR acked=1)`, cutoff.UnixNano())
		return err
	})
}
