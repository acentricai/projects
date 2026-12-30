# people

Step 3. Members, subagents, prompts, archive, removal and the owner’s activity view. [Projects](projects.md) owns project creation, settings, deletion, grants, Machine defaults and hooks, owner settings and avatars. The rules in [README](README.md) apply.

The [subagents](subagents.md) piece owns prompts and the subagent commands, including the subagent part of RUN-61. The standalone part is dropped per the architecture.

## Paths

- `core/internal/team/`
- `core/internal/workflows/`
- `core/api/members.go`
- `core/internal/api/members*.go`
- `core/internal/tools/member*.go`
- except `core/internal/team/prompts/`
- except `core/internal/team/instructions*.go`
- except `core/internal/team/subagent*.go`
- except `core/internal/workflows/subagent*.go`

## Inventory

CLI-44 to 47, CLI-50 to 58, CLI-69, RUN-61 to 62, RUN-65, HTTP-30.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A failure at each step leaves nothing behind; an archived member reopened by a message while its automation fires ends in one consistent state.
