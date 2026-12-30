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
	Name        string `json:"name"`                   // Lowercase letter, then lowercase letters, digits or hyphens. Up to 64 bytes.
	Description string `json:"description,omitempty"`  // Up to 4096 bytes.
	URL         string `json:"url"`                    // HTTPS or loopback HTTP. Up to 4096 bytes.
	BearerToken string `json:"bearer_token,omitempty"` // Write only. Up to 8192 bytes.
}

// EditResource changes only the supplied fields. Changing the URL of a
// credentialed resource requires replacing or explicitly clearing its token.
type EditResource struct {
	Revision    int64   `json:"revision"`
	Name        *string `json:"name,omitzero"`
	Description *string `json:"description,omitzero"`
	URL         *string `json:"url,omitzero"`
	BearerToken *string `json:"bearer_token,omitzero"` // Omit to keep the token, empty to clear it.
}

// A stale revision gives a conflict. Reload the resource list.
type ResourceRevision struct {
	Revision int64 `json:"revision"`
}

type ResourceDetail struct {
	Resource           Resource       `json:"resource"`
	Tools              []ResourceTool `json:"tools"`
	ManagedBy          string         `json:"managed_by"` // human or manager
	Members            []id.Member    `json:"members"`
	PendingRevocations int            `json:"pending_revocations"`
}
