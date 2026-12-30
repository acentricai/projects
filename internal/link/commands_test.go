package link

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func wantInvalid(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
	if strings.Contains(err.Error(), "sensitive") {
		t.Fatal("validation error leaked input")
	}
}

func wantValid(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func TestExecution(t *testing.T) {
	opts := RunOptions{
		ID: "build", Cwd: "~/repo", Wait: time.Second, Timeout: time.Minute,
		Stdin: []byte{0, 255}, Env: map[string]string{"VALUE": "a=b"},
	}
	wantValid(t, ValidateBash("printf 'hello'", opts))
	wantValid(t, ValidateExec("printf", []string{"%s", "", "a b", "$HOME"}, opts))
	wantValid(t, RunOptions{ID: "detach"}.Validate())
	wantInvalid(t, ValidateBash("  ", opts))
	wantInvalid(t, ValidateBash("sensitive\x00", opts))
	wantInvalid(t, ValidateExec("", nil, opts))
	wantInvalid(t, ValidateExec("sensitive\x00", nil, opts))
	wantInvalid(t, ValidateExec("echo", []string{"sensitive\x00"}, opts))
	for _, bad := range []RunOptions{
		{}, {ID: " "}, {ID: "bad\x00"}, {ID: "a", Wait: -1}, {ID: "a", Timeout: -1},
		{ID: "a", Cwd: "relative"}, {ID: "a", Env: map[string]string{"": "sensitive"}},
		{ID: "a", Env: map[string]string{"sensitive=value": ""}},
		{ID: "a", Env: map[string]string{"TOKEN": "sensitive\x00"}},
	} {
		wantInvalid(t, bad.Validate())
	}
}

func TestCommandStates(t *testing.T) {
	code := 17
	for _, c := range []Command{
		{ID: "a", State: Starting},
		{ID: "a", State: Running},
		{ID: "a", State: Exited, Result: &CommandResult{ExitCode: &code}},
		{ID: "a", State: Stopped, Result: &CommandResult{StoppedBy: StopRequested}},
		{ID: "a", State: Stopped, Result: &CommandResult{StoppedBy: StopTimeout, ExitCode: &code}},
		{ID: "a", State: Stopped, Result: &CommandResult{StoppedBy: StopOutputLimit, Bytes: MaxOutputBytes}},
		{ID: "a", State: Lost, Result: &CommandResult{}},
	} {
		wantValid(t, c.Validate())
		if c.State.Done() != (c.Result != nil) {
			t.Errorf("unexpected finality for %s", c.State)
		}
	}
	for _, c := range []Command{
		{State: Starting},
		{ID: "a", State: "unknown"},
		{ID: "a", State: Running, Result: &CommandResult{}},
		{ID: "a", State: Exited},
		{ID: "a", State: Exited, Result: &CommandResult{}},
		{ID: "a", State: Exited, Result: &CommandResult{ExitCode: &code, StoppedBy: StopTimeout}},
		{ID: "a", State: Lost, Result: &CommandResult{ExitCode: &code}},
		{ID: "a", State: Stopped, Result: &CommandResult{StoppedBy: "unknown"}},
	} {
		wantInvalid(t, c.Validate())
	}
}

func TestOutput(t *testing.T) {
	wantValid(t, OutputOptions{}.Validate())
	wantValid(t, OutputOptions{Stream: Stdout, Offset: 123, Follow: true}.Validate())
	wantValid(t, OutputOptions{Stream: Stderr}.Validate())
	wantInvalid(t, OutputOptions{Stream: "unknown"}.Validate())
	wantInvalid(t, OutputOptions{Offset: -1}.Validate())
	result := CommandResult{Bytes: MaxTailBytes, Tail: make([]byte, MaxTailBytes)}
	cmd := Command{ID: "a", State: Lost, Result: &result}
	wantValid(t, cmd.Validate())
	for _, bad := range []CommandResult{
		{Lines: -1}, {Duration: -1}, {Bytes: -1},
		{Tail: []byte("longer than reported")},
		{Tail: make([]byte, MaxTailBytes+1), Bytes: MaxTailBytes + 1},
	} {
		cmd.Result = &bad
		wantInvalid(t, cmd.Validate())
	}
}

func TestCommandFiles(t *testing.T) {
	code := 0
	r := &CommandResult{ExitCode: &code}
	cmd := Command{ID: "a", State: Exited, Result: r}
	for range MaxCommandFiles {
		r.Files = append(r.Files, CommandFile{Path: "/job/files/a", Size: 1})
	}
	wantValid(t, cmd.Validate())
	r.Files = append(r.Files, CommandFile{Path: "/job/files/b"})
	wantInvalid(t, cmd.Validate())
	r.Files = []CommandFile{{Path: "relative"}}
	wantInvalid(t, cmd.Validate())
	r.Files = []CommandFile{{Path: "/job/files/a", Size: -1}}
	wantInvalid(t, cmd.Validate())
}
