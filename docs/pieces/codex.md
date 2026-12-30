# codex

Step 3. Adapter and contract suite. The rules in [README](README.md) apply.

[provider-versions.md](../provider-versions.md) has the exact changes for the pinned version, and the first signed-in test to run. A new version must never lock out existing profiles or sessions: the version must not be part of the profile policy, and the upgrade test of the contract suite must pass.

## Paths

- `core/internal/provider/codex/`

## Inventory

SDK-11.

## Done

- The inventory entries above work, and their old tests are carried over or listed as dropped with the reason.
- Scripted and live suites pass.
