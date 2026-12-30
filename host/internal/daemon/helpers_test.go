//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

// The test executable stands in for host so the worker itself is
// built with the same instrumentation and runs on the same platform.
func TestMain(main *testing.M) {
	if handled, err := RunHelper(); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "__listen" {
		listenForTest(os.Args[2])
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "__submit" {
		d, err := Open(os.Args[2], os.Args[0])
		if err == nil {
			_, err = d.Bash(context.Background(), restartScript, m.RunOptions{ID: "durable", Cwd: os.Args[2], Wait: time.Minute, Timeout: 15 * time.Second})
		}
		if err != nil {
			os.Exit(1)
		}
		return
	}
	os.Exit(main.Run())
}

// listenForTest holds a loopback listener and records its port in a file.
func listenForTest(portFile string) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	port := strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
	if os.WriteFile(portFile+".tmp", []byte(port), 0600) != nil || os.Rename(portFile+".tmp", portFile) != nil {
		os.Exit(1)
	}
	time.Sleep(time.Minute)
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func testDaemon(t *testing.T, dir string) *Daemon {
	t.Helper()
	exe, err := os.Executable()
	check(t, err)
	d, err := Open(dir, exe)
	check(t, err)
	t.Cleanup(func() { d.Close() })
	return d
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func ended(t *testing.T, d *Daemon, id m.CommandID) m.Command {
	t.Helper()
	c, err := d.WaitCommand(t.Context(), id, 10*time.Second)
	check(t, err)
	check(t, c.Validate())
	if !c.State.Done() {
		t.Fatalf("still running: %+v", c)
	}
	return c
}

func output(t *testing.T, d *Daemon, id m.CommandID, opts m.OutputOptions) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := d.OpenOutput(ctx, id, opts)
	check(t, err)
	defer r.Close()
	data, err := io.ReadAll(r)
	check(t, err)
	t.Cleanup(func() { d.Close() })
	return data
}

// put writes a file without conditions.
func put(ctx context.Context, files m.Files, path string, src io.Reader) error {
	_, err := files.WriteFile(ctx, path, src, m.WriteOptions{})
	return err
}
