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
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/tui"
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
	healthConfirmSingleFix
	healthConfirmAllFixes
	healthConfirmAllSafeFixes
)

var knownMuxOrder = []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"}

// healthModel drives the Health & Sync route (`system/health`) with
// `[Health] [Sync] [Preferences & Mux]` segments scoped to activeProfile.
type healthModel struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	tab           HealthTab
	docLoaded     bool
	docLoading    bool
	syncLoaded      bool
	syncLoading     bool
	syncProfile     string
	forceSecrets    bool
	showIgnoredSync bool
	resolvedPref    string
	snap          ProvisionSnapshot
	diffView      tui.DiffView
	report        doctor.Report
	filteredDoc   []doctor.Finding
	findingList   tui.FilterList
	docScroll     scrollState
	fixQueue      []doctor.Finding
	fixResults    []doctor.FixResult
	confirmKind   healthConfirmKind
	confirmIdx    int
	skippedWiden  int
	prefsSheet    tui.PropertySheet
	ykVisible     bool
	ykModal       yubikey.Modal
	errMsg        string
	infoMsg       string
	zonePrefix    string
	activeProfile string
	width         int
	height        int
}

func newHealthModel(state *dashboardState, deps Deps, theme tui.Theme) healthModel {
	tui.EnsureZoneManager()
	if deps.LoadProvisionPlanWithUI == nil {
		deps.LoadProvisionPlanWithUI = defaultLoadProvisionPlanWithUI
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

	fl := tui.NewFilterList(theme, nil)
	fl.EmptyText = "(no health issues for this profile)"

	dv := tui.NewDiffView(theme, nil)
	dv.Wrap = true

	ps := tui.NewPropertySheet(theme)
	ps.Wrap = true
	ps.UseSubheadingBar = true

	return healthModel{
		state:       state,
		deps:        deps,
		theme:       theme,
		diffView:    dv,
		findingList: fl,
		prefsSheet:  ps,
		ykModal:     yubikey.NewModal(theme, "Unlocking Secrets for Sync", "Touch your YubiKey or wait..."),
		zonePrefix:  "hlth-",
		width:       76,
		height:      18,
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
		m.docScroll.reset()
	}
	m.activeProfile = activeProfile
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
	m.syncFindingsList(activeProfile)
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
	m.findingList.SetSize(m.width, max(bodyH-4, 2))
	m.ykModal.SetSize(m.width, m.height)
}

func (m healthModel) IsCapturingInput() bool {
	if m.confirmKind != healthConfirmNone || m.ykVisible {
		return true
	}
	switch m.tab {
	case HealthTabDoctor:
		return m.findingList.IsFiltering()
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
		m.fixQueue = nil
		m.confirmIdx = 0
		return true
	}
	if m.tab == HealthTabDoctor && (m.findingList.IsFiltering() || m.findingList.FilterValue() != "") {
		m.findingList.ClearFilter()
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

func (m *healthModel) syncFindingsList(activeProfile string) {
	m.filteredDoc = m.filteredDoc[:0]
	var items []tui.ListItem
	for _, f := range m.report.Findings {
		if f.Profile != "" && activeProfile != "" && f.Profile != activeProfile {
			continue
		}
		idx := len(m.filteredDoc)
		m.filteredDoc = append(m.filteredDoc, f)
		var badges []string
		badges = append(badges, string(f.Severity))
		if len(f.Fix.Argv) > 0 {
			badges = append(badges, "auto-fix")
		}
		if _, canJump := RouteForDoctorFinding(f.ID); canJump {
			badges = append(badges, "open")
		}
		desc := ""
		if f.Subject != "" && f.Subject != activeProfile && !strings.EqualFold(f.Subject, f.Message) && !strings.Contains(f.Message, f.Subject) {
			desc = f.Subject
		}
		items = append(items, tui.ListItem{
			ID:          fmt.Sprintf("%d", idx),
			Title:       f.Message,
			Description: desc,
			Badge:       strings.Join(badges, " · "),
		})
	}
	m.findingList.SetItems(items)
}

func (m healthModel) selectedFinding() (doctor.Finding, bool) {
	it, ok := m.findingList.SelectedItem()
	if !ok {
		return doctor.Finding{}, false
	}
	var idx int
	if _, err := fmt.Sscanf(it.ID, "%d", &idx); err != nil {
		return doctor.Finding{}, false
	}
	if idx < 0 || idx >= len(m.filteredDoc) {
		return doctor.Finding{}, false
	}
	return m.filteredDoc[idx], true
}

func (m healthModel) scopedIssueCounts(activeProfile string) (errs, warns, tips int) {
	for _, f := range m.report.Findings {
		if f.Profile != "" && activeProfile != "" && f.Profile != activeProfile {
			continue
		}
		switch f.Severity {
		case doctor.SeverityError:
			errs++
		case doctor.SeverityWarning:
			warns++
		case doctor.SeverityTip:
			tips++
		}
	}
	return errs, warns, tips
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
	m.activeProfile = activeProfile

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

	case doctorLoadedMsg:
		m.docLoaded = true
		m.docLoading = false
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			return m, nil
		}
		m.report = msg.report
		m.syncFindingsList(activeProfile)
		return m, nil

	case doctorFixDoneMsg:
		m.docLoading = false
		if msg.confirmKind == healthConfirmAllFixes && msg.idx > 0 {
			m.fixResults = append(m.fixResults, msg.results...)
		} else {
			m.fixResults = msg.results
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.confirmKind = healthConfirmNone
			m.fixQueue = nil
			m.confirmIdx = 0
			m.skippedWiden = 0
			return m, nil
		}
		m.errMsg = ""
		m.report = msg.report
		m.syncFindingsList(activeProfile)
		ran, failed := 0, 0
		for _, r := range m.fixResults {
			if r.Status == "failed" {
				failed++
			} else {
				ran++
			}
		}
		switch msg.confirmKind {
		case healthConfirmAllFixes:
			if rerr := doctor.FixRefusal(m.report); rerr != nil {
				m.errMsg = rerr.Error()
				m.confirmKind = healthConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				m.skippedWiden = 0
				return m, nil
			}
			for nextIdx := msg.idx + 1; nextIdx < len(msg.queue); nextIdx++ {
				if findingStillApplicable(m.report.Findings, msg.queue[nextIdx]) {
					m.fixQueue = msg.queue
					m.confirmIdx = nextIdx
					m.confirmKind = healthConfirmAllFixes
					return m, nil
				}
			}
			m.confirmKind = healthConfirmNone
			m.fixQueue = nil
			m.confirmIdx = 0
			m.skippedWiden = 0
			m.infoMsg = fmt.Sprintf("Health fix-all complete (%d fix(es) run)", len(m.fixResults))
		case healthConfirmAllSafeFixes, healthConfirmSingleFix:
			m.confirmKind = healthConfirmNone
			m.fixQueue = nil
			m.confirmIdx = 0
			m.skippedWiden = 0
			if failed > 0 {
				m.errMsg = fmt.Sprintf("%d fix(es) ran, %d failed", ran, failed)
			} else if ran > 0 {
				m.infoMsg = fmt.Sprintf("Applied %d fix(es)", ran)
			}
		default:
		}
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
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && m.tab == HealthTabDoctor && !m.findingList.IsFiltering() {
			blocks := renderWrappedListBlocks(m.findingList, m.theme, m.zonePrefix, max(m.width, 16), false)
			total, _, _, _ := measureBlocks(blocks)
			visH := m.doctorListVisH(activeProfile)
			switch mw.Button {
			case tea.MouseWheelUp:
				m.docScroll.scrollBy(-2, total, visH)
			case tea.MouseWheelDown:
				m.docScroll.scrollBy(2, total, visH)
			default:
			}
			return m, nil
		}
		if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(healthTabCount), mm); clicked {
			m.tab = HealthTab(idx)
			m.docScroll.reset()
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		}
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			if m.tab == HealthTabDoctor && zone.Get(m.zonePrefix+"jump").InBounds(mm) {
				if cmd := m.jumpToSelectedFinding(); cmd != nil {
					return m, cmd
				}
				return m, nil
			}
			if m.tab == HealthTabDoctor {
				if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.findingList.FilteredItems()), mm); hit {
					m.findingList.SetCursor(idx)
					m.syncDocScroll()
					return m, nil
				}
			}
			if m.tab == HealthTabSync {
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
		}
		switch m.tab {
		case HealthTabDoctor:
			var cmd tea.Cmd
			m.findingList, _, cmd = m.findingList.Update(mm)
			m.syncDocScroll()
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
		if m.tab == HealthTabDoctor && m.findingList.IsFiltering() {
			var cmd tea.Cmd
			m.findingList, _, cmd = m.findingList.Update(msg)
			m.syncDocScroll()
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
			m.docScroll.reset()
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		case "]":
			m.tab = (m.tab + 1) % healthTabCount
			m.docScroll.reset()
			if m.tab == HealthTabSync && (!m.syncLoaded || m.syncProfile != activeProfile) && !m.syncLoading {
				return m, m.loadPlanCmd(activeProfile)
			}
			return m, nil
		}

		switch m.tab {
		case HealthTabDoctor:
			switch km.String() {
			case "r", "R":
				return m, m.loadDoctorCmd()
			case "enter", "g":
				if cmd := m.jumpToSelectedFinding(); cmd != nil {
					return m, cmd
				}
				if km.String() == "enter" {
					return m.promptSingleFix()
				}
				return m, nil
			case "x", "f":
				return m.promptSingleFix()
			case "F":
				return m.promptAllSafeFixes(activeProfile)
			case "X":
				return m.promptAllFixes(activeProfile)
			case "pgup", "ctrl+u":
				blocks := renderWrappedListBlocks(m.findingList, m.theme, m.zonePrefix, max(m.width, 16), false)
				total, _, _, _ := measureBlocks(blocks)
				visH := m.doctorListVisH(activeProfile)
				m.docScroll.scrollBy(-max(visH/2, 2), total, visH)
				return m, nil
			case "pgdown", "ctrl+d":
				blocks := renderWrappedListBlocks(m.findingList, m.theme, m.zonePrefix, max(m.width, 16), false)
				total, _, _, _ := measureBlocks(blocks)
				visH := m.doctorListVisH(activeProfile)
				m.docScroll.scrollBy(max(visH/2, 2), total, visH)
				return m, nil
			}
		case HealthTabSync:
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
		case HealthTabPrefs, healthTabCount:
		}
	}

	switch m.tab {
	case HealthTabDoctor:
		var cmd tea.Cmd
		m.findingList, _, cmd = m.findingList.Update(km)
		m.syncDocScroll()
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

func (m healthModel) jumpToSelectedFinding() tea.Cmd {
	f, ok := m.selectedFinding()
	if !ok {
		return nil
	}
	if route, canJump := RouteForDoctorFinding(f.ID); canJump {
		return func() tea.Msg {
			return navigateRouteMsg{route: route, focus: FocusCanvas}
		}
	}
	return nil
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

func (m healthModel) canRunDiskFix() error {
	if m.state != nil && m.state.stage != nil && m.state.stage.Dirty() {
		return fmt.Errorf("unsaved staged edits (%d): save (w) or discard before running disk fixes", len(m.state.stage.Diff()))
	}
	return doctor.FixRefusal(m.report)
}

func (m healthModel) promptSingleFix() (healthModel, tea.Cmd) {
	if err := m.canRunDiskFix(); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	f, ok := m.selectedFinding()
	if !ok {
		return m, nil
	}
	if len(f.Fix.Argv) == 0 {
		m.errMsg = "selected check has manual steps only (press Enter or g to open its settings page)"
		return m, nil
	}
	m.errMsg = ""
	m.fixResults = nil
	m.fixQueue = []doctor.Finding{f}
	m.confirmIdx = 0
	m.skippedWiden = 0
	m.confirmKind = healthConfirmSingleFix
	return m, nil
}

func (m healthModel) promptAllSafeFixes(activeProfile string) (healthModel, tea.Cmd) {
	if err := m.canRunDiskFix(); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	var queue []doctor.Finding
	skipped := 0
	for _, f := range m.report.Findings {
		if f.Profile != "" && activeProfile != "" && f.Profile != activeProfile {
			continue
		}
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
			m.infoMsg = "No findings for this profile have safe automated fix commands"
		}
		return m, nil
	}
	m.errMsg = ""
	m.fixResults = nil
	m.fixQueue = queue
	m.confirmIdx = 0
	m.skippedWiden = skipped
	m.confirmKind = healthConfirmAllSafeFixes
	return m, nil
}

func (m healthModel) promptAllFixes(activeProfile string) (healthModel, tea.Cmd) {
	if err := m.canRunDiskFix(); err != nil {
		m.errMsg = err.Error()
		return m, nil
	}
	var queue []doctor.Finding
	for _, f := range m.report.Findings {
		if f.Profile != "" && activeProfile != "" && f.Profile != activeProfile {
			continue
		}
		if len(f.Fix.Argv) > 0 {
			queue = append(queue, f)
		}
	}
	if len(queue) == 0 {
		m.infoMsg = "No findings for this profile have automated fix commands"
		return m, nil
	}
	m.errMsg = ""
	m.fixResults = nil
	m.fixQueue = queue
	m.confirmIdx = 0
	m.skippedWiden = 0
	m.confirmKind = healthConfirmAllFixes
	return m, nil
}

func (m healthModel) updateConfirm(km tea.KeyPressMsg, _ string) (healthModel, tea.Cmd) {
	switch ks := km.String(); ks {
	case "esc":
		m.confirmKind = healthConfirmNone
		m.fixQueue = nil
		m.confirmIdx = 0
		m.skippedWiden = 0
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
		switch m.confirmKind {
		case healthConfirmApplySync:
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

		case healthConfirmSingleFix, healthConfirmAllFixes:
			if ans == "y" {
				f := m.fixQueue[m.confirmIdx]
				kind := m.confirmKind
				queue := slices.Clone(m.fixQueue)
				idx := m.confirmIdx
				m.confirmKind = healthConfirmNone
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
					return doctorFixDoneMsg{
						results:     []doctor.FixResult{fr},
						report:      rep,
						confirmKind: kind,
						queue:       queue,
						idx:         idx,
						err:         rerr,
					}
				}
			}
			if ans == "n" {
				if m.confirmKind == healthConfirmAllFixes && m.confirmIdx+1 < len(m.fixQueue) {
					m.confirmIdx++
					return m, nil
				}
				m.confirmKind = healthConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				m.skippedWiden = 0
				m.infoMsg = "Check fix skipped"
				return m, nil
			}

		case healthConfirmAllSafeFixes:
			if ans == "y" {
				queue := slices.Clone(m.fixQueue)
				m.confirmKind = healthConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				m.skippedWiden = 0
				m.docLoading = true
				runFix := m.deps.RunDoctorFix
				loadDoc := m.deps.LoadDoctor
				cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
				return m, func() tea.Msg {
					ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					results := make([]doctor.FixResult, 0, len(queue))
					for _, f := range queue {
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
						results = append(results, fr)
					}
					rep, rerr := loadDoc(ctx, cwd, cfgDir, home)
					return doctorFixDoneMsg{
						results:     results,
						report:      rep,
						confirmKind: healthConfirmAllSafeFixes,
						err:         rerr,
					}
				}
			}
			if ans == "n" {
				m.confirmKind = healthConfirmNone
				m.fixQueue = nil
				m.confirmIdx = 0
				m.skippedWiden = 0
				m.infoMsg = "Fix cancelled"
				return m, nil
			}
		case healthConfirmNone:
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
	fn := m.deps.LoadDoctor
	cwd, cfgDir, home := m.state.cwd, m.state.configDir, m.state.homeDir
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		rep, err := fn(ctx, cwd, cfgDir, home)
		return doctorLoadedMsg{report: rep, err: err}
	}
}

func findingStillApplicable(findings []doctor.Finding, target doctor.Finding) bool {
	for _, f := range findings {
		if f.ID == target.ID && f.Subject == target.Subject && f.Profile == target.Profile && slices.Equal(f.Fix.Argv, target.Fix.Argv) {
			return true
		}
	}
	return false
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
	healthDoctorHints = "Enter/g:jump to fix  r:recheck  f:fix  F:fix safe  /:filter  [/]:tab  PgUp/PgDn:scroll"
	healthSyncHints   = "R:refresh plan  i:toggle ignored  S:force decrypt secrets  a:apply sync  [/]:tab  PgUp/PgDn:scroll"
	healthPrefsHints  = "←/→:cycle  Space:toggle  e/Enter:edit  w:save  [/]:tab"
)

const healthDoctorDetailH = 4

func (m healthModel) doctorTopBlocks(maxW int, activeProfile string) []bodyBlock {
	var top []bodyBlock
	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Health & Sync › "+nonEmpty(activeProfile, "system"), maxW)})
	for _, sl := range wrapPathOrText("Verify keys & setup health, sync agent skills/MCP tools, and edit global shortcuts.", maxW, maxW) {
		top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(sl)}})
	}

	if m.state != nil && m.state.stage != nil && m.state.stage.Dirty() {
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

func (m healthModel) doctorStatusBlock(maxW int, activeProfile string) bodyBlock {
	errs, warns, tips := m.scopedIssueCounts(activeProfile)
	statusStr := m.theme.StatusOK.Render("Healthy ✓")
	if m.theme.NoColor {
		statusStr = "Healthy"
	}
	if errs > 0 || warns > 0 || tips > 0 {
		msg := fmt.Sprintf("%d error(s), %d warning(s), %d tip(s)", errs, warns, tips)
		switch {
		case errs > 0 && !m.theme.NoColor:
			statusStr = m.theme.StatusErr.Render(msg)
		case !m.theme.NoColor:
			statusStr = m.theme.StatusWarn.Render(msg)
		default:
			statusStr = msg
		}
	}
	statusLine := "Status: " + statusStr
	if f, ok := m.selectedFinding(); ok {
		if _, canJump := RouteForDoctorFinding(f.ID); canJump {
			jumpLbl := "[Open Section to Fix → (Enter)]"
			if m.theme.NoColor {
				jumpLbl = "[Open Section to Fix -> (Enter)]"
			}
			jumpBtn := m.theme.KeyBadge.Render(jumpLbl)
			if m.theme.NoColor {
				jumpBtn = jumpLbl
			}
			if lipgloss.Width(statusLine)+2+lipgloss.Width(jumpBtn) <= maxW {
				if zone.DefaultManager != nil {
					jumpBtn = zone.Mark(m.zonePrefix+"jump", jumpBtn)
				}
				return bodyBlock{lines: []string{joinLR(statusLine, jumpBtn, maxW)}}
			}
			return bodyBlock{lines: []string{tui.Truncate(statusLine, maxW), tui.Truncate(jumpBtn, maxW)}, zoneID: m.zonePrefix + "jump"}
		}
	}
	return bodyBlock{lines: []string{tui.Truncate(statusLine, maxW)}}
}

func (m healthModel) doctorListVisH(activeProfile string) int {
	maxW := max(m.width, 16)
	maxH := max(m.height, 4)
	top := m.doctorTopBlocks(maxW, activeProfile)
	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"Health", "Sync", "Preferences & Mux"},
		CompactNames: []string{"Health", "Sync", "Prefs & Mux"},
		TightNames:   []string{"Hlth", "Sync", "Pref"},
		Active:       int(m.tab),
		Hints:        []string{"([/])"},
	}, maxW)
	top = append(top, bodyBlock{lines: []string{pills}}, m.doctorStatusBlock(maxW, activeProfile))
	top = append(top, bodyBlock{lines: renderSubheadingBar(m.theme, "Profile & System Findings", maxW)})
	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	footerH := len(renderKeyHintsWrapped(m.theme, healthDoctorHints, maxW))
	availH := maxH - topH - footerH
	if _, hasSel := m.selectedFinding(); hasSel && availH >= healthDoctorDetailH+5 {
		return max(availH-healthDoctorDetailH-1, 3)
	}
	return max(availH, 3)
}

func (m *healthModel) syncDocScroll() {
	maxW := max(m.width, 16)
	blocks := renderWrappedListBlocks(m.findingList, m.theme, m.zonePrefix, maxW, false)
	m.docScroll.syncCursor(blocks, m.doctorListVisH(m.activeProfile))
}

func (m healthModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	maxH := max(height, 4)

	top := m.doctorTopBlocks(maxW, activeProfile)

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
		top = append(top, m.doctorStatusBlock(maxW, activeProfile))
		top = append(top, bodyBlock{lines: renderSubheadingBar(m.theme, "Profile & System Findings", maxW)})

		if m.docLoading {
			var body []bodyBlock
			body = append(body, bodyBlock{lines: []string{m.theme.Muted.Render("  checking profile health...")}})
			return renderScrollableFrame(top, body, healthDoctorHints, m.docScroll, maxW, maxH, m.theme)
		}

		detailLines := m.renderFindingDetail(maxW)
		footerLines := renderKeyHintsWrapped(m.theme, healthDoctorHints, maxW)
		topH := 0
		for _, tb := range top {
			topH += len(tb.lines)
		}
		availH := maxH - topH - len(footerLines)

		body := renderWrappedListBlocks(m.findingList, m.theme, m.zonePrefix, maxW, false)

		if len(detailLines) > 0 && availH >= healthDoctorDetailH+5 {
			listH := max(availH-healthDoctorDetailH-1, 3)
			total, selStart, selEnd, hasSel := measureBlocks(body)
			off := min(max(m.docScroll.offset, 0), max(total-listH, 0))
			if !m.docScroll.manualScroll && hasSel {
				off = ensureRangeOffsetBlocks(body, off, selStart, selEnd, total, listH)
			}
			finalFooter := attachScrollBadge(m.theme, footerLines, off, listH, total, maxW)
			if len(finalFooter) > len(footerLines) && listH > 3 {
				listH = max(maxH-topH-len(finalFooter)-healthDoctorDetailH-1, 3)
				off = min(max(m.docScroll.offset, 0), max(total-listH, 0))
				if !m.docScroll.manualScroll && hasSel {
					off = ensureRangeOffsetBlocks(body, off, selStart, selEnd, total, listH)
				}
				finalFooter = attachScrollBadge(m.theme, footerLines, off, listH, total, maxW)
			}

			var out []string
			for _, tb := range top {
				out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
			}
			listLines := sliceAndMarkBlocks(body, off, listH)
			for len(listLines) < listH {
				listLines = append(listLines, "")
			}
			out = append(out, listLines...)
			out = append(out, tui.RenderDivider(m.theme, maxW))
			det := detailLines
			if len(det) > healthDoctorDetailH {
				det = det[:healthDoctorDetailH]
			}
			for len(det) < healthDoctorDetailH {
				det = append(det, "")
			}
			out = append(out, det...)
			for len(out) < maxH-len(finalFooter) {
				out = append(out, "")
			}
			out = append(out, finalFooter...)
			if len(out) > maxH {
				out = out[:maxH]
			}
			return strings.Join(out, "\n")
		}

		if len(detailLines) > 0 {
			body = append(body, bodyBlock{lines: []string{tui.RenderDivider(m.theme, maxW)}})
			body = append(body, bodyBlock{lines: detailLines})
		}
		return renderScrollableFrame(top, body, healthDoctorHints, m.docScroll, maxW, maxH, m.theme)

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

	return renderScrollableFrame(top, nil, healthDoctorHints, m.docScroll, maxW, maxH, m.theme)
}

func (m healthModel) renderFindingDetail(maxW int) []string {
	var out []string
	f, ok := m.selectedFinding()
	if !ok {
		return out
	}
	subj := nonEmpty(f.Subject, "system")
	hdr := "Detail: " + subj
	if f.ID != "" && f.ID != subj {
		hdr += " (" + f.ID + ")"
	}
	if f.Profile != "" && f.Profile != subj {
		hdr += " · profile " + f.Profile
	}
	for _, w := range wrapPathOrText(hdr, maxW, max(maxW-2, 4)) {
		out = append(out, m.theme.Text.Render(w))
	}
	if len(f.Fix.Argv) > 0 {
		for i, w := range wrapPathOrText("Auto-Fix (f): "+strings.Join(f.Fix.Argv, " "), maxW, max(maxW-2, 4)) {
			if i == 0 {
				out = append(out, m.theme.StatusInfo.Render(w))
			} else {
				out = append(out, "  "+m.theme.StatusInfo.Render(w))
			}
		}
	} else if f.EditorFile != "" {
		loc := f.EditorFile
		if f.EditorLine > 0 {
			loc = fmt.Sprintf("%s:%d", loc, f.EditorLine)
		}
		for i, w := range wrapPathOrText("Edit: "+loc, maxW, max(maxW-2, 4)) {
			if i == 0 {
				out = append(out, m.theme.StatusInfo.Render(w))
			} else {
				out = append(out, "  "+m.theme.StatusInfo.Render(w))
			}
		}
	} else if len(f.Fix.Steps) > 0 {
		for i, w := range wrapPathOrText("Step: "+strings.Join(f.Fix.Steps, "; "), maxW, max(maxW-2, 4)) {
			if i == 0 {
				out = append(out, m.theme.Muted.Render(w))
			} else {
				out = append(out, "  "+m.theme.Muted.Render(w))
			}
		}
	} else if _, canJump := RouteForDoctorFinding(f.ID); canJump {
		out = append(out, m.theme.Muted.Render(tui.Truncate("Press Enter or g to open the corresponding settings section.", maxW)))
	}
	return out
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

	var head, body, foot []string
	switch m.confirmKind {
	case healthConfirmSingleFix, healthConfirmAllFixes:
		if m.confirmIdx >= 0 && m.confirmIdx < len(m.fixQueue) {
			f := m.fixQueue[m.confirmIdx]
			for _, tl := range wrapPathOrText("Confirm Auto-Fix: "+f.Message, maxW, maxW) {
				head = append(head, m.theme.Title.Render(tl))
			}
			head = append(head, tui.RenderDivider(m.theme, maxW))
			for _, cl := range wrapPathOrText("  Command: "+doctor.ShellJoin(f.Fix.Argv), maxW, max(maxW-4, 4)) {
				body = append(body, m.theme.Text.Render(cl))
			}
			for _, se := range f.Fix.SideEffects {
				for _, sl := range wrapPathOrText("  Also: "+se, maxW, max(maxW-4, 4)) {
					body = append(body, m.theme.Muted.Render(sl))
				}
			}
			if f.WidensAccess {
				b := tui.Banner{
					Level:   tui.BannerWarn,
					Prefix:  "!",
					Message: "This fix widens what the sandboxed agent can access.",
				}.Render(m.theme, maxW)
				foot = append(foot, strings.Split(b, "\n")...)
			}
			for _, pl := range wrapPathOrText("Apply fix? [y/n] (Esc cancels)", maxW, maxW) {
				foot = append(foot, m.theme.KeyBadge.Render(pl))
			}
		}
	case healthConfirmAllSafeFixes:
		title := fmt.Sprintf("Confirm %d Safe Auto-Fix(es)", len(m.fixQueue))
		for _, tl := range wrapPathOrText(title, maxW, maxW) {
			head = append(head, m.theme.Title.Render(tl))
		}
		head = append(head, tui.RenderDivider(m.theme, maxW))
		for _, f := range m.fixQueue {
			for _, cl := range wrapPathOrText("  • "+doctor.ShellJoin(f.Fix.Argv), maxW, max(maxW-4, 4)) {
				body = append(body, m.theme.Text.Render(cl))
			}
		}
		if m.skippedWiden > 0 {
			b := tui.Banner{
				Level:   tui.BannerWarn,
				Prefix:  "!",
				Message: fmt.Sprintf("Skipping %d access-widening fix(es); use f to review individually.", m.skippedWiden),
			}.Render(m.theme, maxW)
			foot = append(foot, strings.Split(b, "\n")...)
		}
		for _, pl := range wrapPathOrText("Apply all safe fixes? [y/n] (Esc cancels)", maxW, maxW) {
			foot = append(foot, m.theme.KeyBadge.Render(pl))
		}
	case healthConfirmApplySync, healthConfirmNone:
	}

	if len(topLines)+len(head)+len(body)+len(foot) <= maxH {
		out := make([]string, 0, len(topLines)+len(head)+len(body)+len(foot))
		out = append(out, topLines...)
		out = append(out, head...)
		out = append(out, body...)
		out = append(out, foot...)
		return out
	}

	if len(foot) >= maxH {
		return foot[len(foot)-maxH:]
	}
	rem := maxH - len(foot)
	var out []string
	keepTop := max(rem-len(head), 0)
	if keepTop > len(topLines) {
		keepTop = len(topLines)
	}
	out = append(out, topLines[:keepTop]...)
	if len(head) <= rem-len(out) {
		out = append(out, head...)
	} else {
		out = append(out, head[:rem-len(out)]...)
	}
	bodyBudget := rem - len(out)
	if bodyBudget > 0 && len(body) > 0 {
		switch {
		case len(body) <= bodyBudget:
			out = append(out, body...)
		case bodyBudget >= 2:
			out = append(out, body[:bodyBudget-1]...)
			out = append(out, m.theme.Muted.Render(tui.Truncate(fmt.Sprintf("  ... (+%d more)", len(body)-(bodyBudget-1)), maxW)))
		default:
			out = append(out, m.theme.Muted.Render(tui.Truncate(fmt.Sprintf("  ... (%d fix(es) queued)", len(m.fixQueue)), maxW)))
		}
	}
	out = append(out, foot...)
	return out
}

func defaultLoadProvisionPlanWithUI(_ context.Context, cwd, configDir, homeDir, profile string, forceSecrets bool, ui *plugin.ClientUI) (ProvisionSnapshot, error) {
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

func defaultLoadDoctor(_ context.Context, cwd, configDir, _ string) (doctor.Report, error) {
	cfg, err := config.LoadQuiet(configDir, cwd)
	if err != nil {
		dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
		return doctor.NewReport("", dir, []doctor.Finding{{
			ID:       "config.load-failed",
			Severity: doctor.SeverityError,
			Message:  fmt.Sprintf("the config does not load: %v", err),
			Fix:      doctor.Fix{Steps: []string{"Run aide validate or open Onboarding (1) to initialize"}},
		}}), nil
	}
	dir := &doctor.Directory{CWD: cwd, Capabilities: []doctor.DirCapability{}, Guards: []string{}, ProjectConfig: []doctor.ProjectFile{}}
	r := doctor.NewReport("", dir, doctor.ConfigChecks(cfg, exec.LookPath))
	r.LegacyLayout = cfg.LegacyMonolithic
	r.GatewayMigration = cfg.NeedsGatewayMigration
	return r, nil
}

func defaultRunDoctorFix(ctx context.Context, argv []string) (string, int, error) {
	return doctor.RunFixCommand(ctx, argv)
}
