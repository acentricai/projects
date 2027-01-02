package machines

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/hosts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/identity"
)

// Installer handles Core’s side of enrollment. The place starts the program.
type Installer interface {
	Release(version string) (string, error)
	Accept(context.Context, hosts.Registration, string) error
	Probe(context.Context, id.Host) error
	Revoke(context.Context, id.Host) error
}

type Deployment struct{ *hosts.Deployer }

func (d Deployment) Release(version string) (string, error) {
	v, err := hosts.ResolveVersion(d.Dir, version)
	if err != nil {
		return "", err
	}
	return v, hosts.Verify(d.Dir, v, "linux-amd64")
}
func (d Deployment) Accept(ctx context.Context, reg hosts.Registration, version string) error {
	_, err := d.Core.Accept(ctx, reg, version)
	return err
}
func (d Deployment) Probe(ctx context.Context, h id.Host) error  { return d.Core.Probe(ctx, h) }
func (d Deployment) Revoke(ctx context.Context, h id.Host) error { return d.Core.Revoke(ctx, h) }

// A place that manages its own program can change versions between
// attempts. Ask it again on recovery, even if we already have a Machine.
func (s *Service) programVersion(ctx context.Context, r record) (string, error) {
	if r.Folder != "" {
		service, err := s.connection(ctx, r.Place)
		if err != nil {
			return "", err
		}
		info, err := service.Check(ctx)
		if err != nil {
			return "", err
		}
		if info.Version == "" {
			return "", problem.Invalid.Errorf("the place does not provide a Host for this folder")
		}
		return info.Version, nil
	}
	// The previous bundle may no longer be present after a Core upgrade.
	version, err := s.handlers.Installer.Release(r.Version)
	if errors.Is(err, os.ErrNotExist) && hosts.Newer(s.bundled, r.Version) {
		return s.bundled, nil
	}
	return version, err
}

// Each external call follows a durable checkpoint. Only fixed stage names
// can become failure reasons; provider errors may carry private endpoints.
func (s *Service) prepare(ctx context.Context, r *record) string {
	installer := s.handlers.Installer
	if installer == nil {
		return setupFailure(r.ID, "installer", problem.Unavailable)
	}
	if r.token == "" {
		if err := s.waitForHost(ctx, r.Host); err != nil {
			return setupFailure(r.ID, "probe", err)
		}
		if err := installer.Probe(ctx, r.Host); err != nil {
			return setupFailure(r.ID, "probe", err)
		}
		return ""
	}
	version, err := s.programVersion(ctx, *r)
	if err != nil {
		return setupFailure(r.ID, "release", err)
	}
	if r.started != 0 && version != r.Version {
		// Checkpoint the replacement without starting a new allocation.
		r.Version = version
		if err := s.db.Write(ctx, func(tx *store.Tx) error { return s.save(tx, *r) }); err != nil {
			return setupFailure(r.ID, "release", err)
		}
	}
	// Do not consume the lease or start the idempotency window until
	// an in-flight clear has settled. Never wait inside the writer.
	for r.started == 0 {
		changed := s.log.Next()
		next := *r
		next.Version = version
		next.started = time.Now().UnixMilli()
		err = s.db.Write(ctx, func(tx *store.Tx) error {
			if r.usesBundle() && s.handlers.Template != nil && r.Project != "" {
				snapshot, err := s.handlers.Template(tx, r.ID, r.Project, r.Place)
				if err != nil {
					return err
				}
				next.snapshot = snapshot
			}
			return s.save(tx, next)
		})
		if errors.Is(err, errClearing) {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return setupFailure(r.ID, "allocation", ctx.Err())
			}
		}
		if err != nil {
			return setupFailure(r.ID, "allocation", err)
		}
		*r = next
	}
	if r.Environment == "" {
		fault.Point("machines/allocate/before-create")
		service, err := s.connection(ctx, r.Place)
		if err != nil {
			return setupFailure(r.ID, "allocation", err)
		}
		env, err := service.Create(ctx, r.ref(), places.Options{Size: r.Size, Template: r.snapshot, Folder: r.Folder})
		if err != nil || env == "" {
			return setupFailure(r.ID, "allocation", err)
		}
		fault.Point("machines/allocate/after-create")
		next := *r
		next.Environment = env
		next.snapshot = ""
		err = s.db.Write(ctx, func(tx *store.Tx) error {
			if r.snapshot != "" && s.handlers.ReleaseTemplate != nil {
				if err := s.handlers.ReleaseTemplate(tx, r.ID); err != nil {
					return err
				}
			}
			return s.save(tx, next)
		})
		if err != nil {
			return setupFailure(r.ID, "allocation", err)
		}
		*r = next
	}
	fault.Point("machines/install/before-power")
	s.mu.Lock()
	release := s.holdLocked(r.ID, r.token, r.Environment)
	s.mu.Unlock()
	defer release()
	if err := s.waitForPower(ctx, r.ID); err != nil {
		return setupFailure(r.ID, "power", err)
	}
	err = s.install(ctx, r, r.Version)
	if err != nil || r.Host == "" {
		return setupFailure(r.ID, "installation", err)
	}
	fault.Point("machines/install/after-trust")
	return ""
}

func (r record) ref() places.Ref {
	return places.Ref{Key: r.token, ID: r.Environment, Asked: time.UnixMilli(r.started)}
}

// The place supplies the public key. Bind its ID before trusting or probing
// the service. Replacement must present the very same key as the first install.
func (s *Service) install(ctx context.Context, r *record, version string) error {
	service, err := s.connection(ctx, r.Place)
	if err != nil {
		return err
	}
	return service.Install(ctx, r.ref(), places.Program{Version: version, Accept: func(ctx context.Context, host places.Host) error {
		peer, err := identity.PeerFromKey(host.Key)
		if err != nil {
			return problem.Invalid
		}
		reg := hosts.Registration{ID: id.Host(peer.MachineID()), PublicKey: host.Key, Endpoint: host.Address, Mode: "websocket"}
		if host.Address == "" {
			reg.Mode = "reverse-ws"
		}
		if r.Host != "" && r.Host != reg.ID {
			return problem.Conflict
		}
		if r.Host == "" {
			next := *r
			next.Host = reg.ID
			err := s.db.Write(ctx, func(tx *store.Tx) error {
				exists, err := hosts.Registered(tx, reg.ID)
				if err != nil {
					return err
				}
				next.preexisting = exists
				return s.save(tx, next)
			})
			if err != nil {
				return err
			}
			*r = next
		}
		fault.Point("machines/install/before-trust")
		return s.handlers.Installer.Accept(ctx, reg, version)
	}})
}

func setupFailure(m id.Machine, step string, err error) string {
	if errors.Is(err, problem.Offline) {
		step = "offline"
	}
	return machineFailure(m, "Machine setup failed", step, err)
}

func machineFailure(m id.Machine, message, step string, err error) string {
	attrs := []any{"machine", m, "step", step}
	var f *hosts.Failure
	if errors.As(err, &f) {
		attrs = append(attrs, "stage", f.Error())
	}
	var details slog.LogValuer
	if errors.As(err, &details) {
		attrs = append(attrs, "place", details)
	} else {
		kind := fmt.Sprintf("%T", err)
		for _, known := range []error{context.DeadlineExceeded, context.Canceled, os.ErrNotExist, os.ErrPermission, link.ErrInvalid, link.ErrConflict, link.ErrUnavailable, link.ErrOffline, link.ErrDenied, problem.Invalid, problem.Conflict, problem.Unavailable, problem.Offline} {
			if errors.Is(err, known) {
				kind = known.Error()
				break
			}
		}
		attrs = append(attrs, "kind", kind)
	}
	slog.Warn(message, attrs...)
	return step
}
