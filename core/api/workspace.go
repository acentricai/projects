package api

var workspaceRoutes = []Route{
	{Method: "GET", Path: "/v1/projects/{project}/manager/ports", For: Browser, Response: []Port{}},
}

// Port is a TCP port on which a program on the Manager's Machine listens.
type Port struct {
	Port    uint16 `json:"port"`
	Process string `json:"process,omitempty"` // Left out if it is not known.
}
