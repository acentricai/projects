# Pieces

Every part of the work has a file here: what it does, which paths belong to it, which entries of the [inventory](../inventory.md) it brings back, and when it is done. [The architecture](../architecture.md) explains how the parts fit together.

## Rules for every piece

1. **Read the architecture first.** If a contract does not fit what you find, stop and ask the architecture lead. Don't work around it.
2. **Stay inside your paths.** If you need another file, declare it in the text of the pull request:

   ```
   Outside: `core/internal/app/app.go` because Core has to start the hosts module.
   ```

   Connecting your module in `core/internal/app` is fine that way. Changes to `go.mod`, the table in `dev/archcheck/modules.go` or another module's contract go to the architecture lead first.
3. **The old repositories are for reading only:** `projects-harness`, `provider-sdk` and `remote-machines`. Never touch the live deployment or its server.
4. **Copy code with its tests, then trim.** Name the source commit in the pull request. Don't rewrite logic that has recovery tests. Fix known bugs while you move the code, and check copied browser and protocol names.
5. **No credentials** in files, logs, test output or messages.
6. **`make check` passes** before you open the pull request.

## Pull requests

- The title starts with the piece: `loop: recover after a crash`. The branch has the same name, or `loop-something`.
- The text says what works now, which inventory entries are covered, which old tests were carried over, and which were dropped and why.
- One review pass checks four things: it does what was asked, it follows the architecture, it uses sound practices, and it stays in its part.
- A PR waits only for `check`. After the merge, `main` runs everything. If that turns red, fixing or reverting comes before other merges.

## Where new code goes

| You add | Put it in |
|---|---|
| A route | `core/api/<module>.go` for the types and the route, one line in `core/api/routes.go`, the handler in `core/internal/api/<module>.go`. Then run `make types`. If browsers may call it, add it to `core/api/testdata/browser-routes.txt`. |
| Types for a route that others need before its handler | The same without the handler, and a line in `core/internal/api/planned.go`. The route answers `unavailable` until its handler exists. |
| A table | Add the next numbered file in `core/internal/<module>/schema/` or `gateway/internal/state/schema/` and append its SHA-256 to `dev/archcheck/schemas.sha256`. Never edit a released file. See [Schema files](../architecture.md#5-versions). |
| An operation that changes several modules | `core/internal/workflows/<operation>.go` |
| An error a caller can act on | `problem.NotFound.Errorf("there is no member %s", id)` |
| A request that must not happen twice | `store.Replay` and `store.Save`, with the request key from the caller |
| A place where a crash is interesting | `fault.Point("module/operation/place")` |
| A test of a module | Beside the code, with a real database from `storetest.Open(t, events.Schema, yours.Schema)`. Fake only the provider (`scripted`), the Host (`linktest`), Boat and GitHub. |
| A test with real programs | `test/<piece>_test.go` |
