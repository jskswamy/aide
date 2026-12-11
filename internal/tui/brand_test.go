package tui_test

import (
	"regexp"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

var logoForbiddenBGRe = regexp.MustCompile(`\x1b\[(?:[0-9]+;)*(?:7|4[0-7]|10[0-7]|48;[0-9;]+)m`)

func TestRenderLogo_ColorAndNoColor(t *testing.T) {
	t.Parallel()

	noColorFalse, noColorTrue := false, true
	colorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	lines := tui.RenderLogo(colorTheme, 80, 24)
	if len(lines) != tui.LogoHeight {
		t.Fatalf("len(RenderLogo) = %d, want %d", len(lines), tui.LogoHeight)
	}
	if w0, w1 := lipgloss.Width(lines[0]), lipgloss.Width(lines[1]); w0 != w1 || w0 != 13 {
		t.Fatalf("color logo widths = (%d, %d), want (13, 13)", w0, w1)
	}
	for i, l := range lines {
		if logoForbiddenBGRe.MatchString(l) {
			t.Errorf("logo line %d contains forbidden background/reverse fill: %q", i, l)
		}
	}

	noColorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})
	asciiLines := tui.RenderLogo(noColorTheme, 80, 24)
	if len(asciiLines) != tui.LogoHeight {
		t.Fatalf("len(RenderLogo NoColor) = %d, want %d", len(asciiLines), tui.LogoHeight)
	}
	for i, l := range asciiLines {
		assertNoSGRColors(t, "RenderLogo NoColor", l)
		if strings.Contains(l, "\x1b[") {
			t.Errorf("NoColor logo line %d contains ANSI escapes: %q", i, l)
		}
		if strings.ContainsAny(l, "▄▀█") {
			t.Errorf("NoColor logo line %d contains Unicode block chars: %q", i, l)
		}
	}
}

func TestRenderLogo_HidesWhenTooSmall(t *testing.T) {
	t.Parallel()

	noColorFalse := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	if got := tui.RenderLogo(theme, 12, 24); got != nil {
		t.Fatalf("RenderLogo(12, 24) = %v, want nil", got)
	}
	if got := tui.RenderLogo(theme, 80, 1); got != nil {
		t.Fatalf("RenderLogo(80, 1) = %v, want nil", got)
	}
}

func TestRenderLogoHeading_BreakpointsAndFallback(t *testing.T) {
	t.Parallel()

	noColorFalse, noColorTrue := false, true
	colorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	if got := tui.RenderLogoHeading(colorTheme, "Status", "aide status", "", 63, 18); got != nil {
		t.Fatalf("width 63 should return nil, got %v", got)
	}
	if got := tui.RenderLogoHeading(colorTheme, "Status", "aide status", "", 64, 17); got != nil {
		t.Fatalf("height 17 should return nil, got %v", got)
	}
	lines := tui.RenderLogoHeading(colorTheme, "Doctor", "/Users/alice/source/github.com/acme/aide", "0 err", 80, 24)
	if len(lines) != 3 {
		t.Fatalf("len(RenderLogoHeading) = %d, want 3", len(lines))
	}
	if !strings.Contains(lines[0], "▄▀█ █ █▀▄ █▀▀") || !strings.Contains(lines[0], "Doctor") || !strings.Contains(lines[0], "0 err") {
		t.Fatalf("row0 missing expected content: %q", lines[0])
	}
	if lipgloss.Width(lines[0]) != 80 {
		t.Fatalf("row0 width = %d, want 80", lipgloss.Width(lines[0]))
	}
	if !strings.Contains(lines[1], "acme/aide") {
		t.Fatalf("row1 missing subtitle: %q", lines[1])
	}

	noColorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})
	ncLines := tui.RenderLogoHeading(noColorTheme, "Doctor", "/Users/alice/aide", "0 err", 80, 24)
	if len(ncLines) != 3 {
		t.Fatalf("len(RenderLogoHeading NoColor) = %d, want 3", len(ncLines))
	}
	assertNoSGRColors(t, "RenderLogoHeading NoColor", strings.Join(ncLines, "\n"))

	// Overflowing title returns nil so caller falls back cleanly.
	if got := tui.RenderLogoHeading(colorTheme, strings.Repeat("x", 60), "", "", 64, 18); got != nil {
		t.Fatalf("overflowing title should return nil, got %v", got)
	}
}
