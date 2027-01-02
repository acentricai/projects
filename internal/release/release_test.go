package release_test

import (
	"io"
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

func TestWriteRefuses(t *testing.T) {
	valid := releasetest.NewSite(t).Publish(t, "stable", "v1.2.3", 2, programs)
	for name, change := range map[string]func(*release.List){
		"channel": func(l *release.List) { l.Channel = "" },
		"version": func(l *release.List) { l.Version = "1.2" },
		"commit":  func(l *release.List) { l.Commit = "main" },
		"data":    func(l *release.List) { l.Data = 0 },
		"system":  func(l *release.List) { delete(l.Systems, "darwin-arm64") },
		"http": func(l *release.List) {
			b := l.Systems["linux-amd64"]
			b.Archive.URL = "http://example.test/file"
			l.Systems["linux-amd64"] = b
		},
		"program": func(l *release.List) {
			b := l.Systems["linux-amd64"]
			b.Programs = map[string]runtimes.Program{"claude": {Entry: "claude"}}
			l.Systems["linux-amd64"] = b
		},
	} {
		l := valid
		l.Systems = make(map[string]release.Build)
		for system, b := range valid.Systems {
			l.Systems[system] = b
		}
		change(&l)
		if _, err := release.Write(l); err == nil {
			t.Errorf("wrote a list with a wrong %s", name)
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
