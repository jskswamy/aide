// Package doctorview provides reusable BubbleTea and static terminal views
// for aide's diagnostic doctor.Report.
package doctorview

import (
	"fmt"
	"io"
	"regexp"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
)

var ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)

func resolveTheme(t tui.Theme) tui.Theme {
	if t.IsZero() {
		return tui.DefaultTheme()
	}
	return t
}

func resolveWidth(w int) int {
	if w <= 0 {
		return 80
	}
	return max(w, 20)
}

func stripANSIIfNoColor(theme tui.Theme, s string) string {
	if theme.NoColor {
		return ansiEscapeRE.ReplaceAllString(s, "")
	}
	return s
}

var severityMarks = map[doctor.Severity]string{
	doctor.SeverityError:   "✗",
	doctor.SeverityWarning: "⚠",
	doctor.SeverityTip:     "·",
}

// RenderStatic writes a full TUI-styled diagnostic report to w, keeping
// human-readable counts, directory context, section headings, findings, and
// fix commands/steps compatible with CLI expectations.
func RenderStatic(w io.Writer, rep doctor.Report, recent *status.DiagnoseSummary, theme tui.Theme, width int) error {
	theme = resolveTheme(theme)
	maxW := resolveWidth(width)

	title := "Doctor"
	if rep.Directory != nil && rep.Directory.CWD != "" {
		title += " › " + rep.Directory.CWD
	}

	var lines []string
	lines = append(lines, tui.RenderHeading(theme, title, maxW)...)

	countsText := fmt.Sprintf("%s, %s, %s",
		plural(rep.Counts.Errors, "error"),
		plural(rep.Counts.Warnings, "warning"),
		plural(rep.Counts.Tips, "tip"),
	)
	countsStyle := theme.StatusOK
	if rep.Counts.Errors > 0 {
		countsStyle = theme.StatusErr
	} else if rep.Counts.Warnings > 0 {
		countsStyle = theme.StatusWarn
	}
	lines = append(lines, countsStyle.Render(countsText))

	if rep.InsideSandbox {
		lines = append(lines, renderWrappedWithPrefix(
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
		addRow("Profile", d.Profile+paren(d.MatchReason))
		addRow("Agent", d.Agent)
		addRow("Secrets", d.SecretStore)
		var caps []string
		for _, c := range d.Capabilities {
			caps = append(caps, c.Name+paren(strings.Join(c.Variants, ", ")))
		}
		addRow("Caps", strings.Join(caps, ", "))
		addRow("Sandbox", plural(len(d.Guards), "guard")+", network "+d.Network)
		for _, p := range d.ProjectConfig {
			addRow("Project", fmt.Sprintf("%s (%s) %s", p.Path, p.Layer, p.State))
		}
		addRow("Detected", strings.Join(d.Detected, ", "))
	}

	if recent != nil {
		lines = append(lines, "")
		lines = append(lines, tui.RenderSubheading(theme, "Recent Crash", maxW)...)
		if !recent.Timestamp.IsZero() {
			lines = append(lines, renderWrappedWithPrefix(theme.Muted, "  Recorded: ", recent.Timestamp.Local().Format("2006-01-02 15:04"), maxW)...)
		}
		if recent.Classification != "" {
			lines = append(lines, renderWrappedWithPrefix(theme.StatusWarn, "  Class: ", recent.Classification, maxW)...)
		}
		if recent.Summary != "" {
			lines = append(lines, renderWrappedWithPrefix(theme.Text, "  Summary: ", recent.Summary, maxW)...)
		}
		if recent.Path != "" {
			lines = append(lines, renderWrappedWithPrefix(theme.Muted, "  Report: ", recent.Path, maxW)...)
		}
		if recent.Excerpt != "" {
			for _, el := range strings.Split(recent.Excerpt, "\n") {
				lines = append(lines, renderWrappedWithPrefix(theme.Muted, "    ", el, maxW)...)
			}
		}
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
		lines = append(lines, renderWrappedWithPrefix(msgStyle, "  "+mark+" ", msg, maxW)...)
		if f.EditorFile != "" {
			loc := f.EditorFile
			if f.EditorLine > 0 {
				loc = fmt.Sprintf("%s:%d", loc, f.EditorLine)
			}
			lines = append(lines, renderWrappedWithPrefix(theme.StatusInfo, "      edit: ", loc, maxW)...)
		}
		if len(f.Fix.Argv) > 0 {
			lines = append(lines, renderWrappedWithPrefix(theme.KeyBadge, "      fix: ", doctor.ShellJoin(f.Fix.Argv), maxW)...)
		}
		for _, se := range f.Fix.SideEffects {
			lines = append(lines, renderWrappedWithPrefix(theme.Muted, "      also: ", se, maxW)...)
		}
		for _, s := range f.Fix.Steps {
			lines = append(lines, renderWrappedWithPrefix(theme.Muted, "      → ", s, maxW)...)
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
			lines = append(lines, renderWrappedWithPrefix(style, "  ", fmt.Sprintf("%s %s: %s%s", fr.ID, fr.Subject, fr.Status, paren(fr.Reason)), maxW)...)
		}
	}

	out := strings.Join(lines, "\n") + "\n"
	_, err := io.WriteString(w, stripANSIIfNoColor(theme, out))
	return err
}

func renderWrappedWithPrefix(style lipgloss.Style, prefix, text string, maxW int) []string {
	pw := lipgloss.Width(prefix)
	cont := strings.Repeat(" ", pw)
	wrapped := tui.WrapPathOrText(text, max(maxW-pw, 8), max(maxW-pw, 8))
	if len(wrapped) == 0 {
		return nil
	}
	out := make([]string, 0, len(wrapped))
	for i, wl := range wrapped {
		if i == 0 {
			out = append(out, style.Render(prefix+wl))
		} else {
			out = append(out, style.Render(cont+wl))
		}
	}
	return out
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

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}
