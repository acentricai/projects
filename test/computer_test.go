package test

import (
	"encoding/base64"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// The launcher supplies the address and pin, but only the local user can
// give Core permission. Neither Core's startup nor a grant creates a Host.
func TestAutomaticComputer(t *testing.T) {
	t.Setenv("BOAT_API_KEY", "")
	l := newLab(t)
	dir := filepath.Join(l.dir, "connection")
	start(t, "host", "connection", "-state", dir)
	local := func(args ...string) *exec.Cmd {
		return exec.Command(filepath.Join(bin, "host"), append([]string{"connection", "-state", dir}, args...)...)
	}
	var status struct {
		Address   string `json:"address"`
		PublicKey string `json:"public_key"`
	}
	eventually(t, func() error {
		data, err := local("status").Output()
		if err != nil {
			return err
		}
		return json.Unmarshal(data, &status)
	})
	flags := []string{"-connection", "ws://" + status.Address, "-connection-key", status.PublicKey}
	l.boot(t, "core", flags...)
	var place api.Place
	expect := func(state api.PlaceState) {
		t.Helper()
		var all []api.Place
		check(t, l.request(t, "GET", "/places", "", nil, &all))
		if len(all) != 1 || all[0].State != state || all[0].Kind != api.PlaceComputer || !all[0].Managed || all[0].Machines != 0 {
			t.Fatalf("want one automatic computer, %s and unused", state)
		}
		if place.ID != "" && place.ID != all[0].ID {
			t.Fatal("automatic place replaced")
		}
		place = all[0]
	}
	expect(api.PlaceRejected)
	var key api.CoreKey
	check(t, l.request(t, "GET", "/hosts/key", "", nil, &key))
	pub := base64.StdEncoding.EncodeToString(key.PublicKey)
	check(t, local("allow", "test", pub).Run())
	expect(api.PlaceConnected)
	l.crash(t)
	l.boot(t, "core")
	expect(api.PlaceAway)
	l.crash(t)
	l.boot(t, "core", flags...)
	expect(api.PlaceConnected)
	check(t, local("deny", pub).Run())
	expect(api.PlaceRejected)
}
