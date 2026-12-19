package permchat

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

// renderAssistantMarkdown formats an agent markdown response via shared
// tui.RenderMarkdown with a 2-space body indent under the harness label header.
func renderAssistantMarkdown(theme tui.Theme, harnessLabel, raw string, w int, streaming bool) []string {
	maxW := max(w, 12)
	const bodyIndent = "  "
	bodyW := max(maxW-len(bodyIndent), 12)

	rendered := tui.RenderMarkdown(theme, raw, bodyW)
	if len(rendered) == 0 {
		return nil
	}

	out := make([]string, 0, len(rendered)+1)
	out = append(out, theme.Title.Render(harnessLabel+":"))
	for _, line := range rendered {
		if strings.TrimSpace(line) == "" {
			out = append(out, "")
			continue
		}
		indented := bodyIndent + line
		if lipgloss.Width(indented) > maxW {
			if isMarkdownTableLine(indented) {
				out = append(out, tui.Truncate(indented, maxW))
			} else {
				out = append(out, tui.WrapPreservingIndent(indented, maxW)...)
			}
			continue
		}
		out = append(out, indented)
	}
	if streaming && len(out) > 0 {
		out[len(out)-1] += " ▌"
	}
	return out
}

func isMarkdownTableLine(s string) bool {
	return tui.IsMarkdownTableLine(s)
}
