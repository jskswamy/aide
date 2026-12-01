package tui

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	zone "github.com/lrstanley/bubblezone"
)

// NetworkModeOption describes a single selectable network mode in NetworkModePicker.
type NetworkModeOption struct {
	Value       string
	Title       string
	Description string
}

// NetworkModePicker is a reusable 3-row radio selector for sandbox network modes
// ("outbound", "unrestricted", and "none") with keyboard and bubblezone mouse support.
type NetworkModePicker struct {
	theme      Theme
	options    []NetworkModeOption
	selected   int
	cursor     int
	focused    bool
	zonePrefix string
}

// NewNetworkModePicker constructs a NetworkModePicker initialized to "outbound".
func NewNetworkModePicker(theme Theme) NetworkModePicker {
	EnsureZoneManager()
	return NetworkModePicker{
		theme: theme,
		options: []NetworkModeOption{
			{
				Value:       "outbound",
				Title:       "Outbound (filtered)",
				Description: "Allow standard HTTPS/SSH outbound traffic & permitted ports",
			},
			{
				Value:       "unrestricted",
				Title:       "Unrestricted",
				Description: "Allow all inbound and outbound network traffic",
			},
			{
				Value:       "none",
				Title:       "Offline (none)",
				Description: "Block all network access except localhost loopback",
			},
		},
		focused:    true,
		zonePrefix: fmt.Sprintf("nmp-%d-", atomic.AddUint64(&zoneSeq, 1)),
	}
}

// SetTheme updates the widget's theme.
func (p *NetworkModePicker) SetTheme(theme Theme) {
	p.theme = theme
}

// SetFocused controls whether the picker renders its cursor and accepts keyboard events.
func (p *NetworkModePicker) SetFocused(focused bool) {
	p.focused = focused
}

// Focused reports whether the picker currently has keyboard focus.
func (p NetworkModePicker) Focused() bool {
	return p.focused
}

// ZonePrefix returns the bubblezone ID prefix used to mark each mode row.
func (p NetworkModePicker) ZonePrefix() string {
	return p.zonePrefix
}

// SetZonePrefix overrides the bubblezone ID prefix (primarily for deterministic testing).
func (p *NetworkModePicker) SetZonePrefix(prefix string) {
	p.zonePrefix = prefix
}

// Options returns a copy of the available network mode options.
func (p NetworkModePicker) Options() []NetworkModeOption {
	return slices.Clone(p.options)
}

// SelectValue sets both the active mode and cursor to the option matching mode.
func (p *NetworkModePicker) SelectValue(mode string) bool {
	for i, opt := range p.options {
		if opt.Value == mode {
			p.selected = i
			p.cursor = i
			return true
		}
	}
	return false
}

// SyncSelected updates the active mode without moving the highlight cursor.
func (p *NetworkModePicker) SyncSelected(mode string) bool {
	for i, opt := range p.options {
		if opt.Value == mode {
			p.selected = i
			return true
		}
	}
	return false
}

// Value returns the active mode string (e.g. "outbound", "unrestricted", "none").
func (p NetworkModePicker) Value() string {
	return p.Selected().Value
}

// Selected returns the currently active NetworkModeOption.
func (p NetworkModePicker) Selected() NetworkModeOption {
	if p.selected < 0 || p.selected >= len(p.options) {
		return NetworkModeOption{}
	}
	return p.options[p.selected]
}

// Highlighted returns the NetworkModeOption currently under the cursor.
func (p NetworkModePicker) Highlighted() NetworkModeOption {
	if p.cursor < 0 || p.cursor >= len(p.options) {
		return NetworkModeOption{}
	}
	return p.options[p.cursor]
}

// Cursor returns the zero-based highlight row index.
func (p NetworkModePicker) Cursor() int {
	return p.cursor
}

// SetCursor moves the highlight cursor within bounds.
func (p *NetworkModePicker) SetCursor(idx int) {
	if len(p.options) == 0 {
		p.cursor = 0
		return
	}
	if idx < 0 {
		idx = 0
	}
	if idx >= len(p.options) {
		idx = len(p.options) - 1
	}
	p.cursor = idx
}

// Next cycles both active mode and cursor to the next mode.
func (p *NetworkModePicker) Next() {
	if len(p.options) == 0 {
		return
	}
	p.selected = (p.selected + 1) % len(p.options)
	p.cursor = p.selected
}

// Prev cycles both active mode and cursor to the previous mode.
func (p *NetworkModePicker) Prev() {
	if len(p.options) == 0 {
		return
	}
	p.selected = (p.selected - 1 + len(p.options)) % len(p.options)
	p.cursor = p.selected
}

// Update processes keyboard navigation/selection and bubblezone left-clicks.
// It returns the updated picker, true if a mode was selected/activated, and any tea.Cmd.
func (p NetworkModePicker) Update(msg tea.Msg) (NetworkModePicker, bool, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if mm.Button == tea.MouseButtonLeft && mm.Action == tea.MouseActionPress &&
			zone.DefaultManager != nil && p.zonePrefix != "" {
			for i, opt := range p.options {
				if zone.Get(p.zonePrefix + "netmode-" + opt.Value).InBounds(mm) {
					p.focused = true
					p.cursor = i
					p.selected = i
					return p, true, nil
				}
			}
		}
		return p, false, nil
	}

	if !p.focused {
		return p, false, nil
	}

	km, ok := msg.(tea.KeyMsg)
	if !ok {
		return p, false, nil
	}

	switch km.Type {
	case tea.KeyUp:
		if p.cursor > 0 {
			p.cursor--
		}
	case tea.KeyDown:
		if p.cursor < len(p.options)-1 {
			p.cursor++
		}
	case tea.KeySpace, tea.KeyEnter:
		if p.cursor >= 0 && p.cursor < len(p.options) {
			p.selected = p.cursor
			return p, true, nil
		}
	case tea.KeyRunes:
		switch string(km.Runes) {
		case "k":
			if p.cursor > 0 {
				p.cursor--
			}
		case "j":
			if p.cursor < len(p.options)-1 {
				p.cursor++
			}
		case " ":
			if p.cursor >= 0 && p.cursor < len(p.options) {
				p.selected = p.cursor
				return p, true, nil
			}
		case "m":
			if p.cursor >= 0 && p.cursor < len(p.options) && p.cursor != p.selected {
				p.selected = p.cursor
			} else {
				p.Next()
			}
			return p, true, nil
		case "1":
			p.selected = 0
			p.cursor = 0
			return p, true, nil
		case "2":
			if len(p.options) > 1 {
				p.selected = 1
				p.cursor = 1
				return p, true, nil
			}
		case "3":
			if len(p.options) > 2 {
				p.selected = 2
				p.cursor = 2
				return p, true, nil
			}
		}
	default:
	}

	return p, false, nil
}

// View renders the 3-row radio list constrained to width columns.
func (p NetworkModePicker) View(width int) string {
	maxW := max(width, 20)
	lines := make([]string, 0, len(p.options))

	titlePadW := 0
	if !p.theme.NoColor && maxW >= 48 {
		for _, opt := range p.options {
			if w := lipgloss.Width(opt.Title); w > titlePadW {
				titlePadW = w
			}
		}
	}

	for i, opt := range p.options {
		var rendered string
		if p.theme.NoColor {
			prefix := "  "
			if p.focused && i == p.cursor {
				prefix = "> "
			}
			radio := "( ) "
			if i == p.selected {
				radio = "(•) "
			}
			raw := prefix + radio + opt.Title
			if maxW >= 48 && opt.Description != "" {
				raw += " — " + opt.Description
			}
			raw = Truncate(raw, maxW)
			switch {
			case p.focused && i == p.cursor:
				rendered = p.theme.Cursor.Render(raw)
			case i == p.selected:
				rendered = p.theme.StatusOK.Render(raw)
			default:
				rendered = p.theme.Text.Render(raw)
			}
		} else {
			prefix := "  "
			if p.focused && i == p.cursor {
				prefix = p.theme.Cursor.Render("> ")
			}
			radio := p.theme.Muted.Render("( ) ")
			if i == p.selected {
				radio = p.theme.StatusOK.Render("(•) ")
			}
			titleText := opt.Title
			if titlePadW > 0 && lipgloss.Width(titleText) < titlePadW && opt.Description != "" {
				titleText += strings.Repeat(" ", titlePadW-lipgloss.Width(titleText))
			}
			var titleStyled string
			switch {
			case p.focused && i == p.cursor:
				titleStyled = p.theme.Cursor.Render(titleText)
			case i == p.selected:
				titleStyled = p.theme.Title.Render(titleText)
			default:
				titleStyled = p.theme.Text.Render(titleText)
			}
			descStyled := ""
			if maxW >= 48 && opt.Description != "" {
				usedW := lipgloss.Width(prefix + radio + titleStyled)
				if remW := maxW - usedW; remW >= 6 {
					descStyled = p.theme.Muted.Render(Truncate(" — "+opt.Description, remW))
				}
			}
			rendered = Truncate(prefix+radio+titleStyled+descStyled, maxW)
		}
		if zone.DefaultManager != nil && p.zonePrefix != "" {
			rendered = zone.Mark(p.zonePrefix+"netmode-"+opt.Value, rendered)
		}
		lines = append(lines, rendered)
	}
	return strings.Join(lines, "\n")
}
