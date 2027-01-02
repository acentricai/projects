// Command gateway is the door for browsers. "gateway pair" makes a pairing key.
package main

import (
	"context"
	"errors"
	"flag"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/acentricai/projects/gateway/internal/server"
	"github.com/acentricai/projects/gateway/internal/state"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pair" {
		if err := pair(os.Args[2:]); err != nil {
			slog.Error("Cannot make a pairing key", "error", err)
			os.Exit(1)
		}
		return
	}
	var c config
	flag.StringVar(&c.listen, "listen", "127.0.0.1:8788", "loopback address for the proxy that browsers connect to")
	flag.StringVar(&c.origin, "origin", "", "address that browsers use, such as https://projects.example.com")
	flag.StringVar(&c.core, "core", "", "path of Core's client.sock")
	flag.StringVar(&c.state, "state", "", "private directory for the paired browsers")
	flag.StringVar(&c.web, "web", "", "directory of the built web client, none if empty")
	flag.StringVar(&c.releases, "releases", "", "directory of all installed releases, for tabs that are older than the last update")
	flag.StringVar(&c.caddyPort, "caddy-port", "", "local HTTPS port for preview readiness; empty with an external proxy")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, c); err != nil {
		slog.Error("Gateway stopped", "error", err)
		os.Exit(1)
	}
}

type config struct{ listen, origin, core, state, web, releases, caddyPort string }

func run(ctx context.Context, c config) (err error) {
	// Whoever connects can say on behalf of whom, because the proxy does.
	address, err := netip.ParseAddrPort(c.listen)
	if err != nil || !address.Addr().IsLoopback() {
		return errors.New("-listen needs a loopback IP address and a port. A proxy with TLS belongs in front")
	}
	if c.state == "" || c.core == "" {
		return errors.New("-state and -core are required")
	}
	var port uint64
	if c.caddyPort != "" {
		port, err = strconv.ParseUint(c.caddyPort, 10, 16)
		if err != nil || port == 0 {
			return errors.New("invalid -caddy-port")
		}
	}
	dir, err := state.Open(c.state)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	var web, releases fs.FS
	if c.web != "" {
		root, err := os.OpenRoot(c.web)
		if err != nil {
			return err
		}
		defer root.Close()
		web = root.FS()
	}
	if c.releases != "" {
		root, err := os.OpenRoot(c.releases)
		if err != nil {
			return err
		}
		defer root.Close()
		releases = root.FS()
	}
	s, err := server.New(server.Config{Origin: c.origin, Core: c.core, Web: web, Releases: releases, DB: dir.DB, CaddyPort: uint16(port)})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	browsers, err := net.ListenTCP("tcp", net.TCPAddrFromAddrPort(address))
	if err != nil {
		return err
	}
	defer browsers.Close()
	admin, err := listenPair(dir.Path)
	if err != nil {
		return err
	}
	defer admin.Close()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	wg.Go(func() { s.Run(ctx) })
	errs := make([]error, 2)
	wg.Go(func() { defer cancel(); errs[0] = serve(ctx, browsers, s) })
	wg.Go(func() { defer cancel(); errs[1] = serve(ctx, admin, pairHandler(s)) })
	wg.Wait()
	return errors.Join(errs...)
}

// serve ends all requests with ctx, also WebSockets, which the HTTP server does
// not know any more.
func serve(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 30 * time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx },
	}
	defer context.AfterFunc(ctx, func() { srv.Close() })()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// listenPair opens the socket for "gateway pair". The directory is private and
// locked, so an existing file is left from an earlier run.
func listenPair(dir string) (net.Listener, error) {
	path := socket(dir)
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return net.Listen("unix", path)
}

func socket(dir string) string { return filepath.Join(dir, "pair.sock") }
