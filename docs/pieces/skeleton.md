# skeleton

Step 1. Done by the architecture lead before all others.

## Goal

An empty product that builds, tests and enforces its own architecture, so that four members can start step 2 without editing each other's files. No product behavior yet.

## Paths

- `./`

Nobody else works in the repository until this is merged.

## What to build

**1. Layout.** The tree in section 6 of the architecture, one Go module, pinned Go, Node and npm versions. Every module in section 3 exists as a package with a `doc.go`: what it does, what it owns, what does not belong there. Copy the architecture document and all briefs into `docs/`, and write one file per piece in `docs/pieces/` with its paths and inventory IDs.

**2. `store`.** Start from `store/store.go` and its private-file checks.

```go
func Open(ctx context.Context, dir string, schemas ...Schema) (*DB, error) // takes the process lock
func (d *DB) Write(ctx context.Context, fn func(*Tx) error) error
func (d *DB) Read(ctx context.Context, fn func(*Tx) error) error
func (t *Tx) AfterCommit(wake func())

type Request struct{ Scope, Actor, Operation, Key string; Digest [32]byte }
func Replay(tx *Tx, r Request) (result string, found bool, err error) // ErrConflict if the digest differs
func Save(tx *Tx, r Request, result string) error
```

- `Write` uses one queue of limited length. Cancelling the context only affects waiting. When `Write` returns, `fn` has finished or will never run.
- `AfterCommit` functions run after a successful commit only, and must not block.
- A write over 100 ms is logged. Over 1 s fails a test and prints the stack, which also catches nested writes.
- SQLite as today: WAL, full sync, foreign keys, immediate transactions, private file modes.

**3. `events`.** The `journal` and `changes` tables with `Record(tx, Event)`, `Touch(tx, kind, id)` and reading after a number. The working and idle logic comes later.

**4. `id` and `fault`.** Typed IDs for every object. `fault.Point("commands/start/after-claim")` does nothing in normal builds. In test builds it can stop the process or block until released.

**5. Shared contracts by copying.** The value types and interfaces from the root of `provider-sdk` into `core/internal/provider`, and from the root of `remote-machines` into `internal/link`, without what section 4 leaves out. Turn `scriptedSession` from `agents/runtime_test.go` into `provider/scripted`, and the fake Machine from the `commands` tests into `link/linktest`.

**6. `core/api`.** The `Route` type with its audience (`Browser`, `Front`, `Operator`), error codes, the JSON helpers from `server/control.go`, and two routes: `GET /v1/status` and `GET /v1/changes`. TypeScript generation into `web/src/api/`. String enums must become unions, not plain `string`: `tygo` with its default settings does not do that, so configure it or write a small generator.

**7. Programs.** `core` and `core-dev` start, open both sockets and answer the status route. `gateway`, `host` and `web` build and start. `make dev` shows a page that reads the status through a generated type.

**8. Checks.** `dev/archcheck` with the five rules in section 3, as a Go test. `dev/piececheck` compares changed files with the piece file. `dev/coverage` checks that every inventory ID is assigned once.

**9. CI.** Keep it as small as this:

- `check`: one job on every PR, running `make check`. Restore the Go and npm caches that main last saved. A newer push cancels the older run.
- `main`: after merging, all suites including the race detector, then save the caches. It does not block PRs. A failure must reach the Manager.
- `nightly`: an empty job for the live suites to fill later.

`make check` runs `gofmt`, `go vet`, `go test ./...`, one smoke test if Go code changed, the web steps if `web/` or `core/api/` changed, and the piece check. Go's test cache already skips unaffected packages, so don't write a tool for that.

## Inventory

AC-01, HTTP-01, HTTP-12.

## Done

- `make check` passes locally and in CI. **Report the real CI times**, with an empty and a warm cache. The target is under 2 minutes including setup. If it is missed, say what takes the time.
- For each architecture rule, a small bad example is rejected by a test: a forbidden import, SQL on another module's table, SQL in `workflows`, a route without an audience, a missing `doc.go`.
- A PR that changes a file outside its piece fails unless it declares it.
- `store` tests cover: order of writes, rollback, cancelled waiting, no wake after a rollback, a second process refused, the same key with a different request refused, and reopening after a stop at each crash point.
- A client that reconnects to `GET /v1/changes` misses nothing.
- An `Operator` route is not served on `client.sock`.
