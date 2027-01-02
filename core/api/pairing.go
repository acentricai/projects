package api

import "time"

// An administrator on the server lets in a browser when no paired one can do it, such as
// the first. "core pair" calls this.
var pairingRoutes = []Route{
	{Method: "POST", Path: "/v1/pairing-keys", For: Operator, Response: PairingKey{}},
}

// PairingKey pairs one browser, once.
type PairingKey struct {
	Key     string    `json:"key"`
	Link    string    `json:"link"` // Opens the web client, which uses the key.
	Expires time.Time `json:"expires_at"`
}
