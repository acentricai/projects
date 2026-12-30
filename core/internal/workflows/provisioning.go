package workflows

import (
	"errors"
	"fmt"
	"time"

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

// Failed is called when the Machine of a member could not be prepared. The Manager
// learns of it if it has created the member. A member that the owner has created
// tells the owner itself, because its commands fail.
func (s Provisioning) Failed(tx *store.Tx, m id.Machine, reason string) error {
	if err := s.changed(tx, m, reason); err != nil {
		return err
	}
	who, err := team.OnMachine(tx, m)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if by, err := team.Creator(tx, who.Member); err != nil || by != team.Manager {
		return err
	}
	manager, err := team.Primary(tx, who.Project, "")
	if err != nil {
		return err
	}
	return s.Loop.Enqueue(tx, manager.Agent, loop.Input{
		Key: fmt.Sprintf("machine:%s:%d", m, time.Now().UnixNano()), Kind: loop.KindSystem, Delivery: team.Notice, At: time.Now().UTC(),
		Text: fmt.Sprintf("The Machine of member %s failed during %s. Inspect it with tools member get %s before you retry.", who.Member, reason, who.Member),
	})
}

// changed tells everybody who watches the member. A Machine without a member, such
// as one that the owner has just connected, is nobody's business.
func (s Provisioning) changed(tx *store.Tx, m id.Machine, reason string) error {
	who, err := team.OnMachine(tx, m)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(
		s.Log.SetOutage(tx, who.Project, who.Member, reason),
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
	who, err := team.OnMachine(tx, m)
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	if err == nil && who.Role != team.Manager {
		err = problem.Conflict.Errorf("the Machine belongs to member %s", who.Member)
	}
	return err
}

// RetrySetup prepares the Machine of a member again after a failure. Attempt is the
// setup that the caller has seen fail. Latest runs the current script of the project
// instead of the one that failed.
func (s Provisioning) RetrySetup(tx *store.Tx, member team.Subject, seen machines.Status, latest bool) error {
	if seen.Problem == "" {
		return problem.Conflict.Errorf("the Machine has not failed")
	}
	if seen.State == machines.SettingUp {
		return s.Machines.RetrySetup(tx, member.Machine, seen.Setup.Attempt, latest)
	}
	if latest {
		return problem.Invalid.Errorf("the setup script has not run yet")
	}
	return s.Machines.Provision(tx, member.Machine)
}
