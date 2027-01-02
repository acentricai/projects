package api

import "github.com/acentricai/projects/core/internal/id"

var placeRoutes = []Route{
	{Method: "GET", Path: "/v1/places", For: Browser, Response: []Place{}},
	{Method: "POST", Path: "/v1/places", For: Browser, Key: true, Request: ConnectPlace{}, Response: Place{}},
	{Method: "PATCH", Path: "/v1/places/{place}", For: Browser, Request: EditPlace{}, Response: Place{}},
	{Method: "DELETE", Path: "/v1/places/{place}", For: Browser},
}

// Place describes a connection and its use, never its credential.
type Place struct {
	ID       id.Place     `json:"id"`
	Name     string       `json:"name"`
	Provider string       `json:"provider"`
	Kind     PlaceKind    `json:"kind"`
	Owner    string       `json:"owner"`
	State    PlaceState   `json:"state"`
	Managed  bool         `json:"managed"` // The server supplies the key.
	Revision string       `json:"revision"`
	Sizes    []string     `json:"sizes"`
	Machine  id.Machine   `json:"machine,omitempty"` // A computer already enrolled as a Machine.
	Machines int          `json:"machines"`
	Projects []id.Project `json:"projects"`
}

type PlaceKind string

const (
	PlaceSandbox  PlaceKind = "sandbox"
	PlaceComputer PlaceKind = "computer"
)

type PlaceState string

const (
	PlaceConnected    PlaceState = "connected"
	PlaceRejected     PlaceState = "rejected"
	PlaceUnavailable  PlaceState = "unavailable"
	PlaceDisconnected PlaceState = "disconnected"
	PlaceAway         PlaceState = "away"
)

type ConnectPlace struct {
	Provider string `json:"provider"`
	Name     string `json:"name"`
	Key      string `json:"key"`
}

type EditPlace struct {
	Revision string  `json:"revision"`
	Name     *string `json:"name,omitzero"`
	Key      *string `json:"key,omitzero"`
}
