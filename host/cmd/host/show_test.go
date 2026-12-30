package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/internal/link"
)

// Stand in for the installed binary, including dispatch through symlinks.
func TestMain(m *testing.M) {
	name := filepath.Base(os.Args[0])
	if name == "show" || name == "tools" || len(os.Args) == 2 && os.Args[1] == "__supervise" {
		main()
		return
	}
	os.Exit(m.Run())
}

// The command's supervisor runs show after the daemon has stopped. No Core
// or tools endpoint is available, even when the daemon opens the result.
func TestShowOffline(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"show", "tools"} {
		if err := os.Symlink(exe, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	var imageBytes bytes.Buffer
	if err := png.Encode(&imageBytes, image.NewGray(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	open := func() *daemon.Daemon {
		t.Helper()
		d, err := daemon.OpenEmbedded(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { d.Close() })
		return d
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	d := open()
	cmd, err := d.Bash(ctx, `set -eu
cd "$REMOTE_MACHINE_FILES_DIR"
cat > ./-source
while ! test -f "$BARRIER/go"; do sleep 0.02; done
tools --help | grep -q 'Usage: tools'
show --help | grep -q 'Usage: show'
show -- -source
rm ./-source
touch "$BARRIER/saved"`, link.RunOptions{
		ID: "offline", Cwd: dir, Stdin: imageBytes.Bytes(), Timeout: 15 * time.Second,
		Env: map[string]string{"BARRIER": dir, "PATH": dir + ":/usr/bin:/bin", "TOOLS_SOCKET": filepath.Join(dir, "absent.sock")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "saved")); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("show did not complete offline")
		case <-time.After(20 * time.Millisecond):
		}
	}
	d = open()
	done, err := d.WaitCommand(ctx, cmd.ID, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if done.State != link.Exited || *done.Result.ExitCode != 0 || len(done.Result.Files) != 1 {
		t.Fatalf("unexpected result: %+v", done.Result)
	}
	path := done.Result.Files[0].Path
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, imageBytes.Bytes()) || filepath.Base(filepath.Dir(path)) != ".tools-show-01" || filepath.Base(path) != "01.png" {
		t.Fatal("offline image lost on restart")
	}
}
