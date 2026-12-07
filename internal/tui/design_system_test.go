package tui_test

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func TestDesignSystemPrimitives(t *testing.T) {
	t.Parallel()
	noColorFalse := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})

	// RenderHeading produces bold title + hairline without solid bg fill.
	hLines := tui.RenderHeading(theme, "Overview › default", 40)
	if len(hLines) != 2 {
		t.Fatalf("RenderHeading lines = %d, want 2", len(hLines))
	}
	if !strings.Contains(hLines[0], "Overview › default") || !strings.Contains(hLines[1], "────") {
		t.Fatalf("unexpected RenderHeading output: %#v", hLines)
	}
	if strings.Contains(hLines[0], "48;5;4") || strings.Contains(hLines[0], "48;5;0") {
		t.Fatalf("RenderHeading emitted forbidden solid background: %q", hLines[0])
	}

	// RenderSubheading produces left accent bar + trailing rule.
	sh := tui.RenderSubheading(theme, "Quick Actions", 40)
	if len(sh) != 1 || !strings.Contains(sh[0], "▎ Quick Actions") || !strings.Contains(sh[0], "───") {
		t.Fatalf("unexpected RenderSubheading: %#v", sh)
	}

	// RenderSplitPane equalizes height with single vertical divider (no nested rounded box).
	split := tui.RenderSplitPane(theme, []string{"left-1"}, []string{"right-1", "right-2", "right-3"}, 12, 12, 3)
	if len(split) != 3 {
		t.Fatalf("RenderSplitPane height = %d, want 3", len(split))
	}
	for i, line := range split {
		if !strings.Contains(line, "│") {
			t.Fatalf("split line %d missing vertical divider: %q", i, line)
		}
		if strings.Contains(line, "╭") || strings.Contains(line, "╰") {
			t.Fatalf("split line %d unexpectedly contains rounded box border: %q", i, line)
		}
	}

	// ComputeBadgePadWidth aligns badges consistently.
	padW := tui.ComputeBadgePadWidth([]string{"aws", "ccstatusline"}, []string{"[High Access · Cloud]", "[Dev]"}, 6, 80)
	if padW != len("ccstatusline") {
		t.Fatalf("ComputeBadgePadWidth = %d, want %d", padW, len("ccstatusline"))
	}

	// WrapPreservingIndent keeps leading YAML spaces intact.
	yml := tui.WrapPreservingIndent("    mode: outbound", 40)
	if len(yml) != 1 || yml[0] != "    mode: outbound" {
		t.Fatalf("WrapPreservingIndent stripped indentation: %#v", yml)
	}

	// RenderKeyHints highlights "::commands" properly.
	hints := tui.RenderKeyHints(theme, "p:profile  ::commands  q:quit", 60)
	if !strings.Contains(hints, "commands") || !strings.Contains(hints, "\x1b[1;38;5;6m:\x1b[m") {
		t.Fatalf("RenderKeyHints failed to highlight ::commands key badge: %q", hints)
	}

	// KeyValueInput accounts for long prompts without emitting "...".
	kv := tui.NewKeyValueInput(theme)
	kv.SetWidth(60)
	kv.FocusSingle("Settings Folder Name: ", "default")
	kv.SetValues("", "work-custom-settings")
	if v := kv.View(60); strings.Contains(v, "...") {
		t.Fatalf("KeyValueInput truncated with ... despite 60-col width: %q", v)
	}

	// DiffView reports scroll indicator and wraps on path boundaries.
	var dLines []tui.DiffLine
	for i := 0; i < 12; i++ {
		dLines = append(dLines, tui.DiffLine{
			Kind:  tui.DiffAdded,
			Label: "~/source/github.com/acme-org/payments-ledger-api-service/.aide.yaml",
		})
	}
	dv := tui.NewDiffView(theme, dLines)
	dv.Wrap = true
	dv.SetSize(44, 5)
	_ = dv.View()
	if ind := dv.ScrollIndicator(); ind == "" || !strings.HasPrefix(ind, "↓ ") {
		t.Fatalf("DiffView.ScrollIndicator() = %q, want non-empty ↓ badge", ind)
	}

	// AttachScrollBadge right-aligns on footer line.
	attached := tui.AttachScrollBadge(theme, []string{"j/k:move"}, "↓ 1-5/20", 40)
	if len(attached) != 1 || lipgloss.Width(attached[0]) != 40 {
		t.Fatalf("AttachScrollBadge unexpected output: %#v (w=%d)", attached, lipgloss.Width(attached[0]))
	}
}
