//go:build darwin || linux

package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/internal/link"
)

func TestGitDefaults(t *testing.T) {
	// Use real Git, but give it a private system config rather than relying
	// on what's installed on the developer's computer.
	git, err := exec.LookPath("git")
	check(t, err)
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if strings.HasPrefix(key, "GIT_") {
			t.Setenv(key, "")
			check(t, os.Unsetenv(key))
		}
	}
	d := testDaemon(t, t.TempDir())
	dir := t.TempDir()
	wrapper := filepath.Join(dir, "git")
	check(t, os.WriteFile(wrapper, []byte(`#!/bin/sh
if [ "$*" = "var GIT_CONFIG_SYSTEM" ]; then
    printf '%s\n' "$0"'.system #;"\'
    exit
fi
exec "$REAL_GIT" "$@"
`), 0700))
	system := wrapper + `.system #;"\`
	check(t, os.WriteFile(system, []byte("[credential]\n\thelper = fixture\n"), 0600))
	const name = `Test "Name" #; \ Sample`
	env := map[string]string{
		"PATH": dir + ":" + os.Getenv("PATH"), "REAL_GIT": git,
		"HOME": dir, "XDG_CONFIG_HOME": dir,
		link.GitNameEnv: name, link.GitEmailEnv: "fallback",
	}
	run := func(id link.CommandID, script, want string) {
		t.Helper()
		c, err := d.Bash(t.Context(), "set -e\n"+script, link.RunOptions{ID: id, Cwd: dir, Env: env, Wait: 5 * time.Second})
		check(t, err)
		if c.State != link.Exited || *c.Result.ExitCode != 0 || string(c.Result.Tail) != want {
			t.Fatalf("%s: state %s, unexpected Git output", id, c.State)
		}
	}
	run("commits", `
git config --get credential.helper
git init -q
commit() {
  git commit --allow-empty -qm test
  git log -1 --format='%an %ae %cn %ce'
}
commit
git config --global user.name Global
git config --global user.email user
commit
git config user.name Local
git config user.email repo
commit
`, "fixture\n"+name+" fallback "+name+" fallback\nGlobal user Global user\nLocal repo Local repo\n")

	env["GIT_CONFIG_SYSTEM"] = system
	run("custom", `printf %s "$GIT_CONFIG_SYSTEM"`, system)
	delete(env, "GIT_CONFIG_SYSTEM")
	env["GIT_CONFIG_NOSYSTEM"] = "1"
	run("disabled", `test -z "${GIT_CONFIG_SYSTEM+x}"`, "")
	delete(env, "GIT_CONFIG_NOSYSTEM")
	check(t, os.WriteFile(wrapper, []byte("#!/bin/sh\nexit 1\n"), 0700))
	run("unknown", `test -z "${GIT_CONFIG_SYSTEM+x}"`, "")
}
