# Architecture

Approved by the owner on 30 December 2026. The architecture lead keeps this file true: a change of the architecture changes it in the same pull request. [Pieces](pieces/README.md) says how to work with it, and [the inventory](inventory.md) lists the 448 behaviors of the old system.

## Summary

**One repository, four programs.**

| Program | What it does | Runs on |
|---|---|---|
| `core` | Everything the product does: agents, Machines, commands, accounts, messages, automations. One API. Knows nothing about browsers, logins or public hostnames. | Your server |
| `gateway` | The door for browsers: pairing, sessions, the web bundle, preview hostnames. | Your server, beside Core |
| `host` | Runs commands and terminals on a Machine. The same binary is `tools` and `show` there. | Every Machine |
| `web` | The React client. | The browser |

`deploy/` holds Caddy, systemd and the installers. That is distribution, and Core does not depend on it.

**Main choices**

1. **Every Core route says who may call it.** Gateway passes on only the routes marked for browsers. Operator routes are on a second socket that Gateway cannot open.
2. **One API and one event stream** replace today's two HTTP APIs and the web client's polling. TypeScript types are generated from Go.
3. **One SQLite database with one writer**, including Machines and commands, which are JSON files today.
4. **`internal/agents` is split.** `team` says who exists and what they may do, `loop` runs agents, `messages` holds conversations, and `workflows` combines them without any data of its own. Every table has one owner. An automatic check enforces it.
5. **Nothing runs twice.** After a crash, a command has run at most once, and its result says honestly whether it finished, was lost, or never started. Requests that cost money or have effects carry a key, so a retry returns the first result.
6. **The two SDKs become internal packages**, trimmed to what we use. Recovery, steering, identity and transport carry over nearly as is.
7. **Pull requests wait for one short check**, aimed at under two minutes. It runs only the tests a change affects. The full suites run after merging, and live providers, Boat and macOS run nightly.

**Order of work.** One member builds the skeleton. Four members then build one real path together, and a fifth piece joins it and tests it under crashes. After that, 25 pieces follow, with eight to ten running at once.

**Riskiest choices** (section 11): replacing the single lifecycle lock, one writer for all state, and separating Gateway from Core.

**What the owner decided** is in section 10.

---

## How to read this

- Paths such as `agents/turns.go` are under `projects-harness/core/internal/`. `rm:` is `remote-machines`, `ps:` is `provider-sdk`.
- `RUN-37` and similar are inventory IDs. The files in [pieces](pieces/) assign each one to a piece.
- The design is based on the code and on the tests that need no accounts. The live provider, Boat and browser suites were not run for it.

**Terms.** A *Machine* is a computer agents work on. The *Host* is our program on it. A *turn* is one run of a model until it stops. An *input* is something waiting for an agent: a message, a finished command, an alarm. *Steering* adds an input to a running turn. A *grant* allows a project to use an account and model, or a member to use a resource. An *assignment* is the account, model and Machine an agent has.

---

## 1. Parts and boundaries

```
browser ──► Caddy ──► gateway ── client.sock ──► core ──► providers, Boat, GitHub, resource servers
              │                                   ▲ │
              └── /machine/*, /webhooks/* ────────┘ └──► host on each Machine
                  (inbound listener)              ▲
 administrator on the server ── operator.sock ────┘
```

| Listener | Who | What it serves |
|---|---|---|
| `client.sock` | Gateway only | Routes for browsers, plus a few that only Gateway itself uses |
| `operator.sock` | Administrators on the server | Everything, including diagnostics. Gateway runs as another system user and cannot open it. |
| Inbound, on loopback behind Caddy | Machines and webhooks | Machine connection, Machine installation, webhooks. Each route checks its own credential and gives no owner rights. |

Machines and webhooks do not pass through Gateway, so they keep working while it restarts.

| Concern | Place | Notes |
|---|---|---|
| Pairing, devices, sessions, origin checks, rate limits | Gateway | From `dashboard/devices.go` and `http.go` |
| Web bundle | Built from `web/`, served by Gateway | Core has no static files |
| TLS, public routing | Caddy, configured in `deploy/` | Caddy asks Gateway whether a preview hostname is allowed |
| Onboarding | A web flow over ordinary Core routes. It ends in the normal **Create project** screen. | Section 2 explains how the first project stays safe |
| Provider and GitHub sign-in | Core | Core needs these credentials when no user is present |
| Boat | Core (`machines/boat`) | Same reason |
| Host packages | Built by `deploy/`, verified and installed by Core (`hosts`) | |
| Personal Machine install links | Core (`hosts`) | See *client label* in section 2 |
| Webhooks | Core (`automations`) | |
| Terminals | Core opens them, Gateway checks the browser and relays | |
| Previews | Gateway owns hostnames, tickets and cookies. Core opens the connection and re-checks the assignment every time. | |
| Owner name, avatar, timezone, project avatars | Core (`team`) | The same for every client |

**Core on its own.** With Gateway and the web client stopped, agents keep working, Members can be created, timers fire and GitHub works. A system test checks this.

---

## 2. Core's API

HTTP with JSON under `/v1`. Request and response types live in `core/api`. Gateway and the system tests import them, and the web client gets generated TypeScript.

### Who may call what

Every route is declared once, with its audience:

```go
{Method: "POST", Path: "/v1/projects/{project}/members", For: Browser, Key: true}
{Method: "POST", Path: "/v1/projects/{project}/manager/previews", For: Front}   // Gateway's own code
{Method: "GET",  Path: "/v1/commands",                   For: Operator}
```

This is how a future administrative route stays closed to browsers:

- **A missing audience is an error.** The zero value fails the route test and stops Core from starting.
- **Gateway passes on only `Browser` routes.** It imports the same list and answers 404 for the others itself, so a wildcard never reaches a more specific route behind it. There is no general forwarding. It also removes cookies and proxy headers and builds a clean request.
- **The sockets differ.** `client.sock` does not serve `Operator` routes at all, and Gateway has no permission to open `operator.sock`.
- **Opening a route is visible.** The browser routes are listed in a test file, so adding one shows up as its own line in the PR.

Routes for browsers name a project and Core resolves its Manager and Machine itself, as `dashboard/workspace.go` does. A browser never names an arbitrary Machine for files, commands or tunnels.

### Callers

| Caller | How Core knows | Rights |
|---|---|---|
| Owner | The request came through one of the two sockets | The owner's |
| Agent | An authenticated Host session, plus a command on that Machine that Core started and that is still running (`commands/tool.go:RuntimeCaller`) | Its role's, checked again when the operation runs |
| Machine | Its enrolled key | Connecting, private networking |
| Webhook | The automation's secret | Firing that automation |

Core turns this into a `team.Caller`. Its zero value is refused everywhere, and it is never read from JSON.

**Client label.** Gateway adds the ID of the paired device as an opaque label, in the header `Projects-Client`, and removes such a header from what the browser sent. The label is never used again and gives no rights. Core stores it with pending sign-ins and unused install links, so only that browser sees them and a reload finds them again. When a device is removed, Gateway blocks it at once, ends its requests, and then calls `DELETE /v1/clients/{client}`, which drops everything pending under that label. It repeats the call until Core confirms.

### Retries

| Case | What makes a retry safe |
|---|---|
| Create a project or member, fire an automation, build a template | A **request key** chosen by the client. Core stores the key, a digest of the original request and the result, in the same transaction as the effect. |
| Send a message | A request key on the message row. The digest covers recipient, text, reply, attachments and any model change. Core looks for the key **before** it checks uploads or the current model, so consumed uploads or a later change cannot turn a retry into an error or a second wake. |
| An agent's `bash` or `send_message` | The key is the agent, turn and tool call |
| Upload a file | No key needed. An unused upload has no effect and expires after 24 hours. A message claims its uploads in its own transaction. |
| Edit settings | The revision being edited, in the request. A stale one is refused as a `conflict`, with the current object in `current`. |
| Pause, resume, archive, remove, mark as read | Repeating it gives the same state. Clients never repeat these automatically. |
| Webhook | The sender's delivery ID |

The same key with the same request returns the first result. With a different request it is refused. If the object row can change or disappear, the receipt is kept separately, so retrying the creation of a deleted member answers "gone" and does not buy another Machine.

### The first project

When setup is done, the client opens the normal **Create project** screen. The owner sees the name and the Machine size there and creates the first project like any other. Core creates nothing by itself.

Creating it can start a paid Machine, so this first creation uses one fixed key for the whole installation, `first-project`:

- **Two tabs:** the first request to commit wins. The other gets the existing project if it asked for the same thing, or a conflict naming that project. The client then opens it. Only the winner reserves a Machine.
- **Lost reply:** the retry returns the stored result. After a reload, `GET /v1/setup` says whether the key has been used and by which project.
- **Deleted later:** the receipt stays, so setup never creates it again. "New project" uses a fresh key.

`GET /v1/setup` only reports facts: which connections work, whether the owner has a name, and the first project. The order of the steps is the web client's business.

### Events for the screen

`GET /v1/changes` is one server-sent event stream. Behind it is a small table with one row per object: its kind, ID and the number of its latest change.

- Modules write to it in the same transaction as the change.
- After a disconnect the client continues from its last number and gets every object that has changed since. The table keeps only the latest change per object, so it stays small and nothing expires.
- The client then reads the object. Lists carry the number they were read at, in the header `Projects-Change`, so nothing falls between a list and the stream.
- A Host going online or offline is known only in memory. Those objects are read again on reconnect, and every 60 seconds while visible.

This is separate from the **project journal** in section 5, which agents and automations see.

**Rejected:** *an OpenAPI document as the source* (a second description of the same types); *letting `tools` call the owner API* (agents would need tokens on Machines); *Gateway in front of Machines and webhooks* (they would drop whenever it restarts).

---

## 3. Modules inside Core

A module gets what it **calls** when it is constructed, and the functions that call **upward** when it starts. `loop`, for example, receives the implementation of its tools at start. No constructor starts another module's workers.

| Module | Responsibility | Owns | May use |
|---|---|---|---|
| `store` | Database, single writer, process lock, receipts | `receipts` | – |
| `events` | Project journal and the change numbers for screens | `journal`, `work`, `outages`, `changes` | store |
| `provider` + `codex`, `claude`, `antigravity` | One conversation with a provider: turns, steering, compaction, recovery, sign-in | Native checkpoint and profile files | – |
| `accounts` | Provider accounts, sign-in, model list, usage and limits. Lends a provider for a checked choice. | `accounts`, `sessions`, `usage` | store, events, provider |
| `hosts` | Enrolled Hosts, their keys, live sessions, packages, install links | `hosts`, `install_links` | store, link |
| `machines` + `boat` | Reserving, setting up, waking and removing Machines; reservations, Boat credentials, templates | `machines`, `machine_defaults`, `templates` | store, events, link, hosts |
| `commands` + `bash` | Running a command at most once and delivering its result | `commands` | store, link, machines |
| `team` | Who exists and what they may do: owner, projects (including future sandbox size and setup), members, subagents, assignments, grants, archive | `owner`, `projects`, `members`, `agents`, `grants` | store, events, accounts |
| `loop` | An agent's inputs, turns, waits and transcript | `loops`, `inputs`, `turns`, `transcript`, `waits`, `repairs`, `boundaries` | store, events, team, accounts, provider |
| `messages` | Conversations, attachments, read marks | `messages`, `attachments`, `deliveries`, `reads` | store, events, link, team, loop, machines |
| `resources` | External tools and who may use them. The Manager may use every resource of its project and grant it to members. The owner's address and credential stay hidden from it. | `resources`, `resource_grants`, `revocations` | store, events, team |
| `network` | Private networking between Machines | `exposures` | store, link, machines, commands |
| `automations` | Timers, schedules, event triggers, webhooks | `automations`, `triggers`, `firings` | store, events, team, messages, commands |
| `github` | GitHub connections and tokens for commands | `github` | store, events |
| `workflows` | Operations that change several modules together | nothing | all of the above except `provider` and `github` |
| `tools`, `api` | What an agent can do, and what the owner can do. They translate and call. | nothing | modules, `workflows` |
| `app` | Builds and starts everything | nothing | all |

`link` is `internal/link`, which Core shares with the Host.

Three helpers sit below all of them: `id` (typed IDs), `problem` (the few kinds of errors a caller can act on, which become the error codes of the API) and `fault` (named crash points). A crash point does nothing unless a test or `core-dev` arms it. The function that does so is in a package that `core` cannot import.

### Authorization, and why `workflows` won't become the next `internal/agents`

Authorization and cross-module operations are kept apart from the features.

- **Authorization is in `team`, below `loop`.** `team.Resolve(tx, caller)` answers who is calling, for which project, in which role and on which Machine. `team.Route(tx, from, to)` answers whether one may write to the other. Every module can ask, inside its own transaction.
- **Cross-module operations are in `workflows`:** create and remove a project or member, send a message with a model change, archive and reopen, change grants, remove an account. For example, a direct message to an archived member reopens it, moves its automations past the gap, changes its model, stores the message and queues the input. All of that commits together or not at all.
- **`workflows` cannot grow a life of its own.** The architecture check forbids it any SQL, any background work and any stored state. It can only call other modules in one transaction. A rule about one module belongs in that module.
- `api` and `tools` call the same workflows, so there is one implementation of each operation.

There are no shared read-only views, and running agents is one module, not three. Passing a list of IDs to the owning module is enough at one user's scale.

### Key contracts

```go
// store: queued, one at a time. When Write returns, fn has finished or will never run.
func (d *DB) Write(ctx context.Context, fn func(*Tx) error) error
func (d *DB) Read(ctx context.Context, fn func(*Tx) error) error
func (t *Tx) AfterCommit(wake func()) // must not block or write; only makes things faster

// accounts: the lease lasts until the turn is settled
func (s *Service) WithSelection(ctx, Owner, Choice, Grants, func(ctx, Sessions) error) error
func (s *Service) WithRecovery(ctx, account, session, func(ctx, Repair) error) error // cannot run a model

// commands: claim runs in the transaction that records the dispatch
func (s *Service) Start(ctx, Spec, claim func(*store.Tx) error) (Status, error)
func (s *Service) Wait(ctx, id, time.Duration) (Status, error)
func (s *Service) Stop(ctx, id) error

// loop
func (s *Service) Enqueue(tx *store.Tx, to id.Agent, in Input) error
func (s *Service) Interrupt(tx *store.Tx, runs []id.Run) error

// machines
func (s *Service) Reserve(tx *store.Tx, Spec) (id.Machine, error)
func (s *Service) Acquire(ctx, id.Machine) (Lease, error) // wakes it and keeps it awake
func (s *Service) Remove(tx *store.Tx, id.Machine) error
```

### Who protects what

There is no global lifecycle lock. Each state that must survive slow work has one owner:

| State | Owner | Protection |
|---|---|---|
| Account used by a running or uncertain turn | `accounts` | Lease through final settlement. Removal is refused while `loop` reports such a turn. |
| Machine being set up or removed | `machines` | A state column and a generation number. Removing refuses new leases. |
| Template used by an allocation | `machines` | A lease on the snapshot. Clearing waits for it. |
| Choice of a running turn, against the saved next choice | `loop` | Stored on the turn |
| Cancelling a turn | `loop` | By turn ID, never by agent, so a late cancel cannot hit the next turn |
| Late answer about a limit | `loop` | Wait token, checked again before writing |
| Transcript file being written | `loop` | One writer per agent until the rename. Removal waits. |
| Overlapping tool calls in one turn | `loop` | A lock inside that turn's driver. It never waits for `Steer` while handling an event (`agents/drive.go`). |
| Port exposure being changed | `network` | Generation number |

After any slow step, the code checks the revision or generation again inside the transaction.

### Checks that enforce this

`dev/archcheck` runs as an ordinary Go test. It fails on:

1. an import outside the table above, or a program importing more than its part (Gateway gets `core/api`, the Host gets `internal/link`);
2. SQL that names another module's table (foreign keys may point to a module that this one may use);
3. SQL, a `go` statement or package variables in `workflows`;
4. a module without a `doc.go` saying what it does, what it owns and what does not belong there.

A route without an audience fails the test in `core/api`, and Core refuses to start with one. The check reads SQL in string literals, so table names must not be assembled at run time.

---

## 4. What comes from the two SDKs

Both become internal packages. Each piece lists the files it took and the source commit. The MIT notice of `remote-machines` is kept.

| From | Keep nearly as is | Leave out |
|---|---|---|
| `ps:` → `core/internal/provider` | Sessions, checkpoints, recovery, steering, automatic compaction, handoff and return, limits, sign-in for managed profiles, the three adapters, `internal/testkit` as the contract suite | Older `Provider` entry points, device profiles, manual compaction, `Restore`, reading old checkpoints, examples |
| `rm:` → `internal/link`, `host/` | Identity, mutual authentication, transport, reconnection, commands, output, terminals, ports, files, reverse endpoints | Relay, pairing, command-line programs, Python and TypeScript SDKs, desktop, find, search and watches, the `resources` and `commands` calls |

**Easy to delete by mistake:** `encodeHistory` in `ps:codex/restore.go` (used by handoff), Codex sign-in by device code (not the same as device profiles), `RevokeMachine` in `rm:remote/sdk.go`, the supervisor start in `rm:daemon/helper.go`, which must run before normal argument parsing, and `ps:claude/*.mjs`, which Go tools report as unused.

**Two ways to connect remain:** Core dials Boat sandboxes over WSS, and all other Machines, including local test Hosts, dial Core over WebSocket. Raw TCP in both directions goes.

---

## 5. State

**One database** holds everything Core knows. Outside it are only provider profile directories, Core's private key, attachment files and Host packages. A backup stops Core and copies the database and those files together. Gateway has its own small database. Losing it means pairing browsers again.

**The writer.** One queue of limited length. No nested writes, and no network, provider or Machine call inside. `store` logs a write over 100 ms and fails a test over 1 s. Competing writers would be slower and wait up to 1.5 s for each other. **Writes that wait at the same moment share one commit.** A commit waits for the disk, 1 to 6 ms on our Machines, which is longer than most writes need for everything else. Each write still succeeds or fails alone, through a savepoint, and nobody is told that a write succeeded before it is on the disk. With 100 agents starting at once, the 99th percentile of the wait fell from 190–1,240 ms to 26–69 ms on a slow disk. Heavy fixed bytes such as images may move to files if load tests ask for it. Transcript events and their links to inputs stay in the database.

**Project journal.** It holds the 11 public event types that agents and automations can see. Modules write them in the same transaction as the change, which replaces 12 SQL triggers. It is not the screen's change list: feeding screen changes into it would wake automations for the wrong reasons.

**Three records stay separate:** what participants wrote (`messages`), what was delivered to an agent (`inputs`), and what the model actually saw and did (`transcript`).

### After a crash

The rule: save the intent, act, save the result. **Only a new record may cause an outside action.** After a restart Core looks, and does not repeat.

| Action | What Core does after a crash |
|---|---|
| Command | No record: it never started. Recorded as sent: ask the Host by ID and never send again. "Lost" only once the Host is online and does not know the ID. So a crash just before sending can lose a command, and the agent is told. |
| Model turn | Mark it uncertain and inspect the original provider session without running a model. Finish it if the evidence is complete. Roll it back if the provider allows, and tell the agent what may already have happened. Otherwise stop and show the problem. |
| Steering | Settled with the turn it was tied to |
| Boat sandbox | Same request key and same body, including the template. After 23 hours only search by private label, and never create again. |
| Sandbox setup | Rejoin the same command. A failed script is repeated only when someone asks. |
| Automation | The firing and the command are recorded together, then as for commands |
| Result of a background command | Fetch output, then store the input and the acknowledgement together under one key |
| Attachment copy | A destination that already exists counts as done, so an agent's edits are not overwritten |
| Removing a Machine, revoking a resource | Repeated until confirmed |
| GitHub token refresh | The old token works once. If the reply is lost, the owner is asked to reconnect. |

**Startup order:** take the process lock, apply schemas, restore leases for unfinished commands, mark running turns uncertain, install all handlers, then accept connections and start workers. An offline Machine delays only its own work.

---

## 6. Repo layout, tooling and naming

```
go.mod                one module: github.com/acentricai/projects
core/api/             routes with audiences, request and response types, error codes
core/cmd/{core,core-dev}/       core-dev has a scripted provider and crash points
core/internal/        the modules of section 3
gateway/{cmd,internal}/
host/{cmd,internal}/  also tools and show, chosen by the name it is started with
internal/link/        identity, transport and messages shared by core and host
web/                  React client; src/api/generated.ts is made from core/api
deploy/               Caddy, systemd, install scripts, release build
test/                 tests of the real programs together
dev/                  archcheck, piece check, type generation, make dev
docs/                 this file, pieces/, inventory.md, provider-versions.md
```

- **One Go module, one version.** The programs are released together. Go's `internal` rule keeps Gateway and Host out of Core.
- **Schema files** are numbered per module, `schema/001.sql`. We edit them freely until the first real installation. After that, two rules apply, also to Gateway's database, because a failed upgrade returns to the previous release but **keeps the live databases**. Restoring those could repeat commands or paid turns.
  - Never edit a released file. Add the next number.
  - The previous release must be able to read and write what the new one leaves behind. New tables, new indexes, and new columns that are nullable or have a default are fine. Anything else needs two releases: removing, renaming, a stricter constraint, or a new kind of value in a column that the previous release reads. The first release handles both forms, the second makes the change.
  - JSON in a column follows the same rule: a field may be added, but not renamed, removed or given another meaning. This holds for all stored Go types: transcript events, inputs, the state of commands and Hosts, templates, automations.
  - Times are milliseconds since 1970, in columns named after what happened. Paths of Core's own files are not stored, because they follow from IDs.
- **Host versions.** Hosts are often older than Core, and newer after Core has gone back to its previous release. The connection carries a protocol number, and Core refuses only Hosts that are too old. `transport.HostProtocol` says what may change without raising it. Core upgrades sandboxes through Boat's own command channel, which works even if the Host does not. On personal Machines, Core reports an outdated Host and the owner runs the install command again. A Host cannot safely replace itself over the connection it depends on.
- **Versions are pinned in one place each:** the provider programs in `core/internal/provider/versions.go`, Go and its libraries in `go.mod`, Node in `.node-version`, and npm packages in the lock files.
- **Commands:** `make dev` runs everything without accounts, `make check` is the PR check, `make fmt` formats.
- **Pieces.** `docs/pieces/<name>.md` lists a piece's paths and its "done". A PR names its piece, and a check fails if it touches other paths without declaring them in the PR text.

---

## 7. Testing and CI

| When | What | Blocks |
|---|---|---|
| Locally and on every PR: `make check` | See below | The PR. Target: under 2 minutes of wall-clock time, including setup. |
| After merging to main | All system tests and browser journeys, the race detector, builds for all platforms. Saves the cache for the next PRs. | Nothing. A red main is reported to the Manager, and fixed or reverted before other merges. |
| Every night | Live providers, Boat, installation on Linux and macOS | Nothing. Results go to the Manager. |

**The PR check is one job:**

1. `gofmt`, `go vet`, and `go test ./...`, which includes the architecture check. **Go's test cache already skips every package a change does not affect**, so no special tool is needed. The job starts from the cache that main last saved.
2. One smoke test with the real programs, if Go code changed: send a message, run a command, get the reply. This is the only test that always runs with Go changes. It catches wiring mistakes that no module test can see.
3. If `web/` or `core/api/` changed: check the generated types, type-check, run the unit tests and build.
4. The piece check.

A newer push cancels the older run.

**Measured on GitHub's runners with the skeleton:** about 40 seconds from the push to the result, for a change in `store` and `web`. 13 of them are `make check`, the rest is waiting for a runner, fetching the 142 MB cache and setting up Go and Node. With an empty cache it takes 1 minute 50 seconds, most of it for compiling SQLite.

**Expected as the code grows:** on the old code, limited to two CPUs, a change to `agents` or `store` took about 20 s to build and test, and a test with the real programs 6 s.

**Cut because they don't earn their time on a PR:** the race detector (over two minutes for `agents` alone), `staticcheck`, ESLint, formatting checks for web, browser tests, builds for other platforms, and a separate step for generated Go code.

**What keeps tests fast**

- Modules are tested alone with a real SQLite file and the real modules below them. Only four things are faked: the provider session, the Host session, Boat and GitHub.
- Schedules and timeouts use simulated time (`testing/synctest`). An hour of timers against a real database ran in 0.28 s.
- System tests have their own directories and sockets and run in parallel. Today's 53 pass one after another in 2 min 49 s. Split over 8 processes they took 35 s, but `TestNativeToolsRestart` failed. The cause is not known, so the join piece must look at it when it carries that test over.
- Crash tests stop Core at **named points**, before and after commits and before and after each outside call, instead of hoping that a kill lands in the right place.

---

## 8. What to drop

"Checked" means the inventory confirms that neither the web client nor `tools` uses it.

| Drop | Why, and what remains | IDs |
|---|---|---|
| **Approved by the owner** | | |
| Agents outside a project | Checked: operator routes only | HTTP-26, RUN-64, part of RUN-61 |
| "Fast" speed setting | Checked: every agent already runs at standard speed. Every run still asks the provider for standard speed. | part of AC-16 |
| Installing over SSH, or locally from Core | Checked: operator route only. The install command for personal Machines remains. | part of VM-21, HTTP-13 |
| Operator routes that nothing uses: file find, search, watch and editing, port watch, test routes for commands, owner routes for events and automations | Checked. Agents keep events and automations through `tools`. Adding a route later is small, because the function exists. | VM-55–56, HTTP-18–21, HTTP-34 |
| 23 more operator routes that nothing in the new system calls | Approved by the Manager on 30 December 2026. [Dropped](pieces/dropped.md) lists them, and what does the same for an agent or a person. | HTTP-23, parts of HTTP-13, 16, 25, 30, 32, EV-47 |
| Withholding a resource from the Manager, in part or in whole | Approved by the Manager on 30 December 2026. It was possible only through an operator route: the app always gave both rights, and so did a Manager that added a resource. | parts of EV-32, EV-34, HTTP-32 |
| The Dictate button | It only says that dictation is unavailable | part of UI-34 |
| **Follows from the fresh start** | | |
| Upgrade code, old message and input formats, old Host versions, `/workers/` and `th-` links | | AC-02, RUN-26, EV-21, EV-58, HTTP-28 |
| **Unused or replaced** | | |
| Manual compaction, the two unused Host calls | Automatic compaction stays | AC-28, HTTP-85 |
| Raw TCP, the development `tools` socket, routes the web client never calls | | parts of HTTP-02, 04, 51, 53, 65, 71 |
| Separate notice lists for limits and failed setups | The same facts are on the member's status, durably, and appear in `changes` | parts of RUN-49, HTTP-26, 30 |

**Changed, not dropped.** Core creates a "Default" project after setup today (HTTP-50). The **Create project** screen takes that over. The two cleanup tables go, but a Machine still has a durable "removing" state that is repeated until Boat confirms.

### Faults not to copy

| Fault | Fix |
|---|---|
| `dashboard/preview.go:122` checks `Service-Member` and `servicemember`, a side effect of the Worker to Member rename, so previews no longer block service workers | Check `Service-Worker` and `serviceworker`, with a test. I searched that commit's added lines for similar browser and protocol names and found only these two. |
| Preview redirects may switch from HTTPS to HTTP (VM-62) | Keep the scheme |
| A retried sandbox creation may use a changed template (VM-19) | Store the resolved template before the first request |
| Repeating a project creation ignores a changed request (HTTP-62) | Compare the digest |
| Any result file wakes the Machine to look for images, even the PID file (VM-50) | Only marked images |
| The Member prompt offers people a terminal and previews that the client does not have (RUN-67) | Correct the prompt |
| People's message data includes paths on the recipient's Machine (RUN-34) | Leave them out |
| Large uploads have a shorter deadline in Core than in the client (HTTP-71) | One deadline |
| `web/src/timezones.test.ts` fails on Node 24.22.1 (expects `Europe/London`) | Fix the test |
| The Codex adapter hashes the CLI version into its profile policy, so an update locks out existing profiles | Keep the version out of it, with an upgrade test for every adapter |

---

## 9. The migration

Tests move with their code. A piece is done when its inventory IDs work, its carried-over tests pass or are listed as dropped with a reason, and `make check` passes.

**Step 1, one member:** the skeleton. **Step 2, four members at once, then one:** `host-link`, `provider`, `commands` and `loop`, then `join`. Each has a full brief in [pieces](pieces/). Step 2 ends with a scripted provider, a real Host and Core killed at every named point. It shows at most one execution per command, one stored message per key, an honest result everywhere and no replay. It then runs once with a real Claude account.

### Step 3

| Piece | Contents | Done, besides the above |
|---|---|---|
| **machines** | Boat, setup, power, removal, Boat key | A crash at each point never gives two sandboxes; live create, sleep, wake, delete |
| **accounts** | Sign-in, model list, grants check, limits, usage views | Each provider signs in through the API; removal during an uncertain turn is refused |
| **people** | Projects, members, subagents, grants, prompts, archive, removal, avatars | A failure at each step leaves nothing behind; an archived member reopened by a message while its automation fires ends in one consistent state |
| **messages** | Attachments, history, read marks, model change on send | A lost reply after uploads were consumed returns the first message; an attachment waits for a sleeping Machine |
| **loop-waits** | Limits, retry delays, problems of subagents | A late limit answer cannot affect a switched agent |
| **codex** | Adapter and contract suite | Scripted and live suites pass |
| **antigravity** | Adapter and contract suite | Scripted and live suites pass |
| **loop-transfer** | Handoff, compaction, archive, export | Switching account and back keeps the history; a crash during publishing leaves a whole file |
| **github** | Sign-in, refresh, tokens for commands | A command clones a private repo; a lost refresh shows "reconnect" |
| **hosts** | Install links, installer, packages, install and rollback | A clean Linux installs with one command; an unused link stops working when its device is removed |
| **events** | Journal, working and idle, `event` commands | No gap or repeat across a restart |
| **automations** | Timers, schedules, event triggers, webhooks | Downtime follows EV-18; one delivery gives one firing |
| **resources** | Registration, grants, calls, revocation | After a refresh, an unchanged grant can call the new tool; a call prepared before the refresh is refused |
| **network** | Exposures, proxy, startup scripts | Two Machines talk through an exposed port; closing it ends the connection |
| **templates** | Drafts, builds, snapshots | A build is never repeated after a crash; clearing waits for an allocation |
| **workspace** | Terminals, ports, preview connection in Core | Reassigning the Manager's Machine ends access to the old one |
| **gateway** | Pairing, devices, sessions, route list | An operator route is unreachable; removing a device closes its open terminal |
| **previews** | Hostnames, tickets, cookies, proxy | Service workers are blocked; a borrowed Machine's old cookie does not work in another project |
| **web-base** | Pairing screen, navigation, change stream, components | Dropping any single event still ends in the right screen |
| **web-chat** | Sidebar, conversations, composer | Browser journeys for UI-32–46 |
| **web-start** | Setup and new project | Two tabs finishing setup give one project and one Machine |
| **web-account** | Account settings, devices, sign-in screens | Browser journeys |
| **web-project** | Project settings | Browser journeys |
| **web-pane** | Terminal and browser pane | Browser journeys |
| **deploy** | Release build, installers, Caddy, systemd, backup | A clean server installs with one command; a failed upgrade returns to the previous version |

### What can really run at the same time

Shared directories and merges limit us more than the number of pieces. `loop-waits` and `loop-transfer` share `loop`. `templates` follows `machines`. `people` and `messages` both add to `workflows`, one file per operation.

| When | Can start | Why |
|---|---|---|
| Alongside step 2 | gateway, web-base, github, deploy | They need only the skeleton. Nothing step 2 may teach us changes them much. |
| Straight after step 2 (up to 10) | machines, accounts, people, messages, loop-waits, codex, antigravity, hosts, events, web-chat | Separate directories, contracts proven |
| Then | loop-transfer, automations, workspace, resources, network, templates, web-start, web-account, web-project | Most need one of the pieces above. Resources, network and workspace only wait for a free member. |
| Last | previews, web-pane | Need gateway and workspace |

I recommend at most eight to ten pieces at once. Beyond that, reviews and merges become the limit.

**With fewer members, in this order:** gateway, web-base and deploy first, then (1) accounts, people, machines, messages, web-chat, loop-waits; (2) loop-transfer, github, web-start, codex, antigravity, web-account, hosts; (3) events, automations, workspace, web-pane, previews, templates, web-project; (4) resources, network. After group 2 we can use the new system for our own work.

Shared files are `app`, the dependency table and `go.mod`. Changes to them go through the architecture lead as small separate PRs.

**Step 4.** Go through the inventory line by line, run the live suites and a long run with many agents, install beside the current system, use it for real work, then switch.

---

## 10. What the owner decided

- **Scope:** a fresh database with nothing to preserve, one Core per user, and the web client in this repository. What users can do today stays, unless section 8 lists it. Antigravity stays.
- **Switching over:** the new version runs on its own server beside the current one, and we use it for a while before we switch. Projects and conversations do not come along. Everyone signs in to providers and GitHub again, pairs browsers again and reruns the install command on their own Machines.
- **Tests with real accounts:** test accounts and a Boat key may be used.
- **Drops:** everything in section 8.
- **First project:** setup leads into the normal **Create project** screen.
- **Versions:** the latest stable provider programs and Go. [provider-versions.md](provider-versions.md) has the details.
- **Bugs** in the old code are fixed as the code is carried over.
- **Reviews and CI:** one light review per pull request, and one short required check.

---

## 11. Riskiest choices

**Replacing the single lifecycle lock.** Today `Service.mu` is taken in 60 places in 25 files. I replace it with the single writer, the owners in section 3 and one driver per turn.
*Wrong if* the barrier tests in step 2 find a state without an owner, or members start adding locks that span modules.
*Then* that state gets an owner and a generation number. One lock per agent would not help, because the hard cases involve several agents or an account.

**One writer for everything.**
*Wrong if* a run with 100 busy agents shows writes waiting over 50 ms at the 99th percentile.
*Then* first look whether the time goes into commits or into the writes themselves. Shared commits solve the former. For the latter, shorten the slow writes and move fixed bytes to files. Splitting the transcript from its inputs is not an option, because they must commit together.

**Gateway apart from Core.**
*Wrong if* Gateway needs to know what a member or agent is, or most API changes need Gateway changes.
*Then* both can run in one program behind the same route list.

---

## 12. Inventory coverage

Every one of the 448 entries belongs to exactly one [piece](pieces/), or to [dropped](pieces/dropped.md). A test in `dev/pieces` checks this. The `deploy` piece has no entries, because the inventory covers installation under `hosts`. Where a piece keeps an entry but drops part of it, section 8 says which part.

---

## 13. Answers to the critique

| Point | Answer |
|---|---|
| 1. Don't forward the whole socket | **Accepted.** Route audiences, two sockets, project-scoped browser routes, and assignment checked on every preview connection. **Rejected in part:** install links stay in Core. Otherwise every other front door would have to rebuild enrollment, and a server without a browser could not enroll. The client label gives the same revocation. |
| 2. "Exactly one" is wrong | **Accepted.** At most one execution, with honest results. Crash points also surround outside calls. |
| 3. The writer does not replace all protection | **Accepted.** Owners table in section 3, and barrier tests with several agents in step 2. |
| 4. Client IDs are not enough | **Accepted.** Request keys with stored receipts, and one key for the first project. |
| 5. Keep `loop`, put authority below it | **Accepted.** `team` below, `workflows` above. An automation wake writes its message and input through `messages`. |
| 6. Don't hand out a bare session | **Accepted** as proposed. |
| 7. Constrain the writer | **Accepted.** The transcript fallback is withdrawn. |
| 8. Separate screen updates from the journal | **Accepted,** with a simpler form: one durable number per object instead of a log of changes and notice lists. |
| 9. No silent upgrade of personal Hosts | **Accepted.** |
| 10. Resource grant test | **Accepted.** |

**Other differences from the second proposal that I did not adopt**

| Idea | Why not |
|---|---|
| Gateway in front of Machines and webhooks | Restarting it would disconnect them. The critique agrees. |
| Owner name and avatar in Gateway | Every client needs them, and Core needs the timezone |
| OpenAPI contract | The Go types and route list already are the contract |
| Keep polling with event hints | The change numbers are durable, so a 60-second refresh is enough as a safety net |
| A new secret per command for `tools` | Today's pair already contains a random ID that is not shown in any view |
| File search and watches kept for operators | No caller |

**Adopted from it:** the sockets by audience, the request keys and receipts, authorization by channel, repair without inference, recording usage in the same transaction as the turn, the startup order, the three separate records, steering in the first real path, and the check on ownership and paths in CI.
