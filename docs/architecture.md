# Architecture

What the parts are, which rules hold between them, and why. A change of the architecture changes this file in the same pull request. What a module does exactly is in its `doc.go`, and [Contributing](../CONTRIBUTING.md) says where new code goes.

## 1. Parts

| Program | What it does | Runs on |
|---|---|---|
| `core` | Everything the product does: agents, Machines, commands, accounts, messages, automations. One API. Knows nothing about browsers, logins or public hostnames. | Your server |
| `gateway` | The door for browsers: pairing, sessions, the web bundle, compression, preview hostnames. Knows nothing about agents. | Your server, beside Core |
| `host` | Runs commands and terminals on a Machine. The same binary is `tools` and `show` there. | Every Machine |
| `web` | The React client. | The browser |

`core-dev` is Core with a scripted provider and crash points, for `make dev` and the system tests. It is never installed.

```
browser ──► Caddy ──► gateway ── client.sock ──► core ──► providers, Boat, GitHub, resource servers
              │                                   ▲ │
              └── /machine/*, /webhooks/* ────────┘ └──► host on each Machine
                  (inbound listener)              ▲
 administrator on the server ── operator.sock ────┘
```

| Core listens on | Who | What it serves |
|---|---|---|
| `client.sock` | Gateway | Routes for browsers, and a few that only Gateway's own code uses |
| `operator.sock` | Administrators on the server | Every route. Gateway runs as another system user and cannot open it. |
| Inbound, on loopback behind Caddy | Machines and webhooks | Connecting and installing a Machine, webhooks. Each route checks its own credential and gives no owner rights. |

Machines and webhooks do not pass through Gateway, so they keep working while it restarts. With Gateway and the web client stopped, agents, timers and GitHub keep working too.

**Terms.** A *Machine* is a computer that agents work on, a sandbox from Boat or a personal computer. The *Host* is our program on it. A *turn* is one run of a model until it stops. An *input* is something waiting for an agent: a message, a finished command, an alarm. *Steering* adds an input to a running turn. A *grant* allows a project to use an account and model, or a member to use a resource. A *topic* is a member that the owner works with directly. It becomes one when the two write to each other, and the state is the same on all devices.

## 2. Core's API

HTTP with JSON under `/v1`. Routes and types live in `core/api`. Gateway and the system tests import them, and `make types` writes the TypeScript for the web client.

**Every route says who may call it.**

```go
{Method: "POST", Path: "/v1/projects/{project}/members", For: Browser, Key: true}
{Method: "POST", Path: "/v1/projects/{project}/members/{member}/previews", For: Front} // Gateway's own code
{Method: "GET", Path: "/v1/commands", For: Operator}
```

- Core does not start with a route that has no audience.
- Gateway passes on only `Browser` routes. It answers 404 for the others itself and builds a clean request without cookies and proxy headers.
- `client.sock` does not serve `Operator` routes at all.
- The browser routes are listed in `core/api/testdata/browser-routes.txt`, so opening one is a visible line in the pull request.
- A browser names a project and a member, and Core finds the member's Machine itself. A browser never names a Machine for files, commands or tunnels. Everything open on a Machine ends when the member loses it.
- Terminals, ports and previews wake the Machine. So the web client asks for them only when somebody opens or reloads them, never to keep something on screen up to date.
- Each chat has its own right pane. A localhost link in a reply goes through that member’s preview route, not to the device reading the message. Switching chats detaches terminals without ending the shells. The client remembers the tabs, but keeps at most one page alive outside the current chat.
- An operator route exists only if something needs it: a diagnosis, a test with the real programs, or a repair for which there is no other way, such as stopping a Manager.

**Callers.**

| Caller | How Core knows | Rights |
|---|---|---|
| Owner | The request came through one of the two sockets | The owner's |
| Agent | An authenticated Host session, and a command on that Machine that Core started and that is still running | Its role's, checked again when the operation runs |
| Machine | Its enrolled key | Connecting, private networking |
| Webhook | The automation's secret | Firing that automation |

Core turns this into a `team.Caller`. Its zero value is refused everywhere, and it is never read from JSON.

**Client label.** Gateway adds the ID of the paired device as the header `Projects-Client`. It gives no rights. Core stores it with pending sign-ins and unused install links, so that only that browser sees them, and forgets them when the device is removed.

**Retries.** A request that costs money or has an effect carries a key (`Key: true`). The same key with the same request returns the first result, also after a restart. With another request it is refused. The stored result outlives the object, so repeating the creation of a deleted member does not buy another Machine. Edits carry the revision they are based on, and a stale one is refused with the current object. The first project of an installation always uses the key `first-project`, so two tabs that finish the setup create one project.

**Changes for the screen.** `GET /v1/changes` is one stream of server-sent events. Behind it is a table with one row per object and the number of its latest change, written in the transaction of the change. The client continues from its last number and reads what has changed. Lists carry the number they were read at in the header `Projects-Change`, so a client opens the stream without reading them twice. What Core knows only in memory, such as what an agent does right now, is announced without a new number, and a client that was away misses it. So everything on screen is also read again every 60 seconds and after each reconnect. This is separate from the project journal in section 4.

## 3. Modules inside Core

| Module | Responsibility |
|---|---|
| `store` | Database, single writer, process lock, stored results of requests |
| `events` | Project journal, and the change numbers for screens |
| `provider` with `codex`, `claude`, `antigravity` | One conversation with a provider: turns, steering, compaction, recovery, sign-in |
| `accounts` | Provider accounts, sign-in, model list, usage and limits. Lends a provider for a checked choice. |
| `hosts` | Enrolled Hosts, their keys and live sessions, Host packages, install links |
| `places` with `boat`, `computer` and `personal` | Connections and credentials. What Core needs from a place that supplies Machines, such as a computer or an account at a service for sandboxes: seven operations, the tests that every kind passes, and stand-ins |
| `machines` | Reserving, setting up, waking, updating and removing Machines. Templates. |
| `commands` with `bash` | Running a command at most once and delivering its result |
| `team` | Who exists and what they may do: owner, projects, members, subagents, assignments, grants. Which members are topics. |
| `loop` | An agent's inputs, turns, waits and transcript |
| `messages` | Conversations, attachments, read marks |
| `resources` | External tool servers and who may use them. The Manager may use every resource of its project and grant it to members. The owner's address and credential stay hidden from it. |
| `network` | Private networking between the Machines of a project |
| `automations` | Timers, schedules, event triggers, webhooks |
| `github` | The GitHub connection, and tokens for commands |
| `workflows` | Operations that change several modules together |
| `tools`, `api` | What an agent can do, and what the owner can do. They translate and call. |
| `app` | Builds and starts everything |

Below all of them are `id` (typed IDs), `problem` (the few kinds of errors a caller can act on, which become the error codes of the API) and `fault` (named crash points, armed only by tests and `core-dev`).

**The rules:**

- **Imports go one way.** `dev/archcheck/modules.go` lists what each module and program may import, and no more than it needs.
- **Every table has one owner.** No other module names it in SQL. Foreign keys may point down. When existing data moves, a schema file may also read tables of a module that its own may import, and add rows to them, because that has to happen in one transaction.
- **A module gets what it calls when it is constructed, and what calls it back when it starts.** `loop` receives its tools at start, for example. A constructor starts no workers.
- **Only its own package knows a kind of place.** Everybody else uses the operations of `places.Service` and never asks which kind it is, so another service for sandboxes is one more directory below `places`. What only some kinds can do is an interface of its own there, such as `places.Templates`. Core wires the adapters at startup. Each Machine and template records its place, whose identifier survives renames and credential changes.
- **Authorization is in `team`, below `loop`.** `team.Resolve` answers who is calling, in which project and role. `team.Route` answers whether one may write to the other. Every module can ask, inside its own transaction. The Manager creates members, a member creates subagents, and a subagent creates nobody.
- **`workflows` has no life of its own:** no SQL, no goroutines, no state. For example, a message to an archived member reopens it, changes its model, stores the message and queues the input, all in one transaction. A rule about one module belongs in that module.
- **`api` and `tools` call the same functions,** so there is one implementation of each operation.

`dev/archcheck` runs as an ordinary Go test and enforces the first two, the one about `workflows`, and that every module has a `doc.go`. It reads SQL in string literals, so table names must not be assembled at run time.

**There is no global lock.** Each state that must survive slow work has one owner:

| State | Owner | Protection |
|---|---|---|
| Account used by a running or uncertain turn | `accounts` | A lease until the turn is settled. Removing the account is refused meanwhile. |
| Machine being set up, updated or removed | `machines` | A state and a generation number. New leases are refused. |
| Template used by a new sandbox | `machines` | A lease on the snapshot. Clearing waits for it. |
| Choice of a running turn, against the saved next choice | `loop` | Stored on the turn |
| Cancelling a turn | `loop` | By turn, never by agent, so a late cancel cannot hit the next turn |
| Late answer about a limit | `loop` | A token of the wait, checked again before writing |
| Transcript file being written | `loop` | One writer per agent until the rename. Removal waits. |
| Overlapping tool calls in one turn | `loop` | A lock inside the driver of that turn |
| Port being exposed | `network` | Generation number |

After any slow step, the code checks the revision or generation again inside the transaction.

## 4. State

**One SQLite database** holds everything Core knows. Outside it are only provider profiles, Core's private key, attachment files and Host packages. Gateway has a small database of its own. Losing it means pairing browsers again. A cold backup stops both programs and copies their state together. The [daily backup](../deploy/README.md#daily-and-manual-backups) takes separate SQLite snapshots and copies the files without stopping either program.

**One writer.** Writes queue and run one at a time, without network, provider or Machine calls inside. Writes that wait at the same moment share one commit, and each still succeeds or fails alone. With 100 agents starting at once, that brought the 99th percentile of the wait on a slow disk from 190–1,240 ms down to 26–69 ms. `store` logs a write over 100 ms, and a test with one over a second fails. Reads do not wait for writes. `store` keeps constant statements prepared, so write SQL as a constant with parameters.

**The project journal** holds the 11 public event types that agents and automations see. It is not the screen's list of changes: those would wake automations for the wrong reasons.

**Three records stay separate:** what participants wrote (`messages`), what was delivered to an agent (`inputs`), and what the model saw and did (`transcript`).

**A project can move to another Core one day,** with everything that belongs to it. Nothing does that yet, but three rules keep it possible, and a test in `core/internal/app` checks them for every table:

- **Each table belongs to a project or to Core.** Accounts, computers and settings of the owner belong to Core. Members, messages, files, commands and schedules belong to a project.
- **Between the two there are only IDs,** which are random. A number means something only on this Core.
- **Numbers that people and agents use count per project,** such as the m42 of a message. Other numbers only keep the order, so another Core can give them out anew.

**Conventions.** Times are milliseconds since 1970, in columns named after what happened. Paths of Core's own files are not stored, because they follow from IDs.

### After a crash

Save the intent, act, save the result. **Only a new record may cause an outside action.** After a restart Core looks, and does not repeat.

| Action | What Core does after a crash |
|---|---|
| Command | No record: it never started. Only the original dispatcher may retry, and only if it knows no request was written. After a crash or an ambiguous send, ask the Host by ID and never send again. "Lost" means the online Host cannot find the ID or account for its supervisor. A crash just before sending can still lose a command, and the agent is told. |
| Model turn | Mark it uncertain and inspect the provider's session without running a model. Finish it if the evidence is complete. Otherwise roll it back if the provider allows, and tell the agent what may already have happened. If neither works, stop and offer to continue without the turn. Core never decides that by itself, because an answer may be lost. |
| Steering | Settled with the turn it was tied to |
| Boat sandbox | Same request key and same body, including the template. After 23 hours only search by private label, and never create again. |
| Sandbox setup | Rejoin the same command. A failed script is repeated only when someone asks. |
| Host update | Continue from the saved step, or put the previous Host back |
| Automation | The firing and the command are recorded together, then as for commands |
| Result of a background command | Fetch the output, then store the input and the acknowledgement together |
| Attachment copy | A destination that already exists counts as done, so an agent's edits are not overwritten |
| Removing a Machine, revoking a resource | Repeated until confirmed |
| GitHub token refresh | The old token works once. If the reply is lost, the owner is asked to reconnect. |

**Startup order:** take the process lock, apply schemas, find the topics among the members that a release without them has left, restore leases for unfinished commands, mark running turns uncertain, install all handlers, then accept connections and start workers. An offline Machine delays only its own work.

### When an agent forgets to reply

Nobody sees the final response of a turn, but some models put their answer there. If a committed turn took in a direct message from the owner and the agent has not sent the owner anything since the model got it, Core gives the agent one more turn with a reminder. It is stored together with the commit, so there is at most one for each message, also after a crash. Core never sends the final response itself, because it is often only "Waiting for results".

**The reminder waits for work that began after the message:** a background command, or a subagent that the agent wrote to. Core looks again at the end of the turn that receives the result, and when a subagent finishes a turn, because it may not report. Older work does not count, because a development server can run for days.

### When a provider fails

- **An account is refused while a turn runs:** Core still settles the turn, so the agent can go on with another account. Only if that fails is the turn offered as stuck.
- **An account is busy,** because its runtime is replaced or somebody signs in: that is no failure. Core tries again every 2 seconds.
- **A login is refused without a reason,** as Claude does, both for a revoked login and while its login server is down (`provider.ErrLoginRefused`): Core tries again for about two minutes, and only then asks for a sign-in. A restart does not change the number of tries. If the program says that the login server is down (`provider.ErrLoginServer`), that is an ordinary failure, and Core goes on trying.
- **A worker dies:** the turn ends as uncertain, and other agents on the account go on. The account's runtime is replaced only when it can serve no session any more (`provider.ErrRuntimeLost`).
- **An input cannot be sent at all,** such as an unreadable image (`provider.ErrInvalidInput`): the agent gets a notice in its place, and the messages after it are not blocked.
- **A limit is reached:** the agent waits for the reset, and Core looks again before it goes on.
- **A member stops** on an error, a sign-in or a usage limit, or its Machine could not be prepared: the Manager gets one notice, whoever started the member, because the owner sees only the members that they work with. Another attempt with the same result is no new stop. There is no second notice about the same problem while the first one is unread. A Machine that fails again after somebody has retried is a new failure. The notice waits while the Manager is stopped itself. Only about a limit it gets none then, because the member goes on without it.

## 5. Versions

**The programs are released together, but data and Hosts meet other versions.** A failed upgrade returns to the previous release and keeps the live databases, because restoring them could repeat commands or paid turns. Every upgrade first changes a copy of Core's database, while the running release goes on. If the previous release can't read the changed data, nothing goes back by itself, and [the installer](../deploy/README.md#recovery-and-backups) says how to do it.

**Schema files** are numbered per module, `schema/001.sql`. They are frozen since 30 December 2026, also those of Gateway:

- Never edit or remove a file. Add the next number. `make check` fails otherwise.
- **If possible, the previous release can read and write what the new one leaves behind,** so that a failed upgrade can be taken back. New tables, new indexes, and new columns that are nullable or have a default are fine.
- **Until the first public version, a file may also break with that,** such as by replacing a table. Then its first line is `-- data: 2`, with the next number over all modules. A version refuses a database with a higher number than it knows. The pull request says what happens to existing data, and a test shows it with rows from before. Foreign keys are off while such a file runs and are checked at its end.
- JSON in a column follows the same rules: a field may be added. Renaming or removing one, or giving it another meaning, breaks with the previous release. This holds for all stored Go types: transcript events, inputs, the state of commands and Hosts, templates, automations.

**On a shared computer,** the connection (`host/internal/connection`, in the same binary) supervises one Host per member. The local user allows a Core on this computer; each Host still trusts just its own Core. Separate folders, keys and command records prevent mix-ups, not access: all processes run as the same user. The connection keeps its own state, separate from a standalone Host installation.

The active set is recorded before launching. A Host crash restarts that Host. A connection crash leaves the Hosts running until the new connection replaces them. With `host connection -stop-with-parent`, the launcher holds the write end of the connection’s stdin pipe. EOF stops the connection like SIGTERM. Replacement leaves durable command supervisors alone; quitting or revoking a Core also stops its supervised commands, not programs deliberately detached from them.

One loopback listener serves `/connection` and `/hosts/{machine}`. A WebSocket carrying a browser Origin is never accepted. `internal/link/computer` uses authenticated transport streams and its own protocol version for Core’s control requests. References are opaque and local to the authenticated Core. The connection forwards Host streams to private sockets without terminating Host encryption. Only the local `connection.sock` in the private state directory accepts grants and revocations.

The member folder is the default working directory; `HOME` and `~` still refer to the person’s home. A Machine keeps its folder and ten consecutive ports while stopped; `PORT` names the first. Only listeners attributable to its commands or terminals appear in its list. Removal deletes a folder only when it was created by this connection, is still identifiable without following symlinks, and is not shared. Otherwise removal leaves the folder alone.

The launcher supplies Core with `-connection` and `-connection-key` together. They register one automatic place for this computer. Starting without them leaves an existing place away. Core uses its Host identity with the connection key pinned in advance; only a local grant allows it in. Startup does not need that grant.

Core's `places/computer` uses this link. The ID of a Machine at this place is Core's opaque key for it. Only creation supplies a folder: relative names are below `~/Acentric`, and absolute paths stay even if the connection had to create the directory. Install passes the running Host's own key and address to Core for acceptance. The connection supplies the Host version; there are no templates.

Starting an existing Host replaces its lease, even with a shorter one. A renewal without a wake leaves a stopped Host alone. The connection retires it after expiry when neither commands nor terminals hold its activity lock. A local `awake on` preference asks the operating system to inhibit sleep while there are active Hosts. The default is off.

**Hosts** are older than Core until they are updated, and newer after Core has gone back to its previous release. The connection carries a protocol number, and Core refuses only Hosts that are too old. `transport.HostProtocol` says what may change without raising it.

- On a sandbox, Core updates the Host through Boat's own command channel, which works even if the Host does not. It waits until nothing runs there, and puts the old Host back if the new one does not start.
- On a personal Machine, Core reports an outdated Host, and the owner runs the install command again. Core never changes a program there by itself.

**Pinned versions** have one place each: provider programs in `core/internal/provider/versions.go`, Go and its libraries in `go.mod`, Node in `.node-version`, npm packages in the lock files. `provider.ProgramsFor` combines the platform downloads in `programs.json` and the Claude lock file with `sizes.json`. `internal/runtimes` uses only this release data, not Core or accounts. `accounts` asks it to install a missing program before creating a sign-in profile. The download belongs to the login, not to an open page. Only the initiating client sees progress. [Contributing](../CONTRIBUTING.md) has the steps for raising a provider version.

**The list of a version** (`internal/release`) is what a build publishes and what the launcher reads: one file for each channel, signed with `minisign`. It has the archive and the provider programs for each system, with addresses, sizes and checksums, and the newest data that the version can read. Nothing of a version runs before the signature and the checksum have been checked. `releasetest.Run` tests a published list, and `releasetest.Site` stands in for one. The installer in `deploy/` does not use it yet.

**The launcher** will replace that installer. It starts Core and the connection on a computer, keeps them running and updates them. Nobody needs root for it. Its local address (`internal/launcher`) is a private Unix socket, used by `projects` and later a window. The supervisor persists whether to run and holds a separate input pipe for each child. Even if the launcher dies, those pipes close and both children release their locks. Command supervisors survive. An explicit stop instead asks the connection to quit, ending its commands. The local address also lets people open a browser signed in and allow a Core to use this computer. Agents have no way to that address through Core, because the last one is a yes that only a person on the computer gives. `launchertest.Run` tests a launcher, and `launchertest.New` stands in for one.

## 6. Repository and checks

```
core/api/             routes with audiences, request and response types, error codes
core/cmd/             core and core-dev
core/internal/        the modules of section 3
gateway/  host/       the other two programs
internal/runtimes/    download and verify pinned provider programs, independent of accounts
internal/release/     the signed list of a version, between the build and the launcher
internal/launcher/    the launcher's local address
launcher/             supervisor for Core and the connection
internal/link/        identity, transport and messages shared by core and host
web/                  React client; src/api/generated.ts is made from core/api
deploy/               release build, installer, Caddy, systemd, backup
test/                 tests of the real programs together
dev/                  architecture check, type generation, make check, make dev
```

It is one Go module, and Go's `internal` rule keeps Gateway and the Host out of Core.

| When | What | Blocks |
|---|---|---|
| Locally and on every pull request: `make check` | `gofmt`, unchanged schema files, `go vet`, `go test ./...` with the architecture check, one test with the real programs. For `web/`: types, unit tests, build. | The pull request. Target: under two minutes. |
| After merging | `make system`, browser journeys, the first hour of a new user in a browser with the real programs, `make contract` (adapters against the real provider programs with a scripted model), `make race`, builds for every platform | The next merges, if it fails |
| By hand | The release workflow. It builds the release, installs it on a clean server and lets an upgrade fail there. | The release |

Go's test cache skips every package that a change does not affect, so no other selection is needed.

**How tests are written.** A module is tested with a real SQLite file and the real modules below it. Only the provider, the Host, Boat and GitHub are faked. Schedules and timeouts use simulated time (`testing/synctest`). Crash tests stop Core at named points before and after each commit and outside call, instead of hoping that a kill lands in the right place. System tests have their own directories and sockets and run in parallel. They do what a person or an agent can do.

## 7. Choices that could turn out wrong

| Choice | Wrong if | Then |
|---|---|---|
| One owner per state instead of one lifecycle lock | A state has no owner, or locks appear that span modules | Give it an owner and a generation number. One lock per agent would not help, because the hard cases involve several agents or an account. |
| One writer for everything | With 100 busy agents, writes wait over 50 ms at the 99th percentile | Shorten the slow writes and move large fixed bytes to files. The transcript cannot be split from its inputs, because they commit together. |
| Gateway apart from Core | Gateway has to know what a member or agent is, or most API changes need Gateway changes | Run both in one program behind the same route list |

**Rejected:**

- *An OpenAPI document as the source:* a second description of the same types.
- *`tools` calling the owner's API:* agents would need tokens on their Machines.
- *Gateway in front of Machines and webhooks:* they would drop whenever it restarts.
- *Owner name and avatar in Gateway:* every client needs them, and Core needs the timezone.
- *Feeding the screen from the journal, or only polling:* see section 2.
