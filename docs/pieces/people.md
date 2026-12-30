# people

Step 3. Members, subagents, prompts, archive, removal and the owner’s activity view. [Projects](projects.md) owns project creation, settings, deletion, grants, Machine defaults and hooks, owner settings and avatars. The rules in [README](README.md) apply.

## Paths

- `core/internal/team/`
- `core/internal/workflows/`
- `core/api/members.go`
- `core/internal/api/members*.go`
- `core/internal/tools/member*.go`
- `core/internal/tools/subagent*.go`

## Inventory

CLI-44 to 47, CLI-50 to 64, CLI-69, RUN-01 to 06, RUN-61 to 62, RUN-65, RUN-67, HTTP-30.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- A failure at each step leaves nothing behind; an archived member reopened by a message while its automation fires ends in one consistent state.
