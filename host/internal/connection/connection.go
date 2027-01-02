//go:build darwin || linux

// Package connection manages a computer's Hosts. Only the local user can
// allow a Core. A member's own Host still grants access to just that Core.
package connection

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
)

// A reference is opaque and private to one Core. Neither a reference nor
// a future working directory is used as a path to the Host's private state.
type member struct {
	Core    identity.Peer     `json:"core"`
	Ref     string            `json:"ref"`
	Host    host.Registration `json:"host"`
	Running bool              `json:"running"`
	dir     string
	child   *process
}

func key(core identity.PeerID, ref string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(string(core)+"/"+ref)))
}

const record = "member.json"

type Connection struct {
	mu       sync.Mutex
	lock     *os.File
	local    *identity.Identity
	root     string
	members  map[string]*member
	sessions map[*transport.Session]identity.PeerID
}

// Open replaces survivors of a connection crash with this version of the
// Host. It never resubmits commands: supervisors own their durable records.
func Open(ctx context.Context, dir string) (*Connection, error) {
	lock, err := host.LockState(dir)
	if err != nil {
		return nil, err
	}
	c := &Connection{lock: lock, root: filepath.Join(dir, "hosts"), sessions: make(map[*transport.Session]identity.PeerID), members: make(map[string]*member)}
	if err = c.restore(ctx, dir); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *Connection) restore(ctx context.Context, dir string) error {
	var err error
	c.local, err = identity.OpenContext(ctx, dir)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(c.root, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".removed") {
			if err := os.RemoveAll(filepath.Join(c.root, entry.Name())); err != nil {
				return err
			}
			continue
		}
		m := &member{dir: filepath.Join(c.root, entry.Name())}
		data, err := os.ReadFile(filepath.Join(m.dir, record))
		if errors.Is(err, os.ErrNotExist) { // Interrupted before first start.
			continue
		}
		if err != nil {
			return err
		}
		if err = json.Unmarshal(data, m); err != nil {
			return err
		}
		if m.Core.Validate() != nil || key(m.Core.ID, m.Ref) != entry.Name() {
			return errors.New("invalid member state")
		}
		if err = retire(ctx, m.dir); err != nil {
			return err
		}
		c.members[entry.Name()] = m
		// A crash between revocation and stop must not restore this Core's Hosts.
		err = c.local.AuthorizeClient(ctx, m.Core.PublicKey)
		if err != nil && !errors.Is(err, link.ErrDenied) {
			return err
		}
		if err != nil || !m.Running {
			if err = m.stop(ctx); err != nil {
				return err
			}
		} else {
			m.child = supervise(m.dir)
		}
	}
	return nil
}

func (c *Connection) Allow(ctx context.Context, peer identity.Peer, label string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return os.ErrClosed
	}
	return c.local.TrustClient(ctx, peer, label)
}

func (c *Connection) Deny(ctx context.Context, id identity.PeerID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return os.ErrClosed
	}
	if err := c.local.RevokeClient(ctx, id); err != nil {
		return err
	}
	for session, owner := range c.sessions {
		if owner == id {
			session.Close()
		}
	}
	return c.stopAll(ctx, id)
}

// start is called under the connection lock. Waiting for the child happens outside it.
func (c *Connection) start(ctx context.Context, core identity.Peer, ref string) (*member, error) {
	if c.lock == nil {
		return nil, os.ErrClosed
	}
	if ref == "" || core.Validate() != nil {
		return nil, link.ErrInvalid
	}
	if err := c.local.AuthorizeClient(ctx, core.PublicKey); err != nil {
		return nil, err
	}
	name := key(core.ID, ref)
	m := c.members[name]
	if m == nil {
		dir := filepath.Join(c.root, name)
		reg, err := host.Initialize(ctx, dir, core.PublicKey, host.Route{Mode: "local"})
		if err != nil {
			return nil, err
		}
		if err = retire(ctx, dir); err != nil {
			return nil, err
		}
		m = &member{Core: core, Ref: ref, Host: reg, dir: dir}
	}
	if m.child == nil {
		m.Running = true
		if err := host.WriteState(m.dir, record, m); err != nil {
			m.Running = false
			return nil, err
		}
		c.members[name] = m
		m.child = supervise(m.dir)
	}
	return m, nil
}

func (m *member) stop(ctx context.Context) error {
	m.Running = false
	err := host.WriteState(m.dir, record, m)
	if m.child != nil {
		m.child.cancel()
		<-m.child.done
		m.child = nil
	}
	return errors.Join(err, daemon.StopAll(ctx, m.dir))
}

func (c *Connection) stopAll(ctx context.Context, core identity.PeerID) error {
	var err error
	for _, m := range c.members {
		if (core == "" || m.Core.ID == core) && m.child != nil {
			m.child.cancel()
		}
	}
	for _, m := range c.members {
		if core == "" || m.Core.ID == core {
			err = errors.Join(err, m.stop(ctx))
		}
	}
	return err
}

// Quit is the local user's explicit stop. Unlike an update, stop commands too.
func (c *Connection) Quit(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return os.ErrClosed
	}
	return errors.Join(c.stopAll(ctx, ""), c.close())
}

// Close stops the Host processes for an upgrade, leaving commands and
// the desired running set intact. The next Open continues supervision.
func (c *Connection) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lock == nil {
		return nil
	}
	for _, m := range c.members {
		if m.child != nil {
			m.child.cancel()
		}
	}
	for _, m := range c.members {
		if m.child != nil {
			<-m.child.done
		}
	}
	return c.close()
}

func (c *Connection) close() error {
	for session := range c.sessions {
		session.Close()
	}
	err := c.lock.Close()
	c.lock = nil
	return err
}
