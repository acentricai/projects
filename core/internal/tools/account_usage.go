package tools

import (
	"context"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/core/internal/workflows"
)

// The ledger sums only measurements. Keep null, measured zero and the
// number of unreported measurements distinct in both parts of the report.
type usageTotals struct {
	Runs              int64  `json:"runs"`
	Pending           int64  `json:"pending"`
	InputTokens       *int64 `json:"input_tokens"`
	CachedInputTokens *int64 `json:"cached_input_tokens"`
	CacheWriteTokens  *int64 `json:"cache_write_tokens"`
	OutputTokens      *int64 `json:"output_tokens"`
	Missing           struct {
		Input  int64 `json:"input_tokens"`
		Cached int64 `json:"cached_input_tokens"`
		Writes int64 `json:"cache_write_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"missing"`
}

type usageBreakdown struct {
	Account  id.Account `json:"account_id"`
	Agent    id.Agent   `json:"agent_id"`
	Provider string     `json:"provider"`
	Model    string     `json:"model"`
	usageTotals
}

type memberUsage struct {
	Totals    usageTotals      `json:"totals"`
	Breakdown []usageBreakdown `json:"breakdown"`
}

func (m Members) usage(ctx context.Context, who workflows.Who, call Call) (any, error) {
	name, rest, err := target(call.Args)
	if err != nil || len(rest) != 0 {
		return nil, errUsage
	}
	var out memberUsage
	err = m.DB.Read(ctx, func(tx *store.Tx) error {
		manager, err := who(tx)
		if err != nil {
			return err
		}
		// Unlike find, Primary accepts the Manager's own ID. Check project
		// membership in the same snapshot as the historical usage, even if archived.
		member, err := team.Primary(tx, manager.Project, id.Member(name))
		if err != nil {
			return err
		}
		total, shares, err := accounts.MemberUsage(tx, member.Member)
		if err != nil {
			return err
		}
		out.Totals = usageTotals(total)
		for _, s := range shares {
			out.Breakdown = append(out.Breakdown, usageBreakdown{Account: s.Account, Agent: s.Agent, Provider: s.Provider, Model: s.Model, usageTotals: usageTotals(s.Totals)})
		}
		return nil
	})
	return out, err
}
