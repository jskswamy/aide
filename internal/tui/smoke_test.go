package tui_test

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

func TestCharmTUISmoke(t *testing.T) {
	t.Parallel()

	ti := textinput.New()
	ti.Focus()
	ti, _ = ti.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if ti.Value() != "a" {
		t.Errorf("textinput value = %q, want %q", ti.Value(), "a")
	}

	rendered := lipgloss.NewStyle().Bold(true).Render("aide")
	if !strings.Contains(rendered, "aide") {
		t.Errorf("lipgloss render %q missing %q", rendered, "aide")
	}
}
