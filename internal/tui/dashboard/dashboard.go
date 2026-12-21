package dashboard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	claudeprov "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/doctorview"
	"github.com/jskswamy/aide/internal/tui/permchat"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/internal/yamlnode"
	"github.com/jskswamy/aide/schemas"
	zone "github.com/lrstanley/bubblezone/v2"
)

const spaPinnedSidebarMinW = 88

type dashboardState struct {
	configDir      string
	configPath     string
	stateDir       string
	cwd            string
	projectRoot    string
	homeDir        string
	version        string
	profileHint    string
	forceOverwrite bool
	deps           Deps
	stage          *configStage
	cfg            *config.Config
	activeCommit   *commitSession
	onboardRun     *onboardApplyRun
	provRun        *provisionLoadRun
	pendingModal   tea.Msg
	configExists   bool
	loadErr        string
	statusMsg      string
	errMsg         string
	undoCfg        *config.Config
	undoDesc       string
}

func (s *dashboardState) requestModal(msg tea.Msg) {
	if s != nil {
		s.pendingModal = msg
	}
}

func (s *dashboardState) takeModalRequest() tea.Msg {
	if s == nil {
		return nil
	}
	msg := s.pendingModal
	s.pendingModal = nil
	return msg
}

func isSheetCycleRow(ps tui.PropertySheet) bool {
	row, ok := ps.SelectedRow()
	return ok && row.Kind == tui.RowCycle && !row.ReadOnly
}

func newDashboardState(cfg Config) *dashboardState {
	projRoot := cfg.ProjectRoot
	if projRoot == "" && cfg.CWD != "" {
		projRoot = aidectx.ProjectRoot(cfg.CWD)
	}
	if fsutil.IsNeutralProjectDir(projRoot, cfg.HomeDir) {
		projRoot = ""
	}
	s := &dashboardState{
		configDir:      cfg.ConfigDir,
		configPath:     strings.TrimRight(cfg.ConfigDir, "/") + "/config.yaml",
		stateDir:       cfg.StateDir,
		cwd:            cfg.CWD,
		projectRoot:    projRoot,
		homeDir:        cfg.HomeDir,
		version:        cfg.Version,
		profileHint:    cfg.ProfileHint,
		forceOverwrite: cfg.ForceOverwrite || cfg.ForceInit,
		deps:           cfg.Deps,
	}
	s.reload()
	return s
}

func (s *dashboardState) reload() {
	s.clearUndo()
	s.configExists = config.HasConfigFiles(s.configDir)

	loaded, err := config.Load(s.configDir, s.cwd)
	if err != nil {
		s.loadErr = err.Error()
		failed := config.FailedLoad(err)
		if s.stage == nil {
			s.stage = newConfigStage(failed, s.configDir)
		} else {
			s.stage.ResetFromDisk(failed)
		}
		s.cfg = s.stage.Draft()
		return
	}
	loaded.GateProjectOverride(s.deps.TrustStore)
	s.loadErr = ""
	if s.stage == nil {
		s.stage = newConfigStage(loaded, s.configDir)
	} else {
		s.stage.ResetFromDisk(loaded)
	}
	s.cfg = s.stage.Draft()
}

func (s *dashboardState) syncCfgFromStage() {
	if s != nil && s.stage != nil {
		s.cfg = s.stage.Draft()
	}
}

func (s *dashboardState) draftConfig() *config.Config {
	if s == nil {
		return nil
	}
	if s.stage != nil {
		return s.stage.Draft()
	}
	return s.cfg
}

func (s *dashboardState) baselineConfig() *config.Config {
	if s == nil {
		return nil
	}
	if s.stage != nil {
		return s.stage.Baseline()
	}
	return s.cfg
}

func (s *dashboardState) isReadOnly() bool {
	return s != nil && s.stage != nil && s.stage.ReadOnly()
}

func (s *dashboardState) isSavingLocked() bool {
	return s != nil && s.activeCommit != nil
}

func (s *dashboardState) stageRevision() uint64 {
	if s != nil && s.stage != nil {
		return s.stage.Revision()
	}
	return 0
}

func (s *dashboardState) mutateStage(fn func(draft *config.Config) error) error {
	if s.isSavingLocked() {
		return fmt.Errorf("cannot edit configuration while save is in progress")
	}
	if s == nil || s.stage == nil {
		return fmt.Errorf("configuration stage not initialized")
	}
	if err := s.stage.Mutate(fn); err != nil {
		return err
	}
	s.syncCfgFromStage()
	return nil
}

func (s *dashboardState) mutateProfile(name string, fn func(ctx *config.Context) error) error {
	return s.mutateStage(func(draft *config.Config) error {
		ctx, exists := draft.Contexts[name]
		if !exists {
			return fmt.Errorf("profile %q not found", name)
		}
		if err := fn(&ctx); err != nil {
			return err
		}
		draft.Contexts[name] = ctx
		return nil
	})
}

func (s *dashboardState) withUndo(desc string, fn func() error) error {
	if s == nil {
		return fn()
	}
	var snap *config.Config
	if draft := s.draftConfig(); draft != nil {
		snap = draft.Clone()
	}
	if err := fn(); err != nil {
		return err
	}
	if snap != nil {
		s.undoCfg = snap
		s.undoDesc = desc
	}
	return nil
}

func (s *dashboardState) popUndo() (string, error) {
	if s == nil || s.undoCfg == nil {
		return "", nil
	}
	snap := s.undoCfg
	desc := s.undoDesc
	if err := s.mutateStage(func(draft *config.Config) error {
		if draft == nil {
			return fmt.Errorf("draft configuration is nil")
		}
		*draft = *snap.Clone()
		return nil
	}); err != nil {
		return "", err
	}
	s.clearUndo()
	return desc, nil
}

func (s *dashboardState) clearUndo() {
	if s == nil {
		return
	}
	s.undoCfg = nil
	s.undoDesc = ""
}

func (s *dashboardState) undoDescription() string {
	if s == nil {
		return ""
	}
	return s.undoDesc
}

// Model is the top-level BubbleTea model for aide's 9-route SPA dashboard.
type Model struct {
	cfg           Config
	theme         tui.Theme
	state         *dashboardState
	width         int
	height        int
	activeProfile   string
	route           Route
	lastManualRoute Route
	focus           FocusPane
	drawerOpen    bool
	modalStack    []spaModalKind
	toast         string
	toastIsErr    bool

	setup     setupModal
	overview  overviewModel
	general   generalModel
	tools     toolsModel
	providers providersModel
	access    accessModel
	blocked   blockedModel
	presets   presetsModel
	health    healthModel
	usage     usageModel

	review          reviewModal
	permChat        *permchat.Model
	warmChatSession *agentquery.Session
	warmChatProfile  string
	warmChatStageRev uint64
	yubikey         yubikeyModal
	saving     bool
	commitSess *commitSession

	// Modal view states held on value-semantic Model.
	profFilter          textinput.Model
	profFiltering       bool
	profCursor          int
	cmdFilter           textinput.Model
	cmdCursor           int
	deleteTarget        string
	deleteToolName      string
	deleteToolProfiles  []string
	defaultChoices      []string
	defaultChoiceCursor int
	newProfileAgentIdx  int
	ruleInput           tui.DirInput
	kvInput             tui.KeyValueInput
	matchIsGit          bool
	matchEditIdx        int
	presetRenameTarget  string
	provAddCursor       int
	tokenProfile        string
	tokenGW             string
	tokenStore          string
	tokenKey            string
	tokenInput          textinput.Model
	modalErr            string
}

// NewModel builds the SPA dashboard Model from cfg.
func NewModel(cfg Config) Model {
	tui.EnsureZoneManager()
	cfg = normalizeConfig(cfg)
	theme := buildDashboardTheme(cfg.NoColor)
	state := newDashboardState(cfg)

	activeProf := resolveInitialActiveProfile(state.draftConfig(), cfg.ProfileHint, cfg.CWD)
	initialRoute, openSetup := resolveInitialRouteAndSetup(cfg, state.configExists, cfg.Embedded)

	profTi := textinput.New()
	profTi.Prompt = "/ "
	profTi.Placeholder = "filter profiles..."
	theme.ApplyTextInputStyles(&profTi)

	cmdTi := textinput.New()
	cmdTi.Prompt = ": "
	cmdTi.Placeholder = "search routes or actions..."
	theme.ApplyTextInputStyles(&cmdTi)

	ruleIn := tui.NewDirInput(theme, state.homeDir, state.cwd)
	ruleIn.HideHints = true
	kvIn := tui.NewKeyValueInput(theme)
	kvIn.HideHints = true

	m := Model{
		cfg:           cfg,
		theme:         theme,
		state:         state,
		width:         cfg.Cols,
		height:        cfg.Rows,
		activeProfile:   activeProf,
		route:           initialRoute,
		lastManualRoute: initialManualRoute(initialRoute),
		focus:           FocusCanvas,
		setup:         newSetupModal(state, cfg.Deps, theme, state.forceOverwrite),
		overview:      newOverviewModel(state, theme),
		general:       newGeneralModel(state, theme),
		tools:         newToolsModel(state, theme),
		providers:     newProvidersModel(state, theme),
		access:        newAccessModel(state, theme),
		blocked:       newBlockedModel(state, theme),
		presets:       newPresetsModel(state, theme),
		health:        newHealthModel(state, cfg.Deps, theme, cfg.Embedded),
		usage:         newUsageModel(state, cfg.Deps, theme, activeProf),
		review:        newReviewModal(theme),
		yubikey:       newYubiKeyModal(theme),
		profFilter:    profTi,
		cmdFilter:     cmdTi,
		ruleInput:     ruleIn,
		kvInput:       kvIn,
		matchEditIdx:  -1,
	}
	if openSetup {
		m.pushModal(modalFirstRunSetup)
	}
	_ = m.syncAllViews()
	_ = m.usage.SetActive(m.route == RouteSystemUsage)
	if m.route == RouteProfileChat {
		_ = m.ensurePermChat()
	}
	m.propagateSize()
	return m
}

func resolveInitialActiveProfile(cfg *config.Config, hint, cwd string) string {
	if cfg == nil || len(cfg.Contexts) == 0 {
		return "default"
	}
	if hint != "" {
		if _, ok := cfg.Contexts[hint]; ok {
			return hint
		}
	}
	if cwd != "" {
		if rc, err := aidectx.Resolve(cfg, cwd, aidectx.GitRemotes(cwd)); err == nil && rc != nil {
			if _, ok := cfg.Contexts[rc.Name]; ok {
				return rc.Name
			}
		}
	}
	if cfg.DefaultContext != "" {
		if _, ok := cfg.Contexts[cfg.DefaultContext]; ok {
			return cfg.DefaultContext
		}
	}
	names := sortedMapKeys(cfg.Contexts)
	if len(names) > 0 {
		return names[0]
	}
	return "default"
}

func initialManualRoute(r Route) Route {
	if r != "" && r != RouteProfileChat && r.IsValid() {
		return r
	}
	return RouteProfileOverview
}

func resolveInitialRouteAndSetup(cfg Config, configExists, embedded bool) (Route, bool) {
	openSetup := !embedded && (cfg.OpenSetupModal || cfg.InitialArea == AreaOnboarding)
	if !embedded && !configExists && cfg.InitialRoute == "" && cfg.InitialArea == "" {
		openSetup = true
	}
	var r Route
	switch {
	case cfg.InitialRoute.IsValid():
		r = cfg.InitialRoute
	case cfg.InitialArea == AreaProfiles:
		r = RouteProfileGeneral
	case cfg.InitialArea == AreaCapabilities:
		r = RouteProfileTools
	case cfg.InitialArea == AreaProvision:
		r = RouteSystemHealth
	case cfg.InitialArea == AreaUsage:
		r = RouteSystemUsage
	case cfg.InitialArea == AreaHome, cfg.InitialArea == AreaOnboarding:
		r = RouteProfileOverview
	case cfg.InitialArea == AreaAuto:
		if !embedded && !cfg.Manual && !openSetup {
			r = RouteProfileChat
		} else {
			r = RouteProfileOverview
		}
	default:
		r = RouteProfileOverview
	}
	return r, openSetup
}

// ActiveRoute returns the currently selected SPA route.
func (m Model) ActiveRoute() Route {
	return m.route
}

// ActiveProfile returns the active profile currently selected across the SPA.
func (m Model) ActiveProfile() string {
	return m.activeProfile
}

// ActiveFocus returns whether focus currently rests on FocusSidebar or FocusCanvas.
func (m Model) ActiveFocus() FocusPane {
	return m.focus
}

// Init kicks off initial async loading for First-Run Setup and the active route.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.setup.Init()}
	switch m.route {
	case RouteSystemHealth:
		cmds = append(cmds, m.health.Init(m.activeProfile))
	case RouteSystemUsage:
		cmds = append(cmds, m.usage.Init())
	case RouteProfileChat:
		// Zero eager WarmCmd on open: permchat warms lazily when the user focuses/submits.
	case RouteProfileOverview, RouteProfileGeneral, RouteProfileTools,
		RouteProfileProviders, RouteProfileAccess, RouteSharedBlocked, RouteSharedPresets:
	}
	return tea.Batch(cmds...)
}

// Update handles SPA chrome, overlays, saving locks, focus/Esc unwinding, and routes.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if usageview.IsUsageMsg(msg) {
		var cmd tea.Cmd
		m.usage, cmd = m.usage.Update(msg, m.activeProfile)
		return m, cmd
	}
	if doctorview.IsDoctorMsg(msg) {
		var cmd tea.Cmd
		m.health, cmd = m.health.Update(msg, m.activeProfile)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		if m.width >= spaPinnedSidebarMinW {
			m.drawerOpen = false
		}
		m.propagateSize()
		return m, nil

	case commitPromptMsg:
		if msg.sess != m.commitSess {
			return m, nil
		}
		promptCmd := m.yubikey.HandlePrompt(msg.prompt)
		return m, tea.Batch(promptCmd, waitCommitCmd(m.commitSess))

	case commitEventMsg:
		if msg.sess != m.commitSess {
			return m, nil
		}
		m.yubikey.HandleEvent(msg.event)
		return m, waitCommitCmd(m.commitSess)

	case commitDoneMsg:
		return m.handleCommitDone(msg)

	case configReloadedMsg:
		if m.saving {
			return m, nil
		}
		m.state.reload()
		m.ensureValidActiveProfile("")
		return m, m.syncAllViews()

	case onboardAgeLoadedMsg:
		var cmd tea.Cmd
		m.setup, _, cmd = m.setup.Update(msg)
		return m, cmd

	case onboardAppliedMsg:
		if m.saving {
			return m, nil
		}
		var cmd tea.Cmd
		m.setup, _, cmd = m.setup.Update(msg)
		if msg.err == nil {
			m.state.reload()
			m.health.syncLoaded = false
			m.health.docLoaded = false
			m.ensureValidActiveProfile("")
			syncCmd := m.syncAllViews()
			m.setToast("First-run setup applied ✓")
			invCmd := m.usage.Invalidate(m.activeProfile)
			return m, batchCmds(cmd, syncCmd, invCmd)
		}
		return m, cmd

	case onboardApplyRequestedMsg:
		if m.saving {
			return m, nil
		}
		if m.isStageDirty() {
			m.review.OpenOnboardGuard(m.state.stage, m.width, m.height)
			return m, nil
		}
		var cmd tea.Cmd
		m.setup, cmd = m.setup.applyOnboarding()
		return m, cmd

	case provisionLoadedMsg, provisionAppliedMsg, doctorLoadedMsg:
		var cmd tea.Cmd
		m.health, cmd = m.health.Update(msg, m.activeProfile)
		switch msg.(type) {
		case doctorLoadedMsg, provisionAppliedMsg:
			m.overview.SyncWithDoctor(m.activeProfile, m.doctorReportPtr())
			m.providers.SyncFromState(m.activeProfile)
		}
		return m, cmd

	case doctorFixDoneMsg:
		var cmd tea.Cmd
		m.health, cmd = m.health.Update(msg, m.activeProfile)
		if msg.err == nil && !m.saving && !m.isStageDirty() {
			m.state.reload()
			m.health.syncLoaded = false
			m.ensureValidActiveProfile("")
			syncCmd := m.syncAllViews()
			return m, batchCmds(cmd, syncCmd)
		}
		m.overview.SyncWithDoctor(m.activeProfile, m.doctorReportPtr())
		m.providers.SyncFromState(m.activeProfile)
		return m, cmd

	case doctorReloadedMsg:
		var cmd tea.Cmd
		m.health, cmd = m.health.Update(msg, m.activeProfile)
		if !m.saving && !m.isStageDirty() {
			m.state.reload()
			m.health.syncLoaded = false
			m.ensureValidActiveProfile("")
			syncCmd := m.syncAllViews()
			return m, batchCmds(cmd, syncCmd)
		}
		m.overview.SyncWithDoctor(m.activeProfile, m.doctorReportPtr())
		m.providers.SyncFromState(m.activeProfile)
		return m, cmd

	case yubikey.PromptMsg, yubikey.EventMsg, yubikey.DoneMsg:
		var sess *yubikey.Session
		switch m2 := msg.(type) {
		case yubikey.PromptMsg:
			sess = m2.Session
		case yubikey.EventMsg:
			sess = m2.Session
		case yubikey.DoneMsg:
			sess = m2.Session
		}
		if m.state != nil && m.state.onboardRun != nil && sess == m.state.onboardRun.sess {
			var cmd tea.Cmd
			m.setup, _, cmd = m.setup.Update(msg)
			return m, cmd
		}
		if m.state != nil && m.state.provRun != nil && sess == m.state.provRun.sess {
			var cmd tea.Cmd
			m.health, cmd = m.health.Update(msg, m.activeProfile)
			return m, cmd
		}
		if m.permChat != nil && m.permChat.HasActiveYubiKeyModal() {
			pm, cmd := m.permChat.Update(msg)
			m.permChat = &pm
			return m, cmd
		}
		return m, nil
	}

	// Lock UI state transitions, profile switches, reloads, and modals while saving == true.
	if m.saving {
		if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
			m.cancelCommitAndDrain()
			return m, tea.Quit
		}
		if _, isMouse := msg.(tea.MouseMsg); isMouse {
			return m, nil
		}
		var cmd tea.Cmd
		m.yubikey, cmd = m.yubikey.Update(msg, m.commitSess)
		return m, cmd
	}

	// Sub-model navigation and modal open requests (gated by !m.saving above).
	if nav, ok := msg.(navigateRouteMsg); ok {
		var cmds []tea.Cmd
		if nav.profile != "" && nav.profile != m.activeProfile {
			if c := m.switchActiveProfile(nav.profile, ""); c != nil {
				cmds = append(cmds, c)
			}
		}
		focusCanvas := nav.focus == FocusCanvas
		cmds = append(cmds, m.activateRoute(nav.route, focusCanvas))
		return m, batchCmds(cmds...)
	}
	if m.handleModalOpenMsg(msg) {
		return m, nil
	}

	// Hardware key modals inside Setup or Health & Sync.
	if m.setup.ykVisible && m.state != nil && m.state.onboardRun != nil {
		if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
			m.cancelCommitAndDrain()
			return m, tea.Quit
		}
		if _, isMouse := msg.(tea.MouseMsg); isMouse {
			return m, nil
		}
		var cmd tea.Cmd
		m.setup.ykModal, cmd = m.setup.ykModal.Update(msg, m.state.onboardRun.sess)
		return m, cmd
	}
	if m.health.ykVisible && m.state != nil && m.state.provRun != nil {
		if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
			m.cancelCommitAndDrain()
			return m, tea.Quit
		}
		if _, isMouse := msg.(tea.MouseMsg); isMouse {
			return m, nil
		}
		var cmd tea.Cmd
		m.health.ykModal, cmd = m.health.ykModal.Update(msg, m.state.provRun.sess)
		return m, cmd
	}

	// Inline YubiKey unlock modal inside Ask Agent chat captures all input.
	if m.permChat != nil && m.permChat.HasActiveYubiKeyModal() {
		if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
			m.permChat.CancelAndDrainYubiKey()
			m.closeWarmChatSession()
			m.cancelCommitAndDrain()
			return m, tea.Quit
		}
		if _, isMouse := msg.(tea.MouseMsg); isMouse {
			return m, nil
		}
		switch msg.(type) {
		case tea.KeyPressMsg, tea.PasteMsg:
			pm, cmd := m.permChat.Update(msg)
			m.permChat = &pm
			return m, cmd
		}
	}

	// Emergency exit on Ctrl+C across all modals & views.
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
		m.closeWarmChatSession()
		m.cancelCommitAndDrain()
		return m, tea.Quit
	}

	// Route background permchat async events (pre-warm / streaming / spinner) even when another route is active.
	if permchat.IsAsyncMsg(msg) && m.permChat != nil {
		wasActive := m.permChat.HasActiveYubiKeyModal()
		pm, cmd := m.permChat.Update(msg)
		m.permChat = &pm
		if !wasActive && m.permChat.HasActiveYubiKeyModal() && m.route != RouteProfileChat {
			m.route = RouteProfileChat
			m.focus = FocusCanvas
			m.drawerOpen = false
		}
		return m, cmd
	}

	// Review & Save / Conflict / Exit-on-dirty modal.
	if m.review.Active() {
		var act reviewAction
		var cmd tea.Cmd
		m.review, act, cmd = m.review.Update(msg)
		return m.handleReviewAction(act, cmd)
	}

	// Active modal on modalStack.
	if topKind, hasModal := m.topModal(); hasModal {
		return m.updateTopModal(msg, topKind)
	}

	// Mouse clicks/wheels on top bar chrome, drawer, sidebar routes, or canvas.
	if mm, ok := msg.(tea.MouseMsg); ok {
		return m.handleSPAMouse(mm)
	}

	// Permission Assistant (`RouteProfileChat` full-width Chat-first route).
	if m.route == RouteProfileChat && m.permChat != nil {
		switch pmsg := msg.(type) {
		case permchat.CloseMsg:
			m.permChat.Cancel()
			if m.isStageDirty() {
				m.review.Open(reviewModeExitDirty, m.state.stage, m.stageValidateDeps(), m.width, m.height)
				return m, nil
			}
			m.closeWarmChatSession()
			return m, tea.Quit
		case permchat.ConfirmMsg:
			if pmsg.Result.Scope == session.ScopeProject {
				trusted, err := m.saveProjectProposal(pmsg.Result.Selected)
				if err != nil {
					m.permChat.SetError(err.Error())
					return m, nil
				}
				var syncCmd tea.Cmd
				if !m.isStageDirty() {
					m.state.reload()
					syncCmd = m.syncAllViews()
				}
				if trusted {
					m.setToast("Saved to ./.aide.yaml. Press Ctrl+] in any running session to reload.")
				} else {
					m.setToast("Saved to ./.aide.yaml (run 'aide trust' to approve existing file). Press Ctrl+] in any running session to reload.")
				}
				m.permChat.SetError("")
				return m, syncCmd
			}
			// Validate/stage BEFORE tearing down chat so staging errors keep conversation intact.
			if err := m.state.stage.StageProposal(m.activeProfile, pmsg.Result.Selected, pmsg.Result.RequiresPresetFork); err != nil {
				m.permChat.SetError(err.Error())
				return m, nil
			}
			m.closeWarmChatSession()
			syncCmd := m.syncAllViews()
			m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
			return m, syncCmd
		}
		if m.focus == FocusCanvas {
			if km, isKey := msg.(tea.KeyPressMsg); isKey && !m.permChat.IsCapturingInput() {
				switch km.String() {
				case "O", "shift+o":
					return m, m.switchToManualSettings()
				case "p", ":", "w", "q":
					// Fall through to SPA global shortcuts when not typing in prompt/filter.
				default:
					pm, cmd := m.permChat.Update(msg)
					m.permChat = &pm
					return m, cmd
				}
			} else {
				pm, cmd := m.permChat.Update(msg)
				m.permChat = &pm
				return m, cmd
			}
		}
	}

	// Inline active input / filter inside the active route.
	if m.isCanvasCapturingInput() {
		if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
			if !m.handleCanvasEsc() && m.focus == FocusCanvas {
				m.focus = FocusSidebar
				if m.width < spaPinnedSidebarMinW {
					m.drawerOpen = true
				}
			}
			return m, nil
		}
		return m.updateActiveCanvas(msg)
	}

	if _, ok := msg.(tea.PasteMsg); ok {
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m.updateActiveCanvas(msg)
	}

	// Strict Esc unwind stack: Active Input/Suggestion -> Top Modal -> Inline Filter -> FocusCanvas -> FocusSidebar (no-op).
	if km.String() == "esc" {
		if m.handleCanvasEsc() {
			return m, nil
		}
		if m.route == RouteProfileChat {
			if m.isStageDirty() {
				m.review.Open(reviewModeExitDirty, m.state.stage, m.stageValidateDeps(), m.width, m.height)
				return m, nil
			}
			m.closeWarmChatSession()
			return m, tea.Quit
		}
		if m.focus == FocusCanvas {
			m.focus = FocusSidebar
			if m.width < spaPinnedSidebarMinW {
				m.drawerOpen = true
			}
			return m, nil
		}
		// Base FocusSidebar: Esc is intentionally a no-op (q quits with dirty guard).
		return m, nil
	}

	switch km.String() {
	case "q":
		if m.isStageDirty() {
			m.review.Open(reviewModeExitDirty, m.state.stage, m.stageValidateDeps(), m.width, m.height)
			return m, nil
		}
		m.closeWarmChatSession()
		return m, tea.Quit

	case "p":
		m.openProfileSwitcher()
		return m, nil

	case ":":
		m.openCommandPalette()
		return m, nil

	case "?":
		if m.state != nil && m.state.isReadOnly() {
			m.setToastErr(m.state.stage.ReadOnlyReason())
			return m, nil
		}
		return m, m.openPermChat()

	case "w":
		m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
		return m, nil

	case "b":
		if m.width < spaPinnedSidebarMinW {
			m.drawerOpen = !m.drawerOpen
			if m.drawerOpen {
				m.focus = FocusSidebar
			} else {
				m.focus = FocusCanvas
			}
			return m, nil
		}

	case "ctrl+r":
		if m.isStageDirty() {
			m.review.Open(reviewModeReloadDirty, m.state.stage, m.stageValidateDeps(), m.width, m.height)
			return m, nil
		}
		cmd := m.reloadAll("Reloaded configuration")
		return m, cmd

	case "tab":
		if m.width < spaPinnedSidebarMinW {
			if !m.drawerOpen {
				m.drawerOpen = true
				m.focus = FocusSidebar
			} else {
				m.drawerOpen = false
				m.focus = FocusCanvas
			}
			return m, nil
		}
		if m.focus == FocusSidebar {
			m.focus = FocusCanvas
		} else {
			m.focus = FocusSidebar
		}
		return m, nil

	case "h":
		if m.focus == FocusCanvas && !m.activeRouteConsumesHorizontal() {
			m.focus = FocusSidebar
			if m.width < spaPinnedSidebarMinW {
				m.drawerOpen = true
			}
			return m, nil
		}

	case "l":
		if m.focus == FocusSidebar {
			m.focus = FocusCanvas
			if m.width < spaPinnedSidebarMinW {
				m.drawerOpen = false
			}
			return m, nil
		}

	case "/":
		if m.routeHasInlineFilter() {
			m.focus = FocusCanvas
			if m.width < spaPinnedSidebarMinW {
				m.drawerOpen = false
			}
			return m.updateActiveCanvas(km)
		}
		m.openCommandPalette()
		return m, nil
	}

	if m.focus == FocusSidebar {
		switch km.String() {
		case "j", "down":
			return m, m.activateRoute(adjacentRoute(m.route, 1), false)
		case "k", "up":
			return m, m.activateRoute(adjacentRoute(m.route, -1), false)
		case "enter", "right":
			m.focus = FocusCanvas
			if m.width < spaPinnedSidebarMinW {
				m.drawerOpen = false
			}
			return m, nil
		case "[":
			if m.width < spaPinnedSidebarMinW && m.drawerOpen {
				m.drawerOpen = false
				m.focus = FocusCanvas
				return m, nil
			}
		}
		return m, nil
	}

	return m.updateActiveCanvas(km)
}

func (m Model) handleSPAMouse(mm tea.MouseMsg) (tea.Model, tea.Cmd) {
	if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
		if m.route == RouteProfileChat {
			if zone.Get("spa-manual-settings").InBounds(mm) {
				return m, m.switchToManualSettings()
			}
			if zone.Get("spa-profile").InBounds(mm) {
				m.openProfileSwitcher()
				return m, nil
			}
			if zone.Get("spa-save").InBounds(mm) {
				m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
				return m, nil
			}
			return m.updateActiveCanvas(mm)
		}
		if zone.Get("spa-drawer").InBounds(mm) && m.width < spaPinnedSidebarMinW {
			m.drawerOpen = !m.drawerOpen
			if m.drawerOpen {
				m.focus = FocusSidebar
			} else {
				m.focus = FocusCanvas
			}
			return m, nil
		}
		if zone.Get("spa-profile").InBounds(mm) {
			m.openProfileSwitcher()
			return m, nil
		}
		if zone.Get("spa-ask-agent").InBounds(mm) {
			if m.state != nil && m.state.isReadOnly() {
				m.setToastErr(m.state.stage.ReadOnlyReason())
				return m, nil
			}
			return m, m.openPermChat()
		}
		if zone.Get("spa-cmd").InBounds(mm) {
			m.openCommandPalette()
			return m, nil
		}
		if zone.Get("spa-save").InBounds(mm) {
			m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
			return m, nil
		}
		for _, r := range spaRoutes {
			if zone.Get("spa-route-" + string(r.id)).InBounds(mm) {
				m.drawerOpen = false
				return m, m.activateRoute(r.id, true)
			}
		}
		if zone.Get("spa-sidebar-box").InBounds(mm) {
			m.focus = FocusSidebar
			return m, nil
		}
		if m.width < spaPinnedSidebarMinW && m.drawerOpen {
			m.drawerOpen = false
		}
		m.focus = FocusCanvas
	}
	return m.updateActiveCanvas(mm)
}

func adjacentRoute(cur Route, delta int) Route {
	idx := 0
	for i, r := range spaRoutes {
		if r.id == cur {
			idx = i
			break
		}
	}
	next := (idx + delta + len(spaRoutes)) % len(spaRoutes)
	return spaRoutes[next].id
}

func (m *Model) handleModalOpenMsg(msg tea.Msg) bool {
	switch req := msg.(type) {
	case openModalRequestMsg:
		if req.kind == modalProfileSwitcher {
			m.openProfileSwitcher()
		}
		return true
	case openReviewModalMsg:
		m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
		return true
	case openMatchModalMsg:
		m.openMatchModal(req)
		return true
	case openDeleteToolConfirmMsg:
		m.openDeleteToolConfirmModal(req)
		return true
	case openAddProviderModalMsg:
		m.openAddProviderModal()
		return true
	case openTokenModalMsg:
		m.openTokenModal(req.gwName)
		return true
	case openNewPresetModalMsg:
		m.openNewPresetModal(req)
		return true
	}
	return false
}

func (m *Model) closeWarmChatSession() {
	if m.permChat != nil {
		m.permChat.CloseSession()
		m.permChat = nil
	}
	if m.warmChatSession != nil {
		m.warmChatSession.Close()
		m.warmChatSession = nil
		m.warmChatProfile = ""
	}
}

func (m *Model) openPermChat() tea.Cmd {
	if m.state == nil || m.state.isReadOnly() {
		return nil
	}
	m.route = RouteProfileChat
	m.focus = FocusCanvas
	if m.width < spaPinnedSidebarMinW {
		m.drawerOpen = false
	}
	cmd := m.ensurePermChat()
	m.propagateSize()
	return cmd
}

func (m *Model) switchToManualSettings() tea.Cmd {
	target := m.lastManualRoute
	if target == "" || target == RouteProfileChat || !target.IsValid() {
		target = RouteProfileOverview
	}
	return m.activateRoute(target, true)
}

func (m *Model) ensurePermChat() tea.Cmd {
	if m.state == nil || m.state.isReadOnly() {
		return nil
	}
	curRev := m.state.stageRevision()
	contentW, contentH := m.chatCanvasDims()
	if m.permChat != nil && m.warmChatProfile == m.activeProfile && m.warmChatStageRev == curRev {
		m.permChat.SetSize(contentW, contentH)
		return nil
	}
	cfg := m.state.draftConfig()
	projectRoot := m.state.projectRoot
	if fsutil.IsNeutralProjectDir(projectRoot, m.state.homeDir) {
		projectRoot = ""
	}

	allowedScopes := []session.Scope{session.ScopeProfile}
	defaultScope := session.ScopeProfile
	if projectRoot != "" {
		allowedScopes = []session.Scope{session.ScopeProject, session.ScopeProfile}
		if profileMatchesProjectRoot(cfg, m.activeProfile, projectRoot) {
			defaultScope = session.ScopeProject
		}
	}

	var posture agentquery.PostureSnapshot
	var detected []string
	if m.state.deps.PostureBuilder != nil {
		posture = m.state.deps.PostureBuilder(cfg, m.activeProfile, projectRoot, m.state.homeDir)
		detected = posture.DetectedMarkers
	} else {
		harnessName := ""
		if cfg != nil {
			if ctx, ok := cfg.Contexts[m.activeProfile]; ok && strings.TrimSpace(ctx.Agent) != "" {
				if h := cfg.HarnessOf(ctx.Agent); h != "." {
					harnessName = h
				}
			}
		}
		if projectRoot != "" {
			detected = capability.DetectProject(os.DirFS(projectRoot))
		}
		posture = agentquery.PostureSnapshot{
			Profile:         m.activeProfile,
			Harness:         harnessName,
			ProjectRoot:     projectRoot,
			DetectedMarkers: detected,
		}
	}
	if override := strings.TrimSpace(m.cfg.AgentOverride); override != "" {
		if cfg != nil {
			posture.Harness = cfg.HarnessOf(override)
		} else {
			posture.Harness = override
		}
	}

	enabledCaps := enabledCapabilitiesForScope(cfg, m.activeProfile, defaultScope)
	var chips []permchat.SuggestionChip
	for i, capName := range detected {
		if enabledCaps[strings.TrimSpace(capName)] {
			continue
		}
		chips = append(chips, permchat.SuggestionChip{
			ID:     fmt.Sprintf("det-%d", i),
			Kind:   session.ProposalKindCapability,
			Value:  capName,
			Source: "detected",
		})
	}

	var sess *agentquery.Session
	var initErr string
	if m.warmChatSession != nil && m.warmChatProfile == m.activeProfile && m.warmChatStageRev == curRev {
		sess = m.warmChatSession
		sess.UpdateLiveContext(cfg, defaultScope, posture, session.ValidateOptions{
			AllowPresetFork:      true,
			AllowProfileSettings: true,
			ActiveGuards:         posture.ActiveGuards,
		})
	} else {
		m.closeWarmChatSession()
		if strings.TrimSpace(posture.Harness) == "" || strings.TrimSpace(posture.Harness) == "." {
			initErr = "No assistant configured — press Shift+O → AI Providers & Keys to set one up."
		} else if m.state.deps.AgentQuery != nil {
			s, err := m.state.deps.AgentQuery(cfg, m.activeProfile, projectRoot, m.state.homeDir, posture)
			if err != nil {
				initErr = formatChatQueryError(err)
			} else {
				sess = s
				m.warmChatSession = s
				m.warmChatProfile = m.activeProfile
				m.warmChatStageRev = curRev
			}
		}
	}

	pm := permchat.New(permchat.Config{
		Theme:                m.theme,
		ProfileName:          m.activeProfile,
		Harness:              posture.Harness,
		ProjectRoot:          projectRoot,
		HomeDir:              m.state.homeDir,
		Config:               cfg,
		PathVars:             session.PathVars{Home: m.state.homeDir, ProjectRoot: projectRoot, ConfigDir: m.state.configDir},
		DefaultScope:         defaultScope,
		AllowedScopes:        allowedScopes,
		LockScope:            len(allowedScopes) <= 1,
		StartUnfocused:       true,
		AllowPresetFork:      true,
		AllowProfileSettings: true,
		Embedded:             true,
		ActiveGuards:         posture.ActiveGuards,
		DetectedSuggestions:  chips,
		Session:              sess,
		ExtractLockedStore:   m.state.deps.ExtractLockedStore,
		UnlockStore:          m.state.deps.UnlockStore,
		Width:                contentW,
		Height:               contentH,
	})
	if initErr != "" {
		pm.SetError(initErr)
	}
	m.permChat = &pm
	m.warmChatStageRev = curRev
	// Zero eager WarmCmd on open: permchat warms lazily when the user focuses/submits a prompt.
	return nil
}

func profileMatchesProjectRoot(cfg *config.Config, profileName, projectRoot string) bool {
	if cfg == nil || profileName == "" || projectRoot == "" {
		return false
	}
	rc, err := aidectx.Resolve(cfg, projectRoot, aidectx.GitRemotes(projectRoot))
	return err == nil && rc != nil && rc.Name == profileName
}

func enabledCapabilitiesForScope(cfg *config.Config, profileName string, scope session.Scope) map[string]bool {
	enabled := make(map[string]bool)
	if cfg == nil {
		return enabled
	}
	if ctx, ok := cfg.Contexts[profileName]; ok {
		for _, c := range ctx.Capabilities {
			if name := strings.TrimSpace(c); name != "" {
				enabled[name] = true
			}
		}
	}
	if scope == session.ScopeProject && cfg.ProjectOverride != nil {
		for _, c := range cfg.ProjectOverride.Capabilities {
			if name := strings.TrimSpace(c); name != "" {
				enabled[name] = true
			}
		}
		for _, c := range cfg.ProjectOverride.DisabledCapabilities {
			delete(enabled, strings.TrimSpace(c))
		}
	}
	return enabled
}

func formatChatQueryError(err error) string {
	msg := strings.TrimSpace(err.Error())
	if !strings.Contains(msg, "Shift+O") {
		return msg + " (press Shift+O → AI Providers & Keys)"
	}
	return msg
}

func (m *Model) saveProjectProposal(items []session.ValidatedProposalItem) (bool, error) {
	if m.state == nil || m.state.isReadOnly() {
		return false, fmt.Errorf("configuration is read-only")
	}
	projectRoot := m.state.projectRoot
	if projectRoot == "" || fsutil.IsNeutralProjectDir(projectRoot, m.state.homeDir) {
		return false, fmt.Errorf("cannot save project settings in a neutral directory; switch scope to profile")
	}
	poPath, err := config.ProjectConfigWriteTarget(projectRoot, false)
	if err != nil {
		return false, err
	}
	if fsutil.IsNeutralProjectDir(filepath.Dir(poPath), m.state.homeDir) {
		return false, fmt.Errorf("refusing to write project config in neutral directory %s", filepath.Dir(poPath))
	}
	if info, lerr := os.Lstat(poPath); lerr == nil && info.Mode()&os.ModeSymlink != 0 {
		return false, fmt.Errorf("refusing to modify symlinked project config %s", poPath)
	}
	po, err := config.LoadProjectOverrideFile(poPath)
	if err != nil {
		return false, fmt.Errorf("loading project config %s: %w", poPath, err)
	}
	if err := applyProposalToProjectOverride(po, items); err != nil {
		return false, err
	}
	store := m.state.deps.TrustStore
	if store == nil {
		store = trust.DefaultStore()
	}
	_, checkErr := store.CheckFile(poPath)
	isNew := errors.Is(checkErr, os.ErrNotExist)
	if isNew {
		data, err := yamlnode.Marshal(po)
		if err != nil {
			return false, fmt.Errorf("marshaling project override: %w", err)
		}
		data = schemas.EnsureModeline(data, schemas.DefaultURL(schemas.KindProject))
		if err := fsutil.AtomicWriteNoFollow(poPath, data); err != nil {
			return false, err
		}
		canonical, err := trust.CanonicalPath(poPath)
		if err != nil {
			return false, fmt.Errorf("resolving written project config %s: %w", poPath, err)
		}
		// Trust the exact approved bytes written above, never a later re-read
		// from the editable checkout (TOCTOU guard).
		if err := store.Trust(canonical, data); err != nil {
			return false, fmt.Errorf("recording trust for %s: %w", poPath, err)
		}
		return true, nil
	}
	if err := config.WriteProjectOverrideWithTrust(poPath, po, store); err != nil {
		return false, err
	}
	after, err := store.CheckFile(poPath)
	return err == nil && after.Status == trust.Trusted, nil
}

func applyProposalToProjectOverride(po *config.ProjectOverride, items []session.ValidatedProposalItem) error {
	appendUnique := func(dst *[]string, v string) {
		if !slices.Contains(*dst, v) {
			*dst = append(*dst, v)
		}
	}
	ensureSandbox := func() *config.SandboxPolicy {
		if po.Sandbox == nil {
			po.Sandbox = &config.SandboxPolicy{}
		}
		return po.Sandbox
	}
	for _, it := range items {
		if it.Status == session.Blocked {
			continue
		}
		val := strings.TrimSpace(it.Value)
		if val == "" {
			continue
		}
		switch it.Kind {
		case session.ProposalKindCapability:
			appendUnique(&po.Capabilities, val)
			po.DisabledCapabilities = slices.DeleteFunc(po.DisabledCapabilities, func(s string) bool {
				return s == val
			})
		case session.ProposalKindReadable:
			sb := ensureSandbox()
			appendUnique(&sb.ReadableExtra, val)
		case session.ProposalKindWritable:
			sb := ensureSandbox()
			appendUnique(&sb.WritableExtra, val)
		case session.ProposalKindDeny:
			sb := ensureSandbox()
			appendUnique(&sb.DeniedExtra, val)
		case session.ProposalKindEnvAllow:
			sb := ensureSandbox()
			appendUnique(&sb.EnvAllow, val)
		case session.ProposalKindUnguard:
			sb := ensureSandbox()
			appendUnique(&sb.Unguard, val)
		case session.ProposalKindNetworkMode:
			sb := ensureSandbox()
			if sb.Network == nil {
				sb.Network = &config.NetworkPolicy{}
			}
			sb.Network.Mode = val
		case session.ProposalKindAllowPort:
			port, err := strconv.Atoi(val)
			if err != nil || port <= 0 || port > 65535 {
				return fmt.Errorf("invalid port %q", val)
			}
			sb := ensureSandbox()
			if sb.Network == nil {
				sb.Network = &config.NetworkPolicy{}
			}
			if !slices.Contains(sb.Network.AllowPorts, port) {
				sb.Network.AllowPorts = append(sb.Network.AllowPorts, port)
			}
		case session.ProposalKindDefaultAgent:
			po.Agent = val
		case session.ProposalKindNewCapability, session.ProposalKindMatchRule:
			return fmt.Errorf("%s cannot be saved to ./.aide.yaml; switch scope to profile", it.Kind)
		}
	}
	return nil
}

func (m *Model) clearTransientBanners() {
	m.toast = ""
	m.toastIsErr = false
	m.general.infoMsg, m.general.errMsg = "", ""
	m.tools.infoMsg, m.tools.errMsg = "", ""
	m.tools.editor.infoMsg, m.tools.editor.warnMsg, m.tools.editor.errMsg = "", "", ""
	m.providers.infoMsg, m.providers.errMsg = "", ""
	m.access.infoMsg, m.access.warnMsg, m.access.errMsg = "", "", ""
	m.blocked.infoMsg, m.blocked.warnMsg, m.blocked.errMsg = "", "", ""
	m.presets.infoMsg, m.presets.warnMsg, m.presets.errMsg = "", "", ""
	m.health.infoMsg, m.health.errMsg = "", ""
}

func (m *Model) activateRoute(r Route, focusCanvas bool) tea.Cmd {
	if !r.IsValid() {
		return nil
	}
	prevRoute := m.route
	m.route = r
	if r != RouteProfileChat {
		m.lastManualRoute = r
	}
	if prevRoute != r {
		m.clearTransientBanners()
		m.state.clearUndo()
	}
	if focusCanvas {
		m.focus = FocusCanvas
		if m.width < spaPinnedSidebarMinW {
			m.drawerOpen = false
		}
	}
	m.state.errMsg = ""
	if prevRoute == RouteSystemUsage && r != RouteSystemUsage {
		_ = m.usage.SetActive(false)
	}
	var cmd tea.Cmd
	switch r {
	case RouteProfileOverview:
		m.overview.SyncWithDoctor(m.activeProfile, m.doctorReportPtr())
	case RouteProfileChat:
		cmd = m.ensurePermChat()
	case RouteProfileGeneral:
		m.general.SyncFromState(m.activeProfile)
	case RouteProfileTools:
		m.tools.SyncFromState(m.activeProfile)
	case RouteProfileProviders:
		m.providers.SyncFromState(m.activeProfile)
	case RouteProfileAccess:
		m.access.SyncFromState(m.activeProfile)
	case RouteSharedBlocked:
		m.blocked.SyncFromState()
	case RouteSharedPresets:
		m.presets.SyncFromState()
	case RouteSystemHealth:
		cmd1 := m.health.SyncFromState(m.activeProfile)
		cmd2 := m.health.EnsureLoaded(m.activeProfile)
		cmd = batchCmds(cmd1, cmd2)
	case RouteSystemUsage:
		cmd1 := m.usage.SyncFromState(m.activeProfile)
		cmd2 := m.usage.SetActive(true)
		cmd3 := m.usage.EnsureLoaded()
		cmd = batchCmds(cmd1, cmd2, cmd3)
	}
	m.propagateSize()
	return cmd
}

func (m *Model) switchActiveProfile(target, toast string) tea.Cmd {
	if m.saving || target == "" || (m.permChat != nil && m.permChat.HasActiveYubiKeyModal()) {
		return nil
	}
	cfg := m.state.draftConfig()
	if cfg != nil {
		if _, ok := cfg.Contexts[target]; !ok {
			return nil
		}
	}
	m.closeWarmChatSession()
	m.activeProfile = target
	m.ensureValidActiveProfile(target)
	if m.state != nil && m.state.deps.OnProfileSwitch != nil {
		m.state.deps.OnProfileSwitch(m.activeProfile)
	}
	m.state.clearUndo()
	if toast != "" {
		m.setToast(toast)
	}
	return m.syncActiveProfileViews()
}

func (m *Model) ensureValidActiveProfile(preferred string) {
	cfg := m.state.draftConfig()
	if cfg == nil || len(cfg.Contexts) == 0 {
		return
	}
	if _, ok := cfg.Contexts[m.activeProfile]; ok {
		return
	}
	if preferred != "" {
		if _, ok := cfg.Contexts[preferred]; ok {
			m.activeProfile = preferred
			return
		}
	}
	if cfg.DefaultContext != "" {
		if _, ok := cfg.Contexts[cfg.DefaultContext]; ok {
			m.activeProfile = cfg.DefaultContext
			return
		}
	}
	if names := sortedMapKeys(cfg.Contexts); len(names) > 0 {
		m.activeProfile = names[0]
	}
}

func (m *Model) syncAllViews() tea.Cmd {
	m.ensureValidActiveProfile("")
	m.overview.SyncWithDoctor(m.activeProfile, m.doctorReportPtr())
	m.general.SyncFromState(m.activeProfile)
	m.tools.SyncFromState(m.activeProfile)
	m.providers.SyncFromState(m.activeProfile)
	m.access.SyncFromState(m.activeProfile)
	m.blocked.SyncFromState()
	m.presets.SyncFromState()
	return batchCmds(
		m.health.SyncFromState(m.activeProfile),
		m.usage.SyncFromState(m.activeProfile),
	)
}

func (m *Model) syncActiveProfileViews() tea.Cmd {
	cmds := []tea.Cmd{m.syncAllViews()}
	if m.route == RouteProfileChat {
		cmds = append(cmds, m.ensurePermChat())
	}
	if m.route == RouteSystemHealth {
		cmds = append(cmds, m.health.EnsureLoaded(m.activeProfile))
	}
	if m.route == RouteSystemUsage {
		cmds = append(cmds, m.usage.EnsureLoaded())
	}
	return batchCmds(cmds...)
}

func (m *Model) reloadAll(status string) tea.Cmd {
	return m.reloadAllWithActivate(status, true)
}

func (m *Model) reloadAllWithActivate(status string, reactivate bool) tea.Cmd {
	m.closeWarmChatSession()
	m.state.reload()
	m.state.statusMsg = status
	m.state.errMsg = ""
	m.clearTransientBanners()
	m.health.syncLoaded = false
	m.health.docLoaded = false
	m.setToast(status)
	m.ensureValidActiveProfile("")
	cmds := []tea.Cmd{m.syncAllViews()}
	if reactivate {
		cmds = append(cmds, m.activateRoute(m.route, m.focus == FocusCanvas))
	}
	return batchCmds(cmds...)
}

func (m *Model) setToast(msg string) {
	m.toast = msg
	m.toastIsErr = false
}

func (m *Model) setToastErr(msg string) {
	m.toast = msg
	m.toastIsErr = true
}

func (m Model) isStageDirty() bool {
	return m.state != nil && m.state.stage != nil && m.state.stage.Dirty()
}

func (m Model) stageValidateDeps() StageValidateDeps {
	return StageValidateDeps{
		HomeDir:            m.state.homeDir,
		ConfigDir:          m.state.configDir,
		ProjectRoot:        m.state.projectRoot,
		DiscoverAgeKey:     m.cfg.Deps.DiscoverAgeKey,
		DiscoverRecipients: effectiveDiscoverRecipients(m.cfg.Deps),
	}
}

func (m *Model) zeroPendingSecrets() {
	if m.state != nil && m.state.stage != nil {
		m.state.stage.ZeroPendingSecrets()
	}
	m.setup.cancelInput()
	m.setup.clearSecretValue()
	m.clearTransientModalInputs()
}

func (m *Model) cancelCommitAndDrain() {
	m.closeWarmChatSession()
	sess := m.commitSess
	if sess == nil && m.state != nil {
		sess = m.state.activeCommit
	}
	if sess != nil {
		sess.Cancel()
		sess.WaitDrain(commitDrainTimeout)
	}
	m.commitSess = nil
	if m.state != nil {
		m.state.activeCommit = nil
		if m.state.onboardRun != nil && m.state.onboardRun.sess != nil {
			m.state.onboardRun.sess.Cancel()
			m.state.onboardRun.sess.WaitDrain(commitDrainTimeout)
			m.state.onboardRun = nil
		}
		if m.state.provRun != nil && m.state.provRun.sess != nil {
			m.state.provRun.sess.Cancel()
			m.state.provRun.sess.WaitDrain(commitDrainTimeout)
			m.state.provRun = nil
		}
	}
	m.saving = false
	m.yubikey.Reset()
	m.setup.ykVisible = false
	m.setup.ykModal.Reset()
	m.health.ykVisible = false
	m.health.ykModal.Reset()
	m.zeroPendingSecrets()
}

func (m Model) startCommit(forceOverwrite bool, after reviewAfterAction) (tea.Model, tea.Cmd) {
	if m.state == nil || m.state.stage == nil {
		m.review.SetError("configuration stage is not initialized")
		return m, nil
	}
	sess := startCommitSession(commitSessionParams{
		stage:              m.state.stage,
		configDir:          m.state.configDir,
		configPath:         m.state.configPath,
		homeDir:            m.state.homeDir,
		forceOverwrite:     forceOverwrite,
		afterAction:        after,
		prepareFn:          m.cfg.Deps.PrepareSecretKeys,
		discoverRecipients: effectiveDiscoverRecipients(m.cfg.Deps),
	})
	m.commitSess = sess
	m.state.activeCommit = sess
	m.saving = true
	m.yubikey.Reset()
	m.yubikey.SetSize(m.width, m.height)
	return m, waitCommitCmd(sess)
}

func (m Model) handleReviewAction(act reviewAction, prevCmd tea.Cmd) (tea.Model, tea.Cmd) {
	switch act {
	case reviewActionNone:
		return m, prevCmd

	case reviewActionClose:
		m.review.Close()
		if m.route == RouteProfileChat && m.permChat == nil {
			return m, batchCmds(prevCmd, m.ensurePermChat())
		}
		return m, prevCmd

	case reviewActionCommit:
		return m.startCommit(false, m.review.afterAction())

	case reviewActionForceCommit:
		return m.startCommit(true, m.review.afterAction())

	case reviewActionDiscard:
		after := m.review.afterAction()
		if m.state.stage != nil {
			m.state.stage.DiscardAll()
			m.state.syncCfgFromStage()
			m.state.clearUndo()
		}
		m.review.Close()
		m.clearTransientBanners()
		m.ensureValidActiveProfile("")
		syncCmd := m.syncAllViews()
		switch after {
		case reviewAfterExit:
			m.closeWarmChatSession()
			return m, tea.Quit
		case reviewAfterReload:
			return m, batchCmds(syncCmd, m.reloadAll("Discarded changes and reloaded configuration"))
		default:
			m.setToast("Discarded staged changes")
			if m.route == RouteProfileChat && m.permChat == nil {
				return m, batchCmds(syncCmd, m.ensurePermChat())
			}
			return m, syncCmd
		}

	case reviewActionReloadDiscard:
		m.review.Close()
		return m, m.reloadAll("Reloaded configuration from disk")

	case reviewActionConfirmOnboard:
		if m.state.stage != nil {
			m.state.stage.DiscardAll()
			m.state.syncCfgFromStage()
			m.state.clearUndo()
		}
		m.review.Close()
		m.clearTransientBanners()
		m.ensureValidActiveProfile("")
		syncCmd := m.syncAllViews()
		var cmd tea.Cmd
		m.setup, cmd = m.setup.applyOnboarding()
		return m, batchCmds(syncCmd, cmd)
	}
	return m, prevCmd
}

func (m Model) handleCommitDone(msg commitDoneMsg) (tea.Model, tea.Cmd) {
	if msg.sess != m.commitSess {
		return m, nil
	}
	after := msg.sess.afterAction
	m.saving = false
	m.commitSess = nil
	if m.state != nil && m.state.activeCommit == msg.sess {
		m.state.activeCommit = nil
	}
	m.yubikey.Reset()

	if msg.result.conflict {
		m.review.OpenConflict(msg.result.conflictMsg, msg.result.conflictFiles, after, m.width, m.height)
		return m, nil
	}

	if msg.result.err != nil {
		errText := msg.result.err.Error()
		if errors.Is(msg.result.err, errCommitCancelled) {
			errText = "Commit cancelled"
		}
		if msg.result.rollbackErr != nil {
			errText = fmt.Sprintf("%s (rollback error: %v)", errText, msg.result.rollbackErr)
		}
		if !m.review.Active() {
			m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
		}
		m.review.SetError(errText)
		return m, nil
	}

	var savedCfg *config.Config
	var homeDir string
	if m.state != nil {
		homeDir = m.state.homeDir
		if m.state.stage != nil && m.state.stage.Draft() != nil {
			savedCfg = m.state.stage.Draft().Clone()
		}
	}

	m.zeroPendingSecrets()
	cmd := m.reloadAllWithActivate("Saved configuration ✓ · Press Ctrl+] in any running session to reload.", after != reviewAfterExit)
	if savedCfg != nil && savedCfg.Statusline != nil && savedCfg.Statusline.Enabled != nil {
		if rerr := claudeprov.ReconcileClaudeStatusline(savedCfg, homeDir); rerr != nil {
			m.setToastErr(fmt.Sprintf("Saved, but statusline reconcile failed: %v", rerr))
		}
	}
	m.review.Close()

	switch after {
	case reviewAfterExit:
		return m, tea.Quit
	case reviewAfterReload:
		return m, cmd
	default:
		inv := m.usage.Invalidate(m.activeProfile)
		return m, batchCmds(cmd, inv)
	}
}

func (m *Model) propagateSize() {
	_, _, contentW, bodyH := m.canvasDims()
	m.overview.SetSize(contentW, bodyH)
	m.general.SetSize(contentW, bodyH)
	m.tools.SetSize(contentW, bodyH)
	m.providers.SetSize(contentW, bodyH)
	m.access.SetSize(contentW, bodyH)
	m.blocked.SetSize(contentW, bodyH)
	m.presets.SetSize(contentW, bodyH)
	m.health.SetSize(contentW, bodyH)
	m.usage.SetSize(contentW, bodyH)
	m.review.SetSize(m.width, m.height)
	if m.permChat != nil {
		cw, ch := m.chatCanvasDims()
		m.permChat.SetSize(cw, ch)
	}
	m.yubikey.SetSize(m.width, m.height)
	m.setup.SetSize(m.width, m.height)
	m.profFilter.SetWidth(min(max(m.width-14, 16), 56))
	m.cmdFilter.SetWidth(min(max(m.width-14, 16), 60))
	m.ruleInput.SetWidth(min(max(m.width-8, 24), 68))
	m.kvInput.SetWidth(min(max(m.width-8, 24), 66))
}

func (m Model) bannerLines(maxW int) []string {
	var out []string
	switch {
	case m.state.loadErr != "":
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.state.loadErr}.Render(m.theme, maxW)
		if b != "" {
			out = append(out, strings.Split(b, "\n")...)
		}
	case m.state.errMsg != "":
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.state.errMsg}.Render(m.theme, maxW)
		if b != "" {
			out = append(out, strings.Split(b, "\n")...)
		}
	case m.state.stage != nil && m.state.stage.ReadOnly():
		b := tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: m.state.stage.ReadOnlyReason()}.Render(m.theme, maxW)
		if b != "" {
			out = append(out, strings.Split(b, "\n")...)
		}
	}
	return out
}

func (m Model) effectiveChatLayout() string {
	var layout string
	if m.state != nil {
		if cfg := m.state.draftConfig(); cfg != nil {
			layout = cfg.Preferences.EffectiveLaunchpadLayout()
		}
	}
	switch layout {
	case tui.CardLayoutFullscreen:
		return tui.CardLayoutFullscreen
	default:
		// Dashboard always runs in AltScreen, so inline maps to centered.
		return tui.CardLayoutCentered
	}
}

func (m Model) chatCanvasDims() (contentW, contentH int) {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)
	cardW, cardH := tui.CardInnerSize(m.effectiveChatLayout(), maxW, maxH)
	header := m.renderChatHeader(cardW, cardH)
	banners := m.bannerLines(cardW)
	// Header + Banners + Bottom Divider (1) + StatusBar (1)
	contentH = max(cardH-len(header)-len(banners)-2, 3)
	return cardW, contentH
}

func (m Model) renderChatHeader(maxW, maxH int) []string {
	cfg := m.state.draftConfig()
	isDefault := cfg != nil && cfg.DefaultContext == m.activeProfile
	profDirty := dirtyCountForProfile(m.state.stage, cfg, m.activeProfile)
	star := ""
	if isDefault {
		star = " ★"
		if m.theme.NoColor {
			star = " *"
		}
	}
	dirtyBadge := ""
	if profDirty > 0 {
		dirtyBadge = fmt.Sprintf(" ●%d", profDirty)
		if m.theme.NoColor {
			dirtyBadge = fmt.Sprintf(" *%d", profDirty)
		}
	}
	profName := nonEmpty(m.activeProfile, "default")
	subtitle := fmt.Sprintf("Profile (p): %s%s%s", profName, star, dirtyBadge)
	if m.state.isReadOnly() {
		subtitle += " [Read-Only]"
	}

	rightText := "[Shift+O: Manual Settings]"
	if maxW < 72 {
		rightText = "[O: Settings]"
	}
	rightBadge := m.theme.KeyBadge.Render(rightText)
	if m.theme.NoColor {
		rightBadge = rightText
	}
	if zone.DefaultManager != nil {
		rightBadge = zone.Mark("spa-manual-settings", rightBadge)
	}

	if logoHdr := tui.RenderLogoHeading(m.theme, "Config Assistant", subtitle, rightBadge, maxW, maxH); logoHdr != nil {
		if zone.DefaultManager != nil && len(logoHdr) >= 2 {
			if logo := tui.RenderLogo(m.theme, maxW, maxH); len(logo) == tui.LogoHeight {
				prefix := logo[1] + "  "
				if strings.HasPrefix(logoHdr[1], prefix) {
					logoHdr[1] = prefix + zone.Mark("spa-profile", logoHdr[1][len(prefix):])
				}
			}
		}
		return logoHdr
	}

	leftText := fmt.Sprintf("aide · p:%s%s%s", profName, star, dirtyBadge)
	left := m.theme.Header.Render(tui.Truncate(leftText, max(maxW-lipgloss.Width(rightText)-1, 8)))
	if zone.DefaultManager != nil {
		left = zone.Mark("spa-profile", left)
	}
	if lipgloss.Width(left)+1+lipgloss.Width(rightBadge) <= maxW {
		return []string{joinLR(left, rightBadge, maxW)}
	}
	return []string{tui.Truncate(left, maxW)}
}

func (m Model) renderChatStatusBar(maxW int) string {
	hints := "?:ask  tab:grants  space:toggle  enter:save  s:scope  p:profile  q:quit"
	if m.permChat != nil && m.permChat.IsCapturingInput() {
		hints = "enter:ask  tab:grants  ctrl+s:scope  esc:back"
	} else if maxW < 72 {
		hints = "?:ask  O:manual  p:prof  q:quit"
	}
	if m.toast != "" {
		toastStr := m.theme.StatusOK.Render(m.toast)
		if m.toastIsErr {
			toastStr = m.theme.StatusErr.Render(m.toast)
		}
		if m.theme.NoColor {
			toastStr = m.toast
		}
		if maxW >= 96 {
			tw := lipgloss.Width(toastStr)
			leftW := max(maxW-tw-2, 16)
			return joinLR(renderSingleLineHintsFit(m.theme, hints, leftW), toastStr, maxW)
		}
		return tui.Truncate(toastStr, maxW)
	}
	return renderSingleLineHintsFit(m.theme, hints, maxW)
}

func (m Model) renderChatShell(maxW, maxH int) string {
	layout := m.effectiveChatLayout()
	cardW, cardH := tui.CardInnerSize(layout, maxW, maxH)
	if cardW < 1 {
		cardW = 1
	}
	if cardH < 1 {
		cardH = 1
	}
	header := m.renderChatHeader(cardW, cardH)
	banners := m.bannerLines(cardW)
	divider := m.theme.Muted.Render(strings.Repeat("─", cardW))
	if m.theme.NoColor {
		divider = strings.Repeat("─", cardW)
	}
	var statusBar string
	if m.permChat != nil && m.permChat.HasActiveYubiKeyModal() {
		statusBar = tui.RenderKeyHints(m.theme, m.permChat.YubiKeyStatusHint(), cardW)
	} else {
		statusBar = tui.Truncate(m.renderChatStatusBar(cardW), cardW)
	}

	footer := []string{divider, statusBar}
	if cardH < len(footer) {
		footer = footer[len(footer)-cardH:]
	}
	availTop := max(cardH-len(footer), 0)
	var top []string
	top = append(top, header...)
	top = append(top, banners...)
	if len(top) > availTop {
		top = top[:availTop]
	}

	bodyH := max(availTop-len(top), 0)
	var bodyLines []string
	if bodyH > 0 {
		body := clampLines(m.renderActiveCanvas(cardW, bodyH), cardW, bodyH)
		bodyLines = strings.Split(body, "\n")
	}

	lines := make([]string, 0, cardH)
	lines = append(lines, top...)
	lines = append(lines, bodyLines...)
	for len(lines) < cardH-len(footer) {
		lines = append(lines, "")
	}
	lines = append(lines, footer...)

	for i := range lines {
		if lipgloss.Width(lines[i]) > cardW {
			lines[i] = tui.Truncate(lines[i], cardW)
		}
	}
	if len(lines) > cardH {
		lines = lines[:cardH]
	}
	for len(lines) < cardH {
		lines = append(lines, "")
	}

	inner := strings.Join(lines, "\n")
	return tui.RenderCardFrame(m.theme, layout, inner, maxW, maxH)
}

func (m Model) canvasDims() (sbOuterW, cvOuterW, contentW, contentH int) {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)
	banners := m.bannerLines(maxW)
	// TopBar (1) + Banners + StatusBar (1)
	bodyH := max(maxH-2-len(banners), 3)

	if maxW >= spaPinnedSidebarMinW {
		sbOuterW = 31
		if maxW >= 104 {
			sbOuterW = 32
		}
		cvOuterW = max(maxW-sbOuterW-1, 16)
		contentW = max(cvOuterW-4, 16)
		contentH = max(bodyH-2, 3)
		return sbOuterW, cvOuterW, contentW, contentH
	}
	if maxW >= 24 && bodyH >= 5 {
		return 0, maxW, max(maxW-4, 16), max(bodyH-2, 3)
	}
	return 0, maxW, maxW, bodyH
}

func (m Model) isCanvasCapturingInput() bool {
	switch m.route {
	case RouteProfileGeneral:
		return m.general.IsCapturingInput()
	case RouteProfileTools:
		return m.tools.IsCapturingInput()
	case RouteProfileProviders:
		return m.providers.IsCapturingInput()
	case RouteProfileAccess:
		return m.access.IsCapturingInput()
	case RouteSharedBlocked:
		return m.blocked.IsCapturingInput()
	case RouteSharedPresets:
		return m.presets.IsCapturingInput()
	case RouteSystemHealth:
		return m.health.IsCapturingInput()
	case RouteSystemUsage:
		return m.usage.IsCapturingInput()
	case RouteProfileChat:
		return m.focus == FocusCanvas && m.permChat != nil && m.permChat.IsCapturingInput()
	case RouteProfileOverview:
		return false
	default:
		return false
	}
}

func (m Model) activeRouteConsumesHorizontal() bool {
	switch m.route {
	case RouteProfileGeneral:
		return !m.general.focusRules && isSheetCycleRow(m.general.sheet)
	case RouteProfileProviders:
		return m.providers.editing && isSheetCycleRow(m.providers.sheet)
	case RouteProfileAccess:
		if m.access.SelectorFocused() {
			return true
		}
		return !m.access.modeFocused && m.access.panel.tab == AccessProtections && isSheetCycleRow(m.access.panel.protSheet)
	case RouteSharedPresets:
		return m.presets.focusRight
	case RouteSystemHealth:
		return m.health.tab == HealthTabPrefs && isSheetCycleRow(m.health.prefsSheet)
	case RouteProfileTools:
		return m.tools.ConsumesHorizontal()
	case RouteProfileOverview, RouteProfileChat, RouteSharedBlocked, RouteSystemUsage:
		return false
	default:
		return false
	}
}

func (m Model) routeHasInlineFilter() bool {
	switch m.route {
	case RouteProfileGeneral, RouteProfileProviders,
		RouteSharedBlocked, RouteSharedPresets:
		return true
	case RouteProfileTools:
		return !m.tools.editor.active || m.tools.editor.tab != toolTabAdvanced
	case RouteProfileAccess:
		return m.access.panel.tab != AccessProtections
	case RouteSystemHealth:
		return m.health.tab == HealthTabDoctor
	case RouteSystemUsage:
		return m.usage.view.ActiveView() == usageview.ViewSessions
	case RouteProfileOverview:
		return false
	default:
		return false
	}
}

func (m *Model) handleCanvasEsc() bool {
	switch m.route {
	case RouteProfileGeneral:
		return m.general.HandleEsc()
	case RouteProfileTools:
		return m.tools.HandleEsc()
	case RouteProfileProviders:
		return m.providers.HandleEsc()
	case RouteProfileAccess:
		return m.access.HandleEsc()
	case RouteSharedBlocked:
		return m.blocked.HandleEsc()
	case RouteSharedPresets:
		return m.presets.HandleEsc()
	case RouteSystemHealth:
		return m.health.HandleEsc()
	case RouteSystemUsage:
		return m.usage.HandleEsc()
	case RouteProfileChat:
		return m.permChat != nil && m.permChat.HandleEsc()
	case RouteProfileOverview:
		return false
	default:
		return false
	}
}

func (m Model) doctorReportPtr() *doctor.Report {
	if m.health.docLoaded {
		rep := m.health.report
		return &rep
	}
	return nil
}

func (m Model) updateActiveCanvas(msg tea.Msg) (tea.Model, tea.Cmd) {
	prevRev := m.state.stageRevision()
	var cmd tea.Cmd
	docPtr := m.doctorReportPtr()
	switch m.route {
	case RouteProfileOverview:
		m.overview, cmd = m.overview.Update(msg, m.activeProfile, docPtr)
	case RouteProfileChat:
		if m.permChat != nil {
			var pm permchat.Model
			pm, cmd = m.permChat.Update(msg)
			m.permChat = &pm
		}
	case RouteProfileGeneral:
		m.general, cmd = m.general.Update(msg, m.activeProfile)
	case RouteProfileTools:
		m.tools, cmd = m.tools.Update(msg, m.activeProfile)
	case RouteProfileProviders:
		m.providers, cmd = m.providers.Update(msg, m.activeProfile)
	case RouteProfileAccess:
		m.access, cmd = m.access.Update(msg, m.activeProfile)
	case RouteSharedBlocked:
		m.blocked, cmd = m.blocked.Update(msg)
	case RouteSharedPresets:
		m.presets, cmd = m.presets.Update(msg)
	case RouteSystemHealth:
		m.health, cmd = m.health.Update(msg, m.activeProfile)
	case RouteSystemUsage:
		m.usage, cmd = m.usage.Update(msg, m.activeProfile)
	}
	if m.state.stageRevision() != prevRev {
		m.overview.SyncWithDoctor(m.activeProfile, docPtr)
	}
	if req := m.state.takeModalRequest(); req != nil {
		if _, isChat := req.(openPermChatMsg); isChat {
			return m, batchCmds(cmd, m.openPermChat())
		}
		m.handleModalOpenMsg(req)
	}
	return m, cmd
}

// View renders the 9-route SPA shell, top bar, collapsible drawer (<96 cols),
// focus borders, active route canvas, and floating overlays.
func (m Model) View() tea.View {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)

	var out string
	if m.route == RouteProfileChat || (m.permChat != nil && m.permChat.HasActiveYubiKeyModal()) {
		out = m.renderChatShell(maxW, maxH)
	} else {
		topBar := tui.Truncate(m.renderTopBar(maxW), maxW)
		banners := m.bannerLines(maxW)
		statusBar := tui.Truncate(m.renderStatusBar(maxW), maxW)

		bodyH := max(maxH-2-len(banners), 3)
		sbOuterW, cvOuterW, contentW, contentH := m.canvasDims()

		var bodyStr string
		switch {
		case maxW >= spaPinnedSidebarMinW:
			sbInnerW := max(sbOuterW-4, 12)
			sbInnerH := max(bodyH-2, 1)
			sbContent := clampLines(m.renderSidebar(sbInnerW, sbInnerH), sbInnerW, sbInnerH)
			cvContent := clampLines(m.renderActiveCanvas(contentW, contentH), contentW, contentH)
			sbStyle := m.theme.Panel
			if m.focus == FocusSidebar {
				sbStyle = m.theme.PanelFocused
			}
			cvStyle := m.theme.Panel
			if m.focus == FocusCanvas {
				cvStyle = m.theme.PanelFocused
			}
			sbBox := sbStyle.Width(sbOuterW).Render(sbContent)
			if zone.DefaultManager != nil {
				sbBox = zone.Mark("spa-sidebar-box", sbBox)
			}
			cvBox := cvStyle.Width(cvOuterW).Render(cvContent)
			bodyStr = lipgloss.JoinHorizontal(lipgloss.Top, sbBox, " ", cvBox)

		case m.drawerOpen:
			if maxW >= 24 && bodyH >= 5 {
				sbInnerW := max(maxW-4, 12)
				sbInnerH := max(bodyH-2, 1)
				sbContent := clampLines(m.renderSidebar(sbInnerW, sbInnerH), sbInnerW, sbInnerH)
				sbStyle := m.theme.PanelFocused
				bodyStr = sbStyle.Width(maxW).Render(sbContent)
				if zone.DefaultManager != nil {
					bodyStr = zone.Mark("spa-sidebar-box", bodyStr)
				}
			} else {
				bodyStr = clampLines(m.renderSidebar(maxW, bodyH), maxW, bodyH)
			}

		default:
			cvContent := clampLines(m.renderActiveCanvas(contentW, contentH), contentW, contentH)
			if maxW >= 24 && bodyH >= 5 {
				cvStyle := m.theme.Panel
				if m.focus == FocusCanvas {
					cvStyle = m.theme.PanelFocused
				}
				bodyStr = cvStyle.Width(cvOuterW).Render(cvContent)
			} else {
				bodyStr = cvContent
			}
		}

		var lines []string
		lines = append(lines, topBar)
		lines = append(lines, banners...)
		lines = append(lines, strings.Split(bodyStr, "\n")...)
		lines = append(lines, statusBar)

		for i := range lines {
			if lipgloss.Width(lines[i]) > maxW {
				lines[i] = tui.Truncate(lines[i], maxW)
			}
		}
		if len(lines) > maxH {
			lines = lines[:maxH]
		}

		out = strings.Join(lines, "\n")
	}
	if zone.DefaultManager != nil {
		out = zone.Scan(out)
	}

	var modalView string
	switch {
	case m.saving:
		modalView = m.yubikey.View(maxW, maxH)
	case m.setup.ykVisible:
		modalView = m.setup.ykModal.View(maxW, maxH)
	case m.health.ykVisible:
		modalView = m.health.ykModal.View(maxW, maxH)
	case m.permChat != nil && m.permChat.HasActiveYubiKeyModal():
		// permChat's YubiKey unlock modal is already rendered inside renderChatShell();
		// suppress review and modalStack overlays so the unlock prompt stays on top.
	case m.review.Active():
		modalView = m.review.View(maxW, maxH)
	default:
		if topKind, hasModal := m.topModal(); hasModal {
			modalView = m.renderTopModal(maxW, maxH, topKind)
		}
	}
	if modalView != "" {
		out = renderFloatingModal(out, modalView, maxW, maxH, m.theme)
		if zone.DefaultManager != nil {
			out = zone.Scan(out)
		}
	}

	v := tea.NewView(out)
	if m.cfg.UseAltScreen && !m.cfg.Embedded {
		v.AltScreen = true
	}
	if m.cfg.UseAltScreen || m.cfg.Embedded {
		v.MouseMode = tea.MouseModeCellMotion
	}
	if m.cfg.Embedded {
		v.DisableBracketedPasteMode = true
	}
	return v
}

func (m Model) renderTopBar(maxW int) string {
	cfg := m.state.draftConfig()
	isDefault := cfg != nil && cfg.DefaultContext == m.activeProfile
	profDirty := dirtyCountForProfile(m.state.stage, cfg, m.activeProfile)
	totalDirty := 0
	if m.state != nil && m.state.stage != nil {
		totalDirty = len(m.state.stage.Diff())
	}

	var leftParts []string
	if maxW < spaPinnedSidebarMinW {
		btn := m.theme.KeyBadge.Render("[☰]")
		if m.theme.NoColor {
			btn = "[=]"
		}
		if m.drawerOpen && !m.theme.NoColor {
			btn = m.theme.TabActive.Padding(0, 0).Render("[☰]")
		}
		if zone.DefaultManager != nil {
			btn = zone.Mark("spa-drawer", btn)
		}
		leftParts = append(leftParts, btn)
	}

	brand := m.theme.Header.Render("aide")
	leftParts = append(leftParts, brand)

	star := ""
	if isDefault {
		star = " ★"
		if m.theme.NoColor {
			star = " *"
		}
	}
	dirtyBadge := ""
	if profDirty > 0 {
		dirtyBadge = fmt.Sprintf(" ●%d", profDirty)
		if m.theme.NoColor {
			dirtyBadge = fmt.Sprintf(" *%d", profDirty)
		}
	}
	profKey := " p"
	if maxW < spaPinnedSidebarMinW {
		profKey = ""
	}
	profText := fmt.Sprintf("[▾ %s%s%s%s]", nonEmpty(m.activeProfile, "default"), star, dirtyBadge, profKey)
	profPill := m.theme.PillAccent.Render(profText)
	if !m.theme.NoColor {
		profPill = profileColorStyle(m.activeProfile).Render(profText)
	}
	if m.theme.NoColor {
		profPill = profText
	}
	if zone.DefaultManager != nil {
		profPill = zone.Mark("spa-profile", profPill)
	}
	leftParts = append(leftParts, profPill)
	if m.state.isReadOnly() {
		roPill := m.theme.StatusWarn.Render("[Read-Only]")
		if m.theme.NoColor {
			roPill = "[Read-Only]"
		}
		leftParts = append(leftParts, roPill)
	}

	saveText := "[✓ Saved w]"
	saveStyle := m.theme.StatusOK
	if maxW < spaPinnedSidebarMinW {
		saveText = "[✓ Saved]"
	}
	switch {
	case m.state.isReadOnly():
		saveText = "[Read-Only]"
		saveStyle = m.theme.StatusWarn
	case totalDirty > 0:
		saveText = fmt.Sprintf("[● %d unsaved w]", totalDirty)
		if maxW < spaPinnedSidebarMinW {
			saveText = fmt.Sprintf("[● %d unsaved]", totalDirty)
		}
		if m.theme.NoColor {
			saveText = fmt.Sprintf("[* %d unsaved]", totalDirty)
		}
		saveStyle = m.theme.PillWarn
	case m.theme.NoColor:
		saveText = "[Saved]"
	}
	savePill := saveStyle.Render(saveText)
	if m.theme.NoColor {
		savePill = saveText
	}
	if zone.DefaultManager != nil {
		savePill = zone.Mark("spa-save", savePill)
	}

	askText := "[? Ask Agent]"
	askPill := m.theme.StatusInfo.Render(askText)
	if m.route == RouteProfileChat && !m.theme.NoColor {
		askPill = m.theme.TabActive.Padding(0, 0).Render(askText)
	}
	if m.theme.NoColor {
		askPill = askText
	}
	if zone.DefaultManager != nil {
		askPill = zone.Mark("spa-ask-agent", askPill)
	}

	cmdText := "[: Commands…]"
	if maxW < spaPinnedSidebarMinW {
		cmdText = "[:]"
	}
	cmdPill := m.theme.Muted.Render(cmdText)
	if zone.DefaultManager != nil {
		cmdPill = zone.Mark("spa-cmd", cmdPill)
	}

	left := strings.Join(leftParts, " ")
	leftW := lipgloss.Width(left)
	saveW := lipgloss.Width(savePill)
	centerBoth := askPill + "  " + cmdPill
	centerBothW := lipgloss.Width(centerBoth)
	cmdW := lipgloss.Width(cmdPill)

	if leftW+1+centerBothW+1+saveW <= maxW {
		gapL := max((maxW-leftW-centerBothW-saveW)/2, 1)
		gapR := max(maxW-leftW-gapL-centerBothW-saveW, 1)
		return tui.Truncate(left+strings.Repeat(" ", gapL)+centerBoth+strings.Repeat(" ", gapR)+savePill, maxW)
	}
	if leftW+1+cmdW+1+saveW <= maxW {
		gapL := max((maxW-leftW-cmdW-saveW)/2, 1)
		gapR := max(maxW-leftW-gapL-cmdW-saveW, 1)
		return tui.Truncate(left+strings.Repeat(" ", gapL)+cmdPill+strings.Repeat(" ", gapR)+savePill, maxW)
	}
	if leftW+1+saveW <= maxW {
		return joinLR(left, savePill, maxW)
	}
	return tui.Truncate(left, maxW)
}

func (m Model) renderStatusBar(maxW int) string {
	hints := "?:ask agent  p:profile  ::commands  w:save  Tab/h/l:focus  j/k:move  Esc:back  q:quit"
	if m.width < spaPinnedSidebarMinW {
		hints = "?:ask  p:prof  ::cmd  w:save  b:menu  q:quit"
	}
	if m.cfg.Embedded {
		hints = "?:ask agent  p:profile  ::commands  w:save  Tab/h/l:focus  q:back to modal"
		if m.width < spaPinnedSidebarMinW {
			hints = "?:ask  p:prof  w:save  b:menu  q:back to modal"
		}
		if maxW < 46 {
			hints = "?:ask  b:menu  w:save  q:back to modal"
		}
	}
	if m.toast != "" {
		toastStr := m.theme.StatusOK.Render(m.toast)
		if m.toastIsErr {
			toastStr = m.theme.StatusErr.Render(m.toast)
		}
		if m.theme.NoColor {
			toastStr = m.toast
		}
		if maxW >= 64 {
			tw := lipgloss.Width(toastStr)
			leftW := max(maxW-tw-2, 16)
			return joinLR(renderSingleLineHintsFit(m.theme, hints, leftW), toastStr, maxW)
		}
		return tui.Truncate(toastStr, maxW)
	}
	return renderSingleLineHintsFit(m.theme, hints, maxW)
}

func renderSingleLineHintsFit(theme tui.Theme, raw string, maxW int) string {
	w := max(maxW, 1)
	tokens := strings.Split(raw, "  ")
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
		if lipgloss.Width(cur)+2+lipgloss.Width(tok) <= w {
			cur += "  " + tok
		} else {
			break
		}
	}
	return tui.RenderKeyHints(theme, cur, w)
}

func (m Model) renderSidebar(innerW, innerH int) string {
	var navLines []string
	hdr := "Navigation"
	if m.focus == FocusSidebar {
		hdr = "▸ Navigation"
	}
	navLines = append(navLines, m.theme.Title.Render(tui.Truncate(hdr, innerW)))

	cfg := m.state.draftConfig()
	groups := []routeGroup{routeGroupProfile, routeGroupAllProfiles, routeGroupSystem}
	showSpacers := innerH >= 15
	for gi, grp := range groups {
		if gi > 0 && showSpacers {
			navLines = append(navLines, "")
		}
		grpLabel := string(grp)
		if grp == routeGroupProfile && m.activeProfile != "" {
			grpLabel = fmt.Sprintf("PROFILE (%s)", m.activeProfile)
		}
		navLines = append(navLines, renderSidebarGroupHeader(m.theme, grpLabel, innerW))
		for _, spec := range spaRoutes {
			if spec.group != grp {
				continue
			}
			active := m.route == spec.id
			marker := "  "
			if active {
				marker = "▸ "
			}
			badge := m.sidebarBadge(cfg, spec.id)
			var rowStr string
			if badge != "" {
				labelW := max(innerW-lipgloss.Width(marker)-lipgloss.Width(badge)-1, 4)
				labelText := tui.Truncate(spec.label, labelW)
				rowStr = joinLR(marker+labelText, badge, innerW)
			} else {
				rowStr = padRightTruncate(marker+spec.label, innerW)
			}
			if active {
				if m.theme.NoColor {
					rowStr = m.theme.Title.Render(rowStr)
				} else {
					rowStr = m.theme.TabActive.Padding(0, 0).Width(innerW).Render(rowStr)
				}
			} else {
				rowStr = m.theme.Text.Render(rowStr)
			}
			if zone.DefaultManager != nil {
				rowStr = zone.Mark("spa-route-"+string(spec.id), rowStr)
			}
			navLines = append(navLines, rowStr)
		}
	}
	var lines []string
	if logo := tui.RenderLogo(m.theme, innerW, innerH); len(logo) == tui.LogoHeight && len(navLines)+len(logo)+1 <= innerH {
		lines = append(lines, logo...)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
	}
	lines = append(lines, navLines...)
	if len(lines) > innerH {
		lines = lines[:innerH]
	}
	return strings.Join(lines, "\n")
}

func (m Model) sidebarBadge(cfg *config.Config, r Route) string {
	if cfg == nil {
		return ""
	}
	ctx, ok := cfg.Contexts[m.activeProfile]
	switch r {
	case RouteProfileGeneral:
		if ok && len(ctx.Match) > 0 {
			return fmt.Sprintf("%d", len(ctx.Match))
		}
	case RouteProfileTools:
		if ok && len(ctx.Capabilities) > 0 {
			return fmt.Sprintf("%d", len(ctx.Capabilities))
		}
	case RouteProfileProviders:
		if ok && len(ctx.Gateways) > 0 {
			return fmt.Sprintf("%d", len(ctx.Gateways))
		}
	case RouteProfileAccess:
		if ok {
			_, pol := resolvedProfilePolicy(cfg, ctx)
			if pol != nil {
				cnt := len(pol.Readable) + len(pol.ReadableExtra) + len(pol.Writable) + len(pol.WritableExtra) +
					len(pol.Denied) + len(pol.DeniedExtra) + len(pol.EnvAllow) + len(pol.EnvDeny)
				if cnt > 0 {
					return fmt.Sprintf("%d", cnt)
				}
			}
		}
	case RouteSharedBlocked:
		cnt := len(cfg.NeverAllow) + len(cfg.NeverAllowEnv)
		if cnt > 0 {
			return fmt.Sprintf("%d", cnt)
		}
	case RouteSharedPresets:
		if len(cfg.Sandboxes) > 0 {
			return fmt.Sprintf("%d", len(cfg.Sandboxes))
		}
	case RouteSystemHealth:
		if m.overview.cachedProfile == m.activeProfile && len(m.overview.cachedIssues) > 0 {
			return fmt.Sprintf("!%d", len(m.overview.cachedIssues))
		}
		return "✓"
	case RouteProfileChat:
		return "?"
	case RouteProfileOverview, RouteSystemUsage:
	}
	return ""
}

func (m Model) renderActiveCanvas(contentW, contentH int) string {
	if m.permChat != nil && m.permChat.HasActiveYubiKeyModal() {
		pm := *m.permChat
		pm.SetSize(contentW, contentH)
		return pm.View()
	}
	docPtr := m.doctorReportPtr()
	if m.focus != FocusCanvas {
		m.overview.hideCursor = true
		m.general.sheet.HideCursor = true
		m.general.ruleList.HideCursor = true
		m.tools.setHideCursor(true)
		m.providers.list.HideCursor = true
		m.providers.sheet.HideCursor = true
		m.access.hideAllCursors = true
		m.blocked.hideAllCursors = true
		m.blocked.list.HideCursor = true
		m.presets.hideAllCursors = true
		m.presets.list.HideCursor = true
		m.presets.panel.setHideCursor(true)
		m.health.docView.SetHideCursor(true)
		m.health.prefsSheet.HideCursor = true
	}
	switch m.route {
	case RouteProfileOverview:
		return m.overview.View(contentW, contentH, m.activeProfile, docPtr)
	case RouteProfileChat:
		if m.permChat == nil {
			return m.theme.Muted.Render("Ask Agent is unavailable in read-only mode.")
		}
		pm := *m.permChat
		pm.SetSize(contentW, contentH)
		return pm.View()
	case RouteProfileGeneral:
		return m.general.View(contentW, contentH, m.activeProfile)
	case RouteProfileTools:
		return m.tools.View(contentW, contentH, m.activeProfile)
	case RouteProfileProviders:
		return m.providers.View(contentW, contentH, m.activeProfile)
	case RouteProfileAccess:
		return m.access.View(contentW, contentH, m.activeProfile)
	case RouteSharedBlocked:
		return m.blocked.View(contentW, contentH)
	case RouteSharedPresets:
		return m.presets.View(contentW, contentH)
	case RouteSystemHealth:
		return m.health.View(contentW, contentH, m.activeProfile)
	case RouteSystemUsage:
		return m.usage.View(contentW, contentH, m.activeProfile)
	default:
		return m.overview.View(contentW, contentH, m.activeProfile, docPtr)
	}
}

func profileColorStyle(name string) lipgloss.Style {
	colors := []string{"3", "4", "2", "5", "6"} // ANSI yellow, blue, green, magenta, cyan
	sum := 0
	for i := 0; i < len(name); i++ {
		sum += int(name[i])
	}
	c := lipgloss.Color(colors[sum%len(colors)])
	return lipgloss.NewStyle().Bold(true).Foreground(c)
}

func dirtyCountForProfile(stage *configStage, cfg *config.Config, profName string) int {
	if stage == nil || !stage.Dirty() || profName == "" {
		return 0
	}
	base := stage.Baseline()
	draft := stage.Draft()
	count := 0
	entityPrefix := "profiles." + profName
	for _, d := range stage.Diff() {
		if d.Entity == entityPrefix {
			count++
		}
	}
	if cfg != nil {
		if ctx, ok := cfg.Contexts[profName]; ok {
			seenStoreKey := map[SecretKey]bool{}
			for _, gw := range ctx.Gateways {
				if gw.Store != "" && gw.Key != "" {
					sk := SecretKey{Store: gw.Store, Key: gw.Key}
					if !seenStoreKey[sk] && stage.HasPendingSecret(gw.Store, gw.Key) {
						seenStoreKey[sk] = true
						count++
					}
				}
			}
		}
	}
	if count == 0 && base != nil && draft != nil {
		bCtx, bOK := base.Contexts[profName]
		dCtx, dOK := draft.Contexts[profName]
		if !bOK || !dOK || !reflect.DeepEqual(bCtx, dCtx) {
			count = 1
		}
	}
	return count
}

func batchCmds(cmds ...tea.Cmd) tea.Cmd {
	var nonNil []tea.Cmd
	for _, c := range cmds {
		if c != nil {
			nonNil = append(nonNil, c)
		}
	}
	if len(nonNil) == 0 {
		return nil
	}
	if len(nonNil) == 1 {
		return nonNil[0]
	}
	return tea.Batch(nonNil...)
}

func clampLines(s string, width, height int) string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > height {
		raw = raw[:height]
	}
	for i := range raw {
		if lipgloss.Width(raw[i]) > width {
			raw[i] = tui.Truncate(raw[i], width)
		}
	}
	for len(raw) < height {
		raw = append(raw, "")
	}
	return strings.Join(raw, "\n")
}

func nonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}
