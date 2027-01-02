package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/commands/bash"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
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

func TestBashBeforeDispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema, commands.Schema)
	ms := machines.New(db, events.New(), nil, placestest.Config())
	// No installer: provisioning fails without making a provider request.
	if err := ms.Start(ctx, machines.Handlers{}); err != nil {
		t.Fatal(err)
	}
	defer ms.Close()
	at := loop.Attempt{Run: "run", Subject: team.Subject{Agent: "a"}}
	if err := db.Write(ctx, func(tx *store.Tx) error {
		m, err := ms.Reserve(tx, machines.Spec{})
		if err != nil {
			return err
		}
		at.Machine = m
		return ms.Provision(tx, m)
	}); err != nil {
		t.Fatal(err)
	}
	jobs := commands.New(db, ms)
	n := &Native{DB: db, Jobs: jobs, Bash: bash.New(jobs)}
	done := make(chan error, 1)
	go func() {
		done <- jobs.Run(ctx, commands.Handlers{Deliver: func(*store.Tx, commands.Status, commands.Notice) error { return nil }})
	}()
	defer func() { cancel(); <-done }()
	for _, tc := range []struct{ script, want string }{{"true", "provisioning failed"}, {strings.Repeat("x", 24<<20), "24 MiB"}} {
		c := provider.ToolCall{ID: tc.want, Name: bash.Name, Arguments: json.RawMessage(`{"command":"` + tc.script + `"}`)}
		got, err := n.Call(ctx, at, c, nil)
		if err != nil || !got.IsError || !strings.Contains(got.Text, "not started") || !strings.Contains(got.Text, tc.want) {
			t.Errorf("got %+v, %v; want not started: %s", got, err, tc.want)
		}
	}
	if list, err := jobs.List(ctx, at.Machine); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
}
