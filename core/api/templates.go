package api

import "time"

var templateRoutes = []Route{
	{Method: "GET", Path: "/v1/projects/{project}/template", For: Browser, Response: ProjectTemplate{}},
	{Method: "POST", Path: "/v1/projects/{project}/template", For: Browser, Key: true, Request: EditTemplate{}, Response: ProjectTemplate{}},
}

// ProjectTemplate shows the draft and latest build. Active means future
// sandboxes use the last successful snapshot, even after a failed rebuild.
type ProjectTemplate struct {
	Revision  int64     `json:"revision"`
	Script    string    `json:"script"`
	State     string    `json:"state"` // idle, queued, building, saving, cleaning, ready, failed or clearing
	Busy      bool      `json:"busy"`
	Active    bool      `json:"active"`
	Changed   bool      `json:"changed"` // The draft differs from the active script.
	BuiltAt   time.Time `json:"built_at,omitzero"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Logs      string    `json:"logs,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// EditTemplate always uses the revision last seen. An update saves only
// the draft. Build and clear return before the remote work is complete.
type EditTemplate struct {
	Revision int64   `json:"revision"`
	Action   string  `json:"action"`          // update, build or clear
	Script   *string `json:"script,omitzero"` // Required only for update. Up to 1 MiB; empty is valid.
}
