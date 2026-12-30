package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/acentricai/projects/host/internal/show"
	rm "github.com/acentricai/projects/internal/link"
)

func runShow(args []string, stdout, stderr io.Writer) int {
	const usage = "Usage: show [--] FILE [FILE ...]"
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	} else {
		for _, arg := range args {
			switch {
			case arg == "--help" || arg == "-h":
				fmt.Fprintln(stdout, usage+"\n\nInclude PNG, JPEG or WebP images in the current Bash result.\n"+
					"Up to 16 images per command, 5 MiB each and 10 MiB total.\n"+
					"Each image can be up to 8000 pixels per side and 16 megapixels.")
				return 0
			case strings.HasPrefix(arg, "-"):
				fmt.Fprintf(stderr, "show: unexpected option %q. Use -- before a filename starting with a dash.\n", arg)
				return 2
			}
		}
	}
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	if err := show.Capture(os.Getenv(rm.FilesDirEnv), args); err != nil {
		fmt.Fprintf(stderr, "show: %s\n", err)
		return 1
	}
	return 0
}
