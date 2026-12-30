package tools

import (
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/store"
)

func childCommands(tx *store.Tx, machine id.Machine, ids []id.Agent, details bool) (map[id.Agent][]childCommand, error) {
	jobs, err := commands.Active(tx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[id.Agent][]childCommand)
	positions := map[string]int{}
	for _, j := range jobs {
		if details {
			positions[j.Key] = len(out[j.Agent])
		}
		out[j.Agent] = append(out[j.Agent], childCommand{StartedAt: j.StartedAt, Background: j.Background})
	}
	// Only get reads previews, for the single child just resolved.
	if len(positions) > 0 {
		a := ids[0]
		err = loop.BashPreviews(tx, a, func(run id.Run, call, text string) bool {
			key := bash.CommandKey(bash.Scope{Run: run, Machine: machine, Agent: a}, call)
			if i, ok := positions[key]; ok {
				out[a][i].Command = text
				delete(positions, key)
			}
			return len(positions) > 0
		})
	}
	return out, err
}
