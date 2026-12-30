package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
)

func TestScript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "play.json")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{`[{"steps":[{"finsh":"bad"}]}]`, `[{"steps":[{"wait":true,"finish":"bad"}]}]`, `[{"steps":[{"calls":[{"name":"bash"}]}]}]`} {
		write(bad)
		if _, err := readScript(path); err == nil {
			t.Fatal("accepted invalid script")
		}
	}
	write(`[{"when":"hi","steps":[{"calls":[{"name":"send_message","id":"m","arguments":{"to":"human","content":"Hi"}}]},{"finish":"goodbye"}]}]`)
	play, err := readScript(path)
	if err != nil {
		t.Fatal(err)
	}
	p := scripted.New(play.play)
	defer p.Close()
	s, err := p.CreateSession(t.Context(), provider.SessionConfig{Model: scripted.Model, ID: "s"})
	if err != nil {
		t.Fatal(err)
	}
	var called string
	h := provider.Handlers{OnToolCall: func(ctx context.Context, c provider.ToolCall) (provider.ToolResult, error) {
		called = string(c.Arguments)
		return provider.ToolResult{}, nil
	}}
	r, err := s.Run(t.Context(), provider.RunRequest{RunID: "r", Input: "hi"}, h)
	if err != nil || r.Text != "goodbye" || called != `{"to":"human","content":"Hi"}` {
		t.Fatal(r, err, called)
	}
}
