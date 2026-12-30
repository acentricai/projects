package test

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// The Manager can answer even if its Machine failed to provision. Bash must
// return the failure, not wait indefinitely or claim an uncertain outcome.
func TestProjectSetup(t *testing.T) {
	t.Setenv("BOAT_API_KEY", "")
	l := newLab(t)
	l.script(t, `[{"steps":[
 {"calls":[{"id":"run","name":"bash","arguments":{"command":"true"}}]},
 {"calls":[{"id":"report","name":"send_message","arguments":{"to":"human","content":"waiting for setup"}}]}]}]`)
	data, err := os.ReadFile(filepath.Join(l.dir, "scripted", "account-id"))
	check(t, err)
	var p api.Project
	in := map[string]any{"name": "New", "size": "small", "manager": map[string]string{"account": string(data), "model": "scripted"}, "grants": map[string]any{string(data): map[string]any{"scripted": api.ModelGrant{}}}}
	check(t, l.request(t, "POST", "/projects", "first-project", in, &p))
	path := fmt.Sprintf("/projects/%s/members/%s", p.ID, p.Manager)
	l.send(t, path, "prompt", "check setup")
	l.waitFor(t, path, "committed", "Machine provisioning failed")
	var history api.Conversation
	check(t, l.request(t, "GET", path+"/messages", "", nil, &history))
	if len(history.Messages) != 2 || history.Messages[1].Content != "waiting for setup" {
		t.Fatal("Manager could not answer")
	}
}
