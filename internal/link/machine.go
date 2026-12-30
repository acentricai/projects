package link

import (
	"crypto/ed25519"
	"strings"
)

// Machine is one connected computer. Take only the part you need, such as Files.
type Machine interface {
	Info() Info
	Commands
	Files
	Terminals
	Ports
}

// MachineID is a stable identifier across reconnects and changes of hostname.
type MachineID string

// Validate checks the identifier independently of the machine's online status.
func (id MachineID) Validate() error {
	return validateID("machine ID", string(id))
}

func validateID(field, id string) error {
	if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
		return invalid(field, "must be nonblank and contain no NUL")
	}
	return nil
}

// Info holds the last reported machine details, including when offline.
type Info struct {
	ID            MachineID
	Hostname      string
	User          string
	Home          string
	OS            string // Go's GOOS, such as "darwin" or "linux".
	Arch          string // Go's GOARCH, such as "arm64" or "amd64".
	DaemonVersion string
	Online        bool
}

// PublicKey identifies an installation during enrollment.
type PublicKey = ed25519.PublicKey
