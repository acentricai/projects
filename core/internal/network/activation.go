package network

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"time"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

const (
	startupTimeout = 30 * time.Second
	readyTimeout   = 10 * time.Second
	retryDelay     = 5 * time.Second
)

// A replay of a failed receipt must not reset its five-second window.
var coolingDown = errors.New("previous startup still cooling down")

// A successful dial is the caller's actual connection. No health-check
// connection is ever opened and thrown away. Only refusal justifies startup.
func (g *group) dial(ctx context.Context, port uint16, m link.Machine, start func() error) (net.Conn, error) {
	dial := func() (net.Conn, error) { return m.DialLoopback(ctx, port) }
	c, err := dial()
	if !errors.Is(err, link.ErrNotFound) || start == nil {
		return c, err
	}
	select {
	case g.gate <- struct{}{}:
		defer func() { <-g.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if time.Now().Before(g.cooldown) {
		return nil, link.ErrUnavailable
	}
	// Another caller may have started it while we waited.
	if c, err = dial(); !errors.Is(err, link.ErrNotFound) {
		return c, err
	}
	if err = start(); err == nil {
		c, err = waitForListener(ctx, m, port)
	} else if errors.Is(err, coolingDown) {
		return nil, link.ErrUnavailable
	}
	if err != nil && ctx.Err() == nil {
		g.cooldown = time.Now().Add(retryDelay)
	}
	return c, err
}

func waitForListener(ctx context.Context, m link.Machine, port uint16) (net.Conn, error) {
	ready, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	for {
		c, err := m.DialLoopback(ready, port)
		if !errors.Is(err, link.ErrNotFound) {
			return c, err
		}
		select {
		case <-ready.Done():
			return nil, ready.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// The last command receipt survives Core restart. Join an unfinished
// startup rather than submitting the same script again after a reconnect.
func (s *Service) ensure(ctx context.Context, r route) error {
	var job commands.Status
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		var key string
		if err := tx.QueryRow(`SELECT startup_key FROM exposures WHERE generation=?`, r.generation).Scan(&key); err != nil {
			return err
		}
		if key == "" {
			return nil
		}
		st, err := s.jobs.Lookup(tx, key)
		if errors.Is(err, problem.NotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if st.Machine != r.dst || st.Kind != commands.Startup {
			return link.ErrConflict
		}
		if !st.Done() {
			job = st
			return nil
		}
		// A prior success does not make a new refusal healthy.
		if !succeeded(st) && time.Since(st.FinishedAt) < retryDelay {
			return coolingDown
		}
		return nil
	})
	if err != nil {
		return err
	}
	if job.ID == "" {
		// Persist the lookup key atomically with the command and its Machine
		// hold, before dispatch. Never start under a withdrawn grant.
		spec := commands.Spec{Key: "network:" + rand.Text(), Kind: commands.Startup, Machine: r.dst, Program: "/bin/bash", Args: []string{"--", r.ensure}, Timeout: startupTimeout}
		job, err = s.jobs.Start(ctx, spec, func(tx *store.Tx) error {
			current, err := s.resolve(tx, r.host, r.name, r.port)
			if err != nil || current != r {
				return link.ErrDenied
			}
			_, err = tx.Exec(`UPDATE exposures SET startup_key=? WHERE generation=?`, spec.Key, r.generation)
			return err
		})
		if err != nil {
			return err
		}
	}
	if !job.Done() {
		job, err = s.jobs.Wait(ctx, job.ID, startupTimeout+5*time.Second)
		if err != nil {
			return err
		}
	}
	if !succeeded(job) {
		return link.ErrUnavailable
	}
	return nil
}

func succeeded(job commands.Status) bool {
	result := job.Command.Result
	return job.Command.State == link.Exited && result != nil && result.ExitCode != nil && *result.ExitCode == 0
}
