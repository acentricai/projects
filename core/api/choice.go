package api

import "github.com/acentricai/projects/core/internal/id"

// Choice is the account, model and settings of an agent.
type Choice struct {
	Account    id.Account `json:"account"`
	Model      string     `json:"model"`
	Reasoning  string     `json:"reasoning,omitempty"` // Left out is the default.
	Persistent bool       `json:"persistent,omitzero"` // Left out is false.
}

// Grants are the models that a project may use, by account and model ID. What is
// left out is not allowed.
type Grants map[id.Account]map[string]ModelGrant

// ModelGrant allows a model, except for some settings.
type ModelGrant struct {
	DisabledReasoning []string `json:"disabled_reasoning,omitempty"`
	DisablePersistent bool     `json:"disable_persistent,omitzero"`
}
