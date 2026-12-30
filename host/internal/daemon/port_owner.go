//go:build darwin || linux

package daemon

import (
	"bytes"
	"path/filepath"

	"golang.org/x/sys/unix"

	machines "github.com/acentricai/projects/internal/link"
)

// tagPorts names the command or terminal behind each listening process.
func (d *Daemon) tagPorts(ports []machines.Port) {
	type owner struct {
		command  machines.CommandID
		terminal machines.TerminalID
	}
	owners := make(map[int]owner)
	for i := range ports {
		pid := ports[i].PID
		if pid <= 0 {
			continue
		}
		o, ok := owners[pid]
		if !ok {
			o.command, o.terminal = d.portOwner(pid)
			owners[pid] = o
		}
		ports[i].Command, ports[i].Terminal = o.command, o.terminal
	}
}

func (d *Daemon) portOwner(pid int) (machines.CommandID, machines.TerminalID) {
	// A command's processes inherit its files directory, even once detached.
	if dir, ok := processEnv(pid, machines.FilesDirEnv); ok {
		if j := job(filepath.Dir(dir)); filepath.Base(dir) == "files" && filepath.Dir(string(j)) == d.root {
			if r, err := j.read(); err == nil {
				return r.Command.ID, ""
			}
		}
	}
	// A terminal's processes stay in the session that its shell leads.
	sid, err := unix.Getsid(pid)
	if err != nil {
		return "", ""
	}
	return "", d.terminals.leader(sid)
}

// findEnv reads one variable from NUL-separated NAME=value entries.
func findEnv(block []byte, name string) (string, bool) {
	prefix := []byte(name + "=")
	for len(block) > 0 {
		entry, rest, _ := bytes.Cut(block, []byte{0})
		if bytes.HasPrefix(entry, prefix) {
			return string(entry[len(prefix):]), true
		}
		block = rest
	}
	return "", false
}
