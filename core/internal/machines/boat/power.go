package boat

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/internal/link"
)

// A finite renewable deadline bounds billing if Core goes away. The
// configured idle interval starts on the last release, not at launch.
const boatLeaseSeconds = 120

type PowerStatus struct {
	Stop      StopOperation
	State     string
	SleepAt   string
	ExpiresAt string
}

func (b *Client) Inspect(ctx context.Context, id, token string) (PowerStatus, error) {
	if !boatID.MatchString(id) || token == "" {
		return PowerStatus{}, link.ErrInvalid
	}
	var reply struct {
		Sandbox struct {
			sandbox
			State, ArchiveAfter, DataExpiresAt, DataExpiredAt string
			Stop                                              StopOperation
		}
	}
	if err := b.call(ctx, "GET", "/"+id+"?include=dataExpiresAt", nil, &reply); err != nil {
		return PowerStatus{}, err
	}
	box := reply.Sandbox
	if box.ID != id || box.Labels[ownershipLabel] != token {
		return PowerStatus{}, link.ErrConflict
	}
	st := PowerStatus{Stop: box.Stop, SleepAt: box.ArchiveAfter, ExpiresAt: box.DataExpiresAt}
	switch box.State {
	case "running", "idle", "ready":
		st.State = "awake"
	case "init", "provisioning", "provisioned", "cloning":
		st.State = "starting"
	case "archiving":
		st.State = "sleeping"
	case "archived":
		st.State = "asleep"
	case "error", "cancelled":
		st.State = "unavailable"
	default:
		return PowerStatus{}, link.ErrUnavailable
	}
	if box.DataExpiredAt != "" {
		st.State = "expired"
	}
	return st, nil
}

// Maintain extends running compute. Only active use may resume a sandbox.
// A status read, an idle timer and a registration reconnect never do.
func (b *Client) Maintain(ctx context.Context, id, token string, active bool, idle int) error {
	resumed := false
	for {
		st, err := b.Inspect(ctx, id, token)
		if err != nil {
			return err
		}
		switch st.State {
		case "awake":
			seconds := idle
			if active {
				seconds = boatLeaseSeconds
			}
			err = b.call(ctx, "PATCH", "/"+id, map[string]any{"ttlSeconds": seconds}, nil)
			if !active || !errors.Is(err, link.ErrConflict) {
				return err
			}
		case "asleep":
			if !active {
				return nil
			}
			if !resumed {
				err = b.call(ctx, "POST", "/"+id+"/resume", map[string]any{"ttlSeconds": boatLeaseSeconds, "noEnv": true}, nil)
				if err != nil && !errors.Is(err, link.ErrConflict) {
					return err
				}
				resumed = true
			}
		case "starting", "sleeping":
			if !active {
				return nil
			}
		default:
			return link.ErrUnavailable
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// StopOperation is Boat's durable disk-save receipt. Keep the opaque ID;
// the provider's error can include private details, so never expose it.
type StopOperation struct {
	ID, Status string
	Forced     bool
}

// Stop requests only a normal, disk-saving stop. Boat returns the existing
// operation if a stop is already pending or the sandbox is already asleep.
func (b *Client) Stop(ctx context.Context, id, token string) (StopOperation, error) {
	if _, err := b.Inspect(ctx, id, token); err != nil {
		return StopOperation{}, err
	}
	var reply struct {
		ID              string
		Operation, Stop StopOperation
		Forced          bool
	}
	if err := b.call(ctx, "POST", "/"+id+"/stop", map[string]bool{"requireDiskRetention": true}, &reply); err != nil {
		return StopOperation{}, err
	}
	op := reply.Operation
	if op.ID == "" {
		op = reply.Stop
	}
	if reply.ID != id || op.ID == "" {
		return StopOperation{}, link.ErrUnavailable
	}
	op.Forced = op.Forced || reply.Forced
	return op, nil
}

// FreshResume deliberately does not use Maintain: normal wake can restore
// the old RAM, including the hung processes that prompted this restart.
func (b *Client) FreshResume(ctx context.Context, id, token string) (bool, error) {
	st, err := b.Inspect(ctx, id, token)
	if err != nil {
		return false, err
	}
	if st.State != "asleep" {
		return false, link.ErrConflict
	}
	var reply struct {
		ID           string
		FreshMachine bool
	}
	err = b.call(ctx, "POST", "/"+id+"/resume?include=freshMachine", map[string]any{"freshMachine": true, "noEnv": true, "ttlSeconds": IdleSeconds}, &reply)
	if err != nil {
		return false, err
	}
	if reply.ID != id {
		return false, link.ErrUnavailable
	}
	return reply.FreshMachine, nil
}
