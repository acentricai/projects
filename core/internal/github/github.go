package github

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS

var Schema = store.Schema{Module: "github", Files: files}

var errUnknown = problem.NotFound.Errorf("no such GitHub account")

// Account never contains a credential.
type Account struct {
	ID        string
	Login     string
	Connected bool   // Otherwise the owner needs to reconnect.
	Picture   string // Its version, or empty without one.
}

type Service struct {
	db       *store.DB
	log      *events.Log
	at       Endpoints
	http     *http.Client
	renewing chan struct{} // Only one use of each refresh token.

	life   context.Context
	stop   context.CancelFunc
	tasks  sync.WaitGroup
	mu     sync.Mutex
	latest *signIn
}

func New(ctx context.Context, db *store.DB, log *events.Log, at Endpoints) *Service {
	life, stop := context.WithCancel(ctx)
	client := &http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Service{db: db, log: log, at: at, http: client, life: life, stop: stop, renewing: make(chan struct{}, 1)}
}

// Recover ends any grant whose single-use refresh was interrupted. Never
// resubmit the same token, even if Core might have stopped before sending it.
func (g *Service) Recover(ctx context.Context) error {
	return g.db.Write(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`UPDATE github SET access_token='', refresh_token='', expires_at=NULL, refreshing=0 WHERE refreshing=1`)
		if err != nil {
			return err
		}
		return g.changed(tx, r)
	})
}

// Run checks existing credentials on startup and daily. No sign-in is
// requested until the owner asks for one.
func (g *Service) Run() {
	g.tasks.Go(func() {
		for {
			_ = g.Check(g.life)
			select {
			case <-g.life.Done():
				return
			case <-time.After(24 * time.Hour):
			}
		}
	})
}

func (g *Service) Close() {
	g.mu.Lock()
	g.stop()
	g.mu.Unlock()
	g.tasks.Wait()
}

func (g *Service) touch(tx *store.Tx) error { return g.log.Touch(tx, events.GitHub, "settings") }

func (g *Service) changed(tx *store.Tx, r sql.Result) error {
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return err
	}
	return g.touch(tx)
}

// AccessURL is where people see what the app can access and ask an
// organization to approve it.
func (g *Service) AccessURL() string {
	return g.at.Site + "/settings/connections/applications/" + g.at.ClientID
}

// Connected is the installation-wide setup check. It reads the same local
// authorization state as List and does not contact GitHub or refresh tokens.
func Connected(tx *store.Tx) (bool, error) {
	var connected bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM github WHERE repo_access=1 AND access_token!='')`).Scan(&connected)
	return connected, err
}

// List returns all accounts in command preference order.
func (g *Service) List(tx *store.Tx) ([]Account, error) {
	rows, err := tx.Query(`SELECT id, login, repo_access=1 AND access_token!='', picture_version
		FROM github ORDER BY connected_at,rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Account
	for rows.Next() {
		var a Account
		if err := rows.Scan(&a.ID, &a.Login, &a.Connected, &a.Picture); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// Picture returns a picture and its media type.
func (g *Service) Picture(ctx context.Context, version string) ([]byte, string, error) {
	var picture []byte
	err := g.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT picture FROM github WHERE picture_version=? AND picture IS NOT NULL`, version).Scan(&picture)
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("no such GitHub picture")
	}
	return picture, http.DetectContentType(picture), err
}

// Disconnect checks the successor the owner saw when confirming and forgets
// the old account in the same transaction.
func (g *Service) Disconnect(ctx context.Context, account, next string) error {
	return g.db.Write(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`DELETE FROM github WHERE id=? AND (
			SELECT id FROM github WHERE id!=? AND repo_access=1 AND access_token!=''
			ORDER BY connected_at,rowid LIMIT 1
		)=?`, account, account, next)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return problem.Conflict.Errorf("confirm the next connected GitHub account")
		}
		return g.touch(tx)
	})
}

func newID() string { return strings.ToLower(rand.Text()) }
