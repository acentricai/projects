// Package contextusage normalizes optional native telemetry.
package contextusage

import (
	"encoding/json"

	"github.com/acentricai/projects/core/internal/provider"
)

// Snapshot accepts raw counters so a malformed measurement cannot fail a turn.
func Snapshot(basis provider.ContextBasis, used, window, threshold json.RawMessage) *provider.ContextUsage {
	var n, size, at *int64
	if json.Unmarshal(used, &n) != nil || n == nil || json.Unmarshal(window, &size) != nil || size == nil {
		return nil
	}
	c := provider.ContextUsage{Basis: basis, UsedTokens: *n, WindowTokens: *size}
	if json.Unmarshal(threshold, &at) == nil && at != nil && *at > 0 && *at <= *size {
		c.AutoCompactAt = at
	}
	if !Valid(c) {
		return nil
	}
	return &c
}

func Valid(c provider.ContextUsage) bool {
	switch c.Basis {
	case provider.ContextLastResponse, provider.ContextSessionReported, provider.ContextSessionEstimate:
	default:
		return false
	}
	return c.UsedTokens >= 0 && c.WindowTokens > 0 &&
		(c.AutoCompactAt == nil || *c.AutoCompactAt > 0 && *c.AutoCompactAt <= c.WindowTokens)
}
