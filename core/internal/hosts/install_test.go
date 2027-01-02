package hosts

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/protocol"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

// A real authenticated WebSocket session, but no processes or service manager.
type installedHost struct{ testHost }

func (h *installedHost) Info() link.Info {
	info := h.testHost.Info()
	info.DaemonVersion = "host/v1.2.3"
	return info
}

func (h *installedHost) Exec(ctx context.Context, program string, args []string, opts link.RunOptions) (link.Command, error) {
	if program != "tools" || !slices.Equal(args, []string{"ping"}) || opts.Timeout != 8*time.Second || opts.Wait != 10*time.Second {
		return link.Command{}, link.ErrInvalid
	}
	return h.Machine.Exec(ctx, program, args, opts)
}

func TestDeploy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		existing    bool
		pong        string
		lostCommits int
		wantActions string
		wantError   bool
	}{
		{"healthy", false, protocol.Pong, 0, "commit", false},
		{"retry", false, protocol.Pong, 1, "commit commit", false},
		{"ambiguous", false, protocol.Pong, 2, "commit commit", true},
		{"bad ping", false, "wrong", 0, "rollback", true},
		{"existing", true, "wrong", 0, "rollback", true},
		{"cold start", true, protocol.Pong, 0, "commit", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			svc := service(t, storetest.Dir(t), Endpoints{Tools: func(_ context.Context, _ id.Host, ln net.Listener) error {
				_, err := ln.Accept()
				return err
			}})
			key, err := identity.Open(t.TempDir())
			check(t, err)
			check(t, key.TrustClient(ctx, svc.key.Peer(), "core"))
			host := &installedHost{testHost{key: key}}
			host.AfterStart = func(_ context.Context, id link.CommandID) error { host.Finish(id, 0, tc.pong); return nil }
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, nil)
				if err != nil {
					return
				}
				conn := websocket.NetConn(t.Context(), ws, websocket.MessageBinary)
				session, err := transport.Server(t.Context(), conn, key, host.Info().ID)
				if err == nil {
					_ = remote.Serve(t.Context(), session, host)
				}
			}))
			t.Cleanup(server.Close)
			spec := Spec{Target: "test", Root: "/tmp/mock", Scope: "user", Name: "example", Mode: "websocket", Address: "127.0.0.1:1000", Endpoint: "ws" + strings.TrimPrefix(server.URL, "http")}
			reg := Registration{ID: id.Host(host.Info().ID), PublicKey: key.Peer().PublicKey, Mode: spec.Mode, Address: spec.Address}
			if tc.existing {
				before := spec.Endpoint
				if tc.name == "cold start" {
					before += "/?_generation=1&port=1"
					spec.Endpoint += "/?_generation=2&port=1"
				}
				register(t, svc, reg.PublicKey, before)
			}
			d := Deployer{Dir: t.TempDir(), Core: svc}
			const installer = "verified script"
			archive := testArchive(t, archiveEntry{"host", []byte("host")}, archiveEntry{"install-host.sh", []byte(installer)})
			testRelease(t, d.Dir, "v1.2.3", "linux-amd64", archive)
			var actions []string
			var token string
			run := func(ctx context.Context, script string, stdin []byte) ([]byte, error) {
				check(t, ctx.Err())
				switch {
				case script == "uname -sm":
					return []byte("Linux x86_64"), nil
				case bytes.Equal(stdin, archive):
					if strings.Contains(script, spec.Endpoint) {
						t.Fatal("sent private endpoint")
					}
					token = script[strings.LastIndex(script, " ")+1:]
					return json.Marshal(reg)
				default:
					if string(stdin) != installer || token == "" || !strings.HasSuffix(script, " "+token) || !strings.HasPrefix(script, "sh -s -- ") {
						t.Fatal("incorrect finalization")
					}
					actions = append(actions, strings.Fields(script)[3])
					if len(actions) <= tc.lostCommits {
						cancel()
						return nil, errors.New(spec.Endpoint)
					}
					return nil, nil
				}
			}
			bound := false
			var status Status
			err = d.Deploy(ctx, run, spec, func(ctx context.Context, got Registration) error {
				if got.ID != reg.ID || !bytes.Equal(got.PublicKey, reg.PublicKey) || got.Endpoint != spec.Endpoint || (svc.binding(reg.ID) != nil) != tc.existing {
					t.Fatal("incorrect binding or registered too soon")
				}
				bound = true
				var err error
				status, err = svc.Accept(ctx, got, "v1.2.3")
				return err
			})
			if !bound || host.Starts() != 1 || (err != nil) != tc.wantError || strings.Join(actions, " ") != tc.wantActions {
				t.Fatalf("binding %t, probes %d, actions %v, error %v", bound, host.Starts(), actions, err)
			}
			if err != nil && strings.Contains(err.Error(), spec.Endpoint) {
				t.Fatal("leaked private endpoint")
			}
			healthy := tc.pong == protocol.Pong
			if (svc.binding(reg.ID) != nil) != (healthy || tc.existing) {
				t.Fatal("wrong registration after installation")
			}
			if healthy && (!status.Ready || status.Version != "v1.2.3") {
				t.Fatal("unconfirmed Host")
			}
		})
	}
}

func testDeployment(t *testing.T) (*Deployer, Spec, []byte) {
	t.Helper()
	svc := service(t, storetest.Dir(t), Endpoints{Tools: idle})
	d := Deployer{Dir: t.TempDir(), Core: svc}
	spec := Spec{Target: "test", Root: "/tmp/mock", Scope: "user", Name: "example", Mode: "websocket", Address: "127.0.0.1:1000", Endpoint: "wss://boat.invalid"}
	archive := testArchive(t, archiveEntry{"host", []byte("host")}, archiveEntry{"install-host.sh", []byte("installer")})
	testRelease(t, d.Dir, "v1.2.3", "linux-amd64", archive)
	return &d, spec, archive
}

func TestInstallCancellation(t *testing.T) {
	d, spec, archive := testDeployment(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rolledBack := false
	err := d.Deploy(ctx, func(ctx context.Context, script string, stdin []byte) ([]byte, error) {
		switch {
		case script == "uname -sm":
			err := d.Deploy(ctx, func(context.Context, string, []byte) ([]byte, error) { t.Fatal("overlapping install"); return nil, nil }, spec, func(context.Context, Registration) error { return problem.Conflict })
			if !errors.Is(err, problem.Conflict) {
				t.Fatal(err)
			}
			return []byte("Linux amd64"), nil
		case bytes.Equal(stdin, archive):
			cancel()
			return nil, ctx.Err()
		case strings.HasPrefix(script, "sh -s -- rollback "):
			check(t, ctx.Err())
			rolledBack = true
		}
		return nil, nil
	}, spec, func(context.Context, Registration) error { return problem.Conflict })
	if !errors.Is(err, context.Canceled) || !rolledBack {
		t.Fatal(err, rolledBack)
	}
}

func TestRejectedRegistration(t *testing.T) {
	d, spec, archive := testDeployment(t)
	key, err := identity.Open(t.TempDir())
	check(t, err)
	for _, reason := range []string{"endpoint", "identity", "binding"} {
		reg := Registration{ID: id.Host(key.Peer().MachineID()), PublicKey: key.Peer().PublicKey, Mode: spec.Mode, Address: spec.Address}
		switch reason {
		case "endpoint":
			reg.Endpoint = spec.Endpoint
		case "identity":
			reg.ID = id.New[id.Host]()
		}
		var rolledBack, binding bool
		err := d.Deploy(t.Context(), func(_ context.Context, script string, stdin []byte) ([]byte, error) {
			if script == "uname -sm" {
				return []byte("Linux amd64"), nil
			}
			if bytes.Equal(stdin, archive) {
				return json.Marshal(reg)
			}
			rolledBack = strings.HasPrefix(script, "sh -s -- rollback ")
			return nil, nil
		}, spec, func(context.Context, Registration) error { binding = true; return problem.Conflict })
		if err == nil || binding != (reason == "binding") || !rolledBack || len(d.Core.List()) != 0 {
			t.Fatal(reason, err, binding, rolledBack)
		}
	}
}
