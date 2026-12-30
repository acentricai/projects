package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

func testCommand(path string) Command {
	return Command{
		Path: path, Summary: "Description of " + path, Args: "NAME", Details: "Example usage.",
		Allowed: func(_ context.Context, host id.Host) bool { return host == "permitted" },
		Run: func(_ context.Context, call Call) (protocol.Result, error) {
			return protocol.Result{Stdout: []byte(strings.Join(call.Args, "|"))}, nil
		},
	}
}

func TestRegistration(t *testing.T) {
	r := New()
	if err := r.Register(testCommand("item add")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"", "help", "help item", "daemon start", "bad/name", "foo  bar", "--host", "ping", "item add", "item", "item add sub"} {
		if err := r.Register(testCommand(path)); err == nil {
			t.Errorf("accepted invalid or conflicting path %q", path)
		}
	}
	missing := testCommand("item list")
	missing.Allowed = nil
	if err := r.Register(missing); err == nil {
		t.Fatal("accepted command with no authorization check")
	}
	r.Remove("item add")
	if err := r.Register(testCommand("item")); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoveryAndInvocation(t *testing.T) {
	r := New()
	for _, path := range []string{"item update", "item list", "item files read"} {
		if err := r.Register(testCommand(path)); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) protocol.Result {
		t.Helper()
		res, err := r.Execute(t.Context(), "permitted", protocol.Request{Args: args})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	var list []struct {
		Path    string
		Args    string
		Details string
	}
	res := run("help", "item", "--json")
	if err := json.Unmarshal(res.Stdout, &list); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range list {
		paths = append(paths, c.Path)
		if c.Args != "NAME" || c.Details != "Example usage." {
			t.Fatal("missing usage metadata")
		}
	}
	if !slices.Equal(paths, []string{"item files read", "item list", "item update"}) {
		t.Fatalf("unexpected discovery order or scope: %q", paths)
	}
	for _, a := range [][]string{{"help", "item", "files", "read"}, {"item", "files", "read", "--help"}} {
		res := run(a...)
		if res.ExitCode != 0 || !strings.Contains(string(res.Stdout), "Usage: tools item files read NAME") {
			t.Fatalf("unexpected usage: %s", res.Stdout)
		}
	}
	for _, a := range [][]string{{"item list"}, {"item", "file"}, {"item", "unknown"}, {"help", "item", "files", "read", "extra"}, {"ping", "unexpected"}} {
		if res := run(a...); res.ExitCode != 2 || len(res.Stderr) == 0 || len(res.Stdout) != 0 {
			t.Errorf("expected usage failure for %q", a)
		}
	}
	res = run("item", "list", "--json", "--", "--help")
	if string(res.Stdout) != "--json|--|--help" {
		t.Fatalf("modified argument vector: %q", res.Stdout)
	}
}

func TestExplicitEmptyStdin(t *testing.T) {
	r := New()
	cmd := testCommand("sample input")
	cmd.Stdin = true
	cmd.Run = func(_ context.Context, call Call) (protocol.Result, error) {
		if call.Stdin == nil {
			return protocol.Result{ExitCode: 3}, nil
		}
		return protocol.Result{}, nil
	}
	if err := r.Register(cmd); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args  []string
		input []byte
		code  int
	}{
		{[]string{"sample", "input"}, nil, 3},
		{[]string{"sample", "input"}, []byte{}, 0},
		{[]string{"ping"}, []byte{}, 2},
	} {
		res, err := r.Execute(t.Context(), "permitted", protocol.Request{Args: tc.args, Stdin: tc.input})
		if err != nil || res.ExitCode != tc.code {
			t.Errorf("%v: exit %d, %v", tc.args, res.ExitCode, err)
		}
	}
}

func TestDynamicGroup(t *testing.T) {
	r := New()
	group := testCommand("dynamic")
	opened := 0
	visible := true
	group.Children = func(ctx context.Context, host id.Host, next string) ([]Command, error) {
		opened++
		// Registration from the callback should not deadlock.
		r.Remove("unused")
		if Invocation(ctx) != "scope" || host != "permitted" {
			t.Fatal("wrong caller")
		}
		child := testCommand("dynamic test")
		child.Allowed = func(context.Context, id.Host) bool { return visible }
		return []Command{child}, nil
	}
	if r.Register(group) == nil {
		t.Fatal("command and group both registered")
	}
	group.Run = nil
	if err := r.Register(group); err != nil {
		t.Fatal(err)
	}
	exec := func(host id.Host, args ...string) protocol.Result {
		t.Helper()
		out, err := r.Execute(t.Context(), host, protocol.Request{Args: args, Invocation: "scope"})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if !strings.Contains(string(exec("permitted", "help").Stdout), "dynamic") || exec("denied", "dynamic").ExitCode != 2 || opened != 0 {
		t.Fatal("eager or unauthorized expansion")
	}
	if string(exec("permitted", "dynamic", "test", "a b", "", "--", "-h").Stdout) != "a b||--|-h" || opened != 1 {
		t.Fatal("changed arguments")
	}
	visible = false
	if string(exec("permitted", "help", "dynamic", "--json").Stdout) != "[]\n" || exec("permitted", "dynamic", "test").ExitCode != 2 || opened != 3 {
		t.Fatal("stale command")
	}
}
