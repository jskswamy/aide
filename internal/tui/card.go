package tui

import "charm.land/lipgloss/v2"

// CardLayoutCentered, CardLayoutInline, and CardLayoutFullscreen select how
// RenderCardFrame and CardInnerSize frame standalone TUI shells.
const (
	CardLayoutCentered   = "centered"
	CardLayoutInline     = "inline"
	CardLayoutFullscreen = "fullscreen"
)

// CardInnerSize returns the inner content dimensions (innerW, innerH) inside
// theme.ModalBox (which adds border + Padding(0, 1)) for layout and terminal size:
//   - fullscreen: (max(termW, 0), max(termH, 0))
//   - inline:     innerW = min(max(termW-4, 40), 132), innerH = min(max(termH-4, 12), 22),
//                 clamped to termW-4 and termH-2 when termW/termH > 0
//   - centered:   innerW = min(max(termW-6, 40), 132), innerH = min(max(termH-4, 14), 30),
//                 clamped to termW-4 and termH-2 when termW/termH > 0
func CardInnerSize(layout string, termW, termH int) (innerW, innerH int) {
	switch layout {
	case CardLayoutFullscreen:
		return max(termW, 0), max(termH, 0)
	case CardLayoutInline:
		innerW = min(max(termW-4, 40), 132)
		innerH = min(max(termH-4, 12), 22)
		if termW > 0 && innerW > termW-4 {
			innerW = max(termW-4, 1)
		}
		if termH > 0 && innerH > termH-2 {
			innerH = max(termH-2, 1)
		}
		return innerW, innerH
	default: // centered
		innerW = min(max(termW-6, 40), 132)
		innerH = min(max(termH-4, 14), 30)
		if termW > 0 && innerW > termW-4 {
			innerW = max(termW-4, 1)
		}
		if termH > 0 && innerH > termH-2 {
			innerH = max(termH-2, 1)
		}
		return innerW, innerH
	}
}

func cardBoxStyle(theme Theme) lipgloss.Style {
	if theme.ModalBox.GetBorderStyle() != (lipgloss.Border{}) {
		return theme.ModalBox
	}
	return NewTheme(ThemeOptions{}).ModalBox
}

// RenderCardFrame wraps inner content in theme.ModalBox and centers it via
// lipgloss.Place when layout is centered, renders bordered inline when inline,
// or returns inner unchanged when fullscreen.
func RenderCardFrame(theme Theme, layout, inner string, termW, termH int) string {
	switch layout {
	case CardLayoutFullscreen:
		return inner
	case CardLayoutInline:
		return cardBoxStyle(theme).Render(inner)
	default: // centered
		card := cardBoxStyle(theme).Render(inner)
		if termW > 0 && termH > 0 {
			return lipgloss.Place(termW, termH, lipgloss.Center, lipgloss.Center, card)
		}
		return card
	}
}
