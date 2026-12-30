package api

import (
	"time"

	"github.com/acentricai/projects/core/internal/id"
)

var accountRoutes = []Route{
	{Method: "GET", Path: "/v1/accounts", For: Browser, Response: AccountSettings{}},
	{Method: "POST", Path: "/v1/accounts", For: Operator, Key: true, Request: CreateAccount{}, Response: Account{}},
	{Method: "GET", Path: "/v1/accounts/{account}", For: Browser, Response: Account{}},
	{Method: "PATCH", Path: "/v1/accounts/{account}", For: Browser, Request: RenameAccount{}, Response: Account{}},
	{Method: "DELETE", Path: "/v1/accounts/{account}", For: Browser},
	{Method: "PUT", Path: "/v1/accounts/{account}/compaction", For: Browser, Request: SetCompaction{}, Response: Account{}},
	{Method: "POST", Path: "/v1/accounts/{account}/sign-out", For: Browser, Response: Account{}},
	{Method: "POST", Path: "/v1/account-logins", For: Browser, Request: AccountSignIn{}},
	{Method: "POST", Path: "/v1/account-logins/{login}", For: Browser, Request: AccountCode{}},
	{Method: "DELETE", Path: "/v1/account-logins/{login}", For: Browser},

	{Method: "GET", Path: "/v1/accounts/{account}/models", For: Browser, Response: []Model{}},
	{Method: "GET", Path: "/v1/accounts/{account}/models/{model}", For: Browser, Response: Model{}},
	{Method: "GET", Path: "/v1/projects/{project}/accounts", For: Browser, Response: []Account{}},
	{Method: "GET", Path: "/v1/projects/{project}/accounts/{account}/models", For: Browser, Response: []Model{}},
	{Method: "GET", Path: "/v1/projects/{project}/accounts/{account}/models/{model}", For: Browser, Response: Model{}},
	{Method: "POST", Path: "/v1/accounts/{account}/models/preview", For: Operator, Request: PreviewModels{}, Response: []Model{}},
	{Method: "POST", Path: "/v1/accounts/{account}/models/validate", For: Operator, Request: ValidateChoice{}, Response: Choice{}},
	{Method: "GET", Path: "/v1/accounts/{account}/limits", For: Browser, Response: Limits{}},
	{Method: "POST", Path: "/v1/accounts/{account}/limits/preview", For: Operator, Request: PreviewLimits{}, Response: Limits{}},
	{Method: "GET", Path: "/v1/accounts/{account}/usage", For: Operator, Response: Usage{}},
	{Method: "GET", Path: "/v1/accounts/{account}/sessions/{session}/usage", For: Operator, Response: Usage{}},
	{Method: "GET", Path: "/v1/members/{member}/usage", For: Operator, Response: MemberUsage{}},
}

// AccountSettings lists accounts oldest first, without contacting any provider.
// GET one account to check its current identity and plan.
type AccountSettings struct {
	Accounts []Account     `json:"accounts"`
	Login    *AccountLogin `json:"login,omitempty"` // Only for the client that started it.
}

type Account struct {
	ID         id.Account      `json:"id"`
	Name       string          `json:"name"`
	Provider   AccountProvider `json:"provider"`
	State      AccountState    `json:"state"`
	Email      string          `json:"email,omitempty"`
	Plan       string          `json:"plan,omitempty"`
	Workspace  string          `json:"workspace,omitempty"`
	Problem    string          `json:"problem,omitempty"`
	Compaction int64           `json:"compaction"` // See SetCompaction.
	Revision   int64           `json:"revision"`   // Changes with name or compaction, not observations.
}

type AccountProvider string

const (
	Codex       AccountProvider = "codex"
	Claude      AccountProvider = "claude"
	Antigravity AccountProvider = "antigravity"
)

type AccountState string

const (
	Connected        AccountState = "connected"
	SignedOut        AccountState = "signed_out"
	Unverified       AccountState = "unverified"
	IdentityMismatch AccountState = "identity_mismatch"
)

type CreateAccount struct {
	Provider AccountProvider `json:"provider"`
	Name     string          `json:"name"`
}

type RenameAccount struct {
	Revision int64  `json:"revision"`
	Name     string `json:"name"`
}

type SetCompaction struct {
	Revision int64 `json:"revision"`
	Tokens   int64 `json:"tokens"` // Codex threshold or Claude window (at least 100000). Zero restores default.
}

// AccountSignIn starts an attempt. Read GET /v1/accounts on account changes for progress.
type AccountSignIn struct {
	Provider AccountProvider `json:"provider"`
	Account  id.Account      `json:"account,omitempty"` // Reconnect a signed-out account instead of creating one.
	Flow     AccountFlow     `json:"flow,omitempty"`    // Defaults to device_code for Codex, code for the others.
}

type AccountFlow string

const (
	BrowserFlow AccountFlow = "browser"
	DeviceFlow  AccountFlow = "device_code"
	CodeFlow    AccountFlow = "code"
)

type AccountCode struct {
	Code string `json:"code"`
}

// AccountLogin disappears on success or cancellation. Only code flow takes input.
type AccountLogin struct {
	ID        string             `json:"id"`
	Provider  AccountProvider    `json:"provider"`
	Account   id.Account         `json:"account,omitempty"`
	Flow      AccountFlow        `json:"flow"`
	Status    AccountLoginStatus `json:"status"`
	URL       string             `json:"url,omitempty"`
	UserCode  string             `json:"user_code,omitempty"`
	ExpiresAt time.Time          `json:"expires_at,omitzero"`
	Problem   string             `json:"problem,omitempty"` // invalid_code (try again), expired, runtime_unavailable or sign_in_failed.
}

type AccountLoginStatus string

const (
	AccountStarting AccountLoginStatus = "starting"
	AccountWaiting  AccountLoginStatus = "waiting"
	AccountChecking AccountLoginStatus = "checking"
	AccountFailed   AccountLoginStatus = "failed"
)

// Model uses the concrete ID, not an alias. Under /projects/{project},
// accounts, models and settings are limited to what that project may use.
// If controls are unknown, GET the individual model to probe them.
type Model struct {
	ID                string    `json:"id"`
	Aliases           []string  `json:"aliases,omitempty"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	IsDefault         bool      `json:"is_default"`
	Reasoning         *[]string `json:"reasoning"` // null: unknown; []: no levels.
	DefaultReasoning  string    `json:"default_reasoning,omitempty"`
	RequiresReasoning bool      `json:"requires_reasoning"` // Must choose a level or Persistent.
	Persistent        *bool     `json:"persistent"`         // null: unknown.
}

type PreviewModels struct {
	Grants Grants `json:"grants"`
}

type ValidateChoice struct {
	Grants Grants `json:"grants"`
	Choice Choice `json:"choice"`
}

type PreviewLimits struct {
	Grants Grants `json:"grants"`
	Model  string `json:"model,omitempty"` // Empty for every selectable granted model.
}

// Limits is a point-in-time observation. An absent control is unknown.
// A full window alone says nothing about other pools or paid overage.
type Limits struct {
	Account              id.Account    `json:"account"`
	Provider             string        `json:"provider"`
	Plan                 string        `json:"plan,omitempty"`
	CheckedAt            time.Time     `json:"checked_at"`
	Unavailable          string        `json:"unavailable,omitempty"`
	OrdinaryUsageAllowed *bool         `json:"ordinary_usage_allowed,omitempty"`
	ExtraUsageEnabled    *bool         `json:"extra_usage_enabled,omitempty"`
	ZeroSpendCap         bool          `json:"zero_spend_cap,omitempty"`
	Pools                []LimitPool   `json:"pools,omitempty"`
	Windows              []LimitWindow `json:"windows"`
}

// Keep spending controls attached to their pool, even without a measured window.
type LimitPool struct {
	ID                  string         `json:"id"`
	Name                string         `json:"name,omitempty"`
	SpendControlReached *bool          `json:"spend_control_reached,omitempty"`
	ReachedType         string         `json:"reached_type,omitempty"`
	Credits             *CreditBalance `json:"credits,omitempty"`
	IndividualLimit     *SpendLimit    `json:"individual_limit,omitempty"`
}

type CreditBalance struct {
	HasCredits bool   `json:"has_credits"`
	Unlimited  bool   `json:"unlimited"`
	Balance    string `json:"balance,omitempty"`
}

type SpendLimit struct {
	Unit             string    `json:"unit"`
	Used             string    `json:"used"`
	Limit            string    `json:"limit"`
	RemainingPercent *float64  `json:"remaining_percent,omitempty"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
}

type LimitWindow struct {
	ID               string    `json:"id"`
	Kind             string    `json:"kind"`
	Label            string    `json:"label"`
	Group            string    `json:"group,omitempty"`
	PoolID           string    `json:"pool_id,omitempty"`
	ModelPrefixes    []string  `json:"model_prefixes,omitempty"`
	Models           []string  `json:"models,omitempty"`
	WindowMinutes    int       `json:"window_minutes,omitempty"`
	UsedPercent      float64   `json:"used_percent"`
	RemainingPercent float64   `json:"remaining_percent"`
	Exhausted        bool      `json:"exhausted"`
	ResetsAt         time.Time `json:"resets_at,omitzero"`
	NeedsRefresh     bool      `json:"needs_refresh,omitempty"`
}

// Usage counts settled turns separately from pending ones. Null means no
// measurement. Each missing count refers only to settled turns.
type Usage struct {
	Runs              int64        `json:"runs"`
	Pending           int64        `json:"pending"`
	InputTokens       *int64       `json:"input_tokens"`
	CachedInputTokens *int64       `json:"cached_input_tokens"`
	CacheWriteTokens  *int64       `json:"cache_write_tokens"`
	OutputTokens      *int64       `json:"output_tokens"`
	Missing           MissingUsage `json:"missing"`
}

type MissingUsage struct {
	Input  int64 `json:"input"`
	Cached int64 `json:"cached"`
	Writes int64 `json:"writes"`
	Output int64 `json:"output"`
}

type MemberUsage struct {
	Total  Usage        `json:"total"`
	Shares []UsageShare `json:"shares"`
}

type UsageShare struct {
	Account  id.Account `json:"account"`
	Agent    id.Agent   `json:"agent"`
	Provider string     `json:"provider"`
	Model    string     `json:"model"`
	Usage    Usage      `json:"usage"`
}
