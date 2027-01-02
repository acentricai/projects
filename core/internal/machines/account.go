package machines

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/places/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// BoatAccount is safe to show to the owner. Its revision is independent of
// the key and changes on replacement and on every Core restart.
type BoatAccount struct {
	Name, State, Revision string
	Managed               bool
}

type credentials struct {
	mu            sync.Mutex
	env, revision string
}

// Temporary while settings still expose just one sandbox account.
type accountLink interface {
	Verify(context.Context, string) (string, error)
	SetKey(string)
}

func (s *Service) account() accountLink { return s.place.(accountLink) }

// LoadBoat runs before the first requests or recovery. A server key is never
// allowed to silently replace the account that owns existing Machines.
func (s *Service) LoadBoat(ctx context.Context, serverKey string, deploy *hosts.Deployer) error {
	client := boat.New("")
	client.Deploy = deploy
	s.place = client
	return s.loadAccount(ctx, serverKey)
}

func (s *Service) loadAccount(ctx context.Context, serverKey string) error {
	s.keys.env = strings.TrimSpace(serverKey)
	s.keys.revision = rand.Text()
	_, key, err := s.savedBoat(ctx)
	if err != nil {
		return err
	}
	if key != "" && s.keys.env != "" && key != s.keys.env {
		return errors.New("Boat environment key conflicts with the connected account")
	}
	if key == "" {
		key = s.keys.env
	}
	s.account().SetKey(key)
	return nil
}

// Connected reports the verified and committed connection for setup. It
// never contacts Boat and a failed recheck never erases it.
func (s *Service) Connected(tx *store.Tx) (bool, error) {
	var connected bool
	err := tx.QueryRow(`SELECT boat_name!='' AND boat_key!='' FROM machine_defaults WHERE id=1`).Scan(&connected)
	return connected, err
}

func (s *Service) savedBoat(ctx context.Context) (BoatAccount, string, error) {
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	a := BoatAccount{Revision: s.keys.revision, Managed: s.keys.env != ""}
	var key string
	err := s.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT boat_name,boat_key FROM machine_defaults WHERE id=1`).Scan(&a.Name, &key)
	})
	return a, key, err
}

// CheckBoat probes /me only. Never clear a key on a service failure.
func (s *Service) CheckBoat(ctx context.Context) (BoatAccount, error) {
	a, key, err := s.savedBoat(ctx)
	if err != nil {
		return BoatAccount{}, err
	}
	if key == "" {
		a.State = "disconnected"
		return a, nil
	}
	name, err := s.account().Verify(ctx, key)
	switch {
	case errors.Is(err, link.ErrDenied):
		a.State = "rejected"
	case err != nil:
		a.State = "unavailable"
	default:
		a.Name = name
		a.State = "connected"
	}
	return a, nil
}

var errBoatChanged = problem.Conflict.Errorf("the Boat connection changed; read it again")

// ConnectBoat checks a key without switching the live credential. Serialize
// the final revision check, commit and installation, never a network call.
func (s *Service) ConnectBoat(ctx context.Context, revision, key string) (BoatAccount, error) {
	a, old, err := s.savedBoat(ctx)
	if err != nil {
		return BoatAccount{}, err
	}
	if revision == "" || revision != a.Revision {
		return BoatAccount{}, errBoatChanged
	}
	key = strings.TrimSpace(key)
	if key == "" {
		return BoatAccount{}, problem.Invalid.Errorf("a Boat key is required")
	}
	if a.Managed && (old != "" || key != s.keys.env) {
		return BoatAccount{}, problem.Denied.Errorf("the server supplies the Boat key")
	}
	name, err := s.account().Verify(ctx, key)
	if errors.Is(err, link.ErrDenied) {
		return BoatAccount{}, problem.Denied.Errorf("Boat rejected this key")
	}
	if err != nil {
		return BoatAccount{}, err
	}
	if old != "" && !strings.EqualFold(name, a.Name) {
		// The provider may have changed its displayed identity. Only accept that
		// change if the original credential can establish the same identity.
		current, err := s.account().Verify(ctx, old)
		if err != nil && !errors.Is(err, link.ErrDenied) {
			return BoatAccount{}, err
		}
		if !strings.EqualFold(name, current) {
			return BoatAccount{}, problem.Conflict.Errorf("use a key for the same Boat account")
		}
	}
	s.keys.mu.Lock()
	defer s.keys.mu.Unlock()
	if revision != s.keys.revision {
		return BoatAccount{}, errBoatChanged
	}
	err = s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine_defaults SET boat_name=?,boat_key=? WHERE id=1`, name, key)
		if err != nil {
			return err
		}
		return s.log.Touch(tx, events.Machine, "boat")
	})
	if err != nil {
		return BoatAccount{}, err
	}
	s.account().SetKey(key)
	s.keys.revision = rand.Text()
	return BoatAccount{Name: name, State: "connected", Managed: a.Managed, Revision: s.keys.revision}, nil
}
