package automations

import (
	"reflect"
	"slices"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/robfig/cron/v3"
)

// When describes one automatic source. The zero value is manual only.
// Relative timers are resolved once, on the Core clock, and stored as At.
type When struct {
	Webhook  string        `json:"webhook,omitempty"`
	At       time.Time     `json:"at,omitzero"`
	AfterMS  int64         `json:"after_ms,omitempty"`
	EveryMS  int64         `json:"every_ms,omitempty"`
	Cron     string        `json:"cron,omitempty"`
	Timezone string        `json:"timezone,omitempty"`
	Events   []events.Type `json:"events,omitempty"`
	MemberID id.Member     `json:"member_id,omitempty"`
}

func (w When) IsZero() bool          { return w.equal(When{}) }
func (w When) equal(other When) bool { return reflect.DeepEqual(w, other) }

const maxMS = int64((1<<63 - 1) / time.Millisecond)

var calendar = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

func (w When) calendarNext(now time.Time) (time.Time, error) {
	if !text(w.Cron, 256) || strings.Contains(w.Cron, "=") || !text(w.Timezone, 128) || w.Timezone == "Local" {
		return time.Time{}, ErrInvalid
	}
	location, err := time.LoadLocation(w.Timezone)
	if err != nil {
		return time.Time{}, ErrInvalid
	}
	expr, err := calendar.Parse(w.Cron)
	if err != nil {
		return time.Time{}, ErrInvalid
	}
	spec := expr.(*cron.SpecSchedule)
	spec.Location = location
	next := spec.Next(now).UTC()
	if next.IsZero() {
		return time.Time{}, ErrInvalid
	}
	return next, nil
}

// Coalesce missed occurrences without shifting an interval's original phase.
func (w When) advance(due, now time.Time) (time.Time, error) {
	switch {
	case w.EveryMS > 0:
		step := w.EveryMS - (now.UnixMilli()-due.UnixMilli())%w.EveryMS
		return now.Add(time.Duration(step) * time.Millisecond), nil
	case w.Cron != "":
		return w.calendarNext(now)
	default:
		return time.Time{}, nil
	}
}

// resolve validates a single source and computes its initial deadline. The
// caller keeps existing progress when the result equals the stored source.
func (w When) resolve(now time.Time, zone string, owner id.Member) (When, time.Time, error) {
	var next time.Time
	switch {
	case w.IsZero():
	case w.Webhook != "" && w.equal(When{Webhook: w.Webhook}):
		if w.Webhook != "github" && w.Webhook != "hmac" && w.Webhook != "bearer" {
			return When{}, next, ErrInvalid
		}
	case w.AfterMS > 0 && w.AfterMS <= maxMS && w.equal(When{AfterMS: w.AfterMS}):
		next = now.Add(time.Duration(w.AfterMS) * time.Millisecond)
		w = When{At: next}
	case !w.At.IsZero() && w.equal(When{At: w.At}):
		w.At = w.At.UTC().Add(time.Millisecond - 1).Truncate(time.Millisecond)
		if !w.At.After(now) || w.At.Year() > 9999 {
			return When{}, next, ErrInvalid
		}
		next = w.At
	case w.EveryMS >= 1000 && w.EveryMS <= maxMS && w.equal(When{EveryMS: w.EveryMS}):
		next = now.Add(time.Duration(w.EveryMS) * time.Millisecond)
	case w.Cron != "" && w.equal(When{Cron: w.Cron, Timezone: w.Timezone}):
		w.Cron = strings.Join(strings.Fields(w.Cron), " ")
		if w.Timezone == "" {
			w.Timezone = zone
		}
		if w.Timezone == "" {
			w.Timezone = "UTC"
		}
		var err error
		next, err = w.calendarNext(now)
		if err != nil {
			return When{}, next, err
		}
	case len(w.Events) > 0 && w.equal(When{Events: w.Events, MemberID: w.MemberID}):
		w.Events = slices.Clone(w.Events)
		slices.Sort(w.Events)
		w.Events = slices.Compact(w.Events)
		for _, kind := range w.Events {
			if !events.ValidType(kind) {
				return When{}, next, ErrInvalid
			}
		}
		if w.MemberID == "self" {
			w.MemberID = owner
		}
	default:
		return When{}, next, ErrInvalid
	}
	return w, next, nil
}
