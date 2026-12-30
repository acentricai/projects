package workflows

import (
	"crypto/sha256"

	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Attach binds a registered Host exactly once. A replay after removal must
// not assign a fresh Machine to a previously used key.
func Attach(tx *store.Tx, ms *machines.Service, h id.Host, key string) (id.Machine, error) {
	req := store.Request{Actor: "owner", Operation: "machines.attach", Key: key, Digest: sha256.Sum256([]byte(h))}
	if prior, ok, err := store.Replay(tx, req); err != nil || ok {
		if err != nil {
			return "", err
		}
		_, err = ms.Host(tx, id.Machine(prior))
		return id.Machine(prior), err
	}
	ok, err := hosts.Registered(tx, h)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", problem.NotFound.Errorf("no such Host")
	}
	m, err := ms.Attach(tx, h)
	if err != nil {
		return "", err
	}
	return m, store.Save(tx, req, string(m))
}
