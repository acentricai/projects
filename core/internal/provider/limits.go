package provider

import (
	"context"
	"strings"
	"time"
)

// LimitError is an explicit refusal of this attempt. It does not establish
// an account-wide block. Check ErrSessionLost independently before recovery.
// Zero ResetsAt means the runtime did not identify a reset for the refusal.
type LimitError struct {
	Kind     LimitReason
	WindowID string
	ResetsAt time.Time
}

type LimitReason string

const (
	UsageLimit        LimitReason = "usage"
	RateLimit         LimitReason = "rate"
	SpendLimitReached LimitReason = "spend"
)

func (e *LimitError) Error() string { return "provider refused the request due to a limit" }

// LimitReader reports subscription allowances for one connected account.
// Reading limits never submits a model prompt.
type LimitReader interface {
	Limits(context.Context) (Limits, error)
}

// Limits is a caller-owned snapshot. CheckedAt is the observation time, which
// is independent of the reset time. An unavailable snapshot is not an empty allowance.
type Limits struct {
	Provider    string           `json:"provider"`
	AccountID   string           `json:"accountId"`
	Plan        string           `json:"plan,omitempty"`
	CheckedAt   time.Time        `json:"checkedAt"`
	Windows     []LimitWindow    `json:"windows"`
	Unavailable LimitUnavailable `json:"unavailable,omitempty"`
	// Access gates are explicit provider evidence. Nil means unknown.
	OrdinaryUsageAllowed *bool       `json:"ordinaryUsageAllowed,omitempty"`
	ExtraUsageEnabled    *bool       `json:"extraUsageEnabled,omitempty"`
	Pools                []LimitPool `json:"pools,omitempty"`
	// ZeroSpendCap indicates an explicit zero monthly cap on extra usage.
	ZeroSpendCap bool `json:"zeroSpendCap,omitempty"`
}

// LimitPool preserves account controls even for a pool with no measured windows.
type LimitPool struct {
	ID                  string         `json:"id"`
	Name                string         `json:"name,omitempty"`
	SpendControlReached *bool          `json:"spendControlReached,omitempty"`
	ReachedType         string         `json:"reachedType,omitempty"`
	Credits             *CreditBalance `json:"credits,omitempty"`
	IndividualLimit     *SpendLimit    `json:"individualLimit,omitempty"`
}

type CreditBalance struct {
	HasCredits bool   `json:"hasCredits"`
	Unlimited  bool   `json:"unlimited"`
	Balance    string `json:"balance,omitempty"`
}

// SpendLimit retains native decimal strings. An unlimited cap has no percentage.
type SpendLimit struct {
	Unit             string    `json:"unit"`
	Used             string    `json:"used"`
	Limit            string    `json:"limit"`
	RemainingPercent *float64  `json:"remainingPercent,omitempty"`
	ResetsAt         time.Time `json:"resetsAt,omitzero"`
}

type LimitUnavailable string

const (
	LimitsUnsupported LimitUnavailable = "unsupported"
	LimitsNotReported LimitUnavailable = "not_reported"
)

type LimitKind string

const (
	LimitSession LimitKind = "session"
	LimitWeekly  LimitKind = "weekly"
	LimitMonthly LimitKind = "monthly"
	LimitOther   LimitKind = "other"
)

// LimitWindow describes one independently metered allowance. Group identifies
// a model family or pool when supplied. Zero ResetsAt or WindowMinutes means
// unknown. UsedPercent is in [0,100], including fractional percentages.
type LimitWindow struct {
	// ModelPrefixes narrows a window to known model ID families when the
	// adapter can identify them. A missing list means no prefix filter.
	ModelPrefixes []string  `json:"modelPrefixes,omitempty"`
	PoolID        string    `json:"poolId,omitempty"`
	ID            string    `json:"id"`
	Kind          LimitKind `json:"kind"`
	Label         string    `json:"label"`
	Group         string    `json:"group,omitempty"`
	UsedPercent   float64   `json:"usedPercent"`
	WindowMinutes int       `json:"windowMinutes,omitempty"`
	ResetsAt      time.Time `json:"resetsAt,omitzero"`
}

func (w LimitWindow) RemainingPercent() float64 { return 100 - w.UsedPercent }

// Exhausted reports a fully used window whose known reset has not passed.
// It says nothing about other pools or whether paid overage is available.
func (w LimitWindow) Exhausted(at time.Time) bool {
	return w.UsedPercent >= 100 && (w.ResetsAt.IsZero() || at.Before(w.ResetsAt))
}

// ForModel selects windows matching a model ID plus those without a known
// prefix filter. Check Windows directly for aliases and new model families.
// A result with no matches does not establish that usage is unlimited.
func (l Limits) ForModel(model string) []LimitWindow {
	model = strings.ToLower(model)
	out := make([]LimitWindow, 0, len(l.Windows))
	for _, w := range l.Windows {
		if len(w.ModelPrefixes) == 0 {
			out = append(out, w)
			continue
		}
		for _, prefix := range w.ModelPrefixes {
			if strings.HasPrefix(model, prefix) {
				out = append(out, w)
				break
			}
		}
	}
	return out
}
