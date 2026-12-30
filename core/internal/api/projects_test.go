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
