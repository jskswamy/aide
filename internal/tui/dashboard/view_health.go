package dashboard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/doctorview"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	zone "github.com/lrstanley/bubblezone/v2"
)

type provisionLoadRun struct {
	sess    *yubikey.Session
	snap    ProvisionSnapshot
	profile string
}

type healthConfirmKind int

const (
	healthConfirmNone healthConfirmKind = iota
	healthConfirmApplySync
)

var knownMuxOrder = []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"}

// healthModel drives the Health & Sync route (`system/health`) with
// `[Health] [Sync] [Preferences & Mux]` segments scoped to activeProfile.
type healthModel struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	tab             HealthTab
	docLoaded       bool
	docLoading      bool
	syncLoaded      bool
	syncLoading     bool
	syncProfile     string
	forceSecrets    bool
	showIgnoredSync bool
	resolvedPref    string
	snap            ProvisionSnapshot
	diffView        tui.DiffView
	report          doctor.Report
	docView         doctorview.Model
	confirmKind     healthConfirmKind
	prefsSheet      tui.PropertySheet
	ykVisible       bool
	ykModal         yubikey.Modal
	errMsg          string
	infoMsg         string
	zonePrefix      string
	activeProfile   string
	width           int
	height          int
}

type editorDisabledMsg struct {
	file string
	line int
}

type doctorReloadedMsg struct {
	report doctor.Report
}

func newHealthModel(state *dashboardState, deps Deps, theme tui.Theme, embedded bool) healthModel {
	tui.EnsureZoneManager()
	ts := deps.TrustStore
	if deps.LoadProvisionPlanWithUI == nil {
		deps.LoadProvisionPlanWithUI = func(ctx context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool, ui *plugin.ClientUI) (ProvisionSnapshot, error) {
			return defaultLoadProvisionPlanWithUITrust(ctx, cwd, configDir, homeDir, profile, forceSecrets, ui, ts)
		}
	}
	if deps.ApplyProvision == nil {
		deps.ApplyProvision = defaultApplyProvision
	}
	if deps.LoadDoctor == nil {
		deps.LoadDoctor = func(ctx context.Context, cwd, configDir, homeDir string) (doctor.Report, error) {
			return defaultLoadDoctorWithTrust(ctx, cwd, configDir, homeDir, ts)
		}
	}
	if deps.RunDoctorFix == nil {
		deps.RunDoctorFix = defaultRunDoctorFix
	}
	if deps.OpenEditor == nil {
		if embedded {
			deps.OpenEditor = func(file string, line int) tea.Cmd {
				return func() tea.Msg {
					return editorDisabledMsg{file: file, line: line}
				}
			}
		} else {
			deps.OpenEditor = tui.OpenEditorCmd
		}
	}

	dv := tui.NewDiffView(theme, nil)
	dv.Wrap = true

	ps := tui.NewPropertySheet(theme)
	ps.Wrap = true
	ps.UseSubheadingBar = true

	docView := doctorview.New(doctorview.Config{
		Mode:       doctorview.ModeEmbeddedDashboard,
		Theme:      theme,
		ZonePrefix: "hlth-",
		HideHeader: true,
		CanRunDiskFix: func() error {
			if state != nil && state.stage != nil && state.stage.Dirty() {
				return fmt.Errorf("unsaved staged edits (%d): save (w) or discard before running disk fixes", len(state.stage.Diff()))
			}
			return nil
		},
		RunFix: func(ctx context.Context, f doctor.Finding) (string, int, error) {
			return deps.RunDoctorFix(ctx, f.Fix.Argv)
		},
		Reload: func(ctx context.Context) (doctor.Report, error) {
			return deps.LoadDoctor(ctx, state.cwd, state.configDir, state.homeDir)
		},
		OnOpenEditor: deps.OpenEditor,
		OnOpenRoute: func(f doctor.Finding) tea.Cmd {
			route, ok := RouteForDoctorFinding(f.ID)
			if !ok {
				return nil
			}
			targetProf := f.Profile
			return func() tea.Msg {
				return navigateRouteMsg{
					route:   route,
					focus:   FocusCanvas,
					profile: targetProf,
				}
			}
		},
		OnFixApplied: func(results []doctor.FixResult, rep doctor.Report, hasRep bool) tea.Cmd {
			return func() tea.Msg {
				return doctorFixDoneMsg{
					results: results,
					report:  rep,
					hasRep:  hasRep,
				}
			}
		},
		OnReload: func(rep doctor.Report) tea.Cmd {
			return func() tea.Msg {
				return doctorReloadedMsg{report: rep}
			}
		},
	})

	return healthModel{
		state:      state,
		deps:       deps,
		theme:      theme,
		diffView:   dv,
		docView:    docView,
		prefsSheet: ps,
		ykModal:    yubikey.NewModal(theme, "Unlocking Secrets for Sync", "Touch your YubiKey or wait..."),
		zonePrefix: "hlth-",
		width:      76,
		height:     18,
	}
}

func (m healthModel) Init(activeProfile string) tea.Cmd {
	return tea.Batch(m.loadDoctorCmd(), m.loadPlanCmd(activeProfile))
}

func (m *healthModel) EnsureLoaded(activeProfile string) tea.Cmd {
	var cmds []tea.Cmd
	if !m.docLoaded && !m.docLoading {
		cmds = append(cmds, m.loadDoctorCmd())
	}
	if (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
		cmds = append(cmds, m.loadPlanCmd(activeProfile))
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

func (m *healthModel) SyncFromState(activeProfile string) tea.Cmd {
	if m.activeProfile != "" && activeProfile != m.activeProfile {
		m.errMsg = ""
		m.infoMsg = ""
	}
	m.activeProfile = activeProfile
	m.docView.SetActiveProfile(activeProfile)
	m.resolvedPref = config.DefaultPrefixKey
	cfg := m.state.baselineConfig()
	if cfg != nil {
		if rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd)); err == nil && rc != nil {
			m.resolvedPref = nonEmpty(rc.Preferences.Prefix, config.DefaultPrefixKey)
		} else {
			pref := config.ResolvePreferences(cfg.Preferences, nil)
			m.resolvedPref = nonEmpty(pref.Prefix, config.DefaultPrefixKey)
		}
	}
	m.syncPrefsSheet()
	if activeProfile != "" && activeProfile != m.syncProfile && (m.tab == HealthTabSync || m.syncLoaded) {
		return m.loadPlanCmd(activeProfile)
	}
	return nil
}

func (m *healthModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	bodyH := max(m.height-9, 3)
	m.diffView.SetSize(m.width, bodyH)
	m.docView.SetSize(m.width, max(m.height-5, 2))
	m.ykModal.SetSize(m.width, m.height)
}

func (m healthModel) IsCapturingInput() bool {
	if m.confirmKind != healthConfirmNone || m.ykVisible {
		return true
	}
	switch m.tab {
	case HealthTabDoctor:
		return m.docView.IsCapturingInput()
	case HealthTabPrefs:
		return m.prefsSheet.IsEditing()
	case HealthTabSync, healthTabCount:
		return false
	default:
		return false
	}
}

func (m *healthModel) HandleEsc() bool {
	if m.confirmKind != healthConfirmNone {
		m.confirmKind = healthConfirmNone
		return true
	}
	if m.tab == HealthTabDoctor && m.docView.HandleEsc() {
		return true
	}
	if m.tab == HealthTabPrefs && m.prefsSheet.IsEditing() {
		var cmd tea.Cmd
		m.prefsSheet, cmd = m.prefsSheet.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		_ = cmd
		return true
	}
	return false
}

func (m *healthModel) syncPrefsSheet() {
	m.prefsSheet.SetPathContext(m.state.homeDir, m.state.cwd)
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.prefsSheet.SetRows(nil)
		return
	}
	ro := m.state.isReadOnly()

	var pref config.Preferences
	if cfg.Preferences != nil {
		pref = *cfg.Preferences
	}
	showInfo := string(pref.ShowInfo.EffectiveMode())
	launchpadLayout := pref.EffectiveLaunchpadLayout()
	promptGW := pref.PromptGateway != nil && *pref.PromptGateway

	var slOrder string
	if cfg.Statusline != nil && len(cfg.Statusline.Order) > 0 {
		slOrder = strings.Join(cfg.Statusline.Order, ", ")
	}
	slEnabled := true
	if cfg.Statusline != nil && cfg.Statusline.Enabled != nil {
		slEnabled = *cfg.Statusline.Enabled
	}

	validatePrefChange := func(mutateFn func(*config.Preferences)) error {
		return m.state.mutateStage(func(draft *config.Config) error {
			next := &config.Preferences{}
			if draft.Preferences != nil {
				copied := *draft.Preferences
				if draft.Preferences.Bindings != nil {
					bCopy := *draft.Preferences.Bindings
					copied.Bindings = &bCopy
				}
				next = &copied
			}
			mutateFn(next)
			if err := next.Validate(); err != nil {
				return err
			}
			draft.Preferences = next
			return nil
		})
	}

	rows := []tui.PropertyRow{
		{ID: "hl-hdr-keys", Kind: tui.RowSubheader, Label: "Session Shortcuts & Behavior"},
		{
			ID:          "hl-prefix",
			Kind:        tui.RowText,
			Label:       "Prefix Shortcut",
			Value:       pref.Prefix,
			Placeholder: config.DefaultPrefixKey + " (or none)",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				trimmed := strings.TrimSpace(val)
				return validatePrefChange(func(p *config.Preferences) {
					p.Prefix = trimmed
				})
			},
		},
		{
			ID:          "hl-tuikey",
			Kind:        tui.RowText,
			Label:       "Quick Menu Hotkey",
			Value:       pref.TUIKey,
			Placeholder: config.DefaultTUIKey + " (e.g. ctrl+])",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				trimmed := strings.TrimSpace(val)
				return validatePrefChange(func(p *config.Preferences) {
					p.TUIKey = trimmed
				})
			},
		},
		{
			ID:          "hl-reloadkey",
			Kind:        tui.RowText,
			Label:       "Silent Reload Hotkey",
			Value:       pref.ReloadKey,
			Placeholder: config.DefaultReloadKey + " (empty clears)",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				trimmed := strings.TrimSpace(val)
				return validatePrefChange(func(p *config.Preferences) {
					p.ReloadKey = trimmed
				})
			},
		},
		{
			ID:       "hl-yolo",
			Kind:     tui.RowCycle,
			Label:    "Global Default Approval",
			Value:    globalApprovalModeLabel(pref.Yolo),
			Options:  []string{globalApprovalDefault, globalApprovalExplicit, approvalAutonomous},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return validatePrefChange(func(p *config.Preferences) {
					switch val {
					case approvalAutonomous:
						t := true
						p.Yolo = &t
					case globalApprovalExplicit:
						f := false
						p.Yolo = &f
					default:
						p.Yolo = nil
					}
				})
			},
		},
		{
			ID:       "hl-hswitch",
			Kind:     tui.RowCycle,
			Label:    "Agent Switch Mode",
			Value:    nonEmpty(pref.HarnessSwitch, config.HarnessSwitchTransfer),
			Options:  []string{config.HarnessSwitchTransfer, config.HarnessSwitchFresh},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return validatePrefChange(func(p *config.Preferences) {
					p.HarnessSwitch = val
				})
			},
		},
		{
			ID:       "hl-promptgw",
			Kind:     tui.RowToggle,
			Label:    "Ask Provider on Launch",
			BoolVal:  promptGW,
			ReadOnly: ro,
			OnToggle: func(val bool) error {
				return validatePrefChange(func(p *config.Preferences) {
					if !val {
						p.PromptGateway = nil
					} else {
						t := true
						p.PromptGateway = &t
					}
				})
			},
		},
		{
			ID:       "hl-showinfo",
			Kind:     tui.RowCycle,
			Label:    "Show Startup Summary",
			Value:    showInfo,
			Options:  []string{string(config.ShowInfoAlways), string(config.ShowInfoWarnings), string(config.ShowInfoOff)},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return validatePrefChange(func(p *config.Preferences) {
					p.ShowInfo = config.ShowInfoModePtr(config.ShowInfoMode(val))
				})
			},
		},
		{
			ID:       "hl-launchpad-layout",
			Kind:     tui.RowCycle,
			Label:    "Launchpad Layout",
			Value:    launchpadLayout,
			Options:  []string{config.LaunchpadLayoutCentered, config.LaunchpadLayoutInline, config.LaunchpadLayoutFullscreen},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return validatePrefChange(func(p *config.Preferences) {
					p.LaunchpadLayout = val
				})
			},
		},
		{
			ID:       "hl-sl-enabled",
			Kind:     tui.RowToggle,
			Label:    "Enable Native Statusline",
			BoolVal:  slEnabled,
			ReadOnly: ro,
			OnToggle: func(val bool) error {
				return m.state.mutateStage(func(draft *config.Config) error {
					if draft.Statusline == nil {
						draft.Statusline = &config.StatuslineConfig{}
					}
					v := val
					draft.Statusline.Enabled = &v
					return nil
				})
			},
		},
		{
			ID:          "hl-sl-order",
			Kind:        tui.RowText,
			Label:       "Statusline Modules",
			Value:       slOrder,
			Placeholder: "sandbox, network, caps, trust, context",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				return m.state.mutateStage(func(draft *config.Config) error {
					var nextOrder []string
					for _, part := range strings.Split(val, ",") {
						t := strings.TrimSpace(part)
						if t != "" {
							nextOrder = append(nextOrder, t)
						}
					}
					if len(nextOrder) == 0 {
						if draft.Statusline != nil {
							draft.Statusline.Order = nil
						}
						return nil
					}
					if draft.Statusline == nil {
						draft.Statusline = &config.StatuslineConfig{}
					}
					draft.Statusline.Order = nextOrder
					return nil
				})
			},
		},
		{ID: "hl-hdr-mux", Kind: tui.RowSubheader, Label: "Terminal Multiplexer Integrations"},
	}

	muxNames := slices.Clone(knownMuxOrder)
	for _, extra := range slices.Sorted(maps.Keys(cfg.Mux)) {
		if !slices.Contains(muxNames, extra) {
			muxNames = append(muxNames, extra)
		}
	}
	for _, name := range muxNames {
		muxName := name
		mc := cfg.Mux[muxName]
		stateVal := "Default"
		if mc.Enabled != nil {
			if *mc.Enabled {
				stateVal = "Enabled"
			} else {
				stateVal = "Disabled"
			}
		}
		rows = append(rows,
			tui.PropertyRow{
				ID:       "hl-mux-en-" + muxName,
				Kind:     tui.RowCycle,
				Label:    muxName + " Integration",
				Value:    stateVal,
				Options:  []string{"Default", "Enabled", "Disabled"},
				ReadOnly: ro,
				OnCycle: func(val string) error {
					return m.mutateMuxEntry(muxName, func(entry *config.MuxIntegrationConfig) {
						switch val {
						case "Enabled":
							t := true
							entry.Enabled = &t
						case "Disabled":
							f := false
							entry.Enabled = &f
						default:
							entry.Enabled = nil
						}
					})
				},
			},
			tui.PropertyRow{
				ID:          "hl-mux-pre-" + muxName,
				Kind:        tui.RowText,
				Label:       muxName + " Prefix",
				Value:       mc.Prefix,
				Placeholder: nonEmpty(pref.Prefix, config.DefaultPrefixKey) + " (inherits global prefix)",
				ReadOnly:    ro,
				OnSubmit: func(val string) error {
					return m.mutateMuxEntry(muxName, func(entry *config.MuxIntegrationConfig) {
						entry.Prefix = strings.TrimSpace(val)
					})
				},
			},
		)
	}
	m.prefsSheet.SetRows(rows)
}

func (m *healthModel) mutateMuxEntry(muxName string, fn func(*config.MuxIntegrationConfig)) error {
	return m.state.mutateStage(func(draft *config.Config) error {
		clone := draft.Clone()
		if clone.Mux == nil {
			clone.Mux = map[string]config.MuxIntegrationConfig{}
		}
		entry := clone.Mux[muxName]
		fn(&entry)
		if entry.Enabled == nil && entry.Resume == nil && entry.Actions == nil && entry.Prefix == "" && isZeroKeyBindings(entry.Keys) {
			delete(clone.Mux, muxName)
			if len(clone.Mux) == 0 {
				clone.Mux = nil
			}
		} else {
			clone.Mux[muxName] = entry
		}
		if err := clone.ValidateMux(); err != nil {
			return err
		}
		draft.Mux = clone.Mux
		return nil
	})
}

func isZeroKeyBindings(k config.KeyBindings) bool {
	return k.Menu == "" && k.Capabilities == "" && k.Sandbox == "" && k.Gateway == "" &&
		k.Harness == "" && k.Diagnostics == "" && k.Info == "" && k.Reload == "" && k.Config == ""
}

func (m healthModel) Update(msg tea.Msg, activeProfile string) (healthModel, tea.Cmd) {
	if m.activeProfile != activeProfile {
		m.activeProfile = activeProfile
		m.docView.SetActiveProfile(activeProfile)
	}

	if doctorview.IsDoctorMsg(msg) {
		var cmd tea.Cmd
		m.docView, cmd = m.docView.Update(msg)
		m.report = m.docView.Report()
		m.docLoaded = true
		m.docLoading = false
		return m, cmd
	}

	switch msg := msg.(type) {
	case yubikey.PromptMsg:
		if m.state == nil || m.state.provRun == nil || msg.Session != m.state.provRun.sess {
			return m, nil
		}
		m.ykVisible = true
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.state == nil || m.state.provRun == nil || msg.Session != m.state.provRun.sess {
			return m, nil
		}
		m.ykVisible = true
		m.ykModal.HandleEvent(msg.Event)
		return m, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.state == nil || m.state.provRun == nil || msg.Session != m.state.provRun.sess {
			return m, nil
		}
		snap := m.state.provRun.snap
		m.state.provRun = nil
		m.ykVisible = false
		m.ykModal.Reset()
		err := msg.Err
		if errors.Is(err, yubikey.ErrCancelled) {
			err = errors.New("sync secret unlock cancelled")
		}
		return m, func() tea.Msg {
			return provisionLoadedMsg{snap: snap, err: err}
		}

	case provisionLoadedMsg:
		m.syncLoaded = true
		m.syncLoading = false
		m.ykVisible = false
		m.ykModal.Reset()
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.snap = ProvisionSnapshot{}
			m.diffView.SetLines(nil)
			return m, nil
		}
		m.snap = msg.snap
		m.syncProfile = msg.snap.ProfileName
		m.refreshSyncDiffLines()
		return m, nil

	case provisionAppliedMsg:
		m.syncLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Sync applied to %s: %d performed, %d skipped", activeProfile, msg.res.Performed, msg.res.Skipped)
		return m, m.loadPlanCmd(activeProfile)

	case editorDisabledMsg:
		loc := tui.SanitizeText(msg.file)
		if msg.line > 0 {
			loc = fmt.Sprintf("%s:%d", loc, msg.line)
		}
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Edit %s outside the active session, then press r to recheck", loc)
		return m, nil

	case doctorLoadedMsg:
		m.docLoaded = true
		m.docLoading = false
		m.docView.SetLoading(false)
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		m.report = msg.report
		m.docView.SetReport(msg.report)
		if msg.recent != nil {
			m.docView.SetRecentDiagnose(msg.recent)
		}
		return m, nil

	case doctorFixDoneMsg:
		m.docLoading = false
		m.docView.SetLoading(false)
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.errMsg = ""
		if msg.hasRep {
			m.report = msg.report
		}
		return m, nil

	case doctorReloadedMsg:
		m.docLoaded = true
		m.docLoading = false
		m.docView.SetLoading(false)
		m.errMsg = ""
		m.report = msg.report
		return m, nil
	}

	if m.ykVisible && m.state != nil && m.state.provRun != nil {
		var cmd tea.Cmd
		m.ykModal, cmd = m.ykModal.Update(msg, m.state.provRun.sess)
		return m, cmd
	}

	if m.tab == HealthTabPrefs && m.prefsSheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.prefsSheet, cmd = m.prefsSheet.Update(msg)
		if m.prefsSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg = ""
			_ = m.SyncFromState(activeProfile)
		}
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if m.confirmKind != healthConfirmNone {
			return m, nil
		}
		if m.tab == HealthTabDoctor && m.docView.IsConfirming() {
			var cmd tea.Cmd
			m.docView, cmd = m.docView.Update(mm)
			m.report = m.docView.Report()
			return m, cmd
		}
		if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(healthTabCount), mm); clicked {
			m.tab = HealthTab(idx)
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		}
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil && m.tab == HealthTabSync {
			if zone.Get(m.zonePrefix + "sync-secrets").InBounds(mm) {
				m.forceSecrets = !m.forceSecrets
				return m, m.loadPlanCmd(activeProfile)
			}
			if zone.Get(m.zonePrefix + "sync-refresh").InBounds(mm) {
				return m, m.loadPlanCmd(activeProfile)
			}
			if zone.Get(m.zonePrefix + "sync-apply").InBounds(mm) {
				m.beginApplySync()
				return m, nil
			}
		}
		switch m.tab {
		case HealthTabDoctor:
			var cmd tea.Cmd
			m.docView, cmd = m.docView.Update(mm)
			m.report = m.docView.Report()
			return m, cmd
		case HealthTabSync:
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(mm)
			return m, cmd
		case HealthTabPrefs:
			prevRev := m.state.stageRevision()
			var cmd tea.Cmd
			m.prefsSheet, cmd = m.prefsSheet.Update(mm)
			if m.state.stageRevision() != prevRev {
				_ = m.SyncFromState(activeProfile)
			}
			return m, cmd
		case healthTabCount:
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.tab == HealthTabDoctor {
			var cmd tea.Cmd
			m.docView, cmd = m.docView.Update(msg)
			m.report = m.docView.Report()
			return m, cmd
		}
		return m, nil
	}

	if m.confirmKind != healthConfirmNone {
		return m.updateConfirm(km, activeProfile)
	}

	if !m.IsCapturingInput() {
		switch km.String() {
		case "[":
			m.tab = (m.tab - 1 + healthTabCount) % healthTabCount
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		case "]":
			m.tab = (m.tab + 1) % healthTabCount
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		}

		if m.tab == HealthTabSync {
			switch km.String() {
			case "R", "r":
				return m, m.loadPlanCmd(activeProfile)
			case "S":
				m.forceSecrets = !m.forceSecrets
				return m, m.loadPlanCmd(activeProfile)
			case "i":
				m.showIgnoredSync = !m.showIgnoredSync
				m.refreshSyncDiffLines()
				return m, nil
			case "a":
				m.beginApplySync()
				return m, nil
			}
		}
	}

	switch m.tab {
	case HealthTabDoctor:
		var cmd tea.Cmd
		m.docView, cmd = m.docView.Update(km)
		m.report = m.docView.Report()
		return m, cmd
	case HealthTabSync:
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(km)
		return m, cmd
	case HealthTabPrefs:
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.prefsSheet, cmd = m.prefsSheet.Update(km)
		if m.prefsSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg = ""
			_ = m.SyncFromState(activeProfile)
		}
		return m, cmd
	case healthTabCount:
	}
	return m, nil
}

func (m *healthModel) beginApplySync() {
	if len(m.snap.Plan.Ops) == 0 || !m.snap.Plan.HasMutations() {
		m.infoMsg = "No mutating sync operations to apply"
		return
	}
	if m.snap.RequiresTTY {
		m.errMsg = fmt.Sprintf("agent %q plugin install requires TTY; run 'aide sync' from shell", m.snap.AgentName)
		return
	}
	m.errMsg = ""
	m.confirmKind = healthConfirmApplySync
}

func (m healthModel) updateConfirm(km tea.KeyPressMsg, _ string) (healthModel, tea.Cmd) {
	switch ks := km.String(); ks {
	case "esc":
		m.confirmKind = healthConfirmNone
		return m, nil
	case "up", "down", "pgup", "pgdown":
		if m.confirmKind == healthConfirmApplySync {
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(km)
			return m, cmd
		}
	default:
		ans := strings.ToLower(ks)
		if m.confirmKind == healthConfirmApplySync && (ans == "j" || ans == "k") {
			code := tea.KeyDown
			if ans == "k" {
				code = tea.KeyUp
			}
			var cmd tea.Cmd
			m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: code})
			return m, cmd
		}
		if m.confirmKind == healthConfirmApplySync {
			if len([]rune(ks)) != 1 {
				return m, nil
			}
			m.confirmKind = healthConfirmNone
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
		}
	}
	return m, nil
}

func (m *healthModel) loadPlanCmd(activeProfile string) tea.Cmd {
	m.syncLoading = true
	m.ykVisible = false
	m.ykModal.Reset()
	legacyFn := m.deps.LoadProvisionPlan
	uiFn := m.deps.LoadProvisionPlanWithUI
	if uiFn == nil {
		uiFn = defaultLoadProvisionPlanWithUI
	}
	cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
	profile := activeProfile
	if profile == "" {
		if cfg := m.state.baselineConfig(); cfg != nil {
			profile = cfg.DefaultContext
		}
	}
	m.syncProfile = profile
	force := m.forceSecrets

	if m.state != nil && m.state.provRun != nil && m.state.provRun.sess != nil {
		m.state.provRun.sess.Cancel()
	}
	run := &provisionLoadRun{profile: profile}
	if m.state != nil {
		m.state.provRun = run
	}
	run.sess = yubikey.Start(context.Background(), func(ctx context.Context, ui *plugin.ClientUI) error {
		opCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		var snap ProvisionSnapshot
		var err error
		if legacyFn != nil {
			snap, err = legacyFn(opCtx, cwd, cfgDir, home, profile, force)
		} else {
			snap, err = uiFn(opCtx, cwd, cfgDir, home, profile, force, ui)
		}
		run.snap = snap
		return err
	})
	return run.sess.WaitCmd()
}

func (m *healthModel) loadDoctorCmd() tea.Cmd {
	m.docLoading = true
	m.docView.SetLoading(true)
	fn := m.deps.LoadDoctor
	diagFn := m.deps.LoadRecentDiagnose
	cwd, cfgDir, home, stateDir := m.state.cwd, m.state.configDir, m.state.homeDir, m.state.stateDir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rep, err := fn(ctx, cwd, cfgDir, home)
		var rec *status.DiagnoseSummary
		if diagFn != nil {
			rec = diagFn(cwd, stateDir)
		}
		return doctorLoadedMsg{report: rep, recent: rec, err: err}
	}
}

const (
	globalApprovalDefault  = "Ask before risky actions (default)"
	globalApprovalExplicit = "Ask before risky actions (explicit)"
)

func globalApprovalModeLabel(yolo *bool) string {
	if yolo == nil {
		return globalApprovalDefault
	}
	if *yolo {
		return approvalAutonomous
	}
	return globalApprovalExplicit
}

func (m *healthModel) refreshSyncDiffLines() {
	all := m.snap.DiffLines
	if m.showIgnoredSync || len(all) == 0 {
		m.diffView.SetLines(all)
		return
	}
	ignored := 0
	var active []tui.DiffLine
	for _, dl := range all {
		if dl.Kind == tui.DiffUnchanged {
			ignored++
			continue
		}
		active = append(active, dl)
	}
	if ignored <= 3 {
		m.diffView.SetLines(all)
		return
	}
	summary := tui.DiffLine{
		Kind:    tui.DiffUnchanged,
		Section: "summary",
		Label:   fmt.Sprintf("%d unmanaged / unchanged item(s) collapsed", ignored),
		Detail:  "press i to toggle",
	}
	active = append(active, summary)
	m.diffView.SetLines(active)
}

const (
	healthSyncHints  = "R:refresh plan  i:toggle ignored  S:force decrypt secrets  a:apply sync  [/]:tab  PgUp/PgDn:scroll"
	healthPrefsHints = "←/→:cycle  Space:toggle  e/Enter:edit  w:save  [/]:tab"
)

func (m healthModel) doctorTopBlocks(maxW, maxH int, activeProfile string) []bodyBlock {
	var top []bodyBlock
	if maxH <= 12 {
		top = append(top, bodyBlock{lines: []string{tui.Truncate(m.theme.HeadingBar.Render("Health & Sync › "+nonEmpty(activeProfile, "system")), maxW)}})
	} else {
		top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Health & Sync › "+nonEmpty(activeProfile, "system"), maxW)})
		for _, sl := range wrapPathOrText("Verify keys & setup health, sync agent skills/MCP tools, and edit global shortcuts.", maxW, maxW) {
			top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(sl)}})
		}
	}

	if m.state != nil && m.state.stage != nil && m.state.stage.Dirty() && m.tab == HealthTabSync {
		n := len(m.state.stage.Diff())
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("Sync checks saved disk config — %d staged change(s) pending save (w)", n),
		}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	return top
}

func (m healthModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	maxH := max(height, 4)

	if m.tab == HealthTabDoctor && m.docView.IsConfirming() {
		var topLines []string
		if maxH <= 12 {
			topLines = append(topLines, tui.Truncate(m.theme.HeadingBar.Render("Health & Sync › "+nonEmpty(activeProfile, "system")), maxW))
		} else {
			topLines = append(topLines, renderHeadingBar(m.theme, "Health & Sync › "+nonEmpty(activeProfile, "system"), maxW)...)
		}
		docH := max(maxH-len(topLines), 2)
		docOut := m.docView.View(maxW, docH)
		out := slices.Clone(topLines)
		out = append(out, strings.Split(docOut, "\n")...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	top := m.doctorTopBlocks(maxW, maxH, activeProfile)

	if m.confirmKind != healthConfirmNone {
		var topLines []string
		for _, tb := range top {
			topLines = append(topLines, tb.lines...)
		}
		return strings.Join(m.renderPinnedConfirm(topLines, maxW, maxH), "\n")
	}

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"Health", "Sync", "Preferences & Mux"},
		CompactNames: []string{"Health", "Sync", "Prefs & Mux"},
		TightNames:   []string{"Hlth", "Sync", "Pref"},
		Active:       int(m.tab),
		Hints:        []string{"([/])"},
	}, maxW)
	top = append(top, bodyBlock{lines: []string{pills}})

	switch m.tab {
	case HealthTabDoctor:
		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		docH := max(maxH-len(out), 2)
		docOut := m.docView.View(maxW, docH)
		if docOut != "" {
			out = append(out, strings.Split(docOut, "\n")...)
		}
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")

	case HealthTabSync:
		secText := "[Decrypt secrets: auto (S)]"
		if m.forceSecrets {
			secText = "[Decrypt secrets: forced (S)]"
		}
		refText := "[Refresh Plan (R)]"
		applyText := "[Apply Sync (a)]"
		secBtn := m.theme.KeyBadge.Render(secText)
		refBtn := m.theme.KeyBadge.Render(refText)
		applyBtn := m.theme.StatusInfo.Render(applyText)
		if m.theme.NoColor {
			secBtn = secText
			refBtn = refText
			applyBtn = applyText
		}
		if zone.DefaultManager != nil {
			secBtn = zone.Mark(m.zonePrefix+"sync-secrets", secBtn)
			refBtn = zone.Mark(m.zonePrefix+"sync-refresh", refBtn)
			applyBtn = zone.Mark(m.zonePrefix+"sync-apply", applyBtn)
		}
		targetText := fmt.Sprintf("Target: %s", nonEmpty(m.snap.ProfileName, activeProfile))
		btns := secBtn + " " + refBtn + " " + applyBtn
		if lipgloss.Width(targetText)+2+lipgloss.Width(btns) <= maxW {
			top = append(top, bodyBlock{lines: []string{joinLR(targetText, btns, maxW)}})
		} else {
			for _, tl := range wrapPathOrText(targetText, maxW, maxW) {
				top = append(top, bodyBlock{lines: []string{m.theme.Text.Render(tl)}})
			}
			for _, bl := range wrapButtons([]string{secBtn, refBtn, applyBtn}, "  ", maxW) {
				top = append(top, bodyBlock{lines: []string{bl}})
			}
		}
		top = append(top, bodyBlock{lines: renderSubheadingBar(m.theme, "Sync Plan", maxW)})

		footerLines := renderKeyHintsWrapped(m.theme, healthSyncHints, maxW)
		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		bodyH := max(maxH-len(out)-len(footerLines), 2)
		finalFooter := footerLines
		if m.syncLoading {
			out = append(out, m.theme.Muted.Render("  computing sync plan..."))
		} else {
			dv := m.diffView
			dv.Wrap = true
			dv.SetSize(maxW, bodyH)
			finalFooter = tui.AttachScrollBadge(m.theme, footerLines, dv.ScrollIndicator(), maxW)
			if len(finalFooter) > len(footerLines) && bodyH > 2 {
				bodyH = max(maxH-len(out)-len(finalFooter), 2)
				dv.SetSize(maxW, bodyH)
				finalFooter = tui.AttachScrollBadge(m.theme, footerLines, dv.ScrollIndicator(), maxW)
			}
			if dvOut := dv.View(); dvOut != "" {
				out = append(out, strings.Split(dvOut, "\n")...)
			}
		}
		for len(out) < maxH-len(finalFooter) {
			out = append(out, "")
		}
		out = append(out, finalFooter...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")

	case HealthTabPrefs:
		footerLines := renderKeyHintsWrapped(m.theme, healthPrefsHints, maxW)
		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		bodyH := max(maxH-len(out)-len(footerLines), 3)
		sheetOut := m.prefsSheet.View(maxW, bodyH)
		if sheetOut != "" {
			out = append(out, strings.Split(sheetOut, "\n")...)
		}
		for len(out) < maxH-len(footerLines) {
			out = append(out, "")
		}
		out = append(out, footerLines...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")

	case healthTabCount:
	}

	return renderScrollableFrame(top, nil, healthSyncHints, scrollState{}, maxW, maxH, m.theme)
}

func (m healthModel) renderPinnedConfirm(topLines []string, maxW, maxH int) []string {
	if m.confirmKind == healthConfirmApplySync {
		banner := tui.Banner{
			Level:   tui.BannerAction,
			Prefix:  "?",
			Message: fmt.Sprintf("Apply sync plan for profile %q (%d ops)?", m.snap.ProfileName, len(m.snap.Plan.Ops)),
			Hint:    "y:confirm  n/Esc:cancel",
		}.Render(m.theme, maxW)
		bannerLines := strings.Split(banner, "\n")
		head := append([]string(nil), topLines...)
		head = append(head, bannerLines...)
		head = append(head, tui.RenderDivider(m.theme, maxW))
		availDiff := max(maxH-len(head), 2)
		dv := m.diffView
		dv.Wrap = true
		dv.SetSize(maxW, availDiff)
		head = append(head, strings.Split(dv.View(), "\n")...)
		if len(head) > maxH {
			return head[:maxH]
		}
		return head
	}
	return topLines
}

func defaultLoadProvisionPlanWithUI(ctx context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool, ui *plugin.ClientUI) (ProvisionSnapshot, error) {
	return defaultLoadProvisionPlanWithUITrust(ctx, cwd, configDir, homeDir, profile, forceSecrets, ui, nil)
}

func defaultLoadProvisionPlanWithUITrust(_ context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool, ui *plugin.ClientUI, trustStore *trust.Store) (ProvisionSnapshot, error) {
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		return ProvisionSnapshot{}, err
	}
	cfg.GateProjectOverride(trustStore)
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
		envMap[k] = fsutil.ExpandHome(v, homeDir)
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
	if err := provision.ResolveMCPSecretsForSyncWithUI(cfgPath, cwd, profile, ctxCfg, &desired, installed, managedCtx, forceSecrets, ui); err != nil {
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

func defaultLoadDoctorWithTrust(_ context.Context, cwd, configDir, _ string, trustStore *trust.Store) (doctor.Report, error) {
	insideSandbox := os.Getenv("AIDE_SANDBOX") == "on"
	cfg, err := config.LoadQuiet(configDir, cwd)
	if err != nil {
		dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
		r := doctor.NewReport("", dir, []doctor.Finding{{
			ID:       "config.load-failed",
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("the config does not load: %v", err),
			Fix:      doctor.Fix{Steps: []string{"Run aide validate or open Onboarding (1) to initialize"}},
		}})
		r.InsideSandbox = insideSandbox
		return r, nil
	}
	cfg.GateProjectOverride(trustStore)
	dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
	r := doctor.NewReport("", dir, doctor.ConfigChecks(cfg, exec.LookPath))
	r.InsideSandbox = insideSandbox
	return r, nil
}

func defaultRunDoctorFix(ctx context.Context, argv []string) (string, int, error) {
	return doctor.RunFixCommand(ctx, argv)
}
