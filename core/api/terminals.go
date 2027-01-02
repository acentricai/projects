package api

// The terminals of a member's Machine, also of the Manager's. An archived member still
// has its Machine, and using it does not reopen the member. "busy" means that the
// Machine is still being set up or restarts, and "offline" that it cannot be used.
// Every request here wakes the Machine, so allow 90 seconds.
//
// GET …/terminal is a WebSocket. The client first sends a TerminalOpen as
// text. The first answer is a TerminalMessage "ready". From then on, binary
// messages are what the terminal reads and writes. The client sends a
// TerminalResize as text when its size changes. At the end the reason of the close
// frame is a TerminalEnd, or empty if the connection was lost.
//
// Closing the WebSocket leaves the shell running. DELETE ends it.
var terminalRoutes = []Route{
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/terminals", For: Browser, Response: []Terminal{}},
	{Method: "DELETE", Path: "/v1/projects/{project}/members/{member}/terminals/{terminal}", For: Browser},
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/terminal", For: Browser},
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
	TerminalReassigned   TerminalEnd = "reassigned"   // The member has another Machine now, or is deleted.
	TerminalDisconnected TerminalEnd = "disconnected" // The connection to the Machine was lost.
	TerminalBusy         TerminalEnd = "busy"         // The Machine is being set up or restarts. Try again shortly.
	TerminalUnavailable  TerminalEnd = "unavailable"  // It could not be opened, for example because the Machine is offline.
	TerminalInvalid      TerminalEnd = "invalid"      // The client sent something else than described.
)
