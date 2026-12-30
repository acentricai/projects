package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
)

// A script is a JSON list of scenes. The first matching scene plays. Commands
// come only from the file chosen by the test, never from a received message.
// Example: [{"when":"hello","steps":[{"calls":[{"name":"send_message","id":"reply",
// "arguments":{"to":"human","content":"Hi"}}]},{"finish":"Done"}]}]
type script []struct {
	When  string `json:"when"`
	Steps []struct {
		Calls   []provider.ToolCall `json:"calls"`
		Say     string              `json:"say"`
		Steer   bool                `json:"steer"`   // Wait for input and acknowledge it.
		Compact bool                `json:"compact"` // Summarize what came before.
		Wait    bool                `json:"wait"`    // Hold the turn open until cancelled.
		Finish  string              `json:"finish"`
		Arm     string              `json:"arm"`     // Arm a crash only after earlier steps (e.g. store writes).
		Missing bool                `json:"missing"` // No native history and no safe rollback.
		Lost    string              `json:"lost"`    // Native answer, but no commit.
	} `json:"steps"`
}

func readScript(path string) (script, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s script
	// The inner tool schema and its raw arguments use the provider's JSON names.
	if json.Unmarshal(data, &s, json.RejectUnknownMembers(true), json.MatchCaseInsensitiveNames(true)) != nil {
		return nil, errors.New("invalid script JSON")
	}
	for _, scene := range s {
		ids := map[string]bool{}
		for _, step := range scene.Steps {
			n := 0
			for _, set := range []bool{len(step.Calls) > 0, step.Say != "", step.Steer, step.Compact, step.Wait, step.Finish != "", step.Lost != "", step.Missing, step.Arm != ""} {
				if set {
					n++
				}
			}
			if n != 1 {
				return nil, errors.New("expected one action per script step")
			}
			for _, c := range step.Calls {
				if c.Name == "" || c.ID == "" || ids[c.ID] {
					return nil, errors.New("a scripted tool call needs a name and a unique ID")
				}
				ids[c.ID] = true
			}
		}
	}
	return s, nil
}

func (s script) play(t *scripted.Turn) {
	for _, scene := range s {
		if !strings.Contains(t.Request.Input, scene.When) {
			continue
		}
		for _, step := range scene.Steps {
			switch {
			case len(step.Calls) > 0:
				t.Call(slices.Clone(step.Calls)...)
			case step.Say != "":
				t.Say(step.Say)
			case step.Steer:
				select {
				case r := <-t.Steers:
					t.Record(r)
				case <-t.Done():
					return
				}
			case step.Compact:
				t.Compact(provider.CompactionCompleted)
			case step.Wait:
				<-t.Done()
				return
			case step.Finish != "":
				t.Finish(step.Finish)
				return
			case step.Arm != "":
				faulttest.StopAt(step.Arm)
			case step.Missing:
				t.Lose(provider.NativeRunUnknown, "")
				return
			case step.Lost != "":
				t.Lose(provider.NativeRunCompleted, step.Lost)
				return
			}
		}
		break
	}
	t.Finish("Done")
}

// Register the one scripted account on first use and reopen it thereafter.
// Tests use the ordinary account ID and grants when they create a project.
func (s script) open(ctx context.Context, db *store.DB, log *events.Log, state string) (*accounts.Service, error) {
	home, err := filepath.Abs(filepath.Join(state, "scripted"))
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(home, 0700); err != nil {
		return nil, err
	}
	ac := accounts.New(db, log, map[string]accounts.Factory{scripted.Model: func(_ context.Context, profile provider.Profile) (provider.Provider, error) {
		return scripted.OpenDisk(profile, s.play)
	}})
	a, err := ac.Register(ctx, scripted.Model, "Scripted", home)
	if err == nil {
		err = os.WriteFile(filepath.Join(home, "account-id"), []byte(a.ID), 0600)
	}
	if err != nil {
		ac.Close()
		return nil, err
	}
	return ac, nil
}
