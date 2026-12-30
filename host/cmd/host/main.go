// Command host is our program on every Machine. It runs commands and terminals
// for Core. Started under the name tools or show, it is that agent command.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
)

// The host-link piece adds the daemon, and the join piece adds tools and show.
var programs = map[string]func(args []string) error{
	"host": host,
}

func main() {
	name := filepath.Base(os.Args[0])
	run := programs[name]
	if run == nil {
		run = host
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

func host(args []string) error {
	if len(args) != 1 || args[0] != "version" {
		return fmt.Errorf("usage: host version")
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		fmt.Println(info.Main.Version)
	}
	return nil
}
