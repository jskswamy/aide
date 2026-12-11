package tui

import (
	"strings"

	"charm.land/lipgloss/v2"
)

// LogoHeight is the row count of the compact aide wordmark returned by RenderLogo.
const LogoHeight = 2

var (
	logoBlockLines = [LogoHeight]string{
		"▄▀█ █ █▀▄ █▀▀",
		"█▀█ █ █▄▀ ██▄",
	}
	logoASCIILines = [LogoHeight]string{
		` /\  o  _|  _ `,
		`/__\ | (_| (/_`,
	}
)

// RenderLogo returns the 2-row compact aide wordmark styled with zero-background
// Option B foregrounds (bold blue top row, bold cyan bottom row), or a pure
// ASCII monochrome fallback when theme.NoColor is true. Returns nil when the
// available viewport (maxW x maxH) cannot fit the wordmark without clipping.
func RenderLogo(theme Theme, maxW, maxH int) []string {
	raw := logoBlockLines
	if theme.NoColor {
		raw = logoASCIILines
	}
	if maxH < LogoHeight || maxW < lipgloss.Width(raw[0]) {
		return nil
	}
	if theme.NoColor {
		return []string{raw[0], raw[1]}
	}
	return []string{
		theme.HeadingBar.Render(raw[0]),
		theme.SubheadingBar.Render(raw[1]),
	}
}

// RenderLogoHeading renders the 2-row aide wordmark beside a primary title (and
// optional pre-styled rightBadge) on row 0, an optional muted subtitle on row 1,
// and a full-width hairline divider on row 2. Returns nil when the viewport is
// below 64x18 or the title (+ rightBadge) does not fit beside the wordmark
// without truncation, allowing callers to fall back to their compact header.
func RenderLogoHeading(theme Theme, title, subtitle, rightBadge string, maxW, maxH int) []string {
	if maxW < 64 || maxH < 18 {
		return nil
	}
	logo := RenderLogo(theme, maxW, maxH)
	if len(logo) != LogoHeight {
		return nil
	}
	logoW := lipgloss.Width(logo[0])
	remW := maxW - logoW - 2
	title = SanitizeText(title)
	titleW := lipgloss.Width(title)
	rightW := lipgloss.Width(rightBadge)
	needW := titleW
	if rightW > 0 {
		needW += 2 + rightW
	}
	if remW <= 0 || needW > remW {
		return nil
	}

	row0 := logo[0] + "  " + theme.HeadingBar.Render(title)
	if rightW > 0 {
		row0 += strings.Repeat(" ", remW-titleW-rightW) + rightBadge
	}
	row1 := logo[1]
	if sub := SanitizeText(subtitle); sub != "" {
		if strings.ContainsAny(sub, "/~") {
			sub = MiddleEllipsizePath(sub, remW)
		} else {
			sub = Truncate(sub, remW)
		}
		row1 += "  " + theme.Muted.Render(sub)
	}
	return []string{row0, row1, RenderDivider(theme, maxW)}
}
