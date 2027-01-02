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
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/transport"
)

// A reference is opaque and private to one Core. Neither a reference nor
// a future working directory is used as a path to the Host's private state.
type member struct {
	Name    string    `json:"name,omitempty"` // Original folder choice, before expansion.
	Folder  string    `json:"folder"`
	Owner   *owner    `json:"owner,omitempty"`
	Port    uint16    `json:"port"`
	Until   time.Time `json:"until,omitzero"`
	timer   *time.Timer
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
	awake    bool
	release  func()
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
	if err = c.readSetting(); err != nil {
		c.Close()
		return nil, err
	}
	c.mu.Lock()
	for _, m := range c.members {
		if m.child != nil {
			c.schedule(m)
		}
	}
	c.power()
	c.mu.Unlock()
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
		}
	}
	// Migrate only after reading all existing port assignments. Older records
	// started in HOME and never gave the connection ownership of it.
	for _, m := range c.members {
		if m.Port == 0 {
			m.Folder, err = folderPath("")
			if err != nil {
				return err
			}
			m.Port, err = c.allocate()
			if err != nil {
				return err
			}
			if err = host.WriteState(m.dir, record, m); err != nil {
				return err
			}
		}
		if m.Running {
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
	defer c.power()
	return c.stopAll(ctx, id)
}

// start is called under the connection lock. Waiting for the child happens outside it.
func (c *Connection) start(ctx context.Context, core identity.Peer, arg computer.Start) (*member, error) {
	ref := string(arg.Ref)
	if c.lock == nil {
		return nil, os.ErrClosed
	}
	if !arg.Ref.Valid() || arg.For < 0 || core.Validate() != nil {
		return nil, link.ErrInvalid
	}
	if err := c.local.AuthorizeClient(ctx, core.PublicKey); err != nil {
		return nil, err
	}
	name := key(core.ID, ref)
	m := c.members[name]
	if m == nil {
		if arg.Existing || arg.Folder == "" {
			return nil, link.ErrNotFound
		}
		folder, err := folderPath(arg.Folder)
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(c.root, name)
		reg, err := host.Initialize(ctx, dir, core.PublicKey, host.Route{Mode: "local"})
		if err != nil {
			return nil, err
		}
		if err = retire(ctx, dir); err != nil {
			return nil, err
		}
		port, err := c.allocate()
		if err != nil {
			return nil, err
		}
		owner, err := createFolder(folder, arg.Folder)
		if err != nil {
			return nil, err
		}
		m = &member{Core: core, Ref: ref, Host: reg, dir: dir, Port: port, Folder: folder, Name: arg.Folder, Owner: owner}
	} else {
		if arg.Folder != "" && arg.Folder != m.Name && !(m.Name == "" && arg.Folder == m.Folder) {
			return nil, link.ErrConflict
		}
		if arg.Existing && m.child == nil {
			return m, nil
		}
		if info, err := os.Stat(m.Folder); err != nil || !info.IsDir() {
			return nil, link.ErrUnavailable
		}
	}
	var until time.Time
	if arg.For > 0 {
		until = time.Now().Add(arg.For)
	}
	if m.child == nil || m.Until != until {
		previous := m.Until
		m.Until = until
		m.Running = true
		if err := host.WriteState(m.dir, record, m); err != nil {
			m.Until = previous
			m.Running = m.child != nil
			return nil, err
		}
		if m.child == nil {
			c.members[name] = m
			m.child = supervise(m.dir)
			c.power()
		}
		c.schedule(m)
	}
	return m, nil
}

func (m *member) stop(ctx context.Context) error {
	if m.timer != nil {
		m.timer.Stop()
	}
	m.Until = time.Time{}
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
	if c.release != nil {
		c.release()
		c.release = nil
	}
	for _, m := range c.members {
		if m.timer != nil {
			m.timer.Stop()
		}
	}
	for session := range c.sessions {
		session.Close()
	}
	err := c.lock.Close()
	c.lock = nil
	return err
}
