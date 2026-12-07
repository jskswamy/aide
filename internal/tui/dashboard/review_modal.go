package dashboard

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

type reviewModalMode int

const (
	reviewModeNone reviewModalMode = iota
	reviewModeSave
	reviewModeExitDirty
	reviewModeReloadDirty
	reviewModeConflict
	reviewModeOnboardGuard
)

type reviewAfterAction int

const (
	reviewAfterStay reviewAfterAction = iota
	reviewAfterExit
	reviewAfterReload
)

type reviewAction int

const (
	reviewActionNone reviewAction = iota
	reviewActionClose
	reviewActionCommit
	reviewActionForceCommit
	reviewActionDiscard
	reviewActionReloadDiscard
	reviewActionConfirmOnboard
)

// reviewModal renders the floating Review & Save, Exit-on-Dirty, Reload-on-Dirty,
// External-Edit Conflict, and Onboarding pre-apply dirty guard overlays.
type reviewModal struct {
	mode           reviewModalMode
	after          reviewAfterAction
	confirmDiscard bool
	theme          tui.Theme
	diffView       tui.DiffView
	diffEntries    []DiffEntry
	valErrs        []ValidationError
	stageDirty     bool
	conflictReason string
	conflictFiles  []string
	commitErr      string
	width          int
	height         int
}

func newReviewModal(theme tui.Theme) reviewModal {
	dv := tui.NewDiffView(theme, nil)
	dv.Wrap = true
	return reviewModal{
		theme:    theme,
		diffView: dv,
	}
}

func (m reviewModal) Active() bool {
	return m.mode != reviewModeNone
}

func (m reviewModal) afterAction() reviewAfterAction {
	return m.after
}

func (m *reviewModal) Close() {
	m.mode = reviewModeNone
	m.after = reviewAfterStay
	m.confirmDiscard = false
	m.diffEntries = nil
	m.valErrs = nil
	m.stageDirty = false
	m.conflictReason = ""
	m.conflictFiles = nil
	m.commitErr = ""
}

func (m *reviewModal) SetError(msg string) {
	m.commitErr = msg
}

func (m *reviewModal) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 8)
	m.resizeDiffView()
}

func (m *reviewModal) Open(mode reviewModalMode, stage *configStage, deps StageValidateDeps, w, h int) {
	m.mode = mode
	switch mode {
	case reviewModeExitDirty:
		m.after = reviewAfterExit
	case reviewModeReloadDirty:
		m.after = reviewAfterReload
	default:
		m.after = reviewAfterStay
	}
	m.confirmDiscard = false
	m.conflictReason = ""
	m.conflictFiles = nil
	m.commitErr = ""
	m.width = max(w, 16)
	m.height = max(h, 8)

	if stage != nil {
		m.stageDirty = stage.Dirty()
		m.diffEntries = stage.Diff()
		m.valErrs = stage.Validate(deps)
	} else {
		m.stageDirty = false
		m.diffEntries = nil
		m.valErrs = nil
	}

	m.diffView.Wrap = true
	m.diffView.SetLines(buildReviewDiffLines(m.diffEntries, m.valErrs))
	m.resizeDiffView()
}

func (m *reviewModal) OpenConflict(reason string, changedFiles []string, after reviewAfterAction, w, h int) {
	m.mode = reviewModeConflict
	m.after = after
	m.confirmDiscard = false
	m.conflictReason = reason
	m.conflictFiles = append([]string(nil), changedFiles...)
	m.commitErr = ""
	m.width = max(w, 16)
	m.height = max(h, 8)

	lines := make([]tui.DiffLine, 0, len(changedFiles)+1)
	if reason != "" {
		lines = append(lines, tui.DiffLine{
			Kind:  tui.DiffWarning,
			Label: reason,
		})
	}
	for _, f := range changedFiles {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffWarning,
			Section: "changed",
			Label:   f,
		})
	}
	m.diffView.Wrap = true
	m.diffView.SetLines(lines)
	m.resizeDiffView()
}

func (m *reviewModal) OpenOnboardGuard(stage *configStage, w, h int) {
	m.mode = reviewModeOnboardGuard
	m.after = reviewAfterStay
	m.confirmDiscard = false
	m.conflictReason = ""
	m.conflictFiles = nil
	m.commitErr = ""
	m.width = max(w, 16)
	m.height = max(h, 8)

	if stage != nil {
		m.stageDirty = stage.Dirty()
		m.diffEntries = stage.Diff()
	} else {
		m.stageDirty = false
		m.diffEntries = nil
	}
	m.valErrs = nil
	m.diffView.Wrap = true
	m.diffView.SetLines(buildReviewDiffLines(m.diffEntries, nil))
	m.resizeDiffView()
}

func buildReviewDiffLines(entries []DiffEntry, valErrs []ValidationError) []tui.DiffLine {
	lines := make([]tui.DiffLine, 0, len(valErrs)+len(entries))
	for _, ve := range valErrs {
		lines = append(lines, tui.DiffLine{
			Kind:    tui.DiffRemoved,
			Section: "ERROR",
			Label:   ve.Error(),
		})
	}
	for _, de := range entries {
		kind := tui.DiffModified
		switch {
		case de.Severity == SeverityWarning:
			kind = tui.DiffWarning
		case strings.HasPrefix(de.Summary, "Add "):
			kind = tui.DiffAdded
		case strings.HasPrefix(de.Summary, "Delete ") || strings.HasPrefix(de.Summary, "Remove "):
			kind = tui.DiffRemoved
		}
		lines = append(lines, tui.DiffLine{
			Kind:    kind,
			Section: de.Entity,
			Label:   de.Summary,
			Detail:  strings.Join(de.Files, ", "),
		})
	}
	return lines
}

func (m *reviewModal) resizeDiffView() {
	_, _, innerW, innerH, _, _ := modalFrameDims(m.width, m.height)
	footerLines := renderKeyHintsWrapped(m.theme, m.footerText(), innerW)
	overhead := 1 + len(footerLines) // title + footer
	if m.hasBanner() {
		overhead++
	}
	diffH := max(innerH-overhead, 1)
	m.diffView.SetSize(max(innerW, 1), diffH)
}

func (m reviewModal) hasBanner() bool {
	return m.confirmDiscard || m.commitErr != "" || len(m.valErrs) > 0 || m.mode == reviewModeOnboardGuard || m.mode == reviewModeConflict
}

// Update handles keyboard and mouse events while the Review modal is active.
// Mouse clicks are swallowed to block click-through; wheel events scroll DiffView.
func (m reviewModal) Update(msg tea.Msg) (reviewModal, reviewAction, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if _, isWheel := mm.(tea.MouseWheelMsg); isWheel {
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(mm)
			return m, reviewActionNone, cmd
		}
		return m, reviewActionNone, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, reviewActionNone, nil
	}

	ks := km.String()

	if m.confirmDiscard {
		switch strings.ToLower(ks) {
		case "y":
			m.confirmDiscard = false
			return m, reviewActionDiscard, nil
		case "n", "esc":
			m.confirmDiscard = false
			return m, reviewActionNone, nil
		}
		return m, reviewActionNone, nil
	}

	// Scroll keys work in all review modal modes.
	switch ks {
	case "j":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		return m, reviewActionNone, cmd
	case "k":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		return m, reviewActionNone, cmd
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(km)
		return m, reviewActionNone, cmd
	}

	switch m.mode {
	case reviewModeConflict:
		switch strings.ToLower(ks) {
		case "r":
			return m, reviewActionReloadDiscard, nil
		case "f":
			return m, reviewActionForceCommit, nil
		case "esc":
			return m, reviewActionClose, nil
		}
		return m, reviewActionNone, nil

	case reviewModeOnboardGuard:
		switch strings.ToLower(ks) {
		case "d", "y", "enter":
			return m, reviewActionConfirmOnboard, nil
		case "esc", "n":
			return m, reviewActionClose, nil
		}
		return m, reviewActionNone, nil

	case reviewModeSave, reviewModeExitDirty, reviewModeReloadDirty:
		switch ks {
		case "esc":
			return m, reviewActionClose, nil
		case "enter":
			if len(m.valErrs) > 0 {
				return m, reviewActionNone, nil
			}
			if !m.stageDirty && len(m.diffEntries) == 0 {
				return m, reviewActionClose, nil
			}
			return m, reviewActionCommit, nil
		case "X":
			if m.stageDirty || len(m.diffEntries) > 0 || m.mode != reviewModeSave {
				m.confirmDiscard = true
			}
			return m, reviewActionNone, nil
		}
	case reviewModeNone:
	}

	return m, reviewActionNone, nil
}

// View renders the modal box sized responsively to fit within termW x termH.
func (m reviewModal) View(termW, termH int) string {
	boxW, boxH, innerW, innerH, useBorder, padX := modalFrameDims(termW, termH)

	title := m.titleText()
	banner := m.bannerLine(innerW)
	footer := m.footerText()
	footerLines := renderKeyHintsWrapped(m.theme, footer, innerW)

	overhead := 1 + len(footerLines) // title + footer
	if banner != "" {
		overhead++
	}
	diffH := max(innerH-overhead, 1)

	dv := m.diffView
	dv.Wrap = true
	dv.SetSize(max(innerW, 1), diffH)
	finalFooter := tui.AttachScrollBadge(m.theme, footerLines, dv.ScrollIndicator(), innerW)
	if len(finalFooter) > len(footerLines) && diffH > 1 {
		diffH = max(innerH-1-len(finalFooter)-btoi(banner != ""), 1)
		dv.SetSize(max(innerW, 1), diffH)
		finalFooter = tui.AttachScrollBadge(m.theme, footerLines, dv.ScrollIndicator(), innerW)
	}

	var lines []string
	lines = append(lines, m.theme.Title.Render(tui.Truncate(title, innerW)))
	if banner != "" {
		lines = append(lines, banner)
	}
	lines = append(lines, clampLines(dv.View(), innerW, diffH))
	lines = append(lines, finalFooter...)

	content := clampLines(strings.Join(lines, "\n"), innerW, innerH)
	return renderModalBox(content, boxW, boxH, useBorder, padX, m.theme)
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (m reviewModal) titleText() string {
	switch m.mode {
	case reviewModeExitDirty:
		return "Unsaved Changes — Exit"
	case reviewModeReloadDirty:
		return "Unsaved Changes — Reload"
	case reviewModeConflict:
		return "External Edit Conflict"
	case reviewModeOnboardGuard:
		return "Onboarding Overwrites Config"
	default:
		return "Review & Save"
	}
}

func (m reviewModal) bannerLine(innerW int) string {
	switch {
	case m.confirmDiscard:
		msg := "Discard all staged changes? [y/N]"
		switch m.mode {
		case reviewModeExitDirty:
			msg = "Discard all & exit? [y/N]"
		case reviewModeReloadDirty:
			msg = "Discard & reload? [y/N]"
		case reviewModeNone, reviewModeSave, reviewModeConflict, reviewModeOnboardGuard:
		}
		return m.theme.StatusWarn.Render(tui.Truncate("! "+msg, innerW))
	case m.commitErr != "":
		return m.theme.StatusErr.Render(tui.Truncate("! "+tui.SanitizeText(m.commitErr), innerW))
	case len(m.valErrs) > 0:
		return m.theme.StatusErr.Render(tui.Truncate(fmt.Sprintf("! %d validation error(s) — save disabled", len(m.valErrs)), innerW))
	case m.mode == reviewModeConflict:
		return m.theme.StatusWarn.Render(tui.Truncate("! Disk changed since load", innerW))
	case m.mode == reviewModeOnboardGuard:
		return m.theme.StatusWarn.Render(tui.Truncate("! Onboarding will discard staged edits", innerW))
	default:
		return ""
	}
}

func (m reviewModal) footerText() string {
	if m.confirmDiscard {
		return "y:discard  n/Esc:cancel"
	}
	switch m.mode {
	case reviewModeConflict:
		return "[R] Reload from disk (discards draft)  [F] Force Overwrite  [Esc] Cancel"
	case reviewModeOnboardGuard:
		return "[D/Enter] Discard staged edits & apply onboarding  [Esc] Cancel"
	case reviewModeExitDirty:
		if len(m.valErrs) > 0 {
			return "X:Discard All & Exit  Esc:Keep Editing  j/k:scroll"
		}
		return "Enter:Save & Exit  X:Discard All & Exit  Esc:Keep Editing"
	case reviewModeReloadDirty:
		if len(m.valErrs) > 0 {
			return "X:Discard & Reload  Esc:Cancel  j/k:scroll"
		}
		return "Enter:Save & Reload  X:Discard & Reload  Esc:Cancel"
	default:
		hasChanges := m.stageDirty || len(m.diffEntries) > 0
		if len(m.valErrs) > 0 {
			if !hasChanges {
				return "Esc:Keep Editing  j/k:scroll"
			}
			return "X:Discard All  Esc:Keep Editing  j/k:scroll"
		}
		if !hasChanges {
			return "Enter:Close  Esc:Keep Editing  j/k:scroll"
		}
		return "Enter:Save  X:Discard All  Esc:Keep Editing  j/k:scroll"
	}
}

func modalFrameDims(termW, termH int) (boxW, boxH, innerW, innerH int, useBorder bool, padX int) {
	termW = max(termW, 1)
	termH = max(termH, 1)

	switch {
	case termW >= 28 && termH >= 10:
		boxW = min(termW-4, 76)
		boxH = min(termH-2, 20)
		useBorder = true
		padX = 1
		innerW = max(boxW-4, 1)
		innerH = max(boxH-2, 1)
	case termW >= 12 && termH >= 6:
		boxW = termW
		boxH = termH
		useBorder = true
		padX = 0
		innerW = max(boxW-2, 1)
		innerH = max(boxH-2, 1)
	default:
		boxW = termW
		boxH = termH
		useBorder = false
		padX = 0
		innerW = termW
		innerH = termH
	}
	return boxW, boxH, innerW, innerH, useBorder, padX
}

func renderModalBox(content string, boxW, boxH int, useBorder bool, padX int, theme tui.Theme) string {
	var rendered string
	if useBorder {
		style := theme.ModalBox.Padding(0, padX).Width(boxW)
		rendered = style.Render(content)
	} else {
		rendered = content
	}
	return clampModalViewport(rendered, boxW, boxH)
}

func dimBackground(base string, theme tui.Theme) string {
	if theme.NoColor {
		return base
	}
	lines := strings.Split(base, "\n")
	for i, l := range lines {
		lines[i] = theme.Backdrop.Render(l)
	}
	return strings.Join(lines, "\n")
}

// renderFloatingModal composites modal centered over an already zone.Scan'd
// base dashboard string using lipgloss.Compositor and lipgloss.NewLayer.
func renderFloatingModal(base, modal string, termW, termH int, theme tui.Theme) string {
	termW = max(termW, 1)
	termH = max(termH, 1)

	bg := dimBackground(base, theme)
	modalLines := strings.Split(modal, "\n")
	modalH := len(modalLines)
	modalW := 0
	for _, l := range modalLines {
		if w := lipgloss.Width(l); w > modalW {
			modalW = w
		}
	}

	x := max((termW-modalW)/2, 0)
	y := max((termH-modalH)/2, 0)

	comp := lipgloss.NewCompositor(
		lipgloss.NewLayer(bg).X(0).Y(0).Z(0),
		lipgloss.NewLayer(modal).X(x).Y(y).Z(1),
	)
	return clampModalViewport(comp.Render(), termW, termH)
}

func clampModalViewport(s string, maxW, maxH int) string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > maxH {
		raw = raw[:maxH]
	}
	for i := range raw {
		if lipgloss.Width(raw[i]) > maxW {
			raw[i] = tui.Truncate(raw[i], maxW)
		}
	}
	return strings.Join(raw, "\n")
}
