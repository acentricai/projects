package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var hostRoutes = []Route{
	{Method: "GET", Path: "/v1/hosts/key", For: Operator, Response: CoreKey{}},
	{Method: "POST", Path: "/v1/hosts", For: Operator, Key: true, Request: HostRegistration{}, Response: HostRegistered{}},
	{Method: "GET", Path: "/v1/hosts", For: Operator, Response: []HostStatus{}},
	{Method: "POST", Path: "/v1/hosts/{host}/probe", For: Operator},
	{Method: "DELETE", Path: "/v1/hosts/{host}", For: Operator},
	{Method: "GET", Path: "/v1/hosts/{host}", For: Operator, Response: HostStatus{}},
	{Method: "POST", Path: "/v1/hosts/{host}/refresh", For: Operator},

	{Method: "GET", Path: "/v1/personal-machines", For: Browser, Response: []PersonalMachine{}},
	{Method: "DELETE", Path: "/v1/personal-machines/{machine}", For: Browser},
	{Method: "GET", Path: "/v1/machine-links", For: Browser, Response: []MachineLink{}}, // This client's unexpired link, if any.
	{Method: "POST", Path: "/v1/machine-links", For: Browser, Key: true, Response: MachineLink{}},
	{Method: "DELETE", Path: "/v1/machine-links/{link}", For: Browser},
}

type CoreKey struct {
	PublicKey []byte `json:"public_key"`
}

// HostRegistration accepts the record printed by host init. The bind address
// is not a trusted dial target; only the operator supplies the Boat endpoint.
type HostRegistration struct {
	ID        id.Host `json:"id"`
	PublicKey []byte  `json:"public_key"`
	Mode      string  `json:"mode"`
	Address   string  `json:"address,omitempty"`
	Endpoint  string  `json:"endpoint,omitempty"`
}

type HostRegistered struct {
	ID id.Host `json:"id"`
}

type HostStatus struct {
	ID         id.Host `json:"id"`
	Online     bool    `json:"online"`
	Ready      bool    `json:"ready"`
	Generation int64   `json:"generation"`
	Version    string  `json:"version,omitempty"`
	Problem    string  `json:"problem,omitempty"`
}

// PersonalMachine includes offline Machines. Only an available one may
// be chosen for a new Manager. Removing it never deletes the computer.
type PersonalMachine struct {
	ID        id.Machine `json:"id"`
	Name      string     `json:"name"`
	OS        string     `json:"os"`
	Arch      string     `json:"arch"`
	Online    bool       `json:"online"`
	Available bool       `json:"available"`
	Outdated  bool       `json:"outdated,omitzero"` // A compatible older Host can still be online.
	Reason    string     `json:"reason,omitempty"`  // How to update this personal computer.
	Project   id.Project `json:"project,omitempty"` // The project using it, if any.
}

// MachineLink reserves the ID of a personal Machine. Treat the command
// as a secret. Issuing another link replaces this client's previous one.
type MachineLink struct {
	ID        id.Machine `json:"id"`
	Command   string     `json:"command"`
	ExpiresAt time.Time  `json:"expires_at"`
}
