package github

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

var errReconnect = problem.Conflict.Errorf("reconnect the GitHub account")

// Check asks GitHub about every account. It notices when access was ended
// there and keeps names and pictures current.
func (g *Service) Check(ctx context.Context) error {
	var list []Account
	err := g.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		list, err = g.List(tx)
		return err
	})
	if err != nil {
		return err
	}
	var failed bool
	for _, account := range list {
		if !account.Connected {
			continue
		}
		if err := g.check(ctx, account.ID); err != nil && !errors.Is(err, errReconnect) && !errors.Is(err, errUnknown) {
			failed = true
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if failed {
		return problem.Unavailable.Errorf("could not check GitHub accounts")
	}
	return nil
}

func (g *Service) check(ctx context.Context, id string) error {
	token, err := g.token(ctx, id, "")
	if err != nil {
		return err
	}
	u, err := g.user(ctx, token)
	if errors.Is(err, errRejected) {
		// Perhaps only this token was ended, and it can still be renewed.
		if token, err = g.token(ctx, id, token); err != nil {
			return err
		}
		u, err = g.user(ctx, token)
		if errors.Is(err, errRejected) {
			return g.end(ctx, id, token)
		}
	}
	if err != nil {
		return err
	}
	if err := g.db.Write(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`UPDATE github SET login=?, display_name=? WHERE id=? AND user_id=? AND access_token=?
			AND (login!=? OR display_name!=?)`, u.Login, u.Name, id, u.ID, token, u.Login, u.Name)
		if err != nil {
			return err
		}
		return g.changed(tx, r)
	}); err != nil {
		return err
	}
	return g.savePicture(ctx, id, token, u.AvatarURL)
}

// token renews a grant within ten minutes of expiry or on a rejection.
// A late rejection of an old token must not invalidate its replacement.
func (g *Service) token(ctx context.Context, id, rejected string) (string, error) {
	select {
	case g.renewing <- struct{}{}:
		defer func() { <-g.renewing }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	var access, refresh string
	var expires sql.NullInt64
	var refreshing bool
	err := g.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT access_token, refresh_token, expires_at, refreshing FROM github WHERE id=? AND repo_access=1`, id).Scan(&access, &refresh, &expires, &refreshing)
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", errUnknown
	case err != nil:
		return "", err
	case access == "":
		return "", errReconnect
	case refreshing:
		return "", g.end(ctx, id, access)
	case access != rejected && (!expires.Valid || time.Now().Add(10*time.Minute).UnixMilli() < expires.Int64):
		return access, nil
	case refresh == "":
		return "", g.end(ctx, id, access)
	}

	// Commit the attempt first. Never stop halfway after spending a refresh
	// token. A lost reply is indistinguishable from a consumed token.
	err = g.db.Write(ctx, func(tx *store.Tx) error {
		return updateCurrent(tx, `UPDATE github SET refreshing=1 WHERE id=? AND access_token=? AND refresh_token=?`, id, access, refresh)
	})
	if err != nil {
		return "", err
	}
	ctx = context.WithoutCancel(ctx)
	fault.Point("github/refresh/before-send")
	// An omitted scope keeps the original permissions. An explicit empty
	// scope does not.
	next := grant{Scope: "repo"}
	err = g.post(ctx, "/login/oauth/access_token", url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}}, &next)
	fault.Point("github/refresh/after-send")
	if err != nil || next.AccessToken == "" || !validGrantScopes(next.Scope) {
		return "", g.end(ctx, id, access)
	}
	err = g.db.Write(ctx, func(tx *store.Tx) error {
		return updateCurrent(tx, `UPDATE github SET access_token=?, refresh_token=?, expires_at=?, refreshing=0
			WHERE id=? AND access_token=? AND refreshing=1`, next.AccessToken, next.RefreshToken, next.expiry(), id, access)
	})
	if err != nil {
		return "", err
	}
	return next.AccessToken, nil
}

// A reconnect or removal may have won the race during the network call.
func updateCurrent(tx *store.Tx, query string, args ...any) error {
	r, err := tx.Exec(query, args...)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err == nil && n == 0 {
		return errUnknown
	}
	return err
}

func (from grant) expiry() sql.NullInt64 {
	return sql.NullInt64{Int64: time.Now().UnixMilli() + from.ExpiresIn*1000, Valid: from.ExpiresIn > 0}
}

func (g *Service) end(ctx context.Context, id, token string) error {
	err := g.db.Write(context.WithoutCancel(ctx), func(tx *store.Tx) error {
		r, err := tx.Exec(`UPDATE github SET access_token='', refresh_token='', expires_at=NULL, refreshing=0 WHERE id=? AND access_token=?`, id, token)
		if err != nil {
			return err
		}
		return g.changed(tx, r)
	})
	if err != nil {
		return err
	}
	return errReconnect
}

// save connects the account that a new token belongs to. A reconnect also
// requires that the exact account chosen by the owner still exists.
func (g *Service) save(ctx context.Context, from grant, account string) (string, error) {
	if !validGrantScopes(from.Scope) {
		return "", errors.New("invalid GitHub grant scopes")
	}
	u, err := g.user(ctx, from.AccessToken)
	if err != nil {
		return "", err
	}
	var id string
	err = g.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		if account != "" {
			err = tx.QueryRow(`UPDATE github SET login=?, display_name=?, access_token=?, refresh_token=?, expires_at=?, repo_access=1, refreshing=0
				WHERE id=? AND user_id=? RETURNING id`, u.Login, u.Name, from.AccessToken, from.RefreshToken, from.expiry(), account, u.ID).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				return errIdentity
			}
		} else {
			err = tx.QueryRow(`INSERT INTO github (id, user_id, login, display_name, connected_at, access_token, refresh_token, expires_at, repo_access)
				VALUES (?,?,?,?,?,?,?,?,1)
				ON CONFLICT (user_id) DO UPDATE SET login=excluded.login, display_name=excluded.display_name,
					access_token=excluded.access_token, refresh_token=excluded.refresh_token, expires_at=excluded.expires_at, repo_access=1, refreshing=0
				RETURNING id`, newID(), u.ID, u.Login, u.Name, time.Now().UnixMilli(), from.AccessToken, from.RefreshToken, from.expiry()).Scan(&id)
		}
		if err != nil {
			return err
		}
		return g.touch(tx)
	})
	if err != nil {
		return "", err
	}
	_ = g.savePicture(ctx, id, from.AccessToken, u.AvatarURL) // The next check tries again.
	return id, nil
}

func (g *Service) savePicture(ctx context.Context, id, token, address string) error {
	picture, version, err := g.picture(ctx, address)
	if err != nil {
		return err
	}
	return g.db.Write(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`UPDATE github SET picture=?, picture_version=? WHERE id=? AND access_token=? AND picture_version!=?`, picture, version, id, token, version)
		if err != nil {
			return err
		}
		return g.changed(tx, r)
	})
}
