package ui

import (
	"fmt"
	"net/url"
	"strings"
)

// Gateway choice sources as the launcher reports them.
const (
	sourceFlag         = "flag"
	sourceRepo         = "repo"
	sourceProfile      = "profile"
	sourcePicker       = "picker"
	sourceNoCandidates = "no-candidates"
)

// SourceLabel words a gateway choice source for people.
func SourceLabel(source, profile string) string {
	switch source {
	case sourceFlag:
		return "--gateway"
	case sourceRepo:
		return "repo preference"
	case sourceProfile:
		return "profile " + profile
	case sourcePicker:
		return "picked at launch"
	case sourceNoCandidates:
		return "no gateways marked"
	}
	return source
}

// keyLocation is where a gateway's key comes from and how it is
// delivered, never the key.
func keyLocation(c CredentialInfo) string {
	if c.Kind == "switch" {
		return c.URL
	}
	if c.Kind == "keyless" {
		if u, err := url.Parse(c.URL); err == nil && u.Host != "" {
			return "keyless, " + u.Host
		}
		return "keyless"
	}
	loc := c.Key
	if c.Store != "" {
		loc = c.Store + "/" + c.Key
	}
	if c.KeyEnv != "" {
		loc += " → " + c.KeyEnv
	}
	return loc
}

// unsetText words an unset choice: multi harnesses (Others set) start on
// their own default, slot harnesses prompt or exit 78.
func unsetText(c CredentialInfo, harness string) string {
	if c.Others > 0 {
		return fmt.Sprintf("unset (starts on %s default)", harness)
	}
	return "unset (would prompt on a terminal, exit 78 in scripts)"
}

// GatewaySummary is the per-harness summary `aide which` and `aide
// status` print: one line per gateway-capable harness with the choice,
// its source and the key location.
func GatewaySummary(profile string, views []CredentialInfo) []string {
	if len(views) == 0 {
		return nil
	}
	lines := []string{fmt.Sprintf("Gateways (profile %s)", profile)}
	hw, cw, sw := 0, 0, 0
	rows := make([][3]string, len(views))
	for i, v := range views {
		choice := v.Choice
		if v.Source == sourceNoCandidates {
			choice = "—"
		}
		rows[i] = [3]string{v.Harness, choice, SourceLabel(v.Source, profile)}
		hw, cw, sw = max(hw, len(v.Harness)), max(cw, len(choice)), max(sw, len(rows[i][2]))
	}
	for i, v := range views {
		var rest []string
		switch {
		case v.Source == sourceNoCandidates, v.Choice == "none":
		case v.Choice == "unset":
			text := unsetText(v, v.Harness)
			if v.Others > 0 {
				text += fmt.Sprintf(" · %d in /model", v.Others)
			}
			rest = append(rest, text)
		default:
			rest = append(rest, keyLocation(v))
			if v.Others > 0 {
				rest = append(rest, fmt.Sprintf("+%d in /model", v.Others))
			}
		}
		line := fmt.Sprintf("  %-*s  %-*s  %-*s", hw, rows[i][0], cw, rows[i][1], sw, rows[i][2])
		if len(rest) > 0 {
			line += "  " + strings.Join(rest, "  ")
		}
		lines = append(lines, strings.TrimRight(line, " "))
		for _, w := range v.Warnings {
			lines = append(lines, "    ⚠ "+w)
		}
	}
	return lines
}
