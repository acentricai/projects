package api

import "github.com/acentricai/projects/core/internal/id"

var resourceRoutes = []Route{
	// Lists have ChangeHeader. A change to a project's registrations touches that project.
	{Method: "GET", Path: "/v1/projects/{project}/resources", For: Browser, Response: ResourceSettings{}},
	{Method: "POST", Path: "/v1/projects/{project}/resources", For: Browser, Key: true, Request: CreateResource{}, Response: Resource{}},
	{Method: "PATCH", Path: "/v1/projects/{project}/resources/{resource}", For: Browser, Request: EditResource{}, Response: Resource{}},
	{Method: "DELETE", Path: "/v1/projects/{project}/resources/{resource}", For: Browser, Request: ResourceRevision{}},
	{Method: "POST", Path: "/v1/projects/{project}/resources/{resource}/refresh", For: Browser, Request: ResourceRevision{}, Response: Resource{}},
	// The query must include ?revision=N. This reads the saved catalog, even offline.
	{Method: "GET", Path: "/v1/projects/{project}/resources/{resource}/tools", For: Browser, Response: []ResourceTool{}},

	{Method: "GET", Path: "/v1/projects/{project}/resources/{resource}", For: Operator, Response: ResourceDetail{}},
	{Method: "PUT", Path: "/v1/projects/{project}/resources/{resource}/manager", For: Operator, Request: ResourceRights{}},
	{Method: "POST", Path: "/v1/projects/{project}/resources/{resource}/call", For: Operator, Key: true, Request: ResourceCall{}, Response: ResourceResult{}},
	{Method: "GET", Path: "/v1/projects/{project}/members/{member}/resources", For: Operator, Response: []Resource{}},
	{Method: "PUT", Path: "/v1/projects/{project}/members/{member}/resources/{resource}", For: Operator},
	{Method: "DELETE", Path: "/v1/projects/{project}/members/{member}/resources/{resource}", For: Operator},
}

type ResourceSettings struct {
	Ready     bool       `json:"ready"`
	Resources []Resource `json:"resources"` // By name.
}

type Resource struct {
	ID             id.Resource `json:"id"`
	Revision       int64       `json:"revision"`
	Name           string      `json:"name"`
	Description    string      `json:"description"`
	URL            string      `json:"url"`
	HasBearerToken bool        `json:"has_bearer_token"`
	ToolCount      int         `json:"tool_count"`
}

type ResourceTool struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Args    string `json:"args,omitempty"`
	Details string `json:"details,omitempty"`
	Stdin   bool   `json:"stdin"`
}

type CreateResource struct {
	Name        string          `json:"name"`                   // Lowercase letter, then lowercase letters, digits or hyphens. Up to 64 bytes.
	Description string          `json:"description,omitempty"`  // Up to 4096 bytes.
	URL         string          `json:"url"`                    // HTTPS or loopback HTTP. Up to 4096 bytes.
	BearerToken string          `json:"bearer_token,omitempty"` // Write only. Up to 8192 bytes.
	Manager     *ResourceRights `json:"manager,omitempty"`      // Neither right by default. Settings grants both.
}

// EditResource changes only the supplied fields. Changing the URL of a
// credentialed resource requires replacing or explicitly clearing its token.
type EditResource struct {
	Revision    int64   `json:"revision"`
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	URL         *string `json:"url,omitempty"`
	BearerToken *string `json:"bearer_token,omitempty"` // Omit to keep the token, empty to clear it.
}

// A stale revision gives a conflict. Reload the resource list.
type ResourceRevision struct {
	Revision int64 `json:"revision"`
}

type ResourceDetail struct {
	Resource           Resource       `json:"resource"`
	Tools              []ResourceTool `json:"tools"`
	ManagedBy          string         `json:"managed_by"` // human or manager
	Manager            ResourceRights `json:"manager"`
	Members            []id.Member    `json:"members"`
	PendingRevocations int            `json:"pending_revocations"`
}

type ResourceRights struct {
	Use      bool `json:"use"`
	Delegate bool `json:"delegate"`
}

// Supply at most one stdin. An empty stream is different from no input.
type ResourceCall struct {
	Tool        string   `json:"tool"`
	Args        []string `json:"args,omitempty"`
	Stdin       *string  `json:"stdin,omitempty"`
	StdinBase64 *string  `json:"stdin_base64,omitempty"`
}

type ResourceResult struct {
	ExitCode     int     `json:"exit_code"`
	Stdout       *string `json:"stdout,omitempty"`
	Stderr       *string `json:"stderr,omitempty"`
	StdoutBase64 string  `json:"stdout_base64,omitempty"`
	StderrBase64 string  `json:"stderr_base64,omitempty"`
}
