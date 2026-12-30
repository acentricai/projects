// Package peertls authenticates installation keys on protocol-specific TLS connections.
package peertls

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"time"

	machines "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// Handshake runs mutual TLS. Clients must check a trusted server pin in verify.
// The caller applies authorization only after TLS has proved key possession.
func Handshake(ctx context.Context, raw net.Conn, local *identity.Identity, protocol string, server bool, verify func(identity.Peer) error) (*tls.Conn, error) {
	cert, err := Certificate(local)
	if err != nil {
		return nil, err
	}
	config := &tls.Config{
		MinVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{cert},
		NextProtos:             []string{protocol},
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if cs.NegotiatedProtocol != protocol {
				return fmt.Errorf("%w: missing transport protocol", machines.ErrInvalid)
			}
			if len(cs.PeerCertificates) != 1 {
				return machines.ErrDenied
			}
			leaf := cs.PeerCertificates[0]
			key, ok := leaf.PublicKey.(ed25519.PublicKey)
			now := time.Now()
			if !ok || now.Before(leaf.NotBefore) || now.After(leaf.NotAfter) {
				return machines.ErrDenied
			}
			peer, err := identity.PeerFromKey(key)
			if err != nil {
				return err
			}
			return verify(peer)
		},
	}
	var conn *tls.Conn
	if server {
		config.ClientAuth = tls.RequireAnyClientCert
		conn = tls.Server(raw, config)
	} else {
		// No DNS name or public CA: VerifyConnection above requires an
		// explicit peer key pin. TLS verifies possession of that key.
		config.InsecureSkipVerify = true
		conn = tls.Client(raw, config)
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		return nil, fmt.Errorf("transport handshake: %w", err)
	}
	return conn, nil
}

// Certificate returns a short-lived carrier for the installation's stable
// signing key. Names and certificate serials are never used as identifiers.
func Certificate(local *identity.Identity) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	leaf := &x509.Certificate{
		SerialNumber: serial, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, leaf, local.Public(), local)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: local}, nil
}
