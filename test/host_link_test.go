package test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/coder/websocket"
)

// A real Core executes its fixed connectivity command, which calls back over
// the authenticated tools socket. Neither Gateway nor a provider is running.
func TestCoreConnectivity(t *testing.T) {
	dir, err := os.MkdirTemp("", "core-link")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	addr := freeAddress(t)
	client := filepath.Join(dir, "client.sock")
	startCore := func() *exec.Cmd { return start(t, "core", "-state", dir, "-client", client, "-inbound", addr) }
	core := startCore()
	operator := onSocket(filepath.Join(dir, "operator.sock"))
	const hosts = "http://core/v1/hosts"
	get := func(url string, into any) error {
		res, err := operator.Get(url)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return errors.New(res.Status)
		}
		return json.NewDecoder(res.Body).Decode(into)
	}
	var key api.CoreKey
	eventually(t, func() error { return get(hosts+"/key", &key) })
	res, err := onSocket(client).Get(hosts + "/key")
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("client socket leaked Host API")
	}

	// Install into a private directory so the test cannot collide with another
	// Host test or pick up the system tools command.
	binary := filepath.Join(dir, "host")
	data, err := os.ReadFile(filepath.Join(bin, "host"))
	check(t, err)
	check(t, os.WriteFile(binary, data, 0700))
	check(t, os.Symlink(binary, filepath.Join(dir, "tools")))
	post := func(path, key string, data []byte, want int) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "POST", hosts+path, bytes.NewReader(data))
		check(t, err)
		r.Header.Set(api.KeyHeader, key)
		res, err := operator.Do(r)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s: %s", path, res.Status)
		}
	}
	var regs []api.HostRegistration
	for _, mode := range []string{"reverse-ws", "websocket"} {
		state := filepath.Join(dir, mode)
		address := "ws://" + addr + "/machine/connect"
		if mode == "websocket" {
			address = freeAddress(t)
		}
		out, err := exec.Command(binary, "init", "-state", state, "-core-key", base64.StdEncoding.EncodeToString(key.PublicKey), "-mode", mode, "-address", address).Output()
		check(t, err)
		var reg api.HostRegistration
		check(t, json.Unmarshal(out, &reg))
		if mode == "websocket" {
			reg.Endpoint = "ws://" + address + "/link?route=private"
			out, err = json.Marshal(reg)
			check(t, err)
		}
		post("", mode, out, 200)
		post("", mode, out, 200)
		post("", mode+"-duplicate", out, 409)
		post("/"+string(reg.ID)+"/probe", "", nil, 503)
		host := exec.Command(binary, "run", "-state", state)
		host.Env = []string{"SHELL=/bin/false"}
		check(t, host.Start())
		t.Cleanup(func() { host.Process.Kill(); host.Wait() })
		regs = append(regs, reg)
	}
	probe := func() {
		eventually(t, func() error {
			var data json.RawMessage
			if err := get(hosts, &data); err != nil {
				return err
			}
			if bytes.Contains(data, []byte("private")) || bytes.Contains(data, []byte("public_key")) {
				t.Fatal("status disclosed private registration data")
			}
			var list []api.HostStatus
			check(t, json.Unmarshal(data, &list))
			if len(list) != len(regs) {
				return errors.New("missing Hosts")
			}
			for _, st := range list {
				if !st.Ready {
					return errors.New("Host not ready")
				}
			}
			return nil
		})
		for _, reg := range regs {
			post("/"+string(reg.ID)+"/probe", "", nil, 204)
			socket, err := os.Readlink(filepath.Join(dir, reg.Mode, "tools.sock"))
			check(t, err)
			res, err := onSocket(socket).Get(hosts)
			check(t, err)
			res.Body.Close()
			if res.StatusCode != 404 {
				t.Fatal("tools exposed the operator API")
			}
		}
	}
	probe()

	// Stop one command between exec and its callback. The very same
	// process must be able to use the republished socket after a Core crash.
	tools := filepath.Join(dir, "tools")
	check(t, os.Remove(tools))
	check(t, os.WriteFile(tools, []byte(`#!/bin/sh
cd "${0%/*}" || exit 1
: > started
until test -f resume; do sleep .02; done
./tools "$@" > reply
`), 0700))
	interrupted := make(chan error, 1)
	go func() {
		res, err := operator.Post(hosts+"/"+string(regs[0].ID)+"/probe", "", nil)
		if err == nil {
			res.Body.Close()
		}
		interrupted <- err
	}()
	eventually(t, func() error { _, err := os.Stat(filepath.Join(dir, "started")); return err })
	check(t, os.Remove(tools))
	check(t, os.Symlink(binary, tools))
	check(t, core.Process.Kill())
	_ = core.Wait()
	if <-interrupted == nil {
		t.Fatal("probe completed before command was released")
	}
	startCore()
	probe()
	check(t, os.WriteFile(filepath.Join(dir, "resume"), nil, 0600))
	eventually(t, func() error {
		reply, err := os.ReadFile(filepath.Join(dir, "reply"))
		if err != nil {
			return err
		}
		if string(reply) != "pong\n" {
			return errors.New("no callback after restart")
		}
		return nil
	})

	for _, reg := range regs {
		path := "/" + string(reg.ID)
		req, err := http.NewRequestWithContext(t.Context(), "DELETE", hosts+path, nil)
		check(t, err)
		res, err := operator.Do(req)
		check(t, err)
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatal(res.Status)
		}
		post(path+"/probe", "", nil, 404)
		eventually(t, func() error {
			_, err := os.Lstat(filepath.Join(dir, reg.Mode, "tools.sock"))
			if os.IsNotExist(err) {
				return nil
			}
			return errors.New("revoked endpoint still visible")
		})
	}
}

// Exercise the Boat direction over loopback. Reopen Core's side of the link
// from disk, then kill the Host process while following the same command.
func TestMachineHost(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	state := filepath.Join(t.TempDir(), "host")
	binPath := filepath.Join(bin, "host")
	addr := freeAddress(t)
	coreDir := t.TempDir()
	key, err := identity.Open(coreDir)
	check(t, err)
	out, err := exec.Command(binPath, "init", "-state", state, "-core-key", base64.StdEncoding.EncodeToString(key.Peer().PublicKey), "-mode", "websocket", "-address", addr).Output()
	check(t, err)
	var reg api.HostRegistration
	check(t, json.Unmarshal(out, &reg))
	peer, err := identity.PeerFromKey(reg.PublicKey)
	check(t, err)
	check(t, key.TrustMachine(ctx, peer.MachineID(), peer, ""))
	shell := filepath.Join(t.TempDir(), "shell")
	check(t, os.WriteFile(shell, []byte(`#!/bin/sh
 test "$1" = "-ilc" || exit 1
 echo 'login banner'
 export PROFILE_TEST="first=1
second"
 export BOAT_TOKEN=discard
 export PATH="/profile/bin:$PATH"
 exec /bin/sh -c "$2"
`), 0700))
	runHost := func() *exec.Cmd {
		cmd := exec.Command(binPath, "run", "-state", state)
		cmd.Env = []string{"SHELL=" + shell, "FROM_PROVISIONER=discard"}
		check(t, cmd.Start())
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
		return cmd
	}
	host := runHost()
	open := func() *remote.ManagedMachine {
		core, err := identity.Open(coreDir)
		check(t, err)
		h, err := remote.Track(ctx, core, peer, remote.State{Info: link.Info{ID: peer.MachineID()}}, func(context.Context, remote.State) error { return nil }, func(setup context.Context) (net.Conn, error) {
			ws, _, err := websocket.Dial(setup, "ws://"+addr, nil)
			if err != nil {
				return nil, err
			}
			return websocket.NetConn(ctx, ws, websocket.MessageBinary), nil
		})
		check(t, err)
		t.Cleanup(func() { h.Close() })
		check(t, h.WaitOnline(ctx))
		return h
	}
	h := open()
	profile, err := h.Bash(ctx, `test -z "$BOAT_TOKEN$FROM_PROVISIONER" && [[ "$TOOLS_SOCKET" == */tools.sock ]] && [[ "$PATH" == *"/profile/bin:"* ]] && printf '%s' "$PROFILE_TEST"`, link.RunOptions{ID: "profile", Wait: 5 * time.Second})
	check(t, err)
	if profile.Result == nil || string(profile.Result.Tail) != "first=1\nsecond" {
		t.Fatal("login environment not preserved or not filtered")
	}
	term, err := h.OpenTerminal(ctx, link.TerminalOptions{Command: `printf '%s' "$PROFILE_TEST"`})
	check(t, err)
	defer term.Close()
	text, err := io.ReadAll(term)
	check(t, err)
	if !bytes.Equal(bytes.ReplaceAll(text, []byte("\r"), nil), profile.Result.Tail) {
		t.Fatal("terminal and command environments differ")
	}
	dir := t.TempDir()
	const script = `echo run >> runs; printf one; until test -f second; do sleep .02; done; printf two; until test -f third; do sleep .02; done; printf three`
	cmd, err := h.Bash(ctx, script, link.RunOptions{ID: "once", Cwd: dir, Timeout: 15 * time.Second})
	check(t, err)
	read := func(r io.Reader, want string) {
		t.Helper()
		b := make([]byte, len(want))
		_, err := io.ReadFull(r, b)
		check(t, err)
		if string(b) != want {
			t.Fatalf("got %q want %q", b, want)
		}
	}
	r, err := h.OpenOutput(ctx, cmd.ID, link.OutputOptions{Follow: true})
	check(t, err)
	read(r, "one")
	check(t, h.Close())
	check(t, r.Close())
	check(t, os.WriteFile(filepath.Join(dir, "second"), nil, 0600))
	h = open()
	r, err = h.OpenOutput(ctx, cmd.ID, link.OutputOptions{Follow: true, Offset: 3})
	check(t, err)
	defer r.Close()
	read(r, "two")
	check(t, host.Process.Kill())
	_ = host.Wait()
	check(t, os.WriteFile(filepath.Join(dir, "third"), nil, 0600))
	runHost()
	tail, err := io.ReadAll(r)
	check(t, err)
	if string(tail) != "three" {
		t.Fatalf("resume got %q", tail)
	}
	result, err := h.WaitCommand(ctx, cmd.ID, 3*time.Second)
	check(t, err)
	data, err := os.ReadFile(filepath.Join(dir, "runs"))
	check(t, err)
	if result.State != link.Exited || string(data) != "run\n" {
		t.Fatal("command did not finish once")
	}
}
