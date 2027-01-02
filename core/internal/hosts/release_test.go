package hosts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSelection(t *testing.T) {
	for raw, want := range map[string]string{
		"Linux x86_64": "linux-amd64", "Linux aarch64\n": "linux-arm64", "Darwin arm64": "darwin-arm64", "Darwin x86_64": "darwin-amd64",
	} {
		if got, err := Platform(raw); err != nil || got != want {
			t.Errorf("%q: %s %v", raw, got, err)
		}
	}
	for _, raw := range []string{"Windows x86_64", "Linux arm", "Darwin", "Linux amd64 extra"} {
		if _, err := Platform(raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
	for _, bad := range []string{"../v1.2.3", "1.2", "v01.2.3", "v0.0.0-rc1", "latest"} {
		if ValidVersion(bad) {
			t.Errorf("accepted invalid release tag %q", bad)
		}
	}
}

type archiveEntry struct {
	name    string
	content []byte
}

func testArchive(t *testing.T, entries ...archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		check(t, tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0700, Size: int64(len(e.content)), Typeflag: tar.TypeReg}))
		_, err := tw.Write(e.content)
		check(t, err)
	}
	check(t, tw.Close())
	check(t, gz.Close())
	return buf.Bytes()
}

func testRelease(t *testing.T, dir, version, platform string, archive []byte) {
	t.Helper()
	root := filepath.Join(dir, version)
	check(t, os.Mkdir(root, 0700))
	digest := fmt.Sprintf("%x", sha256.Sum256(archive))
	m, err := json.Marshal(Manifest{Version: version, SHA256: map[string]string{platform: digest}})
	check(t, err)
	check(t, os.WriteFile(filepath.Join(root, "manifest.json"), m, 0600))
	check(t, os.WriteFile(filepath.Join(root, ArchiveName(platform)), archive, 0600))
}

func TestReleaseIntegrity(t *testing.T) {
	dir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	binary := []byte("#!/bin/sh\necho v1.10.0 " + platform + "\n")
	script := []byte("echo installed\n")
	archive := testArchive(t, archiveEntry{"host", binary}, archiveEntry{"install-host.sh", script})
	for _, tag := range []string{"v1.9.9", "v1.10.0"} {
		testRelease(t, dir, tag, platform, archive)
	}
	pkg, err := load(dir, "latest", platform)
	check(t, err)
	if pkg.version != "v1.10.0" || !bytes.Equal(pkg.installer, script) {
		t.Fatal("incorrect release")
	}
	for _, selection := range []struct{ tag, target string }{{"v1.8.0", platform}, {"latest", "linux-unknown"}, {"../v1.9.9", platform}} {
		if err := Verify(dir, selection.tag, selection.target); err == nil {
			t.Fatal("unexpected fallback")
		}
	}
	// Run the transferred preflight against two inert shell scripts only.
	run := func(command string, input []byte) ([]byte, error) {
		cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", command)
		cmd.Stdin = bytes.NewReader(input)
		return cmd.Output()
	}
	command := pkg.prepare(Spec{Root: t.TempDir(), Name: "test", Scope: "user", Address: "127.0.0.1:1000", Mode: "websocket", Endpoint: "wss://place.invalid/"}, "test", "test")
	out, err := run(command, pkg.archive)
	check(t, err)
	if string(out) != "installed\n" {
		t.Fatal("installer not called")
	}
	// Both checks must stop a modified archive before the installer runs.
	changed := testArchive(t, archiveEntry{"host", binary}, archiveEntry{"install-host.sh", []byte("echo unexpected\n")})
	if out, err := run(command, changed); err == nil || len(out) > 0 {
		t.Fatal("target accepted changed installer")
	}
	check(t, os.WriteFile(filepath.Join(dir, pkg.version, ArchiveName(platform)), changed, 0600))
	if _, err = load(dir, "latest", platform); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatal("Core accepted changed installer")
	}
	pkg.version = "v1.9.9"
	if _, err = run(pkg.prepare(Spec{}, "", ""), archive); err == nil {
		t.Fatal("target accepted wrong binary version")
	}
}

func TestInvalidSpecs(t *testing.T) {
	valid := Spec{Root: "/tmp/example", Scope: "user", Name: "test", Mode: "websocket", Endpoint: "wss://place.invalid/", Address: "127.0.0.1:1234"}
	check(t, valid.Validate())
	for _, edit := range []func(*Spec){
		func(s *Spec) { s.Root = "/tmp/../elsewhere" }, func(s *Spec) { s.Root = "/" },
		func(s *Spec) { s.Name = "foo\nbar" }, func(s *Spec) { s.Scope = "unknown" },
		func(s *Spec) { s.Address = "127.0.0.1:0" }, func(s *Spec) { s.Mode = "direct" },
		func(s *Spec) { s.Address = "name:123" }, func(s *Spec) { s.Address = "[::1]:65536" },
		func(s *Spec) { s.Endpoint = "" }, func(s *Spec) { s.Endpoint = "ws://place.invalid/" },
		func(s *Spec) { s.Mode = "reverse-ws"; s.Address = "wss://core.invalid"; s.Endpoint = "" },
		func(s *Spec) { s.Mode = "reverse"; s.Endpoint = "bad" }, func(s *Spec) { s.Version = "../bad" },
	} {
		s := valid
		edit(&s)
		if s.Validate() == nil {
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestReleaseLayout(t *testing.T) {
	binary, script := archiveEntry{"host", []byte("host")}, archiveEntry{"install-host.sh", []byte("script")}
	valid := testArchive(t, binary, script)
	for name, data := range map[string][]byte{
		"order":     testArchive(t, script, binary),
		"missing":   testArchive(t, binary),
		"extra":     testArchive(t, binary, script, script),
		"path":      testArchive(t, archiveEntry{"../host", binary.content}, script),
		"empty":     testArchive(t, archiveEntry{"host", nil}, script),
		"large":     testArchive(t, binary, archiveEntry{script.name, make([]byte, 1<<20+1)}),
		"truncated": valid[:len(valid)-1],
		"trailing":  append(valid, valid...),
	} {
		if _, err := inspect(data); err == nil {
			t.Errorf("accepted %s archive", name)
		}
	}
	dir := t.TempDir()
	testRelease(t, dir, "v1.0.0", "linux-amd64", valid)
	testRelease(t, dir, "v2.0.0", "linux-arm64", valid)
	check(t, Verify(dir, "v1.0.0", "linux-amd64"))
	if Verify(dir, "latest", "linux-amd64") == nil {
		t.Fatal("fell back to an older version")
	}
	check(t, os.Rename(filepath.Join(dir, "v2.0.0"), filepath.Join(dir, "v3.0.0")))
	if Verify(dir, "latest", "linux-arm64") == nil {
		t.Fatal("ignored manifest version")
	}
}

// The standalone builder must agree with Core and stamp the running Host.
func TestPublishedHostRelease(t *testing.T) {
	dir := t.TempDir()
	platform := runtime.GOOS + "-" + runtime.GOARCH
	const version = "v2.3.4"
	cmd := exec.CommandContext(t.Context(), "go", "run", "./deploy/host", "-out", dir, "-version", version, "-platforms", platform)
	cmd.Dir = "../../.."
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("builder failed: %v: %s", err, data)
	}
	data, err := Package(dir, "latest", platform)
	check(t, err)
	gz, err := gzip.NewReader(bytes.NewReader(data))
	check(t, err)
	defer gz.Close()
	tr := tar.NewReader(gz)
	_, err = tr.Next()
	check(t, err)
	binary, err := io.ReadAll(tr)
	check(t, err)
	bin := filepath.Join(dir, "host")
	check(t, os.WriteFile(bin, binary, 0700))
	got, err := exec.CommandContext(t.Context(), bin, "version").Output()
	check(t, err)
	if string(got) != version+" "+platform+"\n" {
		t.Fatalf("version %q", got)
	}
}
