package doctorview

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

var doctorViewZoneSeq uint64

// Mode controls standalone vs embedded keybindings and fix routing.
type Mode int

const (
	// ModeStandalone powers interactive `aide doctor`.
	ModeStandalone Mode = iota
	// ModeEmbeddedDashboard embeds doctorview inside `aide config` Health & Sync.
	ModeEmbeddedDashboard
	// ModeEmbeddedModal embeds doctorview inside mid-session modal Tab 5.
	ModeEmbeddedModal
)

// Scope selects which findings are visible in doctorview.
type Scope int

const (
	// ScopeHere shows findings relevant to the current directory/profile.
	ScopeHere Scope = iota
	// ScopeOther shows findings belonging to other profiles.
	ScopeOther
	// ScopeAll shows all findings across all profiles.
	ScopeAll
	scopeCount
)

// Config configures doctorview.New.
type Config struct {
	Mode            Mode
	Theme           tui.Theme
	Report          doctor.Report
	RecentDiagnose  *status.DiagnoseSummary
	ActiveProfile   string
	HideHeader      bool
	CanRunDiskFix   func() error
	RunFix          func(ctx context.Context, f doctor.Finding) (string, int, error)
	Reload          func(ctx context.Context) (doctor.Report, error)
	OnStageModalFix func(f doctor.Finding) (staged bool, cmd tea.Cmd)
	OnOpenRoute     func(f doctor.Finding) tea.Cmd
	OnOpenEditor    func(file string, line int) tea.Cmd
	OnFixApplied    func(results []doctor.FixResult, report doctor.Report, hasReport bool) tea.Cmd
}

// RunConfig configures the standalone alt-screen runner.
type RunConfig struct {
	Config Config
	Input  io.Reader
	Output io.Writer
}

type confirmKind int

const (
	confirmNone confirmKind = iota
	confirmSingleFix
	confirmAllFixes
)

type reloadDoneMsg struct {
	report doctor.Report
	err    error
}

type fixDoneMsg struct {
	results []doctor.FixResult
	report  doctor.Report
	hasRep  bool
	err     error
}

// Model is the BubbleTea model for inspecting and acting on a doctor.Report.
type Model struct {
	cfg           Config
	theme         tui.Theme
	report        doctor.Report
	recent        *status.DiagnoseSummary
	activeProfile string
	scope         Scope

	scoped       []doctor.Finding
	list         tui.FilterList
	zonePrefix   string
	width         int
	height        int
	listScroll    int
	detailScroll  int
	manualScroll  bool
	overlayScroll int

	confirm      confirmKind
	fixQueue     []doctor.Finding
	skippedWiden int
	showDiagnose bool
	loading      bool
	errMsg       string
	infoMsg      string
}

// New constructs a doctorview Model.
func New(cfg Config) Model {
	tui.EnsureZoneManager()
	cfg.Theme = resolveTheme(cfg.Theme)
	fl := tui.NewFilterList(cfg.Theme, nil)
	fl.EmptyText = "(no findings in this scope)"
	fl.HideDescription = true
	fl.AlignBadgesAcrossAll = true

	m := Model{
		cfg:           cfg,
		theme:         cfg.Theme,
		report:        cfg.Report,
		recent:        cfg.RecentDiagnose,
		activeProfile: cfg.ActiveProfile,
		scope:         ScopeHere,
		list:          fl,
		zonePrefix:    fmt.Sprintf("dv-%d-", atomic.AddUint64(&doctorViewZoneSeq, 1)),
		width:         80,
		height:        24,
	}
	m.rebuildList()
	return m
}

// Init satisfies tea.Model initialization.
func (m Model) Init() tea.Cmd {
	return nil
}

// IsDoctorMsg reports whether msg is an internal async message owned by doctorview.
func IsDoctorMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case reloadDoneMsg, fixDoneMsg:
		return true
	default:
		return false
	}
}

func (m Model) minHeight() int {
	if m.cfg.Mode != ModeStandalone {
		return 2
	}
	return 6
}

// SetSize updates the viewport width and height.
func (m *Model) SetSize(w, h int) {
	m.width = max(w, 20)
	m.height = max(h, m.minHeight())
	m.list.SetSize(m.width, max(m.height-6, 2))
	m.syncScroll()
}

// SetLoading sets whether doctor checks are currently loading.
func (m *Model) SetLoading(v bool) {
	m.loading = v
}

// SetReport replaces the active doctor.Report and refreshes the finding list.
func (m *Model) SetReport(r doctor.Report) {
	m.report = r
	m.detailScroll = 0
	m.manualScroll = false
	m.rebuildList()
	m.syncScroll()
}

// SetRecentDiagnose updates the optional recent crash summary banner.
func (m *Model) SetRecentDiagnose(d *status.DiagnoseSummary) {
	m.recent = d
}

// SetActiveProfile updates the active profile used to scope findings.
func (m *Model) SetActiveProfile(profile string) {
	if m.activeProfile == profile {
		return
	}
	m.activeProfile = profile
	m.detailScroll = 0
	m.manualScroll = false
	m.rebuildList()
	m.syncScroll()
}

// Report returns the latest doctor.Report held by the model.
func (m Model) Report() doctor.Report {
	return m.report
}

// Scope returns the active Scope filter.
func (m Model) Scope() Scope {
	return m.scope
}

// ScopedFindings returns a copy of the findings in the current active scope.
func (m Model) ScopedFindings() []doctor.Finding {
	return slices.Clone(m.scoped)
}

// SelectedFinding returns the currently highlighted finding, if any.
func (m Model) SelectedFinding() (doctor.Finding, bool) {
	it, ok := m.list.SelectedItem()
	if !ok {
		return doctor.Finding{}, false
	}
	idx, err := strconv.Atoi(it.ID)
	if err != nil || idx < 0 || idx >= len(m.scoped) {
		return doctor.Finding{}, false
	}
	return m.scoped[idx], true
}

// IsConfirming reports whether a confirmation prompt or crash preview overlay is active.
func (m Model) IsConfirming() bool {
	return m.confirm != confirmNone || m.showDiagnose
}

// IsCapturingInput reports whether filter input, confirmation, or crash preview is active.
func (m Model) IsCapturingInput() bool {
	return m.confirm != confirmNone || m.showDiagnose || m.list.IsFiltering()
}

// HandleEsc dismisses active confirmations, crash preview, or search filters.
func (m *Model) HandleEsc() bool {
	if m.confirm != confirmNone {
		m.confirm = confirmNone
		m.fixQueue = nil
		m.skippedWiden = 0
		m.overlayScroll = 0
		return true
	}
	if m.showDiagnose {
		m.showDiagnose = false
		m.overlayScroll = 0
		return true
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		m.detailScroll = 0
		m.listScroll = 0
		m.manualScroll = false
		m.syncScroll()
		return true
	}
	return false
}

func (m Model) isHere(f doctor.Finding) bool {
	if m.activeProfile != "" && m.report.Directory != nil && m.report.Directory.Profile != m.activeProfile {
		rep := m.report
		dirCopy := *m.report.Directory
		dirCopy.Profile = m.activeProfile
		rep.Directory = &dirCopy
		return rep.IsHere(f)
	}
	return m.report.IsHere(f)
}

func (m Model) scopeCounts() (hereCount, otherCount int) {
	for _, f := range m.report.Findings {
		if m.isHere(f) {
			hereCount++
		} else {
			otherCount++
		}
	}
	return hereCount, otherCount
}

func (m *Model) rebuildList() {
	m.scoped = m.scoped[:0]
	var items []tui.ListItem
	for _, f := range m.report.Findings {
		here := m.isHere(f)
		switch m.scope {
		case ScopeHere:
			if !here {
				continue
			}
		case ScopeOther:
			if here {
				continue
			}
		case ScopeAll, scopeCount:
		}
		idx := len(m.scoped)
		m.scoped = append(m.scoped, f)
		items = append(items, tui.ListItem{
			ID:         strconv.Itoa(idx),
			Title:      f.Message,
			Badge:      findingBadgeText(f),
			SearchText: strings.Join([]string{f.ID, f.Subject, f.Profile, f.EditorFile, doctor.ShellJoin(f.Fix.Argv)}, " "),
		})
	}
	m.list.SetItems(items)
}

func findingBadgeText(f doctor.Finding) string {
	var parts []string
	switch f.Severity {
	case doctor.SeverityError:
		parts = append(parts, "err")
	case doctor.SeverityWarning:
		parts = append(parts, "warn")
	case doctor.SeverityTip:
		parts = append(parts, "tip")
	}
	switch {
	case f.EditorFile != "":
		parts = append(parts, "editor")
	case f.WidensAccess:
		parts = append(parts, "WIDENS")
	case len(f.Fix.Argv) > 0:
		parts = append(parts, "fix")
	}
	if f.ScopeTag != "" {
		parts = append(parts, f.ScopeTag)
	}
	return strings.Join(parts, " · ")
}

func findingBadgeStyle(theme tui.Theme, f doctor.Finding) lipgloss.Style {
	switch {
	case f.Severity == doctor.SeverityError || f.WidensAccess:
		return theme.StatusErr
	case f.Severity == doctor.SeverityWarning:
		return theme.StatusWarn
	case len(f.Fix.Argv) > 0 || f.EditorFile != "":
		return theme.StatusInfo
	default:
		return theme.Muted
	}
}

// Update handles BubbleTea messages.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case reloadDoneMsg:
		m.loading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.SetReport(msg.report)
		return m, nil

	case fixDoneMsg:
		m.loading = false
		if msg.hasRep {
			msg.report.FixResults = append(slices.Clone(m.report.FixResults), msg.results...)
			m.SetReport(msg.report)
		} else {
			m.report.FixResults = append(m.report.FixResults, msg.results...)
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		ran, failed := 0, 0
		for _, r := range msg.results {
			if r.Status == "failed" {
				failed++
			} else {
				ran++
			}
		}
		if failed > 0 {
			m.errMsg = fmt.Sprintf("%d fix(es) ran, %d failed", ran, failed)
		} else {
			m.infoMsg = fmt.Sprintf("Applied %d fix(es)", ran)
		}
		if m.cfg.OnFixApplied != nil {
			return m, m.cfg.OnFixApplied(slices.Clone(msg.results), m.report, msg.hasRep)
		}
		return m, nil
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		return m.handleMouse(mm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			m.manualScroll = false
			m.syncScroll()
			return m, cmd
		}
		return m, nil
	}

	if km.String() == "ctrl+c" && m.cfg.Mode == ModeStandalone {
		return m, tea.Quit
	}

	if m.confirm != confirmNone {
		return m.updateConfirm(km)
	}

	if m.showDiagnose {
		switch km.String() {
		case "esc", "v", "q":
			m.showDiagnose = false
			m.overlayScroll = 0
		case "up", "k":
			m.overlayScroll = max(m.overlayScroll-1, 0)
		case "down", "j":
			m.overlayScroll = m.clampDiagnoseScroll(m.overlayScroll + 1)
		case "pgup", "ctrl+u":
			m.overlayScroll = max(m.overlayScroll-4, 0)
		case "pgdown", "ctrl+d":
			m.overlayScroll = m.clampDiagnoseScroll(m.overlayScroll + 4)
		}
		return m, nil
	}

	if m.list.IsFiltering() {
		prevID := ""
		if sel, ok := m.list.SelectedItem(); ok {
			prevID = sel.ID
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(km)
		if sel, ok := m.list.SelectedItem(); ok && sel.ID != prevID {
			m.detailScroll = 0
		}
		m.manualScroll = false
		m.syncScroll()
		return m, cmd
	}

	switch km.String() {
	case "q", "esc":
		if km.String() == "esc" && m.list.FilterValue() != "" {
			m.list.ClearFilter()
			m.detailScroll = 0
			m.listScroll = 0
			m.manualScroll = false
			m.syncScroll()
			return m, nil
		}
		if m.cfg.Mode == ModeStandalone {
			return m, tea.Quit
		}
		return m, nil

	case "left", "shift+tab":
		m.setScope((m.scope - 1 + scopeCount) % scopeCount)
		return m, nil

	case "right", "tab":
		m.setScope((m.scope + 1) % scopeCount)
		return m, nil

	case "[":
		if m.cfg.Mode == ModeStandalone {
			m.setScope((m.scope - 1 + scopeCount) % scopeCount)
			return m, nil
		}

	case "]":
		if m.cfg.Mode == ModeStandalone {
			m.setScope((m.scope + 1) % scopeCount)
			return m, nil
		}

	case "1":
		if m.cfg.Mode == ModeStandalone {
			m.setScope(ScopeHere)
			return m, nil
		}

	case "2":
		if m.cfg.Mode == ModeStandalone {
			m.setScope(ScopeOther)
			return m, nil
		}

	case "3":
		if m.cfg.Mode == ModeStandalone {
			m.setScope(ScopeAll)
			return m, nil
		}

	case "v":
		if m.recent != nil {
			m.showDiagnose = true
			m.overlayScroll = 0
		}
		return m, nil

	case "r", "R":
		if m.cfg.Reload != nil {
			return m, m.reloadCmd()
		}
		return m, nil

	case "enter":
		return m.handleEnter()

	case "g":
		if m.cfg.Mode == ModeEmbeddedDashboard {
			return m.handleJumpOnly()
		}

	case "f":
		return m.handleSingleFix()

	case "x":
		if m.cfg.Mode == ModeEmbeddedDashboard {
			return m.handleSingleFix()
		}

	case "F":
		return m.handleAllSafeFixes()

	case "pgup", "ctrl+u":
		m.scrollBodyBy(-4)
		return m, nil

	case "pgdown", "ctrl+d":
		m.scrollBodyBy(4)
		return m, nil
	}

	prevID := ""
	if sel, ok := m.list.SelectedItem(); ok {
		prevID = sel.ID
	}
	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	if sel, ok := m.list.SelectedItem(); ok && sel.ID != prevID {
		m.detailScroll = 0
	}
	m.manualScroll = false
	m.syncScroll()
	return m, cmd
}

func (m *Model) setScope(next Scope) {
	if m.scope == next {
		return
	}
	m.scope = next
	m.listScroll = 0
	m.detailScroll = 0
	m.manualScroll = false
	m.rebuildList()
	m.syncScroll()
}

const (
	insideSandboxEditErr = "Inside sandbox: running inside an aide sandbox, fixes and edits are disabled here; run aide doctor outside the sandbox."
	insideSandboxFixErr  = "Inside sandbox: running inside an aide sandbox, fixes are disabled here; run aide doctor outside the sandbox."
)

func (m Model) handleEnter() (Model, tea.Cmd) {
	if m.report.InsideSandbox {
		m.errMsg = insideSandboxEditErr
		return m, nil
	}
	f, ok := m.SelectedFinding()
	if !ok {
		return m, nil
	}
	if f.EditorFile != "" && m.cfg.OnOpenEditor != nil {
		return m, m.cfg.OnOpenEditor(f.EditorFile, f.EditorLine)
	}
	if m.cfg.OnOpenRoute != nil {
		if cmd := m.cfg.OnOpenRoute(f); cmd != nil {
			return m, cmd
		}
	}
	if len(f.Fix.Argv) > 0 {
		return m.promptSingleFix(f)
	}
	return m, nil
}

func (m Model) handleJumpOnly() (Model, tea.Cmd) {
	if m.report.InsideSandbox {
		m.errMsg = insideSandboxEditErr
		return m, nil
	}
	f, ok := m.SelectedFinding()
	if !ok {
		return m, nil
	}
	if f.EditorFile != "" && m.cfg.OnOpenEditor != nil {
		return m, m.cfg.OnOpenEditor(f.EditorFile, f.EditorLine)
	}
	if m.cfg.OnOpenRoute != nil {
		if cmd := m.cfg.OnOpenRoute(f); cmd != nil {
			return m, cmd
		}
	}
	return m, nil
}

func (m Model) handleSingleFix() (Model, tea.Cmd) {
	if m.report.InsideSandbox {
		m.errMsg = insideSandboxFixErr
		return m, nil
	}
	f, ok := m.SelectedFinding()
	if !ok {
		return m, nil
	}
	if m.cfg.Mode == ModeEmbeddedModal && m.cfg.OnStageModalFix != nil {
		staged, cmd := m.cfg.OnStageModalFix(f)
		if staged {
			m.errMsg = ""
			m.infoMsg = "Staged fix for " + nonEmpty(f.Subject, f.ID)
			return m, cmd
		}
		if cmd != nil {
			return m, cmd
		}
	}
	return m.promptSingleFix(f)
}

func (m Model) promptSingleFix(f doctor.Finding) (Model, tea.Cmd) {
	if m.cfg.CanRunDiskFix != nil {
		if err := m.cfg.CanRunDiskFix(); err != nil {
			m.errMsg = err.Error()
			return m, nil
		}
	}
	if err := doctor.FixRefusal(m.report); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	if len(f.Fix.Argv) == 0 {
		m.errMsg = "selected check has manual steps only"
		return m, nil
	}
	if m.cfg.RunFix == nil {
		m.errMsg = "auto-fix runner unavailable"
		return m, nil
	}
	m.errMsg = ""
	m.infoMsg = ""
	m.fixQueue = []doctor.Finding{f}
	m.skippedWiden = 0
	m.overlayScroll = 0
	m.confirm = confirmSingleFix
	return m, nil
}

func (m Model) handleAllSafeFixes() (Model, tea.Cmd) {
	if m.report.InsideSandbox {
		m.errMsg = insideSandboxFixErr
		return m, nil
	}
	if m.cfg.CanRunDiskFix != nil {
		if err := m.cfg.CanRunDiskFix(); err != nil {
			m.errMsg = err.Error()
			return m, nil
		}
	}
	if err := doctor.FixRefusal(m.report); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	if m.cfg.RunFix == nil {
		m.errMsg = "auto-fix runner unavailable"
		return m, nil
	}

	var queue []doctor.Finding
	skipped := 0
	for _, f := range m.scoped {
		if len(f.Fix.Argv) == 0 {
			continue
		}
		if f.WidensAccess {
			skipped++
			continue
		}
		queue = append(queue, f)
	}
	if len(queue) == 0 {
		if skipped > 0 {
			m.infoMsg = fmt.Sprintf("No safe auto-fixes (%d access-widening fix(es) skipped; use f to review individually)", skipped)
		} else {
			m.infoMsg = "No findings in this scope have safe automated fixes"
		}
		return m, nil
	}
	m.errMsg = ""
	m.infoMsg = ""
	m.fixQueue = queue
	m.skippedWiden = skipped
	m.overlayScroll = 0
	m.confirm = confirmAllFixes
	return m, nil
}

func (m Model) updateConfirm(km tea.KeyPressMsg) (Model, tea.Cmd) {
	switch strings.ToLower(km.String()) {
	case "esc", "n":
		m.confirm = confirmNone
		m.fixQueue = nil
		m.skippedWiden = 0
		m.overlayScroll = 0
		m.infoMsg = "Fix cancelled"
		return m, nil
	case "y":
		queue := slices.Clone(m.fixQueue)
		m.confirm = confirmNone
		m.fixQueue = nil
		m.skippedWiden = 0
		m.overlayScroll = 0
		m.loading = true
		return m, m.runFixesCmd(queue)
	case "up", "k":
		m.overlayScroll = max(m.overlayScroll-1, 0)
	case "down", "j":
		m.overlayScroll = m.clampConfirmScroll(m.overlayScroll + 1)
	case "pgup", "ctrl+u":
		m.overlayScroll = max(m.overlayScroll-4, 0)
	case "pgdown", "ctrl+d":
		m.overlayScroll = m.clampConfirmScroll(m.overlayScroll + 4)
	}
	return m, nil
}

func (m Model) reloadCmd() tea.Cmd {
	reloadFn := m.cfg.Reload
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		rep, err := reloadFn(ctx)
		return reloadDoneMsg{report: rep, err: err}
	}
}

func (m Model) runFixesCmd(queue []doctor.Finding) tea.Cmd {
	runFix := m.cfg.RunFix
	reloadFn := m.cfg.Reload
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		results := make([]doctor.FixResult, 0, len(queue))
		for _, f := range queue {
			out, code, err := runFix(ctx, f)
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
			results = append(results, fr)
		}
		if reloadFn != nil {
			rep, err := reloadFn(ctx)
			return fixDoneMsg{results: results, report: rep, hasRep: err == nil, err: err}
		}
		return fixDoneMsg{results: results}
	}
}

func (m Model) handleMouse(mm tea.MouseMsg) (Model, tea.Cmd) {
	if m.confirm != confirmNone || m.showDiagnose {
		return m, nil
	}
	if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(scopeCount), mm); clicked {
		m.setScope(Scope(idx))
		return m, nil
	}
	switch mw := mm.(type) {
	case tea.MouseWheelMsg:
		switch mw.Button {
		case tea.MouseWheelUp:
			m.scrollBodyBy(-2)
		case tea.MouseWheelDown:
			m.scrollBodyBy(2)
		default:
		}
		return m, nil
	case tea.MouseClickMsg:
		if mw.Button == tea.MouseLeft && zone.DefaultManager != nil && m.zonePrefix != "" {
			items := m.list.FilteredItems()
			for i := range items {
				if zone.Get(m.zonePrefix + "item-" + strconv.Itoa(i)).InBounds(mm) {
					prev := m.list.Cursor()
					m.list.SetCursor(i)
					if i != prev {
						m.detailScroll = 0
					}
					m.manualScroll = false
					m.syncScroll()
					return m, nil
				}
			}
		}
	}
	return m, nil
}

func (m Model) baseTopLines(maxW int) []string {
	var top []string
	if !m.cfg.HideHeader {
		top = append(top, m.renderHeaderLines(maxW)...)
	}
	if m.report.InsideSandbox {
		msg := "Inside sandbox (read-only): fixes and edits are disabled here."
		if maxW < 64 {
			msg = "Inside sandbox (read-only)"
		}
		top = append(top, m.theme.StatusWarn.Render(tui.Truncate("! "+msg, maxW)))
	}
	if m.recent != nil {
		cls := nonEmpty(m.recent.Classification, "crash")
		banner := fmt.Sprintf("Recent %s: %s (v:preview)", cls, nonEmpty(m.recent.Summary, m.recent.Path))
		top = append(top, m.theme.StatusWarn.Render(tui.Truncate("! "+banner, maxW)))
	}
	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		if b != "" {
			top = append(top, strings.Split(b, "\n")...)
		}
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		if b != "" {
			top = append(top, strings.Split(b, "\n")...)
		}
	}
	return top
}

func (m Model) layoutDims(width, height int) (maxW, maxH int, top, footerLines []string, availH int) {
	maxW = max(width, 20)
	maxH = max(height, m.minHeight())
	top = append(m.baseTopLines(maxW), m.renderScopePills(maxW))
	footerLines = wrapHintsForWidth(m.theme, m.footerHints(maxW), maxW)
	availH = max(maxH-len(top)-len(footerLines), 2)
	return maxW, maxH, top, footerLines, availH
}

func (m *Model) syncScroll() {
	maxW, _, _, _, availH := m.layoutDims(m.width, m.height)
	switch {
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		_, off, _, _ := sliceBlocksForCursor(m.renderListBlocks(leftW), m.listScroll, availH, true)
		m.listScroll = off
	case maxW >= 64:
		detailH := min(max(availH/2, 4), 6)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		listH := max(availH-detailH-1, 2)
		_, off, _, _ := sliceBlocksForCursor(m.renderListBlocks(maxW), m.listScroll, listH, true)
		m.listScroll = off
	default:
		allBlocks := m.compactBlocks(maxW)
		_, off, _, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, !m.manualScroll)
		m.listScroll = off
	}
}

func (m *Model) scrollBodyBy(delta int) {
	maxW, _, _, _, availH := m.layoutDims(m.width, m.height)
	switch {
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		rightW := max(maxW-leftW-3, 1)
		total := len(m.renderDetailLines(rightW))
		m.detailScroll = min(max(m.detailScroll+delta, 0), max(total-availH, 0))
	case maxW >= 64:
		detailH := min(max(availH/2, 4), 6)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		total := len(m.renderDetailLines(maxW))
		m.detailScroll = min(max(m.detailScroll+delta, 0), max(total-detailH, 0))
	default:
		allBlocks := m.compactBlocks(maxW)
		_, _, total, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, false)
		m.listScroll = min(max(m.listScroll+delta, 0), max(total-availH, 0))
		m.manualScroll = true
	}
}

func (m Model) compactBlocks(maxW int) []listBlock {
	allBlocks := m.renderListBlocks(maxW)
	detLines := m.renderDetailLines(maxW)
	if len(detLines) > 0 {
		allBlocks = append(allBlocks, listBlock{lines: []string{tui.RenderDivider(m.theme, maxW)}})
		allBlocks = append(allBlocks, listBlock{lines: detLines})
	}
	return allBlocks
}

func (m Model) clampConfirmScroll(next int) int {
	maxW := max(m.width, 20)
	maxH := max(m.height, m.minHeight())
	top := m.baseTopLines(maxW)
	body, prompt := m.renderConfirmParts(maxW)
	bodyH := max(maxH-min(len(top), max(maxH-len(prompt)-1, 0))-len(prompt), 1)
	return min(max(next, 0), max(len(body)-bodyH, 0))
}

func (m Model) clampDiagnoseScroll(next int) int {
	maxW := max(m.width, 20)
	maxH := max(m.height, m.minHeight())
	top := m.baseTopLines(maxW)
	body, prompt := m.renderDiagnoseParts(maxW)
	bodyH := max(maxH-min(len(top), max(maxH-len(prompt)-1, 0))-len(prompt), 1)
	return min(max(next, 0), max(len(body)-bodyH, 0))
}

func (m Model) renderPinnedOverlay(top, body, prompt []string, scroll, maxW, maxH int) string {
	maxTop := max(maxH-len(prompt)-1, 0)
	if len(top) > maxTop {
		top = top[:maxTop]
	}
	bodyH := max(maxH-len(top)-len(prompt), 1)
	off := min(max(scroll, 0), max(len(body)-bodyH, 0))
	badge := tui.FormatScrollBadge(off, bodyH, len(body))
	finalPrompt := tui.AttachScrollBadge(m.theme, prompt, badge, maxW)
	if len(finalPrompt) > len(prompt) && bodyH > 1 {
		bodyH = max(maxH-len(top)-len(finalPrompt), 1)
		off = min(max(scroll, 0), max(len(body)-bodyH, 0))
		badge = tui.FormatScrollBadge(off, bodyH, len(body))
		finalPrompt = tui.AttachScrollBadge(m.theme, prompt, badge, maxW)
	}
	if len(finalPrompt) >= maxH {
		return strings.Join(finalPrompt[len(finalPrompt)-maxH:], "\n")
	}
	availBody := max(maxH-len(finalPrompt)-len(top), 0)
	if availBody == 0 && len(top) > 0 && len(body) > 0 {
		// Reclaim top chrome before dropping body/prompt at ultra-short heights.
		reclaim := min(len(top), 1)
		top = top[:len(top)-reclaim]
		availBody = max(maxH-len(finalPrompt)-len(top), 0)
	}
	if availBody > 0 && bodyH > availBody {
		bodyH = availBody
		off = min(max(scroll, 0), max(len(body)-bodyH, 0))
	}
	visBody := body[off:min(off+min(bodyH, availBody), len(body))]
	out := make([]string, 0, maxH)
	out = append(out, top...)
	out = append(out, visBody...)
	for len(out) < maxH-len(finalPrompt) {
		out = append(out, "")
	}
	out = append(out, finalPrompt...)
	if len(out) > maxH {
		out = out[:maxH]
	}
	return strings.Join(out, "\n")
}

// View renders doctorview safely within width x height.
func (m Model) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, m.minHeight())
	baseTop := m.baseTopLines(maxW)

	if m.confirm != confirmNone {
		body, prompt := m.renderConfirmParts(maxW)
		return m.renderPinnedOverlay(baseTop, body, prompt, m.overlayScroll, maxW, maxH)
	}

	if m.showDiagnose && m.recent != nil {
		body, prompt := m.renderDiagnoseParts(maxW)
		return m.renderPinnedOverlay(baseTop, body, prompt, m.overlayScroll, maxW, maxH)
	}

	_, _, top, footerLines, availH := m.layoutDims(width, height)

	var body []string
	var scrollBadge string

	switch {
	case m.loading:
		body = append(body, m.theme.Muted.Render("  running checks..."))
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		rightW := max(maxW-leftW-3, 1)
		leftBlocks := m.renderListBlocks(leftW)
		leftLines, _, _, _ := sliceBlocksForCursor(leftBlocks, m.listScroll, availH, true)
		rightAll := m.renderDetailLines(rightW)
		rTotal := len(rightAll)
		rOff := min(max(m.detailScroll, 0), max(rTotal-availH, 0))
		rightLines := rightAll[rOff:min(rOff+availH, rTotal)]
		scrollBadge = tui.FormatScrollBadge(rOff, availH, rTotal)
		body = tui.RenderSplitPane(m.theme, leftLines, rightLines, leftW, rightW, availH)

	case maxW >= 64:
		detailH := min(max(availH/2, 4), 6)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		listH := max(availH-detailH-1, 2)
		listBlocks := m.renderListBlocks(maxW)
		listLines, lOff, lTotal, _ := sliceBlocksForCursor(listBlocks, m.listScroll, listH, true)
		for len(listLines) < listH {
			listLines = append(listLines, "")
		}
		scrollBadge = tui.FormatScrollBadge(lOff, listH, lTotal)

		detAll := m.renderDetailLines(maxW)
		dOff := min(max(m.detailScroll, 0), max(len(detAll)-detailH, 0))
		detLines := detAll[dOff:min(dOff+detailH, len(detAll))]
		for len(detLines) < detailH {
			detLines = append(detLines, "")
		}
		body = append(body, listLines...)
		body = append(body, tui.RenderDivider(m.theme, maxW))
		body = append(body, detLines...)

	default:
		allBlocks := m.compactBlocks(maxW)
		visLines, off, total, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, !m.manualScroll)
		scrollBadge = tui.FormatScrollBadge(off, availH, total)
		for len(visLines) < availH {
			visLines = append(visLines, "")
		}
		body = visLines
	}

	finalFooter := tui.AttachScrollBadge(m.theme, footerLines, scrollBadge, maxW)
	if len(finalFooter) > len(footerLines) && len(body) > 2 {
		shrink := len(finalFooter) - len(footerLines)
		if len(body) > shrink {
			body = body[:len(body)-shrink]
		}
	}
	if len(finalFooter) >= maxH {
		return strings.Join(finalFooter[len(finalFooter)-maxH:], "\n")
	}
	if availBody := max(maxH-len(top)-len(finalFooter), 0); len(body) > availBody {
		body = body[:availBody]
	}

	out := make([]string, 0, maxH)
	out = append(out, top...)
	out = append(out, body...)
	for len(out) < maxH-len(finalFooter) {
		out = append(out, "")
	}
	out = append(out, finalFooter...)
	if len(out) > maxH {
		out = out[:maxH]
	}
	return strings.Join(out, "\n")
}

func (m Model) renderHeaderLines(maxW int) []string {
	title := "Doctor"
	if m.report.Directory != nil && m.report.Directory.CWD != "" {
		title += " › " + m.report.Directory.CWD
	}
	counts := fmt.Sprintf("%d err · %d warn · %d tip", m.report.Counts.Errors, m.report.Counts.Warnings, m.report.Counts.Tips)
	countsStyled := m.theme.StatusOK.Render(counts)
	if m.report.Counts.Errors > 0 {
		countsStyled = m.theme.StatusErr.Render(counts)
	} else if m.report.Counts.Warnings > 0 {
		countsStyled = m.theme.StatusWarn.Render(counts)
	}
	if lipgloss.Width(title)+2+lipgloss.Width(counts) <= maxW {
		gap := maxW - lipgloss.Width(title) - lipgloss.Width(counts)
		line := m.theme.HeadingBar.Render(title) + strings.Repeat(" ", gap) + countsStyled
		return []string{line, m.theme.Muted.Render(strings.Repeat("─", maxW))}
	}
	return tui.RenderHeading(m.theme, title, maxW)
}

func (m Model) renderScopePills(maxW int) string {
	hereN, otherN := m.scopeCounts()
	allN := hereN + otherN
	hints := []string{"(←/→)"}
	if m.cfg.Mode == ModeStandalone {
		hints = []string{"([/] or ←/→)"}
	}
	return tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix: m.zonePrefix,
		Names: []string{
			fmt.Sprintf("This Directory (%d)", hereN),
			fmt.Sprintf("Other Profiles (%d)", otherN),
			fmt.Sprintf("All (%d)", allN),
		},
		CompactNames: []string{
			fmt.Sprintf("This Dir (%d)", hereN),
			fmt.Sprintf("Other (%d)", otherN),
			fmt.Sprintf("All (%d)", allN),
		},
		TightNames: []string{
			fmt.Sprintf("Here(%d)", hereN),
			fmt.Sprintf("Other(%d)", otherN),
			"All",
		},
		Active:     int(m.scope),
		Hints:      hints,
		MinPrefixW: 96,
	}, maxW)
}

func (m Model) footerHints(maxW int) string {
	var parts []string
	if maxW < 64 {
		parts = append(parts, "j/k:move", "/:filter")
		if !m.report.InsideSandbox {
			parts = append(parts, "f:fix", "F:safe")
		}
		if m.cfg.Mode == ModeStandalone {
			parts = append(parts, "q:quit")
		}
		return strings.Join(parts, "  ")
	}
	parts = append(parts, "j/k:select", "/:filter")
	if m.report.InsideSandbox {
		parts = append(parts, "read-only (inside sandbox)")
	} else {
		parts = append(parts, "Enter:open", "f:fix", "F:fix safe")
	}
	if m.cfg.Reload != nil {
		parts = append(parts, "r:recheck")
	}
	if m.recent != nil {
		parts = append(parts, "v:crash")
	}
	if m.cfg.Mode == ModeStandalone {
		parts = append(parts, "q/Esc:quit")
	}
	return strings.Join(parts, "  ")
}

func (m Model) renderDetailLines(maxW int) []string {
	f, ok := m.SelectedFinding()
	if !ok {
		return []string{m.theme.Muted.Render("  (no findings in this scope)")}
	}
	var out []string
	subj := nonEmpty(f.Subject, "system")
	out = append(out, tui.RenderSubheading(m.theme, subj, maxW)...)
	out = append(out, renderWrappedWithPrefix(severityStyle(m.theme, f.Severity), "  ", f.Message, maxW)...)

	var meta []string
	if f.ID != "" {
		meta = append(meta, f.ID)
	}
	if f.Profile != "" {
		meta = append(meta, "profile "+f.Profile)
	}
	if f.Source != "" {
		meta = append(meta, f.Source)
	}
	if f.ScopeTag != "" {
		meta = append(meta, f.ScopeTag)
	}
	if len(meta) > 0 {
		out = append(out, renderWrappedWithPrefix(m.theme.Muted, "  Meta: ", strings.Join(meta, " · "), maxW)...)
	}

	if f.WidensAccess {
		out = append(out, renderWrappedWithPrefix(m.theme.StatusErr, "  ! WIDENS ACCESS: ", "This fix widens what the sandboxed agent can access.", maxW)...)
	}
	if f.EditorFile != "" {
		loc := f.EditorFile
		if f.EditorLine > 0 {
			loc = fmt.Sprintf("%s:%d", loc, f.EditorLine)
		}
		out = append(out, renderWrappedWithPrefix(m.theme.StatusInfo, "  Edit (Enter): ", loc, maxW)...)
	}
	if len(f.Fix.Argv) > 0 {
		out = append(out, renderWrappedWithPrefix(m.theme.KeyBadge, "  Auto-Fix (f): ", doctor.ShellJoin(f.Fix.Argv), maxW)...)
	}
	for _, se := range f.Fix.SideEffects {
		out = append(out, renderWrappedWithPrefix(m.theme.Muted, "  Side Effect: ", se, maxW)...)
	}
	for _, s := range f.Fix.Steps {
		out = append(out, renderWrappedWithPrefix(m.theme.Muted, "  Step: ", s, maxW)...)
	}
	return out
}

func (m Model) renderConfirmParts(maxW int) (body, prompt []string) {
	switch m.confirm {
	case confirmSingleFix:
		if len(m.fixQueue) == 0 {
			return nil, nil
		}
		f := m.fixQueue[0]
		body = append(body, tui.RenderSubheading(m.theme, "Confirm Auto-Fix", maxW)...)
		body = append(body, renderWrappedWithPrefix(m.theme.Text, "  ", f.Message, maxW)...)
		body = append(body, renderWrappedWithPrefix(m.theme.KeyBadge, "  Command: ", doctor.ShellJoin(f.Fix.Argv), maxW)...)
		for _, se := range f.Fix.SideEffects {
			body = append(body, renderWrappedWithPrefix(m.theme.Muted, "  Also: ", se, maxW)...)
		}
		if f.WidensAccess {
			body = append(body, renderWrappedWithPrefix(m.theme.StatusErr, "  ! WIDENS ACCESS: ", "This fix widens what the sandboxed agent can access.", maxW)...)
		}
		prompt = renderWrappedWithPrefix(m.theme.KeyBadge, "  ", "Apply fix? [y/n] (Esc cancels)", maxW)

	case confirmAllFixes:
		body = append(body, tui.RenderSubheading(m.theme, fmt.Sprintf("Confirm %d Safe Fix(es)", len(m.fixQueue)), maxW)...)
		if m.skippedWiden > 0 {
			body = append(body, renderWrappedWithPrefix(m.theme.StatusWarn, "  Note: ", fmt.Sprintf("skipping %d access-widening fix(es)", m.skippedWiden), maxW)...)
		}
		for _, f := range m.fixQueue {
			body = append(body, renderWrappedWithPrefix(m.theme.KeyBadge, "  • ", doctor.ShellJoin(f.Fix.Argv), maxW)...)
			for _, se := range f.Fix.SideEffects {
				body = append(body, renderWrappedWithPrefix(m.theme.Muted, "      also: ", se, maxW)...)
			}
		}
		prompt = renderWrappedWithPrefix(m.theme.KeyBadge, "  ", "Apply all safe fixes? [y/n] (Esc cancels)", maxW)
	case confirmNone:
	}
	return body, prompt
}

func (m Model) renderDiagnoseParts(maxW int) (body, prompt []string) {
	d := m.recent
	if d == nil {
		return nil, nil
	}
	body = append(body, tui.RenderSubheading(m.theme, "Recent Crash Report", maxW)...)
	if !d.Timestamp.IsZero() {
		body = append(body, renderWrappedWithPrefix(m.theme.Muted, "  Recorded: ", d.Timestamp.Local().Format("2006-01-02 15:04"), maxW)...)
	}
	if d.Classification != "" {
		body = append(body, renderWrappedWithPrefix(m.theme.StatusWarn, "  Class: ", d.Classification, maxW)...)
	}
	if d.Summary != "" {
		body = append(body, renderWrappedWithPrefix(m.theme.Text, "  Summary: ", d.Summary, maxW)...)
	}
	if d.Path != "" {
		body = append(body, renderWrappedWithPrefix(m.theme.Muted, "  File: ", d.Path, maxW)...)
	}
	if d.Excerpt != "" {
		body = append(body, m.theme.Muted.Render("  Excerpt:"))
		for _, el := range strings.Split(d.Excerpt, "\n") {
			body = append(body, renderWrappedWithPrefix(m.theme.Muted, "    ", el, maxW)...)
		}
	}
	prompt = renderWrappedWithPrefix(m.theme.KeyBadge, "  ", "Press Esc or v to close preview", maxW)
	return body, prompt
}

type listBlock struct {
	lines    []string
	zoneID   string
	selected bool
}

func (m Model) renderListBlocks(maxW int) []listBlock {
	var blocks []listBlock
	if m.list.IsFiltering() {
		flCopy := m.list
		flCopy.SetSize(maxW, 4)
		firstLine := strings.Split(flCopy.View(), "\n")[0]
		blocks = append(blocks, listBlock{lines: []string{tui.Truncate(firstLine, maxW)}})
	} else if q := m.list.FilterValue(); q != "" {
		for _, wl := range tui.WrapPathOrText("filter: "+q+" (Esc clear)", maxW, maxW) {
			blocks = append(blocks, listBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
	}

	items := m.list.FilteredItems()
	if len(items) == 0 {
		for _, wl := range tui.WrapPathOrText(m.list.EmptyText, maxW, maxW) {
			blocks = append(blocks, listBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
		return blocks
	}

	leadW := lipgloss.Width(tui.CursorGlyph)
	titles := make([]string, len(items))
	badges := make([]string, len(items))
	for i, it := range items {
		titles[i] = tui.SanitizeText(it.Title)
		if it.Badge != "" {
			badges[i] = "[" + tui.SanitizeText(it.Badge) + "]"
		}
	}
	padW := tui.ComputeBadgePadWidth(titles, badges, leadW, maxW)

	cur := m.list.Cursor()
	for i, it := range items {
		isCur := i == cur && !it.NonSelectable
		idx, _ := strconv.Atoi(it.ID)
		var bStyle lipgloss.Style
		if idx >= 0 && idx < len(m.scoped) {
			bStyle = findingBadgeStyle(m.theme, m.scoped[idx])
		} else {
			bStyle = tui.BadgeStyle(m.theme, it.Badge, false)
		}
		lines := renderAlignedFindingRow(m.theme, it.Title, it.Badge, bStyle, isCur, padW, maxW)
		zID := ""
		if m.zonePrefix != "" {
			zID = m.zonePrefix + "item-" + strconv.Itoa(i)
		}
		blocks = append(blocks, listBlock{
			lines:    lines,
			zoneID:   zID,
			selected: isCur,
		})
	}
	return blocks
}

func renderAlignedFindingRow(theme tui.Theme, title, rawBadge string, badgeStyle lipgloss.Style, isCur bool, padW, maxW int) []string {
	cleanTitle := tui.SanitizeText(title)
	leadPlain := "  "
	leadStyled := "  "
	titleStyle := theme.Title
	if isCur {
		leadPlain = tui.CursorGlyph
		if theme.NoColor {
			leadStyled = tui.CursorGlyph
		} else {
			leadStyled = theme.Cursor.Render(tui.CursorGlyph)
		}
		titleStyle = theme.Cursor
	}
	badgePlain := ""
	badgeStyled := ""
	if rawBadge != "" {
		badgePlain = "[" + tui.SanitizeText(rawBadge) + "]"
		if theme.NoColor {
			badgeStyled = badgePlain
		} else {
			badgeStyled = badgeStyle.Render(badgePlain)
		}
	}

	leadW := lipgloss.Width(leadPlain)
	titleW := lipgloss.Width(cleanTitle)
	badgeW := lipgloss.Width(badgePlain)

	if padW > 0 && badgeStyled != "" && titleW <= padW && leadW+padW+2+badgeW <= maxW {
		gap := padW - titleW + 2
		return []string{leadStyled + titleStyle.Render(cleanTitle) + strings.Repeat(" ", gap) + badgeStyled}
	}
	oneLineW := leadW + titleW
	if badgeW > 0 {
		oneLineW += 2 + badgeW
	}
	if oneLineW <= maxW {
		line := leadStyled + titleStyle.Render(cleanTitle)
		if badgeStyled != "" {
			line += "  " + badgeStyled
		}
		return []string{line}
	}

	firstW := max(maxW-leadW, 4)
	contIndent := strings.Repeat(" ", leadW)
	wrapped := tui.WrapPathOrText(cleanTitle, firstW, firstW)
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}
	out := make([]string, 0, len(wrapped)+1)
	for idx, wl := range wrapped {
		if idx == 0 {
			out = append(out, leadStyled+titleStyle.Render(wl))
		} else {
			out = append(out, contIndent+titleStyle.Render(wl))
		}
	}
	if badgeStyled != "" {
		lastW := lipgloss.Width(out[len(out)-1])
		if lastW+2+badgeW <= maxW {
			out[len(out)-1] += "  " + badgeStyled
		} else {
			for _, wb := range tui.WrapPathOrText(badgePlain, firstW, firstW) {
				if theme.NoColor {
					out = append(out, contIndent+wb)
				} else {
					out = append(out, contIndent+badgeStyle.Render(wb))
				}
			}
		}
	}
	return out
}

func sliceBlocksForCursor(blocks []listBlock, curOff, visH int, followCursor bool) (lines []string, off, total int, hasSel bool) {
	visH = max(visH, 1)
	selStart, selEnd := 0, 0
	for _, b := range blocks {
		start := total
		total += len(b.lines)
		if b.selected && !hasSel {
			selStart = start
			selEnd = total
			hasSel = true
		}
	}
	maxOff := max(total-visH, 0)
	off = min(max(curOff, 0), maxOff)
	if followCursor && hasSel {
		if selStart < off {
			off = selStart
		}
		if selEnd-selStart > visH {
			off = selStart
		} else if selEnd > off+visH {
			off = selEnd - visH
		}
		off = min(max(off, 0), maxOff)
	}
	end := off + visH
	pos := 0
	for _, b := range blocks {
		bStart := pos
		bEnd := pos + len(b.lines)
		pos = bEnd
		if bEnd <= off || bStart >= end {
			continue
		}
		from := max(off-bStart, 0)
		to := min(end-bStart, len(b.lines))
		sl := b.lines[from:to]
		if zone.DefaultManager != nil && b.zoneID != "" && len(sl) > 0 {
			joined := zone.Mark(b.zoneID, strings.Join(sl, "\n"))
			sl = strings.Split(joined, "\n")
		}
		lines = append(lines, sl...)
	}
	return lines, off, total, hasSel
}

func wrapHintsForWidth(theme tui.Theme, raw string, maxW int) []string {
	if raw == "" {
		return nil
	}
	w := max(maxW, 1)
	lastLineBudget := w
	if w >= 64 {
		lastLineBudget = max(w-14, 24)
	}
	tokens := strings.Split(raw, "  ")
	var rawLines []string
	cur := ""
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if cur == "" {
			cur = tok
			continue
		}
		if lipgloss.Width(cur)+2+lipgloss.Width(tok) <= lastLineBudget {
			cur += "  " + tok
			continue
		}
		rawLines = append(rawLines, cur)
		cur = tok
	}
	if cur != "" {
		rawLines = append(rawLines, cur)
	}
	out := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		out = append(out, tui.RenderKeyHints(theme, rl, w))
	}
	return out
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}

// Run launches standalone `aide doctor` as a full-screen alt-screen BubbleTea
// program and returns the latest doctor.Report on exit.
func Run(ctx context.Context, cfg RunConfig) (doctor.Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	in := cfg.Input
	if in == nil {
		in = os.Stdin
	}
	out := cfg.Output
	if out == nil {
		out = os.Stdout
	}
	tui.EnsureZoneManager()
	cfg.Config.Theme = resolveTheme(cfg.Config.Theme)
	prof := tui.EnvColorProfile()
	if cfg.Config.Theme.NoColor {
		prof = colorprofile.Ascii
	}
	cfg.Config.Mode = ModeStandalone
	m := New(cfg.Config)
	prog := tea.NewProgram(
		standaloneWrapper{model: m},
		tea.WithContext(ctx),
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithColorProfile(prof),
	)
	finalModel, err := prog.Run()
	if w, ok := finalModel.(standaloneWrapper); ok {
		return w.model.Report(), err
	}
	return m.Report(), err
}

type standaloneWrapper struct {
	model Model
}

func (w standaloneWrapper) Init() tea.Cmd { return w.model.Init() }

func (w standaloneWrapper) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := w.model.Update(msg)
	w.model = next
	return w, cmd
}

func (w standaloneWrapper) View() tea.View {
	v := tea.NewView(zone.Scan(w.model.View(w.model.width, w.model.height)))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}
