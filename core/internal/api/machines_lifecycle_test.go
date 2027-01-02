package api

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestMachineLifecycleOperator(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema)
	host := &linktest.Machine{}
	host.SetOnline(false)
	ms := machines.New(db, events.New(), commandRegistry{host}, placestest.Config())
	var attached, managed, free id.Machine
	project := id.New[id.Project]()
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		var err error
		attached, err = ms.Attach(tx, "host")
		if err != nil {
			return err
		}
		managed, err = ms.Reserve(tx, machines.Spec{Project: project, SetupScript: "private-script"})
		if err != nil {
			return err
		}
		free, err = ms.Reserve(tx, machines.Spec{SetupScript: "private-script"})
		if err != nil {
			return err
		}
		return ms.Provision(tx, free)
	}))
	handlers := MachineLifecycle(db, ms)
	var routes []api.Route
	for _, route := range api.Routes {
		if handlers[route.Pattern()] != nil {
			routes = append(routes, route)
		}
	}
	server, err := build(routes, handlers)
	check(t, err)
	client, operator := start(t, server)
	const base = "/v1/machines"
	if status, _ := get(t, client, "GET", base); status != 404 {
		t.Fatal("machines exposed to browser")
	}
	request := func(method, path string, want int) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, "http://core"+base+path, nil)
		check(t, err)
		resp, err := operator.Do(r)
		check(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		check(t, err)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, data)
		}
		return string(data)
	}
	list := request("GET", "", 200)
	for _, private := range []string{"private-script", "token", "endpoint", "setup_key"} {
		if strings.Contains(list, private) {
			t.Error("private state leaked")
		}
	}
	a, b, c := "/"+string(attached), "/"+string(managed), "/"+string(free)
	var st api.MachineStatus
	check(t, json.Unmarshal([]byte(request("GET", a, 200)), &st))
	if st.Ready || st.Online || st.Provider != "existing" {
		t.Fatal("wrong offline Machine", st)
	}
	request("DELETE", b, 409)
	request("DELETE", c, 409)
	request("DELETE", a, 204)
	request("DELETE", a, 204)
}

func TestDisconnectRejectsBusyAndManagedMachines(t *testing.T) {
	db := storetest.Open(t, events.Schema, hosts.Schema, places.Schema, machines.Schema)
	log := events.New()
	hs, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	ms := machines.New(db, log, hs, placestest.Config())
	var managed, personal id.Machine
	check(t, db.Write(t.Context(), func(tx *store.Tx) error {
		var err error
		managed, err = ms.Reserve(tx, machines.Spec{})
		if err != nil {
			return err
		}
		personal, err = ms.Attach(tx, "h")
		if err != nil {
			return err
		}
		return ms.Assign(tx, personal, id.New[id.Project]())
	}))
	mux := http.NewServeMux()
	for pattern, h := range Personal(workflows.Personal{DB: db, Hosts: hs, Machines: ms}, log) {
		mux.HandleFunc(pattern, h)
	}
	for _, m := range []id.Machine{managed, personal} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest("DELETE", "/v1/personal-machines/"+string(m), nil))
		if response.Code != http.StatusConflict {
			t.Errorf("wrong response: %d", response.Code)
		}
		if _, err := ms.Status(t.Context(), m); err != nil {
			t.Error(err)
		}
	}
}
