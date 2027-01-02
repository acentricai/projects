// Package runtimes installs a version's provider programs. A Program is trusted
// release data. Downloads and extracted files are never used as instructions.
package runtimes

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// Program installs all of its archives as one unit. Entry is its executable,
// relative to the installed directory. No install scripts or package manager.
type Program struct {
	Entry    string    `json:"entry"`
	Archives []Archive `json:"archives"`
}

// Archive is a .tar.gz. Source names a file, or ends in / for a whole tree.
type Archive struct {
	URL      string `json:"url"`
	Size     int64  `json:"size"`
	Checksum string `json:"checksum"` // SHA-256 or SHA-512, in hex
	Source   string `json:"source"`
	Target   string `json:"target"`
}

// Validate checks that Ensure has all it needs, before anything is loaded.
func (p Program) Validate() error {
	if !fs.ValidPath(p.Entry) || p.Entry == "." || len(p.Archives) == 0 {
		return errors.New("a program needs an entry and an archive")
	}
	for _, a := range p.Archives {
		sum, err := hex.DecodeString(a.Checksum)
		u, uerr := url.Parse(a.URL)
		switch {
		case err != nil || len(sum) != sha256.Size && len(sum) != sha512.Size:
			return fmt.Errorf("the checksum of %q is neither SHA-256 nor SHA-512", a.URL)
		case uerr != nil || u.Host == "" || u.Scheme != "https" && (u.Scheme != "http" || u.Hostname() != "127.0.0.1"): // HTTP is for tests.
			return fmt.Errorf("%q is no address to load a program from", a.URL)
		case a.Size <= 0:
			return fmt.Errorf("the size of %q is missing", a.URL)
		case !fs.ValidPath(strings.TrimSuffix(a.Source, "/")) || !fs.ValidPath(a.Target):
			return fmt.Errorf("%q has no valid source and target", a.URL)
		}
	}
	return nil
}

func (p Program) Size() int64 {
	var size int64
	for _, a := range p.Archives {
		size += a.Size
	}
	return size
}

// Dir is the same across releases as long as the program hasn't changed.
func (p Program) Dir(root string) string {
	data, _ := json.Marshal(p)
	return filepath.Join(root, fmt.Sprintf("%x", sha256.Sum256(data)))
}

// Installed checks for the executable published by Ensure, without network I/O.
func (p Program) Installed(root string) bool { return p.check(p.Dir(root)) == nil }

func (p Program) check(dir string) error {
	if !fs.ValidPath(p.Entry) {
		return fs.ErrInvalid
	}
	info, err := os.Stat(filepath.Join(dir, p.Entry))
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&0111 == 0 {
		return fmt.Errorf("%s is not executable", p.Entry)
	}
	return nil
}

// Ensure installs p under root, unless already present. progress, if supplied,
// receives the cumulative number of downloaded bytes. Callers may cancel.
func (p Program) Ensure(ctx context.Context, root string, progress func(int64)) error {
	dir := p.Dir(root)
	if err := p.check(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	// The launcher and Core may race, even across versions and processes.
	lock, err := os.OpenFile(dir+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if !errors.Is(err, unix.EWOULDBLOCK) {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	if err != nil {
		return err
	}
	if err = p.check(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Under the lock, any previous staging area was left by a crash.
	stage := dir + ".partial"
	if err = os.RemoveAll(stage); err != nil {
		return err
	}
	var disk unix.Statfs_t
	if err = unix.Statfs(root, &disk); err != nil {
		return err
	}
	if p.Size() > int64(disk.Bavail)*int64(disk.Bsize) {
		return unix.ENOSPC
	}
	if err = os.Mkdir(stage, 0700); err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	out, err := os.OpenRoot(stage)
	if err != nil {
		return err
	}
	defer out.Close()
	var done int64
	for _, a := range p.Archives {
		if err := a.install(ctx, out, func(n int) {
			done += int64(n)
			if progress != nil {
				progress(done)
			}
		}); err != nil {
			return err
		}
	}
	if err = p.check(stage); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	return os.Rename(stage, dir)
}

func (a Archive) install(ctx context.Context, out *os.Root, progress func(int)) error {
	var h hash.Hash
	switch len(a.Checksum) {
	case sha256.Size * 2:
		h = sha256.New()
	case sha512.Size * 2:
		h = sha512.New()
	default:
		return errors.New("missing or invalid program checksum")
	}
	f, err := os.CreateTemp(out.Name(), ".download-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := (&http.Client{Timeout: 15 * time.Minute}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("program download: %s", resp.Status)
	}
	if a.Size <= 0 || (resp.ContentLength >= 0 && resp.ContentLength != a.Size) {
		return errors.New("wrong program download size")
	}
	n, err := io.Copy(io.MultiWriter(f, h, counter(progress)), io.LimitReader(resp.Body, a.Size+1))
	if err != nil {
		return err
	}
	if n != a.Size || hex.EncodeToString(h.Sum(nil)) != a.Checksum {
		return errors.New("program download failed verification")
	}
	if _, err = f.Seek(0, 0); err != nil {
		return err
	}
	return a.unpack(ctx, out, f)
}

type counter func(int)

func (c counter) Write(b []byte) (int, error) { c(len(b)); return len(b), nil }

func (a Archive) unpack(ctx context.Context, out *os.Root, src io.Reader) error {
	z, err := gzip.NewReader(src)
	if err != nil {
		return err
	}
	defer z.Close()
	tr := tar.NewReader(z)
	found := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			continue
		}
		name := a.Target
		if strings.HasSuffix(a.Source, "/") {
			rel, ok := strings.CutPrefix(h.Name, a.Source)
			if !ok {
				continue
			}
			if !fs.ValidPath(rel) {
				return fs.ErrInvalid
			}
			name = filepath.Join(name, rel)
		} else if h.Name != a.Source {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return fmt.Errorf("unexpected archive entry: %q", h.Name)
		}
		if err := out.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return err
		}
		f, err := out.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644|fs.FileMode(h.Mode)&0111)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, tr)
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		found = true
	}
	if !found {
		return fmt.Errorf("missing archive entry: %q", a.Source)
	}
	return nil
}
