package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/acentricai/projects/core/api"
	handlers "github.com/acentricai/projects/core/internal/api"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/store"
)

// Config is what differs between installations.
type Config struct {
	State  string // Private directory with the database and operator.sock.
	Client string // Path of client.sock. Its directory decides who can reach it.
}

// Run starts Core and returns after ctx ends and everything has stopped.
//
// The order matters: lock and open the database, build the modules from the
// bottom up, settle what the last run left behind, then accept connections and
// start the workers. A module's constructor starts nothing.
func Run(ctx context.Context, c Config) (err error) {
	db, err := store.Open(ctx, c.State, events.Schema)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	log := events.New()

	server, err := handlers.New(
		handlers.Status(api.Status{Version: version(), StartedAt: time.Now().UTC()}),
		handlers.Changes(db, log),
		handlers.Clients(),
	)
	if err != nil {
		return err
	}

	operator, err := listen(filepath.Join(c.State, "operator.sock"), 0600)
	if err != nil {
		return err
	}
	defer operator.Close()
	client, err := listen(c.Client, 0660)
	if err != nil {
		return err
	}
	defer client.Close()
	slog.Info("Core is ready", "version", version(), "state", c.State)
	fault.Point("app/ready")
	return server.Serve(ctx, client, operator)
}

// listen replaces the socket of an earlier run. The lock on the state directory
// makes sure that no other Core uses it.
func listen(path string, mode os.FileMode) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("%s exists and is not a socket", path)
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, mode); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// version is the commit this program was built from.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	revision, dirty := "development", ""
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			revision = s.Value[:min(12, len(s.Value))]
		case s.Key == "vcs.modified" && s.Value == "true":
			dirty = "+changes"
		}
	}
	return revision + dirty
}
