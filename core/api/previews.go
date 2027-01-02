package api

import "github.com/acentricai/projects/core/internal/id"

// Gateway shows a web server on a member's Machine to a paired browser. It owns
// the addresses, tickets and cookies of previews. Core opens every connection, and
// checks each time that the member still has the same Machine.
//
// GET …/previews/{port}?machine=… needs "Connection: Upgrade" and "Upgrade: tcp".
// After the answer 101, the connection carries the bytes of one new connection to
// that port. It ends when the member gets another Machine or is deleted.
//
// Both answer "busy" while the Machine is being set up or restarts, "offline" if it
// cannot be used, also because its setup failed, and "unavailable" if nothing listens
// on the port. The second answers "conflict" if the member has another Machine by now.
var previewRoutes = []Route{
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/previews", For: Front, Request: CheckPreview{}, Response: Preview{}},
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/previews/{port}", For: Front},
}

// CheckPreview asks whether something listens on a port.
type CheckPreview struct {
	Port uint16 `json:"port"`
}

// Preview says what access to the port is for. Gateway keeps the Machine with the
// access that it gives, and names it with every connection. Then the access does
// not carry over to a Machine that the member gets later.
type Preview struct {
	Machine id.Machine `json:"machine"`
	// What is left of the five seconds for asking the port and recording the access.
	// They begin when the Machine is awake.
	LeftMillis int64 `json:"left_ms"`
}
