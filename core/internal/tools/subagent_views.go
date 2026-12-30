package tools

import (
	"context"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

// The parent already knows the account, Machine and member. Return only
// what distinguishes each child and what is keeping it busy.
type childOverview struct {
	ID         id.Agent `json:"id"`
	Name       string   `json:"name,omitempty"`
	Model      string   `json:"model"`
	Reasoning  string   `json:"reasoning,omitempty"`
	Active     []string `json:"active"`
	Paused     bool     `json:"paused"`
	Archived   bool     `json:"archived"`
	WaitingFor string   `json:"waiting_for,omitempty"`
}

type childRow struct {
	childOverview
	Error string `json:"error,omitempty"`
}

type childDetails struct {
	childOverview
	Cwd          string         `json:"cwd"`
	CreatedAt    time.Time      `json:"created_at"`
	Phase        *childPhase    `json:"phase,omitempty"`
	Commands     []childCommand `json:"commands,omitempty"`
	ResumeAt     time.Time      `json:"resume_at,omitzero"`
	NextCheck    time.Time      `json:"next_check,omitzero"`
	WaitReason   string         `json:"wait_reason,omitempty"`
	ActiveChoice *assignment    `json:"active_choice,omitempty"`
	Error        *failure       `json:"error,omitempty"`
}

type childPhase struct {
	Kind      loop.Phase `json:"kind"`
	StartedAt time.Time  `json:"started_at"`
	ElapsedMS int64      `json:"elapsed_ms"`
}
type childCommand struct {
	Command    string    `json:"command"`
	Background bool      `json:"background"`
	StartedAt  time.Time `json:"started_at"`
}

func childSummary(c team.ChildInfo, st loop.Status, jobs []childCommand) childRow {
	v := childRow{childOverview: childOverview{ID: c.Agent, Name: c.Name, Model: c.Choice.Model, Reasoning: reasoning(c.Choice), Active: []string{}, Paused: st.Paused, Archived: c.Archived}}
	if st.Phase != "" {
		v.Active = append(v.Active, "agent")
	}
	for _, job := range jobs {
		if job.Background {
			v.Active = append(v.Active, "background_commands")
			break
		}
	}
	switch st.Waiting {
	case loop.Limit:
		v.WaitingFor = "provider_limit"
	case loop.Failure:
		v.WaitingFor = "temporary_failure"
	case loop.Recovery:
		v.WaitingFor = "recovery"
	default:
		if f := agentFailure(st); f != nil {
			v.Error = f.Type
		}
	}
	if st.Waiting == loop.Limit && st.Until.IsZero() {
		v.WaitingFor = "manual_resume"
	}
	return v
}

func detailsOfChild(row childRow, c team.ChildInfo, st loop.Status, jobs []childCommand) childDetails {
	out := childDetails{childOverview: row.childOverview, Cwd: c.Cwd, CreatedAt: c.Created, Commands: jobs, NextCheck: st.Until, WaitReason: string(st.Waiting)}
	if st.Waiting == loop.Limit {
		out.ResumeAt = st.Until
	}
	if st.Phase != "" {
		out.Phase = &childPhase{st.Phase, st.Since.UTC(), max(0, time.Since(st.Since).Milliseconds())}
	}
	if st.Run != "" {
		out.ActiveChoice = new(assigned(st.Choice))
	}
	out.Error = agentFailure(st)
	return out
}

func readChildren(ctx context.Context, d workflows.Delegation, ref string, archived, details bool) (out any, err error) {
	err = d.DB.Read(ctx, func(tx *store.Tx) error {
		parent, err := d.Resolve(tx)
		if err != nil {
			return err
		}
		var only id.Agent
		if ref != "" {
			child, err := team.Child(tx, parent, ref)
			if err != nil {
				return err
			}
			only = child.Agent
		}
		list, err := team.Children(tx, parent, only, archived)
		if err != nil {
			return err
		}
		ids := make([]id.Agent, len(list))
		for i, c := range list {
			ids[i] = c.Agent
		}
		status, err := d.Loop.Status(tx, ids)
		if err != nil {
			return err
		}
		jobs, err := childCommands(tx, parent.Machine, ids, details)
		if err != nil {
			return err
		}
		rows := make([]childRow, 0, len(list))
		for _, c := range list {
			st := status[c.Agent]
			row := childSummary(c, st, jobs[c.Agent])
			if details {
				out = detailsOfChild(row, c, st, jobs[c.Agent])
				return nil
			}
			rows = append(rows, row)
		}
		if only == "" {
			out = rows
		} else if len(rows) > 0 {
			out = rows[0]
		} else {
			return problem.NotFound
		}
		return nil
	})
	return out, err
}
