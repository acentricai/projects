package test

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
)

func (l *lab) stopped(t *testing.T) {
	t.Helper()
	// The stop must be the one inside Core, not a timeout or a startup error.
	proc := l.core.Process
	expired := time.AfterFunc(15*time.Second, func() { _ = proc.Signal(syscall.SIGTERM) })
	defer expired.Stop()
	err := l.core.Wait()
	if l.core.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("did not hit stop point: %v", err)
	}
}

// putImage writes the WebP fixture and returns its expected tool-result digest.
func (l *lab) putImage(t *testing.T) string {
	t.Helper()
	image, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	check(t, err)
	check(t, os.WriteFile(filepath.Join(l.dir, "test.webp"), image, 0600))
	return "2ac20b93428e4103b88f12c4b4761fb11ee21e5cb3418122dee47bf309f46b9e"
}

// The first two calls cannot finish unless they run concurrently. The
// third finishes on the Host with Core offline. Then kill Core a second
// time as soon as the image notice has been stored, still behind pause.
func TestNativeToolsRestart(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	digest := l.putImage(t)
	l.script(t, fmt.Sprintf(`[{"when":"parallel","steps":[
 {"calls":[
 {"id":"one","name":"bash","arguments":{"cwd":%[1]q,"command":"touch a; until test -f b; do sleep .02; done; echo alpha","wait":8,"timeout":10}},
 {"id":"two","name":"bash","arguments":{"cwd":%[1]q,"command":"touch b; until test -f a; do sleep .02; done; echo beta","wait":8,"timeout":10}}]},
 {"calls":[{"id":"three","name":"bash","arguments":{"cwd":%[1]q,"command":"until test -f open; do sleep .02; done; show test.webp && echo background-done; touch closed","wait":0,"timeout":20}}]},
 {"finish":"started"}]}]`, l.dir))
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "start", "parallel")
	all := l.waitFor(t, path, "committed", "started")
	if len(all) != 8 || !strings.Contains(string(all[3].Event), "alpha") || !strings.Contains(string(all[4].Event), "beta") || !strings.Contains(string(all[6].Event), "background") {
		t.Fatal("wrong parallel tool results")
	}
	check(t, l.request(t, "POST", path+"/pause", "", nil, nil))
	l.crash(t)
	check(t, os.WriteFile(filepath.Join(l.dir, "open"), nil, 0600))
	eventually(t, func() error { _, err := os.Stat(filepath.Join(l.dir, "closed")); return err })
	l.script(t, `[]`, "-stop-at", "commands/deliver/after-commit")
	l.stopped(t)
	l.script(t, `[]`)
	check(t, l.request(t, "POST", path+"/resume", "", nil, nil))
	all = l.waitFor(t, path, "committed", digest)
	if len(all) != 10 || !strings.Contains(string(all[8].Event), "background-done") {
		t.Fatal("missing or duplicate completion")
	}
}

// A fresh Core can use the same provider profile, but its script does no
// more work. This distinguishes Core retries from a new model decision.
func TestRecoveryCoreCrash(t *testing.T) {
	const send = `{"calls":[{"id":"reply","name":"send_message","arguments":{"to":"human","content":"original reply"}}]}`
	const waiting = `{"say":"waiting"}`
	for _, tc := range []struct {
		point, steps, outcome, text string
		delivered                   bool
	}{
		{"loop/prepare/after-create", send, "committed", "Done", false},
		{"loop/begin/after-save", send, "committed", "Done", false},
		{"loop/event/before-save", send, "committed", "Done", false},
		{"loop/event/after-save", send, "committed", "Turn interrupted", false},
		{"loop/tool/before-call", send, "committed", "Turn interrupted", false},
		{"tools/message/after-send", send, "committed", "Message already delivered", true},
		{"loop/tool/after-call", send, "committed", "Message already delivered", true},
		{"store/write/before-commit", send, "committed", "Sent m2", true},
		{"store/write/after-commit", send, "committed", "Sent m2", true},
		{"loop/steer/after-save", waiting + `,{"steer":true}`, "committed", "steering input", false},
		{"loop/steer/after-send", waiting + `,{"steer":true}`, "committed", "steering input", false},
		{"loop/run/returned", send, "committed", "Done", true},
		{"loop/settle/after-status", send, "committed", "Done", true},
		{"loop/settle/after-commit", send, "committed", "Done", true},
		{"loop/settle/after-uncertain", `{"lost":"recovered answer"}`, "adopted", "recovered answer", false},
		{"loop/adopt/after-save", `{"lost":"recovered answer"}`, "adopted", "recovered answer", false},
		{"loop/adopt/after-provider", `{"lost":"recovered answer"}`, "adopted", "recovered answer", false},
		{"loop/undo/after-intent", waiting + `,{"wait":true}`, "committed", "Done", false},
		{"loop/undo/after-provider", waiting + `,{"wait":true}`, "committed", "Done", false},
		{"loop/undo/after-save", waiting + `,{"wait":true}`, "committed", "Done", false},
	} {
		t.Run(tc.point, func(t *testing.T) {
			t.Parallel()
			l := newLab(t)
			steps := tc.steps
			point := tc.point
			if strings.HasPrefix(point, "store/") {
				// Kill around the first event after the message was delivered.
				steps += fmt.Sprintf(`,{"arm":%q}`, point)
				point = ""
			}
			l.script(t, `[{"steps":[`+steps+`]}]`, "-stop-at", point)
			path := l.create(t, l.attach(t, l.install(t)))
			// A killed process may not have answered the triggering request.
			_ = l.request(t, "POST", path+"/messages", "initial", api.SendMessage{Content: "first input"}, nil)
			steer, undo := strings.HasPrefix(point, "loop/steer/"), strings.HasPrefix(point, "loop/undo/")
			if steer || undo {
				l.waitFor(t, path, "active", "waiting")
				if steer {
					_ = l.request(t, "POST", path+"/messages", "steer", api.SendMessage{Content: "steering input"}, nil)
				} else {
					_ = l.request(t, "POST", path+"/pause", "", nil, nil)
				}
			}
			l.stopped(t)
			l.script(t, `[]`)
			first := l.send(t, path, "initial", "first input")
			if steer {
				l.send(t, path, "steer", "steering input")
			}
			if undo {
				check(t, l.request(t, "POST", path+"/resume", "", nil, nil))
			}
			all := l.waitFor(t, path, tc.outcome, tc.text)
			// Each original input occurs in exactly one settled prompt. Rolled back
			// prompts stay in the transcript but do not count as deliveries.
			var input, second, answers int
			for _, e := range all {
				if e.Outcome == "rolled_back" {
					continue
				}
				if e.Outcome != tc.outcome {
					t.Fatalf("unexpected %s turn", e.Outcome)
				}
				raw := string(e.Event)
				if strings.Contains(raw, "first input") {
					input++
				}
				if strings.Contains(raw, "steering input") {
					second++
				}
				if strings.Contains(raw, `"kind":"assistant_message"`) {
					answers++
				}
			}
			if input != 1 || (steer && second != 1) || answers != 1 {
				t.Fatalf("got %d inputs, %d steers, %d answers", input, second, answers)
			}
			var page api.Conversation
			check(t, l.request(t, "GET", path+"/messages", "", nil, &page))
			want := 1
			if steer || tc.delivered {
				want++
			}
			if len(page.Messages) != want || page.Messages[0].ID != first.ID || tc.delivered && page.Messages[1].Content != "original reply" {
				t.Fatal("wrong stored messages")
			}
			// Without a reply there is exactly one reminder, wherever Core stopped.
			eventually(t, func() error {
				_, reminders := l.turns(t, path)
				if tc.delivered && len(reminders) == 0 || !tc.delivered && len(reminders) == 1 && slices.Contains(slices.Collect(maps.Values(reminders)), "committed") {
					return nil
				}
				return fmt.Errorf("%d reminders: %v", len(reminders), reminders)
			})
		})
	}
}

// Missing native history is neither evidence of a commit nor permission
// to roll back. Resuming (even on a cold Core) must not re-send the input.
func TestMissingNativeHistory(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, `[{"steps":[{"missing":true}]}]`, "-stop-at", "loop/settle/after-uncertain")
	path := l.create(t, l.attach(t, l.install(t)))
	_ = l.request(t, "POST", path+"/messages", "initial", api.SendMessage{Content: "unsettled"}, nil)
	l.stopped(t)
	l.script(t, `[]`)
	eventually(t, func() error {
		var page api.Conversation
		check(t, l.request(t, "GET", path+"/messages", "", nil, &page))
		if stop := page.Member.Stop; stop == nil || stop.Reason != api.StopChecking || !stop.Resume {
			return errors.New("did not stop after checking missing native evidence")
		}
		return nil
	})
	if all := l.transcript(t, path); len(all) != 1 || all[0].Outcome != "uncertain" {
		t.Fatal("unexpected replay, commit or rollback")
	}
}

// The saved command ID, not another launch, drives recovery. Notice and
// acknowledgement now share a transaction; cover the old lost-ack race
// by stopping on both sides of that commit.
func TestNativeLostAck(t *testing.T) {
	for _, tc := range []struct {
		point, state, notice string
	}{
		{"commands/start/before-claim", "", "action may already have run"},
		{"commands/start/after-claim", "lost", "Outcome unknown"},
		{"commands/dispatch/before-send", "lost", "Outcome unknown"},
		{"commands/dispatch/after-send", "exited", "completed-�on-host"},
		{"commands/observe/before-wait", "exited", "completed-�on-host"},
		{"commands/observe/after-wait", "exited", "completed-�on-host"},
		{"commands/deliver/before-commit", "exited", "completed-�on-host"},
		{"commands/deliver/after-commit", "exited", "completed-�on-host"},
	} {
		t.Run(tc.point, func(t *testing.T) {
			t.Parallel()
			l := newLab(t)
			// NUL is legal on stdout but must not poison the input queue.
			l.script(t, fmt.Sprintf(`[{"when":"start","steps":[{"calls":[{"id":"work","name":"bash","arguments":{"command":"echo launch >> marker; until test -f release; do sleep .02; done; printf 'completed-\\000on-host\\n' ","cwd":%q,"wait":0,"timeout":25}}]}]}]`, l.dir), "-stop-at", tc.point)
			m := l.attach(t, l.install(t))
			path := l.create(t, m)
			_ = l.request(t, "POST", path+"/messages", "initial", api.SendMessage{Content: "start"}, nil)
			release := func() { check(t, os.WriteFile(filepath.Join(l.dir, "release"), nil, 0600)) }
			// Keep the command alive through observation, or finish it on the far
			// side of Core's crash, according to which checkpoint is under test.
			complete := tc.point == "commands/observe/after-wait" || strings.HasPrefix(tc.point, "commands/deliver/")
			if complete {
				l.waitFor(t, path, "committed", "background")
				release()
			}
			l.stopped(t)
			if !complete {
				release()
			}
			l.script(t, `[]`)
			l.waitForHost(t)
			l.send(t, path, "initial", "start")
			all := l.waitFor(t, path, "committed", tc.notice)
			var cmds []api.Command
			check(t, l.request(t, "GET", "/machines/"+string(m.ID)+"/commands", "", nil, &cmds))
			if tc.state == "" {
				if len(cmds) != 0 {
					t.Fatal("launched after dying before claim")
				}
			} else if len(cmds) != 1 || cmds[0].State != tc.state {
				t.Fatalf("want one %s command, got %d", tc.state, len(cmds))
			}
			marker, err := os.ReadFile(filepath.Join(l.dir, "marker"))
			if tc.state == "exited" {
				check(t, err)
				if string(marker) != "launch\n" {
					t.Fatal("wrong launch count")
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("unexpected Host effect")
			}
			deliveries := 0
			for _, e := range all {
				if e.Outcome != "committed" && e.Outcome != "rolled_back" {
					t.Fatal("unsettled turn", e.Outcome)
				}
				if e.Outcome == "committed" && strings.Contains(string(e.Event), tc.notice) {
					deliveries++
				}
			}
			if deliveries != 1 {
				t.Fatal("notice deliveries", deliveries)
			}
		})
	}
}
