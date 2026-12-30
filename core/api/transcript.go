package api

import (
	"encoding/json"
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

// Only the operator can inspect raw tool arguments and results.
var transcriptRoutes = []Route{
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/transcript", For: Operator, Response: []Entry{}},
	{Method: "POST", Path: "/v1/projects/{project}/members/{member}/pause", For: Operator, Response: Member{}},
}

// Entry belongs to one turn, including turns that rolled back. Use its
// position as ?after= to read the next page.
type Entry struct {
	Position int64           `json:"position"`
	At       time.Time       `json:"at"`
	Run      id.Run          `json:"run"`
	Outcome  string          `json:"outcome"`
	Event    json.RawMessage `json:"event"`
}
