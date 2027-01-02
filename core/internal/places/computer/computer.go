// Package computer supplies Machines through the connection on a computer.
package computer

import (
	"context"
	"errors"
	"io"
	"net/url"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
	wire "github.com/acentricai/projects/internal/link/computer"
	"github.com/acentricai/projects/internal/link/identity"
)

const (
	Kind = "computer"
	Name = "This computer"
)

type session interface {
	wire.Service
	io.Closer
}

type Place struct {
	base string
	dial func(context.Context) (session, error)
}

var _ places.Service = (*Place)(nil)
var _ places.Restarter = (*Place)(nil)

// New takes Core's signing identity scoped to the connection's pinned key.
// Opening a place does not need an online computer or a grant yet.
func New(base string, core *identity.Identity, id link.MachineID) (*Place, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.String() != base ||
		u.Scheme != "wss" && !(u.Scheme == "ws" && u.Hostname() == "127.0.0.1") {
		return nil, problem.Invalid.Errorf("invalid computer address")
	}
	if core == nil || id.Validate() != nil {
		return nil, problem.Invalid.Errorf("invalid computer identity")
	}
	return &Place{base: base, dial: func(ctx context.Context) (session, error) { return wire.Dial(ctx, base, core, id) }}, nil
}

// A fresh authenticated session per operation also observes a new grant
// immediately. Never retry a write on an ambiguous transport failure here.
func (p *Place) call(ctx context.Context, f func(wire.Service) error) error {
	s, err := p.dial(ctx)
	if err == nil {
		defer s.Close()
		err = f(s)
	} else if !errors.Is(err, link.ErrDenied) {
		err = link.ErrOffline
	}
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, link.ErrDenied):
		return problem.Denied.Errorf("this computer has not allowed access")
	case errors.Is(err, link.ErrOffline):
		return problem.Offline.Errorf("the computer is away")
	case errors.Is(err, link.ErrNotFound):
		return problem.NotFound.Errorf("there is no such Machine on the computer")
	case errors.Is(err, link.ErrConflict):
		return problem.Conflict.Errorf("the Machine already has another folder")
	case errors.Is(err, link.ErrInvalid):
		return problem.Invalid.Errorf("invalid Machine or folder")
	default:
		return problem.Unavailable.Errorf("the computer could not complete the request")
	}
}

func (p *Place) Check(ctx context.Context) (places.Info, error) {
	var i wire.Info
	err := p.call(ctx, func(s wire.Service) error {
		var err error
		i, err = s.Info(ctx)
		return err
	})
	if err != nil {
		return places.Info{}, err
	}
	if i.Name == "" || i.Version == "" {
		return places.Info{}, problem.Unavailable.Errorf("the computer needs an update")
	}
	return places.Info{Owner: i.Name, Version: i.Version, Computer: &places.Computer{
		System: i.System, Cores: i.Cores, Load: i.Load1, Others: i.OtherRunning,
		Memory: int64(i.MemoryBytes), MemoryFree: int64(i.FreeMemoryBytes),
		Disk: int64(i.DiskBytes), DiskFree: int64(i.FreeDiskBytes),
	}}, nil
}

// The connection indexes a Machine by Core's own opaque key. This is its
// place ID too, not the Host ID that is derived from the Host public key.
func check(r places.Ref) error {
	if !wire.Ref(r.Key).Valid() {
		return problem.Invalid.Errorf("invalid Machine key")
	}
	if r.ID != "" && r.ID != r.Key {
		return problem.Conflict.Errorf("the Machine belongs to another key")
	}
	return nil
}

// Cover the handoff from creation (or restart) to Core's first renewal.
const initialLease = time.Minute

func (p *Place) start(ctx context.Context, r places.Ref, folder string, d time.Duration, wake bool) (wire.Host, error) {
	if err := check(r); err != nil {
		return wire.Host{}, err
	}
	var h wire.Host
	err := p.call(ctx, func(s wire.Service) error {
		var err error
		h, err = s.Start(ctx, wire.Start{Ref: wire.Ref(r.Key), Folder: folder, For: d, Existing: !wake})
		return err
	})
	return h, err
}

func (p *Place) Create(ctx context.Context, r places.Ref, o places.Options) (string, error) {
	if o.Folder == "" || o.Size != "" || o.Template != "" {
		return "", problem.Invalid.Errorf("a computer needs a folder, not a size or template")
	}
	h, err := p.start(ctx, r, o.Folder, initialLease, true)
	if err != nil {
		return "", err
	}
	return string(h.Ref), nil
}

func (p *Place) state(ctx context.Context, r places.Ref) (wire.Host, error) {
	if err := check(r); err != nil {
		return wire.Host{}, err
	}
	var h wire.Host
	err := p.call(ctx, func(s wire.Service) error {
		var err error
		h, err = s.State(ctx, wire.Ref(r.Key))
		return err
	})
	return h, err
}

func (p *Place) State(ctx context.Context, r places.Ref) (places.State, error) {
	h, err := p.state(ctx, r)
	switch {
	case errors.Is(err, problem.NotFound):
		return places.Gone, nil
	case errors.Is(err, problem.Offline):
		return places.Away, nil
	case err != nil:
		return "", err
	case h.Starting:
		return places.Starting, nil
	case h.Running:
		return places.Awake, nil
	default:
		return places.Asleep, nil
	}
}

func (p *Place) KeepAwake(ctx context.Context, r places.Ref, d time.Duration, wake bool) error {
	_, err := p.start(ctx, r, "", d, wake)
	return err
}

func (p *Place) host(h wire.Host) (places.Host, error) {
	if !h.Running {
		return places.Host{}, problem.Unavailable.Errorf("the Machine is asleep")
	}
	peer, err := identity.PeerFromKey(h.PublicKey)
	if err != nil {
		return places.Host{}, problem.Unavailable.Errorf("the computer returned an invalid Host key")
	}
	return places.Host{Key: h.PublicKey, Address: p.base + "/hosts/" + string(peer.MachineID())}, nil
}

// The connection supplies its own Host version. Starting the same reference
// never replaces the program or changes the key, even if Accept fails.
func (p *Place) Install(ctx context.Context, r places.Ref, program places.Program) error {
	h, err := p.start(ctx, r, "", initialLease, true)
	if err != nil {
		return err
	}
	host, err := p.host(h)
	if err != nil {
		return err
	}
	return program.Accept(ctx, host)
}

func (p *Place) Address(ctx context.Context, r places.Ref) (string, error) {
	h, err := p.state(ctx, r)
	if err != nil {
		return "", err
	}
	host, err := p.host(h)
	return host.Address, err
}

func (p *Place) Delete(ctx context.Context, r places.Ref) error {
	if err := check(r); err != nil {
		return err
	}
	err := p.call(ctx, func(s wire.Service) error { return s.Remove(ctx, wire.Ref(r.Key)) })
	if errors.Is(err, problem.NotFound) {
		return nil
	}
	return err
}

func (p *Place) Restart(ctx context.Context, r places.Ref, step string) (string, error) {
	if err := check(r); err != nil {
		return "", err
	}
	switch step {
	case "", "begin":
		if err := p.call(ctx, func(s wire.Service) error { return s.Stop(ctx, wire.Ref(r.Key)) }); err != nil {
			// Conflict ends a restart before any stop. A lost answer or an
			// unreachable computer needs a saved step to retry the stop.
			if errors.Is(err, problem.Denied) || errors.Is(err, problem.NotFound) || errors.Is(err, problem.Conflict) {
				return "", problem.Conflict
			}
			return "begin", err
		}
		return "stopped", nil
	case "stopped":
		if err := p.KeepAwake(ctx, r, initialLease, true); err != nil {
			return step, err
		}
		return "", nil
	default:
		return "", problem.Invalid.Errorf("unknown restart step")
	}
}
