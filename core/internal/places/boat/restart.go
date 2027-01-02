package boat

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/places"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/internal/link"
)

type restart struct {
	Step, Stop  string
	After       int64
	Unconfirmed bool
}

func (s restart) encode() string {
	data, _ := json.Marshal(s)
	return string(data)
}

// Checkpoint the old operation ID before submitting. If Core loses the
// reply, the new ID identifies that stop, even if it has already failed.
// Once ready to resume, never go back to stop.
func (b *Client) Restart(ctx context.Context, r places.Ref, step string) (string, error) {
	s := restart{Step: "inspect"}
	if step != "" && json.Unmarshal([]byte(step), &s) != nil {
		return step, problem.Invalid
	}
	retry := func(err error) (string, error) {
		if (s.Step == "inspect" || s.Step == "stop") && (errors.Is(err, link.ErrNotFound) || errors.Is(err, link.ErrDenied) || errors.Is(err, link.ErrConflict)) {
			return "", problem.Conflict
		}
		return s.encode(), placeError(err)
	}
	st, err := b.inspect(ctx, r.ID, r.Key)
	if err != nil {
		return retry(err)
	}
	op := st.Stop
	switch s.Step {
	case "inspect":
		s.Stop = op.ID
		s.Step = "stop"
		if op.ID != "" && (op.Status == "pending" || op.Status == "failing" || st.State == "asleep" && op.Status == "completed") {
			s.Step = "wait"
		}
	case "stop":
		if op.ID == s.Stop || op.ID == "" {
			fault.Point("places/restart/before-stop")
			op, err = b.stop(ctx, r.ID, r.Key)
			fault.Point("places/restart/after-stop")
			if err != nil {
				return retry(err)
			}
		}
		s.Step, s.Stop = "wait", op.ID
	case "wait":
		if op.ID == "" {
			return retry(link.ErrUnavailable)
		}
		if op.ID != s.Stop || op.Forced || op.Status == "failed" || op.Status == "superseded" {
			return "", problem.Conflict
		}
		if op.Status == "completed" && st.State == "asleep" {
			s.Step = "resume"
		}
	case "resume":
		if st.State == "awake" {
			return "", problem.Unavailable
		}
		if st.State == "asleep" {
			fault.Point("places/restart/before-resume")
			fresh, err := b.freshResume(ctx, r.ID, r.Key)
			fault.Point("places/restart/after-resume")
			if err != nil {
				return retry(err)
			}
			// Resume is asynchronous. A stale archived view is not a reason to
			// submit it again on the next poll (or Core restart).
			s.Step, s.Unconfirmed, s.After = "verify", !fresh, time.Now().Add(2*time.Minute).UnixMilli()
		}
	case "verify":
		if st.State == "awake" {
			if s.Unconfirmed {
				return "", problem.Unavailable
			}
			return "", nil
		}
		if st.State == "asleep" && time.Now().UnixMilli() >= s.After {
			s.Step = "resume"
		}
	default:
		return step, problem.Invalid
	}
	return s.encode(), nil
}
