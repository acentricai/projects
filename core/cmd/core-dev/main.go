// Command core-dev is Core for development and system tests. It can stop itself
// at a named crash point, offers the scripted provider, and can stand in for
// everything outside, so that setup needs no real account.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/acentricai/projects/core/internal/app"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "pair" {
		if err := app.Pair(os.Args[2:]); err != nil {
			slog.Error("Cannot make a pairing key", "error", err)
			os.Exit(1)
		}
		return
	}
	var c app.Config
	c.Flags(flag.CommandLine)
	stopAt := flag.String("stop-at", "", "kill Core when it reaches this crash point")
	path := flag.String("script", "", "JSON scenes to play as the scripted provider")
	standIns := flag.Bool("stand-ins", false, "start without accounts, and stand in for provider sign-in, GitHub and Boat")
	flag.Parse()
	var play script
	if *path != "" {
		var err error
		if play, err = readScript(*path); err != nil {
			slog.Error("cannot read script", "error", err)
			os.Exit(1)
		}
		c.OpenAccounts = play.open
	}
	if *standIns {
		// GitHub and Boat use the default transport.
		http.DefaultTransport = outside{}
		c.OpenAccounts = play.openStandIns
	}
	faulttest.StopAt(*stopAt)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := app.Run(ctx, c); err != nil {
		slog.Error("Core stopped", "error", err)
		os.Exit(1)
	}
}
