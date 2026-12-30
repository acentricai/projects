# provider

Step 2, in parallel with `host-link`, `commands` and `loop`. The rules in [README](README.md) apply.

## Goal

Core can run and recover conversations with Claude through its own internal packages, lend them safely to `loop`, and account for usage exactly once.

## Paths

- `core/internal/provider/`
- except `core/internal/provider/codex/`
- except `core/internal/provider/antigravity/`
- `core/internal/accounts/`
- `core/api/accounts.go`
- `core/internal/api/accounts*.go`

## Contracts

```go
// core/internal/accounts
type Owner struct{ Project id.Project; Member id.Member; Agent id.Agent }

func (s *Service) WithSelection(ctx context.Context, o Owner, c Choice, g Grants,
    use func(context.Context, Sessions) error) error
func (s *Service) WithRecovery(ctx context.Context, account id.Account, session string,
    use func(context.Context, Repair) error) error

func BeginUsage(tx *store.Tx, o Owner, op Operation) error           // with the turn's first record
func FinishUsage(tx *store.Tx, op Operation, u *provider.Usage) error // with its settlement

type Sessions interface { // create, open, run, steer, hand off, inspect, adopt, roll back
    Create(context.Context, provider.SessionConfig) (provider.Session, error)
    Open(context.Context, string) (provider.Session, error)
}
type Repair interface { // cannot run a model or call a tool
    Config(context.Context) (provider.SessionConfig, error)
    Status(context.Context) (provider.SessionStatus, error)
    InspectRecovery(context.Context) (provider.RecoveryReport, error)
    Adopt(context.Context, provider.Adoption) (provider.Result, error)
    Rollback(context.Context) error
}
```

- The lease covers planning, the run, its callbacks and the final settlement, **also after cancellation**. A verified commit found at that point wins.
- `WithRecovery` works even if the grant has been removed since. It never starts new inference.
- One shared runtime per account, as in `accounts/provider.go`. Retiring it waits for its users.
- Usage is written in the turn's own transactions instead of by a wrapper around sessions. Move the tests of `usage/session.go` first, then remove the wrapper. A row that is still pending when the session is next opened is settled from the checkpoint before new work.

## Carry over

| From | Notes |
|---|---|
| `ps:internal/{auth,catalog,checkpoint,cliprobe,contextusage,lifecycle,limits,media,plan,recovery,session,steering,turn,worker}` | Nearly as is. Remove manual compaction and the reading of old checkpoints, not automatic compaction. |
| `ps:claude/` including `host.mjs`, `models.mjs`, `package.json` and the lock file | Go tools report the scripts as unused. They are needed. |
| `ps:internal/testkit` | The contract suite each adapter must pass. Codex and Antigravity will use it in step 3. |
| `accounts/{provider,models,store}.go` | `account.json` becomes a table. Profile directories stay files. Drop the speed setting. |
| `usage/` | See above |

For now an account can be registered from an existing profile directory. Sign-in, limits and the full model list come in step 3.

The contract in `core/internal/provider` holds only what Core calls. The adapters also need today's `provider.Request` and the entry points that take one. Keep those in `provider/internal`.

**Versions.** They are pinned in `provider/versions.go`. [provider-versions.md](../provider-versions.md) explains the choice and lists the exact code changes and tests for this version.

- **A new version of a provider program must never lock out existing profiles or sessions.** The contract suite tests this for every adapter: create a session with one version, open and continue it with another. The Codex adapter needs a one-line fix, because it hashes the version into its profile policy.
- Every run asks for standard speed and checks it where the provider has a control for it. No setting for it exists.
- A test compares `claude/package.json` with `versions.go`.
- Claude's `TestSteer/tool` fails about one time in ten, with old and new versions, because a steer sometimes lands one inference late. That is documented behavior. Accept both traces, and still require that the steer is delivered exactly once.

## Inventory

AC-12 to 13, AC-24 to 27, SDK-01 to 10, SDK-12.

## Tests to carry over

All tests of the packages above except those for dropped entry points. `TestProviderSharing`, `TestProviderFailure`, `TestProviderShutdown`, `TestModelGrants`, `TestModelSettings`, `TestModelNativeValidation`, and all of `usage/ledger_test.go`.

## Done

- The contract suite passes for Claude against its scripted program, including a stop at each step of publishing a checkpoint.
- Leases: two agents share one account, one is cancelled, the other continues. Retiring an account waits for a settlement in progress.
- A revoked grant does not prevent `WithRecovery` from settling a turn. `Repair` has no way to run a model.
- Usage is counted once when the reply is lost and once when a completion is adopted.
- A live test with a real Claude account exists behind a build tag. It runs only when the Manager provides an account.
