package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/network"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestOwnerMembers(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, places.Schema, machines.Schema, commands.Schema, network.Schema, team.Schema, loop.Schema, messages.Schema, automations.Schema)
	log := events.New()
	turns := make(chan *scripted.Turn, 1)
	model := scripted.New(func(x *scripted.Turn) {
		if strings.Contains(x.Request.Input, "show the phase") {
			turns <- x
		} else {
			x.Finish("done")
		}
	})
	ac := accounts.New(db, log, map[string]accounts.Factory{"scripted": model.Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	check(t, err)
	engine, err := loop.New(t.Context(), db, log, ac)
	check(t, err)
	registry := placestest.Config()
	ms := machines.New(db, log, commandRegistry{&linktest.Machine{}}, registry)
	mail, err := messages.Open(t.Context(), db, log, engine, ms, storetest.Dir(t))
	check(t, err)
	work := workflows.Members{Machines: ms, Mail: workflows.Mail{DB: db, Log: log, Accounts: ac, Team: team.New(log), Loop: engine, Messages: mail,
		Automations: automations.New(db, log, mail, nil, ms.Ready)}}
	write := func(fn func(*store.Tx) error) { t.Helper(); check(t, db.Write(t.Context(), fn)) }
	var manager team.Subject
	write(func(tx *store.Tx) error {
		m, err := ms.Attach(tx, id.New[id.Host]())
		if err != nil {
			return err
		}
		manager, err = work.Team.CreateProject(tx, team.NewProject{Name: "One", Places: &[]id.Place{}, Grants: accounts.Grants{account.ID: {scripted.Model: {}}},
			Manager: team.NewMember{Machine: m, Choice: accounts.Choice{Account: account.ID, Model: scripted.Model}}})
		return err
	})

	handlers := Members(work)
	maps.Copy(handlers, Places(workflows.Places{DB: db, Log: log, Registry: registry, Machines: ms}))
	maps.Copy(handlers, Projects(db, log, ac, ms, work.Team))
	var routes []api.Route
	for _, r := range api.Routes {
		if handlers[r.Pattern()] != nil {
			routes = append(routes, r)
		}
	}
	server, err := build(routes, handlers)
	check(t, err)
	client, operator := start(t, server)
	path := "/v1/projects/" + string(manager.Project) + "/members"
	call := func(c *http.Client, method, path, key string, in any, want int, out any) http.Header {
		t.Helper()
		body, err := json.Marshal(in)
		check(t, err)
		req, err := http.NewRequestWithContext(t.Context(), method, "http://core"+path, bytes.NewReader(body))
		check(t, err)
		req.Header.Set(api.KeyHeader, key)
		res, err := c.Do(req)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatal(method, path, res.Status)
		}
		if out != nil {
			check(t, json.UnmarshalRead(res.Body, out))
		}
		return res.Header
	}

	choice := api.Choice{Account: account.ID, Model: scripted.Model, Reasoning: "low"}
	content := "Read the\n report " + strings.Repeat("ä", 60)
	var place api.Place
	call(client, "POST", "/v1/places", "place", api.ConnectPlace{Provider: "test", Name: "Work", Key: "test-value"}, 200, &place)
	create := api.CreateMember{Content: content, Choice: choice, Place: place.ID}
	call(client, "POST", path, "a", create, 403, nil)
	var project api.Project
	base := "/v1/projects/" + string(manager.Project)
	call(client, "GET", base, "", nil, 200, &project)
	call(client, "PATCH", base, "", api.EditProject{Revision: project.Revision, Places: &[]id.Place{place.ID}}, 200, nil)
	var first, again, second api.Member
	call(client, "POST", path, "a", create, 200, &first)
	if first.Place != place.ID {
		t.Fatal("member did not get the requested place")
	}
	if first.Role != api.RoleMember || first.Name != "Read the report "+strings.Repeat("ä", 43)+"…" || first.Choice != choice || !first.Busy || first.Stop != nil || first.Machine != (api.MemberMachine{State: api.MachineStarting}) {
		t.Fatalf("%+v", first)
	}
	call(client, "POST", path, "a", create, 200, &again)
	if !reflect.DeepEqual(again, first) {
		t.Fatalf("created another one: %+v", again)
	}
	call(client, "POST", path, "a", api.CreateMember{Content: content, Choice: choice}, 409, nil)
	call(client, "POST", path, "a", api.CreateMember{Content: "other", Choice: choice, Place: place.ID}, 409, nil)
	if first.TopicSince.IsZero() || !first.LastActive.IsZero() {
		t.Fatalf("not a topic, or it has worked already: %+v", first)
	}
	call(client, "POST", path, "b", api.CreateMember{Content: " ", Choice: choice}, 400, nil)
	call(client, "POST", path, "b", api.CreateMember{Content: "x", Attachments: []id.Attachment{"at-gone"}, Choice: choice}, 400, nil)
	call(client, "POST", path, "b", api.CreateMember{Content: "x", Choice: api.Choice{Account: account.ID, Model: "other"}}, 403, nil)
	file, err := mail.Upload(t.Context(), manager.Project, "plan.txt", strings.NewReader("Plan"))
	check(t, err)
	test := api.CreateMember{Content: "Test it", Attachments: []id.Attachment{file.ID}, Choice: choice}
	call(client, "POST", path, "b", test, 200, &second)
	check(t, db.Read(t.Context(), func(tx *store.Tx) error {
		sent, _, err := messages.After(tx, second.ID, 0)
		if err == nil && (len(sent) != 1 || len(sent[0].Attachments) != 1 || sent[0].Attachments[0].ID != file.ID) {
			t.Errorf("%+v", sent)
		}
		return err
	}))
	// The file is used now, which matters only for another request.
	if call(client, "POST", path, "b", test, 200, &again); !reflect.DeepEqual(again, second) {
		t.Fatalf("created another one: %+v", again)
	}
	call(client, "POST", path, "c", test, 400, nil)
	if second.Name != "Test it" {
		t.Fatal(second.Name)
	}

	write(func(tx *store.Tx) error {
		who, err := team.Primary(tx, manager.Project, first.ID)
		if err != nil {
			return err
		}
		if err := work.Archive(tx, who); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE members SET created=created+1 WHERE id=?`, second.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE machines SET problem='allocation' WHERE id=?`, who.Machine)
		return err
	})
	var list []api.Member
	header := call(client, "GET", path, "", nil, 200, &list)
	if header.Get(api.ChangeHeader) == "" {
		t.Fatal("no number of the latest change")
	}
	var ids []id.Member
	for _, m := range list {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []id.Member{manager.Member, second.ID, first.ID}) || list[0].Role != api.RoleManager || !list[2].Archived || list[2].Busy {
		t.Fatalf("%+v", list)
	}
	if list[0].Machine.State != api.MachineReady || list[2].Machine.State != api.MachineStarting || list[2].Machine.Reason == "" {
		t.Fatal(list[0].Machine, list[2].Machine)
	}
	call(client, "GET", "/v1/projects/p-other/members", "", nil, 404, nil)

	// Taking a topic off the list changes nothing else.
	if !list[0].TopicSince.IsZero() || !list[1].TopicSince.Equal(second.TopicSince) || !list[2].TopicSince.IsZero() {
		t.Fatalf("the Manager or an archived member is a topic: %+v", list)
	}
	for range 2 {
		call(client, "DELETE", path+"/"+string(second.ID)+"/topic", "", nil, 204, nil)
	}
	var off api.Member
	call(operator, "GET", path+"/"+string(second.ID), "", nil, 200, &off)
	if want := list[1]; !off.TopicSince.IsZero() {
		t.Fatal("still a topic", off)
	} else if want.TopicSince = (time.Time{}); !reflect.DeepEqual(off, want) {
		t.Fatalf("something else has changed: %+v, want %+v", off, want)
	}
	call(client, "DELETE", path+"/"+string(manager.Member)+"/topic", "", nil, 204, nil)
	call(client, "DELETE", path+"/mb-other/topic", "", nil, 404, nil)
	call(client, "DELETE", "/v1/projects/p-other/members/"+string(second.ID)+"/topic", "", nil, 404, nil)

	// The owner can stop and continue everyone, but reopening needs more than this.
	for _, m := range []id.Member{manager.Member, second.ID} {
		var paused, now api.Member
		call(operator, "POST", path+"/"+string(m)+"/pause", "", nil, 200, &paused)
		if paused.Stop == nil || paused.Stop.Reason != api.StopPaused || !paused.Stop.Resume || paused.Busy {
			t.Fatalf("%+v", paused)
		}
		call(client, "POST", path+"/"+string(m)+"/resume", "", nil, 200, &now)
		if now.Stop != nil {
			t.Fatalf("%+v", now)
		}
	}
	call(client, "POST", path+"/"+string(first.ID)+"/resume", "", nil, 409, nil)

	// The provider does not accept the account, and has said why.
	write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE loops SET problem='authentication_required', refusal='on_hold' WHERE agent=?`, manager.Agent)
		return err
	})
	var refused api.Member
	call(operator, "GET", path+"/"+string(manager.Member), "", nil, 200, &refused)
	if refused.Stop == nil || *refused.Stop != (api.Stop{Reason: api.StopSignIn, Resume: true, Account: api.AccountOnHold}) {
		t.Fatalf("%+v", refused.Stop)
	}
	call(client, "POST", path+"/"+string(manager.Member)+"/resume", "", nil, 200, nil)

	// The rest is for the operator.
	one := path + "/" + string(first.ID)
	for _, r := range []struct{ method, path string }{{"GET", one}, {"PATCH", one}, {"DELETE", one}, {"GET", one + "/setup/logs"}, {"GET", one + "/activity"}} {
		call(client, r.method, r.path, "", nil, 404, nil)
	}
	var now, edited api.Member
	write(func(tx *store.Tx) error {
		who, err := team.Primary(tx, manager.Project, first.ID)
		if err != nil {
			return err
		}
		return work.Reopen(tx, who)
	})
	call(operator, "GET", one, "", nil, 200, &now)
	if now.Archived {
		t.Fatal(now)
	}
	next := api.Choice{Account: account.ID, Model: scripted.Model, Reasoning: "high"}
	call(operator, "PATCH", one, "", api.EditMember{Name: "No revision"}, 400, nil)
	call(operator, "PATCH", one, "", api.EditMember{Revision: now.Revision, Name: "Else", Choice: &next}, 200, &edited)
	if edited.Name != "Else" || edited.Choice != next || edited.Revision <= now.Revision {
		t.Fatal(edited)
	}
	// Two others have seen the member before that.
	for _, in := range []api.EditMember{{Name: "Late"}, {Choice: &api.Choice{Account: account.ID, Model: scripted.Model}}} {
		in.Revision = now.Revision
		var refused struct {
			Code    api.ErrorCode `json:"code"`
			Current api.Member    `json:"current"`
		}
		call(operator, "PATCH", one, "", in, 409, &refused)
		if refused.Code != api.CodeConflict || !reflect.DeepEqual(refused.Current, edited) {
			t.Fatalf("%+v", refused)
		}
	}
	call(operator, "PATCH", one, "", api.EditMember{Revision: edited.Revision, Name: "Not", Choice: &api.Choice{Account: account.ID, Model: "other"}}, 403, nil)
	call(operator, "GET", one, "", nil, 200, &now)
	if !reflect.DeepEqual(now, edited) {
		t.Fatal("changed only a part", now)
	}
	var seen api.Activity
	call(operator, "GET", one+"/activity", "", nil, 200, &seen)
	if seen.Current == nil || len(seen.Current)+len(seen.Recent) != 0 {
		t.Fatal(seen)
	}
	call(operator, "GET", one+"/activity?agent=ag-other", "", nil, 404, nil)
	for _, q := range []string{"limit=0", "after=-1", "through=3", "kind=else", "limit=1&limit=2", "agent=", "after=", "limit=", "kind=", "kind=tool_call&kind=tool_call"} {
		call(operator, "GET", one+"/activity?"+q, "", nil, 400, nil)
	}
	call(operator, "GET", one+"/setup/logs", "", nil, 404, nil)
	if !now.Machine.Retryable {
		t.Fatal(now.Machine)
	}
	call(client, "POST", one+"/provision", "a", api.RetrySetup{UseProjectSetup: true}, 400, nil)
	for range 2 {
		var retried api.MemberMachine
		call(client, "POST", one+"/provision", "a", api.RetrySetup{}, 200, &retried)
		if retried != (api.MemberMachine{State: api.MachineStarting}) {
			t.Fatal(retried)
		}
	}
	call(client, "POST", one+"/provision", "b", api.RetrySetup{}, 409, nil)

	call(operator, "DELETE", one, "", nil, 409, nil) // Its Machine is being prepared.
	write(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE machines SET problem='allocation'`); return err })
	for range 2 {
		call(operator, "DELETE", one, "", nil, 204, nil)
	}
	call(operator, "GET", one, "", nil, 404, nil)
	call(operator, "DELETE", path+"/"+string(manager.Member), "", nil, 403, nil)
	call(operator, "DELETE", "/v1/projects/p-other/members/"+string(second.ID), "", nil, 404, nil)
	call(operator, "GET", path+"/"+string(second.ID), "", nil, 200, nil)

	// What a member does right now.
	write(func(tx *store.Tx) error {
		return engine.Enqueue(tx, manager.Agent, loop.Input{Key: "go", Kind: loop.KindSystem, Text: "show the phase", Delivery: team.Direct})
	})
	began := time.Now()
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- engine.Run(ctx, lookupTool{}) }()
	t.Cleanup(func() { stop(); ac.Close(); check(t, <-done) })
	x := <-turns
	call(operator, "GET", path+"/"+string(manager.Member), "", nil, 200, &now)
	if !now.Busy || now.Phase != api.PhaseInference || now.PhaseSince.Before(began) || now.PhaseSince.After(time.Now()) {
		t.Fatalf("%+v", now)
	}
	x.Finish("done")
	for deadline := time.Now().Add(10 * time.Second); now.Busy; time.Sleep(time.Millisecond) {
		now = api.Member{}
		call(operator, "GET", path+"/"+string(manager.Member), "", nil, 200, &now)
		if time.Now().After(deadline) {
			t.Fatalf("%+v", now)
		}
	}
	if now.LastActive.Before(began.Truncate(time.Millisecond)) || now.LastActive.After(time.Now()) {
		t.Fatal("last active", now.LastActive)
	}
	if now.Phase != "" || !now.PhaseSince.IsZero() {
		t.Fatalf("the turn has ended, but the member still does something: %+v", now)
	}

	// Core cannot settle a turn, and the owner continues without it.
	write(func(tx *store.Tx) error {
		return engine.Enqueue(tx, manager.Agent, loop.Input{Key: "again", Kind: loop.KindSystem, Text: "show the phase", Delivery: team.Direct})
	})
	x = <-turns
	x.Lose(provider.NativeRunUnknown, "")
	one = path + "/" + string(manager.Member)
	for deadline := time.Now().Add(10 * time.Second); len(now.Stuck) == 0; time.Sleep(time.Millisecond) {
		now = api.Member{}
		call(operator, "GET", one, "", nil, 200, &now)
		if time.Now().After(deadline) {
			t.Fatalf("%+v", now)
		}
	}
	lost := api.AbandonTurn{Turn: id.Run(x.Request.RunID)}
	if len(now.Stuck) != 1 || now.Stuck[0] != (api.StuckTurn{Turn: lost.Turn}) || now.Stop == nil || now.Stop.Reason != api.StopChecking || now.Phase != "" {
		t.Fatalf("%+v", now)
	}
	call(operator, "GET", path+"/"+string(second.ID), "", nil, 200, &again)
	if len(again.Stuck) != 0 {
		t.Fatal("another member is stuck", again.Stuck)
	}
	call(client, "POST", one+"/abandon", "", api.AbandonTurn{Turn: "other"}, 404, nil)
	call(client, "POST", path+"/"+string(second.ID)+"/abandon", "", lost, 404, nil)
	for range 2 {
		now = api.Member{}
		call(client, "POST", one+"/abandon", "", lost, 200, &now)
		// The delay after a failure stays, as for any other turn that is rolled back.
		if len(now.Stuck) != 0 || now.Stop != nil && now.Stop.Reason != api.StopRetrying {
			t.Fatalf("%+v %+v", now, now.Stop)
		}
	}
	(<-turns).Finish("done")
}

func TestMemberPhase(t *testing.T) {
	at := time.Now()
	for _, c := range []struct {
		what string
		st   loop.Status
		want api.Phase
	}{
		{"idle", loop.Status{}, ""},
		{"before the turn is stored", loop.Status{Phase: loop.Starting, Since: at}, api.PhaseStarting},
		{"compacting", loop.Status{Run: "run", Phase: loop.Compacting, Since: at}, api.PhaseCompacting},
		{"still settling", loop.Status{Run: "run", Phase: loop.Settling, Since: at}, api.PhaseSettling},
		{"settled", loop.Status{Phase: loop.Settling, Since: at}, ""},
		{"recovering", loop.Status{Run: "run", Problem: loop.ReconciliationRequired, Recovering: at}, api.PhaseRecovering},
		{"waiting to recover", loop.Status{Run: "run", Problem: loop.ReconciliationRequired}, ""},
	} {
		if got, since := phase(c.st); got != c.want || got != "" && !since.Equal(at) || got == "" && !since.IsZero() {
			t.Errorf("%s: %q since %v", c.what, got, since)
		}
	}
}
