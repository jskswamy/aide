package tui_test

import (
	"regexp"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

var (
	mdTestBGColorRE  = regexp.MustCompile(`\x1b\[[0-9;]*(?:4[0-9]|10[0-7]|48;)`)
	mdTestSGRColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-9]|4[0-9]|9[0-7]|10[0-7]|38;|48;)`)
)

func TestRenderMarkdown_RankedCandidatesScreenshotPattern(t *testing.T) {
	t.Parallel()
	noColorFalse := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})

	// Exact LLM conversation-ranker response pattern: intro jammed into ### heading,
	// numbered bold items with inline code session IDs/paths, and sub-bullets wrapped to width 72.
	raw := "I searched your active profile conversations and found strong Nix matches.### Ranked candidate matches" +
		"1. **Update lock file** (`nix-target`) in `/Users/subramk/source/github.com/jskswamy/nix-modules`\n" +
		"- Workspace: `/Users/subramk/source/github.com/jskswamy/nix-modules` with flake inputs and darwin host definitions\n" +
		"- Snippet:Ran `nix flake update` and updated `flake.lock` across all modules\n" +
		"2. **Upgrade home-manager flake** (`hm-upgrade`) in [nix-config](file:///Users/subramk/nix-config)\n" +
		"- Workspace: `/Users/subramk/nix-config`\n" +
		"- Reason: Directly upgrades `nixpkgs` and `home-manager` pins"

	const width = 72
	lines := tui.RenderMarkdown(theme, raw, width)
	if len(lines) < 8 {
		t.Fatalf("expected multi-line structured markdown, got %d lines:\n%s", len(lines), strings.Join(lines, "\n"))
	}

	joined := strings.Join(lines, "\n")
	plain := tui.StripANSI(joined)

	for i, l := range lines {
		if w := lipgloss.Width(l); w > width {
			t.Fatalf("line %d exceeds width %d (got %d): %q", i, width, w, l)
		}
		if mdTestBGColorRE.MatchString(l) {
			t.Fatalf("line %d violates Option B zero-background rule: %q", i, l)
		}
	}

	if strings.Contains(plain, "###") || strings.Contains(plain, "**") || strings.Contains(plain, "file:///") {
		t.Fatalf("expected markdown syntax and file:// URI to be rendered cleanly:\n%s", plain)
	}
	if !strings.Contains(plain, "Ranked candidate matches") {
		t.Fatalf("missing rendered heading:\n%s", plain)
	}
	if !strings.Contains(plain, "1.") || !strings.Contains(plain, "2.") {
		t.Fatalf("expected ordered list numbering 1. and 2. preserved across sub-bullets:\n%s", plain)
	}
	if !strings.Contains(plain, "Update lock file") || !strings.Contains(plain, "flake.lock") || !strings.Contains(plain, "nix-config") {
		t.Fatalf("missing expected bold/code/link content:\n%s", plain)
	}
}

func TestRenderMarkdown_NormalizesMissingNewlinesPreservingCodeAndWidths(t *testing.T) {
	t.Parallel()
	noColorFalse := false
	colorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	noColorTrue := true
	ncTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorTrue})

	// Single-line jammed heading + jammed numbered bold items + inline code + fenced code block
	// containing literal "###" and "1. **" that must NOT be split, plus ANSI injection attempt.
	raw := "Summary sentence.1. **First item** with `### inline-not-heading` and `1. **inline-not-list**` " +
		"2. **Second item** referencing `/Users/alice/very/deeply/nested/workspace/directory/configuration.nix`\n" +
		"### Shell verification\n" +
		"```sh\n" +
		"echo \"### keep inside fence\" && echo \"1. **keep inside fence**\"\n" +
		"```\n" +
		"\x1b[31mUNTRUSTED_ANSI\x1b[0m"

	for _, w := range []int{36, 72, 100} {
		lines := tui.RenderMarkdown(colorTheme, raw, w)
		if len(lines) == 0 {
			t.Fatalf("w=%d returned empty lines", w)
		}
		for i, l := range lines {
			if gotW := lipgloss.Width(l); gotW > w {
				t.Fatalf("w=%d line %d exceeds width (%d): %q", w, i, gotW, l)
			}
		}
		joined := strings.Join(lines, "\n")
		if strings.Contains(joined, "\x1b[31m") {
			t.Fatalf("w=%d leaked untrusted ANSI escape: %q", w, joined)
		}
		plain := tui.StripANSI(joined)
		compact := strings.ReplaceAll(strings.ReplaceAll(plain, "\n", ""), " ", "")
		if !strings.Contains(plain, "1. First item") || !strings.Contains(plain, "2. Second item") {
			t.Fatalf("w=%d expected split numbered items 1. and 2.:\n%s", w, plain)
		}
		if !strings.Contains(compact, "###inline-not-heading") || !strings.Contains(compact, "1.**inline-not-list**") {
			t.Fatalf("w=%d inline code span was improperly altered:\n%s", w, plain)
		}
		if !strings.Contains(compact, "###keepinsidefence") || !strings.Contains(compact, "1.**keepinsidefence**") {
			t.Fatalf("w=%d fenced code block content was altered:\n%s", w, plain)
		}
	}

	// Verify NO_COLOR mode emits zero SGR color escapes and strips heading markers.
	ncLines := tui.RenderMarkdown(ncTheme, "### Ranked candidate matches\n1. **Match** with `nix`", 72)
	ncJoined := strings.Join(ncLines, "\n")
	if mdTestSGRColorRE.MatchString(ncJoined) {
		t.Fatalf("expected zero SGR color escapes in NO_COLOR mode, got %q", ncJoined)
	}
	if strings.Contains(ncJoined, "###") || strings.Contains(ncJoined, "**") {
		t.Fatalf("expected clean NO_COLOR heading/bold rendering without raw markers, got %q", ncJoined)
	}

	// Empty / whitespace input returns nil.
	if got := tui.RenderMarkdown(colorTheme, "   \r\n  ", 72); got != nil {
		t.Fatalf("expected nil on blank markdown, got %#v", got)
	}
}
