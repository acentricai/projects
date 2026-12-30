package api

import "github.com/acentricai/projects/core/internal/id"

var projectRoutes = []Route{
	{Method: "GET", Path: "/v1/projects", For: Browser, Response: []Project{}}, // The oldest first, with ChangeHeader.
	{Method: "POST", Path: "/v1/projects", For: Browser, Key: true, Request: CreateProject{}, Response: Project{}},
	{Method: "PATCH", Path: "/v1/projects/{project}", For: Browser, Request: EditProject{}, Response: Project{}},
	{Method: "DELETE", Path: "/v1/projects/{project}", For: Browser, Request: DeleteProject{}},
	{Method: "GET", Path: "/v1/projects/{project}/avatar/{version}", For: Browser}, // Avatar.Picture leads here.
}

type Project struct {
	ID       id.Project `json:"id"`
	Name     string     `json:"name"`
	Timezone string     `json:"timezone"` // Such as "Europe/Berlin". Never empty.
	Avatar   Avatar     `json:"avatar"`
	Manager  id.Member  `json:"manager"`
	Revision int64      `json:"revision"` // Goes up with every edit.
}

// CreateProject makes a project with its Manager. The answer comes before the
// Machine is ready.
//
// "denied" means that a model is not allowed or not offered any more, "busy" that
// the Machine is in use. "conflict" means that the key was used for something else.
// For the key "first-project", the project then exists already.
type CreateProject struct {
	Name    string     `json:"name"`            // Up to 256 bytes.
	Avatar  *NewAvatar `json:"avatar,omitzero"` // Left out is any gradient.
	Grants  Grants     `json:"grants"`
	Manager Choice     `json:"manager"`

	// The Manager's Machine: the size of a new sandbox, or an own Machine of the
	// owner that is free.
	Size    string     `json:"size,omitempty"`
	Machine id.Machine `json:"machine,omitempty"`
}

// EditProject changes what is set. Revision is the one that the person saw. If it is
// not the current one, nothing changes, and Error.Current is the Project.
type EditProject struct {
	Revision int64      `json:"revision"`
	Name     *string    `json:"name,omitzero"`
	Timezone *string    `json:"timezone,omitzero"`
	Avatar   *NewAvatar `json:"avatar,omitzero"`
}

// DeleteProject repeats the current name, so that nobody deletes the wrong one.
type DeleteProject struct {
	Name string `json:"name"`
}
