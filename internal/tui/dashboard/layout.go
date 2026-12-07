package dashboard

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type bodyBlock struct {
	lines    []string
	zoneID   string
	selected bool
}

type scrollState struct {
	offset       int
	manualScroll bool
}

func (s *scrollState) reset() {
	s.offset = 0
	s.manualScroll = false
}

func (s *scrollState) follow() {
	s.manualScroll = false
}

func (s *scrollState) scrollBy(delta, total, visH int) {
	maxOff := max(total-max(visH, 1), 0)
	s.offset = min(max(s.offset+delta, 0), maxOff)
	s.manualScroll = true
}

func (s *scrollState) syncCursor(blocks []bodyBlock, visH int) {
	total, selStart, selEnd, hasSel := measureBlocks(blocks)
	if !hasSel {
		s.offset = min(max(s.offset, 0), max(total-max(visH, 1), 0))
		return
	}
	s.offset = ensureRangeOffset(s.offset, selStart, selEnd, total, visH)
	s.manualScroll = false
}

func measureBlocks(blocks []bodyBlock) (total, selStart, selEnd int, hasSel bool) {
	for _, b := range blocks {
		start := total
		total += len(b.lines)
		if b.selected && !hasSel {
			selStart = start
			selEnd = total
			hasSel = true
		}
	}
	return total, selStart, selEnd, hasSel
}

func ensureRangeOffset(curOffset, selStart, selEnd, total, visH int) int {
	visH = max(visH, 1)
	maxOff := max(total-visH, 0)
	off := min(max(curOffset, 0), maxOff)
	if selStart < off {
		off = selStart
	}
	if selEnd-selStart > visH {
		// Selected block taller than viewport: align top of block into view.
		off = selStart
	} else if selEnd > off+visH {
		off = selEnd - visH
	}
	return min(max(off, 0), maxOff)
}

func renderHeadingBar(theme tui.Theme, title string, maxW int) []string {
	w := max(maxW, 1)
	clean := tui.SanitizeText(title)
	if clean == "" {
		clean = " "
	}
	wrapped := tui.WrapText(clean, w)
	out := make([]string, 0, len(wrapped)+1)
	for _, wl := range wrapped {
		out = append(out, theme.HeadingBar.Render(wl))
	}
	out = append(out, theme.Muted.Render(strings.Repeat("─", w)))
	return out
}

func renderSubheadingBar(theme tui.Theme, title string, maxW int) []string {
	w := max(maxW, 1)
	clean := tui.SanitizeText(title)
	if clean == "" {
		return nil
	}
	prefix := "▎ "
	prefixW := lipgloss.Width(prefix)
	if w <= prefixW+2 {
		wrapped := tui.WrapText(clean, w)
		out := make([]string, 0, len(wrapped))
		for _, wl := range wrapped {
			out = append(out, theme.SubheadingBar.Render(wl))
		}
		return out
	}
	if lipgloss.Width(clean)+prefixW <= w {
		rem := w - prefixW - lipgloss.Width(clean) - 1
		line := theme.SubheadingBar.Render(prefix + clean)
		if rem >= 3 {
			line += " " + theme.Muted.Render(strings.Repeat("─", rem))
		}
		return []string{line}
	}
	wrapped := tui.WrapText(clean, max(w-prefixW, 1))
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		lead := prefix
		if i > 0 {
			lead = "  "
		}
		out = append(out, theme.SubheadingBar.Render(lead+wl))
	}
	return out
}

func renderSidebarGroupHeader(theme tui.Theme, title string, maxW int) string {
	w := max(maxW, 1)
	clean := tui.SanitizeText(title)
	return theme.SubheadingBar.Render(tui.Truncate(clean, w))
}

// wrapPathOrText wraps text onto lines fitting within firstW (line 0) and
// contW (lines 1+), breaking cleanly on whitespace and '/' path boundaries.
func wrapPathOrText(s string, firstW, contW int) []string {
	firstW = max(firstW, 1)
	contW = max(contW, 1)
	clean := tui.SanitizeText(strings.TrimSpace(s))
	if clean == "" {
		return nil
	}

	// Tokenize preserving whitespace splits and splitting oversized non-space
	// tokens at '/' boundaries so paths/URLs wrap cleanly without mid-word breaks.
	var out []string
	cur := ""
	curLimit := firstW
	flush := func() {
		if cur != "" {
			out = append(out, cur)
			cur = ""
			curLimit = contW
		}
	}

	pushSegment := func(seg string, spaceBefore bool) {
		segW := utf8.RuneCountInString(seg)
		for segW > curLimit {
			if cur != "" {
				flush()
				spaceBefore = false
				continue
			}
			chunk, rest := splitRunesN(seg, curLimit)
			out = append(out, chunk)
			curLimit = contW
			seg = rest
			segW = utf8.RuneCountInString(seg)
			spaceBefore = false
		}
		if seg == "" {
			return
		}
		if cur == "" {
			cur = seg
			return
		}
		prefix := ""
		if spaceBefore {
			prefix = " "
		}
		if utf8.RuneCountInString(cur)+len(prefix)+segW <= curLimit {
			cur += prefix + seg
			return
		}
		flush()
		cur = seg
	}

	words := strings.Fields(clean)
	for _, word := range words {
		wordW := utf8.RuneCountInString(word)
		if cur == "" && wordW <= curLimit {
			cur = word
			continue
		}
		if cur != "" && utf8.RuneCountInString(cur)+1+wordW <= curLimit {
			cur += " " + word
			continue
		}
		if cur != "" && wordW <= contW {
			flush()
			cur = word
			continue
		}
		if strings.Contains(word, "/") {
			segs := splitSlashSegments(word)
			for i, seg := range segs {
				pushSegment(seg, i == 0 && cur != "")
			}
			continue
		}
		pushSegment(word, cur != "")
	}
	flush()
	return out
}

func splitSlashSegments(s string) []string {
	var segs []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			// Keep consecutive slashes like "://" attached to previous segment when short.
			if i+1 < len(s) && s[i+1] == '/' {
				continue
			}
			segs = append(segs, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		segs = append(segs, s[start:])
	}
	return segs
}

func splitRunesN(s string, n int) (string, string) {
	runes := []rune(s)
	if len(runes) <= n {
		return s, ""
	}
	return string(runes[:n]), string(runes[n:])
}

// wrapButtons packs pre-styled buttons across one or more lines within maxW
// without truncating button labels or splitting zone markers.
func wrapButtons(buttons []string, sep string, maxW int) []string {
	w := max(maxW, 1)
	sepW := lipgloss.Width(sep)
	var lines []string
	cur := ""
	for _, btn := range buttons {
		if btn == "" {
			continue
		}
		if lipgloss.Width(btn) > w {
			if cur != "" {
				lines = append(lines, cur)
				cur = ""
			}
			lines = append(lines, tui.Truncate(btn, w))
			continue
		}
		if cur == "" {
			cur = btn
			continue
		}
		if lipgloss.Width(cur)+sepW+lipgloss.Width(btn) <= w {
			cur += sep + btn
			continue
		}
		lines = append(lines, cur)
		cur = btn
	}
	if cur != "" {
		lines = append(lines, cur)
	}
	return lines
}

// wrapStyledTokens wraps pre-styled tokens separated by sep onto lines up to maxW,
// starting line 0 with prefix and continuation lines with indent.
func wrapStyledTokens(prefix string, tokens []string, sep, indent string, maxW int) []string {
	w := max(maxW, 1)
	sepW := lipgloss.Width(sep)
	var lines []string
	cur := prefix
	hasTokOnLine := false

	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		tokW := lipgloss.Width(tok)
		if !hasTokOnLine {
			if cur == "" || lipgloss.Width(cur)+tokW <= w {
				cur += tok
				hasTokOnLine = true
				continue
			}
			lines = append(lines, cur)
			cur = indent + tok
			if lipgloss.Width(cur) > w {
				cur = tui.Truncate(cur, w)
			}
			hasTokOnLine = true
			continue
		}
		if lipgloss.Width(cur)+sepW+tokW <= w {
			cur += sep + tok
			continue
		}
		lines = append(lines, cur)
		cur = indent + tok
		if lipgloss.Width(cur) > w {
			cur = tui.Truncate(cur, w)
		}
		hasTokOnLine = true
	}
	if cur != "" {
		lines = append(lines, tui.Truncate(cur, w))
	}
	return lines
}

// renderKeyHintsWrapped splits "key:desc  key2:desc2" hints onto multiple lines
// without mid-token truncation.
func renderKeyHintsWrapped(theme tui.Theme, raw string, maxW int) []string {
	w := max(maxW, 1)
	tokens := strings.Split(raw, "  ")
	var rawLines []string
	cur := ""
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if cur == "" {
			cur = tok
			continue
		}
		if lipgloss.Width(cur)+2+lipgloss.Width(tok) <= w {
			cur += "  " + tok
			continue
		}
		rawLines = append(rawLines, cur)
		cur = tok
	}
	if cur != "" {
		rawLines = append(rawLines, cur)
	}
	out := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		out = append(out, tui.RenderKeyHints(theme, rl, w))
	}
	return out
}

func formatScrollBadge(theme tui.Theme, offset, visH, total int) string {
	if total <= visH || visH <= 0 {
		return ""
	}
	end := min(offset+visH, total)
	arrows := "↑↓"
	if offset == 0 {
		arrows = "↓"
	} else if end >= total {
		arrows = "↑"
	}
	if theme.NoColor {
		arrows = "scroll"
	}
	return fmt.Sprintf("%s %d-%d/%d", arrows, offset+1, end, total)
}

func attachScrollBadge(theme tui.Theme, footerLines []string, offset, visH, total, maxW int) []string {
	badge := formatScrollBadge(theme, offset, visH, total)
	if badge == "" {
		return footerLines
	}
	styled := theme.Muted.Render(badge)
	badgeW := lipgloss.Width(styled)
	if len(footerLines) == 0 {
		return []string{tui.Truncate(styled, maxW)}
	}
	out := append([]string(nil), footerLines...)
	lastIdx := len(out) - 1
	if lipgloss.Width(out[lastIdx])+2+badgeW <= maxW {
		out[lastIdx] = joinLR(out[lastIdx], styled, maxW)
		return out
	}
	out = append(out, tui.Truncate(styled, maxW))
	return out
}

// renderScrollableFrame composes sticky top blocks, a vertically scrollable body,
// and wrapped bottom footer hints within maxW x maxH while preserving balanced
// bubblezone markers on every visible item.
func renderScrollableFrame(topBlocks []bodyBlock, bodyBlocks []bodyBlock, rawHints string, sc scrollState, maxW, maxH int, theme tui.Theme) string {
	w := max(maxW, 1)
	h := max(maxH, 1)

	var footerLines []string
	if rawHints != "" {
		footerLines = renderKeyHintsWrapped(theme, rawHints, w)
	}

	topLineCount := 0
	for _, tb := range topBlocks {
		topLineCount += len(tb.lines)
	}

	// On ultra-short viewports (< ~12 rows), keep only the primary heading sticky
	// and fold secondary top blocks into the scrollable body so content stays usable.
	effectiveTop := topBlocks
	effectiveBody := bodyBlocks
	if h-topLineCount-len(footerLines) < 2 && len(topBlocks) > 1 {
		effectiveTop = topBlocks[:1]
		effectiveBody = make([]bodyBlock, 0, len(topBlocks)-1+len(bodyBlocks))
		effectiveBody = append(effectiveBody, topBlocks[1:]...)
		effectiveBody = append(effectiveBody, bodyBlocks...)
		topLineCount = len(effectiveTop[0].lines)
		if len(footerLines) > 1 && h-topLineCount-1 >= 1 {
			footerLines = footerLines[:1]
		}
	}

	visH := h - topLineCount - len(footerLines)
	if visH < 1 {
		// Extreme tiny viewport (e.g. 18x8 test): reserve at least 1 row for body.
		if len(footerLines) > 1 {
			footerLines = footerLines[:1]
		}
		visH = max(h-topLineCount-len(footerLines), 1)
	}

	total, selStart, selEnd, hasSel := measureBlocks(effectiveBody)
	offset := min(max(sc.offset, 0), max(total-visH, 0))
	if !sc.manualScroll && hasSel {
		offset = ensureRangeOffset(offset, selStart, selEnd, total, visH)
	}

	// Pre-check if adding a dedicated scroll-badge line shrinks visH by 1.
	finalFooter := attachScrollBadge(theme, footerLines, offset, visH, total, w)
	if len(finalFooter) > len(footerLines) && visH > 2 {
		visH = max(h-topLineCount-len(finalFooter), 1)
		offset = min(max(sc.offset, 0), max(total-visH, 0))
		if !sc.manualScroll && hasSel {
			offset = ensureRangeOffset(offset, selStart, selEnd, total, visH)
		}
		finalFooter = attachScrollBadge(theme, footerLines, offset, visH, total, w)
	}

	var out []string
	// Render sticky top blocks (respecting remaining budget if h is tiny).
	topBudget := max(h-len(finalFooter)-min(total, visH), 0)
	if len(effectiveTop) > 0 && topBudget == 0 && h > 1 {
		topBudget = 1
	}
	emittedTop := 0
	for _, tb := range effectiveTop {
		if emittedTop >= topBudget {
			break
		}
		rem := topBudget - emittedTop
		slice := tb.lines
		if len(slice) > rem {
			slice = slice[:rem]
		}
		out = append(out, markVisibleBlock(tb.zoneID, slice)...)
		emittedTop += len(slice)
	}

	visBudget := max(h-len(out)-len(finalFooter), 0)
	if visBudget > 0 {
		out = append(out, sliceAndMarkBlocks(effectiveBody, offset, visBudget)...)
	}

	remFooter := max(h-len(out), 0)
	if len(finalFooter) > remFooter {
		finalFooter = finalFooter[:remFooter]
	}
	out = append(out, finalFooter...)
	for i := range out {
		if lipgloss.Width(out[i]) > w {
			out[i] = tui.Truncate(out[i], w)
		}
	}
	return strings.Join(out, "\n")
}

func markVisibleBlock(zoneID string, lines []string) []string {
	if len(lines) == 0 {
		return nil
	}
	if zoneID != "" && zone.DefaultManager != nil {
		marked := zone.Mark(zoneID, strings.Join(lines, "\n"))
		return strings.Split(marked, "\n")
	}
	return lines
}

func sliceAndMarkBlocks(blocks []bodyBlock, offset, visH int) []string {
	if visH <= 0 {
		return nil
	}
	end := offset + visH
	var out []string
	pos := 0
	for _, b := range blocks {
		bStart := pos
		bEnd := pos + len(b.lines)
		pos = bEnd
		if bEnd <= offset || bStart >= end {
			continue
		}
		from := max(offset-bStart, 0)
		to := min(end-bStart, len(b.lines))
		visSlice := b.lines[from:to]
		out = append(out, markVisibleBlock(b.zoneID, visSlice)...)
	}
	return out
}

func listBadgeStyle(theme tui.Theme, badge string, locked bool) lipgloss.Style {
	low := strings.ToLower(badge)
	switch {
	case locked || strings.Contains(low, "locked") || low == "builtin" || low == "baseline":
		return theme.Muted
	case strings.Contains(low, "staged -") || strings.Contains(low, "deny") || strings.Contains(low, "untrusted") || strings.Contains(low, "error") || strings.Contains(low, "high access") || low == "unset" || strings.Contains(low, "blocked"):
		return theme.StatusErr
	case strings.Contains(low, "staged") || strings.Contains(low, "override") || strings.Contains(low, "write") || strings.Contains(low, "writable") || low == "rw" || strings.Contains(low, "warn") || low == "env" || strings.Contains(low, "key missing"):
		return theme.StatusWarn
	case strings.Contains(low, "active") || strings.Contains(low, "current") || strings.Contains(low, "selected") || strings.Contains(low, "trusted") || strings.Contains(low, "on path") || low == "exposed" || strings.Contains(low, "read-only") || strings.Contains(low, "allowed") || strings.Contains(low, "key saved"):
		return theme.StatusOK
	default:
		return theme.StatusInfo
	}
}

func renderWrappedListHeader(fl tui.FilterList, theme tui.Theme, maxW int) []bodyBlock {
	var blocks []bodyBlock
	if fl.IsFiltering() {
		flCopy := fl
		flCopy.SetSize(maxW, 4)
		firstLine := strings.Split(flCopy.View(), "\n")[0]
		blocks = append(blocks, bodyBlock{lines: []string{tui.Truncate(firstLine, maxW)}})
	} else if q := fl.FilterValue(); q != "" {
		for _, wl := range wrapPathOrText("filter: "+q+" (Esc clear)", maxW, maxW) {
			blocks = append(blocks, bodyBlock{lines: []string{theme.Muted.Render(wl)}})
		}
	}
	return blocks
}

func renderWrappedListBlocks(fl tui.FilterList, theme tui.Theme, zonePrefix string, maxW int, cardMode bool) []bodyBlock {
	blocks := renderWrappedListHeader(fl, theme, maxW)
	items := fl.FilteredItems()
	if len(items) == 0 {
		empty := fl.EmptyText
		if empty == "" {
			empty = "(none)"
		}
		for _, wl := range wrapPathOrText(empty, maxW, maxW) {
			blocks = append(blocks, bodyBlock{lines: []string{theme.Muted.Render(wl)}})
		}
		return blocks
	}

	cursor := fl.Cursor()
	for i, it := range items {
		isCursor := !fl.HideCursor && !it.NonSelectable && i == cursor
		var lines []string
		if cardMode {
			lines = renderWrappedCardItem(theme, it, isCursor, maxW)
		} else {
			lines = renderWrappedRowItem(theme, it, isCursor, !fl.HideDescription, maxW)
		}
		zID := ""
		if zonePrefix != "" {
			zID = zonePrefix + "item-" + strconv.Itoa(i)
		}
		blocks = append(blocks, bodyBlock{
			lines:    lines,
			zoneID:   zID,
			selected: isCursor,
		})
	}
	return blocks
}

func renderWrappedRowItem(theme tui.Theme, it tui.ListItem, isCursor, showDesc bool, maxW int) []string {
	prefixPlain := "  "
	prefixStyled := "  "
	if isCursor {
		prefixPlain = "> "
		if theme.NoColor {
			prefixStyled = "> "
		} else {
			prefixStyled = theme.Cursor.Render("> ")
		}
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
		case theme.NoColor:
			checkStyled = checkPlain
		case it.Locked:
			checkStyled = theme.Muted.Render(box) + " "
		case it.Selected:
			checkStyled = theme.StatusOK.Render("[x]") + " "
		default:
			checkStyled = theme.Muted.Render("[ ]") + " "
		}
	}

	titleStyle := theme.Title
	switch {
	case theme.NoColor && isCursor:
		titleStyle = theme.Cursor
	case theme.NoColor && (it.Locked || it.NonSelectable):
		titleStyle = theme.Muted
	case theme.NoColor:
		titleStyle = theme.Text
	case isCursor:
		titleStyle = theme.Cursor
	case it.Locked || it.NonSelectable:
		titleStyle = theme.Muted
	}

	badgePlain := ""
	badgeStyled := ""
	if it.Badge != "" {
		badgePlain = "[" + tui.SanitizeText(it.Badge) + "]"
		if theme.NoColor {
			badgeStyled = badgePlain
		} else {
			badgeStyled = listBadgeStyle(theme, it.Badge, it.Locked).Render(badgePlain)
		}
	}

	cleanTitle := tui.SanitizeText(it.Title)
	cleanPrefix := tui.SanitizeText(it.Prefix)
	leadPlain := prefixPlain + checkPlain + cleanPrefix
	leadStyled := prefixStyled + checkStyled
	if cleanPrefix != "" {
		if theme.NoColor {
			leadStyled += cleanPrefix
		} else {
			leadStyled += theme.Muted.Render(cleanPrefix)
		}
	}

	leadW := lipgloss.Width(leadPlain)
	contIndent := strings.Repeat(" ", min(leadW, 6))
	if maxW <= 12 {
		contIndent = "  "
	}
	contW := max(maxW-lipgloss.Width(contIndent), 4)
	firstW := max(maxW-leadW, 4)

	var out []string
	// Fast path: title + badge fit cleanly on 1 line.
	oneLinePlain := leadPlain + cleanTitle
	if badgePlain != "" {
		oneLinePlain += "  " + badgePlain
	}
	if lipgloss.Width(oneLinePlain) <= maxW {
		line := leadStyled + titleStyle.Render(cleanTitle)
		if badgeStyled != "" {
			line += "  " + badgeStyled
		}
		out = append(out, line)
	} else {
		wrappedTitle := wrapPathOrText(cleanTitle, firstW, contW)
		if len(wrappedTitle) == 0 {
			wrappedTitle = []string{""}
		}
		for idx, wt := range wrappedTitle {
			if idx == 0 {
				out = append(out, leadStyled+titleStyle.Render(wt))
			} else {
				out = append(out, contIndent+titleStyle.Render(wt))
			}
		}
		if badgeStyled != "" {
			lastW := lipgloss.Width(out[len(out)-1])
			if lastW+2+lipgloss.Width(badgePlain) <= maxW {
				out[len(out)-1] += "  " + badgeStyled
			} else {
				for _, wb := range wrapPathOrText(badgePlain, contW, contW) {
					if theme.NoColor {
						out = append(out, contIndent+theme.Muted.Render(wb))
					} else {
						out = append(out, contIndent+listBadgeStyle(theme, it.Badge, it.Locked).Render(wb))
					}
				}
			}
		}
	}

	if showDesc && it.Description != "" {
		descIndent := contIndent
		descW := max(maxW-lipgloss.Width(descIndent), 4)
		for _, wd := range wrapPathOrText(it.Description, descW, descW) {
			out = append(out, descIndent+theme.Muted.Render(wd))
		}
	}
	return out
}

func renderWrappedCardItem(theme tui.Theme, it tui.ListItem, isCursor bool, maxW int) []string {
	prefixPlain := "  "
	prefixStyled := "  "
	if isCursor {
		prefixPlain = "> "
		if theme.NoColor {
			prefixStyled = "> "
		} else {
			prefixStyled = theme.Cursor.Render("> ")
		}
	}
	titleStyle := theme.Title
	if isCursor {
		titleStyle = theme.Cursor
	}
	cleanTitle := tui.SanitizeText(it.Title)
	badgePlain := ""
	badgeStyled := ""
	if it.Badge != "" {
		badgePlain = "[" + tui.SanitizeText(it.Badge) + "]"
		if theme.NoColor {
			badgeStyled = badgePlain
		} else {
			badgeStyled = listBadgeStyle(theme, it.Badge, it.Locked).Render(badgePlain)
		}
	}

	contIndent := "    "
	if maxW <= 14 {
		contIndent = "  "
	}
	firstW := max(maxW-lipgloss.Width(prefixPlain), 4)
	contW := max(maxW-lipgloss.Width(contIndent), 4)

	var out []string
	switch {
	case badgePlain == "" && lipgloss.Width(prefixPlain+cleanTitle) <= maxW:
		out = append(out, prefixStyled+titleStyle.Render(cleanTitle))
	case badgePlain != "" && lipgloss.Width(prefixPlain+cleanTitle+"  "+badgePlain) <= maxW:
		out = append(out, prefixStyled+titleStyle.Render(cleanTitle)+"  "+badgeStyled)
	default:
		for idx, wt := range wrapPathOrText(cleanTitle, firstW, contW) {
			if idx == 0 {
				out = append(out, prefixStyled+titleStyle.Render(wt))
			} else {
				out = append(out, contIndent+titleStyle.Render(wt))
			}
		}
		if badgeStyled != "" {
			if len(out) > 0 && lipgloss.Width(out[len(out)-1])+2+lipgloss.Width(badgePlain) <= maxW {
				out[len(out)-1] += "  " + badgeStyled
			} else {
				for _, wb := range wrapPathOrText(badgePlain, contW, contW) {
					if theme.NoColor {
						out = append(out, contIndent+wb)
					} else {
						out = append(out, contIndent+listBadgeStyle(theme, it.Badge, it.Locked).Render(wb))
					}
				}
			}
		}
	}

	if it.Description != "" {
		for _, wd := range wrapPathOrText(it.Description, contW, contW) {
			out = append(out, contIndent+theme.Muted.Render(wd))
		}
	}
	return out
}

func clickedListBlockIndex(zonePrefix string, count int, msg tea.MouseMsg) (int, bool) {
	mc, ok := msg.(tea.MouseClickMsg)
	if !ok || mc.Button != tea.MouseLeft || zone.DefaultManager == nil || zonePrefix == "" {
		return -1, false
	}
	for i := range count {
		if zone.Get(zonePrefix + "item-" + strconv.Itoa(i)).InBounds(mc) {
			return i, true
		}
	}
	return -1, false
}
