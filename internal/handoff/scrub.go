package handoff

import (
	"regexp"

	"github.com/jskswamy/aide/internal/transcript"
)

var closeFenceRE = regexp.MustCompile(`(?i)</\s*prior_conversation\s*>`)

// ScrubText redacts exact runtime secret values (length >= MinExactSecretLen)
// and high-confidence credential patterns with RedactedPlaceholder.
func ScrubText(s string, exactSecrets []string) string {
	return transcript.ScrubText(s, exactSecrets)
}

// EscapeFence neutralizes any literal closing </prior_conversation> tag inside
// untrusted conversation prose so transferred turns cannot escape the XML fence.
func EscapeFence(s string) string {
	return closeFenceRE.ReplaceAllString(s, "&lt;/prior_conversation&gt;")
}
