// Package epermparse extracts and validates filesystem paths from sandbox
// permission-denial log lines (EPERM/EACCES/EROFS).
package epermparse

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	epermLineRE  = regexp.MustCompile(`(?i)\b(eperm|eacces|erofs)\b|operation not permitted|permission denied|read-only file system|access denied|sandbox:.*deny`)
	quotedPathRE = regexp.MustCompile(`['"](~?/[^'"]+)['"]`)
	verbPathRE   = regexp.MustCompile(`(?i)\b(?:open|write|stat|read|mkdir|unlink|chmod|access)\s+(~?/[^\s:'",;)]+)`)
	colonPathRE  = regexp.MustCompile(`:\s*(~?/[^\s:'",;)]+)`)
	spacePathRE  = regexp.MustCompile(`\s+(~?/[^\s:'",;)]+)`)
)

// StripANSILine removes OSC, CSI, string-type ESC (DCS/SOS/PM/APC), 2/3-byte
// ESC sequences, 8-bit C1 sequences, unterminated trailing escape/string
// sequences, and C0/DEL/C1 control characters from rawLine, trimming
// surrounding whitespace.
func StripANSILine(rawLine string) string {
	var b strings.Builder
	b.Grow(len(rawLine))
	for i := 0; i < len(rawLine); {
		ch := rawLine[i]
		switch ch {
		case 0x1b:
			i = skipESCSequence(rawLine, i)
			continue
		case 0x9b:
			i = skipCSIBody(rawLine, i+1)
			continue
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
			i = skipStringBody(rawLine, i+1)
			continue
		}
		if ch >= 0x80 && ch <= 0x9f {
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(rawLine[i:])
		switch r {
		case 0x9b:
			i = skipCSIBody(rawLine, i+size)
			continue
		case 0x90, 0x98, 0x9d, 0x9e, 0x9f:
			i = skipStringBody(rawLine, i+size)
			continue
		}
		if r == '\t' {
			b.WriteByte(' ')
			i += size
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			i += size
			continue
		}
		b.WriteString(rawLine[i : i+size])
		i += size
	}
	return strings.TrimSpace(b.String())
}

func skipESCSequence(s string, i int) int {
	if i+1 >= len(s) {
		return len(s)
	}
	switch s[i+1] {
	case '[':
		return skipCSIBody(s, i+2)
	case ']', 'P', 'X', '^', '_':
		return skipStringBody(s, i+2)
	default:
		j := i + 1
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			return j + 1
		}
		return len(s)
	}
}

func skipCSIBody(s string, j int) int {
	for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
		j++
	}
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		j++
	}
	if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
		return j + 1
	}
	return len(s)
}

func skipStringBody(s string, j int) int {
	for j < len(s) {
		b := s[j]
		if b == 0x07 {
			return j + 1
		}
		if b == 0x1b {
			if j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			return j
		}
		if b >= 0x80 {
			r, size := utf8.DecodeRuneInString(s[j:])
			if r == 0x9c || (r == utf8.RuneError && size == 1 && b == 0x9c) {
				return j + size
			}
			j += size
			continue
		}
		j++
	}
	return len(s)
}

func containsControlRune(s string) bool {
	for i := 0; i < len(s); {
		if b := s[i]; b >= 0x80 && b <= 0x9f {
			return true
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
		i += size
	}
	return false
}

// IsEPERMLine reports whether line looks like a permission-denial message.
func IsEPERMLine(line string) bool {
	return line != "" && epermLineRE.MatchString(line)
}

// ExtractEPERMPath extracts the first valid candidate path from an EPERM line.
func ExtractEPERMPath(line string) string {
	for _, re := range []*regexp.Regexp{quotedPathRE, verbPathRE, colonPathRE, spacePathRE} {
		if m := re.FindStringSubmatch(line); len(m) > 1 {
			p := strings.TrimRight(m[1], ":,.'\")")
			if isValidEPERMPath(p) {
				return p
			}
		}
	}
	return ""
}

// isValidEPERMPath rejects empty, root ("/"), UNC/double-slash ("//..."),
// non-anchored paths, and paths containing C0/DEL/C1 control characters.
func isValidEPERMPath(p string) bool {
	if len(p) <= 1 || strings.HasPrefix(p, "//") || containsControlRune(p) {
		return false
	}
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/")
}

// CleanValidPath cleans an expanded path and rejects "" and "/".
func CleanValidPath(expanded string) string {
	if expanded == "" {
		return ""
	}
	cleanPath := filepath.Clean(expanded)
	if cleanPath == "" || cleanPath == "/" {
		return ""
	}
	return cleanPath
}

// IsWriteDeniedLine reports whether line indicates a write-like permission
// denial rather than a read-only probe.
func IsWriteDeniedLine(line string) bool {
	low := strings.ToLower(line)
	for _, kw := range []string{
		"write ",
		"read-only file system",
		"erofs",
		"mkdir",
		"unlink",
		"create",
		"chmod",
		"o_wronly",
		"o_rdwr",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}
