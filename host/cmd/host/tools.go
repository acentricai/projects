package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/acentricai/projects/host/internal/host"
	"github.com/acentricai/projects/host/internal/network"
	"github.com/acentricai/projects/internal/link/protocol"
)

const offlineHelp = `Usage: tools [--stdin] <command> [arguments]

The tools service is offline. Run 'tools help' when connected to see available commands.`

func toolsCLI() {
	os.Exit(runTools(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func runTools(ctx context.Context, args []string, in io.Reader, stdout, stderr io.Writer) int {
	if len(args) >= 2 && args[0] == "network" && args[1] == "forward" && !slices.Contains(args, "--help") && !slices.Contains(args, "-h") {
		return network.Forward(ctx, args, stdout, stderr)
	}
	input := protocol.Request{Args: args, Invocation: os.Getenv(protocol.InvocationEnv)}
	if len(args) > 0 && args[0] == "--stdin" {
		if len(args) == 1 {
			fmt.Fprintln(stderr, "tools: expected a command after --stdin")
			return 2
		}
		input.Args = args[1:]
		data, err := io.ReadAll(io.LimitReader(in, protocol.MaxData+1))
		if err != nil {
			fmt.Fprintln(stderr, "tools: could not read stdin")
			return 1
		}
		if len(data) > protocol.MaxData {
			fmt.Fprintln(stderr, "tools: stdin exceeds 16 MiB")
			return 2
		}
		input.Stdin = data
	}
	if !input.Valid() {
		fmt.Fprintln(stderr, "tools: expected UTF-8 arguments")
		return 2
	}
	rootHelp := len(args) == 0 || len(args) == 1 && slices.Contains([]string{"help", "-h", "--help"}, args[0])
	if rootHelp || len(args) == 1 && args[0] == "ping" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
	}
	if len(args) >= 2 && args[0] == "event" && args[1] == "watch" && !slices.Contains(args, "--help") && !slices.Contains(args, "-h") {
		return watchEvents(ctx, input, stdout, stderr)
	}
	result, err := host.Invoke(ctx, host.ToolsSocket(), input)
	if err != nil {
		if rootHelp && errors.Is(err, host.ErrOffline) {
			fmt.Fprintln(stdout, offlineHelp)
			return 0
		}
		fmt.Fprintln(stderr, "tools:", err)
		return 1
	}
	if _, err := stdout.Write(result.Stdout); err != nil {
		fmt.Fprintln(stderr, "tools: could not write stdout")
		return 1
	}
	if _, err := stderr.Write(result.Stderr); err != nil {
		return 1
	}
	return result.ExitCode
}
