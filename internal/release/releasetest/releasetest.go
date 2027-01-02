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
)

// Run tests what a build has published at this address, such as
// https://example.test/stable.json. It loads every archive.
func Run(t *testing.T, address, key, channel string) {
	t.Helper()
	data, signature := get(t, address), get(t, address+".minisig")
	l, err := release.Read(key, channel, data, signature)
	if err != nil {
		t.Fatal(err)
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
	var file bytes.Buffer
	z := gzip.NewWriter(&file)
	w := tar.NewWriter(z)
	for _, name := range slices.Sorted(maps.Keys(programs)) {
		err := w.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0755, Size: int64(len(programs[name]))})
		if _, werr := io.WriteString(w, programs[name]); err != nil || werr != nil {
			t.Fatal(err, werr)
		}
	}
	if err := errors.Join(w.Close(), z.Close()); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(file.Bytes())
	name := "/" + version + ".tar.gz"
	s.files[name] = file.Bytes()
	l := release.List{
		Channel: channel, Version: version, Commit: strings.Repeat("0", 40), Published: time.Now().UTC(), Data: data,
		Systems: make(map[string]release.Build),
	}
	for _, system := range release.Systems {
		l.Systems[system] = release.Build{Archive: release.Archive{URL: s.server.URL + name, Size: int64(file.Len()), SHA256: hex.EncodeToString(sum[:])}}
	}
	list, err := release.Write(l)
	if err != nil {
		t.Fatal(err)
	}
	s.files["/"+channel+".json"], s.files["/"+channel+".json.minisig"] = list, minisign.Sign(s.private, list)
	return l
}

// Damage changes a published file, as if somebody else had written it.
func (s *Site) Damage(path string) {
	s.files[path] = append([]byte(" "), s.files[path]...)
}
