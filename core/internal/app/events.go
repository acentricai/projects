package app

import (
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// machineSamples runs in the same transaction that records the transitions.
func machineSamples(ms *machines.Service) func(*store.Tx) ([]events.MachineSample, error) {
	return func(tx *store.Tx) ([]events.MachineSample, error) {
		bindings, err := team.ActiveBindings(tx)
		if err != nil {
			return nil, err
		}
		var out []events.MachineSample
		for _, b := range bindings {
			sample, ok, err := ms.Sample(tx, b.Machine)
			if err != nil {
				return nil, err
			}
			if ok {
				sample.Project, sample.Member = b.Project, b.Member
				out = append(out, sample)
			}
		}
		ms.ObserveHealth(tx, out)
		return out, nil
	}
}
