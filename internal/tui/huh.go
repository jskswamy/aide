package tui

import (
	"charm.land/bubbles/v2/key"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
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
	km.MultiSelect.Toggle = key.NewBinding(key.WithKeys("space", "x"), key.WithHelp("space", "toggle"))
	km.MultiSelect.Filter = key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "filter"))
	km.MultiSelect.Submit = key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "submit"))

	return km
}

// NewAideHuhTheme returns a huh Theme aligned with theme, honoring NoColor.
func NewAideHuhTheme(theme Theme) huh.Theme {
	if theme.NoColor {
		return huh.ThemeFunc(func(isDark bool) *huh.Styles {
			s := huh.ThemeBase(isDark)
			clearColor := func(st lipgloss.Style) lipgloss.Style {
				return st.UnsetForeground().UnsetBackground().UnsetBorderForeground().UnsetBorderBackground()
			}
			stripField := func(f *huh.FieldStyles) {
				f.Base = clearColor(f.Base)
				f.Title = clearColor(f.Title)
				f.Description = clearColor(f.Description)
				f.ErrorIndicator = clearColor(f.ErrorIndicator)
				f.ErrorMessage = clearColor(f.ErrorMessage)
				f.SelectSelector = clearColor(f.SelectSelector)
				f.Option = clearColor(f.Option)
				f.NextIndicator = clearColor(f.NextIndicator)
				f.PrevIndicator = clearColor(f.PrevIndicator)
				f.Directory = clearColor(f.Directory)
				f.File = clearColor(f.File)
				f.MultiSelectSelector = clearColor(f.MultiSelectSelector)
				f.SelectedOption = clearColor(f.SelectedOption)
				f.SelectedPrefix = clearColor(f.SelectedPrefix)
				f.UnselectedOption = clearColor(f.UnselectedOption)
				f.UnselectedPrefix = clearColor(f.UnselectedPrefix)
				f.TextInput.Cursor = clearColor(f.TextInput.Cursor)
				f.TextInput.CursorText = clearColor(f.TextInput.CursorText)
				f.TextInput.Placeholder = clearColor(f.TextInput.Placeholder)
				f.TextInput.Prompt = clearColor(f.TextInput.Prompt)
				f.TextInput.Text = clearColor(f.TextInput.Text)
				f.FocusedButton = clearColor(f.FocusedButton)
				f.BlurredButton = clearColor(f.BlurredButton)
				f.Card = clearColor(f.Card)
				f.NoteTitle = clearColor(f.NoteTitle)
				f.Next = clearColor(f.Next)
			}
			stripField(&s.Focused)
			stripField(&s.Blurred)
			s.Help.Ellipsis = clearColor(s.Help.Ellipsis)
			s.Help.ShortKey = clearColor(s.Help.ShortKey)
			s.Help.ShortDesc = clearColor(s.Help.ShortDesc)
			s.Help.ShortSeparator = clearColor(s.Help.ShortSeparator)
			s.Help.FullKey = clearColor(s.Help.FullKey)
			s.Help.FullDesc = clearColor(s.Help.FullDesc)
			s.Help.FullSeparator = clearColor(s.Help.FullSeparator)
			return s
		})
	}
	return huh.ThemeFunc(huh.ThemeBase16)
}
