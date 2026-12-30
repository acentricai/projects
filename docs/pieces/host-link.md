# host-link

Step 2, in parallel with `provider`, `commands` and `loop`. The rules in [README](README.md) apply.

## Goal

A real `host` program connects to Core, proves who it is, and runs commands, terminals and file transfers that survive a restart of either side.

## Paths

- `internal/link/`
- `host/`
- `core/internal/hosts/`
- `core/api/hosts.go`
- `core/internal/api/hosts*.go`

## Contracts

```go
// core/internal/hosts
func (s *Service) Register(tx *store.Tx, key link.PublicKey) (id.Host, error)
func (s *Service) Machine(host id.Host) (link.Machine, error) // follows reconnects
func (s *Service) Ready(host id.Host) (generation int64, ok bool)
func (s *Service) Revoke(ctx context.Context, host id.Host) error
func (s *Service) Start(ctx context.Context, e Endpoints) error

type Endpoints struct {
    Tools   func(ctx context.Context, host id.Host, ln net.Listener) error
    Network func(ctx context.Context, host id.Host, ln net.Listener) error
}
```

- `link.Machine` is today's `rm:machine.go` without `Resources`, `ListCommands`, `Find`, `Search` and the watches.
- The Host's identity comes only from the authenticated session, never from a header or body.
- Registering is an operator route for now. Install links come in step 3.

## Carry over

| From | To | Notes |
|---|---|---|
| `rm:identity`, `rm:transport`, `rm:remote`, `rm:internal/{record,peertls,forward,connections}` | `internal/link` | Nearly as is. Remove relay, pairing and Unix routes from `sdk.go`, `routes.go` and `reconnect.go`. Keep `RevokeMachine`, which lives in `sdk.go`. |
| `rm:daemon` | `host/internal/daemon` | Remove `find`, `search`, `ignore`, `watch_*`, `subscription`, `port_events` and `resources*`, with their wire messages |
| `host/`, `core/cmd/machine-host/` | `host/` | `RunHelper` must run before argument parsing. Leave the old network probe behind. Keep the environment filtering in `environment.go`. |
| `protocol/`, `show/capture.go`, `show/image.go` | `internal/link`, `host/internal/show` | |
| `connections/` | `core/internal/hosts` | `hosts.json` becomes a table. Keep the rule that a missing or changed pin is refused. |

Two routes only: Core dials WSS (Boat), and the Host dials Core over WebSocket (everything else, including tests). Remove raw TCP in both directions. Add a protocol number to the handshake. An unsupported Host is refused with a clear status, not a broken connection.

## Inventory

CLI-01 to 04, VM-24 to 29, VM-51 to 52, VM-69 to 71, HTTP-02 to 03, HTTP-07, HTTP-14 to 15, HTTP-58.

## Tests to carry over

`rm:` tests for identity, transport, remote and daemon, without relay, search, watch and resources. From the harness: `connections/*_test.go`, `host/*_test.go`, `core/cmd/machine-host/*_test.go`, `TestMachineHost`, `TestCoreConnectivity`, `TestShowOffline`.

## Done

- A real Host process connects to a real Core over WebSocket and runs a command.
- The command keeps running while Core restarts, and its output continues from the last byte read.
- The command keeps running while the Host daemon restarts.
- A wrong key, a reused key and a browser `Origin` are refused.
- A terminal reattaches after a disconnect with its scrollback.
- An outdated protocol number gives a clear status.
- `host` builds for Linux and macOS on amd64 and arm64.
