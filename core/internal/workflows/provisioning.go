package workflows

import (
	"errors"
	"fmt"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
)

// Provisioning follows what happens to the Machines of Managers and members. Its
// methods are the machines.Handlers of the same names.
type Provisioning struct {
	Log      *events.Log
	Machines *machines.Service
	Loop     *loop.Service
}

// Finished is called when the Machine of a member has become ready.
func (s Provisioning) Finished(tx *store.Tx, m id.Machine) error {
	return s.changed(tx, m, "")
}

// Failed commits the outage and the creator's notice with the failed attempt.
// The owner sees the reason on the Machine, not in the agent's conversation.
func (s Provisioning) Failed(tx *store.Tx, m id.Machine, reason string) error {
	return s.changed(tx, m, reason)
}

func (s Provisioning) changed(tx *store.Tx, m id.Machine, reason string) error {
	who, err := team.OnMachine(tx, m)
	if errors.Is(err, problem.NotFound) {
		return nil // An operator Machine without a member.
	}
	if err != nil {
		return err
	}
	if err := s.touch(tx, who); err != nil {
		return err
	}
	if err := s.Log.SetOutage(tx, who.Project, who.Member, reason); err != nil || reason == "" {
		return err
	}
	if by, err := team.Creator(tx, who.Member); err != nil || by != team.Manager {
		return err
	}
	manager, err := team.Primary(tx, who.Project, "")
	if err != nil {
		return err
	}
	// The lifecycle worker settles once per attempt. A failed commit also
	// rolls back this input, so it is safe to generate its ID here.
	return s.Loop.Enqueue(tx, manager.Agent, loop.Input{
		Key: string(id.New[id.Input]()), Kind: loop.KindSystem, Delivery: team.Notice,
		Text: fmt.Sprintf("The Machine of member %s failed during %s. Inspect it with tools member get %s before you retry.", who.Member, reason, who.Member),
	})
}

func (s Provisioning) touch(tx *store.Tx, who team.Subject) error {
	return errors.Join(
		s.Log.Touch(tx, events.Member, string(who.Member)),
		s.Log.Touch(tx, events.Project, string(who.Project)),
	)
}

// Setup returns the script with which a new attempt prepares the Machine.
func (s Provisioning) Setup(tx *store.Tx, m id.Machine) (string, error) {
	who, err := team.OnMachine(tx, m)
	if err != nil {
		return "", err
	}
	_, setup, err := team.Sandbox(tx, who.Project)
	return setup, err
}

// Prepare decides whether an operator may prepare the Machine again. For a member,
// its project does that.
func (s Provisioning) Prepare(tx *store.Tx, m id.Machine) error {
	// OperatorPrepare calls us only for an assigned Machine. Fail closed if
	// its project and the Manager's binding disagree.
	p, err := s.Machines.Project(tx, m)
	if err != nil {
		return err
	}
	manager, err := team.Primary(tx, p, "")
	if err != nil {
		return err
	}
	if manager.Machine != m {
		return problem.Conflict.Errorf("only the Manager's Machine can be prepared here")
	}
	return s.touch(tx, manager)
}

// RetrySetup prepares the Machine of a member again after a failure. Attempt is the
// setup that the caller has seen fail. Latest runs the current script of the project
// instead of the one that failed.
func (s Provisioning) RetrySetup(tx *store.Tx, member team.Subject, seen machines.Status, latest bool) error {
	if seen.ID != member.Machine || seen.Project != member.Project {
		return problem.Conflict.Errorf("the member's Machine has changed")
	}
	if seen.Problem == "" {
		return problem.Conflict.Errorf("the Machine has not failed")
	}
	if err := s.touch(tx, member); err != nil {
		return err
	}
	if seen.State == machines.SettingUp {
		return s.Machines.RetrySetup(tx, member.Machine, seen.Setup.Attempt, latest)
	}
	if latest {
		return problem.Invalid.Errorf("the setup script has not run yet")
	}
	return s.Machines.Provision(tx, member.Machine)
}
