package api

import "time"

// The terminals of the Manager's Machine. "busy" means that the project is still
// being set up or that the Machine restarts, and "offline" that it cannot be used.
// Allow 90 seconds, because the Machine may have to wake up.
//
// GET …/manager/terminal is a WebSocket. The client first sends a TerminalOpen as
// text. The first answer is a TerminalMessage "ready". From then on, binary
// messages are what the terminal reads and writes. The client sends a
// TerminalResize as text when its size changes. At the end the reason of the close
// frame is a TerminalEnd, or empty if the connection was lost.
//
// Closing the WebSocket leaves the shell running. DELETE ends it.
var terminalRoutes = []Route{
	{Method: "GET", Path: "/v1/projects/{project}/manager/terminals", For: Browser, Response: []Terminal{}},
	{Method: "DELETE", Path: "/v1/projects/{project}/manager/terminals/{terminal}", For: Browser},
	{Method: "GET", Path: "/v1/projects/{project}/manager/terminal", For: Browser},

	// The same for any Machine. The WebSocket starts with an OpenMachineTerminal.
	{Method: "GET", Path: "/v1/machines/{machine}/terminals", For: Operator, Response: []MachineTerminal{}},
	{Method: "DELETE", Path: "/v1/machines/{machine}/terminals/{terminal}", For: Operator},
	{Method: "GET", Path: "/v1/machines/{machine}/terminal", For: Operator},
}

type Terminal struct {
	ID       string `json:"id"`
	Attached bool   `json:"attached"` // Someone uses it. Connecting to it takes it over.
}

// TerminalOpen starts a shell, or connects to one that is running.
type TerminalOpen struct {
	ID   string `json:"id,omitempty"` // Left out starts a new one.
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

type TerminalResize struct {
	Type string `json:"type"` // "resize"
	Cols uint16 `json:"cols"`
	Rows uint16 `json:"rows"`
}

type TerminalMessage struct {
	Type TerminalMessageType `json:"type"`
	ID   string              `json:"id,omitempty"`  // With "ready".
	Code int                 `json:"code,omitzero"` // With "exit". Left out is 0.
}

type TerminalMessageType string

const (
	TerminalReady TerminalMessageType = "ready"
	TerminalExit  TerminalMessageType = "exit" // The shell has ended.
)

// TerminalEnd says why the connection to a terminal was closed.
type TerminalEnd string

const (
	TerminalExited       TerminalEnd = "exited"       // After the message "exit".
	TerminalGone         TerminalEnd = "gone"         // There is no such terminal any more.
	TerminalDetached     TerminalEnd = "detached"     // Someone else took it over, or the client read too slowly.
	TerminalReassigned   TerminalEnd = "reassigned"   // The Manager has another Machine now.
	TerminalDisconnected TerminalEnd = "disconnected" // The connection to the Machine was lost.
	TerminalBusy         TerminalEnd = "busy"         // The project is being set up, or its Machine restarts. Try again shortly.
	TerminalUnavailable  TerminalEnd = "unavailable"  // It could not be opened, for example because the Machine is offline.
	TerminalInvalid      TerminalEnd = "invalid"      // The client sent something else than described.
)

type MachineTerminal struct {
	ID        string    `json:"id"`
	Attached  bool      `json:"attached"`
	Cwd       string    `json:"cwd"`
	Cols      uint16    `json:"cols"`
	Rows      uint16    `json:"rows"`
	StartedAt time.Time `json:"started_at"`
}

// OpenMachineTerminal starts a terminal, or connects to one that is running. With an
// ID, nothing else may be set. Without a size, a new one has 80 by 24.
type OpenMachineTerminal struct {
	ID      *string           `json:"id,omitzero"`
	Command string            `json:"command,omitempty"` // Runs with bash -c. Left out is the login shell.
	Cwd     string            `json:"cwd,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Cols    uint16            `json:"cols,omitzero"`
	Rows    uint16            `json:"rows,omitzero"`
}
