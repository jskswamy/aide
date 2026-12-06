package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// PropertyRowKind classifies the interaction model of a PropertyRow.
type PropertyRowKind int

const (
	// RowToggle flips a boolean value on Space or Enter.
	RowToggle PropertyRowKind = iota
	// RowCycle cycles through Options on Left, Right, Space, or Enter.
	RowCycle
	// RowText opens an inline single-line text editor on Enter.
	RowText
	// RowPath opens an inline path editor with directory autosuggest on Enter.
	RowPath
	// RowSecret opens an inline masked secret editor on Enter and never displays plaintext.
	RowSecret
	// RowAction invokes OnAction on Space or Enter, even when ReadOnly is true.
	RowAction
	// RowSubheader renders a non-focusable visual section heading.
	RowSubheader
)

// PropertyRow describes a single row in a PropertySheet.
type PropertyRow struct {
	ID          string
	Kind        PropertyRowKind
	Label       string
	Value       string
	Badge       string
	Hint        string
	Options     []string
	BoolVal     bool
	ReadOnly    bool
	Removable   bool
	Placeholder string
	OnToggle    func(bool) error
	OnCycle     func(string) error
	OnSubmit    func(string) error
	OnAction    func() tea.Cmd
	OnRemove    func() error
}

// PropertySheet is a scrollable vertical row controller with inline editing
// delegated to KeyValueInput.
type PropertySheet struct {
	theme   Theme
	rows    []PropertyRow
	cursor  int
	offset  int
	editIdx int
	kv      KeyValueInput
	errMsg  string
	homeDir string
	cwd     string
}

// NewPropertySheet constructs an empty PropertySheet using theme.
func NewPropertySheet(theme Theme) PropertySheet {
	return PropertySheet{
		theme:   theme,
		editIdx: -1,
		kv:      NewKeyValueInput(theme),
	}
}

// SetTheme updates the sheet and its inline editor theme.
func (ps *PropertySheet) SetTheme(theme Theme) {
	ps.theme = theme
	ps.kv.SetTheme(theme)
}

// SetPathContext configures the homeDir and cwd used by RowPath autosuggest.
func (ps *PropertySheet) SetPathContext(homeDir, cwd string) {
	ps.homeDir = homeDir
	ps.cwd = cwd
}

// SetRows replaces the sheet's rows while preserving selection by ID when
// possible and clamping the cursor to the nearest focusable row.
func (ps *PropertySheet) SetRows(rows []PropertyRow) {
	var currentID string
	if sel, ok := ps.SelectedRow(); ok {
		currentID = sel.ID
	}
	ps.rows = slices.Clone(rows)
	if ps.editIdx >= len(ps.rows) || (ps.editIdx >= 0 && !ps.isFocusable(ps.editIdx)) {
		ps.kv.Blur()
		ps.editIdx = -1
	}
	if currentID != "" {
		for i, r := range ps.rows {
			if r.ID == currentID && ps.isFocusable(i) {
				ps.cursor = i
				return
			}
		}
	}
	ps.clampCursor(1)
}

// Rows returns a shallow copy of the sheet's rows.
func (ps PropertySheet) Rows() []PropertyRow {
	return slices.Clone(ps.rows)
}

// IsEditing reports whether the inline KeyValueInput is currently active.
func (ps PropertySheet) IsEditing() bool {
	return ps.kv.Focused()
}

// Cursor returns the current cursor index in rows.
func (ps PropertySheet) Cursor() int {
	return ps.cursor
}

// SetCursor moves the cursor to idx, snapping to the nearest focusable row.
func (ps *PropertySheet) SetCursor(idx int) {
	ps.cursor = idx
	ps.clampCursor(1)
}

// SelectedRow returns the currently focused PropertyRow, if any.
func (ps PropertySheet) SelectedRow() (PropertyRow, bool) {
	if !ps.isFocusable(ps.cursor) {
		return PropertyRow{}, false
	}
	return ps.rows[ps.cursor], true
}

// ErrMsg returns the current inline error message, if any.
func (ps PropertySheet) ErrMsg() string {
	return ps.errMsg
}

// ClearErr clears any inline error message.
func (ps *PropertySheet) ClearErr() {
	ps.errMsg = ""
}

// Update handles keyboard and mouse wheel input for navigation, editing, and row actions.
func (ps PropertySheet) Update(msg tea.Msg) (PropertySheet, tea.Cmd) {
	if ps.IsEditing() {
		var sub KeyValueSubmit
		var cmd tea.Cmd
		ps.kv, sub, cmd = ps.kv.Update(msg)
		if sub.Cancelled {
			ps.errMsg = ""
			ps.editIdx = -1
			return ps, cmd
		}
		if sub.Submitted {
			idx := ps.editIdx
			ps.editIdx = -1
			if idx >= 0 && idx < len(ps.rows) {
				row := ps.rows[idx]
				if row.OnSubmit != nil {
					if err := row.OnSubmit(sub.Value); err != nil {
						ps.errMsg = err.Error()
						return ps, cmd
					}
				}
				ps.errMsg = ""
				if row.Kind != RowSecret {
					ps.rows[idx].Value = sub.Value
				}
			}
		}
		return ps, cmd
	}

	if mw, ok := msg.(tea.MouseWheelMsg); ok {
		switch mw.Button {
		case tea.MouseWheelUp:
			ps.moveCursor(-1)
		case tea.MouseWheelDown:
			ps.moveCursor(1)
		default:
		}
		return ps, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return ps, nil
	}

	switch km.String() {
	case "j", "down":
		ps.moveCursor(1)
	case "k", "up":
		ps.moveCursor(-1)
	case "pgup":
		ps.moveCursor(-5)
	case "pgdown":
		ps.moveCursor(5)
	case "left":
		ps.cycleCurrent(-1)
	case "right":
		ps.cycleCurrent(1)
	case "x":
		ps.removeCurrent()
	case "space", " ", "enter":
		return ps.activateCurrent(km.String() == "enter")
	default:
	}
	return ps, nil
}

func (ps PropertySheet) activateCurrent(isEnter bool) (PropertySheet, tea.Cmd) {
	row, ok := ps.SelectedRow()
	if !ok {
		return ps, nil
	}
	if row.Kind == RowAction {
		ps.errMsg = ""
		if row.OnAction != nil {
			return ps, row.OnAction()
		}
		return ps, nil
	}
	if row.ReadOnly {
		return ps, nil
	}

	switch row.Kind {
	case RowToggle:
		next := !row.BoolVal
		if row.OnToggle != nil {
			if err := row.OnToggle(next); err != nil {
				ps.errMsg = err.Error()
				return ps, nil
			}
		}
		ps.errMsg = ""
		ps.rows[ps.cursor].BoolVal = next
	case RowCycle:
		ps.cycleCurrent(1)
	case RowText:
		if !isEnter {
			return ps, nil
		}
		ps.errMsg = ""
		ps.editIdx = ps.cursor
		cmd := ps.kv.FocusSingle(SanitizeText(row.Label)+": ", row.Placeholder)
		ps.kv.SetValues("", row.Value)
		return ps, cmd
	case RowPath:
		if !isEnter {
			return ps, nil
		}
		ps.errMsg = ""
		ps.editIdx = ps.cursor
		cmd := ps.kv.FocusPath(SanitizeText(row.Label)+": ", row.Placeholder, ps.homeDir, ps.cwd)
		if row.Value != "" {
			ps.kv.dir.SetValue(row.Value)
		}
		return ps, cmd
	case RowSecret:
		if !isEnter {
			return ps, nil
		}
		ps.errMsg = ""
		ps.editIdx = ps.cursor
		cmd := ps.kv.FocusSecret(SanitizeText(row.Label)+": ", row.Placeholder)
		return ps, cmd
	case RowAction, RowSubheader:
		// Handled above or non-focusable.
	}
	return ps, nil
}

func (ps *PropertySheet) cycleCurrent(delta int) {
	row, ok := ps.SelectedRow()
	if !ok || row.Kind != RowCycle || row.ReadOnly || len(row.Options) == 0 {
		return
	}
	idx := slices.Index(row.Options, row.Value)
	var next int
	switch {
	case idx < 0 && delta < 0:
		next = len(row.Options) - 1
	case idx < 0:
		next = 0
	default:
		next = (idx + delta + len(row.Options)) % len(row.Options)
	}
	opt := row.Options[next]
	if row.OnCycle != nil {
		if err := row.OnCycle(opt); err != nil {
			ps.errMsg = err.Error()
			return
		}
	}
	ps.errMsg = ""
	ps.rows[ps.cursor].Value = opt
}

func (ps *PropertySheet) removeCurrent() {
	row, ok := ps.SelectedRow()
	if !ok || !row.Removable || row.ReadOnly {
		return
	}
	if row.OnRemove != nil {
		if err := row.OnRemove(); err != nil {
			ps.errMsg = err.Error()
			return
		}
	}
	ps.errMsg = ""
}

func (ps PropertySheet) isFocusable(idx int) bool {
	return idx >= 0 && idx < len(ps.rows) && ps.rows[idx].Kind != RowSubheader
}

func (ps PropertySheet) nearestFocusable(idx, dir int) int {
	if len(ps.rows) == 0 {
		return -1
	}
	idx = min(max(idx, 0), len(ps.rows)-1)
	if ps.isFocusable(idx) {
		return idx
	}
	if dir < 0 {
		for i := idx - 1; i >= 0; i-- {
			if ps.isFocusable(i) {
				return i
			}
		}
		for i := idx + 1; i < len(ps.rows); i++ {
			if ps.isFocusable(i) {
				return i
			}
		}
		return -1
	}
	for i := idx + 1; i < len(ps.rows); i++ {
		if ps.isFocusable(i) {
			return i
		}
	}
	for i := idx - 1; i >= 0; i-- {
		if ps.isFocusable(i) {
			return i
		}
	}
	return -1
}

func (ps *PropertySheet) moveCursor(delta int) {
	if len(ps.rows) == 0 {
		ps.cursor = 0
		return
	}
	switch delta {
	case 1:
		for i := ps.cursor + 1; i < len(ps.rows); i++ {
			if ps.isFocusable(i) {
				ps.cursor = i
				return
			}
		}
	case -1:
		for i := ps.cursor - 1; i >= 0; i-- {
			if ps.isFocusable(i) {
				ps.cursor = i
				return
			}
		}
	default:
		target := min(max(ps.cursor+delta, 0), len(ps.rows)-1)
		dir := 1
		if delta < 0 {
			dir = -1
		}
		if next := ps.nearestFocusable(target, dir); next >= 0 {
			ps.cursor = next
		}
	}
}

func (ps *PropertySheet) clampCursor(dir int) {
	if len(ps.rows) == 0 {
		ps.cursor = 0
		ps.offset = 0
		return
	}
	if next := ps.nearestFocusable(ps.cursor, dir); next >= 0 {
		ps.cursor = next
	} else {
		ps.cursor = 0
	}
}

// View renders the scrollable property list, inline editor when active, and
// inline error line within width x height.
func (ps PropertySheet) View(width, height int) string {
	maxW := max(width, 1)
	maxH := max(height, 1)

	var footer []string
	if ps.IsEditing() {
		kv := ps.kv
		kv.SetWidth(maxW)
		if kvView := kv.View(maxW); kvView != "" {
			footer = append(footer, strings.Split(kvView, "\n")...)
		}
	}
	if ps.errMsg != "" {
		errLine := ps.theme.StatusErr.Render(Truncate("! "+SanitizeText(ps.errMsg), maxW))
		footer = append(footer, errLine)
	}

	if len(ps.rows) == 0 {
		lines := append([]string{ps.theme.Muted.Render(Truncate("(none)", maxW))}, footer...)
		if len(lines) > maxH {
			lines = lines[:maxH]
		}
		return strings.Join(lines, "\n")
	}

	vis := max(maxH-len(footer), 1)
	offset := ps.computeOffset(vis)
	end := min(offset+vis, len(ps.rows))

	lines := make([]string, 0, end-offset+len(footer))
	for i := offset; i < end; i++ {
		lines = append(lines, ps.renderRow(i, maxW))
	}
	lines = append(lines, footer...)
	if len(lines) > maxH {
		lines = lines[:maxH]
	}
	return strings.Join(lines, "\n")
}

func (ps PropertySheet) computeOffset(vis int) int {
	offset := ps.offset
	if ps.cursor < offset {
		offset = ps.cursor
	}
	headerStart := ps.cursor
	for headerStart > 0 && !ps.isFocusable(headerStart-1) {
		headerStart--
	}
	headerStart = max(headerStart, ps.cursor-(vis-1))
	if offset > headerStart {
		offset = headerStart
	}
	if ps.cursor >= offset+vis {
		offset = ps.cursor - vis + 1
	}
	if maxOff := max(len(ps.rows)-vis, 0); offset > maxOff {
		offset = maxOff
	}
	return max(offset, 0)
}

func (ps PropertySheet) renderRow(idx, maxW int) string {
	row := ps.rows[idx]
	label := SanitizeText(row.Label)
	if row.Kind == RowSubheader {
		return ps.theme.Muted.Render(Truncate(label, maxW))
	}

	selected := idx == ps.cursor
	prefix := "  "
	if selected {
		prefix = "> "
	}

	var body string
	switch row.Kind {
	case RowToggle:
		box := "[ ]"
		if row.BoolVal {
			box = "[x]"
		}
		body = box + " " + label
	case RowCycle:
		val := SanitizeText(row.Value)
		if val == "" {
			val = "(none)"
		}
		body = label + ": < " + val + " >"
	case RowText, RowPath:
		val := SanitizeText(row.Value)
		if val == "" {
			val = "(unset)"
		}
		body = label + ": " + val
	case RowSecret:
		val := "(not set)"
		if row.Value != "" {
			val = "••••••••"
		}
		body = label + ": " + val
	case RowAction:
		body = label
		if row.Value != "" {
			body += ": " + SanitizeText(row.Value)
		}
	case RowSubheader:
		// Handled above.
	}

	if row.Badge != "" {
		body += " [" + SanitizeText(row.Badge) + "]"
	}
	if row.Removable && !row.ReadOnly {
		body += " [x:remove]"
	}
	if row.Hint != "" && maxW >= 54 {
		body += " — " + SanitizeText(row.Hint)
	}

	raw := Truncate(prefix+body, maxW)
	switch {
	case selected:
		return ps.theme.Cursor.Render(raw)
	case row.ReadOnly && row.Kind != RowAction:
		return ps.theme.Muted.Render(raw)
	default:
		return ps.theme.Text.Render(raw)
	}
}
