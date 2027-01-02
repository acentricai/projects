//go:build darwin || linux

package connection

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/internal/link/identity"
)

// The launcher and the local CLI share this private socket. None of these
// operations is part of the authenticated link used by a remote Core.
const socketName = "connection.sock"

type localRequest struct {
	Op        string            `json:"op,omitempty"`
	Name      string            `json:"name,omitempty"`
	PublicKey ed25519.PublicKey `json:"public_key,omitempty"`
}

type localReply struct {
	Awake     *bool             `json:"awake,omitempty"`
	Error     string            `json:"error,omitempty"`
	Version   string            `json:"version,omitempty"`
	Address   string            `json:"address,omitempty"`
	PublicKey ed25519.PublicKey `json:"public_key,omitempty"`
	Cores     []localRequest    `json:"cores,omitempty"`
}

// Command implements host connection -state DIR [-listen ADDR | operation].
func Command(ctx context.Context, args []string, out io.Writer) error {
	f := flag.NewFlagSet("connection", flag.ContinueOnError)
	dir := f.String("state", "", "absolute path to private connection state")
	stopWithParent := f.Bool("stop-with-parent", false, "stop like SIGTERM when standard input closes")
	addr := f.String("listen", "127.0.0.1:0", "loopback address and port")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !filepath.IsAbs(*dir) {
		return errors.New("expected -state with an absolute path")
	}
	args = f.Args()
	if len(args) == 0 {
		if *stopWithParent {
			// The launcher alone holds the writer. EOF is an update or a
			// crash, not a local quit: leave durable commands running.
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			go func() {
				_, _ = io.Copy(io.Discard, os.Stdin)
				cancel()
			}()
		}
		return run(ctx, *dir, *addr)
	}
	q := localRequest{Op: args[0]}
	switch {
	case len(args) == 2 && q.Op == "awake" && (args[1] == "on" || args[1] == "off"):
		q.Name = args[1]
	case len(args) == 1 && (q.Op == "status" || q.Op == "list" || q.Op == "quit"):
	case len(args) == 3 && q.Op == "allow", len(args) == 2 && q.Op == "deny":
		if q.Op == "allow" {
			q.Name = args[1]
		}
		key, err := base64.StdEncoding.Strict().DecodeString(args[len(args)-1])
		if err != nil || len(key) != ed25519.PublicKeySize {
			return errors.New("expected a base64 Core public key")
		}
		q.PublicKey = key
	default:
		return errors.New("expected status, list, allow NAME PUBLIC_KEY, deny PUBLIC_KEY, awake on|off or quit")
	}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", filepath.Join(*dir, socketName))
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(time.Minute))
	if err = json.NewEncoder(conn).Encode(q); err != nil {
		return err
	}
	var result localReply
	if err = json.NewDecoder(conn).Decode(&result); err != nil {
		return err
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	return json.NewEncoder(out).Encode(result)
}

func run(ctx context.Context, dir, addr string) error {
	ip, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(ip).IsLoopback() {
		return errors.New("expected a loopback address")
	}
	c, err := Open(ctx, dir)
	if err != nil {
		return err
	}
	defer c.Close()
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	path := filepath.Join(dir, socketName)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err = os.Remove(path); err != nil {
			return err
		}
	}
	local, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	// Do not unlink a successor’s socket after Quit releases the lock.
	local.(*net.UnixListener).SetUnlinkOnClose(false)
	info, err := os.Lstat(path)
	if err != nil {
		local.Close()
		return err
	}
	defer func() {
		local.Close()
		if current, err := os.Lstat(path); err == nil && os.SameFile(info, current) {
			_ = os.Remove(path)
		}
	}()
	if err = os.Chmod(path, 0600); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := http.Server{Handler: c.handler(), ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	defer srv.Close()
	done := make(chan error, 2)
	go func() { done <- srv.Serve(ln) }()
	go func() {
		for {
			peer, err := local.Accept()
			if err != nil {
				done <- err
				return
			}
			go func() {
				defer peer.Close()
				_ = peer.SetDeadline(time.Now().Add(time.Minute))
				var q localRequest
				if err := json.NewDecoder(io.LimitReader(peer, 4096)).Decode(&q); err != nil {
					return
				}
				result, err := c.localCall(ctx, q, ln.Addr().String())
				if err != nil {
					result.Error = err.Error()
				}
				_ = json.NewEncoder(peer).Encode(result)
				if q.Op == "quit" {
					cancel()
				}
			}()
		}
	}()
	select {
	case <-ctx.Done():
		return nil
	case err = <-done:
		return err
	}
}

func (c *Connection) localCall(ctx context.Context, q localRequest, address string) (localReply, error) {
	var r localReply
	switch q.Op {
	case "awake":
		if q.Name != "on" && q.Name != "off" {
			return r, errors.New("expected on or off")
		}
		return r, c.setAwake(q.Name == "on")
	case "status":
		c.mu.Lock()
		awake := c.awake
		c.mu.Unlock()
		return localReply{Awake: &awake, Version: daemon.Version, PublicKey: c.local.Peer().PublicKey, Address: address}, nil
	case "list":
		list, err := c.local.TrustedClients(ctx)
		if err != nil {
			return r, err
		}
		for _, core := range list {
			r.Cores = append(r.Cores, localRequest{Name: core.Label, PublicKey: core.Peer.PublicKey})
		}
		return r, nil
	case "allow", "deny":
		peer, err := identity.PeerFromKey(q.PublicKey)
		if err != nil {
			return r, err
		}
		if q.Op == "allow" {
			return r, c.Allow(ctx, peer, q.Name)
		}
		return r, c.Deny(ctx, peer.ID)
	case "quit":
		return r, c.Quit(ctx)
	default:
		return r, errors.New("unknown operation")
	}
}
