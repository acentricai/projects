package test

import (
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
)

// Keep both TCP connections open but stop forwarding packets. This is not a
// clean disconnect: the remote peer has to detect its own missing replies.
func blackhole(t *testing.T, dest string) (string, *atomic.Bool) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	t.Cleanup(func() { ln.Close() })
	drop := new(atomic.Bool)
	forward := func(dst, src net.Conn) {
		defer src.Close()
		defer dst.Close()
		b := make([]byte, 32<<10)
		for {
			n, err := src.Read(b)
			if n != 0 && !drop.Load() {
				if _, err := dst.Write(b[:n]); err != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}
	go func() {
		for {
			host, err := ln.Accept()
			if err != nil {
				return
			}
			core, err := net.Dial("tcp", dest)
			if err != nil {
				host.Close()
				return
			}
			go forward(core, host)
			go forward(host, core)
		}
	}()
	return ln.Addr().String(), drop
}

func TestMachineLiveness(t *testing.T) {
	for _, kind := range []string{"frozen", "blackhole", "fork"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			l := newLab(t)
			l.boot(t, "core")
			var drop *atomic.Bool
			if kind == "blackhole" {
				l.address, drop = blackhole(t, l.address)
			}
			m := l.attach(t, l.install(t))
			base := "/machines/" + string(m.ID)
			wait := func(ready bool, problem string) {
				t.Helper()
				var st api.MachineStatus
				for deadline := time.Now().Add(time.Minute); ; time.Sleep(200 * time.Millisecond) {
					st = api.MachineStatus{}
					check(t, l.request(t, "GET", base, "", nil, &st))
					if st.Ready == ready && st.Problem == problem {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("want ready=%t problem=%s, got %+v", ready, problem, st)
					}
				}
			}
			wait(true, "")
			reason := "host_timeout"
			var recover func()
			switch kind {
			case "frozen":
				check(t, l.host.Process.Signal(syscall.SIGSTOP))
				recover = func() { check(t, l.host.Process.Signal(syscall.SIGCONT)) }
			case "blackhole":
				drop.Store(true)
				recover = func() { drop.Store(false) }
			case "fork":
				// Hang the supervisor executable, leaving the daemon and link alive.
				// Swap the private path, never modify the shared test binary.
				path := filepath.Join(l.dir, "host")
				check(t, os.Rename(path, path+".good"))
				check(t, os.WriteFile(path, []byte("#!/bin/sh\nexec /bin/sleep 90\n"), 0700))
				reason = "process_start"
				recover = func() { check(t, os.Rename(path+".good", path)) }
			}
			var uncertain api.Command
			q := api.StartCommand{Bash: "exit 41", WaitMS: 60000}
			if kind == "frozen" {
				// Bytes can enter the socket without reaching a supervisor. Do not
				// report success or add the requested minute to the lost reply.
				l.operator.Timeout = 45 * time.Second
				check(t, l.request(t, "POST", base+"/commands", "ambiguous", q, &uncertain))
				if uncertain.Problem != "outcome_unknown" || uncertain.ID == "" {
					t.Fatal(uncertain)
				}
			}
			wait(false, reason)
			if err := l.request(t, "POST", base+"/commands", "unsent", api.StartCommand{Bash: "exit 12"}, nil); err == nil {
				t.Fatal("accepted command while unresponsive")
			}
			var list []api.Command
			check(t, l.request(t, "GET", base+"/commands", "", nil, &list))
			if (uncertain.ID == "" && len(list) != 0) || (uncertain.ID != "" && (len(list) != 1 || list[0].ID != uncertain.ID)) {
				t.Fatal(list)
			}
			recover()
			wait(true, "")
			if uncertain.ID != "" {
				var replay api.Command
				check(t, l.request(t, "POST", base+"/commands", "ambiguous", q, &replay))
				if replay.ID != uncertain.ID {
					t.Fatal("repeated ambiguous command", replay)
				}
			}
			var cmd api.Command
			check(t, l.request(t, "POST", base+"/commands", "after", api.StartCommand{Bash: "exit 12", WaitMS: 5000}, &cmd))
			if cmd.Result == nil || cmd.Result.ExitCode == nil || *cmd.Result.ExitCode != 12 {
				t.Fatal(cmd)
			}
		})
	}
}
