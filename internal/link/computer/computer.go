// Package computer is the authenticated management link to a computer.
// A Machine has its own Host link and key, separate from this one.
package computer

import (
	"context"
	"crypto/ed25519"
	"regexp"
	"time"
)

// Ref is chosen once per Machine. It is opaque and scoped to one Core.
type Ref string

var validRef = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func (r Ref) Valid() bool { return validRef.MatchString(string(r)) }

// Start creates or resumes a Host and replaces its lease. Without Folder it
// only refers to an existing Machine. With Existing it never wakes one up.
type Start struct {
	Existing bool          `json:"existing,omitempty"`
	Folder   string        `json:"folder,omitempty"`
	For      time.Duration `json:"for,omitempty"`
	Ref      Ref           `json:"ref"`
}

type Host struct {
	Starting        bool              `json:"starting,omitempty"`
	Folder          string            `json:"folder"`
	CanRemoveFolder bool              `json:"can_remove_folder"`
	Port            uint16            `json:"port"` // First of ten consecutive ports.
	Ref             Ref               `json:"ref"`
	PublicKey       ed25519.PublicKey `json:"public_key"`
	Running         bool              `json:"running"`
}

type Activity struct {
	Ref     Ref  `json:"ref"`
	Running bool `json:"running"`
}

type Info struct {
	Name            string     `json:"name"`
	Version         string     `json:"version"`
	DiskBytes       uint64     `json:"disk_bytes"`
	System          string     `json:"system"`
	Cores           int        `json:"cores"`
	MemoryBytes     uint64     `json:"memory_bytes"`
	FreeMemoryBytes uint64     `json:"free_memory_bytes"`
	FreeDiskBytes   uint64     `json:"free_disk_bytes"`
	Load1           float64    `json:"load_1"`
	Hosts           []Activity `json:"hosts"`
	OtherRunning    int        `json:"other_running"`
}

// Service operates only on the caller's own references. Only the local
// user can grant access. Stop retains identity; Remove forgets it.
type Service interface {
	Start(context.Context, Start) (Host, error)
	State(context.Context, Ref) (Host, error)
	Stop(context.Context, Ref) error
	Remove(context.Context, Ref) error
	Info(context.Context) (Info, error)
}
