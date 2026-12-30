package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

// drip sends its second half only after the limit of the server has passed.
type drip struct{ parts []string }

func (d *drip) Read(p []byte) (int, error) {
	if len(d.parts) == 0 {
		return 0, io.EOF
	}
	n := copy(p, d.parts[0])
	if d.parts = d.parts[1:]; len(d.parts) > 0 {
		time.Sleep(300 * time.Millisecond)
	}
	return n, nil
}

// A large file takes longer than a request may otherwise, and its name can be
// anything. Whatever it contains, browsers only store it.
func TestAttachmentTransfer(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema, loop.Schema, messages.Schema)
	log := events.New()
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(func() { ac.Close() })
	a, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	l, err := loop.New(t.Context(), db, log, ac)
	check(t, err)
	mail, err := messages.Open(t.Context(), db, log, l, nil, storetest.Dir(t))
	check(t, err)
	var project id.Project
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		who, err := team.New(log).CreateProject(tx, team.NewProject{Name: "Test", Grants: accounts.Grants{a.ID: {scripted.Model: {}}},
			Manager: team.NewMember{Machine: id.New[id.Machine](), Choice: accounts.Choice{Account: a.ID, Model: scripted.Model}}})
		project = who.Project
		return err
	}))
	mux := http.NewServeMux()
	for pattern, h := range Attachments(mail) {
		mux.HandleFunc(pattern, h)
	}
	srv := httptest.NewUnstartedServer(mux)
	srv.Config.ReadTimeout = 100 * time.Millisecond
	srv.Start()
	defer srv.Close()

	base, name := srv.URL+"/v1/projects/"+string(project)+"/attachments", "Größe \"1\".html"
	res, err := http.Post(base+"?name="+url.QueryEscape(name), "", &drip{[]string{"<script>", "</script>"}})
	check(t, err)
	defer res.Body.Close()
	var up api.Attachment
	check(t, json.NewDecoder(res.Body).Decode(&up))
	if res.StatusCode != http.StatusOK || up.Name != name || up.Size != 17 || up.Kind != api.AttachmentFile {
		t.Fatal(res.Status, up)
	}
	res, err = http.Get(base + "/" + string(up.ID))
	check(t, err)
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	check(t, err)
	h := res.Header
	if string(data) != "<script></script>" || h.Get("Content-Type") != "application/octet-stream" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Disposition") != `attachment; filename*=utf-8''Gr%C3%B6%C3%9Fe%20%221%22.html` {
		t.Fatal(string(data), h)
	}

	// The connection ends in the middle.
	req, err := http.NewRequest("POST", base+"?name=x", io.MultiReader(strings.NewReader("half"), broken{}))
	check(t, err)
	req.ContentLength = 100
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("expected a failure")
	}
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
