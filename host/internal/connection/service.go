//go:build darwin || linux

package connection

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
	"golang.org/x/sys/unix"
)

// The peer comes from transport, never from a message. Recheck under
// the same lock as Deny, including for previously accepted streams.
type service struct {
	c    *Connection
	core identity.Peer
}

func (s service) check(ctx context.Context) error {
	if s.c.lock == nil {
		return link.ErrOffline
	}
	return s.c.local.AuthorizeClient(ctx, s.core.PublicKey)
}

func (s service) lookup(ctx context.Context, ref computer.Ref) (*member, error) {
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	m := s.c.members[key(s.core.ID, string(ref))]
	if m == nil {
		return nil, link.ErrNotFound
	}
	return m, nil
}

func (m *member) view() computer.Host {
	running := m.child != nil && m.child.address() != ""
	return computer.Host{Folder: m.Folder, Port: m.Port, Ref: computer.Ref(m.Ref), PublicKey: m.Host.PublicKey,
		Running: running, Starting: m.child != nil && !running}
}

func (s service) Start(ctx context.Context, arg computer.Start) (computer.Host, error) {
	s.c.mu.Lock()
	m, err := s.c.start(ctx, s.core, arg)
	if err != nil {
		s.c.mu.Unlock()
		return computer.Host{}, err
	}
	child := m.child
	if child == nil {
		v := m.view()
		v.CanRemoveFolder = s.c.deletable(m)
		s.c.mu.Unlock()
		return v, nil
	}
	s.c.mu.Unlock()
	if _, _, err = child.wait(ctx); err != nil {
		return computer.Host{}, err
	}
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	active, err := s.lookup(ctx, arg.Ref)
	if err != nil {
		return computer.Host{}, err
	}
	if active != m || active.child != child {
		return computer.Host{}, link.ErrConflict
	}
	v := active.view()
	v.CanRemoveFolder = s.c.deletable(active)
	return v, nil
}

func (s service) State(ctx context.Context, ref computer.Ref) (computer.Host, error) {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	m, err := s.lookup(ctx, ref)
	if err != nil {
		return computer.Host{}, err
	}
	v := m.view()
	v.CanRemoveFolder = s.c.deletable(m)
	return v, nil
}

func (s service) Stop(ctx context.Context, ref computer.Ref) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	m, err := s.lookup(ctx, ref)
	if err != nil {
		return err
	}
	defer s.c.power()
	return m.stop(ctx)
}

func (s service) Remove(ctx context.Context, ref computer.Ref) error {
	s.c.mu.Lock()
	defer s.c.mu.Unlock()
	m, err := s.lookup(ctx, ref)
	if err != nil {
		return err
	}
	defer s.c.power()
	if err = m.stop(ctx); err != nil {
		return err
	}
	if err = s.c.removeFolder(m); err != nil {
		return err
	}
	// Publish removal atomically. Never try to boot a half-deleted Host.
	name := filepath.Base(m.dir)
	trash := m.dir + ".removed"
	if err = os.Rename(m.dir, trash); err != nil {
		return err
	}
	delete(s.c.members, name)
	return os.RemoveAll(trash)
}

func (s service) Info(ctx context.Context) (computer.Info, error) {
	v := computer.Info{System: runtime.GOOS + "-" + runtime.GOARCH, Cores: runtime.NumCPU()}
	s.c.mu.Lock()
	if err := s.check(ctx); err != nil {
		s.c.mu.Unlock()
		return v, err
	}
	for _, m := range s.c.members {
		h := m.view()
		if s.core.ID == m.Core.ID {
			v.Hosts = append(v.Hosts, computer.Activity{Ref: h.Ref, Running: h.Running})
		} else if h.Running {
			v.OtherRunning++
		}
	}
	s.c.mu.Unlock()
	slices.SortFunc(v.Hosts, func(a, b computer.Activity) int { return cmp.Compare(a.Ref, b.Ref) })
	name, err := os.Hostname()
	if err != nil {
		return v, err
	}
	v.Name, v.Version = name, daemon.Version
	var stat unix.Statfs_t
	if err := unix.Statfs(s.c.root, &stat); err != nil {
		return v, err
	}
	v.DiskBytes = uint64(stat.Blocks) * uint64(stat.Bsize)
	v.FreeDiskBytes = uint64(stat.Bavail) * uint64(stat.Bsize)
	if err := resources(ctx, &v); err != nil {
		return v, err
	}
	if v.MemoryBytes == 0 {
		return v, errors.New("no memory reading")
	}
	return v, nil
}
