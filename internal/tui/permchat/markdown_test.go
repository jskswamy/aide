package permchat

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func TestRenderAssistantMarkdown_WrapsLongPathsAndFlagsWithoutTruncation(t *testing.T) {
	t.Parallel()
	const (
		longPath = "/Users/alice/workspace/very/long/nested/sandbox/directory/config/policy.yaml"
		longFlag = "--allow-read=/Users/alice/workspace/very/long/nested/sandbox/directory/config/policy.yaml"
	)
	raw := "Allow `" + longPath + "` and pass `" + longFlag + "`.\n\n" +
		"| Setting | Value |\n| --- | --- |\n| VeryLongColumnHeaderName | VeryLongTableCellValueWithoutAnySpacesAtAll |"

	theme := tui.DefaultTheme()
	for _, maxW := range []int{36, 50, 72} {
		lines := renderAssistantMarkdown(theme, "claude", raw, maxW, false)
		var nonTable []string
		for i, l := range lines {
			if w := lipgloss.Width(l); w > maxW {
				t.Fatalf("maxW=%d line %d exceeds width (%d): %q", maxW, i, w, l)
			}
			plain := ansiAllRE.ReplaceAllString(l, "")
			if !isMarkdownTableLine(plain) {
				if strings.Contains(plain, "...") || strings.Contains(plain, "…") {
					t.Fatalf("maxW=%d non-table line %d was truncated with ellipsis: %q", maxW, i, plain)
				}
				nonTable = append(nonTable, plain)
			}
		}

		// Reassemble wrapped non-table content ignoring whitespace to confirm no characters were lost.
		compact := strings.ReplaceAll(strings.Join(nonTable, ""), " ", "")
		if !strings.Contains(compact, longPath) {
			t.Fatalf("maxW=%d lost characters from wrapped path:\n%s", maxW, strings.Join(nonTable, "\n"))
		}
		if !strings.Contains(compact, longFlag) {
			t.Fatalf("maxW=%d lost characters from wrapped flag:\n%s", maxW, strings.Join(nonTable, "\n"))
		}

		// Verify continuation lines preserve leading indentation.
		foundIndented := false
		for _, l := range nonTable[1:] {
			if strings.HasPrefix(l, "  ") && strings.Contains(l, "sandbox") {
				foundIndented = true
				break
			}
		}
		if !foundIndented {
			t.Fatalf("maxW=%d expected indented wrapped continuation line:\n%s", maxW, strings.Join(nonTable, "\n"))
		}
	}
}
