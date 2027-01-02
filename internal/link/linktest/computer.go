package linktest

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"sync"
	"time"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
)

// Computer is one Core's view of an online computer. It remembers its Hosts
// but never launches them. Set Resources before use to choose the readings.
type Computer struct {
	Resources computer.Info
	deadlines map[computer.Ref]time.Time
	mu        sync.Mutex
	hosts     map[computer.Ref]computer.Host
}

func (c *Computer) Start(ctx context.Context, arg computer.Start) (computer.Host, error) {
	if err := ctx.Err(); err != nil {
		return computer.Host{}, err
	}
	if !arg.Ref.Valid() || arg.For < 0 {
		return computer.Host{}, link.ErrInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hosts == nil {
		c.hosts = make(map[computer.Ref]computer.Host)
		c.deadlines = make(map[computer.Ref]time.Time)
	}
	h, ok := c.hosts[arg.Ref]
	if !ok {
		if arg.Existing || arg.Folder == "" {
			return h, link.ErrNotFound
		}
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return h, err
		}
		used := map[uint16]bool{}
		for _, other := range c.hosts {
			used[other.Port] = true
		}
		var port uint16 = 3000
		for used[port] {
			if port > 65515 {
				return h, link.ErrUnavailable
			}
			port += 10
		}
		h = computer.Host{Ref: arg.Ref, PublicKey: pub, Folder: arg.Folder, Port: port}
	} else if arg.Folder != "" && h.Folder != arg.Folder {
		return computer.Host{}, link.ErrConflict
	}
	if arg.Existing {
		h, err := c.lookup(ctx, arg.Ref)
		if err != nil || !h.Running {
			return h, err
		}
	}
	if arg.For > 0 {
		c.deadlines[arg.Ref] = time.Now().Add(arg.For)
	} else {
		delete(c.deadlines, arg.Ref)
	}
	h.Running = true
	c.hosts[arg.Ref] = h
	h.PublicKey = slices.Clone(h.PublicKey)
	return h, nil
}

func (c *Computer) lookup(ctx context.Context, ref computer.Ref) (computer.Host, error) {
	if err := ctx.Err(); err != nil {
		return computer.Host{}, err
	}
	if !ref.Valid() {
		return computer.Host{}, link.ErrInvalid
	}
	h, ok := c.hosts[ref]
	if !ok {
		return h, link.ErrNotFound
	}
	if end := c.deadlines[ref]; !end.IsZero() && time.Now().After(end) {
		h.Running = false
	}
	h.PublicKey = slices.Clone(h.PublicKey)
	return h, nil
}

func (c *Computer) State(ctx context.Context, ref computer.Ref) (computer.Host, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookup(ctx, ref)
}

func (c *Computer) Stop(ctx context.Context, ref computer.Ref) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, err := c.lookup(ctx, ref)
	if err != nil {
		return err
	}
	delete(c.deadlines, ref)
	h.Running = false
	c.hosts[ref] = h
	return nil
}

func (c *Computer) Remove(ctx context.Context, ref computer.Ref) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.lookup(ctx, ref); err != nil {
		return err
	}
	delete(c.hosts, ref)
	delete(c.deadlines, ref)
	return nil
}

func (c *Computer) Info(ctx context.Context) (computer.Info, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.Resources
	v.Hosts = nil
	for ref := range c.hosts {
		h, err := c.lookup(ctx, ref)
		if err != nil {
			return v, err
		}
		v.Hosts = append(v.Hosts, computer.Activity{Ref: h.Ref, Running: h.Running})
	}
	slices.SortFunc(v.Hosts, func(a, b computer.Activity) int { return cmp.Compare(a.Ref, b.Ref) })
	return v, ctx.Err()
}
