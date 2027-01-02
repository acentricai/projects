// Package release is the list of a version: what a build publishes, and what the
// launcher reads before it installs anything.
//
// A channel is one file, such as stable.json, with its signature beside it in
// stable.json.minisig. Package releasetest has the tests that a published list
// passes, and a stand-in that publishes one.
package release

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"aead.dev/minisign"

	"github.com/acentricai/projects/internal/runtimes"
)

// List describes the newest version of one channel. A field may be added later,
// and older launchers ignore it. None is removed or gets another meaning.
type List struct {
	// Channel is part of what is signed, so nobody can offer a nightly as stable.
	Channel   string    `json:"channel"`
	Version   string    `json:"version"`
	Commit    string    `json:"commit"`
	Published time.Time `json:"published"`
	// Data is the newest data that Core of this version can read, as printed by "core
	// data". A database with a higher number keeps a computer from going back to it.
	Data int `json:"data"`
	// Systems has an entry for each system that the version is built for.
	Systems map[string]Build `json:"systems"`
}

// Build is a version for one system.
type Build struct {
	Archive Archive `json:"archive"`
	// Programs of the providers that this version works with, by provider. They are not
	// in the archive, but come from their makers when somebody needs them.
	Programs map[string]runtimes.Program `json:"programs"`
}

// Archive is a .tar.gz with the programs of Programs at the top, and beside them
// what they need, such as the Hosts for other systems. It has no scripts to run.
type Archive struct {
	URL    string `json:"url"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Systems are what every version is built for, as Go calls them.
var Systems = []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64"}

// Programs are in every archive. "projects" is the launcher, and also the command
// that people use.
var Programs = []string{"projects", "core", "host"}

// Providers are the names in Build.Programs. Claude needs Node.
var Providers = []string{"antigravity", "claude", "codex", "node"}

var (
	versionPattern = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	commitPattern  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sumPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	channelPattern = regexp.MustCompile(`^[a-z]{1,32}$`)
)

func ValidVersion(v string) bool { return versionPattern.MatchString(v) }

// Newer compares two published versions. Nothing is newer than one that isn't.
func Newer(a, b string) bool {
	if !ValidVersion(a) || !ValidVersion(b) {
		return false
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

// Read checks the signature of a list before it looks at anything else. It wants
// the list of this channel. Whether its version is newer is up to the caller: an
// old list stays signed, and somebody in between could send it again.
//
// A system or a provider may be missing, because a later version can end one, and
// the launchers of today must still be able to update to it.
func Read(key, channel string, data, signature []byte) (List, error) {
	var public minisign.PublicKey
	if err := public.UnmarshalText([]byte(key)); err != nil {
		return List{}, fmt.Errorf("the key for lists of versions: %w", err)
	}
	if !minisign.Verify(public, data, signature) {
		return List{}, errors.New("the list of versions is not signed by us")
	}
	var l List
	if err := json.Unmarshal(data, &l); err != nil {
		return List{}, fmt.Errorf("the list of versions: %w", err)
	}
	if err := l.check(false); err != nil {
		return List{}, fmt.Errorf("the list of versions: %w", err)
	}
	if l.Channel != channel {
		return List{}, fmt.Errorf("the list is for the channel %s, not %s", l.Channel, channel)
	}
	return l, nil
}

// Write returns the file that a build signs. It fails on everything that Read would
// refuse, and if a system or a provider of today is missing.
func Write(l List) ([]byte, error) {
	if err := l.check(true); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err := json.MarshalWrite(&out, l, json.Deterministic(true))
	return append(out.Bytes(), '\n'), err
}

func (l List) check(complete bool) error {
	switch {
	case !channelPattern.MatchString(l.Channel):
		return fmt.Errorf("%q is no channel", l.Channel)
	case !ValidVersion(l.Version):
		return fmt.Errorf("%q is no version", l.Version)
	case !commitPattern.MatchString(l.Commit):
		return fmt.Errorf("%q is no commit", l.Commit)
	case l.Published.IsZero():
		return errors.New("the date is missing")
	case l.Data < 1:
		return errors.New("the number of the data is missing")
	}
	if complete {
		for _, system := range Systems {
			for _, name := range Providers {
				if _, ok := l.Systems[system].Programs[name]; !ok {
					return fmt.Errorf("%s: the program of %s is missing", system, name)
				}
			}
		}
	}
	for system, b := range l.Systems {
		if b.Archive.Size <= 0 || !sumPattern.MatchString(b.Archive.SHA256) || !address(b.Archive.URL) {
			return fmt.Errorf("%s: the archive needs an address, a size and a checksum", system)
		}
		for name, p := range b.Programs {
			if err := p.Validate(); err != nil {
				return fmt.Errorf("%s, %s: %w", system, name, err)
			}
		}
	}
	return nil
}

// address allows HTTP only for tests on the same computer. The checksum protects
// what is loaded, and HTTPS hides which version somebody has.
func address(s string) bool {
	u, err := url.Parse(s)
	return err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http" && u.Hostname() == "127.0.0.1")
}
