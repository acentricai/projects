// Package boat manages owned sandboxes via Boat’s private API.
package boat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

// idleSeconds is the idle interval after Core releases the last active hold.
const idleSeconds = 15 * 60

var _ places.Service = (*Client)(nil)

var sizes = []string{"small", "default", "large", "xlarge"}

func ValidSize(size string) bool {
	return size == "" || slices.Contains(sizes, size)
}

var boatID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

const ownershipLabel = "core-machine"

type Client struct {
	Deploy deployer

	mu        sync.RWMutex
	key, base string
	http      *http.Client
}

// SetKey installs a credential after it has been validated and saved by Core.
// In-flight calls retain their original credential.
func (b *Client) SetKey(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.key = key
}

func (b *Client) Check(ctx context.Context) (places.Info, error) {
	b.mu.RLock()
	key := b.key
	b.mu.RUnlock()
	owner, err := b.Verify(ctx, key)
	if err != nil {
		return places.Info{}, placeError(err)
	}
	return places.Info{Owner: owner, Sizes: slices.Clone(sizes)}, nil
}

var boatKey = regexp.MustCompile(`^(boat|box)_[!-~]{1,500}$`)

// Verify checks the owner without allocating a sandbox or changing the live key.
func (b *Client) Verify(ctx context.Context, key string) (string, error) {
	if !boatKey.MatchString(key) {
		return "", link.ErrDenied
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var reply struct {
		User struct{ Email, DisplayName, Login string }
	}
	check := Client{key: key, base: strings.TrimSuffix(b.base, "/sandboxes"), http: b.http}
	if err := check.call(ctx, http.MethodGet, "/me", nil, &reply); err != nil {
		return "", err
	}
	name := cmp.Or(reply.User.Email, reply.User.DisplayName, reply.User.Login)
	if name == "" {
		return "", link.ErrUnavailable
	}
	return name, nil
}

func New(key string) *Client {
	return &Client{key: key, base: "https://boat.dev/api/v1/sandboxes", http: &http.Client{
		Timeout: 110 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type sandbox struct {
	ID     string
	Labels map[string]string
}

func (b *Client) call(ctx context.Context, method, path string, body, reply any, headers ...string) error {
	return b.request(ctx, b.base, method, path, body, reply, headers...)
}

func (b *Client) request(ctx context.Context, base, method, path string, body, reply any, headers ...string) error {
	b.mu.RLock()
	key := b.key
	b.mu.RUnlock()
	if key == "" {
		return link.ErrUnavailable
	}
	var input io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(buf)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, input)
	if err != nil {
		return link.ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := b.http.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &failure{cause: link.ErrUnavailable, Kind: "transport"}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var envelope struct {
		OK   bool
		Code string
	}
	failed := func(kind string, cause error) error {
		return &failure{cause: cause, Kind: kind, HTTP: resp.StatusCode, Excerpt: Excerpt(string(data))}
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return failed("http", link.ErrDenied)
	}
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		return failed("response", link.ErrUnavailable)
	}
	if !envelope.OK || resp.StatusCode/100 != 2 {
		switch resp.StatusCode {
		case 400, 422:
			if method == http.MethodPost && base == b.base && path == "" {
				return failed("http", link.ErrInvalid)
			}
		case 404:
			return failed("http", link.ErrNotFound)
		case 409:
			if envelope.Code == "idempotency_in_progress" {
				return errCreating
			}
			return failed("http", link.ErrConflict)
		}
		return failed("http", link.ErrUnavailable)
	}
	if reply != nil && json.Unmarshal(data, reply) != nil {
		return failed("response", link.ErrUnavailable)
	}
	return nil
}

var errCreating = errors.New("creation in progress")

// Boat retains idempotency keys for 24 hours. On a late restart, recover
// by the private allocation label only. Never issue a second billable create.
func (b *Client) Create(ctx context.Context, r places.Ref, o places.Options) (string, error) {
	token, started := r.Key, r.Asked
	if !boatID.MatchString(token) || started.IsZero() || !ValidSize(o.Size) || o.Folder != "" ||
		o.Template != "" && !snapshotName.MatchString(o.Template) {
		return "", problem.Invalid
	}
	if r.ID != "" {
		if err := b.owned(ctx, r.ID, token); err != nil {
			return "", placeError(err)
		}
		return r.ID, nil
	}
	var reply struct{ Sandbox sandbox }
	body := map[string]any{
		"name": "machine-" + strings.ToLower(token), "type": cmp.Or(o.Size, sizes[0]), "ttlSeconds": idleSeconds,
		"noEnv": true, "labels": map[string]string{ownershipLabel: token},
	}
	if o.Template != "" {
		body["from"] = o.Template
	}
	for {
		if time.Since(started) >= 23*time.Hour {
			id, err := b.find(ctx, token)
			if err == nil && id == "" {
				return "", problem.Conflict
			}
			return id, placeError(err)
		}
		err := b.call(ctx, "POST", "", body, &reply, "Idempotency-Key", token)
		if !errors.Is(err, errCreating) {
			if err != nil {
				return "", placeError(err)
			}
			if !boatID.MatchString(reply.Sandbox.ID) {
				return "", problem.Unavailable
			}
			if key, ok := reply.Sandbox.Labels[ownershipLabel]; ok && key != token {
				return "", problem.Conflict
			}
			return reply.Sandbox.ID, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (b *Client) find(ctx context.Context, token string) (string, error) {
	var reply struct {
		Sandboxes []sandbox
		PageInfo  struct{ NextCursor string }
	}
	if err := b.call(ctx, "GET", "?label="+url.QueryEscape(ownershipLabel+"="+token), nil, &reply); err != nil {
		return "", err
	}
	if reply.Sandboxes == nil {
		return "", link.ErrUnavailable
	}
	if len(reply.Sandboxes) == 0 && reply.PageInfo.NextCursor == "" {
		return "", nil
	}
	if len(reply.Sandboxes) != 1 || reply.PageInfo.NextCursor != "" || reply.Sandboxes[0].Labels[ownershipLabel] != token || !boatID.MatchString(reply.Sandboxes[0].ID) {
		return "", link.ErrConflict
	}
	return reply.Sandboxes[0].ID, nil
}

func (b *Client) owned(ctx context.Context, id, token string) error {
	if !boatID.MatchString(id) || token == "" {
		return link.ErrInvalid
	}
	var reply struct{ Sandbox sandbox }
	if err := b.call(ctx, "GET", "/"+id, nil, &reply); err != nil {
		return err
	}
	if reply.Sandbox.ID != id || reply.Sandbox.Labels[ownershipLabel] != token {
		return link.ErrConflict
	}
	return nil
}

func (b *Client) Address(ctx context.Context, r places.Ref) (string, error) {
	state, err := b.State(ctx, r)
	if err != nil {
		return "", err
	}
	if state == places.Gone {
		return "", problem.NotFound
	}
	if state != places.Awake {
		return "", problem.Unavailable
	}
	var reply struct{ URL string }
	if err := b.call(ctx, "POST", "/"+r.ID+"/host", map[string]any{"port": 7431, "title": "Machine Host"}, &reply); err != nil {
		return "", placeError(err)
	}
	endpoint, err := url.Parse(reply.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return "", problem.Unavailable
	}
	endpoint.Scheme = "wss"
	return endpoint.String(), nil
}

func (b *Client) Delete(ctx context.Context, r places.Ref) error {
	id, token := r.ID, r.Key
	if !boatID.MatchString(token) {
		return problem.Invalid
	}
	if id == "" {
		// The process may have died after allocation but before saving
		// the ID. Deleting must never call the create API to find it.
		found, err := b.find(ctx, token)
		if err != nil {
			return placeError(err)
		}
		if found == "" {
			if time.Since(r.Asked) < 2*time.Minute {
				return problem.Unavailable
			}
			return nil
		}
		id = found
	}
	err := b.owned(ctx, id, token)
	if err == nil {
		err = b.call(ctx, "DELETE", "/"+id, nil, nil, "X-Ascii-Confirm-Delete", id)
	}
	if errors.Is(err, link.ErrNotFound) {
		return nil
	}
	return placeError(err)
}
