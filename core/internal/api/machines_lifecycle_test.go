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
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/workflows"
	"github.com/acentricai/projects/internal/link/linktest"
)

func TestMachineLifecycleOperator(t *testing.T) {
	db := storetest.Open(t, events.Schema, machines.Schema)
	host := &linktest.Machine{}
	host.SetOnline(false)
	ms := machines.New(db, events.New(), commandRegistry{host})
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
		return err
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
	request := func(method, path, key, body string, want int) string {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), method, "http://core"+base+path, strings.NewReader(body))
		check(t, err)
		r.Header.Set(api.KeyHeader, key)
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
	list := request("GET", "", "", "", 200)
	for _, private := range []string{"private-script", "token", "endpoint", "setup_key"} {
		if strings.Contains(list, private) {
			t.Error("private state leaked")
		}
	}
	a, b, c := "/"+string(attached), "/"+string(managed), "/"+string(free)
	var st api.MachineStatus
	check(t, json.Unmarshal([]byte(request("GET", a, "", "", 200)), &st))
	if st.Ready || st.Online || st.Provider != "existing" || len(st.Capabilities) == 0 {
		t.Fatal("offline capabilities", st)
	}
	if !strings.Contains(request("GET", b+"/power", "", "", 200), "unallocated") {
		t.Fatal("power allocated compute")
	}
	request("DELETE", b, "", "", 409)
	request("POST", b+"/provision", "operator", "", 409)
	request("POST", c+"/provision", "", "", 400)
	request("POST", c+"/provision", "operator", "", 200)
	request("POST", c+"/provision", "operator", "", 200)
	request("POST", a+"/provision", "operator", "", 409)
	request("POST", c+"/setup/retry", "key", `{"attempt":1}`, 409)
	request("POST", c+"/setup/retry", "key", `{"script":"manual"}`, 400)
	request("PUT", a+"/network", "", `{"network_id":"`+string(project)+`"}`, 403)
	n := request("PUT", a+"/network", "", `{"network_id":"manual"}`, 200)
	if got := request("GET", a+"/network", "", "", 200); got != n || !strings.Contains(got, ".project.internal") {
		t.Fatal(got)
	}
	host.SetOnline(true)
	lease, err := ms.Acquire(t.Context(), attached)
	check(t, err)
	if got := request("PUT", a+"/network", "", `{"network_id":"manual"}`, 200); got != n {
		t.Fatal("membership changed on replay")
	}
	request("PUT", a+"/network", "", `{"network_id":"other"}`, 409)
	lease.Release()
	request("DELETE", c, "", "", 409)
	request("DELETE", a, "", "", 204)
	request("DELETE", a, "", "", 204)
}

func TestDisconnectRejectsBusyAndManagedMachines(t *testing.T) {
	db := storetest.Open(t, events.Schema, hosts.Schema, machines.Schema)
	log := events.New()
	hs, err := hosts.New(db, storetest.Dir(t))
	check(t, err)
	ms := machines.New(db, log, hs)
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
		_, err = ms.JoinNetwork(tx, personal, "manual")
		return err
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
