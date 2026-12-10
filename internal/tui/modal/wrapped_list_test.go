package modal

import (
	"regexp"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/tui"
)

var testZoneMarkerRE = regexp.MustCompile(`\x1b\[[0-9]+z`)

func TestWrappedListSanitizesTitlePrefixAndBadge(t *testing.T) {
	t.Parallel()

	payloads := []struct {
		name  string
		dirty string
	}{
		{"osc52", "\x1b]52;c;aGVsbG8=\x07"},
		{"csi_sgr", "\x1b[31m"},
		{"c1_csi_raw", "\x9b31m"},
		{"c1_csi_utf8", "\u009b31m"},
	}

	var items []tui.ListItem
	for _, p := range payloads {
		items = append(items,
			tui.ListItem{
				ID:     "single-" + p.name,
				Prefix: "├─ " + p.dirty,
				Title:  "item-" + p.dirty + "-title",
				Badge:  "RO" + p.dirty,
			},
			tui.ListItem{
				ID:     "wrapped-" + p.name,
				Prefix: "│  " + p.dirty,
				Title:  "very-long-wrapped-path-" + p.dirty + "-segment-that-wraps-across-lines",
				Badge:  "RW" + p.dirty + "] [staged" + p.dirty,
			},
		)
	}

	assertClean := func(t *testing.T, label string, lines []string) {
		t.Helper()
		for i, line := range lines {
			for _, bad := range []string{"\x1b", "\x07", "\x9b", "\u009b"} {
				if strings.Contains(line, bad) {
					t.Fatalf("%s line %d contains forbidden control sequence %q: %q", label, i, bad, line)
				}
			}
			for _, r := range line {
				if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
					t.Fatalf("%s line %d contains control rune %U: %q", label, i, r, line)
				}
			}
		}
	}

	// Single-line rendering (wide) and multi-line wrapped rendering (narrow) with NoColor.
	for _, width := range []int{120, 28} {
		wl := newWrappedList(tui.Theme{NoColor: true}, items)
		wl.SetSize(width, 40)
		titlePadW, checkPadW := wl.computePadWidths(width)
		for idx, it := range wl.Items() {
			lines := wl.renderItemLines(idx, it, width, titlePadW, checkPadW)
			assertClean(t, it.ID, lines)
		}
		viewLines := strings.Split(testZoneMarkerRE.ReplaceAllString(wl.View(), ""), "\n")
		assertClean(t, "View", viewLines)
	}
}
