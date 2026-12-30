//go:build darwin || linux

package daemon

import (
	"os"
	"strconv"
	"testing"
	"time"

	m "github.com/acentricai/projects/internal/link"
)

func benchmarkDaemon(b *testing.B) *Daemon {
	b.Helper()
	d, err := Open(b.TempDir(), os.Args[0])
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { d.Close() })
	return d
}

// Include the real supervisor, handoff, command and durable result.
func BenchmarkExecWait(b *testing.B) {
	d := benchmarkDaemon(b)
	for i := 0; b.Loop(); i++ {
		opts := m.RunOptions{ID: m.CommandID(strconv.Itoa(i)), Wait: 5 * time.Second}
		cmd, err := d.Exec(b.Context(), "/usr/bin/true", nil, opts)
		if err != nil || cmd.State != m.Exited || *cmd.Result.ExitCode != 0 {
			b.Fatal(cmd, err)
		}
	}
}

func BenchmarkExecRetry(b *testing.B) {
	d := benchmarkDaemon(b)
	opts := m.RunOptions{ID: "retry", Stdin: make([]byte, 1<<20), Wait: 5 * time.Second}
	cmd, err := d.Exec(b.Context(), "/usr/bin/true", nil, opts)
	if err != nil || cmd.State != m.Exited {
		b.Fatal(cmd, err)
	}
	for b.Loop() {
		if _, err := d.Exec(b.Context(), "/usr/bin/true", nil, opts); err != nil {
			b.Fatal(err)
		}
	}
}
