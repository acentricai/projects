package hosts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link/identity"
)

func linksFixture(t *testing.T, dir string) *Links {
	t.Helper()
	s := service(t, dir, Endpoints{Tools: idle})
	l, err := NewLinks(s, "https://projects.example", t.TempDir())
	check(t, err)
	archive := testArchive(t, archiveEntry{"host", []byte("host")}, archiveEntry{"install-host.sh", []byte("script")})
	testRelease(t, l.dir, "v1.2.3", "linux-amd64", archive)
	return l
}

func tokenOf(t *testing.T, link MachineLink) string {
	t.Helper()
	_, s, ok := strings.Cut(link.Command, "Bearer ")
	token, _, end := strings.Cut(s, "'")
	if !ok || !end || !strings.HasPrefix(token, "mh_") {
		t.Fatal("missing installer token")
	}
	return token
}

func TestDeviceLinks(t *testing.T) {
	ctx := t.Context()
	dir := storetest.Dir(t)
	l := linksFixture(t, dir)
	for _, bad := range []string{"http://example.org", "https://h:0", "https://h:70000", "https://user@h", "https://h/other", "https://h?token", "https://h#fragment"} {
		if _, err := NewLinks(l.core, bad, l.dir); err == nil {
			t.Fatal("unsafe installer origin")
		}
	}
	if _, err := l.Issue(ctx, "", "request"); !errors.Is(err, problem.Invalid) {
		t.Fatal("issued without a client")
	}
	first, err := l.Issue(ctx, "one", "request")
	check(t, err)
	retry, err := l.Issue(ctx, "one", "request")
	check(t, err)
	if first != retry || time.Until(first.ExpiresAt) > 10*time.Minute || time.Until(first.ExpiresAt) < 9*time.Minute {
		t.Fatal("wrong expiry or request replay")
	}
	token := tokenOf(t, first)
	digest := sha256.Sum256([]byte(token))
	check(t, l.core.db.Read(ctx, func(tx *store.Tx) error {
		var data []byte
		if err := tx.QueryRow(`SELECT digest FROM install_links WHERE label='one'`).Scan(&data); err != nil {
			return err
		}
		if !bytes.Equal(data, digest[:]) {
			t.Fatal("credential stored instead of a digest")
		}
		return nil
	}))
	l.core.Close()
	check(t, l.core.db.Close())
	l = linksFixture(t, dir)
	check(t, l.core.db.Read(ctx, func(tx *store.Tx) error {
		if links, err := l.Current(tx, "one"); err != nil || len(links) != 1 || links[0] != first {
			t.Fatal("link did not survive restart")
		}
		if links, err := l.Current(tx, "two"); err != nil || len(links) != 0 {
			t.Fatal("exposed a link to another client")
		}
		return nil
	}))
	check(t, l.Cancel(ctx, "two", first.ID))
	for range 2 {
		a, err := l.Authorize(ctx, token)
		check(t, err)
		if a.ID != first.ID || !strings.Contains(l.Script(a, token), "wss://projects.example/machine/connect") {
			t.Fatal("invalid callback")
		}
		_, err = l.Archive(a, "v1.2.3", "linux-amd64")
		check(t, err)
	}
	denied := func(link MachineLink) {
		t.Helper()
		if _, err := l.Authorize(ctx, tokenOf(t, link)); !errors.Is(err, ErrInvitation) {
			t.Fatal("unused link stayed live")
		}
	}
	replaced, err := l.Issue(ctx, "one", "new")
	check(t, err)
	denied(first)
	if _, err = l.Issue(ctx, "one", "request"); !errors.Is(err, problem.NotFound) {
		t.Fatal("stale replay reissued a link")
	}
	check(t, l.Cancel(ctx, "one", first.ID))
	_, err = l.Authorize(ctx, tokenOf(t, replaced))
	check(t, err)
	check(t, l.Cancel(ctx, "one", replaced.ID))
	denied(replaced)
	older, err := l.Issue(ctx, "two", "active")
	check(t, err)
	check(t, l.core.db.Write(ctx, func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE install_links SET expires=0`); return err }))
	denied(older)
}

func TestInvitationConsumption(t *testing.T) {
	ctx := t.Context()
	dir := storetest.Dir(t)
	l := linksFixture(t, dir)
	first, err := l.Issue(ctx, "device", "first")
	check(t, err)
	token := tokenOf(t, first)
	peer, err := identity.PeerFromKey(fixture(t))
	check(t, err)
	reg := Registration{ID: id.Host(peer.MachineID()), PublicKey: peer.PublicKey, Address: l.callback, Mode: "reverse-ws"}
	for _, change := range []func(*Registration){func(r *Registration) { r.Address += "x" }, func(r *Registration) { r.Endpoint = "wss://other" }, func(r *Registration) { r.ID = id.New[id.Host]() }, func(r *Registration) { r.Mode = "websocket" }} {
		bad := reg
		change(&bad)
		if err = l.Complete(ctx, token, bad, false, nil); !errors.Is(err, problem.Invalid) {
			t.Fatal("accepted invalid registration")
		}
	}
	if err = l.Complete(ctx, token, reg, true, nil); !errors.Is(err, problem.NotFound) {
		t.Fatal("accepted unknown update")
	}
	_, err = l.Authorize(ctx, token)
	check(t, err)
	check(t, l.DropClient(ctx, "device"))
	if err = l.Complete(ctx, token, reg, false, nil); !errors.Is(err, ErrInvitation) {
		t.Fatal("device removed after download but allowed registration")
	}
	second, err := l.Issue(ctx, "other", "second")
	check(t, err)
	token = tokenOf(t, second)
	// The first caller consumes the link and waits for authentication. The
	// second must be refused even before the first provisioning completes.
	pending, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	done := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { done <- l.Complete(pending, token, reg, false, nil) })
	}
	if err = <-done; !errors.Is(err, ErrInvitation) {
		t.Fatalf("concurrent consume: %v", err)
	}
	check(t, l.core.db.Read(ctx, func(tx *store.Tx) error {
		ok, err := Registered(tx, reg.ID)
		if ok {
			t.Fatal("unconfirmed Host available to attach")
		}
		return err
	}))
	cancel()
	wg.Wait()
	if err = <-done; !errors.Is(err, problem.Unavailable) {
		t.Fatal("unexpected provisioning outcome", err)
	}
	check(t, l.core.sync())
	if len(l.core.List()) != 0 {
		t.Fatal("failed installation left a Host")
	}
	register(t, l.core, peer.PublicKey, "")
	third, err := l.Issue(ctx, "other", "third")
	check(t, err)
	if err = l.Complete(ctx, tokenOf(t, third), reg, false, nil); !errors.Is(err, problem.Conflict) {
		t.Fatal("accepted duplicate enrollment")
	}
	if _, err = l.Authorize(ctx, tokenOf(t, third)); !errors.Is(err, ErrInvitation) {
		t.Fatal("duplicate did not consume link")
	}
}

func TestInterruptedPersonalInstallation(t *testing.T) {
	dir := storetest.Dir(t)
	s := service(t, dir, Endpoints{Tools: idle})
	complete := register(t, s, fixture(t), "")
	temporary := register(t, s, fixture(t), "")
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE hosts SET installing=? WHERE id=?`, id.New[id.Machine](), temporary)
		return err
	}))
	s.Close()
	check(t, s.db.Close())
	s = service(t, dir, Endpoints{Tools: idle})
	if list := s.List(); len(list) != 1 || list[0].ID != complete {
		t.Fatal("startup did not restrict trust to completed installations")
	}
}
