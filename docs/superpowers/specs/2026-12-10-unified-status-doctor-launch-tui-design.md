# Unified `status` / `which`, `doctor`, Pre-Spawn Launch HUD, Responsive Mid-Session Status, and Pragmatic `statusline`

* **Status:** Proposed
* **Date:** 2026-12-10

---

## 1. Intent & Why

`aide` now has a shared BubbleTea v2 / Lipgloss v2 design system (`internal/tui`, `docs/tui-design-system.md`) and a `libghostty-vt` PTY session host (`internal/sessionhost`). However, `aide`'s core inspection and health surfaces still predate that UX and suffer from five structural problems:

1. **Vanishing Launch Banner:** At startup, `Launcher.Launch` (`internal/launcher/launcher.go`) prints a 15–30 line emoji template (`ui.RenderBanner`) to `stderr` milliseconds before spawning the coding agent (`claude`, `opencode`, `pi`, `codex`), which immediately enters alternate screen or redraws the viewport before a human can read it — and provides no mid-session keybinding to recall that launch summary.
2. **Duplicate `which` vs. `status` Commands:** `aide which` and `aide status` (`cmd/aide/status.go`) resolve the same profile, credential, capability, and sandbox state into two diverging pre-TUI formats (legacy emoji templates vs. 40-dash plain `fmt.Fprintf`), each missing fields the other has (e.g., `which` omits `AutoApprove`; `status` omits provisioning drift, skipped/redirected guards, and extra paths; neither surfaces active `sessionctl` sessions).
3. **Four Divergent Doctor Evaluators & Plain-Text UX:** Health checks are duplicated across `cmd/aide/doctor.go` (`runDoctor`), `internal/launcher/dashboard_runner.go` (`LoadDoctorReport`, missing ~18 checks), `internal/doctor/eval.go` (`EvaluateBasicReport`), and `internal/tui/dashboard/view_overview.go` (`computeProfileHealth`). CLI `aide doctor` prints unstyled monochrome text and uses raw `Apply? [y/N]` stdin prompts, while `aide config health` clobbers staged state after running fixes and drops directory-level findings when switching profiles.
4. **Non-Responsive Interrupt Modal & `tmux` Collisions:** The mid-session overlay needs responsive multi-tier widths (`40×12`, `80×24`, `120×34`, `180×45`) rather than fixed narrow geometry, a 5-tab budget that fits `80×24` (`innerW = 72`) on one line without `...` truncation, full-generation `EPERM` denial memory (beyond the trailing 60 VT lines), and protection against `DefaultPrefixKey = "ctrl+b"` detaching `tmux` on `Ctrl+B d`.
5. **Manual, Claude-Locked `statusline` Without an `on/off` Toggle:** `aide statusline` (`cmd/aide/statusline.go`) requires manual `--install` / `--remove` CLI invocations, has no `statusline.enabled` toggle in Preferences, and lacks active health-issue count hints.

This design unifies `status`/`which`, `doctor`, the launch summary, the responsive mid-session interrupt modal, and `statusline` around shared domain engines and reusable `internal/tui` view packages.

---

## 2. Goals, Non-Goals, and Anti-Goals

### Goals

* **Unify `status` and `which` on one `StatusSnapshot` engine and `internal/tui/statusview` package:**
  * `aide status` opens an interactive responsive split-pane TUI on outer human TTYs (with one-key jumps to `aide config` and `aide doctor`), falling back automatically to a TUI-styled static report when piped, non-TTY, `CI` set, `AIDE_SANDBOX=on`, or `--no-ui`.
  * `aide which` becomes a fast, non-interactive print-and-exit alias (`statusview.RenderCompact` by default; full static detail with `--resolve` or `-v/--verbose`), preserving backward-compatible `--format json` schemas for both commands.
* **Replace the vanishing `stderr` launch banner with a zero-hang, type-ahead-safe Pre-Spawn Launch HUD** governed by `preferences.show_info: always | warnings | off` (`true` → `always`, `false` → `off`), paired with **mid-session recall** in the `sessionhost` overlay.
* **Make the Launch HUD and Mid-Session Interrupt Modal (`Ctrl+]`) responsive across `40×12`, `80×24`, `120×34`, and `180×45`** with live `SIGWINCH` reflow: 2-column `│` split-pane at `>= 96` cols, 1-column + fixed-height detail strip at `64..95` cols (1-line 5-tab rail `<= 72` cols, zero `...`), and numeric compact rail at `< 64` cols.
* **Unify all health checks onto one canonical `EvaluateDoctor` engine and `internal/tui/doctorview` package** shared by `aide doctor`, `aide config health`, `StatusSnapshot`, and mid-session `1:Status › Health & Doctor` — adding provisioning/skillshare drift, recent `~/.cache/aide/diagnose/*.md` crash banners, `$EDITOR` recovery for broken YAML, and strict separation of safe vs. `[WIDENS ACCESS]` fixes.
* **Refresh `aide statusline` with a first-class `statusline.enabled` (`on/off`) preference** that auto-wires/removes native agent statusline hooks (Claude Code + multiplexer status queries) and surfaces profile, sandbox, provider, tools, and health-issue counts without PTY screen compositing.

### Non-Goals

* **PTY screen compositing / reserved bottom status row inside `sessionhost`:** `sessionhost` remains zero-overhead raw byte pass-through (`StatePassThrough`) during normal agent execution so native terminal scrollback, `OSC 52`, and `\x1b[J` inline agent rendering (Claude Code Ink, Codex Ratatui) are never broken.
* **Removing non-interactive CLI workflows:** `--format json`, `--no-ui`, `aide which`, and `aide doctor --fix` remain scriptable and CI-friendly.

### Anti-Goals (Hard Security & Correctness Invariants)

* **Zero plaintext secrets in read-only inspection or `sessionctl` (`DD-10`):** `aide which` (without `--resolve`), `aide status` (default open), `aide doctor`, Pre-Spawn Launch HUD, and mid-session `sessionctl.InspectResponse` MUST NEVER decrypt SOPS stores or carry secret values/prefixes. Only explicit `--resolve` (or pressing `r` in standalone `aide status` via embedded `yubikey.Modal`, zeroing byte buffers on exit) decrypts secrets.
* **Zero split-brain disk mutations from mid-session Doctor:** Inside an active `aide` session, the child agent runs inside an immutable kernel Seatbelt/Landlock sandbox. Mid-session `Health & Doctor` MUST NEVER execute subprocess `doctor.RunFixCommand` directly on disk while leaving the running generation un-restarted; session-applicable fixes stage into `modal.DraftState` (respecting `Scope (s): [this session only] · .aide.yaml · profile`) and apply exclusively through the human-confirmed `OutcomeRestart` gate.
* **Zero silent access widening in batch fixes:** `F` ("fix all safe") in `aide doctor` and `aide config health` MUST exclude every finding with `WidensAccess == true` (such as `capability.suggested`). Access-widening fixes require individual `f` confirmation displaying the widened paths/env.
* **Zero PTY startup query black-holing or eaten type-ahead:** `sessionhost` MUST NOT enter `StateModalOpen` at `t=0` immediately after `spawnGeneration`, which would trap child `OSC 10/11`, `DSR \x1b[6n`, `DA1`, and Kitty `\x1b[?u` queries in `shadowVT` or consume fast user prompt keystrokes as modal commands.
* **Zero hangs inside sandboxed agent subshells (`AIDE_SANDBOX=on`):** Bare `aide status`, `aide which`, and `aide doctor` invoked when `AIDE_SANDBOX=on` MUST emit non-blocking static output so PTY-backed agent tool calls (`plugins/claude-code/skills/*`) never hang waiting for `q`.

---

## 3. Constraints

* **TUI Design System (`docs/tui-design-system.md`):** Every static and interactive view MUST use `internal/tui` tokens and helpers (`RenderHeading`, `RenderSubheading`, `RenderSectionPills`, `RenderSplitPane`, `ComputeBadgePadWidth`, `AttachScrollBadge`, `WrapPathOrText`, `CursorGlyph = "▸ "`), emit zero solid ANSI background fills (`48;5;4`, `48;5;0`), zero nested rounded boxes (`│ ╭─`), zero unexpected `...` truncation at `80×24` / `120×34` / `180×45`, and zero SGR color escapes under `NO_COLOR=1`.
* **Backward-Compatible Config & JSON Schemas:**
  * `preferences.show_info` MUST accept existing YAML/JSON booleans (`true` → `"always"`, `false` → `"off"`) in addition to `"always" | "warnings" | "off"`.
  * `aide which --format json` MUST preserve `ui.BannerData` JSON field names (`context_name`, `agent_name`, etc.), and `aide status --format json` MUST preserve `statusResult` JSON field names (`context`, `agent`, etc.), adding new fields only compatibly.
  * `aide doctor` MUST continue exiting non-zero (`exit 1`) whenever unfixed `SeverityError` findings remain at process exit (including when exiting the interactive TUI with unresolved errors).
* **Documentation & Schema Sync (`AGENTS.md`):** Implementation changes MUST update `docs/cli-reference.md`, `docs/configuration.md`, `docs/tui-design-system.md`, `README.md`, `DESIGN.md`, `schemas/config.schema.json`, `schemas/project.schema.json`, and `plugins/claude-code/` in the same branch.

---

## 4. Approaches Considered

1. **Approach 1 — Shared Snapshots + Reusable `statusview` & `doctorview` Packages with Thin Host Adapters *(Picked)*:**
   Consolidate status data onto one `StatusSnapshot` builder and health checks onto one `EvaluateDoctor` engine. Build `internal/tui/statusview` and `internal/tui/doctorview` (mirroring `internal/tui/usageview`) exposing both responsive BubbleTea models and deterministic static renderers (`RenderStatic`, `RenderCompact`). Inject thin host action adapters so standalone CLI runs disk fixes / `$EDITOR` / `aide config` handoff, mid-session `1:Status` stages `modal.DraftState` mutations, `aide config health` embeds `doctorview` directly, and a lightweight pre-spawn `LaunchHUD` controller wraps `statusview` rendering with countdown + raw type-ahead buffering. Eliminates UI and logic drift across all surfaces and allows isolated `libghostty` VT oracle testing.
2. **Approach 2 — Delegate `aide status` and `aide doctor` Directly to `dashboard` (`aide config`) Routes *(Rejected)*:**
   Open `dashboard.RouteProfileOverview` and `dashboard.RouteSystemHealth` directly from CLI `aide status` and `aide doctor`. Rejected because it imposes the full 9-route settings editor sidebar on quick inspection/triage, locks read-only over an empty dummy config when `config.yaml` has a syntax error, and still requires separate code for the Launch HUD, mid-session modal tab, and `--no-ui` static output.
3. **Approach 3 — Unified Backend (`StatusSnapshot` + `EvaluateDoctor`), Separate Purpose-Built UIs per Surface *(Rejected)*:**
   Share only the backend structs while maintaining independent BubbleTea views in CLI, `modal`, and `dashboard/view_health.go`. Rejected because it duplicates responsive split-pane/stacked layout, badge alignment, and finding-preview rendering across three packages.

---

## 5. Detailed Design

### 5.1 Canonical `StatusSnapshot` (`internal/launcher` + `internal/sessionctl`)

Extract a single secret-free `StatusSnapshot` builder (`BuildStatusSnapshot`) used by `aide status`, `aide which`, Pre-Spawn Launch HUD, and `sessionhost` (`GenerationSpec` / `sessionctl.InspectPolicy`, refreshed on every `PrepareGeneration` hot restart):

* **Identity & Selection Provenance:** `Profile`, `ProfileIcon`, `MatchReason`, `ProfileSource`, `Agent`, `AgentIcon`, `AgentBinaryPath` (resolved via `cfg.Agents[name].Binary` + `harness.Lookup`, fixing `statusCmd`'s raw `LookPath(agentName)` bug), `Harness`, `HarnessSource`, `HarnessConfigDir`, `AvailableHarnesses`.
* **Providers, Credentials & Secret Metadata:** `AuthMode`, `CredentialSource`, `CredentialSelection`, `Credentials` (non-gateway + gateway bindings, never values), `GatewayChoices` (including endpoint URL, cached model count/age, sync warnings, and withheld notes), `CredentialError`, `SecretStore`, `SecretKeyCount`, `SecretKeyNames` (via cleartext SOPS `secrets.KeyNames` without decrypting).
* **Project Layers & Worktree Inheritance:** `ProjectLayers` (`{Layer: "local"|"inherited", Path, SymlinkTarget, State: "trusted"|"untrusted"|"denied", Wants}`) and `InheritedGrants` (`{Kind, Value, Source}` from a linked worktree's main checkout `.aide.yaml`).
* **Sandbox, Isolation Tier & Evaluated Guards:** `SandboxDisabled`, `SandboxResolveErr`, `IsolationTier` (`{Tier, Backend, KernelABI, PortFiltering, Reason}`), `NetworkMode`, `AllowPorts`, `ActiveGuards` (from `sandbox.EvaluateGuards`, including `Protected`/`Allowed`/`Readable` and `GuardOverride{EnvVar, Value, DefaultPath}` env-redirect warnings), `SkippedGuards` (with `Reason`, fixing `statusCmd` counting skipped guards as active), `OptInGuardsOff`, `ExtraWritable`, `ExtraReadable`, `ExtraDenied`, `NeverAllowPaths`, `GuardHints`.
* **Capabilities & Environment Provenance:** `ActiveCaps` (`Name`, `Extends`, `Readable`, `Writable`, `Deny`, `EnvAllow`, `Variants`, `Source` including `--with` / `.aide.yaml` / `profile`, `ProvenanceTag`, `FreshGrant`, `EvidenceSummary`), `DisabledCaps` (`--without`), `SuggestedCaps` (project marker reason), `EnvItems` (including `cfg.NeverAllowEnv` + `BlockedVars` even when `resolvedCapSet == nil`, `CredWarning`, and redacted `ResolvedValue` **only** in standalone CLI `--resolve` / `r` unlock — never over `sessionctl`), `CredentialWarnings`, `CompositionWarnings`.
* **Posture, Drift, Live Sessions & Recent Crashes:**
  * `AutoApprove`: computed via `config.ResolveYolo(prefs.Yolo, rc.Context.Yolo, projectYolo)` + CLI `--yolo`/`--no-yolo` flags (fixing both `whichCmd` and `statusCmd`).
  * `ProvisionDrift`: computed via `provision.DriftStatus` (fixing `internal/provision/drift.go` so `st.Contexts[name] == nil` returns `DriftNone` when desired marketplaces, plugins, MCP servers, and hooks are all empty).
  * `PreLaunchNotices`: collects all pre-launch notices/warnings (`res.Gate.Warnings`, `res.Notices`, `sel.ChoiceNotices`, withheld gateway notes, ambient provider key notes, legacy env notes, `rtk` warnings, gateway sync warnings) that previously vanished on `stderr`.
  * `LiveSessions`: populated via `sessionctl.Discover(stateDir)` matching `CWD` / `ProjectRoot` (plus current session `AideSessionID`, generation number, uptime, and resume capability when `AIDE_SESSION_ID` is set or inside `sessionhost`). When `AIDE_SANDBOX=on` prevents reading `~/.config/aide`, `BuildStatusSnapshot` degrades gracefully using `AIDE_*` environment variables rather than failing hard.
  * `RecentDiagnose`: optional summary of the newest `~/.cache/aide/diagnose/*.md` report (< 24h old) matching the current CWD/profile (`Classification`, `Timestamp`, `Path`, `Denials`, `StderrTail`) *(Builder call on exact header/metadata parsing)*.
  * `PostureAlerts`: ordered high-salience alerts triggered whenever any of the following hold: `AutoApprove`, `SandboxDisabled`, `SandboxResolveErr != ""`, `IsolationTier.Tier != TierPrimary`, `NetworkMode == "unrestricted"`, untrusted `.aide.yaml`, `CredentialError != ""`, `len(CredentialWarnings) > 0`, `len(CompositionWarnings) > 0`, or `ProvisionDrift != DriftNone`.

### 5.2 Canonical `EvaluateDoctor` Engine (`internal/launcher` + `internal/doctor`)

Consolidate all diagnostic checks into one `EvaluateDoctor(opts DoctorOptions) doctor.Report` function:

* **Single Source of Truth:** Move `doctorDirectory`, `ownedByHere`, `redundantAllows`, `sandboxTips`, `deniedCapabilityPaths`, and `gpuLibraryMarkers` out of `cmd/aide/doctor.go` into `internal/launcher` (or `internal/doctor` with injected resolvers). Delete `internal/doctor/eval.go` (`EvaluateBasicReport`) and replace the divergent check body of `(*Launcher).LoadDoctorReport` (`internal/launcher/dashboard_runner.go`). Update `computeProfileHealth` (`internal/tui/dashboard/view_overview.go`) to combine unsaved `stage.Validate` errors with findings from the canonical `doctor.Report` instead of re-implementing agent/gateway/sandbox checks.
* **Added & Fixed Checks:**
  1. `config.legacy-layout` and `config.gateway-migration` (`SeverityWarning`, `Fix.Argv = ["aide", "config", "migrate", "--write"]`) so users understand why fixes/settings are locked until migrated.
  2. `provision.never-synced` / `provision.drifted` (`SeverityWarning`, `Fix.Steps = ["Run: aide sync"]`, routes to `RouteSystemHealth` `HealthTabSync`), `provision.unsupported-capability`, and `skillshare.targets-drifted` (`SeverityWarning`, `Fix.Argv = ["aide", "skillshare", "targets", "--write"]`).
  3. **Live-Session Evaluation Mode:** When invoked mid-session with active `session.State` + optional staged `session.ChangeSet`, evaluates the *effective live/staged posture* (including `-N`, `--yolo`, `--with`/`--without`, staged capabilities/paths/trust) rather than only raw disk files, badging findings `[live]`, `[staged]`, or `[disk]`.
* **Route & Editor Mapping (`RouteForDoctorFinding`):**
  * Map `agent.not-found` → `RouteProfileGeneral`, and `provision.*` / `skillshare.*` → `RouteSystemHealth`.
  * Do **not** map `config.load-failed` or `project.parse-failed` to read-only `dashboard` routes; mark them with `EditorTarget{Path, Line}` so pressing `Enter` in standalone `aide doctor` suspends BubbleTea via `tea.ExecProcess` into `$EDITOR` (`$VISUAL` / `vi` fallback, matching `aide config edit`) and re-runs `EvaluateDoctor` when the editor exits.

### 5.3 CLI UX: `aide status`, `aide which`, and `aide doctor`

#### Shared Interactive TTY Gate

`aide status` and `aide doctor` enter their interactive BubbleTea TUI by default on an outer human terminal (`shouldRunInteractiveTUI == true`) and emit TUI-styled static output otherwise:

* `shouldRunInteractiveTUI` is `true` iff:
  1. `--no-ui` is **false** (if `--ui` / `-i` is explicitly passed, require TTY `stdin`+`stdout` or return a clear non-TTY error).
  2. Output format is `"human"` (`--format json` / `AIDE_FORMAT=json` never enters TUI).
  3. `os.Getenv("AIDE_SANDBOX") != "on"` (prevents hanging PTY-backed agent skills and subshells).
  4. `os.Getenv("CI") == ""` and `os.Getenv("TERM") != "dumb"`.
  5. Both `cmd.InOrStdin()` and `cmd.OutOrStdout()` are interactive TTYs.
  6. For `aide doctor`: `--fix` is **false** (`aide doctor --fix` preserves its existing CLI confirmation loop and static report).

#### Command Behaviors

* **`aide which`:** Kept as a first-class command aliasing compact non-interactive Status (`statusview.RenderCompact` — 6–9 lines in scrollback showing profile + match rule, agent + config dir, provider/key status, sandbox summary, active/detected tools, and any `PostureAlerts` with exact next-step commands). Passing `--resolve` or `-v/--verbose` prints the full `statusview.RenderStatic` report. `--format json` continues emitting `ui.BannerData`.
* **`aide status`:**
  * Flags: `--no-ui`, `-i`/`--ui`, `--compact`, `--resolve`, plus existing selection/format flags (`--profile`, `--agent`, `--gateway`, `--auth`, `--format`).
  * **Interactive TUI (`internal/tui/statusview`):** Heading (`Status › <profile>`) + `PostureAlerts` strip (if any) + responsive master-detail view (`Posture`, `Isolation & Guards`, `Tools & Environment`, `Project & Worktree`, `Live Sessions`, `Recent Crash`). Keys: `j/k` navigate, `/` filter tools/paths/env, `Enter` opens `aide config` directly on the owning route (`RouteProfileGeneral`, `RouteProfileProviders`, `RouteProfileAccess`, `RouteProfileTools`, `RouteSystemHealth`), `d` opens `doctorview`, `r` unlocks & redacts secret-backed env values via embedded `yubikey.Modal` (zeroing secret byte slices on exit), `q`/`Esc` quits.
  * **Fallback (`--no-ui`, non-TTY, `AIDE_SANDBOX=on`):** Prints `statusview.RenderStatic` (or `RenderCompact` with `--compact`) to `stdout` using `internal/tui` theme tokens (`NO_COLOR` respected). `--format json` emits `statusResult`.
* **`aide doctor`:**
  * Flags: `--no-ui`, `-i`/`--ui`, `--fix`, plus existing selection/format flags.
  * **Interactive TUI (`internal/tui/doctorview`):**
    * Heading (`Doctor › <cwd>` with right-aligned error/warning/tip counts) + optional `Recent Crash` banner (`v` to preview diagnose report) + `tui.RenderSectionPills` scope switcher (`[This Directory (N)]  Other Profiles (M)  All (N+M)`).
    * Responsive split-pane (`>= 96` cols) or stacked list + fixed preview pane (`< 96` cols): left pane shows filterable (`/`) findings with aligned severity/capability badges (`[err · editor]`, `[warn · fix]`, `[tip · WIDENS]`); right/bottom pane shows full message, target profile & file path, exact CLI command, side effects, and bold red access-widening warning when `WidensAccess == true`.
    * Actions: `f` confirms and runs a single finding's `Fix.Argv` (showing side effects and `[WIDENS ACCESS]`), then re-evaluates live; `F` ("fix all safe") batch-applies **only** findings with `len(Fix.Argv) > 0 && !WidensAccess`; `Enter` opens the owning `aide config` route (or `$EDITOR` for YAML parse errors) and re-evaluates `EvaluateDoctor` on return; `q`/`Esc` quits.
    * **Shared with `aide config health`:** `dashboard` `HealthTabDoctor` (`internal/tui/dashboard/view_health.go`) embeds `doctorview.Model` directly (standardizing on `f`/`F` and moving `HealthTabSync`'s force-decrypt shortcut from `f` to `S`), and on any disk fix reloads `dashboardState` (blocking `f`/`F` with a save/discard prompt if `stage.Dirty()` is true so disk fixes never clobber unsaved dashboard edits).
    * **Exit-code preservation:** When `doctorview` exits, `doctorCmd` checks `latestReport.HasErrors()`. If errors remain, it prints a 1-line error count summary to `stderr` and returns a non-zero error (`exit 1`) so `aide doctor && aide` remains safe.

### 5.4 `preferences.show_info` & Pre-Spawn Launch HUD

* **`ShowInfoMode` Config Schema:**
  * Evolve `Preferences.ShowInfo` to a backward-compatible enum type accepting YAML/JSON `bool` and `string`:
    * `true` or `"always"` (default): show Launch HUD on every interactive session launch.
    * `"warnings"`: show Launch HUD only when `len(snapshot.PostureAlerts) > 0 || len(snapshot.PreLaunchNotices) > 0 || snapshot.HasFreshGrant()`.
    * `false` or `"off"`: skip Launch HUD at startup; recall anytime mid-session via `Ctrl+]` (or `Bindings.Info`).
  * Update `schemas/config.schema.json`, `schemas/project.schema.json`, and `Preferences & Mux` (`view_health.go`) to a 3-option `RowCycle` (`always`, `warnings`, `off`).
* **When Launch HUD Runs vs. Bypasses:**
  * Runs **only** when `useSessionHost == true`, no positional/one-shot prompt arguments were passed, and `show_info` triggers (`always`, or `warnings` with active alerts/notices).
  * Expand `harness.Descriptor.ManagementArgs` / non-session detection (`internal/harness/harness.go`, `internal/launcher/launcher.go`) to include non-interactive subcommands (`opencode`: `run`, `models`, `stats`, `session`, `db`, `export`, `debug`, `pr`; `codex`: `exec`) so one-shot commands never enter a launch overlay.
  * When `!useSessionHost` (e.g., `-p/--print`, `--no-session-host`, piped stdio) and `show_info != "off"`, print `statusview.RenderCompact` (or `RenderStatic` under `--resolve` / `info_detail: detailed`) to `stderr`.
* **Pre-Spawn Lifecycle & Type-Ahead Buffering:**
  * Execute the Launch HUD inline (`AltScreen = false`, emitting zero `\x1b[?1049h`/`\x1b[?1049l` sequences and erasing its inline lines cleanly on exit) **before** `sessionhost` calls `spawnGeneration` (Gen 1), after pre-launch trust/gateway/YubiKey/variant prompts finish (also fixing double `bufio.Reader` wrapping in `ui.NewTTYPrompter`).
  * Because Gen 1 has not spawned yet during the HUD, `sessionhost` enters `StatePassThrough` from byte 0 upon HUD exit — guaranteeing zero trapped `OSC 10/11`, `DSR \x1b[6n`, `DA1`, or Kitty `\x1b[?u` startup queries.
  * **Timer & Key Handling:**
    * Starts a `3s` auto-close countdown (rendering any `PostureAlerts` prominently at the top of the card without deadlocking unattended launches); pressing `↑`/`↓`/`Tab` pauses the countdown (`[paused]`) for inspection.
    * `Enter` or `Esc`: closes HUD immediately and spawns Gen 1.
    * **Printable characters or paste (type-ahead):** Immediately closes the HUD, appends the raw input bytes to `GenerationSpec.InitialInput []byte`, and writes them to `gen.ptmx` once Gen 1 spawns — so fast prompt typing never triggers HUD actions, never freezes the countdown on `j`/`k`, and never drops characters.
    * **Control chords only for HUD actions:** Pressing resolved `TUIKey` (`Ctrl+]` by default) transitions into pre-launch interactive settings (`aide config`) before spawning Gen 1; pressing `Ctrl+W` cycles `show_info` (`always ▸ warnings ▸ off`) in global preferences.

### 5.5 Responsive Interrupt Screen, 5-Tab Mid-Session Modal, & `tmux`-Safe Shortcuts

* **Responsive Breakpoints & Live `SIGWINCH` Reflow (`internal/tui/modal`, `internal/tui/design_system.go`):**
  Both the Pre-Spawn Launch HUD and Mid-Session Interrupt Modal subscribe to `ResizeCh` (`tea.WindowSizeMsg`) and size `outerW` / layout dynamically without a 76-col ceiling:
  * **Wide (`w >= 140`, e.g., `180×45`):** `outerW = min(w - 8, 160)` — full tab labels (`1:Tools & Folders · 2:Agent & Provider · 3:Usage · 4:Sessions · 5:Status & Health`) and 2-column `tui.RenderSplitPane` (`│`).
  * **Medium (`96 <= w < 140`, e.g., `120×34`):** `outerW = w - 6` (`114` outer / `110` inner at `120×34`) — full tab labels and 2-column `tui.RenderSplitPane`.
  * **Narrow (`64 <= w < 96`, e.g., `80×24`):** `outerW = w - 4` (`76` outer / `72` inner at `80×24`) — 1-line compact 5-tab rail (`▸ 1 Tools & Folders · 2 Agent · 3 Usage · 4 Sessions · 5 Status !2` = `66 <= 72` cols, zero `...` truncation), 1-column list + fixed 2-line detail strip below (zero `j`/`k` height jitter), path-aware wrapping on `/`.
  * **Ultra-Compact (`w < 64`, e.g., `40×12`):** `outerW = max(w - 2, min(w, 38))` (full `w` below `28`) — numeric compact tab strip (`1 2 3 4 ▸ 5:Status !2`) + scrollable single-column rows with `tui.AttachScrollBadge`.
  * **Dynamic Body Height & Content Clamping:** Compute `modal.syncSubSizes()` body height from actual rendered header/rail + footer heights (removing hardcoded `reserve = 3/4/5`), and clamp Launch HUD height to content (`min(contentH + frameH, h - 2)`).
* **Tab `5:Status` Inside the 5-Tab Mid-Session Modal:**
  * Preserve existing 1–4 tab numbering (`1:Tools & Folders`, `2:Agent & Provider`, `3:Usage`, `4:Sessions`) for muscle-memory and E2E backward compatibility, and add `5:Status` (`ID: "status"`, updating hardcoded 4-tab loops/zones/hints in `internal/tui/modal/modal.go` to 5 tabs).
  * Fix `internal/tui/modal/tab_runtime.go` so `Auto-approve (--yolo): on` renders with `StatusErr`/`StatusWarn`, never `StatusOK` (green).
  * Inside `5:Status`, `tui.RenderSectionPills` switches `[Posture & Live]  Health & Doctor (N)  Diagnostics` (`[` / `]`):
    * **`Posture & Live`:** Embeds `statusview` showing `PostureAlerts`, active `EPERM` denial banner, Generation `#` + uptime + `AideSessionID` / resume status, Profile + match provenance, Provider, Worktree `InheritedGrants`, Sandbox + active/skipped/redirected guards, Tools, Env/`never-allow` blocks, and staged `DraftState` changes (`w` cycles `show_info` splash mode; `s` remains `Scope (s): [this session only] · .aide.yaml · profile`).
    * **`Health & Doctor`:** Embeds `doctorview` backed by live-session `EvaluateDoctor`.
      * **Session-stageable findings** (`capability.suggested`, `project.untrusted`, `sandbox.network-unrestricted`) stage mutations directly into `modal.DraftState` (`AddCapability`, `StageTrustApproval`, `SetNetworkMode("outbound")`) under the active `Scope (s)`, applying cleanly via `Confirm Restart & Apply` (`OutcomeRestart`).
      * **Disk-cleanup and cross-profile findings** (`sandbox.redundant-allow` — which is a duplicate-rule cleanup covered by a parent path and MUST NOT call `DemoteActivePathToDenied` — along with `sandbox.opt-in-guards`, `provision.*`, `skillshare.*`, and other profiles) route via `OutcomeOpenDashboard` with an explicit `TargetRoute` field on `modal.Result` (e.g., `RouteProfileAccess` or `RouteSystemHealth`), avoiding unnecessary `session.ChangeSet` wire-type expansion *(Author call)*.
      * `snapshotModalDiskConfig` (`internal/launcher/modal_runner.go`) is expanded to fingerprint `.aide.yaml` layers, `trust.json`, and provisioning `state.json` so disk changes made in Full Settings always light up the modal's restart banner.
    * **`Diagnostics`:** Exposes the zero-restart `d:diagnose` bundle writer (`~/.cache/aide/diagnose`) and effective runtime environment inspector.
* **Full-Generation `EPERM` Tracking & Smart `Ctrl+]` Landing:**
  * Run `gen.eperm.Feed` unconditionally in `sessionhost.forwardChildOutput` and retain observed generation-wide `EPERMEntry` records on `epermWatcher` (passed via `ModalRequest`) so denials remain actionable even after >60 lines of subsequent output.
  * Add `Info string` (`default: "i"`) to `config.KeyBindings` (`HotkeyStatus`). Routing in `modalTargetForAction`:
    * `HotkeyStatus` (`i`): always opens `5:Status` (`Posture & Live`).
    * `HotkeyDiagnostics` (`d`): opens `5:Status` (`Health & Doctor`).
    * `HotkeyModal` (`Ctrl+]` / `m`): opens `1:Tools & Folders` (preserving `Ctrl+] → Tab` EPERM muscle memory and existing `1..4` tab numbering), while `5` switches immediately to `5:Status`.
* **`tmux` `Ctrl+B` Collision Guard & `sessionctl` `open_modal` RPC:**
  * When `$TMUX != ""` and the user did **not** explicitly set `preferences.prefix` in `config.yaml` or `.aide.yaml`, `resolvePrefixConfig` disables the implicit `ctrl+b` leader (`Enabled = false`), keeping `TUIKey` (`ctrl+]`) active so `Ctrl+B d` never detaches `tmux` and single `Ctrl+B` readline cursor movement works normally. All shortcut hints render dynamically via mux-aware `hotkeyHintLabel`.
  * Add an `open_modal` (`{tab, section}`) RPC on the host-only `sessionctl` Unix socket (`internal/sessionhost/control.go`), exposed via `aide session open --pane <id> [--tab <tab>] [--section <sec>]`:
    * For **`rex`** (`internal/mux/rex.go`), keep all existing native `rex.ui.pick` / `rex.ui.input` Command Palette actions (`aide_capabilities`, `aide_sandbox`, `aide_gateway`, `aide_harness`, `aide_diagnostics`) intact, and add `aide_menu` / `aide_status` actions wired to `open_modal` *(Author call)*.
    * For **`tmux` and other popup/tab multiplexers** (`internal/mux/integrations.go`), keybindings attempt in-pane `open_modal` first when an active `aide` session owns the target pane, and fall back to opening `aide config <section>` in a popup/tab when no `aide` session is running in that pane *(Author call)*.

### 5.6 Pragmatic `statusline` Refresh + `on/off` Preference

* **Config, Scope & Preferences UI:**
  * Add `Enabled *bool` (`yaml:"enabled,omitempty" json:"enabled,omitempty"`) to `config.StatuslineConfig` (and `schemas/{config,project}.schema.json`).
  * **Global vs. Project (`.aide.yaml`) boundary *(Author call)*:**
    * Global `statusline.enabled` in `config.yaml` (edited via a `Statusline` `RowToggle` in `aide config` `Preferences & Mux` in `view_health.go`) reconciles Claude Code `statusLine.command` across all configured Claude profile directories (`~/.claude`, `~/.claude-<profile>`) on save — and per-profile during `aide sync` — storing per-profile wrapper backup metadata so toggling `false` cleanly restores each profile's prior `statusLine.command` (if any).
    * Project `.aide.yaml` `statusline.enabled` (applied only when `.aide.yaml` is trusted) is strictly a **render-time override** for that repository (emitting `""` when `false`) and NEVER mutates user-level `~/.claude*/settings.json` on disk.
* **Readable Visual Output, Health Pulse & Composer Compatibility *(Author call)*:**
  * When `statusline:` has no custom per-module string overrides and `--module` is not passed, `aide statusline` renders the refreshed TUI-grammar line: `aide <profile> │ <sandbox/net> │ <provider> │ <tools> │ ! <N> issues (<hotkey>)` (omitting the trailing issues segment when 0 errors/warnings exist, and honoring `NO_COLOR`).
  * Add `"issues"` to `validStatuslineModules` so third-party statusline composers (`ccstatusline`, `--module <name>`) and users with custom `statusline:` module strings retain 100% backward compatibility while being able to include `--module issues`.
  * Remove the `agent != "claude"` hard error when rendering without `--install`/`--remove` so multiplexer bars (`rex`, `tmux`) and shell prompts can query `aide statusline` for any harness.

---

## 6. What Is Left to the Builder

* Exact package placement of `StatusSnapshot` and `EvaluateDoctor` (e.g., `internal/status` vs. `internal/launcher` + `internal/doctor`) to keep import graphs acyclic.
* Exact split-pane column ratio (`~44% / 56%` at `120×34` and `~40% / 60%` at `180×45`) and fixed 2-line detail summary wording at `80×24`, provided all `docs/tui-design-system.md` visual invariant tests (`40×12`, `80×24`, `120×34`, `180×45`, and `NO_COLOR=1` via `libghostty` VT oracle) pass with zero `...` header/tab truncation, zero solid background fills, zero nested boxes, and stable Y-positions across `j`/`k` navigation.
* Exact byte-drain timing when flushing `GenerationSpec.InitialInput` type-ahead bytes to `gen.ptmx` on Gen 1 startup, and header parsing heuristics for `< 24h` `~/.cache/aide/diagnose/*.md` summaries.
