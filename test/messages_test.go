package test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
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
