package app

import (
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// machineSamples reads all active Machine samples in one batched query.
func machineSamples(ms *machines.Service) func(*store.Tx) ([]events.MachineSample, error) {
	return func(tx *store.Tx) ([]events.MachineSample, error) {
		bindings, err := team.ActiveBindings(tx)
		if err != nil {
			return nil, err
		}
		if len(bindings) == 0 {
			return nil, nil
		}
		ids := make([]id.Machine, len(bindings))
		for i, b := range bindings {
			ids[i] = b.Machine
		}
		byMachine, err := ms.Samples(tx, ids)
		if err != nil {
			return nil, err
		}
		out := make([]events.MachineSample, 0, len(byMachine))
		for _, b := range bindings {
			sample, ok := byMachine[b.Machine]
			if !ok {
				continue
			}
			sample.Project, sample.Member = b.Project, b.Member
			out = append(out, sample)
		}
		return out, nil
	}
}
