// Command host is installed as a service. The tools and show
// symlinks dispatch only the agent-facing CLI and local image helper.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"syscall"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/host/internal/host"
)

func main() {
	switch filepath.Base(os.Args[0]) {
	case "show":
		os.Exit(runShow(os.Args[1:], os.Stdout, os.Stderr))
	case "tools":
		toolsCLI()
		return
	}
	if handled, err := daemon.RunHelper(); handled {
		if err != nil {
			fail(err)
		}
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "host:", err)
	os.Exit(1)
}

func run(ctx context.Context, args []string) error {
	if len(args) == 1 && args[0] == "version" {
		fmt.Println(daemon.Version, runtime.GOOS+"-"+runtime.GOARCH)
		return nil
	}
	if len(args) == 0 || (args[0] != "init" && args[0] != "run") {
		return errors.New("expected init or run")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	state := flags.String("state", "", "absolute path to private state")
	var route host.Route
	var pub string
	if args[0] == "init" {
		flags.StringVar(&route.Mode, "mode", "websocket", "websocket or reverse-ws")
		flags.StringVar(&route.Address, "address", "", "bind address or Core WebSocket URL")
		flags.StringVar(&pub, "core-key", "", "Core public key (base64)")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 || *state == "" {
		return errors.New("expected -state and no positional arguments")
	}
	if args[0] == "init" {
		key, err := base64.StdEncoding.Strict().DecodeString(pub)
		if err != nil {
			return errors.New("invalid Core public key encoding")
		}
		reg, err := host.Initialize(ctx, *state, key, route)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(reg)
	}
	if err := host.PrepareEnvironment(ctx); err != nil {
		return err
	}
	if err := os.Setenv("TOOLS_SOCKET", filepath.Join(*state, "tools.sock")); err != nil {
		return err
	}
	if err := os.Setenv("PROJECT_PROXY", "socks5h://localhost"+filepath.Join(*state, "network.sock")); err != nil {
		return err
	}
	return host.Run(ctx, *state, os.Stdout)
}
