package workflows

import (
	"errors"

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

// Failed commits the outage and the notice to the Manager with the failed attempt.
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
	// The lifecycle worker settles once per attempt, so there is one notice for each.
	return s.Loop.TellManager(tx, who, "has a Machine that failed during "+reason+". Inspect it before you retry.")
}

func (s Provisioning) touch(tx *store.Tx, who team.Subject) error {
	return errors.Join(
		s.Log.TouchMember(tx, who.Project, who.Member),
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
