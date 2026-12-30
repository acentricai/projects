# network

Step 3. Exposures, proxy, startup scripts. The rules in [README](README.md) apply.

## Paths

- `core/internal/network/`
- `host/internal/network/`
- `core/api/network.go`
- `core/internal/api/network*.go`
- `core/internal/tools/network*.go`

## Inventory

CLI-13 to 14, EV-47 to 57, HTTP-08.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Two Machines talk through an exposed port; closing it ends the connection.
