# Model-ID-Free Helper Effort Downshift, `aide config` Centered Card & Unified Chat Spacing

- **Status:** Approved (Full Review Passed — 2026-12-20; Ponytail: Ship; EGM Delta: 0 Blockers, 0 Majors)
- **Date:** 2026-12-20
- **Branch / Base Commit:** `feat/front-running-resume-and-chat-config` (`42a4f78`)
- **Review mode:** Full (`/egm:egm-review` + `ponytail:ponytail-review`)
- **Scope:** `internal/agentquery`, `internal/tui/{card.go,convsearch,dashboard,permchat,modal}`, `cmd/aide/resume.go`, `docs/tui-design-system.md`, `DESIGN.md`

---

## 1. Intent & Why

Three defects affect the chat-first Launchpad (`aide` / `aide resume`), Config Assistant (`aide config`), and in-session interrupt overlay (`Ctrl+]`):

1. **Over-provisioned helper queries:** In `internal/agentquery/adapters.go:612-703` (`BuildCLIArgs`) and `internal/agentquery/worker.go:347-460`, none of the headless helper harnesses (`claude`, `codex`, `omp`, `pi`, `agy`) pass a low/minimal thinking-effort override. Both `RoleConversationRanker` (`?` conversation search) and `RolePermissionAdvisor` (`aide config` / `Ctrl+]` permission chat) inherit the user's full frontier coding model and default thinking budget (for example, `agy acp` defaults to `gemini-4-neon-high`), incurring full frontier-model thinking latency and token usage on ranking and settings Q&A. Storing concrete model IDs in `aide` breaks as model IDs churn and differ across profiles and gateways.
2. **Inconsistent framing & vertical spacing between Launchpad, `aide config`, and `Ctrl+]`:**
   - Launchpad (`cmd/aide/resume.go:548-655`) renders inside a centered rounded card (`ModalBox` + `lipgloss.Place`, inner dimensions `min(max(termW-6, 40), 132)` × `min(max(termH-4, 14), 30)`, controlled by `preferences.launchpad_layout`: `centered` / `inline` / `fullscreen`).
   - `aide config` chat-first mode (`internal/tui/dashboard/dashboard.go:1928-1956`, `renderChatShell`) renders full-bleed with no card border, no bottom `───` divider above the status bar, an ad-hoc `" "` left indent on body lines, and no blank line between `Scope` and `Conversation`.
   - In stacked `permchat` (`60 <= w < 96`, e.g., `80x24` and `Ctrl+] → 1 Ask`), the static 55%/45% pane split leaves a 6–7 line empty gap between the prompt and `Proposed Grants` (and another 7-line gap below a 1-item grants list).
   - In `Ctrl+] → 2 Switch`, `convsearch/render.go:505` requires `h >= 18` for its top-chrome spacer while the embedded modal supplies inner height `14–16`, packing 6 consecutive control lines with no blank line above `+ Start new conversation`.
3. **Raw `bubblezone` escape-marker leak in `Ctrl+] → 3 Tools`:** Terminal captures via Rex showed `[1063z[?: Ask Agent][1063z` rendered visibly on `3 Tools` because `internal/tui/modal/tab_permissions.go:1116-1120` calls `zone.Mark` *before* passing the badge into `tui.RenderSubheadingWithRight`, which calls `SanitizeText(right)` (`internal/tui/design_system.go:44`), stripping `\x1b` and leaving raw `[1063z` text.

### Goals
- Unconditionally downshift thinking/effort to `low`/`minimal` for `RoleConversationRanker` and `RolePermissionAdvisor` across `claude`, `codex`, `pi`, `omp`, and `agy` behind `agentquery`'s common harness-agnostic `Session` abstraction, with **zero hardcoded model IDs**, zero `internal/config` schema churn, and zero host-config scraping in `readonly_spawner.go`.
- Extract Launchpad's centered card framing into a shared `internal/tui/card.go` primitive and wrap `aide config` chat-first mode (`RouteProfileChat`) in that card (reading `preferences.launchpad_layout` dynamically), while keeping manual settings routes (`RouteProfileOverview`, `RouteProfileTools`, etc.) full-screen for sidebar + canvas layout.
- Unify vertical spacing across `convsearch` (Launchpad and `Ctrl+] → 2 Switch`), `permchat` (`aide config` and `Ctrl+] → 1 Ask`), and `dashboard` chat shell onto a single `h >= 14` spacer threshold (collapsing when `h < 14` so `40x12` never clips), eliminate stacked `permchat` empty voids, and fix the `tab_permissions.go` `bubblezone` marker sanitization bug.

### Non-Goals & Anti-Goals
- **Non-goal:** Adding concrete model IDs or a `preferences.helper_effort` opt-out knob to `~/.config/aide/config.yaml` (YAGNI; an opt-out can be added backward-compatibly later if demand materializes).
- **Non-goal:** Scraping host `opencode.jsonc` / `omp config.yml` inside `internal/launcher/readonly_spawner.go` (`opencode` stays at its harness default until it exposes a CLI effort flag; `omp` already gets `--thinking=minimal`/`low` via static CLI flag).
- **Non-goal:** Wrapping manual settings routes (`--manual` / `Shift+O`) inside the centered card.
- **Anti-goal:** Breaking any helper query on a profile/gateway that rejects an invented model name, or fragmenting the existing `tui.RenderSubheadingWithRight` design-system primitive.

---

## 2. Architecture & Seam Evidence (Grounded at `42a4f78`)

| Area | Current Owner & Lines | Observed Behavior | Proposed Change |
|---|---|---|---|
| Helper abstraction & CLI args | `internal/agentquery/adapters.go:612-703` (`BuildCLIArgs`), `internal/agentquery/session.go` (`Session`) | `Session` already abstracts all harnesses behind `Ask`/`Warm`/`Close` for callers; `BuildCLIArgs` passes fixed role flags with zero effort/thinking flags | Unconditionally emit static low/minimal effort flags in `BuildCLIArgs` for `claude`, `codex`, `pi`, and `omp` |
| ACP (Agent Client Protocol) handshake (`agy`) | `internal/agentquery/worker.go:336,347-460`, `internal/agentquery/adapters.go:446,453-508` | Both files duplicate `initialize` (`id=1`) → `session/new` (`id=2`) → hardcoded `stage == 3` / prompt `id=3` (with `stage == 3` EOF-as-success at `adapters.go:507`) and abort on any `msg.Error != nil` | Extract one shared ACP handshake helper (`internal/agentquery`) with named stages (`stageInit`, `stageNewSession`, `stageSetModel`, `stagePrompt`) and dynamic `promptReqID`; inspect verified `session/new` `result.models` (`currentModelId` + `availableModels[].modelId`) and send non-fatal `session/set_model` when a matching `-low` sibling exists |
| Centered card frame | `cmd/aide/resume.go:548-655` (`launchpadInnerSize`, `cardStyle`, `lipgloss.Place`) | Card sizing and `ModalBox` centering live inside `cmd/aide/resume.go` | Extract `tui.CardInnerSize(layout, termW, termH)` and `tui.RenderCardFrame(theme, layout, inner, termW, termH) string` into `internal/tui/card.go`; reuse in `cmd/aide/resume.go` and `internal/tui/dashboard/dashboard.go` |
| `aide config` chat shell | `internal/tui/dashboard/dashboard.go:1421-1472,1829-1956,2131-2240` | Full-bleed `maxW × maxH`; no card border; stray `" "` left indent; no bottom divider above status bar; `activateRoute()` does not call `propagateSize()` | Wrap `RouteProfileChat` in `tui.RenderCardFrame` reading `draftConfig().Preferences.EffectiveLaunchpadLayout()` dynamically; render all chrome at `cardW × cardH` with bottom `───` divider and no `" "` indent; call `propagateSize()` after `ensurePermChat()` in `activateRoute()` |
| Vertical spacing (`convsearch` & `permchat`) | `internal/tui/convsearch/render.go:84-104,505`, `internal/tui/permchat/model.go:1102-1421` | `convsearch` uses `h >= 18` top spacer; `permchat` has no top/bottom breathing room, duplicates height math across view/scroll, and statically splits stacked panes 55%/45% leaving 6–7 line voids | Standardize both onto `h >= 14` top spacer (leaving `feedGeomKey` invariants intact); reuse `tui.RenderSubheadingWithRight` as-is; dynamically cap stacked `permchat` `grantsH` with explicit `chatH + grantsH == bodyH` floor and clean empty-state prompt placement; synchronize view and scroll height math |
| `Ctrl+]` modal marker leak | `internal/tui/modal/tab_permissions.go:1116-1120`, `internal/tui/design_system.go:44` | `tab_permissions.go` calls `zone.Mark` on `[?: Ask Agent]` *before* `RenderSubheadingWithRight` calls `SanitizeText(right)`, stripping `\x1b` and leaking `[1063z` | Apply `zone.Mark` *after* sanitization/rendering in `tab_permissions.go` and add a zero-marker regression test across `modal` tabs |

---

## 3. Approaches Considered

### 3.1 Helper Model / Effort Selection
1. **Hardcoded or `aide`-configured model IDs per harness:** Breaks as model IDs churn and differ across profiles/gateways. **Rejected.**
2. **Host-config model scraping (`opencode.jsonc` `small_model` / `omp` `config.yml` `smol`) inside `readonly_spawner.go` + runtime circuit breaker:** Widens sandbox security surface (TOCTOU, argv sanitization, gateway-catalog verification, post-`FilterEnv` arg splicing) and adds speculative retry complexity when `omp` already supports `--thinking=minimal`/`low` via static CLI flag. **Rejected.**
3. **Unconditional CLI effort flags + shared `agy` ACP `-low` sibling handshake (Chosen):** Avoids hardcoded model-ID churn across profiles and gateways, keeps `readonly_spawner.go` and `internal/config` untouched, and downshifts `claude`, `codex`, `pi`, `omp`, and `agy` behind `agentquery.Session`'s harness-agnostic interface.

### 3.2 `aide config` Framing
1. **Keep `aide config` full-bleed on all routes:** Lacks the Launchpad card frame and bottom footer divider on `RouteProfileChat`. **Rejected.**
2. **Centered card for both chat-first and manual settings:** Constrains the multi-pane manual dashboard (32-col sidebar + tables/forms) inside 132×30. **Rejected.**
3. **Centered card for `RouteProfileChat`, full-screen for manual settings (Chosen):** Reuses one `internal/tui/card.go` primitive so `aide config` opens in the same card frame as Launchpad and `Shift+O` / `--manual` switches to the full-screen multi-pane layout.

### 3.3 Stacked `permchat` Pane Sizing & Section Headings
1. **Keep static 55%/45% split in stacked `permchat`:** Leaves a 6–7 line empty gap between the prompt and `Proposed Grants` (and below 1-item grants) at `80x24` and inside `Ctrl+]`. **Rejected.**
2. **Introduce a new `RenderRuleHeading` primitive for `permchat`:** Fragments the TUI design system (`internal/tui/design_system.go` already uses `RenderSubheadingWithRight` across 22 call sites, with `▸ ` as the active-row cursor). **Rejected.**
3. **Dynamic `grantsH` cap + shared `RenderSubheadingWithRight` + `h >= 14` spacer (Chosen):** Eliminates stacked voids while keeping `chatH + grantsH == bodyH` and preserving design-system consistency across all views.

---

## 4. Detailed Design

### 4.1 Model-ID-Free Helper Effort Downshift (`internal/agentquery`)

Callers (`convsearch`, `permchat`, `dashboard`, `modal`) continue to interact exclusively through `agentquery.Session` (`Ask`, `Warm`, `Live`, `Close`); transport differences (one-shot CLI vs. ACP) remain encapsulated inside `internal/agentquery`.

#### Per-Harness Contract (Applied Unconditionally)
| Harness | Transport | `RoleConversationRanker` (`?` search) | `RolePermissionAdvisor` (`aide config` / `Ctrl+]`) | Fallback / Safety Invariant |
|---|---|---|---|---|
| `claude` | One-shot CLI | `--effort low` | `--effort low` | Stable CLI enum; never overrides `--model`, preserving direct API, Bedrock, Vertex, and proxy gateways |
| `codex` | One-shot CLI | `-c model_reasoning_effort="low"` | `-c model_reasoning_effort="low"` | Documented `codex exec` `-c` override; preserves active model |
| `pi` | One-shot CLI | `--thinking minimal` | `--thinking low` | Valid `pi --thinking` enum (`off\|minimal\|low\|medium\|high\|xhigh\|max`) |
| `omp` | One-shot CLI | `--thinking=minimal` | `--thinking=low` | Valid `omp --thinking` enum; no host `config.yml` scraping required |
| `opencode` | One-shot CLI | *(harness default — no override)* | *(harness default — no override)* | No CLI effort flag exists on `opencode run`; avoids host-config scraping and gateway mismatch |
| `agy` | ACP (Agent Client Protocol, JSON-RPC over stdio) | `session/set_model` to live-verified `-low` sibling of `currentModelId` | `session/set_model` to live-verified `-low` sibling of `currentModelId` | Verified against `availableModels`; non-fatal on RPC error or missing `-low` sibling (continues on `currentModelId`) |

#### Empirically Verified `agy` ACP Wire Schema & Shared Handshake
Live probe of `agy acp` confirmed `session/new` (`id=2`) returns:
```json
{
  "sessionId": "<id>",
  "models": {
    "currentModelId": "gemini-4-neon-high",
    "availableModels": [
      {"modelId": "gemini-4-neon-high", "name": "Gemini Neon (High)"},
      {"modelId": "gemini-4-neon-xhigh", "name": "Gemini Neon (XHigh)"},
      {"modelId": "gemini-4-neon-low", "name": "Gemini Neon (Low)"}
    ]
  }
}
```
And switching models sends:
```json
{
  "jsonrpc": "2.0",
  "id": 3,
  "method": "session/set_model",
  "params": {"sessionId": "<id>", "modelId": "gemini-4-neon-low"}
}
```

Implementation invariants in `internal/agentquery`:
- Extract a single shared ACP handshake helper used by both `startPersistentACPWorker` (`worker.go`) and `runSingleTurnACP` (`adapters.go`) so the protocol state machine is never duplicated.
- Replace magic stage integers (`stage == 3` in `adapters.go:446, 500, 507`) with named states (`stageInit`, `stageNewSession`, `stageSetModel`, `stagePrompt`) and a dynamic `promptReqID` (`3` when no downshift is sent; `4` when `session/set_model` is sent with `id=3`). EOF-as-success in `runSingleTurnACP` applies strictly to `stagePrompt`, never `stageSetModel`.
- `selectACPLowModel(result json.RawMessage) (string, bool)`: if `currentModelId` ends with `-high`, `-xhigh`, or `-medium`, derive `<prefix>-low` and return `(candidate, true)` **only** if an entry with `modelId == candidate` exists in `availableModels`. Models without a `-low` sibling (e.g. `gemini-pro-orchestrator-neon`) return `("", false)` and skip `session/set_model`.
- Check for the `session/set_model` response ID **before** the fatal `msg.Error != nil` guard: if `session/set_model` returns a JSON-RPC error, record it in diagnostics and proceed to `stagePrompt` on `currentModelId`.

### 4.2 Shared Centered Card Primitive (`internal/tui/card.go`)

Extract Launchpad's card sizing and framing from `cmd/aide/resume.go` into `internal/tui/card.go`:

```go
const (
    CardLayoutCentered   = "centered"
    CardLayoutInline     = "inline"
    CardLayoutFullscreen = "fullscreen"
)

// CardInnerSize returns the inner content dimensions (innerW, innerH) inside
// theme.ModalBox (which adds border + Padding(0, 1)) for layout and terminal size:
//   - fullscreen: (max(termW, 0), max(termH, 0))
//   - inline:     innerW = min(max(termW-4, 40), 132), innerH = min(max(termH-4, 12), 22),
//                 clamped to termW-4 and termH-2 when termW/termH > 0
//   - centered:   innerW = min(max(termW-6, 40), 132), innerH = min(max(termH-4, 14), 30),
//                 clamped to termW-4 and termH-2 when termW/termH > 0
func CardInnerSize(layout string, termW, termH int) (innerW, innerH int)

// RenderCardFrame wraps inner content in theme.ModalBox and centers it via
// lipgloss.Place when layout is centered, renders bordered inline when inline,
// or returns inner unchanged when fullscreen.
func RenderCardFrame(theme Theme, layout, inner string, termW, termH int) string
```

- **`cmd/aide/resume.go`**: delegates `launchpadInnerSize` and `View()` card wrapping to `tui.CardInnerSize` and `tui.RenderCardFrame`, setting `v.AltScreen = layout != tui.CardLayoutInline` directly.
- **`internal/tui/dashboard/dashboard.go`**:
  - `effectiveChatLayout()` reads `m.state.draftConfig().Preferences.EffectiveLaunchpadLayout()` dynamically (so live changes in System Health take effect immediately). Because `dashboard` always runs in `AltScreen`, `inline` maps to `centered` on `RouteProfileChat`, while `fullscreen` stays full-bleed.
  - `chatCanvasDims()` computes `cardW, cardH := tui.CardInnerSize(m.effectiveChatLayout(), maxW, maxH)` and subtracts `len(renderChatHeader(cardW, cardH))`, `len(bannerLines(cardW))`, `1` (bottom `───` rule), and `1` (statusBar) to yield exact `contentW, contentH` for `permchat`.
  - `activateRoute()` runs `m.propagateSize()` **after** `m.ensurePermChat()` (so first-time activation and route/layout switches immediately size `permchat` and active canvas models without waiting for a resize event).
  - `renderChatShell(maxW, maxH)` renders header, banners, `permchat` body (removing the stray `" "` left-indent at `dashboard.go:1935-1938` since `ModalBox` provides `Padding(0, 1)`), bottom `───` rule, and `statusBar` strictly at `cardW`, pads/clamps assembled lines to exact `cardH` (keeping the footer bottom-pinned and preventing banner overflow at `40x12`), then wraps via `tui.RenderCardFrame`.
  - `zone.Scan(out)` continues to run at `dashboard.go:2213` *after* `renderChatShell`, keeping `bubblezone` click/scroll hit-testing cell-accurate inside the centered card; floating modals continue to composite over full `maxW × maxH`.

### 4.3 Unified Vertical Spacing & `Ctrl+]` Modal Fix

Standardize Launchpad (`convsearch`), `aide config` (`dashboard` + `permchat`), and `Ctrl+]` (`modal`) onto one vertical cadence (collapsing the 1-line top spacer when inner height `h < 14` so `40x12` never clips, while `80x24` and embedded `Ctrl+]` inner heights `14–16` keep the spacer):

```text
╭──────────────────────────────────────────────────────────────────────────────╮
│ [AIDE logo + Title]                               [Shift+O: Manual Settings] │
│ [Subtitle / Profile / Path]                                                  │
│ ──────────────────────────────────────────────────────────────────────────── │
│ [Context bar: Assistant/Posture (Launchpad) OR Scope/Profile (Config)]       │
│ [Omnibox / Filter & Ask bar (Launchpad only)]                                │
│                                                    ← 1 blank line (h >= 14)  │
│ [Primary body / Split pane: Conversation | Grants OR Pinned + Feed/Ask]      │
│   ▎ Section Heading ─────────────────────────────────────────── [scroll/cnt] │
│   [Body lines / Ask progress / Chat turns]                                   │
│                                                  ← 1 blank line (chatH >= 6) │
│ [Pinned prompt input (permchat)]                                             │
│ ──────────────────────────────────────────────────────────────────────────── │
│ [Bottom-pinned key hints]                                       [right meta] │
╰──────────────────────────────────────────────────────────────────────────────╯
```

Defect-to-fix specification:
1. **Unified top-chrome spacer (`h >= 14`):**
   - Lower `convsearch/render.go:505` from `if h >= 18` to `if h >= 14` so both standalone Launchpad and embedded `Ctrl+] → 2 Switch` get 1 blank line above `+ Start new conversation`, keeping `buildFeedGeom` dependent solely on fields already keyed in `feedGeomKey`.
   - In `permchat/model.go`, emit 1 blank line at the end of `renderTopChrome` when `h >= 14`, using the same chrome calculation in both `View()` and `chatPaneDims()` so `bodyH` stays synchronized.
2. **Stacked `permchat` pane sizing & empty-state prompt placement (`60 <= w < 96`):**
   - Replace the static 55%/45% split with dynamic `grantsH` sizing: allocate only what `Proposed Grants` needs (header + visible grants + 1 spacer, minimum 3, capped at 45% of `bodyH`), enforcing the invariant `chatH + grantsH == bodyH` (clamping `grantsH <= max(bodyH-3, 1)` when banners/drawers shrink `bodyH` to 4–5 lines).
   - Pin the `? ` prompt input consistently at the bottom of `chatH` with a 1-line gap above it when `chatH >= 6` (0 gap when `chatH < 6`), and share one transcript-height calculation between `View()`, `chatPaneDims()`, and `renderChatPane()` so `clampChatScroll()` and mouse/PgUp/PgDn scrolling stay synchronized.
3. **Reuse `tui.RenderSubheadingWithRight` as-is:**
   - Keep `tui.RenderSubheadingWithRight` (`▎ Title ─── right`) in `permchat` and `modal` to match all 22 existing call sites in `internal/tui/design_system.go` (preserving `▸ ` as the active-row cursor).
4. **Fix `[1063z` `bubblezone` marker leak in `Ctrl+] → 3 Tools`:**
   - In `internal/tui/modal/tab_permissions.go:1116-1120`, pass the plain `[?: Ask Agent]` badge to `renderSubheadingBar` / `tui.RenderSubheadingWithRight` and apply `zone.Mark` **after** `SanitizeText` has run (wrapping the rendered right badge outside `SanitizeText`) so `\x1b` is preserved until `modal.go:1568` runs `zone.Scan(out)`.

---

## 5. Risks & Limits

- **Upstream CLI flag drift:** Future releases of `claude`, `codex`, `pi`, or `omp` could rename or deprecate `--effort`, `-c model_reasoning_effort`, or `--thinking`. *Mitigation:* All four flags are empirically verified against the installed binaries (`--help` on `42a4f78`) and match the same maintenance surface as the 5–11 other CLI flags already hardcoded in `BuildCLIArgs`. If an upstream flag changes, updating the single line in `BuildCLIArgs` fixes all callers.
- **Reasoning-quality trade-off on `RolePermissionAdvisor`:** Running `RolePermissionAdvisor` at `low` effort reduces latency and token usage, at the risk of slightly less thorough analysis on complex multi-file permission requests. *Mitigation:* `RolePermissionAdvisor` uses `low` (not `minimal` or `off`) and still validates every proposed grant deterministically through `session.ValidateProposal` before the user confirms anything.
- **ACP model-naming convention changes (`agy`):** If `agy` stops using `-high`/`-xhigh`/`-medium`/`-low` model ID suffixes, `selectACPLowModel` simply finds no matching `-low` entry in `availableModels` and falls back to `currentModelId` with zero breakage.
- **Compact terminal heights (`h < 14`, e.g., `40x12`):** Top-chrome and prompt spacer lines collapse at `h < 14` / `chatH < 6`, and `renderChatShell` clamps assembled lines to `cardH` so `ModalBox` never overflows the terminal.

---

## 6. Verification & Testing Plan

- **Unit tests (`internal/agentquery`):**
  - `BuildCLIArgs` tests for `claude`, `codex`, `pi`, `omp`, `opencode`, `agy` across both `RoleConversationRanker` and `RolePermissionAdvisor`.
  - Shared ACP handshake tests covering `startPersistentACPWorker` and `runSingleTurnACP`: verified `session/new` `result.models` (`availableModels[].modelId`) → `session/set_model` (`id=3`, prompt `id=4`), no-op when no `-low` sibling exists (`prompt` stays `id=3`), non-fatal continuation on `session/set_model` RPC error, and EOF during `stageSetModel` returning an error (not empty success).
- **TUI tests (`internal/tui`, `internal/tui/dashboard`, `internal/tui/permchat`, `internal/tui/convsearch`, `internal/tui/modal`):**
  - `internal/tui/card_test.go`: `CardInnerSize` and `RenderCardFrame` at `40x12`, `80x24`, `120x36` across `centered`, `inline`, `fullscreen`.
  - `dashboard` 3-width visual invariant tests (`40x12`, `80x24`, `120x36`) for `RouteProfileChat`: rounded border in `centered`, full-bleed in `fullscreen`, full-screen restored on `Shift+O` manual settings, live `launchpad_layout` change propagated via `activateRoute()` after `ensurePermChat()`, bottom `───` divider present, exact `cardH` clamping with banners at `40x12`, and `bubblezone` click hit on `[Shift+O: Manual Settings]`.
  - `permchat` & `convsearch` 3-width spacing & scroll-sync tests verifying 1 blank line when `h >= 14` and 0 when `h < 14`, `chatH + grantsH == bodyH` across small `bodyH` (4–5 lines), `chatPaneDims()` == `renderChatPane()` transcript height, and zero overflow at `40x12`.
  - `modal` regression test across all `Ctrl+]` tabs (`1 Ask`, `2 Switch`, `3 Tools`, etc.) asserting zero raw `\x1b[\d+z` or `[\d+z` `bubblezone` markers in rendered output while click zone hit-testing still works on `[?: Ask Agent]`.
- **Docs sync (`AGENTS.md` compliance):**
  - Update `docs/tui-design-system.md` (shared `tui.CardInnerSize`/`tui.RenderCardFrame` + unified `h >= 14` chat vertical rhythm) and `DESIGN.md` (note on model-ID-free helper effort downshift).
- **Full gates:** `make test/unit-only && make lint`.
