// Package transcript provides pure-Go, secret-scrubbed reading and profile-scoped
// discovery of local agent conversation transcripts.
package transcript

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	// MinExactSecretLen is the minimum length of an exact runtime secret value
	// redacted by ScrubText to avoid corrupting short common words.
	MinExactSecretLen = 8
	// RedactedPlaceholder replaces scrubbed credentials and runtime secrets.
	RedactedPlaceholder = "[REDACTED]"
	// MaxTitleRunes caps sanitized single-line session titles.
	MaxTitleRunes = 120
)

var (
	pemPrivateKeyRE = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	ageSecretKeyRE  = regexp.MustCompile(`AGE-SECRET-KEY-[A-Z0-9]+`)
	anthropicKeyRE  = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{12,}`)
	openaiKeyRE     = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}`)
	googleKeyRE     = regexp.MustCompile(`AIza[0-9A-Za-z_-]{33,}`)
	githubClassicRE = regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9_]{20,}`)
	githubFineRE    = regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}`)
	gitlabPatRE     = regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}`)
	slackTokenRE    = regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}`)
	vaultTokenRE    = regexp.MustCompile(`\bhvs\.[A-Za-z0-9_-]{10,}`)
	npmTokenRE      = regexp.MustCompile(`\bnpm_[A-Za-z0-9]{20,}`)
	awsAccessKeyRE  = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	authHeaderRE    = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._+/=-]{16,}`)
	credURLRE       = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s:@]+:[^/\s@]+@`)
	jwtRE           = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)

	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
)

// ScrubText redacts exact runtime secret values (length >= MinExactSecretLen)
// and high-confidence credential patterns with RedactedPlaceholder.
func ScrubText(s string, exactSecrets []string) string {
	if s == "" {
		return ""
	}
	out := s

	// Scrub longest exact secrets first so shorter substrings cannot split
	// longer tokens before full redaction.
	if len(exactSecrets) > 0 {
		filtered := make([]string, 0, len(exactSecrets))
		for _, sec := range exactSecrets {
			if len(sec) >= MinExactSecretLen {
				filtered = append(filtered, sec)
			}
		}
		slices.SortFunc(filtered, func(a, b string) int {
			if c := cmp.Compare(len(b), len(a)); c != 0 {
				return c
			}
			return cmp.Compare(a, b)
		})
		for _, sec := range filtered {
			if strings.Contains(out, sec) {
				out = strings.ReplaceAll(out, sec, RedactedPlaceholder)
			}
		}
	}

	out = pemPrivateKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = ageSecretKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = anthropicKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = openaiKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = googleKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = githubClassicRE.ReplaceAllString(out, RedactedPlaceholder)
	out = githubFineRE.ReplaceAllString(out, RedactedPlaceholder)
	out = gitlabPatRE.ReplaceAllString(out, RedactedPlaceholder)
	out = slackTokenRE.ReplaceAllString(out, RedactedPlaceholder)
	out = vaultTokenRE.ReplaceAllString(out, RedactedPlaceholder)
	out = npmTokenRE.ReplaceAllString(out, RedactedPlaceholder)
	out = awsAccessKeyRE.ReplaceAllString(out, RedactedPlaceholder)
	out = authHeaderRE.ReplaceAllString(out, "$1 "+RedactedPlaceholder)
	out = credURLRE.ReplaceAllString(out, "$1"+RedactedPlaceholder+"@")
	out = jwtRE.ReplaceAllString(out, RedactedPlaceholder)
	return out
}

// SanitizeControlChars strips ANSI escape sequences and non-printable/control
// runes (including ESC, BEL, CR, LF, C1 controls) from untrusted transcript text.
func SanitizeControlChars(raw string) string {
	s := ansiEscapeRE.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// SanitizeSnippet strips ANSI escapes and control characters, collapses
// whitespace to a single line, and truncates to maxRunes runes.
func SanitizeSnippet(raw string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	s := ansiEscapeRE.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*2))
	prevSpace := true
	runes := 0
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !prevSpace && runes < maxRunes {
				b.WriteByte(' ')
				runes++
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

// SanitizeTitle sanitizes a session title to a single line capped at MaxTitleRunes.
func SanitizeTitle(raw string) string {
	return SanitizeSnippet(raw, MaxTitleRunes)
}

// SanitizePath strips ANSI escapes and control characters from an untrusted
// path while preserving legitimate spaces, then normalizes with filepath.Clean.
func SanitizePath(raw string) string {
	cleaned := SanitizeControlChars(raw)
	if cleaned == "" {
		return ""
	}
	return filepath.Clean(cleaned)
}
