// Command core-dev is Core for development and system tests. It can stop itself
// at a named crash point, and offers the scripted provider.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/acentricai/projects/core/internal/app"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
)

func main() {
	var c app.Config
	flag.StringVar(&c.State, "state", "", "private directory for the database and operator.sock")
	flag.StringVar(&c.Client, "client", "", "path of the socket for Gateway")
	flag.StringVar(&c.Inbound, "inbound", "", "loopback IP:port for incoming Machine connections")
	flag.StringVar(&c.MachineOrigin, "machine-origin", "", "trusted origin for personal Host installers and WebSocket callbacks")
	flag.StringVar(&c.HostReleases, "host-releases", "", "directory of verified Host releases")
	stopAt := flag.String("stop-at", "", "kill Core when it reaches this crash point")
	path := flag.String("script", "", "JSON scenes to play as the scripted provider")
	flag.Parse()
	if *path != "" {
		script, err := readScript(*path)
		if err != nil {
			slog.Error("cannot read script", "error", err)
			os.Exit(1)
		}
		c.OpenAccounts = script.open
	}
	faulttest.StopAt(*stopAt)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, c); err != nil {
		slog.Error("Core stopped", "error", err)
		os.Exit(1)
	}
}
