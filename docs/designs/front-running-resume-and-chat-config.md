# Front-Running Launchpad, Cross-Assistant Resume/Switch, and Chat-First Config

- **Status:** Approved (Full Review Complete — Refreshed for `main` `5425f0d`)
- **Target Branch / Worktree:** `feat/front-running-resume-and-chat-config` (rebased on `origin/main` `5425f0d`)

---

## 1. Context, Glossary & Problem Statement

### Domain Glossary
- **`aide`**: A sandboxed launcher and session host for AI coding assistants (`claude`, `pi`, `opencode`, `codex`, `omp`, `agy`).
- **Harness / Assistant**: A coding assistant CLI wrapped by `aide` ("harness" in Go internals; "assistant" in user-facing UI chrome).
- **Profile**: A named configuration scope (e.g., `default`, `work`) isolating assistant credentials, config directories, gateways, sandbox rules, and conversation history. Folders automatically match a profile via `path` or git `remote` rules (`internal/context/resolver.go`).
- **`.aide.yaml`**: An optional per-project override file inside a repository root (gated by `trust.Store` so untrusted repos cannot silently widen permissions).
- **`Ctrl+]` Quick Menu (`internal/tui/modal/`)**: The in-session overlay opened by pressing `Ctrl+]` while an assistant is running inside `aide`'s PTY session host (`internal/sessionhost/`).
- **Generation**: One spawned child assistant process inside `sessionhost`; applying permissions or switching chats restarts the child as a new generation while keeping the outer terminal open.
- **Gateway**: A configured API endpoint/router for an assistant, optionally backed by an age/SOPS-encrypted secret store (which may require a YubiKey touch via `yubikey.Modal`).
- **`NoYolo` (`--no-auto-approve`)**: A defensive CLI flag forbidding automatic tool approval even if a profile or `.aide.yaml` enables `yolo: true`.
- **EPERM Quick-Fix**: When `sessionhost` detects a sandbox permission denial (`EPERM`), `Ctrl+]` displays a 1-keystroke quick-fix suggestion (`Tab` / `Enter`) to grant that blocked path.
- **Posture / Launch Summary**: The pre-launch summary (`Matched` profile rule, active `Provider`, `Sandbox` mode, enabled `Tools`, newly added `Fresh grants`, and `Alerts & Notices`) rendered by `internal/tui/statusview/`.
- **Headless Helper (`internal/agentquery/` + `ReadOnlySpawner`)**: A short-lived, read-only OS-sandboxed assistant process spawned on demand to answer permission questions (`permchat`) or rank conversations (`convsearch`) via local MCP tools. `WarmCmd()` pre-starts this helper; `ExactSecrets` holds decrypted secret values scrubbed from logs and handoff files.
- **`Execer` / `ConsentStore`**: `Launcher` dependencies for `syscall.Exec` fallback and recording interactive security consents (omitting them skips `sessionhost`/trust gates and panics on fallback exec).

### Problem Statement
At revision `5425f0d`, `aide` already ships the headless agent broker (`internal/agentquery/`), unified transcript search (`internal/transcript/`), cross-harness context handoff (`internal/handoff/`), `ValidateContinuationWorkspace` (`internal/launcher/dashboard_runner.go`), thread-safe `launcherModalRunner` generation env caching, and a `glamour/v2` chat TUI (`internal/tui/permchat/`). However, three UX gaps and five concrete plumbing bugs remain:

1. **Conversation discovery & cross-assistant switching are secondary flows:** Users must invoke `aide session history` or open `Ctrl+]` Tab `4 Sessions → History`. When an active assistant (e.g., `claude`) hits a token limit mid-session, there is no fast flow to carry that active conversation into another assistant (`pi`, `opencode`, `codex`) or start a clean-slate conversation in a different assistant without exiting `aide` or running native `/clear`.
2. **Conversational setup is nested inside manual settings:** `Ask Agent` (`RouteProfileChat`) sits inside `aide config`'s 10-item left sidebar (which consumes 26 columns) and at Tab `6 Ask Agent` inside `Ctrl+]`.
3. **Passive pre-launch countdown HUD is not actionable:** Bare `aide` shows a 3-second countdown (`internal/tui/launchhud/`) that erases itself without offering recent conversations or assistant switching.
4. **Five concrete plumbing & safety defects in current code:**
   - Cross-assistant `handoff.Build` is skipped whenever `ResumeTarget != nil` (`internal/launcher/handoff_wire.go:149`) and is unwired in standalone history launch (`cmd/aide/session.go`).
   - `handoff.extractTurns` rejects `>32 MiB` JSONL transcripts (`internal/handoff/extract.go:54`) even though `ListProfileSessions` lists them.
   - `DraftState.SetResumeTarget` silently calls `d.Discard()` (`internal/tui/modal/draft.go:1143`); `ChangeSet.Apply` zeroes `Gateway` (`internal/session/changeset.go:463`); `RelaunchTargetError` resets `NoYolo = false` (`internal/launcher/launcher.go:534`).
   - Promoting `1 Ask` to Tab 0 of `Ctrl+]` while `permchat` starts in `modePrompt` (`IsCapturingInput() == true`) would capture `1–6`, `Shift+O`, and `Tab` EPERM quick-fix, eagerly spawn a helper on every `Ctrl+]`, and loop `Esc` via `selectTab(0)` (`internal/tui/modal/modal.go:681`).
   - Running config chat from neutral directories (`$HOME`, `/`, `/tmp`) passes `ProjectRoot = cwd` to `ReadOnlySpawner` (exposing all of `$HOME` to read tools) and risks writing `~/.aide.yaml`.

---

## 2. Goals & Non-Goals

### Goals
1. **Unified Launchpad (`aide` and `aide resume`)**:
   - Evolve `internal/tui/convsearch/` in place into the shared Launchpad & Switch TUI (`AltScreen = true` standalone; embedded inside `Ctrl+]` Tab `2 Switch`) with the 2-row `aide` wordmark (`tui.RenderLogoHeading`), a prominent top **`Target Assistant (←/→)`** selector bar, an always-visible 1-line **Launch Banner strip** (`Matched` · `Sandbox` · `Tools` · `Alerts`), a two-mode search bar (`/` local filter · `?` assistant-ranked search via MCP), and a `48% List │ 52% Preview` split at wide viewports.
   - **Row 0 is `+ New conversation`** (selected by default on bare `aide`), showing the full structured Launch Summary (`Matched`, live `Provider` for the chosen assistant, `Sandbox`, `Tools`, fresh grants, `Alerts & Notices`). **`Enter` or `Esc`** launches immediately (`Ctrl+C` quits); **`←/→` + `Enter`** launches in another assistant.
   - **Rows 1..N** list recent conversations for the folder's auto-matched profile, defaulting to `Folder (f): [This folder]` and `Filter (a): [All]` (auto-widening `Folder` to `[All]` if `This folder` has 0 conversations).
   - **`aide resume`** opens the exact same component with cursor starting on **Row 1** (most recent conversation), where `Esc` unwinds filter/matches and then quits.
   - **`show_info` & bypass matrix:**
     - Bare `aide` (interactive TTY, no explicit `--agent`, `--resume`, or `-- <args>`): `show_info: always` opens Launchpad; `show_info: warnings` opens Launchpad only when alerts exist (clean launches start directly); `show_info: off` starts directly with no pre-launch UI.
     - Explicit interactive flags (`aide --agent claude`, `aide --resume`, `aide -- <args>`): bypass Launchpad and retain existing inline `launchhud` behavior (preserving type-ahead forwarding and existing Tier-1 E2E contracts).
2. **In-Session `Ctrl+]` Reorder & Symmetric `2 Switch` Tab**:
   - Terse 1-line 6-tab rail: `1 Ask · 2 Switch · 3 Tools · 4 Provider · 5 Usage · 6 Health` + `[Shift+O] Manual Settings`.
   - **`1 Ask`** starts in non-capturing Browse/Quick-Fix mode (`IsCapturingInput() == false`, zero eager `WarmCmd()`), so `1–6`, `Shift+O`, `Tab` (EPERM quick-fix), and `Esc` (close modal) work immediately; `?`, `i`, or `Enter` on the prompt focuses typing and warms the helper.
   - **`2 Switch`** reuses `convsearch.Model` with:
     - **Row 0: `+ New conversation`** — starts a fresh conversation in the same or a different assistant without closing `aide` or typing `/clear`, preserving current session permissions and leaving the prior chat saved in history.
     - **Row 1: `[● current]` active conversation** — pressing `←/→` + `Enter` carries the active conversation into another assistant via `handoff.Build` (out-of-tokens recovery).
     - **Rows 2..N: Past conversations** — resume natively or import into any eligible assistant via `handoff.Build`.
     - **Target-assistant `?` search:** When `?` search runs inside `2 Switch`, the ranker runs on the **selected `Target Assistant (←/→)`** rather than an exhausted current assistant.
3. **Chat-First `aide config` + Manual Settings Decouple**:
   - Running `aide config` (with no section arg and no `--manual`) opens directly into full-width **Chat + Changes** (`Apply to (Ctrl+S): [This folder] · All folders`, high-access grants with `HighAccess == true` unchecked by default, zero eager `WarmCmd()` on open, no left sidebar).
   - Pressing **`Shift+O`** (or running `aide config --manual` or `aide config <section>`, or opening via `Ctrl+]` `Shift+O` where `Embedded == true`) opens the existing 9-route manual settings dashboard with **`Ask Agent` (`RouteProfileChat`) removed from the sidebar** and **`[?: Back to Chat]`** in the header, sharing unsaved profile edits in `configStage`.
4. **Zero-Jargon & Constant-Geometry UI Contract**:
   - No internal engineering terms (`LLM`, `MCP`, `transcripts`, `posture`, `SOPS`, `.aide.yaml`, `handoff.Build`) in primary UI chrome.
   - Zero vertical or horizontal cell jump on selection, toggle, or assistant switch across `80×24`, `100×30`, and `120×40` (plus `40×12` compact fallback).

### Non-Goals
- No rewrite of the 9 manual dashboard views (`Overview`, `General & Auto-Switch`, `Tools & Integrations`, `AI Providers & Keys`, `Access & Isolation`, `Always Blocked`, `Isolation Presets`, `Health & Sync`, `Usage & Cost`).
- No native database/JSONL format conversion between harnesses; cross-assistant transfer uses `internal/handoff.Build`.
- No cross-profile conversation blending or in-Launchpad profile switching (`aide` and `aide resume` bind to the folder's matched profile or `--profile`).
- No new top-level `aide ask` CLI verb (keep `aide config` as the single configuration entry point; forward legacy `aide config chat|ask` to Chat-first `aide config`).
- No cross-process live-session apply from standalone `aide config` (print a 1-line post-save notice: `"Saved. Press Ctrl+] in any running session to reload."`).
- No LLM writes to secrets, gateway tokens, `never_allow` ("Always Blocked"), or cross-profile settings.

---

## 3. Architecture & Module Ownership

```mermaid
flowchart TD
    CLI["cmd/aide/ (root, resume, config)"] --> CS["internal/tui/convsearch/ (Unified Launchpad & Switch TUI)"]
    CLI --> CFG["internal/tui/dashboard/ (Chat-First Config + Shift+O Manual)"]
    MODAL["internal/tui/modal/ (Ctrl+] 1 Ask · 2 Switch · 3..6)"] --> CS
    MODAL --> PC["internal/tui/permchat/ (Browse-First + Safe Checklist)"]
    CFG --> PC
    CS --> TR["internal/transcript/ (Local Index + Turn Preview)"]
    CS --> AQ["internal/agentquery/ (Lazy ? MCP Search on Target Harness)"]
    CS --> SV["internal/tui/statusview/ (CompactPostureLines + Alerts)"]
    CLI --> LN["internal/launcher/ (BuildLaunchPreview + HandoffSource)"]
    LN --> HO["internal/handoff/ (Build w/ JSONL Tail Window)"]
    MODAL --> SH["internal/sessionhost/ (Fresh / Resume / Cross-Harness Switch)"]
    SH --> HO
```

### Delivery Slices (Sequential, Independently Mergeable)
1. **Slice 1 — Lifecycle, Handoff & Security Plumbing:** `session.ResumeTarget` 3-mode contract + `Hash()`/`Validate()`/`Apply()`, `sessionhost` `PrepareSwitch` & `preLaunchIDs` re-snapshot, `handoff.extractTurns` tail-window (`RejectOversized: false` for JSONL harnesses), `Launcher.BuildLaunchPreview` (zero-SOPS) + `HandoffSource` + `newInteractiveLauncher`, `isNeutralDir` guard in `ReadOnlySpawner`.
2. **Slice 2 — Chat-First `aide config` & `permchat` Hardening:** Remove `RouteProfileChat` from manual sidebar, gate Chat-first landing on `InitialRoute == "" && !Embedded`, wire `ScopeProject` (`.aide.yaml` + `trust.Store`) & lazy `WarmCmd()` + `yubikey.Modal`, harden `permchat` (`StartUnfocused`, `AllowedScopes`, unchecked `HighAccess`, remove `'a'` approve alias, `Esc` restores prompt, `Ctrl+D` Readline fix, `transcript.ScrubText` secret-paste guard, path wrapping in `markdown.go`).
3. **Slice 3 — Unified Launchpad (`aide` / `aide resume`) & `Ctrl+]` Reorder:** Evolve `internal/tui/convsearch/` in place (`+ New conversation`, `[● current]`, top `Target Assistant (←/→)` bar, 1-line Launch Banner strip, two-mode `/` & `?` omnibox, non-blocking list during `?`), wire bare `aide` + `aide resume`, refactor `modal.go` to semantic Tab IDs (`"ask"`, `"switch"`, ...), update `sessionctl.NormalizeModalTarget`, and sync docs.

### Owning Modules & Concrete Changes

| Module | Ownership | Proposed Changes |
|---|---|---|
| `internal/tui/convsearch/` | Unified Launchpad & In-Session Switch TUI | Evolve `convsearch.Model` in place (preserving async `localLoadedMsg` + `askQueuedForLocal`) with `Config` mode flags (`ShowNewRow`, `CurrentSession`, `InitialCursor`, `LaunchPreview`, `AskFunc(ctx, targetHarness, ...)`). Render 2-row `tui.RenderLogoHeading`, top `Target Assistant (←/→)` fixed-slot bar, 1-line posture strip, two-mode `/` & `?` omnibox, `48% List │ 52% Preview` (`>=96` cols) / 1-col (`<96` cols), constant 2-line list stride, constant 2-line preview header, `[● active]` peer badges, `[missing folder]` badges, and non-blocking list navigation while `?` streams. |
| `internal/tui/permchat/` | Permission & Config Chat TUI | Add `StartUnfocused bool` (delay `WarmCmd()` until focus) and `AllowedScopes []session.Scope`; never pre-check `HighAccess == true` grants; remove `'a'` approve alias; restore `pendingPrompt` on `Esc` cancel; stop intercepting `Ctrl+D` while typing; block secret pastes via `transcript.ScrubText(prompt, nil) != prompt` (clearing input without echoing to history); lock selected-grant detail box to constant height; wrap long paths in `markdown.go` instead of `Truncate`; suppress duplicate chrome via `renderTopChrome` / `chatPaneDims` when `Embedded: true` and preserve `chatID` / `recordToggle`. |
| `internal/tui/dashboard/` | Chat-First `aide config` & Manual Settings | Remove `RouteProfileChat` from manual sidebar; default to full-width Chat mode when `InitialRoute == "" && !Embedded && !Manual` (preserving Manual mode for `Ctrl+]` `Shift+O`, `aide config --manual`, `aide config <section>`, and `aide init --ui`); remove eager `WarmCmd()` from `ensurePermChat()`; bind `Shift+O` (`Chat → Manual`) and `?` (`Manual → Chat`) sharing `configStage`; wire `ScopeProject` confirmation to `.aide.yaml` writer + `trust.Store` approval record; remove `projectRoot = m.state.cwd` fallback in neutral dirs; wire `yubikey.Modal` on lazy prompt submit; show 1-key jump to `AI Providers & Keys` when no authenticated assistant is configured. |
| `internal/tui/modal/` | In-Session `Ctrl+]` Quick Menu | Refactor tab dispatch from numeric indices `0..5` to semantic Tab IDs (`"ask"`, `"switch"`, `"permissions"`, `"runtime"`, `"usage"`, `"status"`); reorder tabs to `1 Ask · 2 Switch · 3 Tools · 4 Provider · 5 Usage · 6 Health`; forward `left`/`right` on `"switch"` to `convsearch`; fix `askTabCloseMsg` `Esc` loop (`OutcomeClose` at root); restrict Manual Settings hotkey to `Shift+O` (`O`); keep `SetResumeTarget` from silently calling `d.Discard()` (confirm discard/apply if `d.HasPendingChanges()`); pre-`os.Stat` + `info.IsDir()` before emitting `OutcomeRelaunchTarget`. |
| `internal/session/`, `internal/sessionhost/`, `internal/launcher/`, `internal/handoff/` | Lifecycle, Launch Preview & Cross-Assistant Transfer | Implement 3-mode `session.ResumeTarget` (`NativeResume`, `Fresh`, `CrossHarnessHandoff`) across `Validate`/`Apply`/`Hash`; update `sessionhost` `requestRestart` (`PrepareSwitch` on `CrossHarnessHandoff`, re-snapshot `preLaunchIDs` on `Fresh`/`CrossHarnessHandoff`, `syncTrackedSessionIDOnExit` before returning `relErr`); add `BuildLaunchPreview` (zero-SOPS) + `HandoffSource` + `FreshSession` on `Launcher`/`RelaunchTarget`; build `SourceEnv` via `ProfileTranscriptEnvForHarness`; seed `handoffMem` on standalone handoff; enforce `runtimeDirDenied`; set `RejectOversized: false` for JSONL harnesses in `handoff/extract.go`; preserve `Gateway` (when eligible) and `origNoYolo`; reuse `ValidateContinuationWorkspace` pre-cancel in modal, `ResolveProfileHarness`, and `launcherModalRunner.resolvedEnvFor` / `overlayConfigGateway` bound to `targetHarness`; enforce `isNeutralDir` inside `ReadOnlySpawner.Prepare`. |
| `cmd/aide/` | Top-Level CLI Surface | Extract shared `newInteractiveLauncher` (`Interactive`, `Execer`, `ConsentStore`); wire bare `aide` per `show_info` matrix; add top-level `aide resume [id\|latest\|-\|query]` (`--last`/`-l`, `--agent` targeting `Open in`, shared selection/capability flags); add `aide config --manual`; forward `aide config chat\|ask` to Chat-first `aide config`; mark `aide session history` `Hidden: true` + `Deprecated: "use 'aide resume'"`; update `sessionctl.NormalizeModalTarget` (`"switch"`, `"sessions"`, `"history"`); group `aide --help` with **Start Here** (`aide`, `aide resume`, `aide config`, `aide doctor`) at top. |
| `docs/` | Synchronized Documentation | Update `docs/cli-reference.md`, `README.md`, `docs/tui-design-system.md` (if new shared Launchpad invariants are added), and `DESIGN.md` in the same change. |

---

## 4. Public & Cross-Module Contracts

### 4.1 CLI Contract (`cmd/aide/`)
- **`aide [flags] [-- agent-args...]`**:
  - Interactive TTY, no `--agent`/`--resume`/`-- <args>`: opens Launchpad on Row 0 (`+ New conversation`) when `show_info == always`, or when `show_info == warnings` and alerts exist. Clean `show_info == warnings` and `show_info == off` launch directly.
  - Explicit interactive flags (`--agent`, `--resume`, `-- <args>`): bypass Launchpad and retain existing `launchhud` behavior (`show_info: off` shows no pre-launch UI).
- **`aide resume [id | latest | - | query...] [flags] [-- agent-args...]`**:
  - Shared launch flags: `--profile`, `--agent` (pre-selects target `Assistant (←/→)`), `--gateway`, `--with`, `--without`, `--auto-approve`, `--no-auto-approve`, plus `-- <agent-args>`.
  - Positional precedence:
    1. `--last` / `-l` / `latest` → headless direct launch of most recent conversation in `$PWD` (no TUI, no LLM calls).
    2. `-` → headless direct launch of the previous (2nd-most-recent) conversation in `$PWD`.
    3. Exact match against a local session ID or `session.Store` ID → headless direct launch.
    4. Any other positional text (e.g. `aide resume auth-fix`) → opens Launchpad on Row 1 pre-filtered in `/` local mode with `<query>`.
    5. `0 args` → opens Launchpad on Row 1 (most recent conversation).
- **`aide config [--manual | <section>] [--profile <name>]`**:
  - `0 args`, no `--manual` → opens full-width Chat-first config.
  - `--manual` or `<section>` (`tools`, `providers`, `access`, `health`, `usage`, etc.) → opens manual dashboard directly.
  - `aide config chat` / `aide config ask` → routes to Chat-first `aide config`.
- **`aide session history`**: `Hidden: true`, `Deprecated: "use 'aide resume'"`, delegates to `resumeCmd`.

### 4.2 Launchpad Contract (`internal/tui/convsearch/`)
```go
type LaunchKind int

const (
    LaunchNew      LaunchKind = iota // Row 0: clean-slate session (no handoff)
    LaunchResume                     // Native resume: TargetHarness == SourceHarness
    LaunchHandoff                    // Cross-assistant transfer: TargetHarness != SourceHarness
    LaunchSettings                   // Shift+O from Launchpad -> opens Chat-first aide config
)

type LaunchAction struct {
    Kind          LaunchKind
    TargetHarness string // Eligible for active profile & installed on PATH
    SourceHarness string // Set for LaunchResume / LaunchHandoff
    SessionID     string // Set for LaunchResume / LaunchHandoff
    Workspace     string // Verified directory via os.Stat + IsDir()
    SameDir       bool   // True when Workspace matches current CWD
}

type Config struct {
    // Existing fields retained, plus:
    ShowNewRow      bool                                                      // True for `aide` and `Ctrl+] 2 Switch`
    CurrentSession  *CurrentSessionEntry                                      // Non-nil inside `Ctrl+] 2 Switch` (pinned Row 1)
    InitialCursor   int                                                       // 0 for `aide`, 1 for `aide resume`
    LaunchPreview   func(targetHarness string) *status.Snapshot               // Zero-SOPS preview & live Provider lookup
    AskFunc         func(ctx context.Context, targetHarness, query string, entries []transcript.SessionEntry) ([]agentquery.ConversationMatch, error)
}
```
- `AskFunc` owns helper session lifecycle lazily: when `targetHarness` changes, it cancels any in-flight context and closes the prior `*agentquery.Session` before spawning the new one, and shares the unlocked secret cache (`ResolvedProfileEnv` + `ExactSecrets`).

### 4.3 Session, Handoff & Relaunch Contract (`session`, `sessionhost`, `launcher`)
- **`session.ResumeMode`**: `ResumeModeNative` (`0`), `ResumeModeFresh` (`1`), `ResumeModeCrossHarnessHandoff` (`2`).
- **`session.ResumeTarget`** (authoritative struct):
  ```go
  type ResumeTarget struct {
      Mode             ResumeMode `json:"mode,omitempty"`
      Harness          string     `json:"harness"`
      HarnessSessionID string     `json:"harness_session_id,omitempty"`
      SourceHarness    string     `json:"source_harness,omitempty"`
  }
  ```
  - `ChangeSet.Validate()`: allows empty `HarnessSessionID` iff `Mode == ResumeModeFresh`; requires valid `SourceHarness` + `HarnessSessionID` when `Mode == ResumeModeCrossHarnessHandoff`; retains mutual exclusion with other `ChangeSet` fields.
  - `ChangeSet.Hash()`: includes `Mode`, `Harness`, `HarnessSessionID`, and `SourceHarness`.
  - `ChangeSet.Apply()`: preserves eligible `Gateway` on same-profile switch; sets `next.HarnessSessionID = ""` for `ResumeModeFresh` and `ResumeModeCrossHarnessHandoff` (never copying a foreign session ID into `next.HarnessSessionID`).
- **`launcher.HandoffSource`**: `{Harness, SessionID, Workspace string}` carried on both `launcher.Launcher` and `sessionhost.RelaunchTarget` (alongside `FreshSession bool` on `RelaunchTarget`).
- **`sessionhost.requestRestart` & `sessionhost_prepare.go`**:
  - `ResumeModeCrossHarnessHandoff` routes through `PrepareSwitch` even when `TargetHarness == prevState.Harness`, builds `SourceEnv` via `ProfileTranscriptEnvForHarness(profileCtx, SourceHarness, homeDir)` when `SourceHarness != prevHarness`, and re-snapshots `h.preLaunchIDs`.
  - `ResumeModeFresh` starts a new generation with fresh/empty `HarnessSessionID` (never calling `ContinueArgs` or `ResumeIDArgs`) and re-snapshots `h.preLaunchIDs`.
  - Standalone `Launcher.Launch` with `HandoffSource != nil` builds the scrubbed handoff file in `RuntimeDir`, enforces `runtimeDirDenied`, seeds `handoffMem` with `PriorBlock`, and clears `HandoffSource`/`ResumeSet` cleanly across `RelaunchTargetError` iterations.

### 4.4 Keybinding & Focus Contract

| Surface / Focus State | Primary Keys | `Esc` Behavior |
|---|---|---|
| **Launchpad (`aide` / `aide resume`) — List Focus (default)** | `↑`/`↓` (`j`/`k`) pick row · `←`/`→` switch target assistant · `Enter` launch · `/` local filter · `?` AI search · `f` folder · `a` filter by source assistant · `Shift+O` open Settings (Chat-first `aide config`) | In bare `aide` on Row 0: **launch new session** (`Ctrl+C` quits; footer explicitly shows `Enter/Esc:start new · Ctrl+C:quit`). On Rows 1..N or active filter: unwinds filter/matches → returns to Row 0 (in `aide`) or quits (in `aide resume`, footer shows `Esc:quit`). |
| **Launchpad — Omnibox Focus (`/` or `?`)** | All printable chars type into query · `↑`/`↓` (`Ctrl+N`/`Ctrl+P`) move list cursor live · `Enter` opens match (`/`) or submits AI search & returns focus to list (`?`) | If `?` in-flight: cancels & restores query text. Else blurs back to List Focus preserving text. |
| **`aide config` (Chat-First) — Prompt / Checklist** | Prompt: `Enter` send · `Tab` checklist · `Ctrl+S` folder/profile · `Shift+O` Manual Settings. Checklist: `Space` toggle · `Enter` save (`selected > 0`) · `Tab` prompt · `Shift+O` Manual Settings. | If in-flight: cancels & restores prompt. In Prompt (idle): blurs to checklist if items exist, else quits. In Checklist: quits. |
| **`aide config --manual` (`Shift+O`)** | Existing manual bindings + **`?` returns to Chat** sharing `configStage`. | Existing modal/route unwind. |
| **`Ctrl+]` Modal — Browse Focus (default on open)** | `1–6` tabs · `Shift+O` Manual Settings · `Tab` EPERM quick-fix / next pane · `Enter` apply (if quick-fix selected) · `?`/`i` enter Ask prompt. On Tab `2 Switch`: `↑`/`↓` pick row, `←`/`→` switch target assistant, `Enter` switch/new. | Unwinds sub-state → **Closes modal** (never `selectTab(0)` loop). |

### 4.5 Responsive Geometry & Constant-Layout Invariants
Let `viewW` be available content width (terminal `w` standalone; `innerW` inside `Ctrl+]`, where modal frame subtracts 8 cols at `w < 96` and 10 cols at `96 <= w < 140`):
- **`viewW >= 96`:** `tui.RenderSplitPane` at `48% List │ 52% Preview`.
- **`64 <= viewW < 96`:** 1-column full-width list + 1-line omnibox + 1-line `Target Assistant (←/→)` bar + fixed 3-row bottom action/preview strip.
- **`viewW < 64` (`40×12`):** Hide 2-row wordmark; numeric modal rail `[▸ 1:Ask] 2 3 4 5 6`.
- **Zero-shift invariants:**
  1. Fixed 2-line list row stride with 2-col cursor slot and `lipgloss.Width`-aligned badges across all rows.
  2. Constant-width `Target Assistant (←/→)` slots (`len(name) + 3`: `[name*]`, ` name* `, `[name] `, ` name  `, where `*` marks the default or original assistant).
  3. Constant-width bracket-swap toggles (`Folder (f): [This folder]· All ` ↔ ` This folder ·[All]`, `Filter (a): [claude]· All ` ↔ ` claude ·[All]`).
  4. Constant 2-line preview header (cross-folder `opens in <path>` inline on line 2); constant-height bottom action card; fixed per-tier `Ctrl+]` tab labels that never expand on selection (`innerW >= 90`: 71 cols; `64 <= innerW < 90`: 61 cols).

---

## 5. Security, Privacy & Edge-Case Invariants

1. **Neutral-directory guard (`isNeutralDir`):** Centralized check using `filepath.Clean` + `filepath.EvalSymlinks` covering `/`, `$HOME`, parent of `$HOME`, and `os.TempDir()` (handling macOS `/tmp` → `/private/tmp`). Enforced inside `ReadOnlySpawner.Prepare` (setting `ProjectRoot: ""` so `(allow file-read* (subpath "$HOME"))` is never emitted), removing the `projectRoot = m.state.cwd` fallback in `dashboard.go:1011`, and disabling `This folder` scope in chat-first `aide config` so `~/.aide.yaml` is never created.
2. **Strict profile isolation & fail-closed continuation workspace guard:** Launchpad and `Ctrl+]` `2 Switch` only surface sessions belonging to the active profile (via `transcript.FilterProfileSessions(cfg, prof, homeDir, entries)` and `aidectx.EffectiveGitRemotes`). Before tearing down an active session or launching a cross-folder session, run `launcher.ValidateContinuationWorkspace` (fail-closed per `.gate.md` `continuation-workspace-canonical-guard`): if `targetCWD` is missing, non-directory, neutral (`/`/`$HOME`), `never_allow`, or resolves to a different profile, refuse the launch and display an inline error banner while keeping any active session alive.
3. **Zero-SOPS open & lazy hardware-key unlock:** Local Launchpad actions (`+ New conversation`, `Recent`, `/` filter, `←/→` switch) and opening chat-first `aide config` perform zero LLM calls and zero SOPS decryption on open (Launch Summary uses `Launcher.BuildLaunchPreview`). When the user submits a prompt on a locked hardware-key gateway profile, `yubikey.Modal` unlocks the store in-TUI, populates a shared thread-safe secret cache for `ReadOnlySpawner` + `ExactSecrets` redaction, and proceeds cleanly.
4. **High-access & secret-paste guardrails:** Grants with `HighAccess == true` always start unchecked `[ ]`; `'a'` is removed as an approve alias; on submit before `startAsk`, `transcript.ScrubText(prompt, nil) != prompt` blocks raw secret pastes, clears `promptInput` without echoing to chat history, and displays `"Paste API keys in Manual Settings (Shift+O → AI Providers & Keys)"`.
5. **Mid-session switch safety:** Pre-check `info, err := os.Stat(ws); err == nil && info.IsDir()` inside the modal before cancelling `sessionhost` (keeping the active session alive with an inline error banner if missing); if `DraftState.HasPendingChanges()` is true when selecting a switch/resume target, prompt explicitly to discard pending permission edits or press `Esc` to apply them first (never silently calling `d.Discard()`); preserve `origNoYolo` and eligible `Gateway`; call `syncTrackedSessionIDOnExit` before returning `relErr`.
6. **Parent-shell CWD reminder:** When standalone `aide` / `aide resume` launches in `targetCWD != cwd`, print a 1-line stderr reminder *after* the child exits (`aide: session in <targetCWD> ended; your shell is still in <cwd>.`).

---

## 6. Risks & Mitigations

| Risk | Impact | Mitigation |
|---|---|---|
| Bare `aide` Launchpad adds a keypress for scripts or direct flags | Friction on automated/power-user launches | Explicit flags (`--agent`, `--resume`, `-- <args>`), non-TTY, `show_info: off`, and clean `show_info: warnings` bypass the Launchpad; `Enter` or `Esc` launches immediately when shown. |
| Large (`>32 MiB`) JSONL transcript fails cross-assistant handoff | Broken out-of-tokens recovery | Set `RejectOversized: false` in `internal/handoff/extract.go:54` so JSONL harnesses (Claude/Pi/OMP/Codex/Agy) stream the trailing 32 MiB via `openJSONLWindow` (Gemini/Aider keep the 32 MiB cap); report `handoff.Result.TurnCount` & `Truncated` (token-budget trim) in the post-handoff startup notice. |
| Reordering `Ctrl+]` tabs breaks numeric index logic or deep links | Regressions in Usage/Health/EPERM/`aide session open` | Refactor `modal.go` to semantic Tab IDs (`"ask"`, `"switch"`, etc.), forward `left`/`right` on `"switch"`, and map `"switch"` + legacy `"sessions"`/`"history"` in `sessionctl.NormalizeModalTarget`. |
| Standalone `aide config` writes `.aide.yaml` while a peer session is running | Running session still uses old OS sandbox policy | Print a clear post-save notice (`"Saved. Press Ctrl+] in any running session to reload."`) instead of adding cross-process IPC to `dashboard`. |

---

## 7. Testing Strategy

- **4-Width Visual Invariant & Zero-Shift Tests (`40×12`, `80×24`, `100×30`, `120×40`, + `NO_COLOR=1`):** Verify zero header/tab/toggle/footer wrapping, constant 2-line list row height, constant 2-line preview header, constant X-position of `Target Assistant (←/→)` slots, and single active `▸ ` cursor across `convsearch`, chat-first `dashboard`, and `modal`.
- **Keybinding & Focus State-Machine Tests:** Verify `Ctrl+]` boots `1 Ask` unfocused (`IsCapturingInput() == false`, zero eager `WarmCmd()`), `1–6`/`Shift+O`/`Tab`/`Esc` work immediately (no `Esc` loop), `←/→` switches assistant on `2 Switch`, list stays interactive & launchable while `?` streams, `Esc` restores `pendingPrompt`, `'a'` does not approve grants, and `Ctrl+D` performs Readline delete while typing.
- **3-Mode `ResumeTarget` & Cross-Assistant Handoff Integration Tests:** Verify `ChangeSet.{Validate,Apply,Hash}` for `Fresh`, `NativeResume`, and `CrossHarnessHandoff`; `sessionhost` `PrepareSwitch` firing even when `TargetHarness == prevState.Harness` + re-snapshotting `preLaunchIDs`; `ProfileTranscriptEnvForHarness` `SourceEnv` for past sessions; `>32 MiB` JSONL tail-window handoff; standalone `HandoffSource` seeding `handoffMem`; `RelaunchTargetError` preserving `origNoYolo` + eligible `Gateway`; and `DraftState` prompting instead of silently calling `d.Discard()`.
- **Boundary & Security Tests:** Verify `isNeutralDir` (`$HOME`, `/`, `/tmp` symlink `/private/tmp`) sets `ProjectRoot == ""` and disables `This folder`; `os.Stat` + `IsDir()` keeps active session alive on deleted workspace; `newInteractiveLauncher` sets `Interactive`/`Execer`/`ConsentStore`; `transcript.ScrubText` blocks secret pastes and clears input; `ScopeProject` in chat-first `aide config` writes `.aide.yaml` + updates `trust.Store`; and `Embedded == true` / `--manual` keeps `dashboard` in Manual mode.

---

## 8. Evidence & Review Provenance

### Grounded Architecture Evidence
- **Code revision:** `5425f0d` (`origin/main`, rebased worktree `feat/front-running-resume-and-chat-config`; refreshed from `094d25d` after PR #76 merged).
- **Analyzed paths & source references:**
  - CLI & launch wiring: `cmd/aide/{main,commands,config,session,selection_flags}.go`, `internal/launcher/{launcher,handoff_wire,readonly_spawner,dashboard_runner,modal_runner,sessionhost_prepare}.go`, `internal/sessionhost/{host,modal_default}.go`, `internal/session/changeset.go`, `internal/sessionctl/types.go`.
  - Transcript & handoff: `internal/transcript/{search,transcript,scrub,open_unix}.go`, `internal/handoff/{handoff,extract,types}.go`, `internal/context/{resolver,git}.go`, `internal/harness/harness.go`.
  - TUI surfaces: `internal/tui/{brand,components,design_system}.go`, `internal/tui/launchhud/hud.go`, `internal/tui/statusview/render_static.go`, `internal/tui/convsearch/model.go`, `internal/tui/permchat/{model,markdown}.go`, `internal/tui/modal/{modal,draft,tab_ask,tab_sessions,tab_runtime}.go`, `internal/tui/dashboard/{dashboard,stage,types}.go`, `internal/tui/yubikey/modal.go`, `docs/tui-design-system.md`, `.gate.md`.
- **Uncommitted changes at draft time:** None.
- **Coverage gaps:** Physical YubiKey PIN prompt covered via mock `plugin.ClientUI` in unit tests.
- **Delta refresh (`094d25d..5425f0d`):** Non-material refresh. Two plumbing items already landed on `main` (`sessionHistoryCmd` interactive `Launcher` fields; `ConfigDir` on `NewConversationRankerSession*`). Adopted `main`'s fail-closed `launcher.ValidateContinuationWorkspace` (`.gate.md` `continuation-workspace-canonical-guard`) in Section 5 item 2 instead of a `[y/N]` cross-profile override.

### Review Records
- **Review mode:** Full (default) — `egm-review` (5-persona panel) + `ponytail-review`
- **Completed reviewers & dispositions (all Blockers & Majors resolved in this revision):**
  - `ponytail-review`: 3 Blockers (3-mode `ResumeTarget`/`Hash`/`Validate`/`sessionhost` contract, `dashboard` `.aide.yaml` + `trust.Store` wiring, `show_info` matrix & `Esc` contract), 3 Majors (`modal` `left`/`right` + `NormalizeModalTarget` + `Embedded` guard, `AskFunc` session cleanup + secret cache, `handoff` JSONL-only tail-window clarity), 1 Lean (evolve `convsearch` in place, reuse `transcript.ScrubText`, drop cross-process peer apply from `aide config`) — **all fixed**.
  - `egm-design`: 4 Blockers (3-mode `ResumeTarget` + `preLaunchIDs`, `d.Discard()` vs mutual exclusion, `dashboard` `.aide.yaml` + lazy `WarmCmd()`, `SourceEnv` + `handoffMem` + `RelaunchTargetError` hygiene), 5 Majors (ranker lifecycle + `secretCache`, `yubikey.Modal` secret flow, `isNeutralDir` + symlinks, `transcript.ScrubText` secret-paste clear, `IsDir()` + cross-folder mismatch confirmation) — **all fixed**.
  - `egm-zoom-out`: 1 Blocker (`Launcher.BuildLaunchPreview` zero-SOPS seam), 5 Majors (evolve `convsearch` in place, 3-slice delivery, drop `aide ask` alias & peer-apply YAGNI, `AskFunc(ctx, targetHarness, ...)`, `Embedded` Manual guard) — **all fixed**.
  - `egm-comprehension`: 3 Blockers (Domain Glossary added, cross-folder mismatch & `d.Discard()` transitions specified, `EPERM quick-fix` + `WarmCmd()` defined), 3 Majors (disambiguated `Target Assistant (←/→)` vs `Filter (a)` and `Shift+O`, defined internal symbols & `*` marker) — **all fixed**.
  - `egm-style` & `egm-structural`: 4 Blockers / 9 Majors (reconciled `ResumeTarget` struct fields, committed to `internal/tui/convsearch/`, added CLI contract & positional precedence, fixed `len(name)+3` math, removed `0ms` claims, added `SH --> HO` edge & `docs/` row, unified H3 style) — **all fixed**.
- **Review status:** Approved by user on 2026-12-19.
