package linktest

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"slices"
	"sync"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
)

// Computer is one Core's view of an online computer. It remembers its Hosts
// but never launches them. Set Resources before use to choose the readings.
type Computer struct {
	Resources computer.Info
	mu        sync.Mutex
	hosts     map[computer.Ref]computer.Host
}

func (c *Computer) Start(ctx context.Context, arg computer.Start) (computer.Host, error) {
	if err := ctx.Err(); err != nil {
		return computer.Host{}, err
	}
	if !arg.Ref.Valid() {
		return computer.Host{}, link.ErrInvalid
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hosts == nil {
		c.hosts = make(map[computer.Ref]computer.Host)
	}
	h, ok := c.hosts[arg.Ref]
	if !ok {
		pub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return h, err
		}
		h = computer.Host{Ref: arg.Ref, PublicKey: pub}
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
	return nil
}

func (c *Computer) Info(ctx context.Context) (computer.Info, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.Resources
	v.Hosts = nil
	for _, h := range c.hosts {
		v.Hosts = append(v.Hosts, computer.Activity{Ref: h.Ref, Running: h.Running})
	}
	slices.SortFunc(v.Hosts, func(a, b computer.Activity) int { return cmp.Compare(a.Ref, b.Ref) })
	return v, ctx.Err()
}
