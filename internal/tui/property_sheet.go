package tui

import (
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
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
	theme            Theme
	rows             []PropertyRow
	cursor           int
	offset           int
	editIdx          int
	kv               KeyValueInput
	errMsg           string
	homeDir          string
	cwd              string
	Wrap             bool
	UseSubheadingBar bool
	HideCursor       bool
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
	case "left", "h":
		ps.cycleCurrent(-1)
	case "right", "l":
		ps.cycleCurrent(1)
	case "x":
		ps.removeCurrent()
	case "space", " ", "enter":
		return ps.activateCurrent(km.String() == "enter")
	case "e":
		if row, ok := ps.SelectedRow(); ok && (row.Kind == RowText || row.Kind == RowPath || row.Kind == RowSecret) {
			return ps.activateCurrent(true)
		}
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

// View renders the scrollable property list, rendering active inline edits and
// row errors in place at the selected row within width x height.
func (ps PropertySheet) View(width, height int) string {
	maxW := max(width, 1)
	maxH := max(height, 1)

	if len(ps.rows) == 0 {
		lines := []string{ps.theme.Muted.Render(Truncate("(none)", maxW))}
		if ps.errMsg != "" {
			lines = append(lines, ps.theme.StatusErr.Render(Truncate("! "+SanitizeText(ps.errMsg), maxW)))
		}
		if len(lines) > maxH {
			lines = lines[:maxH]
		}
		return strings.Join(lines, "\n")
	}

	if ps.Wrap {
		return ps.renderWrappedView(maxW, maxH)
	}

	ranges := make([]propLineRange, len(ps.rows))
	var allLines []string
	for i := range ps.rows {
		start := len(allLines)
		if ps.IsEditing() && i == ps.editIdx {
			allLines = append(allLines, ps.renderEditingRowLines(maxW)...)
		} else {
			allLines = append(allLines, ps.renderRow(i, maxW))
			if !ps.IsEditing() && ps.errMsg != "" && i == ps.cursor {
				allLines = append(allLines, ps.theme.StatusErr.Render(Truncate("  ! "+SanitizeText(ps.errMsg), maxW)))
			}
		}
		ranges[i] = propLineRange{start: start, end: len(allLines)}
	}

	offset := ps.windowOffsetForRanges(ranges, len(allLines), maxH)
	end := min(offset+maxH, len(allLines))
	return strings.Join(allLines[offset:end], "\n")
}

type propLineRange struct {
	start int
	end   int
}

func (ps PropertySheet) renderEditingRowLines(maxW int) []string {
	leadW := lipgloss.Width(CursorGlyph)
	if maxW <= leadW+8 {
		kv := ps.kv
		kv.SetWidth(maxW)
		if kvView := kv.View(maxW); kvView != "" {
			return strings.Split(kvView, "\n")
		}
		return nil
	}
	innerW := maxW - leadW
	kv := ps.kv
	kv.SetWidth(innerW)
	kvView := kv.View(innerW)
	if kvView == "" {
		return nil
	}
	raw := strings.Split(kvView, "\n")
	out := make([]string, 0, len(raw))
	curPfx := CursorGlyph
	if !ps.theme.NoColor {
		curPfx = ps.theme.Cursor.Render(CursorGlyph)
	}
	for i, rl := range raw {
		if i == 0 {
			out = append(out, Truncate(curPfx+rl, maxW))
		} else {
			out = append(out, Truncate("  "+rl, maxW))
		}
	}
	return out
}

func (ps PropertySheet) windowOffsetForRanges(ranges []propLineRange, totalLines, visH int) int {
	offset := 0
	target := ps.cursor
	if ps.IsEditing() && ps.editIdx >= 0 && ps.editIdx < len(ranges) {
		target = ps.editIdx
	}
	if target >= 0 && target < len(ranges) {
		curStart := ranges[target].start
		curEnd := ranges[target].end
		for i := target - 1; i >= 0 && ps.rows[i].Kind == RowSubheader; i-- {
			if curEnd-ranges[i].start <= visH {
				curStart = ranges[i].start
			}
		}
		if curEnd > visH {
			offset = curEnd - visH
		}
		if curStart < offset {
			offset = curStart
		}
	}
	if maxOff := max(totalLines-visH, 0); offset > maxOff {
		offset = maxOff
	}
	return max(offset, 0)
}

func (ps PropertySheet) renderWrappedView(maxW, maxH int) string {
	ranges := make([]propLineRange, len(ps.rows))
	var allLines []string
	for i := range ps.rows {
		start := len(allLines)
		if ps.IsEditing() && i == ps.editIdx {
			allLines = append(allLines, ps.renderEditingRowLines(maxW)...)
		} else {
			allLines = append(allLines, ps.renderRowWrapped(i, maxW)...)
			if !ps.IsEditing() && ps.errMsg != "" && i == ps.cursor {
				errWrapped := WrapPathOrText("! "+SanitizeText(ps.errMsg), max(maxW-4, 4), max(maxW-4, 4))
				for _, el := range errWrapped {
					allLines = append(allLines, ps.theme.StatusErr.Render("    "+el))
				}
			}
		}
		ranges[i] = propLineRange{start: start, end: len(allLines)}
	}

	visH := max(maxH, 1)
	showScroll := len(allLines) > visH && visH >= 3
	if showScroll {
		visH--
	}

	offset := ps.windowOffsetForRanges(ranges, len(allLines), visH)
	end := min(offset+visH, len(allLines))

	lines := make([]string, 0, end-offset+1)
	lines = append(lines, allLines[offset:end]...)
	if showScroll {
		if badge := FormatScrollBadge(offset, visH, len(allLines)); badge != "" {
			lines = append(lines, ps.theme.Muted.Render(Truncate(badge, maxW)))
		}
	}
	if len(lines) > maxH {
		lines = lines[:maxH]
	}
	return strings.Join(lines, "\n")
}

func (ps PropertySheet) labelPadWidth(maxW int) int {
	if maxW < 52 {
		return 0
	}
	maxLW := 0
	kvCount := 0
	for _, row := range ps.rows {
		switch row.Kind {
		case RowCycle, RowText, RowPath, RowSecret:
		case RowAction:
			if row.Value == "" {
				continue
			}
		default:
			continue
		}
		kvCount++
		if lw := lipgloss.Width(SanitizeText(row.Label) + ":"); lw > maxLW {
			maxLW = lw
		}
	}
	if kvCount < 2 || maxLW == 0 {
		return 0
	}
	return min(maxLW, max(maxW*2/5, 18))
}

func (ps PropertySheet) formatRowBody(row PropertyRow) string {
	return ps.formatRowBodyAligned(row, 0)
}

func (ps PropertySheet) formatRowBodyAligned(row PropertyRow, labelPadW int) string {
	label := SanitizeText(row.Label)
	padFor := func(lbl string) string {
		if labelPadW > lipgloss.Width(lbl) {
			return strings.Repeat(" ", labelPadW-lipgloss.Width(lbl)+2)
		}
		return " "
	}
	switch row.Kind {
	case RowToggle:
		box := "[ ]"
		if row.BoolVal {
			box = "[x]"
		}
		return box + " " + label
	case RowCycle:
		val := SanitizeText(row.Value)
		if val == "" {
			val = "(none)"
		}
		lbl := label + ":"
		return lbl + padFor(lbl) + "< " + val + " >"
	case RowText, RowPath:
		val := SanitizeText(row.Value)
		if val == "" {
			val = "(unset)"
		}
		lbl := label + ":"
		return lbl + padFor(lbl) + val
	case RowSecret:
		val := "(not set)"
		if row.Value != "" {
			val = "••••••••"
		}
		lbl := label + ":"
		return lbl + padFor(lbl) + val
	case RowAction:
		if row.Value != "" {
			lbl := label + ":"
			return lbl + padFor(lbl) + SanitizeText(row.Value)
		}
		return label
	case RowSubheader:
		return label
	default:
		return label
	}
}

func (ps PropertySheet) renderSubheaderLines(label string, maxW int) []string {
	clean := SanitizeText(label)
	if ps.UseSubheadingBar {
		return RenderSubheading(ps.theme, clean, maxW)
	}
	return []string{ps.theme.Muted.Render(Truncate(clean, maxW))}
}

func (ps PropertySheet) badgePadWidth(maxW, labelPadW int) int {
	titles := make([]string, 0, len(ps.rows))
	badges := make([]string, 0, len(ps.rows))
	for _, row := range ps.rows {
		if row.Kind == RowSubheader {
			continue
		}
		aligned := ps.formatRowBodyAligned(row, labelPadW)
		if lipgloss.Width(CursorGlyph)+lipgloss.Width(aligned) > maxW {
			aligned = ps.formatRowBody(row)
		}
		titles = append(titles, aligned)
		var sp []string
		if row.Badge != "" {
			sp = append(sp, "["+SanitizeText(row.Badge)+"]")
		}
		if row.Removable && !row.ReadOnly {
			sp = append(sp, "[x:remove]")
		}
		badges = append(badges, strings.Join(sp, " "))
	}
	return ComputeBadgePadWidth(titles, badges, lipgloss.Width(CursorGlyph), maxW)
}

func (ps PropertySheet) renderRowWrapped(idx, maxW int) []string {
	row := ps.rows[idx]
	if row.Kind == RowSubheader {
		return ps.renderSubheaderLines(row.Label, maxW)
	}

	selected := !ps.HideCursor && idx == ps.cursor
	prefix := "  "
	if selected {
		prefix = CursorGlyph
	}
	styleRow := func(s string) string {
		switch {
		case selected:
			return ps.theme.Cursor.Render(s)
		case row.ReadOnly && row.Kind != RowAction:
			return ps.theme.Muted.Render(s)
		default:
			return ps.theme.Text.Render(s)
		}
	}

	labelPadW := ps.labelPadWidth(maxW)
	body := ps.formatRowBodyAligned(row, labelPadW)
	if lipgloss.Width(prefix)+lipgloss.Width(body) > maxW {
		body = ps.formatRowBody(row)
	}
	var suffixParts []string
	if row.Badge != "" {
		suffixParts = append(suffixParts, "["+SanitizeText(row.Badge)+"]")
	}
	if row.Removable && !row.ReadOnly {
		suffixParts = append(suffixParts, "[x:remove]")
	}
	badgeText := strings.Join(suffixParts, " ")
	suffix := ""
	if badgeText != "" {
		padW := ps.badgePadWidth(maxW, labelPadW)
		if padW > 0 && lipgloss.Width(body) <= padW {
			suffix = strings.Repeat(" ", padW-lipgloss.Width(body)+2) + badgeText
		} else {
			suffix = "  " + badgeText
		}
	}

	var out []string
	fullMain := prefix + body + suffix
	if lipgloss.Width(fullMain) <= maxW {
		out = append(out, styleRow(fullMain))
	} else {
		// Wrap main body first, then attach or wrap suffix badges cleanly.
		contIndent := "    "
		if maxW <= 8 {
			contIndent = " "
		}
		firstAvail := max(maxW-lipgloss.Width(prefix), 4)
		contAvail := max(maxW-lipgloss.Width(contIndent), 4)
		bodyWrapped := WrapPathOrText(body, firstAvail, contAvail)
		if len(bodyWrapped) == 0 {
			bodyWrapped = []string{""}
		}
		for i, line := range bodyWrapped {
			p := contIndent
			if i == 0 {
				p = prefix
			}
			out = append(out, styleRow(p+line))
		}
		if suffix != "" {
			trimSuf := strings.TrimSpace(suffix)
			last := out[len(out)-1]
			if lipgloss.Width(last)+1+lipgloss.Width(trimSuf) <= maxW {
				// Re-render raw text directly to avoid nested ANSI resets.
				lastRaw := prefix + bodyWrapped[0]
				if len(bodyWrapped) > 1 {
					lastRaw = contIndent + bodyWrapped[len(bodyWrapped)-1]
				}
				out[len(out)-1] = styleRow(lastRaw + " " + trimSuf)
			} else {
				for _, sl := range WrapText(trimSuf, contAvail) {
					out = append(out, styleRow(contIndent+sl))
				}
			}
		}
	}

	if row.Hint != "" {
		hintIndent := "    "
		if row.Kind == RowToggle {
			hintIndent = "      "
		}
		if maxW <= 12 {
			hintIndent = "  "
		}
		hintAvail := max(maxW-lipgloss.Width(hintIndent), 4)
		for _, hl := range WrapText(SanitizeText(row.Hint), hintAvail) {
			out = append(out, ps.theme.Muted.Render(hintIndent+hl))
		}
	}
	return out
}

func (ps PropertySheet) renderRow(idx, maxW int) string {
	row := ps.rows[idx]
	label := SanitizeText(row.Label)
	if row.Kind == RowSubheader {
		if ps.UseSubheadingBar {
			lines := ps.renderSubheaderLines(row.Label, maxW)
			if len(lines) > 0 {
				return lines[0]
			}
		}
		return ps.theme.Muted.Render(Truncate(label, maxW))
	}

	selected := !ps.HideCursor && idx == ps.cursor
	prefix := "  "
	if selected {
		prefix = CursorGlyph
	}

	body := ps.formatRowBodyAligned(row, ps.labelPadWidth(maxW))
	if lipgloss.Width(prefix)+lipgloss.Width(body) > maxW {
		body = ps.formatRowBody(row)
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
