package linktest

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acentricai/projects/internal/link"
)

func TestCommands(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m, ctx := new(Machine), t.Context()
		start := func(script string) (link.Command, error) {
			return m.Bash(ctx, script, link.RunOptions{ID: "a"})
		}
		if c, err := start("make"); err != nil || c.State != link.Running {
			t.Fatal(c, err)
		}
		if _, err := start("make"); err != nil || m.Starts() != 1 {
			t.Fatal("a repeated request started again", err)
		}
		if _, err := start("rm"); !errors.Is(err, link.ErrConflict) {
			t.Fatal(err)
		}
		if err := m.ForgetCommand(ctx, "a"); !errors.Is(err, link.ErrConflict) {
			t.Fatal(err)
		}
		go func() { time.Sleep(time.Hour); m.Finish("a", 3, "one\ntwo\n") }()
		if c, err := m.WaitCommand(ctx, "a", time.Minute); err != nil || c.State != link.Running {
			t.Fatal(c, err)
		}
		c, err := m.WaitCommand(ctx, "a", 2*time.Hour)
		if err != nil || c.Validate() != nil || *c.Result.ExitCode != 3 || c.Result.Lines != 2 {
			t.Fatal(c, err)
		}
		r, err := m.OpenOutput(ctx, "a", link.OutputOptions{Offset: 4})
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := io.ReadAll(r); string(b) != "two\n" {
			t.Fatalf("%q", b)
		}
		m.SetOnline(false)
		if _, err := m.WaitCommand(ctx, "a", 0); !errors.Is(err, link.ErrOffline) || m.Info().Online {
			t.Fatal(err)
		}
		m.SetOnline(true)
		if err := m.ForgetCommand(ctx, "a"); err != nil {
			t.Fatal(err)
		}
		if _, err := m.WaitCommand(ctx, "a", 0); !errors.Is(err, link.ErrNotFound) {
			t.Fatal(err)
		}
	})
}

func TestRefusedAndLostReply(t *testing.T) {
	m := &Machine{BeforeStart: func(context.Context, link.CommandID) error { return link.ErrDenied }}
	if _, err := m.Bash(t.Context(), "make", link.RunOptions{ID: "a"}); !errors.Is(err, link.ErrDenied) || m.Starts() != 0 {
		t.Fatal(err)
	}
	m.BeforeStart = nil
	m.AfterStart = func(context.Context, link.CommandID) error { return link.ErrOffline }
	if _, err := m.Bash(t.Context(), "make", link.RunOptions{ID: "a"}); !errors.Is(err, link.ErrOffline) {
		t.Fatal(err)
	}
	if c, err := m.WaitCommand(t.Context(), "a", 0); err != nil || c.State != link.Running || m.Starts() != 1 {
		t.Fatal(c, err)
	}
}
