package loop

import (
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// CheckDeleting guards removal of these agents in this write. Unlike a change
// of account, deletion need not recover an uncertain turn: it will never run
// again. But no turn or repair may still be using its session.
func (s *Service) CheckDeleting(tx *store.Tx, agents []id.Agent) error {
	active, err := running(tx, agents)
	if err != nil {
		return err
	}
	if len(active) != 0 {
		return problem.Busy.Errorf("a turn is still running")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, a := range agents {
		if slot := s.slots[a]; slot != nil {
			if slot.phase == Recovering {
				return problem.Busy.Errorf("a turn is still being recovered")
			}
			return problem.Busy.Errorf("an agent is still working")
		}
	}
	return nil
}
