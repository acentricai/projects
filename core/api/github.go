package api

import "time"

var githubRoutes = []Route{
	{Method: "GET", Path: "/v1/github", For: Browser, Response: GitHubSettings{}},
	{Method: "POST", Path: "/v1/github/check", For: Browser, Response: GitHubSettings{}},
	{Method: "GET", Path: "/v1/github/picture/{version}", For: Browser},
	{Method: "POST", Path: "/v1/github/sign-in", For: Browser, Request: GitHubSignIn{}},
	{Method: "DELETE", Path: "/v1/github/sign-in/{login}", For: Browser},
	{Method: "DELETE", Path: "/v1/github/{account}", For: Browser},
}

// GitHubSettings lists accounts in connection order. Commands use the first
// connected one. To disconnect an account, pass ?next= with the ID of the
// first connected account that would remain.
type GitHubSettings struct {
	Accounts  []GitHubAccount `json:"accounts"`
	AccessURL string          `json:"access_url"`
	Login     *GitHubLogin    `json:"login,omitempty"` // Only for the client that started it.
}

type GitHubAccount struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`         // If false, ask the owner to reconnect.
	Picture   string `json:"picture,omitempty"` // API path to the saved avatar.
}

type GitHubSignIn struct {
	Account string `json:"account,omitempty"` // For reconnect only.
}

type GitHubLogin struct {
	ID        string            `json:"id"`
	Account   string            `json:"account,omitempty"`
	Status    GitHubLoginStatus `json:"status"`
	URL       string            `json:"url,omitempty"`
	UserCode  string            `json:"user_code,omitempty"`
	ExpiresAt time.Time         `json:"expires_at,omitzero"`
	Problem   string            `json:"problem,omitempty"` // declined, expired, wrong_github or sign_in_failed.
}

// GitHubLoginStatus disappears with the login after success or cancellation.
type GitHubLoginStatus string

const (
	GitHubStarting GitHubLoginStatus = "starting"
	GitHubWaiting  GitHubLoginStatus = "waiting"
	GitHubFailed   GitHubLoginStatus = "failed"
)
