package main

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/internal/launcher"
)

// Only the two private sockets. In particular a browser cannot send a grant
// directly to the connection through a loopback HTTP server.
type connectionState struct {
	Address   string            `json:"address"`
	PublicKey ed25519.PublicKey `json:"public_key"`
	Cores     []launcher.Core   `json:"cores"`
	Error     string            `json:"error"`
}

func (s *service) connection(ctx context.Context, op string, core launcher.Core) (r connectionState, err error) {
	path := filepath.Join(s.root, "connection", "connection.sock")
	c, err := new(net.Dialer).DialContext(ctx, "unix", path)
	if err != nil {
		return r, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	q := struct {
		Op string `json:"op"`
		launcher.Core
	}{op, core}
	if err = json.NewEncoder(c).Encode(q); err != nil {
		return r, err
	}
	if err = json.NewDecoder(c).Decode(&r); err == nil && r.Error != "" {
		err = errors.New(r.Error)
	}
	return r, err
}

func (s *service) operator(ctx context.Context, method, path string, reply any) error {
	client := http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", filepath.Join(s.root, "core", "operator.sock"))
	}}}
	req, err := http.NewRequestWithContext(ctx, method, "http://core"+path, nil)
	if err != nil {
		return err
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("Core answered %s", res.Status)
	}
	return json.NewDecoder(res.Body).Decode(reply)
}

// The count is for the warning before Stop; don't keep a second registry of
// agents in the launcher.
func (s *service) working(ctx context.Context) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var projects []struct{ ID string }
	if s.operator(ctx, "GET", "/v1/projects", &projects) != nil {
		return 0
	}
	n := 0
	for _, p := range projects {
		var members []struct{ Busy bool }
		if s.operator(ctx, "GET", "/v1/projects/"+url.PathEscape(p.ID)+"/members", &members) != nil {
			continue
		}
		for _, m := range members {
			if m.Busy {
				n++
			}
		}
	}
	return n
}
