package api

import (
	"encoding/json/v2"
	"errors"

	"github.com/acentricai/projects/core/internal/id"
)

var projectRoutes = []Route{
	{Method: "GET", Path: "/v1/projects", For: Browser, Response: []Project{}}, // The oldest first, with ChangeHeader.
	{Method: "POST", Path: "/v1/projects", For: Browser, Key: true, Request: CreateProject{}, Response: Project{}},
	{Method: "PATCH", Path: "/v1/projects/{project}", For: Browser, Request: EditProject{}, Response: Project{}},
	{Method: "DELETE", Path: "/v1/projects/{project}", For: Browser, Request: DeleteProject{}},
	{Method: "GET", Path: "/v1/projects/{project}/avatar/{version}", For: Browser}, // Avatar.Picture leads here.
	{Method: "GET", Path: "/v1/projects/{project}", For: Browser, Response: Project{}},
	{Method: "POST", Path: "/v1/projects/{project}/provision", For: Browser, Key: true, Request: RetryMachineSetup{}, Response: Project{}},
	{Method: "GET", Path: "/v1/projects/{project}/machines", For: Browser, Response: MachineDefaults{}},
	{Method: "PATCH", Path: "/v1/projects/{project}/machines", For: Browser, Request: EditMachineDefaults{}, Response: SavedMachineDefaults{}},
	{Method: "GET", Path: "/v1/projects/{project}/grants", For: Browser, Response: ProjectGrants{}},
	{Method: "PUT", Path: "/v1/projects/{project}/accounts/{account}", For: Browser, Request: EditProjectGrants{}, Response: ProjectGrants{}},
}

type Project struct {
	ID           id.Project    `json:"id"`
	Name         string        `json:"name"`
	Timezone     string        `json:"timezone"` // Such as "Europe/Berlin". Never empty.
	Avatar       Avatar        `json:"avatar"`
	Manager      id.Member     `json:"manager"`
	ManagerPlace id.Place      `json:"manager_place"`
	Folder       string        `json:"folder,omitzero"`       // The Manager's working folder on a computer.
	Places       []id.Place    `json:"places"`                // Places allowed for new members, independent of the Manager's place.
	MemberCount  int           `json:"member_count"`          // Includes archived members. Excludes the Manager and subagents.
	Revision     int64         `json:"revision"`              // Goes up with every edit.
	Setup        *ProjectSetup `json:"setup,omitzero"`        // Left out once the Manager's Machine is ready.
	Description  string        `json:"description,omitempty"` // Markdown, only on GET of one project.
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

	// A place for the Manager does not give members access to it.
	ManagerPlace id.Place    `json:"manager_place,omitzero"`
	Folder       string      `json:"folder,omitzero"`
	Places       *[]id.Place `json:"places,omitzero"` // An empty list allows no places for new members.

	// Without ManagerPlace, choose a sandbox size or a free personal Machine.
	Size    string     `json:"size,omitempty"`
	Machine id.Machine `json:"machine,omitempty"`
}

// EditProject changes what is set. Revision is the one that the person saw. If it is
// not the current one, nothing changes, and Error.Current is the Project.
type EditProject struct {
	Revision int64       `json:"revision"`
	Name     *string     `json:"name,omitzero"`
	Timezone *string     `json:"timezone,omitzero"`
	Avatar   *NewAvatar  `json:"avatar,omitzero"`
	Places   *[]id.Place `json:"places,omitzero"` // Replaces the list. An empty list clears it.
}

// DeleteProject repeats the exact name. A mismatch is invalid. All members,
// including the Manager, are archived before removal. A conflict leaves the
// project intact but archived; the owner can retry or send a direct message.
type DeleteProject struct {
	Name string `json:"name"`
}

// ProjectSetup describes initial provisioning, not whether an existing Machine
// is online. If there is a problem, POST to provision with the attempt seen
// here (zero before the first script). Only a failed setup script can be
// replaced with the latest project script on retry.
type ProjectSetup struct {
	Problem string `json:"problem,omitempty"` // The step that failed. Left out while work continues.
	Attempt int    `json:"attempt"`
	Reason  string `json:"reason,omitempty"` // Why the script failed, when known.
}

// MachineDefaults apply only to new sandboxes, not existing reservations.
// GET and PATCH take ?place= for a place-specific size. The script is shared by the project.
type MachineDefaults struct {
	Revision int64  `json:"revision"`
	Size     string `json:"size"`   // One of the sizes offered by the place.
	Script   string `json:"script"` // Bash. Empty means no project setup.
}

type EditMachineDefaults struct {
	Revision int64   `json:"revision"`
	Size     *string `json:"size,omitzero"`
	Script   *string `json:"script,omitzero"` // Up to 1 MiB. Empty clears the script.
}

// SavedMachineDefaults never echoes the script, even on a conflict.
type SavedMachineDefaults struct {
	Revision int64 `json:"revision"`
}

// ProjectGrants are the saved rules, independent of provider availability.
// Restoring a model must restore its inactive rule, if any.
type ProjectGrants struct {
	Manager  Choice `json:"manager"`
	Grants   Grants `json:"grants"`
	Inactive Grants `json:"inactive"`
	Confirm  bool   `json:"confirm,omitzero"` // Only in Error.Current: the Manager would lose access.
}

// EditProjectGrants replaces one account's rules. Pass both maps, even when
// empty. On conflict read Error.Current. If it asks for confirmation, the
// owner may repeat the edit with Confirmed set to that Manager choice.
type EditProjectGrants struct {
	Before    AccountGrants `json:"before"`
	Grants    AccountGrants `json:"grants"`
	Confirmed *Choice       `json:"confirmed,omitzero"`
}

// AccountGrants maps model IDs to their allowed settings on one account.
type AccountGrants map[string]ModelGrant

// A null rule is not an explicit grant of all settings ({}).
func (g *AccountGrants) UnmarshalJSON(data []byte) error {
	var input map[string]*ModelGrant
	if err := json.Unmarshal(data, &input, json.RejectUnknownMembers(true)); err != nil {
		return err
	}
	if input == nil {
		return errors.New("expected model grants")
	}
	out := make(AccountGrants, len(input))
	for model, rule := range input {
		if model == "" || rule == nil {
			return errors.New("expected a model and its grant")
		}
		out[model] = *rule
	}
	*g = out
	return nil
}
