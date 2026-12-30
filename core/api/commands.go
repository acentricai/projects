package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var CommandRoutes = []Route{
	{Method: "GET", Path: "/v1/machines/{machine}/commands", For: Operator, Response: []Command{}},
	{Method: "POST", Path: "/v1/machines/{machine}/commands", For: Operator, Key: true, Request: StartCommand{}, Response: Command{}},
	{Method: "GET", Path: "/v1/commands/{command}", For: Operator, Response: Command{}},
	{Method: "POST", Path: "/v1/commands/{command}/stop", For: Operator, Response: Command{}},
	{Method: "DELETE", Path: "/v1/commands/{command}", For: Operator},
	{Method: "GET", Path: "/v1/commands/{command}/output", For: Operator},
}

// StartCommand executes either a Bash script or a program with literal arguments.
// Idempotency-Key identifies the request. WaitMS may change across retries.
type StartCommand struct {
	Bash      string            `json:"bash,omitempty"`
	Program   string            `json:"program,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Cwd       string            `json:"cwd,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Stdin     []byte            `json:"stdin,omitempty"`
	TimeoutMS int64             `json:"timeout_ms,omitzero"`
	WaitMS    int64             `json:"wait_ms,omitzero"`
}

// Command is a saved snapshot, not an instruction to run anything.
type Command struct {
	ID            id.Command     `json:"id"`
	Machine       id.Machine     `json:"machine_id"`
	State         string         `json:"state"`
	SubmittedAt   time.Time      `json:"submitted_at"`
	StartedAt     time.Time      `json:"started_at,omitzero"`
	FinishedAt    time.Time      `json:"finished_at,omitzero"`
	StopRequested bool           `json:"stop_requested"`
	Setup         bool           `json:"setup,omitzero"`
	Problem       string         `json:"problem,omitempty"`
	Result        *CommandResult `json:"result,omitempty"`
}

type CommandResult struct {
	ExitCode   *int          `json:"exit_code"`
	StoppedBy  string        `json:"stopped_by"`
	DurationMS int64         `json:"duration_ms"`
	Bytes      int64         `json:"bytes"`
	Lines      int64         `json:"lines"`
	Tail       []byte        `json:"tail"`
	Files      []CommandFile `json:"files"`
}

type CommandFile struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}
