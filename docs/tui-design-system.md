# aide TUI Design System

Every TUI view in `aide` (`internal/tui/dashboard`, `internal/tui/modal`, `internal/tui/usageview`, `internal/tui/yubikey`) MUST use these shared primitives and visual rules so screens stay consistent at `80×24`, `120×34`, and `180×45`.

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
- **Prompt-aware inputs & single modal footer:** Size `bubbles/v2/textinput` widgets via `tui.FitTextInputWidth` (accounting for prompt width and cursor cell) so inputs and placeholders never emit spurious trailing `...`. Set `HideHints = true` on `KeyValueInput` and `DirInput` when hosted inside a modal that renders its own footer hints.
- **Overlay modals:** Frame overlays with header and footer `───` hairlines, size height to content (`renderFitModalBox`, clamped to viewport with `windowRangeForCursor` + scroll badges on lists), and never leave dead blank space below or above the footer.

## 4. Required Visual Invariant Checks

Every new or modified route/modal must be tested at **`80×24`**, **`120×34`**, and **`180×45`** (and `NO_COLOR=1`) for:
- Zero solid ANSI background fills (`48;5;4`, `48;5;0`).
- Zero nested rounded borders (`│ ╭─`).
- At most one active cursor (`▸ `) inside the focused canvas pane.
- Zero unexpected `...` truncation on headings, inputs, badges, or table column headers.
- Stable divider/footer Y-positions across `j`/`k` cursor movement.
