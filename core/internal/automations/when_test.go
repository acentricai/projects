package automations

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestAutomationCalendarValidation(t *testing.T) {
	now := time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)
	for _, w := range []When{
		{EveryMS: 1}, {AfterMS: -1}, {EveryMS: maxMS + 1}, {At: now}, {AfterMS: 2, EveryMS: 1000},
		{Events: []events.Type{"invalid"}}, {Events: []events.Type{events.MessageSent}, AfterMS: 100}, {MemberID: "self"}, {Timezone: "UTC"},
		{Cron: "* * * * *", Timezone: "Local"}, {Cron: "* * * * *", Timezone: "Invalid/Zone"},
		{Cron: "@hourly"}, {Cron: "TZ=UTC"}, {Cron: "0 0 31 2 *"}, {Cron: "0 0 * * * *"},
	} {
		_, _, err := w.resolve(now, "", "")
		if !errors.Is(err, ErrInvalid) {
			t.Fatalf("%+v: %v", w, err)
		}
	}
	w, next, err := (When{Cron: "30 2 * * *"}).resolve(now, "America/New_York", "")
	must(t, err)
	if w.Timezone != "America/New_York" || next != time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC) {
		t.Fatal("spring gap", next)
	}
	fall := When{Cron: "30 1 * * *", Timezone: "America/New_York"}
	a, err := fall.calendarNext(time.Date(2026, 11, 1, 5, 0, 0, 0, time.UTC))
	must(t, err)
	b, err := fall.calendarNext(a)
	must(t, err)
	if a.Hour() != 5 || b.Sub(a) != time.Hour {
		t.Fatal("repeated time", a, b)
	}
}

func TestDeadlineAndPhase(t *testing.T) {
	now := time.Date(2026, 3, 8, 6, 0, 0, 0, time.UTC)
	for _, w := range []When{{At: now.Add(time.Nanosecond)}, {AfterMS: 1}} {
		got, due, err := w.resolve(now, "", "")
		must(t, err)
		if !got.equal(When{At: now.Add(time.Millisecond)}) || due != got.At {
			t.Fatal(got, due)
		}
	}
	due, err := (When{EveryMS: 2000}).advance(now, now.Add(10500*time.Millisecond))
	must(t, err)
	if due != now.Add(12*time.Second) {
		t.Fatal(due)
	}
}

func TestActions(t *testing.T) {
	for _, a := range []Action{{}, {Wake: "x", TimeoutMS: 1}, {Bash: "x", Path: "~/job"}, {Wake: strings.Repeat("x", 256<<10+1)}, {Bash: strings.Repeat("x", 96<<10+1)}, {Path: "~"}, {Path: "name"}, {Path: "/tmp/job\x00"}} {
		if a.normalize() {
			t.Errorf("accepted invalid %s action", a.kind())
		}
	}
	for _, a := range []Action{{Bash: strings.Repeat("x", 96<<10)}, {Path: "~/job"}} {
		if !a.normalize() || a.TimeoutMS != 1800000 {
			t.Errorf("wrong %s timeout", a.kind())
		}
	}
}
