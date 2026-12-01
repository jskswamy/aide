package tui_test

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestCharmTUISmoke(t *testing.T) {
	t.Parallel()

	ti := textinput.New()
	ti.Focus()
	ti, _ = ti.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'a'}})
	if ti.Value() != "a" {
		t.Errorf("textinput value = %q, want %q", ti.Value(), "a")
	}

	rendered := lipgloss.NewStyle().Bold(true).Render("aide")
	if !strings.Contains(rendered, "aide") {
		t.Errorf("lipgloss render %q missing %q", rendered, "aide")
	}
}
