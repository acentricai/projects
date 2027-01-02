package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/internal/link/linktest"
)

// A lab has its own Core state, address and installation. Programs are built
// once in TestMain. No mutable state, sockets or working files are shared.
type lab struct {
	dir, address string
	core, host   *exec.Cmd
	shell        string        // Of the Host. It sets HOME for a test that writes there.
	distance     time.Duration // One way between Core and the Host.
	browsers     string        // The address for browsers.
	operator     *http.Client
}

func newLab(t *testing.T) *lab {
	t.Helper()
	dir, err := os.MkdirTemp("", "join") // short enough for Unix sockets
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	c := onSocket(filepath.Join(dir, "operator.sock"))
	c.Timeout = 15 * time.Second
	t.Cleanup(c.CloseIdleConnections)
	return &lab{dir: dir, address: freeAddress(t), browsers: freeAddress(t), operator: c}
}

func (l *lab) boot(t *testing.T, program string, extra ...string) {
	t.Helper()
	args := []string{"-state", l.dir, "-inbound", l.address, "-listen", l.browsers, "-origin", "http://" + l.browsers}
	l.core = start(t, program, append(args, extra...)...)
	eventually(t, func() error { return l.request(t, "GET", "/status", "", nil, &api.Status{}) })
}

func (l *lab) crash(t *testing.T) {
	t.Helper()
	check(t, l.core.Process.Kill())
	_ = l.core.Wait()
}

func (l *lab) request(t *testing.T, method, path, key string, body, out any) error {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		check(t, json.NewEncoder(&buf).Encode(body))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://core/v1"+path, &buf)
	check(t, err)
	if key != "" {
		req.Header.Set(api.KeyHeader, key)
	}
	res, err := l.operator.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var e api.Error
		_ = json.NewDecoder(res.Body).Decode(&e)
		return fmt.Errorf("%s %s: %s (%s)", method, path, res.Status, e.Code)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(res.Body).Decode(out)
}

func (l *lab) install(t *testing.T) api.HostRegistered {
	t.Helper()
	var key api.CoreKey
	check(t, l.request(t, "GET", "/hosts/key", "", nil, &key))
	binary := filepath.Join(l.dir, "host")
	check(t, os.Link(filepath.Join(bin, "host"), binary))
	for _, name := range []string{"tools", "show"} {
		check(t, os.Symlink(binary, filepath.Join(l.dir, name)))
	}
	state := filepath.Join(l.dir, "host-state")
	address := l.address
	if l.distance > 0 {
		address = linktest.Distance(t, address, l.distance)
	}
	data, err := exec.Command(binary, "init", "-state", state, "-core-key", base64.StdEncoding.EncodeToString(key.PublicKey), "-mode", "reverse-ws", "-address", "ws://"+address+"/machine/connect").Output()
	check(t, err)
	var host api.HostRegistered
	check(t, l.request(t, "POST", "/hosts", "registration "+state, json.RawMessage(data), &host))
	daemon := exec.Command(binary, "run", "-state", state)
	daemon.Env = []string{"SHELL=/bin/false"} // do not source the developer's startup files
	if l.shell != "" {
		daemon.Env = []string{"SHELL=" + l.shell}
	}
	check(t, daemon.Start())
	l.host = daemon
	t.Cleanup(func() {
		if daemon.ProcessState == nil {
			daemon.Process.Kill()
			daemon.Wait()
		}
	})
	l.waitForHost(t)
	return host
}

func (l *lab) waitForHost(t *testing.T) {
	t.Helper()
	eventually(t, func() error {
		var list []api.HostStatus
		if err := l.request(t, "GET", "/hosts", "", nil, &list); err != nil {
			return err
		}
		if len(list) == 0 || slices.ContainsFunc(list, func(h api.HostStatus) bool { return !h.Ready }) {
			return errors.New("Host not ready")
		}
		return nil
	})
}

func (l *lab) attach(t *testing.T, h api.HostRegistered) api.AttachedMachine {
	t.Helper()
	var m api.AttachedMachine
	check(t, l.request(t, "POST", "/machines", "attachment "+string(h.ID), api.AttachMachine{Host: h.ID}, &m))
	return m
}

// Tools can call back into Core while Core waits on this same Host. The
// operator has no agent identity, so discovery reveals no agent commands.
func TestAgentCLI(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.boot(t, "core")
	h := l.install(t)
	m := l.attach(t, h)
	launch := func() api.Command {
		var st api.Command
		req := api.StartCommand{Bash: `set -e; tools ping; tools help --json; echo run >>marker`, Cwd: l.dir, WaitMS: 5000, TimeoutMS: 10000}
		check(t, l.request(t, "POST", "/machines/"+string(m.ID)+"/commands", "probe", req, &st))
		if st.State != "exited" || st.Result == nil || *st.Result.ExitCode != 0 || string(st.Result.Tail) != "pong\n[]\n" {
			t.Fatalf("unexpected probe: %s %s", st.State, st.Problem)
		}
		return st
	}
	first := launch()
	l.crash(t)
	l.boot(t, "core")
	if l.attach(t, h) != m || launch().ID != first.ID {
		t.Fatal("replay changed identity")
	}
	data, err := os.ReadFile(filepath.Join(l.dir, "marker"))
	check(t, err)
	if string(data) != "run\n" {
		t.Fatal("executed command more than once")
	}
}
