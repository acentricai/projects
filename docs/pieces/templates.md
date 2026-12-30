# templates

Step 3. Drafts, builds, snapshots. The rules in [README](README.md) apply.

## Paths

- `core/internal/machines/`
- `core/api/templates.go`
- `core/internal/api/templates*.go`
- `core/internal/tools/template*.go`

## Inventory

CLI-39 to 43, VM-15 to 19, HTTP-81.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A build is never repeated after a crash; clearing waits for an allocation.
