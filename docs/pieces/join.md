# join

Step 2, after the other four. The rules in [README](README.md) apply.

## Goal

One real path through the real programs, and proof that the design holds when things crash or collide. If this goes badly, we change the design before the other pieces start.

**The path:** the owner sends a message to an agent. The agent runs a command on a real Host. That command calls `tools`. The agent is steered while it runs. It replies with `send_message`. The reply appears through the change stream.

## Paths

- `core/internal/app/`
- `core/internal/tools/`
- `core/internal/workflows/`
- `core/cmd/`
- `core/internal/provider/scripted/`
- `test/`
- `core/api/projects.go`
- `core/api/messages.go`
- `core/api/transcript.go`
- `core/internal/api/projects*.go`
- `core/internal/api/messages*.go`
- `core/internal/api/transcript*.go`

## What to build

- **`app`:** builds every module, installs all handlers, then accepts connections. Follow the startup order in section 5 of the architecture, not the late setters in `core/cmd/harness-core/main.go`.
- **`tools`:** the command registry and help from `cli/`, the request handler from `server/server.go`, the caller check from `agents/cli.go`, the native tools from `agents/native.go`. Commands for now: `ping` and `message send`.
- **`workflows`:** create a project with a Manager on an attached Machine, and send a message.
- **Routes:** create a project, send and list messages, pause, resume, read a transcript.
- **`core-dev`:** offers the provider in `provider/scripted`, plus a script format that says what it should do next. Its sessions are only in memory now. The crash tests need them on disk, in the profile directory.
- **`test/`:** helpers that start real programs in their own directories and run in parallel.

## Inventory

CLI-05 to 12, RUN-07, AC-03, HTTP-04 to 06.

Not carried: the development socket and `GET /ping`.

## Tests to carry over

`cli/registry_test.go`, `TestInvalidToolRequests`, `TestAgentCLI`, `TestNativeToolsRestart`, `TestRuntimeControl`, `TestRecoveryCoreCrashAndLimit` without the limit part, `TestNativeDefinitions`, `TestNativeMessageWithoutMachine`, `TestNativeArgumentErrors`, `TestNativeLostAck`.

`TestNativeToolsRestart` failed once with `provider_unavailable` when eight test processes ran in parallel. Find out why before you rely on parallel system tests.

## Done

**1. Crashes.** Stop Core at every named point, both around commits and around each call to the Host and the provider. Start it again. Then:

- each command ran **at most once**, counted on the Host by a file it appends to;
- a command that did not run or cannot be confirmed is reported as such, and the model is told;
- each tool call and each request key has at most one stored message;
- the turn is committed, or its inputs are waiting again, or it is shown as uncertain;
- nothing was sent, run or answered twice by Core on its own. A model that decides to act again in a new turn is not a failure.

**2. Collisions.** Use barriers, not sleeps:

- pause and resume quickly: the late cancel does not stop the new turn;
- an agent is archived while its command waits for the Machine: the command never starts;
- an account is removed while a turn on it is uncertain: refused;
- a grant is removed during a turn: the turn is cancelled, then settled through `WithRecovery`;
- a Machine is removed while another agent acquires it: one of them wins cleanly;
- the same request key arrives twice at once: one effect.

**3. Whole system.**

- With Gateway stopped, the path still works through `operator.sock`.
- With 100 scripted agents, report how long writes wait at the 99th percentile. Our limit is 50 ms.
- The path has been run once with a real Claude account, when the Manager provides one.
- The smoke test for `make check` is one run of this path. Aim for under 10 seconds.

**4. A short report to the architecture lead:** which contracts had to change, which states had no owner, and what that means for the step 3 pieces.
