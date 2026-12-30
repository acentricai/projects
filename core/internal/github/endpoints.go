package github

// Endpoints says where GitHub is, and as which app Core asks there.
type Endpoints struct {
	ClientID string // Public. Signing in with a code needs no secret.
	Site     string
	API      string
}

// Production is what the core uses. Tests have a stand-in.
var Production = Endpoints{
	ClientID: "Ov23liabsz6EuDezVMks",
	Site:     "https://github.com",
	API:      "https://api.github.com",
}
