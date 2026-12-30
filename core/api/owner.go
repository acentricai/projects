package api

var ownerRoutes = []Route{
	{Method: "GET", Path: "/v1/owner", For: Browser, Response: Owner{}},
	{Method: "PATCH", Path: "/v1/owner", For: Browser, Request: EditOwner{}, Response: Owner{}},
	{Method: "GET", Path: "/v1/owner/avatar/{version}", For: Browser}, // Avatar.Picture leads here.
}

// Owner is the person this Core belongs to.
type Owner struct {
	Name     string `json:"name"` // Empty until setup is finished.
	Avatar   Avatar `json:"avatar"`
	Timezone string `json:"timezone"` // Such as "Europe/Berlin", or "UTC" until it is set. New projects start with it.
	Revision int64  `json:"revision"` // Goes up with every edit.
}

// EditOwner changes what is set. Revision is the one that the person saw. If it is
// not the current one, nothing changes, and Error.Current is the Owner.
type EditOwner struct {
	Revision int64      `json:"revision"`
	Name     *string    `json:"name,omitzero"` // Up to 100 characters.
	Avatar   *NewAvatar `json:"avatar,omitzero"`
	Timezone *string    `json:"timezone,omitzero"` // Empty means UTC. An unknown one is "invalid".
}
