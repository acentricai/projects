// Package auth manages private account paths and interactive login lifetimes.
package auth

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

type Challenge struct {
	URL      string
	UserCode string
	Flow     provider.SignInFlow
	Finish   func(context.Context, provider.SignInInput) (provider.Account, error)
	Cleanup  func()
}

type pending struct {
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	mu        sync.Mutex
	challenge Challenge
}

// Manager owns in-flight challenges. A successful Start detaches from the
// initiating HTTP request. Cancellation always waits for subprocess cleanup.
type Manager struct {
	mu     sync.Mutex
	active map[string]*pending
	closed bool
	wg     sync.WaitGroup
}

func (m *Manager) Start(ctx context.Context, begin func(context.Context) (Challenge, error)) (provider.SignIn, error) {
	if err := ctx.Err(); err != nil {
		return provider.SignIn{}, err
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return provider.SignIn{}, provider.ErrClosed
	}
	if m.active == nil {
		m.active = make(map[string]*pending)
	}
	id := rand.Text()
	life, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	p := &pending{ctx: life, cancel: cancel, done: make(chan struct{})}
	p.mu.Lock()
	m.active[id] = p
	m.mu.Unlock()
	go func() {
		<-life.Done()
		p.mu.Lock()
		if p.challenge.Cleanup != nil {
			p.challenge.Cleanup()
		}
		p.mu.Unlock()
		m.mu.Lock()
		delete(m.active, id)
		close(p.done)
		m.mu.Unlock()
	}()
	stop := context.AfterFunc(ctx, cancel)
	c, err := begin(life)
	stop()
	p.challenge = c
	p.mu.Unlock()
	if ctx.Err() != nil {
		err = ctx.Err()
	} else if life.Err() != nil {
		err = provider.ErrSignInExpired
	}
	if err != nil {
		cancel()
		<-p.done
		return provider.SignIn{}, err
	}
	until, _ := life.Deadline()
	return provider.SignIn{ID: id, URL: c.URL, UserCode: c.UserCode, Flow: c.Flow, ExpiresAt: until}, nil
}

func (m *Manager) Complete(ctx context.Context, id string, input provider.SignInInput) (provider.Account, error) {
	if err := ctx.Err(); err != nil {
		return provider.Account{}, err
	}
	m.mu.Lock()
	p := m.active[id]
	m.mu.Unlock()
	if p == nil || p.ctx.Err() != nil {
		return provider.Account{}, provider.ErrSignInExpired
	}
	if !p.mu.TryLock() {
		return provider.Account{}, provider.ErrSignInBusy
	}
	if p.ctx.Err() != nil {
		p.mu.Unlock()
		return provider.Account{}, provider.ErrSignInExpired
	}
	// Device authorization begins waiting as soon as the code is displayed.
	// Allow the full remaining challenge lifetime for the browser interaction.
	deadline, _ := p.ctx.Deadline()
	if p.challenge.Flow != provider.SignInDeviceCode {
		deadline = time.Now().Add(time.Minute)
	}
	call, cancel := context.WithDeadline(ctx, deadline)
	stop := context.AfterFunc(p.ctx, cancel)
	account, err := p.challenge.Finish(call, input)
	stop()
	cancel()
	if err != nil && p.challenge.Flow == provider.SignInDeviceCode && !time.Now().Before(deadline) {
		err = provider.ErrSignInExpired
	}
	retry := errors.Is(err, provider.ErrSignInInput)
	if !retry {
		p.cancel()
	}
	p.mu.Unlock()
	if !retry {
		<-p.done
	}
	return account, err
}

func (m *Manager) Cancel(ctx context.Context, id string) error {
	m.mu.Lock()
	p := m.active[id]
	m.mu.Unlock()
	if p == nil {
		return nil
	}
	p.cancel()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) Close() error {
	m.mu.Lock()
	m.closed = true
	var waiting []chan struct{}
	for _, p := range m.active {
		p.cancel()
		waiting = append(waiting, p.done)
	}
	m.mu.Unlock()
	for _, done := range waiting {
		<-done
	}
	m.wg.Wait()
	return nil
}
