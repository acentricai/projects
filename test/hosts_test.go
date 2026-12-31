package test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/api"
)

// Keep the real service a child of this test. Each mock supervisor call waits
// for the old process to release its state before allowing the next init.
func personalSupervisor(t *testing.T, home string) func() {
	t.Helper()
	const supervisor = `#!/bin/sh
set -eu
if [ "$1" = --user ]; then shift; fi
case "$1" in
  enable|bootstrap) action=start ;;
  stop|bootout) action=stop ;;
  is-active|print) action=status ;;
  daemon-reload|reset-failed|disable) exit 0 ;;
  *) exit 2 ;;
esac
exec curl -qfsS --unix-socket "$HOME/control.sock" "http://local/$action"
`
	for _, name := range []string{"systemctl", "launchctl"} {
		check(t, os.WriteFile(filepath.Join(home, name), []byte(supervisor), 0700))
	}
	// The installer PATH cannot fall back to a real system supervisor.
	for _, tool := range strings.Fields("sh cat mkdir rmdir rm touch cmp cp curl dirname grep gzip head id install ln mktemp mv readlink sed tar uname") {
		path, err := exec.LookPath(tool)
		check(t, err)
		check(t, os.Symlink(path, filepath.Join(home, tool)))
	}
	if runtime.GOOS == "darwin" {
		check(t, os.Symlink("/usr/bin/plutil", filepath.Join(home, "plutil")))
	}
	root := filepath.Join(home, ".projects-host")
	var mu sync.Mutex
	var host *exec.Cmd
	stop := func() {
		if host == nil {
			return
		}
		p := host.Process
		_ = p.Signal(syscall.SIGTERM)
		kill := time.AfterFunc(5*time.Second, func() { _ = p.Kill() })
		err := host.Wait()
		kill.Stop()
		host = nil
		if err != nil {
			t.Errorf("stop Host: %v", err)
		}
	}
	ln, err := net.Listen("unix", filepath.Join(home, "control.sock"))
	check(t, err)
	srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.URL.Path {
		case "/start":
			if host != nil {
				w.WriteHeader(409)
				return
			}
			cmd := exec.Command(filepath.Join(root, "libexec/host"), "run", "-state", filepath.Join(root, "state"))
			cmd.Env = []string{"SHELL=/bin/false"} // Do not load the user's actual login profile.
			if err := cmd.Start(); err != nil {
				t.Errorf("start Host: %v", err)
				w.WriteHeader(500)
				return
			}
			host = cmd
		case "/stop":
			stop()
		case "/status":
			if host == nil {
				w.WriteHeader(404)
			}
		}
	})}
	go srv.Serve(ln)
	shutdown := func() { mu.Lock(); defer mu.Unlock(); stop() }
	t.Cleanup(func() { srv.Close(); shutdown() })
	return shutdown
}

// Only the disposable macOS runner can opt in to a real login service.
// Keep even its plist under a private HOME and never stop a preexisting job.
func launchAgent(t *testing.T, home string) func() {
	t.Helper()
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" {
		t.Fatal("expected a GitHub-hosted Apple Silicon runner")
	}
	const label = "projects-host-projects"
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	target := domain + "/" + label
	check(t, exec.Command("/bin/launchctl", "print", domain).Run())
	loaded := func() bool { return exec.Command("/bin/launchctl", "print", target).Run() == nil }
	if loaded() {
		t.Fatal("a personal Host is already installed")
	}
	// Use launchd, not personalSupervisor's shim, for every installation.
	stop := func() {
		t.Helper()
		check(t, exec.Command("/bin/launchctl", "bootout", target).Run())
		eventually(t, func() error {
			if loaded() {
				return errors.New("LaunchAgent still loaded")
			}
			return nil
		})
	}
	t.Cleanup(func() {
		if loaded() {
			stop()
		} else if !t.Failed() {
			t.Error("reinstalled LaunchAgent is missing")
		}
		if !t.Failed() {
			attrs, err := exec.Command("/usr/bin/xattr", filepath.Join(home, ".projects-host/libexec/host")).Output()
			check(t, err)
			t.Logf("installed Host has com.apple.quarantine: %t", bytes.Contains(attrs, []byte("com.apple.quarantine")))
			check(t, os.Remove(filepath.Join(home, "Library/LaunchAgents", label+".plist")))
			check(t, os.RemoveAll(filepath.Join(home, ".projects-host")))
		}
	})
	return stop
}

func TestPersonalMachine(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("personal installation requires a non-root test account")
	}
	t.Parallel()
	l := newLab(t)
	versions := t.TempDir()
	build := func(version string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", "run", "./deploy/host", "-version", version, "-platforms", runtime.GOOS+"-"+runtime.GOARCH, "-out", versions)
		cmd.Dir = ".."
		cmd.Stderr = os.Stderr
		check(t, cmd.Run())
	}
	build("v1.2.3")
	digest := l.putImage(t)
	l.script(t, fmt.Sprintf(`[{"when":"probe","steps":[{"calls":[
 {"id":"probe","name":"bash","arguments":{"cwd":%q,"command":"tools ping && show test.webp && exit 23"}}
 ]}]}]`, l.dir),
		"-host-releases", versions, "-machine-origin", "http://"+l.address)
	verifySignout(t, l)
	home, err := os.MkdirTemp("/tmp", "personal-") // short Unix socket on macOS
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(home) })
	path := home
	var stop func()
	if os.Getenv("TEST_LAUNCH_AGENT") == "1" {
		t.Log("install and update a real macOS LaunchAgent")
		path = "/usr/bin:/bin:/usr/sbin:/sbin"
		stop = launchAgent(t, home)
	} else {
		stop = personalSupervisor(t, home)
	}
	issue := func(key string) api.MachineLink {
		t.Helper()
		r, err := http.NewRequestWithContext(t.Context(), "POST", "http://core/v1/machine-links", nil)
		check(t, err)
		r.Header.Set(api.KeyHeader, key)
		r.Header.Set(api.ClientHeader, "personal-install")
		res, err := l.operator.Do(r)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal(res.Status)
		}
		var link api.MachineLink
		check(t, json.NewDecoder(res.Body).Decode(&link))
		if link.ID == "" || !strings.Contains(link.Command, "/machine/install") {
			t.Fatal("missing install link")
		}
		return link
	}
	install := func(link api.MachineLink) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
		defer cancel()
		// Neither the command nor its output should appear in diagnostics.
		cmd := exec.CommandContext(ctx, "/bin/sh")
		cmd.Dir = home
		cmd.Env = []string{"HOME=" + home, "PATH=" + path, "TMPDIR=" + home}
		cmd.Stdin = strings.NewReader(link.Command + "\n")
		out, err := cmd.Output()
		check(t, err)
		if !bytes.Contains(out, []byte("Machine connected.")) {
			t.Fatal("installation not confirmed")
		}
	}
	host := func(version string) api.HostStatus {
		t.Helper()
		var list []api.HostStatus
		check(t, l.request(t, "GET", "/hosts", "", nil, &list))
		if len(list) != 1 || !list[0].Ready || list[0].Version != version {
			t.Fatalf("expected one ready Host at %s", version)
		}
		return list[0]
	}
	first := issue("first")
	install(first)
	before := host("v1.2.3")
	waitMachine := func(online, available bool) {
		t.Helper()
		eventually(t, func() error {
			var list []api.PersonalMachine
			if err := l.request(t, "GET", "/personal-machines", "", nil, &list); err != nil {
				return err
			}
			if len(list) != 1 || list[0].ID != first.ID || list[0].Name == "" || list[0].OS != runtime.GOOS || list[0].Arch != runtime.GOARCH {
				return errors.New("expected the original Machine and platform")
			}
			if list[0].Online != online || list[0].Available != available {
				return fmt.Errorf("expected personal Machine online = %t and available = %t", online, available)
			}
			return nil
		})
	}
	waitMachine(true, true)

	// This command already holds the Machine when the installer stops the
	// daemon. It must not be replayed and only the upgraded Host may see its
	// callback. Keep both release builds outside the command timeout.
	build("v1.2.4")
	upgrade := issue("upgrade")
	var running api.Command
	cmd := api.StartCommand{Cwd: home, TimeoutMS: 30000, Bash: `set -eu
echo $$ >> started
until test -f resume; do test -d "$PWD"; sleep .02; done
tools ping
echo $$`}
	check(t, l.request(t, "POST", "/machines/"+string(first.ID)+"/commands", "upgrade-check", cmd, &running))
	eventually(t, func() error { _, err := os.Stat(filepath.Join(home, "started")); return err })
	waitMachine(true, false)
	remove := "/personal-machines/" + string(first.ID)
	r, err := http.NewRequestWithContext(t.Context(), "DELETE", "http://core/v1"+remove, nil)
	check(t, err)
	res, err := l.operator.Do(r)
	check(t, err)
	res.Body.Close()
	if res.StatusCode != 409 {
		t.Fatalf("disconnect while running: %s", res.Status)
	}

	install(upgrade)
	after := host("v1.2.4")
	if after.ID != before.ID || after.Generation <= before.Generation {
		t.Fatal("upgrade did not reconnect the same Host")
	}
	waitMachine(true, false)
	check(t, os.WriteFile(filepath.Join(home, "resume"), nil, 0600))
	var done api.Command
	check(t, l.request(t, "GET", "/commands/"+string(running.ID)+"?wait_ms=10000", "", nil, &done))
	started, err := os.ReadFile(filepath.Join(home, "started"))
	check(t, err)
	if done.State != "exited" || done.Result == nil || done.Result.ExitCode == nil || *done.Result.ExitCode != 0 || string(done.Result.Tail) != "pong\n"+string(started) {
		t.Fatalf("original command did not call back once through the updated Host: %s", done.State)
	}
	waitMachine(true, true)
	stop()
	waitMachine(false, false)
	check(t, l.request(t, "DELETE", remove, "", nil, nil))
	var list []api.PersonalMachine
	check(t, l.request(t, "GET", "/personal-machines", "", nil, &list))
	if len(list) != 0 {
		t.Fatal("disconnected Machine still listed")
	}
	eventually(t, func() error {
		var hosts []api.HostStatus
		if err := l.request(t, "GET", "/hosts", "", nil, &hosts); err != nil {
			return err
		}
		if len(hosts) != 0 {
			return errors.New("disconnected Host still enrolled")
		}
		return nil
	})

	// Disconnect revoked the pin, not the computer. Its on-disk installation
	// must be able to enroll again under a fresh reservation.
	again := issue("again")
	install(again)
	check(t, l.request(t, "GET", "/personal-machines", "", nil, &list))
	if host("v1.2.4").ID != before.ID || len(list) != 1 || list[0].ID != again.ID || list[0].ID == first.ID {
		t.Fatal("reinstall did not bind the same Host to the fresh Machine")
	}
	manager := l.create(t, api.AttachedMachine{ID: again.ID})
	l.send(t, manager, "probe", "probe")
	all := l.waitFor(t, manager, "committed", "Exit code 23")
	if len(all) < 3 || !bytes.Contains(all[2].Event, []byte("pong")) || !bytes.Contains(all[2].Event, []byte(digest)) {
		t.Fatal("missing tools response or shown image in the Manager's Bash result")
	}
}

// A command copied before a device was removed must stop working, even
// without a browser session at the separate installer endpoint.
func verifySignout(t *testing.T, l *lab) {
	t.Helper()
	addr := freeAddress(t)
	browser := pairedBrowser(t, startGateway(t, addr, filepath.Join(l.dir, "client.sock")), addr)
	call := func(method, path string, out any) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+addr+path, nil)
		check(t, err)
		if method == "POST" {
			req.Header.Set(api.KeyHeader, "install")
		}
		res, err := browser.Do(req)
		check(t, err)
		defer res.Body.Close()
		if res.StatusCode >= 300 {
			t.Fatal(res.Status)
		}
		if out != nil {
			check(t, json.NewDecoder(res.Body).Decode(out))
		}
	}
	var link api.MachineLink
	call("POST", "/v1/machine-links", &link)
	var links []api.MachineLink
	call("GET", "/v1/machine-links", &links)
	if len(links) != 1 || links[0] != link {
		t.Fatal("browser did not recover its unused link")
	}
	_, rest, _ := strings.Cut(link.Command, "Bearer ")
	token, _, _ := strings.Cut(rest, "'")
	invoke := func(method, path, body string) int {
		req, err := http.NewRequestWithContext(t.Context(), method, "http://"+l.address+"/machine/"+path, strings.NewReader(body))
		check(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		check(t, err)
		res.Body.Close()
		return res.StatusCode
	}
	if invoke("GET", "install", "") != 200 || invoke("POST", "register", strings.Repeat(" ", 17<<10)+"{}") != 413 || invoke("POST", "register", "{}") != 400 || invoke("GET", "install", "") != 200 {
		t.Fatal("invalid submissions must not spend a valid link")
	}
	call("DELETE", "/api/session", nil)
	eventually(t, func() error {
		if invoke("GET", "install", "") != 401 {
			return errors.New("link survived device removal")
		}
		return nil
	})
}
