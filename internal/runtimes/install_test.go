package runtimes

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"golang.org/x/sys/unix"
)

func archive(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	tarball := tar.NewWriter(z)
	h := tar.Header{Name: "package/" + name, Mode: 0755, Size: 3, Typeflag: tar.TypeReg}
	if err := tarball.WriteHeader(&h); err != nil {
		t.Fatal(err)
	}
	if _, err := tarball.Write([]byte("bin")); err != nil {
		t.Fatal(err)
	}
	if err := tarball.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func program(url string, b []byte) Program {
	return Program{Entry: "cli", Archives: []Archive{{URL: url, Size: int64(len(b)), Checksum: fmt.Sprintf("%x", sha256.Sum256(b)), Source: "package/", Target: "."}}}
}

func TestOneDownload(t *testing.T) {
	root := t.TempDir()
	b := archive(t, "cli")
	var calls atomic.Int32
	start, finish := make(chan struct{}), make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			close(start)
		}
		<-finish
		w.Write(b)
	}))
	defer s.Close()
	p := program(s.URL, b)
	result := make(chan error, 2)
	var count int64
	go func() { result <- p.Ensure(t.Context(), root, func(n int64) { count = n }) }()
	<-start
	go func() { result <- p.Ensure(t.Context(), root, nil) }()
	close(finish)
	for range 2 {
		if err := <-result; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 || count != p.Size() {
		t.Fatalf("got %d requests, %d bytes", calls.Load(), count)
	}
	s.Close()
	if err := p.Ensure(t.Context(), root, nil); err != nil {
		t.Fatal("needed network on second run", err)
	}
	data, err := os.ReadFile(filepath.Join(p.Dir(root), p.Entry))
	if err != nil || string(data) != "bin" {
		t.Fatal(string(data), err)
	}
}

func TestNoPartialProgram(t *testing.T) {
	for _, problem := range []string{"checksum", "no space", "cancel", "truncated", "escape", "dependency"} {
		t.Run(problem, func(t *testing.T) {
			root := t.TempDir()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			b := archive(t, "cli")
			if problem == "escape" {
				b = archive(t, "../outside")
			}
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/dependency":
					http.Error(w, "offline", http.StatusServiceUnavailable)
				case problem == "truncated":
					w.Header().Set("Content-Length", fmt.Sprint(len(b)))
					w.Write(b[:len(b)/2])
				default:
					w.Write(b)
				}
			}))
			defer s.Close()
			p := program(s.URL, b)
			switch problem {
			case "checksum":
				p.Archives[0].Checksum = strings.Repeat("0", 64)
			case "no space":
				p.Archives[0].Size = math.MaxInt64
			case "dependency":
				a := p.Archives[0]
				a.URL += "/dependency"
				a.Target = "node_modules/dep"
				p.Archives = append(p.Archives, a)
			}
			err := p.Ensure(ctx, root, func(int64) {
				if problem == "cancel" {
					cancel()
				}
			})
			if err == nil {
				t.Fatal("unexpected success")
			}
			if problem == "no space" && !errors.Is(err, unix.ENOSPC) {
				t.Fatal(err)
			}
			if problem == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			for _, path := range []string{p.Dir(root), p.Dir(root) + ".partial", filepath.Join(root, "outside")} {
				if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("%s left behind", path)
				}
			}
		})
	}
}
