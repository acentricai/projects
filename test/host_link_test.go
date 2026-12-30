package test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// A real Core executes its fixed connectivity command, which calls back over
// the authenticated tools socket. Neither Gateway nor a provider is running.
func TestCoreConnectivity(t *testing.T) {
	dir, err := os.MkdirTemp("", "core-link")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	addr := freeAddress(t)
	client := filepath.Join(dir, "client.sock")
	startCore := func() *exec.Cmd { return start(t, "core", "-state", dir, "-client", client, "-inbound", addr) }
	core := startCore()
	operator := onSocket(filepath.Join(dir, "operator.sock"))
	const hosts = "http://core/v1/hosts"
	get := func(url string, into any) error {
		res, err := operator.Get(url)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != 200 {
			return errors.New(res.Status)
		}
		return json.NewDecoder(res.Body).Decode(into)
	}
	var key api.CoreKey
	eventually(t, func() error { return get(hosts+"/key", &key) })
	res, err := onSocket(client).Get(hosts + "/key")
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatal("client socket leaked Host API")
	}

	state := filepath.Join(dir, "host-state")
	// Install into a private directory so the test cannot collide with another
	// Host test or pick up the system tools command.
	binary := filepath.Join(dir, "host")
	data, err := os.ReadFile(filepath.Join(bin, "host"))
	check(t, err)
	check(t, os.WriteFile(binary, data, 0700))
	check(t, os.Symlink(binary, filepath.Join(dir, "tools")))
	out, err := exec.Command(binary, "init", "-state", state, "-core-key", base64.StdEncoding.EncodeToString(key.PublicKey), "-mode", "reverse-ws", "-address", "ws://"+addr+"/machine/connect").Output()
	check(t, err)
	var reg api.HostRegistration
	check(t, json.Unmarshal(out, &reg))
	post := func(path, key string, data []byte, want int) {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "POST", hosts+path, bytes.NewReader(data))
		check(t, err)
		r.Header.Set(api.KeyHeader, key)
		res, err := operator.Do(r)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s: %s", path, res.Status)
		}
	}
	post("", "first", out, 200)
	post("", "first", out, 200)
	post("", "second", out, 409)
	host := exec.Command(binary, "run", "-state", state)
	host.Env = append(os.Environ(), "SHELL=/bin/false")
	check(t, host.Start())
	t.Cleanup(func() { host.Process.Kill(); host.Wait() })
	probe := func() {
		eventually(t, func() error {
			var list []api.HostStatus
			if err := get(hosts, &list); err != nil {
				return err
			}
			if len(list) != 1 || list[0].ID != reg.ID || !list[0].Ready {
				return errors.New("Host not ready")
			}
			return nil
		})
		post("/"+string(reg.ID)+"/probe", "", nil, 204)
	}
	probe()
	check(t, core.Process.Kill())
	_ = core.Wait()
	startCore()
	probe()
}
