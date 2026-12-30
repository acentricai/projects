package test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A real Host watches while Core restarts. The replayable cursor closes the
// gap even if the new message lands before the Host has reconnected.
func TestEventCLI(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	script := `set -eo pipefail
 tools event types | grep -q message.sent
 tools event list --type message.sent --limit 1 > page
 cursor=$(sed -n 's/.*"cursor":"\(e[0-9]*\)".*/\1/p' page)
 test -n "$cursor"
 touch watching
 tools event watch --after "$cursor" --type message.sent --once > next
 mv next delivered`
	command, err := json.Marshal(script)
	check(t, err)
	l.script(t, fmt.Sprintf(`[{"when":"watch","steps":[{"calls":[{"id":"shell","name":"bash","arguments":{"cwd":%q,"command":%s,"timeout":30,"wait":0}}]},{"finish":"Started"}]}]`, l.dir, command))
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "start", "watch")
	l.waitFor(t, path, "committed", "Started")
	eventually(t, func() error { _, err := os.Stat(filepath.Join(l.dir, "watching")); return err })
	l.crash(t)
	l.script(t, `[{"steps":[{"finish":"Done"}]}]`)
	l.send(t, path, "next", "private text")
	var data []byte
	eventually(t, func() error { var err error; data, err = os.ReadFile(filepath.Join(l.dir, "delivered")); return err })
	var event struct {
		Type string
		Data struct{ ID string }
	}
	check(t, json.Unmarshal(data, &event))
	if event.Type != "message.sent" || event.Data.ID != "m2" || strings.Contains(string(data), "private text") {
		t.Fatal("wrong or private event")
	}
}
