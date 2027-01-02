// Package launcher is the local address of the launcher, which starts Core and the
// connection on a computer, keeps them running and updates them.
//
// The command "projects", the window and the tests use it, and all of them can do
// the same. It is HTTP with JSON over a Unix socket in a private directory, so only
// the person's own programs reach it, and no web page does. Package launchertest has
// the tests that a launcher passes, and a stand-in.
package launcher

import (
	"context"
	"crypto/ed25519"
)

// Socket is the file name in the launcher's directory.
const Socket = "launcher.sock"

// Service is what a launcher does. Everything that takes longer than a moment only
// begins when the call returns, and State says how it goes on. It ends neither with
// the caller nor with the connection to it. Errors for people are of type Error.
type Service interface {
	// State returns at once if its revision is not the given one, and otherwise waits
	// for a change, but at most about half a minute. So nobody needs to ask again and
	// again. Revision 0 never waits.
	State(ctx context.Context, revision int64) (State, error)

	// Start runs Core and the connection, and keeps them running. Agents go on where
	// they were.
	Start(context.Context) error
	// Stop ends them, and also what agents have started on this computer. The launcher
	// stays, so that Start works. A program that an agent has detached goes on.
	Stop(context.Context) error
	// Open returns an address that signs a browser on this computer in. It works once
	// and only for a short time.
	Open(context.Context) (address string, err error)

	// Look asks for a new version now. That also happens by itself from time to time.
	Look(context.Context) error
	// Update loads the version of State.Offer and switches to it. Commands of agents go
	// on meanwhile. If it doesn't start, the previous version does.
	Update(ctx context.Context, version string) error
	// Return goes back to the previous version and its copy of the data, when
	// State.Return says so. What has happened since is lost.
	Return(context.Context) error
	Set(context.Context, Settings) error

	// Allow lets the agents of a Core work on this computer. This is the yes that only
	// a person on this computer gives, so nothing that Core or an agent sends may lead
	// to it.
	Allow(context.Context, Core) error
	// Deny takes it back and ends what those agents do here at once.
	Deny(context.Context, ed25519.PublicKey) error
}

type State struct {
	Revision int64  `json:"revision"`
	Version  string `json:"version"`
	Phase    Phase  `json:"phase"`
	// Problem says in one or two sentences why the phase is Failed.
	Problem string `json:"problem,omitempty"`
	// Address is where a browser on this computer finds Core. Empty unless it runs.
	Address string `json:"address,omitempty"`
	// Working is how many agents work right now, for the question before Stop.
	Working int `json:"working"`
	// PublicKey is that of our own Core. Empty before its first start.
	PublicKey ed25519.PublicKey `json:"public_key,omitempty"`
	// Cores may use this computer.
	Cores    []Core   `json:"cores"`
	Settings Settings `json:"settings"`

	Offer  *Offer  `json:"offer,omitempty"`  // A newer version, if there is one.
	Update *Update `json:"update,omitempty"` // How far it is, while the phase is Updating.
	// Return is set if an update failed after it had changed the data for good.
	Return bool `json:"return,omitempty"`
}

type Phase string

const (
	Stopped  Phase = "stopped"
	Starting Phase = "starting"
	Running  Phase = "running"
	Stopping Phase = "stopping"
	Updating Phase = "updating" // Core still runs while the new version is loaded and tried.
	Failed   Phase = "failed"   // Nothing runs, and trying again by itself would not help.
)

type Core struct {
	Name      string            `json:"name"`
	PublicKey ed25519.PublicKey `json:"public_key"`
}

// Settings are kept over updates.
type Settings struct {
	Channel string `json:"channel"` // "stable" or "nightly".
	AtLogin bool   `json:"at_login"`
}

type Offer struct {
	Version string `json:"version"`
	Size    int64  `json:"size"` // What has to be loaded, in bytes.
	// OneWay says that the present version can't read the data afterwards.
	OneWay bool `json:"one_way"`
	// Problem says why the last try failed. The launcher doesn't try again by itself.
	Problem string `json:"problem,omitempty"`
}

type Update struct {
	Version string `json:"version"`
	Step    Step   `json:"step"`
	Loaded  int64  `json:"loaded"`
	Size    int64  `json:"size"`
}

type Step string

const (
	Loading   Step = "loading"
	Trying    Step = "trying"    // The new version changes a copy of the data.
	Switching Step = "switching" // Core is away for a moment.
)

// Error is for the person. Its text says what they can do.
type Error struct {
	Code    Code   `json:"code"`
	Message string `json:"message"`
}

type Code string

const (
	Invalid     Code = "invalid"
	Conflict    Code = "conflict"    // Not in this phase, or the offer has changed.
	Unavailable Code = "unavailable" // No network, no space, or Core doesn't answer.
)

func (e *Error) Error() string { return e.Message }
