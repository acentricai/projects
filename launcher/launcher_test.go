package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/launcher"
	"github.com/acentricai/projects/internal/launcher/launchertest"
)

// The three program files point at this test executable. The launcher is the
// real one. Only the two children stand in for programs from an archive.
func TestMain(m *testing.M) {
	switch filepath.Base(os.Args[0]) {
	case "projects":
		main()
	case "core", "host":
		if os.Args[1] == "job" {
			job()
			return
		}
		if !slices.Contains(os.Args, "-stop-with-parent") {
			panic("missing lifetime pipe")
		}
		go func() { io.Copy(io.Discard, os.Stdin); os.Exit(0) }()
		if os.Args[1] == "connection" {
			fakeConnection()
		} else {
			fakeCore()
		}
	default:
		os.Exit(m.Run())
	}
}

func arg(key string) string        { return os.Args[slices.Index(os.Args, key)+1] }
func must[T any](v T, err error) T { check(err); return v }
func check(err error) {
	if err != nil {
		panic(err)
	}
}
func listen(path string) net.Listener { os.Remove(path); return must(net.Listen("unix", path)) }

func fakeCore() {
	version := filepath.Base(filepath.Dir(os.Args[0]))
	if arg("-connection") != "ws://127.0.0.1:1234" || arg("-connection-key") == "" {
		panic("no connection")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/hosts/key", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(launcher.Core{PublicKey: make(ed25519.PublicKey, 32)})
	})
	mux.HandleFunc("POST /v1/pairing-keys", func(w http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"link": arg("-origin") + "/pair#" + rand.Text()})
	})
	mux.HandleFunc("GET /v1/projects", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, "[]") })
	mux.HandleFunc("GET /test", func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(version) })
	mux.HandleFunc("POST /kill", func(w http.ResponseWriter, _ *http.Request) { os.Exit(1) })
	http.Serve(listen(filepath.Join(arg("-state"), "operator.sock")), mux)
}

func fakeConnection() {
	ln := listen(filepath.Join(arg("-state"), "connection.sock"))
	var cores []launcher.Core
	for {
		peer := must(ln.Accept())
		var q struct {
			Op string
			launcher.Core
		}
		if json.NewDecoder(peer).Decode(&q) != nil {
			peer.Close()
			continue
		}
		r := connectionState{PublicKey: make(ed25519.PublicKey, 32), Address: "127.0.0.1:1234"}
		switch q.Op {
		case "allow", "deny":
			cores = slices.DeleteFunc(cores, func(c launcher.Core) bool { return c.PublicKey.Equal(q.PublicKey) })
			if q.Op == "allow" {
				cores = append(cores, q.Core)
			} else {
				stopJob()
			}
		case "list":
			r.Cores = cores
		case "crash":
			os.Exit(1)
		case "quit":
			stopJob()
		case "work":
			cmd := exec.Command(os.Args[0], "job")
			out := must(cmd.StdoutPipe())
			check(cmd.Start())
			must(bufio.NewReader(out).ReadByte())
			go cmd.Wait()
		}
		json.NewEncoder(peer).Encode(r)
		peer.Close()
		if q.Op == "quit" {
			return
		}
	}
}

// An independent process represents the durable command supervisor. It must
// stay alive even when its parent is replaced, until a quit or deny reaches it.
func job() {
	ln := listen("job.sock")
	fmt.Print("ready")
	for {
		c := must(ln.Accept())
		if b, err := bufio.NewReader(c).ReadByte(); err == nil && b == 'q' {
			ln.Close()
			c.Close()
			return
		}
		c.Close()
	}
}
func stopJob() {
	if c, err := net.Dial("unix", "job.sock"); err == nil {
		c.Write([]byte("q"))
		io.Copy(io.Discard, c)
		c.Close()
	}
}

func setup(t *testing.T) string {
	t.Helper()
	home := must(os.MkdirTemp("", "app-"))
	t.Cleanup(func() { os.RemoveAll(home) })
	root := filepath.Join(home, ".acentric")
	dir := filepath.Join(root, "versions", "v1.0.0")
	check(os.MkdirAll(dir, 0700))
	exe := must(os.Executable())
	for _, file := range []string{"projects", "core", "host"} {
		check(os.Symlink(exe, filepath.Join(dir, file)))
	}
	check(os.Symlink("versions/v1.0.0", filepath.Join(root, "current")))
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	return root
}

func (s *service) work(t *testing.T) func() bool {
	t.Helper()
	must(s.connection(t.Context(), "work", launcher.Core{}))
	addr := filepath.Join(s.root, "job.sock")
	t.Cleanup(func() {
		if c, err := net.Dial("unix", addr); err == nil {
			c.Write([]byte("q"))
			c.Close()
		}
	})
	return func() bool {
		c, err := net.Dial("unix", addr)
		if err != nil {
			return false
		}
		c.Close()
		return true
	}
}

func TestLauncher(t *testing.T) {
	launchertest.Run(t, func(t *testing.T) launchertest.Setup {
		s := must(newService(setup(t)))
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { defer close(done); s.supervise(ctx) }()
		t.Cleanup(func() { cancel(); <-done })
		return launchertest.Setup{
			Service: s,
			Running: func() string {
				var version string
				_ = s.operator(ctx, "GET", "/test", &version)
				return version
			},
			Kill: func() { _ = s.operator(ctx, "POST", "/kill", nil) },
			Work: func() func() bool { return s.work(t) },
		}
	})
}

func TestConnectionDeath(t *testing.T) {
	s := must(newService(setup(t)))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	done := make(chan struct{})
	go func() { defer close(done); s.supervise(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	check(s.Start(ctx))
	running := func(rev int64) launcher.State {
		for {
			state := must(s.State(ctx, rev))
			if state.Phase == launcher.Running {
				return state
			}
			rev = state.Revision
		}
	}
	before := running(0)
	alive := s.work(t)
	_, _ = s.connection(ctx, "crash", launcher.Core{})
	after := running(before.Revision)
	if !alive() || before.Address != after.Address {
		t.Fatal("connection crash interrupted work or changed browser address")
	}
}

func TestLauncherDeath(t *testing.T) {
	target := setup(t)
	s := &service{root: target}
	t.Setenv("HOME", filepath.Dir(target))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	boot := func() *exec.Cmd {
		cmd := exec.Command(filepath.Join(target, "current", "projects"), "serve")
		cmd.Stderr = os.Stderr
		check(cmd.Start())
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Signal(syscall.SIGTERM)
				cmd.Wait()
			}
		})
		return cmd
	}
	start := func(first bool) {
		client := launcher.Dial(filepath.Join(target, launcher.Socket))
		// Wait for the launcher's socket, then use its long poll.
		for {
			if _, err := client.State(ctx, 0); err == nil {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(10 * time.Millisecond):
			}
		}
		if first {
			check(client.Start(ctx))
		}
		var state launcher.State
		for state.Phase != launcher.Running {
			state = must(client.State(ctx, state.Revision))
			if state.Phase == launcher.Failed {
				t.Fatal(state.Problem)
			}
		}
	}
	cmd := boot()
	start(true)
	alive := s.work(t)
	// The two peers see EOF only when their processes exit.
	core := must(net.Dial("unix", filepath.Join(target, "core/operator.sock")))
	defer core.Close()
	host := must(net.Dial("unix", filepath.Join(target, "connection/connection.sock")))
	defer host.Close()
	check(cmd.Process.Kill())
	cmd.Wait()
	for _, c := range []net.Conn{core, host} {
		c.SetReadDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF && !errors.Is(err, syscall.ECONNRESET) {
			t.Fatal("orphan after launcher death", err)
		}
	}
	boot()
	start(false)
	if !alive() {
		t.Fatal("restarting launcher killed the command")
	}
	client := launcher.Dial(filepath.Join(target, launcher.Socket))
	check(client.Stop(ctx))
	var state launcher.State
	for state.Phase != launcher.Stopped {
		state = must(client.State(ctx, state.Revision))
	}
	if alive() {
		t.Fatal("quit missed the running command")
	}
}
