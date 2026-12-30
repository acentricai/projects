package netstream

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const domain = "abcdefghijklmnopqrstuvwxyz.project.internal"

func TestParse(t *testing.T) {
	host, port, err := Parse(strings.ToUpper(domain) + ".:65535")
	if err != nil || host != domain || port != 65535 {
		t.Fatal(host, port, err)
	}
	for _, address := range []string{"127.0.0.1:80", "[::1]:80", "localhost:80", domain, domain + ":0", domain + ":65536", domain + ":http", domain + "..:80", "K" + domain[1:] + ":80"} {
		if _, _, err := Parse(address); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
}

func TestDialRejectsMalformedReply(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "dial-") // macOS Unix socket length
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "network.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for why, reply := range map[string][]byte{
		"truncated":    {5, 0},
		"version":      {4, 0, 0, 1, 0, 0, 0, 0, 0, 0},
		"denied":       {5, 2, 0, 1, 0, 0, 0, 0, 0, 0},
		"reserved":     {5, 0, 1, 1, 0, 0, 0, 0, 0, 0},
		"address-type": {5, 0, 0, 3, 0, 0, 0, 0, 0, 0},
	} {
		t.Run(why, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			deadline, _ := ctx.Deadline()
			ln.(*net.UnixListener).SetDeadline(deadline)
			done := make(chan error, 1)
			go func() {
				c, err := ln.Accept()
				if err != nil {
					done <- err
					return
				}
				defer c.Close()
				c.SetDeadline(deadline)
				if _, _, err := Request(c); err != nil {
					done <- err
					return
				}
				_, err = c.Write(reply)
				done <- err
			}()
			conn, err := Dial(ctx, socket, domain+":80")
			if conn != nil {
				conn.Close()
			}
			if err == nil || ctx.Err() != nil {
				t.Fatalf("bad reply not rejected: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBridgeHalfClose(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	pair := func() (*net.TCPConn, net.Conn) {
		front, err := net.Dial("tcp4", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { front.Close() })
		if err := front.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		back, err := ln.Accept()
		if err != nil {
			t.Fatal(err)
		}
		return front.(*net.TCPConn), back
	}
	client, a := pair()
	service, b := pair()
	go Bridge(t.Context(), a, b)
	transfer := func(from, to *net.TCPConn, payload []byte) {
		t.Helper()
		if _, err := from.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err := from.CloseWrite(); err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(to)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("received %d of %d bytes: %v", len(got), len(payload), err)
		}
	}
	transfer(client, service, []byte{0, 255, 1})
	transfer(service, client, []byte{255, 0, 254, 1})
}

func TestBridgeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client, a := net.Pipe()
	defer client.Close()
	service, b := net.Pipe()
	defer service.Close()
	done := make(chan struct{})
	go func() { Bridge(ctx, a, b); close(done) }()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	// The service hasn't read anything. Cancellation must also interrupt
	// the pump blocked on that write.
	if _, err := client.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("bridge still blocked")
	}
	for _, c := range []net.Conn{client, service} {
		c.SetDeadline(time.Now().Add(time.Second))
		if _, err := c.Read(make([]byte, 1)); err != io.EOF {
			t.Fatalf("no EOF after cancellation: %v", err)
		}
	}
}
