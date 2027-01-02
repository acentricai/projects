// Package releasetest has the tests that a published list of a version passes, and
// a stand-in that publishes one.
package releasetest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"aead.dev/minisign"

	"github.com/acentricai/projects/internal/release"
	"github.com/acentricai/projects/internal/runtimes"
)

// Run tests what a build has published at this address, such as
// https://example.test/stable.json. It loads every archive of ours, and checks the
// instructions for loading the programs of the providers.
func Run(t *testing.T, address, key, channel string) {
	t.Helper()
	data, signature := get(t, address), get(t, address+".minisig")
	l, err := release.Read(key, channel, data, signature)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.Write(l); err != nil {
		t.Fatal(err) // Read lets a system or a provider be missing.
	}
	for _, system := range release.Systems {
		t.Run(system, func(t *testing.T) { archive(t, l.Systems[system].Archive) })
	}
}

func archive(t *testing.T, a release.Archive) {
	data := get(t, a.URL)
	sum := sha256.Sum256(data)
	if int64(len(data)) != a.Size || hex.EncodeToString(sum[:]) != a.SHA256 {
		t.Fatalf("%s has another size or checksum than in the list", a.URL)
	}
	z, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	programs := map[string]bool{}
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeDir && h.Typeflag != tar.TypeReg {
			t.Errorf("%s is neither a file nor a directory", name)
		}
		if h.Typeflag == tar.TypeReg && h.Mode&0100 != 0 {
			programs[name] = true
		}
	}
	for _, name := range release.Programs {
		if !programs[name] {
			t.Errorf("there is no program %s", name)
		}
	}
}

func get(t *testing.T, address string) []byte {
	t.Helper()
	resp, err := http.Get(address)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %s, %v", address, resp.Status, err)
	}
	return data
}

// Site stands in for the place where we publish versions.
type Site struct {
	Key     string // Of its signatures.
	private minisign.PrivateKey
	server  *httptest.Server
	files   map[string][]byte
}

func NewSite(t testing.TB) *Site {
	t.Helper()
	public, private, err := minisign.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &Site{Key: public.String(), private: private, files: make(map[string][]byte)}
	s.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, ok := s.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(s.server.Close)
	return s
}

// URL of the list of a channel.
func (s *Site) URL(channel string) string { return s.server.URL + "/" + channel + ".json" }

// Publish makes this the newest version of a channel, for all systems. programs are
// the contents of the files in its archive by name, such as a script as "core".
// Publish nothing while somebody loads something.
func (s *Site) Publish(t testing.TB, channel, version string, data int, programs map[string]string) release.List {
	t.Helper()
	name := "/" + version + ".tar.gz"
	size, sum := s.file(name, pack(t, programs))
	l := release.List{
		Channel: channel, Version: version, Commit: strings.Repeat("0", 40), Published: time.Now().UTC(), Data: data,
		Systems: make(map[string]release.Build),
	}
	for _, system := range release.Systems {
		l.Systems[system] = release.Build{Archive: release.Archive{URL: s.server.URL + name, Size: size, SHA256: sum}, Programs: s.providers(t)}
	}
	list, err := release.Write(l)
	if err != nil {
		t.Fatal(err)
	}
	s.files["/"+channel+".json"], s.files["/"+channel+".json.minisig"] = list, minisign.Sign(s.private, list)
	return l
}

// pack returns a .tar.gz with executable files.
func pack(t testing.TB, contents map[string]string) []byte {
	t.Helper()
	var file bytes.Buffer
	z := gzip.NewWriter(&file)
	w := tar.NewWriter(z)
	for _, name := range slices.Sorted(maps.Keys(contents)) {
		err := w.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0755, Size: int64(len(contents[name]))})
		if _, werr := io.WriteString(w, contents[name]); err != nil || werr != nil {
			t.Fatal(err, werr)
		}
	}
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}

// providers can really be loaded from here. Each is a script that does nothing.
func (s *Site) providers(t testing.TB) map[string]runtimes.Program {
	all := make(map[string]runtimes.Program)
	for _, name := range release.Providers {
		path := "/programs/" + name + ".tar.gz"
		size, sum := s.file(path, pack(t, map[string]string{"package/" + name: "#!/bin/sh\n"}))
		all[name] = runtimes.Program{Entry: "bin/" + name, Archives: []runtimes.Archive{{URL: s.server.URL + path, Size: size, Checksum: sum, Source: "package/", Target: "bin"}}}
	}
	return all
}

func (s *Site) file(path string, data []byte) (size int64, sum string) {
	s.files[path] = data
	digest := sha256.Sum256(data)
	return int64(len(data)), hex.EncodeToString(digest[:])
}

// Damage changes a published file, as if somebody else had written it.
func (s *Site) Damage(path string) {
	s.files[path] = append([]byte(" "), s.files[path]...)
}
