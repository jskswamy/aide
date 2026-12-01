# Seamless Cross-Harness Conversation Transfer

- **Date:** 2026-12-01
- **Branch:** `feat/cross-harness-transfer` (branched from `530df4e`, which merged `feat/runtime-tui-session-control` to `origin/main`)
- **Base Design:** [2026-11-28-runtime-tui-and-session-control-design.md](2026-11-28-runtime-tui-and-session-control-design.md), [2026-11-30-config-tui-prefix-and-mux-ux-design.md](2026-11-30-config-tui-prefix-and-mux-ux-design.md)
- **Status:** Approved (2026-12-01) — Isolated in `.worktrees/cross-harness-transfer`

---

## 1. Problem Statement, Context, and Intent

`aide` runs interactive coding agents inside a foreground PTY supervisor (`internal/sessionhost`) that can hot-restart a session with updated capabilities, sandbox paths, gateways, or a different coding harness. Today, switching harnesses mid-session always discards the active conversation and launches the target harness in a blank thread (`internal/sessionhost/host.go:642-658`, `internal/launcher/sessionhost_prepare.go:246-255`, `internal/tui/modal/resume_preview.go:184-221`).

Users switch harnesses mid-conversation for three recurring workflows:
1. **Usage/quota failover:** Hit a usage or rate limit on one harness (e.g., Claude Code) and switch to another (`agy`, `opencode`, `codex`, `pi`, `omp`) without losing the thread.
2. **Phase & cost handoff:** Brainstorm or architect on a frontier plan (e.g., Claude Max in Claude Code), then hand implementation to a cheaper or free model in OpenCode or Codex.
3. **Second-opinion & multi-hop switching (`A -> B -> A` / `A -> B -> C`):** Hand a stuck debugging thread to a different model family, or return to the original harness once quota resets, preserving accumulated context across hops.

### Background & Terminology (Self-Contained Reference)
- **`DD-10` (No Plaintext Secrets on Disk):** `aide`'s standing security invariant prohibiting decrypted secret values from being persisted into session state (`~/.local/state/aide/sessions/<uuid>.json`) or transferred across boundaries unscrubbed.
- **`$AIDE_RUNTIME_DIR`:** A per-session ephemeral directory (`$XDG_RUNTIME_DIR/aide-<pid>` or `$TMPDIR/aide-<pid>`, mode `0700`, created by `internal/launcher/runtime.go`) mounted read-write into the sandboxed child (so agent hooks can write `session_id`) and cleaned up when `aide` exits. Distinct from the host-only sandbox profile directory (`$XDG_STATE_HOME/aide/runtime`, blocked by the non-unguardable `aide-control` guard).
- **`never_allow` / `ExtraDenied`:** User-configured sandbox deny rules (`never_allow` in `config.yaml` and per-session `--allow-deny` / `ExtraDenied` paths) that block the sandboxed child from accessing matching directories even if granted by default.
- **`libghostty-vt` (`shadowVT`):** An in-memory terminal emulator inside `sessionhost` that mirrors child PTY output so `aide` can snapshot the active viewport as plain text (`h.vt.SnapshotPlain()`) before terminating a child.
- **`OSC 7577`:** Terminal escape protocol used by `aide` and child harnesses to report native session IDs to the host.
- **`ApplyRes` (`sandbox.ApplyResult`):** Holds OS handles (such as Linux Landlock/seccomp `memfd` file descriptors) required to spawn one sandboxed child generation. Closing `ApplyRes` invalidates that generation spec.
- **`api.sock` & `ui-bridge.key`:** Host-only per-pane control socket (`~/.local/state/aide/ctl/<pid>/api.sock`, protected by kernel peer-PID ancestry checks) and HMAC confirmation key proving explicit human approval before any restart.
- **Coupling metrics (`Ca`, `Ce`, `I`):** Afferent coupling (`Ca`, inbound packages), efferent coupling (`Ce`, outbound packages), and Martin's Instability (`I = Ce / (Ca + Ce)`).

### Core Design Principles
1. **No custom compaction in `aide`:** Target harnesses already implement real LLM compaction (`/compact`, `/compress`, auto-compact) matched to their active model and context window. `aide` reads from the source session's last native compaction checkpoint (including the compaction summary itself) and lets the target harness compact natively on its own budget.
2. **No fragile in-tree native session writers or speculative external converters in v1:** `aide` ships one zero-dependency, universal handoff pipeline (`$AIDE_RUNTIME_DIR/handoff-<rand>.md` + verified target CLI flags) that works across harnesses with consistent `DD-10` scrubbing and zero upstream schema debt. External native converters (such as `unisessions`) are deferred to future work.
3. **Minimal config & pre-selected UX:** One preference (`preferences.harness_switch: transfer | fresh`, default `transfer`) pre-selected in the mid-session TUI modal and CLI confirmation, overridable per switch.
4. **Defense-in-depth across sandbox boundaries (`DD-10`):** Treat agent-writable `$AIDE_RUNTIME_DIR` and source transcript paths as untrusted for symlink, FIFO, and tampering attacks; keep multi-hop prior context in host memory rather than reading back from disk; omit raw tool-output blobs by default; scrub both credential patterns and exact in-memory session secrets; and fence transferred prose as untrusted historical context against prompt injection.

---

## 2. Goals, Non-Goals, and Anti-Goals

### Goals
- Carry the active conversation across mid-session harness switches for all 12 launchable harnesses (`agy`, `aider`, `amp`, `claude`, `codex`, `copilot`, `cursor-agent`, `gemini`, `goose`, `omp`, `opencode`, `pi`):
  - **Verified passive/silent delivery** (`claude`, `pi`, `omp`, `aider`): target opens at an idle prompt with zero wasted LLM turn.
  - **Verified interactive first-turn delivery** (`opencode`, `agy`, `gemini`, `codex`, `copilot`): target opens with a passive instruction pointing to the handoff file so it summarizes context without running tools and waits for the user.
  - **Notice-only fallback** (`goose`, `amp`, `cursor-agent`, where no verified interactive initial-prompt CLI flag exists): writes the scrubbed handoff file and prints its path in the restart banner so the user can reference it immediately without crashing launch.
- Preserve context across **multi-hop / round-trip switches (`A -> B -> A`, `A -> B -> C`)** by retaining the prior scrubbed handoff block in host memory when hopping through passive or notice-only harnesses (creating a fresh target session with combined context rather than mutating old logs in place).
- Make transfer behavior configurable via `preferences.harness_switch: transfer | fresh` (default `transfer`) and overridable per switch in the mid-session modal (`Ctrl+b g` -> Harness) and CLI (`aide session stage|apply --harness <target> --transfer <transfer|fresh>`).
- Fix existing harness-switch friction: clear prior `Gateway` (and inherited CLI `--gateway` selection) when `--gateway` is not explicitly specified on switch, and clear source-harness `UserArgs` on switch so one-step switches succeed cleanly.
- Keep transfer failures strictly **non-fatal**: if extraction, scrubbing, deny-rule checking, or post-exit rebuild fails, spawn the already-validated target spec fresh with a clear warning and the preserved source session ID.

### Non-Goals
- **Custom compaction or LLM summarization inside `aide`.**
- **In-tree native session writers or external converter delegation (`unisessions`) in v1:** Deferred until external converters support deterministic target ID output for `claude`/`opencode`, explicit source/target dir flags for `pi <-> omp`, and value-level secret scrubbing.
- **Rex multiplexer harness-switching UI (`internal/mux/rex.go`):** `rex.go` (`aide_gateway`) does not currently expose harness switching; adding a multi-step Rex harness picker is deferred to a separate UX slice.
- **Offline cross-harness resume (`aide --resume <id> --harness <other>`):** Deferred to a follow-up once mid-session `internal/handoff` is proven.

### Anti-Goals (Hard Security & Reliability Invariants)
- **Zero sandbox escape via symlink/FIFO/tampering:** Never follow symlinks when reading agent-writable source transcripts or writing handoff files into agent-writable `$AIDE_RUNTIME_DIR`. Reject non-regular files (symlinks, FIFOs, sockets, devices) before reading via `os.OpenRoot` + `O_NONBLOCK` + `f.Stat()`. Never read prior `handoff-*.md` files back from agent-writable `$AIDE_RUNTIME_DIR`.
- **Zero plaintext secret leakage (`DD-10`):** Never persist conversation text, secret values, or handoff paths into `~/.local/state/aide/sessions/<uuid>.json` or `State.UserArgs`. Never inline conversation text into process `argv` (which leaks via `ps` and `--diagnose`). Omit raw tool-output blobs by default, scrub high-confidence credential patterns plus exact in-memory runtime secret values, and unlink stale `handoff-*.md` files on every switch (including `--transfer fresh`) and on non-switching restarts.
- **Zero prompt-injection auto-execution:** Fence transferred turns as untrusted passive history and instruct the target harness not to run tools or edit files until the user prompts (protecting `--auto-approve` / `--yolo` sessions).
- **Never strand a running session on switch:** Pre-kill validation still runs before `SIGTERM`. Keep the pre-validated `nextSpec` and its `ApplyRes` open until post-exit rebuild succeeds, detach post-exit work from the 30s HTTP `/v1/apply` timeout under a host-shutdown-cancellable `8s` transfer budget, and fall back to the already-validated `nextSpec` on any error.
- **Zero agent self-switch / self-escalation:** Existing `api.sock` peer-PID ancestry checks and `ui-bridge.key` confirmation invariants remain unchanged.

---

## 3. Architecture & Seam Evidence

### 3.1 Analyzed Scope & Provenance
- **Repository:** `github.com/jskswamy/aide`
- **Branch & Revision:** `feat/runtime-tui-session-control` @ `f451fda1bfbe5102c3aa8586f4e2aa62ff078ca1`
- **Uncommitted Changes:** Untracked `nvim.log` only at grounding time
- **Index Provenance:** `codebase-memory-mcp` refreshed (`mode: moderate`, 16,124 nodes, 92,712 edges) + verified via `go list` and direct source inspection.

### 3.2 Package Coupling & Dependency Direction

| Package | $C_a$ | $C_e$ | $I$ | Ownership / Change Role |
|---|---:|---:|---:|---|
| `internal/harness` | 14 | 3 | `0.18` | Stable leaf table; adds pure `HandoffArgs` / `HandoffPassive` on `Descriptor`, exports session-dir helpers from `resume.go`, adds `--prompt` / non-codex `-i` to `StripConflictingArgs` |
| `internal/handoff` *(new)* | 1 | 1 | `0.50` | Minimal leaf transfer engine (imports ONLY `internal/harness` + stdlib; consumes `prevSpec.Env` directly and uses an explicit 7-key allowlist for `opencode session export`) |
| `internal/session` | 6 | 9 | `0.60` | Adds `TransferMode` on `ChangeSet` (included in `IsEmpty`, `Validate`, `Hash`), clears prior `Gateway` (when `cs.Gateway == ""`) and `UserArgs` on harness switch in `ChangeSet.Apply` |
| `internal/sessionctl` | 5 | 3 | `0.38` | Adds `DefaultHarnessSwitch` on `InspectAvailable` (`types.go`, `fallback.go`) |
| `internal/tui/modal` | 2 | 14 | `0.88` | Updates `draft.go`, `tab_runtime.go` (keyboard + mouse), `resume_preview.go`, `modal.go` |
| `internal/sessionhost` | 1 | 8 | `0.89` | Adds `GenerationSpec.SecretValues` (memory-only), `Config.PrepareSwitch`, `hostLifeCtx`/`hostLifeCancel`; captures pre-kill `shadowVT` snapshot and post-exit `srcSessionID`; unlinks stale `handoff-*.md` on non-switching restarts |
| `internal/launcher` | 1 | 33 | `0.97` | Populates `GenerationSpec.SecretValues`, canonicalizes parent dir in `NewRuntimeDir`, clears CLI `Credentials` override on switch without `--gateway`, wires `makePrepareSwitch` (with in-memory multi-hop `lastPriorBlock`) and `policy.ExtraDenied` guard |

**Dependency invariant:** `internal/sessionhost` does NOT import `internal/handoff`, `internal/config`, or `internal/launcher`. `PrepareGenerationFunc` retains its existing 4-argument signature unchanged; `sessionhost` delegates post-exit transfer+rebuild through one optional `Config.PrepareSwitch` callback.

### 3.3 Concrete Enabling Points (`file:line`)
- `internal/harness/harness.go:28-76` — `Descriptor` (add `HandoffArgs`, `HandoffPassive`).
- `internal/harness/resume.go:113-246,433-551,727-798,962-1041` — Export session-dir helpers (`PiSessionsDir`, `OMPSessionsDir`, `CodexSessionsDir`, `GeminiTmpDir`, `AgyBrainDir`) and add `--prompt` / non-codex `-i` to conflict stripping.
- `internal/config/schema.go:914-924,1056-1121,1175-1224` — `Preferences`, `Validate`, and `ResolvePreferences` (pure function assigning `HarnessSwitch` default, consumed by `internal/context/resolver.go:202,299`).
- `internal/config/project_layers.go:219-239` — `mergePreferences` (merge project `.aide.yaml` `preferences.harness_switch`).
- `schemas/config.schema.json:54-114` & `schemas/project.schema.json:180-233` — JSON Schema definitions verified by `TestJSONSchemaStructParity` in `internal/config/jsonschema_drift_test.go`.
- `internal/session/changeset.go:36-79,166-170,366-375,405-456` — `ChangeSet.TransferMode`, `IsEmpty`, `Validate`, `Apply` (clear prior `Gateway`/`UserArgs` on switch), and `Hash`.
- `internal/sessionctl/types.go:149-155` & `internal/sessionctl/fallback.go:12-72` — `InspectAvailable.DefaultHarnessSwitch`.
- `internal/sessionhost/host.go:64-118,153,339-344,642-658,728-789,815,1083-1104,2025-2048` — `GenerationSpec.SecretValues`, `Config.PrepareSwitch`, `hostLifeCtx`/`hostLifeCancel`, same-harness `copyCS.TransferMode = ""` at line 645, remove `!switchingHarness` guard at lines **649–658**, pre-kill `h.vt.SnapshotPlain()`, post-exit source ID capture, non-switching `handoff-*.md` cleanup at line 760, safe `ApplyRes` swap.
- `internal/launcher/launcher.go:920-963` — Populate Gen 0 `SecretValues` and wire `PrepareSwitch: l.makePrepareSwitch(...)` on `sessionhost.Config`.
- `internal/launcher/runtime.go:32-38` — Canonicalize parent dir (`filepath.EvalSymlinks` on base temp/XDG dir) before creating `aide-<pid>` so macOS Seatbelt path rules match symlinked `/var/folders` or `XDG_RUNTIME_DIR` without widening `guard_filesystem.go`.
- `internal/launcher/sessionhost_prepare.go:107-289,449-479,841-879` — Clear inherited CLI `l2.Credentials`/`l2.CredentialsSet` on switch when `cs.Gateway == ""`, append transient `HandoffArgs` *after* `applyGatewayChoice`/`ApplyLaunchArgs`/`ApplyYoloArgs`, check `policy.ExtraDenied` against `rtDirPath`/`handoffPath`, populate `SecretValues`, and expose `DefaultHarnessSwitch` in `makeBuildInspect`.
- `internal/tui/modal/{draft.go:732-753,999-1026; tab_runtime.go:578-595,695-713,979-1003; resume_preview.go:17,87-98,184-221; modal.go:663}` — Pre-selected transfer toggle, preview, and `SetHarness` revert cleanup.
- `cmd/aide/{session_confirm.go:99-135,465-477,530-536; session.go:242,345}` — `--transfer` CLI flag, `formatChangeSetSummary`, `formatResumeSummary`.

---

## 4. Approaches Considered

| Approach | Summary | Trade-offs | Decision |
|---|---|---|---|
| **1. Built-in Universal Handoff (`handoff-<rand>.md` + Verified CLI Flags)** | Read source transcript from last native compaction boundary (or pre-kill `shadowVT` snapshot), omit raw tool outputs, scrub regex + runtime secrets, write symlink-safe `$AIDE_RUNTIME_DIR/handoff-<rand>.md`, and deliver via verified target CLI flags. | Zero external tool dependency, works across all 12 harnesses (including `agy`), uniform `DD-10` secret scrubbing, zero upstream schema-writer churn, tamper-proof in-memory multi-hop chaining. Non-passive targets run a brief passive catch-up turn rather than showing native scrollback bubbles. | **Picked for v1.** |
| **2. In-Tree Native Session Writers** | Implement 5+ Go JSONL/SQLite writers inside `aide` for Claude, Codex, OpenCode, Pi, OMP. | Cannot target `agy` or cloud harnesses; breaks whenever upstream harnesses evolve internal session schemas or thinking-signature validation. | **Rejected.** |
| **3. Dual-Path (`unisessions` External Converter + Universal Fallback) in v1** | Auto-invoke `unisessions` for `{claude, codex, opencode, pi, omp}` and fall back to Approach 1 elsewhere. | Blocked by four concrete issues today: `claude`/`opencode` lack `SnapshotSessionIDs` in `aide`, `pi` and `omp` collide on `PI_CODING_AGENT_DIR` (note: OMP also uses `PI_CONFIG_DIR` for its config root), `unisessions` bypasses `DD-10` value scrubbing, and `unisessions` CLI flags (`--on-conflict fork`, stdout ID) are unverified. | **Deferred to follow-up** after Approach 1 ships. |

---

## 5. Detailed Design

### 5.1 Config, ChangeSet & Control API Contracts

#### `internal/config` (`schema.go`, `project_layers.go`, `schemas/{config,project}.schema.json`)
```go
const (
    HarnessSwitchTransfer = "transfer" // default
    HarnessSwitchFresh    = "fresh"
)

type Preferences struct {
    // ... existing fields ...
    HarnessSwitch string `yaml:"harness_switch,omitempty"` // "transfer" (default) | "fresh"
}
```
- `Preferences.Validate()` rejects any non-empty value other than `"transfer"` or `"fresh"`.
- `mergePreferences()` (`project_layers.go:219-239`) overrides global with non-empty project `.aide.yaml` value.
- `ResolvePreferences()` (`schema.go:1175-1224`) defaults `HarnessSwitch` to `HarnessSwitchTransfer` when unset and copies merged values (assigned onto `rc.Preferences` by `internal/context/resolver.go:202,299`).
- Update `$defs.Preferences` in both `schemas/config.schema.json` and `schemas/project.schema.json` (`enum: ["transfer", "fresh"]`) so `TestJSONSchemaStructParity` passes.

#### `internal/session/changeset.go`
Add one field on `ChangeSet`:
```go
TransferMode string `json:"transfer_mode,omitempty"` // "" (inherit preferences.harness_switch) | "transfer" | "fresh"
```
- `ChangeSet.IsEmpty()`: include `&& cs.TransferMode == ""` so `sessionApplyCmd`, `StageControl`, `ApplyControl`, and `requestRestart` never bypass `Validate()` when `--transfer` is passed without `--harness`.
- `ChangeSet.Validate()`:
  - Allow only `""`, `"transfer"`, `"fresh"`.
  - Reject `cs.TransferMode != ""` when `cs.Harness == ""` (`"session: transfer_mode requires harness switch"`).
- `ChangeSet.Hash()`: include `cs.TransferMode` alongside `cs.Harness`.
- `ChangeSet.Apply(st State)`: when switching to a different harness (`cs.Harness != "" && cs.Harness != next.Harness && cs.Harness != next.Agent`):
  - Existing behavior: update `next.Harness`/`next.Agent`, clear `next.HarnessSessionID = ""`.
  - **Unconditional gateway reset when `cs.Gateway == ""`:** Clear `next.Gateway = ""` (and in `prepareGeneration`, clear inherited CLI `l2.Credentials`/`l2.CredentialsSet` on switch when `cs.Gateway == ""`) so a prior single-harness gateway or launch-time `--gateway` flag never triggers `ErrCredentialIncompatible`; `prepareGeneration` then selects the target harness's own default/saved gateway cleanly. When `cs.Gateway != ""`, the explicit gateway wins.
  - **Source `UserArgs` reset:** Clear `next.UserArgs = nil` so source-harness-specific CLI flags (e.g., Claude `--allowedTools`, `--effort`, `--permission-mode`) are never forwarded to an incompatible target binary.

#### `internal/sessionctl` (`types.go`, `fallback.go`)
Add `DefaultHarnessSwitch string` (`json:"default_harness_switch,omitempty"`) to `sessionctl.InspectAvailable`. Populated by `makeBuildInspect` (`sessionhost_prepare.go`), defaulted to `"transfer"` in `BuildFallbackInspect` (`fallback.go`), and preserved in `cloneInspectResponse` (`modal/draft.go`).

### 5.2 Verified Harness Delivery Metadata (`internal/harness`)

Add two lightweight fields to `harness.Descriptor` (`internal/harness/harness.go`):
```go
// HandoffArgs returns transient CLI args to deliver handoffPath (written inside
// $AIDE_RUNTIME_DIR) when switching from srcHarness. Nil means the harness has
// no verified interactive handoff flag (aide still writes handoffPath and prints
// its location in the restart notice).
HandoffArgs func(handoffPath, srcHarness string) []string
// HandoffPassive is true when HandoffArgs attaches context silently without
// firing an initial LLM turn on startup.
HandoffPassive bool
```

| Harness | `HandoffPassive` | Verified CLI Args | Behavior |
|---|---|---|---|
| `claude` | `true` | `["--append-system-prompt-file", handoffPath]` | Silent idle prompt (0 tokens spent until user types) |
| `pi`, `omp` | `true` | `["--append-system-prompt", handoffPath]` | Silent idle prompt (Pi/OMP accept a file path) |
| `aider` | `true` | `["--read", handoffPath]` | Silent read-only context attachment |
| `opencode` | `false` | `["--prompt", passivePrompt(handoffPath, srcHarness)]` | Interactive first turn (passive catch-up, no tools) |
| `agy`, `gemini`, `copilot` | `false` | `["-i", passivePrompt(handoffPath, srcHarness)]` | Interactive first turn (passive catch-up, no tools) |
| `codex` | `false` | `[passivePrompt(handoffPath, srcHarness)]` | Interactive first turn (passive catch-up, no tools) |
| `goose`, `amp`, `cursor-agent` | `false` | `nil` *(unverified / subcommand CLIs)* | Writes `handoff-<rand>.md` and prints path notice |

- `passivePrompt(handoffPath, srcHarness)` emits a concise passive instruction naming `handoffPath` and `srcHarness` and explicitly instructing the model to summarize where work left off **without running tools, commands, or file edits**, then wait for the user.
- **No argv-inlining fallback:** Conversation text is never placed in process `argv`. If a user's `never_allow` or `ExtraDenied` blocks `$AIDE_RUNTIME_DIR`, `prepareGenerationWithHandoff` detects it against the resolved `policy.ExtraDenied` list (§5.4), unlinks the handoff file, and degrades cleanly to a fresh launch with a notice.
- **`StripConflictingArgs` hardening (`internal/harness/resume.go`):** Add `--prompt` to `conflictValueFlags` and add `-i` to `extraConflictValueFlags` for `agy`, `gemini`, and `copilot` (keeping `-i` in `codex`'s `extraValueFlags` where it means `--image`) so initial-prompt launches never leave dangling flags on future restarts.

### 5.3 Conversation Transfer Engine (`internal/handoff`)

New leaf package `internal/handoff` (imports ONLY `internal/harness` + stdlib) with four focused files (`types.go`, `extract.go`, `scrub.go`, `handoff.go`):

1. **Symlink-safe, FIFO-safe source reading (`extract.go`):**
   - Receives `prevSpec.Env` directly (converted to `map[string]string`) — reusing `internal/harness`'s exported dir resolvers without importing `internal/config` or `internal/homepath`. Because `prevSpec.Env` is the exact resolved launch env, it automatically matches Linux default-profile `CLAUDE_CONFIG_DIR=~/.config/aide/claude`, isolated `OPENCODE_DB=<OPENCODE_CONFIG_DIR>/opencode.db`, isolated `PI_CONFIG_DIR` for `omp`, and all profile overrides.
   - Validates `SourceSessionID` strictly (rejecting empty, `.`, `..`, `/`, `\`, leading `-`, control chars) before any path join or subprocess call.
   - Opens every local transcript file with **both** symlink confinement and non-blocking FIFO protection: `root, err := os.OpenRoot(expectedRoot)` followed by `f, err := root.OpenFile(relPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)`, then immediately calls `f.Stat()` rejecting non-regular files (`!info.Mode().IsRegular()` — blocking symlinks, FIFOs, sockets, devices) and files exceeding a hard 32 MiB read ceiling.
   - Uses a single shared **`bufio.Reader` streaming JSONL parser** (handles multi-MB lines without `bufio.Scanner` aborts) with thin per-harness field extractors producing `[]Turn{Role, Text, ToolNames}` (**raw tool-output blobs are omitted by default**):
     - `claude`: walk `$CLAUDE_CONFIG_DIR/projects/*/<sessionID>.jsonl` (depth 2, immune to CWD symlink/worktree encoding drift). Start from the last `compact_boundary`/summary record **including** the compaction summary text itself.
     - `codex`: match `rollout-*-<sessionID>.jsonl` (or matching metadata `id`) under `harness.CodexSessionsDir(env)`. Start from last compaction summary if present.
     - `pi` / `omp`: match `*_<sessionID>.jsonl` under `harness.PiSessionsDir(env)` / `harness.OMPSessionsDir(env)`. Start from last `type:"compaction"` entry **including** its summary.
     - `agy`: read `<AgyBrainDir(env)>/<sessionID>/.system_generated/logs/transcript.jsonl`.
     - `gemini`: match JSON file by `sessionId`/`id` under `harness.GeminiTmpDir(env)`.
     - `opencode`: invoke `opencode session export --standalone --sanitize <sessionID>` with a 5s timeout and an **explicit 7-key allowlist `cmd.Env`** read strictly from `prevSpec.Env` (`PATH`, `HOME`, `TMPDIR`, `XDG_DATA_HOME`, `XDG_CONFIG_HOME`, `OPENCODE_CONFIG_DIR`, `OPENCODE_DB`) — preventing ambient `OPENCODE_DB` or `XDG_DATA_HOME` cross-profile leaks without importing `internal/envscrub`. Parse user/assistant text + tool names from JSON output (degrading to `VTFallback` if binary missing, flag unsupported, or error).
     - `aider`: read `<projectRoot>/.aider.chat.history.md` (or `--chat-history-file` from `prevSpec.Args`) sliced from the last `# aider chat started at` header at or after `prevGen.started`.
     - `goose`, `amp`, `cursor-agent`, `copilot` (or when `SourceSessionID` is empty / unreadable): use pre-captured `VTFallback` plain text (labeled as a terminal viewport excerpt). If both transcript and `VTFallback` (plus any in-memory prior chain block) are empty, return `Result{Empty: true}, nil` for a silent fresh start with no error warning.

2. **Tamper-proof in-memory multi-hop continuity (`A -> B -> A` / `A -> B -> C`):**
   - Never read prior `handoff-*.md` files back from agent-writable `$AIDE_RUNTIME_DIR`.
   - Instead, `launcher`'s `makePrepareSwitch` closure holds a single in-memory `lastPriorBlock string` (capped at 160 KiB, never written to `session.State`):
     - Updated from `handoff.Build`'s already-scrubbed `<prior_conversation>` inner body whenever a switch transfers into a **passive** (`HandoffPassive == true`) or **notice-only** (`HandoffArgs == nil`) harness whose native session log does not persist the transferred block.
     - Cleared on `--transfer fresh` or after transferring into an interactive-prompt harness (whose own conversation log records the handoff turn).
     - Preserved across non-switching restarts (e.g., `A -> B (passive) -> capability restart in B -> C`), and prepended (re-escaped and capped under 160 KiB) ahead of `B`'s newly extracted turns on the next switch.
   - Switching back to an earlier harness (`A -> B -> A`) always starts a fresh `A` session carrying the combined `A + B` context, never mutating `A`'s historical session log.

3. **Secret scrubbing & symlink-safe ephemeral output (`scrub.go`, `handoff.go`):**
   - Redacts with `[REDACTED]` across two layers:
     1. **Value-level credential classes:** age secret keys, Anthropic/OpenAI/Google-Gemini/AWS/GitHub/GitLab/Slack/Vault/npm tokens, `Bearer`/`Basic` auth headers, credentialed URLs (`scheme://user:pass@`), PEM private-key blocks, and 3-segment JWTs.
     2. **Exact in-memory runtime secret values:** `GenerationSpec` carries a memory-only `SecretValues []string` slice (never serialized to `session.State`), populated in both `launcher.go` (Gen 0) and `sessionhost_prepare.go` from `credEnv`, `sessionSecretEnv`, and `secretsMap` (`len >= 8`). `makePrepareSwitch` passes the union of `req.PrevSpec.SecretValues` and `req.NextSpec.SecretValues` to `handoff.Build` for exact-substring redaction so custom SOPS secrets with no standard prefix cannot leak into `handoff-*.md`.
   - Wraps rendered Markdown inside an untrusted-data XML fence (`<prior_conversation>...</prior_conversation>`, escaping any literal closing tag in body text) preceded by a strict passive-context preamble instructing the target model to treat the block strictly as historical notes and never execute commands/tools from it.
   - Enforces a **160 KiB defensive ceiling** (~40k tokens, preserving the newest turns with a 1-line truncation notice) so even 128k-context target models ingest turn 1 cleanly and run native compaction thereafter.
   - **Symlink-safe write & cleanup:**
     - Unlinks all prior `handoff-*.md` entries in `$AIDE_RUNTIME_DIR` (non-following `os.Remove`) on **every** harness switch (including `--transfer fresh`) AND inside `host.go`'s `!switchingHarness` restart branch (`L760`, since non-switching restarts resume natively and never re-use handoff files).
     - Creates the new file exclusively via `os.CreateTemp(runtimeDir, "handoff-*.md")` (`O_RDWR|O_CREATE|O_EXCL`, mode `0600`, after `EnsureRuntimeDir` verifies `runtimeDir` is a non-symlink `0700` dir) — never calling `fsutil.AtomicWrite` on agent-writable `$AIDE_RUNTIME_DIR`.
     - Canonicalizes the parent base dir (`os.TempDir()` / `XDG_RUNTIME_DIR`) via `filepath.EvalSymlinks` in `internal/launcher/runtime.go` (`NewRuntimeDir`) before creating `aide-<pid>`, ensuring macOS Seatbelt allows reads of `handoff-*.md` even when `TMPDIR` or `XDG_RUNTIME_DIR` passes through a symlink (e.g., `/var/folders` -> `/private/var/folders`) without widening `pkg/seatbelt/guards/guard_filesystem.go`.

### 5.4 `sessionhost` & `launcher` Post-Exit Lifecycle

In `internal/sessionhost/host.go`:
1. **Types & host lifetime context:**
   - Add memory-only `SecretValues []string` and `RuntimeDirDenied bool` on `GenerationSpec` (`host.go:64-77`, never persisted; `RuntimeDirDenied` is computed during `prepareGeneration` after `policy.ExtraDenied` assembly so notice-only harnesses can also check whether `$AIDE_RUNTIME_DIR` is denied).
   - Add `hostLifeCtx context.Context` and `hostLifeCancel context.CancelFunc` on `Host` (derived from `h.runCtx` in `Host.Run`, and `hostLifeCancel()` called inside `signalLoop` at `host.go:2025-2048` on termination signals so in-flight post-exit transfers abort immediately on shutdown).
   - Add one decoupled callback on `sessionhost.Config`:
     ```go
     type SwitchRequest struct {
         PrevSpec        *GenerationSpec
         NextSpec        *GenerationSpec // pre-validated fresh target spec (ApplyRes still open)
         Candidate       session.State
         ChangeSet       *session.ChangeSet
         GenNum          int
         SourceSessionID string
         PrevStarted     time.Time
         VTFallback      string
     }
     // PrepareSwitch runs post-exit on a harness switch. Returning (nil, notice, nil)
     // uses NextSpec as-is (e.g., fresh mode, empty session, or notice-only harness).
     // Returning (rebuilt, notice, nil) replaces NextSpec and closes old NextSpec.ApplyRes.
     PrepareSwitch func(ctx context.Context, req SwitchRequest) (rebuilt *GenerationSpec, notice string, err error)
     ```
     `PrepareGenerationFunc` stays untouched (4 arguments). `sessionhost` does not import `internal/handoff` or `internal/config`.

2. **Exact `requestRestart` sequence:**
   - **Pre-kill (child still live):**
     - At `host.go:644-646` (redundant same-harness switch guard, kept intact), clear **both** `copyCS.Harness = ""` and `copyCS.TransferMode = ""` so `--harness <current> --transfer <mode>` passes validation cleanly.
     - Remove only the `!switchingHarness` guard at **`host.go:649-658`** so `prevState.HarnessSessionID` is captured before killing `prevGen`.
     - If `switchingHarness && h.vt != nil`, capture `vtPlain, _ := h.vt.SnapshotPlain()` **before** `terminateGen` (while alt-screen TUI content is still intact!).
     - Call `PrepareGeneration(ctx, candidate, csForPrep, prevGenNum+1)` to validate target binary, credentials, SOPS secrets, and sandbox policy **before** signaling `prevGen`.
     - Emit a single coherent pre-kill status line (unless `cs.Quiet`).
   - **Graceful shutdown:**
     - `terminateGen(prevGen, SIGTERM)` → wait for `<-prevGen.waitDone` (note: `waitGeneration` at `host.go:1051-1056` already drains `<-gen.pumpDone` before closing `waitDone`, so no extra `pumpDone` wait is needed).
   - **Post-exit source ID capture & host-scoped context:**
     - On `!switchingHarness`: unlink any stale `handoff-*.md` files in `h.cfg.RuntimeDir` via non-following `os.Remove` (existing same-harness resume flow continues unchanged).
     - On `switchingHarness`:
       - Detach from the caller's HTTP `/v1/apply` request `ctx` onto `transferCtx, cancel := context.WithTimeout(h.hostLifeCtx, 8*time.Second)`.
       - Resolve `srcSessionID` via `cmp.Or(liveSessionID, prevState.HarnessSessionID, trackedID, discovered)` (reading `h.sessionState.HarnessSessionID` under `stateMu`, `$AIDE_RUNTIME_DIR/session_id`, and `discoverSessionIDForGen(transferCtx, prevSpec, prevGen.started)` if still empty) — **then** delete stale `$AIDE_RUNTIME_DIR/session_id`.
       - Invoke `rebuilt, notice, serr := h.cfg.PrepareSwitch(transferCtx, SwitchRequest{...})`.
       - **If `serr != nil`:** Log a 1-line non-fatal warning (`aide: conversation transfer skipped (%v); starting %s fresh (source %s session: %s)`) and **spawn the already-validated `nextSpec` untouched** (its `ApplyRes` was never closed!).
       - **If `rebuilt != nil`:** Close the prior `nextSpec.ApplyRes` *only now* (`_ = nextSpec.ApplyRes.Close(); nextSpec = rebuilt`).
       - Print `notice` (if non-empty and `!cs.Quiet`).
       - Use `h.hostLifeCtx` (1s timeout) for post-switch `SnapshotSessionIDs` (`host.go:815`) so caller HTTP timeout cannot abort `preLaunchIDs`.
   - **Inside `launcher.makePrepareSwitch` (wired in `internal/launcher/launcher.go:942-963`):**
     - Loads `config.Load` and resolves effective mode `cmp.Or(cs.TransferMode, rc.Preferences.HarnessSwitch, config.HarnessSwitchTransfer)`.
     - Always unlinks prior `handoff-*.md` files in `RuntimeDir`.
     - If mode is `"fresh"`: clears `lastPriorBlock = ""` and returns `(nil, "", nil)`.
     - Runs `handoff.Build(...)` with `PrevSpec.Env`, `SourceSessionID`, `PrevStarted`, `VTFallback`, `lastPriorBlock`, and `slices.Concat(PrevSpec.SecretValues, NextSpec.SecretValues)` (never mutating `PrevSpec.SecretValues`'s backing array).
     - If `res.Empty`: returns `(nil, "", nil)` (silent fresh start, no warning).
     - If `targetDesc.HandoffArgs == nil` (notice-only harness): if `NextSpec.RuntimeDirDenied`, unlink `res.HandoffFile` and return fallback error; otherwise commit `lastPriorBlock = res.PriorBlock` and return `(nil, noticeWithPath, nil)` reusing `NextSpec` as-is.
     - Otherwise calls internal `prepareGenerationWithHandoff(...)`, which:
       1. Appends transient `targetDesc.HandoffArgs(res.HandoffFile, srcHarness)` **after** `applyGatewayChoice`/`ApplyLaunchArgs`/`ApplyYoloArgs` (so `codex`'s positional prompt trails all flags and never disrupts `opencode` `args[0]` subcommand checks; never written to `State.UserArgs`).
       2. After `policy.ExtraDenied` is assembled (`sessionhost_prepare.go:479`), checks whether `rtDirPath` or `res.HandoffFile` (including resolved symlink paths) matches any denied rule; if blocked, unlinks `res.HandoffFile` and returns an error so `sessionhost` degrades cleanly to `NextSpec` with a warning notice.
       3. Only after `prepareGenerationWithHandoff` succeeds, commits `lastPriorBlock` in memory (`res.PriorBlock` when `targetDesc.HandoffPassive`, cleared `""` when interactive first-turn prompt).

### 5.5 UX Surfaces (Mid-Session Modal & CLI)

1. **Mid-Session Modal (`Ctrl+b g` → Harness section in `internal/tui/modal/tab_runtime.go`):**
   - Reserve a fixed 1-line header slot above `harnessList` (no layout jump while scrolling): shows a dimmed default summary when no switch is staged, and becomes active (`Conversation: [● Transfer] [○ Fresh]  (t:toggle)`) pre-selected from `Inspect.Available.DefaultHarnessSwitch` whenever a non-current harness is staged.
   - Update both `updateHarnesses` (`695-713`) and `updateMouse` (`578-595`) so both paths reflect the effective transfer mode rather than hardcoding `"Starts fresh conversation on restart"`.
   - Update `DraftState.SetHarness` (`draft.go:732-753`) to clear `d.ChangeSet.TransferMode = ""` when reverting back to the baseline harness.
   - Update `BuildChangeDiff` (which already reads `d.Inspect.Available.DefaultHarnessSwitch`) and `BuildResumePreview` (`resume_preview.go:17,87-98,184-221`, called from `modal.go:663` and `session_confirm.go:476`, taking `defaultTransferMode`) to distinguish four concrete previews:
     - `transfer` + passive harness (`claude`/`pi`/`omp`/`aider`): `transfers conversation silently (idle prompt)`
     - `transfer` + interactive harness (`opencode`/`agy`/`gemini`/`codex`/`copilot`): `transfers conversation via initial catch-up prompt`
     - `transfer` + notice-only harness (`goose`/`amp`/`cursor-agent`): `writes handoff file (prints path on start)`
     - `fresh`: `DiffWarning` `starts fresh conversation`
2. **CLI (`cmd/aide/session_confirm.go` & `cmd/aide/session.go`):**
   - Add `--transfer <transfer|fresh>` to `changeSetFlags` (on `aide session stage` and `aide session apply`).
   - Update `formatChangeSetSummary` (`session_confirm.go:530-536` + callers in `cmd/aide/session.go:242,345`) and `formatResumeSummary` (`session_confirm.go:465-477`) using `resp.Available.DefaultHarnessSwitch` so confirmation and inspect text stay consistent.

---

## 6. Testing & Verification Strategy

- **`internal/harness` unit tests:**
  - Verify `HandoffArgs` / `HandoffPassive` across all 12 launchable harnesses, and verify `StripConflictingArgs` strips `--prompt` and non-codex `-i` while preserving `codex -i <image>`.
- **`internal/handoff` unit tests (table-driven, fixture-based, zero network):**
  - Streaming JSONL extraction with multi-MB lines + compaction-boundary inclusion tests for `claude`, `pi`/`omp`, `codex`, plus `agy`, `gemini`, `aider` (timestamp-sliced), fake-binary `opencode session export` (verifying 7-key allowlist env isolation), `VTFallback`, and empty-session silent fresh start.
  - Security tests: symlink escape rejection (`os.OpenRoot`) AND FIFO non-blocking rejection (`O_NONBLOCK` + `f.Stat()` regular-file check), symlink-poisoned `$AIDE_RUNTIME_DIR/handoff-*.md` resistance (`os.CreateTemp`), stale `handoff-*.md` cleanup, regex + exact-secret redaction (`[REDACTED]`), raw tool-output omission, `<prior_conversation>` closing-tag escaping, and 160 KiB ceiling tail preservation.
- **`internal/config`, `internal/session`, `internal/sessionhost`, `internal/launcher`, `internal/sandbox` tests:**
  - `ResolvePreferences` + `mergePreferences` + `TestJSONSchemaStructParity` (`internal/config/jsonschema_drift_test.go`) verifying `preferences.harness_switch: fresh` survives global and `.aide.yaml` resolution.
  - `ChangeSet` tests: `IsEmpty()` includes `TransferMode`, `Validate()` rejects `TransferMode != ""` without `Harness`, `Apply` unconditionally clears `Gateway` (when `cs.Gateway == ""`) and `UserArgs` on switch.
  - `sessionhost` + `launcher` lifecycle tests: pre-kill `shadowVT` snapshot, post-exit `srcSessionID` discovery, same-harness `--harness <current> --transfer fresh` no-op safety, `PrepareSwitch` rebuild error preserves original `nextSpec.ApplyRes` and spawns fresh without stranding, `SIGTERM` cancels in-flight `PrepareSwitch` via `hostLifeCancel`, CLI `--gateway` override cleared on switch without `--gateway`, in-memory multi-hop `lastPriorBlock` preservation across `A -> B (passive) -> cap restart -> C`, `policy.ExtraDenied` blocking `$AIDE_RUNTIME_DIR` triggers clean fresh fallback, non-switching restart unlinks `handoff-*.md`, `SecretValues` scrubbed from Gen 0 & Gen N transcripts, and transient `HandoffArgs` appended after gateway/yolo flags and never written to `State.UserArgs`.
  - Sandbox policy tests (`internal/sandbox/{darwin,linux,policy_contract}_test.go`): verify canonicalized `NewRuntimeDir` path is readable on macOS Seatbelt and Linux Landlock/bwrap.
- **`internal/tui/modal` & `cmd/aide` tests:**
  - Pre-selected default, `t` toggle, `SetHarness` revert clearing `TransferMode`, keyboard + mouse parity, `BuildResumePreview` across all 4 modes, and CLI `formatChangeSetSummary` / `formatResumeSummary` (`cmd/aide/session_test.go`).
- **Quality gates:** `make all`, `make lint`, `make security/gosec`, and doc-sync (`docs/cli-reference.md`, `docs/configuration.md`, `docs/sandbox.md`, `DESIGN.md`).

---

## 7. Thin Vertical Slice Plan (Preview for Step 4)

| Story | Scope & Seams (`Touch:`) | Verification (`Verify:`) |
|---|---|---|
| **S1. Harness Handoff Contracts & `internal/handoff` Engine** | `internal/harness/{harness,resume,resume_test}.go`, `internal/handoff/{types,extract,scrub,handoff,extract_test,scrub_test,handoff_test}.go` | `go test -race ./internal/harness/... ./internal/handoff/...` |
| **S2. Config, ChangeSet & Safe Post-Exit `sessionhost`/`launcher` Lifecycle** | `internal/config/{schema,project_layers,jsonschema_drift_test}.go`, `schemas/{config,project}.schema.json`, `internal/session/changeset.go`, `internal/sessionctl/{types,fallback}.go`, `internal/sessionhost/host.go`, `internal/launcher/{launcher,runtime,sessionhost_prepare,handoff_wire}.go` | `go test -race ./internal/config/... ./internal/session/... ./internal/sessionctl/... ./internal/sessionhost/... ./internal/launcher/... ./internal/sandbox/...` |
| **S3. Mid-Session Modal & CLI `--transfer` UX** | `internal/tui/modal/{draft,tab_runtime,resume_preview,modal}.go`, `cmd/aide/{session,session_confirm,session_test}.go` | `go test -race ./internal/tui/modal/... ./cmd/aide/...` |
| **S4. Docs Sync & Full Quality Gates** | `docs/{cli-reference,configuration,sandbox}.md`, `DESIGN.md` | `make all && make lint && make security/gosec` |

**DAG:** `S1 → S2 → S3 → S4`

---

## 8. Review Records

- **Review Mode:** Full — user selected EGM multi-perspective review (`egm-design`, `egm-zoom-out`, `egm-codebase-details`, `egm-comprehension`) + Ponytail review.
- **Evidence Provenance:** `feat/runtime-tui-session-control` @ `f451fda`.
- **Round 1 (v1 → v2) Summary:** All 6 Blockers and all Majors/Nits resolved (deferred `unisessions` Path 1 out of v1, eliminated symlink-write & transcript-exfiltration escapes, fixed `ApplyRes` stranding & pre-kill `shadowVT` snapshot, fixed `HandoffArgs`/`StripConflictingArgs`/`Gateway`/`UserArgs`, fixed schema/test paths & `ResolvePreferences`, added `PrepareSwitch` callback).
- **Round 2 (v2 → v3) Dispositions (2026-12-01):**
  - **Blockers (all resolved in v3):**
    1. *`os.OpenRoot` + `O_NONBLOCK` required simultaneously* (`egm-design` #1, `egm-comprehension` #6) → **Resolved (§5.3.1):** `root.OpenFile(relPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)` + `f.Stat()` regular-file & 32 MiB checks.
    2. *Multi-hop disk re-read from agent-writable `$AIDE_RUNTIME_DIR`* (`egm-design` #2, Ponytail #1, `egm-comprehension` #5) → **Resolved (§5.3.2):** Kept `lastPriorBlock` strictly in host memory inside `makePrepareSwitch` closure (tamper-proof, survives non-switching restarts, covers passive & notice-only hops).
    3. *`ChangeSet.IsEmpty()` missing `TransferMode` & same-harness `--transfer` validation crash* (`egm-codebase-details` #1, Ponytail #2) → **Resolved (§5.1, §5.4):** Added `&& cs.TransferMode == ""` to `IsEmpty()` and cleared `copyCS.TransferMode = ""` alongside `copyCS.Harness = ""` at `host.go:645`.
    4. *In-memory source/target secret values unavailable in `makePrepareSwitch`* (`egm-design` #4, `egm-codebase-details` #3, Ponytail #3, `egm-comprehension` #4) → **Resolved (§5.3.3, §5.4):** Added memory-only `GenerationSpec.SecretValues []string` populated in `launcher.go` and `sessionhost_prepare.go`.
    5. *`policy.ExtraDenied` check on `$AIDE_RUNTIME_DIR` not wired* (Ponytail #4, `egm-comprehension` #3) → **Resolved (§5.4):** Verified after `policy.ExtraDenied` assembly (`sessionhost_prepare.go:479`); unlinks and falls back cleanly on deny.
  - **Majors & Nits (all resolved in v3):**
    - Unconditional `Gateway` reset + clear inherited CLI `l2.Credentials`/`l2.CredentialsSet` on switch without `--gateway` (`egm-codebase-details` #2, `egm-comprehension` #1) → §5.1.
    - Canonicalize parent dir in `NewRuntimeDir()` instead of widening `guard_filesystem.go` (`egm-design` #3, `egm-codebase-details` #4, `egm-comprehension` #7) → §3.3, §5.3.3, §7.
    - Explicit 7-key allowlist `cmd.Env` for `opencode session export`, dropping `internal/envscrub` import from `internal/handoff` (`Ce = 1`) (Ponytail #5) → §3.2, §5.3.1.
    - Wire non-switching `handoff-*.md` cleanup in `host.go:760`, specify `hostLifeCtx`/`hostLifeCancel` in `signalLoop` + `host.go:815`, drop redundant 500ms `pumpDone` wait, append `HandoffArgs` after gateway/yolo flags (`egm-design` #4/N5, `egm-codebase-details` #5/N6, Ponytail #6/#8) → §5.4.
    - Add `internal/launcher/{launcher,runtime}.go` to S2 and `cmd/aide/{session,session_test}.go` to S3, plus comprehension polish (`egm-codebase-details` #5, Ponytail #7, `egm-comprehension` #8–#10) → §1, §5.4, §5.5, §7.
- **Round 3 Final Sign-Off (2026-12-01):**
  - `egm-design` (`4b51f928`): **Approved** — 0 Blockers, 0 Majors; 3 implementation nits (`slices.Concat`, `RuntimeDirDenied bool`, commit `lastPriorBlock` post-rebuild) folded into §5.4 above.
  - `Ponytail` + codebase verification (`c34b0aff`): **Verdict: Ship.** — 0 Must-fix, 0 Should-fix.
- **Review Status:** Full Review Complete & Signed Off (0 unresolved Blockers or Majors; evidence refreshed against `530df4e` — non-material `host.go` shutdown hardening) — Approved by user (2026-12-01).
