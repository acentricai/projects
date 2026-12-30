# Provider pins for `acentricai/projects` • 30 December 2026

**Use the latest stable versions of the five named artifacts for the fresh monorepo.** Keep exact version checks and require signed-in tests before rollout, especially for Antigravity. No need to migrate pre-launch profiles. Before creating the first real profile, remove the CLI version from Codex’s policy bytes and finish the planned removal of Fast.

| Artifact | Today → recommended | Why |
|---|---|---|
| [Codex CLI](https://github.com/openai/codex/releases/tag/rust-v0.180.0) | 0.179.0 → **0.180.0** | Pre-turn compaction now budgets for the incoming prompt; confirmed on the wire. No required app-server RPC changes. |
| [Claude Agent SDK](https://github.com/anthropics/claude-agent-sdk-typescript/releases/tag/v0.3.358) | 0.3.355 → **0.3.358** (bundled Claude Code **2.1.358**) | Low-urgency patch; no identified bridge change or reason to start behind. Not a fix for tool steering. |
| [MCP `@modelcontextprotocol/sdk`](https://registry.npmjs.org/@modelcontextprotocol/sdk/latest) | **1.32.3** → same | Latest of this package, satisfies the Claude SDK’s `^1.29.0` peer. Do not substitute the separate v2 packages. |
| [Antigravity CLI](https://antigravity-cli-auto-updater-974169037036.us-central1.run.app/manifests/linux_amd64.json) | 1.6.2 → **1.6.6** | Corrects failed-step replay, MCP schema/cache handling and subscription probes. Real ACP replay and tool steering still need verification. |
| [Go](https://go.dev/dl/?mode=json) | 1.26.12 → **1.27.5** | Current stable line; builds cleanly and reads the old checkpoints tested. Requires macOS 13+; 1.26.12 is also still patched if older Macs are required. |

## Make these changes

Paths use `acentricai/provider-sdk` at `b23034d`; apply under the corresponding package in the monorepo.

1. **Codex:** set `codex/profile.go:cliVersion = "0.180.0"`, update the metadata citation and install `@openai/codex@0.180.0` in CI and the machine image. **Make the first line of `configuration()` a literal**:

   ```diff
   - b.WriteString(`# Managed by provider-sdk for Codex ` + cliVersion + `
   + b.WriteString(`# Managed by provider-sdk for Codex
     web_search = "disabled"
   ```

   Keep `checkVersion`, `prepare`, the policy digest over actual config and catalog bytes, the exact file and effective config checks, and thread/identity validation. Do not strip arbitrary comments or regenerate files over drift. Change the **binary pin**, not the profile format, for routine releases. A real policy/catalog change still requires explicit compatibility review. Keep paths stable across deployments; don’t key profile or working directories by binary version.
2. **Claude:** set `claude/provider.go:sdkVersion = "0.3.358"`; in the bridge package run `npm install --save-exact --include=optional --ignore-scripts --no-audit --no-fund @anthropic-ai/claude-agent-sdk@0.3.358`. Commit `package.json` and `package-lock.json` together, including all platform entries. Reinstall via `npm ci --include=optional --ignore-scripts` (existing `make claude-install`). Keep Node 24, MCP unchanged, and the same SDK-bundled binary for auth, probes and turns. No required JS protocol edits.
3. **Antigravity:** set `antigravity/provider.go:cliVersion = "1.6.6"`; update fake versions in `antigravity/{fixture_test,limits_test,subscription_test}.go` and `examples/subscription/testdata/agy.mjs` if retained. Pin the platform artifact and verify the corresponding manifest SHA-512 before extraction; install `antigravity` as `agy`. [Tested Linux x64 build](https://storage.googleapis.com/antigravity-public/antigravity-cli/1.6.6-5246849309868032/linux-x64/cli_linux_x64.tar.gz), SHA-512 `c094bc26f28e5fe1808ad9dc68362cb1e3d3baa02ddbc7431da85aee76a240887556cb34f412810cc953851b32e5cb9667013795d574b1bcfbb637c89f49c96a`. Keep `AGY_CLI_DISABLE_AUTO_UPDATE=true`, `--version` and ACP `agentInfo.version` checks. Install it in CI so `TestUnsignedACP` cannot silently skip.
4. **Go:** use `go 1.27.5` in the root `go.mod` and that toolchain in images and CI (`go-version-file` in the old workflow). No `go.sum`, dependency or source edits needed here. Raise the E2E package timeout from `2m` to `5m` (tested with `8m`); don’t lengthen the provider’s own operation deadlines to hide failures. Update current setup docs, not historical test observations.

### Why the Codex header matters

A direct old→new pin-only test failed before inference with `ErrIsolation`: the CLI version in the generated TOML comment changes the hash in `.provider-sdk/sessions.json`. This was adapter policy drift, not an unreadable native thread. With the constant header on **both** builds, a new managed session created on the old pins reopened with its last receipt and continued on the new pins, including prior output on the wire. The same managed-session test passed for Claude (real SDK/local Messages) and Antigravity (scripted ACP). Add this as an upgrade test alongside drift rejection; test changed config, changed catalog and wrong binary as separate negatives.

Neither other adapter hashes its runtime pin. Claude checks package versions separately and binds to local label + email + org + config dir (`claude/account.go`); Antigravity binds to label + profile path (`antigravity/provider.go`), **not** to a verified Google identity. `internal/turn/return.go:Configuration` uses `session-v1`, account, session, model and ordered tools. Changing these, moving paths, a changed identity response or upstream transcript format can still affect resume. No migration of old header bytes is recommended for this fresh launch.

## Changelog findings, checked against the adapters

### Codex

- [Pre-turn compaction](https://github.com/openai/codex/pull/68618): with a 12,000 threshold and 11,900 recorded input tokens, a follow-up of 3,900 ASCII characters went straight to inference on 0.179.0. On 0.180.0 it first summarized **without** the new prompt, then sent the new prompt once. `codex/turn.go` delivered started/completed and included both 100-token fixture requests in the turn’s 200 input tokens. Keep cumulative-baseline subtraction, replay filtering and manual compact-on-fork. An extra summary request can now precede the answer.
- Compared both CLIs’ `app-server generate-json-schema --experimental` output and the [bundled model catalog](https://github.com/openai/codex/blob/rust-v0.180.0/codex-rs/models-manager/models.json). Catalog bytes identical. Relevant schema additions are optional metadata (e.g. tool output kind and message file environment); the ignored Daybreak propagation parameter isn’t sent. No required change to start/resume, fork-at-turn rollback, `turn/steer`, dynamic tools, limits or account RPCs. [Rollout image blobs](https://github.com/openai/codex/pull/68704) remain opt-in; leave off. Preserve native state as a unit rather than copying individual JSONL files.
- New MCP task progress does not replace `item/tool/call` callbacks. Defaults for workspace-write approval and incremental exec tools don’t remove the need for the read-only, no-approval, restricted direct-tool profile. New [`--forced-login-method chatgpt`](https://github.com/openai/codex/pull/68696) is optional hardening for subscription-only app-servers, not identity verification. Test private/device and token refresh before adding it. Don’t drop account/workspace binding or credential isolation.

### Claude and MCP

- The [Agent SDK notes](https://github.com/anthropics/claude-agent-sdk-typescript/blob/main/CHANGELOG.md) for .356–.358 say parity only. [Claude Code](https://github.com/anthropics/claude-code/blob/main/CHANGELOG.md) .356/.357 report general reliability fixes; .358 documents a Windows Git Bash auto-mode change, outside this Linux/macOS, `dontAsk`, no-builtins bridge. All eight shipped TS declaration files matched byte-for-byte. No documented replacement for transcript-tail validation, `forkSession` rollback, tool acknowledgements, priority/UUID handling, compaction usage accounting, or nullable experimental limits. Do not attribute .354 changes to this update.
- [MCP v2.6.0](https://github.com/modelcontextprotocol/typescript-sdk/releases/tag/v2.6.0) is a different package line, not an upgrade of `@modelcontextprotocol/sdk`. `claude/host.mjs` uses v1 `Server` and request schemas; the Claude SDK imports v1 types. Keep v1 for now and revisit with Anthropic before **27 Jan 2027**, six months after v2’s release; upstream [promises at least that long](https://github.com/modelcontextprotocol/typescript-sdk/blob/v2.6.0/README.md), not a definite cutoff.

### Antigravity

The [web changelog](https://antigravity.google/docs/changelog/) lagged (CLI 1.5.30). Used Google’s [installer](https://antigravity.google/cli/install.sh) manifest and the verified 1.6.6 binary’s official [`agy changelog`](https://antigravity.google/docs/cli/commands/changelog/) entries for 1.6.3–6. On blank profiles the **actual** ACP `initialize` responses differed only by version, including session load/fork, images, HTTP MCP and turn usage. That is not proof of signed-in behavior.

- **1.6.3:** fixes disappearing replies around thinking/tool groups, clearer non-retrying unavailable-model errors. Don’t assume a transcript display fix guarantees ACP ordering.
- **1.6.4:** invalid simple object schemas with `required` names missing/null in `properties` can silently disable one tool at discovery. Add a preflight in `antigravity/provider.go:validateTarget` and negative test; respect the documented exceptions for composed schemas or explicitly allowed additional properties. Canonical loopback MCP URLs and ordinary bearer headers fit tighter validation. The lazy `call_mcp_tool` fix for extra `toolSummary` is **not** a guarantee about ACP permission previews. Keep reserving the field and deleting it only in previews (`mcp.go:canonical`), and keep actual argument matching. Custom-agent `/compact` resolution changed; check the command list with our restricted agent. Reject command-shaped `/compact` in Run and Steer if active, not as ordinary text. No guarantee of compaction updates or verified manual compaction. ACP auth/logout races fixed upstream don’t replace our separate CLI login/status/logout controls.
- **1.6.5:** ACP suppresses failed-step text/thought chunks live and on `session/load`, retaining canceled responses, tools and usage. Test partial errors and interrupted tails before adoption, not just normal recall. Atomic MCP cache writes, headless `models`/`usage` probes, faster catalog denial and OAuth/quota recovery without email help concurrent subscriptions. Keep the replay tail, cancellation, held-final-MCP-result steer, and fork/reload checks; no new acknowledgment replaces them.
- **1.6.6:** less float noise in `usage --json` (`remaining_fraction` is still a fraction), location rejections stop retrying, bare `/compact` no longer crowds checkpoint history. Annotation/title repairs aren’t native transcript repair. Unauthenticated print-mode changes don’t replace `login --status`. Keep unknown-vs-zero limits, one conversion to percent, and the disconnect seal.

### Go

[1.27 notes](https://go.dev/doc/go1.27) and [patch history through .5](https://go.dev/doc/devel/release#go1.27.0): v1 `encoding/json` uses the new implementation but keeps v1 semantics; exact error wording can change. Keep the existing API, byte/checksum verification (`internal/checkpoint/file.go`) and cross-build tests. No need to migrate to `json/v2` or set `GOEXPERIMENT`. Timer channels are always synchronous; `go test` adds `stdversion` vet. Patch fixes include JSON and HTTP security/correctness. No adapter edits surfaced in vet, race or stress runs. Test the actual macOS target separately.

## Deletions for a fresh, standard-only system

- Remove `Speed`/`SpeedChanged`, premium validation, hints and Fast-only examples/tests/targets from the public session, settings and catalog types, `internal/{catalog,checkpoint,lifecycle}`, and provider `models.go` files. Keep reasoning, verbosity, Persistent and non-speed tests independent.
- Codex: delete the `priority` branch, retaining explicit `serviceTierForTurn: "default"`. The managed catalog differs **only** by Fast metadata: use one restricted catalog for start/resume/fork, drop `session-models.json`, its digest input and the old 7A global-catalog migration on this fresh system. Keep `model/list` separate and re-run all nine models’ tool isolation and drift tests.
- Claude: hardwire `fastMode: false` in `host.mjs`, keep the pre-prompt `fast_mode_state === "off"` check and `models.mjs` standard probe. Remove positive eligibility, speed receipt/fallback and cost logic. Antigravity: remove Fast opt-in/catalog plumbing but still set/verify standard or `false` when a speed control exists. Don’t trust account defaults. I found no existing recovery or tool workaround that these releases alone make redundant. These are product deletions; the full suites below were run before these deletions.

## Verification

Linux x86-64, Node 24.22.1, two disposable trees, exact pins above. Real Codex app-server and Claude SDK with unsigned loopback inference. Antigravity uses a scripted ACP peer except real unsigned profile tests and separate native handshake comparisons. Signed-out Claude `auth status --json` and agy `login --status` both retained exit 1 and signed-out semantics. No provider sign-in, paid prompts, live app access or pushes.

| Test | Baseline | All recommended pins |
|---|---|---|
| `make claude-install`, `make check` | Pass | Pass |
| `make e2e` (2 min/package) | Claude hit 120 s while in `TestHandoffInspection`; others passed | Only Claude `TestSteer/tool` failed |
| Repeat `make e2e` | Only Claude `TestSteer/tool` failed | Same Claude `TestSteer/tool` failure |
| Same E2E with 8 min/package | All passed (Codex 70.5s, Claude 165.8s, agy 15.2s, subscription 16.7s) | All passed (68.8s, 90.4s, 14.2s, 11.7s) |
| `make stress` (race, count 2) | All passed | All passed |
| `TestSteer/tool` only, race, count 20 | 1 failure | 3 failures |
| Same targeted test, both built with Go 1.27.5, alternating batches of 5 | 2/20 failed | 3/20 failed |

Targeted reruns: `go test -race -count=20 -tags=e2e -run '^TestSteer$/^tool$' ./claude`. Long run: `go test -race -count=1 -tags=e2e -timeout=8m ./codex ./claude ./antigravity ./examples/subscription`. Some runs overlapped on a four-CPU host; times aren’t benchmarks.

**Existing steering issue, not proved equal in frequency.** In both builds, the tool result sometimes beats the queued `priority: "next"` input. The fixture sees a third inference instead of two: tool result → assistant → one steer → revised assistant. This matches the extra-turn possibility described in `docs/steering.md`. `claude/steering_test.go:72,137` assumes immediate inclusion. It’s a real extra step and possible allowance cost, not a Go race-detector finding. Decide whether immediate inclusion is a requirement. If yes, gate release on ordering the tool result after confirmed submission; if not, test both traces, requiring one recorded UUID, correct final response, no duplicate tool effect, aggregate usage and valid recovery. Longer timeouts alone don’t fix this.

## Signed-in release gate (dedicated dev accounts)

1. Test new private sign-in, cancel, expiry/refresh, disconnect/reconnect and wrong-account rejection. Check real account/workspace identity, enabled models/efforts, quota windows, resets and missing-limit states; distinguish unavailable from zero. `live-auth-cancel`, `live-metadata`, and standard `live-subscription` per provider cover part of this, not every successful auth path.
2. On each provider, persist a random tool result, restart and recall without replaying the effect. Check isolation, real token/cache and context readings, interrupted turn → inspect → rollback/fork → restart, handoff/return and images. Run `live`, `live-claude`, `live-antigravity`, `live-handoff`, `live-switches`, `live-images` where retained. Rehearse a subsequent update with the same private profile and previously committed session.
3. Run `live-steering` and supplement with a Claude tool-wait test. Check Codex near-threshold compaction and steer/rollback after summary; Claude full turn and fork after `/compact`, delayed tools and real quota fallbacks. For agy specifically: check restricted command list, failed vs canceled replay tail, parallel MCP discovery, preview and no-preview paths, delayed permission (`slow-antigravity`), held-result steer ordering, fork-at-message and silent auto-compaction. Do not equate handshake flags with these guarantees.
