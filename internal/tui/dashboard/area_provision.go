package dashboard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

var provZoneSeq uint64

type provFocusPane int

const (
	provPaneSync provFocusPane = iota
	provPaneDoctor
)

type provConfirmKind int

const (
	provConfirmNone provConfirmKind = iota
	provConfirmApplySync
	provConfirmSingleFix
	provConfirmAllFixes
)

// ProvisionModel implements Area 4 (Provisioning & Doctor).
type ProvisionModel struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	focus        provFocusPane
	loaded       bool
	syncLoading  bool
	docLoading   bool
	forceSecrets bool

	profileSel tui.Selector
	snap       ProvisionSnapshot
	diffView   tui.DiffView

	report      doctor.Report
	findingList tui.FilterList
	fixQueue    []doctor.Finding
	fixResults  []doctor.FixResult

	confirmKind    provConfirmKind
	confirmIdx     int
	resolvedPrefix string
	errMsg         string
	infoMsg        string

	zonePrefix string
	width      int
	height     int
}

// NewProvisionModel constructs Area 4's BubbleTea sub-model.
func NewProvisionModel(state *dashboardState, deps Deps, theme tui.Theme) ProvisionModel {
	tui.EnsureZoneManager()
	if deps.LoadProvisionPlan == nil {
		deps.LoadProvisionPlan = defaultLoadProvisionPlan
	}
	if deps.ApplyProvision == nil {
		deps.ApplyProvision = defaultApplyProvision
	}
	if deps.LoadDoctor == nil {
		deps.LoadDoctor = defaultLoadDoctor
	}
	if deps.RunDoctorFix == nil {
		deps.RunDoctorFix = defaultRunDoctorFix
	}

	m := ProvisionModel{
		state:       state,
		deps:        deps,
		theme:       theme,
		profileSel:  tui.NewSelector(theme, "Profile", nil),
		diffView:    tui.NewDiffView(theme, nil),
		findingList: tui.NewFilterList(theme, nil),
		zonePrefix:  fmt.Sprintf("prov-%d-", atomic.AddUint64(&provZoneSeq, 1)),
		width:       76,
		height:      18,
	}
	m.findingList.EmptyText = "(no doctor findings)"
	m.SyncFromState()
	return m
}

// Init kicks off initial plan and doctor loads.
func (m ProvisionModel) Init() tea.Cmd {
	return tea.Batch(m.loadPlanCmd(), m.loadDoctorCmd())
}

// EnsureLoaded triggers async plan/doctor loads if not yet loaded.
func (m *ProvisionModel) EnsureLoaded() tea.Cmd {
	if m.loaded || m.syncLoading || m.docLoading {
		return nil
	}
	return m.Init()
}

// SyncFromState updates the profile selector and resolved prefix from state.cfg.
func (m *ProvisionModel) SyncFromState() {
	m.resolvedPrefix = config.DefaultPrefixKey
	if m.state.cfg == nil {
		m.profileSel.SetOptions(nil)
		return
	}
	if rc, err := aidectx.Resolve(m.state.cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd)); err == nil && rc != nil {
		m.resolvedPrefix = nonEmpty(rc.Preferences.Prefix, config.DefaultPrefixKey)
	} else {
		pref := config.ResolvePreferences(m.state.cfg.Preferences, nil)
		m.resolvedPrefix = nonEmpty(pref.Prefix, config.DefaultPrefixKey)
	}
	names := slices.Sorted(maps.Keys(m.state.cfg.Contexts))
	opts := make([]tui.SelectorOption, 0, len(names))
	for _, name := range names {
		opts = append(opts, tui.SelectorOption{
			Value: name,
			Label: name,
			Hint:  m.state.cfg.Contexts[name].Agent,
		})
	}
	m.profileSel.SetOptions(opts)
	if m.profileSel.Selected().Value == "" {
		if m.state.profileHint != "" {
			m.profileSel.SelectValue(m.state.profileHint)
		} else if m.state.cfg.DefaultContext != "" {
			m.profileSel.SelectValue(m.state.cfg.DefaultContext)
		}
	}
}

// SetSize updates child diff/list dimensions.
func (m *ProvisionModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	bodyH := max(m.height-12, 3)
	if m.width >= 74 {
		leftOuterW := max((m.width-1)/2, 24)
		rightOuterW := max(m.width-leftOuterW-1, 24)
		m.diffView.SetSize(max(leftOuterW-4, 20), bodyH)
		m.findingList.SetSize(max(rightOuterW-4, 20), bodyH)
	} else {
		m.diffView.SetSize(m.width, bodyH)
		m.findingList.SetSize(m.width, bodyH)
	}
}

// IsCapturingInput reports whether a filter or confirmation prompt is active.
func (m ProvisionModel) IsCapturingInput() bool {
	return m.confirmKind != provConfirmNone || m.findingList.IsFiltering()
}

// HandleEsc clears confirmation or filter overlay without quitting.
func (m *ProvisionModel) HandleEsc() bool {
	if m.confirmKind != provConfirmNone {
		m.confirmKind = provConfirmNone
		m.fixQueue = nil
		return true
	}
	if m.findingList.IsFiltering() || m.findingList.FilterValue() != "" {
		m.findingList.ClearFilter()
		return true
	}
	return false
}

// Update handles async plan/apply/doctor events and user commands.
func (m ProvisionModel) Update(msg tea.Msg) (ProvisionModel, tea.Cmd) {
	switch msg := msg.(type) {
	case provisionLoadedMsg:
		m.loaded = true
		m.syncLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.snap = ProvisionSnapshot{}
			m.diffView.SetLines(nil)
			return m, nil
		}
		m.snap = msg.snap
		m.diffView.SetLines(msg.snap.DiffLines)
		return m, nil

	case provisionAppliedMsg:
		m.syncLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Sync applied: %d performed, %d skipped", msg.res.Performed, msg.res.Skipped)
		return m, m.loadPlanCmd()

	case doctorLoadedMsg:
		m.loaded = true
		m.docLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.report = msg.report
		m.syncFindingsList()
		return m, nil

	case doctorFixDoneMsg:
		m.docLoading = false
		if msg.confirmKind == provConfirmAllFixes && msg.idx > 0 {
			m.fixResults = append(m.fixResults, msg.results...)
		} else {
			m.fixResults = msg.results
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.confirmKind = provConfirmNone
			m.fixQueue = nil
			m.confirmIdx = 0
			return m, nil
		}
		m.errMsg = ""
		m.report = msg.report
		m.syncFindingsList()
		if msg.confirmKind == provConfirmAllFixes {
			if rerr := fixRefusalError(m.report); rerr != nil {
				m.errMsg = rerr.Error()
				m.confirmKind = provConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				return m, nil
			}
			for nextIdx := msg.idx + 1; nextIdx < len(msg.queue); nextIdx++ {
				if findingStillApplicable(m.report.Findings, msg.queue[nextIdx]) {
					m.fixQueue = msg.queue
					m.confirmIdx = nextIdx
					m.confirmKind = provConfirmAllFixes
					return m, nil
				}
			}
			m.confirmKind = provConfirmNone
			m.fixQueue = nil
			m.confirmIdx = 0
			m.infoMsg = fmt.Sprintf("Doctor fix-all complete (%d fix(es) run)", len(m.fixResults))
		}
		return m, nil
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		if m.confirmKind != provConfirmNone {
			return m, nil
		}
		if idx, clicked := clickedSectionPill(m.zonePrefix, 2, mm); clicked {
			m.focus = provFocusPane(idx)
			return m, nil
		}
		mc, isLeftClick := mm.(tea.MouseClickMsg)
		isLeftClick = isLeftClick && mc.Button == tea.MouseLeft
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			if zone.Get(m.zonePrefix + "sync").InBounds(mm) {
				if isLeftClick {
					m.focus = provPaneSync
				}
				var cmd tea.Cmd
				m.diffView, cmd = m.diffView.Update(mm)
				return m, cmd
			}
			if zone.Get(m.zonePrefix + "doc").InBounds(mm) {
				if isLeftClick {
					m.focus = provPaneDoctor
				}
				var cmd tea.Cmd
				m.findingList, _, cmd = m.findingList.Update(mm)
				return m, cmd
			}
		}
		if m.focus == provPaneDoctor {
			var cmd tea.Cmd
			m.findingList, _, cmd = m.findingList.Update(mm)
			return m, cmd
		}
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(mm)
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.findingList.IsFiltering() {
			var cmd tea.Cmd
			m.findingList, _, cmd = m.findingList.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if m.confirmKind != provConfirmNone {
		return m.updateConfirm(km)
	}

	if !m.findingList.IsFiltering() {
		ks := km.String()
		if m.focus == provPaneSync && (ks == "left" || ks == "right") {
			var changed bool
			m.profileSel, changed = m.profileSel.Update(km)
			if changed {
				return m, m.loadPlanCmd()
			}
			return m, nil
		}
		if m.focus == provPaneDoctor && (ks == "left" || ks == "right") {
			m.focus = provPaneSync
			return m, nil
		}
		switch ks {
		case "[", "]":
			m.focus = (m.focus + 1) % 2
			return m, nil
		case "h", "l":
			if m.focus == provPaneDoctor {
				m.focus = provPaneSync
				return m, nil
			}
		case "s":
			m.focus = provPaneSync
			return m, nil
		case "d":
			m.focus = provPaneDoctor
			return m, nil
		case "p":
			return m, m.loadPlanCmd()
		case "f":
			m.forceSecrets = !m.forceSecrets
			return m, m.loadPlanCmd()
		case "a":
			if len(m.snap.Plan.Ops) == 0 || !m.snap.Plan.HasMutations() {
				m.infoMsg = "No mutating sync operations to apply"
				return m, nil
			}
			if m.snap.RequiresTTY {
				m.errMsg = fmt.Sprintf("agent %q plugin install requires TTY; run 'aide sync' from shell", m.snap.AgentName)
				return m, nil
			}
			m.confirmKind = provConfirmApplySync
			return m, nil
		case "r":
			return m, m.loadDoctorCmd()
		case "x":
			return m.promptSingleFix()
		case "X":
			return m.promptAllFixes()
		}
	}

	if m.focus == provPaneDoctor {
		var cmd tea.Cmd
		m.findingList, _, cmd = m.findingList.Update(km)
		return m, cmd
	}
	var cmd tea.Cmd
	m.diffView, cmd = m.diffView.Update(km)
	return m, cmd
}

func (m ProvisionModel) promptSingleFix() (ProvisionModel, tea.Cmd) {
	if err := fixRefusalError(m.report); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	f, ok := m.selectedFinding()
	if !ok {
		return m, nil
	}
	if len(f.Fix.Argv) == 0 {
		m.errMsg = "selected finding has manual steps only (no automated fix command)"
		return m, nil
	}
	m.errMsg = ""
	m.fixResults = nil
	m.fixQueue = []doctor.Finding{f}
	m.confirmIdx = 0
	m.confirmKind = provConfirmSingleFix
	return m, nil
}

func (m ProvisionModel) promptAllFixes() (ProvisionModel, tea.Cmd) {
	if err := fixRefusalError(m.report); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	var queue []doctor.Finding
	for _, f := range m.report.Findings {
		if len(f.Fix.Argv) > 0 {
			queue = append(queue, f)
		}
	}
	if len(queue) == 0 {
		m.infoMsg = "No findings have automated fix commands"
		return m, nil
	}
	m.errMsg = ""
	m.fixResults = nil
	m.fixQueue = queue
	m.confirmIdx = 0
	m.confirmKind = provConfirmAllFixes
	return m, nil
}

func (m ProvisionModel) updateConfirm(km tea.KeyPressMsg) (ProvisionModel, tea.Cmd) {
	switch ks := km.String(); ks {
	case "esc":
		m.confirmKind = provConfirmNone
		m.fixQueue = nil
		m.confirmIdx = 0
		return m, nil
	case "up", "down", "pgup", "pgdown":
		if m.confirmKind == provConfirmApplySync {
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(km)
			return m, cmd
		}
	default:
		ans := strings.ToLower(ks)
		if m.confirmKind == provConfirmApplySync && (ans == "j" || ans == "k") {
			code := tea.KeyDown
			if ans == "k" {
				code = tea.KeyUp
			}
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: code})
			return m, cmd
		}
		switch m.confirmKind {
		case provConfirmApplySync:
			if len([]rune(ks)) != 1 {
				return m, nil
			}
			m.confirmKind = provConfirmNone
			if ans == "y" {
				m.syncLoading = true
				snap := m.snap
				applyFn := m.deps.ApplyProvision
				return m, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					res, err := applyFn(ctx, snap)
					return provisionAppliedMsg{res: res, err: err}
				}
			}
			m.infoMsg = "Sync apply cancelled"
			return m, nil

		case provConfirmSingleFix, provConfirmAllFixes:
			if ans == "y" {
				f := m.fixQueue[m.confirmIdx]
				kind := m.confirmKind
				queue := slices.Clone(m.fixQueue)
				idx := m.confirmIdx
				m.confirmKind = provConfirmNone
				m.docLoading = true
				runFix := m.deps.RunDoctorFix
				loadDoc := m.deps.LoadDoctor
				cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
				return m, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					out, code, err := runFix(ctx, f.Fix.Argv)
					fr := doctor.FixResult{
						ID:       f.ID,
						Subject:  f.Subject,
						Output:   out,
						ExitCode: code,
						Status:   "ran",
					}
					if err != nil || code != 0 {
						fr.Status = "failed"
						if err != nil {
							fr.Reason = err.Error()
						}
					}
					rep, rerr := loadDoc(ctx, cwd, cfgDir, home)
					if rerr != nil {
						return doctorFixDoneMsg{
							results:     []doctor.FixResult{fr},
							report:      rep,
							confirmKind: kind,
							queue:       queue,
							idx:         idx,
							err:         rerr,
						}
					}
					return doctorFixDoneMsg{
						results:     []doctor.FixResult{fr},
						report:      rep,
						confirmKind: kind,
						queue:       queue,
						idx:         idx,
					}
				}
			}
			if ans == "n" {
				if m.confirmKind == provConfirmAllFixes && m.confirmIdx+1 < len(m.fixQueue) {
					m.confirmIdx++
					return m, nil
				}
				m.confirmKind = provConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				m.infoMsg = "Doctor fix skipped"
				return m, nil
			}
		case provConfirmNone:
		}
	}
	return m, nil
}

func (m *ProvisionModel) loadPlanCmd() tea.Cmd {
	m.syncLoading = true
	fn := m.deps.LoadProvisionPlan
	cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
	profile := m.profileSel.Selected().Value
	if profile == "" && m.state.cfg != nil {
		profile = m.state.cfg.DefaultContext
	}
	force := m.forceSecrets
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		snap, err := fn(ctx, cwd, cfgDir, home, profile, force)
		return provisionLoadedMsg{snap: snap, err: err}
	}
}

func (m *ProvisionModel) loadDoctorCmd() tea.Cmd {
	m.docLoading = true
	fn := m.deps.LoadDoctor
	cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rep, err := fn(ctx, cwd, cfgDir, home)
		return doctorLoadedMsg{report: rep, err: err}
	}
}

func (m *ProvisionModel) syncFindingsList() {
	items := make([]tui.ListItem, 0, len(m.report.Findings))
	for i, f := range m.report.Findings {
		badge := string(f.Severity)
		if len(f.Fix.Argv) > 0 {
			badge += ",fix"
		}
		items = append(items, tui.ListItem{
			ID:          fmt.Sprintf("%d", i),
			Title:       f.Message,
			Description: f.ID,
			Badge:       badge,
		})
	}
	m.findingList.SetItems(items)
}

func (m ProvisionModel) selectedFinding() (doctor.Finding, bool) {
	it, ok := m.findingList.SelectedItem()
	if !ok {
		return doctor.Finding{}, false
	}
	for i, f := range m.report.Findings {
		if fmt.Sprintf("%d", i) == it.ID {
			return f, true
		}
	}
	return doctor.Finding{}, false
}

func findingStillApplicable(findings []doctor.Finding, target doctor.Finding) bool {
	for _, f := range findings {
		if f.ID == target.ID && f.Subject == target.Subject && f.Profile == target.Profile && slices.Equal(f.Fix.Argv, target.Fix.Argv) {
			return true
		}
	}
	return false
}

func fixRefusalError(r doctor.Report) error {
	return doctor.FixRefusal(r)
}

// View renders Provisioning Sync and Doctor panes.
func (m ProvisionModel) View(width, height int) string {
	maxW := max(width, 16)
	maxH := m.height
	if height > 0 {
		maxH = height
	}
	if maxH <= 0 {
		maxH = 6
	}
	var lines []string

	lines = append(lines, formatSectionHeader(m.theme, "Provisioning & Doctor", maxW))
	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	if m.confirmKind != provConfirmNone {
		return strings.Join(append(lines, m.renderConfirm(maxW)...), "\n")
	}

	lines = append(lines, renderSectionPills(m.theme, m.zonePrefix, []string{"Sync", "Doctor"}, int(m.focus), "(s/d or [/]:focus)", maxW))

	bottomLines := m.renderFullWidthFindingAndKeybindings(maxW)
	availH := maxH - countRenderedLines(lines)
	if maxW >= 74 {
		leftOuterW := max((maxW-1)/2, 24)
		rightOuterW := max(maxW-leftOuterW-1, 24)
		leftInnerW := max(leftOuterW-4, 16)
		rightInnerW := max(rightOuterW-4, 16)
		syncPane := m.renderSyncPane(leftInnerW, false)
		docPane := m.renderDoctorPane(rightInnerW, false)
		paneH := max(availH-2-len(bottomLines)-2, 1)
		if availH >= 3 && paneH+2 > availH {
			paneH = availH - 2
		}
		docTitle := fmt.Sprintf("Doctor (%d err / %d warn / %d tip)", m.report.Counts.Errors, m.report.Counts.Warnings, m.report.Counts.Tips)
		leftBox := tui.RenderTitledBox(m.theme, "Provisioning Sync", clampLines(syncPane, leftInnerW, paneH), leftOuterW, paneH, m.focus == provPaneSync)
		rightBox := tui.RenderTitledBox(m.theme, docTitle, clampLines(docPane, rightInnerW, paneH), rightOuterW, paneH, m.focus == provPaneDoctor)
		if zone.DefaultManager != nil && m.zonePrefix != "" && paneH+2 <= availH {
			leftBox = zone.Mark(m.zonePrefix+"sync", leftBox)
			rightBox = zone.Mark(m.zonePrefix+"doc", rightBox)
		}
		lines = append(lines, lipgloss.JoinHorizontal(
			lipgloss.Top,
			leftBox,
			" ",
			rightBox,
		))
	} else if availH > 0 {
		if m.focus == provPaneSync {
			syncPane := clampBody(m.renderSyncPane(maxW, true), maxW, availH)
			if zone.DefaultManager != nil && m.zonePrefix != "" {
				syncPane = zone.Mark(m.zonePrefix+"sync", syncPane)
			}
			lines = append(lines, syncPane)
		} else {
			docPane := clampBody(m.renderDoctorPane(maxW, true), maxW, availH)
			if zone.DefaultManager != nil && m.zonePrefix != "" {
				docPane = zone.Mark(m.zonePrefix+"doc", docPane)
			}
			lines = append(lines, docPane)
		}
	}

	lines = append(lines, tui.RenderDivider(m.theme, maxW))
	lines = append(lines, bottomLines...)
	lines = append(lines, tui.RenderKeyHints(m.theme, "s:sync  d:doctor  p:plan  a:apply  r:recheck  x:fix  X:fix-all", maxW))
	return strings.Join(lines, "\n")
}

func (m ProvisionModel) renderFullWidthFindingAndKeybindings(maxW int) []string {
	var out []string
	gutter := ""
	contentW := maxW
	if !m.theme.NoColor {
		gutter = m.theme.StatusInfo.Render("▎ ")
		contentW = max(maxW-2, 16)
	}
	if f, ok := m.selectedFinding(); ok {
		detail := f.Message
		if f.Subject != "" && !strings.Contains(f.Message, f.Subject) {
			detail += " [" + f.Subject + "]"
		}
		for i, w := range tui.WrapText("Finding: "+detail, contentW) {
			if !m.theme.NoColor && i == 0 && strings.HasPrefix(w, "Finding: ") {
				out = append(out, tui.Truncate(gutter+m.theme.Title.Render("Finding: ")+m.theme.Text.Render(strings.TrimPrefix(w, "Finding: ")), maxW))
			} else {
				out = append(out, tui.Truncate(gutter+m.theme.Text.Render(w), maxW))
			}
		}
		if len(f.Fix.Argv) > 0 {
			fixLine := "Auto-Fix Available (press x): " + strings.Join(f.Fix.Argv, " ")
			for _, w := range tui.WrapText(fixLine, contentW) {
				out = append(out, tui.Truncate(gutter+m.theme.StatusInfo.Render(w), maxW))
			}
		} else if len(f.Fix.Steps) > 0 {
			for _, w := range tui.WrapText("Step: "+strings.Join(f.Fix.Steps, "; "), contentW) {
				out = append(out, tui.Truncate(gutter+m.theme.Muted.Render(w), maxW))
			}
		}
	}
	prefix := nonEmpty(m.resolvedPrefix, config.DefaultPrefixKey)
	kbLine := "Session Prefix: " + prefix + " (c:caps s:sandbox g:gateway d:diag r:reload u:config)"
	for i, w := range tui.WrapText(kbLine, contentW) {
		if !m.theme.NoColor && i == 0 && strings.HasPrefix(w, "Session Prefix: ") {
			out = append(out, tui.Truncate(gutter+m.theme.Title.Render("Session Prefix: ")+m.theme.Muted.Render(strings.TrimPrefix(w, "Session Prefix: ")), maxW))
		} else {
			out = append(out, tui.Truncate(gutter+m.theme.Muted.Render(w), maxW))
		}
	}
	return out
}

func (m ProvisionModel) renderConfirm(maxW int) []string {
	var out []string
	switch m.confirmKind {
	case provConfirmApplySync:
		out = append(out, tui.Banner{
			Level:   tui.BannerAction,
			Prefix:  "?",
			Message: fmt.Sprintf("Apply sync plan for profile %q (%d ops)?", m.snap.ProfileName, len(m.snap.Plan.Ops)),
			Hint:    "y:confirm  n/Esc:cancel",
		}.Render(m.theme, maxW))
		out = append(out, tui.RenderDivider(m.theme, maxW))
		out = append(out, m.diffView.View())
	case provConfirmSingleFix, provConfirmAllFixes:
		if m.confirmIdx >= 0 && m.confirmIdx < len(m.fixQueue) {
			f := m.fixQueue[m.confirmIdx]
			out = append(out, m.theme.Title.Render(tui.Truncate("Confirm Doctor Fix: "+f.Message, maxW)))
			out = append(out, tui.RenderDivider(m.theme, maxW))
			out = append(out, m.theme.Text.Render(tui.Truncate("  Command: "+doctor.ShellJoin(f.Fix.Argv), maxW)))
			for _, se := range f.Fix.SideEffects {
				out = append(out, m.theme.Muted.Render(tui.Truncate("  Also: "+se, maxW)))
			}
			if f.WidensAccess {
				out = append(out, tui.Banner{
					Level:   tui.BannerWarn,
					Prefix:  "!",
					Message: "This fix widens what the sandboxed agent can access.",
				}.Render(m.theme, maxW))
			}
			out = append(out, m.theme.KeyBadge.Render(tui.Truncate("Apply fix? [y/n] (Esc cancels)", maxW)))
		}
	case provConfirmNone:
	}
	return out
}

func (m ProvisionModel) renderSyncPane(maxW int, includeHeader bool) string {
	var lines []string
	if includeHeader {
		lines = append(lines, m.theme.Title.Render(tui.Truncate("Provisioning Sync", maxW)))
	}
	lines = append(lines, m.profileSel.View(maxW))
	if m.syncLoading {
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  computing sync plan...", maxW)))
	} else {
		lines = append(lines, m.diffView.View())
	}
	return strings.Join(lines, "\n")
}

func (m ProvisionModel) renderDoctorPane(maxW int, includeHeader bool) string {
	var lines []string
	if includeHeader {
		summary := fmt.Sprintf("Doctor: %d err / %d warn / %d tip", m.report.Counts.Errors, m.report.Counts.Warnings, m.report.Counts.Tips)
		lines = append(lines, m.theme.Title.Render(tui.Truncate(summary, maxW)))
	}
	if m.docLoading {
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  running doctor checks...", maxW)))
		return strings.Join(lines, "\n")
	}
	lines = append(lines, m.findingList.View())
	for _, fr := range m.fixResults {
		label := fr.ID
		if fr.Subject != "" {
			label += " (" + fr.Subject + ")"
		}
		lines = append(lines, m.theme.Muted.Render(tui.Truncate(fmt.Sprintf("Last fix %s: %s", label, fr.Status), maxW)))
	}
	return strings.Join(lines, "\n")
}

func defaultLoadProvisionPlan(_ context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool) (ProvisionSnapshot, error) {
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		return ProvisionSnapshot{}, err
	}
	if profile == "" {
		if rc, rerr := aidectx.Resolve(cfg, cwd, aidectx.GitRemotes(cwd)); rerr == nil && rc != nil {
			profile = rc.Name
		} else {
			profile = cfg.DefaultContext
		}
	}
	ctxCfg, ok := cfg.Contexts[profile]
	if !ok {
		return ProvisionSnapshot{}, fmt.Errorf("profile %q not found", profile)
	}
	prov, ok := provision.ProvisionerFor(ctxCfg.Agent)
	if !ok {
		return ProvisionSnapshot{}, fmt.Errorf("no provisioner registered for agent %q", ctxCfg.Agent)
	}
	envMap := make(map[string]string, len(ctxCfg.Env))
	for k, v := range ctxCfg.Env {
		if strings.Contains(v, "{{") {
			continue
		}
		envMap[k] = homepath.Expand(v, homeDir)
	}
	harnessName := cfg.HarnessOf(ctxCfg.Agent)
	pCtx, err := provision.ResolveContext(profile, harnessName, ctxCfg, homeDir, aidectx.ProjectRoot(cwd), envMap)
	if err != nil {
		return ProvisionSnapshot{}, err
	}
	agentDir := provision.ResolveAgentDir(prov, pCtx)
	desired, err := provision.ResolveDesired(cfg, profile, agentDir, homeDir)
	if err != nil {
		return ProvisionSnapshot{}, err
	}

	statePath := provision.DefaultStatePath(homeDir)
	st, err := provision.LoadState(statePath)
	if err != nil {
		return ProvisionSnapshot{}, err
	}
	var managedCtx provision.ContextState
	if cs := st.Contexts[profile]; cs != nil {
		managedCtx = *cs
	}

	installed, _ := provision.ReadInstalled(prov, pCtx, desired, managedCtx, false)

	cfgPath := filepath.Join(configDir, "config.yaml")
	if err := provision.ResolveMCPSecretsForSync(cfgPath, cwd, profile, ctxCfg, &desired, installed, managedCtx, forceSecrets); err != nil {
		return ProvisionSnapshot{}, err
	}

	plan := provision.ComputeSyncPlan(pCtx, agentDir, desired, installed, managedCtx)
	diffLines := buildPlanDiffLines(plan)

	return ProvisionSnapshot{
		ProfileName:  profile,
		AgentName:    ctxCfg.Agent,
		AgentDir:     agentDir,
		RequiresTTY:  prov.RequiresTTY(),
		ForceSecrets: forceSecrets,
		ConfigPath:   cfgPath,
		ContextCfg:   ctxCfg,
		StatePath:    statePath,
		ManagedState: st,
		Provisioner:  prov,
		ProvContext:  pCtx,
		Desired:      desired,
		Plan:         plan,
		DiffLines:    diffLines,
	}, nil
}

func buildPlanDiffLines(plan provision.Plan) []tui.DiffLine {
	lines := make([]tui.DiffLine, 0, len(plan.Ops))
	for _, op := range plan.Ops {
		var kind tui.DiffKind
		switch op.OpKind {
		case provision.OpInstall:
			kind = tui.DiffAdded
		case provision.OpUpdate:
			kind = tui.DiffModified
		case provision.OpUninstall:
			kind = tui.DiffRemoved
		case provision.OpAdopt, provision.OpIgnore:
			kind = tui.DiffUnchanged
		}
		lines = append(lines, tui.DiffLine{
			Kind:    kind,
			Section: op.Kind.String(),
			Label:   op.Name,
			Detail:  op.OpKind.String(),
		})
	}
	return lines
}

func defaultApplyProvision(_ context.Context, snap ProvisionSnapshot) (provision.ApplyResult, error) {
	if snap.Provisioner == nil {
		return provision.ApplyResult{}, errors.New("no provisioner in snapshot")
	}
	res, err := provision.Apply(snap.Provisioner, snap.Plan, provision.ApplyOptions{})
	if err != nil {
		return res, err
	}
	return res, provision.UpdateStateAfterSync(
		snap.StatePath,
		snap.ConfigPath,
		snap.ProfileName,
		snap.AgentDir,
		snap.ContextCfg,
		snap.ManagedState,
		snap.Desired,
		snap.Plan,
	)
}

func defaultLoadDoctor(_ context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
	return doctor.EvaluateBasicReport("", cwd, configDir, homeDir, exec.LookPath)
}

func defaultRunDoctorFix(ctx context.Context, argv []string) (string, int, error) {
	return doctor.RunFixCommand(ctx, argv)
}
