package network

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/netstream"
)

type route struct {
	host       id.Host
	src, dst   id.Machine
	name       string
	port       uint16
	generation int64
	ensure     string
}

// A group lives while callers use an exposure or a failed start cools down.
// Withdrawing or changing that exposure cancels its entire generation.
type group struct {
	ctx      context.Context
	cancel   context.CancelFunc
	users    int
	gate     chan struct{}
	cooldown time.Time
}

func (s *Service) resolve(tx *store.Tx, host id.Host, name string, port uint16) (route, error) {
	r := route{host: host, name: name, port: port}
	src, n, err := s.machines.NetworkSource(tx, host)
	if err != nil {
		return route{}, err
	}
	r.src = src
	r.dst, err = s.machines.ResolveNetwork(tx, n.Project, name)
	if err != nil {
		return route{}, err
	}
	err = tx.QueryRow(`SELECT generation,ensure FROM exposures WHERE machine=? AND port=?`, r.dst, port).Scan(&r.generation, &r.ensure)
	return r, err
}

func (s *Service) allowed(ctx context.Context, r route) bool {
	return s.db.Read(ctx, func(tx *store.Tx) error {
		current, err := s.resolve(tx, r.host, r.name, r.port)
		if err != nil || current != r {
			return link.ErrDenied
		}
		return nil
	}) == nil
}

// Register the caller before a concurrent withdrawal can retire its group.
// A later exposure, even with the same script, gets a new generation.
func (s *Service) join(ctx context.Context, host id.Host, name string, port uint16) (route, *group, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var r route
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		r, err = s.resolve(tx, host, name, port)
		return err
	})
	if err != nil {
		return route{}, nil, link.ErrDenied
	}
	key := r.generation
	g := s.active[key]
	if g == nil {
		ctx, cancel := context.WithCancel(context.Background())
		g = &group{ctx: ctx, cancel: cancel, gate: make(chan struct{}, 1)}
		s.active[key] = g
	}
	g.users++
	return r, g, nil
}

func (s *Service) retire(key int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if g := s.active[key]; g != nil {
		delete(s.active, key)
		g.cancel()
	}
}

func (s *Service) leave(key int64, g *group) {
	s.mu.Lock()
	defer s.mu.Unlock()
	g.users--
	if g.users == 0 && s.active[key] == g {
		// Keep just the cooldown, never a Machine hold. The last user has
		// finished writing g.cooldown and new users must enter through join.
		if remaining := time.Until(g.cooldown); remaining > 0 {
			g.users++
			time.AfterFunc(remaining, func() { s.leave(key, g) })
			return
		}
		delete(s.active, key)
		g.cancel()
	}
}

// Serve runs once per authenticated Host session. An endpoint loss
// terminates all its flows. Reconnection never replays application data.
func (s *Service) Serve(parent context.Context, source id.Host, ln net.Listener) error {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var tasks sync.WaitGroup
	defer tasks.Wait()
	defer cancel()
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		tasks.Go(func() { s.handle(ctx, source, c) })
	}
}

func (s *Service) handle(parent context.Context, source id.Host, c net.Conn) {
	defer c.Close()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	name, port, err := netstream.Request(c)
	if err != nil {
		return
	}
	r, g, err := s.join(ctx, source, name, port)
	if err != nil {
		_ = netstream.Reply(c, 2)
		return
	}
	defer s.leave(r.generation, g)
	unwatch := context.AfterFunc(g.ctx, cancel)
	defer unwatch()
	connect, done := context.WithTimeout(ctx, 3*time.Minute)
	defer done()
	deadline, _ := connect.Deadline()
	_ = c.SetDeadline(deadline)

	// Check policy before either hold. A denied call must not wake a
	// destination or disclose whether a foreign hostname exists.
	src, err := s.machines.AcquireNetworkSource(connect, r.src)
	if err != nil {
		_ = netstream.Reply(c, 2)
		return
	}
	defer src.Release()
	if !s.allowed(connect, r) {
		_ = netstream.Reply(c, 2)
		return
	}
	dst, err := s.machines.Acquire(connect, r.dst)
	if err != nil {
		_ = netstream.Reply(c, 4)
		return
	}
	defer dst.Release()
	var start func() error
	if r.ensure != "" {
		start = func() error { return s.ensure(connect, r) }
	}
	conn, err := g.dial(connect, r.port, dst.Machine, start)
	if err != nil {
		status := byte(1)
		if errors.Is(err, link.ErrNotFound) {
			status = 5
		}
		if errors.Is(err, link.ErrDenied) {
			status = 2
		}
		_ = netstream.Reply(c, status)
		return
	}
	defer conn.Close()
	if !s.allowed(connect, r) {
		_ = netstream.Reply(c, 2)
		return
	}
	if netstream.Reply(c, 0) != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	done()
	netstream.Bridge(ctx, c, conn)
}
