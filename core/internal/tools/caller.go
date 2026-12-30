package tools

import (
	"context"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Callers authenticates commands arriving over the Host tools listener.
type Callers struct {
	DB       *store.DB
	Jobs     *commands.Service
	Machines *machines.Service
}

// Resolve runs inside the transaction performing the operation. Neither the
// Host alone nor a client-supplied invocation alone identifies an agent. A
// pause stops inference, not commands the agent has already started.
func (c Callers) Resolve(tx *store.Tx, host id.Host, invocation string) (team.Subject, error) {
	m, a, err := c.Jobs.Caller(tx, invocation)
	if err != nil {
		return team.Subject{}, err
	}
	bound, err := c.Machines.Host(tx, m)
	if err != nil {
		return team.Subject{}, err
	}
	if host != bound {
		return team.Subject{}, problem.Denied
	}
	enrolled, err := hosts.Registered(tx, host)
	if err != nil {
		return team.Subject{}, err
	}
	who, err := team.Resolve(tx, team.Agent(a))
	if err != nil {
		return team.Subject{}, err
	}
	if !enrolled || who.Archived || who.Machine != m {
		return team.Subject{}, problem.Denied
	}
	return who, nil
}

// Lookup is for discovery. Check again with Resolve on invocation.
func (c Callers) Lookup(ctx context.Context, host id.Host) (who team.Subject, err error) {
	err = c.DB.Read(ctx, func(tx *store.Tx) (err error) { who, err = c.Resolve(tx, host, Invocation(ctx)); return err })
	return who, err
}
