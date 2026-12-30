package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// PrepareEnvironment runs once before the Host starts any goroutines for
// remote work. Command supervisors and terminals inherit this snapshot.
// Start from the service account, never the provisioner's whole environment.
func PrepareEnvironment(ctx context.Context) error {
	me, err := user.Current()
	if err != nil {
		return err
	}
	home := me.HomeDir
	shell := os.Getenv("SHELL")
	if !filepath.IsAbs(shell) {
		shell = "/bin/bash"
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		}
	}
	env := map[string]string{
		"HOME": home, "USER": me.Username, "LOGNAME": me.Username, "SHELL": shell,
		"PATH": "/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin",
	}
	for _, k := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TZ", "TMPDIR", "XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	os.Clearenv()
	for k, v := range env {
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	if err := os.Chdir(home); err != nil {
		return fmt.Errorf("enter service home: %w", err)
	}
	if err := loadProfile(ctx, shell); err != nil {
		fmt.Fprintln(os.Stderr, "host: login profile unavailable, using service defaults:", err)
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = env["PATH"]
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// The installer puts the tools symlink in bin next to libexec.
	bin := filepath.Join(filepath.Dir(filepath.Dir(exe)), "bin")
	if filepath.Base(filepath.Dir(exe)) != "libexec" {
		bin = filepath.Dir(exe)
	}
	return os.Setenv("PATH", bin+":"+path)
}

const profileMarker = "\x00host-profile\x00"

// Startup files can print output. Delimit the NUL-separated environment so
// neither startup banners nor newlines and equals signs in values confuse us.
func loadProfile(parent context.Context, shell string) error {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, "-ilc", `printf '\000host-profile\000'; /usr/bin/env -0 && printf '\000host-profile\000'`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	parts := strings.Split(string(out), profileMarker)
	if len(parts) != 3 || parts[1] == "" {
		if err != nil {
			return err
		}
		return errors.New("missing environment snapshot")
	}
	for _, pair := range strings.Split(parts[1], "\x00") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		switch k {
		case "", "_", "PWD", "OLDPWD", "SHLVL", "TERM", "TOOLS_SOCKET", "TOOLS_CONTEXT", "PROJECT_HOSTNAME", "PROJECT_PROXY", "REMOTE_MACHINE_FILES_DIR", "BOAT_API_KEY", "BOAT_TOKEN":
			continue
		}
		if err := os.Setenv(k, v); err != nil {
			return err
		}
	}
	return nil
}
