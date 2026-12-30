package antigravity

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/auth"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func NewAuthenticator(o Options) (provider.Authenticator, error) {
	p, err := setupProvider(context.Background(), o, provider.AntigravityVersion)
	if err != nil {
		return nil, err
	}
	return auth.New(func(ctx context.Context) (*auth.Profile, error) {
		release, err := session.Lock(p.home)
		if err != nil {
			return nil, err
		}
		// A previous logout may need to be retried. Check the binary and
		// local owner here even when the session store has been sealed.
		owner, err := p.checkCLI(ctx)
		if err == nil {
			err = session.BindOwner(p.home, owner)
		}
		if err != nil {
			release()
			return nil, err
		}
		return &auth.Profile{Read: p.readAccount, Close: func() { release() },
			Begin: func(life context.Context) (auth.Challenge, error) {
				if err := p.connected(); err != nil {
					return auth.Challenge{}, err
				}
				saved, err := p.hasSessions()
				if err != nil {
					return auth.Challenge{}, err
				}
				if saved {
					return auth.Challenge{}, provider.ErrLogin
				}
				return auth.Login(life, "antigravity", p.command(life, "login", "--no-browser"), p.readAccount)
			},
			Logout: func(ctx context.Context) error {
				saved, err := p.hasSessions()
				if err != nil {
					return err
				}
				if saved {
					// Persist before changing credentials. A crash during logout must
					// never unlock old native sessions under a new, unverifiable login.
					if err = checkpoint.WriteBytes(p.seal(), []byte("disconnected")); err != nil {
						return err
					}
				}
				return auth.Logout(ctx, p.command(ctx, "logout"))
			},
		}, nil
	}), nil
}

func (p *Provider) hasSessions() (bool, error) {
	entries, err := os.ReadDir(session.Dir(p.home))
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".json") {
			return true, nil
		}
	}
	return false, err
}

func (p *Provider) seal() string { return filepath.Join(session.Dir(p.home), "disconnected") }

func (p *Provider) connected() error {
	if _, err := os.Lstat(p.seal()); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	return provider.ErrLogin
}

func (p *Provider) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.binary, args...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = p.work, p.env, 2*time.Second
	return cmd
}

func (p *Provider) readAccount(ctx context.Context) (provider.Account, error) {
	out, err := p.command(ctx, "login", "--status").CombinedOutput()
	if ctx.Err() != nil {
		return provider.Account{}, ctx.Err()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		// It renews the login to check it. If the server does not answer, that is the same
		// exit code, although the login may be fine.
		if bytes.Contains(out, []byte("could not verify saved credentials")) {
			return provider.Account{}, provider.ErrLoginServer
		}
		return provider.Account{}, provider.ErrNotSignedIn
	}
	if err != nil {
		return provider.Account{}, provider.ErrAuth
	}
	return provider.Account{ID: p.account, Provider: "antigravity"}, nil
}

func (p *Provider) Account(ctx context.Context) (provider.Account, error) {
	return lifecycle.Account(ctx, p.sessions.Manager, p.readAccount)
}
