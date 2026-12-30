package tools

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/team"
)

func TestNativeDefinitions(t *testing.T) {
	native := new(Native)
	for _, tc := range []struct {
		role team.Role
		to   string
	}{
		{team.Manager, "Use human or a member ID."},
		{team.Member, "Use human, manager, or a subagent name or ID (ag-...)."},
		{team.Subagent, "Use parent."},
	} {
		defs := native.Definitions(team.Subject{Role: tc.role})
		if len(defs) != 2 || defs[0].Name != "bash" || defs[1].Name != "send_message" {
			t.Fatal("unexpected native tool surface")
		}
		for _, def := range defs {
			var schema struct {
				Properties map[string]struct{ Description string }
				Required   []string
				Additional *bool `json:"additionalProperties"`
			}
			if err := json.Unmarshal(def.InputSchema, &schema); err != nil {
				t.Fatal(err)
			}
			fields, required := []string{"command", "cwd", "wait", "timeout"}, []string{"command"}
			if def.Name == "send_message" {
				fields, required = []string{"to", "content", "attachments", "reply_to"}, []string{"to", "content"}
				if schema.Properties["to"].Description != tc.to {
					t.Fatal(tc.role, schema.Properties["to"])
				}
			}
			if len(schema.Properties) != len(fields) || !slices.Equal(schema.Required, required) || schema.Additional == nil || *schema.Additional {
				t.Fatal(string(def.InputSchema))
			}
			for _, key := range fields {
				if schema.Properties[key].Description == "" {
					t.Fatal("missing field description", key)
				}
			}
		}
	}
}

func TestNativeArgumentErrors(t *testing.T) {
	n := &Native{Bash: bash.New(nil)}
	at := loop.Attempt{Run: "run", Subject: team.Subject{Agent: "a", Machine: "m"}}
	for _, c := range []provider.ToolCall{
		{ID: "old", Name: "stop", Arguments: json.RawMessage(`{"target":"b1"}`)},
		{ID: "bad", Name: "bash", Arguments: json.RawMessage(`{"command":"true","agent":"other"}`)},
		{ID: "bad", Name: "send_message", Arguments: json.RawMessage(`{"to":"parent","content":"x","from":"human"}`)},
		{ID: "bad", Name: "send_message", Arguments: json.RawMessage(`{"content":"x"}`)},
		{ID: "bad", Name: "send_message", Arguments: json.RawMessage(`{"to":"human","content":"x"} {}`)},
		{ID: "bad", Name: "send_message", Arguments: json.RawMessage(`{"to":"human","content":"   "}`)},
		{ID: "bad", Name: "send_message", Arguments: json.RawMessage(`{"to":"self","content":"x"}`)},
		{Name: "send_message", Arguments: json.RawMessage(`{"to":"human","content":"x"}`)},
	} {
		got, err := n.Call(t.Context(), at, c, nil)
		if err != nil || !got.IsError {
			t.Fatal(c, got, err)
		}
	}
}
