package workflows

import (
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/store"
)

// Work is something that an agent does now: a turn, or a command it has started.
type Work struct {
	Agent      id.Agent
	Since      time.Time
	Phase      loop.Phase // Of the turn. Empty for a command.
	Model      string     // Of the turn.
	Command    string     // The beginning of it, or empty if no turn in the transcript started it.
	Background bool       // The agent does not wait for the command.
}

// Active returns what agents of one Machine do, in the order it started.
func (s Members) Active(tx *store.Tx, m id.Machine, agents []id.Agent) ([]Work, error) {
	states, err := s.Loop.Status(tx, agents)
	if err != nil {
		return nil, err
	}
	var all []Work
	for _, a := range agents {
		if st := states[a]; st.Phase != "" {
			all = append(all, Work{Agent: a, Since: st.Since, Phase: st.Phase, Model: st.Choice.Model})
		}
	}
	jobs, err := commands.Active(tx, agents)
	if err != nil {
		return nil, err
	}
	// Commands are stored without their script. The call that started one has it.
	open := map[id.Agent]map[string]int{}
	for _, j := range jobs {
		if open[j.Agent] == nil {
			open[j.Agent] = map[string]int{}
		}
		open[j.Agent][j.Key] = len(all)
		all = append(all, Work{Agent: j.Agent, Since: j.StartedAt, Background: j.Background})
	}
	for a, keys := range open {
		err := loop.BashPreviews(tx, a, func(run id.Run, call, text string) bool {
			key := bash.CommandKey(bash.Scope{Run: run, Machine: m, Agent: a}, call)
			if i, ok := keys[key]; ok {
				all[i].Command = text
				delete(keys, key)
			}
			return len(keys) > 0
		})
		if err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(all, func(a, b Work) int { return a.Since.Compare(b.Since) })
	return all, nil
}
