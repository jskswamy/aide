# aide TUI Design System

Every TUI view in `aide` (`internal/tui/dashboard`, `internal/tui/modal`, `internal/tui/statusview`, `internal/tui/doctorview`, `internal/tui/launchhud`, `internal/tui/usageview`, `internal/tui/yubikey`) MUST use these shared primitives and visual rules so screens stay consistent across `40×12`, `80×24`, `120×34`, and `180×45`.

## 1. Color & Surface Palette (Zero Loud Backgrounds)

- **No solid colored background fills** (`48;5;4`, `48;5;0`, or `Reverse(true)` blocks on headings, tabs, or pills). Rely on terminal-adaptive ANSI foregrounds, bold weight, and hairline rules.
- **Semantic tokens** ([theme.go](../internal/tui/theme.go)):
  - Primary heading: `Theme.HeadingBar` (bold bright blue `ANSIColor(12)`)
  - Section subheading: `Theme.SubheadingBar` (bold cyan `ANSIColor(6)`)
  - Borders & muted chrome: `Theme.Muted` (`ANSIColor(8)`, never double-dimmed with `Faint`)
  - Focus border: `Theme.PanelFocused` (cyan `ANSIColor(6)` rounded border; thick border in `NO_COLOR`)
  - Status badges: `StatusOK` (green), `StatusWarn` (yellow), `StatusErr` (red), `StatusInfo` (cyan)
- **`NO_COLOR=1` parity:** Every view must render zero SGR color codes when `NO_COLOR` is non-empty, using bold and structural hairlines alone.

## 2. Page Hierarchy & Layout Grammar

Render every view in this fixed top-to-bottom order:

1. **Heading:** `tui.RenderHeading(theme, title, width)` - bold title + full-width muted `───` hairline.
2. **Section Switcher (if tabbed):** `tui.RenderSectionPills(...)` *above* the active subsection header, wrapping the active pill in structural `[Active]` brackets in both color and `NO_COLOR` modes.
3. **Subheading:** `tui.RenderSubheading(theme, title, width)` - `▎ Title ───` (left accent bar + trailing muted hairline).
4. **Body:** Scrollable content using shared primitives (`PropertySheet`, wrapped lists, `DiffView`), with a responsive breathing row separating dense headers from the scrollable body on standard/tall terminals (`height >= 26`).
5. **Bottom-Pinned Footer:** Key hints anchored to the bottom row of the pane (never floating mid-canvas on tall screens), with the scroll badge (`↓ 1-12/28`, `↑↓ 5-18/28`) right-aligned on the last footer line via `tui.AttachScrollBadge`.

## 3. Structural Rules

- **No nested rounded boxes:** Inside an outer canvas or modal frame, split panes MUST use `tui.RenderSplitPane` (a single vertical `│` divider with equalized panel heights) - never a rounded `Panel`/`RenderTitledBox` inside another rounded box.
- **Single active cursor:** Standardize on `tui.CursorGlyph` (`"▸ "`). Only one `▸ ` cursor may be visible across the entire active screen (including Sidebar vs. Canvas focus in `aide config`, or multi-region views such as settings + rules); set `HideCursor = true` on inactive widgets/panes.
- **Aligned badge & property columns:** Lists with trailing badges (`[High Access · Cloud]`, `[READ-ONLY]`, `[Git Repo]`) MUST compute a shared column width (`tui.ComputeBadgePadWidth`), and `PropertySheet` rows align labels and values in two clean columns with inline `RowText`/`RowPath`/`RowSecret` editors rendered **in-place at the edited row**.
- **Zero `j`/`k` layout jitter:** Detail panes and contextual banners below/above a list MUST reserve a stable height so moving the cursor does not jump section dividers or scroll ranges up and down.
- **Keyboard discoverability:** Every clickable action button MUST display its shortcut inline (`[Tools (i)]`, `[+ New Preset (n)]`, `[Edit (e)]`), and every persistence scope selector MUST show `(s)` and the available choices inline (`Scope (s): [this session only] · .aide.yaml · profile`).
- **Path-aware wrapping:** Never break paths or flags mid-word; use `tui.WrapPathOrText` (breaks on whitespace and `/`) for prose/paths/diffs, `tui.MiddleEllipsizePath` when a path must fit a single fixed line, and `tui.WrapPreservingIndent` for YAML/code previews.
- **Prompt-aware inputs & single modal footer:** Size `bubbles/v2/textinput` widgets via `tui.FitTextInputWidth` (accounting for prompt width and cursor cell) so inputs and placeholders never emit spurious trailing `...`. Set `HideHints = true` on `KeyValueInput` and `DirInput` when hosted inside a modal or inline composer that renders its own footer hints.
- **Inline rapid-add composer & non-blocking existence badges:** Folder and environment-variable rule editors (`Access & Isolation`, `Always Blocked`, `Isolation Presets`, and `Tools & Integrations`) embed the shared inline `inlineRuleComposer` drawer right above the rule list instead of blocking list context with a popup modal. `Enter` commits and stays open for back-to-back additions (`Ctrl+T` / `F2` cycles permission/polarity), blank `Enter` or `Esc` closes (using a two-step `Esc` when suggestions were interacted with `↑`/`↓`/`Tab`), and `maxSuggestRows` bounds suggestion rows dynamically so the existing rule list and bottom footer stay visible at `80×24`. Editable rows memoize disk/environment status badges (`[✓ exists]`, `[✓ file]`, `[✓ base exists]`, `[! not found]`, `[template]`, `[✓ set]`, `[unset in shell]`, `[pattern]`) inside `SyncFromState` (never during `View()`) and pair them with single-step `u:undo` recovery (`[Undo (u)]`), cleared on route or profile switches.
- **Full-canvas drill-down editor:** Complex multi-section editors (`Tools & Integrations` Screen 2) drill into the full canvas with breadcrumb heading + `[← Back to Tools (Esc)]`, `[Folders]` / `[Env Vars]` / `[Advanced]` section tabs, inline `m` identity/description editing, and the shared inline composer rather than stacking nested modals.
- **Responsive breakpoints & live `SIGWINCH` reflow:** `internal/tui/modal` (including Tab `5:Status`, `Status & Health`), `statusview`, `doctorview`, and `launchhud` adapt dynamically across four width tiers without a fixed narrow ceiling:
  - **Wide (`w >= 140`, e.g. `180×45`):** `outerW = min(w - 8, 160)` with full tab labels and 2-column `tui.RenderSplitPane` (`│`).
  - **Medium (`96 <= w < 140`, e.g. `120×34`):** `outerW = w - 6` (`ModalBox` reserves 10 columns total: `outerW = w - 6`, `innerW = w - 10`, so `"5 Status & Health"` engages at `w >= 100` / `innerW >= 90` and 2-column `tui.RenderSplitPane` (`│`) engages at view width `maxW >= 96`, i.e. `w >= 96` standalone and `w >= 106` inside the Quick Menu modal).
  - **Narrow (`64 <= w < 96`, e.g. `80×24`):** `outerW = w - 4` with a 1-line compact 5-tab rail fitting `<= 72` inner cols without `...` truncation, 1-column list + fixed-height detail strip, and path-aware wrapping on `/`.
  - **Ultra-Compact (`w < 64`, e.g. `40×12`):** `outerW = w - 4` (or `w - 2` / `w` below 32 cols) with numeric compact tab rail (`1 2 3 4 ▸ 5:Status`), scrollable single-column rows, and `tui.AttachScrollBadge`.
- **Overlay modals & responsive `ModalFrameDims`:** Frame remaining pickers/confirmations (`Command Palette`, `Switch Profile`, `Add AI Provider`, `Review & Save`) with header and footer `───` hairlines. `tui.ModalFrameDims` preserves `76×20` at `80×24` and scales gently on desktop viewports (`boxW = min(termW-4, max(76, min(termW*3/4, 104)))`, `boxH = min(termH-2, max(20, min(termH*3/4, 32)))`) while `renderFitModalBox` shrinks content-fit overlays tightly to content height (zero dead blank rows).
- **Inline Pre-Spawn Launch HUD (`internal/tui/launchhud`):** Renders inline (`AltScreen = false`, zero `\x1b[?1049h`/`\x1b[?1049l` sequences) before Generation 1 spawns, clamps height to content (`min(contentH + frameH, rows - 2)`), reflows live on `SIGWINCH`, erases its own lines cleanly on exit, and immediately forwards printable/paste type-ahead bytes to `GenerationSpec.InitialInput`.
- **Compact `aide` Wordmark (`tui.RenderLogo` / `tui.RenderLogoHeading`):** Renders a 2-row zero-background half-block wordmark (`Theme.HeadingBar` top row, `Theme.SubheadingBar` bottom row) with a pure-ASCII fallback under `NO_COLOR=1` in interactive standalone TUI surfaces: Pre-Spawn Launch HUD, standalone `aide usage`, `aide status`, and `aide doctor` (`cols >= 64 && rows >= 18` when the title and optional badge fit on one row via `tui.RenderLogoHeading`), the `aide config` sidebar (pinned at `cols >= 88` or open drawer, when all navigation routes fit without clipping), and the `Ctrl+]` Quick Menu header (`cols >= 80 && rows >= 26` when the title and `[O] Full Settings` fit on one row). Static CLI output (`aide which`, `--no-ui`, `--compact`) and embedded views omit the wordmark, and ultra-compact terminals (`40×12`) auto-hide it.

## 4. Required Visual Invariant Checks

Every new or modified route/modal must be tested at **`40×12`**, **`80×24`**, **`120×34`**, and **`180×45`** (and `NO_COLOR=1`) via the `libghostty-vt` oracle where applicable for:
- Zero solid ANSI background fills (`48;5;4`, `48;5;0`).
- Zero nested rounded borders (`│ ╭─`).
- At most one active cursor (`▸ `) inside the focused canvas pane.
- Zero unexpected `...` truncation on headings, tab rails, inputs, badges, or table column headers.
- Stable divider/footer Y-positions across `j`/`k` cursor movement.
