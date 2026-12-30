package test

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func (l *lab) stopped(t *testing.T) {
	t.Helper()
	// The stop must be the one inside Core, not a timeout or a startup error.
	expired := time.AfterFunc(15*time.Second, func() { _ = l.core.Process.Signal(syscall.SIGTERM) })
	defer expired.Stop()
	err := l.core.Wait()
	if l.core.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("did not hit stop point: %v", err)
	}
}

// The first two calls cannot finish unless they run concurrently. The
// third finishes on the Host with Core offline. Then kill Core a second
// time as soon as the image notice has been stored, still behind pause.
func TestNativeToolsRestart(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	image, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	check(t, err)
	check(t, os.WriteFile(filepath.Join(l.dir, "test.webp"), image, 0600))
	const digest = "2ac20b93428e4103b88f12c4b4761fb11ee21e5cb3418122dee47bf309f46b9e"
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
