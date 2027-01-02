package release_test

import (
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"

	"github.com/acentricai/projects/internal/release"
	"github.com/acentricai/projects/internal/release/releasetest"
	"github.com/acentricai/projects/internal/runtimes"
)

var programs = map[string]string{"projects": "#!/bin/sh\n", "core": "#!/bin/sh\n", "host": "#!/bin/sh\n", "web/index.html": "<html>"}

func TestStandIn(t *testing.T) {
	s := releasetest.NewSite(t)
	s.Publish(t, "stable", "v1.2.3", 2, programs)
	s.Publish(t, "nightly", "v1.3.1", 3, programs)
	releasetest.Run(t, s.URL("stable"), s.Key, "stable")
	releasetest.Run(t, s.URL("nightly"), s.Key, "nightly")
}

func TestReadRefuses(t *testing.T) {
	s := releasetest.NewSite(t)
	s.Publish(t, "stable", "v1.2.3", 2, programs)
	s.Publish(t, "nightly", "v1.3.1", 3, programs)
	get := func(address string) []byte {
		resp, err := http.Get(address)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	stable, signature := get(s.URL("stable")), get(s.URL("stable")+".minisig")
	nightly, nightlySignature := get(s.URL("nightly")), get(s.URL("nightly")+".minisig")
	if l, err := release.Read(s.Key, "stable", stable, signature); err != nil || l.Version != "v1.2.3" || l.Data != 2 {
		t.Fatal(l, err)
	}
	s.Damage("/stable.json")
	for _, c := range []struct {
		name, key       string
		data, signature []byte
	}{
		{"another key", releasetest.NewSite(t).Key, stable, signature},
		{"a changed list", s.Key, get(s.URL("stable")), signature},
		{"the signature of another list", s.Key, stable, nightlySignature},
		{"no signature", s.Key, stable, nil},
		{"a nightly offered as stable", s.Key, nightly, nightlySignature},
	} {
		if l, err := release.Read(c.key, "stable", c.data, c.signature); err == nil {
			t.Errorf("accepted %s: %v", c.name, l)
		}
	}
}

// edit returns a copy of a list with a change for one system.
func edit(l release.List, system string, change func(*release.Build)) release.List {
	l.Systems = maps.Clone(l.Systems)
	b := l.Systems[system]
	b.Programs = maps.Clone(b.Programs)
	change(&b)
	l.Systems[system] = b
	return l
}

func TestWriteRefuses(t *testing.T) {
	valid := releasetest.NewSite(t).Publish(t, "stable", "v1.2.3", 2, programs)
	type change = func(*release.List)
	build := func(f func(*release.Build)) change {
		return func(l *release.List) { *l = edit(*l, "linux-amd64", f) }
	}
	pin := func(f func(*runtimes.Program, *runtimes.Archive)) change {
		return build(func(b *release.Build) {
			p := b.Programs["claude"]
			a := p.Archives[0]
			p.Archives = []runtimes.Archive{a}
			f(&p, &p.Archives[0])
			b.Programs["claude"] = p
		})
	}
	for name, change := range map[string]change{
		"channel":          func(l *release.List) { l.Channel = "" },
		"version":          func(l *release.List) { l.Version = "1.2" },
		"commit":           func(l *release.List) { l.Commit = "main" },
		"data":             func(l *release.List) { l.Data = 0 },
		"system":           func(l *release.List) { l.Systems = maps.Clone(l.Systems); delete(l.Systems, "darwin-arm64") },
		"HTTP address":     build(func(b *release.Build) { b.Archive.URL = "http://example.test/file" }),
		"archive checksum": build(func(b *release.Build) { b.Archive.SHA256 = "abc" }),
		"provider":         build(func(b *release.Build) { delete(b.Programs, "node") }),
		"all providers":    build(func(b *release.Build) { b.Programs = nil }),
		"pin: entry":       pin(func(p *runtimes.Program, _ *runtimes.Archive) { p.Entry = "../claude" }),
		"pin: no archive":  pin(func(p *runtimes.Program, _ *runtimes.Archive) { p.Archives = nil }),
		"pin: checksum":    pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.Checksum = strings.Repeat("z", 64) }),
		"pin: short sum":   pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.Checksum = "abcd" }),
		"pin: size":        pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.Size = 0 }),
		"pin: address":     pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.URL = "ftp://example.test/x" }),
		"pin: source":      pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.Source = "" }),
		"pin: target":      pin(func(_ *runtimes.Program, a *runtimes.Archive) { a.Target = "../bin" }),
	} {
		l := valid
		change(&l)
		if _, err := release.Write(l); err == nil {
			t.Errorf("wrote a list with a wrong %s", name)
		}
	}
	if _, err := release.Write(valid); err != nil {
		t.Fatal("a case changed the original", err)
	}
}

// What the stand-in publishes can be loaded.
func TestProviderPrograms(t *testing.T) {
	l := releasetest.NewSite(t).Publish(t, "stable", "v1.2.3", 2, programs)
	root := t.TempDir()
	for name, p := range l.Systems["linux-amd64"].Programs {
		if err := p.Ensure(t.Context(), root, nil); err != nil || !p.Installed(root) {
			t.Error(name, err)
		}
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v1.10.0", "v1.9.9", true}, {"v1.9.9", "v1.10.0", false}, {"v2.0.0", "v1.99.0", true},
		{"v1.0.0", "v1.0.0", false}, {"v1.0.1", "", false}, {"dev", "v1.0.0", false}, {"v01.0.0", "v0.0.1", false},
	} {
		if got := release.Newer(c.a, c.b); got != c.want {
			t.Errorf("%s, %s: %v", c.a, c.b, got)
		}
	}
	if release.ValidVersion("v1.2.3\n") || release.ValidVersion(strings.Repeat("v1", 40)) {
		t.Error("accepted no version")
	}
}
