// Package identity manages installation keys and directional trust for
// clients and daemons. Applications decide which public peers to enroll.
package identity

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"fmt"
	"io"
	"strings"

	machines "github.com/acentricai/projects/internal/link"
)

// PeerID is the SHA-256 fingerprint of an Ed25519 public key.
type PeerID string

// Validate checks the canonical fingerprint representation.
func (id PeerID) Validate() error {
	raw, err := base64.RawURLEncoding.DecodeString(string(id))
	if err != nil || len(raw) != sha256.Size || base64.RawURLEncoding.EncodeToString(raw) != string(id) {
		return fmt.Errorf("%w: invalid peer ID", machines.ErrInvalid)
	}
	return nil
}

// Peer is safe to exchange with another installation. A public record on its
// own does not prove possession of the corresponding private key.
type Peer struct {
	ID        PeerID
	PublicKey ed25519.PublicKey
}

func fingerprint(key ed25519.PublicKey) PeerID {
	sum := sha256.Sum256(key)
	return PeerID(base64.RawURLEncoding.EncodeToString(sum[:]))
}

// PeerFromKey makes a public record from a transport-authenticated key.
// The caller is responsible for verifying possession of the key.
func PeerFromKey(key ed25519.PublicKey) (Peer, error) {
	if len(key) != ed25519.PublicKeySize {
		return Peer{}, fmt.Errorf("%w: invalid Ed25519 public key", machines.ErrInvalid)
	}
	return Peer{ID: fingerprint(key), PublicKey: bytes.Clone(key)}, nil
}

// Validate checks the key length and the binding between ID and key.
func (p Peer) Validate() error {
	if len(p.PublicKey) != ed25519.PublicKeySize || p.ID != fingerprint(p.PublicKey) {
		return fmt.Errorf("%w: invalid peer key or fingerprint", machines.ErrInvalid)
	}
	return nil
}

// Identity belongs to one installation. It can participate in both roles.
// Pass it directly to signing APIs such as crypto/tls. Only Peer is public.
type Identity struct {
	key   ed25519.PrivateKey
	store Store
	pin   func(context.Context) (TrustedMachine, error)
}

var _ crypto.Signer = (*Identity)(nil)

// Peer returns an independent copy of the installation's public identity.
func (i *Identity) Peer() Peer {
	if i == nil || len(i.key) != ed25519.PrivateKeySize {
		return Peer{}
	}
	key := i.key.Public().(ed25519.PublicKey)
	return Peer{ID: fingerprint(key), PublicKey: key}
}

func (i Identity) String() string   { return string(i.Peer().ID) }
func (i Identity) GoString() string { return i.String() }

// Public implements crypto.Signer.
func (i *Identity) Public() crypto.PublicKey { return i.Peer().PublicKey }

// Sign implements crypto.Signer. The transport owns the authenticated handshake.
func (i *Identity) Sign(random io.Reader, message []byte, opts crypto.SignerOpts) ([]byte, error) {
	if i == nil || len(i.key) != ed25519.PrivateKeySize || opts == nil {
		return nil, fmt.Errorf("%w: missing signing key or options", machines.ErrInvalid)
	}
	return i.key.Sign(random, message, opts)
}

// MachineID is the Host ID shared by init and Core enrollment. The full
// pinned key, never this shortened ID, authenticates the Host.
func (p Peer) MachineID() machines.MachineID {
	sum := sha256.Sum256(p.PublicKey)
	return machines.MachineID("h-" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:16])))
}
