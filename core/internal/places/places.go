package places

import (
	"context"
	"fmt"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// Service is one connected place. Core uses a computer and a service for sandboxes
// in the same way, so nobody outside asks which of them it is.
//
// The disk of a Machine outlives its sleep, because members live for months. A
// service whose sandboxes lose it can't be a place.
//
// All operations can be repeated, also after a crash of Core, and several can run
// at once. Errors are of package problem:
//
//   - Denied: the place refuses the credential. Somebody has to connect it again.
//   - NotFound: there is no such Machine, or no longer.
//   - Conflict: the ID belongs to another key, or the request to another one.
//   - Offline: the computer can't be reached. That is normal, and nobody can change
//     it from here.
//   - Unavailable: the service does not work right now. Try again later.
//   - Invalid: the place does not know such a size, template or folder.
//
// An error may be a slog.LogValuer with what an administrator needs to know. Its
// text never contains credentials, addresses or output of the Machine.
type Service interface {
	// Check asks whose place this is and what it offers. It changes nothing.
	Check(context.Context) (Info, error)

	// Create makes the Machine for r.Key and returns its ID, which Core stores as
	// r.ID. The same key never makes two, also if the first answer was lost or Core
	// asks again days later. The Machine is awake or about to be.
	Create(ctx context.Context, r Ref, o Options) (id string, err error)

	// State never wakes a Machine. A Machine that the place doesn't have is Gone, and
	// a computer that can't be reached is Away. Neither is an error.
	State(context.Context, Ref) (State, error)

	// KeepAwake lets the Machine sleep only after this time has passed from now. It
	// replaces the time from before, so a short one ends a longer one.
	//
	// With wake, a sleeping Machine is woken, and the call returns when it is awake.
	// Without, it goes on sleeping, and that is no error.
	KeepAwake(ctx context.Context, r Ref, d time.Duration, wake bool) error

	// Install starts our program on an awake Machine, and replaces an older one. A
	// Machine keeps its key when the program is replaced.
	Install(context.Context, Ref, Program) error

	// Address says where Core reaches the program on an awake Machine. It can change
	// when a Machine wakes up. It is empty if the program calls Core instead.
	Address(context.Context, Ref) (string, error)

	// Delete removes the Machine and its files. It is no error if it's gone already.
	// Without r.ID it looks for the key, and returns Unavailable as long as a request
	// to create it may still be under way.
	Delete(context.Context, Ref) error
}

// Ref names one Machine at its place.
type Ref struct {
	// Key is chosen by Core before it asks for the Machine. It consists of 1 to 128
	// letters, digits, "-" and "_". A Machine belongs to its key: an ID with another
	// key is refused, so a mistake can't touch somebody else's sandbox.
	Key string
	// Asked is when Core first asked for this key. Services forget keys after a while.
	Asked time.Time
	// ID is what the place calls the Machine. Empty until Create has answered.
	ID string
}

// Options are what the Manager has chosen. Empty fields leave it to the place.
type Options struct {
	Size     string // One of Info.Sizes.
	Template string // A name that Templates.Save was given.
	// Folder is where the member works on a computer. A relative one is below the
	// place's own folder, belongs to the Machine, and is deleted with it. An absolute
	// one belongs to somebody else and stays.
	Folder string
}

type State string

const (
	Awake    State = "awake"
	Starting State = "starting" // Being created or woken.
	Asleep   State = "asleep"   // Or about to be. Its files are kept.
	Away     State = "away"     // The computer can't be reached.
	Gone     State = "gone"
)

// Info is what a place says about itself.
type Info struct {
	// Owner is the account at the service, or the name of the computer. The same
	// account has the same owner whatever credential it is connected with.
	Owner string
	// Sizes are the values for Options.Size, the usual one first. Empty if there is no
	// choice.
	Sizes []string
	// Version is the version of our program that runs on all Machines of the place. It
	// is empty if Core chooses it with each Install.
	Version string
	// Computer is nil if each Machine has hardware of its own.
	Computer *Computer
}

// Computer is the hardware that the Machines of a place share. Sizes are in bytes.
type Computer struct {
	System             string // Such as "macOS 27.2, arm64".
	Cores              int
	Load               float64 // Average of the last minute, in cores.
	Memory, MemoryFree int64
	Disk, DiskFree     int64
	Others             int // Programs that run there for other installations of Core.
}

// Program is what Install starts.
type Program struct {
	// Version is ignored by a place that has its own, see Info.Version.
	Version string
	// Accept is called once the program runs, and decides whether it stays. Core
	// connects to it there. If Accept returns an error, the place puts back what ran
	// before, and Install returns that error.
	Accept func(context.Context, Host) error
}

// Host is our program on a Machine, as the place knows it. Core trusts the key
// because the place says so, never because the program does.
type Host struct {
	Key     link.PublicKey
	Address string // As from Service.Address.
}

// Templates is implemented by places that can save the disk of a Machine and start
// others from it.
type Templates interface {
	// Run executes a script as root on a Machine without our program, and keeps it
	// awake meanwhile. It passes the latest output on, without the values of env. A
	// script that fails is an ExitError. Unlike everything else it is not repeated.
	Run(ctx context.Context, r Ref, script string, env map[string]string, output func(string) error) error
	// Save starts saving the disk under a name that was never used before. Saving
	// goes on while nobody waits.
	Save(ctx context.Context, r Ref, name string) error
	// Saved returns NotFound if nothing has this name.
	Saved(ctx context.Context, name string) (Progress, error)
	// Forget deletes what was saved. Machines made from it stay. It is no error if it's
	// gone already.
	Forget(ctx context.Context, name string) error
}

type Progress string

const (
	Saving Progress = "saving"
	Saved  Progress = "saved"
	Failed Progress = "failed"
)

// ExitError is the failure of a script, not of the place.
type ExitError struct{ Code int }

// Restarter is implemented by places that can end everything on a Machine and start
// it again, even if our program there hangs. Its files are kept.
type Restarter interface {
	// Restart does one step and returns what Core stores before it asks for the next
	// one. The first step gets "". Repeating a step after a crash is harmless.
	//
	// When it returns "", the restart is over: the Machine is awake and fresh, or the
	// error says why it isn't. Conflict means it was left as it was. Unavailable
	// means it restarted but a fresh start cannot be confirmed. An error with
	// a nonempty next step is worth another try.
	Restart(ctx context.Context, r Ref, step string) (next string, err error)
}

func (e ExitError) Error() string { return fmt.Sprintf("the script exited with status %d", e.Code) }
