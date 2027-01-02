package test

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// A Manager hires a member with the real CLI. The member can think and answer
// although there is no sandbox for it here. After Core has died, the same request
// finds the same member, and the owner sees one with all that has happened to it.
func TestManagerHiresMember(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	hire := fmt.Sprintf(`tools member create --name Worker --account "$(cat %s/scripted/account-id)" --model scripted --message "do the work" --topic --idempotency-key once`, l.dir)
	scene := func(when, script string) string {
		command, err := json.Marshal("set -eo pipefail\n" + script)
		check(t, err)
		return fmt.Sprintf(`{"when":%q,"steps":[{"calls":[{"id":"cli","name":"bash","arguments":{"command":%s,"timeout":10,"wait":8}}]},{"finish":"Done"}]}`, when, command)
	}
	scenes := "[" + strings.Join([]string{
		scene("hire", hire+` | grep -q '"machine_state"'; tools message send human hired`),
		scene("retry", hire+` >/dev/null
 id=$(tools member list | grep -o 'mb-[a-z0-9]*'); test "$(echo "$id" | wc -l)" = 1
 tools member get "$id" | grep -q '"created_by": *"manager"'
 tools member list | grep -q '"topic": *true'; tools member update "$id" --topic=false | grep -q '"topic": *false'
 tools member update "$id" --name Senior --reasoning high | grep -q '"reasoning": *"high"'
 tools member pause "$id" >/dev/null; tools member list --paused | grep -q Senior; tools member resume "$id" >/dev/null
 tools member archive "$id" >/dev/null; tools member list --archived | grep -q Senior
 tools message send human archived`),
		`{"when":"do the work","steps":[{"calls":[{"id":"cli","name":"send_message","arguments":{"to":"human","content":"worked"}}]},{"finish":"Done"}]}`,
	}, ",") + "]"
	l.script(t, scenes)
	path := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(path, "/members/")
	seen := l.changes(t, path)
	l.send(t, path, "hire", "hire")
	seen("hired")
	members := func() (list []api.Member) {
		t.Helper()
		check(t, l.request(t, "GET", project+"/members", "", nil, &list))
		return list
	}
	eventually(t, func() error {
		if list := members(); len(list) != 2 || list[1].Name != "Worker" || list[1].Unread == 0 {
			return io.ErrNoProgress
		}
		return nil
	})
	worker := members()[1].ID
	var did, begin api.Activity
	activity := project + "/members/" + string(worker) + "/activity"
	eventually(t, func() error {
		did = api.Activity{}
		check(t, l.request(t, "GET", activity, "", nil, &did))
		if len(did.Current) > 0 || did.Recent[len(did.Recent)-1].Outcome != "committed" {
			return io.ErrNoProgress
		}
		return nil
	})
	check(t, l.request(t, "GET", activity+"?after=0&limit=1", "", nil, &begin))
	if first := did.Recent[0]; first.Kind != "user_message" || !strings.Contains(first.Text, "do the work") || len(begin.Recent) != 1 || begin.Recent[0] != first {
		t.Fatalf("%+v %+v", did, begin)
	}
	if call := did.Recent[1]; call.Kind != "tool_call" || call.Tool != "send_message" || call.Text != "worked" {
		t.Fatalf("%+v", did)
	}
	l.crash(t)
	l.script(t, scenes)
	l.waitForHost(t)
	seen = l.changes(t, path)
	l.send(t, path, "retry", "retry")
	seen("archived")
	list := members()
	if len(list) != 2 || list[1].ID != worker || list[1].Name != "Senior" || !list[1].Archived || list[1].Choice.Reasoning != "high" {
		t.Fatalf("%+v", list)
	}
	// A message of the owner brings it back.
	l.send(t, project+"/members/"+string(worker), "back", "do the work again")
	eventually(t, func() error {
		if now := members()[1]; now.Archived || now.Unread <= list[1].Unread {
			return io.ErrNoProgress
		}
		return nil
	})
}
