# subagents

Step 3. Part of [people](people.md): role prompts and one level of delegation. The rules in [README](README.md) apply.

## Paths

- `core/internal/team/prompts/`
- `core/internal/team/instructions*.go`
- `core/internal/team/subagent*.go`
- `core/internal/workflows/subagent*.go`
- `core/internal/tools/subagent*.go`

## Inventory

CLI-59 to 64, RUN-01 to 06, RUN-67.

## Done

- These entries and the subagent part of RUN-61 (indexed under people) work, with old tests carried over or listed as dropped with the reason.
- Creation with a brief is atomic. Children inherit the family assignment but keep their own choices and admission gates. Reopening a member never reopens an independently archived child.
