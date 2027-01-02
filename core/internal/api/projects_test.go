package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/automations"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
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

type projectTest struct {
	db       *store.DB
	log      *events.Log
	ms       *machines.Service
	registry *places.Registry
	ac       *accounts.Service
	group    *team.Service
	mux      *http.ServeMux
	in       api.CreateProject
}

func projectFixture(t *testing.T) *projectTest {
	t.Helper()
	db := storetest.Open(t, events.Schema, accounts.Schema, hosts.Schema, places.Schema, machines.Schema, network.Schema, team.Schema, loop.Schema, automations.Schema)
	log, registry := events.New(), placestest.Config()
	s := &projectTest{
		db: db, log: log, mux: http.NewServeMux(), group: team.New(log),
		registry: registry, ms: machines.New(db, log, commandRegistry{&linktest.Machine{}}, registry),
	}
	model := scripted.New(nil)
	s.ac = accounts.New(db, log, map[string]accounts.Factory{scripted.Model: model.Open})
	t.Cleanup(s.ac.Close)
	a, err := s.ac.Register(t.Context(), scripted.Model, "models", storetest.Dir(t))
	check(t, err)
	s.in = api.CreateProject{Name: "First", Size: "large", Manager: api.Choice{Account: a.ID, Model: scripted.Model}, Grants: api.Grants{a.ID: {scripted.Model: {}}}}
	for pattern, h := range Projects(db, log, s.ac, s.ms, s.group) {
		s.mux.HandleFunc(pattern, h)
	}
	for pattern, h := range Places(workflows.Places{DB: db, Log: log, Registry: registry, Machines: s.ms}) {
		s.mux.HandleFunc(pattern, h)
	}
	return s
}

func (s *projectTest) request(t *testing.T, method, path, key string, body any, status int, out any) []byte {
	t.Helper()
	var payload []byte
	if body != nil {
		var err error
		payload, err = json.Marshal(body)
		check(t, err)
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(payload))
	r.Header.Set(api.KeyHeader, key)
	w := httptest.NewRecorder()
	s.mux.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, status)
	}
	if out != nil {
		check(t, json.Unmarshal(w.Body.Bytes(), out))
	}
	return w.Body.Bytes()
}

func TestProjectPlaces(t *testing.T) {
	s := projectFixture(t)
	connect := func(name string) id.Place {
		t.Helper()
		var p api.Place
		s.request(t, "POST", "/v1/places", name, api.ConnectPlace{Provider: "test", Name: name, Key: "key-" + name}, 200, &p)
		return p.ID
	}
	a, b := connect("A"), connect("B")
	s.in.Size, s.in.ManagerPlace = "", a
	var managerOnly api.Project
	s.request(t, "POST", "/v1/projects", "manager", s.in, 200, &managerOnly)
	if managerOnly.ManagerPlace != a || len(managerOnly.Places) != 0 {
		t.Fatal("the Manager's place granted itself to members")
	}
	// Omitted and explicitly empty grants are distinct inputs, including on replay.
	s.in.Places = &[]id.Place{}
	s.request(t, "POST", "/v1/projects", "manager", s.in, 409, nil)

	s.in.Name, s.in.Places = "Two", &[]id.Place{b}
	var p api.Project
	s.request(t, "POST", "/v1/projects", "two", s.in, 200, &p)
	if p.ManagerPlace != a || !slices.Equal(p.Places, []id.Place{b}) {
		t.Fatal("wrong Manager or member places")
	}
	path := "/v1/projects/" + string(p.ID)
	defaults := path + "/machines?place="
	s.request(t, "GET", defaults, "", nil, 400, nil)
	edit := api.EditMachineDefaults{Revision: p.Revision, Size: new("large")}
	s.request(t, "PATCH", defaults+string(b)+"&place="+string(a), "", edit, 400, nil)
	edit.Size = new("unknown")
	s.request(t, "PATCH", defaults+string(b), "", edit, 400, nil)
	edit.Size, edit.Script = new("large"), new("echo configured")
	var saved api.SavedMachineDefaults
	s.request(t, "PATCH", defaults+string(b), "", edit, 200, &saved)
	var first, second api.MachineDefaults
	s.request(t, "GET", defaults+string(a), "", nil, 200, &first)
	s.request(t, "GET", defaults+string(b), "", nil, 200, &second)
	if first.Script != *edit.Script || first.Size == *edit.Size || second.Script != *edit.Script || second.Size != *edit.Size {
		t.Fatal("expected separate sizes and a shared setup script")
	}
	clear := api.EditProject{Revision: saved.Revision, Places: &[]id.Place{}}
	var cleared api.Project
	s.request(t, "PATCH", path, "", clear, 200, &cleared)
	var stale struct {
		Current api.Project `json:"current"`
	}
	s.request(t, "PATCH", path, "", api.EditProject{Revision: saved.Revision, Places: &[]id.Place{a}}, 409, &stale)
	if cleared.Places == nil || len(cleared.Places) != 0 || cleared.ManagerPlace != a || stale.Current.Revision != cleared.Revision || len(stale.Current.Places) != 0 {
		t.Fatal("clearing member places changed the Manager or was lost on a stale edit")
	}
}

func TestProjectComputerFolder(t *testing.T) {
	s := projectFixture(t)
	s.registry.Automatic = &places.Automatic{Provider: "local", Name: "Computer", Service: placestest.NewComputer()}
	check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.registry.Bootstrap(tx, "") }))
	var list []api.Place
	s.request(t, "GET", "/v1/places", "", nil, 200, &list)
	if len(list) != 1 || list[0].Kind != api.PlaceComputer {
		t.Fatal("expected one computer")
	}
	s.in.Size, s.in.ManagerPlace, s.in.Folder = "", list[0].ID, "work/report"
	var created, read api.Project
	s.request(t, "POST", "/v1/projects", "local", s.in, 200, &created)
	s.request(t, "GET", "/v1/projects/"+string(created.ID), "", nil, 200, &read)
	for _, p := range []api.Project{created, read} {
		if p.ManagerPlace != s.in.ManagerPlace || p.Folder != s.in.Folder || len(p.Places) != 0 {
			t.Fatal("wrong Manager folder or implicit access for members")
		}
	}
}

func TestProjectReservationRecovery(t *testing.T) {
	s := projectFixture(t)
	// Fail at successive stages, including one after the reservation has
	// been made. None of these requests may consume the key or a Machine.
	bad := s.in
	bad.Machine = id.New[id.Machine]()
	s.request(t, "POST", "/v1/projects", "first-project", bad, 400, nil)
	bad = s.in
	bad.Avatar = &api.NewAvatar{Picture: []byte("not a png")}
	s.request(t, "POST", "/v1/projects", "first-project", bad, 400, nil)
	bad = s.in
	bad.Grants = api.Grants{bad.Manager.Account: {scripted.Model: {}, "not offered": {}}}
	s.request(t, "POST", "/v1/projects", "first-project", bad, 403, nil)
	bad = s.in
	bad.Name = "   "
	s.request(t, "POST", "/v1/projects", "first-project", bad, 400, nil)
	var p api.Project
	s.request(t, "POST", "/v1/projects", "first-project", s.in, 200, &p)
	if p.Setup == nil || p.Setup.Problem != "" {
		t.Fatal("project not pending")
	}
	path := "/v1/projects/" + string(p.ID)
	machinesOnDisk, err := s.ms.List(t.Context())
	check(t, err)
	if len(machinesOnDisk) != 1 || machinesOnDisk[0].Project != p.ID || machinesOnDisk[0].State != machines.Provisioning {
		t.Fatal("wrong reservation or orphaned Machine")
	}
	check(t, s.db.Read(t.Context(), func(tx *store.Tx) error {
		a, err := team.Primary(tx, p.ID, "")
		if err != nil {
			return err
		}
		c, _, _, err := team.Assignment(tx, a.Agent)
		if err != nil || c.Reasoning != provider.ReasoningHigh {
			return errors.New("wrong initial reasoning")
		}
		size, err := team.SandboxSize(tx, p.ID)
		if err != nil || size != "large" {
			return errors.New("sandbox size was not saved")
		}
		return nil
	}))
	// A second request with a different choice should identify the winner.
	bad = s.in
	bad.Name = "Another"
	var clash struct {
		Current api.Project `json:"current"`
	}
	s.request(t, "POST", "/v1/projects", "first-project", bad, 409, &clash)
	if clash.Current.ID != p.ID {
		t.Fatal("the first project was not identified")
	}
	// Simulate offline recovery: no provider or installer can be used.
	s.ac.Close()
	prov := workflows.Provisioning{Log: s.log, Machines: s.ms}
	check(t, s.ms.Start(t.Context(), machines.Handlers{Failed: prov.Failed, Setup: prov.Setup, Finished: prov.Finished}))
	defer s.ms.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	wait := func() {
		t.Helper()
		if err := s.ms.WaitReady(ctx, machinesOnDisk[0].ID); err == nil || ctx.Err() != nil {
			t.Fatal("failure did not release waiters")
		}
	}
	wait()
	var replay api.Project
	s.request(t, "POST", "/v1/projects", "first-project", s.in, 200, &replay)
	if replay.ID != p.ID || replay.Setup == nil || replay.Setup.Problem != "installer" {
		t.Fatal("missing failure on replay")
	}
	s.request(t, "POST", path+"/provision", "retry", api.RetryMachineSetup{Attempt: 1}, 409, nil)
	replay = api.Project{}
	s.request(t, "POST", path+"/provision", "retry", api.RetryMachineSetup{}, 200, &replay)
	if replay.Setup == nil || replay.Setup.Problem != "" {
		t.Fatal("retry was not accepted")
	}
	wait()
	replay = api.Project{}
	s.request(t, "POST", path+"/provision", "retry", api.RetryMachineSetup{}, 200, &replay)
	if replay.Setup == nil || replay.Setup.Problem == "" {
		t.Fatal("replayed retry started a new attempt")
	}
}

func TestProjectAvatar(t *testing.T) {
	s := projectFixture(t)
	img := func(size int) []byte {
		var b bytes.Buffer
		check(t, png.Encode(&b, image.NewGray(image.Rect(0, 0, size, size))))
		return append(b.Bytes(), "metadata"...)
	}
	for _, bad := range []api.NewAvatar{{Picture: img(255)}, {Gradient: new(6)}, {Picture: img(256), Gradient: new(0)}, {Picture: make([]byte, 320<<10+1)}} {
		s.in.Avatar = &bad
		s.request(t, "POST", "/v1/projects", "picture", s.in, 400, nil)
	}
	var p api.Project
	s.in.Avatar = &api.NewAvatar{Picture: img(256)}
	s.request(t, "POST", "/v1/projects", "picture", s.in, 200, &p)
	if p.Avatar.Picture == "" || p.Avatar.Gradient != nil {
		t.Fatal("wrong avatar")
	}
	data := s.request(t, "GET", p.Avatar.Picture, "", nil, 200, nil)
	if bytes.Contains(data, []byte("metadata")) {
		t.Fatal("untrusted metadata preserved")
	}
	if _, err := png.Decode(bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	s.request(t, "GET", p.Avatar.Picture+"x", "", nil, 404, nil)
}

func TestProjectSettings(t *testing.T) {
	s := projectFixture(t)
	var img bytes.Buffer
	check(t, png.Encode(&img, image.NewGray(image.Rect(0, 0, 256, 256))))
	s.in.Avatar = &api.NewAvatar{Picture: img.Bytes()}
	var p api.Project
	s.request(t, "POST", "/v1/projects", "general", s.in, 200, &p)
	path := "/v1/projects/" + string(p.ID)
	var defaults api.MachineDefaults
	s.request(t, "GET", path+"/machines", "", nil, 200, &defaults)
	if defaults.Size != "large" || defaults.Script != "" {
		t.Fatal("wrong initial defaults")
	}
	for _, in := range []api.EditProject{{Revision: p.Revision, Timezone: new("Local")}, {Revision: p.Revision, Name: new(" ")}, {Revision: p.Revision, Timezone: new("Not/APlace")}} {
		s.request(t, "PATCH", path, "", in, 400, nil)
	}
	var saved api.Project
	s.request(t, "PATCH", path, "", api.EditProject{Revision: p.Revision, Name: new(" New "), Timezone: new("Europe/Berlin"), Avatar: &api.NewAvatar{Gradient: new(5)}}, 200, &saved)
	if saved.Name != "New" || saved.Timezone != "Europe/Berlin" || saved.Avatar.Gradient == nil || *saved.Avatar.Gradient != 5 || saved.Revision <= p.Revision {
		t.Fatal("wrong saved settings")
	}
	s.request(t, "GET", p.Avatar.Picture, "", nil, 404, nil)
	script := "echo private-script\n"
	change := api.EditMachineDefaults{Revision: defaults.Revision, Size: new("xlarge"), Script: &script}
	var conflict struct {
		Current api.SavedMachineDefaults `json:"current"`
	}
	s.request(t, "PATCH", path+"/machines", "", change, 409, &conflict)
	if conflict.Current.Revision != saved.Revision {
		t.Fatal("stale revision not reported")
	}
	change.Revision = conflict.Current.Revision
	var ack api.SavedMachineDefaults
	raw := s.request(t, "PATCH", path+"/machines", "", change, 200, &ack)
	if ack.Revision <= saved.Revision || bytes.Contains(raw, []byte("script")) {
		t.Fatal("wrong acknowledgment or leaked script")
	}
	for _, bad := range []api.EditMachineDefaults{{Size: new("bad")}, {Script: new("\x00")}, {Script: new(string(bytes.Repeat([]byte("x"), 1<<20+1)))}} {
		bad.Revision = ack.Revision
		s.request(t, "PATCH", path+"/machines", "", bad, 400, nil)
	}
	for _, route := range []string{path, "/v1/projects"} {
		if bytes.Contains(s.request(t, "GET", route, "", nil, 200, nil), []byte("private-script")) {
			t.Fatal("leaked setup script")
		}
	}
	var latest api.MachineDefaults
	s.request(t, "GET", path+"/machines", "", nil, 200, &latest)
	if latest.Size != "xlarge" || latest.Script != script || latest.Revision != ack.Revision {
		t.Fatal("wrong future settings")
	}
	var reset api.Project
	s.request(t, "PATCH", path, "", api.EditProject{Revision: latest.Revision, Timezone: new("")}, 200, &reset)
	if reset.Timezone != "UTC" || reset.Name != saved.Name {
		t.Fatal("clearing the timezone should take the current owner default")
	}
	reservations, err := s.ms.List(t.Context())
	check(t, err)
	if len(reservations) != 1 || reservations[0].Size != "large" {
		t.Fatal("affected the existing reservation")
	}
	check(t, s.db.Read(t.Context(), func(tx *store.Tx) error {
		setup, err := (workflows.Provisioning{Machines: s.ms}).Setup(tx, reservations[0].ID)
		if setup != script {
			return errors.New("explicit latest-script retry used old defaults")
		}
		return err
	}))
}

func TestProjectGrants(t *testing.T) {
	s := projectFixture(t)
	engine, err := loop.New(t.Context(), s.db, s.log, s.ac)
	check(t, err)
	for pattern, h := range ProjectGrants(s.db, s.ac, s.group, engine) {
		s.mux.HandleFunc(pattern, h)
	}
	var p api.Project
	s.request(t, "POST", "/v1/projects", "grant", s.in, 200, &p)
	k := s.in.Manager.Account
	path := "/v1/projects/" + string(p.ID)
	var view api.ProjectGrants
	s.request(t, "GET", path+"/grants", "", nil, 200, &view)
	if len(view.Grants[k]) != 1 || view.Manager.Reasoning != "high" {
		t.Fatal("wrong initial grants")
	}
	put := func(status int, edit any) api.ProjectGrants {
		t.Helper()
		var result api.ProjectGrants
		url := path + "/accounts/" + string(k)
		if status == 409 {
			var conflict struct {
				Current api.ProjectGrants `json:"current"`
			}
			s.request(t, "PUT", url, "", edit, status, &conflict)
			return conflict.Current
		}
		if status != 200 {
			s.request(t, "PUT", url, "", edit, status, nil)
			return result
		}
		s.request(t, "PUT", url, "", edit, status, &result)
		return result
	}
	current := view.Grants[k]
	put(400, map[string]any{"before": current})
	put(400, map[string]any{"before": current, "grants": map[string]any{scripted.Model: nil}})
	for _, rule := range []api.ModelGrant{{DisabledReasoning: []string{"low", "high"}}, {DisabledReasoning: []string{"low", "low"}}, {DisabledReasoning: []string{"max"}}, {DisablePersistent: true}} {
		put(400, api.EditProjectGrants{Before: current, Grants: api.AccountGrants{scripted.Model: rule}})
	}
	limited := api.AccountGrants{scripted.Model: {DisabledReasoning: []string{"high"}}}
	save := api.EditProjectGrants{Before: current, Grants: limited}
	if v := put(409, save); !v.Confirm || v.Manager != view.Manager {
		t.Fatal("missing warning for the Manager")
	}
	save.Confirmed = &s.in.Manager // The owner did not confirm the resolved effort.
	if !put(409, save).Confirm {
		t.Fatal("confirmation for a different choice")
	}
	save.Confirmed = &view.Manager
	if put(200, save).Manager != view.Manager {
		t.Fatal("revocation changed assignment")
	}
	if put(409, save).Confirm {
		t.Fatal("stale grants should not request confirmation")
	}
	revoke := api.EditProjectGrants{Before: limited, Grants: api.AccountGrants{}, Confirmed: &view.Manager}
	removed := put(200, revoke)
	if len(removed.Grants) != 0 || len(removed.Inactive[k][scripted.Model].DisabledReasoning) != 1 {
		t.Fatal("inactive controls missing")
	}
	put(409, api.EditProjectGrants{Before: api.AccountGrants{}, Grants: current})
	restored := put(200, api.EditProjectGrants{Before: api.AccountGrants{}, Grants: limited})
	if len(restored.Inactive) != 0 || len(restored.Grants[k][scripted.Model].DisabledReasoning) != 1 {
		t.Fatal("wrong restored rule")
	}
	s.ac.Close()
	put(200, api.EditProjectGrants{Before: limited, Grants: limited})
	put(200, revoke)
}

func TestProjectGrantChangeDuringValidation(t *testing.T) {
	s := projectFixture(t)
	probe := new(modelProbe)
	probe.during = func() {}
	ac := accounts.New(s.db, s.log, map[string]accounts.Factory{"test": func(_ context.Context, profile provider.Profile) (provider.Provider, error) {
		probe.profile = profile
		return probe, nil
	}})
	defer ac.Close()
	other, err := ac.Register(t.Context(), "test", "test", storetest.Dir(t))
	check(t, err)
	engine, err := loop.New(t.Context(), s.db, s.log, ac)
	check(t, err)
	for pattern, h := range ProjectGrants(s.db, ac, s.group, engine) {
		s.mux.HandleFunc(pattern, h)
	}
	var p api.Project
	s.request(t, "POST", "/v1/projects", "grant", s.in, 200, &p)
	// The account being added was not in use. While a fresh model catalog
	// is fetched, another owner request revokes the first account.
	probe.during = func() {
		check(t, s.db.Write(t.Context(), func(tx *store.Tx) error { return s.group.SetGrants(tx, p.ID, nil) }))
	}
	base := "/v1/projects/" + string(p.ID)
	edit := api.EditProjectGrants{Before: api.AccountGrants{}, Grants: api.AccountGrants{"main": {}}}
	s.request(t, "PUT", base+"/accounts/"+string(other.ID), "", edit, 409, nil)
	var view api.ProjectGrants
	s.request(t, "GET", base+"/grants", "", nil, 200, &view)
	if len(view.Grants) != 0 {
		t.Fatal("validated against an old policy")
	}
}
