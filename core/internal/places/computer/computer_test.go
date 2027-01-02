package computer

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/places/placestest"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
	wire "github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/linktest"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type lost struct{ session }

func (l lost) Start(ctx context.Context, a wire.Start) (wire.Host, error) {
	if _, err := l.session.Start(ctx, a); err != nil {
		return wire.Host{}, err
	}
	return wire.Host{}, link.ErrOffline
}

func setup(t *testing.T, p *Place) placestest.Setup {
	ctx := t.Context()
	dial := p.dial
	inspect := func(f func(wire.Service)) {
		t.Helper()
		s, err := dial(ctx)
		must(t, err)
		defer s.Close()
		f(s)
	}
	info := func() wire.Info {
		var i wire.Info
		inspect(func(s wire.Service) {
			var err error
			i, err = s.Info(ctx)
			must(t, err)
		})
		return i
	}
	return placestest.Setup{
		Service: p,
		Options: func(key string) places.Options { return places.Options{Folder: "project/" + key} },
		Count:   func() int { return len(info().Hosts) },
		Running: func(id string) string {
			i := info()
			for _, h := range i.Hosts {
				if string(h.Ref) == id && h.Running {
					return i.Version
				}
			}
			return ""
		},
		Sleep: func(id string) { inspect(func(s wire.Service) { must(t, s.Stop(ctx, wire.Ref(id))) }) },
		Lose: func() {
			p.dial = func(ctx context.Context) (session, error) {
				p.dial = dial
				s, err := dial(ctx)
				return lost{s}, err
			}
		},
	}
}

type standIn struct{ linktest.Computer }

func (*standIn) Close() error { return nil }

func TestStandIn(t *testing.T) {
	placestest.Run(t, func(t *testing.T) placestest.Setup {
		c := new(standIn)
		c.Resources = wire.Info{Name: "computer", Version: "v1"}
		var failure error
		p := &Place{base: "wss://computer.example.test", dial: func(context.Context) (session, error) { return c, failure }}
		s := setup(t, p)
		s.Cut = func(away bool) {
			failure = nil
			if away {
				failure = link.ErrOffline
			}
		}
		s.Refuse = func() { failure = link.ErrDenied }
		return s
	})
}

// Run the actual binary, including the local user's separate grant. Only
// its public CLI and the two links on its listener are visible to the test.
func TestConnection(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "host")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", bin, "github.com/acentricai/projects/host/cmd/host")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build host: %v\n%s", err, out)
	}
	placestest.Run(t, func(t *testing.T) placestest.Setup {
		// A short path for the local control socket, even on macOS.
		dir, err := os.MkdirTemp("/tmp", "conn-")
		must(t, err)
		t.Cleanup(func() { os.RemoveAll(dir) })
		ctx := t.Context()
		home := t.TempDir()
		command := func(args ...string) *exec.Cmd {
			cmd := exec.Command(bin, append([]string{"connection", "-state", dir}, args...)...)
			cmd.Env = append(os.Environ(), "HOME="+home)
			return cmd
		}
		var status struct {
			Address   string
			PublicKey link.PublicKey `json:"public_key"`
		}
		address := "127.0.0.1:0"
		var cmd *exec.Cmd
		stop := func() {
			if cmd != nil {
				must(t, cmd.Process.Signal(syscall.SIGTERM))
				must(t, cmd.Wait())
				cmd = nil
			}
		}
		t.Cleanup(stop)
		start := func() {
			cmd = command("-listen", address)
			must(t, cmd.Start())
			for until := time.Now().Add(10 * time.Second); ; {
				out, err := command("status").Output()
				if err == nil {
					must(t, json.Unmarshal(out, &status))
					address = status.Address
					return
				}
				if time.Now().After(until) {
					t.Fatal("connection never became ready")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		start()
		core, err := identity.Open(t.TempDir())
		must(t, err)
		peer, err := identity.PeerFromKey(status.PublicKey)
		must(t, err)
		must(t, core.TrustMachine(ctx, peer.MachineID(), peer, "computer"))
		p, err := New("ws://"+address, core, peer.MachineID())
		must(t, err)
		if _, err := p.Check(ctx); !errors.Is(err, problem.Denied) {
			t.Fatalf("before local grant: %v", err)
		}
		key := base64.StdEncoding.EncodeToString(core.Peer().PublicKey)
		must(t, command("allow", "test", key).Run())
		i, err := p.Check(ctx)
		must(t, err)
		if i.Owner == "" || i.Version == "" || i.Computer == nil || i.Computer.Memory < 1 || i.Computer.Disk < 1 || i.Computer.Cores < 1 {
			t.Fatal("incomplete computer info")
		}
		s := setup(t, p)
		s.Refuse = func() { must(t, command("deny", key).Run()) }
		s.Cut = func(away bool) {
			if away {
				stop()
				return
			}
			start()
			// Restoring an interrupted connection starts its Hosts asynchronously.
			// Bring the computer back to the suite only after that handoff.
			for until := time.Now().Add(10 * time.Second); ; {
				client, err := p.dial(ctx)
				must(t, err)
				info, err := client.Info(ctx)
				client.Close()
				must(t, err)
				if len(info.Hosts) == 1 && info.Hosts[0].Running {
					return
				}
				if time.Now().After(until) {
					t.Fatal("Host not restored")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		return s
	})
}

func TestAddress(t *testing.T) {
	core, err := identity.Open(t.TempDir())
	must(t, err)
	id := core.Peer().MachineID()
	for _, base := range []string{
		"ws://localhost", "ws://127.0.0.2:3000", "ws://127.0.0.1@other.example.test",
		"ws://[::1]:3000", "http://127.0.0.1", "wss://computer.example.test/path", "wss://computer.example.test?q=1",
	} {
		if _, err := New(base, core, id); !errors.Is(err, problem.Invalid) {
			t.Fatalf("accepted %q", base)
		}
	}
	p, err := New("wss://computer.example.test", core, id)
	must(t, err)
	h, err := p.host(wire.Host{Running: true, PublicKey: core.Peer().PublicKey})
	must(t, err)
	addr, err := url.Parse(h.Address)
	must(t, err)
	if addr.Path != "/hosts/"+string(id) || addr.Scheme != "wss" {
		t.Fatal("wrong host address")
	}
}

type failedStop struct {
	session
	err error
}

func (s failedStop) Stop(context.Context, wire.Ref) error { return s.err }

func TestRestartBeforeStop(t *testing.T) {
	ctx := t.Context()
	c := new(standIn)
	var failure error
	p := &Place{dial: func(context.Context) (session, error) {
		if failure != nil {
			return failedStop{c, failure}, nil
		}
		return c, nil
	}}
	r := places.Ref{Key: "key"}
	_, err := p.Create(ctx, r, places.Options{Folder: "work"})
	must(t, err)
	for _, refusal := range []error{link.ErrDenied, link.ErrNotFound, link.ErrConflict} {
		failure = refusal
		if step, err := p.Restart(ctx, r, ""); step != "" || !errors.Is(err, problem.Conflict) {
			t.Fatalf("stop refused: %q, %v", step, err)
		}
	}
	failure = link.ErrOffline
	step, err := p.Restart(ctx, r, "")
	if step == "" || !errors.Is(err, problem.Offline) {
		t.Fatalf("away: %q, %v", step, err)
	}
	failure = link.ErrUnavailable
	step, err = p.Restart(ctx, r, step)
	if step == "" || !errors.Is(err, problem.Unavailable) {
		t.Fatalf("unavailable: %q, %v", step, err)
	}
	failure = nil
	step, err = p.Restart(ctx, r, step)
	must(t, err)
	if state, err := p.State(ctx, r); state != places.Asleep || err != nil {
		t.Fatalf("retry skipped stop: %q, %v", state, err)
	}
	if step, err = p.Restart(ctx, r, step); step != "" || err != nil {
		t.Fatalf("resume: %q, %v", step, err)
	}
}
