//go:build darwin || linux

package identity_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

func TestPrivateFiles(t *testing.T) {
	dir := t.TempDir()
	local, err := identity.Open(dir)
	check(t, err)
	peer := newIdentity(t).Peer()
	check(t, local.TrustClient(t.Context(), peer, "client"))
	private := filepath.Join(dir, "identity")
	record := filepath.Join(private, "record.json")
	for path, mode := range map[string]os.FileMode{private: 0700, record: 0600, filepath.Join(private, "lock"): 0600} {
		fi, err := os.Stat(path)
		check(t, err)
		if fi.Mode().Perm() != mode {
			t.Fatalf("mode %v, want %v", fi.Mode().Perm(), mode)
		}
	}
	check(t, os.Chmod(record, 0644))
	_, err = identity.Open(dir)
	expect(t, err, m.ErrDenied)
	expect(t, local.AuthorizeClient(t.Context(), peer.PublicKey), m.ErrDenied)
	check(t, os.Chmod(record, 0600))
	check(t, os.Chmod(private, 0755))
	_, err = identity.Open(dir)
	expect(t, err, m.ErrDenied)
	check(t, os.Chmod(private, 0700))
	backup := record + ".old"
	check(t, os.Rename(record, backup))
	check(t, os.Symlink(backup, record))
	if _, err := identity.Open(dir); err == nil {
		t.Fatal("followed symlink to key material")
	}
	check(t, os.Remove(record))
	for _, bad := range [][]byte{{}, []byte("{"), []byte(`{"Version":2}`)} {
		check(t, os.WriteFile(record, bad, 0600))
		_, err = identity.Open(dir)
		expect(t, err, m.ErrInvalid)
		checkData, err := os.ReadFile(record)
		check(t, err)
		if !bytes.Equal(checkData, bad) {
			t.Fatal("invalid record was replaced")
		}
	}
}

func TestWriterCancellation(t *testing.T) {
	dir := t.TempDir()
	local, err := identity.Open(dir)
	check(t, err)
	peer := newIdentity(t).Peer()
	lock, err := os.OpenFile(filepath.Join(dir, "identity", "lock"), os.O_RDWR, 0)
	check(t, err)
	defer lock.Close()
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	expect(t, local.TrustClient(ctx, peer, ""), context.DeadlineExceeded)
	check(t, syscall.Flock(int(lock.Fd()), syscall.LOCK_UN))
	expect(t, local.AuthorizeClient(t.Context(), peer.PublicKey), m.ErrDenied)
	check(t, local.TrustClient(t.Context(), peer, ""))
	check(t, local.AuthorizeClient(t.Context(), peer.PublicKey))
}
