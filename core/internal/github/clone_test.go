package github

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// Exercise the real gh helper, Git's HTTPS credential lookup, and a private
// clone. A loopback-only CONNECT proxy routes github.com to the test server.
func TestPrivateClone(t *testing.T) {
	if _, err := exec.LookPath("gh"); err != nil {
		t.Skip("requires GitHub CLI")
	}
	ctx := t.Context()
	g := service(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"id":42,"login":"fixture"}`) })
	_, err := g.save(ctx, grant{Scope: "repo", AccessToken: "fixture-only"}, "")
	must(t, err)
	assigned := id.New[id.Machine]()
	resolve := g.CommandEnvironment(func(tx *store.Tx, m id.Machine) (bool, error) { return m == assigned, nil })
	if env, err := resolve(ctx, id.New[id.Machine]()); err != nil || len(env) != 0 {
		t.Fatal("export to unassigned Machine")
	}
	env, err := resolve(ctx, assigned)
	must(t, err)

	dir := t.TempDir()
	git := func(args ...string) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "PATH=" + os.Getenv("PATH"), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1"}
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		must(t, cmd.Run())
	}
	git("init", "-q", "private.git")
	git("-C", "private.git", "-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "test")
	git("-C", "private.git", "update-server-info")
	files := http.StripPrefix("/private.git/", http.FileServer(http.Dir(filepath.Join(dir, "private.git", ".git"))))
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, pass, ok := r.BasicAuth(); !ok || pass != "fixture-only" {
			w.Header().Set("WWW-Authenticate", `Basic realm="private"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		files.ServeHTTP(w, r)
	}))
	defer server.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "CONNECT" || r.Host != "github.com:443" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		target, err := net.Dial("tcp", server.Listener.Addr().String())
		if err != nil {
			t.Error(err)
			return
		}
		defer target.Close()
		client, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		fmt.Fprint(client, "HTTP/1.1 200 Connection established\r\n\r\n")
		go io.Copy(target, client)
		io.Copy(client, target)
	}))
	defer proxy.Close()
	git("-c", "http.proxy="+proxy.URL, "-c", "http.sslVerify=false", "clone", "https://github.com/private.git", "copy")
	git("-C", "copy", "rev-parse", "--verify", "HEAD")
}

func TestUnassignedDuringRefresh(t *testing.T) {
	ctx := t.Context()
	assigned := true
	g := service(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/user" {
			fmt.Fprint(w, `{"id":42,"login":"fixture"}`)
			return
		}
		assigned = false
		fmt.Fprint(w, `{"access_token":"updated"}`)
	})
	_, err := g.save(ctx, expiring, "")
	must(t, err)
	resolve := g.CommandEnvironment(func(*store.Tx, id.Machine) (bool, error) { return assigned, nil })
	if env, err := resolve(ctx, id.New[id.Machine]()); err != nil || len(env) != 0 || assigned {
		t.Fatal("wrong environment after assignment change", err)
	}
}

func TestCommandIdentity(t *testing.T) {
	ctx := t.Context()
	profile := `{"id":42,"login":"fixture","name":null,"email":"private"}`
	g := service(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, profile) })
	resolve := g.CommandEnvironment(func(*store.Tx, id.Machine) (bool, error) { return true, nil })
	machine := id.New[id.Machine]()
	if env, err := resolve(ctx, machine); err != nil || len(env) != 0 {
		t.Fatal("unexpected environment without a connection")
	}
	check := func(name, login string) {
		t.Helper()
		env, err := resolve(ctx, machine)
		must(t, err)
		if env[link.GitNameEnv] != name || env[link.GitEmailEnv] != "42+"+login+"@users.noreply.github.com" {
			t.Fatal("wrong Git identity")
		}
	}
	grant := grant{Scope: "repo", AccessToken: "fixture-only"}
	account, err := g.save(ctx, grant, "")
	must(t, err)
	check("fixture", "fixture")
	profile = `{"id":42,"login":"fixture","name":"Fixture\nName"}`
	must(t, g.Check(ctx))
	check("Fixture Name", "fixture")
	profile = `{"id":42,"login":"renamed","name":"New Name"}`
	_, err = g.save(ctx, grant, account)
	must(t, err)
	check("New Name", "renamed")
	profile = `{"id":42,"login":"renamed","name":"<>"}`
	must(t, g.Check(ctx))
	check("renamed", "renamed")
}
