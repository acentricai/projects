# web-start

Step 3. Setup and new project. The rules in [README](README.md) apply.

After setup, the client opens the normal **Create project** screen, and the owner creates the first project there. That first request uses the key `first-project`, so two tabs or a retry never create two. All later projects use a fresh key. Core creates nothing by itself.

## Paths

- `web/src/start/`
- `core/api/setup.go`
- `core/internal/api/setup*.go`

## Inventory

UI-05, UI-20 to 23, HTTP-44 to 45, HTTP-49 to 50.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Two tabs finishing setup give one project and one Machine.
