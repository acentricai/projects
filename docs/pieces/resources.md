# resources

Step 3. Registration, grants, calls, revocation. The rules in [README](README.md) apply.

## Paths

- `core/internal/resources/`
- `core/api/resources.go`
- `core/internal/api/resources*.go`
- `core/internal/tools/resource*.go`

## Inventory

CLI-15 to 16, CLI-34 to 36, EV-31 to 46, HTTP-32 to 33, HTTP-64.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- After a refresh, an unchanged grant can call the new tool; a call prepared before the refresh is refused.
