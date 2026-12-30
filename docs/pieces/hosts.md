# hosts

Step 3. Install links, installer, packages, install and rollback. The rules in [README](README.md) apply.

## Paths

- `core/internal/hosts/`
- `host/`
- `deploy/host/`
- `core/api/hosts.go`
- `core/internal/api/hosts*.go`

## Inventory

VM-12 to 14, VM-20 to 23, HTTP-13, HTTP-55 to 57.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A clean Linux installs with one command; an unused link stops working when its device is removed.
