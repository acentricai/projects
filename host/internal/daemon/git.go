//go:build darwin || linux

package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// gitDefaults runs in the dedicated command supervisor. Git's environment
// overrides outrank repository settings, so instead put the defaults first
// in a private system config, before even the Machine's own system settings.
func (j job) gitDefaults(name, email string) {
	_, system := os.LookupEnv("GIT_CONFIG_SYSTEM")
	_, disabled := os.LookupEnv("GIT_CONFIG_NOSYSTEM")
	if name == "" || email == "" || system || disabled {
		return
	}

	// Git installations have different system paths. If Git is absent or
	// too old to report its path, don't risk hiding the real config.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	git := exec.CommandContext(ctx, "git", "var", "GIT_CONFIG_SYSTEM")
	git.Dir = string(j)
	git.Env = []string{"PATH=" + os.Getenv("PATH")} // No command credentials.
	git.WaitDelay = time.Second
	out, err := git.Output()
	path := strings.TrimSuffix(string(out), "\n")
	if err != nil || !filepath.IsAbs(path) || strings.ContainsAny(path, "\x00\r\n") {
		return
	}

	escape := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ").Replace
	config := fmt.Sprintf(`[user]
	name = "%s"
	email = "%s"
[include]
	path = "%s"
`, escape(name), escape(email), escape(path))
	if err := os.WriteFile(j.path("gitconfig"), []byte(config), 0600); err == nil {
		_ = os.Setenv("GIT_CONFIG_SYSTEM", j.path("gitconfig"))
	}
}
