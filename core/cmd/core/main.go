// Command core is the server that runs everything the product does.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/acentricai/projects/core/internal/app"
)

func main() {
	var c app.Config
	flag.StringVar(&c.State, "state", "", "private directory for the database and operator.sock")
	flag.StringVar(&c.Client, "client", "", "path of the socket for Gateway")
	flag.StringVar(&c.Inbound, "inbound", "", "loopback IP:port for incoming Machine connections")
	flag.StringVar(&c.MachineOrigin, "machine-origin", "", "trusted origin for personal Host installers and WebSocket callbacks")
	flag.StringVar(&c.HostReleases, "host-releases", "", "directory of verified Host releases")
	flag.StringVar(&c.Providers, "providers", "", "directory of bundled provider runtimes")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, c); err != nil {
		slog.Error("Core stopped", "error", err)
		os.Exit(1)
	}
}
