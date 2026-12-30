package identity_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func expect(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

// An application-provided transactional store, independent of the filesystem.
type memoryStore struct {
	mu                 sync.Mutex
	data               []byte
	loadErr, commitErr error
}

func (s *memoryStore) Load(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.data), s.loadErr
}

func (s *memoryStore) Update(ctx context.Context, change func([]byte) ([]byte, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, err := change(bytes.Clone(s.data))
	if err != nil {
		return err
	}
	if s.commitErr != nil {
		return s.commitErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if data != nil {
		s.data = bytes.Clone(data)
	}
	return nil
}

func newIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.OpenWithStore(t.Context(), new(memoryStore))
	check(t, err)
	return id
}

func TestPeer(t *testing.T) {
	i := newIdentity(t)
	peer := i.Peer()
	check(t, peer.Validate())
	msg := []byte("test message")
	sig, err := i.Sign(rand.Reader, msg, crypto.Hash(0))
	check(t, err)
	if !ed25519.Verify(peer.PublicKey, msg, sig) || ed25519.Verify(newIdentity(t).Peer().PublicKey, msg, sig) {
		t.Fatal("signature did not identify its signer")
	}
	data, err := json.Marshal(peer)
	check(t, err)
	var received identity.Peer
	check(t, json.Unmarshal(data, &received))
	check(t, received.Validate())
	peer.PublicKey[0] ^= 1
	expect(t, peer.Validate(), m.ErrInvalid)
	check(t, i.Peer().Validate())
	check(t, received.Validate())
	i.Public().(ed25519.PublicKey)[0] ^= 1
	check(t, i.Peer().Validate())
	if got := fmt.Sprintf("%#v", *i); got != string(received.ID) {
		t.Fatal("unexpected identity debug output")
	}
	encoded, err := json.Marshal(i)
	check(t, err)
	if string(encoded) != "{}" {
		t.Fatal("private fields serialized")
	}
}

func TestTrust(t *testing.T) {
	dir := t.TempDir()
	db := new(memoryStore)
	for name, open := range map[string]func() (*identity.Identity, error){
		"application": func() (*identity.Identity, error) { return identity.OpenWithStore(t.Context(), db) },
		"filesystem":  func() (*identity.Identity, error) { return identity.Open(dir) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			local, err := open()
			check(t, err)
			peer := newIdentity(t)
			a, b := peer.Peer(), newIdentity(t).Peer()
			expect(t, local.AuthorizeClient(ctx, a.PublicKey), m.ErrDenied)
			expect(t, local.VerifyMachine(ctx, "home", a.PublicKey), m.ErrDenied)
			check(t, local.TrustClient(ctx, a, "first"))
			check(t, local.TrustClient(ctx, b, "second"))
			expect(t, peer.AuthorizeClient(ctx, local.Peer().PublicKey), m.ErrDenied)
			expect(t, local.VerifyMachine(ctx, "home", a.PublicKey), m.ErrDenied)
			check(t, local.TrustMachine(ctx, "home", a, "machine"))
			check(t, local.TrustMachine(ctx, "work", b, "other"))
			expect(t, local.TrustMachine(ctx, "home", b, "replace"), m.ErrConflict)
			expect(t, local.VerifyMachine(ctx, "work", a.PublicKey), m.ErrDenied)
			check(t, local.VerifyMachine(ctx, "home", a.PublicKey))
			clients, err := local.TrustedClients(ctx)
			check(t, err)
			if len(clients) != 2 || clients[0].Peer.ID >= clients[1].Peer.ID {
				t.Fatal("expected sorted clients")
			}
			idx := slices.IndexFunc(clients, func(c identity.TrustedPeer) bool { return c.Peer.ID == a.ID })
			if idx < 0 || clients[idx].TrustedAt.IsZero() {
				t.Fatal("missing grant")
			}
			clients[idx].Peer.PublicKey[0] ^= 1
			check(t, local.TrustClient(ctx, a, "renamed"))
			reopened, err := open()
			check(t, err)
			if reopened.Peer().ID != local.Peer().ID {
				t.Fatal("changed identity")
			}
			after, err := reopened.TrustedClients(ctx)
			check(t, err)
			if len(after) != 2 || after[idx].Label != "renamed" || !after[idx].TrustedAt.Equal(clients[idx].TrustedAt) {
				t.Fatal("re-enrollment changed trust time")
			}
			machines, err := reopened.TrustedMachines(ctx)
			check(t, err)
			if len(machines) != 2 || machines[0].ID != "home" || machines[1].ID != "work" {
				t.Fatal("missing machine pins")
			}
			check(t, reopened.AuthorizeClient(ctx, a.PublicKey))
			check(t, reopened.RevokeClient(ctx, a.ID))
			check(t, reopened.RevokeClient(ctx, a.ID))
			expect(t, local.AuthorizeClient(ctx, a.PublicKey), m.ErrDenied)
			check(t, local.AuthorizeClient(ctx, b.PublicKey))
			check(t, local.VerifyMachine(ctx, "home", a.PublicKey))
			check(t, local.RevokeMachine(ctx, "home"))
			expect(t, reopened.VerifyMachine(ctx, "home", a.PublicKey), m.ErrDenied)
			check(t, local.TrustMachine(ctx, "home", b, "replacement"))
			check(t, reopened.VerifyMachine(ctx, "home", b.PublicKey))
			check(t, reopened.VerifyMachine(ctx, "work", b.PublicKey))
		})
	}
}

func TestInvalidTrustAndStoreFailures(t *testing.T) {
	ctx := t.Context()
	store := new(memoryStore)
	i, err := identity.OpenWithStore(ctx, store)
	check(t, err)
	a, b := newIdentity(t).Peer(), newIdentity(t).Peer()
	check(t, i.TrustClient(ctx, a, "client"))
	for _, invalid := range []identity.Peer{{}, {ID: a.ID, PublicKey: b.PublicKey}, {ID: a.ID, PublicKey: a.PublicKey[:2]}} {
		expect(t, i.TrustClient(ctx, invalid, ""), m.ErrInvalid)
		expect(t, i.TrustMachine(ctx, "home", invalid, ""), m.ErrInvalid)
	}
	expect(t, i.TrustMachine(ctx, "", a, ""), m.ErrInvalid)
	expect(t, i.RevokeClient(ctx, "bad"), m.ErrInvalid)
	expect(t, i.RevokeMachine(ctx, ""), m.ErrInvalid)
	expect(t, i.AuthorizeClient(ctx, nil), m.ErrDenied)
	check(t, i.AuthorizeClient(ctx, a.PublicKey))
	expect(t, i.AuthorizeClient(ctx, b.PublicKey), m.ErrDenied)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	expect(t, i.RevokeClient(canceled, a.ID), context.Canceled)
	expect(t, i.AuthorizeClient(canceled, a.PublicKey), context.Canceled)
	failure := errors.New("storage failed")
	store.commitErr = failure
	expect(t, i.TrustClient(ctx, b, ""), failure)
	expect(t, i.AuthorizeClient(ctx, b.PublicKey), m.ErrDenied)
	store.loadErr = failure
	expect(t, i.AuthorizeClient(ctx, a.PublicKey), failure)
	store.loadErr, store.commitErr = nil, nil
	store.data = []byte("invalid private data")
	expect(t, i.AuthorizeClient(ctx, a.PublicKey), m.ErrInvalid)
	_, err = identity.OpenWithStore(ctx, store)
	expect(t, err, m.ErrInvalid)
	if string(store.data) != "invalid private data" {
		t.Fatal("corrupt data overwritten")
	}
	store.data = nil
	_, err = identity.OpenWithStore(ctx, store)
	check(t, err)
	expect(t, i.TrustClient(ctx, b, ""), m.ErrConflict)
	expect(t, i.AuthorizeClient(ctx, a.PublicKey), m.ErrConflict)
}

func TestConcurrentWriters(t *testing.T) {
	dir := t.TempDir()
	const count = 12
	var wg sync.WaitGroup
	var owners [count]identity.PeerID
	for j := range owners {
		peer := newIdentity(t).Peer()
		wg.Go(func() {
			id, err := identity.Open(dir)
			if err != nil {
				t.Error(err)
				return
			}
			owners[j] = id.Peer().ID
			if err := id.TrustClient(t.Context(), peer, "client"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	i, err := identity.Open(dir)
	check(t, err)
	for _, owner := range owners {
		if owner != i.Peer().ID {
			t.Fatal("different owners")
		}
	}
	list, err := i.TrustedClients(t.Context())
	check(t, err)
	if len(list) != count {
		t.Fatalf("lost updates: %d clients", len(list))
	}
}

func TestDamagedRecord(t *testing.T) {
	ctx := t.Context()
	store := new(memoryStore)
	local, err := identity.OpenWithStore(ctx, store)
	check(t, err)
	peer := newIdentity(t).Peer()
	check(t, local.TrustClient(ctx, peer, "client"))
	check(t, local.TrustMachine(ctx, "home", peer, "machine"))
	original := bytes.Clone(store.data)
	for _, field := range []string{"Seed", "Clients", "Machines"} {
		t.Run(field, func(t *testing.T) {
			var record map[string]json.RawMessage
			check(t, json.Unmarshal(original, &record))
			if field == "Seed" {
				var seed []byte
				check(t, json.Unmarshal(record[field], &seed))
				seed[0] ^= 1
				record[field], err = json.Marshal(seed)
			} else {
				var peers map[string]identity.TrustedPeer
				check(t, json.Unmarshal(record[field], &peers))
				for _, p := range peers {
					p.Peer.PublicKey[0] ^= 1
				}
				record[field], err = json.Marshal(peers)
			}
			check(t, err)
			store.data, err = json.Marshal(record)
			check(t, err)
			_, err = identity.OpenWithStore(ctx, store)
			expect(t, err, m.ErrInvalid)
			if local.AuthorizeClient(ctx, peer.PublicKey) == nil {
				t.Fatal("accepted a damaged trust record")
			}
		})
	}
}

func TestGrantRecordUpgrade(t *testing.T) {
	ctx := t.Context()
	store := new(memoryStore)
	id, err := identity.OpenWithStore(ctx, store)
	check(t, err)
	peer := newIdentity(t).Peer()
	check(t, id.TrustClient(ctx, peer, "existing"))
	for _, deadline := range []time.Time{{}, time.Now().Add(-time.Hour)} {
		expect(t, id.TrustClientUntil(ctx, peer, "bad", deadline), m.ErrInvalid)
	}
	grant, err := id.ClientGrant(ctx, peer.PublicKey)
	check(t, err)
	if !grant.ExpiresAt.IsZero() || grant.Label != "existing" {
		t.Fatal("invalid update changed grant")
	}
	deadline := time.Now().Add(time.Hour)
	check(t, id.TrustClientUntil(ctx, peer, "temporary", deadline))
	data, err := store.Load(ctx)
	check(t, err)
	var record struct{ Version int }
	check(t, json.Unmarshal(data, &record))
	if record.Version != 2 {
		t.Fatal("older daemon could misread expiring grant")
	}
	reopened, err := identity.OpenWithStore(ctx, store)
	check(t, err)
	grant, err = reopened.ClientGrant(ctx, peer.PublicKey)
	check(t, err)
	if !grant.ExpiresAt.Equal(deadline) {
		t.Fatal(grant)
	}
	check(t, id.RevokeClient(ctx, peer.ID))
	expect(t, reopened.AuthorizeClient(ctx, peer.PublicKey), m.ErrDenied)
}
