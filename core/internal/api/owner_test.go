package api

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/github"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestOwner(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, github.Schema, hosts.Schema, places.Schema, machines.Schema, team.Schema)
	log := events.New()
	group := team.New(log)
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	mux := http.NewServeMux()
	for _, group := range []Handlers{Owner(db, log, group), Setup(db, log, ac, machines.New(db, log, commandRegistry{&linktest.Machine{}}, placestest.Config()))} {
		for pattern, h := range group {
			mux.HandleFunc(pattern, h)
		}
	}
	call := func(method, path, body string, out any) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		if method == "GET" && w.Code == 200 && w.Header().Get(api.ChangeHeader) == "" {
			t.Errorf("%s %s missing %s header", method, path, api.ChangeHeader)
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Error(err)
		}
		return w.Code
	}
	expect := func(name, zone string, revision int64) {
		t.Helper()
		var o api.Owner
		var setup api.Setup
		if s := call("GET", "/v1/owner", "", &o); s != 200 || o.Name != name || o.Timezone != zone || o.Revision != revision || o.Avatar.Gradient == nil {
			t.Fatal(s, o)
		}
		if s := call("GET", "/v1/setup", "", &setup); s != 200 || setup.Owner != (name != "") {
			t.Fatal(s, setup)
		}
	}
	expect("", "UTC", 1)

	// Two tabs finish setup at once. One wins, and the other sees its name.
	type answer struct {
		status int
		owner  api.Owner
		stale  struct {
			Code    api.ErrorCode `json:"code"`
			Current api.Owner     `json:"current"`
		}
	}
	answers := make(chan answer, 2)
	for _, name := range []string{"Ada", "Bob"} {
		go func() {
			var a answer
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("PATCH", "/v1/owner", strings.NewReader(`{"revision":1,"name":"  `+name+` ","timezone":"Europe/Berlin"}`)))
			var err error
			if a.status = w.Code; a.status == 200 {
				err = json.Unmarshal(w.Body.Bytes(), &a.owner)
			} else {
				err = json.Unmarshal(w.Body.Bytes(), &a.stale)
			}
			if err != nil {
				t.Error(err)
			}
			answers <- a
		}()
	}
	won, lost := <-answers, <-answers
	if won.status != 200 {
		won, lost = lost, won
	}
	if won.status != 200 || lost.status != 409 || lost.stale.Code != api.CodeConflict || lost.stale.Current.Name != won.owner.Name || lost.stale.Current.Revision != 2 {
		t.Fatal(won, lost)
	}
	name := won.owner.Name
	expect(name, "Europe/Berlin", 2)

	// A new project starts with the owner's timezone and keeps it.
	account, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	var project id.Project
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		m := team.NewMember{Machine: id.New[id.Machine](), Choice: accounts.Choice{Account: account.ID, Model: "m"}}
		who, err := group.CreateProject(tx, team.NewProject{Name: "One", Manager: m})
		project = who.Project
		return err
	}))

	for _, bad := range []string{`"name":""`, `"name":"  "`, `"name":"a\nb"`, `"name":"` + strings.Repeat("ä", 101) + `"`, `"name":"\u200b"`, `"name":"A\u202eB"`, `"timezone":"Europe` + strings.Repeat("/", 100) + `Berlin"`,
		`"timezone":"Mars/Base"`,
		`"timezone":"Local"`, `"timezone":"../UTC"`, `"avatar":{"gradient":6}`, `"name":"Changed","timezone":"Mars/Base"`} {
		var e api.Error
		if s := call("PATCH", "/v1/owner", `{"revision":2,`+bad+`}`, &e); s != 400 || e.Code != api.CodeInvalid {
			t.Error(bad, s, e)
		}
	}
	expect(name, "Europe/Berlin", 2)

	var o api.Owner
	next := log.Next()
	if s := call("PATCH", "/v1/owner", `{"revision":2,"timezone":"Europe/Berlin"}`, &o); s != 200 || o.Revision != 2 {
		t.Fatal("an edit without a change", s, o)
	}
	select {
	case <-next:
		t.Fatal("reported a change that was none")
	default:
	}
	long := strings.Repeat("ä", 100)
	if s := call("PATCH", "/v1/owner", `{"revision":2,"name":"`+long+`","timezone":""}`, &o); s != 200 {
		t.Fatal(s, o)
	}
	<-next
	expect(long, "UTC", 3)
	check(t, db.Read(t.Context(), func(tx *store.Tx) error {
		zone, err := team.Timezone(tx, project)
		if zone != "Europe/Berlin" {
			t.Error("the project has the timezone", zone)
		}
		return err
	}))
}
