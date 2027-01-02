package accounts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/runtimes"
)

func TestDownloadBeforeSignIn(t *testing.T) {
	s := managed(t)
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Second)
	defer stop()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	tw := tar.NewWriter(z)
	check(t, tw.WriteHeader(&tar.Header{Name: "cli", Mode: 0755}))
	check(t, tw.Close())
	check(t, z.Close())
	var node, claude atomic.Int32
	started := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/node":
			node.Add(1)
		case "/claude":
			switch claude.Add(1) {
			case 1:
				close(started)
				<-r.Context().Done()
				return
			case 2:
				http.Error(w, "not available", 503)
				return
			}
		default:
			t.Error("unrequested program")
			http.NotFound(w, r)
			return
		}
		w.Write(b.Bytes())
	}))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	p := &programs{t.TempDir(), map[string]runtimes.Program{}}
	for _, name := range []string{"node", "claude", "codex"} {
		a := runtimes.Archive{
			URL: server.URL + "/" + name, Size: int64(b.Len()),
			Checksum: fmt.Sprintf("%x", sha256.Sum256(b.Bytes())),
			Source:   "cli", Target: name,
		}
		p.pins[name] = runtimes.Program{Entry: name, Archives: []runtimes.Archive{a}}
	}
	s.programs = p
	s.auth["claude"] = func(provider.Profile, provider.SignInFlow) (provider.Authenticator, error) {
		if !p.pins["node"].Installed(p.root) || !p.pins["claude"].Installed(p.root) {
			t.Error("profile opened before install")
		}
		return &waitingAuth{closed: make(chan struct{})}, nil
	}
	start := func() { check(t, s.StartLogin(ctx, "browser", "claude", "", "")) }
	login := func(client string) *Login {
		var v *Login
		check(t, s.db.Read(ctx, func(tx *store.Tx) error { var err error; v, _, err = s.Login(tx, client); return err }))
		return v
	}
	wait := func(status string) *Login {
		for {
			change := s.log.Next()
			if v := login("browser"); v != nil && v.Status == status {
				return v
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-change:
			}
		}
	}
	start()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	v := login("browser")
	if v == nil || v.Status != "starting" || v.Downloaded != int64(b.Len()) || v.DownloadSize != 2*v.Downloaded || login("other") != nil {
		t.Fatal("download progress not private or incorrect")
	}
	s.CancelLogin("browser", v.ID)
	if login("browser") != nil {
		t.Fatal("cancelled login retained")
	}
	start()
	if v = wait("failed"); v.Problem != "download_failed" {
		t.Fatal(v.Problem)
	}
	entries, err := os.ReadDir(s.dir)
	check(t, err)
	if len(entries) != 0 {
		t.Fatal("failed download created a profile")
	}
	start()
	v = wait("waiting")
	if v.DownloadSize != 0 || v.Downloaded != 0 || node.Load() != 1 || claude.Load() != 3 {
		t.Fatal("wrong progress or reloaded a complete dependency")
	}
	s.CancelLogin("browser", v.ID)
}

func TestDownloadProblem(t *testing.T) {
	if downloadProblem(&net.DNSError{}) != "download_offline" || downloadProblem(&os.PathError{Err: syscall.ENOSPC}) != "download_space" {
		t.Fatal("missing actionable problem")
	}
}

func TestUpgradeKeepsProviderProfile(t *testing.T) {
	s := managed(t)
	ctx := t.Context()
	a, err := s.beginCreation(ctx, "claude", "Claude")
	check(t, err)
	file := filepath.Join(s.home(a.ID), "session")
	check(t, os.WriteFile(file, []byte("existing conversation"), 0600))
	check(t, s.finishCreation(ctx, a.ID, true, Observation{State: "connected"}))
	s.Close()
	next, err := Open(ctx, s.db, s.log, filepath.Dir(s.dir), "")
	check(t, err)
	defer next.Close()
	check(t, s.db.Read(ctx, func(tx *store.Tx) error {
		signedIn, err := next.Connected(tx)
		if !signedIn {
			t.Error("signed-in account lost")
		}
		return err
	}))
	data, err := os.ReadFile(file)
	check(t, err)
	if string(data) != "existing conversation" {
		t.Fatal("existing session changed")
	}
}
