package test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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
			if json.NewDecoder(r.Body).Decode(&req) != nil || req.Grant == "" || req.Input != "/w==" || len(req.Args) != 1 || req.Args[0] != "two words" || req.Caller.Role != "manager" || req.Caller.Agent == "" {
				t.Error("bad call")
			}
			grant.Store(req.Grant)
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
	use := `set -eo pipefail
 tools resource list | grep '"can_delegate":false'
 tools resource get files > detail
 grep '"can_use":true' detail
 if grep -E 'url|token' detail; then exit 1; fi
 if tools resource refresh files; then exit 1; fi
 tools use | grep files
 tools use files | grep 'Copy data'
 printf '\377' | tools --stdin use files copy 'two words' > result 2> diagnostic || test "$?" = 8
 printf '\000\377' | cmp - result
 grep diagnostic diagnostic
 echo copy-passed`
	denied := `set -eo pipefail
 tools resource get files | grep '"can_use":false'
 if tools use | grep files; then exit 1; fi
 if tools use files copy 2> denied; then exit 1; fi
 if tools use missing copy 2> missing; then exit 1; fi
 cmp missing denied
 echo revoke-passed`
	scene := func(when, script string) string {
		raw, err := json.Marshal(script)
		check(t, err)
		return fmt.Sprintf(`{"when":%q,"steps":[{"calls":[{"id":"shell","name":"bash","arguments":{"cwd":%q,"command":%s,"timeout":12,"wait":10}}]},{"finish":"Done"}]}`, when, l.dir, raw)
	}
	l.script(t, "["+scene("allowed", use)+","+scene("revoked", denied)+"]")
	path := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(path, "/members/")
	var row api.Resource
	in := api.CreateResource{Name: "files", URL: server.URL, BearerToken: "fixture-bearer", Manager: &api.ResourceRights{Use: true}}
	check(t, l.request(t, "POST", project+"/resources", "create", in, &row))
	l.send(t, path, "first", "allowed")
	l.waitFor(t, path, "committed", "copy-passed")
	check(t, l.request(t, "PUT", project+"/resources/"+string(row.ID)+"/manager", "", api.ResourceRights{}, nil))
	eventually(t, func() error {
		if !revoked.Load() {
			return errors.New("missing notice")
		}
		return nil
	})
	l.send(t, path, "second", "revoked")
	l.waitFor(t, path, "committed", "revoke-passed")
	if calls.Load() != 1 {
		t.Error("wrong call count")
	}
}
