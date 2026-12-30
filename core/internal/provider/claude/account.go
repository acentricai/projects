package claude

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/auth"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
)

func NewAuthenticator(o Options) (provider.Authenticator, error) {
	p, err := setupProvider(context.Background(), o, "")
	if err != nil {
		return nil, err
	}
	return auth.New(func(ctx context.Context) (*auth.Profile, error) {
		unlock, err := session.Lock(p.home)
		if err != nil {
			return nil, err
		}
		read := func(ctx context.Context) (provider.Account, error) {
			a, owner, err := p.readAccount(ctx)
			if err != nil {
				return provider.Account{}, err
			}
			if err = session.BindOwner(p.home, owner); err != nil {
				return provider.Account{}, err
			}
			return a, nil
		}
		return &auth.Profile{Read: read, Close: func() { unlock() },
			Begin: func(life context.Context) (auth.Challenge, error) {
				return auth.Login(life, "claude", p.command(life, "login", "--claudeai"), read)
			},
			Logout: func(ctx context.Context) error { return auth.Logout(ctx, p.command(ctx, "logout")) },
		}, nil
	}), nil
}

func (p *Provider) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.cli, append([]string{"auth"}, args...)...)
	cmd.Dir, cmd.Env, cmd.WaitDelay = p.work(), p.env, 2*time.Second
	return cmd
}

func (p *Provider) readAccount(ctx context.Context) (provider.Account, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var a struct {
		LoggedIn                                                                 *bool
		AuthMethod, APIProvider, Email, OrgID, ConfigDirectory, SubscriptionType string
	}
	out, err := p.command(ctx, "status", "--json").Output()
	if ctx.Err() != nil {
		return provider.Account{}, "", ctx.Err()
	}
	if json.Unmarshal(out, &a) != nil || a.LoggedIn == nil {
		return provider.Account{}, "", provider.ErrProtocol
	}
	var exit *exec.ExitError
	if !*a.LoggedIn && (err == nil || errors.As(err, &exit) && exit.ExitCode() == 1) {
		return provider.Account{}, "", provider.ErrNotSignedIn
	}
	if err != nil || a.AuthMethod != "claude.ai" || a.APIProvider != "firstParty" || a.Email == "" {
		return provider.Account{}, "", ErrLogin
	}
	// Only what identifies the login, so that the profile can move to another
	// database and to a new version of the program.
	owner := session.Digest(strings.Join([]string{a.Email, a.OrgID, a.ConfigDirectory}, "\x00"))
	return provider.Account{Provider: "claude", ID: p.account, Email: a.Email, Plan: a.SubscriptionType}, owner, nil
}

func (p *Provider) Account(ctx context.Context) (provider.Account, error) {
	return lifecycle.Account(ctx, p.sessions.Manager, func(ctx context.Context) (provider.Account, error) {
		if p.fixture {
			return provider.Account{Provider: "claude", ID: p.account}, nil
		}
		a, owner, err := p.readAccount(ctx)
		if err != nil {
			return provider.Account{}, err
		}
		return a, p.sessions.CheckOwner(owner)
	})
}
