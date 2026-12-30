package test

import (
	"encoding/json"
	"errors"
	"fmt"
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
