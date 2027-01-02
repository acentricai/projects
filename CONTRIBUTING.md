# Contributing

Read [the architecture](docs/architecture.md) first. If something does not fit it, change the architecture in the same pull request instead of working around it.

## Pull requests

- **Title:** `area: what changed`, such as `loop: recover after a crash`. The area is a module of Core, a part of the web client such as `web-chat`, one of the programs, `deploy`, or `architecture` for what everybody shares.
- **Text:** what works now, and why. If you drop a test, say why.
- **One topic,** with the changes to other areas that it needs and no more. A new entry in `dev/archcheck/modules.go` or a changed contract between modules needs a reason in the text.
- `make check` passes. After the merge, `main` runs everything. If that turns red, fixing or reverting it comes before other merges.
- **The repository is public.** No credentials, server addresses, account names or e-mail addresses in code, logs, screenshots, test data or comments.
- A change for speed comes with measurements before and after on the same machine. A new dependency, cache or background job needs a reason that a simpler change cannot meet.

## Where new code goes

| You add | Put it in |
|---|---|
| A route | `core/api/<module>.go` for the types and the route, the handler in `core/internal/api/<module>.go`. Then run `make types`. If browsers may call it, add it to `core/api/testdata/browser-routes.txt`. |
| A table or column | The next number in the module's `schema/`, such as `002.sql`. Never edit an existing file, see "Schema files" in the architecture. |
| An operation that changes several modules | `core/internal/workflows/<operation>.go` |
| An error a caller can act on | `problem.NotFound.Errorf("there is no member %s", id)` |
| A request that must not happen twice | `store.Replay` and `store.Save`, with the request key from the caller |
| A place where a crash is interesting | `fault.Point("module/operation/place")` |
| A kind of place for Machines | `core/internal/places/<kind>`, which passes `placestest.Run` |
| A test of a module | Beside the code, with a real database from `storetest.Open(t, events.Schema, yours.Schema)`. Fake only the provider (`scripted`), the Host (`linktest`), Boat and GitHub. |
| A test with the real programs | `test/<topic>_test.go` |
| A screen | See [web](web/README.md) |

**Tests of collisions use barriers, not sleeps,** and count effects where they happen, such as a file that a command appends to on the Host.

## Raising the version of a provider program

1. Change it in `core/internal/provider/versions.go`. For Claude, first move `package.json` and its lock file to `claude/testdata/previous`, then update both beside the adapter and run `node dev/sdk-sizes.mjs`. For Codex, put the old version into `codex/testdata/previous`. For Codex, Antigravity or Node, update the URL, size in bytes and checksum for all four targets in `core/internal/provider/programs.json`. Use the npm registry integrity (SHA-512 in hex), Antigravity release manifests (SHA-512) or Node SHASUMS256. Keep `deploy/providers.sh` in sync for the Linux installer.
2. Read the release notes for changes in sessions, steering, compaction, sign-in and limits. Our adapters depend on details there.
3. `make contract` runs the adapters against the real programs with a scripted model, and opens sessions of the previous version with the new one. **A new version must never lock out existing profiles or sessions.** So don't store, compare or hash the version for them.
4. Test with a real account by hand, in a signed-in profile that no Core uses. This uses its allowance: `CLAUDE_LIVE_HOME=… go test -tags live ./core/internal/provider/claude`, and the same with `CODEX_LIVE_HOME` and `AGY_LIVE_HOME`.

With Claude, a message that is steered in during a tool call sometimes arrives one step later. Both orders are correct, as long as it arrives exactly once.
