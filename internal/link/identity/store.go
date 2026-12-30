package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"

	machines "github.com/acentricai/projects/internal/link"
)

// Store holds one installation's private record. Implementations must keep it
// confidential. Load returns nil only for an uninitialized store. Update must
// serialize concurrent writers, pass the latest bytes to change, and atomically
// commit its result. An error or nil result from change leaves storage intact.
type Store interface {
	Load(ctx context.Context) ([]byte, error)
	Update(ctx context.Context, change func(current []byte) ([]byte, error)) error
}

type installation struct {
	Version  int
	Owner    PeerID
	Seed     []byte
	Clients  map[PeerID]TrustedPeer
	Machines map[machines.MachineID]TrustedPeer
}

// OpenWithStore loads or creates an identity in application-managed storage.
func OpenWithStore(ctx context.Context, store Store) (*Identity, error) {
	if store == nil {
		return nil, fmt.Errorf("%w: missing identity store", machines.ErrInvalid)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := store.Load(ctx)
	if err != nil {
		return nil, err
	}
	if data == nil {
		err = store.Update(ctx, func(current []byte) ([]byte, error) {
			if current != nil {
				return nil, nil
			}
			pub, key, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				return nil, err
			}
			return json.Marshal(installation{
				Version: 1, Owner: fingerprint(pub), Seed: key.Seed(),
				Clients: make(map[PeerID]TrustedPeer), Machines: make(map[machines.MachineID]TrustedPeer),
			})
		})
		if err != nil {
			return nil, err
		}
		data, err = store.Load(ctx)
		if err != nil {
			return nil, err
		}
	}
	r, err := decode(data)
	if err != nil {
		return nil, err
	}
	key := ed25519.NewKeyFromSeed(r.Seed)
	if fingerprint(key.Public().(ed25519.PublicKey)) != r.Owner {
		return nil, fmt.Errorf("%w: identity key mismatch", machines.ErrInvalid)
	}
	return &Identity{key: key, store: store}, nil
}

func decode(data []byte) (*installation, error) {
	var r installation
	// Avoid echoing malformed private data in diagnostics.
	if json.Unmarshal(data, &r) != nil || (r.Version != 1 && r.Version != 2) || len(r.Seed) != ed25519.SeedSize || r.Clients == nil || r.Machines == nil {
		return nil, fmt.Errorf("%w: invalid identity record", machines.ErrInvalid)
	}
	for id, t := range r.Clients {
		if (r.Version == 1 && !t.ExpiresAt.IsZero()) || id != t.Peer.ID || t.Peer.Validate() != nil || t.TrustedAt.IsZero() {
			return nil, fmt.Errorf("%w: invalid trusted client", machines.ErrInvalid)
		}
	}
	for id, t := range r.Machines {
		if !t.ExpiresAt.IsZero() || id.Validate() != nil || t.Peer.Validate() != nil || t.TrustedAt.IsZero() {
			return nil, fmt.Errorf("%w: invalid trusted machine", machines.ErrInvalid)
		}
	}
	return &r, nil
}

// Reject stale handles if the record was removed or replaced while open.
func (i *Identity) current(data []byte) (*installation, error) {
	r, err := decode(data)
	if err != nil {
		return nil, err
	}
	if r.Owner != i.Peer().ID || !bytes.Equal(r.Seed, i.key.Seed()) {
		return nil, fmt.Errorf("%w: identity changed", machines.ErrConflict)
	}
	return r, nil
}

func (i *Identity) read(ctx context.Context) (*installation, error) {
	if i == nil || i.store == nil {
		return nil, machines.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	data, err := i.store.Load(ctx)
	if err != nil {
		return nil, err
	}
	return i.current(data)
}

func (i *Identity) update(ctx context.Context, change func(*installation) error) error {
	if i == nil || i.store == nil {
		return machines.ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return i.store.Update(ctx, func(data []byte) ([]byte, error) {
		r, err := i.current(data)
		if err != nil {
			return nil, err
		}
		if err := change(r); err != nil {
			return nil, err
		}
		return json.Marshal(r)
	})
}
