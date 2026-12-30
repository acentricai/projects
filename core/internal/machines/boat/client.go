// Package boat manages owned sandboxes via Boat’s private API.
package boat

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// IdleSeconds is the idle interval after Core releases the last active hold.
const IdleSeconds = 15 * 60

type Options struct {
	Size string
	From string // Snapshot chosen by Core, never by the caller.
}

func ValidSize(size string) bool {
	switch size {
	case "", "small", "default", "large", "xlarge":
		return true
	}
	return false
}

var boatID = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

const ownershipLabel = "core-machine"

type Client struct {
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
		return link.ErrUnavailable
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var envelope struct {
		OK   bool
		Code string
	}
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		return link.ErrUnavailable
	}
	if !envelope.OK || resp.StatusCode/100 != 2 {
		switch resp.StatusCode {
		case 401, 403:
			return link.ErrDenied
		case 404:
			return link.ErrNotFound
		case 409:
			if envelope.Code == "idempotency_in_progress" {
				return errCreating
			}
			return link.ErrConflict
		}
		return link.ErrUnavailable
	}
	if reply != nil && json.Unmarshal(data, reply) != nil {
		return link.ErrUnavailable
	}
	return nil
}

var errCreating = errors.New("creation in progress")

// Boat retains idempotency keys for 24 hours. On a late restart, recover
// by the private allocation label only. Never issue a second billable create.
func (b *Client) Allocate(ctx context.Context, token string, o Options, started time.Time) (string, error) {
	if token == "" || started.IsZero() || !ValidSize(o.Size) {
		return "", link.ErrInvalid
	}
	var reply struct{ Sandbox sandbox }
	body := map[string]any{
		"name": "machine-" + strings.ToLower(token), "type": cmp.Or(o.Size, "small"), "ttlSeconds": IdleSeconds,
		"noEnv": true, "labels": map[string]string{ownershipLabel: token},
	}
	if o.From != "" {
		body["from"] = o.From
	}
	for {
		if time.Since(started) >= 23*time.Hour {
			id, err := b.find(ctx, token)
			if err == nil && id == "" {
				return "", link.ErrConflict
			}
			return id, err
		}
		err := b.call(ctx, "POST", "", body, &reply, "Idempotency-Key", token)
		if !errors.Is(err, errCreating) {
			if err != nil {
				return "", err
			}
			if !boatID.MatchString(reply.Sandbox.ID) {
				return "", link.ErrUnavailable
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

func (b *Client) Installer(ctx context.Context, id, token string) (string, func(context.Context, string, []byte) ([]byte, error), error) {
	if err := b.owned(ctx, id, token); err != nil {
		return "", nil, err
	}
	var reply struct{ URL string }
	if err := b.call(ctx, "POST", "/"+id+"/host", map[string]any{"port": 7431, "title": "Machine Host"}, &reply); err != nil {
		return "", nil, err
	}
	endpoint, err := url.Parse(reply.URL)
	if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil || endpoint.Fragment != "" {
		return "", nil, link.ErrUnavailable
	}
	endpoint.Scheme = "wss"
	run := func(ctx context.Context, script string, stdin []byte) ([]byte, error) {
		if err := b.owned(ctx, id, token); err != nil {
			return nil, err
		}
		body := map[string]any{"command": script, "timeoutSeconds": 90}
		if len(stdin) > 0 {
			body["command"] = "base64 -d | /bin/sh -c '" + strings.ReplaceAll(script, "'", "'\\''") + "'"
			body["stdin"] = base64.StdEncoding.EncodeToString(stdin)
		}
		var result struct {
			ExitCode *int
			Stdout   string
		}
		if err := b.call(ctx, "POST", "/"+id+"/commands", body, &result); err != nil {
			return nil, err
		}
		if result.ExitCode == nil || *result.ExitCode != 0 {
			return nil, link.ErrUnavailable
		}
		return []byte(result.Stdout), nil
	}
	return endpoint.String(), run, nil
}

func (b *Client) Delete(ctx context.Context, id, token string, started time.Time) error {
	if token == "" {
		return link.ErrInvalid
	}
	if id == "" {
		// The process may have died after allocation but before saving
		// the ID. Deleting must never call the create API to find it.
		found, err := b.find(ctx, token)
		if err != nil {
			return err
		}
		if found == "" {
			if time.Since(started) < 2*time.Minute {
				return link.ErrUnavailable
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
	return err
}
