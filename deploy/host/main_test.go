package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestPack(t *testing.T) {
	binary, script := []byte("binary"), []byte("script")
	first, err := Pack(binary, script)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Pack(binary, script)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("same inputs produced different archives", err)
	}
	if _, err := Pack(nil, script); err == nil {
		t.Fatal("accepted empty binary")
	}
	for _, bad := range [][]byte{nil, make([]byte, 1<<20+1)} {
		if _, err := Pack(binary, bad); err == nil {
			t.Fatal("accepted invalid installer size")
		}
	}
}

func TestPublishOnlyCompleteReleases(t *testing.T) {
	// Compile a tiny test project whose second platform cannot build.
	t.Chdir(t.TempDir())
	for name, data := range map[string]string{
		"go.mod":                      "module example.org/test\n\ngo 1.27\n",
		"host/cmd/host/main_amd64.go": "package main\nfunc main(){}\n",
		"deploy/host/install-host.sh": "echo installed\n",
	} {
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const dir = "releases"
	const version = "v1.0.0"
	for _, targets := range []string{"linux-amd64,linux-arm64", "linux-amd64,linux-amd64", "linux-x86_64", ""} {
		if err := build(version, dir, targets); err == nil {
			t.Fatalf("published targets %q", targets)
		}
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
			t.Fatal("partial release", entries, err)
		}
	}
	if err := build("v01.0.0", dir, "linux-amd64"); err == nil {
		t.Fatal("published noncanonical tag")
	}
	if err := build(version, dir, "linux-amd64"); err != nil {
		t.Fatal(err)
	}
	if err := build(version, dir, "linux-amd64"); err == nil {
		t.Fatal("overwrote a release")
	}
}
