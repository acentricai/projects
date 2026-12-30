// Build-only utility. Run from the repository root with go run ./deploy/host.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type Manifest struct {
	Version string `json:"version"`
	// Keys are canonical OS-architecture pairs. File names are derived,
	// never taken from the manifest or supplied by the remote machine.
	SHA256 map[string]string `json:"sha256"`
}

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func main() {
	version := flag.String("version", "", "release tag vMAJOR.MINOR.PATCH")
	out := flag.String("out", "dist/hosts", "release directory")
	targets := flag.String("platforms", "linux-amd64,linux-arm64,darwin-amd64,darwin-arm64", "comma-separated targets")
	flag.Parse()
	if err := build(*version, *out, *targets); err != nil {
		log.Fatal(err)
	}
}

func build(version, out, targets string) error {
	if !versionPattern.MatchString(version) {
		return fmt.Errorf("use a version such as v1.2.3")
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	final := filepath.Join(out, version)
	if _, err := os.Lstat(final); !os.IsNotExist(err) {
		return fmt.Errorf("release %s already exists or is inaccessible", version)
	}
	dir, err := os.MkdirTemp(out, ".building-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	script, err := os.ReadFile("deploy/host/install-host.sh")
	if err != nil {
		return err
	}
	m := Manifest{Version: version, SHA256: map[string]string{}}
	for _, name := range strings.Split(targets, ",") {
		goos, arch, _ := strings.Cut(name, "-")
		if (goos != "linux" && goos != "darwin") || (arch != "amd64" && arch != "arm64") || m.SHA256[name] != "" {
			return fmt.Errorf("invalid or repeated target %q", name)
		}
		bin := filepath.Join(dir, "host")
		cmd := exec.Command("go", "build", "-mod=readonly", "-buildvcs=false", "-trimpath", "-ldflags", "-s -w -X github.com/acentricai/projects/host/internal/daemon.Version="+version, "-o", bin, "./host/cmd/host")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
		binary, err := os.ReadFile(bin)
		if err != nil {
			return err
		}
		data, err := Pack(binary, script)
		if err != nil {
			return err
		}
		if err := os.Remove(bin); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "host-"+name+".tar.gz"), data, 0644); err != nil {
			return err
		}
		m.SHA256[name] = fmt.Sprintf("%x", sha256.Sum256(data))
		fmt.Println(version, name, m.SHA256[name])
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), append(data, '\n'), 0644); err != nil {
		return err
	}
	return os.Rename(dir, final)
}

// Pack emits a deterministic archive without the build user's name, local
// paths, timestamps, credentials or Machine identity.
func Pack(binary, installer []byte) ([]byte, error) {
	if len(binary) == 0 || len(binary) > 64<<20 || len(installer) == 0 || len(installer) > 1<<20 {
		return nil, errors.New("invalid Host release input size")
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		data []byte
	}{
		{"host", binary}, {"install-host.sh", installer},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0700, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	if buf.Len() > 64<<20 {
		return nil, errors.New("Host archive too large")
	}
	return buf.Bytes(), nil
}
