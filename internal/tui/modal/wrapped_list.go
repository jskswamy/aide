package modal

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

var wrappedListZoneSeq uint64

// wrappedList is a `/` filterable, line-scrollable multi-line list widget for
// the Spotlight Quick Menu. Unlike single-line lists, it wraps long titles,
// badges, paths, and descriptions cleanly across lines with consistent
// indentation and shows a subtle scroll indicator when clipped vertically.
type wrappedList struct {
	theme                tui.Theme
	items                []tui.ListItem
	filtered             []int
	cursor               int
	lineOffset           int
	width                int
	height               int
	filtering            bool
	filterInput          textinput.Model
	EmptyText            string
	HideDescription      bool
	HideCursor           bool
	ExternalFilter       bool
	AlignBadgesAcrossAll bool
	zonePrefix           string
}

func newWrappedList(theme tui.Theme, items []tui.ListItem) wrappedList {
	tui.EnsureZoneManager()
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter..."
	theme.ApplyTextInputStyles(&ti)
	wl := wrappedList{
		theme:       theme,
		items:       slices.Clone(items),
		width:       60,
		height:      8,
		filterInput: ti,
		EmptyText:   "(none)",
		zonePrefix:  fmt.Sprintf("wl-%d-", atomic.AddUint64(&wrappedListZoneSeq, 1)),
	}
	wl.rebuildFiltered()
	wl.clampCursor()
	return wl
}

func (wl *wrappedList) SetTheme(theme tui.Theme) {
	wl.theme = theme
	wl.theme.ApplyTextInputStyles(&wl.filterInput)
}

func (wl *wrappedList) SetSize(width, height int) {
	wl.width = max(width, 20)
	wl.height = max(height, 1)
	wl.filterInput.SetWidth(max(wl.width-6, 10))
	wl.ensureVisible()
}

func (wl *wrappedList) SetItems(items []tui.ListItem) {
	var currentID string
	if sel, ok := wl.SelectedItem(); ok {
		currentID = sel.ID
	}
	wl.items = slices.Clone(items)
	wl.rebuildFiltered()
	if currentID != "" {
		for idx, origIdx := range wl.filtered {
			if wl.items[origIdx].ID == currentID && !wl.items[origIdx].NonSelectable {
				wl.cursor = idx
				break
			}
		}
	}
	wl.clampCursor()
}

func (wl *wrappedList) SelectByID(id string) bool {
	for idx, origIdx := range wl.filtered {
		if wl.items[origIdx].ID == id && !wl.items[origIdx].NonSelectable {
			wl.cursor = idx
			wl.ensureVisible()
			return true
		}
	}
	return false
}

func (wl wrappedList) Items() []tui.ListItem {
	return slices.Clone(wl.items)
}

func (wl wrappedList) FilteredItems() []tui.ListItem {
	out := make([]tui.ListItem, len(wl.filtered))
	for i, idx := range wl.filtered {
		out[i] = wl.items[idx]
	}
	return out
}

func (wl wrappedList) Cursor() int {
	return wl.cursor
}

func (wl *wrappedList) SetCursor(idx int) {
	wl.cursor = idx
	wl.clampCursor()
}

func (wl wrappedList) SelectedItem() (tui.ListItem, bool) {
	if !wl.isSelectable(wl.cursor) {
		return tui.ListItem{}, false
	}
	return wl.items[wl.filtered[wl.cursor]], true
}

func (wl wrappedList) IsFiltering() bool {
	return wl.filtering
}

func (wl wrappedList) FilterValue() string {
	return wl.filterInput.Value()
}

func (wl *wrappedList) ClearFilter() {
	wl.filtering = false
	wl.filterInput.Blur()
	wl.filterInput.SetValue("")
	wl.rebuildFiltered()
	wl.clampCursor()
}

func (wl wrappedList) Update(msg tea.Msg) (wrappedList, *tui.ListItem, tea.Cmd) {
	switch mm := msg.(type) {
	case tea.MouseWheelMsg:
		if wl.filtering {
			wl.filtering = false
			wl.filterInput.Blur()
		}
		switch mm.Button {
		case tea.MouseWheelUp:
			wl.moveCursor(-1)
			return wl, nil, nil
		case tea.MouseWheelDown:
			wl.moveCursor(1)
			return wl, nil, nil
		default:
		}
		return wl, nil, nil

	case tea.MouseClickMsg:
		if wl.filtering {
			wl.filtering = false
			wl.filterInput.Blur()
		}
		if mm.Button == tea.MouseLeft && zone.DefaultManager != nil && wl.zonePrefix != "" {
			for i := range wl.filtered {
				if zone.Get(wl.zonePrefix + strconv.Itoa(i)).InBounds(mm) {
					if !wl.isSelectable(i) {
						return wl, nil, nil
					}
					wasSelected := wl.cursor == i
					wl.SetCursor(i)
					if wasSelected || wl.items[wl.filtered[i]].Checkable {
						toggled := wl.toggleCurrent()
						return wl, toggled, nil
					}
					return wl, nil, nil
				}
			}
		}
		return wl, nil, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if wl.filtering {
			prev := wl.filterInput.Value()
			var cmd tea.Cmd
			wl.filterInput, cmd = wl.filterInput.Update(msg)
			if wl.filterInput.Value() != prev {
				wl.rebuildFiltered()
				wl.cursor = 0
				wl.lineOffset = 0
				wl.clampCursor()
			}
			return wl, nil, cmd
		}
		return wl, nil, nil
	}

	if wl.filtering {
		switch km.String() {
		case "esc", "ctrl+c":
			wl.ClearFilter()
			return wl, nil, nil
		case "enter":
			wl.filtering = false
			wl.filterInput.Blur()
			return wl, nil, nil
		case "up":
			wl.filtering = false
			wl.filterInput.Blur()
			wl.moveCursor(-1)
			return wl, nil, nil
		case "down":
			wl.filtering = false
			wl.filterInput.Blur()
			wl.moveCursor(1)
			return wl, nil, nil
		default:
			prev := wl.filterInput.Value()
			var cmd tea.Cmd
			wl.filterInput, cmd = wl.filterInput.Update(km)
			if wl.filterInput.Value() != prev {
				wl.rebuildFiltered()
				wl.cursor = 0
				wl.lineOffset = 0
				wl.clampCursor()
			}
			return wl, nil, cmd
		}
	}

	switch km.String() {
	case "up", "k":
		wl.moveCursor(-1)
	case "down", "j":
		wl.moveCursor(1)
	case "pgup":
		wl.moveCursor(-max(wl.visibleItemStep(), 1))
	case "pgdown":
		wl.moveCursor(max(wl.visibleItemStep(), 1))
	case "ctrl+u":
		wl.moveCursor(-max(wl.visibleItemStep()/2, 1))
	case "ctrl+d":
		wl.moveCursor(max(wl.visibleItemStep()/2, 1))
	case "space", " ", "enter":
		if toggled := wl.toggleCurrent(); toggled != nil {
			return wl, toggled, nil
		}
	case "g":
		wl.SetCursor(0)
	case "G":
		if last := wl.lastSelectable(); last >= 0 {
			wl.SetCursor(last)
		} else {
			wl.SetCursor(max(len(wl.filtered)-1, 0))
		}
	case "/":
		wl.filtering = true
		cmd := wl.filterInput.Focus()
		return wl, nil, cmd
	}
	return wl, nil, nil
}

func (wl wrappedList) visibleItemStep() int {
	_, _, _, blocks := wl.renderAllBlocks(max(wl.width, 20))
	visH := wl.bodyHeight(max(wl.width, 20))
	if len(blocks) == 0 {
		return 1
	}
	avg := max(blocks[len(blocks)-1].endLine/len(blocks), 1)
	return max(visH/avg-1, 1)
}

func (wl wrappedList) isSelectable(filteredIdx int) bool {
	return filteredIdx >= 0 && filteredIdx < len(wl.filtered) && !wl.items[wl.filtered[filteredIdx]].NonSelectable
}

func (wl wrappedList) lastSelectable() int {
	for i := len(wl.filtered) - 1; i >= 0; i-- {
		if wl.isSelectable(i) {
			return i
		}
	}
	return -1
}

func (wl wrappedList) nearestSelectable(idx, dir int) int {
	if len(wl.filtered) == 0 {
		return -1
	}
	idx = min(max(idx, 0), len(wl.filtered)-1)
	if wl.isSelectable(idx) {
		return idx
	}
	if dir < 0 {
		for i := idx - 1; i >= 0; i-- {
			if wl.isSelectable(i) {
				return i
			}
		}
		for i := idx + 1; i < len(wl.filtered); i++ {
			if wl.isSelectable(i) {
				return i
			}
		}
		return -1
	}
	for i := idx + 1; i < len(wl.filtered); i++ {
		if wl.isSelectable(i) {
			return i
		}
	}
	for i := idx - 1; i >= 0; i-- {
		if wl.isSelectable(i) {
			return i
		}
	}
	return -1
}

func (wl *wrappedList) toggleCurrent() *tui.ListItem {
	if !wl.isSelectable(wl.cursor) {
		return nil
	}
	idx := wl.filtered[wl.cursor]
	it := &wl.items[idx]
	if it.Checkable && !it.Locked {
		it.Selected = !it.Selected
	}
	cp := *it
	return &cp
}

func (wl *wrappedList) moveCursor(delta int) {
	if len(wl.filtered) == 0 {
		wl.cursor = 0
		wl.lineOffset = 0
		return
	}
	switch delta {
	case 1:
		for i := wl.cursor + 1; i < len(wl.filtered); i++ {
			if wl.isSelectable(i) {
				wl.cursor = i
				break
			}
		}
	case -1:
		for i := wl.cursor - 1; i >= 0; i-- {
			if wl.isSelectable(i) {
				wl.cursor = i
				break
			}
		}
	default:
		target := min(max(wl.cursor+delta, 0), len(wl.filtered)-1)
		dir := 1
		if delta < 0 {
			dir = -1
		}
		if next := wl.nearestSelectable(target, dir); next >= 0 {
			wl.cursor = next
		}
	}
	wl.clampCursor()
}

func (wl *wrappedList) clampCursor() {
	if len(wl.filtered) == 0 {
		wl.cursor = 0
		wl.lineOffset = 0
		return
	}
	if wl.cursor < 0 {
		wl.cursor = 0
	}
	if wl.cursor >= len(wl.filtered) {
		wl.cursor = len(wl.filtered) - 1
	}
	if !wl.isSelectable(wl.cursor) {
		if next := wl.nearestSelectable(wl.cursor, 1); next >= 0 {
			wl.cursor = next
		} else {
			wl.cursor = 0
		}
	}
	wl.ensureVisible()
}

func (wl wrappedList) filterLines(maxW int) []string {
	var lines []string
	if wl.filtering {
		hintText := "(Enter/↓:done  Esc:cancel)"
		hint := wl.theme.Muted.Render(hintText)
		hintW := lipgloss.Width(hint) + 1
		fi := wl.filterInput
		if maxW > hintW+12 {
			fi.SetWidth(maxW - hintW - lipgloss.Width(fi.Prompt) - 2)
			lines = append(lines, fi.View()+" "+hint)
		} else {
			fi.SetWidth(max(maxW-lipgloss.Width(fi.Prompt)-2, 8))
			lines = append(lines, fi.View())
			for _, hl := range wrapStringClean(hintText, maxW) {
				lines = append(lines, wl.theme.Muted.Render(hl))
			}
		}
	} else if q := wl.filterInput.Value(); q != "" {
		for _, line := range wrapStringClean("filter: "+q+" (Esc clear)", maxW) {
			lines = append(lines, wl.theme.Muted.Render(line))
		}
	}
	return lines
}

func (wl wrappedList) bodyHeight(maxW int) int {
	h := max(wl.height, 1)
	fl := wl.filterLines(maxW)
	return max(h-len(fl), 1)
}

func (wl wrappedList) renderedLineCount(maxW int) int {
	w := max(maxW, 20)
	flLines := len(wl.filterLines(w))
	if len(wl.filtered) == 0 {
		return flLines + max(len(wrapStringClean(wl.EmptyText, w)), 1)
	}
	allLines, _, _, _ := wl.renderAllBlocks(w)
	return flLines + len(allLines)
}

func (wl *wrappedList) ensureVisible() {
	maxW := max(wl.width, 20)
	allLines, _, _, blocks := wl.renderAllBlocks(maxW)
	wl.lineOffset = wl.computeLineOffset(maxW, len(allLines), blocks)
}

func (wl wrappedList) computeLineOffset(maxW, totalLines int, blocks []itemRenderBlock) int {
	if totalLines == 0 || len(blocks) == 0 {
		return 0
	}
	visH := wl.bodyHeight(maxW)
	if totalLines <= visH {
		return 0
	}
	listH := max(visH-1, 1)
	if wl.cursor < 0 || wl.cursor >= len(blocks) {
		return 0
	}

	cur := blocks[wl.cursor]
	headerIdx := wl.cursor
	for headerIdx > 0 && !wl.isSelectable(headerIdx-1) {
		headerIdx--
	}
	headerStart := blocks[headerIdx].startLine
	if cur.endLine-headerStart > listH {
		headerStart = max(cur.endLine-listH, cur.startLine)
	}

	offset := wl.lineOffset
	if cur.startLine < offset {
		offset = cur.startLine
	}
	if offset > headerStart {
		offset = headerStart
	}
	if cur.endLine > offset+listH {
		offset = cur.endLine - listH
	}
	if cur.endLine-cur.startLine > listH && offset > cur.startLine {
		offset = cur.startLine
	}
	maxOff := max(totalLines-listH, 0)
	if offset > maxOff {
		offset = maxOff
	}
	if offset < 0 {
		offset = 0
	}
	return offset
}

func (wl *wrappedList) rebuildFiltered() {
	wl.filtered = wl.filtered[:0]
	if wl.ExternalFilter {
		for i := range wl.items {
			wl.filtered = append(wl.filtered, i)
		}
		return
	}
	q := strings.ToLower(strings.TrimSpace(wl.filterInput.Value()))
	for i, it := range wl.items {
		if q == "" ||
			strings.Contains(strings.ToLower(it.Title), q) ||
			strings.Contains(strings.ToLower(it.SearchText), q) ||
			strings.Contains(strings.ToLower(it.Description), q) ||
			strings.Contains(strings.ToLower(it.Badge), q) ||
			strings.Contains(strings.ToLower(it.ID), q) {
			wl.filtered = append(wl.filtered, i)
		}
	}
}

type itemRenderBlock struct {
	filteredIdx int
	startLine   int
	endLine     int
}

func (wl wrappedList) View() string {
	maxW := max(wl.width, 20)
	lines := wl.filterLines(maxW)

	if len(wl.filtered) == 0 {
		for _, el := range wrapStringClean(wl.EmptyText, maxW) {
			lines = append(lines, wl.theme.Muted.Render(el))
		}
		return strings.Join(lines, "\n")
	}

	allLines, lineOwner, allBlocks, _ := wl.renderAllBlocks(maxW)
	visH := max(wl.height-len(lines), 1)
	totalLines := len(allLines)

	if totalLines <= visH {
		wl.markVisibleLines(allLines, lineOwner, 0, totalLines, maxW)
		lines = append(lines, allLines...)
		return strings.Join(lines, "\n")
	}

	listH := max(visH-1, 1)
	offset := wl.computeLineOffset(maxW, totalLines, allBlocks)
	end := min(offset+listH, totalLines)

	visible := slices.Clone(allLines[offset:end])
	visibleOwners := lineOwner[offset:end]
	if visH == 1 && len(visible) == 1 {
		if ind := scrollIndicatorText(wl.theme, offset, 1, totalLines); ind != "" && lipgloss.Width(ind)+4 <= maxW {
			indRendered := wl.theme.Muted.Render(ind)
			availForRow := maxW - lipgloss.Width(ind) - 2
			row := visible[0]
			if lipgloss.Width(row) > availForRow {
				row = tui.Truncate(row, availForRow)
			}
			gap := strings.Repeat(" ", max(maxW-lipgloss.Width(row)-lipgloss.Width(ind), 2))
			visible[0] = row + gap + indRendered
		}
		wl.markVisibleLines(visible, visibleOwners, 0, len(visible), maxW)
		lines = append(lines, visible...)
		return strings.Join(lines, "\n")
	}
	wl.markVisibleLines(visible, visibleOwners, 0, len(visible), maxW)
	lines = append(lines, visible...)

	if ind := scrollIndicatorText(wl.theme, offset, end-offset, totalLines); ind != "" {
		indRendered := wl.theme.Muted.Render(ind)
		pad := max(maxW-lipgloss.Width(ind), 0)
		lines = append(lines, strings.Repeat(" ", pad)+indRendered)
	}
	return strings.Join(lines, "\n")
}

func (wl wrappedList) markVisibleLines(visible []string, owners []int, start, end, maxW int) {
	if zone.DefaultManager == nil || wl.zonePrefix == "" || maxW < 24 {
		return
	}
	marked := make(map[int]bool)
	for i := start; i < end; i++ {
		fIdx := owners[i]
		if fIdx < 0 || marked[fIdx] || !wl.isSelectable(fIdx) {
			continue
		}
		marked[fIdx] = true
		visible[i] = zone.Mark(wl.zonePrefix+strconv.Itoa(fIdx), visible[i])
	}
}

func (wl wrappedList) renderAllBlocks(maxW int) (allLines []string, lineOwner []int, blocks []itemRenderBlock, _ []itemRenderBlock) {
	titlePadW, checkPadW := wl.computePadWidths(maxW)
	blocks = make([]itemRenderBlock, len(wl.filtered))

	for i, origIdx := range wl.filtered {
		it := wl.items[origIdx]
		rendered := wl.renderItemLines(i, it, maxW, titlePadW, checkPadW)
		start := len(allLines)
		allLines = append(allLines, rendered...)
		for range rendered {
			lineOwner = append(lineOwner, i)
		}
		blocks[i] = itemRenderBlock{
			filteredIdx: i,
			startLine:   start,
			endLine:     len(allLines),
		}
	}
	return allLines, lineOwner, blocks, blocks
}

func (wl wrappedList) renderItemLines(filteredIdx int, it tui.ListItem, maxW, titlePadW, checkPadW int) []string {
	isCursor := !wl.HideCursor && !it.NonSelectable && filteredIdx == wl.cursor

	cursorPlain := "  "
	cursorStyled := "  "
	if isCursor {
		cursorPlain = tui.CursorGlyph
		cursorStyled = wl.theme.Cursor.Render(tui.CursorGlyph)
	}

	checkPlain := ""
	checkStyled := ""
	if it.Checkable {
		box := "[ ]"
		if it.Selected {
			box = "[x]"
		}
		checkPlain = box + " "
		switch {
		case wl.theme.NoColor:
			checkStyled = checkPlain
		case it.Locked:
			checkStyled = wl.theme.Muted.Render(box) + " "
		case it.Selected:
			checkStyled = wl.theme.StatusOK.Render("[x]") + " "
		default:
			checkStyled = wl.theme.Muted.Render("[ ]") + " "
		}
	} else if checkPadW > 0 {
		checkPlain = strings.Repeat(" ", checkPadW)
		checkStyled = checkPlain
	}

	itemPrefixPlain := it.Prefix
	itemPrefixStyled := itemPrefixPlain
	if !wl.theme.NoColor && itemPrefixPlain != "" {
		itemPrefixStyled = wl.theme.Muted.Render(itemPrefixPlain)
	}

	leadW := lipgloss.Width(cursorPlain + checkPlain + itemPrefixPlain)
	contPlain := treeContinuationPrefix(cursorPlain, checkPlain, itemPrefixPlain)
	contStyled := contPlain
	if !wl.theme.NoColor && itemPrefixPlain != "" {
		contStyled = strings.Repeat(" ", lipgloss.Width(cursorPlain+checkPlain)) + wl.theme.Muted.Render(treePipesOnly(itemPrefixPlain))
	}

	availW := max(maxW-leadW, 8)
	titleStyle := wl.titleStyle(isCursor, it.Locked, it.NonSelectable)

	badgePlain := ""
	if it.Badge != "" {
		badgePlain = "[" + it.Badge + "]"
	}
	badgeW := lipgloss.Width(badgePlain)

	desc := ""
	if !wl.HideDescription {
		desc = tui.SanitizeText(strings.TrimSpace(it.Description))
	}
	appendInlineAndWrappedDesc := func(row string, rowPlainW int) []string {
		if desc == "" {
			return []string{row}
		}
		if wl.theme.NoColor {
			remW := maxW - rowPlainW
			if remW >= 18 {
				chunk, rest := takeWrappedSegment(" — "+desc, remW)
				if len(strings.TrimSpace(strings.TrimPrefix(chunk, " —"))) >= 4 {
					styledRow := wl.styleContAppend(isCursor, it, row, chunk)
					out := []string{styledRow}
					out = append(out, wl.renderDescriptionLines(tui.ListItem{Description: strings.TrimSpace(rest)}, contStyled+"  ", maxW)...)
					return out
				}
			}
			out := []string{row}
			out = append(out, wl.renderDescriptionLines(it, contStyled, maxW)...)
			return out
		}
		remW := maxW - rowPlainW
		if remW >= 18 {
			chunk, rest := takeWrappedSegment(" — "+desc, remW)
			if len(strings.TrimSpace(strings.TrimPrefix(chunk, " —"))) >= 4 {
				out := []string{row + wl.theme.Muted.Render(chunk)}
				out = append(out, wl.renderDescriptionLines(tui.ListItem{Description: strings.TrimSpace(rest)}, contStyled+"  ", maxW)...)
				return out
			}
		}
		out := []string{row}
		out = append(out, wl.renderDescriptionLines(it, contStyled, maxW)...)
		return out
	}

	// Fast single-line layout when title + padding + badge fit cleanly within maxW.
	titleW := lipgloss.Width(it.Title)
	if badgePlain == "" && titleW <= availW {
		row := wl.styleLine(isCursor, it, cursorStyled, cursorPlain, checkStyled, checkPlain, itemPrefixStyled, itemPrefixPlain, titleStyle, it.Title, "", "")
		return appendInlineAndWrappedDesc(row, leadW+titleW)
	}

	if badgePlain != "" && titleW+wl.minBadgeGap()+badgeW <= availW {
		padW := wl.computeBadgePad(it.Title, itemPrefixPlain, titlePadW, leadW, badgeW, maxW)
		pad := strings.Repeat(" ", padW)
		badgeStyled := wl.renderBadge(it.Badge, it.Locked, isCursor)
		row := wl.styleLine(isCursor, it, cursorStyled, cursorPlain, checkStyled, checkPlain, itemPrefixStyled, itemPrefixPlain, titleStyle, it.Title, pad, badgeStyled)
		return appendInlineAndWrappedDesc(row, leadW+titleW+padW+badgeW)
	}

	// Multi-line wrapped title (and badge) without ellipsis truncation.
	wrappedTitle := wrapStringClean(it.Title, availW)
	if len(wrappedTitle) == 0 {
		wrappedTitle = []string{""}
	}

	var lines []string
	var lastRowPlainW int
	badgePlacedInline := false
	for i, seg := range wrappedTitle {
		isLast := i == len(wrappedTitle)-1
		if i == 0 {
			if isLast && badgePlain != "" && lipgloss.Width(seg)+wl.minBadgeGap()+badgeW <= availW {
				padW := wl.computeBadgePad(seg, itemPrefixPlain, titlePadW, leadW, badgeW, maxW)
				pad := strings.Repeat(" ", padW)
				badgeStyled := wl.renderBadge(it.Badge, it.Locked, isCursor)
				lines = append(lines, wl.styleLine(isCursor, it, cursorStyled, cursorPlain, checkStyled, checkPlain, itemPrefixStyled, itemPrefixPlain, titleStyle, seg, pad, badgeStyled))
				lastRowPlainW = leadW + lipgloss.Width(seg) + padW + badgeW
				badgePlain = ""
				badgePlacedInline = true
			} else {
				lines = append(lines, wl.styleLine(isCursor, it, cursorStyled, cursorPlain, checkStyled, checkPlain, itemPrefixStyled, itemPrefixPlain, titleStyle, seg, "", ""))
				lastRowPlainW = leadW + lipgloss.Width(seg)
			}
			continue
		}

		contW := max(maxW-lipgloss.Width(contPlain), 8)
		if isLast && badgePlain != "" && lipgloss.Width(seg)+wl.minBadgeGap()+badgeW <= contW {
			padW := wl.minBadgeGap()
			if titlePadW > 0 && lipgloss.Width(contPlain)+lipgloss.Width(seg)+padW+badgeW <= maxW {
				// Align to badge column if continuation fits before it.
				curCol := lipgloss.Width(contPlain) + lipgloss.Width(seg)
				badgeCol := lipgloss.Width(cursorPlain+checkPlain) + titlePadW
				if badgeCol-curCol >= padW && badgeCol+badgeW <= maxW {
					padW = badgeCol - curCol
				}
			}
			pad := strings.Repeat(" ", padW)
			badgeStyled := wl.renderBadge(it.Badge, it.Locked, isCursor)
			lines = append(lines, wl.styleContLine(isCursor, it, contStyled, contPlain, titleStyle, seg, pad, badgeStyled))
			lastRowPlainW = lipgloss.Width(contPlain) + lipgloss.Width(seg) + padW + badgeW
			badgePlain = ""
			badgePlacedInline = true
			continue
		}
		lines = append(lines, wl.styleContLine(isCursor, it, contStyled, contPlain, titleStyle, seg, "", ""))
		lastRowPlainW = lipgloss.Width(contPlain) + lipgloss.Width(seg)
	}

	if badgePlain != "" {
		badgeIndent := contPlain + "  "
		badgeIndentStyled := contStyled + "  "
		if lipgloss.Width(badgeIndent)+badgeW <= maxW {
			lines = append(lines, badgeIndentStyled+wl.renderBadge(it.Badge, it.Locked, isCursor))
			lastRowPlainW = lipgloss.Width(badgeIndent) + badgeW
			badgePlacedInline = true
		} else {
			lines = append(lines, wl.renderWrappedBadgeLines(it.Badge, it.Locked, isCursor, badgeIndentStyled, badgeIndent, maxW)...)
			lastRowPlainW = maxW
		}
	}

	if desc != "" {
		if badgePlacedInline || len(wrappedTitle) == 1 {
			tail := lines[len(lines)-1]
			lines = append(lines[:len(lines)-1], appendInlineAndWrappedDesc(tail, lastRowPlainW)...)
		} else {
			lines = append(lines, wl.renderDescriptionLines(it, contStyled, maxW)...)
		}
	}
	return lines
}

func (wl wrappedList) styleContAppend(isCursor bool, it tui.ListItem, lineRendered, suffix string) string {
	if suffix == "" {
		return lineRendered
	}
	switch {
	case isCursor:
		return lineRendered + wl.theme.Cursor.Render(suffix)
	case it.Locked || it.NonSelectable:
		return lineRendered + wl.theme.Muted.Render(suffix)
	default:
		return lineRendered + wl.theme.Text.Render(suffix)
	}
}

func (wl wrappedList) minBadgeGap() int {
	if wl.AlignBadgesAcrossAll {
		return 2
	}
	return 1
}

func (wl wrappedList) computeBadgePad(seg, itemPrefixPlain string, titlePadW, leadW, badgeW, maxW int) int {
	padW := wl.minBadgeGap()
	if titlePadW > 0 {
		curLabelW := lipgloss.Width(itemPrefixPlain) + lipgloss.Width(seg)
		if titlePadW > curLabelW && leadW-lipgloss.Width(itemPrefixPlain)+titlePadW+badgeW <= maxW {
			padW = max(titlePadW-curLabelW, padW)
		}
	}
	return padW
}

func (wl wrappedList) renderDescriptionLines(it tui.ListItem, contStyled string, maxW int) []string {
	if wl.HideDescription || strings.TrimSpace(it.Description) == "" {
		return nil
	}
	indentW := lipgloss.Width(contStyled)
	descBudget := max(maxW-indentW, 12)
	wrapped := wrapStringClean(tui.SanitizeText(it.Description), descBudget)
	out := make([]string, 0, len(wrapped))
	for _, dl := range wrapped {
		if wl.theme.NoColor {
			out = append(out, wl.theme.Muted.Render(strings.Repeat(" ", indentW)+dl))
		} else {
			out = append(out, contStyled+wl.theme.Muted.Render(dl))
		}
	}
	return out
}

func (wl wrappedList) styleLine(
	isCursor bool,
	it tui.ListItem,
	cursorStyled, cursorPlain string,
	checkStyled, checkPlain string,
	itemPrefixStyled, itemPrefixPlain string,
	titleStyle lipgloss.Style,
	titleText, pad, badgeStyled string,
) string {
	if wl.theme.NoColor {
		raw := cursorPlain + checkPlain + itemPrefixPlain + titleText + pad + badgeStyled
		switch {
		case isCursor:
			return wl.theme.Cursor.Render(raw)
		case it.Locked || it.NonSelectable:
			return wl.theme.Muted.Render(raw)
		default:
			return wl.theme.Text.Render(raw)
		}
	}
	return cursorStyled + checkStyled + itemPrefixStyled + titleStyle.Render(titleText) + pad + badgeStyled
}

func (wl wrappedList) styleContLine(
	isCursor bool,
	it tui.ListItem,
	contStyled, contPlain string,
	titleStyle lipgloss.Style,
	seg, pad, badgeStyled string,
) string {
	if wl.theme.NoColor {
		raw := contPlain + seg + pad + badgeStyled
		switch {
		case isCursor:
			return wl.theme.Cursor.Render(raw)
		case it.Locked || it.NonSelectable:
			return wl.theme.Muted.Render(raw)
		default:
			return wl.theme.Text.Render(raw)
		}
	}
	return contStyled + titleStyle.Render(seg) + pad + badgeStyled
}

func (wl wrappedList) titleStyle(isCursor, locked, nonSelectable bool) lipgloss.Style {
	switch {
	case isCursor:
		return wl.theme.Cursor
	case locked || nonSelectable:
		return wl.theme.Muted
	default:
		return wl.theme.Title
	}
}

func (wl wrappedList) renderBadge(badge string, locked, isCursor bool) string {
	if badge == "" {
		return ""
	}
	if wl.theme.NoColor {
		return "[" + badge + "]"
	}
	if !strings.Contains(badge, "] [") {
		return wl.badgeStyle(badge, locked).Render("[" + badge + "]")
	}
	pills := strings.Split(badge, "] [")
	styled := make([]string, 0, len(pills))
	for _, p := range pills {
		styled = append(styled, wl.badgeStyle(p, locked).Render("["+p+"]"))
	}
	_ = isCursor
	return strings.Join(styled, " ")
}

func (wl wrappedList) renderWrappedBadgeLines(badge string, locked, isCursor bool, indentStyled, indentPlain string, maxW int) []string {
	pills := strings.Split(badge, "] [")
	availW := max(maxW-lipgloss.Width(indentPlain), 8)
	var out []string
	curStyled := ""
	curW := 0
	flush := func() {
		if curStyled != "" {
			if wl.theme.NoColor {
				out = append(out, wl.styleContLine(isCursor, tui.ListItem{Locked: locked}, indentStyled, indentPlain, wl.theme.Muted, curStyled, "", ""))
			} else {
				out = append(out, indentStyled+curStyled)
			}
			curStyled = ""
			curW = 0
		}
	}
	for _, p := range pills {
		tokenPlain := "[" + p + "]"
		tokenW := lipgloss.Width(tokenPlain)
		tokenStyled := tokenPlain
		if !wl.theme.NoColor {
			tokenStyled = wl.badgeStyle(p, locked).Render(tokenPlain)
		}
		if tokenW > availW {
			flush()
			for _, wlPart := range wrapStringClean(tokenPlain, availW) {
				if wl.theme.NoColor {
					out = append(out, wl.styleContLine(isCursor, tui.ListItem{Locked: locked}, indentStyled, indentPlain, wl.theme.Muted, wlPart, "", ""))
				} else {
					out = append(out, indentStyled+wl.badgeStyle(p, locked).Render(wlPart))
				}
			}
			continue
		}
		switch {
		case curW == 0:
			curStyled = tokenStyled
			curW = tokenW
		case curW+1+tokenW <= availW:
			curStyled += " " + tokenStyled
			curW += 1 + tokenW
		default:
			flush()
			curStyled = tokenStyled
			curW = tokenW
		}
	}
	flush()
	return out
}

func (wl wrappedList) badgeStyle(badge string, locked bool) lipgloss.Style {
	low := strings.ToLower(badge)
	switch {
	case locked || strings.Contains(low, "locked") || low == "builtin" || low == "baseline":
		return wl.theme.Muted
	case strings.Contains(low, "staged -") || strings.Contains(low, "deni") || strings.Contains(low, "deny") || strings.Contains(low, "untrusted") || strings.Contains(low, "error") || strings.Contains(low, "high access") || low == "unset":
		return wl.theme.StatusErr
	case strings.Contains(low, "staged") || strings.Contains(low, "override") || strings.Contains(low, "write") || strings.Contains(low, "writable") || low == "rw" || strings.Contains(low, "warn") || low == "env":
		return wl.theme.StatusWarn
	case strings.Contains(low, "active") || strings.Contains(low, "current") || strings.Contains(low, "selected") || strings.Contains(low, "trusted") || strings.Contains(low, "on path") || low == "exposed":
		return wl.theme.StatusOK
	default:
		return wl.theme.StatusInfo
	}
}

func (wl wrappedList) computePadWidths(maxW int) (titlePadW, checkPadW int) {
	if !wl.AlignBadgesAcrossAll {
		if maxW < 28 {
			return 0, 0
		}
		maxBadgeW := 0
		maxLabelW := 0
		hasBadge := false
		hasCheckable := false
		hasNonCheckable := false
		for _, idx := range wl.filtered {
			it := wl.items[idx]
			if it.Badge != "" {
				hasBadge = true
				if bw := lipgloss.Width("[" + it.Badge + "]"); bw > maxBadgeW {
					maxBadgeW = bw
				}
			}
			if it.Checkable {
				hasCheckable = true
			} else {
				hasNonCheckable = true
			}
			if lw := lipgloss.Width(it.Prefix) + lipgloss.Width(it.Title); lw > maxLabelW && lw <= maxW/2 {
				maxLabelW = lw
			}
		}
		if !hasBadge || maxLabelW == 0 {
			return 0, 0
		}
		if hasCheckable && hasNonCheckable {
			checkPadW = 4
		}
		checkReserve := 0
		if hasCheckable {
			checkReserve = 4
		}
		maxAllowed := max(maxW-2-checkReserve-maxBadgeW-2, 10)
		return min(maxLabelW+1, maxAllowed), checkPadW
	}

	maxBadgeW := 0
	maxLabelW := 0
	hasCheckable := false
	hasNonCheckable := false
	for _, it := range wl.items {
		if it.Badge == "" {
			continue
		}
		if bw := lipgloss.Width(" [" + it.Badge + "]"); bw > maxBadgeW {
			maxBadgeW = bw
		}
		if lw := lipgloss.Width(it.Prefix) + lipgloss.Width(it.Title); lw > maxLabelW {
			maxLabelW = lw
		}
		if it.Checkable {
			hasCheckable = true
		} else {
			hasNonCheckable = true
		}
	}
	if maxBadgeW == 0 {
		return 0, 0
	}
	checkReserve := 0
	if hasCheckable {
		checkReserve = 4
		if hasNonCheckable {
			checkPadW = 4
		}
	}
	maxAllowed := max(maxW-2-checkReserve-maxBadgeW, 8)
	gap := 1
	if maxAllowed > 12 {
		gap = 2
	}
	return min(maxLabelW+gap, maxAllowed), checkPadW
}

func treeContinuationPrefix(cursorPlain, checkPlain, itemPrefix string) string {
	if itemPrefix == "" {
		return strings.Repeat(" ", lipgloss.Width(cursorPlain+checkPlain))
	}
	return strings.Repeat(" ", lipgloss.Width(cursorPlain+checkPlain)) + treePipesOnly(itemPrefix)
}

func treePipesOnly(prefix string) string {
	var b strings.Builder
	b.Grow(len(prefix))
	for _, r := range prefix {
		switch r {
		case '├':
			b.WriteRune('│')
		case '└', '─':
			b.WriteByte(' ')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
