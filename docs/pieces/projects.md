# projects

Step 3. The project half of [people](people.md). The rules in [README](README.md) apply.

## Paths

- `core/api/projects.go`
- `core/api/owner.go`
- `core/internal/api/projects*.go`
- `core/internal/api/owner*.go`
- `core/internal/tools/project*.go`
- `core/internal/team/project*.go`
- `core/internal/team/owner*.go`
- `core/internal/team/sandbox*.go`
- `core/internal/team/schema/001.sql`
- `core/internal/workflows/project*.go`
- `core/internal/workflows/provisioning*.go`

## Inventory

CLI-37 to 38, CLI-66 to 68, CLI-70, VM-66 to 67, HTTP-29, HTTP-51, HTTP-59, HTTP-61 to 63.

The template parts belong to `templates`. `accounts` lists the models that a project can use; this piece edits the saved grants. `machines` owns the lifecycle; this piece handles its callbacks for Managers and members, including the notice to the creator.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A failure at each step leaves no orphan. Creation, assignment and the request receipt commit before allocation. Failures remain visible until explicit retry. Settings affect future reservations only.
