// Package statusview provides reusable BubbleTea and static terminal views
// for aide's canonical status.Snapshot.
package statusview

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/display"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/ui"
)

// RenderCompact writes a concise 6–9 line status card suitable for `aide which`,
// `aide status --compact`, and non-session pre-spawn summaries.
func RenderCompact(w io.Writer, snap *status.Snapshot, theme tui.Theme, width int) error {
	if snap == nil {
		snap = &status.Snapshot{}
	}
	theme = tui.ResolveViewTheme(theme)
	maxW := tui.ResolveRenderWidth(width)

	var lines []string
	lines = append(lines, tui.RenderHeading(theme, CompactHeading(snap), maxW)...)
	lines = append(lines, CompactPostureLines(snap, theme, maxW)...)
	lines = append(lines, CompactAlertLines(snap, theme, maxW)...)

	out := strings.Join(lines, "\n") + "\n"
	_, err := io.WriteString(w, tui.StripANSIIfNoColor(theme, out))
	return err
}

// CompactHeading builds the concise one-line title used by compact status
// renders and the pre-spawn Launch HUD.
func CompactHeading(snap *status.Snapshot) string {
	if snap == nil {
		snap = &status.Snapshot{}
	}
	base := "aide"
	if snap.Profile != "" {
		base += " · " + snap.Profile
	}
	dir := nonEmpty(snap.HarnessConfigDir, nonEmpty(snap.ProjectRoot, snap.CWD))
	var meta []string
	if snap.Agent != "" || snap.AgentBinaryPath != "" {
		agentPart := snap.Agent
		if snap.AgentBinaryPath != "" && snap.AgentBinaryPath != snap.Agent {
			if agentPart != "" {
				agentPart += " → " + snap.AgentBinaryPath
			} else {
				agentPart = snap.AgentBinaryPath
			}
		}
		meta = append(meta, agentPart)
	}
	if dir != "" {
		meta = append(meta, dir)
	}
	if len(meta) > 0 {
		base += " (" + strings.Join(meta, " · ") + ")"
	}
	return base
}

// CompactPostureLines renders the concise Matched/Provider/Sandbox/Tools summary
// rows for snap wrapped cleanly to maxW.
func CompactPostureLines(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	if snap == nil {
		snap = &status.Snapshot{}
	}
	theme = tui.ResolveViewTheme(theme)
	maxW = tui.ResolveRenderWidth(maxW)

	var lines []string
	addKV := func(label, val string, valStyle lipgloss.Style) {
		if strings.TrimSpace(val) == "" {
			return
		}
		prefix := fmt.Sprintf("%-9s ", label)
		prefixStyled := theme.Muted.Render(prefix)
		firstW := max(maxW-lipgloss.Width(prefix), 8)
		contIndent := strings.Repeat(" ", len(prefix))
		contW := max(maxW-len(contIndent), 8)
		wrapped := tui.WrapPathOrText(val, firstW, contW)
		for i, wl := range wrapped {
			if i == 0 {
				lines = append(lines, prefixStyled+valStyle.Render(wl))
			} else {
				lines = append(lines, contIndent+valStyle.Render(wl))
			}
		}
	}

	matched := nonEmpty(snap.MatchReason, snap.ProfileSource)
	if matched == "" {
		matched = "default"
	} else {
		matched = shortenMatchReason(matched)
	}
	addKV("Matched", matched, theme.Text)

	provText, provStyle := providerCompactSummary(snap, theme)
	if provText != "none configured" {
		addKV("Provider", provText, provStyle)
	}

	sbText, sbStyle := sandboxCompactSummary(snap, theme)
	addKV("Sandbox", sbText, sbStyle)

	toolsText := toolsCompactSummary(snap)
	addKV("Tools", toolsText, theme.Text)
	return lines
}

// CompactAlertLines renders posture alerts and pre-launch notices for snap
// wrapped cleanly to maxW.
func CompactAlertLines(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	if snap == nil {
		return nil
	}
	theme = tui.ResolveViewTheme(theme)
	maxW = tui.ResolveRenderWidth(maxW)

	var lines []string
	seenMsg := make(map[string]bool, len(snap.PostureAlerts))
	for _, a := range snap.PostureAlerts {
		seenMsg[a.Message] = true
		mark := "⚠ "
		style := theme.StatusWarn
		if strings.EqualFold(a.Severity, "error") {
			mark = "✗ "
			style = theme.StatusErr
		}
		for i, wl := range tui.WrapPathOrText(a.Message, max(maxW-2, 8), max(maxW-2, 8)) {
			if i == 0 {
				lines = append(lines, style.Render(mark+wl))
			} else {
				lines = append(lines, "  "+style.Render(wl))
			}
		}
		if a.NextStep != "" {
			for i, wl := range tui.WrapPathOrText(a.NextStep, max(maxW-4, 8), max(maxW-4, 8)) {
				if i == 0 {
					lines = append(lines, "  "+theme.KeyBadge.Render("→ "+wl))
				} else {
					lines = append(lines, "    "+theme.KeyBadge.Render(wl))
				}
			}
		}
	}

	var skippedCount int
	for _, notice := range snap.PreLaunchNotices {
		if seenMsg[notice] {
			continue
		}
		seenMsg[notice] = true
		if strings.HasPrefix(notice, "skipped:") {
			skippedCount++
			continue
		}
		for i, wl := range tui.WrapPathOrText(notice, max(maxW-2, 8), max(maxW-2, 8)) {
			if i == 0 {
				lines = append(lines, theme.StatusWarn.Render("⚠ "+wl))
			} else {
				lines = append(lines, "  "+theme.StatusWarn.Render(wl))
			}
		}
	}
	if skippedCount == 1 {
		lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "○ ", "1 optional path skipped (not found)", maxW)...)
	} else if skippedCount > 1 {
		msg := fmt.Sprintf("%d optional paths skipped (not found) — Shift+O › Health", skippedCount)
		lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "○ ", msg, maxW)...)
	}
	return lines
}

func shortenMatchReason(s string) string {
	const prefix = "project override on top of "
	if rest, ok := strings.CutPrefix(s, prefix); ok {
		if glob, ok := strings.CutPrefix(rest, "path glob match: "); ok {
			return "This folder (+ " + glob + ")"
		}
		if prof, ok := strings.CutPrefix(rest, "--profile "); ok {
			return "This folder (+ profile " + prof + ")"
		}
		if exact, ok := strings.CutPrefix(rest, "exact path match: "); ok {
			return "This folder (+ " + exact + ")"
		}
		return "This folder (+ " + rest + ")"
	}
	return s
}

// RenderStatic writes the full TUI-styled status report to w.
func RenderStatic(w io.Writer, snap *status.Snapshot, theme tui.Theme, width int) error {
	if snap == nil {
		snap = &status.Snapshot{}
	}
	theme = tui.ResolveViewTheme(theme)
	maxW := tui.ResolveRenderWidth(width)

	title := "Status"
	if snap.Profile != "" {
		title += " › " + snap.Profile
	}
	var lines []string
	lines = append(lines, tui.RenderHeading(theme, title, maxW)...)

	for _, sec := range buildStatusSections(snap) {
		if sec.onlyIfNonEmpty && !sec.hasContent {
			continue
		}
		lines = append(lines, "")
		lines = append(lines, tui.RenderSubheading(theme, sec.staticHeading, maxW)...)
		lines = append(lines, renderSectionBody(sec, snap, theme, maxW)...)
	}

	out := strings.Join(lines, "\n") + "\n"
	_, err := io.WriteString(w, tui.StripANSIIfNoColor(theme, out))
	return err
}

func providerCompactSummary(snap *status.Snapshot, theme tui.Theme) (string, lipgloss.Style) {
	if snap.CredentialError != "" {
		return snap.CredentialError, theme.StatusErr
	}
	var parts []string
	if s := ui.CredentialSummary(snap.Credentials); s != "" {
		parts = append(parts, s)
	} else if len(snap.CredentialSelection) > 0 {
		parts = append(parts, strings.Join(snap.CredentialSelection, ", "))
	}
	for _, gw := range snap.GatewayChoices {
		if gw.Name != "" {
			lbl := gw.Name
			if gw.KeyEnv != "" {
				lbl += " (" + gw.KeyEnv + ")"
			}
			parts = append(parts, lbl)
		}
	}
	if snap.SecretStore != "" {
		if snap.SecretKeyCount > 0 {
			parts = append(parts, fmt.Sprintf("secret %s (%d keys)", snap.SecretStore, snap.SecretKeyCount))
		} else {
			parts = append(parts, "secret "+snap.SecretStore)
		}
	}
	if len(parts) == 0 {
		return "none configured", theme.Muted
	}
	return strings.Join(parts, " · "), theme.Text
}

func sandboxCompactSummary(snap *status.Snapshot, theme tui.Theme) (string, lipgloss.Style) {
	if snap.SandboxDisabled {
		return "disabled (sandbox: false)", theme.StatusWarn
	}
	if snap.SandboxResolveErr != "" {
		return snap.SandboxResolveErr, theme.StatusErr
	}
	var parts []string
	parts = append(parts, isolationTierDisplay(snap.IsolationTier))
	if snap.NetworkMode != "" {
		net := "network " + display.NetworkDisplayName(snap.NetworkMode)
		if len(snap.AllowPorts) > 0 {
			net += " (ports " + joinPorts(snap.AllowPorts) + ")"
		}
		parts = append(parts, net)
	}
	if len(snap.ActiveGuards) > 0 || len(snap.SkippedGuards) > 0 {
		parts = append(parts, fmt.Sprintf("%d active guards", len(snap.ActiveGuards)))
	}
	if snap.AutoApprove {
		parts = append(parts, "AUTO-APPROVE ON")
		return strings.Join(parts, ", "), theme.StatusWarn
	}
	return strings.Join(parts, ", "), theme.Text
}

func toolsCompactSummary(snap *status.Snapshot) string {
	var parts []string
	for _, c := range snap.Capabilities {
		lbl := c.Name
		if len(c.Variants) > 1 || (len(c.Variants) == 1 && !strings.EqualFold(c.Variants[0], c.Name)) {
			lbl += " (" + strings.Join(c.Variants, ", ") + ")"
		}
		if c.FreshGrant {
			lbl += " [fresh]"
		}
		parts = append(parts, lbl)
	}
	summary := "none"
	if len(parts) > 0 {
		summary = strings.Join(parts, ", ")
	}
	if len(snap.SuggestedCaps) > 0 {
		var sug []string
		for _, s := range snap.SuggestedCaps {
			sug = append(sug, s.Name)
		}
		summary += fmt.Sprintf(" · suggested: %s", strings.Join(sug, ", "))
	}
	return summary
}

// FormatIsolationTier formats a resolved sandbox isolation tier for display.
func FormatIsolationTier(tier sandbox.IsolationTier) string {
	switch tier.Tier {
	case sandbox.TierPrimary:
		switch tier.Backend {
		case sandbox.BackendLandlock:
			return fmt.Sprintf("primary (Landlock ABI %d)", tier.KernelABI)
		case sandbox.BackendSeatbelt:
			return "primary (Seatbelt)"
		default:
			return fmt.Sprintf("primary (%s)", tier.Backend)
		}
	case sandbox.TierDegraded:
		if tier.Reason != "" {
			return fmt.Sprintf("degraded — %s", tier.Reason)
		}
		return fmt.Sprintf("degraded (%s)", tier.Backend)
	case sandbox.TierUnavailable:
		if tier.Reason != "" {
			return fmt.Sprintf("unavailable — %s", tier.Reason)
		}
		return "unavailable"
	default:
		return tier.Tier
	}
}

func isolationTierDisplay(tier *sandbox.IsolationTier) string {
	if tier == nil {
		return "unknown"
	}
	return FormatIsolationTier(*tier)
}

func joinPorts(ports []int) string {
	s := make([]string, len(ports))
	for i, p := range ports {
		s[i] = strconv.Itoa(p)
	}
	return strings.Join(s, ", ")
}

type statusSectionSpec struct {
	id             string
	title          string
	staticHeading  string
	badge          string
	target         TargetSection
	onlyIfNonEmpty bool
	hasContent     bool
	searchText     string
	render         func(snap *status.Snapshot, theme tui.Theme, maxW int) []string
}

func buildStatusSections(snap *status.Snapshot) []statusSectionSpec {
	hasAlerts := len(snap.PostureAlerts) > 0 || len(snap.PreLaunchNotices) > 0 || snap.DegradedFromEnv || snap.ProvisionDrift != provision.DriftNone
	alertBadge := ""
	if n := len(snap.PostureAlerts); n > 0 {
		alertBadge = fmt.Sprintf("%d alert", n)
		if n != 1 {
			alertBadge += "s"
		}
	} else if snap.ProvisionDrift != provision.DriftNone {
		alertBadge = "drift"
	}

	var capNames []string
	for _, c := range snap.Capabilities {
		capNames = append(capNames, c.Name, strings.Join(c.WritablePaths, " "), strings.Join(c.ReadablePaths, " "))
	}
	for _, s := range snap.SuggestedCaps {
		capNames = append(capNames, s.Name, s.DetectionHint)
	}
	var envSearch []string
	for _, e := range snap.EnvItems {
		envSearch = append(envSearch, e.Key, e.Annotation)
	}
	envSearch = append(envSearch, snap.SecretStore)
	envSearch = append(envSearch, snap.SecretKeys...)

	var guardSearch []string
	for _, g := range snap.ActiveGuards {
		guardSearch = append(guardSearch, g.Name)
		guardSearch = append(guardSearch, g.Protected...)
		guardSearch = append(guardSearch, g.Allowed...)
		guardSearch = append(guardSearch, g.Readable...)
	}
	guardSearch = append(guardSearch, snap.NetworkMode)
	guardSearch = append(guardSearch, snap.ExtraWritable...)
	guardSearch = append(guardSearch, snap.ExtraReadable...)
	guardSearch = append(guardSearch, snap.ExtraDenied...)
	guardSearch = append(guardSearch, snap.NeverAllowPaths...)

	var alertSearch []string
	for _, a := range snap.PostureAlerts {
		alertSearch = append(alertSearch, a.Code, a.Message, a.NextStep)
	}
	alertSearch = append(alertSearch, snap.PreLaunchNotices...)

	sbBadge := "active"
	switch {
	case snap.SandboxDisabled:
		sbBadge = "disabled"
	case snap.SandboxResolveErr != "":
		sbBadge = "error"
	case snap.NetworkMode != "":
		sbBadge = snap.NetworkMode
	}

	toolsBadge := fmt.Sprintf("%d active", len(snap.Capabilities))
	if len(snap.SuggestedCaps) > 0 {
		toolsBadge += fmt.Sprintf(" · %d sug", len(snap.SuggestedCaps))
	}

	envBadge := fmt.Sprintf("%d vars", len(snap.EnvItems))
	if snap.SecretStore != "" {
		envBadge = snap.SecretStore + " · " + envBadge
	}

	sessBadge := fmt.Sprintf("%d", len(snap.LiveSessions))
	crashBadge := ""
	if snap.RecentDiagnose != nil {
		crashBadge = nonEmpty(snap.RecentDiagnose.Classification, "found")
	}

	projBadge := fmt.Sprintf("%d layer", len(snap.ProjectLayerStatuses))
	if len(snap.ProjectLayerStatuses) != 1 {
		projBadge += "s"
	}

	return []statusSectionSpec{
		{
			id:             "alerts",
			title:          "Posture Alerts",
			staticHeading:  "Posture Alerts",
			badge:          alertBadge,
			target:         SectionHealth,
			onlyIfNonEmpty: true,
			hasContent:     hasAlerts,
			searchText:     strings.Join(alertSearch, " "),
			render:         renderAlertsSection,
		},
		{
			id:            "routing",
			title:         "Routing & Identity",
			staticHeading: "Routing & Identity",
			badge:         nonEmpty(snap.Profile, snap.Agent),
			target:        SectionGeneral,
			hasContent:    true,
			searchText:    strings.Join([]string{snap.Profile, snap.MatchReason, snap.Agent, snap.Harness, snap.HarnessConfigDir, snap.AuthMode}, " "),
			render:        renderRoutingSection,
		},
		{
			id:            "project",
			title:         "Project & Worktree",
			staticHeading: "Project & Worktree",
			badge:         projBadge,
			target:        SectionGeneral,
			hasContent:    true,
			searchText:    strings.Join([]string{snap.CWD, snap.ProjectRoot}, " "),
			render:        renderProjectSection,
		},
		{
			id:            "isolation",
			title:         "Isolation & Guards",
			staticHeading: "Isolation & Guards",
			badge:         sbBadge,
			target:        SectionAccess,
			hasContent:    true,
			searchText:    strings.Join(guardSearch, " "),
			render:        renderIsolationSection,
		},
		{
			id:            "tools",
			title:         "Tools & Capabilities",
			staticHeading: "Tools & Capabilities",
			badge:         toolsBadge,
			target:        SectionTools,
			hasContent:    true,
			searchText:    strings.Join(capNames, " "),
			render:        renderToolsSection,
		},
		{
			id:            "env",
			title:         "Environment & Secrets",
			staticHeading: "Environment & Secrets",
			badge:         envBadge,
			target:        SectionProviders,
			hasContent:    true,
			searchText:    strings.Join(envSearch, " "),
			render:        renderEnvSecretsSection,
		},
		{
			id:            "sessions",
			title:         "Live Sessions",
			staticHeading: "Live Sessions",
			badge:         sessBadge,
			target:        SectionHealth,
			hasContent:    true,
			searchText:    liveSessionsSearchText(snap.LiveSessions),
			render:        renderSessionsSection,
		},
		{
			id:             "crash",
			title:          "Recent Crash",
			staticHeading:  "Recent Crash",
			badge:          crashBadge,
			target:         SectionHealth,
			onlyIfNonEmpty: true,
			hasContent:     snap.RecentDiagnose != nil,
			searchText:     diagnoseSearchText(snap.RecentDiagnose),
			render:         renderRecentCrashSection,
		},
	}
}

func renderSectionBody(sec statusSectionSpec, snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	lines := sec.render(snap, theme, maxW)
	if len(lines) == 0 {
		return []string{theme.Muted.Render("  (none)")}
	}
	return lines
}

func renderKVLines(theme tui.Theme, label, val string, style lipgloss.Style, maxW int) []string {
	if strings.TrimSpace(val) == "" {
		return nil
	}
	prefix := fmt.Sprintf("  %-14s ", label)
	prefixW := lipgloss.Width(prefix)
	contIndent := strings.Repeat(" ", prefixW)
	firstW := max(maxW-prefixW, 8)
	contW := max(maxW-prefixW, 8)
	wrapped := tui.WrapPathOrText(val, firstW, contW)
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			out = append(out, theme.Muted.Render(prefix)+style.Render(wl))
		} else {
			out = append(out, contIndent+style.Render(wl))
		}
	}
	return out
}

func renderAlertsSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	seen := make(map[string]bool)
	for _, a := range snap.PostureAlerts {
		seen[a.Message] = true
		style := theme.StatusWarn
		mark := "  ⚠ "
		if strings.EqualFold(a.Severity, "error") {
			style = theme.StatusErr
			mark = "  ✗ "
		}
		out = append(out, tui.RenderWrappedPrefix(style, mark, a.Message, maxW)...)
		if a.NextStep != "" {
			out = append(out, tui.RenderWrappedPrefix(theme.KeyBadge, "    → ", a.NextStep, maxW)...)
		}
	}
	for _, n := range snap.PreLaunchNotices {
		if seen[n] {
			continue
		}
		out = append(out, tui.RenderWrappedPrefix(theme.StatusWarn, "  ⚠ ", n, maxW)...)
	}
	if snap.ProvisionDrift != provision.DriftNone && snap.ProvisionDriftMsg != "" && !seen[snap.ProvisionDriftMsg] {
		out = append(out, tui.RenderWrappedPrefix(theme.StatusWarn, "  ⚠ ", snap.ProvisionDriftMsg, maxW)...)
	}
	if len(out) == 0 {
		out = append(out, theme.StatusOK.Render("  ✓ No posture alerts"))
	}
	return out
}

func renderRoutingSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	profileVal := snap.Profile
	if snap.ProfileIcon != "" && profileVal != "" {
		profileVal = ui.SanitizeIcon(snap.ProfileIcon) + " " + profileVal
	}
	if snap.ProfileSource != "" && profileVal != "" {
		profileVal += " [" + snap.ProfileSource + "]"
	}
	out = append(out, renderKVLines(theme, "Profile", profileVal, theme.Text, maxW)...)
	out = append(out, renderKVLines(theme, "Match", snap.MatchReason, theme.Text, maxW)...)
	if selLine := statusSelectionSummary(snap); selLine != "" {
		out = append(out, renderKVLines(theme, "Selection", selLine, theme.Muted, maxW)...)
	}

	agentVal := snap.Agent
	if snap.AgentBinaryPath != "" && snap.AgentBinaryPath != snap.Agent {
		agentVal += " → " + snap.AgentBinaryPath
	}
	out = append(out, renderKVLines(theme, "Agent", agentVal, theme.Text, maxW)...)

	harnessVal := snap.Harness
	if snap.HarnessConfigDir != "" {
		if harnessVal != "" {
			harnessVal += " (" + snap.HarnessConfigDir + ")"
		} else {
			harnessVal = snap.HarnessConfigDir
		}
	}
	out = append(out, renderKVLines(theme, "Harness", harnessVal, theme.Text, maxW)...)

	if len(snap.AvailableHarnesses) > 0 {
		var alt []string
		for _, h := range snap.AvailableHarnesses {
			if h.ConfigDir != "" {
				alt = append(alt, h.Name+" ("+h.ConfigDir+")")
			} else {
				alt = append(alt, h.Name)
			}
		}
		out = append(out, renderKVLines(theme, "Alt Harnesses", strings.Join(alt, ", "), theme.Muted, maxW)...)
	}

	if snap.CredentialError != "" {
		out = append(out, renderKVLines(theme, "Provider", snap.CredentialError, theme.StatusErr, maxW)...)
	} else {
		prov, style := providerCompactSummary(snap, theme)
		out = append(out, renderKVLines(theme, "Provider", prov, style, maxW)...)
	}
	if snap.AutoApprove {
		out = append(out, renderKVLines(theme, "Auto-Approve", "ON (--auto-approve)", theme.StatusWarn, maxW)...)
	} else {
		out = append(out, renderKVLines(theme, "Auto-Approve", "standard confirmation", theme.Muted, maxW)...)
	}
	if snap.InsideSandbox {
		out = append(out, renderKVLines(theme, "Environment", "inside aide sandbox", theme.StatusInfo, maxW)...)
	}
	for _, gl := range ui.GatewaySummary(snap.Profile, snap.GatewayChoices) {
		out = append(out, tui.RenderWrappedPrefix(theme.Text, "  ", gl, maxW)...)
	}
	return out
}

func statusSelectionSummary(snap *status.Snapshot) string {
	var parts []string
	for _, p := range []struct{ what, source string }{
		{"profile", snap.ProfileSource},
		{"agent", snap.HarnessSource},
		{"credentials", snap.CredentialSource},
	} {
		if p.source != "" {
			parts = append(parts, p.what+" from "+p.source)
		}
	}
	return strings.Join(parts, ", ")
}

func renderProjectSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	out = append(out, renderKVLines(theme, "Directory", snap.CWD, theme.Text, maxW)...)
	if snap.ProjectRoot != "" && snap.ProjectRoot != snap.CWD {
		out = append(out, renderKVLines(theme, "Project Root", snap.ProjectRoot, theme.Text, maxW)...)
	}
	for _, l := range snap.ProjectLayerStatuses {
		style := theme.StatusOK
		stateText := l.State
		if l.State != "trusted" {
			style = theme.StatusErr
			stateText += ", not applied"
		}
		val := fmt.Sprintf("%s (%s) %s", l.Path, l.Layer, stateText)
		if l.Target != "" {
			val += " → " + l.Target
		}
		out = append(out, renderKVLines(theme, "Project File", val, style, maxW)...)
	}
	if len(snap.ProjectLayerStatuses) == 0 {
		for _, tf := range snap.ProjectLayers {
			stateText := tf.Status
			if stateText != "trusted" {
				stateText += ", not applied"
			}
			val := fmt.Sprintf("%s (%s)", tf.Path, stateText)
			out = append(out, renderKVLines(theme, "Project File", val, theme.StatusWarn, maxW)...)
		}
	}
	if len(snap.InheritedGrants) > 0 {
		out = append(out, tui.RenderWrappedPrefix(theme.Muted, "  ", "Inherited from main checkout:", maxW)...)
		for _, g := range snap.InheritedGrants {
			val := fmt.Sprintf("%s: %s ← %s", g.Kind, g.Value, g.Source)
			out = append(out, renderKVLines(theme, "Inherited", val, theme.StatusInfo, maxW)...)
		}
	}
	return out
}

func renderIsolationSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	if snap.SandboxDisabled {
		out = append(out, renderKVLines(theme, "Sandbox", "disabled (sandbox: false)", theme.StatusWarn, maxW)...)
		return out
	}
	if snap.SandboxResolveErr != "" {
		out = append(out, renderKVLines(theme, "Sandbox Error", snap.SandboxResolveErr, theme.StatusErr, maxW)...)
		return out
	}
	out = append(out, renderKVLines(theme, "Tier", isolationTierDisplay(snap.IsolationTier), theme.Text, maxW)...)
	if snap.NetworkMode != "" {
		net := display.NetworkDisplayName(snap.NetworkMode)
		if len(snap.AllowPorts) > 0 {
			net += " (ports " + joinPorts(snap.AllowPorts) + ")"
		}
		style := theme.Text
		if snap.NetworkMode == "unrestricted" {
			style = theme.StatusWarn
		}
		out = append(out, renderKVLines(theme, "Network", net, style, maxW)...)
	}
	for _, g := range snap.ActiveGuards {
		var details []string
		if len(g.Protected) > 0 {
			details = append(details, "protects "+strings.Join(g.Protected, ", "))
		}
		if len(g.Readable) > 0 {
			details = append(details, "read "+strings.Join(g.Readable, ", "))
		}
		if len(g.Allowed) > 0 {
			details = append(details, "allow "+strings.Join(g.Allowed, ", "))
		}
		line := g.Name
		if len(details) > 0 {
			line += " — " + strings.Join(details, "; ")
		}
		out = append(out, tui.RenderWrappedPrefix(theme.StatusOK, "  ✓ ", line, maxW)...)
		for _, ov := range g.Overrides {
			out = append(out, tui.RenderWrappedPrefix(theme.Muted, "      redirect ", ov.EnvVar+" → "+ov.Value, maxW)...)
		}
	}
	for _, g := range snap.SkippedGuards {
		out = append(out, tui.RenderWrappedPrefix(theme.Muted, "  ○ ", g.Name+" (skipped: "+g.Reason+")", maxW)...)
	}
	if len(snap.OptInGuardsOff) > 0 {
		out = append(out, renderKVLines(theme, "Opt-in Off", strings.Join(snap.OptInGuardsOff, ", "), theme.Muted, maxW)...)
	}
	if len(snap.ExtraWritable) > 0 {
		out = append(out, renderKVLines(theme, "Extra RW", strings.Join(snap.ExtraWritable, ", "), theme.StatusWarn, maxW)...)
	}
	if len(snap.ExtraReadable) > 0 {
		out = append(out, renderKVLines(theme, "Extra RO", strings.Join(snap.ExtraReadable, ", "), theme.Text, maxW)...)
	}
	if len(snap.ExtraDenied) > 0 {
		out = append(out, renderKVLines(theme, "Extra Denied", strings.Join(snap.ExtraDenied, ", "), theme.StatusErr, maxW)...)
	}
	if len(snap.NeverAllowPaths) > 0 {
		out = append(out, renderKVLines(theme, "Never Allow", strings.Join(snap.NeverAllowPaths, ", "), theme.StatusErr, maxW)...)
	}
	for _, h := range snap.GuardHints {
		out = append(out, tui.RenderWrappedPrefix(theme.StatusInfo, "  i ", h, maxW)...)
	}
	return out
}

func renderToolsSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	for _, c := range snap.Capabilities {
		lbl := c.Name
		if len(c.Variants) > 0 {
			lbl += " [" + strings.Join(c.Variants, " + ") + "]"
		}
		if c.ProvenanceTag != "" {
			lbl += " (" + c.ProvenanceTag + ")"
		}
		if c.Source != "" && c.Source != "context config" {
			lbl += " ← " + c.Source
		}
		if c.FreshGrant {
			lbl += " [fresh grant]"
		}
		out = append(out, tui.RenderWrappedPrefix(theme.StatusOK, "  ✓ ", lbl, maxW)...)
		if len(c.WritablePaths) > 0 {
			out = append(out, tui.RenderWrappedPrefix(theme.Muted, "      rw: ", strings.Join(c.WritablePaths, ", "), maxW)...)
		}
		if len(c.ReadablePaths) > 0 {
			out = append(out, tui.RenderWrappedPrefix(theme.Muted, "      ro: ", strings.Join(c.ReadablePaths, ", "), maxW)...)
		}
		if len(c.EnvVars) > 0 {
			out = append(out, tui.RenderWrappedPrefix(theme.Muted, "      env: ", strings.Join(c.EnvVars, ", "), maxW)...)
		}
	}
	for _, d := range snap.DisabledCaps {
		out = append(out, tui.RenderWrappedPrefix(theme.Muted, "  ○ ", d.Name+" (disabled via "+d.Source+")", maxW)...)
	}
	for _, s := range snap.SuggestedCaps {
		line := s.Name + " (detected"
		if s.DetectionHint != "" {
			line += ": " + s.DetectionHint
		}
		line += " — aide --with " + s.Name + ")"
		out = append(out, tui.RenderWrappedPrefix(theme.StatusInfo, "  + ", line, maxW)...)
	}
	for _, w := range snap.CompositionWarnings {
		out = append(out, tui.RenderWrappedPrefix(theme.StatusWarn, "  ⚠ ", w, maxW)...)
	}
	if snap.ProvisionDrift != provision.DriftNone && snap.ProvisionDriftMsg != "" {
		out = append(out, tui.RenderWrappedPrefix(theme.StatusWarn, "  ⚠ ", snap.ProvisionDriftMsg, maxW)...)
	}
	return out
}

func renderEnvSecretsSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	if snap.SecretStore != "" {
		val := snap.SecretStore
		if len(snap.SecretKeys) > 0 {
			val += fmt.Sprintf(" (%d keys: %s)", len(snap.SecretKeys), strings.Join(snap.SecretKeys, ", "))
		} else if snap.SecretKeyCount > 0 {
			val += fmt.Sprintf(" (%d keys)", snap.SecretKeyCount)
		}
		out = append(out, renderKVLines(theme, "Secret Store", val, theme.Text, maxW)...)
	}
	for _, item := range snap.EnvItems {
		if item.Blocked {
			out = append(out, tui.RenderWrappedPrefix(theme.StatusErr, "  ⊘ ", item.Key+" ("+item.Annotation+")", maxW)...)
			continue
		}
		line := item.Key
		if item.Annotation != "" {
			line += " " + item.Annotation
		}
		if item.ResolvedValue != "" {
			line += " (" + item.ResolvedValue + ")"
		}
		style := theme.Text
		if item.CredWarning {
			line += " ⚠ credential"
			style = theme.StatusWarn
		}
		out = append(out, tui.RenderWrappedPrefix(style, "  • ", line, maxW)...)
	}
	for _, cw := range snap.CredentialWarnings {
		out = append(out, tui.RenderWrappedPrefix(theme.StatusWarn, "  ⚠ ", cw, maxW)...)
	}
	return out
}

func renderSessionsSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	if len(snap.LiveSessions) == 0 {
		return []string{theme.Muted.Render("  (no active sessions)")}
	}
	var out []string
	for _, ls := range snap.LiveSessions {
		prefix := "  • "
		style := theme.Text
		if ls.Current {
			prefix = "  * "
			style = theme.StatusInfo
		}
		var meta []string
		if ls.Profile != "" {
			meta = append(meta, ls.Profile)
		}
		if ls.Harness != "" {
			meta = append(meta, ls.Harness)
		}
		if ls.PID > 0 {
			meta = append(meta, fmt.Sprintf("pid %d", ls.PID))
		}
		if ls.Generation > 0 {
			meta = append(meta, fmt.Sprintf("gen %d", ls.Generation))
		}
		if ls.StartTime > 0 {
			meta = append(meta, sessionctl.TimeFromStartTimestamp(ls.StartTime).Local().Format("15:04"))
		}
		line := ls.AideSessionID
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, " · ") + ")"
		}
		if ls.CWD != "" {
			line += " — " + ls.CWD
		}
		out = append(out, tui.RenderWrappedPrefix(style, prefix, line, maxW)...)
	}
	return out
}

func renderRecentCrashSection(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	d := snap.RecentDiagnose
	if d == nil {
		return []string{theme.Muted.Render("  (none in last 24h)")}
	}
	var out []string
	if !d.Timestamp.IsZero() {
		out = append(out, renderKVLines(theme, "Recorded", d.Timestamp.Local().Format("2006-01-02 15:04"), theme.Text, maxW)...)
	}
	out = append(out, renderKVLines(theme, "Class", d.Classification, theme.StatusWarn, maxW)...)
	out = append(out, renderKVLines(theme, "Summary", d.Summary, theme.Text, maxW)...)
	out = append(out, renderKVLines(theme, "Report", d.Path, theme.Muted, maxW)...)
	if d.Excerpt != "" {
		for _, el := range strings.Split(d.Excerpt, "\n") {
			out = append(out, tui.RenderWrappedPrefix(theme.Muted, "    ", el, maxW)...)
		}
	}
	return out
}

func liveSessionsSearchText(sessions []status.LiveSessionInfo) string {
	var parts []string
	for _, s := range sessions {
		parts = append(parts, s.AideSessionID, s.Profile, s.Harness, s.CWD)
	}
	return strings.Join(parts, " ")
}

func diagnoseSearchText(d *status.DiagnoseSummary) string {
	if d == nil {
		return ""
	}
	return strings.Join([]string{d.Classification, d.Summary, d.Path, d.Excerpt}, " ")
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
