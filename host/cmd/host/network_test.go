package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link/netstream"
	"github.com/acentricai/projects/internal/link/protocol"
)

const destination = "abcdefghijklmnopqrstuvwxyz.project.internal:8080"

func networkTools(t *testing.T, grant func() bool) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "forward-") // short Unix sockets on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "tools.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLS_SOCKET", socket)
	t.Setenv(protocol.InvocationEnv, "agent")
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req protocol.Request
		if !protocol.Decode(r.Body, &req) {
			t.Error("invalid tools request")
			return
		}
		var result protocol.Result
		switch {
		case slices.Equal(req.Args, []string{"network", "list"}) && req.Invocation == "":
			if !grant() {
				result.ExitCode = 1
				result.Stderr = []byte("private")
			}
		case len(req.Args) == 3 && req.Args[0] == "network" && req.Args[1] == "forward" && (req.Args[2] == "--help" || req.Args[2] == "-h") && req.Invocation == "agent":
			result.Stdout = []byte("forward help")
		default:
			t.Error("unexpected tools request")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(result)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return dir
}

func TestForwardChecksMembershipBeforeSyntax(t *testing.T) {
	var grants atomic.Int32
	networkTools(t, func() bool { return grants.Add(1) > 1 })
	for _, tc := range []struct {
		args   []string
		status int
		output string
	}{
		{[]string{"--help"}, 0, "forward help"},
		{[]string{"-h"}, 0, "forward help"},
		{nil, 1, "tools: project network unavailable\n"},
		{nil, 2, "tools: expected network forward HOST:PORT --local PORT\n"},
		{[]string{"example.org:80", "--local", "8080"}, 2, "tools: invalid private address or local port\n"},
		{[]string{destination, "--local", "0"}, 2, "tools: invalid private address or local port\n"},
	} {
		var out bytes.Buffer
		args := append([]string{"network", "forward"}, tc.args...)
		if code := runTools(t.Context(), args, nil, &out, &out); code != tc.status || out.String() != tc.output {
			t.Errorf("%q: exit %d: %s", args, code, out.String())
		}
	}
	if grants.Load() != 4 {
		t.Error("expected one membership check per non-help request")
	}
}

func TestForwardSignal(t *testing.T) {
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			dir := networkTools(t, func() bool { return true })
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			tools := filepath.Join(dir, "tools")
			if err := os.Symlink(exe, tools); err != nil {
				t.Fatal(err)
			}
			reserve, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			addr := reserve.Addr().String()
			_, port, _ := net.SplitHostPort(addr)
			reserve.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, tools, "network", "forward", destination, "--local", port)
			cmd.Env = []string{"TOOLS_SOCKET=" + filepath.Join(dir, "tools.sock"), "GORACE=atexit_sleep_ms=0"}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			output, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cancel()
					cmd.Wait()
				}
			}()
			line, err := bufio.NewReader(output).ReadString('\n')
			if err != nil || strings.TrimSpace(line) != addr {
				t.Fatalf("listener: %q, %v", line, err)
			}

			// No upstream until a client connects. Signal with one active
			// connection and a second still waiting for its own SOCKS reply.
			ln, err := net.Listen("unix", filepath.Join(dir, "network.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			deadline, _ := ctx.Deadline()
			ln.(*net.UnixListener).SetDeadline(deadline)
			var peers []net.Conn
			for i := range 2 {
				local, err := net.DialTimeout("tcp4", addr, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer local.Close()
				remote, err := ln.Accept()
				if err != nil {
					t.Fatal(err)
				}
				defer remote.Close()
				local.SetDeadline(deadline)
				remote.SetDeadline(deadline)
				name, p, err := netstream.Request(remote)
				if err != nil || name != strings.TrimSuffix(destination, ":8080") || p != 8080 {
					t.Fatal("wrong destination", err)
				}
				peers = append(peers, local, remote)
				if i == 0 {
					if err := netstream.Reply(remote, 0); err != nil {
						t.Fatal(err)
					}
					if _, err := local.Write([]byte{0xff}); err != nil {
						t.Fatal(err)
					}
					var got [1]byte
					if _, err := io.ReadFull(remote, got[:]); err != nil || got[0] != 0xff {
						t.Fatal("missing data", err)
					}
				}
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil || stderr.Len() != 0 {
				t.Fatalf("stop: %v, %s", err, stderr.String())
			}
			for _, c := range peers {
				if _, err := c.Read(make([]byte, 1)); err != io.EOF {
					t.Fatalf("forward did not close: %v", err)
				}
			}
		})
	}
}
