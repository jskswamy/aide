package tui

import (
	"fmt"
	"regexp"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"
)

var staticANSIEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)

// MatchesControlByte reports whether km represents the ASCII control byte b
// (0x01..0x1f excluding ESC 0x1b). Lock modifiers (CapsLock, NumLock) are
// ignored so hotkeys remain responsive regardless of lock state.
func MatchesControlByte(km tea.KeyPressMsg, b byte) bool {
	if b < 0x01 || b > 0x1f || b == 0x1b {
		return false
	}
	mod := km.Mod &^ (tea.ModCapsLock | tea.ModNumLock)
	switch {
	case b == 0x09:
		return (mod == tea.ModCtrl && km.Code == 'i') || (mod == 0 && km.Code == tea.KeyTab)
	case b == 0x0d:
		return (mod == tea.ModCtrl && km.Code == 'm') || (mod == 0 && km.Code == tea.KeyEnter)
	case b <= 0x1a:
		return mod == tea.ModCtrl && km.Code == rune(b+0x60)
	case b == 0x1c, b == 0x1d:
		return mod == tea.ModCtrl && km.Code == rune(b+0x40)
	case b == 0x1e:
		return (mod == tea.ModCtrl || mod == tea.ModCtrl|tea.ModShift) && (km.Code == '^' || km.Code == '6')
	case b == 0x1f:
		return (mod == tea.ModCtrl || mod == tea.ModCtrl|tea.ModShift) && (km.Code == '_' || km.Code == '-')
	default:
		return false
	}
}

// ListBlock holds the rendered lines of one list item (or header block) along
// with its optional BubbleZone ID and selection state.
type ListBlock struct {
	Lines    []string
	ZoneID   string
	Selected bool
}

// RenderAlignedRow renders a cursor-aligned list item row with an optional
// right-aligned badge, wrapping cleanly when narrower than padW+badgeW.
func RenderAlignedRow(theme Theme, title, rawBadge string, badgeStyle lipgloss.Style, isCur bool, padW, maxW int) []string {
	cleanTitle := SanitizeText(title)
	leadPlain := "  "
	leadStyled := "  "
	titleStyle := theme.Title
	if isCur {
		leadPlain = CursorGlyph
		if theme.NoColor {
			leadStyled = CursorGlyph
		} else {
			leadStyled = theme.Cursor.Render(CursorGlyph)
		}
		titleStyle = theme.Cursor
	}
	badgePlain := ""
	badgeStyled := ""
	if rawBadge != "" {
		badgePlain = "[" + SanitizeText(rawBadge) + "]"
		if theme.NoColor {
			badgeStyled = badgePlain
		} else {
			badgeStyled = badgeStyle.Render(badgePlain)
		}
	}

	leadW := lipgloss.Width(leadPlain)
	titleW := lipgloss.Width(cleanTitle)
	badgeW := lipgloss.Width(badgePlain)

	if padW > 0 && badgeStyled != "" && titleW <= padW && leadW+padW+2+badgeW <= maxW {
		gap := padW - titleW + 2
		return []string{leadStyled + titleStyle.Render(cleanTitle) + strings.Repeat(" ", gap) + badgeStyled}
	}
	oneLineW := leadW + titleW
	if badgeW > 0 {
		oneLineW += 2 + badgeW
	}
	if oneLineW <= maxW {
		line := leadStyled + titleStyle.Render(cleanTitle)
		if badgeStyled != "" {
			line += "  " + badgeStyled
		}
		return []string{line}
	}

	firstW := max(maxW-leadW, 4)
	contIndent := strings.Repeat(" ", leadW)
	wrapped := WrapPathOrText(cleanTitle, firstW, firstW)
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}
	out := make([]string, 0, len(wrapped)+1)
	for idx, wl := range wrapped {
		if idx == 0 {
			out = append(out, leadStyled+titleStyle.Render(wl))
		} else {
			out = append(out, contIndent+titleStyle.Render(wl))
		}
	}
	if badgeStyled != "" {
		lastW := lipgloss.Width(out[len(out)-1])
		if lastW+2+badgeW <= maxW {
			out[len(out)-1] += "  " + badgeStyled
		} else {
			for _, wb := range WrapPathOrText(badgePlain, firstW, firstW) {
				if theme.NoColor {
					out = append(out, contIndent+wb)
				} else {
					out = append(out, contIndent+badgeStyle.Render(wb))
				}
			}
		}
	}
	return out
}

// SliceBlocksForCursor slices blocks into a viewport of visH lines, optionally
// scrolling to keep the selected block in view, and attaches BubbleZone markers.
func SliceBlocksForCursor(blocks []ListBlock, curOff, visH int, followCursor bool) (lines []string, off, total int, hasSel bool) {
	visH = max(visH, 1)
	selStart, selEnd := 0, 0
	for _, b := range blocks {
		start := total
		total += len(b.Lines)
		if b.Selected && !hasSel {
			selStart = start
			selEnd = total
			hasSel = true
		}
	}
	maxOff := max(total-visH, 0)
	off = min(max(curOff, 0), maxOff)
	if followCursor && hasSel {
		if selStart < off {
			off = selStart
		}
		if selEnd-selStart > visH {
			off = selStart
		} else if selEnd > off+visH {
			off = selEnd - visH
		}
		off = min(max(off, 0), maxOff)
	}
	end := off + visH
	pos := 0
	for _, b := range blocks {
		bStart := pos
		bEnd := pos + len(b.Lines)
		pos = bEnd
		if bEnd <= off || bStart >= end {
			continue
		}
		from := max(off-bStart, 0)
		to := min(end-bStart, len(b.Lines))
		sl := b.Lines[from:to]
		if zone.DefaultManager != nil && b.ZoneID != "" && len(sl) > 0 {
			joined := zone.Mark(b.ZoneID, strings.Join(sl, "\n"))
			sl = strings.Split(joined, "\n")
		}
		lines = append(lines, sl...)
	}
	return lines, off, total, hasSel
}

// WrapHintsForWidth splits double-space-separated key hint tokens across lines
// within maxW, reserving space at >=64 cols for a trailing scroll badge.
func WrapHintsForWidth(theme Theme, raw string, maxW int) []string {
	if raw == "" {
		return nil
	}
	w := max(maxW, 1)
	lastLineBudget := w
	if w >= 64 {
		lastLineBudget = max(w-14, 24)
	}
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
		if lipgloss.Width(cur)+2+lipgloss.Width(tok) <= lastLineBudget {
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
		out = append(out, RenderKeyHints(theme, rl, w))
	}
	return out
}

// ResolveViewTheme returns DefaultTheme() when t is zero-valued.
func ResolveViewTheme(t Theme) Theme {
	if t.IsZero() {
		return DefaultTheme()
	}
	return t
}

// ResolveRenderWidth normalizes a static/terminal render width to at least 20
// (defaulting to 80 when <= 0).
func ResolveRenderWidth(w int) int {
	if w <= 0 {
		return 80
	}
	return max(w, 20)
}

// StripANSI removes ANSI CSI sequences from s unconditionally.
func StripANSI(s string) string {
	return staticANSIEscapeRE.ReplaceAllString(s, "")
}

// StripANSIIfNoColor removes ANSI CSI sequences from s when theme.NoColor is set.
func StripANSIIfNoColor(theme Theme, s string) string {
	if theme.NoColor {
		return StripANSI(s)
	}
	return s
}

// Plural formats n with word or word+"s".
func Plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// Paren formats s as " (s)" when non-empty, or "" when empty.
func Paren(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}

// RenderWrappedPrefix wraps text to fit within maxW alongside prefix, indenting
// continuation lines to match the prefix width and styling each line with style.
func RenderWrappedPrefix(style lipgloss.Style, prefix, text string, maxW int) []string {
	pw := lipgloss.Width(prefix)
	cont := strings.Repeat(" ", pw)
	wrapped := WrapPathOrText(text, max(maxW-pw, 8), max(maxW-pw, 8))
	if len(wrapped) == 0 {
		return nil
	}
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			out = append(out, style.Render(prefix+wl))
		} else {
			out = append(out, style.Render(cont+wl))
		}
	}
	return out
}
