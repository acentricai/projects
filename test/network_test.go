package test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/internal/link/netstream"
)

type networkPeer struct {
	lab        *lab
	host       api.HostRegistered
	machine    api.AttachedMachine
	network    api.MachineNetwork
	tools, dir string
}

func (p networkPeer) path() string { return "/machines/" + string(p.machine.ID) }
func (p networkPeer) socket() string {
	// Resolve the Host symlink before dialing, just as tools network forward does.
	path := filepath.Join(p.dir, "network.sock")
	if target, err := os.Readlink(path); err == nil {
		return target
	}
	return path
}

// Each Machine runs its own Host. Keep this test's shell profile, binaries,
// state, and request keys separate even when testing several peers together.
func addPeer(t *testing.T, l *lab, mode, network, stateDir string) networkPeer {
	t.Helper()
	dir, err := os.MkdirTemp(l.dir, "peer-")
	check(t, err)
	binary := filepath.Join(dir, "host")
	check(t, os.Link(filepath.Join(bin, "host"), binary))
	p := networkPeer{lab: l, tools: filepath.Join(dir, "tools"), dir: filepath.Join(dir, stateDir)}
	check(t, os.Symlink(binary, p.tools))
	shell := filepath.Join(dir, "profile")
	check(t, os.WriteFile(shell, []byte(`#!/bin/sh
export PROJECT_HOSTNAME=stale PROJECT_PROXY=stale
exec /bin/sh -c "$2"
`), 0700))
	address := "ws://" + l.address + "/machine/connect"
	if mode == "websocket" {
		address = freeAddress(t)
	}
	var key api.CoreKey
	check(t, l.request(t, "GET", "/hosts/key", "", nil, &key))
	out, err := exec.CommandContext(t.Context(), binary, "init", "-state", p.dir, "-core-key", base64.StdEncoding.EncodeToString(key.PublicKey), "-mode", mode, "-address", address).Output()
	check(t, err)
	var reg api.HostRegistration
	check(t, json.Unmarshal(out, &reg))
	if mode == "websocket" {
		reg.Endpoint = "ws://" + address + "/ws"
	}
	check(t, l.request(t, "POST", "/hosts", rand.Text(), reg, &p.host))
	daemon := exec.Command(binary, "run", "-state", p.dir)
	daemon.Env = []string{"SHELL=" + shell}
	daemon.Stderr = os.Stderr
	check(t, daemon.Start())
	t.Cleanup(func() {
		_ = daemon.Process.Signal(syscall.SIGTERM)
		kill := time.AfterFunc(5*time.Second, func() { _ = daemon.Process.Kill() })
		defer kill.Stop()
		if err := daemon.Wait(); err != nil {
			t.Errorf("host: %v", err)
		}
	})
	p.ready(t)
	check(t, l.request(t, "POST", "/machines", rand.Text(), api.AttachMachine{Host: p.host.ID}, &p.machine))
	if network != "" {
		p.network = p.join(t, network)
	}
	return p
}

func (p networkPeer) ready(t *testing.T) {
	t.Helper()
	eventually(t, func() error {
		var list []api.HostStatus
		if err := p.lab.request(t, "GET", "/hosts", "", nil, &list); err != nil {
			return err
		}
		for _, s := range list {
			if s.ID == p.host.ID && s.Ready {
				return nil
			}
		}
		return errors.New("network Host not ready")
	})
}

func (p networkPeer) join(t *testing.T, network string) api.MachineNetwork {
	t.Helper()
	var joined, stored api.MachineNetwork
	check(t, p.lab.request(t, "PUT", p.path()+"/network", "", api.JoinMachineNetwork{ID: network}, &joined))
	check(t, p.lab.request(t, "GET", p.path()+"/network", "", nil, &stored))
	if joined != stored || joined.ID != network || !netstream.ValidHostname(joined.Hostname) {
		t.Fatal("wrong membership", joined, stored)
	}
	return joined
}

func (p networkPeer) expect(t *testing.T, method, suffix string, body any, status int) {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		check(t, json.NewEncoder(&buf).Encode(body))
	}
	req, err := http.NewRequestWithContext(t.Context(), method, "http://core/v1"+p.path()+suffix, &buf)
	check(t, err)
	res, err := p.lab.operator.Do(req)
	check(t, err)
	defer res.Body.Close()
	if res.StatusCode != status {
		t.Fatalf("%s %s: %s, want %d", method, req.URL.Path, res.Status, status)
	}
}

func (p networkPeer) holds(t *testing.T, n int) {
	t.Helper()
	eventually(t, func() error {
		var st api.MachineStatus
		if err := p.lab.request(t, "GET", p.path(), "", nil, &st); err != nil {
			return err
		}
		if st.Active != n {
			return fmt.Errorf("%s: %d active holds, want %d", p.path(), st.Active, n)
		}
		return nil
	})
}

func (p networkPeer) run(t *testing.T, req api.StartCommand) string {
	t.Helper()
	req.Cwd, req.WaitMS, req.TimeoutMS = p.lab.dir, 10000, 8000
	var cmd api.Command
	check(t, p.lab.request(t, "POST", p.path()+"/commands", rand.Text(), req, &cmd))
	if cmd.Result == nil || cmd.Result.ExitCode == nil || *cmd.Result.ExitCode != 0 {
		t.Fatal("network command failed", cmd.State, cmd.Problem)
	}
	return strings.TrimSpace(string(cmd.Result.Tail))
}

func (p networkPeer) toolCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, p.tools, append([]string{"network"}, args...)...)
	cmd.Env = []string{"TOOLS_SOCKET=" + filepath.Join(p.dir, "tools.sock"), "GORACE=atexit_sleep_ms=0"}
	return cmd
}

func (p networkPeer) tool(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	data, err := p.toolCommand(ctx, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("tools network %v: %v: %.240s", args, err, data)
	}
	return strings.TrimSpace(string(data))
}

func (p networkPeer) dial(t *testing.T, addr string, ok bool) net.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	c, err := netstream.Dial(ctx, p.socket(), addr)
	if ctx.Err() != nil || ok != (err == nil) {
		t.Fatalf("dial %s, expected success=%t, err=%v", addr, ok, err)
	}
	if c != nil {
		t.Cleanup(func() { c.Close() })
		check(t, c.SetDeadline(time.Now().Add(8*time.Second)))
	}
	return c
}

func portOf(addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return port
}

func TestMachineNetwork(t *testing.T) {
	t.Parallel()
	c := newLab(t)
	c.boot(t, "core")
	a := addPeer(t, c, "reverse-ws", "a", strings.Repeat("x", 110))
	b := addPeer(t, c, "websocket", "a", "state ?unsafe")
	other := addPeer(t, c, "reverse-ws", "", "state")
	if got := other.run(t, api.StartCommand{Bash: `echo "unassigned:$PROJECT_HOSTNAME"`}); got != "unassigned:" {
		t.Fatalf("profile supplied a stale project hostname: %s", got)
	}
	if err := other.toolCommand(t.Context(), "list").Run(); err == nil {
		t.Fatal("unassigned Machine received a network grant")
	}
	other.expect(t, "PUT", "/network", api.JoinMachineNetwork{ID: "../escape"}, 400)
	other.expect(t, "PUT", "/network", api.JoinMachineNetwork{ID: "pr-" + strings.Repeat("a", 26)}, 403)
	other.network = other.join(t, "b")
	hostname := func(p networkPeer) string { return p.run(t, api.StartCommand{Bash: `echo "$PROJECT_HOSTNAME"`}) }
	if other.join(t, "b") != other.network || hostname(other) != other.network.Hostname {
		t.Fatal("repeated assignment changed hostname")
	}
	other.holds(t, 0)
	other.expect(t, "PUT", "/network", api.JoinMachineNetwork{ID: "a"}, 409)
	for _, args := range [][]string{
		{"hostname"}, {"proxy"}, {"hostname", "--help"}, {"proxy", "--help"}, {"list", "extra"},
		{"expose", "0"}, {"expose", "080"}, {"expose", "65536"}, {"unexpose", "80", "extra"},
		{"expose", "80", "--ensure", ""}, {"expose", "80", "--ensure", "relative.sh"},
		{"expose", "80", "--ensure", "/bad\npath"}, {"expose", "80", "--ensure", "/" + strings.Repeat("a", 4096)},
	} {
		if err := b.toolCommand(t.Context(), args...).Run(); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}

	if hostname(a) != a.network.Hostname || b.network.Hostname == a.network.Hostname {
		t.Fatal("invalid names")
	}
	help := b.tool(t, "--help")
	if strings.Count(help, "  network ") != 4 || strings.Contains(help, "network hostname") || strings.Contains(help, "network proxy") ||
		!strings.Contains(help, "$PROJECT_HOSTNAME") || !strings.Contains(help, "$PROJECT_PROXY") {
		t.Fatalf("unexpected network commands: %s", help)
	}
	if details := b.tool(t, "forward", "--help"); !strings.Contains(details, `--proxy "$PROJECT_PROXY"`) || !strings.Contains(details, "--local 9000") {
		t.Fatal("forward help missing connection examples")
	}
	if got := b.tool(t, "list"); got != fmt.Sprintf(`{"hostname":%q,"ports":[]}`, b.network.Hostname) {
		t.Fatalf("empty network list: %s", got)
	}
	b.tool(t, "expose", "10001")
	b.tool(t, "expose", "999", "--ensure", "/opt/start api.sh")
	if got := b.tool(t, "list"); got != fmt.Sprintf(`{"hostname":%q,"ports":[{"port":999,"ensure":"/opt/start api.sh"},{"port":10001}]}`, b.network.Hostname) {
		t.Fatalf("network list ordering or fields: %s", got)
	}
	b.tool(t, "expose", "999")
	if strings.Contains(b.tool(t, "list"), "ensure") {
		t.Fatal("replacement retained startup script")
	}
	b.tool(t, "unexpose", "999")
	b.tool(t, "unexpose", "10001")
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.Host+r.RequestURI)
	}))
	defer endpoint.Close()
	port := portOf(endpoint.Listener.Addr().String())
	addr := b.network.Hostname + ":" + port
	a.dial(t, addr, false)
	if b.tool(t, "expose", port) != addr {
		t.Fatal("wrong address")
	}
	if strings.Contains(a.tool(t, "list"), b.network.Hostname) {
		t.Fatal("received peer directory")
	}
	other.dial(t, addr, false)
	proxy := func(p networkPeer) string {
		return p.run(t, api.StartCommand{Program: "/bin/sh", Args: []string{"-c", `echo "$PROJECT_PROXY"`}})
	}
	socket := proxy(a)
	if socket != "socks5h://localhost"+a.socket() || proxy(b) != "socks5h://localhost"+b.socket() {
		t.Fatal("long or URL-unsafe state path in proxy")
	}
	if b.run(t, api.StartCommand{Program: "/bin/sh", Args: []string{"-c", `echo "$PROJECT_HOSTNAME"`}}) != b.network.Hostname {
		t.Fatal("missing hostname for Exec")
	}

	cmd := exec.CommandContext(t.Context(), "curl", "--disable", "-fsS", "--noproxy", "", "--max-time", "8", "--proxy", socket, "http://"+addr+"/ok")
	cmd.Env = []string{}
	output, err := cmd.CombinedOutput()
	if err != nil || string(output) != addr+"/ok" {
		t.Fatalf("curl through private hostname: %v %.240s", err, output)
	}
	a.holds(t, 0)
	b.holds(t, 0)
	t.Log("project isolation, default denial, no peer directory and native curl through SOCKS5h")
	stream := a.dial(t, addr, true)
	b.tool(t, "expose", port)
	a.holds(t, 1)
	b.holds(t, 1)
	b.expect(t, "DELETE", "", nil, 409)
	for range 2 {
		if b.tool(t, "unexpose", port) != addr {
			t.Fatal("wrong withdrawal address")
		}
	}
	if _, err := stream.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatal("withdrawal left an active stream")
	}
	b.holds(t, 0)
	a.dial(t, addr, false)

	b.tool(t, "expose", port)
	interrupted := a.dial(t, addr, true)
	c.crash(t)
	if _, err := interrupted.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatal("interrupted stream remained open across Core session loss")
	}
	c.boot(t, "core")
	for _, p := range []networkPeer{a, b, other} {
		p.ready(t)
		check(t, c.request(t, "POST", "/hosts/"+string(p.host.ID)+"/probe", "", nil, nil))
	}
	if hostname(b) != b.network.Hostname {
		t.Fatal("hostname changed")
	}
	other.dial(t, addr, false)
	a.dial(t, addr, true).Close()
	b.holds(t, 0)
	// A foreground local mapping lets an unmodified TCP client connect.
	local := portOf(freeAddress(t))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	fwd := a.toolCommand(ctx, "forward", addr, "--local", local)
	fwd.Stderr = os.Stderr
	out, err := fwd.StdoutPipe()
	check(t, err)
	check(t, fwd.Start())
	defer func() {
		if fwd.ProcessState == nil {
			cancel()
			_ = fwd.Wait()
		}
	}()
	line, err := bufio.NewReader(out).ReadString('\n')
	check(t, err)
	if strings.TrimSpace(line) != "127.0.0.1:"+local {
		t.Fatal("not a loopback forward")
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 6 * time.Second}
	resp, err := client.Get("http://127.0.0.1:" + local + "/forward")
	check(t, err)
	data, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	check(t, err)
	if string(data) != "127.0.0.1:"+local+"/forward" {
		t.Fatal("bad forward")
	}
	b.holds(t, 0)
	// A second local connection gets a fresh relay. Interrupting the
	// foreground forward must release both ends, even when idle.
	idle, err := net.DialTimeout("tcp4", "127.0.0.1:"+local, 2*time.Second)
	check(t, err)
	defer idle.Close()
	b.holds(t, 1)
	check(t, fwd.Process.Signal(os.Interrupt))
	check(t, fwd.Wait())
	check(t, idle.SetReadDeadline(time.Now().Add(2*time.Second)))
	if _, err := idle.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatal("interrupt left an active forward")
	}
	a.holds(t, 0)
	b.holds(t, 0)
	check(t, c.request(t, "DELETE", b.path(), "", nil, nil))
	a.dial(t, addr, false)
	b.expect(t, "GET", "/network", nil, 404)
	t.Log("withdrawal closed both ends, Core restart kept exposure, TCP forwarding worked and removal revoked access")
}

func TestMachineNetworkActivation(t *testing.T) {
	t.Parallel()
	c := newLab(t)
	c.boot(t, "core")
	a := addPeer(t, c, "reverse-ws", "p", "state")
	b := addPeer(t, c, "reverse-ws", "p", "state")
	addr := freeAddress(t)
	port := portOf(addr)
	dir := t.TempDir()
	script := filepath.Join(dir, "on demand.sh")
	runs := filepath.Join(dir, "runs")
	check(t, os.WriteFile(script, []byte(`set -eu
[ "$#" = 0 ]
[ -n "$PROJECT_HOSTNAME" ]
if read -r line; then exit 1; fi
echo once >> "${0%/*}/runs"
sleep 0.4
echo started
`), 0600))
	address := b.tool(t, "expose", port, "--ensure", script)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	const count = 10
	result := make(chan error, count)
	for range count {
		wg.Go(func() {
			conn, err := netstream.Dial(ctx, a.socket(), address)
			if err == nil {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(7 * time.Second))
				_, err = conn.Write([]byte{0, 1, 127, 255})
				if err == nil {
					err = conn.(*net.UnixConn).CloseWrite()
				}
				if err == nil {
					var b []byte
					b, err = io.ReadAll(conn)
					if err == nil && !bytes.Equal(b, []byte{0, 1, 127, 255}) {
						err = fmt.Errorf("wrong echo: %v", b)
					}
				}
			}
			result <- err
		})
	}
	// Delay the service until the startup command has finished successfully.
	// The operator can inspect the receipt but the public network list cannot.
	eventually(t, func() error {
		var jobs []api.Command
		if err := c.request(t, "GET", b.path()+"/commands", "", nil, &jobs); err != nil {
			return err
		}
		if len(jobs) != 1 || jobs[0].ID == "" || jobs[0].Result == nil || string(jobs[0].Result.Tail) != "started\n" {
			return errors.New("missing activation receipt")
		}
		return nil
	})
	ln, err := net.Listen("tcp4", addr)
	check(t, err)
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				data, _ := io.ReadAll(conn)
				_, _ = conn.Write(data)
			}()
		}
	}()
	wg.Wait()
	for range count {
		check(t, <-result)
	}
	data, err := os.ReadFile(runs)
	check(t, err)
	if string(data) != "once\n" {
		t.Fatal("activation duplicated")
	}
	got := b.tool(t, "list")
	want := fmt.Sprintf(`{"hostname":%q,"ports":[{"port":%s,"ensure":%q}]}`, b.network.Hostname, port, script)
	if got != want {
		t.Fatalf("activation metadata leaked or startup path missing: %s", got)
	}
	b.holds(t, 0)
	t.Log("ten callers shared one activation and ten independent binary connections with half-close")
	fail := filepath.Join(dir, "fail.sh")
	check(t, os.WriteFile(fail, []byte(`echo fail >> "${0%/*}/runs"
exit 17
`), 0600))
	bad := b.tool(t, "expose", portOf(freeAddress(t)), "--ensure", fail)
	for range 2 {
		a.dial(t, bad, false)
	}
	data, err = os.ReadFile(runs)
	check(t, err)
	if string(data) != "once\nfail\n" {
		t.Fatal("startup failure had no cooldown")
	}
	a.holds(t, 0)
	b.holds(t, 0)
}

func TestMachineNetworkRecovery(t *testing.T) {
	t.Parallel()
	c := newLab(t)
	c.boot(t, "core")
	a := addPeer(t, c, "reverse-ws", "r", "state")
	b := addPeer(t, c, "reverse-ws", "r", "state")
	addr := freeAddress(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "start.sh")
	gate := filepath.Join(dir, "gate")
	runs := filepath.Join(dir, "runs")
	check(t, os.WriteFile(script, []byte(`echo once >> "${0%/*}/runs"
while ! test -f "${0%/*}/gate"; do sleep 0.1; done
`), 0600))
	defer os.WriteFile(gate, nil, 0600)
	address := b.tool(t, "expose", portOf(addr), "--ensure", script)
	call := func() <-chan error {
		result := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			conn, err := netstream.Dial(ctx, a.socket(), address)
			if conn != nil {
				conn.Close()
			}
			result <- err
		}()
		return result
	}
	waitRuns := func(want string) {
		t.Helper()
		eventually(t, func() error {
			data, err := os.ReadFile(runs)
			if err != nil {
				return err
			}
			if string(data) != want {
				return fmt.Errorf("script log %q, want %q", data, want)
			}
			return nil
		})
	}
	first := call()
	waitRuns("once\n")
	c.crash(t)
	if <-first == nil {
		t.Fatal("incomplete connection survived a Core crash")
	}
	c.boot(t, "core")
	for _, p := range []networkPeer{a, b} {
		p.ready(t)
		check(t, c.request(t, "POST", "/hosts/"+string(p.host.ID)+"/probe", "", nil, nil))
	}
	second := call()
	b.holds(t, 2) // the restored command and the new connection
	ln, err := net.Listen("tcp4", addr)
	check(t, err)
	check(t, os.WriteFile(gate, nil, 0600))
	check(t, <-second)
	// Close the listener immediately. The successful receipt from the
	// previous activation must not prevent an immediate second startup.
	ln.Close()
	b.holds(t, 0)
	waitRuns("once\n")
	third := call()
	waitRuns("once\nonce\n")
	ln, err = net.Listen("tcp4", addr)
	check(t, err)
	defer ln.Close()
	check(t, <-third)
	ln.Close()
	b.holds(t, 0)
	waitRuns("once\nonce\n")
	t.Log("rejoined one in-flight startup after a Core crash and restarted a lost service on the next call")
}
