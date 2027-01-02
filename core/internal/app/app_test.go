package app

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Two pull requests can take the same number without a conflict in Git.
func TestDataNumber(t *testing.T) {
	if _, err := Data(); err != nil {
		t.Fatal(err)
	}
}

func TestListen(t *testing.T) {
	dir, err := os.MkdirTemp("", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "s")
	for range 2 { // The second time replaces a socket that was left behind.
		ln, err := listen(path, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal(info, err)
		}
		_ = ln
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := listen(file, 0600); err == nil {
		t.Fatal("replaced a file")
	}
}

// Catches a wiring mistake without starting a process.
func TestRun(t *testing.T) {
	dir, err := os.MkdirTemp("", "app")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	socket := filepath.Join(dir, operatorSocket)
	go func() {
		done <- Run(ctx, Config{State: dir, Browsers: Browsers{Listen: "127.0.0.1:0", Origin: "http://localhost:5191"}})
	}()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(socket); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatal(err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("not ready")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
