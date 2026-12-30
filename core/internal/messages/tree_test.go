package messages

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

func archive(t *testing.T, headers ...tar.Header) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, h := range headers {
		check(t, w.WriteHeader(&h))
		_, err := w.Write(make([]byte, h.Size))
		check(t, err)
	}
	check(t, w.Close())
	return b.Bytes()
}

func TestTreeInvalidArchive(t *testing.T) {
	m := &disk{Machine: new(linktest.Machine), root: t.TempDir()}
	good := tar.Header{Name: "ok", Mode: 0600, Size: 3}
	valid := archive(t, good)
	for name, input := range map[string][]byte{
		"empty":            nil,
		"no footer":        valid[:len(valid)-1024],
		"short file":       valid[:514],
		"extra content":    append(bytes.Clone(valid), 1),
		"nested traversal": archive(t, good, tar.Header{Name: "a/../../bad"}),
		"absolute":         archive(t, good, tar.Header{Name: m.root + "/escape"}),
		"backslash":        archive(t, good, tar.Header{Name: `a\b`}),
		"long name":        archive(t, good, tar.Header{Name: strings.Repeat("a/", 2100) + "b"}),
		"link":             archive(t, good, tar.Header{Name: "sub", Typeflag: tar.TypeSymlink, Linkname: "../../"}),
		"hardlink":         archive(t, good, tar.Header{Name: "sub", Typeflag: tar.TypeLink, Linkname: "ok"}),
		"duplicate":        archive(t, good, good),
		"file as parent":   archive(t, good, tar.Header{Name: "ok/sub"}),
		"fifo":             archive(t, good, tar.Header{Name: "pipe", Typeflag: tar.TypeFifo}),
	} {
		t.Run(name, func(t *testing.T) {
			if err := importTree(t.Context(), m, "~/new", bytes.NewReader(input)); err == nil {
				t.Fatal("bad archive accepted")
			}
			if left, err := os.ReadDir(m.root); err != nil || len(left) != 0 {
				t.Fatal("something was left behind", left, err)
			}
		})
	}
}

func TestTreePaths(t *testing.T) {
	m := &disk{Machine: new(linktest.Machine), root: t.TempDir()}
	data := archive(t, tar.Header{Name: "./", Typeflag: tar.TypeDir}, tar.Header{Name: "./a/b/file", Size: 3, Mode: 07777})
	check(t, importTree(t.Context(), m, "~/new", bytes.NewReader(data)))
	if i, err := os.Stat(filepath.Join(m.root, "new/a/b/file")); err != nil || i.Mode()&0111 != 0 || i.Size() != 3 {
		t.Fatal("bad file permissions or size", i, err)
	}
	want(t, importTree(t.Context(), m, "~/new", bytes.NewReader(data)), link.ErrConflict)
	check(t, os.Symlink(filepath.Join(m.root, "new"), filepath.Join(m.root, "alias")))
	for _, dir := range []string{"~", "~/alias/"} {
		want(t, exportTree(t.Context(), m, dir, io.Discard), link.ErrInvalid)
	}
}
