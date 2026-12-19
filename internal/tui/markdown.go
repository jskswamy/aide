package tui

import (
	"regexp"
	"strings"
	"sync"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/ansi"
	"charm.land/glamour/v2/styles"
	"charm.land/lipgloss/v2"
)

var (
	mdFileLinkRE    = regexp.MustCompile(`\[([^\]]+)\]\(file://[^)]+\)`)
	mdHeadingLineRE = regexp.MustCompile(`^ {0,3}#{1,6}[ \t]+\S`)
	mdOrderedBoldRE = regexp.MustCompile(`^\d{1,3}\.[ \t]+\*\*\S`)
	mdOrderedLineRE = regexp.MustCompile(`^\d{1,3}\.[ \t]+\S`)
)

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

// RenderMarkdown formats markdown text into terminal lines bounded to width
// columns using an Option B zero-background Glamour v2 stylesheet (or monochrome
// NoTTY under NO_COLOR). Every input line is sanitized via SanitizeText before
// parsing so untrusted model output cannot inject terminal escape sequences, and
// common LLM formatting omissions (missing newlines before ### headings or
// numbered bold items like "1. **...") are normalized cleanly.
func RenderMarkdown(th Theme, text string, width int) []string {
	noColor := th.NoColor
	if th.IsZero() && !noColor {
		noColor = DefaultTheme().NoColor
	}

	maxW := width
	if maxW <= 0 {
		maxW = 80
	}
	maxW = max(maxW, 12)

	norm := strings.ReplaceAll(text, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	norm = strings.TrimSpace(norm)
	if norm == "" {
		return nil
	}

	// Sanitize line-by-line before markdown parsing to preserve newlines while
	// stripping any untrusted ANSI/OSC/C0 control sequences.
	rawLines := strings.Split(norm, "\n")
	for i, l := range rawLines {
		rawLines[i] = SanitizeText(l)
	}
	sanitized := strings.Join(rawLines, "\n")
	// Collapse verbose [label](file:///...) links into clean inline code labels.
	sanitized = mdFileLinkRE.ReplaceAllString(sanitized, "`$1`")
	sanitized = normalizeMarkdownBlocks(sanitized)

	key := mdCacheKey{raw: sanitized, width: maxW, noColor: noColor}
	mdCacheMu.Lock()
	if cached, ok := mdCache[key]; ok {
		cp := append([]string(nil), cached...)
		mdCacheMu.Unlock()
		return cp
	}
	mdCacheMu.Unlock()

	rawRendered := renderMarkdownGlamour(sanitized, maxW, noColor)
	if len(rawRendered) == 0 {
		return nil
	}

	out := make([]string, 0, len(rawRendered))
	for _, line := range rawRendered {
		if strings.TrimSpace(line) == "" {
			out = append(out, "")
			continue
		}
		if lipgloss.Width(line) <= maxW {
			out = append(out, line)
			continue
		}
		if IsMarkdownTableLine(line) {
			out = append(out, Truncate(line, maxW))
			continue
		}
		out = append(out, WrapPreservingIndent(line, maxW)...)
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}

	mdCacheMu.Lock()
	if len(mdCache) >= mdCacheMaxEntries {
		clear(mdCache)
	}
	mdCache[key] = append([]string(nil), out...)
	mdCacheMu.Unlock()

	return out
}

// IsMarkdownTableLine reports whether s is a rendered box-drawing markdown table row.
func IsMarkdownTableLine(s string) bool {
	plain := SanitizeText(s)
	return strings.ContainsAny(plain, "│┼")
}

// normalizeMarkdownBlocks repairs missing newlines/blank lines before ATX
// headings (### ...) and numbered bold items (1. **...) outside fenced code
// blocks and inline code spans, and indents immediate sub-bullets under active
// ordered list items so numbering stays intact.
func normalizeMarkdownBlocks(md string) string {
	srcLines := strings.Split(md, "\n")
	splitLines := make([]string, 0, len(srcLines)+4)

	var fenceChar byte
	var fenceLen int
	for _, line := range srcLines {
		if ch, n, ok := parseFenceDelimiter(line); ok {
			if fenceLen == 0 {
				fenceChar = ch
				fenceLen = n
				splitLines = append(splitLines, line)
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(line, " ")[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
				splitLines = append(splitLines, line)
				continue
			}
		}
		if fenceLen > 0 {
			splitLines = append(splitLines, line)
			continue
		}
		splitLines = append(splitLines, splitInlineJammedBlocks(line)...)
	}

	out := make([]string, 0, len(splitLines)+4)
	fenceChar = 0
	fenceLen = 0
	inOrderedList := false

	for _, line := range splitLines {
		if ch, n, ok := parseFenceDelimiter(line); ok {
			if fenceLen == 0 {
				if len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != "" && !inOrderedList {
					out = append(out, "")
				}
				fenceChar = ch
				fenceLen = n
				inOrderedList = false
				out = append(out, line)
				continue
			}
			if ch == fenceChar && n >= fenceLen && strings.TrimSpace(strings.TrimLeft(line, " ")[n:]) == "" {
				fenceChar = 0
				fenceLen = 0
				out = append(out, line)
				continue
			}
		}
		if fenceLen > 0 {
			out = append(out, line)
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			inOrderedList = false
			out = append(out, "")
			continue
		}

		prevNonEmpty := len(out) > 0 && strings.TrimSpace(out[len(out)-1]) != ""
		if mdHeadingLineRE.MatchString(line) {
			if prevNonEmpty {
				out = append(out, "")
			}
			inOrderedList = false
			out = append(out, line)
			continue
		}

		if mdOrderedLineRE.MatchString(line) {
			if prevNonEmpty && !inOrderedList && mdOrderedBoldRE.MatchString(line) {
				out = append(out, "")
			}
			inOrderedList = true
			out = append(out, line)
			continue
		}

		if inOrderedList && isUnindentedBulletLine(line) {
			out = append(out, "   "+line)
			continue
		}

		if strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, ">") {
			inOrderedList = false
		}
		out = append(out, line)
	}

	return strings.Join(out, "\n")
}

func parseFenceDelimiter(line string) (ch byte, count int, ok bool) {
	trimmedLeft := strings.TrimLeft(line, " ")
	if len(line)-len(trimmedLeft) > 3 || len(trimmedLeft) < 3 {
		return 0, 0, false
	}
	c := trimmedLeft[0]
	if c != '`' && c != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmedLeft) && trimmedLeft[n] == c {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	// Backtick info strings cannot contain backticks in CommonMark.
	if c == '`' && strings.ContainsRune(trimmedLeft[n:], '`') {
		return 0, 0, false
	}
	return c, n, true
}

func isUnindentedBulletLine(line string) bool {
	if len(line) < 2 {
		return false
	}
	if (line[0] == '-' || line[0] == '*') && (line[1] == ' ' || line[1] == '\t') {
		// Exclude horizontal rules like "- - -".
		rest := strings.ReplaceAll(strings.TrimSpace(line), " ", "")
		if strings.Trim(rest, "-*") == "" && len(rest) >= 3 {
			return false
		}
		return true
	}
	return false
}

// splitInlineJammedBlocks splits a single non-fence line when an LLM omits
// newlines before an ATX heading ("### Heading") or numbered bold list item
// ("1. **Item**"), ignoring any matches inside inline backtick code spans.
func splitInlineJammedBlocks(line string) []string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "|") {
		return []string{line}
	}

	var parts []string
	segStart := 0
	i := 0
	for i < len(line) {
		if line[i] == '`' {
			ticks := 0
			for i+ticks < len(line) && line[i+ticks] == '`' {
				ticks++
			}
			if closeEnd := findClosingBackticks(line, i+ticks, ticks); closeEnd >= 0 {
				i = closeEnd
				continue
			}
			i += ticks
			continue
		}

		// Only consider splitting once the current segment has real non-marker text.
		if hasNonMarkerPrefix(line[segStart:i]) {
			// 1. Mid-line ATX heading: ## .. ###### followed by space + text.
			if line[i] == '#' && (i == 0 || line[i-1] != '#') {
				hashes := 0
				for i+hashes < len(line) && line[i+hashes] == '#' {
					hashes++
				}
				if hashes >= 2 && hashes <= 6 && i+hashes < len(line) &&
					(line[i+hashes] == ' ' || line[i+hashes] == '\t') &&
					strings.TrimSpace(line[i+hashes:]) != "" {
					prev := strings.TrimRight(line[segStart:i], " \t")
					parts = append(parts, prev, "")
					segStart = i
					i += hashes
					continue
				}
			}

			// 2. Mid-line numbered bold item: \d{1,3}\.\s+\*\*\S
			if afterStars, ok := matchMidLineNumberedBold(line, segStart, i); ok {
				prev := strings.TrimRight(line[segStart:i], " \t")
				parts = append(parts, prev)
				if !mdOrderedLineRE.MatchString(strings.TrimLeft(prev, " ")) {
					parts = append(parts, "")
				}
				segStart = i
				i = afterStars
				continue
			}
		}
		i++
	}

	if len(parts) == 0 {
		return []string{line}
	}
	if tail := strings.TrimRight(line[segStart:], " \t"); strings.TrimSpace(tail) != "" {
		parts = append(parts, tail)
	}
	return parts
}

func findClosingBackticks(s string, from, ticks int) int {
	j := from
	for j < len(s) {
		if s[j] != '`' {
			j++
			continue
		}
		run := 0
		for j+run < len(s) && s[j+run] == '`' {
			run++
		}
		if run == ticks {
			return j + run
		}
		j += run
	}
	return -1
}

func hasNonMarkerPrefix(prefix string) bool {
	p := strings.TrimSpace(prefix)
	if p == "" {
		return false
	}
	return strings.TrimLeft(p, "> \t") != ""
}

func matchMidLineNumberedBold(line string, segStart, idx int) (afterStars int, ok bool) {
	if idx <= segStart || line[idx] < '0' || line[idx] > '9' {
		return 0, false
	}
	prev := line[idx-1]
	if isASCIIWordOrPathByte(prev) {
		return 0, false
	}
	// Do not split version strings like "1.2. **Note**", while still splitting "done.1. **First**".
	if prev == '.' && idx >= 2 && line[idx-2] >= '0' && line[idx-2] <= '9' {
		return 0, false
	}

	j := idx
	digits := 0
	for j < len(line) && line[j] >= '0' && line[j] <= '9' && digits < 4 {
		j++
		digits++
	}
	if digits == 0 || digits > 3 || j >= len(line) || line[j] != '.' {
		return 0, false
	}
	j++ // '.'
	spaces := 0
	for j < len(line) && (line[j] == ' ' || line[j] == '\t') {
		j++
		spaces++
	}
	if spaces == 0 || j+2 >= len(line) || line[j] != '*' || line[j+1] != '*' {
		return 0, false
	}
	if line[j+2] == ' ' || line[j+2] == '\t' {
		return 0, false
	}
	return j + 2, true
}

func isASCIIWordOrPathByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' || b == '-' || b == '/'
}

func renderMarkdownGlamour(md string, width int, noColor bool) []string {
	style := aideZeroBgStyle(noColor)
	r, err := glamour.NewTermRenderer(
		glamour.WithStyles(style),
		glamour.WithWordWrap(width),
	)
	if err != nil {
		return fallbackPlainMarkdownLines(md, width)
	}
	rendered, err := r.Render(md)
	if err != nil {
		return fallbackPlainMarkdownLines(md, width)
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

func fallbackPlainMarkdownLines(md string, width int) []string {
	var out []string
	for _, l := range strings.Split(md, "\n") {
		if strings.TrimSpace(l) == "" {
			out = append(out, "")
			continue
		}
		out = append(out, WrapPathOrText(l, width, width)...)
	}
	return out
}

func mdBoolPtr(v bool) *bool       { return &v }
func mdStringPtr(v string) *string { return &v }
func mdUintPtr(v uint) *uint       { return &v }

// aideZeroBgStyle builds a static glamour v2 StyleConfig with zero background
// fills (Option B TUI design system) and zero terminal probing (no OSC 11).
func aideZeroBgStyle(noColor bool) ansi.StyleConfig {
	if noColor {
		cfg := styles.NoTTYStyleConfig
		cfg.Document.Margin = mdUintPtr(0)
		cfg.Document.BlockPrefix = ""
		cfg.Document.BlockSuffix = ""
		cfg.Heading.BlockPrefix = ""
		cfg.Heading.BlockSuffix = ""
		cfg.H1.Prefix = ""
		cfg.H2.Prefix = ""
		cfg.H3.Prefix = ""
		cfg.H4.Prefix = ""
		cfg.H5.Prefix = ""
		cfg.H6.Prefix = ""
		cfg.Strong.BlockPrefix = ""
		cfg.Strong.BlockSuffix = ""
		cfg.Emph.BlockPrefix = ""
		cfg.Emph.BlockSuffix = ""
		return cfg
	}

	headingStyle := ansi.StyleBlock{
		StylePrimitive: ansi.StylePrimitive{
			Color: mdStringPtr("4"),
			Bold:  mdBoolPtr(true),
		},
	}

	return ansi.StyleConfig{
		Document: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				BlockPrefix: "",
				BlockSuffix: "",
			},
			Margin: mdUintPtr(0),
		},
		BlockQuote: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: mdStringPtr("8"),
			},
			Indent:      mdUintPtr(1),
			IndentToken: mdStringPtr("▎ "),
		},
		Paragraph: ansi.StyleBlock{},
		List: ansi.StyleList{
			LevelIndent: 2,
		},
		Heading: headingStyle,
		H1:      headingStyle,
		H2:      headingStyle,
		H3:      headingStyle,
		H4:      headingStyle,
		H5:      headingStyle,
		H6:      headingStyle,
		Strikethrough: ansi.StylePrimitive{
			CrossedOut: mdBoolPtr(true),
		},
		Emph: ansi.StylePrimitive{
			Italic: mdBoolPtr(true),
		},
		Strong: ansi.StylePrimitive{
			Bold: mdBoolPtr(true),
		},
		HorizontalRule: ansi.StylePrimitive{
			Color:  mdStringPtr("8"),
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
			Color:     mdStringPtr("4"),
			Underline: mdBoolPtr(true),
		},
		LinkText: ansi.StylePrimitive{
			Color: mdStringPtr("4"),
			Bold:  mdBoolPtr(true),
		},
		Code: ansi.StyleBlock{
			StylePrimitive: ansi.StylePrimitive{
				Color: mdStringPtr("6"),
			},
		},
		CodeBlock: ansi.StyleCodeBlock{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{
					Color: mdStringPtr("6"),
				},
				Margin: mdUintPtr(1),
			},
		},
		Table: ansi.StyleTable{
			StyleBlock: ansi.StyleBlock{
				StylePrimitive: ansi.StylePrimitive{},
			},
			CenterSeparator: mdStringPtr("┼"),
			ColumnSeparator: mdStringPtr("│"),
			RowSeparator:    mdStringPtr("─"),
		},
	}
}
