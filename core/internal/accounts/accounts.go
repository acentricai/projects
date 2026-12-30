package accounts

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "accounts", Files: files}

var (
	ErrMissing = problem.NotFound.Errorf("there is no such account")
	ErrBusy    = problem.Busy.Errorf("the account is in use")
	errProfile = problem.Invalid.Errorf("the profile must be an existing directory that only its owner can access")
)

// Account is a subscription of the owner.
type Account struct {
	ID         id.Account
	Provider   string
	Name       string
	Home       string // The private directory that holds the native login and sessions.
	Created    time.Time
	Revision   int64
	Compaction int64
}

// Factory opens the runtime of one signed-in profile.
type Factory func(context.Context, provider.Profile) (provider.Provider, error)

// Service lends the provider of an account. All borrowers share one runtime.
type Service struct {
	db        *store.DB
	log       *events.Log
	providers map[string]Factory
	dir       string
	auth      map[string]authenticator
	life      context.Context
	stop      context.CancelFunc
	close     func()
	ops       sync.WaitGroup // Startups, borrowers and unloads.

	mu        sync.Mutex
	closed    bool
	exclusive map[id.Account]bool
	observed  map[id.Account]Observation
	attempts  map[string]*attempt
	live      map[id.Account]*instance
	held      map[key]*hold // Sessions that a lease has open.
}

// New starts nothing. The first borrower of an account opens its runtime.
func New(db *store.DB, log *events.Log, providers map[string]Factory) *Service {
	s := &Service{db: db, log: log, providers: providers, live: map[id.Account]*instance{}, held: map[key]*hold{}}
	s.exclusive = map[id.Account]bool{}
	s.observed = map[id.Account]Observation{}
	s.attempts = map[string]*attempt{}
	s.life, s.stop = context.WithCancel(context.Background())
	s.close = sync.OnceFunc(s.shut)
	return s
}

// Register adds an existing profile in scripted Core and tests. Managed
// services choose their own profiles. Registering again returns the first result.
func (s *Service) Register(ctx context.Context, kind, name, home string) (a Account, err error) {
	if s.dir != "" {
		return Account{}, errProfile
	}
	name = strings.TrimSpace(name)
	if s.providers[kind] == nil {
		return Account{}, problem.Invalid.Errorf("unknown provider %q", kind)
	}
	if name == "" || len(name) > 160 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return Account{}, problem.Invalid.Errorf("an account needs a name of up to 160 bytes")
	}
	if !filepath.IsAbs(home) {
		return Account{}, errProfile
	}
	if home, err = filepath.EvalSymlinks(home); err != nil || !private(home) {
		return Account{}, errProfile
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		a, err = scan(tx.QueryRow(`SELECT id, provider, name, home, created_at, revision, compaction FROM accounts WHERE home=?`, home))
		switch {
		case err == nil && (a.Provider != kind || a.Name != name):
			return problem.Conflict.Errorf("another account uses this profile")
		case !errors.Is(err, ErrMissing):
			return err
		}
		a = Account{ID: id.New[id.Account](), Revision: 1, Provider: kind, Name: name, Home: home, Created: time.UnixMilli(time.Now().UnixMilli()).UTC()}
		if _, err := tx.Exec(`INSERT INTO accounts(id, provider, name, home, created_at, signed_in) VALUES(?, ?, ?, ?, ?, 1)`,
			a.ID, a.Provider, a.Name, a.Home, a.Created.UnixMilli()); err != nil {
			return err
		}
		return s.log.Touch(tx, events.Account, string(a.ID))
	})
	if err != nil {
		return Account{}, err
	}
	return a, nil
}

// Get returns one account, or ErrMissing.
func Get(tx *store.Tx, account id.Account) (Account, error) {
	return scan(tx.QueryRow(`SELECT id, provider, name, home, created_at, revision, compaction FROM accounts WHERE id=? AND lifecycle='ready'`, account))
}

// List returns all accounts in the order they were added.
func List(tx *store.Tx) ([]Account, error) {
	rows, err := tx.Query(`SELECT id, provider, name, home, created_at, revision, compaction FROM accounts WHERE lifecycle='ready' ORDER BY created_at, rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func scan(row interface{ Scan(...any) error }) (Account, error) {
	var a Account
	var created int64
	err := row.Scan(&a.ID, &a.Provider, &a.Name, &a.Home, &created, &a.Revision, &a.Compaction)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrMissing
	}
	a.Created = time.UnixMilli(created).UTC()
	return a, err
}

// private reports whether only this user can use the directory.
func private(dir string) bool {
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && owner.Uid == uint32(os.Geteuid())
}
