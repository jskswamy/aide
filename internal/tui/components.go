package tui

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"
)

var (
	initZoneOnce sync.Once
	zoneSeq      uint64
)

// EnsureZoneManager initializes bubblezone's global manager once.
func EnsureZoneManager() {
	initZoneOnce.Do(func() {
		if zone.DefaultManager == nil {
			zone.NewGlobal()
		}
	})
}

// TabItem describes one selectable tab in a TabBar.
type TabItem struct {
	ID       string
	Label    string
	Shortcut string
	Badge    string
}

// TabBar renders a horizontal tab strip and tracks active tab selection.
type TabBar struct {
	theme      Theme
	items      []TabItem
	active     int
	zonePrefix string
}

// NewTabBar constructs a TabBar with the first tab selected.
func NewTabBar(theme Theme, items []TabItem) TabBar {
	EnsureZoneManager()
	return TabBar{
		theme:      theme,
		items:      slices.Clone(items),
		zonePrefix: fmt.Sprintf("tb-%d-", atomic.AddUint64(&zoneSeq, 1)),
	}
}

// SetTheme updates the TabBar's theme.
func (tb *TabBar) SetTheme(theme Theme) {
	tb.theme = theme
}

// SetItems replaces the tab items while clamping the active index.
func (tb *TabBar) SetItems(items []TabItem) {
	tb.items = slices.Clone(items)
	if len(tb.items) == 0 {
		tb.active = 0
		return
	}
	if tb.active >= len(tb.items) {
		tb.active = len(tb.items) - 1
	}
}

// Next advances to the next tab, wrapping around.
func (tb *TabBar) Next() {
	if len(tb.items) == 0 {
		return
	}
	tb.active = (tb.active + 1) % len(tb.items)
}

// Prev moves to the previous tab, wrapping around.
func (tb *TabBar) Prev() {
	if len(tb.items) == 0 {
		return
	}
	tb.active = (tb.active - 1 + len(tb.items)) % len(tb.items)
}

// Select activates the tab at idx if in bounds.
func (tb *TabBar) Select(idx int) {
	if idx < 0 || idx >= len(tb.items) {
		return
	}
	tb.active = idx
}

// SelectByID activates the tab whose ID matches id.
func (tb *TabBar) SelectByID(id string) bool {
	for i, it := range tb.items {
		if it.ID == id {
			tb.active = i
			return true
		}
	}
	return false
}

// ActiveIndex returns the currently selected tab index.
func (tb TabBar) ActiveIndex() int {
	return tb.active
}

// ActiveItem returns the currently selected TabItem.
func (tb TabBar) ActiveItem() (TabItem, bool) {
	if tb.active < 0 || tb.active >= len(tb.items) {
		return TabItem{}, false
	}
	return tb.items[tb.active], true
}

// HandleMouse activates any tab clicked with the left mouse button.
func (tb *TabBar) HandleMouse(msg tea.MouseMsg) (int, bool) {
	mc, ok := msg.(tea.MouseClickMsg)
	if !ok || mc.Button != tea.MouseLeft || zone.DefaultManager == nil || tb.zonePrefix == "" {
		return -1, false
	}
	for i := range tb.items {
		if zone.Get(tb.zonePrefix + strconv.Itoa(i)).InBounds(mc) {
			tb.active = i
			return i, true
		}
	}
	return -1, false
}

// View renders the tab bar to fit within width columns.
func (tb TabBar) View(width int) string {
	if len(tb.items) == 0 {
		return ""
	}
	maxW := max(width, 20)

	markTab := func(i int, rendered string) string {
		if zone.DefaultManager != nil && tb.zonePrefix != "" {
			return zone.Mark(tb.zonePrefix+strconv.Itoa(i), rendered)
		}
		return rendered
	}

	renderTabs := func(activeStyle, inactiveStyle lipgloss.Style, shorten func(string) string, sep string) string {
		parts := make([]string, 0, len(tb.items))
		for i, it := range tb.items {
			label := shorten(it.Label)
			text := label
			if it.Shortcut != "" {
				text = it.Shortcut + ":" + label
			}
			if it.Badge != "" {
				text += " " + tb.theme.TabBadge.Render("["+it.Badge+"]")
			}
			var rendered string
			switch {
			case tb.theme.NoColor && i == tb.active:
				rendered = "[" + text + "]"
			case tb.theme.NoColor:
				rendered = " " + text + " "
			case i == tb.active:
				rendered = activeStyle.Render(text)
			default:
				rendered = inactiveStyle.Render(text)
			}
			parts = append(parts, markTab(i, rendered))
		}
		return strings.Join(parts, sep)
	}

	identity := func(s string) string { return s }

	// Tier 1: Full labels with default padding.
	if line := renderTabs(tb.theme.TabActive, tb.theme.TabInactive, identity, " "); lipgloss.Width(line) <= maxW {
		return line
	}

	// Tier 2 (Medium — fits 64..84 cols): zero-padding styles, full or slightly shortened labels.
	actNoPad := tb.theme.TabActive.Padding(0, 0)
	inactNoPad := tb.theme.TabInactive.Padding(0, 0)
	shortMed := func(s string) string {
		return strings.ReplaceAll(s, " & Doctor", "")
	}
	for _, attempt := range []struct {
		shorten func(string) string
		sep     string
	}{
		{identity, "  "},
		{identity, " "},
		{shortMed, "  "},
		{shortMed, " "},
	} {
		if line := renderTabs(actNoPad, inactNoPad, attempt.shorten, attempt.sep); lipgloss.Width(line) <= maxW {
			return line
		}
	}

	// Tier 3 (Compact — fits 44..63 cols): shorten labels > 8 runes with zero-padding.
	shortCompact := func(s string) string {
		if utf8.RuneCountInString(s) > 8 {
			return Truncate(s, 8)
		}
		return s
	}
	if line := renderTabs(actNoPad, inactNoPad, shortCompact, " "); lipgloss.Width(line) <= maxW {
		return line
	}

	// Tier 4 (Very narrow < 44 cols): numeric shortcut fallback.
	rawParts := make([]string, 0, len(tb.items))
	markedParts := make([]string, 0, len(tb.items))
	for i, it := range tb.items {
		label := it.Shortcut
		if label == "" {
			label = fmt.Sprintf("%d", i+1)
		}
		var rendered string
		if i == tb.active {
			label += ":" + Truncate(it.Label, max(maxW/3, 6))
			rendered = tb.theme.TabActive.Render(label)
		} else {
			rendered = tb.theme.TabInactive.Render(label)
		}
		rawParts = append(rawParts, rendered)
		markedParts = append(markedParts, markTab(i, rendered))
	}
	if line := strings.Join(markedParts, " "); lipgloss.Width(line) <= maxW {
		return line
	}
	return Truncate(strings.Join(rawParts, " "), maxW)
}

// ListItem represents an item in a FilterList.
type ListItem struct {
	ID            string
	Prefix        string
	Title         string
	Description   string
	Badge         string
	SearchText    string
	Locked        bool
	Selected      bool
	Checkable     bool
	NonSelectable bool
	Meta          any
}

// FilterList is a scrollable, `/` filterable list widget safe down to 40x12.
type FilterList struct {
	theme                Theme
	items                []ListItem
	filtered             []int // indices into items
	cursor               int
	offset               int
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

// NewFilterList creates a FilterList initialized with items.
func NewFilterList(theme Theme, items []ListItem) FilterList {
	EnsureZoneManager()
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter..."
	theme.ApplyTextInputStyles(&ti)
	fl := FilterList{
		theme:       theme,
		items:       slices.Clone(items),
		width:       60,
		height:      8,
		filterInput: ti,
		EmptyText:   "(none)",
		zonePrefix:  fmt.Sprintf("fl-%d-", atomic.AddUint64(&zoneSeq, 1)),
	}
	fl.rebuildFiltered()
	fl.clampCursor()
	return fl
}

// SetTheme updates the widget's theme.
func (fl *FilterList) SetTheme(theme Theme) {
	fl.theme = theme
	fl.theme.ApplyTextInputStyles(&fl.filterInput)
}

// SetSize updates the list's viewport dimensions.
func (fl *FilterList) SetSize(width, height int) {
	fl.width = max(width, 20)
	fl.height = max(height, 1)
	fl.filterInput.SetWidth(max(fl.width-6, 10))
	fl.ensureVisible()
}

// SetItems replaces the underlying items while preserving filter text and clamping cursor.
func (fl *FilterList) SetItems(items []ListItem) {
	var currentID string
	if sel, ok := fl.SelectedItem(); ok {
		currentID = sel.ID
	}
	fl.items = slices.Clone(items)
	fl.rebuildFiltered()
	if currentID != "" {
		for idx, origIdx := range fl.filtered {
			if fl.items[origIdx].ID == currentID && !fl.items[origIdx].NonSelectable {
				fl.cursor = idx
				break
			}
		}
	}
	fl.clampCursor()
}

// SelectByID moves the cursor to the first selectable filtered item matching id.
func (fl *FilterList) SelectByID(id string) bool {
	for idx, origIdx := range fl.filtered {
		if fl.items[origIdx].ID == id && !fl.items[origIdx].NonSelectable {
			fl.cursor = idx
			fl.ensureVisible()
			return true
		}
	}
	return false
}

// Items returns a copy of all items.
func (fl FilterList) Items() []ListItem {
	return slices.Clone(fl.items)
}

// FilteredItems returns the items currently visible under the active filter.
func (fl FilterList) FilteredItems() []ListItem {
	out := make([]ListItem, len(fl.filtered))
	for i, idx := range fl.filtered {
		out[i] = fl.items[idx]
	}
	return out
}

// Cursor returns the current cursor index within FilteredItems.
func (fl FilterList) Cursor() int {
	return fl.cursor
}

// SetCursor moves the cursor within bounds, snapping to a selectable item.
func (fl *FilterList) SetCursor(idx int) {
	fl.cursor = idx
	fl.clampCursor()
}

// SelectedItem returns the currently highlighted ListItem.
func (fl FilterList) SelectedItem() (ListItem, bool) {
	if !fl.isSelectable(fl.cursor) {
		return ListItem{}, false
	}
	return fl.items[fl.filtered[fl.cursor]], true
}

// IsFiltering reports whether the `/` filter input is actively focused.
func (fl FilterList) IsFiltering() bool {
	return fl.filtering
}

// FilterValue returns the current filter substring.
func (fl FilterList) FilterValue() string {
	return fl.filterInput.Value()
}

// ClearFilter clears any active filter text and exits filter input mode.
func (fl *FilterList) ClearFilter() {
	fl.filtering = false
	fl.filterInput.Blur()
	fl.filterInput.SetValue("")
	fl.rebuildFiltered()
	fl.clampCursor()
}

// Update processes keyboard and mouse input for navigation, filtering, and toggling.
// It returns the updated FilterList, the item toggled (if any), and any tea.Cmd.
func (fl FilterList) Update(msg tea.Msg) (FilterList, *ListItem, tea.Cmd) {
	switch mm := msg.(type) {
	case tea.MouseWheelMsg:
		if fl.filtering {
			fl.filtering = false
			fl.filterInput.Blur()
		}
		switch mm.Button {
		case tea.MouseWheelUp:
			fl.moveCursor(-1)
			return fl, nil, nil
		case tea.MouseWheelDown:
			fl.moveCursor(1)
			return fl, nil, nil
		default:
		}
		return fl, nil, nil
	case tea.MouseClickMsg:
		if fl.filtering {
			fl.filtering = false
			fl.filterInput.Blur()
		}
		if mm.Button == tea.MouseLeft && zone.DefaultManager != nil && fl.zonePrefix != "" {
			end := min(fl.offset+fl.visibleRows(), len(fl.filtered))
			for i := fl.offset; i < end; i++ {
				if zone.Get(fl.zonePrefix + strconv.Itoa(i)).InBounds(mm) {
					if !fl.isSelectable(i) {
						return fl, nil, nil
					}
					wasSelected := fl.cursor == i
					fl.SetCursor(i)
					if wasSelected || fl.items[fl.filtered[i]].Checkable {
						toggled := fl.toggleCurrent()
						return fl, toggled, nil
					}
					return fl, nil, nil
				}
			}
		}
		return fl, nil, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if fl.filtering {
			prev := fl.filterInput.Value()
			var cmd tea.Cmd
			fl.filterInput, cmd = fl.filterInput.Update(msg)
			if fl.filterInput.Value() != prev {
				fl.rebuildFiltered()
				fl.cursor = 0
				fl.offset = 0
				fl.clampCursor()
			}
			return fl, nil, cmd
		}
		return fl, nil, nil
	}

	if fl.filtering {
		switch km.String() {
		case "esc", "ctrl+c":
			fl.ClearFilter()
			return fl, nil, nil
		case "enter":
			fl.filtering = false
			fl.filterInput.Blur()
			return fl, nil, nil
		case "up":
			fl.filtering = false
			fl.filterInput.Blur()
			fl.moveCursor(-1)
			return fl, nil, nil
		case "down":
			fl.filtering = false
			fl.filterInput.Blur()
			fl.moveCursor(1)
			return fl, nil, nil
		default:
			prev := fl.filterInput.Value()
			var cmd tea.Cmd
			fl.filterInput, cmd = fl.filterInput.Update(km)
			if fl.filterInput.Value() != prev {
				fl.rebuildFiltered()
				fl.cursor = 0
				fl.offset = 0
				fl.clampCursor()
			}
			return fl, nil, cmd
		}
	}

	switch km.String() {
	case "up", "k":
		fl.moveCursor(-1)
	case "down", "j":
		fl.moveCursor(1)
	case "pgup":
		fl.moveCursor(-max(fl.visibleRows()-1, 1))
	case "pgdown":
		fl.moveCursor(max(fl.visibleRows()-1, 1))
	case "ctrl+u":
		fl.moveCursor(-max(fl.visibleRows()/2, 1))
	case "ctrl+d":
		fl.moveCursor(max(fl.visibleRows()/2, 1))
	case "space", " ", "enter":
		if toggled := fl.toggleCurrent(); toggled != nil {
			return fl, toggled, nil
		}
	case "g":
		fl.SetCursor(0)
	case "G":
		if last := fl.lastSelectable(); last >= 0 {
			fl.SetCursor(last)
		} else {
			fl.SetCursor(max(len(fl.filtered)-1, 0))
		}
	case "/":
		fl.filtering = true
		cmd := fl.filterInput.Focus()
		return fl, nil, cmd
	}
	return fl, nil, nil
}

func (fl FilterList) isSelectable(filteredIdx int) bool {
	return filteredIdx >= 0 && filteredIdx < len(fl.filtered) && !fl.items[fl.filtered[filteredIdx]].NonSelectable
}

func (fl FilterList) lastSelectable() int {
	for i := len(fl.filtered) - 1; i >= 0; i-- {
		if fl.isSelectable(i) {
			return i
		}
	}
	return -1
}

func (fl FilterList) nearestSelectable(idx, dir int) int {
	if len(fl.filtered) == 0 {
		return -1
	}
	idx = min(max(idx, 0), len(fl.filtered)-1)
	if fl.isSelectable(idx) {
		return idx
	}
	if dir < 0 {
		for i := idx - 1; i >= 0; i-- {
			if fl.isSelectable(i) {
				return i
			}
		}
		for i := idx + 1; i < len(fl.filtered); i++ {
			if fl.isSelectable(i) {
				return i
			}
		}
		return -1
	}
	for i := idx + 1; i < len(fl.filtered); i++ {
		if fl.isSelectable(i) {
			return i
		}
	}
	for i := idx - 1; i >= 0; i-- {
		if fl.isSelectable(i) {
			return i
		}
	}
	return -1
}

func (fl *FilterList) toggleCurrent() *ListItem {
	if !fl.isSelectable(fl.cursor) {
		return nil
	}
	idx := fl.filtered[fl.cursor]
	it := &fl.items[idx]
	if it.Checkable && !it.Locked {
		it.Selected = !it.Selected
	}
	cp := *it
	return &cp
}

func (fl *FilterList) moveCursor(delta int) {
	if len(fl.filtered) == 0 {
		fl.cursor = 0
		fl.offset = 0
		return
	}
	switch delta {
	case 1:
		for i := fl.cursor + 1; i < len(fl.filtered); i++ {
			if fl.isSelectable(i) {
				fl.cursor = i
				break
			}
		}
	case -1:
		for i := fl.cursor - 1; i >= 0; i-- {
			if fl.isSelectable(i) {
				fl.cursor = i
				break
			}
		}
	default:
		target := min(max(fl.cursor+delta, 0), len(fl.filtered)-1)
		dir := 1
		if delta < 0 {
			dir = -1
		}
		if next := fl.nearestSelectable(target, dir); next >= 0 {
			fl.cursor = next
		}
	}
	fl.clampCursor()
}

func (fl *FilterList) clampCursor() {
	if len(fl.filtered) == 0 {
		fl.cursor = 0
		fl.offset = 0
		return
	}
	if fl.cursor < 0 {
		fl.cursor = 0
	}
	if fl.cursor >= len(fl.filtered) {
		fl.cursor = len(fl.filtered) - 1
	}
	if !fl.isSelectable(fl.cursor) {
		if next := fl.nearestSelectable(fl.cursor, 1); next >= 0 {
			fl.cursor = next
		} else {
			fl.cursor = 0
		}
	}
	fl.ensureVisible()
}

func (fl FilterList) visibleRows() int {
	h := max(fl.height, 1)
	if fl.filtering || fl.filterInput.Value() != "" {
		return max(h-1, 1)
	}
	return h
}

func (fl *FilterList) ensureVisible() {
	vis := fl.visibleRows()
	if fl.cursor < fl.offset {
		fl.offset = fl.cursor
	}
	headerStart := fl.cursor
	for headerStart > 0 && !fl.isSelectable(headerStart-1) {
		headerStart--
	}
	headerStart = max(headerStart, fl.cursor-(vis-1))
	if fl.offset > headerStart {
		fl.offset = headerStart
	}
	if fl.cursor >= fl.offset+vis {
		fl.offset = fl.cursor - vis + 1
	}
	if maxOff := max(len(fl.filtered)-vis, 0); fl.offset > maxOff {
		fl.offset = maxOff
	}
	if fl.offset < 0 {
		fl.offset = 0
	}
}

func (fl *FilterList) rebuildFiltered() {
	fl.filtered = fl.filtered[:0]
	if fl.ExternalFilter {
		for i := range fl.items {
			fl.filtered = append(fl.filtered, i)
		}
		return
	}
	q := strings.ToLower(strings.TrimSpace(fl.filterInput.Value()))
	for i, it := range fl.items {
		if q == "" ||
			strings.Contains(strings.ToLower(it.Title), q) ||
			strings.Contains(strings.ToLower(it.SearchText), q) ||
			strings.Contains(strings.ToLower(it.Description), q) ||
			strings.Contains(strings.ToLower(it.Badge), q) ||
			strings.Contains(strings.ToLower(it.ID), q) {
			fl.filtered = append(fl.filtered, i)
		}
	}
}

// View renders the filter input (when active) and visible list rows.
func (fl FilterList) View() string {
	maxW := max(fl.width, 20)
	var lines []string
	if fl.filtering {
		hint := fl.theme.Muted.Render("(Enter/↓:done  Esc:cancel)")
		shortHint := fl.theme.Muted.Render("(Esc)")
		hintW := lipgloss.Width(hint) + 1
		shortHintW := lipgloss.Width(shortHint) + 1
		fi := fl.filterInput
		switch {
		case maxW >= hintW+lipgloss.Width(fi.Prompt)+10:
			FitTextInputWidth(&fi, maxW-hintW)
			lines = append(lines, Truncate(fi.View()+" "+hint, maxW))
		case maxW >= shortHintW+lipgloss.Width(fi.Prompt)+8:
			FitTextInputWidth(&fi, maxW-shortHintW)
			lines = append(lines, Truncate(fi.View()+" "+shortHint, maxW))
		default:
			FitTextInputWidth(&fi, maxW)
			lines = append(lines, Truncate(fi.View(), maxW))
		}
	} else if q := fl.filterInput.Value(); q != "" {
		lines = append(lines, fl.theme.Muted.Render(Truncate("filter: "+q+" (Esc clear)", maxW)))
	}

	if len(fl.filtered) == 0 {
		lines = append(lines, fl.theme.Muted.Render(Truncate(fl.EmptyText, maxW)))
		return strings.Join(lines, "\n")
	}

	vis := fl.visibleRows()
	end := min(fl.offset+vis, len(fl.filtered))
	titlePadW, checkPadW := fl.computePadWidths(maxW, end)

	if fl.theme.NoColor {
		for i := fl.offset; i < end; i++ {
			it := fl.items[fl.filtered[i]]
			isCursor := !fl.HideCursor && !it.NonSelectable && i == fl.cursor
			prefix := "  "
			if isCursor {
				prefix = CursorGlyph
			}
			check := ""
			if it.Checkable {
				if it.Selected {
					check = "[x] "
				} else {
					check = "[ ] "
				}
			}
			badge := ""
			if it.Badge != "" {
				badge = " [" + it.Badge + "]"
			}
			desc := ""
			if !fl.HideDescription && it.Description != "" && maxW >= 48 {
				desc = " — " + it.Description
			}
			var raw string
			if desc == "" && badge != "" {
				if fl.AlignBadgesAcrossAll && titlePadW > 0 {
					prefixW := lipgloss.Width(it.Prefix)
					availTitleW := max(titlePadW-prefixW, 4)
					titleText := Truncate(it.Title, availTitleW)
					pad := ""
					if curW := prefixW + lipgloss.Width(titleText); curW < titlePadW {
						pad = strings.Repeat(" ", titlePadW-curW)
					}
					raw = Truncate(prefix+check+it.Prefix+titleText+pad+badge, maxW)
				} else {
					availTitleW := max(maxW-lipgloss.Width(prefix+check+it.Prefix+badge), 8)
					raw = Truncate(prefix+check+it.Prefix+Truncate(it.Title, availTitleW)+badge, maxW)
				}
			} else {
				raw = Truncate(prefix+check+it.Prefix+it.Title+badge+desc, maxW)
			}
			var rendered string
			switch {
			case isCursor:
				rendered = fl.theme.Cursor.Render(raw)
			case it.Locked || it.NonSelectable:
				rendered = fl.theme.Muted.Render(raw)
			default:
				rendered = fl.theme.Text.Render(raw)
			}
			if zone.DefaultManager != nil && fl.zonePrefix != "" {
				rendered = zone.Mark(fl.zonePrefix+strconv.Itoa(i), rendered)
			}
			lines = append(lines, rendered)
		}
		return strings.Join(lines, "\n")
	}

	for i := fl.offset; i < end; i++ {
		it := fl.items[fl.filtered[i]]
		isCursor := !fl.HideCursor && !it.NonSelectable && i == fl.cursor
		prefix := "  "
		if isCursor {
			prefix = fl.theme.Cursor.Render(CursorGlyph)
		}
		check := ""
		if it.Checkable {
			box := "[ ]"
			if it.Selected {
				box = "[x]"
			}
			switch {
			case it.Locked:
				check = fl.theme.Muted.Render(box) + " "
			case it.Selected:
				check = fl.theme.StatusOK.Render("[x]") + " "
			default:
				check = fl.theme.Muted.Render("[ ]") + " "
			}
		}

		itemPrefixStyled := ""
		itemPrefixW := 0
		if it.Prefix != "" {
			itemPrefixStyled = fl.theme.Muted.Render(it.Prefix)
			itemPrefixW = lipgloss.Width(it.Prefix)
		}

		badgeStyled := ""
		badgeW := 0
		if it.Badge != "" {
			badgeStyled = " " + fl.badgeStyle(it.Badge, it.Locked).Render("["+it.Badge+"]")
			badgeW = lipgloss.Width(badgeStyled)
		}

		hasRowDesc := !fl.HideDescription && it.Description != "" && maxW >= 48
		titleText := it.Title
		itemPadW := titlePadW
		if checkPadW > 0 && !it.Checkable && itemPadW > 0 {
			itemPadW += checkPadW
		}

		if !hasRowDesc && badgeW > 0 {
			var availTitleW int
			if fl.AlignBadgesAcrossAll && itemPadW > 0 {
				availTitleW = max(itemPadW-itemPrefixW, 4)
			} else {
				availTitleW = max(maxW-lipgloss.Width(prefix+check)-itemPrefixW-badgeW, 8)
				itemPadW = min(itemPadW, max(maxW-lipgloss.Width(prefix+check)-badgeW, 0))
			}
			if lipgloss.Width(titleText) > availTitleW {
				titleText = Truncate(titleText, availTitleW)
			}
		}

		pad := ""
		if itemPadW > 0 && (it.Badge != "" || it.Description != "") {
			if curW := itemPrefixW + lipgloss.Width(titleText); curW < itemPadW {
				pad = strings.Repeat(" ", itemPadW-curW)
			}
		}
		var titleStyled string
		switch {
		case isCursor:
			titleStyled = fl.theme.Cursor.Render(titleText)
		case it.Locked || it.NonSelectable:
			titleStyled = fl.theme.Muted.Render(titleText)
		default:
			titleStyled = fl.theme.Title.Render(titleText)
		}

		descStyled := ""
		if hasRowDesc {
			usedW := lipgloss.Width(prefix + check + itemPrefixStyled + titleStyled + pad + badgeStyled)
			if remW := maxW - usedW; remW >= 6 {
				descStyled = fl.theme.Muted.Render(Truncate(" — "+it.Description, remW))
			}
		}

		rendered := Truncate(prefix+check+itemPrefixStyled+titleStyled+pad+badgeStyled+descStyled, maxW)
		if zone.DefaultManager != nil && fl.zonePrefix != "" {
			rendered = zone.Mark(fl.zonePrefix+strconv.Itoa(i), rendered)
		}
		lines = append(lines, rendered)
	}
	return strings.Join(lines, "\n")
}

func (fl FilterList) computePadWidths(maxW, end int) (titlePadW, checkPadW int) {
	if fl.AlignBadgesAcrossAll {
		maxBadgeW := 0
		maxLabelW := 0
		hasCheckable := false
		hasNonCheckable := false
		for _, it := range fl.items {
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
		gap := 0
		if maxAllowed > 12 {
			gap = 1
		}
		return min(maxLabelW+gap, maxAllowed), checkPadW
	}

	if maxW < 24 {
		return 0, 0
	}
	hasDesc := false
	hasBadge := false
	hasCheckable := false
	hasNonCheckable := false
	for i := fl.offset; i < end; i++ {
		it := fl.items[fl.filtered[i]]
		if it.Badge != "" {
			hasBadge = true
		}
		if it.Checkable {
			hasCheckable = true
		} else {
			hasNonCheckable = true
		}
		if !fl.HideDescription && it.Description != "" && maxW >= 54 {
			hasDesc = true
		}
		if w := lipgloss.Width(it.Prefix) + utf8.RuneCountInString(it.Title); w > titlePadW {
			titlePadW = w
		}
	}
	if hasCheckable && hasNonCheckable && hasBadge {
		checkPadW = 4
	}
	switch {
	case hasDesc:
		titlePadW = min(titlePadW, max(maxW/3, 24))
	case hasBadge:
		titlePadW = min(titlePadW, max(maxW-16, 14))
	default:
		titlePadW = 0
	}
	return titlePadW, checkPadW
}

// BadgeStyle maps a list item's badge text and lock state to its semantic Theme style.
func BadgeStyle(theme Theme, badge string, locked bool) lipgloss.Style {
	low := strings.ToLower(badge)
	hasLockedWord := strings.Contains(strings.ReplaceAll(low, "blocked", ""), "locked")
	switch {
	case locked || hasLockedWord || low == "builtin" || low == "baseline":
		return theme.Muted
	case strings.Contains(low, "staged -") || strings.Contains(low, "deni") || strings.Contains(low, "deny") || strings.Contains(low, "untrusted") || strings.Contains(low, "error") || strings.Contains(low, "high access") || low == "unset" || strings.Contains(low, "blocked") || strings.Contains(low, "key missing"):
		return theme.StatusErr
	case strings.Contains(low, "secret") || strings.Contains(low, "staged") || strings.Contains(low, "override") || strings.Contains(low, "write") || strings.Contains(low, "writable") || low == "rw" || strings.Contains(low, "warn") || strings.Contains(low, "! not found") || low == "env" || strings.Contains(low, "read-only"):
		return theme.StatusWarn
	case strings.Contains(low, "active") || strings.Contains(low, "current") || strings.Contains(low, "selected") || strings.Contains(low, "trusted") || strings.Contains(low, "on path") || low == "exposed" || strings.Contains(low, "allowed") || strings.Contains(low, "key saved") || strings.Contains(low, "✓ exists") || strings.Contains(low, "✓ file") || strings.Contains(low, "✓ base exists") || strings.Contains(low, "✓ set"):
		return theme.StatusOK
	default:
		return theme.StatusInfo
	}
}

func (fl FilterList) badgeStyle(badge string, locked bool) lipgloss.Style {
	return BadgeStyle(fl.theme, badge, locked)
}

// SelectorOption describes one option in a Selector widget.
type SelectorOption struct {
	Value string
	Label string
	Hint  string
}

// Selector is a toggle or enum-cycling control.
type Selector struct {
	theme   Theme
	label   string
	options []SelectorOption
	index   int
}

// NewSelector creates a Selector with the given label and options.
func NewSelector(theme Theme, label string, options []SelectorOption) Selector {
	return Selector{
		theme:   theme,
		label:   label,
		options: slices.Clone(options),
	}
}

// SetTheme updates the Selector's theme.
func (s *Selector) SetTheme(theme Theme) {
	s.theme = theme
}

// SetOptions updates available options while trying to preserve the selected value.
func (s *Selector) SetOptions(options []SelectorOption) {
	cur := s.Selected().Value
	s.options = slices.Clone(options)
	s.index = 0
	if cur != "" {
		s.SelectValue(cur)
	}
}

// SelectValue sets the active option to the one matching val.
func (s *Selector) SelectValue(val string) bool {
	for i, opt := range s.options {
		if opt.Value == val {
			s.index = i
			return true
		}
	}
	return false
}

// Selected returns the currently active option.
func (s Selector) Selected() SelectorOption {
	if s.index < 0 || s.index >= len(s.options) {
		return SelectorOption{}
	}
	return s.options[s.index]
}

// Next cycles forward through options.
func (s *Selector) Next() {
	if len(s.options) == 0 {
		return
	}
	s.index = (s.index + 1) % len(s.options)
}

// Prev cycles backward through options.
func (s *Selector) Prev() {
	if len(s.options) == 0 {
		return
	}
	s.index = (s.index - 1 + len(s.options)) % len(s.options)
}

// Update handles left/right/h/l/space/enter key events to cycle options.
func (s Selector) Update(msg tea.Msg) (Selector, bool) {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return s, false
	}
	prev := s.index
	switch km.String() {
	case "left", "h":
		s.Prev()
	case "right", "l", "space", " ", "enter":
		s.Next()
	}
	return s, s.index != prev
}

// View renders the Selector concisely within width columns.
func (s Selector) View(width int) string {
	maxW := max(width, 20)
	if len(s.options) == 0 {
		return s.theme.Muted.Render(Truncate(s.label+": (none)", maxW))
	}
	opt := s.Selected()
	val := opt.Label
	if val == "" {
		val = opt.Value
	}
	if len(s.options) == 2 && (opt.Value == "true" || opt.Value == "false") {
		box := "[ ]"
		if opt.Value == "true" {
			box = "[x]"
		}
		if s.theme.NoColor {
			line := fmt.Sprintf("%s: %s %s", s.label, box, val)
			if opt.Hint != "" && maxW >= 50 {
				line += " (" + opt.Hint + ")"
			}
			return s.theme.Text.Render(Truncate(line, maxW))
		}
		boxStyled := s.theme.Muted.Render("[ ]")
		if opt.Value == "true" {
			boxStyled = s.theme.StatusOK.Render("[x]")
		}
		hintStyled := ""
		if opt.Hint != "" && maxW >= 50 {
			hintStyled = s.theme.Muted.Render(" (" + opt.Hint + ")")
		}
		return Truncate(s.theme.Title.Render(s.label+": ")+boxStyled+" "+s.theme.Title.Render(val)+hintStyled, maxW)
	}

	if s.theme.NoColor {
		line := fmt.Sprintf("%s: < %s >", s.label, val)
		if opt.Hint != "" && maxW >= 54 {
			line += " (" + opt.Hint + ")"
		}
		return s.theme.Text.Render(Truncate(line, maxW))
	}
	hintPart := ""
	if opt.Hint != "" && maxW >= 54 {
		hintPart = " (" + opt.Hint + ")"
	}
	return Truncate(s.theme.Title.Render(s.label+": ")+s.theme.KeyBadge.Render("< "+val+" >")+s.theme.Muted.Render(hintPart), maxW)
}

// KeyValueSubmit reports the result of a KeyValueInput update.
type KeyValueSubmit struct {
	Submitted bool
	Cancelled bool
	Key       string
	Value     string
}

// KeyValueInput wraps one or two bubbles/textinput models with inline
// validation, optional directory autosuggest, and theme-aware rendering.
type KeyValueInput struct {
	theme     Theme
	dual      bool
	pathMode  bool
	focusKey  bool
	active    bool
	width     int
	keyIn     textinput.Model
	valIn     textinput.Model
	dir       DirInput
	errMsg    string
	HideHints bool
	Validate  func(key, val string) error
}

// NewKeyValueInput constructs a KeyValueInput.
func NewKeyValueInput(theme Theme) KeyValueInput {
	ki := textinput.New()
	vi := textinput.New()
	theme.ApplyTextInputStyles(&ki)
	theme.ApplyTextInputStyles(&vi)
	return KeyValueInput{
		theme: theme,
		keyIn: ki,
		valIn: vi,
	}
}

// SetTheme updates the widget's theme.
func (kv *KeyValueInput) SetTheme(theme Theme) {
	kv.theme = theme
	kv.theme.ApplyTextInputStyles(&kv.keyIn)
	kv.theme.ApplyTextInputStyles(&kv.valIn)
	kv.dir.SetTheme(theme)
}

// SetWidth configures input display width.
func (kv *KeyValueInput) SetWidth(w int) {
	kv.width = w
	kv.syncInputWidths()
	kv.dir.SetWidth(w)
}

func (kv *KeyValueInput) syncInputWidths() {
	if kv.width <= 0 {
		return
	}
	// Account for active prompt text, optional 2-col dual cursor prefix, and 2-col cursor padding.
	extra := 4
	if kv.dual {
		extra = 6
	}
	keyW := max(kv.width-lipgloss.Width(kv.keyIn.Prompt)-extra, 8)
	valW := max(kv.width-lipgloss.Width(kv.valIn.Prompt)-extra, 8)
	kv.keyIn.SetWidth(keyW)
	kv.valIn.SetWidth(valW)
}

// FocusSingle activates single-line input mode (value returned in KeyValueSubmit.Value).
func (kv *KeyValueInput) FocusSingle(prompt, placeholder string) tea.Cmd {
	kv.dual = false
	kv.pathMode = false
	kv.focusKey = false
	kv.active = true
	kv.errMsg = ""
	kv.dir.Blur()
	kv.valIn.EchoMode = textinput.EchoNormal
	kv.valIn.Prompt = prompt
	kv.valIn.Placeholder = placeholder
	kv.valIn.SetValue("")
	kv.syncInputWidths()
	kv.keyIn.Blur()
	return kv.valIn.Focus()
}

// FocusSecret activates single-line masked input mode (value returned in KeyValueSubmit.Value).
func (kv *KeyValueInput) FocusSecret(prompt, placeholder string) tea.Cmd {
	kv.dual = false
	kv.pathMode = false
	kv.focusKey = false
	kv.active = true
	kv.errMsg = ""
	kv.dir.Blur()
	kv.valIn.EchoMode = textinput.EchoPassword
	kv.valIn.EchoCharacter = '•'
	kv.valIn.Prompt = prompt
	kv.valIn.Placeholder = placeholder
	kv.valIn.SetValue("")
	kv.syncInputWidths()
	kv.keyIn.Blur()
	return kv.valIn.Focus()
}

// FocusPath activates single-line filesystem directory autosuggest mode.
func (kv *KeyValueInput) FocusPath(prompt, placeholder, homeDir, cwd string) tea.Cmd {
	kv.dual = false
	kv.pathMode = true
	kv.focusKey = false
	kv.active = true
	kv.errMsg = ""
	kv.keyIn.Blur()
	kv.valIn.EchoMode = textinput.EchoNormal
	kv.valIn.SetValue("")
	kv.valIn.Blur()
	kv.dir = NewDirInput(kv.theme, homeDir, cwd)
	kv.dir.HideHints = kv.HideHints
	if kv.width > 0 {
		kv.dir.SetWidth(kv.width)
	}
	return kv.dir.Focus(prompt, placeholder)
}

// FocusPair activates two-field key/value input mode.
func (kv *KeyValueInput) FocusPair(keyPrompt, keyPlaceholder, valPrompt, valPlaceholder string) tea.Cmd {
	kv.dual = true
	kv.pathMode = false
	kv.focusKey = true
	kv.active = true
	kv.errMsg = ""
	kv.dir.Blur()
	kv.keyIn.Prompt = keyPrompt
	kv.keyIn.Placeholder = keyPlaceholder
	kv.keyIn.SetValue("")
	kv.valIn.EchoMode = textinput.EchoNormal
	kv.valIn.Prompt = valPrompt
	kv.valIn.Placeholder = valPlaceholder
	kv.valIn.SetValue("")
	kv.syncInputWidths()
	kv.valIn.Blur()
	return kv.keyIn.Focus()
}

// FocusDouble is an alias for FocusPair.
func (kv *KeyValueInput) FocusDouble(keyPrompt, keyPlaceholder, valPrompt, valPlaceholder string) tea.Cmd {
	return kv.FocusPair(keyPrompt, keyPlaceholder, valPrompt, valPlaceholder)
}

// SetValues pre-fills the key and value fields and moves their cursors to the end.
func (kv *KeyValueInput) SetValues(key, val string) {
	kv.keyIn.SetValue(key)
	kv.keyIn.CursorEnd()
	kv.valIn.SetValue(val)
	kv.valIn.CursorEnd()
}

// Blur deactivates and clears focus from the inputs.
func (kv *KeyValueInput) Blur() {
	kv.active = false
	kv.pathMode = false
	kv.errMsg = ""
	kv.keyIn.Blur()
	kv.valIn.EchoMode = textinput.EchoNormal
	kv.valIn.SetValue("")
	kv.valIn.Blur()
	kv.dir.Blur()
}

// EchoMode returns the value field's current echo mode.
func (kv KeyValueInput) EchoMode() textinput.EchoMode {
	return kv.valIn.EchoMode
}

// Value returns the active primary value (or dir input value in path mode).
func (kv KeyValueInput) Value() string {
	if kv.pathMode {
		return kv.dir.Value()
	}
	return kv.valIn.Value()
}

// Key returns the current key field value in dual-input mode.
func (kv KeyValueInput) Key() string {
	return kv.keyIn.Value()
}

// EditingKey reports whether focus currently rests on the key field in dual-input mode.
func (kv KeyValueInput) EditingKey() bool {
	return kv.dual && kv.focusKey
}

// Suggestions returns active directory autosuggestions when in path mode.
func (kv KeyValueInput) Suggestions() []string {
	if !kv.pathMode {
		return nil
	}
	return kv.dir.Suggestions()
}

// SelectedIndex returns the highlighted suggestion index when in path mode.
func (kv KeyValueInput) SelectedIndex() int {
	if !kv.pathMode {
		return 0
	}
	return kv.dir.SelectedIndex()
}

// DirExists reports whether the current path exists on disk when in path mode.
func (kv KeyValueInput) DirExists() bool {
	if !kv.pathMode {
		return false
	}
	return kv.dir.DirExists()
}

// Focused reports whether the input is actively capturing keyboard input.
func (kv KeyValueInput) Focused() bool {
	return kv.active
}

// IsCapturing is an alias for Focused.
func (kv KeyValueInput) IsCapturing() bool {
	return kv.active
}

// Error returns the current inline validation error message, if any.
func (kv KeyValueInput) Error() string {
	return kv.errMsg
}

// SetError sets an inline validation error message.
func (kv *KeyValueInput) SetError(msg string) {
	kv.errMsg = msg
}

// Update processes keyboard events while active.
func (kv KeyValueInput) Update(msg tea.Msg) (KeyValueInput, KeyValueSubmit, tea.Cmd) {
	if !kv.active {
		return kv, KeyValueSubmit{}, nil
	}
	if kv.pathMode {
		if kv.Validate != nil {
			validate := kv.Validate
			kv.dir.Validate = func(val string) error {
				return validate("", val)
			}
		} else {
			kv.dir.Validate = nil
		}
		var sub KeyValueSubmit
		var cmd tea.Cmd
		kv.dir, sub, cmd = kv.dir.Update(msg)
		kv.active = kv.dir.Focused()
		kv.errMsg = kv.dir.Error()
		if sub.Submitted || sub.Cancelled {
			kv.pathMode = false
		}
		return kv, sub, cmd
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		var cmd tea.Cmd
		if kv.dual && kv.focusKey {
			kv.keyIn, cmd = kv.keyIn.Update(msg)
		} else {
			kv.valIn, cmd = kv.valIn.Update(msg)
		}
		return kv, KeyValueSubmit{}, cmd
	}

	switch km.String() {
	case "esc", "ctrl+c":
		kv.Blur()
		return kv, KeyValueSubmit{Cancelled: true}, nil
	case "tab", "shift+tab":
		if kv.dual {
			kv.focusKey = !kv.focusKey
			if kv.focusKey {
				kv.valIn.Blur()
				return kv, KeyValueSubmit{}, kv.keyIn.Focus()
			}
			kv.keyIn.Blur()
			return kv, KeyValueSubmit{}, kv.valIn.Focus()
		}
	case "enter":
		if kv.dual && kv.focusKey {
			kv.focusKey = false
			kv.keyIn.Blur()
			return kv, KeyValueSubmit{}, kv.valIn.Focus()
		}
		k := strings.TrimSpace(kv.keyIn.Value())
		v := strings.TrimSpace(kv.valIn.Value())
		if kv.Validate != nil {
			if err := kv.Validate(k, v); err != nil {
				kv.errMsg = err.Error()
				return kv, KeyValueSubmit{}, nil
			}
		}
		kv.Blur()
		return kv, KeyValueSubmit{Submitted: true, Key: k, Value: v}, nil
	default:
	}

	kv.errMsg = ""
	var cmd tea.Cmd
	if kv.dual && kv.focusKey {
		kv.keyIn, cmd = kv.keyIn.Update(km)
	} else {
		kv.valIn, cmd = kv.valIn.Update(km)
	}
	return kv, KeyValueSubmit{}, cmd
}

// View renders the active input fields and any inline error.
func (kv KeyValueInput) View(width int) string {
	if kv.pathMode {
		kv.dir.HideHints = kv.HideHints
		return kv.dir.View(width)
	}
	if !kv.active && kv.errMsg == "" {
		return ""
	}
	maxW := max(width, 20)
	var lines []string
	if kv.active {
		if kv.dual {
			keyPrefix := "  "
			valPrefix := "  "
			if kv.focusKey {
				keyPrefix = kv.theme.Cursor.Render(CursorGlyph)
			} else {
				valPrefix = kv.theme.Cursor.Render(CursorGlyph)
			}
			ki := kv.keyIn
			vi := kv.valIn
			FitTextInputWidth(&ki, maxW-lipgloss.Width(CursorGlyph))
			FitTextInputWidth(&vi, maxW-lipgloss.Width(CursorGlyph))
			lines = append(lines, Truncate(keyPrefix+ki.View(), maxW))
			lines = append(lines, Truncate(valPrefix+vi.View(), maxW))
			if !kv.HideHints {
				lines = append(lines, RenderKeyHints(kv.theme, "Tab:field  Enter:apply  Esc:cancel", maxW))
			}
		} else {
			vi := kv.valIn
			FitTextInputWidth(&vi, maxW)
			lines = append(lines, Truncate(vi.View(), maxW))
			if !kv.HideHints {
				lines = append(lines, RenderKeyHints(kv.theme, "Enter:apply  Esc:cancel", maxW))
			}
		}
	}
	if kv.errMsg != "" {
		lines = append(lines, Banner{Level: BannerError, Prefix: "!", Message: kv.errMsg}.Render(kv.theme, maxW))
	}
	return strings.Join(lines, "\n")
}

// DiffKind classifies a line in a DiffView.
type DiffKind int

const (
	// DiffUnchanged denotes an unchanged baseline entry.
	DiffUnchanged DiffKind = iota
	// DiffAdded denotes an added entry (+).
	DiffAdded
	// DiffRemoved denotes a removed or denied entry (-).
	DiffRemoved
	// DiffModified denotes a changed setting (~).
	DiffModified
	// DiffWarning denotes an important warning note (!).
	DiffWarning
)

// DiffLine describes one line of a structured change diff.
type DiffLine struct {
	Kind    DiffKind
	Section string
	Label   string
	Detail  string
}

// DiffView renders DiffLines with optional viewport scrolling.
type DiffView struct {
	theme      Theme
	lines      []DiffLine
	viewport   viewport.Model
	width      int
	height     int
	totalLines int
	Wrap       bool
	syncedWrap bool
}

// ScrollIndicator returns a compact scroll badge ("↓ 1-10/24", etc.) or "".
func (dv DiffView) ScrollIndicator() string {
	return FormatScrollBadge(dv.viewport.YOffset(), dv.height, dv.totalLines)
}

// NewDiffView creates a DiffView initialized with lines.
func NewDiffView(theme Theme, lines []DiffLine) DiffView {
	vp := viewport.New(viewport.WithWidth(60), viewport.WithHeight(10))
	theme.ApplyViewportStyles(&vp)
	dv := DiffView{
		theme:    theme,
		lines:    slices.Clone(lines),
		viewport: vp,
		width:    60,
		height:   10,
	}
	dv.syncContent()
	return dv
}

// SetTheme updates the DiffView's theme and re-renders content.
func (dv *DiffView) SetTheme(theme Theme) {
	dv.theme = theme
	dv.theme.ApplyViewportStyles(&dv.viewport)
	dv.syncContent()
}

// SetLines replaces the diff lines and resets scroll offset.
func (dv *DiffView) SetLines(lines []DiffLine) {
	dv.lines = slices.Clone(lines)
	dv.viewport.GotoTop()
	dv.syncContent()
}

// SetSize updates viewport dimensions.
func (dv *DiffView) SetSize(width, height int) {
	dv.width = max(width, 1)
	dv.height = max(height, 1)
	dv.viewport.SetWidth(dv.width)
	dv.viewport.SetHeight(dv.height)
	dv.syncContent()
}

// Update forwards scroll keys to the inner viewport.
func (dv DiffView) Update(msg tea.Msg) (DiffView, tea.Cmd) {
	var cmd tea.Cmd
	dv.viewport, cmd = dv.viewport.Update(msg)
	return dv, cmd
}

// View returns the rendered diff view.
func (dv DiffView) View() string {
	if dv.Wrap != dv.syncedWrap {
		dv.syncContent()
	}
	return dv.viewport.View()
}

func (dv *DiffView) syncContent() {
	dv.syncedWrap = dv.Wrap
	maxW := max(dv.width, 1)
	if len(dv.lines) == 0 {
		empty := "  (no pending changes)"
		if dv.Wrap {
			wrapped := WrapPathOrText(empty, maxW, maxW)
			rendered := make([]string, 0, len(wrapped))
			for _, wl := range wrapped {
				rendered = append(rendered, dv.theme.DiffUnchanged.Render(wl))
			}
			dv.totalLines = len(rendered)
			dv.viewport.SetContent(strings.Join(rendered, "\n"))
			return
		}
		dv.totalLines = 1
		dv.viewport.SetContent(dv.theme.DiffUnchanged.Render(Truncate(empty, maxW)))
		return
	}
	rendered := make([]string, 0, len(dv.lines))
	for _, dl := range dv.lines {
		var prefix string
		var style lipgloss.Style
		switch dl.Kind {
		case DiffAdded:
			prefix = "+ "
			style = dv.theme.DiffAdded
		case DiffRemoved:
			prefix = "- "
			style = dv.theme.DiffRemoved
		case DiffModified:
			prefix = "~ "
			style = dv.theme.DiffChanged
		case DiffWarning:
			prefix = "! "
			style = dv.theme.StatusWarn
		case DiffUnchanged:
			prefix = "  "
			style = dv.theme.DiffUnchanged
		default:
			prefix = "  "
			style = dv.theme.Text
		}
		body := ""
		if dl.Section != "" {
			body += dl.Section + ": "
		}
		body += dl.Label
		if dl.Detail != "" {
			body += " (" + dl.Detail + ")"
		}
		if dv.Wrap {
			if maxW >= 4 {
				wrapped := WrapPathOrText(body, maxW-len(prefix), maxW-len(prefix))
				if len(wrapped) == 0 {
					rendered = append(rendered, style.Render(prefix))
					continue
				}
				for i, wl := range wrapped {
					p := "  "
					if i == 0 {
						p = prefix
					}
					rendered = append(rendered, style.Render(p+wl))
				}
			} else {
				for _, wl := range WrapPathOrText(prefix+body, maxW, maxW) {
					rendered = append(rendered, style.Render(wl))
				}
			}
			continue
		}
		rendered = append(rendered, style.Render(Truncate(prefix+body, maxW)))
	}
	dv.totalLines = len(rendered)
	dv.viewport.SetContent(strings.Join(rendered, "\n"))
}

// BannerLevel classifies the severity of a Banner.
type BannerLevel int

const (
	// BannerInfo indicates informational text.
	BannerInfo BannerLevel = iota
	// BannerWarn indicates a warning.
	BannerWarn
	// BannerError indicates an error or refused action.
	BannerError
	// BannerAction indicates a quick-action prompt (such as Tab quick-stage).
	BannerAction
)

// Banner renders a single- or multi-line wrapped notification banner.
type Banner struct {
	Level   BannerLevel
	Prefix  string
	Message string
	Hint    string
}

// Render formats and wraps the banner safely within max(width, 20) columns.
func (b Banner) Render(theme Theme, width int) string {
	if b.Message == "" && b.Hint == "" {
		return ""
	}
	maxW := max(width, 20)
	prefix := b.Prefix
	if prefix == "" {
		switch b.Level {
		case BannerWarn:
			prefix = "!"
		case BannerError:
			prefix = "!"
		case BannerAction:
			prefix = "*"
		case BannerInfo:
			prefix = "i"
		default:
			prefix = "i"
		}
	}

	var style lipgloss.Style
	switch b.Level {
	case BannerWarn:
		style = theme.StatusWarn
	case BannerError:
		style = theme.StatusErr
	case BannerAction:
		style = theme.StatusInfo
	case BannerInfo:
		style = theme.StatusInfo
	default:
		style = theme.Text
	}

	full := prefix + " " + SanitizeText(b.Message)
	if b.Hint != "" {
		full += " — " + SanitizeText(b.Hint)
	}
	wrapped := WrapText(full, maxW)
	out := make([]string, 0, len(wrapped))
	for _, line := range wrapped {
		out = append(out, style.Render(line))
	}
	return strings.Join(out, "\n")
}

// SanitizeText strips C0/C1 control characters (including ESC, CR, LF, DEL,
// and 8-bit C1 controls) from untrusted single-line display strings, replacing
// tabs with a single space so untrusted content cannot spoof TUI layout or
// inject terminal escape sequences.
func SanitizeText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			// Drop C0/C1 control characters.
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// WrapText wraps s onto lines of at most max(width, 1) runes.
func WrapText(s string, width int) []string {
	maxW := max(width, 1)
	if s == "" {
		return nil
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		cur := ""
		for _, w := range words {
			for utf8.RuneCountInString(w) > maxW {
				if cur != "" {
					out = append(out, cur)
					cur = ""
				}
				chunk, rest := splitRunes(w, maxW)
				out = append(out, chunk)
				w = rest
			}
			switch {
			case cur == "":
				cur = w
			case utf8.RuneCountInString(cur)+1+utf8.RuneCountInString(w) <= maxW:
				cur += " " + w
			default:
				out = append(out, cur)
				cur = w
			}
		}
		if cur != "" {
			out = append(out, cur)
		}
	}
	return out
}

// Truncate shortens s to at most maxWidth visual columns, preserving ANSI escape
// sequences without splitting mid-code, appending "..." when truncated and
// maxWidth >= 4, closing any open SGR sequence with "\x1b[0m", and closing any
// open bubblezone markers in LIFO order.
func Truncate(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= maxWidth {
		return s
	}

	limit := maxWidth
	addEllipsis := false
	if maxWidth > 3 {
		limit = maxWidth - 3
		addEllipsis = true
	}

	var out strings.Builder
	out.Grow(len(s) + 8)
	curW := 0
	inSGR := false
	truncated := false
	var openZones []string

	for i := 0; i < len(s); {
		if s[i] == '\x1b' {
			seq, nextIdx, isSGR, isReset, isZone := scanANSISequence(s, i)
			out.WriteString(seq)
			if isSGR {
				inSGR = !isReset
			} else if isZone {
				if idx := slices.Index(openZones, seq); idx >= 0 {
					openZones = slices.Delete(openZones, idx, idx+1)
				} else {
					openZones = append(openZones, seq)
				}
			}
			i = nextIdx
			continue
		}

		r, size := utf8.DecodeRuneInString(s[i:])
		rw := runeDisplayWidth(r)
		if curW+rw > limit {
			truncated = true
			break
		}
		out.WriteString(s[i : i+size])
		curW += rw
		i += size
	}

	if truncated && addEllipsis {
		out.WriteString("...")
	}
	if inSGR {
		out.WriteString("\x1b[0m")
	}
	if truncated {
		for i := len(openZones) - 1; i >= 0; i-- {
			out.WriteString(openZones[i])
		}
	}
	return out.String()
}

func runeDisplayWidth(r rune) int {
	if r >= 0x20 && r <= 0x7E {
		return 1
	}
	return lipgloss.Width(string(r))
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func scanANSISequence(s string, start int) (seq string, next int, isSGR, isReset, isZone bool) {
	if start+1 >= len(s) {
		return s[start:], len(s), false, false, false
	}
	switch s[start+1] {
	case '[':
		// CSI sequence: ESC [ <params 0x30-0x3F> <intermediates 0x20-0x2F> <final 0x40-0x7E>
		j := start + 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3F {
			j++
		}
		if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7E {
			final := s[j]
			j++
			seq = s[start:j]
			params := s[start+2 : j-1]
			if final == 'm' {
				return seq, j, true, params == "" || params == "0", false
			}
			if final == 'z' && isASCIIDigits(params) {
				return seq, j, false, false, true
			}
			return seq, j, false, false, false
		}
		return s[start:j], j, false, false, false
	case ']':
		// OSC sequence: ESC ] ... (BEL or ST)
		j := start + 2
		for j < len(s) {
			if s[j] == '\x07' {
				j++
				return s[start:j], j, false, false, false
			}
			if s[j] == '\x1b' && j+1 < len(s) && s[j+1] == '\\' {
				j += 2
				return s[start:j], j, false, false, false
			}
			j++
		}
		return s[start:], len(s), false, false, false
	default:
		// 2-byte ESC sequence.
		return s[start : start+2], start + 2, false, false, false
	}
}

func splitRunes(s string, n int) (string, string) {
	runes := []rune(s)
	if len(runes) <= n {
		return s, ""
	}
	return string(runes[:n]), string(runes[n:])
}

// RenderDivider returns a muted horizontal rule of max(maxW, 1) visual columns.
func RenderDivider(theme Theme, maxW int) string {
	return theme.Muted.Render(strings.Repeat("─", max(maxW, 1)))
}

// RenderKeyHints styles "key:desc  key2:desc2" hints with KeyBadge and KeyDesc tokens.
func RenderKeyHints(theme Theme, raw string, maxW int) string {
	w := max(maxW, 1)
	tr := Truncate(raw, w)
	if theme.NoColor {
		return theme.Muted.Render(tr)
	}
	tokens := strings.Split(tr, "  ")
	parts := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		if strings.HasPrefix(tok, "::") && len(tok) > 2 {
			parts = append(parts, theme.KeyBadge.Render(":")+theme.KeyDesc.Render(tok[1:]))
		} else if k, v, ok := strings.Cut(tok, ":"); ok && k != "" {
			parts = append(parts, theme.KeyBadge.Render(k)+theme.KeyDesc.Render(":"+v))
		} else {
			parts = append(parts, theme.KeyDesc.Render(tok))
		}
	}
	return Truncate(strings.Join(parts, "  "), w)
}

// RenderTitledBox builds a rounded box with an inline top-border title of exact
// visual width outerW and total height innerH+2.
func RenderTitledBox(theme Theme, title, body string, outerW, innerH int, focused bool) string {
	outerW = max(outerW, 10)
	innerH = max(innerH, 1)
	innerContentW := max(outerW-4, 4)

	var bStyle lipgloss.Style
	if !theme.NoColor {
		if focused {
			bStyle = lipgloss.NewStyle().Foreground(lipgloss.ANSIColor(4))
		} else {
			bStyle = theme.Muted
		}
	} else {
		if focused {
			bStyle = lipgloss.NewStyle()
		} else {
			bStyle = theme.Muted
		}
	}

	tStyle := theme.Title
	if focused {
		tStyle = theme.Header
	}

	var top string
	if title == "" {
		top = bStyle.Render("╭" + strings.Repeat("─", outerW-2) + "╮")
	} else {
		displayTitle := title
		if focused && !strings.HasPrefix(title, "aide session") {
			if theme.NoColor {
				displayTitle = "* " + title
			} else {
				displayTitle = "● " + title
			}
		}
		tText := " " + Truncate(displayTitle, max(outerW-6, 4)) + " "
		tW := lipgloss.Width(tText)
		dashes := max(outerW-3-tW, 1)
		top = bStyle.Render("╭─") + tStyle.Render(tText) + bStyle.Render(strings.Repeat("─", dashes)+"╮")
	}

	rawLines := strings.Split(body, "\n")
	if len(rawLines) > innerH {
		rawLines = rawLines[:innerH]
	}
	for len(rawLines) < innerH {
		rawLines = append(rawLines, "")
	}

	out := make([]string, 0, innerH+2)
	out = append(out, top)
	for _, l := range rawLines {
		l = Truncate(l, innerContentW)
		pad := max(innerContentW-lipgloss.Width(l), 0)
		row := bStyle.Render("│") + " " + l + strings.Repeat(" ", pad) + " " + bStyle.Render("│")
		out = append(out, row)
	}
	out = append(out, bStyle.Render("╰"+strings.Repeat("─", outerW-2)+"╯"))
	return strings.Join(out, "\n")
}

// RenderCalloutBox renders a compact rounded callout box of exact width maxW.
func RenderCalloutBox(_ Theme, title string, lines []string, maxW int, borderStyle lipgloss.Style) string {
	if maxW < 48 || len(lines) == 0 {
		return strings.Join(lines, "\n")
	}
	innerW := maxW - 4
	var top string
	if title == "" {
		top = borderStyle.Render("╭" + strings.Repeat("─", maxW-2) + "╮")
	} else {
		tText := " " + Truncate(title, max(maxW-6, 4)) + " "
		tW := lipgloss.Width(tText)
		dashes := max(maxW-3-tW, 1)
		top = borderStyle.Render("╭─" + tText + strings.Repeat("─", dashes) + "╮")
	}

	out := make([]string, 0, len(lines)+2)
	out = append(out, top)
	for _, line := range lines {
		l := Truncate(line, innerW)
		pad := max(innerW-lipgloss.Width(l), 0)
		row := borderStyle.Render("│") + " " + l + strings.Repeat(" ", pad) + " " + borderStyle.Render("│")
		out = append(out, row)
	}
	out = append(out, borderStyle.Render("╰"+strings.Repeat("─", maxW-2)+"╯"))
	return strings.Join(out, "\n")
}

// SectionPillsSpec configures a responsive bubblezone-marked section pill bar.
type SectionPillsSpec struct {
	ZonePrefix   string
	Names        []string
	CompactNames []string
	TightNames   []string
	Active       int
	Hints        []string
	MinPrefixW   int
}

// RenderSectionPills renders a sub-tab section pill bar with structural [active]
// bracket delimiters, bubblezone click targets, and responsive hint fallbacks.
func RenderSectionPills(theme Theme, spec SectionPillsSpec, maxW int) string {
	renderNames := func(labels []string, activeStyle, inactiveStyle lipgloss.Style, sep string, padInactive, mark bool) string {
		parts := make([]string, len(labels))
		for i, name := range labels {
			text := name
			if i == spec.Active {
				text = "[" + name + "]"
			} else if padInactive {
				// Reserve bracket width so section pills do not shift horizontally on switch.
				text = " " + name + " "
			}
			var rendered string
			switch {
			case theme.NoColor:
				rendered = text
			case i == spec.Active:
				rendered = activeStyle.Render(text)
			default:
				rendered = inactiveStyle.Render(text)
			}
			if mark && zone.DefaultManager != nil && spec.ZonePrefix != "" {
				rendered = zone.Mark(spec.ZonePrefix+"sec-"+strconv.Itoa(i), rendered)
			}
			parts[i] = rendered
		}
		return strings.Join(parts, sep)
	}

	actNoPad := theme.TabActive.Padding(0, 0)
	inactNoPad := theme.TabInactive.Padding(0, 0)

	secLabel := ""
	if spec.MinPrefixW <= 0 || maxW >= spec.MinPrefixW {
		secLabel = theme.Muted.Render("Section: ")
	}
	for _, attempt := range []struct {
		sep         string
		padInactive bool
	}{
		{"", true},
		{"  ", false},
		{" ", false},
	} {
		full := secLabel + renderNames(spec.Names, actNoPad, inactNoPad, attempt.sep, attempt.padInactive, true)
		fullW := lipgloss.Width(full)
		for _, h := range spec.Hints {
			if h == "" {
				continue
			}
			hint := "  " + theme.Muted.Render(strings.TrimSpace(h))
			if attempt.sep == " " {
				hint = " " + theme.Muted.Render(strings.TrimSpace(h))
			}
			if fullW+lipgloss.Width(hint) <= maxW {
				return full + hint
			}
		}
		if attempt.sep == " " && fullW <= maxW {
			return full
		}
	}
	if secLabel != "" {
		rawFull := renderNames(spec.Names, actNoPad, inactNoPad, "", true, true)
		if lipgloss.Width(rawFull) <= maxW {
			return rawFull
		}
		rawFullCompact := renderNames(spec.Names, actNoPad, inactNoPad, " ", false, true)
		if lipgloss.Width(rawFullCompact) <= maxW {
			return rawFullCompact
		}
	}
	if len(spec.CompactNames) > 0 {
		compact := renderNames(spec.CompactNames, actNoPad, inactNoPad, " ", false, true)
		if lipgloss.Width(compact) <= maxW {
			return compact
		}
	}
	tightLabels := spec.TightNames
	if len(tightLabels) == 0 {
		tightLabels = spec.Names
	}
	tightMarked := renderNames(tightLabels, actNoPad, inactNoPad, " ", false, true)
	if lipgloss.Width(tightMarked) <= maxW {
		return tightMarked
	}
	unmarkedPrefix := ""
	if spec.MinPrefixW <= 0 {
		unmarkedPrefix = "Section: "
	}
	tight := unmarkedPrefix + renderNames(tightLabels, actNoPad, inactNoPad, " ", false, false)
	return Truncate(tight, maxW)
}

// ClickedSectionPill reports the index of the section pill clicked by msg.
func ClickedSectionPill(zonePrefix string, count int, msg tea.MouseMsg) (int, bool) {
	mc, ok := msg.(tea.MouseClickMsg)
	if !ok || mc.Button != tea.MouseLeft || zone.DefaultManager == nil || zonePrefix == "" {
		return -1, false
	}
	for i := range count {
		if zone.Get(zonePrefix + "sec-" + strconv.Itoa(i)).InBounds(mc) {
			return i, true
		}
	}
	return -1, false
}
