// Package ui provides terminal rendering for aide's startup banner and status output.
package ui

import (
	"fmt"
	"strings"
	"unicode"
)

// CredentialSummary renders the non-gateway credential bindings as
// "name (ENV, ...)" or "name → url (ENV, ...)", or the native-login
// mode. It never includes values.
func CredentialSummary(creds []CredentialInfo, authMode string) string {
	if authMode == "login" {
		return "native login (no API keys)"
	}
	parts := make([]string, 0, len(creds))
	for _, c := range creds {
		if c.IsGateway {
			continue
		}
		label := c.Name
		if c.URL != "" {
			label = fmt.Sprintf("%s → %s", c.Name, c.URL)
		}
		if len(c.Env) > 0 {
			parts = append(parts, fmt.Sprintf("%s (%s)", label, strings.Join(c.Env, ", ")))
		} else {
			parts = append(parts, label)
		}
	}
	return strings.Join(parts, ", ")
}

// SanitizeIcon removes Unicode control characters (category C) from an icon
// string and caps it at 4 runes. This prevents ANSI injection and newline
// injection from user-controlled .aide.yaml icon fields.
func SanitizeIcon(s string) string {
	var runes []rune
	for _, r := range s {
		if !unicode.Is(unicode.C, r) {
			runes = append(runes, r)
		}
	}
	s = strings.TrimSpace(string(runes))
	if r := []rune(s); len(r) > 4 {
		s = string(r[:4])
	}
	return s
}

// ProvenanceTag maps a capability.Provenance.Reason string to the
// short human-readable tag shown in status and HUD output:
//
//	"detected"  — consent:granted, consent:stable
//	"pinned"    — yaml-pin
//	"--variant" — cli-override
//	"default"   — any default:* reason
//
// Unknown reasons map to "".
func ProvenanceTag(reason string) string {
	switch reason {
	case "consent:granted", "consent:stable":
		return "detected"
	case "yaml-pin":
		return "pinned"
	case "cli-override":
		return "--variant"
	case "default:no-evidence", "default:declined",
		"default:skipped", "default:non-interactive":
		return "default"
	}
	return ""
}
