package commands

import (
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

const invocationEnv = "TOOLS_CONTEXT"

// Caller checks the unguessable pair allocated before dispatch. The caller
// must also check the authenticated Host binding and the agent's rights.
func (s *Service) Caller(tx *store.Tx, invocation string) (id.Machine, id.Agent, error) {
	c, native, ok := strings.Cut(invocation, ".")
	if !ok {
		return "", "", problem.Denied
	}
	st, err := get(tx, id.Command(c))
	if err != nil {
		return "", "", err
	}
	if st.Done() || st.Agent == "" || string(st.Command.ID) != native {
		return "", "", problem.Denied
	}
	return st.Machine, st.Agent, nil
}

// ResolveTool commits the first result route. A normal wait loses to a
// committed result. Explicit detachment wins except for a rejected launch.
func (s *Service) ResolveTool(c id.Command, mode Delivery) (st Status, err error) {
	err = s.db.Write(s.ctx, func(tx *store.Tx) error {
		var err error
		st, err = get(tx, c)
		if err != nil {
			return err
		}
		if st.Kind != AgentBash {
			return problem.Invalid
		}
		if st.Mode != "" {
			return nil
		}
		if mode != WaitElapsed && mode != Interrupted && mode != Immediate {
			return problem.Invalid
		}
		if st.Command.State == Failed || mode == WaitElapsed && st.Done() {
			mode = Inline
		}
		st.Mode = mode
		_, err = tx.Exec(`UPDATE commands SET delivery=? WHERE id=?`, mode, c)
		if st.pending() {
			tx.AfterCommit(s.signal)
		}
		return err
	})
	return st, err
}
