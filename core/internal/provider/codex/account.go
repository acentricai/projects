package codex

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/auth"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
)

func NewAuthenticator(o Options) (provider.Authenticator, error) {
	if err := o.Profile.Validate(); err != nil {
		return nil, err
	}
	flow := o.SignInFlow
	if flow == "" {
		flow = provider.SignInBrowser
	}
	if flow != provider.SignInBrowser && flow != provider.SignInDeviceCode {
		return nil, provider.ErrInvalidRequest
	}
	if o.Mode == provider.ProfileDevice && o.SignInFlow != "" {
		return nil, provider.ErrUnsupported
	}
	return auth.New(o.Mode == provider.ProfileDevice, func(ctx context.Context) (*auth.Profile, error) {
		p, err := setupProvider(ctx, o, "openai")
		if err != nil {
			return nil, err
		}
		if p.device {
			return &auth.Profile{
				Close: func() { p.profile.lock.Close() },
				Read:  p.deviceAccount,
			}, nil
		}
		s, err := p.startServer(ctx)
		if err != nil {
			p.profile.lock.Close()
			return nil, err
		}
		return &auth.Profile{
			Close: func() { s.close(); p.profile.lock.Close() },
			Read:  func(ctx context.Context) (provider.Account, error) { return p.readAccount(ctx, s) },
			Begin: func(life context.Context) (auth.Challenge, error) {
				// A pre-binding profile must first be opened with its original login.
				if p.profile.state.Identity == "" && len(p.profile.state.Threads) > 0 {
					return auth.Challenge{}, provider.ErrLogin
				}
				return p.beginLogin(life, s, flow)
			},
			Logout: func(ctx context.Context) error { return s.call(ctx, "account/logout", nil, nil) },
		}, nil
	}), nil
}

func (p *Provider) beginLogin(life context.Context, s *server, flow provider.SignInFlow) (auth.Challenge, error) {
	ctx, cancel := context.WithTimeout(life, 30*time.Second)
	defer cancel()
	kind := "chatgpt"
	if flow == provider.SignInDeviceCode {
		kind = "chatgptDeviceCode"
	}
	var login struct{ Type, LoginID, AuthURL, VerificationURL, UserCode string }
	complete := false
	c := auth.Challenge{Flow: flow, Cleanup: func() {
		if !complete && login.LoginID != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = s.call(ctx, "account/login/cancel", obj{"loginId": login.LoginID}, nil)
		}
	}}
	if err := s.call(ctx, "account/login/start", obj{"type": kind}, &login); err != nil {
		return c, err
	}
	c.URL = login.AuthURL
	if flow == provider.SignInDeviceCode {
		c.URL = login.VerificationURL
		if !validDeviceCode(login.UserCode) {
			return c, provider.ErrAuth
		}
		c.UserCode = login.UserCode
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host != "auth.openai.com" || login.Type != kind || login.LoginID == "" {
		return c, provider.ErrAuth
	}
	c.Finish = func(ctx context.Context, input provider.SignInInput) (provider.Account, error) {
		if input.Code != "" {
			return provider.Account{}, provider.ErrSignInInput
		}
		for {
			select {
			case <-ctx.Done():
				return provider.Account{}, ctx.Err()
			case <-s.done:
				return provider.Account{}, ErrWorkerLost
			case event := <-s.login:
				var done struct {
					LoginID string
					Success bool
				}
				if json.Unmarshal(event.Params, &done) != nil {
					return provider.Account{}, ErrProtocol
				}
				if done.LoginID != login.LoginID {
					continue
				}
				if !done.Success {
					return provider.Account{}, provider.ErrAuth
				}
				complete = true
				return p.readAccount(ctx, s)
			}
		}
	}
	return c, nil
}

// Display only a short code, never control characters from the native process.
func validDeviceCode(code string) bool {
	if len(code) == 0 || len(code) > 64 {
		return false
	}
	for _, r := range code {
		if r < '!' || r > '~' {
			return false
		}
	}
	return true
}

func (p *Provider) readAccount(ctx context.Context, s *server) (provider.Account, error) {
	a, _, err := p.readIdentity(ctx, s)
	return a, err
}

func (p *Provider) readIdentity(ctx context.Context, s *server) (provider.Account, string, error) {
	// A warm external-token worker can outlive a device sign-out or switch.
	if p.device {
		if _, err := p.deviceAccount(ctx); err != nil {
			return provider.Account{}, "", err
		}
	}
	return p.nativeIdentity(ctx, s)
}

func (p *Provider) nativeIdentity(ctx context.Context, s *server) (provider.Account, string, error) {
	account := provider.Account{ID: p.account, Provider: "codex"}
	if p.modelProvider != "openai" {
		return account, "", nil
	}
	var response struct {
		Account          *struct{ Type, Email, PlanType, WorkspaceName string }
		UserID           string
		WorkspaceRouting struct{ ChatGPTAccountID string }
	}
	if err := s.call(ctx, "account/read", obj{}, &response); err != nil {
		return provider.Account{}, "", err
	}
	a := response.Account
	if a == nil {
		return provider.Account{}, "", provider.ErrNotSignedIn
	}
	if a.Type != "chatgpt" || a.Email == "" {
		return provider.Account{}, "", provider.ErrLogin
	}
	workspace := response.WorkspaceRouting.ChatGPTAccountID
	if p.device && workspace == "" {
		return provider.Account{}, "", provider.ErrLogin
	}
	if workspace == "" {
		workspace = a.WorkspaceName
	}
	hash := digest([]byte(strings.Join([]string{response.UserID, a.Email, workspace}, "\x00")))
	if err := p.profile.bind(hash); err != nil {
		return provider.Account{}, "", err
	}
	account.Email, account.Plan, account.Workspace = a.Email, a.PlanType, a.WorkspaceName
	return account, response.WorkspaceRouting.ChatGPTAccountID, nil
}

func (p *profile) bind(identity string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state.Identity == identity {
		return nil
	}
	if p.state.Identity != "" {
		return provider.ErrLogin
	}
	p.state.Identity = identity
	if err := p.save(); err != nil {
		p.state.Identity = ""
		return err
	}
	return nil
}

func (p *Provider) checkExecution(ctx context.Context, s *server) error {
	if err := p.profile.checkEffective(ctx, s); err != nil {
		return err
	}
	_, err := p.readAccount(ctx, s)
	return err
}

func (p *Provider) Account(ctx context.Context) (provider.Account, error) {
	return lifecycle.Account(ctx, p.runtime, func(ctx context.Context) (provider.Account, error) {
		s, err := p.checkout(ctx, "")
		if err != nil {
			return provider.Account{}, err
		}
		defer p.checkin("", s)
		return p.readAccount(ctx, s.srv)
	})
}
