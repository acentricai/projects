package api

var workspaceRoutes = []Route{
	// Wakes the Machine, like everything about terminals and previews.
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/ports", For: Browser, Response: []Port{}},
}

// Port is a TCP port on which a program on the member's Machine listens.
type Port struct {
	Port    uint16 `json:"port"`
	Process string `json:"process,omitempty"` // Left out if it is not known.
}
