// Package network implements the Host side of the private TCP forwarder.
package network

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"

	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/internal/link/netstream"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Forward runs a foreground loopback listener on the Machine. Core checks
// membership before we bind, then the destination of every new connection.
func Forward(ctx context.Context, args []string, out, stderr io.Writer) int {
	grant, err := host.Invoke(ctx, host.ToolsSocket(), protocol.Request{Args: []string{"network", "list"}})
	if err != nil || grant.ExitCode != 0 {
		fmt.Fprintln(stderr, "tools: project network unavailable")
		return 1
	}
	if len(args) != 5 || args[3] != "--local" {
		fmt.Fprintln(stderr, "tools: expected network forward HOST:PORT --local PORT")
		return 2
	}
	port, err := strconv.ParseUint(args[4], 10, 16)
	if _, _, e := netstream.Parse(args[2]); e != nil || err != nil || port == 0 {
		fmt.Fprintln(stderr, "tools: invalid private address or local port")
		return 2
	}
	ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		fmt.Fprintln(stderr, "tools: local port unavailable")
		return 1
	}
	defer ln.Close()
	ctx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	// Register shutdown before announcing the listener. Signals delivered
	// after this line must also cancel in-progress handshakes and bridges.
	if _, err := fmt.Fprintln(out, ln.Addr()); err != nil {
		return 1
	}
	var errMu sync.Mutex
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			return 1
		}
		wg.Go(func() {
			defer c.Close()
			upstream, err := netstream.Dial(ctx, host.NetworkSocket(), args[2])
			if err != nil {
				if ctx.Err() == nil {
					errMu.Lock()
					fmt.Fprintln(stderr, "tools: project connection failed")
					errMu.Unlock()
				}
				return
			}
			netstream.Bridge(ctx, c, upstream)
		})
	}
}
