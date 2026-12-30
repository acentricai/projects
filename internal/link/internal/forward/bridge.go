// Package forward copies a single full-duplex connection in both directions.
package forward

import (
	"context"
	"io"
	"net"
	"sync"
)

// Bridge forwards bytes unchanged in both directions. A client may close its write
// half before reading a response, so don't close the whole stream on EOF.
func Bridge(ctx context.Context, client, service net.Conn) {
	closeBoth := func() { client.Close(); service.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	pump := func(dst, src net.Conn) {
		if _, err := io.Copy(dst, src); err == nil {
			if tcp, ok := dst.(interface{ CloseWrite() error }); ok && tcp.CloseWrite() == nil {
				return
			}
		}
		closeBoth()
	}
	var reverse sync.WaitGroup
	reverse.Go(func() { pump(client, service) })
	pump(service, client)
	reverse.Wait()
}
