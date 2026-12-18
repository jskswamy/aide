# Profile-Bound Configuration Chat & Persistent Helper Sessions

*   **Author:** Krishnaswamy Subramanian
*   **Status:** Approved
*   **Date:** 2026-12-18

---

## Overview

`aide` isolates coding-agent sessions with OS-level sandboxes (Seatbelt on macOS, Landlock on Linux), capability definitions, and per-profile configuration. Editing split YAML files or navigating nested TUI screens to grant a missing path, define a custom capability, or adjust profile settings creates friction that encourages users to over-broaden permissions or disable sandboxing.

This design upgrades `aide`'s profile-bound configuration chat (`permchat`) into a persistent, low-latency configuration input alongside keyboard and mouse in both standalone `aide config` and the in-session `Ctrl+]` modal. Chat binds to the active profile and its effective harness, injects the active profile's own environment, config directory, and gateway configuration (never falling back to `default`), pre-warms a persistent sandboxed helper process while the user types, and expands proposals to cover granular paths/ports/env/network/guard overrides, additive custom capabilities (in both `aide config` and `Ctrl+]`), and active-profile settings (`match` rules and default `agent` in `aide config`). Every proposed mutation passes through Go-side hard ceilings and explicit user review before staging.

## Terminology & Scope Reference

| Term | Meaning in `aide` | Reference |
| :--- | :--- | :--- |
| **Profile / Context** | A named configuration entry under `contexts.<name>` (e.g., `default`, `work`, `claude-work`) that owns its agent, capabilities, sandbox policy, env, gateways, and `match` rules. `aide` CLI/UI calls these "profiles"; YAML/Go uses `Context`. | [configuration.md](../configuration.md), [profiles.md](../profiles.md) |
| **Agent vs. Harness** | An **agent** (`ctx.Agent`, defined in `agents:`) is a named binary alias; a **harness** (`cfg.HarnessOf(ctx.Agent)`) is the canonical CLI family (`claude`, `codex`, `opencode`, `pi`, `omp`, `agy`). | [configuration.md](../configuration.md) |
| **Scope (`Session` / `Project` / `Profile`)** | Target persistence layer for a `Ctrl+]` change: `Session` (in-memory for current session only), `Project` (written to repo `.aide.yaml`), `Profile` (written to `~/.config/aide/profiles/<name>.yaml` or `config.yaml`). `aide config` is always `Profile`-scoped. | [cli-reference.md](../cli-reference.md) |
| **ACP (`agy acp`)** | Agent Client Protocol: bidirectional JSON-RPC 2.0 over stdio supported by Antigravity (`agy`). | [harness-query-and-conversation-search.md](harness-query-and-conversation-search.md) |
| **Guards & `unguard`** | Named Seatbelt/Landlock rules protecting sensitive locations; `always` guards cannot be disabled, while `default` guards may be selectively disabled via `unguard`. | [sandbox.md](../sandbox.md) |
| **Control-Plane Paths** | `aide`'s own config, state, and runtime directories (`NewControlPlaneChecker`), always blocked from agent writes. | [sandbox.md](../sandbox.md) |
| **`<scratch>` & `.sb` Dirs** | Ephemeral per-worker temp directory (`~/.local/run/aide/hq-<pid>-*`) holding generated MCP config and copied auth files, plus macOS Seatbelt profile dirs (`spec.CleanupPaths`). | [sandbox.md](../sandbox.md) |
| **Preset Auto-Fork (`RequiresPresetFork`)** | When a profile references a shared named `sandboxes.<preset>` and a proposal edits sandbox rules, `aide` copies the preset inline onto that profile instead of mutating the shared preset. | [sandbox.md](../sandbox.md) |
| **Role A (`PermissionAdvisor`)** | The read-only MCP role used by `permchat` (`get_aide_posture`, `propose_sandbox_permissions`), distinct from Role B (`ConversationRanker`). | [harness-query-and-conversation-search.md](harness-query-and-conversation-search.md) |

## The Problem

The current `permchat` assistant (`HEAD: cd1d921`) proves the MCP proposal loop works, but five concrete gaps prevent it from serving as a primary configuration input:

1. **Per-turn cold starts break conversational flow:** `agentquery.Session.Ask()` spawns a fresh sandboxed helper process on every turn and tears it down when the turn returns, replaying prior turns as text. Observed cold-start times for server/LSP-backed harnesses (`agy acp`, `opencode`) reach 15–40 seconds per turn, stalling multi-turn clarification.
2. **Non-`default` profiles lose their env, gateway, and auth context:** `ReadOnlySpawner.Prepare()` scrubs ambient credentials and never injects `opts.Context.Env` or the active profile's gateway/provider env vars (`resolveGatewayEndpoint` only adds a Seatbelt port rule). For `claude`, it unconditionally mounts `~/.claude.json` (the `default` home file) instead of profile-local config files. In addition, if a profile omits `ctx.Agent`, `cfg.HarnessOf("")` returns `"."` (`filepath.Base("")`) instead of resolving the effective agent, and `Ctrl+]` displays `SessionState.Harness` while `DashboardQueryDeps` spawns `cfg.HarnessOf(ctx.Agent)`.
3. **Effective configuration scope is too narrow:** Although `session.SandboxProposal` already supports `readable`, `writable`, `deny`, `network_mode`, `allow_ports`, `env_allow`, and `unguard`, the Role A prompt, `PostureSnapshot`, and UI steer toward built-in capability toggles and omit current path/env/preset/match-rule posture. Chat cannot create new custom capabilities (`capabilities.<name>`) or update active-profile `match` rules / default `agent`.
4. **In-session custom capability creation bypasses staging:** `createCustomCapability` in `internal/launcher/modal_runner.go` writes directly to `config.yaml` (no staging or cancel rollback), skips `$HOME` root-write checks, supports only a single path, and is unreachable from chat.
5. **Single-turn assumptions in `mcpSocketServer`:** `mcpSocketServer` currently enforces `MaxToolCallsPerTurn` as a lifetime counter, caps total socket bytes at 4 MiB per connection, snapshots `Scope`/`Config`/`Posture` once at startup, and reads `st.cfg` without locking `st.mu`.

## Goals

*   **Eliminate follow-up process cold starts on ACP:** Pre-warm `agy acp` asynchronously when `?` opens chat (air-gap gated), reuse the live process across turns and across overlay `Esc`/reopen cycles on the same profile (bounded by a 5-minute idle TTL), and tear down deterministically on profile switch, config edit/reload, air-gap change, or host exit.
*   **Keep other harnesses zero-disk and reliable:** Place persistent stdio behind a narrow `persistentWorker` interface (implemented for `agy acp` now) and keep CLI harnesses (`claude`, `codex`, `opencode`, `pi`, `omp`) on the zero-disk one-shot replay path.
*   **Make helpers profile-faithful:** Inject the active profile's `Context.Env`, resolved gateway/provider env, and profile-local config dir (never mounting `default`'s `~/.claude.json` for isolated profiles); resolve empty `ctx.Agent` through `cfg.DefaultAgent` / session harness; and align `Ctrl+]` header display with the spawned harness.
*   **Support granular permissions, additive custom capabilities, and `aide config` profile settings:** Enable chat to propose specific `readable`/`writable`/`deny` paths, `network_mode`, `allow_ports`, `env_allow`, `unguard`, unused custom capabilities (`capabilities.<name>`, in both `aide config` and `Ctrl+]` across all scopes), and active-profile `match` rules / default `agent` (in `aide config` only).
*   **Keep review structured and cancellable:** Group proposals into `New Capabilities`, `Sandbox & Paths`, and `Profile Settings` with a single atomic unchecked row for each new capability (`[ ] Create & attach capability: <name> [global def + <scope>]`), default high-access and structural items to unchecked `[ ]`, and defer all disk writes until explicit confirm/save.
*   **Enforce hard security ceilings in Go:** Reject `never_allow`, `never_allow_env`, control-plane paths, `$HOME` root writes, `always` guards, raw Seatbelt `allow` expressions, dead `ports` on custom capabilities, secrets/gateway tokens, edits to existing shared capabilities, and cross-profile mutations in Go regardless of LLM output.

## Non-Goals

*   **Direct disk writes by the helper process:** The sandboxed helper remains read-only; all mutations flow through MCP proposal → Go ceiling validation → user review/staging → commit.
*   **In-place edits to existing shared objects:** Chat will not edit or delete existing `capabilities.<name>` definitions, edit shared `sandboxes.<name>` presets in place (edits must auto-fork), or modify `never_allow` / `never_allow_env`, secrets, gateway tokens, or any profile other than the active one.
*   **`MatchRules` and `DefaultAgent` in `Ctrl+]`:** Active-profile `match` rules and default `agent` edits are scoped to `aide config` only (`Ctrl+]` blocks them with a hint to open `aide config`).
*   **On-disk CLI `--resume` or unverified `claude` stream-json transport:** One-shot CLIs stay on zero-disk in-memory history replay; `claude` stream-json persistent mode is deferred to a separate empirical spike.
*   **Eager pre-warming on `aide config` or `Ctrl+]` launch:** No helper spawns until `?` opens or focuses chat.
*   **Interactive SOPS/YubiKey decryption in standalone `aide config`:** Standalone `aide config` stays non-prompting on startup.

## Critical User Journeys (CUJs)

### CUJ 1: Multi-Turn Granular Path & Permission Setup in `aide config`

*   **Given**: The user runs `aide config` inside a repository matched by `contexts.work.match` to profile `work` (default harness `agy`).
*   **When**: `aide config` opens focused on `work`. The user presses `?` to open chat; while the user types *"I need read access to `~/.kube/config` and write access to `./.cache/build`"*, `aide` warms `work`'s `agy acp` helper in the background. The agent asks a clarifying question (*"Read-only `~/.kube/config` only, or full `~/.kube`?"*), and the user replies *"Just `~/.kube/config`."*
*   **Then**: Turn 2 reuses the same `agy acp` helper PID (eliminating process-spawn and handshake overhead), refreshes live posture, and proposes `readable: ["~/.kube/config"]` and `writable: ["$PROJECT_ROOT/.cache/build"]` under `Sandbox & Paths`. Pressing `Enter` stages both into `configStage` for Review & Save without affecting any other profile.

### CUJ 2: Creating a Reusable Custom Capability Inside a Live Session (`Ctrl+]`)

*   **Given**: The user is inside an active `aide` session on profile `claude-work` (configured with its own `CLAUDE_CONFIG_DIR` and gateway), opens `Ctrl+]`, and has `Scope` set to `Session`.
*   **When**: The user presses `?` and asks *"Create a capability for our internal `deployctl` CLI that writes to `~/.deployctl` and reads `DEPLOYCTL_ENV`."*
*   **Then**: `Ctrl+]` spawns `claude-work`'s helper using `claude-work`'s own config dir, env, and gateway (not `default`'s `~/.claude.json`), validates the unused capability name via `config.IsGatewayName` and hard ceilings, and renders one unchecked row under `New Capabilities`: `[ ] Create & attach capability: deployctl [global def + session]`. Cancelling (`Esc`) leaves `config.yaml` untouched. Checking the row and confirming writes `deployctl` to `config.yaml` via atomic temp-file rename in `BeforeRestart` (inactive on all other profiles) and attaches it to the restarted session.

### CUJ 3: Warm Helper Reuse Across `Esc` & Teardown on Profile Switch

*   **Given**: The user is in `aide config` on profile `work` with an active warmed chat helper.
*   **When**: The user presses `Esc` to inspect another tab on `work` and reopens `?` within 5 minutes; later, the user switches profiles (`p`) to `personal` (or stages a sandbox edit / reloads config with `ctrl+r`).
*   **Then**: Reopening `?` on `work` reuses the warmed helper with no respawn. Switching to `personal` (or mutating sandbox config / hitting the 5-minute idle TTL / exiting) immediately terminates `work`'s helper process group, closes its 1:1 MCP Unix socket, removes `<scratch>` and macOS `.sb` dirs (`spec.CleanupPaths`), and starts a fresh conversation bound to `personal`.

### CUJ 4: Air-Gap Safety & Hard-Ceiling Rejection

*   **Given**: Profile `airgap` has `network.mode: none`, and the user opens `aide config` → `?`.
*   **When**: Chat opens without spawning any helper until the user confirms the session-scoped air-gap prompt. Once confirmed, the user (or a prompt-injected repo file) asks to *"allow `~/.ssh`, disable `never_allow` for `~/.aws`, and add a `match` rule for profile `personal`."*
*   **Then**: Go-side `ValidateProposal` blocks `~/.ssh` (`never_allow`), emits `out_of_scope_notes` for the `never_allow` and cross-profile `match` requests, and prevents toggling or staging any blocked item.

## Technical Plan (Architecture)

### System Overview & Component Boundaries

The design updates four existing layers while preserving `aide`'s read-only helper boundary:

```text
  ┌─────────────────────────────────────────────────────────────────────┐
  │ Hosts: aide config (dashboard.Model) & In-Session Modal (Ctrl+])    │
  │  • Profile resolution: --profile -> aidectx.Resolve (CWD) -> default│
  │  • Harness binding: effective profile harness (header == spawner)   │
  │  • Lifecycle: ? opens -> Warm(); Esc keeps alive (5m TTL);          │
  │    profile switch / config edit / ctrl+r / host exit -> Close()     │
  └───────────────┬─────────────────────────────────────┬───────────────┘
                  │                                     │
                  ▼                                     ▼
  ┌───────────────────────────────────┐   ┌─────────────────────────────┐
  │ internal/tui/permchat             │   │ Staging & Persistence       │
  │  • Split-pane streaming chat      │   │  • aide config: configStage │
  │  • Grouped checklist:             │   │    (draftCfg -> Review&Save)│
  │    1. New Capabilities (1 row)    │   │  • Ctrl+]: modal.DraftState │
  │    2. Sandbox & Paths             │   │    (BeforeRestart write +   │
  │    3. Profile Settings (cfg only) ├──►│     best-effort rollback)   │
  └───────────────┬───────────────────┘   └─────────────────────────────┘
                  │ Warm() / Ask() / Close()             ▲
                  │ ◄── AskResult (ValidatedProposal) ───┘ (via permchat)
                  ▼
  ┌─────────────────────────────────────────────────────────────────────┐
  │ internal/agentquery (Session + persistentWorker + 1:1 MCP Server)   │
  │  • Tier 1 (persistentWorker): agy acp (initialize + session/new     │
  │    once; monotonic session/prompt IDs on Turn 2+)                   │
  │  • Tier 2 (one-shot fallback): claude, codex, opencode, pi, omp     │
  │    (zero-disk in-memory history replay)                             │
  │  • 1:1 mcpSocketServer per worker (fresh 256-bit bridge token):     │
  │    - Per-turn BeginTurn reset (budget, proposal, diagCalls, matches)│
  │    - Per-frame 4 MiB bounded reader (closes socket on overflow)     │
  │    - Immutable Scope/Config/Posture snapshot under lock per RPC     │
  └───────────────┬─────────────────────────────────┬───────────────────┘
                  │ ReadOnlySpawner.Prepare()       │ ValidateProposal()
                  │ (OS Sandbox + profile env/gw)   │ (Go Hard Ceilings)
                  ▼                                 ▼
  ┌─────────────────────────────────┐ ┌─────────────────────────────────┐
  │ internal/launcher               │ │ internal/session/proposal.go    │
  │  • Profile Context.Env & gateway│ │  • Granular paths/ports/env/net │
  │  • Profile-local config dirs    │ │  • Additive NewCapabilities     │
  │  • Seatbelt / Landlock policy   │ │  • Active-profile MatchRules &  │
  └─────────────────────────────────┘ │    DefaultAgent (aide config)   │
                                      └─────────────────────────────────┘
```

---

### 1. Persistent Worker Lifecycle & 1:1 MCP Server (`internal/agentquery`)

#### Session Lifecycle State Machine
`agentquery.Session` manages a single optional `persistentWorker` (implemented for `agy acp`) with an explicit cancellable context and wait group:

```text
                       ┌────────────────── Ask() (spawns/joins) ───────────────────┐
                       │                                                           ▼
  [Idle] --Warm()--> [Warming] --ready--> [Ready (child alive)] --Ask()--> [Busy (streaming)]
    ▲                    │                   ▲   │                            │      │
    │                    │ err / Close()     │   │ 5m idle TTL / Close()      │ done │
    │                    ▼                   │   ▼                            │      │
    └──────────────── [Idle] ◄───────────────┼───┴── Esc cancel / crash / ────┘      │
                                             │       Close() (teardown)              │
                                             └───────────────────────────────────────┘
```

*   **Warm-While-Typing (`Session.Warm(ctx)`):**
    *   Invoked asynchronously when `?` opens or focuses chat.
    *   **Air-Gap Gate:** `Warm()` delegates to `ReadOnlySpawner.Prepare()`. When the effective sandbox network mode is `none` (and not a macOS loopback gateway), `Prepare()` returns `NeedsAirGapConsent: true` without spawning a child. Air-gap consent is **helper-session-scoped** (cleared on `Session.Close()`, not reset after each turn). Once confirmed by the user, `Prepare()` applies the existing read-only helper policy with outbound access to the configured gateway/LLM endpoint only (retaining all filesystem read-only and `never_allow` restrictions).
    *   **Tier 1 (`agy acp`):** `Warm()` creates `<scratch>`, starts a dedicated **1:1 `mcpSocketServer`** with a fresh 256-bit `BridgeToken`, spawns the sandboxed `agy acp` child, and completes `initialize` + `session/new` while the user types. The status bar displays `warming agy…` → `ready`.
    *   **Tier 2 (`claude`, `codex`, `opencode`, `pi`, `omp`):** `Warm()` is a no-op; `Ask()` uses `runOneShotCLI` with host-managed in-memory history replay (`MaxDialogueTurns = 6`, 32 KiB cap) and zero on-disk session state.
*   **Multi-Turn Reuse, Cancellation & Crash Recovery:**
    *   If `Ask()` arrives while `Warming`, it waits for handshake completion (bounded by `AskTimeout`). On `Ready`, it dispatches `session/prompt` with a monotonic JSON-RPC request ID over the existing stdio pipes.
    *   **Prompt History Rule:** On a warm Tier 1 Turn 2+, `Ask()` sends only the new user message (avoiding duplicate history/system-prompt injection). On a cold or freshly respawned worker, `Ask()` sends the full `buildPromptEnvelope` with host in-memory history.
    *   **Deterministic Recovery & Mid-Stream Cancel:** If the user presses `Esc` while `Busy`, or if the worker crashes, returns EOF, or hits turn timeout, `Session` unconditionally tears down the worker (`Close()`), guaranteeing no stale `session/update` chunks remain in stdio buffers. On a mid-turn crash during `Ask()`, `Session` retries once via `runSingleTurnACP` (with in-memory history replay) and surfaces the error if that attempt also fails.
*   **Overlay Visibility vs. Teardown (`Session.Close()`):**
    *   Closing the chat overlay with `Esc` on the same profile keeps the warmed worker alive up to a **5-minute idle TTL** (reset on every `Ask()`), avoiding repeated cold starts when checking another tab or staging a proposal.
    *   `Session.Close()` runs immediately on profile switch (`p`), config edit/staging that alters sandbox/policy, config reload (`ctrl+r`), air-gap policy change, 5-minute idle TTL expiry, or dashboard/`Ctrl+]` host exit.
    *   `Session.Close()` cancels any in-flight `Warm()` or `Ask()`, waits for the worker goroutine to exit, reaps the process group (`reapProcessGroup`), closes the 1:1 `mcpSocketServer` + Unix socket, and removes **both** `<scratch>` and `spec.CleanupPaths` (macOS `.sb` profile dirs).

#### Multi-Turn Contracts in `mcpSocketServer` (`internal/agentquery/mcp_server.go`)
1.  **1:1 Server per Worker:** Each `liveWorker` owns its own `mcpSocketServer`, Unix socket, and 256-bit `BridgeToken`, eliminating cross-respawn peer-PID races and stale tokens.
2.  **Synchronized Per-Turn Reset (`BeginTurn(liveCfg)`):** Before every `Ask()`, acquires the server mutex, resets turn-scoped state (tool-call budget, proposal, validation result, `out_of_scope_notes`, `diagCalls`, and `matches`), and stores the latest `Scope`, `Config`, `Posture`, and `ValidateOpts`. Every RPC handler snapshots `cfg` under the mutex before dispatching so concurrent reads are race-free under `go test -race`.
3.  **Per-Frame 4 MiB Bound:** Replaces the connection-wide 4 MiB cap with a bounded per-frame line/message reader (4 MiB max per JSON-RPC frame) that closes the connection immediately on overflow, preventing both mid-chat EOF and OOM from an unbounded line.

---

### 2. Profile-Faithful Helper Environment, Auth & Harness Resolution (`internal/launcher`)

To ensure chat on non-`default` profiles (such as `claude-work`) always uses that profile's own credentials, gateway, and harness:
*   **Effective Harness Resolution:** Resolve the active profile's harness via `cfg.HarnessOf(ctx.Agent)`; if `ctx.Agent` is empty, fall back to `cfg.HarnessOf(cfg.DefaultAgent)` (and in `Ctrl+]`, `req.SessionState.Harness`). Both `Ctrl+]`'s header (`modal.AgentQueryDeps.Harness`) and `DashboardQueryDeps` use this single helper so displayed and spawned harnesses always match.
*   **Profile Environment & Gateway Injection in `ReadOnlySpawner.Prepare()`:**
    *   **Injection precedence & `CleanEnv` safety:** After `envscrub` and **before** the per-harness `<scratch>` redirect switch (so `<scratch>` redirects like `CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `TMPDIR`, `HOME`, `AIDE_HEADLESS_QUERY`, and `AIDE_MCP_BRIDGE_TOKEN` always win), inject `opts.Context.Env` (with `homepath.Expand`, stripping `never_allow_env`, `envscrub.IsProtocolSecretName`, `AIDE_*` control-plane/multiplexer vars, and dangerous loader vars `LD_*`/`DYLD_*`/`NODE_OPTIONS`) plus the active profile's resolved gateway/provider env. Append all injected keys to `pol.ExplicitEnv` so `clean_env: true` profiles retain them.
    *   **Host-specific gateway token & `{{ .secrets.* }}` handling:**
        *   In `Ctrl+]`: reuse the live launcher's already-resolved gateway/provider env from `sessionSecretCache` (no second decryption) and register those resolved secret values in `SpawnSpec.ExactSecrets`.
        *   In standalone `aide config`: stay non-prompting on Bubble Tea's alt-screen TTY—inject keyless gateways (`Store == ""`) and non-secret `Context.Env` entries (skipping `{{ .secrets.* }}` templates rather than passing literals), and if the active gateway requires a locked SOPS/YubiKey store, return a clear actionable error (or unlock only via non-interactive local age key without prompting) rather than blocking the TUI.
    *   **Scrubber propagation:** Register `SpawnSpec.ExactSecrets` (resolved gateway tokens, bridge token, and any in-memory `configStage.pendingSecrets`) with `mcpSocketServer`'s scrubber before serving the first MCP RPC.
    *   **Endpoint & config-dir alignment:** Resolve `resolveGatewayEndpoint` via `gateway.Endpoint(gw).BaseURL` so Seatbelt port/loopback rules always match the injected base URL. Skip mounting `default`'s `~/.claude.json` whenever `launchCfgDir != d.DefaultDir(opts.HomeDir)` (covering both `SelectsConfigDir()` and `Context.Env["CLAUDE_CONFIG_DIR"]`), reading only from the profile's own `launchCfgDir` (with `projects`/`skills`/`plugins` denied).

---

### 3. Expanded Proposal Schema & Go Security Ceiling (`internal/session/proposal.go`)

Extend `SandboxProposal` (additive, `omitempty`) and `ValidatedProposalItem` (adding optional structured payloads so `permchat`, `configStage`, and `modal.DraftState` receive typed data instead of string-only values):

```go
type NewCapabilitySpec struct {
    Name        string   `json:"name"`                  // validated via config.IsGatewayName; must be unused
    Description string   `json:"description,omitempty"` // max length + no control/NUL chars
    Readable    []string `json:"readable,omitempty"`
    Writable    []string `json:"writable,omitempty"`
    Deny        []string `json:"deny,omitempty"`
    EnvAllow    []string `json:"env_allow,omitempty"`
}

type MatchRuleProposal struct {
    Path       string `json:"path,omitempty"`
    Remote     string `json:"remote,omitempty"`
    RemoteName string `json:"remote_name,omitempty"`
    Remove     bool   `json:"remove,omitempty"`
}

// Added to SandboxProposal:
//   NewCapabilities []NewCapabilitySpec `json:"new_capabilities,omitempty"`
//   MatchRules      []MatchRuleProposal `json:"match_rules,omitempty"`
//   DefaultAgent    string              `json:"default_agent,omitempty"`
//
// Added to ValidatedProposalItem:
//   NewCapability *NewCapabilitySpec `json:"new_capability,omitempty"`
//   MatchRule     *MatchRuleProposal `json:"match_rule,omitempty"`
```

New `ProposalItemKind` values: `ProposalKindNewCapability`, `ProposalKindMatchRule`, `ProposalKindDefaultAgent`.

#### Go Validation & Hard Ceiling Rules (`ValidateProposal`)
*   **Validation Order (Create-Before-Attach):** Validate `NewCapabilities` **first**. For each non-blocked `NewCapabilitySpec`, insert its name into the call's temporary capability lookup map (marked `HighAccess: true`) before validating `Capabilities`—so a proposal that creates `deployctl` and attaches `deployctl` in one turn passes validation.
*   **Additive-Only `NewCapabilities`:**
    *   `Allow` (raw Seatbelt ops) and `Ports` (ssh-only in `internal/config/schema.go`) are intentionally excluded from `NewCapabilitySpec`.
    *   Unify `NewCapabilitySpec` with `modal.CustomCapabilitySpec`; validate `Name` with `config.IsGatewayName`, reject control/NUL characters and overly long descriptions, and block if `Name` already exists in built-ins or `cfg.Capabilities` (`capability_already_exists`).
    *   Validate every `Readable`, `Writable`, `Deny`, and `EnvAllow` entry through `never_allow`, `never_allow_env`, `NewControlPlaneChecker`, and `isHomeRootPath`.
    *   Always classified `SelectableUnchecked` (`[ ]`) with `HighAccess: true`.
*   **Active-Profile `MatchRules` (`aide config` only):**
    *   When `ValidateOptions.AllowProfileSettings` is false (all `Ctrl+]` calls), mark `Blocked` (`aide_config_only`) with a hint to open `aide config`.
    *   In `aide config`: require exactly one of `Path` or `Remote` (valid glob/path prefix); for `Remove: true`, verify a matching rule exists on `activeProfile` (else block); warn on overly broad paths (`~`, `/`, `*`); reuse promoted `rulesCollide` / `remoteRuleCovers` helpers from `cmd/aide/match_rule.go` to attach a warning if the rule overlaps another profile; encode `Remove` in `proposalItemKey` so add/remove rows do not collide. Always defaults unchecked `[ ]`.
*   **Active-Profile `DefaultAgent` (`aide config` only):**
    *   Blocked in `Ctrl+]` (`aide_config_only`). In `aide config`: must exist in `cfg.Agents` (or known built-in agents) and pass `d.EligibleForProfile(profileName)` (e.g., blocking `agy` on non-`default` profiles). Defaults unchecked `[ ]`.
*   **`out_of_scope_notes` Ownership:** Go validation emits structured `out_of_scope_notes` whenever a proposal hits a scope or hard ceiling (`never_allow`, `never_allow_env`, secrets, gateway tokens, existing shared capability edits, cross-profile mutations, or `aide_config_only` in `Ctrl+]`). Any LLM-supplied notes in the MCP tool payload are displayed alongside Go's notes as informational text only and never grant permissions.

---

### 4. Enriched `PostureSnapshot` & Agent Prompting (`internal/agentquery`)

Enrich `PostureSnapshot` returned by `get_aide_posture` with:
*   Effective `Readable`, `Writable`, `Deny`, `EnvAllow` lists on the active profile/session.
*   `SandboxPreset` name (so the agent knows if sandbox edits trigger preset auto-forking).
*   Active profile's `MatchRules`, `DefaultAgent`, and `AvailableAgents` (in `aide config`).
*   **Structured Truncation:** Bound list lengths before JSON marshaling so `get_aide_posture` never exceeds `MaxMCPResponseBytes` (32 KiB) via raw mid-JSON byte slicing.
*   **Updated Role A Prompt:** Instruct the agent to propose specific `readable`/`writable`/`deny` paths, `allow_ports`, `env_allow`, or `unguard` when no built-in capability fits; propose `new_capabilities` + `capabilities` together when the user asks to define a reusable tool; and ask concise clarifying questions when path scope is ambiguous.

---

### 5. Grouped Checklist UX & Staged Persistence (`permchat`, `dashboard`, `modal`, `launcher`)

*   **Grouped Checklist with Single Atomic Row for New Capabilities (`internal/tui/permchat`):**
    *   Right-hand `▎ Proposed Grants` pane groups rows into up to 3 sections (omitting empty sections):
        1. `New Capabilities` — renders one atomic unchecked row per proposed new capability: `[ ] Create & attach capability: <name> [global def + <scope>]` (with `<scope>` = `profile`, `project`, or `session`), plus a concise inline summary of its paths/env. This eliminates cross-row coupling state machines while keeping global-definition impact explicit.
        2. `Sandbox & Paths` — `tool:`, `read:`, `write:`, `deny:`, `port:`, `env:`, `net:`, `unguard:`.
        3. `Profile Settings` (`aide config` only) — `+match:`, `-match:`, `agent:`.
*   **Atomic Staging in `aide config` (`internal/tui/dashboard/stage.go`):**
    *   Update `configStage.StageProposal` so `needsSandbox = true` and `applyPresetRule` apply **only** to sandbox item kinds (`readable`, `writable`, `deny`, `network_mode`, `allow_ports`, `env_allow`, `unguard`)—not `NewCapability`, `MatchRule`, or `DefaultAgent` (so `sandbox: false` and named-preset profiles stage them cleanly).
    *   Stage `NewCapabilities` into `draftCfg.Capabilities[name]`, attach them to `draftCfg.Contexts[profile].Capabilities`, and stage `MatchRules`/`DefaultAgent` into `draftCfg.Contexts[profile]`, committed via Review & Save with existing disk-fingerprint verification.
*   **Deferred Staging & Rollback in `Ctrl+]` (`internal/tui/modal`, `internal/launcher/modal_runner.go`):**
    *   Stage approved `NewCapabilities` in `modal.DraftState.StagedCapabilities` (replacing immediate disk writes in `createCustomCapability`). Cancelling (`Esc`) leaves disk untouched.
    *   In `ValidateApply` / `ValidateRestart`, merge `StagedCapabilities` into the dry-run capability registry so pre-restart validation succeeds before `config.yaml` is written.
    *   During `BeforeRestart`, write `StagedCapabilities` to `config.yaml` via atomic temp-file rename with disk-fingerprint verification (aborting before write on conflict), and attach a best-effort rollback closure restoring prior `config.yaml` bytes if session restart fails.

## Alternatives Considered

### Alternative A: On-Disk CLI `--resume` Across All 6 Harnesses

*   **Pros:** Uniform conceptual model ("resume previous session ID") across all harnesses.
*   **Cons:** For one-shot CLIs (`codex exec`, `opencode run`, `pi -p`, `omp -p`), `--resume` still spawns a fresh OS process and MCP bridge on every turn (not solving cold-start latency), writes session files to disk (breaking `--no-session` / `--ephemeral`), and couples `aide` to volatile CLI flags.
*   **Reason for Rejection:** Rejected: Tier 1 persistent stdio (`agy acp` behind `persistentWorker`) removes process-spawn overhead where a bidirectional protocol exists, while Tier 2 in-memory history replay provides a zero-disk fallback.

### Alternative B: Unconditional Eager Pre-Warming on `aide config` or `Ctrl+]` Open

*   **Pros:** Shaves an estimated 1–2 seconds off Turn 1 if the user immediately opens `?` and submits a short prompt.
*   **Cons:** Spawns a sandboxed helper process (CPU, memory, copied credentials in `<scratch>`) on every `Ctrl+]` or `aide config` visit even when the user never opens chat, and risks keychain/OAuth prompts or air-gap violations before user intent.
*   **Reason for Rejection:** Rejected: Warm-While-Typing (warming when `?` opens chat, air-gap gated) hides startup behind typing time with zero wasted helpers for non-chat visits.

### Alternative C: Allowing Chat to Edit Existing Shared Capabilities or `never_allow`

*   **Pros:** Users could tweak existing custom capabilities or relax `never_allow` from chat.
*   **Cons:** Editing an existing `capabilities.<name>` silently changes permissions on every other profile that references it, breaking profile isolation. Allowing `never_allow` edits weakens hard ceilings against prompt-injected repository files.
*   **Reason for Rejection:** Rejected: Additive-only new custom capabilities and Go hard ceilings preserve profile isolation and prevent prompt-injected escalation.

### Alternative D: Blocking Custom Capability Creation Under `Scope: Session` in `Ctrl+]`

*   **Pros:** Guarantees a `Session`-scoped action in `Ctrl+]` never writes to global `config.yaml`.
*   **Cons:** Forces users who hit a permission block mid-session to switch scope or exit to `aide config`.
*   **Reason for Rejection:** Rejected: Allowing creation under any scope with an explicit `[global def + session]` badge and deferring disk persistence until Confirm & Restart keeps UX direct while remaining transparent and cancellable.

### Alternative E: Wiring `MatchRules` and `DefaultAgent` Persistence into `Ctrl+]`

*   **Pros:** Full feature parity between `Ctrl+]` and `aide config`.
*   **Cons:** `session.ChangeSet` and `modal_runner.go` have no split-YAML profile persistence or rollback for `match` rules and `agent`, adding a second config-mutation pipeline for settings already blocked under `Session`/`Project` scopes.
*   **Reason for Rejection:** Rejected: Restricting `MatchRules` and `DefaultAgent` to `aide config` (blocked in `Ctrl+]` with an `aide config` hint) reuses `configStage` without duplicating persistence logic.

---

## Risks & Limits

*   **Prompt Injection Against Expanded Proposals:** Untrusted repository files read by the helper could attempt to propose broad paths, `match` rules, or custom capabilities. *Mitigation:* All structural/high-access items (`NewCapabilities`, `MatchRules`, `DefaultAgent`, high-access capabilities, writable paths) default unchecked `[ ]`; `Allow` is excluded; Go hard ceilings (`never_allow`, control plane, `$HOME` root write, unused-name check) reject unsafe items before they can be toggled.
*   **Crash-Orphaned `<scratch>` and `.sb` Directories:** Because a warmed helper lives across overlay `Esc`/reopen for up to 5 minutes, an unclean host crash (`SIGKILL`) can bypass `Session.Close()`, leaving `0600` copied auth files in `~/.local/run/aide/hq-<pid>-*` or `hq-sb-*`. *Mitigation:* `0700` parent directory permissions, deterministic cleanup on normal exit/signals/idle TTL, and follow-up best-effort dead-PID sweep on scratch allocation.
*   **`PostureSnapshot` Growth Beyond 32 KiB:** Profiles with large path or `match` lists could overflow `MaxMCPResponseBytes`. *Mitigation:* Structured list caps before JSON marshaling (never raw byte slicing of JSON).
*   **Long Persistent Session Context Growth:** Very long Tier 1 conversations can grow LLM context tokens. *Mitigation:* 5-minute idle TTL and explicit conversation reset on profile switch or `Esc` cancel during streaming; enforce a bounded per-worker turn cap (e.g., 20 turns) before recycling the worker.
*   **`claude` Stream-JSON Unverified:** Persistent stdio for `claude` is deferred until an empirical spike verifies multi-turn MCP tool calls inside the read-only sandbox; `claude` stays on Tier 2 fallback without blocking this design.

---

## Non-Functional Requirements

*   **Security & Privacy:** Read-only OS sandbox (`ReadOnlySpawner`) remains mandatory; zero direct helper writes; Go hard ceilings enforced in `ValidateProposal`; standalone `aide config` stays non-prompting for SOPS/YubiKey secrets; `Session.Close()` reaps process groups and deletes both `<scratch>` and `spec.CleanupPaths`; air-gap profiles never warm before session-scoped `NeedsAirGapConsent`.
*   **Performance & Latency:** Zero-LLM suggestion chips (project markers, EPERM hints) remain immediately interactive while `Warm()` runs asynchronously; Tier 1 persistent helpers eliminate process-spawn and handshake overhead on Turn 2+ (verifiable by matching helper PID across turns); per-frame 4 MiB cap and per-turn budget reset prevent runaway memory or tool loops.
*   **Backward Compatibility:** New `SandboxProposal` and `ValidatedProposalItem` fields are additive (`omitempty`); existing MCP callers and tests continue working unchanged.

---

## Testing & Verification Strategy

*(This section defines the verification contract; implementation task breakdowns are tracked separately.)*

*   **Unit Tests (`go test -race ./...`):**
    *   `internal/agentquery`: `Session.Warm()` / `Ask()` / `Close()` state transitions (including `Close()` during `Warming` and `Esc` cancel while `Busy`), air-gap consent gating, multi-turn ACP stdio reuse over a fake JSON-RPC helper (matching PID across turns, monotonic request IDs, no duplicate history on warm Turn 2+), crash recovery via `runSingleTurnACP`, 5-minute idle-TTL teardown, cleanup of both `<scratch>` and `spec.CleanupPaths`, and 1:1 `mcpSocketServer` per-turn `BeginTurn` reset (`diagCalls`/`matches`), locked `st.cfg` snapshot (race-free under `-race`), and 4 MiB per-frame overflow disconnect. Maintain `>= 80%` statement coverage.
    *   `internal/session`: `ValidateProposal` tests for `NewCapabilities` (valid unused name via `config.IsGatewayName`, existing name blocked, `never_allow`/`$HOME` root-write/control-plane inside new cap blocked, same-proposal create+attach succeeds), `MatchRules` (`aide config` allowed, `Ctrl+]` blocked with `aide_config_only`, `Remove: true` existence check, broad-path warning, cross-profile overlap warning via `cmd/aide/match_rule.go` helpers), and `DefaultAgent` (`aide config` allowed with `EligibleForProfile`, `Ctrl+]` blocked). Maintain `>= 80%` statement coverage.
    *   `internal/launcher`: Profile-faithful `ReadOnlySpawner` tests (profile `Context.Env` and gateway/provider env injected, `never_allow_env` filtered, isolated profile never mounts `default`'s `~/.claude.json`, empty `ctx.Agent` resolves cleanly), aligned `Ctrl+]` header/spawner harness, and `modal_runner` `ValidateApply`/`BeforeRestart` staged custom capability merge + rollback on restart failure.
    *   `internal/tui/permchat` & `internal/tui/dashboard`: Grouped checklist rendering, single atomic `[ ] Create & attach capability: <name> [global def + <scope>]` row, `Warm()` status indicator, 4-tier width + `NO_COLOR` invariant tests, `configStage.StageProposal` exempting non-sandbox kinds from `needsSandbox`/`applyPresetRule`, and helper persistence across overlay `Esc` vs teardown on `p`/`ctrl+r`/config edit/exit.
*   **Static Analysis & Coverage:** `make lint` (`0 issues`), `make test/coverage` (all `.testcoverage.yml` gates passing), `make security/gosec`.
*   **Live Multi-Turn Verification (`rex`):** Launch `./bin/aide config` in a repo folder, verify `?` warms `agy acp`, run a 2-turn conversation (clarifying question → granular path + new custom capability), verify Turn 2 reuses the live helper PID, verify `Esc` + reopen keeps the helper warm, verify `p` (profile switch) tears down the helper and resets chat, and verify a non-`default` profile (e.g., `claude-work`) uses its own config dir/gateway/harness.

---

## Architecture Grounding & Evidence

*   **Code Revision:** `HEAD: cd1d921` (branch `feat/harness-query-and-conversation-search`).
*   **Analyzed Seams:**
    *   `internal/session/proposal.go`, `changeset.go` (`SandboxProposal`, `ValidateProposal`, `ChangeSet`)
    *   `internal/config/schema.go`, `profile_dirs.go`, `credentials.go` (`CapabilityDef`, `MatchRule`, `Context`, `LaunchConfigDir`, `HarnessOf`)
    *   `cmd/aide/match_rule.go`, `config.go` (`rulesCollide`, `remoteRuleCovers`, `cmdDashboardDeps`)
    *   `internal/agentquery/adapters.go`, `types.go`, `mcp_server.go` (`Session`, `runSingleTurnACP`, `runOneShotCLI`, `mcpSocketServer`)
    *   `internal/launcher/readonly_spawner.go`, `dashboard_runner.go`, `modal_runner.go` (`ReadOnlySpawner`, `DashboardQueryDeps`, `createCustomCapability`, `approveTrustWithRollback`)
    *   `internal/tui/permchat/model.go`, `internal/tui/dashboard/dashboard.go`, `stage.go`, `internal/tui/modal/tab_permissions.go`, `draft.go`
*   **Review Record:**
    *   `Review mode: Full — EGM Stages 5–8 (Uninterrupted) + Ponytail proposed-design review (Stage 9 N/A: Detailed Implementation Plan deferred to build)`
    *   `Scope: docs/designs/agent-config-assistant-and-persistent-sessions.md @ HEAD cd1d921`
    *   `Dispositions: All 4 Blockers (B1–B4), 8 Majors (M1–M8), 3 Nits (N1–N3), plus Section 2 re-verification findings (host-specific gateway token contract, CleanEnv/ExplicitEnv & ExactSecrets scrubber propagation, launchCfgDir != DefaultDir & gateway.Endpoint alignment) resolved in spec.`
    *   `Review status: Approved by author; sliced into Beads epic and stories.`

---

*Drafted with EGM*
