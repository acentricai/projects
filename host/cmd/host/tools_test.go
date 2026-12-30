package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/internal/link/protocol"
)

type brokenPipe struct{}

func (brokenPipe) Read([]byte) (int, error) { return 0, errors.New("input failure") }

func TestLocalCLIHandling(t *testing.T) {
	t.Setenv("TOOLS_SOCKET", filepath.Join(t.TempDir(), "missing.sock"))
	for _, tc := range []struct {
		args   []string
		status int
		want   string
	}{
		{[]string{}, 0, "Usage: tools "},
		{[]string{"help", "--json"}, 1, "cannot reach"},
		{[]string{"--stdin"}, 2, "expected a command"},
		{[]string{"--stdin", "test"}, 1, "could not read stdin"},
		{[]string{"test", "\xff"}, 2, "UTF-8"},
	} {
		var out, stderr bytes.Buffer
		code := runTools(t.Context(), tc.args, brokenPipe{}, &out, &stderr)
		if code != tc.status || !strings.Contains(out.String()+stderr.String(), tc.want) {
			t.Errorf("tools %q got exit %d, stdout %q, stderr %q", tc.args, code, out.String(), stderr.String())
		}
	}
	// Without --stdin, a CLI in a shell loop must leave the loop's input alone.
	in := strings.NewReader("next item")
	runTools(t.Context(), []string{"ping"}, in, io.Discard, io.Discard)
	if in.Len() != len("next item") {
		t.Fatal("unexpected stdin read")
	}
}

func TestStdinLimit(t *testing.T) {
	var stderr bytes.Buffer
	input := io.LimitReader(zeroes{}, protocol.MaxData+1)
	if code := runTools(t.Context(), []string{"--stdin", "sample"}, input, io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), "16 MiB") {
		t.Fatalf("got %d %s", code, stderr.String())
	}
}

type zeroes struct{}

func (zeroes) Read(p []byte) (int, error) { clear(p); return len(p), nil }

func TestToolsWire(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "tools-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "tools.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TOOLS_SOCKET", sock)
	t.Setenv(protocol.InvocationEnv, "command")
	args := []string{"test", "--stdin", "two words", "", "line\nbreak"}
	server := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req protocol.Request
		if r.Method != http.MethodPost || r.URL.Path != protocol.ToolsPath || !protocol.Decode(r.Body, &req) || req.Invocation != "command" || !slices.Equal(req.Args, args) {
			t.Error("invalid tools request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		code := 255
		if req.Stdin == nil {
			code = 0
		}
		json.NewEncoder(w).Encode(protocol.Result{ExitCode: code, Stdout: req.Stdin, Stderr: []byte{0xff, 0}})
	})}
	go server.Serve(ln)
	defer server.Close()
	for _, data := range [][]byte{nil, {}, {0xff, 0, 'a'}} {
		command := args
		want := 0
		if data != nil {
			command = append([]string{"--stdin"}, args...)
			want = 255
		}
		var out, stderr bytes.Buffer
		got := runTools(t.Context(), command, bytes.NewReader(data), &out, &stderr)
		if got != want || !bytes.Equal(out.Bytes(), data) || stderr.String() != "\xff\x00" {
			t.Errorf("stdin %#v: got exit %d, stdout %q, stderr %q", data, got, out.Bytes(), stderr.Bytes())
		}
	}
}
