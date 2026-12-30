package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var boatRoutes = []Route{
	{Method: "GET", Path: "/v1/boat", For: Browser, Response: BoatAccount{}},
	{Method: "PUT", Path: "/v1/boat", For: Browser, Request: EditBoat{}, Response: BoatAccount{}},
	{Method: "GET", Path: "/v1/machines", For: Operator, Response: []MachineStatus{}},
	{Method: "GET", Path: "/v1/machines/{machine}", For: Operator, Response: MachineStatus{}},
	{Method: "DELETE", Path: "/v1/machines/{machine}", For: Operator},
}

// BoatAccount describes the current connection without exposing the key.
type BoatAccount struct {
	Name     string `json:"name"`
	State    string `json:"state"`   // disconnected, connected, rejected, or unavailable
	Managed  bool   `json:"managed"` // Server supplies the key. It cannot be replaced here.
	Revision string `json:"revision"`
}

// EditBoat connects a key for the first time or replaces one on the same account.
// Send the revision from GET even for a first connection. On conflict read again.
type EditBoat struct {
	Key      string `json:"key"`
	Revision string `json:"revision"`
}

// MachineStatus is passive: it never wakes compute to answer a status request.
type MachineStatus struct {
	ID           id.Machine    `json:"id"`
	State        string        `json:"state"`
	Created      time.Time     `json:"created"`
	Provider     string        `json:"provider"`
	Environment  string        `json:"environment_id,omitempty"`
	Host         id.Host       `json:"host_id,omitempty"`
	Ready        bool          `json:"ready"`
	Online       bool          `json:"online"`
	Active       int           `json:"active_holds"`
	PowerProblem bool          `json:"power_problem"`
	Size         string        `json:"size,omitempty"`
	Version      string        `json:"install_version,omitempty"`
	Setup        *MachineSetup `json:"setup,omitempty"`
	Problem      string        `json:"problem,omitempty"`
}

type MachineSetup struct {
	State    string     `json:"state"`
	Attempt  int        `json:"attempt"`
	Command  id.Command `json:"command_id,omitempty"`
	ExitCode *int       `json:"exit_code,omitzero"`
	Reason   string     `json:"reason,omitempty"`
}

type RetryMachineSetup struct {
	Attempt         int  `json:"attempt"`
	UseProjectSetup bool `json:"use_project_setup"`
}
