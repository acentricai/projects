# people

Step 3. Projects, members, subagents, grants, prompts, archive, removal, avatars. The rules in [README](README.md) apply.

The [subagents](subagents.md) piece owns prompts and the subagent commands, including the subagent part of RUN-61. The standalone part is dropped per the architecture.

## Paths

- `core/internal/team/`
- `core/internal/workflows/`
- `core/api/projects.go`
- `core/api/members.go`
- `core/api/owner.go`
- `core/internal/api/projects*.go`
- `core/internal/api/members*.go`
- `core/internal/api/owner*.go`
- `core/internal/tools/project*.go`
- `core/internal/tools/member*.go`
- except `core/internal/team/prompts/`
- except `core/internal/team/instructions*.go`
- except `core/internal/team/subagent*.go`
- except `core/internal/workflows/subagent*.go`

## Inventory

CLI-37 to 38, CLI-44 to 47, CLI-50 to 58, CLI-66 to 70, RUN-61 to 62, RUN-65, VM-66 to 67, HTTP-29 to 30, HTTP-51, HTTP-59, HTTP-61 to 63.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A failure at each step leaves nothing behind; an archived member reopened by a message while its automation fires ends in one consistent state.
