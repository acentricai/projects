package test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
)

var bin string // Where TestMain put the programs.

func TestMain(m *testing.M) {
	if os.Getenv("SYSTEM_TESTS") == "" {
		return
	}
	var err error
	if bin, err = os.MkdirTemp("", "programs"); err != nil {
		panic(err)
	}
	build := exec.Command("go", "build", "-o", bin, "../core/cmd/...", "../gateway/cmd/...", "../host/cmd/...")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(bin)
	os.Exit(code)
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// start runs a program until the test ends. The test fails if it does not stop
// by itself when asked.
func start(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(filepath.Join(bin, name), args...)
	cmd.Stderr = os.Stderr
	check(t, cmd.Start())
	t.Cleanup(func() {
		if cmd.ProcessState != nil {
			return
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		kill := time.AfterFunc(10*time.Second, func() { _ = cmd.Process.Kill() })
		defer kill.Stop()
		if err := cmd.Wait(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	})
	return cmd
}

// eventually repeats f until it succeeds.
func eventually(t *testing.T, f func() error) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		err := f()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func onSocket(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", path)
	}}}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer ln.Close()
	return ln.Addr().String()
}

// TestSmoke is the one system test that every pull request with Go changes runs.
// It is to become: send a message, run a command, get the reply.
func TestSmoke(t *testing.T) {
	dir, err := os.MkdirTemp("", "smoke")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	state, client, address := filepath.Join(dir, "state"), filepath.Join(dir, "client.sock"), freeAddress(t)
	check(t, os.Mkdir(state, 0700))
	start(t, "core", "-state", state, "-client", client)
	start(t, "gateway", "-listen", address, "-core", client)

	status := func(c *http.Client, base string) (st api.Status) {
		eventually(t, func() error {
			res, err := c.Get(base + "/v1/status")
			if err != nil {
				return err
			}
			defer res.Body.Close()
			if res.StatusCode != 200 {
				body, _ := io.ReadAll(res.Body)
				return &net.AddrError{Err: string(body), Addr: res.Status}
			}
			return json.NewDecoder(res.Body).Decode(&st)
		})
		return st
	}
	own := status(onSocket(filepath.Join(state, "operator.sock")), "http://core")
	if browser := status(http.DefaultClient, "http://"+address); browser != own || own.Version == "" {
		t.Fatal(browser, own)
	}

	// The stream passes through Gateway without being held back.
	res, err := http.Get("http://" + address + "/v1/changes")
	check(t, err)
	defer res.Body.Close()
	first, err := bufio.NewReader(res.Body).ReadString('\n')
	if err != nil || strings.TrimSpace(first) != "event: start" {
		t.Fatal(first, err)
	}

	out, err := exec.Command(filepath.Join(bin, "host"), "version").Output()
	if err != nil || len(out) == 0 {
		t.Fatal(string(out), err)
	}
}

// Killed at a crash point, Core starts again on the same state.
func TestStopAt(t *testing.T) {
	dir, err := os.MkdirTemp("", "stop")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	client := filepath.Join(dir, "client.sock")
	first := exec.Command(filepath.Join(bin, "core-dev"), "-state", dir, "-client", client, "-stop-at", "app/ready")
	err = first.Run()
	if first.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal("not stopped", err)
	}
	start(t, "core-dev", "-state", dir, "-client", client)
	eventually(t, func() error {
		res, err := onSocket(client).Get("http://core/v1/status")
		if err != nil {
			return err
		}
		return res.Body.Close()
	})
}
