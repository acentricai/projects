package test

import (
	"archive/tar"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

func (l *lab) upload(t *testing.T, project, name, content string) api.Attachment {
	t.Helper()
	res, err := l.operator.Post("http://core/v1"+project+"/attachments?name="+url.QueryEscape(name), "", strings.NewReader(content))
	check(t, err)
	defer res.Body.Close()
	var a api.Attachment
	check(t, json.NewDecoder(res.Body).Decode(&a))
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	return a
}

// The owner sends files with another model, and Core stops before the owner sees
// an answer. The retry has the same result.
func TestOwnerMessages(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	const scenes = `[{"when":"look","steps":[{"calls":[{"id":"r","name":"send_message","arguments":{"to":"human","content":"seen"}}]},{"finish":"done"}]}]`
	l.script(t, scenes)
	path := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(path, "/members/")
	page := func() (c api.Conversation) {
		t.Helper()
		check(t, l.request(t, "GET", path+"/messages", "", nil, &c))
		return c
	}
	file := l.upload(t, project, "a report.pdf", "%PDF")
	old := page().Member.Choice
	next := old
	next.Reasoning = "low" // Creation picks high for this model.
	req := api.SendMessage{Content: "look", Change: &api.ChangeChoice{Before: old, Next: next}}
	req.Attachments = append(req.Attachments, file.ID)
	var first, again api.Message
	check(t, l.request(t, "POST", path+"/messages", "k", req, &first))
	l.crash(t)
	l.script(t, scenes)
	check(t, l.request(t, "POST", path+"/messages", "k", req, &again))
	if first.ID != again.ID || len(again.Attachments) != 1 || again.Attachments[0] != file {
		t.Fatal(first, again)
	}
	eventually(t, func() error {
		if c := page(); c.Member.Unread == 0 {
			return io.ErrNoProgress
		}
		return nil
	})
	c := page()
	if len(c.Messages) != 2 || c.Messages[0].Attachments[0] != file || c.Messages[1].Content != "seen" || c.Member.Unread != c.Messages[1].Number || c.Member.Choice != next {
		t.Fatalf("%+v", c)
	}
	check(t, l.request(t, "PUT", path+"/read", "", api.MarkRead{Number: c.Member.Unread}, nil))
	if page().Member.Unread != 0 {
		t.Fatal("still unread")
	}

	res, err := l.operator.Get("http://core/v1" + project + "/attachments/" + string(file.ID))
	check(t, err)
	defer res.Body.Close()
	if data, err := io.ReadAll(res.Body); err != nil || string(data) != "%PDF" {
		t.Fatal(string(data), err)
	}

	// Another window has an old page open.
	data, err := json.Marshal(api.SendMessage{Content: "x", Change: &api.ChangeChoice{Before: old, Next: next}})
	check(t, err)
	stale, err := http.NewRequestWithContext(t.Context(), "POST", "http://core/v1"+path+"/messages", strings.NewReader(string(data)))
	check(t, err)
	stale.Header.Set(api.KeyHeader, "stale")
	res, err = l.operator.Do(stale)
	check(t, err)
	defer res.Body.Close()
	var e struct {
		Code    api.ErrorCode
		Current api.Member
	}
	check(t, json.NewDecoder(res.Body).Decode(&e))
	if e.Code != api.CodeConflict || e.Current.Choice != next || string(e.Current.ID) != path[strings.LastIndex(path, "/")+1:] {
		t.Fatalf("%+v", e)
	}
}

// The model writes its answer only into the final response. After a reminder it sends it.
func TestForgottenReply(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, `[{"when":"How far","steps":[{"finish":"42 km"}]},
 {"when":"without sending the human a message","steps":[{"calls":[{"id":"r","name":"send_message","arguments":{"to":"human","content":"42 km"}}]},{"finish":"Sent"}]}]`)
	path := l.create(t, l.attach(t, l.install(t)))
	check(t, l.request(t, "POST", path+"/messages", "k", api.SendMessage{Content: "How far is it?"}, nil))
	eventually(t, func() error {
		var c api.Conversation
		check(t, l.request(t, "GET", path+"/messages", "", nil, &c))
		if len(c.Messages) != 2 || c.Messages[1].Content != "42 km" {
			return io.ErrNoProgress
		}
		return nil
	})
}

// With a command in the background there is nothing to report at first. The reminder
// comes after the result.
func TestForgottenResult(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.script(t, fmt.Sprintf(`[{"when":"without sending the human a message","steps":[{"calls":[{"id":"r","name":"send_message","arguments":{"to":"human","content":"42 km"}}]},{"finish":"Sent"}]},
 {"when":"measured","steps":[{"finish":"42 km"}]},
 {"when":"How far","steps":[{"calls":[{"id":"c","name":"bash","arguments":{"cwd":%q,"command":"until test -f open; do sleep .02; done; echo measured","wait":0,"timeout":60}}]},{"finish":"Waiting"}]}]`, l.dir))
	path := l.create(t, l.attach(t, l.install(t)))
	check(t, l.request(t, "POST", path+"/messages", "k", api.SendMessage{Content: "How far is it?"}, nil))
	l.waitFor(t, path, "committed", "Waiting")
	if _, reminders := l.turns(t, path); len(reminders) != 0 {
		t.Fatal("a reminder before the result")
	}
	check(t, os.WriteFile(filepath.Join(l.dir, "open"), nil, 0600))
	eventually(t, func() error {
		var c api.Conversation
		check(t, l.request(t, "GET", path+"/messages", "", nil, &c))
		if len(c.Messages) != 2 || c.Messages[1].Content != "42 km" {
			return io.ErrNoProgress
		}
		return nil
	})
	if _, reminders := l.turns(t, path); len(reminders) != 1 {
		t.Fatal("reminders:", reminders)
	}
}

// home starts the Host of the lab again with a home directory of its own.
func (l *lab) home(t *testing.T) string {
	t.Helper()
	home := filepath.Join(l.dir, "home")
	check(t, os.Mkdir(home, 0700))
	shell := filepath.Join(l.dir, "shell")
	check(t, os.WriteFile(shell, []byte("#!/bin/sh\nexport HOME='"+home+"'\nexec /bin/sh -c \"$2\"\n"), 0700))
	check(t, l.host.Process.Kill())
	_ = l.host.Wait()
	daemon := exec.Command(filepath.Join(l.dir, "host"), "run", "-state", filepath.Join(l.dir, "host-state"))
	daemon.Env = []string{"SHELL=" + shell}
	check(t, daemon.Start())
	l.host = daemon
	t.Cleanup(func() {
		if daemon.ProcessState == nil {
			_ = daemon.Process.Kill()
			_ = daemon.Wait()
		}
	})
	l.waitForHost(t)
	return home
}

// Files go to the Machine of an agent and come back, with the real tools and Host.
func TestAgentAttachments(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	command := func(name, script string) string {
		raw, err := json.Marshal(map[string]any{"command": "exec 2>>~/trace; set -eux; cd ~\n" + script + "\necho " + name + "-passed", "wait": 20})
		check(t, err)
		return `{"calls":[{"id":"` + name + `","name":"bash","arguments":` + string(raw) + `}]}`
	}
	l.script(t, `[{"when":"look","steps":[`+command("first", `
test "$(wc -c < "$(echo .agent/attachments/*/data.bin)")" -eq 1572864
tools message list --from human > inputs
grep -q '"attachments":1' inputs
id=$(sed -n 's/.*"id":"\(m[0-9]*\)".*/\1/p' inputs)
tools message get "$id" | grep -q '"path":"~/.agent/attachments/'
echo mine > .agent/attachments/*/data.bin
tools message download "$id" --output ~/again
if tools message download "$id" --output ~/again; then exit 1; fi
test "$(wc -c < again/data.bin)" -eq 1572864
mkdir -p book/empty
echo draft > book/page
tools message send human --attach ~/book --idempotency-key once result > sent
rm -r book/empty
echo changed > book/page
tools message send human --attach ~/book --idempotency-key once result > retry
cmp sent retry
if tools message send human --attach ~/missing none; then exit 1; fi
tools message send self --attach ~/book later`)+`,`+command("second", `
test "$(cat .agent/attachments/*/book/page)" = changed
printf piped | tools --stdin message send human`)+`,
 {"calls":[{"id":"native","name":"send_message","arguments":{"to":"human","content":"done","attachments":["~/book/page"]}}]},{"finish":"Done"}]}]`)
	h := l.install(t)
	home := l.home(t)
	path := l.create(t, l.attach(t, h))
	project, _, _ := strings.Cut(path, "/members/")
	seen := l.changes(t, path)
	data := l.upload(t, project, "data.bin", strings.Repeat("abc123", 1<<18))
	req := api.SendMessage{Content: "look"}
	req.Attachments = append(req.Attachments, data.ID)
	check(t, l.request(t, "POST", path+"/messages", "k", req, nil))
	t.Cleanup(func() {
		if t.Failed() {
			trace, _ := os.ReadFile(filepath.Join(home, "trace"))
			t.Log(string(trace))
		}
	})
	l.waitFor(t, path, "", "first-passed")
	page := seen("done")
	if len(page.Messages) != 4 || page.Messages[1].Content != "result" || len(page.Messages[1].Attachments) != 1 ||
		page.Messages[2].Content != "piped" || len(page.Messages[3].Attachments) != 1 || page.Messages[3].Attachments[0].Name != "page" {
		t.Fatalf("%+v", page.Messages)
	}
	book := page.Messages[1].Attachments[0]
	res, err := l.operator.Get("http://core/v1" + project + "/attachments/" + string(book.ID))
	check(t, err)
	defer res.Body.Close()
	files := map[string]string{}
	for tr := tar.NewReader(res.Body); ; {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		check(t, err)
		text, err := io.ReadAll(tr)
		check(t, err)
		files[h.Name] = string(text)
	}
	if _, empty := files["empty/"]; book.Kind != api.AttachmentDirectory || len(files) != 2 || !empty || files["page"] != "draft\n" {
		t.Fatal(book, files)
	}
}
