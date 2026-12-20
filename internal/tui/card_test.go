package tui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
)

func TestCardInnerSize(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		layout         string
		termW, termH   int
		wantW, wantH   int
	}{
		// 40x12
		{name: "centered 40x12", layout: CardLayoutCentered, termW: 40, termH: 12, wantW: 36, wantH: 10},
		{name: "inline 40x12", layout: CardLayoutInline, termW: 40, termH: 12, wantW: 36, wantH: 10},
		{name: "fullscreen 40x12", layout: CardLayoutFullscreen, termW: 40, termH: 12, wantW: 40, wantH: 12},

		// 80x24
		{name: "centered 80x24", layout: CardLayoutCentered, termW: 80, termH: 24, wantW: 74, wantH: 20},
		{name: "inline 80x24", layout: CardLayoutInline, termW: 80, termH: 24, wantW: 76, wantH: 20},
		{name: "fullscreen 80x24", layout: CardLayoutFullscreen, termW: 80, termH: 24, wantW: 80, wantH: 24},

		// 120x36
		{name: "centered 120x36", layout: CardLayoutCentered, termW: 120, termH: 36, wantW: 114, wantH: 30},
		{name: "inline 120x36", layout: CardLayoutInline, termW: 120, termH: 36, wantW: 116, wantH: 22},
		{name: "fullscreen 120x36", layout: CardLayoutFullscreen, termW: 120, termH: 36, wantW: 120, wantH: 36},

		// Clamping & defaults
		{name: "empty defaults to centered", layout: "", termW: 140, termH: 40, wantW: 132, wantH: 30},
		{name: "tiny terminal clamps without underflow", layout: CardLayoutCentered, termW: 3, termH: 2, wantW: 1, wantH: 1},
		{name: "zero terminal fullscreen", layout: CardLayoutFullscreen, termW: -1, termH: -1, wantW: 0, wantH: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotW, gotH := CardInnerSize(tc.layout, tc.termW, tc.termH)
			if gotW != tc.wantW || gotH != tc.wantH {
				t.Fatalf("CardInnerSize(%q, %d, %d) = (%d, %d), want (%d, %d)",
					tc.layout, tc.termW, tc.termH, gotW, gotH, tc.wantW, tc.wantH)
			}
		})
	}
}

func makeCardTestInner(w, h int) string {
	lines := make([]string, h)
	row := strings.Repeat("x", max(w, 1))
	for i := range lines {
		lines[i] = row
	}
	return strings.Join(lines, "\n")
}

func TestRenderCardFrameThreeWidths(t *testing.T) {
	t.Parallel()

	sizes := [][2]int{{40, 12}, {80, 24}, {120, 36}}
	layouts := []string{CardLayoutCentered, CardLayoutInline, CardLayoutFullscreen}
	noColor := true
	theme := NewTheme(ThemeOptions{NoColor: &noColor})

	for _, sz := range sizes {
		termW, termH := sz[0], sz[1]
		for _, layout := range layouts {
			t.Run(fmt.Sprintf("%s_%dx%d", layout, termW, termH), func(t *testing.T) {
				t.Parallel()
				innerW, innerH := CardInnerSize(layout, termW, termH)
				inner := makeCardTestInner(innerW, innerH)
				out := RenderCardFrame(theme, layout, inner, termW, termH)
				lines := strings.Split(out, "\n")

				switch layout {
				case CardLayoutFullscreen:
					if out != inner {
						t.Fatalf("fullscreen modified inner output")
					}
					if strings.Contains(out, "╭") || strings.Contains(out, "╯") {
						t.Fatalf("fullscreen must not add rounded border")
					}
					if len(lines) != termH {
						t.Fatalf("fullscreen lines = %d, want %d", len(lines), termH)
					}
				case CardLayoutInline:
					if !strings.Contains(out, "╭") || !strings.Contains(out, "╯") {
						t.Fatalf("inline missing rounded border:\n%s", out)
					}
					wantH := innerH + 2
					wantW := innerW + 4
					if len(lines) != wantH {
						t.Fatalf("inline lines = %d, want %d", len(lines), wantH)
					}
					if gotW := lipgloss.Width(lines[0]); gotW != wantW {
						t.Fatalf("inline outer width = %d, want %d", gotW, wantW)
					}
				case CardLayoutCentered:
					if !strings.Contains(out, "╭") || !strings.Contains(out, "╯") {
						t.Fatalf("centered missing rounded border:\n%s", out)
					}
					if len(lines) != termH {
						t.Fatalf("centered lines = %d, want %d", len(lines), termH)
					}
					for i, ln := range lines {
						if gotW := lipgloss.Width(ln); gotW > termW {
							t.Fatalf("centered line %d width = %d > %d", i, gotW, termW)
						}
					}
					// Card outer dimensions fit inside terminal.
					cardRows := 0
					for _, ln := range lines {
						trimmed := strings.TrimSpace(ln)
						if trimmed != "" {
							cardRows++
							if strings.HasPrefix(trimmed, "╭") {
								if gotW := lipgloss.Width(trimmed); gotW != innerW+4 {
									t.Fatalf("centered card outer width = %d, want %d", gotW, innerW+4)
								}
							}
						}
					}
					if cardRows != innerH+2 {
						t.Fatalf("centered card outer height = %d, want %d", cardRows, innerH+2)
					}
				}
			})
		}
	}
}

func TestRenderCardFrameZeroThemeFallback(t *testing.T) {
	t.Parallel()
	out := RenderCardFrame(Theme{}, CardLayoutCentered, "hello", 40, 12)
	if !strings.Contains(out, "╭") || !strings.Contains(out, "hello") {
		t.Fatalf("zero Theme fallback failed to render rounded card:\n%s", out)
	}
}
