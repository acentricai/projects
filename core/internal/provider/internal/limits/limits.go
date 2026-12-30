// Package limits contains common normalization for subscription probes.
package limits

import (
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
)

const (
	SessionMinutes = 5 * 60
	WeekMinutes    = 7 * 24 * 60
)

func Snapshot(a provider.Account) provider.Limits {
	return provider.Limits{Provider: a.Provider, Plan: a.Plan, AccountID: a.ID, CheckedAt: time.Now().UTC(), Windows: []provider.LimitWindow{}}
}

func Percent(value float64) float64 { return max(0, min(value, 100)) }

// Untouched buckets can use the Unix epoch for an unstarted window.
func Reset(value string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, value)
	if err != nil || !t.After(time.Unix(0, 0)) {
		return time.Time{}
	}
	return t.UTC()
}

// Clone isolates each caller from other waiters on the same native read.
func Clone(l provider.Limits) provider.Limits {
	l.OrdinaryUsageAllowed = copyPtr(l.OrdinaryUsageAllowed)
	l.ExtraUsageEnabled = copyPtr(l.ExtraUsageEnabled)
	l.Windows = slices.Clone(l.Windows)
	for i, w := range l.Windows {
		l.Windows[i].ModelPrefixes = slices.Clone(w.ModelPrefixes)
	}
	l.Pools = slices.Clone(l.Pools)
	for i := range l.Pools {
		p := &l.Pools[i]
		p.SpendControlReached = copyPtr(p.SpendControlReached)
		p.Credits = copyPtr(p.Credits)
		if p.IndividualLimit != nil {
			p.IndividualLimit = copyPtr(p.IndividualLimit)
			p.IndividualLimit.RemainingPercent = copyPtr(p.IndividualLimit.RemainingPercent)
		}
	}
	return l
}

func copyPtr[T any](v *T) *T {
	if v == nil {
		return nil
	}
	return new(*v)
}
