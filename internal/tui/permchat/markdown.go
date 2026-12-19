package permchat

import (
	"regexp"
	"strings"
	"sync"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

var fileLinkRE = regexp.MustCompile(`\[([^\]]+)\]\(file://[^)]+\)`)

type mdCacheKey struct {
	raw     string
	width   int
	noColor bool
}

var (
	mdCacheMu sync.Mutex
	mdCache   = make(map[mdCacheKey][]string, 32)
)

const mdCacheMaxEntries = 64

// renderAssistantMarkdown formats an agent markdown response using
// charm.land/glamour/v2 with an Option B zero-background style (or NoTTY under
// NO_COLOR). Every input line is sanitized via tui.SanitizeText before parsing
// so untrusted model output cannot inject terminal escape sequences.
func renderAssistantMarkdown(theme tui.Theme, harnessLabel, raw string, w int, streaming bool) []string {
	maxW := max(w, 12)
	norm := strings.ReplaceAll(raw, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	norm = strings.TrimSpace(norm)
	if norm == "" {
		return nil
	}

	// Sanitize line-by-line before markdown parsing to preserve newlines while
	// stripping any untrusted ANSI/OSC/C0 control sequences.
	rawLines := strings.Split(norm, "\n")
	for i, l := range rawLines {
		rawLines[i] = tui.SanitizeText(l)
	}
	sanitized := strings.Join(rawLines, "\n")
	// Collapse verbose [label](file:///...) links into clean inline code labels.
	sanitized = fileLinkRE.ReplaceAllString(sanitized, "`$1`")

	bodyIndent := "  "
	bodyW := max(maxW-len(bodyIndent), 12)

	var rendered []string
	key := mdCacheKey{raw: sanitized, width: bodyW, noColor: theme.NoColor}
	if !streaming {
		mdCacheMu.Lock()
		if cached, ok := mdCache[key]; ok {
			rendered = append([]string(nil), cached...)
		}
		mdCacheMu.Unlock()
	}

	if rendered == nil {
		rendered = renderMarkdownGlamour(sanitized, bodyW, theme.NoColor)
		if !streaming {
			mdCacheMu.Lock()
			if len(mdCache) >= mdCacheMaxEntries {
				clear(mdCache)
			}
			mdCache[key] = append([]string(nil), rendered...)
			mdCacheMu.Unlock()
		}
	}

	out := make([]string, 0, len(rendered)+1)
	out = append(out, theme.Title.Render(harnessLabel+":"))
	for _, line := range rendered {
		if strings.TrimSpace(line) == "" {
			out = append(out, "")
			continue
		}
		indented := bodyIndent + line
		if lipgloss.Width(indented) <= maxW {
			out = append(out, indented)
			continue
		}
		if isMarkdownTableLine(indented) {
			out = append(out, tui.Truncate(indented, maxW))
			continue
		}
		out = append(out, tui.WrapPreservingIndent(indented, maxW)...)
	}
	for len(out) > 1 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	if streaming && len(out) > 0 {
		out[len(out)-1] += " ▌"
	}
	return out
}

func renderMarkdownGlamour(md string, width int, noColor bool) []string {
	style := aideZeroBgStyle(noColor)
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(style),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return fallbackPlainLines(md, width)
	}
	rendered, err := r.Render(md)
	if err != nil {
		return fallbackPlainLines(md, width)
	}
	rendered = strings.Trim(rendered, "\n")
	if rendered == "" {
		return nil
	}
	lines := strings.Split(rendered, "\n")
	// Collapse runs of more than one consecutive blank line and strip trailing spaces.
	out := make([]string, 0, len(lines))
	prevBlank := false
	for _, l := range lines {
		trimmedRight := strings.TrimRight(l, " \t")
		if trimmedRight == "" {
			if !prevBlank {
				out = append(out, "")
				prevBlank = true
			}
			continue
		}
		out = append(out, trimmedRight)
		prevBlank = false
	}
	return out
}

func isMarkdownTableLine(s string) bool {
	plain := tui.SanitizeText(s)
	return strings.ContainsAny(plain, "│┼")
}

func fallbackPlainLines(md string, width int) []string {
	var out []string
	for _, l := range strings.Split(md, "\n") {
		if strings.TrimSpace(l) == "" {
			out = append(out, "")
			continue
		}
		out = append(out, tui.WrapPathOrText(l, width, width)...)
	}
	return out
}

func boolPtr(v bool) *bool       { return &v }
func stringPtr(v string) *string { return &v }
func uintPtr(v uint) *uint       { return &v }

// aideZeroBgStyle builds a static glamour v2 StyleConfig with zero background
// fills (Option B TUI design system) and zero terminal probing (no OSC 11).
func aideZeroBgStyle(noColor bool) ansi.StyleConfig {
	if noColor {
		cfg := styles.NoTTYStyleConfig
		cfg.Document.Margin = uintPtr(0)
		cfg.Document.BlockPrefix = ""
		cfg.Document.BlockSuffix = ""
		cfg.Heading.BlockPrefix = ""
		cfg.Heading.BlockSuffix = ""
		return cfg
	}

	return ansi.StyleConfig{
		Document: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				BlockPrefix: "",
				BlockSuffix: "",
			},
			Margin: uintPtr(0),
		},
		BlockQuote: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("8"),
			},
			Indent:      uintPtr(1),
			IndentToken: stringPtr("▎ "),
		},
		Paragraph: ansi.StyleBlock{},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
		Heading: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("4"),
				Bold:  boolPtr(true),
			},
		},
		H1: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("4"),
				Bold:  boolPtr(true),
			},
		},
		H2: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("4"),
				Bold:  boolPtr(true),
			},
		},
		H3: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("4"),
				Bold:  boolPtr(true),
			},
		},
		H4: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("4"),
				Bold:  boolPtr(true),
			},
		},
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: boolPtr(true),
		},
		Emph: ansi.StylePrimitive{
			Italic: boolPtr(true),
		},
		Strong: ansi.StylePrimitive{
			Bold: boolPtr(true),
		},
		HorizontalRule: ansi.StylePrimitive{
			Color:  stringPtr("8"),
			Format: "────────────────────────────────",
		},
		Item: ansi.StylePrimitive{
			BlockPrefix: "• ",
		},
		Enumeration: ansi.StylePrimitive{
			BlockPrefix: ". ",
		},
		Task: ansi.StyleTask{
			Ticked:   "[x] ",
			Unticked: "[ ] ",
		},
		Link: ansi.StylePrimitive{
			Color:     stringPtr("4"),
			Underline: boolPtr(true),
		},
		LinkText: ansi.StylePrimitive{
			Color: stringPtr("4"),
			Bold:  boolPtr(true),
		},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: stringPtr("6"),
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{
					Color: stringPtr("6"),
				},
				Margin: uintPtr(1),
			},
		},
		Table: ansi.StyleTable{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{},
			},
			CenterSeparator: stringPtr("┼"),
			ColumnSeparator: stringPtr("│"),
			RowSeparator:    stringPtr("─"),
		},
	}
}
