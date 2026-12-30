package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The candidate changes configuration on init. The supervisor records the
// running version and can fail once (or persistently, even during rollback).
const mockHost = `#!/bin/sh
set -eu
if [ "$1" = version ]; then echo '@release@ linux-amd64'; exit; fi
[ "$1 $2 $4 $5 $6 $7 $8" = 'init -state -core-key public -mode reverse-ws -address' ]
if read -r line; then exit 10; fi
mkdir -p "$3/commands"
echo '@release@' >"$3/host.json"
echo '{"id":"same-host"}'
`

const mockSupervisor = `#!/bin/sh
set -eu
if read -r line; then exit 11; fi
if [ "$OS" = Linux ]; then [ "$1" = --user ]; shift; fi
case "$1" in
  is-active|print) test -f running ;;
  stop|bootout) echo stop >>history; rm -f running ;;
  enable|bootstrap)
    if [ -f reject ]; then rm reject; exit 42; fi
    if [ -f broken ]; then exit 43; fi
    cp .projects-machine/state/host.json running
    cat running >>history ;;
  daemon-reload|reset-failed|disable) ;;
  *) exit 44 ;;
esac
`

const mockLoginctl = `#!/bin/sh
set -eu
echo "$*" >>login-calls
case "$*" in
  '--no-ask-password show-user 501 --property=Linger --value')
    if [ -f linger ]; then echo yes; else echo no; fi ;;
  '--no-ask-password enable-linger')
    echo 'supervisor output'
    if [ -f denied ]; then echo 'private error' >&2; exit 1; fi
    touch linger ;;
  *) exit 2 ;;
esac
`

type installer struct {
	t      *testing.T
	home   string
	env    []string
	script string
	stderr string
}

func newInstaller(t *testing.T, platform string) *installer {
	t.Helper()
	script, err := os.ReadFile("install-host.sh")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	i := &installer{t: t, home: home, script: string(script), env: []string{
		"PATH=" + home, "HOME=" + home, "TMPDIR=" + home, "OS=" + platform,
	}}
	// Use a private PATH, not even a fallback to the system's supervisor.
	// Report a user account even on root CI: no writes to a system unit path.
	for _, tool := range strings.Fields("sh cat mkdir rmdir rm touch cmp cp curl dirname grep gzip head install ln mktemp mv readlink sed tar") {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(home, tool)); err != nil {
			t.Fatal(err)
		}
	}
	i.put("id", "#!/bin/sh\necho 501\n")
	i.put("uname", `#!/bin/sh
if [ "$1" = -s ]; then echo "$OS"; else echo x86_64; fi
`)
	i.put("plutil", "#!/bin/sh\ntest \"$1\" = -lint\n")
	i.put("systemctl", mockSupervisor)
	i.put("launchctl", mockSupervisor)
	i.put("loginctl", mockLoginctl)
	i.put("install.sh", i.script)
	return i
}

func (i *installer) put(name, content string) {
	i.t.Helper()
	if err := os.WriteFile(filepath.Join(i.home, name), []byte(content), 0700); err != nil {
		i.t.Fatal(err)
	}
}

func (i *installer) file(name string) string {
	i.t.Helper()
	data, err := os.ReadFile(filepath.Join(i.home, name))
	if err != nil {
		i.t.Fatal(err)
	}
	return string(data)
}

func (i *installer) absent(names ...string) {
	i.t.Helper()
	for _, name := range names {
		if _, err := os.Lstat(filepath.Join(i.home, name)); !os.IsNotExist(err) {
			i.t.Fatalf("unexpected %s (%v)", name, err)
		}
	}
}

func (i *installer) run(success bool, input string, args ...string) string {
	i.t.Helper()
	ctx, cancel := context.WithTimeout(i.t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", args...)
	cmd.Dir = i.home
	cmd.Env = i.env
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	i.stderr = stderr.String()
	if (err == nil) != success || ctx.Err() != nil {
		i.t.Fatalf("installer: %v, stderr %s", err, i.stderr)
	}
	if !success {
		return i.stderr
	}
	return string(data)
}

func (i *installer) install(success bool, version, token, core string) string {
	i.t.Helper()
	i.put("candidate", strings.ReplaceAll(mockHost, "@release@", version))
	args := []string{"install.sh", "candidate", i.home + "/.projects-machine", "projects", "user", core, "reverse-ws", "wss://example.test/machine/connect"}
	if token != "" {
		args = append(args, token)
	}
	out := i.run(success, "not installer input\n", args...)
	if success && out != "{\"id\":\"same-host\"}\n" {
		i.t.Fatalf("unexpected registration: %q", out)
	}
	return out
}

func (i *installer) finalize(success bool, action, token string) {
	i.t.Helper()
	i.run(success, i.script, "-s", "--", action, i.home+"/.projects-machine", "projects", "user", token)
}

const root = ".projects-machine/"
const journal = root + ".host-update"

func TestInstallTransaction(t *testing.T) {
	for _, platform := range []string{"Linux", "Darwin"} {
		t.Run(platform, func(t *testing.T) {
			i := newInstaller(t, platform)
			i.install(true, "v1", "one", "public")
			for _, name := range []string{"tools", "show"} {
				target, err := os.Readlink(filepath.Join(i.home, root, "bin", name))
				if err != nil || target != "../libexec/host" {
					t.Fatalf("invalid %s link: %s (%v)", name, target, err)
				}
			}
			if platform == "Linux" {
				unit := i.file(".config/systemd/user/projects-host-projects.service")
				if !strings.Contains(unit, "KillMode=process") || strings.Contains(unit, "User=") {
					t.Fatal("wrong user service")
				}
			} else if !strings.Contains(i.file("Library/LaunchAgents/projects-host-projects.plist"), "<key>AbandonProcessGroup</key><true/>") {
				t.Fatal("wrong LaunchAgent")
			}
			i.finalize(false, "commit", "another")
			i.finalize(false, "rollback", "another")
			i.finalize(true, "commit", "one")
			i.finalize(true, "commit", "one") // lost acknowledgement
			i.install(true, "v1", "two", "public")
			i.absent(journal)
			if i.file("history") != "v1\n" {
				t.Fatal("identical service restarted")
			}
			i.install(true, "v1", "", "public") // standalone forces a reinstall
			i.absent(journal)
			if i.file("history") != "v1\nstop\nv1\n" {
				t.Fatal("standalone did not restart")
			}
			i.put(root+"state/commands/live", "untouched")
			i.put(root+"state/identity", "untouched")
			i.install(true, "v2", "three", "public") // interrupted before commit
			before := i.file("history")
			if msg := i.install(false, "v3", "four", "other"); !strings.Contains(msg, "another Core") || i.file("history") != before {
				t.Fatal("foreign Core disturbed the service")
			}
			i.install(true, "v3", "four", "public")
			if i.file("history") != before+"stop\nv1\nstop\nv3\n" {
				t.Fatal("retry omitted pending rollback")
			}
			i.finalize(true, "rollback", "four")
			i.finalize(true, "rollback", "four")
			i.absent(journal, root+".install-lock")
			if platform == "Darwin" {
				i.absent("login-calls")
			}
			if i.file("running") != "v1\n" || i.file(root+"state/commands/live") != "untouched" || i.file(root+"state/identity") != "untouched" {
				t.Fatal("lost running state")
			}
		})
	}
}

func TestInstallerLinger(t *testing.T) {
	i := newInstaller(t, "Linux")
	const check = "--no-ask-password show-user 501 --property=Linger --value\n"
	const enable = "--no-ask-password enable-linger\n"
	i.install(true, "v1", "one", "public")
	if i.stderr != "" || i.file("login-calls") != check+enable {
		t.Fatal("did not silently enable linger")
	}
	i.finalize(true, "commit", "one")
	i.install(true, "v1", "two", "public")
	if i.stderr != "" || i.file("login-calls") != check+enable+check {
		t.Fatal("already enabled linger should only be checked")
	}

	// A no-op install can repair linger. A denial or missing loginctl should
	// leave the service running and print only the manual step on stderr.
	i.put("login-calls", "")
	i.put("denied", "")
	for _, name := range []string{"linger", "loginctl"} {
		if err := os.Remove(filepath.Join(i.home, name)); err != nil {
			t.Fatal(err)
		}
		i.install(true, "v1", "three", "public")
		if !strings.HasSuffix(i.stderr, `sudo loginctl enable-linger "$(id -un)"`+"\n") || strings.Contains(i.stderr, "private error") {
			t.Fatalf("unexpected linger guidance: %q", i.stderr)
		}
	}
	if i.file("login-calls") != check+enable || i.file("history") != "v1\n" {
		t.Fatal("no-op install skipped linger repair or restarted service")
	}
}

func TestInstallerRollsBackOnFailure(t *testing.T) {
	i := newInstaller(t, "Linux")
	i.put("reject", "")
	i.install(false, "v1", "one", "public")
	i.absent("running", journal, "login-calls", root+"bin/tools", root+"libexec/host", ".config/systemd/user/projects-host-projects.service")
	i.install(true, "v1", "one", "public")
	i.finalize(true, "commit", "one")
	i.put("reject", "")
	i.install(false, "v2", "two", "public")
	i.absent(journal)
	if i.file("running") != "v1\n" {
		t.Fatal("previous version not restarted")
	}
	i.put("broken", "")
	i.install(false, "v2", "three", "public")
	if i.file(journal+"/token") != "three\n" {
		t.Fatal("journal lost despite failed rollback")
	}
	if err := os.Remove(filepath.Join(i.home, "broken")); err != nil {
		t.Fatal(err)
	}
	i.finalize(true, "rollback", "three")
	i.absent(journal)
	if i.file("running") != "v1\n" {
		t.Fatal("recovery failed")
	}
}

func TestInstallerLock(t *testing.T) {
	i := newInstaller(t, "Linux")
	i.install(true, "v1", "one", "public")
	if err := os.Mkdir(filepath.Join(i.home, root, ".install-lock"), 0700); err != nil {
		t.Fatal(err)
	}
	i.put(root+".install-lock/pid", fmt.Sprint(os.Getpid()))
	i.install(false, "v2", "two", "public")
	i.finalize(false, "rollback", "one")
	if i.file(journal+"/token") != "one\n" || i.file("history") != "v1\n" {
		t.Fatal("concurrent installer bypassed the lock")
	}
}

// Feed the downloaded script to sh, including its real package and callback
// requests. A negative reply drops the connection before sending a response.
func (i *installer) personal(success bool, release, key string, replies ...int) []string {
	i.t.Helper()
	archive, err := Pack([]byte(strings.ReplaceAll(mockHost, "@release@", release)), []byte(i.script))
	if err != nil {
		i.t.Fatal(err)
	}
	var requests []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/machine/")
		requests = append(requests, path)
		if r.Header.Get("Authorization") != "Bearer fixture" {
			i.t.Error("missing authorization")
		}
		if path == "package/"+release+"/linux-amd64" {
			w.Write(archive)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || string(data) != "{\"id\":\"same-host\"}\n" || r.Header.Get("Origin") != "http://"+r.Host {
			i.t.Error("bad registration request")
		}
		if len(replies) == 0 {
			i.t.Error("unexpected retry")
			w.WriteHeader(500)
			return
		}
		status := replies[0]
		replies = replies[1:]
		if status < 0 {
			panic(http.ErrAbortHandler)
		}
		if status == 307 {
			w.Header().Set("Location", "/unexpected")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	data, err := os.ReadFile("../../core/internal/hosts/personal_install.sh")
	if err != nil {
		i.t.Fatal(err)
	}
	script := strings.NewReplacer(
		"@origin@", srv.URL,
		"@address@", "ws"+strings.TrimPrefix(srv.URL, "http")+"/machine/connect",
		"@public@", key, "@token@", "fixture", "@version@", release, "@transaction@", "test-update",
	).Replace(string(data))
	out := i.run(success, script)
	srv.Close()
	if success && !strings.Contains(out, "Machine connected.") {
		i.t.Fatal("missing success message")
	}
	if key != "public" && !strings.Contains(out, "another Core") {
		i.t.Fatal("missing Core mismatch diagnostic")
	}
	i.absent(journal, root+".install-lock")
	return requests
}

func TestPersonalUpdate(t *testing.T) {
	i := newInstaller(t, "Linux")
	i.personal(false, "v1", "public", 503)
	i.absent("running", root+".host-options", root+"libexec/host")
	if got := i.personal(true, "v1", "public", 204); strings.Join(got, ",") != "package/v1/linux-amd64,register" {
		t.Fatal(got)
	}
	if got := i.personal(true, "v2", "public", 204); strings.Join(got, ",") != "package/v2/linux-amd64,update" {
		t.Fatal(got)
	}
	history := i.file("history")
	if got := i.personal(false, "v3", "other"); len(got) != 0 || i.file("history") != history {
		t.Fatal("another Core reached the installer")
	}
	for _, status := range []int{307, 409, 503, -1} {
		got := i.personal(false, "v3", "public", status)
		if strings.Join(got, ",") != "package/v3/linux-amd64,update" || i.file("running") != "v2\n" {
			t.Fatalf("status %d: unexpected retry or rollback: %v", status, got)
		}
	}
	if got := i.personal(true, "v3", "public", 404, 204); strings.Join(got, ",") != "package/v3/linux-amd64,update,register" || i.file("running") != "v3\n" {
		t.Fatal(got)
	}
}
