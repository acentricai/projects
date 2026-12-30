//go:build darwin || linux

package daemon

import (
	"os"
	"runtime"
	"sync"
	"testing"

	m "github.com/acentricai/projects/internal/link"
)

func TestMachineInfo(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)
	d := testDaemon(t, dir)
	info := d.Info()
	check(t, info.ID.Validate())
	if info.ID != d.Identity().Peer().MachineID() {
		t.Fatal("machine ID does not match installation key")
	}
	hostname, err := os.Hostname()
	check(t, err)
	if !info.Online || info.Hostname != hostname || info.Home != home || info.User == "" || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH || info.DaemonVersion == "" {
		t.Fatalf("incomplete machine info: %+v", info)
	}
	check(t, d.Close())
	info.Online = false
	if d.Info() != info {
		t.Fatal("lost machine details on shutdown")
	}
	reopened := testDaemon(t, dir).Info()
	if reopened.ID != info.ID || !reopened.Online {
		t.Fatal("identity changed on restart")
	}
	if testDaemon(t, t.TempDir()).Info().ID == info.ID {
		t.Fatal("shared identity between installations")
	}
}

func TestMachineConcurrentFirstOpen(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	check(t, err)
	var ids [20]m.MachineID
	var wg sync.WaitGroup
	for i := range ids {
		wg.Go(func() {
			d, err := Open(dir, exe)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = d.Info().ID
			d.Close()
		})
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatal("concurrent openers disagreed on the machine ID")
		}
	}
}
