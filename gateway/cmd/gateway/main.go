// Command gateway is the door for browsers.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/acentricai/projects/gateway/internal/server"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:8788", "address for browsers")
	core := flag.String("core", "", "path of Core's client.sock")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *listen, *core); err != nil {
		slog.Error("Gateway stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, listen, core string) error {
	// Browsers are not paired yet, so whoever connects is the owner.
	address, err := net.ResolveTCPAddr("tcp", listen)
	if err != nil {
		return err
	}
	if !address.IP.IsLoopback() {
		return errors.New("Gateway cannot pair browsers yet and only listens on a loopback address")
	}
	srv := &http.Server{Addr: listen, Handler: server.New(core), ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 30 * time.Second}
	context.AfterFunc(ctx, func() { srv.Close() })
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
