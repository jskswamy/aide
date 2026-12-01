package tui

import (
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/huh"
)

// NewAideHuhKeyMap returns a huh KeyMap with aide's shared navigation defaults:
// / to filter, j/k and arrows to move, Space to toggle, Enter to submit, and Esc to quit/back.
func NewAideHuhKeyMap() *huh.KeyMap {
	km := huh.NewDefaultKeyMap()
	km.Quit = key.NewBinding(key.WithKeys("ctrl+c", "esc"), key.WithHelp("esc", "back"))

	km.Select.Up = key.NewBinding(key.WithKeys("up", "k", "ctrl+k", "ctrl+p"), key.WithHelp("↑/k", "up"))
	km.Select.Down = key.NewBinding(key.WithKeys("down", "j", "ctrl+j", "ctrl+n"), key.WithHelp("↓/j", "down"))
	km.Select.Filter = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	km.Select.Submit = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "submit"))

	km.MultiSelect.Up = key.NewBinding(key.WithKeys("up", "k", "ctrl+p"), key.WithHelp("↑/k", "up"))
	km.MultiSelect.Down = key.NewBinding(key.WithKeys("down", "j", "ctrl+n"), key.WithHelp("↓/j", "down"))
	km.MultiSelect.Toggle = key.NewBinding(key.WithKeys(" ", "x"), key.WithHelp("space", "toggle"))
	km.MultiSelect.Filter = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	km.MultiSelect.Submit = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "submit"))

	return km
}

// NewAideHuhTheme returns a huh Theme aligned with theme, honoring NoColor.
func NewAideHuhTheme(theme Theme) *huh.Theme {
	if theme.NoColor {
		return huh.ThemeBase()
	}
	return huh.ThemeBase16()
}
