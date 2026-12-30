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
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

type projectTest struct {
	db    *store.DB
	log   *events.Log
	ms    *machines.Service
	ac    *accounts.Service
	group *team.Service
	mux   *http.ServeMux
	in    api.CreateProject
}

func projectFixture(t *testing.T) *projectTest {
	t.Helper()
	db := storetest.Open(t, events.Schema, accounts.Schema, hosts.Schema, machines.Schema, team.Schema)
	log := events.New()
	s := &projectTest{db: db, log: log, mux: http.NewServeMux(), ms: machines.New(db, log, nil), group: team.New(log)}
	model := scripted.New(nil)
	s.ac = accounts.New(db, log, map[string]accounts.Factory{scripted.Model: model.Open})
	t.Cleanup(s.ac.Close)
	a, err := s.ac.Register(t.Context(), scripted.Model, "models", storetest.Dir(t))
	check(t, err)
	s.in = api.CreateProject{Name: "First", Size: "large", Manager: api.Choice{Account: a.ID, Model: scripted.Model}, Grants: api.Grants{a.ID: {scripted.Model: {}}}}
	for pattern, h := range Projects(db, log, s.ac, s.ms, s.group) {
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
	if len(machinesOnDisk) != 1 || machinesOnDisk[0].Project != p.ID || !machinesOnDisk[0].Networked || machinesOnDisk[0].State != machines.Provisioning {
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
	check(t, s.ms.Start(t.Context(), machines.Handlers{Failed: prov.Failed, Setup: prov.Setup, Prepare: prov.Prepare, Finished: prov.Finished}))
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
