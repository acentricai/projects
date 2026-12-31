package github

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

const maxPicture = 1 << 20

// errRejected means that GitHub no longer accepts a token.
var errRejected = errors.New("GitHub rejected the token")

// refusal is an error that GitHub's sign-in endpoints answer with.
type refusal struct {
	Code string `json:"error"`
}

func (r *refusal) Error() string { return "GitHub refused authorization" }

type grant struct {
	Scope        string `json:"scope"`
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"` // Empty if the access token doesn't expire.
	ExpiresIn    int64  `json:"expires_in"`    // In seconds.
}

// post calls one of the sign-in endpoints, which report errors with status 200.
func (g *Service) post(ctx context.Context, path string, form url.Values, into any) error {
	form.Set("client_id", g.at.ClientID)
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, g.at.Site+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	body, status, err := g.do(r, 64<<10)
	if err != nil {
		return err
	}
	var refused refusal
	if json.Unmarshal(body, &refused) == nil && refused.Code != "" {
		return &refused
	}
	if status != http.StatusOK {
		return fmt.Errorf("GitHub answered %s with status %d", path, status)
	}
	return json.Unmarshal(body, into)
}

type user struct {
	ID        int64  `json:"id"`
	Login     string `json:"login"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
}

// user returns whom a token belongs to.
func (g *Service) user(ctx context.Context, token string) (user, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, g.at.API+"/user", nil)
	if err != nil {
		return user{}, err
	}
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	body, status, err := g.do(r, 1<<20)
	switch {
	case err != nil:
		return user{}, err
	case status == http.StatusUnauthorized:
		return user{}, errRejected
	case status != http.StatusOK:
		return user{}, fmt.Errorf("GitHub answered /user with status %d", status)
	}
	var u user
	if err := json.Unmarshal(body, &u); err != nil {
		return user{}, err
	}
	if u.ID == 0 || u.Login == "" {
		return user{}, errors.New("GitHub didn't tell whose account it is")
	}
	return u, nil
}

// picture downloads an avatar, so that clients get it from the core. Without one
// the version is empty.
func (g *Service) picture(ctx context.Context, address string) (data []byte, version string, err error) {
	u, err := url.Parse(address)
	if err != nil || address == "" {
		return nil, "", err
	}
	if u.Scheme != "https" || u.Host != "avatars.githubusercontent.com" || u.User != nil {
		return nil, "", nil
	}
	query := u.Query()
	query.Set("s", "128")
	u.RawQuery = query.Encode()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	data, status, err := g.do(r, maxPicture)
	if err != nil {
		return nil, "", err
	}
	kind := http.DetectContentType(data)
	if status != http.StatusOK || !slices.Contains([]string{"image/png", "image/jpeg", "image/gif", "image/webp"}, kind) {
		return nil, "", fmt.Errorf("GitHub answered a picture with status %d and %s", status, kind)
	}
	sum := sha256.Sum256(data)
	return data, hex.EncodeToString(sum[:16]), nil
}

func (g *Service) do(r *http.Request, limit int64) (body []byte, status int, err error) {
	r.Header.Set("User-Agent", "Projects")
	if r.Header.Get("Accept") == "" {
		r.Header.Set("Accept", "application/json")
	}
	response, err := g.http.Do(r)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	var buffer bytes.Buffer
	n, err := buffer.ReadFrom(io.LimitReader(response.Body, limit+1))
	if err == nil && n > limit {
		err = fmt.Errorf("GitHub's answer has more than %d bytes", limit)
	}
	return buffer.Bytes(), response.StatusCode, err
}
