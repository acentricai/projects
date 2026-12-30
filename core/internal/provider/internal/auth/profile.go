package auth

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/gofrs/flock"
)

// Open returns one locked native profile. Close releases both the native
// resources and the profile lock, including after partial login failures.
type Open func(context.Context) (*Profile, error)
type Profile struct {
	Read   func(context.Context) (provider.Account, error)
	Begin  func(context.Context) (Challenge, error)
	Logout func(context.Context) error
	Close  func()
}

type authenticator struct {
	Manager
	open   Open
	device bool
}

func New(device bool, open Open) provider.Authenticator {
	return &authenticator{device: device, open: open}
}

func (a *authenticator) use(ctx context.Context, fn func(context.Context, *Profile) error) error {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return provider.ErrClosed
	}
	a.wg.Add(1)
	a.mu.Unlock()
	defer a.wg.Done()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	p, err := a.open(ctx)
	if err != nil {
		return err
	}
	defer p.Close()
	return fn(ctx, p)
}

func (a *authenticator) Status(ctx context.Context) (account provider.Account, err error) {
	err = a.use(ctx, func(ctx context.Context, p *Profile) error {
		var e error
		account, e = p.Read(ctx)
		return e
	})
	return
}

func (a *authenticator) StartSignIn(ctx context.Context) (provider.SignIn, error) {
	if a.device {
		return provider.SignIn{}, provider.ErrUnsupported
	}
	return a.Start(ctx, func(life context.Context) (Challenge, error) {
		setup, cancel := context.WithTimeout(life, 30*time.Second)
		defer cancel()
		p, err := a.open(setup)
		if err != nil {
			return Challenge{}, err
		}
		if _, err = p.Read(setup); !errors.Is(err, provider.ErrNotSignedIn) {
			p.Close()
			if err == nil {
				err = provider.ErrAlreadySignedIn
			}
			return Challenge{}, err
		}
		c, err := p.Begin(life)
		cleanup := c.Cleanup
		c.Cleanup = func() {
			defer p.Close()
			if cleanup != nil {
				cleanup()
			}
		}
		return c, err
	})
}

func (a *authenticator) CompleteSignIn(ctx context.Context, id string, input provider.SignInInput) (provider.Account, error) {
	return a.Complete(ctx, id, input)
}

func (a *authenticator) CancelSignIn(ctx context.Context, id string) error { return a.Cancel(ctx, id) }

func (a *authenticator) SignOut(ctx context.Context) error {
	if a.device {
		return provider.ErrUnsupported
	}
	return a.use(ctx, func(ctx context.Context, p *Profile) error {
		if _, err := p.Read(ctx); err != nil {
			return err
		}
		if err := p.Logout(ctx); err != nil {
			return err
		}
		_, err := p.Read(ctx)
		if errors.Is(err, provider.ErrNotSignedIn) {
			return nil
		}
		if err == nil {
			return provider.ErrAuth
		}
		return err
	})
}

// LockCLI shares the provider's exclusive lease and binds the local label
// before a challenge can start, even if no native credentials exist yet.
func LockCLI(home, work, label string) (func(), error) {
	f := flock.New(filepath.Join(home, ".provider-sdk.lock"))
	held, err := f.TryLock()
	if err != nil {
		return nil, err
	}
	if !held {
		f.Close()
		return nil, provider.ErrProfileBusy
	}
	if err = os.MkdirAll(work, 0700); err == nil {
		err = session.ReserveLabel(filepath.Dir(work), label)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}

func Logout(ctx context.Context, cmd *exec.Cmd) error {
	cmd.WaitDelay = 2 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return provider.ErrAuth
	}
	return nil
}
