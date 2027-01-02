package boat

import (
	"context"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

// A finite renewable deadline bounds billing if Core goes away. The
// configured idle interval starts on the last release, not at launch.
const boatLeaseSeconds = 120

type powerStatus struct {
	Stop      stopOperation
	State     string
	SleepAt   string
	ExpiresAt string
}

func (b *Client) inspect(ctx context.Context, id, token string) (powerStatus, error) {
	if !boatID.MatchString(id) || token == "" {
		return powerStatus{}, link.ErrInvalid
	}
	var reply struct {
		Sandbox struct {
			sandbox
			State, ArchiveAfter, DataExpiresAt, DataExpiredAt string
			Stop                                              stopOperation
		}
	}
	if err := b.call(ctx, "GET", "/"+id+"?include=dataExpiresAt", nil, &reply); err != nil {
		return powerStatus{}, err
	}
	box := reply.Sandbox
	if box.ID != id || box.Labels[ownershipLabel] != token {
		return powerStatus{}, link.ErrConflict
	}
	st := powerStatus{Stop: box.Stop, SleepAt: box.ArchiveAfter, ExpiresAt: box.DataExpiresAt}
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
		return powerStatus{}, link.ErrUnavailable
	}
	if box.DataExpiredAt != "" {
		st.State = "expired"
	}
	return st, nil
}

func (b *Client) State(ctx context.Context, r places.Ref) (places.State, error) {
	st, err := b.inspect(ctx, r.ID, r.Key)
	if errors.Is(err, link.ErrNotFound) {
		return places.Gone, nil
	}
	if err != nil {
		return "", placeError(err)
	}
	switch st.State {
	case "awake":
		return places.Awake, nil
	case "starting":
		return places.Starting, nil
	case "sleeping", "asleep":
		return places.Asleep, nil
	case "expired":
		return places.Gone, nil
	default:
		return "", problem.Unavailable
	}
}

func (b *Client) KeepAwake(ctx context.Context, r places.Ref, d time.Duration, wake bool) error {
	if d <= 0 {
		return problem.Invalid
	}
	seconds := int((d-1)/time.Second) + 1
	return placeError(b.maintain(ctx, r.ID, r.Key, wake, seconds))
}

// Only active use may resume a sandbox. A status read, an idle timer
// and a registration reconnect never do.
func (b *Client) maintain(ctx context.Context, id, token string, wake bool, seconds int) error {
	resumed := false
	for {
		st, err := b.inspect(ctx, id, token)
		if err != nil {
			return err
		}
		switch st.State {
		case "awake":
			err = b.call(ctx, "PATCH", "/"+id, map[string]any{"ttlSeconds": seconds}, nil)
			if !wake || !errors.Is(err, link.ErrConflict) {
				return err
			}
		case "asleep":
			if !wake {
				return nil
			}
			if !resumed {
				err = b.call(ctx, "POST", "/"+id+"/resume", map[string]any{"ttlSeconds": seconds, "noEnv": true}, nil)
				if err != nil && !errors.Is(err, link.ErrConflict) {
					return err
				}
				resumed = true
			}
		case "starting", "sleeping":
			if !wake {
				return nil
			}
		case "expired":
			return link.ErrNotFound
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

// stopOperation is Boat's durable disk-save receipt. Keep the opaque ID;
// the provider's error can include private details, so never expose it.
type stopOperation struct {
	ID, Status string
	Forced     bool
}

// stop requests only a normal, disk-saving stop. Boat returns the existing
// operation if a stop is already pending or the sandbox is already asleep.
func (b *Client) stop(ctx context.Context, id, token string) (stopOperation, error) {
	if _, err := b.inspect(ctx, id, token); err != nil {
		return stopOperation{}, err
	}
	var reply struct {
		ID              string
		Operation, Stop stopOperation
		Forced          bool
	}
	if err := b.call(ctx, "POST", "/"+id+"/stop", map[string]bool{"requireDiskRetention": true}, &reply); err != nil {
		return stopOperation{}, err
	}
	op := reply.Operation
	if op.ID == "" {
		op = reply.Stop
	}
	if reply.ID != id || op.ID == "" {
		return stopOperation{}, link.ErrUnavailable
	}
	op.Forced = op.Forced || reply.Forced
	return op, nil
}

// freshResume deliberately does not use maintain: normal wake can restore
// the old RAM, including the hung processes that prompted this restart.
func (b *Client) freshResume(ctx context.Context, id, token string) (bool, error) {
	st, err := b.inspect(ctx, id, token)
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
	err = b.call(ctx, "POST", "/"+id+"/resume?include=freshMachine", map[string]any{"freshMachine": true, "noEnv": true, "ttlSeconds": idleSeconds}, &reply)
	if err != nil {
		return false, err
	}
	if reply.ID != id {
		return false, link.ErrUnavailable
	}
	return reply.FreshMachine, nil
}
