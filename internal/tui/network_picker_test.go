package tui_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestNetworkModePicker_ModesNavigationSelectionAndMouse(t *testing.T) {
	t.Parallel()
	tui.EnsureZoneManager()
	th := tui.NewTheme()
	p := tui.NewNetworkModePicker(th)

	// Verify all config.ValidNetworkModes are covered.
	opts := p.Options()
	var vals []string
	for _, o := range opts {
		vals = append(vals, o.Value)
	}
	for _, m := range config.ValidNetworkModes {
		if !slices.Contains(vals, m) {
			t.Fatalf("NetworkModePicker missing valid mode %q in %v", m, vals)
		}
	}

	view := stripANSI(p.View(84))
	for _, want := range []string{
		"▸ (•) Outbound (filtered)",
		"  ( ) Unrestricted",
		"  ( ) Offline (none)",
		"Allow standard HTTPS/SSH outbound traffic",
	} {
		if !strings.Contains(view, want) {
			t.Fatalf("picker view missing %q:\n%s", want, view)
		}
	}

	// Move down with 'j' and select with Enter -> unrestricted.
	var picked bool
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if picked || p.Cursor() != 1 || p.Value() != "outbound" {
		t.Fatalf("after j: picked=%v cursor=%d val=%q", picked, p.Cursor(), p.Value())
	}
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !picked || p.Value() != "unrestricted" {
		t.Fatalf("after Enter: picked=%v val=%q", picked, p.Value())
	}

	// Move down with KeyDown and select with Space -> none.
	p, _, _ = p.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if !picked || p.Value() != "none" {
		t.Fatalf("after Down+Space: picked=%v val=%q", picked, p.Value())
	}

	// Quick numeric keys 1, 2, 3 select directly.
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	if !picked || p.Value() != "outbound" || p.Cursor() != 0 {
		t.Fatalf("after '1': picked=%v val=%q cursor=%d", picked, p.Value(), p.Cursor())
	}
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	if !picked || p.Value() != "none" || p.Cursor() != 2 {
		t.Fatalf("after '3': picked=%v val=%q cursor=%d", picked, p.Value(), p.Cursor())
	}

	// 'm' cycles to outbound when at none.
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if !picked || p.Value() != "outbound" {
		t.Fatalf("after 'm': picked=%v val=%q", picked, p.Value())
	}

	// Register bubblezone bounds via zone.Scan and click row 2 ("none").
	_ = zone.Scan(p.View(84))
	var z *zone.ZoneInfo
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		z = zone.Get(p.ZonePrefix() + "netmode-none")
		if !z.IsZero() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if z == nil || z.IsZero() {
		t.Fatal("expected non-zero bubblezone for netmode-none")
	}
	p, picked, _ = p.Update(tea.MouseClickMsg{
		X:      z.StartX + 1,
		Y:      z.StartY,
		Button: tea.MouseLeft,
	})
	if !picked || p.Value() != "none" || p.Cursor() != 2 {
		t.Fatalf("after mouse click on netmode-none: picked=%v val=%q cursor=%d", picked, p.Value(), p.Cursor())
	}

	// Unfocused ignores keys and hides cursor, but mouse click re-focuses and selects.
	p.SetFocused(false)
	if strings.Contains(stripANSI(p.View(84)), tui.CursorGlyph) {
		t.Fatalf("unfocused picker should hide cursor:\n%s", p.View(84))
	}
	p, picked, _ = p.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	if picked || p.Value() != "none" {
		t.Fatalf("unfocused picker should ignore keys: picked=%v val=%q", picked, p.Value())
	}

	// Color mode ANSI balance and narrow width safety.
	noColor := false
	colorTh := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	p.SetTheme(colorTh)
	p.SetFocused(true)
	narrow := p.View(36)
	assertBalancedANSI(t, "NetworkModePicker 36", narrow)
	for _, line := range strings.Split(narrow, "\n") {
		if w := lipgloss.Width(line); w > 36 {
			t.Fatalf("narrow row width %d > 36: %q", w, line)
		}
	}
}
