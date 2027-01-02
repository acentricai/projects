// Command core is the server that runs everything the product does.
//
// For upgrades, "core data" prints which data this version can read, and "core try
// DIR" makes its changes in a copy of the database in DIR, without starting.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/acentricai/projects/core/internal/app"
)

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "data" || os.Args[1] == "try") {
		if err := upgrade(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	var c app.Config
	flag.StringVar(&c.State, "state", "", "private directory for the database and operator.sock")
	flag.StringVar(&c.Client, "client", "", "path of the socket for Gateway")
	flag.StringVar(&c.Connection, "connection", "", "WebSocket address of this computer’s connection")
	flag.StringVar(&c.ConnectionKey, "connection-key", "", "base64 public key of this computer’s connection")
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

func upgrade(args []string) error {
	switch {
	case args[0] == "data" && len(args) == 1:
		n, err := app.Data()
		if err != nil {
			return err
		}
		fmt.Println(n)
		return nil
	case args[0] == "try" && len(args) == 2:
		return app.Try(context.Background(), args[1])
	}
	return errors.New("usage: core data | core try DIR")
}
