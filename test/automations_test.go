package test

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A real Host installs an event rule. Its own outgoing notice must not fire
// it. An incoming message must; the command then needs the owner's CLI rights.
func TestAutomationExecution(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	script := `set -eo pipefail
 tools event types | grep -q message.sent
 tools event list --after e0 | grep -q message.sent
 tools automation create --name notify --event message.sent --bash 'read -r input; test -n "$input" && tools message send human notified' | grep -q notify
 tools message send human ready`
	command, err := json.Marshal(script)
	check(t, err)
	l.script(t, fmt.Sprintf(`[
 {"when":"setup","steps":[{"calls":[{"id":"rule","name":"bash","arguments":{"command":%s,"timeout":10,"wait":8}}]},{"finish":"Done"}]},
 {"when":"fire","steps":[{"finish":"Done"}]}]`, command))
	path := l.create(t, l.attach(t, l.install(t)))
	seen := l.changes(t, path)
	l.send(t, path, "setup", "setup")
	seen("ready")
	eventually(t, func() error {
		entries := l.transcript(t, path)
		if len(entries) == 0 || entries[len(entries)-1].Outcome != "committed" {
			return errors.New("setup not yet committed")
		}
		return nil
	})
	sent := l.send(t, path, "fire", "fire")
	page := seen("notified")
	if len(page.Messages) != 4 || page.Messages[2].ID != sent.ID {
		t.Fatal("wrong message ordering")
	}
}

// A stop inside timer admission must leave the timer due. A stop after
// command dispatch must rejoin the result, never repeat the script.
func TestAutomationRestart(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	marker := filepath.Join(l.dir, "count")
	script := fmt.Sprintf(`tools automation create --name timer --in 500ms --bash 'echo fired >> %s'`, marker)
	command, err := json.Marshal(script)
	check(t, err)
	l.script(t, fmt.Sprintf(`[{"when":"setup","steps":[{"calls":[{"id":"rule","name":"bash","arguments":{"command":%s,"timeout":10,"wait":8}}]},{"finish":"Done"}]}]`, command), "-stop-at", "automations/timer/admitted")
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "setup", "setup")
	l.stopped(t)
	l.script(t, `[]`, "-stop-at", "automations/script/started")
	l.stopped(t)
	l.script(t, `[{"when":"query","steps":[{"calls":[{"id":"history","name":"bash","arguments":{"command":"id=$(tools automation list | grep -o 'au-[a-z2-7]*' | head -1); until tools automation history \"$id\" r1 | grep -q succeeded; do sleep .05; done; tools message send human settled","timeout":8,"wait":7}}]},{"finish":"Done"}]}]`)
	l.waitForHost(t)
	seen := l.changes(t, path)
	l.send(t, path, "query", "query")
	seen("settled")
	count, err := os.ReadFile(marker)
	check(t, err)
	if string(count) != "fired\n" {
		t.Fatal("wrong number of launches")
	}
}
