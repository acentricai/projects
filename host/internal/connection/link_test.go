//go:build darwin || linux

package connection

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
	"github.com/acentricai/projects/internal/link/linktest"
	"github.com/acentricai/projects/internal/link/remote"
	"github.com/acentricai/projects/internal/link/transport"
	"github.com/coder/websocket"
)

func contract(t *testing.T, ctx context.Context, c computer.Service) {
	for _, ref := range []computer.Ref{"", ".", "/tmp", "one two", computer.Ref(strings.Repeat("a", 129))} {
		if _, err := c.Start(ctx, computer.Start{Ref: ref}); !errors.Is(err, link.ErrInvalid) {
			t.Fatal("accepted invalid reference", err)
		}
	}
	arg := computer.Start{Ref: "machine_1-A", Folder: t.TempDir(), For: time.Minute}
	if _, err := c.State(ctx, arg.Ref); !errors.Is(err, link.ErrNotFound) {
		t.Fatal("unknown reference", err)
	}
	h, err := c.Start(ctx, arg)
	check(t, err)
	if h.Folder != arg.Folder || h.CanRemoveFolder || h.Port == 0 {
		t.Fatal("wrong folder or ports")
	}
	conflict := arg
	conflict.Folder = t.TempDir()
	if _, err := c.Start(ctx, conflict); !errors.Is(err, link.ErrConflict) {
		t.Fatal("accepted different folder", err)
	}
	if !h.Running || h.Ref != arg.Ref {
		t.Fatal("not started")
	}
	for range 2 {
		again, err := c.Start(ctx, arg)
		check(t, err)
		if !bytes.Equal(h.PublicKey, again.PublicKey) || !again.Running || h.Port != again.Port {
			t.Fatal("Host not stable")
		}
		check(t, c.Stop(ctx, arg.Ref))
		check(t, c.Stop(ctx, arg.Ref))
		stopped, err := c.State(ctx, arg.Ref)
		check(t, err)
		if stopped.Running || !bytes.Equal(stopped.PublicKey, h.PublicKey) {
			t.Fatal("wrong stopped identity")
		}
		info, err := c.Info(ctx)
		check(t, err)
		if len(info.Hosts) != 1 || info.Hosts[0] != (computer.Activity{Ref: arg.Ref}) {
			t.Fatal("wrong stopped list")
		}
	}
	check(t, c.Remove(ctx, arg.Ref))
	if _, err := c.State(ctx, arg.Ref); !errors.Is(err, link.ErrNotFound) {
		t.Fatal("removed Host remains", err)
	}
}

func TestComputerStandIn(t *testing.T) { contract(t, t.Context(), new(linktest.Computer)) }

func TestComputer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("/tmp", "conn-")
	check(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	done := make(chan error, 1)
	go func() { done <- Command(ctx, []string{"-state", dir, "-listen", "127.0.0.1:0"}, io.Discard) }()
	command := func(args ...string) localReply {
		t.Helper()
		var buf bytes.Buffer
		check(t, Command(ctx, append([]string{"-state", dir}, args...), &buf))
		var r localReply
		check(t, json.Unmarshal(buf.Bytes(), &r))
		return r
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, socketName)); err == nil && info.Mode().Perm() == 0600 {
			break
		}
		select {
		case err := <-done:
			t.Fatal(err)
		case <-time.After(time.Millisecond):
		}
	}
	status := command("status")
	if status.Version == "" {
		t.Fatal("missing version")
	}
	address := "ws://" + status.Address
	for _, path := range []string{"/connection", "/hosts/missing"} {
		for _, origin := range []string{"", "https://example.test"} {
			_, response, err := websocket.Dial(ctx, address+path, &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
			if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
				t.Fatal("browser reached", path)
			}
		}
	}
	peer, err := identity.PeerFromKey(status.PublicKey)
	check(t, err)
	a, b := core(t), core(t)
	dial := func(id *identity.Identity) (*computer.Client, error) {
		return computer.Dial(ctx, address, id, peer.MachineID())
	}
	for _, id := range []*identity.Identity{a, b} {
		check(t, id.TrustMachine(ctx, peer.MachineID(), peer, "computer"))
		if invalid, err := dial(id); err == nil {
			invalid.Close()
			t.Fatal("unapproved Core connected")
		}
		command("allow", "test", base64.StdEncoding.EncodeToString(id.Peer().PublicKey))
	}
	if len(command("list").Cores) != 2 {
		t.Fatal("expected two local grants")
	}
	one, err := dial(a)
	check(t, err)
	defer one.Close()
	two, err := dial(b)
	check(t, err)
	defer two.Close()
	contract(t, ctx, one)
	arg := computer.Start{Ref: "a", Folder: t.TempDir()}
	h, err := one.Start(ctx, arg)
	check(t, err)
	if _, err := two.State(ctx, arg.Ref); !errors.Is(err, link.ErrNotFound) {
		t.Fatal("other Core saw reference", err)
	}
	info, err := two.Info(ctx)
	check(t, err)
	if info.OtherRunning != 1 || len(info.Hosts) != 0 || info.Version == "" || info.Name == "" || info.DiskBytes < info.FreeDiskBytes || info.System == "" || info.Cores < 1 || info.FreeDiskBytes == 0 || info.MemoryBytes == 0 || info.FreeMemoryBytes == 0 || info.Load1 < 0 {
		t.Fatal("missing resource or wrong reference visibility")
	}
	hostPeer, err := identity.PeerFromKey(h.PublicKey)
	check(t, err)
	for _, id := range []*identity.Identity{b, a} {
		check(t, id.TrustMachine(ctx, hostPeer.MachineID(), hostPeer, "member"))
		ws, _, err := websocket.Dial(ctx, address+"/hosts/"+string(hostPeer.MachineID()), nil)
		check(t, err)
		ws.SetReadLimit(-1)
		s, err := transport.Client(ctx, websocket.NetConn(ctx, ws, websocket.MessageBinary), id, hostPeer.MachineID())
		if id == b {
			if err == nil {
				s.Close()
				t.Fatal("another trusted Core used the Host")
			}
			continue
		}
		check(t, err)
		defer s.Close()
		client, err := remote.NewClient(ctx, s)
		check(t, err)
		defer client.Close()
		if client.Info().ID != hostPeer.MachineID() {
			t.Fatal("forwarded to wrong Host")
		}
		command("deny", base64.StdEncoding.EncodeToString(id.Peer().PublicKey))
		for _, closed := range []<-chan struct{}{one.Done(), client.Done()} {
			select {
			case <-closed:
			case <-ctx.Done():
				t.Fatal("revoked session still alive")
			}
		}
	}
	info, err = two.Info(ctx)
	check(t, err)
	if info.OtherRunning != 0 {
		t.Fatal("revoked Host still running")
	}
	command("quit")
	check(t, <-done)
}
