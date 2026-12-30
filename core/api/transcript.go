package api

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

// Only the operator can inspect raw tool arguments and results.
var transcriptRoutes = []Route{
	// Oldest first. ?after= leaves out everything up to a position, ?through=
	// everything behind one. ?kind= selects events: user_message, steer_message,
	// assistant_message, tool_call or tool_finished. ?limit= is 100 unless given, and
	// at most 1000. ?agent= selects a subagent of the member.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/transcript", For: Operator, Response: []Entry{}},
	// Everything up to the moment of the request, as a file. ?format= is markdown or
	// jsonl, with one Entry in each line. Takes ?after=, ?through= and ?agent= too. A
	// transfer that breaks off is not complete.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/transcript/export", For: Operator},
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/pause", For: Operator, Response: Member{}},
}

// Entry belongs to one turn, including turns that rolled back. Use its
// position as ?after= to read the next page.
type Entry struct {
	Position   int64           `json:"position"` // Grows across all agents, with gaps.
	At         time.Time       `json:"at"`
	Run        id.Run          `json:"run"`
	Provider   string          `json:"provider"`
	Session    string          `json:"session"`             // Of the provider.
	Choice     Choice          `json:"choice"`              // Of the turn, not the one saved now.
	Outcome    string          `json:"outcome"`             // active, uncertain, committed, adopted or rolled_back
	Final      int64           `json:"final,omitzero"`      // The sequence of the last message of the turn, once known.
	Event      json.RawMessage `json:"event"`               // Its sequence counts within the turn.
	Origins    json.RawMessage `json:"origins,omitempty"`   // The inputs that a user or steer message was made of.
	Compaction bool            `json:"compaction,omitzero"` // After this event the provider summarized what came before.
}
