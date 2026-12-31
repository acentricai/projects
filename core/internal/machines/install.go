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
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

// Installer only needs the independent Boat channel until enrollment.
type Installer interface {
	Release(version string) (string, error)
	InstallBound(context.Context, hosts.Run, hosts.Spec, func(hosts.Registration) error) (hosts.Status, error)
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
func (d Deployment) Probe(ctx context.Context, h id.Host) error  { return d.Core.Probe(ctx, h) }
func (d Deployment) Revoke(ctx context.Context, h id.Host) error { return d.Core.Revoke(ctx, h) }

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
	// A retry after a Core upgrade keeps the allocation. Its old release
	// directory may no longer be present. Only advance to a verified newer
	// bundle, and checkpoint that choice before using the installer.
	version, err := installer.Release(r.Version)
	if errors.Is(err, os.ErrNotExist) && hosts.Newer(s.bundled, r.Version) {
		version = s.bundled
		r.Version = version
		err = s.db.Write(ctx, func(tx *store.Tx) error { return s.save(tx, *r) })
	}
	if err != nil {
		return setupFailure(r.ID, "release", err)
	}
	// Do not consume the lease or start Boat’s idempotency window until
	// an in-flight clear has settled. Never wait inside the writer.
	for r.started == 0 {
		changed := s.log.Next()
		next := *r
		next.Version = version
		next.started = time.Now().UnixMilli()
		err = s.db.Write(ctx, func(tx *store.Tx) error {
			if s.handlers.Template != nil && r.Project != "" {
				snapshot, err := s.handlers.Template(tx, r.ID, r.Project)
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
		env, err := s.boat.Allocate(ctx, r.token, boat.Options{Size: r.Size, From: r.snapshot}, time.UnixMilli(r.started))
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
	endpoint, run, err := s.boat.Installer(ctx, r.Environment, r.token)
	if err != nil {
		return setupFailure(r.ID, "channel", err)
	}
	spec := sandboxHost(*r, endpoint, r.Version)
	_, err = installer.InstallBound(ctx, run, spec, func(reg hosts.Registration) error {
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
		return ctx.Err()
	})
	if err != nil || r.Host == "" {
		return setupFailure(r.ID, "installation", err)
	}
	fault.Point("machines/install/after-trust")
	return ""
}

func sandboxHost(r record, endpoint, version string) hosts.Spec {
	return hosts.Spec{Target: "boat:" + r.Environment, Root: "/opt/projects-host", Name: "default", Scope: "system", Mode: "websocket", Address: "0.0.0.0:7431", Endpoint: endpoint, Version: version}
}

func setupFailure(m id.Machine, step string, err error) string {
	return machineFailure(m, "Machine setup failed", step, err)
}

func machineFailure(m id.Machine, message, step string, err error) string {
	attrs := []any{"machine", m, "step", step}
	var f *hosts.Failure
	if errors.As(err, &f) {
		attrs = append(attrs, "stage", f.Error())
	}
	var api *boat.Failure
	if errors.As(err, &api) {
		attrs = append(attrs, "kind", api.Kind)
		if api.HTTP != 0 {
			attrs = append(attrs, "status", api.HTTP)
		}
		if api.Exit != nil {
			attrs = append(attrs, "exit", *api.Exit)
		}
		if api.Excerpt != "" {
			attrs = append(attrs, "excerpt", api.Excerpt)
		}
	} else {
		kind := fmt.Sprintf("%T", err)
		for _, known := range []error{context.DeadlineExceeded, context.Canceled, os.ErrNotExist, os.ErrPermission, link.ErrInvalid, link.ErrConflict, link.ErrUnavailable, link.ErrOffline, link.ErrDenied, problem.Invalid, problem.Conflict, problem.Unavailable} {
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
