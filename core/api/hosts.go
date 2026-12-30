package api

import "github.com/acentricai/projects/core/internal/id"

var hostRoutes = []Route{
	{Method: "GET", Path: "/v1/hosts/key", For: Operator, Response: CoreKey{}},
	{Method: "POST", Path: "/v1/hosts", For: Operator, Key: true, Request: HostRegistration{}, Response: HostRegistered{}},
	{Method: "GET", Path: "/v1/hosts", For: Operator, Response: []HostStatus{}},
	{Method: "POST", Path: "/v1/hosts/{host}/probe", For: Operator},
	{Method: "DELETE", Path: "/v1/hosts/{host}", For: Operator},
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
