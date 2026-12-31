//go:build darwin || linux

package transport

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/internal/peertls"
)

// Drive the machine side with a peer that does not use the Go client's
// admission or Yamux implementation.
func TestConformanceAdmission(t *testing.T) {
	for _, protocol := range []string{"projects-host", "projects-reverse"} {
		t.Run(protocol, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			p := paired(t)
			left, right := net.Pipe()
			defer left.Close()
			defer right.Close()
			check(t, left.SetDeadline(time.Now().Add(4*time.Second)))
			id := m.MachineID("home")
			done := make(chan result, 1)
			go func() {
				var s *Session
				var err error
				switch protocol {
				case Protocol:
					s, err = Server(ctx, right, p.server, id)
				case ReverseProtocol:
					s, err = ReverseServer(ctx, right, p.server, id, p.client.Peer().ID)
				}
				done <- result{s, err}
			}()
			conn, err := peertls.Handshake(ctx, left, p.client, protocol, false, func(peer identity.Peer) error {
				if peer.ID != p.server.Peer().ID {
					return m.ErrDenied
				}
				return nil
			})
			check(t, err)
			var version [1]byte
			_, err = io.ReadFull(conn, version[:])
			check(t, err)
			if version[0] != HostProtocol {
				t.Fatal("wrong version")
			}
			digest, err := hex.DecodeString("4ea140588150773ce3aace786aeef7f4049ce100fa649c94fbbddb960f1da942")
			check(t, err)
			if protocol == Protocol {
				_, err = conn.Write(digest)
				check(t, err)
			}
			var ok [1]byte
			_, err = io.ReadFull(conn, ok[:])
			check(t, err)
			if ok[0] != 1 {
				t.Fatal("admission rejected")
			}
			if protocol == ReverseProtocol {
				selector := make([]byte, 32)
				_, err = io.ReadFull(conn, selector)
				check(t, err)
				if !bytes.Equal(selector, digest) {
					t.Fatal("wrong machine selector")
				}
				_, err = conn.Write([]byte{1})
				check(t, err)
			}
			server := <-done
			check(t, server.err)
			defer server.session.Close()
			// Version 0, Data + SYN, stream 1, length 1, payload 'x'.
			_, err = conn.Write([]byte{0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 'x'})
			check(t, err)
			st, err := server.session.AcceptStream(ctx)
			check(t, err)
			defer st.Close()
			_, err = io.ReadFull(st, ok[:])
			check(t, err)
			if ok[0] != 'x' {
				t.Fatal("yamux payload mismatch")
			}
		})
	}
}
