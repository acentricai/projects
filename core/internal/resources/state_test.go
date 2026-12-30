package resources

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
)

func TestResourceRefreshAndIsolation(t *testing.T) {
	ctx := t.Context()
	s := registry(t)
	var body atomic.Value
	body.Store(tools)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools" {
			io.WriteString(w, body.Load().(string))
			return
		}
		calls.Add(1)
		io.WriteString(w, `{"exit_code":0}`)
	}))
	defer server.Close()
	spec := Spec{Name: "demo", Endpoint: Endpoint{URL: server.URL}}
	r, err := s.owner.Register(ctx, "a", spec, "", nil)
	require(t, err, nil)
	if r.Policy.Manager != (Rights{}) {
		t.Fatal("implicit grants")
	}
	require(t, s.owner.SetMember(ctx, s.job.Member, r.ID, true), nil)
	old, err := s.child.Get(ctx, r.ID)
	require(t, err, nil)
	if old.Endpoint.URL != "" || old.Policy != nil || len(old.Tools) != 2 || old.Tools[0].Name != "info" {
		t.Fatal("bad discovery")
	}
	for _, bad := range []string{"null", `{}`, `{"tools":null}`, tools + tools, `{"tools":[{"name":"good","summary":"\u001b[4m"}]}`, `{"tools":[{"name":"no args","summary":"test"}]}`, `{"tools":[{"name":"a","summary":" " }]}`, `{"tools":[{"name":"x","summary":"a"},{"name":"x","summary":"b"}]}`, `{"tools":[{"name":"test","summary":"ok","unexpected":true}]}`, tools + strings.Repeat(" ", 1<<20)} {
		body.Store(bad)
		_, err = s.owner.Refresh(ctx, r.Ref)
		require(t, err, ErrResponse)
	}
	same, err := s.child.Get(ctx, r.ID)
	require(t, err, nil)
	if !reflect.DeepEqual(old, same) {
		t.Fatal("failed refresh changed registration")
	}
	body.Store(`{"tools":[{"name":"new","summary":"Latest tool"}]}`)
	next, err := s.owner.Refresh(ctx, r.Ref)
	require(t, err, nil)
	_, err = s.child.Invoke(ctx, old.Ref, Input{Tool: "info"})
	require(t, err, ErrConflict)
	fresh, err := s.child.Lookup(ctx, "demo")
	require(t, err, nil)
	if fresh.grant == "" || fresh.grant != old.grant || fresh.Revision != 2 {
		t.Fatal("grant changed on refresh")
	}
	_, err = s.child.Invoke(ctx, fresh.Ref, Input{Tool: "new"})
	require(t, err, nil)
	if calls.Load() != 1 {
		t.Fatal("wrong calls")
	}
	server.Close()
	_, err = s.owner.Refresh(ctx, next.Ref)
	require(t, err, ErrUnavailable)
	renamed, err := s.owner.Update(ctx, next.Ref, Edits{Name: new("renamed")})
	require(t, err, nil)
	page, err := s.child.List(ctx, "")
	require(t, err, nil)
	if len(page.Rows) != 1 || page.Rows[0].Name != "renamed" || page.Rows[0].ToolCount != 1 {
		t.Fatal("bad offline list")
	}
	require(t, s.owner.Delete(ctx, next.Ref), ErrConflict)
	require(t, s.owner.Delete(ctx, renamed.Ref), nil)
	_, err = s.owner.Register(ctx, "a", spec, "", nil)
	require(t, err, ErrMissing)
}

func TestResourceMemberRights(t *testing.T) {
	s := registry(t)
	ctx := t.Context()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tools) }))
	defer server.Close()
	spec := Spec{Name: "svc", Endpoint: Endpoint{URL: server.URL}}
	r, err := s.owner.Register(ctx, "reg", spec, "test-token", &Rights{Delegate: true})
	require(t, err, nil)
	manager, err := s.manager.Lookup(ctx, "svc")
	require(t, err, nil)
	if manager.CanUse || manager.HasBearerToken || manager.Endpoint.URL != "" || !manager.Policy.Manager.Delegate {
		t.Fatal("wrong manager permissions")
	}
	_, err = s.manager.Refresh(ctx, manager.Ref)
	require(t, err, ErrDenied)
	_, err = s.manager.Invoke(ctx, manager.Ref, Input{Tool: "info"})
	require(t, err, ErrMissing)
	require(t, s.manager.SetManager(ctx, r.ID, Rights{Use: true}), ErrDenied)
	require(t, s.manager.SetMember(ctx, s.job.Member, r.ID, true), nil)
	v, err := s.child.Get(ctx, r.ID)
	require(t, err, nil)
	require(t, s.manager.SetMember(ctx, s.job.Member, r.ID, true), nil)
	var ids []id.Resource
	require(t, s.db.Read(ctx, func(tx *store.Tx) error { _, err := PrepareGrants(tx, s.root, []string{"svc", "svc"}); return err }), ErrInvalid)
	require(t, s.db.Read(ctx, func(tx *store.Tx) error {
		var err error
		ids, err = PrepareGrants(tx, s.root, []string{"svc"})
		return err
	}), nil)
	require(t, s.owner.SetManager(ctx, r.ID, Rights{}), nil)
	require(t, s.manager.SetMember(ctx, s.job.Member, r.ID, false), ErrDenied)
	var added team.Subject
	require(t, s.db.Write(ctx, func(tx *store.Tx) error {
		var err error
		added, err = s.people.CreateMember(tx, s.root, team.NewMember{Name: "new", Machine: id.New[id.Machine](), Choice: s.choice})
		if err != nil {
			return err
		}
		return InitialGrants(tx, s.root, added.Member, ids)
	}), ErrDenied)
	require(t, s.db.Read(ctx, func(tx *store.Tx) error { _, err := team.Find(tx, added.Agent); return err }), problem.NotFound)
	for _, archived := range []bool{true, false} {
		require(t, s.db.Write(ctx, func(tx *store.Tx) error { return s.people.SetArchived(tx, s.job.Agent, archived) }), nil)
		child, err := s.child.Get(ctx, r.ID)
		if archived {
			require(t, err, ErrDenied)
		} else {
			require(t, err, nil)
			if child.grant != v.grant {
				t.Fatal("lost grant")
			}
		}
	}
	// A cascading member deletion must run the same revocation trigger.
	require(t, s.db.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM members WHERE id=?`, s.job.Member)
		return err
	}), nil)
	pending, err := s.pending(ctx, 8)
	require(t, err, nil)
	if len(pending) != 1 || pending[0].id != "rv-"+v.grant {
		t.Fatal("missing notice")
	}
	require(t, s.owner.Delete(ctx, r.Ref), nil)
	pending, err = s.pending(ctx, 8)
	require(t, err, nil)
	if len(pending) != 0 {
		t.Fatal("orphaned notice")
	}
}

func TestResourceTLSAndRotation(t *testing.T) {
	ctx := t.Context()
	s := registry(t)
	var auth atomic.Value
	auth.Store("Bearer test-token")
	var last atomic.Value
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != auth.Load().(string) {
			w.WriteHeader(401)
			return
		}
		if r.URL.Path == "/tools" {
			io.WriteString(w, tools)
			return
		}
		var msg call
		if json.NewDecoder(r.Body).Decode(&msg) != nil {
			t.Error("bad call")
		}
		last.Store(msg)
		io.WriteString(w, `{"stdout":"hi 🌍","stderr_base64":"AP8=","exit_code":7}`)
	}))
	defer server.Close()
	spec := Spec{Name: "demo", Endpoint: Endpoint{URL: server.URL}}
	_, err := s.owner.Register(ctx, "register", spec, "test-token", nil)
	require(t, err, ErrUnavailable)
	s.roots = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	r, err := s.owner.Register(ctx, "register", spec, "test-token", nil)
	require(t, err, nil)
	require(t, s.owner.SetMember(ctx, s.job.Member, r.ID, true), nil)
	h, err := s.child.Get(ctx, r.ID)
	require(t, err, nil)
	_, err = s.child.Invoke(ctx, h.Ref, Input{Tool: "info", Stdin: []byte{}})
	require(t, err, ErrInvalid)
	_, err = s.child.Invoke(ctx, h.Ref, Input{Tool: "probe", Args: []string{"bad\x00arg"}})
	require(t, err, ErrInvalid)
	args := []string{"--", "a  b", "", "漢字", "$HOME"}
	var prior string
	for _, stdin := range [][]byte{nil, {}, []byte("héllo"), {0, 255}} {
		out, err := s.child.Invoke(ctx, h.Ref, Input{Tool: "probe", Args: args, Stdin: stdin})
		require(t, err, nil)
		if out.ExitCode != 7 || string(out.Stdout) != "hi 🌍" || !bytes.Equal(out.Stderr, []byte{0, 255}) {
			t.Fatal("wrong streams")
		}
		in := last.Load().(call)
		input, err := stream(in.Stdin, in.StdinBase64)
		require(t, err, nil)
		if in.ID == "" || in.ID == prior || in.Caller != (caller{s.root.Project, s.job.Member, s.helper.Agent, team.Subagent}) || in.GrantID != h.grant || !reflect.DeepEqual(args, in.Args) || !reflect.DeepEqual(input, stdin) {
			t.Fatal("bad call envelope")
		}
		prior = in.ID
	}
	_, err = s.owner.Update(ctx, r.Ref, Edits{BearerToken: new("wrong-token")})
	require(t, err, ErrAuth)
	auth.Store("Bearer rotated")
	next, err := s.owner.Update(ctx, r.Ref, Edits{BearerToken: new("rotated")})
	require(t, err, nil)
	_, err = invoke(ctx, s.member, next, Input{Tool: "info"})
	require(t, err, nil)
	auth.Store("")
	after, err := s.owner.Update(ctx, next.Ref, Edits{BearerToken: new("")})
	require(t, err, nil)
	if after.HasBearerToken {
		t.Fatal("failed to clear token")
	}
}

func TestCallCrash(t *testing.T) {
	ctx := t.Context()
	if dir := os.Getenv("TEST_RESOURCE_STATE"); dir != "" {
		db, err := store.Open(ctx, dir, events.Schema, accounts.Schema, team.Schema, Schema)
		require(t, err, nil)
		s := New(db, events.New(), func(*store.Tx, id.Project) (bool, error) { return true, nil })
		faulttest.StopAt(os.Getenv("TEST_RESOURCE_POINT"))
		_, err = s.Owner(id.Project(os.Getenv("TEST_RESOURCE_PROJECT"))).Call(ctx, "key", id.Resource(os.Getenv("TEST_RESOURCE_ID")), Input{Tool: "info"})
		t.Fatal("missed fault", err)
	}
	for _, point := range []string{"reserved", "answered"} {
		t.Run(point, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/tools" {
					io.WriteString(w, tools)
					return
				}
				calls.Add(1)
				io.WriteString(w, `{"exit_code":0}`)
			}))
			defer server.Close()
			dir := storetest.Dir(t)
			s := registryAt(t, dir)
			r, err := s.owner.Register(ctx, "r", Spec{Name: "demo", Endpoint: Endpoint{URL: server.URL}}, "", nil)
			require(t, err, nil)
			require(t, s.db.Close(), nil)
			exe, err := os.Executable()
			require(t, err, nil)
			cmd := exec.CommandContext(ctx, exe, "-test.run=^TestCallCrash$")
			cmd.Env = append(os.Environ(), "TEST_RESOURCE_STATE="+dir, "TEST_RESOURCE_POINT=resources/call/"+point, "TEST_RESOURCE_PROJECT="+string(r.ProjectID), "TEST_RESOURCE_ID="+string(r.ID))
			if err = cmd.Run(); err == nil || cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatal("missed crash", err)
			}
			db, err := store.Open(ctx, dir, events.Schema, accounts.Schema, team.Schema, Schema)
			require(t, err, nil)
			defer db.Close()
			owner := New(db, events.New(), func(*store.Tx, id.Project) (bool, error) { return true, nil }).Owner(r.ProjectID)
			_, err = owner.Call(ctx, "key", r.ID, Input{Tool: "info"})
			require(t, err, ErrUnknown)
			if n := calls.Load(); point == "answered" && n != 1 || point == "reserved" && n != 0 {
				t.Fatal("wrong call count", n)
			}
		})
	}
}

func TestAdmissionAndReplay(t *testing.T) {
	ctx := t.Context()
	s := registry(t)
	var ready atomic.Bool
	s.ready = func(*store.Tx, id.Project) (bool, error) { return ready.Load(), nil }
	var reads, calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tools" {
			if reads.Add(1) == 1 {
				ready.Store(false)
			}
			io.WriteString(w, tools)
			return
		}
		var msg call
		if json.NewDecoder(r.Body).Decode(&msg) != nil || msg.Caller != (caller{Role: team.Human, ProjectID: s.root.Project}) || msg.GrantID != "" {
			t.Error("unexpected human identity")
		}
		calls.Add(1)
		io.WriteString(w, `{"exit_code":3,"stderr":"saved"}`)
	}))
	defer server.Close()
	spec := Spec{Name: "one", Endpoint: Endpoint{URL: server.URL}}
	register := func() (Resource, error) { return s.owner.Register(ctx, "reg", spec, "", nil) }
	_, err := register()
	require(t, err, problem.Busy)
	if reads.Load() != 0 {
		t.Fatal("discovery before readiness")
	}
	ready.Store(true)
	_, err = register()
	require(t, err, problem.Busy)
	ready.Store(true)
	r, err := register()
	require(t, err, nil)
	again, err := register()
	require(t, err, nil)
	_, err = s.owner.Register(ctx, "different-key", spec, "", nil)
	require(t, err, ErrConflict)
	if again.ID != r.ID || reads.Load() != 2 {
		t.Fatal("discovered twice")
	}
	in := Input{Tool: "probe"}
	for range 2 {
		out, err := s.owner.Call(ctx, "once", r.ID, in)
		require(t, err, nil)
		if out.ExitCode != 3 || string(out.Stderr) != "saved" {
			t.Fatal("wrong receipt")
		}
	}
	in.Stdin = []byte{}
	_, err = s.owner.Call(ctx, "once", r.ID, in)
	require(t, err, store.ErrConflict)
	if calls.Load() != 1 {
		t.Fatal("repeated effect")
	}
}
