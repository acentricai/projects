package api

import "github.com/acentricai/projects/core/internal/id"

var setupRoutes = []Route{
	{Method: "GET", Path: "/v1/setup", For: Browser, Response: Setup{}},
}

// Setup says what a new installation has so far. It reports what Core knows and
// contacts nobody. The order of the steps is the client's business.
type Setup struct {
	Accounts bool `json:"accounts"` // A provider account is connected.
	Boat     bool `json:"boat"`     // Boat has a key.
	GitHub   bool `json:"github"`   // A GitHub account is connected.
	Owner    bool `json:"owner"`    // The owner has a name.

	// The project that was created with the key "first-project". It stays here
	// after that project is deleted. Then new projects need a fresh key.
	FirstProject id.Project `json:"first_project,omitempty"`
}
