package conversation

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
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
)

// ScrubText redacts exact runtime secret values (byte length >= MinExactSecretLen,
// sorted longest-first) and high-confidence credential patterns with
// RedactedPlaceholder. Callers must invoke ScrubText on full untruncated text
// before stripping markdown delimiters or truncating snippets/titles.
func ScrubText(raw string, exactSecrets []string) string {
	if raw == "" {
		return ""
	}
	out := raw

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
