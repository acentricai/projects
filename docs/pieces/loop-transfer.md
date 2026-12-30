# loop-transfer

Step 3. Handoff, compaction, archive, export. The rules in [README](README.md) apply.

## Paths

- `core/internal/loop/`
- `core/api/transcript.go`
- `core/internal/api/transcript*.go`
- `core/internal/tools/transcript*.go`

## Inventory

CLI-21 to 22, RUN-50 to 60, HTTP-27.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Switching account and back keeps the history; a crash during publishing leaves a whole file.
