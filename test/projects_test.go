package test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// The Manager can change only the description and future setup script.
// A real Bash must authenticate each tools request to Core.
func TestProjectLifecycle(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	cmd := `set -e
if tools project update --name changed; then exit 1; fi
if tools project get --project other; then exit 1; fi
if tools project update --description -; then exit 1; fi
if tools project machine-setup update; then exit 1; fi
printf 'New title\n' | tools --stdin project update --description -
printf 'temporary\n' | tools --stdin project machine-setup update
if printf 'secret' | tools --stdin project machine-setup update --clear; then exit 1; fi
tools project machine-setup update --clear
test -z "$(tools project machine-setup get)"
printf 'echo private\n' | tools --stdin project machine-setup update
tools project machine-setup get > saved
tools project get > summary
printf 'tested-%s' settings`
	l.script(t, fmt.Sprintf(`[{"steps":[{"calls":[{"id":"settings","name":"bash","arguments":{"command":%q,"cwd":%q,"timeout":30,"wait":12}}]}]}]`, cmd, l.dir))
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "settings", "configure")
	l.waitFor(t, path, "committed", "tested-settings")
	data, err := os.ReadFile(filepath.Join(l.dir, "summary"))
	check(t, err)
	var summary map[string]any
	check(t, json.Unmarshal(data, &summary))
	machine, ok := summary["machine"].(map[string]any)
	if len(summary) != 5 || !ok || len(machine) != 4 || machine["has_setup_script"] != true || machine["size"] != "small" || summary["description"] != "New title\n" || summary["name"] != "Join" {
		t.Fatal("incorrect or excessive project details")
	}
	data, err = os.ReadFile(filepath.Join(l.dir, "saved"))
	check(t, err)
	if string(data) != "echo private\n" {
		t.Fatal("wrong raw setup")
	}
	var settings api.MachineDefaults
	check(t, l.request(t, "GET", "/projects/"+summary["id"].(string)+"/machines", "", nil, &settings))
	if settings.Script != string(data) || settings.Revision != 5 {
		t.Fatal("changed the wrong settings")
	}
	eventually(t, func() error {
		return l.request(t, "DELETE", "/projects/"+summary["id"].(string), "", api.DeleteProject{Name: "Join"}, nil)
	})
	var projects []api.Project
	check(t, l.request(t, "GET", "/projects", "", nil, &projects))
	if len(projects) != 0 {
		t.Fatal("project still visible after deletion")
	}
}

// The first transaction stops the team but destroys nothing. A killed Core
// leaves the team intact and archived. Retrying needs no separate resume.
func TestInterruptedProjectDeletion(t *testing.T) {
	t.Setenv("BOAT_API_KEY", "")
	l := newLab(t)
	l.script(t, `[{"steps":[{"say":"started"},{"wait":true}]}]`, "-stop-at", "workflows/delete/after-archive")
	manager := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(manager, "/members/")
	var m api.Member
	check(t, l.request(t, "GET", manager, "", nil, &m))
	var child api.Member
	check(t, l.request(t, "POST", project+"/members", "hire", api.CreateMember{Content: "get started", Choice: m.Choice}, &child))
	l.waitFor(t, project+"/members/"+string(child.ID), "active", "started")
	remove := func() error { return l.request(t, "DELETE", project, "", api.DeleteProject{Name: "Join"}, nil) }
	_ = remove()
	l.stopped(t)
	l.script(t, `[]`)
	var list []api.Member
	check(t, l.request(t, "GET", project+"/members", "", nil, &list))
	if len(list) != 2 || !list[0].Archived || !list[1].Archived {
		t.Fatal("partial archive after restart")
	}
	eventually(t, remove)
	check(t, remove())
	var projects []api.Project
	check(t, l.request(t, "GET", "/projects", "", nil, &projects))
	if len(projects) != 0 {
		t.Fatal("the project was not deleted")
	}
}
