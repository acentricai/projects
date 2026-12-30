package codex

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/limits"
)

type quota struct {
	LimitID, LimitName, PlanType string
	Primary, Secondary           *window
	SpendControlReached          *bool
	RateLimitReachedType         string
	Credits                      *provider.CreditBalance
	IndividualLimit              *struct {
		Limit, Unit, Used string
		RemainingPercent  *float64
		ResetsAt          int64
	}
}
type window struct {
	UsedPercent        *float64
	WindowDurationMins int
	ResetsAt           int64
}
type quotas struct {
	AccountID            string
	OrdinaryUsageAllowed *bool
	RateLimits           *quota
	RateLimitsByLimitID  map[string]*quota
}

// Limits reads the runtime's authenticated, multi-bucket snapshot without inference.
func (p *Provider) Limits(ctx context.Context) (provider.Limits, error) {
	return lifecycle.Limits(ctx, p.runtime, func(ctx context.Context) (out provider.Limits, err error) {
		s, err := p.checkout(ctx, "")
		if err != nil {
			return provider.Limits{}, err
		}
		defer p.checkin("", s, &err)
		return p.readLimits(ctx, s.srv)
	})
}

func (p *Provider) readLimits(ctx context.Context, s *server) (provider.Limits, error) {
	a, workspace, err := p.readIdentity(ctx, s)
	if err != nil {
		return provider.Limits{}, err
	}
	var r quotas
	if err := s.call(ctx, "account/rateLimits/read", obj{}, &r); err != nil {
		if errors.Is(err, provider.ErrUnsupported) {
			snapshot := limits.Snapshot(a)
			snapshot.Unavailable = provider.LimitsUnsupported
			return snapshot, nil
		}
		return provider.Limits{}, err
	}
	if workspace != "" && r.AccountID != "" && workspace != r.AccountID {
		return provider.Limits{}, provider.ErrLogin
	}
	return r.snapshot(a), nil
}

func resetTime(v int64) time.Time {
	if v <= 0 || v > 253402300799 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

func (r quotas) snapshot(a provider.Account) provider.Limits {
	out := limits.Snapshot(a)
	out.OrdinaryUsageAllowed = r.OrdinaryUsageAllowed
	// The single-bucket field mirrors the default entry on modern servers.
	buckets := r.RateLimitsByLimitID
	if len(buckets) == 0 && r.RateLimits != nil {
		buckets = map[string]*quota{cmp.Or(r.RateLimits.LimitID, "codex"): r.RateLimits}
	}
	for _, key := range slices.Sorted(maps.Keys(buckets)) {
		q := buckets[key]
		if q == nil {
			continue
		}
		out.Plan = cmp.Or(out.Plan, q.PlanType)
		pool := provider.LimitPool{ID: key, Name: cmp.Or(q.LimitName, key), SpendControlReached: q.SpendControlReached, ReachedType: q.RateLimitReachedType, Credits: q.Credits}
		if v := q.IndividualLimit; v != nil {
			pool.IndividualLimit = &provider.SpendLimit{Unit: cmp.Or(v.Unit, "credit"), Used: v.Used, Limit: v.Limit, ResetsAt: resetTime(v.ResetsAt)}
			if v.Limit != "unlimited" && v.RemainingPercent != nil {
				pool.IndividualLimit.RemainingPercent = new(limits.Percent(*v.RemainingPercent))
			}
		}
		out.Pools = append(out.Pools, pool)
		for i, w := range []*window{q.Primary, q.Secondary} {
			if w == nil || w.UsedPercent == nil {
				continue
			}
			slot := []string{"primary", "secondary"}[i]
			v := provider.LimitWindow{PoolID: key, ID: key + ":" + slot, Group: pool.Name, Label: []string{"Primary", "Secondary"}[i], Kind: provider.LimitOther, UsedPercent: limits.Percent(*w.UsedPercent), WindowMinutes: max(0, w.WindowDurationMins)}
			switch {
			case v.WindowMinutes == limits.SessionMinutes:
				v.Kind, v.Label = provider.LimitSession, "Session"
			case v.WindowMinutes == limits.WeekMinutes:
				v.Kind, v.Label = provider.LimitWeekly, "Weekly"
			case v.WindowMinutes >= 30*24*60:
				v.Kind, v.Label = provider.LimitMonthly, "Monthly"
			}
			v.ResetsAt = resetTime(w.ResetsAt)
			out.Windows = append(out.Windows, v)
		}
	}
	if len(out.Windows) == 0 {
		out.Unavailable = provider.LimitsNotReported
	}
	return out
}
