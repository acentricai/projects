# loop

Step 2, in parallel with `host-link`, `provider` and `commands`. The rules in [README](README.md) apply.

## Goal

An agent takes its inputs, runs turns, accepts steering and recovers from a crash without repeating anything. This is the most delicate logic in the product. Move it, don't redesign it.

## Paths

- `core/internal/loop/`
- `core/internal/team/`
- `core/internal/messages/`

Only what this piece needs of `team` and `messages`. The `people` and `messages` pieces take them over in step 3.

## Contracts

```go
// core/internal/team
type Caller struct{ /* zero value is refused everywhere */ }
func Resolve(tx *store.Tx, c Caller) (Subject, error)                  // role, project, member, Machine
func Route(tx *store.Tx, from Subject, to string) (Recipient, error)   // may they write, and how
func Assignment(tx *store.Tx, a id.Agent) (accounts.Choice, accounts.Grants, int64, error)

// core/internal/messages
func (s *Service) Append(tx *store.Tx, m Draft) (Message, error)       // also queues the input

// core/internal/loop
func (s *Service) Enqueue(tx *store.Tx, to id.Agent, in Input) error   // same key twice is one input
func (s *Service) Pause(tx *store.Tx, a id.Agent) error
func (s *Service) Resume(tx *store.Tx, a id.Agent) error
func (s *Service) Interrupt(tx *store.Tx, runs []id.Run) error         // exact turns, never "the agent"
func (s *Service) Status(tx *store.Tx, ids []id.Agent) (map[id.Agent]Status, error)
func (s *Service) Run(ctx context.Context, t Tools) error

type Tools interface {
    Definitions(team.Subject) []provider.Tool
    // Closing release ends the wait for a result, not the work itself.
    Call(ctx context.Context, at Attempt, c provider.ToolCall, release <-chan struct{}) (provider.ToolResult, error)
    Evidence(ctx context.Context, at Attempt, c provider.ToolCall) (Evidence, error) // looks, never acts
}
```

## Rules that must survive the move

- The turn and its inputs are stored before the provider is called. Each event is stored before it is acknowledged. A tool runs only after its call is stored.
- One steer at a time, tied to the exact attempt. Its message can arrive before `Steer` returns, so never wait for `Steer` while handling an event.
- After cancellation, read the provider's checkpoint before deciding. A verified commit wins.
- Adopt a completion only if the visible items match exactly and at most the last assistant message is missing. Store the intention before rolling back.
- A direct input clears a pause. A notice does not.
- The choice of a running turn is stored on the turn, separate from the saved next choice.
- No transaction and no lock spans a provider call, a tool or a wait. A tool may call back into Core for the same agent.

## Carry over

| From (`agents/`) | To |
|---|---|
| `runtime`, `drive`, `turns`, `batches`, `inputs`, `session`, `recovery`, `render`, `transcript`, `images` | `loop`, keeping these files. Replace `Service.mu` using the table "Who protects what". |
| Tables of `store.go`, `projects.go` and `members.go`, as far as needed for one project, one Manager and one Member | `team` |
| `messages.go`, only storing a message and queuing its input | `messages` |

Leave for step 3: limit waits, handoff, archives, attachments and model changes. Return a clear "not supported yet" where they would start. Leave out old input and message formats entirely.

## Inventory

RUN-10 to 19, RUN-35 to 46, RUN-63.

## Tests to carry over

`runtime_test.go`, `transcript_test.go`, `render_test.go` without upgrades, `TestLoopOwnership`, `TestRecoveryAdoption`, `TestRecoveryConflict`, `TestRecoveryMessageAndRollbackGap`, `TestNativeNoticeImages`, `TestDelegationSingleSteer`.

## Done

- With the scripted provider, stopping at every named point of a turn ends in one of: committed once, rolled back with its inputs waiting again, or uncertain with the reason shown. No input is lost and no tool call is repeated.
- The model is told about interrupted tool calls, with the evidence found.
- A cancel that arrives late does not touch the next turn.
- A tool that calls Core for its own agent does not block.
- All of this holds with 20 agents running at once.
