package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type commandRegistry struct{ host *linktest.Machine }

func (r commandRegistry) Ready(id.Host) (int64, bool)           { return 1, true }
func (r commandRegistry) Machine(id.Host) (link.Machine, error) { return r.host, nil }

func TestCommandExecution(t *testing.T) {
	db := storetest.Open(t, events.Schema, places.Schema, machines.Schema, commands.Schema)
	host := &linktest.Machine{}
	started := make(chan link.CommandID, 2)
	host.AfterStart = func(ctx context.Context, native link.CommandID) error {
		started <- native
		return nil
	}
	ms := machines.New(db, events.New(), commandRegistry{host}, placestest.Config())
	var machine id.Machine
	check(t, db.Write(t.Context(), func(tx *store.Tx) error { var err error; machine, err = ms.Attach(tx, "h"); return err }))
	jobs := commands.New(db, ms)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- jobs.Run(ctx, commands.Handlers{}) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Error(err)
		}
	})
	server, err := build(api.CommandRoutes, Commands(jobs))
	check(t, err)
	client, operator := start(t, server)
	path := "/v1/machines/" + string(machine) + "/commands"
	if status, _ := get(t, client, "GET", path); status != 404 {
		t.Fatal("commands exposed to client")
	}
	if status, _ := get(t, operator, "POST", path); status != 400 {
		t.Fatal("missing key accepted")
	}
	request := func(method, path, key, body string, want int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://core"+path, strings.NewReader(body))
		check(t, err)
		req.Header.Set(api.KeyHeader, key)
		resp, err := operator.Do(req)
		check(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		check(t, err)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, data)
		}
		return string(data)
	}
	for _, body := range []string{`{"bash":"x","agent":"a"}`, `{"bash":"x","timeout_ms":-1}`, `{"bash":"x","wait_ms":9223372036854775807}`, `{"bash":"x"}{}`} {
		request("POST", path, "one", body, 400)
	}
	const body = `{"program":"private-program","args":["private-arg"],"env":{"K":"private-env"},"stdin":"aGVsbG8="}`
	raw := request("POST", path, "one", body, 200)
	var st api.Command
	check(t, json.Unmarshal([]byte(raw), &st))
	if st.ID == "" || st.State != "running" || st.Machine != machine {
		t.Fatal(st)
	}
	native := <-started
	for _, v := range []string{raw, request("GET", path, "", "", 200)} {
		if strings.Contains(v, string(native)) || strings.Contains(v, "private-") || strings.Contains(v, "aGVsbG8=") {
			t.Fatal("exposed inputs or Host key")
		}
	}
	item := "/v1/commands/" + string(st.ID)
	request("GET", item+"?wait_ms=-1", "", "", 400)
	request("POST", path, "one", `{"bash":"false"}`, 409)
	host.Finish(native, 7, "raw output")
	retry := request("POST", path, "one", strings.TrimSuffix(body, "}")+`,"wait_ms":2000}`, 200)
	var result api.Command
	check(t, json.Unmarshal([]byte(retry), &result))
	if result.ID != st.ID || result.Result == nil || *result.Result.ExitCode != 7 || string(result.Result.Tail) != "raw output" || host.Starts() != 1 {
		t.Fatal(retry)
	}
	for _, query := range []string{"stream=other", "offset=-1", "follow=bad"} {
		request("GET", item+"/output?"+query, "", "", 400)
	}
	if got := request("GET", item+"/output?stream=combined&offset=4&follow=true", "", "", 200); got != "output" {
		t.Fatal(got)
	}
	request("DELETE", item, "", "", 204)
	request("GET", item, "", "", 404)
	request("POST", path, "one", body, 404)
}
