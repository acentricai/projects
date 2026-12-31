package github

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// A user can opt out of individual scopes during authorization. Keep
// repository access mandatory and reject any unexpected extra permission.
func validGrantScopes(granted string) bool {
	allowed := strings.Fields(scopes)
	actual := strings.Fields(strings.ReplaceAll(granted, ",", " "))
	for _, scope := range actual {
		if !slices.Contains(allowed, scope) {
			return false
		}
	}
	return slices.Contains(actual, "repo")
}

// CommandEnvironment supplies commands.Handlers.Environment. Only current
// project Machines (including those being set up) get the owner's access.
func (g *Service) CommandEnvironment(assigned func(*store.Tx, id.Machine) (bool, error)) func(context.Context, id.Machine) (map[string]string, error) {
	return func(ctx context.Context, m id.Machine) (map[string]string, error) {
		var ok bool
		check := func(tx *store.Tx) error {
			var err error
			ok, err = assigned(tx, m)
			return err
		}
		if err := g.db.Read(ctx, check); err != nil || !ok {
			return nil, err
		}
		env, err := g.environment(ctx, true)
		if err != nil || env == nil {
			return nil, err
		}
		// A refresh may have taken seconds. The Machine can have lost its
		// assignment in the meantime, even if it is still online.
		if err := g.db.Read(ctx, check); err != nil || !ok {
			return nil, err
		}
		return env, nil
	}
}

// Environment resolves the first authorized account for a template build.
// Refresh credentials never leave Core. Git uses the same
// token as gh, only for HTTPS requests to github.com.
func (g *Service) Environment(ctx context.Context) (map[string]string, error) {
	return g.environment(ctx, false)
}

func (g *Service) environment(ctx context.Context, forHost bool) (map[string]string, error) {
	var account, login, name string
	var userID int64
	err := g.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT id, user_id, login, display_name FROM github
			WHERE repo_access=1 AND access_token!='' ORDER BY connected_at,rowid LIMIT 1`).Scan(&account, &userID, &login, &name)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	token, err := g.token(ctx, account, "")
	if err != nil {
		return nil, err
	}
	env := map[string]string{
		"GH_TOKEN":           token,
		"GITHUB_TOKEN":       token,
		"GIT_CONFIG_COUNT":   "2",
		"GIT_CONFIG_KEY_0":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_0": "",
		"GIT_CONFIG_KEY_1":   "credential.https://github.com.helper",
		"GIT_CONFIG_VALUE_1": "!gh auth git-credential",
	}
	if forHost {
		// Git identities fit on one line. Never use the account's email.
		name = strings.Map(func(r rune) rune {
			if r < ' ' {
				return ' '
			}
			return r
		}, name)
		// Git rejects names made up entirely of these characters.
		if strings.Trim(strings.TrimSpace(name), ` ,:;<>"'\`) == "" {
			name = login
		}
		env[link.GitNameEnv] = name
		env[link.GitEmailEnv] = fmt.Sprintf("%d+%s@users.noreply.github.com", userID, login)
	}
	return env, nil
}
