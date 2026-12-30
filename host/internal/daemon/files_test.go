//go:build darwin || linux

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func readFileAt(t *testing.T, d m.Files, path string, offset int64) string {
	t.Helper()
	r, err := d.OpenFile(t.Context(), path, offset)
	check(t, err)
	b, err := io.ReadAll(r)
	check(t, r.Close())
	check(t, err)
	return string(b)
}

func TestFilesLifecycle(t *testing.T) {
	ctx := t.Context()
	d := testDaemon(t, t.TempDir())
	home := t.TempDir()
	t.Setenv("HOME", home)
	info, err := d.Stat(ctx, "~")
	check(t, err)
	if !info.IsDir() || info.Name != filepath.Base(home) {
		t.Fatalf("home: %+v", info)
	}
	check(t, d.Mkdir(ctx, "~/work"))
	dir := home + "/work"
	path := dir + "/a ☃.bin"
	const data = "\x00\xff\nhello ☃"
	check(t, put(ctx, d, path, strings.NewReader(data)))
	for _, offset := range []int64{0, 2, int64(len(data)), 1 << 33} {
		want := data[min(offset, int64(len(data))):]
		if got := readFileAt(t, d, "~/work/a ☃.bin", offset); got != want {
			t.Fatalf("offset %d: %q, want %q", offset, got, want)
		}
	}
	info, err = d.Stat(ctx, path)
	check(t, err)
	// New files and directories get what the umask leaves, like those any
	// other program of this user makes.
	mask := syscall.Umask(0)
	syscall.Umask(mask)
	if info.Mode.Perm() != fs.FileMode(0666&^mask) || info.Size != int64(len(data)) || !info.Mode.IsRegular() {
		t.Fatalf("new file: %+v", info)
	}
	if made, err := d.Stat(ctx, dir); err != nil || made.Mode.Perm() != fs.FileMode(0777&^mask) {
		t.Fatalf("new directory: %+v %v", made, err)
	}
	// A write replaces the content of the same file, so its permissions
	// and its other names stay.
	check(t, os.Chmod(path, 0750))
	check(t, os.Link(path, dir+"/other-name"))
	written, err := d.WriteFile(ctx, path, strings.NewReader("ok"), m.WriteOptions{})
	check(t, err)
	info, err = d.Stat(ctx, path)
	check(t, err)
	if info.Mode.Perm() != 0750 || readFileAt(t, d, path, 0) != "ok" || readFileAt(t, d, dir+"/other-name", 0) != "ok" {
		t.Fatalf("overwrite did not preserve permissions or truncate: %+v", info)
	}
	if written != info {
		t.Fatalf("write reported %+v, stat %+v", written, info)
	}
	check(t, os.Remove(dir+"/other-name"))
	check(t, d.Rename(ctx, path, "~/work/new"))
	check(t, put(ctx, d, dir+"/new", strings.NewReader("")))
	if got := readFileAt(t, d, dir+"/new", 0); got != "" {
		t.Fatalf("expected empty file, got %q", got)
	}
	check(t, d.Remove(ctx, dir+"/new"))
	items, err := d.ReadDir(ctx, dir)
	check(t, err)
	if items == nil || len(items) != 0 {
		t.Fatalf("expected empty listing, got %#v", items)
	}
	check(t, d.Remove(ctx, dir))
}

func TestFilesSymlinks(t *testing.T) {
	ctx := t.Context()
	d := testDaemon(t, t.TempDir())
	dir := t.TempDir()
	check(t, os.MkdirAll(dir+"/nested/child", 0700))
	check(t, os.Symlink("nested/child", dir+"/link"))
	check(t, os.Symlink("missing", dir+"/broken"))
	check(t, os.Symlink("nested/file", dir+"/alias"))
	check(t, put(ctx, d, dir+"/link/../file", strings.NewReader("first")))
	if got := readFileAt(t, d, dir+"/alias", 0); got != "first" {
		t.Fatalf("read through link: %q", got)
	}
	check(t, put(ctx, d, dir+"/alias", strings.NewReader("second")))
	items, err := d.ReadDir(ctx, dir)
	check(t, err)
	names := []string{"alias", "broken", "link", "nested"}
	targets := []string{"nested/file", "missing", "nested/child", ""}
	if len(items) != len(names) {
		t.Fatalf("listing: %+v", items)
	}
	for i, name := range names {
		path := dir + "/" + name
		info, err := d.Stat(ctx, path)
		check(t, err)
		native, err := os.Lstat(path)
		check(t, err)
		if info != items[i] || info.Name != name || info.Mode != native.Mode() ||
			info.Size != native.Size() || !info.ModTime.Equal(native.ModTime()) ||
			info.LinkTarget != targets[i] || info.IsSymlink() != (targets[i] != "") {
			t.Fatalf("metadata for %s: stat %+v, listing %+v", name, info, items[i])
		}
	}
	check(t, d.Rename(ctx, dir+"/alias", dir+"/broken"))
	check(t, d.Remove(ctx, dir+"/broken"))
	if got := readFileAt(t, d, dir+"/nested/file", 0); got != "second" {
		t.Fatalf("unexpected target content: %q", got)
	}
}

func TestFilesStreamBetweenDaemons(t *testing.T) {
	ctx := t.Context()
	a, b := testDaemon(t, t.TempDir()), testDaemon(t, t.TempDir())
	src, dst := t.TempDir()+"/src", t.TempDir()+"/dst"
	const size = 9<<20 + 37
	want := sha256.New()
	data := io.LimitReader(rand.New(rand.NewSource(1)), size)
	check(t, put(ctx, a, src, io.TeeReader(data, want)))
	r, err := a.OpenFile(ctx, src, 0)
	check(t, err)
	check(t, put(ctx, b, dst, r))
	check(t, r.Close()) // WriteFile leaves its source open.
	r, err = b.OpenFile(ctx, dst, 0)
	check(t, err)
	got := sha256.New()
	n, err := io.Copy(got, r)
	check(t, r.Close())
	check(t, err)
	if n != size || !bytes.Equal(got.Sum(nil), want.Sum(nil)) {
		t.Fatalf("stream corrupted, received %d bytes", n)
	}
}

type readFunc func([]byte) (int, error)

func (f readFunc) Read(p []byte) (int, error) { return f(p) }

func TestFilesInterruptedStreams(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	path := t.TempDir() + "/data"
	failure := errors.New("source failed")
	src := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(failure))
	// A source that fails creates nothing and changes nothing.
	err := put(t.Context(), d, path, src)
	if _, statErr := os.Stat(path); !errors.Is(err, failure) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("source failure: %v, %v", err, statErr)
	}
	check(t, put(t.Context(), d, path, strings.NewReader("partial")))
	src = io.MultiReader(strings.NewReader("more"), iotest.ErrReader(failure))
	if err := put(t.Context(), d, path, src); !errors.Is(err, failure) || readFileAt(t, d, path, 0) != "partial" {
		t.Fatalf("source failure changed the file: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r, err := d.OpenFile(ctx, path, 0)
	check(t, err)
	_, err = r.Read(make([]byte, 1))
	check(t, err)
	cancel()
	if _, err := io.ReadAll(r); !errors.Is(err, context.Canceled) {
		t.Fatalf("read: %v", err)
	}
	check(t, r.Close())

	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	src = io.MultiReader(strings.NewReader("before"), readFunc(func(p []byte) (int, error) {
		stop()
		return copy(p, "after"), io.EOF
	}))
	err = put(ctx, d, path, src)
	if !errors.Is(err, context.Canceled) || readFileAt(t, d, path, 0) != "partial" {
		t.Fatalf("canceled write: %v", err)
	}
	// Nothing received on the way is left in the state directory.
	if left, _ := filepath.Glob(filepath.Dir(d.root) + "/write-*"); len(left) != 0 {
		t.Fatal("staged content left behind", left)
	}
}

// A conditional write replaces only the content its caller last saw.
func TestWriteUnchanged(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	dir := t.TempDir()
	path := dir + "/file"
	seen, err := d.WriteFile(ctx, path, strings.NewReader("one"), m.WriteOptions{})
	check(t, err)
	if stat, err := d.Stat(ctx, path); err != nil || stat != seen {
		t.Fatalf("write reported %+v, stat %+v %v", seen, stat, err)
	}
	// Our own saves chain: each result is the condition of the next.
	seen, err = d.WriteFile(ctx, path, strings.NewReader("two"), m.WriteOptions{Unchanged: &seen})
	check(t, err)

	// Someone else changes the file. The size differs even if the clock
	// did not move.
	check(t, os.WriteFile(path, []byte("theirs"), 0600))
	_, err = d.WriteFile(ctx, path, strings.NewReader("mine"), m.WriteOptions{Unchanged: &seen})
	if !errors.Is(err, m.ErrConflict) || readFileAt(t, d, path, 0) != "theirs" {
		t.Fatalf("overwrote a changed file: %v", err)
	}
	// Same size, later time.
	seen, err = d.Stat(ctx, path)
	check(t, err)
	check(t, os.Chtimes(path, time.Time{}, seen.ModTime.Add(time.Second)))
	_, err = d.WriteFile(ctx, path, strings.NewReader("mine"), m.WriteOptions{Unchanged: &seen})
	if !errors.Is(err, m.ErrConflict) || readFileAt(t, d, path, 0) != "theirs" {
		t.Fatalf("overwrote a touched file: %v", err)
	}
	// A change that lands while the new content is still arriving.
	seen, err = d.Stat(ctx, path)
	check(t, err)
	racing := io.MultiReader(strings.NewReader("mine"), readFunc(func([]byte) (int, error) {
		check(t, os.WriteFile(path, []byte("late edit"), 0600))
		return 0, io.EOF
	}))
	_, err = d.WriteFile(ctx, path, racing, m.WriteOptions{Unchanged: &seen})
	if !errors.Is(err, m.ErrConflict) || readFileAt(t, d, path, 0) != "late edit" {
		t.Fatalf("overwrote an edit made during the write: %v", err)
	}
	// A file that is gone has changed, and the write must not bring it back.
	check(t, os.Remove(path))
	_, err = d.WriteFile(ctx, path, strings.NewReader("mine"), m.WriteOptions{Unchanged: &seen})
	if _, statErr := os.Stat(path); !errors.Is(err, m.ErrConflict) || !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("recreated a removed file: %v, %v", err, statErr)
	}
	// Through a link, the condition and the result describe the target.
	target, err := d.WriteFile(ctx, dir+"/target", strings.NewReader("t"), m.WriteOptions{})
	check(t, err)
	check(t, os.Symlink("target", dir+"/link"))
	linked, err := d.WriteFile(ctx, dir+"/link", strings.NewReader("through"), m.WriteOptions{Unchanged: &target})
	check(t, err)
	if linked.Name != "link" || linked.IsSymlink() || linked.Size != 7 || readFileAt(t, d, dir+"/target", 0) != "through" {
		t.Fatalf("write through a link: %+v", linked)
	}
}

func TestFilesInvalidOperations(t *testing.T) {
	d := testDaemon(t, t.TempDir())
	ctx := t.Context()
	dir := t.TempDir()
	path := dir + "/data"
	check(t, os.WriteFile(path, []byte("original"), 0600))
	expect := func(err error, kinds ...error) {
		t.Helper()
		for _, kind := range kinds {
			if !errors.Is(err, kind) {
				t.Fatalf("got %v, want %v", err, kind)
			}
		}
	}
	for _, bad := range []string{"", "relative", "~user/a", path + "\x00"} {
		_, err := d.Stat(ctx, bad)
		expect(err, m.ErrInvalid)
		expect(d.Rename(ctx, path, bad), m.ErrInvalid)
		expect(d.Rename(ctx, bad, path), m.ErrInvalid)
	}
	_, err := d.OpenFile(ctx, path, -1)
	expect(err, m.ErrInvalid)
	expect(put(ctx, d, path, nil), m.ErrInvalid)
	expect(d.Mkdir(ctx, dir), m.ErrConflict, fs.ErrExist)
	expect(d.Mkdir(ctx, dir+"/missing/sub"), m.ErrNotFound, fs.ErrNotExist)
	expect(d.Remove(ctx, dir), m.ErrConflict)
	expect(d.Remove(ctx, dir+"/missing"), m.ErrNotFound)
	_, err = d.ReadDir(ctx, path)
	expect(err, m.ErrInvalid)
	fifo := dir + "/fifo"
	check(t, syscall.Mkfifo(fifo, 0600))
	_, err = d.ReadDir(ctx, fifo)
	expect(err, m.ErrInvalid)
	for _, special := range []string{dir, fifo} {
		_, err = d.OpenFile(ctx, special, 0)
		expect(err, m.ErrInvalid)
		expect(put(ctx, d, special, strings.NewReader("x")), m.ErrInvalid)
	}
	if os.Geteuid() != 0 {
		check(t, os.Chmod(path, 0400))
		expect(put(ctx, d, path, strings.NewReader("x")), m.ErrDenied, fs.ErrPermission)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = d.OpenFile(canceled, path, 0)
	expect(err, context.Canceled)
	expect(put(canceled, d, path, strings.NewReader("x")), context.Canceled)
	expect(d.Mkdir(canceled, dir+"/new"), context.Canceled)
	expect(d.Rename(canceled, path, dir+"/new"), context.Canceled)
	expect(d.Remove(canceled, path), context.Canceled)
	if got := readFileAt(t, d, path, 0); got != "original" {
		t.Fatalf("file changed after rejected operations: %q", got)
	}
}
