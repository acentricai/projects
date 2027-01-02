package app

import (
	"errors"
	"flag"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"

	"github.com/acentricai/projects/core/api"
	"github.com/acentricai/projects/core/internal/gateway/server"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

// Browsers says how browsers reach Core. Without Listen they don't.
type Browsers struct {
	Listen    string // Loopback IP:port.
	Origin    string // The address that browsers use, such as https://projects.example.com.
	Web       string // Directory of the built web client. Empty serves none.
	Releases  string // Directory of all installed releases, for tabs that are older than the last update.
	CaddyPort uint16 // Local HTTPS port for preview readiness. Zero with an external proxy.
}

func (b *Browsers) flags(f *flag.FlagSet) {
	f.StringVar(&b.Listen, "listen", "", "loopback IP:port for browsers, or for the proxy that they connect to")
	f.StringVar(&b.Origin, "origin", "", "address that browsers use, such as https://projects.example.com")
	f.StringVar(&b.Web, "web", "", "directory of the built web client, none if empty")
	f.StringVar(&b.Releases, "releases", "", "directory of all installed releases, for tabs that are older than the last update")
	f.Func("caddy-port", "local HTTPS port for preview readiness, empty with an external proxy", func(text string) error {
		if text == "" { // The unit file always passes it.
			b.CaddyPort = 0
			return nil
		}
		port, err := strconv.ParseUint(text, 10, 16)
		if err != nil || port == 0 {
			return errors.New("invalid port")
		}
		b.CaddyPort = uint16(port)
		return nil
	})
}

// door is Gateway with its listener and the directories that it serves.
type door struct {
	*server.Server
	listener net.Listener
	roots    []*os.Root
}

// open returns nil if browsers have no address.
func (b Browsers) open(db *store.DB, routes http.Handler) (_ *door, err error) {
	if b.Listen == "" && b.Origin == "" {
		return nil, nil
	}
	// Whoever connects can say on behalf of whom, because the proxy does.
	address, err := netip.ParseAddrPort(b.Listen)
	if err != nil || !address.Addr().IsLoopback() {
		return nil, errors.New("-listen needs a loopback IP address and a port. A proxy with TLS belongs in front")
	}
	d := &door{}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	directory := func(path string) (fs.FS, error) {
		if path == "" {
			return nil, nil
		}
		root, err := os.OpenRoot(path)
		if err != nil {
			return nil, err
		}
		d.roots = append(d.roots, root)
		return root.FS(), nil
	}
	web, err := directory(b.Web)
	if err != nil {
		return nil, err
	}
	releases, err := directory(b.Releases)
	if err != nil {
		return nil, err
	}
	d.Server, err = server.New(server.Config{Origin: b.Origin, Routes: routes, Web: web, Releases: releases, DB: db, CaddyPort: b.CaddyPort})
	if err != nil {
		return nil, err
	}
	d.listener, err = net.Listen("tcp", address.String())
	return d, err
}

func (d *door) Close() {
	if d.listener != nil {
		d.listener.Close()
	}
	for _, r := range d.roots {
		r.Close()
	}
}

func (d *door) newKey() (api.PairingKey, error) {
	if d == nil {
		return api.PairingKey{}, problem.Unavailable.Errorf("Core was started without an address for browsers")
	}
	return d.PairingKey()
}
