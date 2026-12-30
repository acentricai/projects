package api

var ownerRoutes = []Route{
	{Method: "GET", Path: "/v1/owner", For: Browser, Response: Owner{}},
	{Method: "PATCH", Path: "/v1/owner", For: Browser, Request: EditOwner{}, Response: Owner{}},
	{Method: "PUT", Path: "/v1/owner/avatar", For: Browser, Request: NewAvatar{}, Response: Owner{}},
	{Method: "GET", Path: "/v1/owner/avatar/{version}", For: Browser}, // Avatar.Picture leads here.
}

// Owner is the person this Core belongs to.
type Owner struct {
	Name   string `json:"name"` // Empty until setup is finished.
	Avatar Avatar `json:"avatar"`
}

type EditOwner struct {
	Name string `json:"name"` // Up to 100 characters.
}
