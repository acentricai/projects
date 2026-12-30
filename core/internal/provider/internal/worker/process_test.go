package worker

import (
	"context"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestInheritedPipe(t *testing.T) {
	for _, mode := range []string{"exit", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			script := "sleep 15 & echo ready"
			if mode == "cancel" {
				script += "; wait"
			}
			cmd := exec.CommandContext(ctx, "sh", "-c", script)
			in, out, err := Start(cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			defer out.Close()
			data := make([]byte, 6)
			if _, err := io.ReadFull(out, data); err != nil || string(data) != "ready\n" {
				t.Fatal(err, string(data))
			}
			if mode == "cancel" {
				cancel()
			}
			err = in.Wait()
			if (err == nil) != (mode == "exit") {
				t.Fatal(err)
			}
			if err := out.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := out.Read(data); err != io.EOF {
				t.Fatal("child retained protocol pipe", err)
			}
		})
	}
}

// The supervisor keeps the read side of fd 3. Both worker and grandchild
// inherit the writer and deliberately ignore stdin, so EOF proves that the
// entire group exited after an uncatchable application crash.
func TestParentDeath(t *testing.T) {
	if os.Getenv("WORKER_CRASH_TEST") == "1" {
		cmd := exec.Command("/bin/sh", "-c", "sleep 15 & echo ready >&3; wait")
		cmd.ExtraFiles = []*os.File{os.NewFile(3, "witness")}
		_, _, err := Start(cmd)
		if err != nil {
			t.Fatal(err)
		}
		ready := os.NewFile(4, "ready")
		if _, err := ready.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		t.Fatal("missed kill")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	goRead, goWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer goRead.Close()
	defer goWrite.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	app := exec.CommandContext(ctx, exe, "-test.run=^TestParentDeath$")
	app.Env = append(os.Environ(), "WORKER_CRASH_TEST=1")
	app.ExtraFiles = []*os.File{w, goRead}
	if err := app.Start(); err != nil {
		t.Fatal(err)
	}
	w.Close()
	goRead.Close()
	if err := r.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	data := make([]byte, 6)
	if _, err := io.ReadFull(r, data); err != nil || string(data) != "ready\n" {
		t.Fatal(string(data), err)
	}
	if _, err := goWrite.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	if err := app.Wait(); err == nil || app.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatal(err)
	}
	if _, err := r.Read(data); err != io.EOF {
		t.Fatal("orphan still alive", err)
	}
}
