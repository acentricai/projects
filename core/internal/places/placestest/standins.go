package placestest

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
)

// Computer stands in for somebody's computer. Use NewComputer.
type Computer struct {
	mu                     sync.Mutex
	info                   places.Info
	machines               map[string]*machine // By key.
	lose                   bool
	away                   bool
	refused                bool
	rejectStop, loseResume bool
}

type machine struct {
	id, version string
	options     places.Options
	state       places.State
	key         ed25519.PublicKey
}

func NewComputer() *Computer {
	return &Computer{machines: make(map[string]*machine), info: places.Info{
		Owner: "MacBook", Version: "v0.0.9",
		Computer: &places.Computer{System: "macOS 27.2, arm64", Cores: 12, Load: 1.5, Memory: 36 << 30, MemoryFree: 20 << 30, Disk: 1 << 40, DiskFree: 500 << 30},
	}}
}

// Sandboxes stands in for an account at a service. Use NewSandboxes.
type Sandboxes struct {
	*Computer
	saved map[string]bool
}

func NewSandboxes() *Sandboxes {
	c := NewComputer()
	c.info = places.Info{Owner: "somebody@example.test", Sizes: []string{"small", "large"}}
	return &Sandboxes{c, make(map[string]bool)}
}

// Setup is for the tests that every place passes.
func (c *Computer) Setup() Setup {
	s := Setup{Service: c, Count: c.Count, Running: c.Running, Lose: c.Lose, Sleep: c.Sleep, Cut: c.Cut, RejectStop: c.RejectStop, LoseResume: c.LoseResume}
	s.Options = func(key string) places.Options { return places.Options{Folder: "project/" + key} }
	return s
}

func (s *Sandboxes) Setup() Setup {
	return Setup{Service: s, Count: s.Count, Running: s.Running, Lose: s.Lose, Sleep: s.Sleep, Refuse: s.Refuse, RejectStop: s.RejectStop, LoseResume: s.LoseResume}
}

func (c *Computer) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.machines)
}

func (c *Computer) Running(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.machines {
		if m.id == id {
			return m.version
		}
	}
	return ""
}

// Lose creates the next Machine, but loses the answer.
func (c *Computer) Lose() { c.set(func() { c.lose = true }) }

// Cut takes the place off the network, or brings it back.
func (c *Computer) Cut(away bool) { c.set(func() { c.away = away }) }

// Refuse makes the credential invalid.
func (c *Computer) Refuse() { c.set(func() { c.refused = true }) }

// Sleep puts a Machine to sleep.
func (c *Computer) Sleep(id string) {
	c.set(func() {
		for _, m := range c.machines {
			if m.id == id {
				m.state = places.Asleep
			}
		}
	})
}

func (c *Computer) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

func (c *Computer) reach(ctx context.Context) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case c.away:
		return problem.Offline.Errorf("the computer can't be reached")
	case c.refused:
		return problem.Denied.Errorf("the service refuses this key")
	}
	return nil
}

func (c *Computer) find(ctx context.Context, r places.Ref) (*machine, error) {
	if err := c.reach(ctx); err != nil {
		return nil, err
	}
	m := c.machines[r.Key]
	if m == nil {
		return nil, problem.NotFound.Errorf("there is no such Machine")
	}
	if m.id != r.ID {
		return nil, problem.Conflict.Errorf("the Machine belongs to another key")
	}
	return m, nil
}

func (c *Computer) Check(ctx context.Context) (places.Info, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info, c.reach(ctx)
}

func (c *Computer) Create(ctx context.Context, r places.Ref, o places.Options) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.reach(ctx); err != nil {
		return "", err
	}
	if o.Size != "" && !slices.Contains(c.info.Sizes, o.Size) || (o.Folder == "") != (c.info.Computer == nil) || o.Template != "" && c.info.Computer != nil {
		return "", problem.Invalid.Errorf("the place does not offer this")
	}
	m := c.machines[r.Key]
	if m == nil {
		key, _, err := ed25519.GenerateKey(nil)
		if err != nil {
			return "", err
		}
		m = &machine{id: fmt.Sprintf("box-%x", key[:6]), options: o, state: places.Awake, key: key}
		c.machines[r.Key] = m
	} else if m.options != o {
		return "", problem.Conflict.Errorf("the key was used for another Machine")
	}
	if c.lose {
		c.lose = false
		return "", problem.Unavailable.Errorf("the place did not answer")
	}
	return m.id, nil
}

func (c *Computer) State(ctx context.Context, r places.Ref) (places.State, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.away {
		return places.Away, nil
	}
	if err := c.reach(ctx); err != nil {
		return "", err
	}
	if c.machines[r.Key] == nil {
		return places.Gone, nil
	}
	m, err := c.find(ctx, r)
	if err != nil {
		return "", err
	}
	return m.state, nil
}

func (c *Computer) KeepAwake(ctx context.Context, r places.Ref, _ time.Duration, wake bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, err := c.find(ctx, r)
	if err == nil && wake {
		m.state = places.Awake
	}
	return err
}

func (c *Computer) Install(ctx context.Context, r places.Ref, p places.Program) error {
	address, err := c.Address(ctx, r)
	if err != nil {
		return err
	}
	c.mu.Lock()
	m, before := c.machines[r.Key], c.machines[r.Key].version
	if m.version = p.Version; c.info.Version != "" {
		m.version = c.info.Version
	}
	c.mu.Unlock()
	if err := p.Accept(ctx, places.Host{Key: m.key, Address: address}); err != nil {
		c.set(func() { m.version = before })
		return err
	}
	return nil
}

func (c *Computer) Address(ctx context.Context, r places.Ref) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, err := c.find(ctx, r)
	if err != nil {
		return "", err
	}
	if m.state != places.Awake {
		return "", problem.Unavailable.Errorf("the Machine is asleep")
	}
	return "wss://" + m.id + ".example.test/", nil
}

func (c *Computer) Delete(ctx context.Context, r places.Ref) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r.ID == "" && c.machines[r.Key] != nil {
		r.ID = c.machines[r.Key].id
	}
	_, err := c.find(ctx, r)
	if c.machines[r.Key] == nil && c.reach(ctx) == nil {
		return nil
	}
	if err == nil {
		delete(c.machines, r.Key)
	}
	return err
}

func (c *Computer) RejectStop() { c.set(func() { c.rejectStop = true }) }
func (c *Computer) LoseResume() { c.set(func() { c.loseResume = true }) }

func (c *Computer) Restart(ctx context.Context, r places.Ref, step string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m, err := c.find(ctx, r)
	if err != nil {
		if step == "" {
			step = "begin"
		}
		return step, err
	}
	if step == "" || step == "begin" {
		if c.rejectStop {
			c.rejectStop = false
			return "", problem.Conflict
		}
		m.state = places.Asleep
		return "stopped", nil
	}
	m.state = places.Awake
	if c.loseResume {
		c.loseResume = false
		return "", problem.Unavailable
	}
	return "", nil
}

func (s *Sandboxes) Create(ctx context.Context, r places.Ref, o places.Options) (string, error) {
	if _, err := s.Saved(ctx, o.Template); o.Template != "" && err != nil {
		return "", err
	}
	return s.Computer.Create(ctx, r, o)
}

// Run understands "echo" with words and names of variables, and "exit".
func (s *Sandboxes) Run(ctx context.Context, r places.Ref, script string, env map[string]string, output func(string) error) error {
	if err := s.KeepAwake(ctx, r, time.Minute, true); err != nil {
		return err
	}
	var code int
	if _, err := fmt.Sscanf(script, "exit %d", &code); err == nil {
		return places.ExitError{Code: code}
	}
	text := strings.TrimPrefix(script, "echo ")
	for name := range env {
		text = strings.ReplaceAll(text, "$"+name, "[redacted]")
	}
	return output(text + "\n")
}

func (s *Sandboxes) Save(ctx context.Context, r places.Ref, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.find(ctx, r)
	if err == nil {
		s.saved[name] = true
	}
	return err
}

func (s *Sandboxes) Saved(ctx context.Context, name string) (places.Progress, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reach(ctx); err != nil {
		return "", err
	}
	if !s.saved[name] {
		return "", problem.NotFound.Errorf("there is no such template")
	}
	return places.Saved, nil
}

func (s *Sandboxes) Forget(ctx context.Context, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.saved, name)
	return s.reach(ctx)
}
