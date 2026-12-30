//go:build darwin || linux

package daemon

import (
	"os"
	"os/user"
	"runtime"
	"strconv"

	machines "github.com/acentricai/projects/internal/link"
)

// Version is stamped into release builds and reported on the authenticated link.
var Version = "dev"

func localInfo(id machines.MachineID) machines.Info {
	host, _ := os.Hostname()
	home, _ := os.UserHomeDir()
	name := strconv.Itoa(os.Geteuid())
	if account, err := user.Current(); err == nil {
		if account.Username != "" {
			name = account.Username
		}
		if home == "" {
			home = account.HomeDir
		}
	}
	return machines.Info{
		ID: id, Hostname: host, User: name, Home: home,
		OS: runtime.GOOS, Arch: runtime.GOARCH, DaemonVersion: "host/" + Version,
	}
}

// Info returns the current status and the machine details recorded at Open.
func (d *Daemon) Info() machines.Info {
	info := d.info
	info.Online = !d.closed.Load()
	return info
}
