// Build the standard Caddy command with Cloudflare DNS challenge support.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	_ "time/tzdata"

	_ "github.com/caddy-dns/cloudflare"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	_ "github.com/caddyserver/caddy/v2/modules/standard"
)

func main() {
	// The pinned provider includes malformed input in its validation error.
	// Reject it before Caddy can log it. Both reads see the same immutable
	// systemd credential, never the source file that the operator can rotate.
	if dir := os.Getenv("CREDENTIALS_DIRECTORY"); dir != "" {
		token, err := os.ReadFile(filepath.Join(dir, "dns-token"))
		valid := regexp.MustCompile(`^([A-Za-z0-9_-]{35,50}|cf(ut|at)_[A-Za-z0-9_-]{32,256})\r?\n?$`)
		if err != nil || !valid.Match(token) {
			fmt.Fprintln(os.Stderr, "Missing or invalid Cloudflare DNS token")
			os.Exit(1)
		}
	}
	caddycmd.Main()
}
