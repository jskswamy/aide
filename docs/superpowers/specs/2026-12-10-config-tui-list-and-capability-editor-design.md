# Config TUI List Management & Capability Drill-Down Editor Design

**Date:** 2026-12-10  
**Scope:** `internal/tui/`, `internal/tui/dashboard/`, `docs/tui-design-system.md`, `docs/capabilities.md`

---

## 1. Intent & Why

Managing capabilities (`Tools & Integrations`) and sandbox rule lists (`Access & Isolation`, `Always Blocked`, `Isolation Presets`) in `aide config` currently suffers from cramped containers and high-friction editing:

1. **Capabilities lacked an item-by-item list editor:** Creating (`c`) or editing (`e`) a capability forced users into a `76×20` / `78×23` floating popup where multiple folders and environment variables had to be typed as raw comma-separated strings (`~/.a, ~/.b`). There was no filesystem path autocomplete, no disk-existence check to catch typos (e.g. `~/.interanl-cli`), and no way to easily inspect, add, toggle, edit, or delete individual entries on an existing capability.
2. **Rule lists hid behind popups on every add/edit:** On `Access & Isolation`, `Always Blocked`, and `Isolation Presets`, pressing `+ Allow`, `+ Block`, or `Edit` opened a `76×20` modal *over* the list, obscuring existing rules, requiring repeated open/close cycles to add several paths, and offering no persistent disk-existence feedback (`[✓ exists]` vs. `[! not found]`) or 1-key `u:undo` after removing an item.

The user wants an overhauled, spacious UX that makes it effortless to **view large lists, add items with live path/env autocomplete and typo-catching existence checks, edit or toggle existing items in place, and remove items with clear feedback**.

---

## 2. Goals, Non-Goals & Anti-Goals

### Goals
- **G1 — Full-Canvas Capability Drill-Down Editor (`Tools & Integrations`):** Replace `modalNewTool` with a two-level drill-down flow inside `Tools & Integrations`. Screen 1 shows the full ~51-tool catalog; pressing `c` (`+ New Custom`) or `e` (`Edit / Customize`) transitions the right canvas into a dedicated full-width, full-height Capability Editor view; pressing `Esc` returns to Screen 1 with the cursor preserved on that capability.
- **G2 — Shared Inline Rapid-Add / Edit Composer Drawer:** Replace floating rule-input popups (`modalRuleInput` / `modalNewTool`) across **Capability Editor**, **`Access & Isolation`** (`Folders` & `Environment`), **`Always Blocked`**, and **`Isolation Presets`** (`Folders` & `Environment`) with an inline composer rendered directly above the list so existing rules stay visible while adding or editing.
- **G3 — Live Path & Env Autocomplete + Non-Blocking Typo Detection:**
  - Folder inputs use `tui.DirInput` + `PathSegmentSource` for segment-by-segment `Tab` completion, `↑`/`↓` suggestions, control-plane (`aide-control`) / `never_allow` validation, and live status badges.
  - Every folder row in the list and in the inline composer displays disk-existence feedback: `[✓ exists]` when the expanded target (or glob base directory before `*`/`**`) exists on disk, or amber `[! not found]` when missing so typos stand out immediately.
  - Env var inputs use `HostEnvKeySource` (key names only) and list rows show `[✓ set]` when an exact key exists in the current host environment (or `[pattern]` for `PREFIX_*` wildcards).
- **G4 — Rapid-Fire Adding, 1-Key Row Mutation & Undo (`u`):**
  - In **Add mode**, pressing `Enter` on a valid non-empty entry commits it immediately, shows an inline confirmation banner (`✓ Added ~/.internal-cli/certs (Read-Only · exists)`), and **keeps the composer open & cleared** so the user can add multiple entries in rapid succession. Pressing `Esc` (or `Enter` on an empty input) closes the composer back to the list.
  - In **Edit mode** (`e` on a selected editable row), the inline composer pre-fills that row's value and permission mode; `Enter` replaces the row in place and closes the composer (`Esc` cancels).
  - On list rows: `Space` flips folder permission in place, `d` / `Backspace` / `Delete` removes an editable row in 1 keypress, and `u` undoes the most recent list/capability mutation in that view (`[Undo (u)]`).

### Non-Goals
- Changing YAML configuration schemas (`config.yaml`, `sandbox.yaml`, `profiles/*.yaml`) or runtime sandbox/capability resolution (`capability.MergedRegistry`).
- Turning the mid-session `aide session` Quick Menu (`internal/tui/modal/`) into a capability-authoring workbench (mid-session modal remains a fast toggle/grant overlay).

### Anti-Goals
- **Never hard-block non-existent paths:** Tools frequently create cache or state directories on first launch (`~/.cache/tool`, `~/.local/state/tool`). Missing paths must be allowed with an amber `[! not found]` warning badge rather than rejected as validation errors.
- **Never read, store, or display environment variable values:** Presence checks (`[✓ set]`) must inspect sanitized key names only (`extractSanitizedEnvKeys`), never retaining values.
- **Never violate `docs/tui-design-system.md`:** Zero solid ANSI background fills (`48;5;4`, `48;5;0`), zero nested rounded boxes (`│ ╭─`), at most one active `▸ ` cursor across Sidebar + Canvas, `NO_COLOR=1` parity, and clean layout across `80×24`, `120×34`, and `180×45`.

---

## 3. Approaches Considered

1. **Approach A — Full-Canvas Drill-Down Editor + Shared Inline Rapid-Add Bar (Chosen):**
   - Pressing `c` or `e` in `Tools & Integrations` transitions the right canvas into a dedicated full-width Capability Editor (`Esc` returns to the catalog), and an inline add/edit composer with live autocomplete sits directly above the full-width rule list. The same inline composer + existence badges + `u:undo` pattern powers `Access & Isolation`, `Always Blocked`, and `Isolation Presets`.
   - *Why chosen:* Gives 100% of the canvas width and height to large lists and deep paths, avoids popups covering the list being edited, supports rapid-fire `Enter` adding, and unifies list editing across all routes.
2. **Approach B — 90%-Viewport Split Workbench Modal:**
   - Enlarges modals from `76×20` to ~90% of the terminal with the rule list on the left and an always-open directory browser on the right.
   - *Why rejected:* Splitting horizontally halves available column width for long paths (~55 cols per side on 120-col terminals) and still collapses to a stacked layout at `80×24`.
3. **Approach C — Auto-Collapse Main Navigation Sidebar on Edit:**
   - Hides the `Navigation` sidebar while editing a capability so a narrow `Tools` rail stays on the left and the editor takes ~75% width.
   - *Why rejected:* Shifts outer shell chrome unexpectedly and only helps `Tools & Integrations`, leaving `Access & Isolation` and `Always Blocked` unchanged.

---

## 4. Detailed UX & Technical Design

### 4.1 Path & Env Status Inspection (`pathExistenceBadge` & `envKeyPresenceBadge`)

- **Path existence (`pathExistenceBadge(rawPath, homeDir, cwd string) (label string, missing bool)`):**
  - Expand `~` (`homepath.Expand`) and relative paths against `cwd`.
  - If `rawPath` contains template variables (`{{`), return `"[template]", false` without statting disk.
  - If `rawPath` ends with `/**` (`seatbelt.SplitSubtreePath`) or contains wildcard `*`/`?`, strip from the first wildcard segment back to its parent directory:
    - If that base directory exists (`os.Stat`), return `"✓ base exists", false`.
    - Otherwise return `"! not found", true`.
  - For literal paths: `info, err := os.Stat(expanded)`:
    - If `err == nil && info.IsDir()`: return `"✓ exists"`, `false`.
    - If `err == nil`: return `"✓ file"`, `false`.
    - Otherwise: return `"! not found"`, `true`.
  - Badge styling in `tui.BadgeStyle`: badges containing `"! not found"` render in `Theme.StatusWarn` (amber); badges containing `"✓ exists"` / `"✓ file"` / `"✓ base exists"` / `"✓ set"` without higher-severity tokens (`BLOCKED`, `READ-ONLY`, `READ & WRITE`, `High Access`) render in `Theme.StatusOK` (or combine cleanly as `"[READ-ONLY · ! not found]"` / `"[READ-ONLY · ✓ exists]"`).
  - *Builder decision on badge severity when combined:* Because `tui.BadgeStyle` uses severity precedence (`StatusErr` for `BLOCKED`, `StatusWarn` for `READ-ONLY` / `READ & WRITE` / `! not found`, `StatusOK` for `ALLOWED`), render row badges as `<PERMISSION> · <STATUS>` (e.g. `[READ-ONLY · ✓ exists]`, `[READ-ONLY · ! not found]`, `[BLOCKED · ✓ exists]`). When `! not found` is present on an `ALLOWED` or `READ-ONLY` / `READ & WRITE` row, prepend `! ` inside the status segment (`[READ-ONLY · ! not found]`) so users can spot typos even in `NO_COLOR=1`.
- **Env key presence (`envKeyPresenceBadge(pattern string, hostKeys map[string]bool) string`):**
  - Built from `extractSanitizedEnvKeys(nil)` (key names only).
  - If `strings.HasSuffix(pattern, "*")`: count matching host keys; return `"pattern · N set"` if `N > 0`, else `"pattern"`.
  - Exact key: return `"✓ set"` if `hostKeys[pattern]`, else `"unset in shell"`.

### 4.2 Shared Inline Rule Composer (`inlineRuleComposer`)

A value-semantic helper struct in `internal/tui/dashboard/` embedded by the Capability Editor, `Access & Isolation`, `Always Blocked`, and `Isolation Presets`:

- **Modes & State:**
  - `active bool`
  - `isEdit bool` (false = rapid-add mode; true = single-row edit mode)
  - `domain ruleDomain` (`ruleDomainFolder` or `ruleDomainEnv`)
  - `folderPerm folderRulePerm` (`permReadOnly`, `permReadWrite`, `permBlocked`) — constrained to the allowed modes of the host view (e.g. `Always Blocked` allows `permBlocked` only; `Access`/`Presets`/`Capability` Folders allow all 3 via `Ctrl+T` / `F2`, or `a` opens `permReadOnly` and `x` opens `permBlocked` directly!).
  - `envPolarity RulePolarity` (`PolarityAllow` or `PolarityBlock`; locked to `PolarityAllow` in Capability Editor and `PolarityBlock` in `Always Blocked`; toggleable via `Ctrl+T` / `F2` in `Access` & `Presets`).
  - `input tui.DirInput` (`HideHints = true`, wired to `PathSegmentSource` or `HostEnvKeySource` via the existing control-plane, `never_allow`, `never_allow_env`, and `scrub_env` validators).
- **Keyboard Flow While Composer Is Active (`IsCapturingInput() == true`):**
  - `Tab`: autocompletes current suggestion segment (`DirInput`).
  - `↑` / `↓`: navigates suggestion dropdown (`DirInput`).
  - `Ctrl+T` / `F2` (and clickable mode pills `[Read-Only]  Read & Write  Blocked`): cycles permission/polarity and re-runs `PathSegmentSource` / `HostEnvKeySource` classification immediately.
  - `Enter`:
    - If `strings.TrimSpace(input.Value()) == ""` and `!isEdit`: closes composer cleanly (`active = false`) — pressing `Enter` on a blank rapid-add line means "done adding".
    - Otherwise validates via `input.Validate`:
      - On error: shows inline `input` error without closing.
      - On success in **Add mode (`!isEdit`)**: snapshots undo state, commits rule to `dashboardState`, sets view feedback banner (e.g. `Added ~/.internal-cli (Read-Only · ✓ exists)` or warning banner `Added ~/.interanl-cli (Read-Only · ! path not found on disk — press u to undo if mistyped)`), clears `input` back to `""` (`interacted = false`), and **stays open** for the next entry.
      - On success in **Edit mode (`isEdit`)**: snapshots undo state, replaces the original rule in place, sets feedback banner (`Updated rule -> ...`), and closes composer (`active = false`).
  - `Esc`:
    - First `Esc` when `DirInput` has active user-interacted suggestions dismisses suggestions (existing `DirInput` contract); when `!interacted` or suggestions already hidden, closes composer (`active = false`).
- **Compact Visual Footprint:**
  - Renders inline between the section pill bar and the list subheading (`▎ + Add Folder ─── Mode: [Read-Only] · Read & Write · Blocked (Ctrl+T)` + `DirInput` prompt & up to 4–5 suggestion rows on tall viewports, capped dynamically to `max(visH/2, 3)` at `80×24` so at least 3–4 rows of the existing list remain visible below!).

### 4.3 Single-Step Undo (`stageUndoSnapshot`)

- On `dashboardState` (or per-route `undoSnap`): before any rule add, edit, permission toggle, or delete (and before capability edit mutations), capture a lightweight snapshot (`*config.Config` clone of `stage.Draft()` + description string such as `"Removed ~/.old-path"`).
- Pressing `u` when no text input/filter is capturing restores that snapshot via `mutateStage` (`*draft = *snap.cfg.Clone()`), clears `undoSnap`, re-syncs views, and displays `Undid: <description>`.
- Switching routes (`activateRoute`) or profiles (`switchActiveProfile`) clears `undoSnap` so `u` never reverts an action from a different screen.

### 4.4 Full-Canvas Capability Drill-Down Editor (`Tools & Integrations`)

Inside `toolsModel` (`internal/tui/dashboard/view_tools.go` + `tool_editor.go`):

1. **Two States on `toolsModel`:**
   - **Catalog Mode (`!m.editor.active` — Screen 1):**
     - Existing unified catalog (`All`, `Enabled`, `Cloud`, `Dev`, `System`, `Custom`), `/` search with cross-category match hints, `Space` toggle on active profile, `D` confirm-and-detach delete for custom tools, `R` reset overrides on customized built-ins.
     - Pressing `c` / `n` / `+` (or Command Palette `New Custom Tool Integration`) enters **Editor Mode** in *New Custom Tool* state.
     - Pressing `e` (or clicking `[Edit (e)]` / `[Customize (e)]`) on any capability enters **Editor Mode** for that capability (`isBuiltin = true` for built-ins, `isBuiltin = false` for custom or orphaned profile capabilities).
   - **Editor Mode (`m.editor.active` — Screen 2, 100% of active canvas):**
     - **Header Bar:**
       - Title: `Tools & Integrations › New Custom Tool`, `Tools & Integrations › Edit Tool: <name>`, or `Tools & Integrations › Customize Built-In: <name>`, right-aligned `[← Back to Tools (Esc)]` clickable badge.
     - **Compact Metadata Summary / Inline Metadata Editor (`m`):**
       - When viewing an existing/created tool (`!metaEditing`):
         - Custom tool: `Name: <name>  ·  <description>  ·  [x] Enabled on <activeProfile> (Space:toggle on profile  m:edit name/desc)` (wrapped cleanly at narrow widths).
         - Built-in tool: `Name: <name> (Built-in)  ·  <description>  ·  [x] Enabled on <activeProfile>  [m:edit description] [R:reset overrides]`.
       - When `metaEditing == true` (automatically active first when pressing `c` for a brand-new custom tool until `Name` is confirmed, or toggled anytime via `m`):
         - Inline `KeyValueInput` (`HideHints = true`):
           - Custom tool: `FocusPair("Name: ", "e.g. internal-cli", "Description: ", "e.g. Company CLI & TLS certs")` (plus `[x] Enable on <activeProfile>` toggleable via `Ctrl+T`). Submitting (`Enter` on Description, or `Enter` on Name when renaming/already filled) validates the name, creates or renames `draft.Capabilities[name]` (updating all `draft.Contexts[*].Capabilities` and `Extends`/`Combines` references on rename), exits `metaEditing`, and when creating a brand-new tool **automatically opens the `+ Add Folder` inline composer** so the user can start typing/autocompleting paths immediately!
           - Built-in tool (`m`): `FocusSingle("Description Override: ", base.Description)` — updates `draft.Capabilities[name].Description` (empty string reverts to built-in description).
     - **Editor Section Tabs (`[` / `]` or click):**
       1. **`[Folders (N)]`** — Lists all folder rules:
          - For built-ins: built-in `Readable`, `Writable`, and `Deny` paths appear first with `[READ-ONLY · built-in · ✓ exists]` / `[READ & WRITE · built-in · ✓ exists]` (`Locked: true`). Pressing `d` or `Space` on a `[built-in]` row shows an informative hint: `"Built-in default grant cannot be removed directly — press x to block a sub-path"`.
          - Custom / override paths (`def.Readable`, `def.Writable`, `def.Deny`): selectable & editable rows with `[READ-ONLY · <exists>]`, `[READ & WRITE · <exists>]`, `[BLOCKED · <exists>]`.
          - Actions: `a` (`+ Allow Folder`, opens inline composer in `Read-Only`), `w`? **Note:** `w` is global `Review & Save` in `dashboard.go`! So use `a` (`+ Allow Folder`, with `Ctrl+T`/`F2` toggling `Read-Only` ↔ `Read & Write` ↔ `Blocked`, or `A` opening directly in `Read & Write`!), `x` (`+ Block Folder`), `e` (edit selected row in inline composer), `Space` (cycle selected row `READ-ONLY` ↔ `READ & WRITE` ↔ `BLOCKED`), `d` (remove row), `u` (undo), `/` (filter list).
       2. **`Env Vars (N)`** — Lists all allowed environment variables (`EnvAllow`):
          - Built-in `EnvAllow` rows (`[ALLOWED · built-in · <set/unset>]`, `Locked: true`) + user `def.EnvAllow` rows (`[ALLOWED · <set/pattern/unset>]`).
          - Actions: `a` / `+` (`+ Allow Env Var`, opens inline composer with `HostEnvKeySource` key-only autocomplete), `e` (edit row), `d` (remove row), `u` (undo), `/` (filter list).
       3. **`Advanced`** — `PropertySheet` (in-place row editing!) for:
          - `Enabled on <activeProfile>`: `[x]` / `[ ]` toggle (`RowToggle`) so the user can toggle profile activation without leaving the editor.
          - `Extends` (custom tools only): `RowCycle` / `RowText` validated against non-retired capabilities and cycle-checked via `capability.ResolveOne` (mutually exclusive with `Combines`).
          - `Combines` (custom tools only): `RowText` comma-separated capability names validated against registry + `capability.ResolveOne`.
          - `SSH Ports` (shown on `ssh` or if `len(def.Ports) > 0`): `RowText` validated via `parsePortsCSV` (`1..65535`).
          - Action rows at bottom: `[Reset Built-In Overrides (R)]` (when `isBuiltin && hasUserDef`) or `[Delete Custom Tool (D)]` (when `!isBuiltin && hasUserDef`, triggering `modalDeleteToolConfirm` if used by profiles).
     - **`Esc` Unwind Stack inside `Tools & Integrations`:**
       1. Active inline suggestion dropdown (`DirInput` interacted) → dismisses dropdown.
       2. Active inline rule composer / `metaEditing` / `Advanced` `PropertySheet` inline edit → cancels active input (if `origName == ""` on an uncommitted brand-new custom tool, exits Editor Mode back to Catalog Mode cleanly!).
       3. Active `/` list filter → clears filter.
       4. Editor Mode (`m.editor.active`) → exits Editor Mode back to Catalog Mode (Screen 1) with cursor on `m.editor.toolName`!
       5. Catalog Mode (`FocusCanvas`) → unwinds to `FocusSidebar` (existing SPA contract).
     - **Clean Built-In Overlay Pruning:** Whenever a mutation on a built-in capability leaves `isEmptyCapabilityOverlay(def) == true`, delete `draft.Capabilities[name]` automatically so `sandbox.yaml` never accumulates empty override stubs.

### 4.5 Adopting Shared Inline Composer, Existence Badges & Undo on Existing Rule Views

1. **`Access & Isolation` (`view_access.go`) — `Folders` & `Environment` sub-tabs:**
   - Replace `m.state.requestModal(openRuleModalMsg{...})` on `a`, `x`, and `e` with `m.panel.composer` (the shared `inlineRuleComposer` rendered right above `▎ Folder Rules` / `▎ Environment Variable Rules`).
   - Add `[✓ exists]` / `[! not found]` status segment to editable folder badges (e.g. `[READ-ONLY · ✓ exists]`, `[READ & WRITE · ! not found]`), and `[✓ set]` / `[pattern]` to editable `EnvAllow` badges.
   - Support `A` (`+ Allow Writable Folder` shortcut opening composer pre-set to `Read & Write`), `a` (`+ Allow Read-Only`), `x` (`+ Block`), `e` (inline edit), `Space` (`RO ↔ RW`), `d` (1-key remove), and `u` (undo).
2. **`Isolation Presets` (`view_shared.go`) — Right Policy Panel (`Folders` & `Environment`):**
   - Because `presetsModel` reuses `policyPanel` from `view_access.go`, embedding `inlineRuleComposer` inside `policyPanel` upgrades `Isolation Presets` automatically with inline rapid-add, path/env autocomplete, existence badges, `e` inline edit, `Space` toggle, `d` remove, and `u` undo!
3. **`Always Blocked` (`view_shared.go`):**
   - Embed `inlineRuleComposer` right above `▎ Global Always-Blocked Rules`: `a` opens inline `+ Block Folder` (with `PathSegmentSource` + existence badge), `v` opens inline `+ Block Variable` (with `HostEnvKeySource`), `e` edits the selected rule inline, `d` removes in 1 key, and `u` undoes!
   - Append disk-existence status to folder badges (`[Folder · blocked · ✓ exists]` / `[Folder · blocked · ! not found]`).
4. **Responsive Modal Cap (`tui.ModalFrameDims` in `internal/tui/design_system.go`):**
   - For remaining pickers (`Command Palette`, `Switch Profile`, `Add AI Provider`, `Review & Save`), widen `ModalFrameDims` gently on desktop terminals (`boxW = min(termW-4, max(76, min(termW*3/4, 104)))`, `boxH = min(termH-2, max(20, min(termH*3/4, 32)))`) while `renderFitModalBox` still shrinks small confirmations/inputs tightly to their content height (zero dead blank rows!).

---

## 5. What Is Left to the Builder

- Exact struct/file split between `view_tools.go`, `tool_editor.go`, and `rule_composer.go` inside `internal/tui/dashboard/`.
- Caching or lightweight memoization of `os.Stat` calls per `SyncFromState` pass (rather than calling `os.Stat` on every `View()` repaint) so scrolling 100+ items never touches disk on render frames.
- Updating existing `dashboard` unit/integration tests that drove the old `modalNewTool` / `modalRuleInput` keystroke sequences to drive the new full-canvas Capability Editor and inline rule composer, plus adding 3-width (`80×24`, `120×34`, `180×45`, `NO_COLOR=1`) visual invariant coverage for Editor Mode and inline rapid-add.
