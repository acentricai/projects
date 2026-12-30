# machines

Step 3. Boat, setup, power, removal, Boat key. The rules in [README](README.md) apply.

## Paths

- `core/internal/machines/`
- `core/api/machines.go`
- `core/internal/api/machines*.go`
- `core/internal/tools/machine*.go`

## Inventory

CLI-48 to 49, RUN-66, VM-01 to 11, HTTP-16, HTTP-48, HTTP-52, HTTP-80.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A crash at each point never gives two sandboxes; live create, sleep, wake, delete.
