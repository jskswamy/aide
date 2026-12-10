package modal

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/doctorview"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/jskswamy/aide/internal/ui"
	zone "github.com/lrstanley/bubblezone/v2"
)

var statusTabZoneSeq uint64

type statusSection int

const (
	statusSecPosture statusSection = iota
	statusSecDoctor
	statusSecDiag
	statusSecCount
)

type openDashboardRouteMsg struct {
	route string
}

type statusDraftChangedMsg struct {
	info string
}

type statusShowInfoMsg struct {
	mode config.ShowInfoMode
	err  error
}

type statusDiagnoseDoneMsg struct {
	path string
	err  error
}

// StatusModel is the BubbleTea sub-model for Tab 5 (Status & Health), hosting
// Posture & Live (statusview), Health & Doctor (doctorview), and Diagnostics.
type StatusModel struct {
	draft      *DraftState
	deps       Deps
	registry   map[string]capability.Capability
	theme      tui.Theme
	zonePrefix string

	section    statusSection
	statusView statusview.Model
	doctorView doctorview.Model
	snap       *status.Snapshot
	report     doctor.Report
	epermCount int
	showInfo   config.ShowInfoMode

	trustReviews []TrustFileReview
	diagScroll   int
	diagRunning  bool
	lastDiagPath string
	lastDiagErr  string
	infoMsg      string
	errMsg       string

	width  int
	height int
}

// NewStatusModel constructs Tab 5's StatusModel backed by draft, deps, and registry.
func NewStatusModel(draft *DraftState, deps Deps, registry map[string]capability.Capability, epermCount int, theme tui.Theme) StatusModel {
	tui.EnsureZoneManager()
	if len(registry) == 0 {
		registry = capability.Builtins()
	}

	showInfo := deps.Status.ShowInfoMode
	if showInfo == "" && draft != nil && draft.Inspect != nil && draft.Inspect.Effective.ShowInfo != "" {
		showInfo = config.ShowInfoMode(draft.Inspect.Effective.ShowInfo)
	}
	showInfo = showInfo.EffectiveMode()

	m := StatusModel{
		draft:      draft,
		deps:       deps,
		registry:   registry,
		theme:      theme,
		zonePrefix: fmt.Sprintf("ms-%d-", atomic.AddUint64(&statusTabZoneSeq, 1)),
		section:    statusSecPosture,
		epermCount: epermCount,
		showInfo:   showInfo,
		width:      72,
		height:     16,
	}

	m.snap, m.report = m.evaluateData()
	m.statusView = m.buildStatusView(m.snap)
	m.doctorView = m.buildDoctorView(m.report, m.snap)
	return m
}

func (m StatusModel) buildStatusView(snap *status.Snapshot) statusview.Model {
	sv := statusview.New(statusview.Config{
		Mode:       statusview.ModeEmbedded,
		Theme:      m.theme,
		Snapshot:   snap,
		HideHeader: true,
		OnOpenSection: func(sec statusview.TargetSection) tea.Cmd {
			if sec == statusview.SectionHealth {
				return func() tea.Msg { return switchStatusSectionMsg{sec: statusSecDoctor} }
			}
			route := routeForTargetSection(sec)
			if route == "" {
				return nil
			}
			return func() tea.Msg { return openDashboardRouteMsg{route: route} }
		},
		OnOpenDoctor: func() tea.Cmd {
			return func() tea.Msg { return switchStatusSectionMsg{sec: statusSecDoctor} }
		},
	})
	return sv
}

type switchStatusSectionMsg struct {
	sec statusSection
}

func (m StatusModel) buildDoctorView(rep doctor.Report, snap *status.Snapshot) doctorview.Model {
	var recent *status.DiagnoseSummary
	if snap != nil {
		recent = snap.RecentDiagnose
	}
	profile := ""
	if m.draft != nil {
		profile = nonEmptyStr(m.draft.Baseline.Profile, "")
		if profile == "" && m.draft.Inspect != nil {
			profile = m.draft.Inspect.Effective.Profile
		}
	}
	dv := doctorview.New(doctorview.Config{
		Mode:           doctorview.ModeEmbeddedModal,
		Theme:          m.theme,
		Report:         rep,
		RecentDiagnose: recent,
		ActiveProfile:  profile,
		HideHeader:      true,
		OnStageModalFix: m.stageOrRouteDoctorFinding,
		OnOpenRoute: func(f doctor.Finding) tea.Cmd {
			route := routeForDoctorFinding(f)
			if route == "" {
				return nil
			}
			return func() tea.Msg { return openDashboardRouteMsg{route: route} }
		},
	})
	return dv
}

func (m StatusModel) stageOrRouteDoctorFinding(f doctor.Finding) (bool, tea.Cmd) {
	if m.draft != nil {
		switch f.ID {
		case "capability.suggested":
			capName := strings.TrimSpace(f.Subject)
			if capName != "" && m.hasCapabilityInRegistry(capName) {
				if err := m.draft.AddCapability(capName); err == nil {
					info := fmt.Sprintf("Staged +cap %s — press A to apply & restart", capName)
					return true, func() tea.Msg { return statusDraftChangedMsg{info: info} }
				}
			}

		case "project.untrusted":
			rawPath := f.EditorFile
			if rawPath == "" {
				rawPath = f.Subject
			}
			if rev, ok := m.resolveTrustReviewForPath(rawPath); ok {
				if err := m.draft.StageTrustApproval(rev); err == nil {
					disp := homepath.Tilde(rev.Path, m.draft.HomeDir)
					info := fmt.Sprintf("Staged trust for %s — press A to apply & restart", disp)
					return true, func() tea.Msg { return statusDraftChangedMsg{info: info} }
				}
			}

		case "sandbox.network-unrestricted":
			if err := m.draft.SetNetworkMode("outbound"); err == nil {
				return true, func() tea.Msg {
					return statusDraftChangedMsg{info: "Staged network: outbound — press A to apply & restart"}
				}
			}
		}
	}

	route := routeForDoctorFinding(f)
	if route == "" {
		return false, nil
	}
	return false, func() tea.Msg { return openDashboardRouteMsg{route: route} }
}

func (m StatusModel) hasCapabilityInRegistry(name string) bool {
	if _, ok := m.registry[name]; ok {
		return true
	}
	if _, ok := capability.Builtins()[name]; ok {
		return true
	}
	if m.draft != nil && m.draft.Inspect != nil {
		for _, c := range m.draft.Inspect.Available.Capabilities {
			if c.Name == name {
				return true
			}
		}
	}
	return false
}

func (m StatusModel) resolveTrustReviewForPath(rawPath string) (TrustFileReview, bool) {
	if rawPath == "" {
		return TrustFileReview{}, false
	}
	homeDir := ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
	}
	absTarget := homepath.Expand(rawPath, homeDir)
	canonicalTarget := canonicalTrustPath(absTarget)

	reviews := m.trustReviews
	if len(reviews) == 0 && m.deps.Runtime.ListTrustReviews != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		loaded, err := m.deps.Runtime.ListTrustReviews(ctx)
		cancel()
		if err == nil {
			reviews = loaded
		}
	}
	for _, rev := range reviews {
		revCanonical := canonicalTrustPath(homepath.Expand(rev.Path, homeDir))
		if rev.Path == rawPath || rev.Path == absTarget || rev.Path == canonicalTarget ||
			(canonicalTarget != "" && revCanonical == canonicalTarget) ||
			homepath.Tilde(rev.Path, homeDir) == rawPath {
			if rev.SHA256 == "" || len(rev.RawBytes) == 0 {
				enrichTrustReview(&rev, homeDir)
			}
			if canonicalTarget != "" && rev.Path != canonicalTarget && len(rev.RawBytes) > 0 {
				rev.Path = canonicalTarget
				rev.SHA256 = trust.FileHash(canonicalTarget, rev.RawBytes)
			}
			return rev, true
		}
	}

	if canonicalTarget == "" {
		return TrustFileReview{}, false
	}
	rawBytes, err := os.ReadFile(canonicalTarget) // #nosec G304 -- user's .aide.yaml reviewed in modal
	if err != nil {
		return TrustFileReview{}, false
	}
	return TrustFileReview{
		Path:     canonicalTarget,
		Status:   "untrusted",
		SHA256:   trust.FileHash(canonicalTarget, rawBytes),
		RawBytes: rawBytes,
	}, true
}

func canonicalTrustPath(abs string) string {
	if abs == "" {
		return ""
	}
	if canonical, err := trust.CanonicalPath(abs); err == nil && canonical != "" {
		return canonical
	}
	return abs
}

func isTrustApprovalStaged(approvals map[string]TrustApproval, rawPath, homeDir string) bool {
	if len(approvals) == 0 || rawPath == "" {
		return false
	}
	if _, ok := approvals[rawPath]; ok {
		return true
	}
	abs := homepath.Expand(rawPath, homeDir)
	if _, ok := approvals[abs]; ok {
		return true
	}
	canonical := canonicalTrustPath(abs)
	if _, ok := approvals[canonical]; ok {
		return true
	}
	for k := range approvals {
		if canonicalTrustPath(homepath.Expand(k, homeDir)) == canonical {
			return true
		}
	}
	return false
}

func routeForTargetSection(sec statusview.TargetSection) string {
	switch sec {
	case statusview.SectionGeneral:
		return string(dashboard.RouteProfileGeneral)
	case statusview.SectionProviders:
		return string(dashboard.RouteProfileProviders)
	case statusview.SectionAccess:
		return string(dashboard.RouteProfileAccess)
	case statusview.SectionTools:
		return string(dashboard.RouteProfileTools)
	case statusview.SectionHealth:
		return string(dashboard.RouteSystemHealth)
	default:
		return string(dashboard.RouteProfileOverview)
	}
}

func routeForDoctorFinding(f doctor.Finding) string {
	if route, ok := dashboard.RouteForDoctorFinding(f.ID); ok && route != "" {
		return string(route)
	}
	if strings.HasPrefix(f.ID, "config.") {
		return string(dashboard.RouteSystemHealth)
	}
	return string(dashboard.RouteSystemHealth)
}

func (m StatusModel) evaluateData() (*status.Snapshot, doctor.Report) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var snap *status.Snapshot
	if m.deps.Status.BuildSnapshot != nil {
		snap = m.deps.Status.BuildSnapshot(ctx, m.draft)
	}
	if snap == nil {
		snap = m.buildFallbackSnapshot()
	}
	snap = m.enrichSnapshot(snap)

	var rep doctor.Report
	if m.deps.Status.LoadDoctor != nil {
		if loaded, err := m.deps.Status.LoadDoctor(ctx, m.draft); err == nil {
			rep = loaded
		}
	}
	rep = m.applyModalOverlayToReport(rep)
	return snap, rep
}

func (m StatusModel) enrichSnapshot(snap *status.Snapshot) *status.Snapshot {
	if snap == nil {
		return &status.Snapshot{}
	}
	if m.draft != nil && m.draft.Inspect != nil {
		insp := m.draft.Inspect
		eff := insp.Effective
		if snap.MatchReason == "" {
			snap.MatchReason = eff.MatchReason
		}
		if snap.HarnessConfigDir == "" {
			snap.HarnessConfigDir = eff.HarnessConfigDir
		}
		if snap.IsolationTier == nil && eff.IsolationTier != nil {
			tier := *eff.IsolationTier
			snap.IsolationTier = &tier
		}
		if eff.Generation > 0 {
			matched := false
			for i := range snap.LiveSessions {
				if snap.LiveSessions[i].AideSessionID == insp.Meta.AideSessionID || snap.LiveSessions[i].PID == insp.Meta.PID {
					snap.LiveSessions[i].Current = true
					snap.LiveSessions[i].Generation = eff.Generation
					matched = true
				}
			}
			if !matched && (insp.Meta.PID > 0 || insp.Meta.AideSessionID != "") {
				snap.LiveSessions = append([]status.LiveSessionInfo{{
					PID:           insp.Meta.PID,
					AideSessionID: insp.Meta.AideSessionID,
					Profile:       nonEmptyStr(eff.Profile, insp.Meta.Profile),
					Harness:       nonEmptyStr(eff.Harness, insp.Meta.Harness),
					CWD:           insp.Meta.CWD,
					StartTime:     eff.StartTime.Unix(),
					Current:       true,
					Generation:    eff.Generation,
				}}, snap.LiveSessions...)
			}
		}
		if len(m.draft.TrustApprovals) > 0 {
			for i := range snap.ProjectLayers {
				if isTrustApprovalStaged(m.draft.TrustApprovals, snap.ProjectLayers[i].Path, m.draft.HomeDir) {
					snap.ProjectLayers[i].Status = "trusted (staged)"
				}
			}
			for i := range snap.ProjectLayerStatuses {
				if isTrustApprovalStaged(m.draft.TrustApprovals, snap.ProjectLayerStatuses[i].Path, m.draft.HomeDir) {
					snap.ProjectLayerStatuses[i].State = "trusted (staged)"
				}
			}
		}
	}
	if m.epermCount > 0 {
		hasEPERM := false
		for _, a := range snap.PostureAlerts {
			if a.Code == "sandbox.eperm" {
				hasEPERM = true
				break
			}
		}
		if !hasEPERM {
			snap.PostureAlerts = append(snap.PostureAlerts, status.PostureAlert{
				Severity: "warning",
				Code:     "sandbox.eperm",
				Message:  fmt.Sprintf("%d sandbox permission denial(s) observed in this generation", m.epermCount),
				NextStep: "Press 1 to review Tools & Folders",
			})
		}
	}
	return snap
}

func (m StatusModel) buildFallbackSnapshot() *status.Snapshot {
	snap := &status.Snapshot{}
	if m.draft == nil {
		return snap
	}
	snap.CWD = m.draft.Baseline.CWD
	snap.ProjectRoot = m.draft.ProjectRoot
	snap.Profile = m.draft.Baseline.Profile
	snap.Agent = m.draft.Baseline.Agent
	snap.Harness = m.draft.EffectiveHarness()
	snap.NetworkMode = m.draft.EffectiveNetworkMode()
	if m.draft.ChangeSet.AutoApprove != nil {
		snap.AutoApprove = *m.draft.ChangeSet.AutoApprove
	} else if m.draft.Baseline.AutoApprove != nil {
		snap.AutoApprove = *m.draft.Baseline.AutoApprove
	}

	if m.draft.Inspect != nil {
		eff := m.draft.Inspect.Effective
		snap.Profile = nonEmptyStr(eff.Profile, snap.Profile)
		snap.MatchReason = eff.MatchReason
		snap.HarnessConfigDir = eff.HarnessConfigDir
		snap.SandboxDisabled = eff.SandboxDisabled
		if eff.IsolationTier != nil {
			tier := *eff.IsolationTier
			snap.IsolationTier = &tier
		}
		snap.AllowPorts = slices.Clone(eff.AllowPorts)
		snap.NeverAllowPaths = slices.Clone(eff.NeverAllow)
		snap.CredentialWarnings = slices.Clone(eff.CredWarnings)
		snap.ProvisionDrift = parseProvisionDrift(eff.ProvisionDrift)
		snap.ProvisionDriftMsg = eff.ProvisionDriftMsg
		if m.draft.ChangeSet.AutoApprove == nil {
			snap.AutoApprove = eff.AutoApprove
		}
		for _, c := range eff.ActiveCaps {
			snap.Capabilities = append(snap.Capabilities, ui.CapabilityDisplay{
				Name:          c.Name,
				ReadablePaths: slices.Clone(c.ReadablePaths),
				WritablePaths: slices.Clone(c.WritablePaths),
				Source:        c.Source,
				Variants:      slices.Clone(c.Variants),
			})
		}
		for _, g := range eff.ActiveGuards {
			snap.ActiveGuards = append(snap.ActiveGuards, ui.GuardDisplay{Name: g})
		}
		for _, sg := range eff.SkippedGuards {
			name, reason, _ := strings.Cut(sg, ": ")
			snap.SkippedGuards = append(snap.SkippedGuards, ui.GuardDisplay{Name: name, Reason: reason})
		}
		for _, tf := range eff.TrustFiles {
			snap.ProjectLayers = append(snap.ProjectLayers, ui.TrustInfo{Status: tf.Status, Path: tf.Path})
		}
	}
	if snap.AutoApprove {
		snap.PostureAlerts = append(snap.PostureAlerts, status.PostureAlert{
			Severity: "warning",
			Code:     "auto_approve",
			Message:  "AUTO-APPROVE (--yolo) is enabled",
		})
	}
	if snap.NetworkMode == "unrestricted" {
		snap.PostureAlerts = append(snap.PostureAlerts, status.PostureAlert{
			Severity: "warning",
			Code:     "network.unrestricted",
			Message:  "network is unrestricted (inbound and outbound)",
		})
	}
	return snap
}

func (m StatusModel) applyModalOverlayToReport(rep doctor.Report) doctor.Report {
	if m.draft == nil || len(rep.Findings) == 0 {
		return rep
	}
	filtered := make([]doctor.Finding, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		switch f.ID {
		case "capability.suggested":
			if f.Subject != "" && m.draft.IsCapabilityEffective(f.Subject) {
				continue
			}
		case "project.untrusted":
			rawPath := f.EditorFile
			if rawPath == "" {
				rawPath = f.Subject
			}
			if isTrustApprovalStaged(m.draft.TrustApprovals, rawPath, m.draft.HomeDir) {
				continue
			}
		case "sandbox.network-unrestricted":
			if m.draft.EffectiveNetworkMode() != "unrestricted" {
				continue
			}
		}
		filtered = append(filtered, f)
	}
	if len(filtered) == len(rep.Findings) {
		return rep
	}
	out := doctor.NewReport(rep.AideVersion, rep.Directory, filtered)
	out.InsideSandbox = rep.InsideSandbox
	out.LegacyLayout = rep.LegacyLayout
	out.GatewayMigration = rep.GatewayMigration
	return out
}

func parseProvisionDrift(raw string) provision.DriftKind {
	switch strings.TrimSpace(raw) {
	case "config_changed":
		return provision.DriftConfigChanged
	case "never_synced":
		return provision.DriftNeverSynced
	default:
		return provision.DriftNone
	}
}

// Init returns any initial commands for Tab 5.
func (m StatusModel) Init() tea.Cmd {
	return nil
}

// Refresh re-evaluates the live status snapshot and doctor report from draft.
func (m *StatusModel) Refresh() {
	m.snap, m.report = m.evaluateData()
	m.statusView.SetSnapshot(m.snap)
	m.doctorView.SetReport(m.report)
	if m.snap != nil {
		m.doctorView.SetRecentDiagnose(m.snap.RecentDiagnose)
	}
	if m.draft != nil {
		prof := m.draft.Baseline.Profile
		if prof == "" && m.draft.Inspect != nil {
			prof = m.draft.Inspect.Effective.Profile
		}
		if prof != "" {
			m.doctorView.SetActiveProfile(prof)
		}
	}
}

// SetTrustReviews caches loaded trust reviews from RuntimeDeps so staging
// project.untrusted in Health & Doctor works without re-reading disk.
func (m *StatusModel) SetTrustReviews(reviews []TrustFileReview) {
	m.trustReviews = slices.Clone(reviews)
}

// SetRegistry replaces the capability registry used by Tab 5.
func (m *StatusModel) SetRegistry(reg map[string]capability.Capability) {
	if len(reg) > 0 {
		m.registry = reg
	}
}

// SetShowInfoMode updates Tab 5's Startup HUD mode from reloaded config.
func (m *StatusModel) SetShowInfoMode(mode config.ShowInfoMode) {
	if mode == "" {
		return
	}
	m.showInfo = mode.EffectiveMode()
}

// SetEPERMCount updates the observed generation EPERM count.
func (m *StatusModel) SetEPERMCount(n int) {
	m.epermCount = n
}

// SetTheme updates theme styles across Tab 5 and embedded views.
func (m *StatusModel) SetTheme(theme tui.Theme) {
	m.theme = theme
}

// activeSection returns the active sub-section inside Tab 5.
func (m StatusModel) activeSection() statusSection {
	return m.section
}

// SelectSection selects a sub-section by name ("posture", "health", "diagnostics").
func (m *StatusModel) SelectSection(name string) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "health", "doctor":
		m.section = statusSecDoctor
	case "diagnostics", "diag":
		m.section = statusSecDiag
	default:
		m.section = statusSecPosture
	}
}

// AlertCount returns the number of active doctor errors + warnings (or posture
// alerts when doctor isn't wired) for Tab 5's Nav Rail badge and Doctor pill.
func (m StatusModel) AlertCount() int {
	if c := m.report.Counts.Errors + m.report.Counts.Warnings; c > 0 {
		return c
	}
	if m.deps.Status.LoadDoctor == nil && m.snap != nil {
		return len(m.snap.PostureAlerts)
	}
	return 0
}

// ScopeZoneID returns the clickable zone ID for Tab 5's Scope bar.
func (m StatusModel) ScopeZoneID() string {
	if m.zonePrefix == "" {
		return ""
	}
	return m.zonePrefix + "scope-sel"
}

// IsCapturingInput reports whether an embedded filter/overlay is capturing input.
func (m StatusModel) IsCapturingInput() bool {
	switch m.section {
	case statusSecPosture:
		return m.statusView.IsCapturingInput()
	case statusSecDoctor:
		return m.doctorView.IsCapturingInput()
	default:
		return false
	}
}

// CanConsumeEnter reports whether Tab 5 has a section-specific Enter action.
func (m StatusModel) CanConsumeEnter() bool {
	switch m.section {
	case statusSecPosture:
		return true
	case statusSecDoctor:
		_, ok := m.doctorView.SelectedFinding()
		return ok
	case statusSecDiag:
		return m.deps.Status.RunDiagnose != nil || m.deps.Usage.RunDiagnose != nil
	default:
		return false
	}
}

// HandleEsc clears active filters or confirmation overlays in the active section.
func (m *StatusModel) HandleEsc() bool {
	switch m.section {
	case statusSecPosture:
		return m.statusView.HandleEsc()
	case statusSecDoctor:
		return m.doctorView.HandleEsc()
	default:
		return false
	}
}

func (m StatusModel) draftMutationFingerprint() (int, int) {
	if m.draft == nil {
		return 0, 0
	}
	return m.draft.ChangeCount(), len(m.draft.TrustApprovals)
}

// Update handles BubbleTea messages for Tab 5.
func (m StatusModel) Update(msg tea.Msg) (StatusModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(msg.Width, 20)
		m.height = max(msg.Height, 4)
		m.syncChildSizes()
		return m, nil

	case switchStatusSectionMsg:
		m.section = msg.sec
		m.infoMsg = ""
		m.errMsg = ""
		m.syncChildSizes()
		return m, nil

	case statusShowInfoMsg:
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.infoMsg = ""
			return m, nil
		}
		m.errMsg = ""
		m.showInfo = msg.mode
		m.infoMsg = "Startup HUD: " + string(msg.mode)
		m.Refresh()
		return m, nil

	case statusDiagnoseDoneMsg:
		m.diagRunning = false
		if msg.err != nil {
			m.lastDiagErr = msg.err.Error()
			m.lastDiagPath = ""
		} else {
			m.lastDiagErr = ""
			m.lastDiagPath = msg.path
		}
		return m, nil

	case tea.MouseMsg:
		if !m.IsCapturingInput() {
			if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(statusSecCount), msg); clicked {
				m.section = statusSection(idx)
				m.infoMsg = ""
				m.errMsg = ""
				m.syncChildSizes()
				return m, nil
			}
			if mc, ok := msg.(tea.MouseClickMsg); ok && mc.Button == tea.MouseLeft && zone.DefaultManager != nil && m.ScopeZoneID() != "" {
				if zone.Get(m.ScopeZoneID()).InBounds(mc) && m.draft != nil {
					_, info, _ := cycleDraftScope(m.draft)
					m.infoMsg = info
					m.errMsg = ""
					return m, nil
				}
			}
		}
		return m.forwardMouse(msg)

	case tea.KeyPressMsg:
		if m.IsCapturingInput() {
			return m.forwardToActiveSection(msg)
		}
		switch msg.String() {
		case "[":
			m.section = (m.section - 1 + statusSecCount) % statusSecCount
			m.infoMsg = ""
			m.errMsg = ""
			m.syncChildSizes()
			return m, nil
		case "]":
			m.section = (m.section + 1) % statusSecCount
			m.infoMsg = ""
			m.errMsg = ""
			m.syncChildSizes()
			return m, nil
		case "s":
			if m.draft != nil {
				_, info, _ := cycleDraftScope(m.draft)
				m.infoMsg = info
				m.errMsg = ""
			}
			return m, nil
		case "w":
			if m.section == statusSecPosture {
				return m.cycleShowInfo()
			}
		case "F":
			if m.section == statusSecDoctor {
				return m.stageBatchSafeFixes()
			}
		}
		if m.section == statusSecDiag {
			return m.handleDiagKey(msg)
		}
		return m.forwardToActiveSection(msg)
	}

	return m.forwardToActiveSection(msg)
}

func (m StatusModel) stageBatchSafeFixes() (StatusModel, tea.Cmd) {
	if m.report.InsideSandbox {
		m.errMsg = "Inside sandbox: fixes are disabled here; run aide doctor outside the sandbox."
		m.infoMsg = ""
		return m, nil
	}
	if m.draft == nil {
		m.errMsg = ""
		m.infoMsg = "No draft state available to stage fixes"
		return m, nil
	}

	scoped := m.doctorView.ScopedFindings()
	stagedCount := 0
	skippedWiden := 0
	diskOnlyCount := 0

	for _, f := range scoped {
		// Trusting an unreviewed .aide.yaml or adding a suggested capability widens access;
		// both require explicit single-item review via 'f'.
		if f.WidensAccess || f.ID == "project.untrusted" {
			skippedWiden++
			continue
		}
		if f.ID == "sandbox.network-unrestricted" {
			if m.draft.EffectiveNetworkMode() == "unrestricted" {
				if err := m.draft.SetNetworkMode("outbound"); err == nil {
					stagedCount++
				}
			}
			continue
		}
		if _, hasRoute := dashboard.RouteForDoctorFinding(f.ID); hasRoute || len(f.Fix.Argv) > 0 || f.EditorFile != "" {
			diskOnlyCount++
		}
	}

	m.errMsg = ""
	if stagedCount > 0 {
		parts := []string{fmt.Sprintf("Staged %d safe fix(es) — press A to apply & restart", stagedCount)}
		if skippedWiden > 0 {
			parts = append(parts, fmt.Sprintf("skipped %d access-widening", skippedWiden))
		}
		if diskOnlyCount > 0 {
			parts = append(parts, fmt.Sprintf("%d disk-only (use f to open settings)", diskOnlyCount))
		}
		summary := strings.Join(parts, "; ")
		m.infoMsg = summary
		m.Refresh()
		return m, func() tea.Msg { return statusDraftChangedMsg{info: summary} }
	}

	switch {
	case skippedWiden > 0 && diskOnlyCount > 0:
		m.infoMsg = fmt.Sprintf("No modal-stageable safe fixes (skipped %d access-widening; %d disk-only — use f to open settings)", skippedWiden, diskOnlyCount)
	case skippedWiden > 0:
		m.infoMsg = fmt.Sprintf("No safe auto-fixes (%d access-widening skipped; use f to review individually)", skippedWiden)
	case diskOnlyCount > 0:
		m.infoMsg = fmt.Sprintf("No modal-stageable safe fixes (%d disk-only — use f to open settings)", diskOnlyCount)
	default:
		m.infoMsg = "No findings in this scope have safe modal-stageable fixes"
	}
	return m, nil
}

func (m StatusModel) cycleShowInfo() (StatusModel, tea.Cmd) {
	if m.deps.Status.CycleShowInfo != nil {
		fn := m.deps.Status.CycleShowInfo
		return m, func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			mode, err := fn(ctx)
			return statusShowInfoMsg{mode: mode, err: err}
		}
	}
	next := config.ShowInfoAlways
	switch m.showInfo.EffectiveMode() {
	case config.ShowInfoAlways:
		next = config.ShowInfoWarnings
	case config.ShowInfoWarnings:
		next = config.ShowInfoOff
	case config.ShowInfoOff:
		next = config.ShowInfoAlways
	}
	m.showInfo = next
	m.errMsg = ""
	m.infoMsg = "Startup HUD: " + string(next)
	return m, nil
}

func (m StatusModel) handleDiagKey(msg tea.KeyPressMsg) (StatusModel, tea.Cmd) {
	switch msg.String() {
	case "d", "enter":
		return m.triggerDiagnose()
	case "up", "k":
		m.diagScroll = max(m.diagScroll-1, 0)
	case "down", "j":
		m.diagScroll = m.clampDiagScroll(m.diagScroll + 1)
	case "pgup":
		m.diagScroll = max(m.diagScroll-4, 0)
	case "pgdown":
		m.diagScroll = m.clampDiagScroll(m.diagScroll + 4)
	}
	return m, nil
}

func (m StatusModel) triggerDiagnose() (StatusModel, tea.Cmd) {
	if m.diagRunning {
		return m, nil
	}
	runDiag := m.deps.Status.RunDiagnose
	usageDiag := m.deps.Usage.RunDiagnose
	if runDiag == nil && usageDiag == nil {
		m.lastDiagErr = "diagnose writer unavailable"
		return m, nil
	}
	m.diagRunning = true
	m.lastDiagErr = ""
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if runDiag != nil {
			path, err := runDiag(ctx)
			return statusDiagnoseDoneMsg{path: path, err: err}
		}
		res, err := usageDiag(ctx)
		if err != nil {
			return statusDiagnoseDoneMsg{err: err}
		}
		return statusDiagnoseDoneMsg{path: res.Path, err: res.Err}
	}
}

func (m StatusModel) forwardMouse(msg tea.MouseMsg) (StatusModel, tea.Cmd) {
	if m.section == statusSecDiag {
		if mw, ok := msg.(tea.MouseWheelMsg); ok {
			switch mw.Button {
			case tea.MouseWheelUp:
				m.diagScroll = max(m.diagScroll-2, 0)
			case tea.MouseWheelDown:
				m.diagScroll = m.clampDiagScroll(m.diagScroll + 2)
			default:
			}
		}
		return m, nil
	}
	return m.forwardToActiveSection(msg)
}

func (m StatusModel) forwardToActiveSection(msg tea.Msg) (StatusModel, tea.Cmd) {
	beforeChanges, beforeTrust := m.draftMutationFingerprint()
	var cmd tea.Cmd
	switch m.section {
	case statusSecPosture:
		m.statusView, cmd = m.statusView.Update(msg)
	case statusSecDoctor:
		m.doctorView, cmd = m.doctorView.Update(msg)
	default:
	}
	afterChanges, afterTrust := m.draftMutationFingerprint()
	if afterChanges != beforeChanges || afterTrust != beforeTrust {
		m.Refresh()
	}
	return m, cmd
}

func (m *StatusModel) syncChildSizes() {
	maxW := max(m.width, 20)
	maxH := max(m.height, 4)
	top, _, availH := m.sectionLayout(maxW, maxH)
	_ = top
	m.statusView.SetSize(maxW, availH)
	m.doctorView.SetSize(maxW, availH)
}

func (m StatusModel) sectionLayout(maxW, maxH int) (top []string, showScope bool, availH int) {
	docN := m.AlertCount()
	docFull := "Health & Doctor"
	docCompact := "Doctor"
	docTight := "Doc"
	if docN > 0 {
		docFull = fmt.Sprintf("Health & Doctor (%d)", docN)
		docCompact = fmt.Sprintf("Doctor (%d)", docN)
		docTight = fmt.Sprintf("Doc(%d)", docN)
	}

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"Posture & Live", docFull, "Diagnostics"},
		CompactNames: []string{"Posture", docCompact, "Diag"},
		TightNames:   []string{"Post", docTight, "Diag"},
		Active:       int(m.section),
		Hints:        []string{"([/] switch)"},
		MinPrefixW:   80,
	}, maxW)
	top = append(top, pills)

	if maxH >= 8 && m.draft != nil {
		scopeZone := ""
		if zone.DefaultManager != nil && maxW >= 24 {
			scopeZone = m.ScopeZoneID()
		}
		scopeBar := renderScopeBar(m.theme, "Scope", m.draft.EffectiveScope(), scopeZone, maxW)
		top = append(top, splitAllLines([]string{scopeBar})...)
	}

	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		if b != "" {
			top = append(top, splitAllLines([]string{b})...)
		}
	} else if m.infoMsg != "" {
		for _, wl := range wrapStringClean(tui.SanitizeText(m.infoMsg), maxW) {
			top = append(top, m.theme.StatusInfo.Render(wl))
		}
	}

	availH = max(maxH-len(top), 1)
	return top, maxH >= 8, availH
}

// View renders Tab 5 within width x height.
func (m StatusModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	top, _, availH := m.sectionLayout(maxW, maxH)
	if len(top) >= maxH {
		top = top[:max(maxH-1, 1)]
		availH = max(maxH-len(top), 1)
	}

	var bodyLines []string
	switch m.section {
	case statusSecPosture:
		sv := m.statusView
		sv.SetSize(maxW, availH)
		rendered := sv.View(maxW, availH)
		if rendered != "" {
			bodyLines = strings.Split(rendered, "\n")
		}
	case statusSecDoctor:
		dv := m.doctorView
		dv.SetSize(maxW, availH)
		rendered := dv.View(maxW, availH)
		if rendered != "" {
			bodyLines = strings.Split(rendered, "\n")
		}
	case statusSecDiag, statusSecCount:
		bodyLines = m.renderDiagnosticsView(maxW, availH)
	}

	out := assembleModalLines(top, bodyLines, nil, maxH)
	return strings.Join(out, "\n")
}

func (m StatusModel) clampDiagScroll(next int) int {
	maxW := max(m.width, 20)
	maxH := max(m.height, 4)
	_, _, availH := m.sectionLayout(maxW, maxH)
	footerLines := renderWrappedKeyHints(m.theme, m.diagFooterHint(maxW), maxW)
	bodyH := max(availH-1-len(footerLines), 1)
	lines := splitRenderedLines(m.buildDiagnosticsLines(maxW))
	return min(max(next, 0), max(len(lines)-bodyH, 0))
}

func (m StatusModel) diagFooterHint(maxW int) string {
	if maxW < 48 {
		return "[/]:sec  d/Enter:diag  j/k:scroll"
	}
	return "[/]:section  d/Enter:diagnose (no restart)  s:scope  j/k:scroll"
}

func (m StatusModel) renderDiagnosticsView(maxW, maxH int) []string {
	footerLines := renderWrappedKeyHints(m.theme, m.diagFooterHint(maxW), maxW)
	title := "Runtime Policy & Diagnostics"
	if maxW < 40 {
		title = "Runtime Diagnostics"
	}
	subHead := splitAllLines([]string{renderSubheadingBar(m.theme, title, "", maxW)})
	bodyH := max(maxH-len(subHead)-len(footerLines), 1)

	all := splitRenderedLines(m.buildDiagnosticsLines(maxW))
	maxOff := max(len(all)-bodyH, 0)
	off := min(max(m.diagScroll, 0), maxOff)
	vis := all[off:min(off+bodyH, len(all))]

	badge := tui.FormatScrollBadge(off, bodyH, len(all))
	finalFooter := tui.AttachScrollBadge(m.theme, footerLines, badge, maxW)
	if len(finalFooter) > len(footerLines) && bodyH > 1 {
		bodyH = max(maxH-len(subHead)-len(finalFooter), 1)
		off = min(max(m.diagScroll, 0), max(len(all)-bodyH, 0))
		vis = all[off:min(off+bodyH, len(all))]
	}
	return assembleModalLines(subHead, vis, finalFooter, maxH)
}

func (m StatusModel) buildDiagnosticsLines(maxW int) []string {
	var lines []string
	appendField := func(label, val string, valStyle lipgloss.Style) {
		prefix := "  " + label
		wrapped := wrapIndentedClean(prefix, "    ", val, maxW)
		for i, wl := range wrapped {
			if m.theme.NoColor {
				lines = append(lines, valStyle.Render(wl))
				continue
			}
			if i == 0 {
				if rest, ok := strings.CutPrefix(wl, prefix); ok {
					lines = append(lines, m.theme.Title.Render(prefix)+valStyle.Render(rest))
					continue
				}
			}
			lines = append(lines, valStyle.Render(wl))
		}
	}

	switch {
	case m.diagRunning:
		appendField("Diagnose: ", "writing redacted bundle (no restart)...", m.theme.StatusInfo)
	case m.lastDiagErr != "":
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: "Diagnose failed: " + m.lastDiagErr}.Render(m.theme, maxW)
		lines = append(lines, b)
	case m.lastDiagPath != "":
		appendField("Diagnose Bundle (0600): ", m.lastDiagPath, m.theme.StatusOK)
	}

	var hostPID, childPID, gen int
	var startTime time.Time
	var sessionID, profile, matchReason, harnessName, harnessDir, netMode string
	var sbDisabled bool
	var tierLine, driftMsg string
	var activeGuards, skippedGuards, guardOverrides, inheritedGrants, blockedEnv, credWarns, envNames, secretRefs []string

	if m.deps.HostPID > 0 {
		hostPID = m.deps.HostPID
	}
	if m.draft != nil {
		sessionID = m.draft.Baseline.AideSessionID
		profile = m.draft.Baseline.Profile
		harnessName = m.draft.EffectiveHarness()
		netMode = m.draft.EffectiveNetworkMode()
		if m.draft.Inspect != nil {
			insp := m.draft.Inspect
			eff := insp.Effective
			if insp.Meta.PID > 0 && hostPID == 0 {
				hostPID = insp.Meta.PID
			}
			childPID = insp.ChildPID
			gen = eff.Generation
			if gen == 0 {
				gen = insp.Generation
			}
			startTime = eff.StartTime
			if startTime.IsZero() && insp.Meta.StartTime > 0 {
				startTime = sessionctl.TimeFromStartTimestamp(insp.Meta.StartTime)
			}
			profile = nonEmptyStr(eff.Profile, profile)
			matchReason = eff.MatchReason
			harnessDir = eff.HarnessConfigDir
			sbDisabled = eff.SandboxDisabled
			if eff.IsolationTier != nil {
				tierLine = eff.IsolationTier.Tier
				if eff.IsolationTier.Backend != "" {
					tierLine += " (" + eff.IsolationTier.Backend
					if eff.IsolationTier.KernelABI > 0 {
						tierLine += fmt.Sprintf(", abi v%d", eff.IsolationTier.KernelABI)
					}
					tierLine += ")"
				}
				if eff.IsolationTier.Reason != "" {
					tierLine += " — " + eff.IsolationTier.Reason
				}
			}
			activeGuards = eff.ActiveGuards
			skippedGuards = eff.SkippedGuards
			guardOverrides = eff.GuardOverrides
			inheritedGrants = eff.InheritedGrants
			blockedEnv = eff.BlockedEnvVars
			credWarns = eff.CredWarnings
			envNames = eff.EnvNames
			secretRefs = eff.SecretRefNames
			driftMsg = eff.ProvisionDriftMsg
		}
	}

	uptime := "unknown"
	if !startTime.IsZero() {
		uptime = time.Since(startTime).Truncate(time.Second).String()
	}

	appendField("Session: ", nonEmptyStr(sessionID, "ephemeral"), m.theme.Text)
	appendField("PIDs: ", fmt.Sprintf("host=%d  child=%d", hostPID, childPID), m.theme.Text)
	appendField("Generation: ", fmt.Sprintf("#%d  (uptime %s)", max(gen, 1), uptime), m.theme.Text)
	appendField("Profile: ", nonEmptyStr(profile, "default")+formatMatchSuffix(matchReason), m.theme.Text)
	appendField("Harness: ", nonEmptyStr(harnessName, "unknown")+formatParenSuffix(harnessDir), m.theme.Text)
	appendField("Startup HUD: ", string(m.showInfo.EffectiveMode())+"  (w on Posture to cycle)", m.theme.Muted)

	if sbDisabled {
		appendField("Sandbox: ", "disabled", m.theme.StatusWarn)
	} else {
		appendField("Isolation Tier: ", nonEmptyStr(tierLine, "unknown"), m.theme.Text)
		appendField("Network: ", nonEmptyStr(netMode, "outbound"), m.theme.Text)
	}
	appendField("Active Guards: ", nonEmptyStr(strings.Join(activeGuards, ", "), "none"), m.theme.Text)
	if len(skippedGuards) > 0 {
		appendField("Skipped Guards: ", strings.Join(skippedGuards, "; "), m.theme.StatusWarn)
	}
	if len(guardOverrides) > 0 {
		appendField("Redirected Guards: ", strings.Join(guardOverrides, "; "), m.theme.StatusWarn)
	}
	if len(inheritedGrants) > 0 {
		appendField("Inherited Worktree Grants: ", strings.Join(inheritedGrants, ", "), m.theme.Text)
	}
	epermStyle := m.theme.Text
	if m.epermCount > 0 {
		epermStyle = m.theme.StatusWarn
	}
	appendField("Observed EPERMs: ", fmt.Sprintf("%d", m.epermCount), epermStyle)
	if len(blockedEnv) > 0 {
		appendField("Blocked Env Vars: ", strings.Join(blockedEnv, ", "), m.theme.StatusWarn)
	}
	if len(credWarns) > 0 {
		appendField("Credential Warnings: ", strings.Join(credWarns, ", "), m.theme.StatusWarn)
	}
	if driftMsg != "" {
		appendField("Provision Drift: ", driftMsg, m.theme.StatusWarn)
	}
	if len(envNames) > 0 {
		appendField("Exposed Env (names): ", strings.Join(envNames, ", "), m.theme.Muted)
	}
	if len(secretRefs) > 0 {
		appendField("Secret Refs (redacted): ", strings.Join(secretRefs, ", "), m.theme.Muted)
	}
	return lines
}

func formatMatchSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + reason + ")"
}

func formatParenSuffix(s string) string {
	if s == "" {
		return ""
	}
	return " (" + s + ")"
}
