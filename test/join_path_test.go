package test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func (l *lab) script(t *testing.T, scenes string, extra ...string) {
	t.Helper()
	file := filepath.Join(l.dir, "play.json")
	check(t, os.WriteFile(file, []byte(scenes), 0600))
	l.boot(t, "core-dev", append([]string{"-script", file}, extra...)...)
}

func (l *lab) create(t *testing.T, m api.AttachedMachine) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(l.dir, "scripted", "account-id"))
	check(t, err)
	var project api.Project
	in := map[string]any{"name": "Join", "machine": m.ID, "manager": map[string]string{"account": string(data), "model": "scripted"}, "grants": map[string]any{string(data): map[string]any{"scripted": api.ModelGrant{}}}}
	check(t, l.request(t, "POST", "/projects", "first-project", in, &project))
	return fmt.Sprintf("/projects/%s/members/%s", project.ID, project.Manager)
}

func (l *lab) send(t *testing.T, path, key, text string) api.Message {
	t.Helper()
	var m api.Message
	check(t, l.request(t, "POST", path+"/messages", key, api.SendMessage{Content: text}, &m))
	return m
}

// transcript leaves out the turns in which the agent is only reminded to reply. Most
// scripts here don't, see TestForgottenReply.
func (l *lab) transcript(t *testing.T, path string) []api.Entry {
	t.Helper()
	all, reminders := l.turns(t, path)
	return slices.DeleteFunc(all, func(e api.Entry) bool { return reminders[string(e.Run)] != "" })
}

// turns also returns the outcome of each turn that only has a reminder.
func (l *lab) turns(t *testing.T, path string) (all []api.Entry, reminders map[string]string) {
	t.Helper()
	check(t, l.request(t, "GET", path+"/transcript", "", nil, &all))
	reminders = map[string]string{}
	for _, e := range all {
		if !strings.Contains(string(e.Event), "without sending the human a message since") {
			continue
		}
		var origins []json.RawMessage
		if check(t, json.Unmarshal(e.Origins, &origins)); len(origins) == 1 {
			reminders[string(e.Run)] = e.Outcome
		}
	}
	return all, reminders
}

// Read conversation snapshots only in response to a change on the stream.
func (l *lab) changes(t *testing.T, path string) func(string) api.Conversation {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", "http://core/v1/changes", nil)
	check(t, err)
	res, err := l.operator.Do(req)
	check(t, err)
	t.Cleanup(func() { res.Body.Close() })
	sc := bufio.NewScanner(res.Body)
	if !sc.Scan() || sc.Text() != "event: start" {
		t.Fatal("missing stream start")
	}
	return func(want string) api.Conversation {
		t.Helper()
		var page api.Conversation
		for sc.Scan() {
			text, ok := strings.CutPrefix(sc.Text(), "data: ")
			if !ok {
				continue
			}
			var c api.Change
			check(t, json.Unmarshal([]byte(text), &c))
			if c.Kind != api.ObjectMember || !strings.HasSuffix(path, "/"+c.ID) {
				continue
			}
			check(t, l.request(t, "GET", path+"/messages", "", nil, &page))
			for _, m := range page.Messages {
				if m.From == api.SenderMember && m.Content == want {
					return page
				}
			}
		}
		t.Fatalf("no %q after %d messages; stop=%+v: %v", want, len(page.Messages), page.Member.Stop, sc.Err())
		return page
	}
}

// A real Host calls Core while Core waits on it. A direct message releases
// the wait, not the command. No Gateway or provider login is involved.
func TestSmoke(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, fmt.Sprintf(`[{"when":"begin","steps":[
 {"calls":[{"id":"shell","name":"bash","arguments":{"cwd":%q,"timeout":12,"wait":10,"command":"set -e; tools message send human --idempotency-key ready running; until test -f release; do sleep .02; done; printf 'completed-%%s' on-host"}}]},
 {"steer":true},
 {"calls":[{"id":"reply","name":"send_message","arguments":{"to":"human","content":"sent after steer"}}]},
 {"finish":"Done"}]}]`, l.dir))
	path := l.create(t, l.attach(t, l.install(t)))
	seen := l.changes(t, path)
	first := l.send(t, path, "start", "begin")
	seen("running")
	l.send(t, path, "second", "steer")
	page := seen("sent after steer")
	if len(page.Messages) != 4 || page.Messages[0].ID != first.ID {
		t.Fatal("unexpected message history")
	}
	check(t, os.WriteFile(filepath.Join(l.dir, "release"), nil, 0600))
	eventually(t, func() error {
		all := l.transcript(t, path)
		raw, err := json.Marshal(all)
		if err != nil {
			return err
		}
		if !strings.Contains(string(raw), `"kind":"steer_message"`) || !strings.Contains(string(raw), "completed-on-host") || all[len(all)-1].Outcome != "committed" {
			return errors.New("steer, completion or commit missing from transcript")
		}
		return nil
	})
}

// The native message path does not acquire a Machine, even before the
// first turn. This also races two retries of exactly the same owner send.
func TestNativeMessageWithoutMachine(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, `[]`)
	path := l.create(t, l.attach(t, l.install(t)))
	l.crash(t)
	check(t, l.host.Process.Kill())
	_ = l.host.Wait()
	l.script(t, `[{"steps":[{"calls":[{"id":"reply","name":"send_message","arguments":{"to":"human","content":"offline"}}]}]}]`)
	seen := l.changes(t, path)
	start := make(chan struct{})
	type result struct {
		m   api.Message
		err error
	}
	both := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			var r result
			r.err = l.request(t, "POST", path+"/messages", "retry", api.SendMessage{Content: "hello"}, &r.m)
			both <- r
		}()
	}
	close(start)
	a, b := <-both, <-both
	check(t, a.err)
	check(t, b.err)
	page := seen("offline")
	if len(page.Messages) != 2 || a.m.ID != b.m.ID || page.Messages[0].ID != a.m.ID {
		t.Fatal("send was not idempotent")
	}
	if err := l.request(t, "POST", path+"/messages", "retry", api.SendMessage{Content: "another request"}, nil); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatal("wrong request under one key", err)
	}
	l.waitFor(t, path, "committed", "Sent m2")
}

func (l *lab) waitFor(t *testing.T, path, outcome, text string) []api.Entry {
	t.Helper()
	var all []api.Entry
	eventually(t, func() error {
		all = l.transcript(t, path)
		for _, e := range all {
			if (outcome == "" || e.Outcome == outcome) && strings.Contains(string(e.Event), text) {
				return nil
			}
		}
		return fmt.Errorf("transcript (%d entries) missing %q (%s)", len(all), text, outcome)
	})
	return all
}

func TestRuntimeControl(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, `[{"when":"previous attempt","steps":[{"finish":"continued"}]},{"steps":[{"say":"waiting"},{"wait":true}]}]`)
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "a", "start")
	l.waitFor(t, path, "active", "waiting")
	check(t, l.request(t, "POST", path+"/pause", "", nil, nil))
	check(t, l.request(t, "POST", path+"/resume", "", nil, nil))
	all := l.waitFor(t, path, "committed", "continued")
	if all[0].Outcome != "rolled_back" || all[0].Run == all[len(all)-1].Run {
		t.Fatal("pause did not stop the original turn")
	}
}

// A command can print arbitrary bytes. Its notice must still reach the model
// and must not permanently block later notices for the same agent.
func TestBinaryCommandNotice(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, `[
 {"when":"first command","steps":[{"calls":[{"id":"one","name":"bash","arguments":{"command":"printf 'a\\000b'","wait":0}}]}]},
 {"when":"next command","steps":[{"calls":[{"id":"two","name":"bash","arguments":{"command":"printf 'later-%s' output","wait":0}}]}]}]`)
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "first", "first command")
	l.waitFor(t, path, "committed", "a\uFFFDb")
	l.send(t, path, "next", "next command")
	l.waitFor(t, path, "committed", "later-output")
}
