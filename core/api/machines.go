package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var machineRoutes = []Route{
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/machine/restart", For: Browser, Key: true, Request: RestartMachine{}, Response: MemberMachine{}},
	{Method: "POST", Path: "/v1/machines/{machine}/restart", For: Operator, Key: true, Request: RestartMachine{}, Response: MemberMachine{}},
	{Method: "POST", Path: "/v1/machines", For: Operator, Key: true, Request: AttachMachine{}, Response: AttachedMachine{}},
}

// AttachMachine binds a Machine to an already enrolled Host.
type AttachMachine struct {
	Host id.Host `json:"host_id"`
}

type AttachedMachine struct {
	ID id.Machine `json:"id"`
}

// MemberMachine describes availability, not project setup or agent activity.
// A sleeping sandbox can be offline without a fault.
type MemberMachine struct {
	State       MachineState `json:"state"`
	Since       time.Time    `json:"since,omitzero"`   // First observed transition; absent if its time is unknown.
	Idle        bool         `json:"idle,omitzero"`    // Offline sandbox with no work or known fault. Wakes on use.
	Reason      string       `json:"reason,omitempty"` // Safe for display, including the last failed restart.
	Restartable bool         `json:"restartable"`      // Only for managed Boat sandboxes.
	Retryable   bool         `json:"retryable"`        // Setting it up has failed, and can be tried again.
}

type MachineState string

const (
	MachineStarting     MachineState = "starting" // With a reason, setting it up has failed and nobody tries again by itself.
	MachineReady        MachineState = "ready"
	MachineOffline      MachineState = "offline"
	MachineNotAnswering MachineState = "not_answering"
	MachineRestarting   MachineState = "restarting"
	MachineUpdating     MachineState = "updating"
	MachineUpdateNeeded MachineState = "update_needed"
)

// RestartMachine must explicitly confirm that running work will be lost.
// The owner requests a normal disk save and a fresh resume, never a forced stop.
type RestartMachine struct {
	Confirm bool `json:"confirm"`
}
