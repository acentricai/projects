package api

import "time"

var statusRoutes = []Route{
	{Method: "GET", Path: "/v1/status", For: Browser, Response: Status{}},
}

// Status says that Core runs, and which one.
type Status struct {
	Version   string    `json:"version"`
	StartedAt time.Time `json:"started_at"`
}
