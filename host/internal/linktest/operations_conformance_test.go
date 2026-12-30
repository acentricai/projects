//go:build darwin || linux

package linktest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	m "github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/conformancetest"
	"github.com/acentricai/projects/internal/link/remote"
)

type scenarioStep struct {
	Op, Path, To, Hex, StdinHex, Program, Error string
	ID                                          m.CommandID
	Args                                        []string
	Env                                         map[string]string
	Exit                                        int
	Stream                                      m.OutputStream
	Offset                                      int64
	Online, Follow                              bool
	Port                                        uint16
}

func TestConformanceOperations(t *testing.T) {
	steps := conformancetest.Load[[]scenarioStep](t, "operations")
	if len(steps) == 0 {
		t.Fatal("empty scenario")
	}
	for _, mode := range []string{"local", "remote"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
			defer cancel()
			d := host(t)
			var machine m.Machine = d
			// Refuse test port requests without probing unrelated local services.
			check(t, d.SetPortPolicy(daemon.PortPolicy{Restrict: true}))
			if mode == "remote" {
				machine = connect(t, d)
			}
			root := t.TempDir()
			for index, step := range steps {
				if !t.Run(fmt.Sprintf("%02d-%s", index, step.Op), func(t *testing.T) {
					err := step.run(t, ctx, machine, root)
					if code := remote.ErrorCode(err); code != step.Error {
						t.Fatalf("got %q (%v), want %q", code, err, step.Error)
					}
				}) {
					break
				}
			}
		})
	}
}

func (s scenarioStep) run(t *testing.T, ctx context.Context, d m.Machine, root string) error {
	t.Helper()
	path := filepath.Join(root, s.Path)
	data := conformancetest.Hex(t, s.Hex)
	checkBytes := func(r io.ReadCloser, err error) error {
		if err != nil {
			return err
		}
		if got := readAll(t, r); !bytes.Equal(got, data) {
			t.Fatalf("got %x, want %x", got, data)
		}
		return nil
	}
	var cmd m.Command
	var err error
	opts := m.RunOptions{ID: s.ID, Env: s.Env, Stdin: conformancetest.Hex(t, s.StdinHex), Cwd: root, Wait: 5 * time.Second}
	switch s.Op {
	case "info":
		if info := d.Info(); info.ID == "" || info.Online != s.Online {
			t.Fatal(info)
		}
		return nil
	case "write":
		return put(ctx, d, path, bytes.NewReader(data))
	case "read":
		return checkBytes(d.OpenFile(ctx, path, s.Offset))
	case "rename":
		return d.Rename(ctx, path, filepath.Join(root, s.To))
	case "remove":
		return d.Remove(ctx, path)
	case "output":
		return checkBytes(d.OpenOutput(ctx, s.ID, m.OutputOptions{Stream: s.Stream, Offset: s.Offset, Follow: s.Follow}))
	case "bash":
		cmd, err = d.Bash(ctx, s.Program, opts)
	case "exec":
		cmd, err = d.Exec(ctx, s.Program, s.Args, opts)
	case "wait":
		cmd, err = d.WaitCommand(ctx, s.ID, 5*time.Second)
	case "dial":
		conn, err := d.DialLoopback(ctx, s.Port)
		if err == nil {
			conn.Close()
		}
		return err
	case "openTerminal":
		term, err := d.OpenTerminal(ctx, m.TerminalOptions{Command: s.Program, Cwd: root})
		if err != nil {
			return err
		}
		defer term.Close()
		stop := context.AfterFunc(ctx, func() { term.Close() })
		defer stop()
		got, err := io.ReadAll(term)
		if err != nil {
			return err
		}
		exit, err := term.Wait(ctx)
		if err == nil && (exit != s.Exit || !bytes.Equal(got, data)) {
			t.Fatalf("exit %d output %x", exit, got)
		}
		return err
	default:
		t.Fatal("unknown operation", s.Op)
	}
	if err != nil {
		return err
	}
	if cmd.State != m.Exited || cmd.Result == nil || cmd.Result.ExitCode == nil || *cmd.Result.ExitCode != s.Exit || cmd.ID != s.ID {
		t.Fatalf("unexpected command %+v", cmd)
	}
	return nil
}
