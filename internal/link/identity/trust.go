package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"fmt"
	"sort"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

// TrustedPeer includes local metadata. Labels play no part in authorization.
type TrustedPeer struct {
	Peer      Peer
	Label     string
	TrustedAt time.Time
	ExpiresAt time.Time `json:",omitzero"` // Zero grants permanent access.
}

// TrustedMachine binds a logical machine to its expected public key.
type TrustedMachine struct {
	ID machines.MachineID
	TrustedPeer
}

func enroll[K comparable](list map[K]TrustedPeer, id K, peer Peer, label string) error {
	if err := peer.Validate(); err != nil {
		return err
	}
	t, ok := list[id]
	if !ok {
		t = TrustedPeer{Peer: peer, TrustedAt: time.Now().UTC()}
	} else if !bytes.Equal(t.Peer.PublicKey, peer.PublicKey) {
		return fmt.Errorf("%w: peer key already pinned", machines.ErrConflict)
	}
	t.Label = label
	list[id] = t
	return nil
}

// TrustClient grants this key full client access. Repeating enrollment
// updates the label without changing the original trust time.
func (i *Identity) TrustClient(ctx context.Context, peer Peer, label string) error {
	return i.grant(ctx, peer, label, time.Time{})
}

// TrustClientUntil grants access up to a host-clock deadline. A later
// TrustClient call explicitly changes this back to a permanent grant.
func (i *Identity) TrustClientUntil(ctx context.Context, peer Peer, label string, until time.Time) error {
	if !until.After(time.Now()) {
		return machines.ErrInvalid
	}
	return i.grant(ctx, peer, label, until.UTC())
}

func (i *Identity) grant(ctx context.Context, peer Peer, label string, until time.Time) error {
	return i.update(ctx, func(r *installation) error {
		if err := enroll(r.Clients, peer.ID, peer, label); err != nil {
			return err
		}
		if !until.IsZero() {
			// Older daemons must reject this record rather than ignore the deadline.
			r.Version = 2
		}
		t := r.Clients[peer.ID]
		t.ExpiresAt = until
		r.Clients[peer.ID] = t
		return nil
	})
}

// TrustedClients returns an independent snapshot sorted by peer ID.
func (i *Identity) TrustedClients(ctx context.Context) ([]TrustedPeer, error) {
	r, err := i.read(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TrustedPeer, 0, len(r.Clients))
	for _, p := range r.Clients {
		out = append(out, p)
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Peer.ID < out[b].Peer.ID })
	return out, nil
}

// AuthorizeClient checks a key authenticated by the transport. Never pass
// an unverified client claim here. Recheck for each new session.
func (i *Identity) AuthorizeClient(ctx context.Context, key ed25519.PublicKey) error {
	_, err := i.ClientGrant(ctx, key)
	return err
}

// ClientGrant returns the current grant for an authenticated client key.
// Expired entries remain visible to administrators through TrustedClients.
func (i *Identity) ClientGrant(ctx context.Context, key ed25519.PublicKey) (TrustedPeer, error) {
	r, err := i.read(ctx)
	if err != nil {
		return TrustedPeer{}, err
	}
	t, ok := r.Clients[fingerprint(key)]
	if !ok || !bytes.Equal(key, t.Peer.PublicKey) || (!t.ExpiresAt.IsZero() && !time.Now().Before(t.ExpiresAt)) {
		return TrustedPeer{}, machines.ErrDenied
	}
	return t, nil
}

// RevokeClient removes incoming access. Repeating a revocation is safe.
func (i *Identity) RevokeClient(ctx context.Context, id PeerID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	return i.update(ctx, func(r *installation) error { delete(r.Clients, id); return nil })
}

// TrustMachine pins a server key. A key change requires explicit revocation.
func (i *Identity) TrustMachine(ctx context.Context, id machines.MachineID, peer Peer, label string) error {
	if err := id.Validate(); err != nil {
		return err
	}
	return i.update(ctx, func(r *installation) error { return enroll(r.Machines, id, peer, label) })
}

// TrustedMachines returns an independent snapshot sorted by machine ID.
func (i *Identity) TrustedMachines(ctx context.Context) ([]TrustedMachine, error) {
	if i.pin != nil {
		pin, err := i.pin(ctx)
		if err != nil {
			return nil, err
		}
		return []TrustedMachine{pin}, nil
	}
	r, err := i.read(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]TrustedMachine, 0, len(r.Machines))
	for id, t := range r.Machines {
		out = append(out, TrustedMachine{ID: id, TrustedPeer: t})
	}
	sort.Slice(out, func(a, b int) bool { return out[a].ID < out[b].ID })
	return out, nil
}

// VerifyMachine checks a transport-authenticated key against the local pin
// for the machine selected by the caller.
func (i *Identity) VerifyMachine(ctx context.Context, id machines.MachineID, key ed25519.PublicKey) error {
	if i.pin != nil {
		pin, err := i.pin(ctx)
		if err != nil {
			return err
		}
		if pin.ID != id || !bytes.Equal(pin.Peer.PublicKey, key) {
			return machines.ErrDenied
		}
		return nil
	}
	if err := id.Validate(); err != nil {
		return err
	}
	r, err := i.read(ctx)
	if err != nil {
		return err
	}
	t, ok := r.Machines[id]
	if !ok || !bytes.Equal(key, t.Peer.PublicKey) {
		return machines.ErrDenied
	}
	return nil
}

// RevokeMachine removes a server pin without changing incoming client grants.
func (i *Identity) RevokeMachine(ctx context.Context, id machines.MachineID) error {
	if err := id.Validate(); err != nil {
		return err
	}
	return i.update(ctx, func(r *installation) error { delete(r.Machines, id); return nil })
}

// WithMachinePin scopes a copy of the signing identity to a single enrollment.
// Core owns the pin in its database, so re-check it there, not in the private
// key file. The lookup must fail after the enrollment ends.
func (i Identity) WithMachinePin(pin func(context.Context) (TrustedMachine, error)) *Identity {
	i.pin = pin
	return &i
}
