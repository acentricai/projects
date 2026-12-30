package provider

import (
	"fmt"
	"slices"
)

// EffectiveSettings is native evidence for a completed managed run.
// Empty fields and nil pointers mean unknown. These are configuration
// observations, not proof of server-side routing, pricing or entitlement.
type EffectiveSettings struct {
	Reasoning  Reasoning `json:",omitempty"`
	Persistent *bool     `json:",omitempty"`
	Verbosity  Verbosity `json:",omitempty"`
}

// Validate checks the shared vocabulary independently of an account.
func (x Settings) Validate() error {
	if x.Persistent && x.Reasoning != "" && x.Reasoning != ReasoningDefault {
		return ErrInvalidRequest
	}
	switch x.Reasoning {
	case "", ReasoningDefault, ReasoningLow, ReasoningMedium, ReasoningHigh, ReasoningXHigh, ReasoningMax:
	default:
		return ErrInvalidRequest
	}
	switch x.Verbosity {
	case "", VerbosityDefault, VerbosityLow, VerbosityMedium, VerbosityHigh:
	default:
		return ErrInvalidRequest
	}
	return nil
}

// ValidateSettings checks an existing model snapshot without contacting the
// provider. Explicit overrides need positive evidence. For inactive ACP
// choices use Provider.ValidateSettings to query the selected model.
func (m Model) ValidateSettings(x Settings) error {
	if err := x.Validate(); err != nil {
		return err
	}
	c := m.Capabilities
	switch {
	case x.Reasoning != "" && x.Reasoning != ReasoningDefault && (!slices.Contains(c.Reasoning.Levels, x.Reasoning) || c.Reasoning.Supported != nil && !*c.Reasoning.Supported):
		return fmt.Errorf("%w: reasoning %q", ErrUnsupported, x.Reasoning)
	case x.Persistent && (c.Persistent.Supported == nil || !*c.Persistent.Supported):
		return fmt.Errorf("%w: persistent", ErrUnsupported)
	case x.Verbosity != "" && x.Verbosity != VerbosityDefault && (c.Output.SupportsVerbosity == nil || !*c.Output.SupportsVerbosity):
		return fmt.Errorf("%w: verbosity", ErrUnsupported)
	}
	return nil
}
