package test

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// A real agent command can discover a catalog without seeing the URL or
// bearer. Revoke its use right and verify both discovery and dispatch stop.
func TestResourceCLI(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	var calls atomic.Int32
	var revoked atomic.Bool
	var grant atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-bearer" {
			t.Error("missing credential")
			w.WriteHeader(401)
			return
		}
		switch r.URL.Path {
		case "/tools":
			io.WriteString(w, `{"tools":[{"name":"copy","summary":"Copy data","stdin":true}]}`)
		case "/call":
			calls.Add(1)
			var req struct {
				Grant  string `json:"grant_id"`
				Input  string `json:"stdin_base64"`
				Args   []string
				Caller struct {
					Role  string
					Agent string `json:"agent_id"`
				}
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Grant == "" || req.Input != "/w==" || len(req.Args) != 1 || req.Args[0] != "two words" || req.Caller.Agent == "" {
				t.Error("bad call")
			}
			if req.Caller.Role == "member" {
				grant.Store(req.Grant)
			}
			io.WriteString(w, `{"exit_code":8,"stdout_base64":"AP8=","stderr":"diagnostic"}`)
		case "/revoke":
			var req struct {
				Grant string `json:"grant_id"`
			}
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Grant != grant.Load() {
				t.Error("wrong revocation")
			}
			revoked.Store(true)
			w.WriteHeader(204)
		default:
			t.Error("unexpected resource request")
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	other := &lab{dir: filepath.Join(l.dir, "b"), address: l.address, operator: l.operator} // The same Core.
	check(t, os.Mkdir(other.dir, 0755))
	other.newHome(t)
	l.script(t, `[]`)
	manager := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(manager, "/members/")
	check(t, l.request(t, "POST", project+"/resources", "create", api.CreateResource{Name: "files", URL: server.URL, BearerToken: "fixture-bearer"}, nil))
	machine := l.attach(t, other.install(t))
	l.crash(t)
	member := l.addMember(t, strings.TrimPrefix(project, "/projects/"), machine, other.dir)

	const use = ` tools use | grep files
 tools use files | grep 'Copy data'
 printf '\377' | tools --stdin use files copy 'two words' > result 2> diagnostic || test "$?" = 8
 printf '\000\377' | cmp - result
 grep diagnostic diagnostic
`
	l.script(t, "["+strings.Join([]string{
		shell(t, "manager-uses", l.dir, ` tools resource list | grep '"name":"files"'
 tools resource get files > detail
 if grep -E 'url|token' detail; then exit 1; fi
 if tools resource refresh files; then exit 1; fi
`+use),
		shell(t, "manager-grants", l.dir, " tools resource grant files "+filepath.Base(member)),
		shell(t, "member-uses", other.dir, use),
		shell(t, "manager-revokes", l.dir, " tools resource revoke files "+filepath.Base(member)),
		shell(t, "member-tries", other.dir, ` if tools use | grep files; then exit 1; fi
 if tools use files copy 2> denied; then exit 1; fi
 if tools use missing copy 2> missing; then exit 1; fi
 cmp missing denied`),
	}, ",")+"]")
	l.waitForHost(t)
	step := func(path, name string) {
		t.Helper()
		l.send(t, path, name, name)
		l.waitFor(t, path, "committed", "passed "+name)
	}
	step(manager, "manager-uses")
	step(manager, "manager-grants")
	step(member, "member-uses")
	step(manager, "manager-revokes")
	eventually(t, func() error {
		if !revoked.Load() {
			return errors.New("missing notice")
		}
		return nil
	})
	step(member, "member-tries")
	if calls.Load() != 2 {
		t.Error("wrong call count")
	}
}

// shell is a scene in which the agent runs one script.
func shell(t *testing.T, when, dir, script string) string {
	t.Helper()
	raw, err := json.Marshal("set -eo pipefail\n" + script + "\necho passed " + when)
	check(t, err)
	return fmt.Sprintf(`{"when":%q,"steps":[{"calls":[{"id":"shell","name":"bash","arguments":{"cwd":%q,"command":%s,"timeout":12,"wait":10}}]},{"finish":"Done"}]}`, when, dir, raw)
}

// The standalone loopback example and Core share no wire definitions.
func TestResourceURL(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	binary := filepath.Join(l.dir, "example")
	check(t, exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../dev/resource").Run())
	token := rand.Text()
	example := exec.CommandContext(t.Context(), binary, "-port=0")
	example.Env = []string{"RESOURCE_TOKEN=" + token}
	stdout, err := example.StdoutPipe()
	check(t, err)
	check(t, example.Start())
	t.Cleanup(func() {
		if example.ProcessState == nil {
			example.Process.Kill()
			example.Wait()
		}
	})
	address, err := bufio.NewReader(stdout).ReadString('\n')
	check(t, err)
	scenes := "[" + shell(t, "try", l.dir, ` tools use sample whoami > who
 head -c 262144 /dev/urandom > in
 tools --stdin use sample copy < in | cmp - in`) + "]"
	l.script(t, scenes)
	path := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(path, "/members/")
	r := api.CreateResource{Name: "sample", URL: "http://" + strings.TrimSpace(address), BearerToken: token}
	var row api.Resource
	check(t, l.request(t, "POST", project+"/resources", "register", r, &row))
	item := project + "/resources/" + string(row.ID)
	l.crash(t)
	l.script(t, scenes)
	l.waitForHost(t)
	var detail api.ResourceDetail
	check(t, l.request(t, "GET", item, "", nil, &detail))
	if len(detail.Tools) != 2 || !detail.Resource.HasBearerToken {
		t.Fatal("wrong saved registration")
	}
	l.send(t, path, "try", "try")
	l.waitFor(t, path, "committed", "passed try")
	who, err := os.ReadFile(filepath.Join(l.dir, "who"))
	check(t, err)
	var caller map[string]string
	if json.Unmarshal(who, &caller) != nil || caller["role"] != "manager" || !strings.HasSuffix(project, caller["project_id"]) || !strings.HasSuffix(path, caller["member_id"]) || caller["agent_id"] == "" {
		t.Fatalf("wrong caller: %s", who)
	}
	check(t, example.Process.Kill())
	_ = example.Wait()
	if l.request(t, "POST", item+"/refresh", "", api.ResourceRevision{Revision: row.Revision}, nil) == nil {
		t.Fatal("refresh while offline")
	}
	var tools []api.ResourceTool
	check(t, l.request(t, "GET", item+"/tools?revision=1", "", nil, &tools))
	if len(tools) != 2 {
		t.Fatal("lost cached help")
	}
}
