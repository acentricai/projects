package hosts

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const maxArchive = 64 << 20

type Manifest struct {
	Version string `json:"version"`
	// Keys are canonical OS-architecture pairs. File names are derived,
	// never taken from the manifest or supplied by the remote machine.
	SHA256 map[string]string `json:"sha256"`
}

var versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

func ValidVersion(v string) bool { return versionPattern.MatchString(v) }

// Newer compares published versions only. A development build or an
// unrecognized version does not authorize replacing a running Host.
func Newer(a, b string) bool { return ValidVersion(a) && ValidVersion(b) && newer(a, b) }

func newer(a, b string) bool {
	if b == "" {
		return true
	}
	x, y := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := range x {
		if len(x[i]) != len(y[i]) {
			return len(x[i]) > len(y[i])
		}
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func Platform(uname string) (string, error) {
	fields := strings.Fields(strings.ToLower(uname))
	if len(fields) != 2 || (fields[0] != "linux" && fields[0] != "darwin") {
		return "", errors.New("unsupported Host operating system")
	}
	switch fields[1] {
	case "x86_64", "amd64":
		return fields[0] + "-amd64", nil
	case "arm64", "aarch64":
		return fields[0] + "-arm64", nil
	default:
		return "", errors.New("unsupported Host architecture")
	}
}

func ArchiveName(platform string) string { return "host-" + platform + ".tar.gz" }

type release struct {
	version, platform, digest string
	archive, installer        []byte
}

// ResolveVersion pins "latest" before Core starts a multi-step installation.
func ResolveVersion(dir, version string) (string, error) {
	if version == "" || version == "latest" {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return "", err
		}
		version = ""
		for _, e := range entries {
			if e.IsDir() && ValidVersion(e.Name()) && newer(e.Name(), version) {
				version = e.Name()
			}
		}
	}
	if !ValidVersion(version) {
		return "", errors.New("expected a release such as v1.2.3 or latest")
	}
	if _, err := os.Stat(filepath.Join(dir, version, "manifest.json")); err != nil {
		return "", err
	}
	return version, nil
}

// Verify checks an entire package without transferring it. Providers can
// reject an unusable release before allocating billable compute.
func Verify(dir, version, platform string) error {
	_, err := Package(dir, version, platform)
	return err
}

// Package returns only complete archives checked against the release manifest.
func Package(dir, version, platform string) ([]byte, error) {
	if name, err := Platform(strings.ReplaceAll(platform, "-", " ")); err != nil || name != platform {
		return nil, errors.New("invalid Host platform")
	}
	r, err := load(dir, version, platform)
	return r.archive, err
}

func load(dir, version, platform string) (release, error) {
	version, err := ResolveVersion(dir, version)
	if err != nil {
		return release{}, err
	}
	root := filepath.Join(dir, version)
	data, err := os.ReadFile(filepath.Join(root, "manifest.json"))
	if err != nil {
		return release{}, err
	}
	var m Manifest
	if json.Unmarshal(data, &m, json.RejectUnknownMembers(true)) != nil || m.Version != version {
		return release{}, errors.New("invalid Host release manifest")
	}
	want, ok := m.SHA256[platform]
	if !ok {
		return release{}, errors.New("platform missing from selected release")
	}
	f, err := os.Open(filepath.Join(root, ArchiveName(platform)))
	if err != nil {
		return release{}, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, maxArchive+1))
	if err != nil || len(data) > maxArchive || fmt.Sprintf("%x", sha256.Sum256(data)) != want {
		return release{}, errors.New("Host archive checksum mismatch or invalid size")
	}
	installer, err := inspect(data)
	if err != nil {
		return release{}, err
	}
	return release{version, platform, want, data, installer}, nil
}

// Check the complete layout before allowing extraction on a Machine. Retain
// the verified installer so recovery never runs a script from remote state.
func inspect(data []byte) ([]byte, error) {
	compressed := bytes.NewReader(data)
	gz, err := gzip.NewReader(compressed)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	gz.Multistream(false)
	tr := tar.NewReader(gz)
	bad := errors.New("invalid Host archive contents")
	var script []byte
	for _, name := range []string{"host", "install-host.sh"} {
		h, err := tr.Next()
		if err != nil || h.Name != name || h.Typeflag != tar.TypeReg || h.Format != tar.FormatUSTAR || h.Size <= 0 || h.Size > maxArchive {
			return nil, bad
		}
		if name == "host" && h.Mode&0100 == 0 {
			return nil, bad
		}
		if name == "install-host.sh" {
			if h.Size > 1<<20 {
				return nil, bad
			}
			script, err = io.ReadAll(tr)
			if err != nil {
				return nil, bad
			}
		}
	}
	if _, err := tr.Next(); err != io.EOF {
		return nil, bad
	}
	if n, err := gz.Read(make([]byte, 1)); n != 0 || err != io.EOF || compressed.Len() != 0 {
		return nil, bad
	}
	return script, nil
}
