package accounts

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/antigravity"
	"github.com/acentricai/projects/core/internal/provider/claude"
	"github.com/acentricai/projects/core/internal/provider/codex"
	"github.com/acentricai/projects/core/internal/store"
)

// Authenticator opens the native sign-in of one profile.
type Authenticator func(provider.Profile, provider.SignInFlow) (provider.Authenticator, error)

// Open runs under Core's exclusive state lock. It starts no providers. An
// empty providers argument installs programs on first sign-in.
func Open(ctx context.Context, db *store.DB, log *events.Log, state, providers string) (*Service, error) {
	var opts claude.Options
	var agy, codexCLI string
	var paths *programs
	if providers == "" {
		if !private(state) {
			return nil, errProfile
		}
		var err error
		paths, err = nativePrograms(filepath.Join(state, "runtimes"))
		if err != nil {
			return nil, err
		}
		codexCLI = paths.binary("codex")
		agy = paths.binary("antigravity")
		opts.NodePath = paths.binary("node")
		opts.SDKDir, err = claude.SDKDir(paths.pins["claude"].Dir(paths.root))
		if err != nil {
			return nil, err
		}
	} else {
		codexCLI = filepath.Join(providers, "codex", "codex")
		agy = filepath.Join(providers, "agy", "agy")
		opts.SDKDir = filepath.Join(providers, "claude")
		opts.NodePath = filepath.Join(providers, "node", "bin", "node")
	}
	s, err := OpenWith(ctx, db, log, state, map[string]Factory{
		"codex": func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
			return codex.New(ctx, codex.Options{Profile: p, BinaryPath: codexCLI})
		},
		"antigravity": func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
			return antigravity.New(ctx, antigravity.Options{Profile: p, BinaryPath: agy})
		},
		"claude": func(ctx context.Context, p provider.Profile) (provider.Provider, error) {
			o := opts
			o.Profile = p
			return claude.New(ctx, o)
		},
	}, map[string]Authenticator{
		"codex": func(p provider.Profile, flow provider.SignInFlow) (provider.Authenticator, error) {
			// The authenticator itself defers opening the CLI until the first
			// request. Distinguish a missing installation from a failed login.
			binary, err := exec.LookPath(codexCLI)
			if err != nil {
				return nil, errRuntime
			}
			return codex.NewAuthenticator(codex.Options{Profile: p, BinaryPath: binary, SignInFlow: flow})
		},
		"antigravity": func(p provider.Profile, _ provider.SignInFlow) (provider.Authenticator, error) {
			return antigravity.NewAuthenticator(antigravity.Options{Profile: p, BinaryPath: agy})
		},
		"claude": func(p provider.Profile, _ provider.SignInFlow) (provider.Authenticator, error) {
			o := opts
			o.Profile = p
			return claude.NewAuthenticator(o)
		},
	})
	if err != nil {
		return nil, err
	}
	s.programs = paths
	return s, nil
}

// OpenWith is Open with other providers and sign-ins. Besides Open, only
// core-dev calls it, for stand-ins that need no real account.
func OpenWith(ctx context.Context, db *store.DB, log *events.Log, state string, providers map[string]Factory, sign map[string]Authenticator) (*Service, error) {
	dir, err := filepath.Abs(filepath.Join(state, "accounts"))
	if err != nil || !private(state) {
		return nil, errProfile
	}
	if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	if !private(dir) {
		return nil, errProfile
	}
	s := New(db, log, providers)
	s.dir, s.auth = dir, sign
	if err := s.recoverProfiles(ctx); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// A profile is registered before its directory is created. A crash during
// login can leave credentials behind, so preserve any nonempty creation for
// the owner to inspect. Only a committed removal authorizes recursive deletion.
func (s *Service) recoverProfiles(ctx context.Context) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	homes := map[id.Account]bool{}
	for _, entry := range entries {
		k, err := id.Parse[id.Account](entry.Name())
		if err != nil || !private(filepath.Join(s.dir, entry.Name())) {
			return errProfile
		}
		homes[k] = true
	}
	pending := map[id.Account]string{}
	err = s.db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id, lifecycle FROM accounts`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k id.Account
			var state string
			if err := rows.Scan(&k, &state); err != nil {
				return err
			}
			if _, err := id.Parse[id.Account](string(k)); err != nil {
				return errProfile
			}
			if state == "ready" {
				if !homes[k] {
					return errProfile
				}
			} else {
				pending[k] = state
			}
			delete(homes, k)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	if len(homes) > 0 {
		return errProfile
	}
	for k, state := range pending {
		if state == "creating" {
			files, err := os.ReadDir(s.home(k))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if err := s.finishCreation(ctx, k, len(files) > 0, Observation{State: "unverified"}); err != nil {
				return err
			}
		} else if err := s.erase(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) home(k id.Account) string {
	if dir, ok := s.homes.Load(k); ok {
		return dir.(string)
	}
	return filepath.Join(s.dir, string(k))
}

func (s *Service) beginCreation(ctx context.Context, kind, name string) (Account, error) {
	k := id.New[id.Account]()
	a := Account{ID: k, Revision: 1, Provider: kind, Name: name, Created: time.UnixMilli(time.Now().UnixMilli()).UTC()}
	if !private(s.dir) {
		return Account{}, errProfile
	}
	err := s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO accounts(id,provider,name,created,lifecycle) VALUES(?,?,?,?,'creating')`, k, kind, name, a.Created.UnixMilli())
		return err
	})
	if err != nil {
		return Account{}, err
	}
	fault.Point("accounts/create/before-directory")
	if err := os.Mkdir(s.home(k), 0700); err != nil {
		return Account{}, err
	}
	return a, nil
}

func (s *Service) finishCreation(ctx context.Context, k id.Account, keep bool, v Observation) error {
	if !keep {
		return s.abandon(ctx, k)
	}
	return s.db.Write(ctx, func(tx *store.Tx) error { return s.promote(tx, k, v) })
}

func (s *Service) promote(tx *store.Tx, k id.Account, v Observation) error {
	if err := finish(tx, k, "ready"); err != nil {
		return err
	}
	return s.publish(tx, k, v)
}

func (s *Service) abandon(ctx context.Context, k id.Account) error {
	if err := s.db.Write(ctx, func(tx *store.Tx) error { return finish(tx, k, "removed") }); err != nil {
		return err
	}
	return s.erase(ctx, k)
}

func finish(tx *store.Tx, k id.Account, state string) error {
	r, err := tx.Exec(`UPDATE accounts SET lifecycle=? WHERE id=? AND lifecycle='creating'`, state, k)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return ErrMissing
	}
	return nil
}

func (s *Service) erase(ctx context.Context, k id.Account) error {
	fault.Point("accounts/remove/before-erase")
	if !private(s.dir) {
		return errProfile
	}
	if err := os.RemoveAll(s.home(k)); err != nil {
		return err
	}
	return s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM accounts WHERE id=? AND lifecycle='removed'`, k)
		return err
	})
}
