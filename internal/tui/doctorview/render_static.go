// Package doctorview provides reusable BubbleTea and static terminal views
// for aide's diagnostic doctor.Report.
package doctorview

import (
	"fmt"
	"io"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
)

var severityMarks = map[doctor.Severity]string{
	doctor.SeverityError:   "✗",
	doctor.SeverityWarning: "⚠",
	doctor.SeverityTip:     "·",
}

// RenderStatic writes a full TUI-styled diagnostic report to w, keeping
// human-readable counts, directory context, section headings, findings, and
// fix commands/steps compatible with CLI expectations.
func RenderStatic(w io.Writer, rep doctor.Report, recent *status.DiagnoseSummary, theme tui.Theme, width int) error {
	theme = tui.ResolveViewTheme(theme)
	maxW := tui.ResolveRenderWidth(width)

	title := "Doctor"
	if rep.Directory != nil && rep.Directory.CWD != "" {
		title += " › " + rep.Directory.CWD
	}

	var lines []string
	lines = append(lines, tui.RenderHeading(theme, title, maxW)...)

	countsText := fmt.Sprintf("%s, %s, %s",
		tui.Plural(rep.Counts.Errors, "error"),
		tui.Plural(rep.Counts.Warnings, "warning"),
		tui.Plural(rep.Counts.Tips, "tip"),
	)
	countsStyle := theme.StatusOK
	if rep.Counts.Errors > 0 {
		countsStyle = theme.StatusErr
	} else if rep.Counts.Warnings > 0 {
		countsStyle = theme.StatusWarn
	}
	lines = append(lines, countsStyle.Render(countsText))

	if rep.InsideSandbox {
		lines = append(lines, tui.RenderWrappedPrefix(
			theme.StatusWarn,
			"⚠ ",
			"Run inside an aide sandbox: fixes are not applied here; run aide doctor in a separate terminal.",
			maxW,
		)...)
	}

	if d := rep.Directory; d != nil {
		lines = append(lines, "")
		lines = append(lines, tui.RenderSubheading(theme, "Directory", maxW)...)
		addRow := func(label, value string) {
			if strings.TrimSpace(value) == "" {
				return
			}
			prefix := fmt.Sprintf("  %-9s ", label)
			cont := strings.Repeat(" ", len(prefix))
			wrapped := tui.WrapPathOrText(value, max(maxW-len(prefix), 8), max(maxW-len(prefix), 8))
			for i, wl := range wrapped {
				if i == 0 {
					lines = append(lines, theme.Muted.Render(prefix)+theme.Text.Render(wl))
				} else {
					lines = append(lines, cont+theme.Text.Render(wl))
				}
			}
		}
		addRow("Profile", d.Profile+tui.Paren(d.MatchReason))
		addRow("Agent", d.Agent)
		addRow("Secrets", d.SecretStore)
		var caps []string
		for _, c := range d.Capabilities {
			caps = append(caps, c.Name+tui.Paren(strings.Join(c.Variants, ", ")))
		}
		addRow("Caps", strings.Join(caps, ", "))
		addRow("Sandbox", tui.Plural(len(d.Guards), "guard")+", network "+d.Network)
		for _, p := range d.ProjectConfig {
			addRow("Project", fmt.Sprintf("%s (%s) %s", p.Path, p.Layer, p.State))
		}
		addRow("Detected", strings.Join(d.Detected, ", "))
	}

	if recent != nil {
		lines = append(lines, "")
		lines = append(lines, renderRecentDiagnoseLines(theme, recent, "Recent Crash", "  Report: ", false, maxW)...)
	}

	section := ""
	for _, f := range rep.Findings {
		name := "Other profiles"
		if rep.IsHere(f) {
			name = "This directory"
		}
		if name != section {
			section = name
			lines = append(lines, "")
			lines = append(lines, tui.RenderSubheading(theme, name, maxW)...)
		}
		mark := severityMarks[f.Severity]
		if mark == "" {
			mark = "·"
		}
		msgStyle := severityStyle(theme, f.Severity)
		msg := f.Message
		if f.WidensAccess {
			msg += " [WIDENS ACCESS]"
		}
		if f.ScopeTag != "" {
			msg += " [" + f.ScopeTag + "]"
		}
		lines = append(lines, tui.RenderWrappedPrefix(msgStyle, "  "+mark+" ", msg, maxW)...)
		if f.EditorFile != "" {
			loc := f.EditorFile
			if f.EditorLine > 0 {
				loc = fmt.Sprintf("%s:%d", loc, f.EditorLine)
			}
			lines = append(lines, tui.RenderWrappedPrefix(theme.StatusInfo, "      edit: ", loc, maxW)...)
		}
		if len(f.Fix.Argv) > 0 {
			lines = append(lines, tui.RenderWrappedPrefix(theme.KeyBadge, "      fix: ", doctor.ShellJoin(f.Fix.Argv), maxW)...)
		}
		for _, se := range f.Fix.SideEffects {
			lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "      also: ", se, maxW)...)
		}
		for _, s := range f.Fix.Steps {
			lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "      → ", s, maxW)...)
		}
	}

	if len(rep.FixResults) > 0 {
		lines = append(lines, "")
		lines = append(lines, tui.RenderSubheading(theme, "Fixes", maxW)...)
		for _, fr := range rep.FixResults {
			style := theme.StatusOK
			if fr.Status == "failed" {
				style = theme.StatusErr
			}
			lines = append(lines, tui.RenderWrappedPrefix(style, "  ", fmt.Sprintf("%s %s: %s%s", fr.ID, fr.Subject, fr.Status, tui.Paren(fr.Reason)), maxW)...)
		}
	}

	out := strings.Join(lines, "\n") + "\n"
	_, err := io.WriteString(w, tui.StripANSIIfNoColor(theme, out))
	return err
}

func renderRecentDiagnoseLines(theme tui.Theme, d *status.DiagnoseSummary, heading, pathLabel string, showExcerptHeading bool, maxW int) []string {
	if d == nil {
		return nil
	}
	lines := append([]string(nil), tui.RenderSubheading(theme, heading, maxW)...)
	if !d.Timestamp.IsZero() {
		lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "  Recorded: ", d.Timestamp.Local().Format("2006-01-02 15:04"), maxW)...)
	}
	if d.Classification != "" {
		lines = append(lines, tui.RenderWrappedPrefix(theme.StatusWarn, "  Class: ", d.Classification, maxW)...)
	}
	if d.Summary != "" {
		lines = append(lines, tui.RenderWrappedPrefix(theme.Text, "  Summary: ", d.Summary, maxW)...)
	}
	if d.Path != "" {
		lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, pathLabel, d.Path, maxW)...)
	}
	if d.Excerpt != "" {
		if showExcerptHeading {
			lines = append(lines, theme.Muted.Render("  Excerpt:"))
		}
		for _, el := range strings.Split(d.Excerpt, "\n") {
			lines = append(lines, tui.RenderWrappedPrefix(theme.Muted, "    ", el, maxW)...)
		}
	}
	return lines
}

func severityStyle(theme tui.Theme, sev doctor.Severity) lipgloss.Style {
	switch sev {
	case doctor.SeverityError:
		return theme.StatusErr
	case doctor.SeverityWarning:
		return theme.StatusWarn
	default:
		return theme.StatusInfo
	}
}
