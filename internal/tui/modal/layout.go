package modal

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

// renderHeadingBar renders a clean full-width heading with left title and
// optional clickable right badge, wrapping cleanly at narrow widths without
// ellipsis truncation.
func renderHeadingBar(theme tui.Theme, left, right, rightZoneID string, width int) string {
	maxW := max(width, 1)
	left = tui.SanitizeText(left)
	right = tui.SanitizeText(right)

	markRight := func(s string) string {
		if rightZoneID != "" && zone.DefaultManager != nil && maxW >= 24 && s != "" {
			return zone.Mark(rightZoneID, s)
		}
		return s
	}

	if right == "" {
		wrapped := wrapStringClean(left, maxW)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}
		lines := make([]string, 0, len(wrapped))
		for _, wl := range wrapped {
			lines = append(lines, theme.HeadingBar.Render(wl))
		}
		return strings.Join(lines, "\n")
	}

	leftW := lipgloss.Width(left)
	rightW := lipgloss.Width(right)
	if leftW+2+rightW <= maxW {
		gap := strings.Repeat(" ", max(maxW-leftW-rightW, 1))
		return theme.HeadingBar.Render(left) + gap + markRight(theme.KeyBadge.Render(right))
	}

	var barLines []string
	for _, wl := range wrapStringClean(left, maxW) {
		barLines = append(barLines, theme.HeadingBar.Render(wl))
	}
	if rightW <= maxW {
		barLines = append(barLines, markRight(theme.KeyBadge.Render(right)))
	} else {
		for _, wr := range wrapStringClean(right, maxW) {
			barLines = append(barLines, theme.KeyBadge.Render(wr))
		}
	}
	return strings.Join(barLines, "\n")
}

// renderSubheadingBar renders a section subheader using Theme.SubheadingBar
// with a left accent bar, subtle trailing hairline, and optional right-aligned
// status/scroll badge, wrapping cleanly when narrow.
func renderSubheadingBar(theme tui.Theme, title, right string, width int) string {
	maxW := max(width, 1)
	title = tui.SanitizeText(title)
	right = tui.SanitizeText(right)

	prefix := "▎ "
	prefixed := prefix + title
	if right == "" {
		if lipgloss.Width(prefixed) <= maxW {
			rem := maxW - lipgloss.Width(prefixed) - 1
			line := theme.SubheadingBar.Render(prefixed)
			if rem >= 3 {
				line += " " + theme.Muted.Render(strings.Repeat("─", rem))
			}
			return line
		}
		wrapped := wrapStringClean(title, max(maxW-lipgloss.Width(prefix), 1))
		out := make([]string, 0, len(wrapped))
		for i, wl := range wrapped {
			lead := prefix
			if i > 0 {
				lead = "  "
			}
			out = append(out, theme.SubheadingBar.Render(lead+wl))
		}
		return strings.Join(out, "\n")
	}

	leftW := lipgloss.Width(prefixed)
	rightW := lipgloss.Width(right)
	if leftW+2+rightW <= maxW {
		gapW := maxW - leftW - rightW
		if gapW >= 5 {
			return theme.SubheadingBar.Render(prefixed) + " " + theme.Muted.Render(strings.Repeat("─", gapW-2)) + " " + theme.Muted.Render(right)
		}
		return theme.SubheadingBar.Render(prefixed) + strings.Repeat(" ", gapW) + theme.Muted.Render(right)
	}
	var lines []string
	for i, wl := range wrapStringClean(title, max(maxW-lipgloss.Width(prefix), 1)) {
		lead := prefix
		if i > 0 {
			lead = "  "
		}
		lines = append(lines, theme.SubheadingBar.Render(lead+wl))
	}
	for _, wr := range wrapStringClean(right, maxW) {
		lines = append(lines, theme.Muted.Render(wr))
	}
	return strings.Join(lines, "\n")
}

// renderSubheadingWithWidget renders a SubheadingBar on the left with a
// pre-styled clickable widget (such as the Scope selector) aligned on the right
// when they fit on one line, returning false for inline when they cannot share
// the line cleanly.
func renderSubheadingWithWidget(theme tui.Theme, title, widget string, width int) (line string, inline bool) {
	maxW := max(width, 1)
	title = tui.SanitizeText(title)
	widgetW := lipgloss.Width(widget)
	prefixed := "▎ " + title
	titleW := lipgloss.Width(prefixed)

	if widget == "" || titleW+2+widgetW > maxW {
		return renderSubheadingBar(theme, title, "", maxW), false
	}

	left := theme.SubheadingBar.Render(prefixed)
	gapW := maxW - titleW - widgetW
	if gapW >= 5 {
		return left + " " + theme.Muted.Render(strings.Repeat("─", gapW-2)) + " " + widget, true
	}
	return left + strings.Repeat(" ", max(gapW, 1)) + widget, true
}

// renderWrappedKeyHints renders "k:desc  k2:desc2" hints cleanly across one or
// more lines within maxW without ellipsis truncation.
func renderWrappedKeyHints(theme tui.Theme, raw string, maxW int) []string {
	w := max(maxW, 1)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}

	tokens := strings.Split(raw, "  ")
	type hintTok struct {
		raw      string
		styled   string
		width    int
	}
	parsed := make([]hintTok, 0, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		var styled string
		if theme.NoColor {
			styled = theme.Muted.Render(tok)
		} else if k, v, ok := strings.Cut(tok, ":"); ok && k != "" {
			styled = theme.KeyBadge.Render(k) + theme.KeyDesc.Render(":"+v)
		} else {
			styled = theme.KeyDesc.Render(tok)
		}
		parsed = append(parsed, hintTok{
			raw:    tok,
			styled: styled,
			width:  lipgloss.Width(tok),
		})
	}
	if len(parsed) == 0 {
		return nil
	}

	var out []string
	curStyled := ""
	curPlain := ""
	curW := 0
	flush := func() {
		if theme.NoColor {
			if curPlain != "" {
				out = append(out, theme.Muted.Render(curPlain))
				curPlain = ""
				curW = 0
			}
			return
		}
		if curStyled != "" {
			out = append(out, curStyled)
			curStyled = ""
			curW = 0
		}
	}

	for _, tok := range parsed {
		if tok.width > w {
			flush()
			for _, part := range wrapStringClean(tok.raw, w) {
				if theme.NoColor {
					out = append(out, theme.Muted.Render(part))
				} else {
					out = append(out, theme.KeyDesc.Render(part))
				}
			}
			continue
		}
		switch {
		case curW == 0:
			curStyled = tok.styled
			curPlain = tok.raw
			curW = tok.width
		case curW+2+tok.width <= w:
			curStyled += "  " + tok.styled
			curPlain += "  " + tok.raw
			curW += 2 + tok.width
		default:
			flush()
			curStyled = tok.styled
			curPlain = tok.raw
			curW = tok.width
		}
	}
	flush()
	return out
}

// renderWrappedDetailBox renders an accented multi-line detail block with a
// left gutter and clean wrapping across all lines (zero ellipsis truncation).
func renderWrappedDetailBox(theme tui.Theme, title, body, subDetail string, maxW int) []string {
	w := max(maxW, 1)
	gutter := ""
	contentW := w
	if !theme.NoColor && w >= 6 {
		gutter = theme.StatusInfo.Render("▎ ")
		contentW = max(w-2, 1)
	}

	var out []string
	title = tui.SanitizeText(strings.TrimSpace(title))
	body = tui.SanitizeText(strings.TrimSpace(body))
	subDetail = tui.SanitizeText(strings.TrimSpace(subDetail))

	switch {
	case title != "" && body != "":
		lead := title + ": "
		leadW := utf8.RuneCountInString(lead)
		if leadW+4 <= contentW {
			wrapped := wrapIndentedClean(lead, "", body, contentW)
			for i, wl := range wrapped {
				if i == 0 {
					if rest, ok := strings.CutPrefix(wl, title); ok {
						out = append(out, gutter+theme.Title.Render(title)+theme.Muted.Render(rest))
						continue
					}
				}
				out = append(out, gutter+theme.Muted.Render(wl))
			}
		} else {
			for _, wl := range wrapStringClean(title+":", contentW) {
				out = append(out, gutter+theme.Title.Render(wl))
			}
			for _, wl := range wrapStringClean(body, contentW) {
				out = append(out, gutter+theme.Muted.Render(wl))
			}
		}
	case title != "":
		for _, wl := range wrapStringClean(title, contentW) {
			out = append(out, gutter+theme.Title.Render(wl))
		}
	case body != "":
		for _, wl := range wrapStringClean(body, contentW) {
			out = append(out, gutter+theme.Muted.Render(wl))
		}
	}

	if subDetail != "" {
		for _, wl := range wrapStringClean(subDetail, contentW) {
			out = append(out, gutter+theme.Muted.Render(wl))
		}
	}

	if len(out) == 0 {
		return []string{""}
	}
	return out
}

// scrollIndicatorText formats a compact scroll position indicator when total > visible.
func scrollIndicatorText(theme tui.Theme, offset, visible, total int) string {
	if total <= visible || visible <= 0 || total <= 0 {
		return ""
	}
	end := min(offset+visible, total)
	arrows := "↑↓"
	if offset <= 0 {
		arrows = "↓"
	} else if end >= total {
		arrows = "↑"
	}
	if theme.NoColor {
		switch arrows {
		case "↓":
			arrows = "v"
		case "↑":
			arrows = "^"
		default:
			arrows = "^v"
		}
	}
	return fmt.Sprintf("%s %d-%d/%d", arrows, offset+1, end, total)
}

// wrapIndentedClean wraps text with firstPrefix on line 0 and contPrefix on
// subsequent lines so total width per line never exceeds width.
func wrapIndentedClean(firstPrefix, contPrefix, text string, width int) []string {
	maxW := max(width, 1)
	firstW := lipgloss.Width(firstPrefix)
	contW := lipgloss.Width(contPrefix)
	if firstW >= maxW-2 || contW >= maxW-2 {
		return wrapStringClean(firstPrefix+text, maxW)
	}
	if text == "" {
		return []string{firstPrefix}
	}

	firstBudget := max(maxW-firstW, 1)
	contBudget := max(maxW-contW, 1)

	if firstBudget == contBudget {
		wrapped := wrapStringClean(text, firstBudget)
		if len(wrapped) == 0 {
			return []string{firstPrefix}
		}
		out := make([]string, len(wrapped))
		for i, line := range wrapped {
			if i == 0 {
				out[i] = firstPrefix + line
			} else {
				out[i] = contPrefix + line
			}
		}
		return out
	}

	var out []string
	rem := strings.TrimSpace(text)
	lineIdx := 0
	for rem != "" {
		pfx := contPrefix
		budget := contBudget
		if lineIdx == 0 {
			pfx = firstPrefix
			budget = firstBudget
		}
		chunk, rest := takeWrappedSegment(rem, budget)
		out = append(out, pfx+chunk)
		rem = strings.TrimLeft(rest, " \t")
		lineIdx++
	}
	if len(out) == 0 {
		return []string{firstPrefix}
	}
	return out
}

// wrapStringClean wraps s to display width <= max(width, 1), breaking cleanly on
// whitespace first and on path/punctuation boundaries (/, ,, :, -, _) for long
// tokens like paths or URLs before falling back to hard rune breaks.
func wrapStringClean(s string, width int) []string {
	maxW := max(width, 1)
	if s == "" {
		return nil
	}
	var out []string
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	for _, para := range strings.Split(norm, "\n") {
		trimmed := strings.TrimRight(para, " \t")
		if strings.TrimSpace(trimmed) == "" {
			out = append(out, "")
			continue
		}
		rem := trimmed
		for rem != "" {
			chunk, rest := takeWrappedSegment(rem, maxW)
			out = append(out, chunk)
			rem = strings.TrimLeft(rest, " \t")
		}
	}
	return out
}

func takeWrappedSegment(s string, maxW int) (chunk, rest string) {
	if maxW <= 0 {
		return "", s
	}
	if lipgloss.Width(s) <= maxW {
		return s, ""
	}

	runes := []rune(s)
	col := 0
	lastSpace := -1
	lastSep := -1
	limitIdx := 0

	for i, r := range runes {
		rw := runeWidth(r)
		if col+rw > maxW {
			break
		}
		col += rw
		limitIdx = i + 1
		if r == ' ' || r == '\t' {
			lastSpace = i
		} else if isWrapBreakRune(r) && i > 0 && i+1 < len(runes) {
			lastSep = i + 1
		}
	}

	if limitIdx == 0 {
		// Single wide rune wider than maxW: make progress with 1 rune.
		return string(runes[:1]), string(runes[1:])
	}

	if lastSpace > 0 {
		return strings.TrimRight(string(runes[:lastSpace]), " \t"), string(runes[lastSpace+1:])
	}
	if lastSep > 0 && lastSep >= max(limitIdx/4, 1) {
		return string(runes[:lastSep]), string(runes[lastSep:])
	}
	return string(runes[:limitIdx]), string(runes[limitIdx:])
}

func isWrapBreakRune(r rune) bool {
	switch r {
	case '/', ',', ':', ';', '-', '_', '?', '&', '=':
		return true
	default:
		return false
	}
}

func runeWidth(r rune) int {
	if r >= 0x20 && r <= 0x7E {
		return 1
	}
	return max(lipgloss.Width(string(r)), 0)
}

func splitAllLines(parts []string) []string {
	var out []string
	for _, p := range parts {
		if p == "" {
			out = append(out, "")
			continue
		}
		out = append(out, strings.Split(p, "\n")...)
	}
	return out
}

// assembleModalLines combines top chrome, middle body, and bottom footer into
// exactly targetH rows, preserving top and bottom lines when clamping and
// padding blank rows between body and bottom when shorter than targetH.
func assembleModalLines(top, body, bottom []string, targetH int) []string {
	if targetH <= 0 {
		return nil
	}
	totalChrome := len(top) + len(bottom)
	if totalChrome >= targetH {
		var out []string
		if len(top) > 0 && targetH > len(bottom) {
			takeTop := min(len(top), targetH-len(bottom))
			out = append(out, top[:takeTop]...)
			out = append(out, bottom...)
			return out
		}
		if len(bottom) >= targetH {
			return append([]string(nil), bottom[len(bottom)-targetH:]...)
		}
		return append(out, top[:targetH]...)
	}

	bodyBudget := targetH - totalChrome
	trimmedBody := body
	if len(trimmedBody) > bodyBudget {
		trimmedBody = trimmedBody[:bodyBudget]
	}

	out := make([]string, 0, targetH)
	out = append(out, top...)
	out = append(out, trimmedBody...)
	for len(out) < targetH-len(bottom) {
		out = append(out, "")
	}
	out = append(out, bottom...)
	return out
}
