package api

import (
	"encoding/json/v2"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
)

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

// UnmarshalJSON distinguishes null from an explicit {} rule, which grants
// every setting of the model. Never turn malformed input into permission.
func (g *Grants) UnmarshalJSON(data []byte) error {
	var input map[id.Account]map[string]*ModelGrant
	if err := json.Unmarshal(data, &input, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if input == nil {
		return errors.New("expected grants")
	}
	out := make(Grants, len(input))
	for account, rules := range input {
		if account == "" || rules == nil {
			return errors.New("expected an account and its model grants")
		}
		out[account] = make(map[string]ModelGrant, len(rules))
		for model, rule := range rules {
			if model == "" || rule == nil {
				return errors.New("expected a model and its grant")
			}
			out[account][model] = *rule
		}
	}
	*g = out
	return nil
}
