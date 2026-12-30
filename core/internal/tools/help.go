package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

// Only the help command owns --json. An operation can use its own --json
// flag. After --, even -h and --help belong to the operation.
func helpArgs(args []string) (path []string, help, asJSON bool) {
	if len(args) == 0 {
		return nil, true, false
	}
	if args[0] == "help" {
		args, help = args[1:], true
	} else {
		for _, arg := range args {
			if arg == "--" {
				break
			}
			if arg == "-h" || arg == "--help" {
				help = true
				break
			}
		}
	}
	if !help {
		return args, false, false
	}
	asJSON = slices.Contains(args, "--json")
	for _, arg := range args {
		if arg != "--json" && arg != "--help" && arg != "-h" {
			path = append(path, arg)
		}
	}
	return path, true, asJSON
}

func describe(ctx context.Context, host id.Host, path string, commands []Command, asJSON bool) (protocol.Result, error) {
	for i, c := range commands {
		if c.HelpFor != nil {
			c.HelpFor(ctx, host, &commands[i])
		}
	}
	if asJSON {
		data, err := json.Marshal(commands)
		if err != nil {
			return protocol.Result{}, err
		}
		return protocol.Result{Stdout: append(data, '\n')}, nil
	}
	if len(commands) == 0 && path != "" {
		return protocol.Result{Stdout: []byte("No commands available under 'tools " + path + "'.\n")}, nil
	}
	var out strings.Builder
	out.WriteString("Usage: tools ")
	if len(commands) == 1 && commands[0].Path == path {
		cmd := commands[0]
		if cmd.Stdin {
			out.WriteString("[--stdin] ")
		}
		out.WriteString(cmd.Path)
		if cmd.Args != "" {
			out.WriteString(" " + cmd.Args)
		}
		out.WriteString("\n\n" + cmd.Summary + "\n")
		if cmd.Details != "" {
			out.WriteString("\n" + strings.TrimSpace(cmd.Details) + "\n")
		}
		if cmd.Stdin {
			out.WriteString("\nPass --stdin before the command to read input until EOF.\n")
		}
	} else {
		if path == "" {
			out.WriteString("[--stdin] ")
		} else {
			out.WriteString(path + " ")
		}
		out.WriteString("<command> [arguments]\n\n")
		if len(commands) == 0 {
			out.WriteString("No commands available.\n")
			return protocol.Result{Stdout: []byte(out.String())}, nil
		}
		out.WriteString("Available commands\n")
		width := 0
		for _, cmd := range commands {
			width = max(width, len(cmd.Path))
		}
		for _, cmd := range commands {
			fmt.Fprintf(&out, "  %-*s  %s\n", width, cmd.Path, cmd.Summary)
		}
		out.WriteString("\nRun 'tools help <command>' for usage or 'tools help --json' for the command list.\n")
	}
	return protocol.Result{Stdout: []byte(out.String())}, nil
}
