package codex

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

// Open a fresh native reader so a warm SDK worker never decides which
// account is currently signed in. No threads are opened in the user's home.
func (p *Provider) deviceReader(ctx context.Context) (*server, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if _, err = os.Stat(filepath.Join(home, ".codex")); os.IsNotExist(err) {
		return nil, provider.ErrNotSignedIn
	} else if err != nil {
		return nil, err
	}
	return start(ctx, p.binary, serverConfig{home: home, work: p.profile.work, authOnly: true})
}

func (p *Provider) deviceAccount(ctx context.Context) (provider.Account, error) {
	reader, err := p.deviceReader(ctx)
	if err != nil {
		return provider.Account{}, err
	}
	defer reader.close()
	a, _, err := p.nativeIdentity(ctx, reader)
	return a, err
}

// Only a short-lived access token crosses the local stdio channels. Native
// Codex owns refresh and the device credential store, including OS keyrings.
func (p *Provider) deviceTokens(ctx context.Context, previous string, refresh bool) (obj, error) {
	reader, err := p.deviceReader(ctx)
	if err != nil {
		return nil, err
	}
	defer reader.close()
	return p.readTokens(ctx, reader, previous, refresh)
}

func (p *Provider) readTokens(ctx context.Context, reader *server, previous string, refresh bool) (obj, error) {
	a, workspace, err := p.nativeIdentity(ctx, reader)
	if err != nil {
		return nil, err
	}
	if workspace == "" || previous != "" && workspace != previous {
		return nil, provider.ErrLogin
	}
	var auth struct{ AuthMethod, AuthToken string }
	if err = reader.call(ctx, "getAuthStatus", obj{"includeToken": true, "refreshToken": refresh}, &auth); err != nil {
		return nil, err
	}
	if auth.AuthMethod != "chatgpt" || auth.AuthToken == "" {
		return nil, provider.ErrLogin
	}
	if _, _, err = p.nativeIdentity(ctx, reader); err != nil {
		return nil, err
	}
	return obj{"chatgptAccountId": workspace, "chatgptPlanType": a.Plan, "accessToken": auth.AuthToken}, nil
}

func (p *Provider) attachDevice(ctx context.Context, s *server) error {
	params, err := p.deviceTokens(ctx, "", false)
	if err != nil {
		return err
	}
	params["type"] = "chatgptAuthTokens"
	var reply struct{ Type string }
	if err = s.call(ctx, "account/login/start", params, &reply); err != nil {
		return err
	}
	if reply.Type != "chatgptAuthTokens" {
		return ErrProtocol
	}
	return nil
}

func (p *Provider) refreshDevice(ctx context.Context, previous string) (obj, error) {
	return p.deviceTokens(ctx, previous, true)
}

// Keep refresh off the RPC reader so other active threads can still make
// progress. The server waits for this worker before releasing its lease.
func (s *server) refreshLoop(ctx context.Context, refresh func(context.Context, string) (obj, error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-s.refresh:
			var params struct{ PreviousAccountID string }
			reply := obj{"id": req.ID}
			call, cancel := context.WithTimeout(ctx, 30*time.Second)
			if json.Unmarshal(req.Params, &params) == nil {
				if result, err := refresh(call, params.PreviousAccountID); err == nil {
					reply["result"] = result
				}
			}
			cancel()
			if reply["result"] == nil {
				reply["error"] = obj{"code": -32000, "message": "Device login unavailable"}
			}
			if err := s.write(ctx, reply); err != nil {
				return
			}
		}
	}
}
