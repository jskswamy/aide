# Inline YubiKey Chat Unlock & Multiplexer Pane Switching

* **Author:** Krishnaswamy Subramanian
* **Status:** Approved
* **Date:** 2026-12-20
* **Branch / Base Commit:** `feat/front-running-resume-and-chat-config` (`1841e15`)

--------------------------------------------------------------------------------

## Overview

This design resolves two workflow interruptions across `aide`'s terminal UI surfaces—Launchpad (`aide` / `aide resume`), Config Assistant (`aide config`), and the in-session interrupt overlay (`Ctrl+]`):

1. **Inline YubiKey unlock with single-touch session handoff:** Reuses `internal/tui/yubikey` (`Session` + `Modal`) inline when a user submits a chat query on a profile whose gateway or environment secrets are encrypted with a YubiKey `age` key, then hands the existing profile-scoped `SecretCache` from Launchpad into `Launcher.Launch` so the user unlocks once per flow.
2. **Multiplexer pane switching (`internal/mux.PaneSwitcher`):** Auto-detects the active terminal multiplexer (`rex`, `tmux`, or `herdr`), verifies both process liveness (`PID + StartTime`) and live pane existence asynchronously, jumps directly to an active session's pane on `Enter` instead of re-attaching in place or duplicating it, and falls back to normal resume with a brief notice when jumping is unsupported or the pane is gone.

## The Problem

1. **Dead-end YubiKey error and double-touch in chat flows:**
   * In `internal/launcher/readonly_spawner.go`, `resolveHelperGatewayEnv` calls `secrets.LoadSecretsMapWithUI(path, nil)` (`NonTTYClientUI`). When a user asks a question (`?` in Launchpad or `Enter` in `aide config`) on a profile backed by a YubiKey-encrypted `age` secret store, decryption aborts immediately with `secrets.ErrNoTTYPrompt` and displays a passive error banner. Users cannot tell whether inserting the YubiKey will auto-resume or whether they must re-ask.
   * Even if unlocked during Launchpad, `cmd/aide/resume.go` creates a local `RankerPool` (the Launchpad helper pool that spawns read-only AI agent queries for `?` search) and closes its `sessionSecretCache` via `defer` before `Launcher.Launch` starts a fresh cache, forcing a second YubiKey touch when launching the chosen session.
2. **Re-attaching in place instead of focusing a running multiplexer pane:**
   * Launchpad (`internal/tui/convsearch`) and `Ctrl+] → 2 Switch` already discover live `aide` peers via `sessionctl.Discover`, and `meta.json` records multiplexer pane IDs (`RexBlock`, `TmuxPane`, `HerdrPane`). Selecting a live session currently stages an in-place resume/restart instead of focusing the running pane.
   * `findLivePeerCollision` in `internal/tui/convsearch/model.go` falls back to matching `(Profile, Harness, ProjectRoot == Workspace)` even when `p.HarnessSessionID` is populated and differs from `entry.SessionID`, which misidentifies historical conversations in the same repository as live. *(A "harness" is an AI coding CLI managed by `aide`, such as `agy`, `claude`, `codex`, `pi`, `omp`, or `opencode`; `HarnessSessionID` is its conversation identifier.)*
   * Launching against a stale PID aborts with a raw `PID doesn't exist` error if a session exits while Launchpad is open.

## Goals

* **Inline YubiKey unlock on explicit chat submission:** Open the existing `internal/tui/yubikey.Modal` over the active card when `?` (Launchpad) or `Enter` (`aide config` permission chat, `internal/tui/permchat`) requires unlocking a YubiKey-backed gateway store (`gw.Store`) or environment secret store (`Context.Secret` referenced by `Context.Env`); support unplugged-key retry and `Esc` cancellation; auto-run the pending prompt upon unlock without retyping.
* **Single-touch Launchpad-to-session reuse:** Share one profile-scoped `*SecretCache` from Launchpad into `Launcher.Launch` when the launched profile matches, zeroing entries via `ResetForProfile` on profile switch or `Shift+O` reload and via `Close()` on exit, while keeping background `Warm` strictly non-interactive (`NonTTYClientUI`).
* **Common `internal/mux.PaneSwitcher` interface with auto-detection:** Implement live-verified drivers for `rex`, `tmux`, and `herdr` (workspace + tab focus) behind one 4-method interface, using innermost-first precedence on outer host environment variables.
* **Zero stale-PID jumps and atomic fallback:** Restrict jump eligibility strictly to exact live session matches (`entry.SessionID != "" && p.HarnessSessionID == entry.SessionID && strings.EqualFold(p.Harness, entry.Harness)`) verified by fail-closed `VerifyLive` (`PID + StartTime`) and live mux pane checks. Execute `Focus` before closing `Ctrl+]` or exiting Launchpad; on unsupported mux or vanished pane, display a brief notice and fall back to normal resume (or `modeConfirm`, the inline confirmation prompt warning of an active peer in the same workspace) without surfacing raw `PID doesn't exist` errors.

## Non-Goals

* **Untested multiplexer drivers:** Defer `wezterm` and `kitty` switchers to future single-file drivers once live-tested; treat `zellij` as unsupported (no machine-readable pane-list CLI).
* **Startup pre-unlock:** Do not prompt for YubiKey on Launchpad or `aide config` startup (preserves zero-SOPS fast startup for local `/` filtering and clean-slate launches).
* **New secret-caching or IPC/memfd handoff subsystem:** Reuse existing in-memory `internal/launcher/secret_cache.go` (`sessionSecretCache`).
* **Top-level `r:resume here` keybinding:** Avoid adding a new top-level keybinding to `convsearch`; `Enter` jumps directly and falls back to `modeConfirm` / normal resume on failure.

## Critical User Journeys (CUJs)

### CUJ 1: Ask a Question on a YubiKey-Encrypted Profile and Launch Without Double-Touch

* **Given:** A profile whose gateway store (`gw.Store`) or environment secret store (`Context.Secret`) is encrypted with a YubiKey `age` recipient, and the user opens `aide` Launchpad (zero-SOPS startup, no unlock prompt yet).
* **When:** The user presses `?`, types a query, and presses `Enter`.
* **Then:** `aide` opens the inline `internal/tui/yubikey.Modal` (`Insert YubiKey` / `PIN` / `Touch`). If the key is unplugged, the modal offers `Retry (r)` or `Cancel (Esc)` after the prior unlock goroutine exits (`DoneMsg`). After unlock, the modal closes, the pending question runs automatically without retyping, and when the user selects a conversation (or starts a new one) in the same profile, `Launcher.Launch` reuses the cached decrypted secrets without a second YubiKey touch.

### CUJ 2: Jump to a Live Conversation in Rex, tmux, or Herdr

* **Given:** An active `aide` session running a harness (e.g., `agy`) in another Rex session (`jskswamy/skills`), and the user opens `aide` Launchpad (or `Ctrl+] → 2 Switch`) inside Rex.
* **When:** Launchpad finishes async `sessionctl.Discover` + `ListLive` (`rex block ls -A --short=false --autostart=false`), matches the exact `HarnessSessionID` with fail-closed `VerifyLive`, displays `Jump to rex pane [Enter ↵]`, and the user presses `Enter` with the same target harness selected.
* **Then:** `aide` re-verifies `VerifyLive`, inspects the block (`rex block inspect --autostart=false --json -s <Session> -- <PaneID>`), focuses the block (`rex block focus --autostart=false -s <session_id> -- <PaneID>`), switches the Rex GUI client to that session/window (`rex --autostart=false [-C <owner>] do session.select session_id=<session_id> [window_id=<window_id>]`) within a 2s timeout, and on success exits Launchpad (code 0) or closes the `Ctrl+]` overlay.

### CUJ 3: Stale Pane / Unsupported Multiplexer Graceful Fallback

* **Given:** Either (a) the user is inside Zellij / outside a supported mux, or (b) a previously live Rex/tmux pane closed between Launchpad render and pressing `Enter`.
* **When:** The user selects the conversation and presses `Enter`.
* **Then:** `aide` never displays a raw `PID doesn't exist` error. If the mux does not support jumping or `Focus` fails, `aide` shows a brief one-line notice (e.g., `"Pane is no longer open — resuming here"` or `"Jump unavailable in zellij — resuming here"`) and proceeds with normal resume (or `modeConfirm` if a live peer collision remains).

--------------------------------------------------------------------------------

## Technical Plan (Architecture)

### 1. Inline YubiKey Unlock & Profile-Scoped Secret Cache Handoff

In `aide`'s query pipeline, `RankerPool` manages per-harness helper sessions for Launchpad `?` searches, `permchat` (`internal/tui/permchat`) implements the permission/config chat pane embedded in both `aide config` (`dashboard`) and `Ctrl+] → 1 Ask` (`modal`), and `ReadOnlySpawner` (`internal/launcher/readonly_spawner.go`) prepares sandboxed helper commands and injects resolved gateway/environment secrets (appending decrypted values to `exactSecrets`, the redaction list used to scrub helper output and diagnostics).

```text
  User submits '?' (Launchpad) or Enter (aide config)
         │
         ▼
  [Ask(prompt)] ──► ReadOnlySpawner.Prepare (single secret seam via *SecretCache)
         │                                    │
         │ (cache hit / non-YubiKey)          │ (StoreLockedError: YubiKey touch/PIN/unplugged)
         ▼                                    ▼
  Run agentquery.Session.Ask()      Open inline internal/tui/yubikey.Modal
                                      │  - parent TUI forwards all keys while active
                                      │  - Retry (r) shown only after DoneMsg (unplugged)
                                      │  - Esc cancels & drains; Ctrl+C cancels & drains
                                      ▼ (unlock succeeds via ClientUIFromContext)
                                    Populate *SecretCache (bound to active profile + generation)
                                      │
                                      ▼
                                    Auto-run saved pending prompt (max 1 attempt/store)
                                      │
  User selects session in Launchpad ──┘
         │
         ▼
  Teardown RankerPool workers ──► Hand *SecretCache to Launcher.Launch
         │                           (adopt if cache.Profile() == targetProfile;
         ▼                            else Close() & allocate fresh SecretCache)
  Launcher.Launch reuses unlocked stores (no second YubiKey touch)
```

#### Core Contracts & Seam Changes

1. **Profile-scoped `SecretCache` with generation guard (`internal/launcher/secret_cache.go`):**
   * Reuse `sessionSecretCache` (which already implements `(mtime, size, sha256)` invalidation, `secrets.ClientUIFromContext(ctx)`, and `secrets.ClearMapValues` byte-zeroing on `Close()`).
   * Export `SecretCache` owning its bound `profile string` and a monotonic `generation uint64`. Separate `ResetForProfile(profile string)` (zeroes and clears `entries`, increments `generation`, updates `profile`, keeps `closed == false`) from terminal `Close()` (`closed = true`, called only on command exit or mismatched handoff).
   * Capture `gen` before `decryptPath` runs; upon re-acquiring the mutex, zero and discard the decrypted map if `c.closed || c.generation != gen`, preventing a cancelled or stale in-flight decrypt from populating a newly selected profile.
   * Do not add a per-store `singleflight` map: BubbleTea `Update()` is single-threaded, `yubikey.Modal` captures input while active, background `Warm` is strictly `NonTTYClientUI`, and multi-store unlock runs sequentially inside one `yubikey.Start` goroutine.
2. **Single secret-resolution seam & typed `StoreLockedError` (`internal/launcher/readonly_spawner.go`, `internal/launcher/ranker_pool.go`, `internal/launcher/dashboard_runner.go`):**
   * Remove duplicate gateway/secret pre-resolution from `buildStandaloneRankerSession` in `internal/launcher/ranker_pool.go` so `ReadOnlySpawner.Prepare` is the single secret-resolution seam (retaining ambient profile-scoped env as `ResolvedProfileEnv`).
   * Add `*SecretCache` to `ReadOnlySpawnerOptions` and `DashboardQueryDeps` (so standalone `aide config` uses the exact same cache and unlock path as Launchpad).
   * Thread `ctx` and `*SecretCache` into `resolveHelperGatewayEnv` and `Context.Env` (`{{ .secrets.* }}` / `Context.Secret`) resolution inside `ReadOnlySpawner.Prepare` instead of hardcoding `secrets.LoadSecretsMapWithUI(path, nil)`.
   * Introduce a typed `StoreLockedError` carrying `{ProfileName, StoreName, StorePath, Unplugged bool, Err error}` returned when decryption fails due to `secrets.ErrNoTTYPrompt` or a recoverable hardware/PC/SC missing-token error (permanent corrupt-file or wrong-recipient errors surface directly as non-retryable errors).
   * Keep `RankerPool.Warm` strictly `NonTTYClientUI` (fail-silent on `StoreLockedError`) so pressing `?` never hijacks keyboard focus before the user submits a prompt.
3. **Shared `yubikey.Modal` retry state, parent key capture & lifecycle (`internal/tui/yubikey/`, `internal/tui/convsearch/`, `internal/tui/permchat/`, `internal/tui/dashboard/`, `internal/tui/modal/`, `cmd/aide/resume.go`, `cmd/aide/config.go`):**
   * Extend `internal/tui/yubikey.Modal` with a minimal retryable-error state (`Retry (r)` / `Cancel (Esc)`), entered only after `yubikey.DoneMsg` arrives with `!cancelling && isUnplugged(err)` (ensuring this process's prior unlock goroutine has exited and released its PC/SC handle before retry is enabled). Both `convsearch` and `permchat` reuse this single modal implementation rather than duplicating retry state.
   * When an explicit `Ask()` submission returns `StoreLockedError`, save `pendingPrompt`, launch `yubikey.Start` to decrypt the locked store(s) through the shared `*SecretCache` using `secrets.WithClientUI(ctx, sess.ClientUI())`, and enforce a per-submission **max-1-attempt-per-store** guard so a prompt can never loop indefinitely on repeated `StoreLockedError` (e.g., if a profile uses both an encrypted `gw.Store` and `Context.Secret`, each unlocks at most once per submission).
   * Expose `HasActiveYubiKeyModal() bool` on `convsearch.Model` and `permchat.Model`. While active, parent containers (`dashboard.Model`, `modal.Model`, `standaloneConvSearchModel`) forward all keystrokes to the child, block profile switches / `Shift+O` / tab hotkeys / outer `Esc`, and run cancel+drain (`DefaultDrainTimeout`) on `Ctrl+C`.
   * In `modal.Model` and `dashboard.Model`, forward `yubikey.PromptMsg`, `yubikey.EventMsg`, and `yubikey.DoneMsg` whose `Session` does not belong to their own save/setup/provisioning flows to the embedded `convsearch`/`permchat` sub-model, and include `yubikey.*` in `convsearch.IsAsyncMsg` and `permchat.IsAsyncMsg`.
   * Hoist `*SecretCache` ownership in `cmd/aide/resume.go` (covering both `aide resume` and bare Launchpad) and `cmd/aide/config.go` (into `DashboardQueryDeps`), binding `defer secretCache.Close()` to every exit path. Detach `secretCache.Close` from `RankerPool.OnClose` when a shared cache is injected, call `secretCache.ResetForProfile(profileName)` unconditionally after `LaunchSettings` (`Shift+O`) reloads config and on profile switch in `dashboard.Model`, tear down `RankerPool` workers before launch, and pass `SecretCache` into `Launcher`: `Launcher.Launch` adopts the cache when `secretCache.Profile() == targetProfile`, or calls `Close()` and allocates a fresh `SecretCache` on mismatch.

### 2. Multiplexer Pane Switching (`internal/mux.PaneSwitcher`)

`aide` runs each interactive agent inside an outer host controller (`sessionhost`) in the unscrubbed host process, while scrubbing multiplexer variables only from the sandboxed child agent environment. Consequently, both standalone Launchpad and in-session `Ctrl+]` execute in the outer host process where multiplexer environment variables remain directly readable via `os.Getenv`.

```text
  Launchpad / Ctrl+] opens (or re-enters Ctrl+] → 2 Switch)
     ├── async: sessionctl.Discover(stateDir)     ──► live []Meta (PID + StartTime)
     └── async: switcher.ListLive(ctx, 1s)        ──► map[paneID]PaneLocation
                       │
                       ▼ (join on exact HarnessSessionID + fail-closed VerifyLive + mux ownership)
              Row badged: "Jump to <mux> pane [Enter ↵]"
                       │
  User presses Enter (same target harness on badged row)
     ├── re-verify sessionctl.VerifyLive(meta) (fail-closed)
     ├── execute switcher.Focus(ctx, loc) [2s timeout] WHILE TUI stays mounted
     │      ├── success ──► exit Launchpad (code 0) OR close Ctrl+] overlay
     │      └── failure ──► evict stale pane, show brief notice, fallback to resume/modeConfirm
     └── unbadged row or different target harness ──► normal resume / cross-harness handoff
```

#### Core Interface (`internal/mux/switcher.go`)

```go
var (
    ErrUnsupportedMux   = errors.New("mux: pane switching not supported in current multiplexer")
    ErrPaneNotFound     = errors.New("mux: target pane is no longer open")
    ErrPartialFocus     = errors.New("mux: focus shifted partially; skipping automatic resume")
    ErrMuxCommandFailed = errors.New("mux: multiplexer command failed")
)

// PaneLocation describes a live, verified pane in the active multiplexer.
type PaneLocation struct {
    Mux     string // "rex", "tmux", "herdr"
    PaneID  string // canonical allowlist-validated ID returned by ListLive
    Session string // allowlist-validated mux session or workspace ID
    Tab     string // allowlist-validated mux tab/window ID
    TTY     string // canonical /dev/... pane TTY when reported (tmux #{pane_tty})
}

// PaneSwitcher abstracts live pane discovery and pane focusing behind one
// common interface. Detection stays internal to DetectSwitcher.
type PaneSwitcher interface {
    Name() string
    PaneID(panes sessionctl.Panes) string
    ListLive(ctx context.Context) (map[string]PaneLocation, error)
    Focus(ctx context.Context, loc PaneLocation) error
}

// DetectSwitcher selects the active multiplexer from outer host env
// (os.Getenv by default, with getenv test seam) with innermost-first precedence:
// rex (REX_BLOCK != "") > tmux (TMUX != "") > herdr (HERDR_PANE_ID/HERDR_PANE != "").
// Returns nil when no supported switcher is active.
func DetectSwitcher(getenv func(string) string) PaneSwitcher
```

#### Verified Driver Matrix

| Driver | Internal Detect Env | Allowlist Validation | `ListLive` (`1s` timeout) | `Focus` (`2s` timeout) | Ownership & Failure Guards |
|---|---|---|---|---|---|
| **`rex`** | `REX_BLOCK != ""` | `PaneID`: `^block:[0-9a-zA-Z-]+$`; `Session`: non-empty, no leading `-`, no whitespace/control chars; inspected `session_id`/`window_id`/`owner`: `^(session\|window\|client):[0-9a-zA-Z-]+$` | `rex block ls -A --short=false --autostart=false` | `rex block inspect --autostart=false --json -s <Session> -- <PaneID>` → `rex block focus --autostart=false -s <session_id> -- <PaneID>` → `rex --autostart=false [-C <owner>] do session.select session_id=<session_id> [window_id=<window_id>]` | Always passes `--autostart=false`; `block focus` focuses inside the session and `do session.select` switches the Rex GUI client across sessions; returns `ErrPaneNotFound` on exit 3 |
| **`tmux`** | `TMUX != ""` | `PaneID`: `^%[0-9]+$`; `Session`/`Tab`: no leading `-`, no control chars | `tmux list-panes -a -F '#{pane_id}\t#{session_name}\t#{window_id}\t#{pane_tty}'` | Query current client session (`tmux display-message -p '#{session_name}'`); run `tmux switch-client -t <PaneID>` only when cross-session (fatal on error), then `select-window -t <PaneID>` and `select-pane -t <PaneID>` | Fail-closed canonical `/dev/...` TTY cross-check (`meta.TTY != "" && canonicalTTY(loc.TTY) == canonicalTTY(meta.TTY)`); returns `ErrPartialFocus` if `switch-client` succeeded before a later step failed |
| **`herdr`** | `HERDR_PANE_ID != ""` or `HERDR_PANE != ""` | `PaneID`/`Session`/`Tab`: `^[a-zA-Z0-9:_-]+$` (reject leading `-`) | `herdr pane list` (JSON `result.panes[]` → `pane_id`, `workspace_id`, `tab_id`) | `herdr workspace focus <Session>` then `herdr tab focus <Tab>` | If `workspace focus` succeeds and `tab focus` fails, returns `ErrPartialFocus` (displays notice without auto-resuming in the hidden origin pane) |
| **`zellij` / `wezterm` / `kitty`** | — | — | Not registered (`DetectSwitcher` returns `nil`) | — | Falls through to resume with a brief notice when a live peer exists in an unsupported mux |

#### Exact Live Matching & Atomic Lifecycle (`internal/tui/convsearch/`, `internal/tui/modal/`, `cmd/aide/resume.go`)

1. **Split `findLivePeerCollision` (`internal/tui/convsearch/model.go`):**
   * **Exact live match (`findExactLivePeer`):** matches strictly when `entry.SessionID != "" && p.HarnessSessionID == entry.SessionID && strings.EqualFold(p.Harness, entry.Harness)`. Only exact live matches that pass fail-closed `sessionctl.VerifyLive` and match a live `PaneLocation` (including canonical TTY on `tmux`) receive the `Jump to <mux> pane [Enter ↵]` badge.
   * **Workspace collision warning (`findWorkspacePeerCollision`):** retains `(Profile, Harness, ProjectRoot == Workspace)` fallback strictly for non-jump collision warnings (`modeConfirm`) when `p.HarnessSessionID == ""` or differs.
2. **Fail-closed `VerifyLive` (`internal/sessionctl/discover.go`):**
   * Add `sessionctl.VerifyLive(meta Meta) bool` requiring `IsProcessAlive(meta.PID)` AND `actualStart, err := ProcessStartTime(meta.PID); err == nil && actualStart == meta.StartTime` (fail closed on `err != nil`).
   * Gate both jump-badge eligibility and pre-`Focus` execution on `VerifyLive`. If `VerifyLive` fails at `Enter`, evict the peer from both `livePeers` and `livePanes` and fall back with `"Session is no longer running — resuming here"`.
3. **Zero-timer startup behavior & atomic teardown:**
   * Rows are only badged `"Jump to <mux> pane [Enter ↵]"` after async `ListLive` completes (no `pendingJump` mode or `300ms` tick timer). Pressing `Enter` before `ListLive` returns proceeds directly through the existing normal resume / `modeConfirm` path.
   * Opening Launchpad or entering/re-entering `Ctrl+] → 2 Switch` triggers a fresh async `Discover` + `ListLive` pass.
   * Execute `Focus(ctx, loc)` **while** Launchpad or `Ctrl+]` is still mounted:
     * On `nil` error: standalone Launchpad exits cleanly with code 0 (without launching an agent); embedded `Ctrl+]` closes the overlay.
     * On `ErrPaneNotFound` / `ErrMuxCommandFailed` / `ErrUnsupportedMux`: evict the stale pane from `livePanes`, display a brief one-line notice (`"Pane is no longer open — resuming here"` or `"Jump unavailable in <mux> — resuming here"`), and proceed to normal resume (or `modeConfirm` if a live peer collision remains).
     * On `ErrPartialFocus` (`tmux` / `herdr`): display notice and do **not** auto-launch a duplicate resume in the hidden origin pane.

--------------------------------------------------------------------------------

## Risks & Mitigations

* **External PC/SC smartcard contention:** Another process (e.g., a second `aide` terminal or `gpg-agent`) may hold the YubiKey PC/SC lock concurrently. *Mitigation:* Waiting for `yubikey.DoneMsg` guarantees this process's prior unlock goroutine has exited before retry; external lock failures surface as retryable hardware errors with `Retry (r)` / `Cancel (Esc)`.
* **In-memory secret residency during long-lived TUI sessions:** Unlocked secrets remain in `*SecretCache` while `aide config` or Launchpad stays open. *Mitigation:* Zeroed immediately on profile switch (`ResetForProfile`), after `Shift+O` config reload, on profile mismatch in `Launcher.Launch`, and on every exit path (`defer Close()`), with zero secrets written to disk or child env vars.
* **Non-atomic multi-step focus (`tmux` cross-session / `herdr` workspace+tab):** Step 1 can shift focus before step 2 fails. *Mitigation:* Return `ErrPartialFocus` and display a notice without auto-launching a duplicate resume in the hidden origin pane.
* **Stale `ListLive` snapshot between open and `Enter`:** A pane can close or move while Launchpad sits idle. *Mitigation:* Re-verify `VerifyLive` at `Enter`, evict stale entries on `ErrPaneNotFound`, and fall back with a concise notice; re-entering `Ctrl+] → 2 Switch` refreshes `Discover` + `ListLive`.

--------------------------------------------------------------------------------

## Non-Functional Requirements

* **Security & Privacy:**
  * Zero plaintext secrets written to disk or passed via environment variables between Launchpad and `Launcher.Launch`; handoff passes the in-memory `*SecretCache` pointer only, scoped to `secretCache.Profile() == targetProfile`, with `secrets.ClearMapValues` zeroing on `ResetForProfile` and `Close()`.
  * Every decrypted secret value used by helper queries is appended to `exactSecrets` for output/diagnostic redaction.
  * Zero shell invocation in `internal/mux/switcher.go`; all mux CLIs use `exec.CommandContext` with strict allowlist validation on `PaneID`, `Session`, and `Tab` and canonical IDs returned by `ListLive`.
* **Performance & Latency:**
  * `ListLive` runs asynchronously in parallel with `sessionctl.Discover` and `ListProfileConversations` (`1s` timeout), so initial Launchpad render never blocks on `rex block ls -A` (~300ms).
  * `Focus` is bounded to `2s` so wedged mux sockets never hang the TUI.
  * Zero-SOPS fast startup is preserved: YubiKey unlock is triggered strictly on explicit user query submission (`?` / `Enter`), never on startup or background `Warm`.
* **Observability & Diagnostics:**
  * Surface typed `mux.PaneSwitcher` errors with `tui.SanitizeText`-cleaned stderr tails in debug diagnostics and concise plain-English notices in the TUI.

--------------------------------------------------------------------------------

## Alternatives Considered

### Alternative A: Implement All 6 Multiplexers (`wezterm`, `kitty`, `zellij`) Upfront

* **Pros:** Broader theoretical coverage across every multiplexer already named in `internal/mux/integrations.go`.
* **Cons:** `wezterm` and `kitty` are not installed on the development machine, so socket-path edge cases (`WEZTERM_UNIX_SOCKET`, `KITTY_LISTEN_ON`, `allow_remote_control`, auto-spawning mux servers) cannot be live-tested and would ship with mock-only coverage. `zellij` lacks a machine-readable pane-list CLI and cannot pre-verify pane liveness.
* **Reason for Rejection:** Ship only live-verified drivers first; `PaneSwitcher` makes adding `wezterm` or `kitty` later a single-file addition once verified against real binaries.

### Alternative B: Drop `ListLive` Probing and Rely Solely on `sessionctl.Discover` + Fail-Fast `Focus`

* **Pros:** Zero startup subprocesses and slightly smaller driver interface.
* **Cons:** Live testing proved that `rex block focus` requires `-s <SESSION>` for cross-session blocks (otherwise exiting with code 3) and `herdr` requires `workspace_id` + `tab_id` from `herdr pane list`. Without `ListLive`, `rex` and `herdr` still have to run the list command at `Enter` time, and Launchpad cannot filter out panes that are already closed or on another mux server at discovery time.
* **Reason for Rejection:** Running `ListLive` asynchronously in parallel with `sessionctl.Discover` keeps initial render non-blocking while preventing badges for panes that are already closed or on another mux server at discovery time.

### Alternative C: Build a New TUI Secret Cache or IPC/Memfd Secret Handoff

* **Pros:** Decouples Launchpad from `internal/launcher`'s cache internals.
* **Cons:** Duplicates existing security-critical cache invalidation (`(mtime, size, sha256)`), byte-slice zeroing (`secrets.ClearMapValues`), and `ClientUIFromContext` plumbing already implemented in `internal/launcher/secret_cache.go`, while adding fd/pipe lifecycle complexity across process boundaries.
* **Reason for Rejection:** Hoisting the existing profile-scoped `sessionSecretCache` to the command lifecycle achieves single-touch reuse with minimal new surface.

### Alternative D: Add a Top-Level `r:resume here` Keybinding or `pendingJump` Wait Mode in Launchpad

* **Pros:** Offers a one-keystroke collision bypass and avoids missing a jump if `Enter` is pressed within the first 300ms.
* **Cons:** Adds mode-sensitive key handling, dynamic footer hints, and a timer state machine to `internal/tui/convsearch/model.go` (already 5 modes) for rare edge cases.
* **Reason for Rejection:** Only badging rows once `ListLive` completes and letting `Enter` jump directly (falling back to `modeConfirm` / normal resume on failure) keeps the TUI state machine simple and honest.

### Alternative E: Pre-Unlock YubiKey on Launchpad / `aide config` Startup

* **Pros:** Secrets are already unlocked before the first `?` or `Enter` query.
* **Cons:** Prompts for YubiKey touch/PIN even when the user only wants to filter locally with `/` or launch a clean-slate session, breaking zero-SOPS fast startup.
* **Reason for Rejection:** Unlock must remain strictly on-demand when an explicit chat query requires an encrypted store.

--------------------------------------------------------------------------------

## Future Improvements

* **Single-file `wezterm` and `kitty` `PaneSwitcher` drivers:** Add once live-tested against installed WezTerm (`wezterm cli list --format json` + `activate-pane`) and Kitty (`kitty @ --to $KITTY_LISTEN_ON ls` + `focus-window`) binaries.
* **Active sub-tab (`Ctrl+] → 2 Switch → Active`) direct jump:** Extend the `Active` sub-tab in `internal/tui/modal/tab_sessions.go` with row cursor selection to reuse the same `PaneSwitcher.Focus` flow.

--------------------------------------------------------------------------------

## Verification Strategy

* **Unit tests (`internal/launcher`, `internal/sessionctl`, `internal/mux`, `internal/tui/{yubikey,convsearch,permchat,dashboard,modal}`):**
  * `SecretCache`: `ResetForProfile` + monotonic `generation` discard of stale in-flight decrypts, terminal `Close()`, and `ClientUIFromContext` propagation.
  * `Launcher.Launch` + `cmd/aide/resume.go`: Launchpad-unlocked `*SecretCache` reused without a second decrypt on matching profile, closed & reallocated on profile mismatch, unconditionally reset after `Shift+O` reload, and not wiped by `RankerPool.Close()`.
  * `ReadOnlySpawner.Prepare` / `RankerPool` / `DashboardQueryDeps`: single secret-resolution seam, typed `StoreLockedError` classification (recoverable YubiKey/unplugged vs. permanent corrupt-file error), `Warm` staying strictly `NonTTYClientUI`, per-submission max-1-attempt-per-store unlock cap, `Context.Secret` resolution in standalone `aide config`, and `exactSecrets` redaction.
  * `sessionctl.VerifyLive`: fail-closed on `ProcessStartTime` error, dead PID, and PID reuse.
  * `internal/mux/switcher_test.go`: `DetectSwitcher` innermost-first precedence (`REX_BLOCK` > `TMUX` > `HERDR_PANE_ID`/`HERDR_PANE`), allowlist rejection of flag/expression injection on `PaneID`, `Session`, and `Tab`, `rex` `--autostart=false` + `-s <Session> -- <PaneID>`, `tmux` canonical `/dev/...` TTY check + cross-session `switch-client` + `ErrPartialFocus`, `herdr` JSON parsing + `ErrPartialFocus`, and timeout enforcement.
  * `yubikey` / `convsearch` / `permchat` / `dashboard` / `modal`: shared `yubikey.Modal` retryable-error state (`r`/`Esc` strictly after `DoneMsg`), `HasActiveYubiKeyModal()` parent key capture & `Ctrl+C` drain, unmatched `yubikey.*` routing from `modal.Model`/`dashboard.Model` to `convsearch`/`permchat`, exact `HarnessSessionID` vs. workspace collision split, fail-closed `VerifyLive` badge gating & dead-peer eviction, `Ctrl+] → 2 Switch` re-entry refresh, atomic jump-before-close, and fallback-with-notice without raw PID errors.
* **Live verification & repository gates:**
  * Live `rex`, isolated `tmux`, and `herdr` checks confirming cross-session/workspace+tab pane jump and YubiKey inline unlock flow.
  * `make test/unit-only && make lint` (zero warnings) + doc sync (`DESIGN.md`, `docs/cli-reference.md`).
