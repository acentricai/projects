package tools

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/store"
)

// Keep CLI output separate from owner views, which include identity,
// compaction policy and private billing controls.
type projectAccount struct {
	ID       id.Account `json:"id"`
	Name     string     `json:"name"`
	Provider string     `json:"provider"`
	State    string     `json:"state"`
}

func projectAccounts(tx *store.Tx, ac *accounts.Service, g accounts.Grants) ([]projectAccount, error) {
	rows, err := accounts.List(tx)
	if err != nil {
		return nil, err
	}
	out := []projectAccount{}
	for _, a := range rows {
		if len(g[a.ID]) > 0 {
			out = append(out, projectAccount{a.ID, a.Name, a.Provider, ac.Observation(a.ID).State})
		}
	}
	return out, nil
}

type accountChoice struct {
	Account   id.Account         `json:"account"`
	Model     string             `json:"model"`
	Reasoning provider.Reasoning `json:"reasoning,omitempty"`
	Provider  string             `json:"provider"`
}

type accountCurrent struct {
	accountChoice
	ActiveChoice *accountChoice `json:"active_choice,omitempty"`
}

func accountReasoning(c accounts.Choice) provider.Reasoning {
	if c.Persistent {
		return "persistent"
	}
	return c.Reasoning
}

func currentAccount(tx *store.Tx, c accounts.Choice, status loop.Status) (accountCurrent, error) {
	view := func(choice accounts.Choice) (accountChoice, error) {
		a, err := accounts.Get(tx, choice.Account)
		return accountChoice{choice.Account, choice.Model, accountReasoning(choice), a.Provider}, err
	}
	current, err := view(c)
	if err != nil {
		return accountCurrent{}, err
	}
	out := accountCurrent{accountChoice: current}
	if status.Run != "" && status.Choice != c {
		active, err := view(status.Choice)
		if err != nil {
			return accountCurrent{}, err
		}
		out.ActiveChoice = &active
	}
	return out, nil
}

type accountModel struct {
	ID               string                `json:"id"`
	Name             string                `json:"name"`
	Description      string                `json:"description,omitempty"`
	Reasoning        *[]provider.Reasoning `json:"reasoning"` // nil is unknown, not an empty set.
	DefaultReasoning provider.Reasoning    `json:"default_reasoning,omitempty"`
}

func accountModels(rows []accounts.Model) []accountModel {
	out := make([]accountModel, 0, len(rows))
	for _, m := range rows {
		levels := m.Reasoning
		if m.Persistent != nil && *m.Persistent {
			levels = append(slices.Clone(levels), "persistent")
		}
		row := accountModel{ID: m.ID, Name: m.Name, Description: m.Description, DefaultReasoning: accountReasoning(m.Initial(""))}
		if levels != nil {
			row.Reasoning = &levels
		}
		out = append(out, row)
	}
	return out
}

type accountLimits struct {
	Account     id.Account                `json:"account"`
	Provider    string                    `json:"provider"`
	CheckedAt   time.Time                 `json:"checked_at"`
	Unavailable provider.LimitUnavailable `json:"unavailable,omitempty"`
	Limits      []accountLimit            `json:"limits"`
}

type accountLimit struct {
	Name             string    `json:"name"`
	Models           []string  `json:"models,omitempty"`
	RemainingPercent float64   `json:"remaining_percent"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
	NeedsRefresh     bool      `json:"needs_refresh,omitempty"`
}

func limitView(report accounts.Limits) accountLimits {
	out := accountLimits{
		Account: report.Account, Provider: report.Provider, CheckedAt: report.CheckedAt,
		Unavailable: report.Unavailable, Limits: make([]accountLimit, 0, len(report.Windows)),
	}
	for _, w := range report.Windows {
		out.Limits = append(out.Limits, accountLimit{
			Name: limitName(w), Models: w.Models, RemainingPercent: w.RemainingPercent,
			ResetsAt: w.ResetsAt, NeedsRefresh: w.NeedsRefresh,
		})
	}
	return out
}

func limitName(w accounts.LimitWindow) string {
	group := cmp.Or(w.Group, w.PoolID)
	if group == "" {
		return w.Label
	}
	// Claude uses the family as its weekly label. Other providers
	// include the group in the label or have separate pool names.
	label := w.Label
	switch w.Kind {
	case provider.LimitSession:
		label = "Session"
	case provider.LimitWeekly:
		label = "Weekly"
	case provider.LimitMonthly:
		label = "Monthly"
	default:
		if strings.HasPrefix(label, group) {
			return label
		}
		if w.WindowMinutes > 0 {
			label = fmt.Sprintf("%s (%d min)", label, w.WindowMinutes)
		}
	}
	return label + " · " + group
}
