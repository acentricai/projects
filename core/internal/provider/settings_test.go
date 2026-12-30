package provider

import (
	"errors"
	"testing"
)

func TestSettingsRequirePositiveEvidence(t *testing.T) {
	var m Model
	if err := m.ValidateSettings(Settings{Reasoning: ReasoningDefault, Verbosity: VerbosityDefault}); err != nil {
		t.Fatal(err)
	}
	for _, x := range []Settings{{Reasoning: ReasoningHigh}, {Persistent: true}, {Verbosity: VerbosityLow}} {
		if err := m.ValidateSettings(x); !errors.Is(err, ErrUnsupported) {
			t.Fatalf("accepted unknown capability %+v", x)
		}
	}
	m.Capabilities.Reasoning.Levels = []Reasoning{ReasoningHigh}
	m.Capabilities.Persistent.Supported = new(true)
	m.Capabilities.Output.SupportsVerbosity = new(true)
	if err := m.ValidateSettings(Settings{Reasoning: ReasoningHigh, Verbosity: VerbosityHigh}); err != nil {
		t.Fatal(err)
	}
	if err := m.ValidateSettings(Settings{Reasoning: ReasoningHigh, Persistent: true}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("combined effort and persistent")
	}
	if err := m.ValidateSettings(Settings{Reasoning: ReasoningMax}); !errors.Is(err, ErrUnsupported) {
		t.Fatal("unlisted effort")
	}
}
