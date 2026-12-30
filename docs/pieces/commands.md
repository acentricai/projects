# commands

Step 2, in parallel with `host-link`, `provider` and `loop`. The rules in [README](README.md) apply.

## Goal

A command runs **at most once**, whatever crashes, and its result is delivered once with an honest outcome.

## Paths

- `core/internal/commands/`
- `core/internal/machines/`
- `core/api/commands.go`
- `core/api/machines.go`
- `core/internal/api/commands*.go`
- `core/internal/api/machines*.go`

Only what this piece needs of `machines`. The `machines` piece takes it over in step 3.

## Contracts

```go
// core/internal/commands
type Spec struct {
    Key     string // agent, turn and tool call; firing; setup attempt; startup; or the owner's request key
    Kind    Kind   // AgentBash, Automation, Setup, Startup, Owner
    Machine id.Machine
    Agent   id.Agent // AgentBash and Automation only

    // Either a script for bash, or a program with literal arguments.
    Script  string
    Program string
    Args    []string

    Cwd     string
    Env     map[string]string // from the caller
    Stdin   []byte
    Timeout time.Duration // zero is no limit
}

func (s *Service) Start(ctx context.Context, spec Spec, claim func(*store.Tx) error) (Status, error)
func (s *Service) Wait(ctx context.Context, id id.Command, d time.Duration) (Status, error) // giving up is not a stop
func (s *Service) Stop(ctx context.Context, id id.Command) error
func (s *Service) Caller(tx *store.Tx, invocation string) (id.Machine, id.Agent, error)
func (s *Service) Run(ctx context.Context, h Handlers) error // observe, deliver, expire

type Handlers struct {
    Environment func(context.Context, id.Machine) (map[string]string, error)
    // For a command of an agent, in the transaction that creates it and in the one
    // that saves its result. An error rolls back. Return nil if the agent is gone.
    Activity func(*store.Tx, Status) error
    // Stores the notice and acknowledges the command in one transaction.
    Deliver func(tx *store.Tx, st Status, n Notice) error
}

// core/internal/machines, for now only attached Machines
func (s *Service) Acquire(ctx context.Context, m id.Machine) (Lease, error)
func (s *Service) Attach(tx *store.Tx, host id.Host) (id.Machine, error)
func (s *Service) Remove(tx *store.Tx, m id.Machine) error
```

**What a `Spec` means:**

- **Kinds.** `Owner` is a command from an operator route. It has no agent, so it has no identity for `tools` and gives no notice. The same holds for `Setup` and `Startup`. `Automation` has the identity of its agent, but gives no notice, because the firing takes the result.
- **Same request.** The digest covers everything the caller chose: kind, Machine, agent, script or program and arguments, `Cwd`, `Env`, `Stdin` and `Timeout`. It does not cover how long the caller waits, nor what `Handlers.Environment` adds. `Setup` compares only kind and Machine, because the script may change with a new Core while an attempt runs.
- **Stored.** The row holds the digest, never the script, program, arguments, environment or stdin.
- **Environment.** What Core adds wins over `Env`, and the command's own identity wins over both, so no caller can pose as another command.
- **A path is never shell source.** An automation that runs a file passes the path in `Env` to a fixed script. A startup command runs `/bin/bash` with the arguments `--` and the path.

**The order inside `Start` is the point of this piece:**

1. Look up the key. The same request returns the saved command. A different one is refused.
2. Outside the database: acquire the Machine and fetch the environment.
3. In one transaction: look up the key again, check that the Machine, its generation and the caller are still valid, run `claim`, store the row as `dispatching` with a fresh Host command ID, and record the lease.
4. Send once. Only the call that inserted the row may send.
5. From here on, and after any restart, only observe by Host command ID.

No row means the command never started. `lost` is reported only when the Host is online and does not know the ID. Being disconnected proves nothing.

## Carry over

`commands/{service,reconcile,store,tool}.go` and `bash/{tool,result}.go` with their logic nearly as is. JSON files become a table. `commands/events.go` is replaced by writing to `events` in the same transaction. Use `show/collect.go` for images. Look for images only in marked results, not whenever any file is listed (VM-50).

## Inventory

RUN-08 to 09, VM-30 to 39, VM-42 to 50, HTTP-17.

## Tests to carry over

All of `commands/*_test.go`, `bash/*_test.go` and `show/*_test.go`; `TestCommandExecution`, `TestCommandLostReply`, `TestCommandOfflineStop`, `TestBash`, `TestBashSteering`, `TestBashCrashWhileWaiting`, `TestShow`.

## Done

Tests use the fake Machine from `link/linktest`, which counts executions. Core is stopped at each named point and reopened:

| Stopped | Executions | Result |
|---|---|---|
| Before the transaction in step 3 | 0 | No record |
| After it, before sending | 0 | `lost` |
| While sending, reply lost | 0 or 1 | Finished or `lost`, as the Host reports |
| After the Host confirmed | 1 | Finished, with full output |
| After the result was fetched, before delivery | 1 | Delivered once |
| After delivery | 1 | Not delivered again |

Also:

- A stop requested while the Machine is offline is carried out when it returns.
- Two simultaneous starts with one key give one execution.
- Removing a Machine is refused while a command holds it, and a new command is refused once removal has begun.
- No script, environment value or standard input is stored in the row.
