package tui

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
)

// CursorGlyph is the canonical active-row cursor prefix shared across all
// lists, property sheets, navigation rails, and overlays.
const CursorGlyph = "▸ "

// RenderHeading renders a view's primary heading with a full-width muted
// hairline rule underneath, wrapping cleanly without ellipsis truncation.
func RenderHeading(theme Theme, title string, maxW int) []string {
	w := max(maxW, 1)
	clean := SanitizeText(title)
	if clean == "" {
		clean = " "
	}
	wrapped := WrapPathOrText(clean, w, w)
	out := make([]string, 0, len(wrapped)+1)
	for _, wl := range wrapped {
		out = append(out, theme.HeadingBar.Render(wl))
	}
	out = append(out, theme.Muted.Render(strings.Repeat("─", w)))
	return out
}

// RenderSubheading renders a section subheader with a left accent bar ("▎ ")
// and a subtle trailing muted hairline when space permits.
func RenderSubheading(theme Theme, title string, maxW int) []string {
	return RenderSubheadingWithRight(theme, title, "", maxW)
}

// RenderSubheadingWithRight renders a section subheader ("▎ Title ─── right")
// with an optional right-aligned muted badge, wrapping cleanly when narrow.
func RenderSubheadingWithRight(theme Theme, title, right string, maxW int) []string {
	w := max(maxW, 1)
	clean := SanitizeText(title)
	right = SanitizeText(right)
	if clean == "" {
		return nil
	}

	prefix := "▎ "
	prefixW := lipgloss.Width(prefix)
	if w <= prefixW+2 {
		wrapped := WrapPathOrText(clean, w, w)
		out := make([]string, 0, len(wrapped))
		for _, wl := range wrapped {
			out = append(out, theme.SubheadingBar.Render(wl))
		}
		if right != "" {
			for _, wr := range WrapPathOrText(right, w, w) {
				out = append(out, theme.Muted.Render(wr))
			}
		}
		return out
	}

	prefixed := prefix + clean
	leftW := lipgloss.Width(prefixed)
	if right == "" {
		if leftW <= w {
			rem := w - leftW - 1
			line := theme.SubheadingBar.Render(prefixed)
			if rem >= 3 {
				line += " " + theme.Muted.Render(strings.Repeat("─", rem))
			}
			return []string{line}
		}
		return wrapSubheadingLines(theme, clean, prefix, w)
	}

	rightW := lipgloss.Width(right)
	if leftW+2+rightW <= w {
		gapW := w - leftW - rightW
		if gapW >= 5 {
			return []string{
				theme.SubheadingBar.Render(prefixed) + " " +
					theme.Muted.Render(strings.Repeat("─", gapW-2)) + " " +
					theme.Muted.Render(right),
			}
		}
		return []string{theme.SubheadingBar.Render(prefixed) + strings.Repeat(" ", gapW) + theme.Muted.Render(right)}
	}

	out := wrapSubheadingLines(theme, clean, prefix, w)
	for _, wr := range WrapPathOrText(right, w, w) {
		out = append(out, theme.Muted.Render(wr))
	}
	return out
}

func wrapSubheadingLines(theme Theme, title, prefix string, maxW int) []string {
	prefixW := lipgloss.Width(prefix)
	wrapped := WrapPathOrText(title, max(maxW-prefixW, 1), max(maxW-prefixW, 1))
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		lead := prefix
		if i > 0 {
			lead = strings.Repeat(" ", prefixW)
		}
		out = append(out, theme.SubheadingBar.Render(lead+wl))
	}
	return out
}

// RenderSplitPane joins leftLines and rightLines side by side with a single
// muted vertical divider (" │ ") and equalized height paneH, avoiding nested
// rounded box borders inside an already-framed canvas or modal.
func RenderSplitPane(theme Theme, leftLines, rightLines []string, leftW, rightW, paneH int) []string {
	h := max(paneH, 1)
	lw := max(leftW, 1)
	rw := max(rightW, 1)
	sep := " " + theme.Muted.Render("│") + " "

	out := make([]string, h)
	for i := 0; i < h; i++ {
		l := ""
		if i < len(leftLines) {
			l = leftLines[i]
		}
		r := ""
		if i < len(rightLines) {
			r = rightLines[i]
		}
		lVis := lipgloss.Width(l)
		if lVis > lw {
			l = Truncate(l, lw)
			lVis = lipgloss.Width(l)
		}
		if lVis < lw {
			l += strings.Repeat(" ", lw-lVis)
		}
		if lipgloss.Width(r) > rw {
			r = Truncate(r, rw)
		}
		out[i] = l + sep + r
	}
	return out
}

// FormatScrollBadge formats a compact scroll indicator ("↓ 1-12/28",
// "↑ 15-28/28", "↑↓ 5-18/28") or returns "" when all lines fit.
func FormatScrollBadge(offset, visH, total int) string {
	if total <= visH || visH <= 0 {
		return ""
	}
	start := min(max(offset, 0)+1, total)
	end := min(max(offset, 0)+visH, total)
	switch {
	case offset > 0 && end < total:
		return fmt.Sprintf("↑↓ %d-%d/%d", start, end, total)
	case offset > 0:
		return fmt.Sprintf("↑ %d-%d/%d", start, end, total)
	default:
		return fmt.Sprintf("↓ %d-%d/%d", start, end, total)
	}
}

// AttachScrollBadge right-aligns a scroll badge onto the last footer line
// without creating an orphan left-aligned indicator row.
func AttachScrollBadge(theme Theme, footerLines []string, badge string, maxW int) []string {
	if badge == "" {
		return footerLines
	}
	w := max(maxW, 1)
	styledBadge := theme.Muted.Render(badge)
	badgeW := lipgloss.Width(badge)
	out := make([]string, len(footerLines))
	copy(out, footerLines)
	if len(out) == 0 {
		pad := strings.Repeat(" ", max(w-badgeW, 0))
		return []string{pad + styledBadge}
	}
	last := out[len(out)-1]
	lastW := lipgloss.Width(last)
	if lastW+2+badgeW <= w {
		out[len(out)-1] = last + strings.Repeat(" ", w-lastW-badgeW) + styledBadge
		return out
	}
	pad := strings.Repeat(" ", max(w-badgeW, 0))
	return append(out, pad+styledBadge)
}

// ComputeBadgePadWidth computes a consistent title column width for a slice of
// items so trailing badges align in one vertical column while respecting maxW.
// Returns 0 if no item has a badge or maxW is too tight for columnar layout.
func ComputeBadgePadWidth(titles, badges []string, leadW, maxW int) int {
	maxTitleW := 0
	maxBadgeW := 0
	hasBadge := false
	for i := range titles {
		if i < len(badges) && badges[i] != "" {
			hasBadge = true
			if bw := lipgloss.Width(badges[i]); bw > maxBadgeW {
				maxBadgeW = bw
			}
		}
		if tw := lipgloss.Width(titles[i]); tw > maxTitleW {
			maxTitleW = tw
		}
	}
	if !hasBadge || maxTitleW == 0 {
		return 0
	}
	// Cap title column so at least the widest badge fits on the same line.
	const minGap = 2
	availForTitle := maxW - leadW - minGap - maxBadgeW
	if availForTitle < 8 {
		return 0
	}
	return min(maxTitleW, availForTitle)
}

// FitTextInputWidth configures ti's inner viewport width so ti.View()
// (including ti.Prompt and the 1-cell cursor) never exceeds availCols and
// never triggers spurious trailing "..." truncation on padded placeholders.
func FitTextInputWidth(ti *textinput.Model, availCols int) {
	if ti == nil {
		return
	}
	w := max(availCols-lipgloss.Width(ti.Prompt)-2, 4)
	ti.SetWidth(w)
}

// MiddleEllipsizePath shortens a long filesystem path to fit maxW columns while
// preserving both the leading prefix (e.g. "~/") and the final filename.
func MiddleEllipsizePath(path string, maxW int) string {
	clean := SanitizeText(strings.TrimSpace(path))
	if maxW <= 0 || clean == "" {
		return ""
	}
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW <= 6 {
		return Truncate(clean, maxW)
	}
	slash := strings.LastIndex(clean, "/")
	if slash > 0 && slash < len(clean)-1 {
		tail := clean[slash:] // includes leading "/"
		tailW := lipgloss.Width(tail)
		if tailW+4 <= maxW {
			headBudget := maxW - tailW - 3
			headEnd := runeBoundaryAtWidth(clean[:slash], headBudget)
			return clean[:headEnd] + "..." + tail
		}
	}
	half := (maxW - 3) / 2
	headEnd := runeBoundaryAtWidth(clean, max(half, 1))
	tailBudget := maxW - 3 - lipgloss.Width(clean[:headEnd])
	runes := []rune(clean)
	tailChars := 0
	accW := 0
	for i := len(runes) - 1; i >= 0; i-- {
		rw := lipgloss.Width(string(runes[i]))
		if accW+rw > tailBudget {
			break
		}
		accW += rw
		tailChars++
	}
	if tailChars > 0 {
		return clean[:headEnd] + "..." + string(runes[len(runes)-tailChars:])
	}
	return Truncate(clean, maxW)
}

// WrapPathOrText wraps text onto lines fitting within firstW (line 0) and
// contW (lines 1+), breaking cleanly on whitespace and '/' path boundaries.
func WrapPathOrText(text string, firstW, contW int) []string {
	text = strings.TrimSpace(SanitizeText(text))
	if text == "" {
		return nil
	}
	fw := max(firstW, 1)
	cw := max(contW, 1)

	var out []string
	rem := text
	limit := fw
	for rem != "" {
		if lipgloss.Width(rem) <= limit {
			out = append(out, rem)
			break
		}
		cut := findCleanBreak(rem, limit)
		if cut <= 0 {
			cut = runeBoundaryAtWidth(rem, limit)
		}
		if cut <= 0 {
			_, sz := utf8.DecodeRuneInString(rem)
			cut = max(sz, 1)
		}
		head := strings.TrimRight(rem[:cut], " \t")
		if head != "" {
			out = append(out, head)
		}
		rem = strings.TrimLeft(rem[cut:], " \t")
		limit = cw
	}
	return out
}

// WrapPreservingIndent wraps a single line of YAML or code while preserving
// its leading spaces on line 0 and indenting continuation lines cleanly.
func WrapPreservingIndent(line string, maxW int) []string {
	w := max(maxW, 1)
	clean := strings.TrimRight(SanitizeText(line), " \t")
	if clean == "" {
		return []string{""}
	}
	if lipgloss.Width(clean) <= w {
		return []string{clean}
	}
	leadLen := len(clean) - len(strings.TrimLeft(clean, " "))
	lead := clean[:leadLen]
	rest := clean[leadLen:]
	contLead := lead + "  "
	if lipgloss.Width(contLead) >= w-4 {
		contLead = lead
	}
	if lipgloss.Width(lead) >= w-4 {
		lead = ""
		contLead = ""
	}
	wrapped := WrapPathOrText(rest, max(w-lipgloss.Width(lead), 1), max(w-lipgloss.Width(contLead), 1))
	if len(wrapped) == 0 {
		return []string{lead}
	}
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			out = append(out, lead+wl)
		} else {
			out = append(out, contLead+wl)
		}
	}
	return out
}

func findCleanBreak(s string, maxW int) int {
	lastSpace := -1
	lastSlash := -1
	for idx, r := range s {
		end := idx + utf8.RuneLen(r)
		if lipgloss.Width(s[:end]) > maxW {
			break
		}
		if r == ' ' || r == '\t' {
			lastSpace = idx
		} else if r == '/' && end < len(s) {
			lastSlash = end
		}
	}
	if lastSpace > 0 {
		return lastSpace
	}
	if lastSlash > 0 {
		return lastSlash
	}
	return -1
}

func runeBoundaryAtWidth(s string, maxW int) int {
	best := 0
	for idx, r := range s {
		end := idx + utf8.RuneLen(r)
		if lipgloss.Width(s[:end]) > maxW {
			break
		}
		best = end
	}
	return best
}

// ModalFrameDims computes responsive outer box, inner content, border, and
// horizontal padding dimensions for centered TUI modals within termW x termH.
func ModalFrameDims(termW, termH int) (boxW, boxH, innerW, innerH int, useBorder bool, padX int) {
	termW = max(termW, 1)
	termH = max(termH, 1)

	switch {
	case termW >= 28 && termH >= 10:
		switch {
		case termW >= 140:
			boxW = min(termW-8, 160)
		case termW >= 96:
			boxW = termW - 6
		default:
			boxW = min(termW-4, 90)
		}
		if termH >= 24 {
			boxH = min(termH-2, 42)
		} else {
			boxH = min(termH-2, max(20, min((termH*3)/4, 32)))
		}
		useBorder = true
		padX = 1
		innerW = max(boxW-4, 1)
		innerH = max(boxH-2, 1)
	case termW >= 12 && termH >= 6:
		boxW = termW
		boxH = termH
		useBorder = true
		padX = 0
		innerW = max(boxW-2, 1)
		innerH = max(boxH-2, 1)
	default:
		boxW = termW
		boxH = termH
		useBorder = false
		padX = 0
		innerW = termW
		innerH = termH
	}
	return boxW, boxH, innerW, innerH, useBorder, padX
}

// ClampViewport truncates s to at most maxH lines and maxW display columns per
// line, normalizing CRLF line endings.
func ClampViewport(s string, maxW, maxH int) string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > maxH {
		raw = raw[:maxH]
	}
	for i := range raw {
		if lipgloss.Width(raw[i]) > maxW {
			raw[i] = Truncate(raw[i], maxW)
		}
	}
	return strings.Join(raw, "\n")
}
