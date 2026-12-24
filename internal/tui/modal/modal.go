package modal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/permchat"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	zone "github.com/lrstanley/bubblezone/v2"
)

// Outcome describes why the mid-session modal exited.
type Outcome int

const (
	// OutcomeClose closes the modal and restores the shadow VT screen.
	OutcomeClose Outcome = iota
	// OutcomeForwardHotkey closes the modal, restores VT, and forwards ForwardBytes to the child PTY.
	OutcomeForwardHotkey
	// OutcomeRestart confirms a validated hot restart with optional ChangeSet and persistent actions.
	OutcomeRestart
	// OutcomeOpenDashboard hands off temporarily to the standalone dashboard.
	OutcomeOpenDashboard
	// OutcomeRelaunchTarget exits the current host to re-anchor and resume a
	// conversation in another directory within the same profile.
	OutcomeRelaunchTarget
)

// Request configures and snapshots the state needed to run the mid-session modal.
type Request struct {
	PlainBackdrop      string
	Cols               int
	Rows               int
	Hotkey             byte
	InitialTab         string
	InitialSection     string
	SessionState       session.State
	Staged             *session.ChangeSet
	Input              io.Reader
	// InputBridge optionally supplies an existing PipeInputBridge shared with an
	// outer caller (such as HotkeyConfig -> modal fallback) so no input bytes are
	// dropped across BubbleTea program handoffs.
	InputBridge        *tui.PipeInputBridge
	Output             io.Writer
	ResizeCh           <-chan [2]int
	// CurrentSize optionally returns the latest terminal dimensions so re-entering
	// the modal after OpenDashboard reflects resizes consumed while dashboard ran.
	CurrentSize        func() (cols, rows int)
	CapabilityRegistry map[string]capability.Capability
	Deps               Deps
	// ValidateApply optionally overrides default restart pre-flight validation
	// (which calls ChangeSet.Validate + Deps.ValidateRestart).
	ValidateApply func(ctx context.Context, draft *DraftState) error
	// ValidateTimeout sets the non-interactive validation budget before abort
	// (defaults to 15s; paused automatically during YubiKey PIN/touch waits).
	ValidateTimeout time.Duration
	// ConfigUpdated marks that on-disk configuration changed while Settings was open.
	ConfigUpdated bool
	// ConfigChanged is queried after OpenDashboard completes to update the
	// "Config updated — restart session to apply" banner in the Quick Menu.
	ConfigChanged func() bool
	// ObservedEPERMs carries generation-wide permission denials recorded by sessionhost.
	ObservedEPERMs []ObservedEPERM
}

// Result carries the modal's exit outcome and any confirmed mutations.
type Result struct {
	Outcome         Outcome
	TargetRoute     string
	ChangeSet       *session.ChangeSet
	RelaunchTarget  *RelaunchTarget
	ForwardBytes       []byte
	DirectoryGrants    []DirectoryGrantIntent
	TrustApprovals     []TrustApproval
	StagedCapabilities map[string]session.NewCapabilitySpec
}

type sessionsInitHistoryMsg struct{}

type applySessionState struct {
	mu       sync.Mutex
	sess     *yubikey.Session
	deadline *pausableDeadline
}

func (a *applySessionState) set(sess *yubikey.Session, dl *pausableDeadline) {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.sess = sess
	a.deadline = dl
	a.mu.Unlock()
}

func (a *applySessionState) session() *yubikey.Session {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sess
}

func (a *applySessionState) deadlinePtr() *pausableDeadline {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deadline
}

func (a *applySessionState) clear() {
	if a == nil {
		return
	}
	a.mu.Lock()
	a.sess = nil
	a.deadline = nil
	a.mu.Unlock()
}

// Semantic modal tab identifiers (order-independent across all dispatch logic).
const (
	tabIDAsk         = "ask"
	tabIDSwitch      = "switch"
	tabIDPermissions = "permissions"
	tabIDRuntime     = "runtime"
	tabIDUsage       = "usage"
	tabIDStatus      = "status"
)

func normalizeInitialTabID(id string) string {
	switch strings.ToLower(strings.TrimSpace(id)) {
	case "sessions", "session", "history":
		return tabIDSwitch
	default:
		return strings.ToLower(strings.TrimSpace(id))
	}
}

// Model is the top-level BubbleTea model for aide's mid-session centered modal.
type Model struct {
	req      Request
	theme    tui.Theme
	draft    *DraftState
	registry map[string]capability.Capability
	eperm    EPERMScanResult

	tabBar   tui.TabBar
	perm     PermissionsModel
	rt       RuntimeModel
	usage    UsageModel
	sessions SessionsModel
	status   StatusModel
	ask      AskModel

	width  int
	height int

	confirming      bool
	applying        bool
	applyState      *applySessionState
	ykModal         yubikey.Modal
	ykVisible       bool
	configUpdated   bool
	confirmErr      string
	infoMsg         string
	pendingRelaunch *RelaunchTarget
	diffView        tui.DiffView
	resumePrev      ResumePreview
	result          Result
	zonePrefix      string
}

var modalZoneSeq uint64

// NewModel builds the top-level modal BubbleTea model from req.
func NewModel(req Request) Model {
	tui.EnsureZoneManager()
	w, h := req.Cols, req.Rows
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}

	theme := buildModalTheme()
	draft := NewDraftState(req.SessionState, req.Deps.Inspect, req.Staged, req.Deps.HomeDir)
	if req.Deps.RuntimeDir != "" {
		draft.RuntimeDir = req.Deps.RuntimeDir
	}

	reg := capability.Builtins()
	if len(req.CapabilityRegistry) > 0 {
		reg = make(map[string]capability.Capability, len(req.CapabilityRegistry))
		maps.Copy(reg, req.CapabilityRegistry)
	}
	draft.CapabilityRegistry = reg

	activeCaps := make(map[string]bool)
	for name := range reg {
		if draft.IsCapabilityActiveBaseline(name) {
			activeCaps[name] = true
		}
	}
	if draft.Inspect != nil {
		for _, c := range draft.Inspect.Effective.ActiveCaps {
			activeCaps[c.Name] = true
		}
	}

	eperm := ScanEPERMWithVars(req.PlainBackdrop, DefaultEPERMScanLines, reg, activeCaps, draft.NeverAllow, session.PathVars{
		Home:        draft.HomeDir,
		ProjectRoot: draft.ProjectRoot,
		RuntimeDir:  draft.RuntimeDir,
	})
	eperm = MergeObservedEPERMs(eperm, req.ObservedEPERMs, reg, activeCaps, draft.NeverAllow, session.PathVars{
		Home:        draft.HomeDir,
		ProjectRoot: draft.ProjectRoot,
		RuntimeDir:  draft.RuntimeDir,
	})

	rtDeps := req.Deps.Runtime
	usageDeps := req.Deps.Usage
	if usageDeps.StateDir == "" {
		usageDeps.StateDir = req.Deps.StateDir
	}
	if usageDeps.ConfigDir == "" {
		usageDeps.ConfigDir = req.Deps.ConfigDir
	}
	sessDeps := req.Deps.Sessions
	if sessDeps.Draft == nil {
		sessDeps.Draft = draft
	}
	if sessDeps.SelfPID == 0 {
		sessDeps.SelfPID = req.Deps.HostPID
	}
	if sessDeps.StateDir == "" {
		sessDeps.StateDir = req.Deps.StateDir
	}

	tabs := []tui.TabItem{
		{ID: tabIDAsk, Label: "Ask", Shortcut: "1"},
		{ID: tabIDSwitch, Label: "Switch", Shortcut: "2"},
		{ID: tabIDPermissions, Label: "Tools", Shortcut: "3"},
		{ID: tabIDRuntime, Label: "Provider", Shortcut: "4"},
		{ID: tabIDUsage, Label: "Usage", Shortcut: "5"},
		{ID: tabIDStatus, Label: "Health", Shortcut: "6"},
	}

	dv := tui.NewDiffView(theme, nil)
	dv.Wrap = true
	m := Model{
		req:           req,
		theme:         theme,
		draft:         draft,
		registry:      reg,
		eperm:         eperm,
		tabBar:        tui.NewTabBar(theme, tabs),
		perm:          NewPermissionsModel(draft, reg, theme),
		rt:            NewRuntimeModel(draft, rtDeps, theme),
		usage:         NewUsageModel(draft, usageDeps, theme),
		sessions:      NewSessionsModel(sessDeps, theme),
		status:        NewStatusModel(draft, req.Deps, reg, len(eperm.Suggestions), theme),
		ask:           NewAskModel(draft, req.Deps.AgentQuery, theme),
		width:         w,
		height:        h,
		applyState:    &applySessionState{},
		ykModal:       yubikey.NewModal(theme, "Unlocking Secrets", yubikey.DefaultTouchWaitMsg),
		configUpdated: req.ConfigUpdated,
		diffView:      dv,
		result:        Result{Outcome: OutcomeClose},
		zonePrefix:    fmt.Sprintf("modal-%d-", atomic.AddUint64(&modalZoneSeq, 1)),
	}
	if req.Deps.CreateCustomCapability != nil {
		m.perm.SetCreateCapFunc(req.Deps.CreateCustomCapability)
	}
	if req.InitialTab != "" {
		m.tabBar.SelectByID(normalizeInitialTabID(req.InitialTab))
	}
	_ = m.usage.SetActive(m.activeTabID() == tabIDUsage)
	if m.activeTabID() == tabIDAsk {
		_ = m.ask.EnsureOpen()
		if strings.EqualFold(strings.TrimSpace(req.InitialSection), "prompt") {
			m.ask.FocusPromptLazy()
		}
	}
	if m.activeTabID() == tabIDSwitch {
		m.sessions.setSectionViewOnly(req.InitialSection)
	}
	if req.InitialSection != "" {
		switch m.activeTabID() {
		case tabIDRuntime:
			m.rt.SelectSection(req.InitialSection)
		case tabIDSwitch:
			// History/Switch view is initialized via sessionsInitHistoryMsg in Init().
		case tabIDStatus:
			m.status.SelectSection(req.InitialSection)
		case tabIDPermissions:
			m.perm.SelectSection(req.InitialSection)
		default:
			m.perm.SelectSection(req.InitialSection)
		}
	}
	m.syncSubSizes()
	return m
}

func buildModalTheme() tui.Theme {
	return tui.DefaultTheme()
}

// Init kicks off asynchronous data loading across active tabs. Usage loads
// lazily only when opened directly (e.g. InitialTab: "usage" / Ctrl+B d), and
// Ask starts unfocused with zero eager helper WarmCmd().
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.perm.Init(),
		m.rt.Init(),
		m.sessions.Init(),
	}
	if m.activeTabID() == tabIDUsage {
		cmds = append(cmds, m.usage.Init())
	}
	if m.activeTabID() == tabIDSwitch {
		sec := strings.ToLower(strings.TrimSpace(m.req.InitialSection))
		if sec == "" || sec == "history" || sec == "switch" {
			cmds = append(cmds, func() tea.Msg { return sessionsInitHistoryMsg{} })
		}
	}
	return tea.Batch(cmds...)
}

// ActiveTabID returns the semantic identifier of the currently active tab.
func (m Model) ActiveTabID() string {
	return m.activeTabID()
}

func (m Model) activeTabID() string {
	if it, ok := m.tabBar.ActiveItem(); ok {
		return it.ID
	}
	return ""
}

// Draft returns the shared DraftState managed by the modal.
func (m Model) Draft() *DraftState {
	return m.draft
}

// EPERMResult returns the EPERM scan result captured when the modal opened.
func (m Model) EPERMResult() EPERMScanResult {
	return m.eperm
}

// Result returns the exit outcome and staged mutations.
func (m Model) Result() Result {
	return m.result
}

// ActiveTabIndex returns the zero-based active tab index (0..4).
func (m Model) ActiveTabIndex() int {
	return m.tabBar.ActiveIndex()
}

// Confirming reports whether the confirmation gate screen is currently active.
func (m Model) Confirming() bool {
	return m.confirming
}

// ConfigUpdated reports whether on-disk configuration changed while Settings was open.
func (m Model) ConfigUpdated() bool {
	return m.configUpdated
}

// SetConfigUpdated updates whether on-disk configuration changed while Settings was open.
func (m *Model) SetConfigUpdated(updated bool) {
	m.configUpdated = updated
}

// ApplyZoneID returns the bubblezone ID used for the clickable footer apply badge.
func (m Model) ApplyZoneID() string {
	return m.zonePrefix + "modal-apply"
}

// SettingsZoneID returns the bubblezone ID used for the HeadingBar Full Settings badge.
func (m Model) SettingsZoneID() string {
	return m.zonePrefix + "modal-settings"
}

// NavZoneID returns the bubblezone ID for top navigation item idx (0..4).
func (m Model) NavZoneID(idx int) string {
	return m.zonePrefix + "nav-" + strconv.Itoa(idx)
}

// EPERMTabZoneID returns the bubblezone ID for the EPERM banner [Tab] action badge.
func (m Model) EPERMTabZoneID() string {
	return m.zonePrefix + "eperm-tab"
}

// EPERMPathZoneID returns the bubblezone ID for the EPERM banner [P] action badge.
func (m Model) EPERMPathZoneID() string {
	return m.zonePrefix + "eperm-path"
}

// EPERMCapZoneID returns the bubblezone ID for the EPERM banner [C] action badge.
func (m Model) EPERMCapZoneID() string {
	return m.zonePrefix + "eperm-cap"
}

// ScopeZoneID returns the bubblezone ID for the clickable scope selector in the active view.
func (m Model) ScopeZoneID() string {
	if m.confirming {
		return m.zonePrefix + "scope-sel"
	}
	switch m.activeTabID() {
	case tabIDRuntime:
		return m.rt.ScopeZoneID()
	case tabIDStatus:
		return m.status.ScopeZoneID()
	default:
		return m.perm.ScopeZoneID()
	}
}

// ReloadFromDashboard refreshes the modal's capability registry and inspect
// availability after returning from the embedded standalone dashboard.
func (m *Model) ReloadFromDashboard(reg map[string]capability.Capability, insp *sessionctl.InspectResponse) {
	if len(reg) > 0 {
		if m.registry == nil {
			m.registry = make(map[string]capability.Capability, len(reg))
		} else {
			clear(m.registry)
		}
		maps.Copy(m.registry, reg)
		m.perm.SetRegistry(m.registry)
		m.status.SetRegistry(m.registry)
		if m.draft != nil {
			m.draft.CapabilityRegistry = m.registry
		}
	}
	if insp != nil && m.draft != nil {
		cp := cloneInspectResponse(*insp)
		if m.draft.Inspect == nil {
			m.draft.Inspect = &cp
		} else {
			if cp.Available.Capabilities != nil {
				m.draft.Inspect.Available.Capabilities = cp.Available.Capabilities
			}
			if cp.Available.Gateways != nil {
				m.draft.Inspect.Available.Gateways = cp.Available.Gateways
			}
			if len(cp.Available.Harnesses) > 0 {
				m.draft.Inspect.Available.Harnesses = cp.Available.Harnesses
			}
			if len(cp.Available.Guards) > 0 {
				m.draft.Inspect.Available.Guards = cp.Available.Guards
			}
			if len(cp.Available.NetworkModes) > 0 {
				m.draft.Inspect.Available.NetworkModes = cp.Available.NetworkModes
			}
			syncEffectiveFromReload(&m.draft.Inspect.Effective, cp.Effective)
		}
		if cp.Effective.ShowInfo != "" {
			m.status.SetShowInfoMode(config.ShowInfoMode(cp.Effective.ShowInfo))
		}
	}
	m.rt.ReloadTrustReviews()
	m.status.SetTrustReviews(m.rt.trustReviews)
	m.perm.Refresh()
	m.rt.Refresh()
	m.status.Refresh()
	if m.activeTabID() == tabIDAsk {
		_ = m.ask.EnsureOpen()
	}
}

func syncEffectiveFromReload(dst *sessionctl.InspectPolicy, src sessionctl.InspectPolicy) {
	if dst == nil {
		return
	}
	if src.ShowInfo != "" {
		dst.ShowInfo = src.ShowInfo
	}
	hasPosture := src.Harness != "" || src.Profile != "" || src.NetworkMode != "" ||
		src.ConfigDrift || src.IsolationTier != nil || len(src.ActiveGuards) > 0 ||
		len(src.TrustFiles) > 0 || src.ProvisionDrift != "" || src.ProvisionDriftMsg != ""
	if !hasPosture {
		return
	}
	dst.MatchReason = src.MatchReason
	dst.HarnessConfigDir = src.HarnessConfigDir
	dst.SandboxDisabled = src.SandboxDisabled
	dst.IsolationTier = src.IsolationTier
	dst.ActiveGuards = src.ActiveGuards
	dst.SkippedGuards = src.SkippedGuards
	dst.GuardOverrides = src.GuardOverrides
	dst.Unguarded = src.Unguarded
	dst.AvailableGuards = src.AvailableGuards
	dst.InheritedGrants = src.InheritedGrants
	dst.BlockedEnvVars = src.BlockedEnvVars
	dst.CredWarnings = src.CredWarnings
	dst.EnvNames = src.EnvNames
	dst.SecretRefNames = src.SecretRefNames
	dst.TrustFiles = src.TrustFiles
	dst.ProvisionDrift = src.ProvisionDrift
	dst.ProvisionDriftMsg = src.ProvisionDriftMsg
	dst.ConfigDrift = src.ConfigDrift
	dst.NeverAllow = src.NeverAllow
	dst.SuggestedCaps = src.SuggestedCaps
	if src.Generation > 0 {
		dst.Generation = src.Generation
	}
	if !src.StartTime.IsZero() {
		dst.StartTime = src.StartTime
	}
}

func (m Model) activeTabIsCapturing() bool {
	switch m.activeTabID() {
	case tabIDAsk:
		return m.ask.IsCapturingInput()
	case tabIDSwitch:
		return m.sessions.IsCapturingInput()
	case tabIDPermissions:
		return m.perm.IsCapturingInput()
	case tabIDRuntime:
		return m.rt.IsCapturingInput()
	case tabIDUsage:
		return m.usage.IsCapturingInput()
	case tabIDStatus:
		return m.status.IsCapturingInput()
	default:
		return false
	}
}

// Update processes keyboard, resize, and async tab/validation messages.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if usageview.IsUsageMsg(msg) {
		var cmd tea.Cmd
		m.usage, cmd = m.usage.Update(msg)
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
		m.syncSubSizes()
		return m, nil

	case yubikey.PromptMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m.routeUnmatchedYubiKeyMsg(msg)
		}
		m.ykVisible = true
		_, _, innerW, innerH := m.boxGeometry()
		m.ykModal.SetSize(innerW, max(innerH/2, 6))
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m.routeUnmatchedYubiKeyMsg(msg)
		}
		m.ykVisible = true
		_, _, innerW, innerH := m.boxGeometry()
		m.ykModal.SetSize(innerW, max(innerH/2, 6))
		m.ykModal.HandleEvent(msg.Event)
		return m, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m.routeUnmatchedYubiKeyMsg(msg)
		}
		timedOut := false
		if dl := m.applyState.deadlinePtr(); dl != nil {
			timedOut = dl.TimedOut()
			dl.Stop()
		}
		m.applyState.clear()
		m.applying = false
		m.ykVisible = false
		m.ykModal.Reset()
		m.syncSubSizes()

		err := msg.Err
		if timedOut && (err == nil || errors.Is(err, yubikey.ErrCancelled) || errors.Is(err, context.Canceled)) {
			err = fmt.Errorf("validation timed out: %w", context.DeadlineExceeded)
		}
		return m.finishApplyValidation(err)

	case trustLoadedMsg:
		var cmd tea.Cmd
		m.rt, cmd = m.rt.Update(msg)
		m.status.SetTrustReviews(m.rt.trustReviews)
		return m, cmd

	case secretStoresLoadedMsg:
		var cmd tea.Cmd
		m.rt, cmd = m.rt.Update(msg)
		return m, cmd

	case openDashboardRouteMsg:
		return m.triggerOpenSettingsWithRoute(msg.route)

	case statusDraftChangedMsg:
		m.perm.Refresh()
		m.rt.Refresh()
		m.status.Refresh()
		if msg.info != "" {
			m.infoMsg = msg.info
		}
		return m, nil

	case statusShowInfoMsg, statusDiagnoseDoneMsg, switchStatusSectionMsg:
		var cmd tea.Cmd
		m.status, cmd = m.status.Update(msg)
		return m, cmd

	case diagnoseDoneMsg:
		var cmd tea.Cmd
		m.usage, cmd = m.usage.Update(msg)
		return m, cmd

	case sessionsLoadedMsg:
		var cmd tea.Cmd
		m.sessions, cmd = m.sessions.Update(msg)
		return m, cmd

	case tea.MouseMsg:
		if m.activeChildHasYubiKeyModal() {
			return m, nil
		}
		if m.confirming {
			if m.applying && m.ykVisible {
				var cmd tea.Cmd
				m.ykModal, cmd = m.ykModal.Update(msg, m.applyState.session())
				return m, cmd
			}
			if mc, ok := msg.(tea.MouseClickMsg); ok && !m.applying && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "scope-sel").InBounds(mc) {
					m.cycleConfirmScope()
					return m, nil
				}
			}
			return m, nil
		}
		if !m.activeTabIsCapturing() {
			if mc, ok := msg.(tea.MouseClickMsg); ok && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if m.canApply() && zone.Get(m.ApplyZoneID()).InBounds(mc) {
					m.enterConfirmation()
					return m, nil
				}
				if zone.Get(m.SettingsZoneID()).InBounds(mc) {
					return m.triggerOpenSettings()
				}
				if m.hasActionableEPERM() {
					if zone.Get(m.EPERMTabZoneID()).InBounds(mc) {
						m.quickStageEPERMTab()
						return m, nil
					}
					if m.eperm.Primary.Kind == EPERMKindCapability && zone.Get(m.EPERMPathZoneID()).InBounds(mc) {
						m.quickStageEPERMPath()
						return m, nil
					}
					if zone.Get(m.EPERMCapZoneID()).InBounds(mc) {
						return m, m.startCreateCapFromEPERM()
					}
				}
				if idx, clicked := m.handleNavMouse(mc); clicked {
					return m, m.selectTab(idx)
				}
			}
		}
		return m.forwardToActiveTab(msg)

	case tea.PasteMsg:
		if m.activeChildHasYubiKeyModal() {
			var cmd tea.Cmd
			if m.sessions.HasActiveYubiKeyModal() {
				m.sessions, cmd = m.sessions.Update(msg)
			} else {
				m.ask, cmd = m.ask.Update(msg)
			}
			return m, cmd
		}
		if m.confirming {
			if m.applying && m.ykVisible {
				var cmd tea.Cmd
				m.ykModal, cmd = m.ykModal.Update(msg, m.applyState.session())
				return m, cmd
			}
			return m, nil
		}
		if !m.activeTabIsCapturing() {
			return m, nil
		}
		return m.forwardToActiveTab(msg)

	case sessionsInitHistoryMsg:
		return m, m.sessions.SelectSection("history")

	case openAskTabMsg:
		cmd := m.selectTabByID(tabIDAsk)
		m.ask.FocusPromptLazy()
		return m, cmd

	case askTabCloseMsg:
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case permChatConfirmedMsg:
		m.perm.Refresh()
		m.rt.Refresh()
		m.status.Refresh()
		if m.canApply() {
			m.enterConfirmation()
		}
		return m, nil

	case convsearch.JumpDoneMsg:
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case convsearch.SelectMsg:
		return m.handleConvSearchSelect(msg)

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	if convsearch.IsAsyncMsg(msg) {
		wasActive := m.sessions.HasActiveYubiKeyModal()
		var cmd tea.Cmd
		m.sessions, cmd = m.sessions.Update(msg)
		if !wasActive && m.sessions.HasActiveYubiKeyModal() {
			m.tabBar.SelectByID(tabIDSwitch)
			m.sessions.section = sessionsSecHistory
		}
		return m, cmd
	}
	if permchat.IsAsyncMsg(msg) {
		wasActive := m.ask.chat != nil && m.ask.chat.HasActiveYubiKeyModal()
		var cmd tea.Cmd
		m.ask, cmd = m.ask.Update(msg)
		if !wasActive && m.ask.chat != nil && m.ask.chat.HasActiveYubiKeyModal() {
			m.tabBar.SelectByID(tabIDAsk)
		}
		return m, cmd
	}

	if m.confirming && m.applying && m.ykVisible {
		var cmd tea.Cmd
		m.ykModal, cmd = m.ykModal.Update(msg, m.applyState.session())
		return m, cmd
	}
	// Forward remaining async messages (such as textinput blink) to the active tab.
	return m.forwardToActiveTab(msg)
}

func (m Model) activeChildHasYubiKeyModal() bool {
	return m.sessions.HasActiveYubiKeyModal() || (m.ask.chat != nil && m.ask.chat.HasActiveYubiKeyModal())
}

func (m Model) routeUnmatchedYubiKeyMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	if m.sessions.convSearch != nil {
		wasActive := m.sessions.HasActiveYubiKeyModal()
		var cmd tea.Cmd
		m.sessions, cmd = m.sessions.Update(msg)
		if !wasActive && m.sessions.HasActiveYubiKeyModal() {
			m.tabBar.SelectByID(tabIDSwitch)
			m.sessions.section = sessionsSecHistory
		}
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	if m.ask.chat != nil {
		wasActive := m.ask.chat.HasActiveYubiKeyModal()
		var cmd tea.Cmd
		m.ask, cmd = m.ask.Update(msg)
		if !wasActive && m.ask.chat != nil && m.ask.chat.HasActiveYubiKeyModal() {
			m.tabBar.SelectByID(tabIDAsk)
		}
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	switch len(cmds) {
	case 0:
		return m, nil
	case 1:
		return m, cmds[0]
	default:
		return m, tea.Batch(cmds...)
	}
}

func (m Model) handleKey(km tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if m.activeChildHasYubiKeyModal() {
		if km.String() == "ctrl+c" {
			m.cancelActiveQueries()
			m.result = Result{Outcome: OutcomeClose}
			return m, tea.Quit
		}
		var cmd tea.Cmd
		if m.sessions.HasActiveYubiKeyModal() {
			m.sessions, cmd = m.sessions.Update(km)
		} else {
			m.ask, cmd = m.ask.Update(km)
		}
		return m, cmd
	}

	// Never treat Esc (0x1b) as a forwarded hotkey when tui_key is "ctrl+[".
	if m.req.Hotkey != 0 && m.req.Hotkey != 0x1b && tui.MatchesControlByte(km, m.req.Hotkey) {
		m.cancelApplyAndDrain()
		m.result = Result{
			Outcome:      OutcomeForwardHotkey,
			ForwardBytes: []byte{m.req.Hotkey},
		}
		return m, tea.Quit
	}

	if m.confirming {
		return m.handleConfirmKey(km)
	}

	if m.activeTabIsCapturing() {
		if m.activeTabID() == tabIDAsk && km.String() == "ctrl+c" {
			m.cancelActiveQueries()
			m.result = Result{Outcome: OutcomeClose}
			return m, tea.Quit
		}
		return m.forwardToActiveTab(km)
	}

	switch km.String() {
	case "esc":
		if m.clearActiveTabFilter() {
			return m, nil
		}
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case "ctrl+c":
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case "O":
		return m.triggerOpenSettings()

	case "tab":
		if m.quickStageEPERMTab() {
			return m, nil
		}
		return m, m.nextTab()

	case "shift+tab":
		return m, m.prevTab()

	case "left", "right":
		switch m.activeTabID() {
		case tabIDPermissions, tabIDRuntime, tabIDSwitch:
			return m.forwardToActiveTab(km)
		case tabIDUsage:
			if m.usage.SubMode() == UsageSubUsage {
				return m.forwardToActiveTab(km)
			}
		case tabIDStatus:
			if m.status.activeSection() == statusSecDoctor {
				return m.forwardToActiveTab(km)
			}
		}
		if km.String() == "left" {
			return m, m.prevTab()
		}
		return m, m.nextTab()

	case "ctrl+s":
		if !m.canApply() {
			m.infoMsg = "No staged changes to apply"
			return m, nil
		}
		m.enterConfirmation()
		return m, nil

	case "enter":
		if m.activeTabCanConsumeEnter() {
			m.infoMsg = ""
			return m.forwardToActiveTab(km)
		}
		if id := m.activeTabID(); id == tabIDPermissions || id == tabIDRuntime {
			if m.draft == nil || !m.draft.HasPendingChanges() {
				m.infoMsg = ""
				return m.forwardToActiveTab(km)
			}
			m.enterConfirmation()
			return m, nil
		}
		if !m.canApply() {
			m.infoMsg = "No staged changes to apply"
			return m, nil
		}
		m.enterConfirmation()
		return m, nil

	case "P":
		if m.eperm.Primary != nil && m.eperm.Primary.BlockedBy == "" && m.eperm.Primary.Kind == EPERMKindCapability {
			if m.quickStageEPERMPath() {
				return m, nil
			}
		}
	case "C":
		if m.hasActionableEPERM() {
			return m, m.startCreateCapFromEPERM()
		}
	case "A":
		if !m.canApply() {
			m.infoMsg = "No staged changes to apply"
			return m, nil
		}
		m.enterConfirmation()
		return m, nil
	case "h", "l":
		id := m.activeTabID()
		if (id == tabIDUsage && m.usage.SubMode() != UsageSubUsage) || (id == tabIDStatus && m.status.activeSection() == statusSecDiag) {
			if km.String() == "h" {
				return m, m.prevTab()
			}
			return m, m.nextTab()
		}
	case "q":
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit
	case "1":
		return m, m.selectTab(0)
	case "2":
		return m, m.selectTab(1)
	case "3":
		return m, m.selectTab(2)
	case "4":
		return m, m.selectTab(3)
	case "5":
		return m, m.selectTab(4)
	case "6":
		return m, m.selectTab(5)
	case "H":
		m.infoMsg = ""
		m.rt.SelectSection("harnesses")
		return m, m.selectTabByID(tabIDRuntime)
	case "?":
		if m.activeTabID() == tabIDSwitch || m.activeTabID() == tabIDAsk {
			return m.forwardToActiveTab(km)
		}
		cmd := m.selectTabByID(tabIDAsk)
		m.ask.FocusPromptLazy()
		return m, cmd
	}

	m.infoMsg = ""
	return m.forwardToActiveTab(km)
}

func (m Model) handleConfirmKey(km tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if km.String() == "ctrl+c" {
		m.cancelApplyAndDrain()
		m.applying = false
		m.ykVisible = false
		m.ykModal.Reset()
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit
	}
	if m.applying {
		if m.ykVisible {
			var cmd tea.Cmd
			m.ykModal, cmd = m.ykModal.Update(km, m.applyState.session())
			return m, cmd
		}
		if km.String() == "esc" {
			if sess := m.applyState.session(); sess != nil {
				sess.Cancel()
			}
		}
		return m, nil
	}
	switch km.String() {
	case "esc":
		m.confirming = false
		m.confirmErr = ""
		m.pendingRelaunch = nil
		if m.draft != nil {
			if m.draft.PendingResume != nil {
				m.draft.CancelPendingResume()
			} else if m.draft.ChangeSet.ResumeTarget != nil {
				m.draft.SetResumeTarget(nil)
			}
		}
		return m, nil
	case "enter":
		return m.confirmPendingOrApply()
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(km)
		return m, cmd
	case "n", "N":
		m.confirming = false
		m.confirmErr = ""
		m.pendingRelaunch = nil
		if m.draft != nil {
			if m.draft.PendingResume != nil {
				m.draft.CancelPendingResume()
			} else if m.draft.ChangeSet.ResumeTarget != nil {
				m.draft.SetResumeTarget(nil)
			}
		}
		return m, nil
	case "y", "Y":
		return m.confirmPendingOrApply()
	case "s":
		if m.pendingRelaunch != nil || (m.draft != nil && m.draft.PendingResume != nil) {
			m.infoMsg = "Conversation switch is always session-scoped"
			return m, nil
		}
		m.cycleConfirmScope()
		return m, nil
	case "j":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		return m, cmd
	case "k":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		return m, cmd
	}
	return m, nil
}

func (m *Model) cycleConfirmScope() {
	if m.draft == nil {
		return
	}
	if m.draft.ChangeSet.ResumeTarget != nil {
		m.infoMsg = "Conversation resume is always session-scoped"
		return
	}
	next, info, skipped := cycleDraftScope(m.draft)
	m.confirmErr = ""
	if skipped {
		m.infoMsg = info
	} else {
		m.infoMsg = "Apply scope set to " + confirmScopeLabel(next)
	}
	m.perm.Refresh()
	m.rt.Refresh()
	m.status.Refresh()
	m.diffView.SetLines(m.buildConfirmDiff())
	m.syncConfirmDiffSize()
}

func (m Model) confirmPendingOrApply() (tea.Model, tea.Cmd) {
	if m.pendingRelaunch != nil {
		rel := m.pendingRelaunch
		m.pendingRelaunch = nil
		if m.draft != nil {
			m.draft.Discard()
		}
		m.cancelActiveQueries()
		m.result = Result{
			Outcome:        OutcomeRelaunchTarget,
			RelaunchTarget: rel,
		}
		return m, tea.Quit
	}
	if m.draft != nil && m.draft.PendingResume != nil {
		m.draft.ConfirmPendingResume()
	}
	return m.startApplyValidation()
}

func (m Model) handleConvSearchSelect(msg convsearch.SelectMsg) (tea.Model, tea.Cmd) {
	action := msg.Action
	if action.Kind == convsearch.LaunchSettings {
		return m.triggerOpenSettings()
	}
	// Backwards compatibility for callers that populate Entry without Action.
	if action.TargetHarness == "" && msg.Entry.Harness != "" {
		action.Kind = convsearch.LaunchResume
		action.TargetHarness = msg.Entry.Harness
		action.SourceHarness = msg.Entry.Harness
		action.SessionID = msg.Entry.SessionID
		action.Workspace = msg.Entry.Workspace
	}
	if action.Kind == convsearch.LaunchNew && action.TargetHarness == "" && m.draft != nil {
		action.TargetHarness = m.draft.EffectiveHarness()
	}
	sameDir := msg.SameDir
	if action.Kind == convsearch.LaunchNew {
		sameDir = true
	}

	if sameDir {
		if m.draft != nil {
			var rt session.ResumeTarget
			switch action.Kind {
			case convsearch.LaunchNew:
				rt = session.ResumeTarget{
					Mode:    session.ResumeModeFresh,
					Harness: action.TargetHarness,
				}
			case convsearch.LaunchHandoff:
				rt = session.ResumeTarget{
					Mode:             session.ResumeModeCrossHarnessHandoff,
					Harness:          action.TargetHarness,
					HarnessSessionID: action.SessionID,
					SourceHarness:    action.SourceHarness,
				}
			default:
				rt = session.ResumeTarget{
					Mode:             session.ResumeModeNative,
					Harness:          action.TargetHarness,
					HarnessSessionID: action.SessionID,
				}
			}
			m.draft.SetResumeTarget(&rt)
			m.pendingRelaunch = nil
			m.enterConfirmation()
		}
		return m, nil
	}

	// Cross-directory switch: validate target workspace BEFORE cancelling the active session.
	targetWS := strings.TrimSpace(action.Workspace)
	if targetWS == "" {
		targetWS = strings.TrimSpace(msg.Entry.Workspace)
	}
	info, statErr := os.Stat(targetWS)
	if statErr != nil || !info.IsDir() {
		errText := fmt.Sprintf("Cannot switch: workspace folder unavailable (%s)", targetWS)
		if statErr != nil {
			errText = fmt.Sprintf("Cannot switch: %v", statErr)
		}
		m.infoMsg = errText
		m.sessions.SetError(errText)
		return m, nil
	}
	if m.req.Deps.Sessions.ValidateWorkspace != nil {
		canonWS, verr := m.req.Deps.Sessions.ValidateWorkspace(targetWS)
		if verr != nil {
			errText := fmt.Sprintf("Cannot switch: %v", verr)
			m.infoMsg = errText
			m.sessions.SetError(errText)
			return m, nil
		}
		if canonWS != "" {
			targetWS = canonWS
		}
	}

	profile := ""
	if m.draft != nil {
		profile = m.draft.Baseline.Profile
	}
	rel := &RelaunchTarget{
		Profile:   profile,
		Harness:   action.TargetHarness,
		TargetCWD: targetWS,
	}
	switch action.Kind {
	case convsearch.LaunchNew:
		rel.FreshSession = true
	case convsearch.LaunchHandoff:
		rel.HandoffSource = &HandoffSource{
			Harness:   action.SourceHarness,
			SessionID: action.SessionID,
			Workspace: targetWS,
		}
	default:
		rel.HarnessSessionID = action.SessionID
	}

	if m.draft != nil && m.draft.HasPendingChanges() {
		m.pendingRelaunch = rel
		m.draft.CancelPendingResume()
		m.enterConfirmation()
		return m, nil
	}

	m.cancelActiveQueries()
	m.result = Result{
		Outcome:        OutcomeRelaunchTarget,
		RelaunchTarget: rel,
	}
	return m, tea.Quit
}

func (m Model) canApply() bool {
	return (m.draft != nil && m.draft.HasPendingChanges()) || m.configUpdated
}

func (m Model) stagedHighAccessCaps() []string {
	if m.draft == nil || len(m.draft.ChangeSet.WithCaps) == 0 {
		return nil
	}
	var out []string
	for _, name := range m.draft.ChangeSet.WithCaps {
		def, isCustom := resolveCapForRisk(name, m.registry, m.draft.Inspect)
		if capability.IsHighAccess(def, isCustom) {
			out = append(out, name)
		}
	}
	return out
}

func (m Model) buildConfirmDiff() []tui.DiffLine {
	diff := BuildChangeDiff(m.draft)
	if m.configUpdated {
		diff = append([]tui.DiffLine{{
			Kind:    tui.DiffModified,
			Section: "config",
			Label:   "updated on disk",
			Detail:  "restart session to apply",
		}}, diff...)
	}
	return diff
}

func (m Model) startApplyValidation() (tea.Model, tea.Cmd) {
	if !m.canApply() {
		m.confirming = false
		m.infoMsg = "No staged changes to apply"
		return m, nil
	}
	m.cancelApplyAndDrain()
	m.applying = true
	m.ykVisible = false
	m.ykModal.Reset()
	m.confirmErr = ""

	draft := m.draft
	validateApply := m.req.ValidateApply
	validateRestart := m.req.Deps.ValidateRestart
	cs := draft.ChangeSetPtr()
	timeout := m.req.ValidateTimeout
	if timeout <= 0 {
		timeout = defaultValidateTimeout
	}

	dl := newPausableDeadline(context.Background(), timeout)
	sess := yubikey.Start(dl.Context(), func(sctx context.Context, ui *plugin.ClientUI) error {
		wrappedUI, resumeTouch := wrapDeadlineClientUI(ui, dl)
		defer resumeTouch()
		ctx := secrets.WithClientUI(sctx, wrappedUI)
		if validateApply != nil {
			return validateApply(ctx, draft)
		}
		if cs != nil {
			if err := cs.Validate(); err != nil {
				return err
			}
		}
		if validateRestart != nil {
			return validateRestart(ctx, cs)
		}
		return nil
	})
	if m.applyState != nil {
		m.applyState.set(sess, dl)
	}
	return m, sess.WaitCmd()
}

func (m Model) finishApplyValidation(err error) (tea.Model, tea.Cmd) {
	m.applying = false
	if err != nil {
		m.confirmErr = err.Error()
		return m, nil
	}
	approvals := make([]TrustApproval, 0, len(m.draft.TrustApprovals))
	for _, k := range slices.Sorted(maps.Keys(m.draft.TrustApprovals)) {
		approvals = append(approvals, m.draft.TrustApprovals[k])
	}
	m.result = Result{
		Outcome:            OutcomeRestart,
		ChangeSet:          m.draft.ChangeSetPtr(),
		DirectoryGrants:    slices.Clone(m.draft.DirectoryGrants),
		TrustApprovals:     approvals,
		StagedCapabilities: maps.Clone(m.draft.StagedCapabilities),
	}
	m.cancelActiveQueries()
	return m, tea.Quit
}

func (m *Model) cancelActiveQueries() {
	if m.ask.chat != nil {
		m.ask.chat.CancelAndDrainYubiKey()
	}
	m.ask.CloseSession()
	m.sessions.CancelAndDrainYubiKey()
	m.sessions.Cancel()
}

func (m *Model) cancelApplyAndDrain() {
	m.cancelActiveQueries()
	if m.applyState == nil {
		return
	}
	m.applyState.mu.Lock()
	sess := m.applyState.sess
	dl := m.applyState.deadline
	m.applyState.sess = nil
	m.applyState.deadline = nil
	m.applyState.mu.Unlock()

	if dl != nil {
		dl.Stop()
	}
	if sess != nil {
		sess.Cancel()
		sess.WaitDrain(yubikey.DefaultDrainTimeout)
	}
}

func (m Model) triggerOpenSettings() (tea.Model, tea.Cmd) {
	return m.triggerOpenSettingsWithRoute("")
}

func (m Model) triggerOpenSettingsWithRoute(route string) (tea.Model, tea.Cmd) {
	if m.req.Deps.OpenDashboard != nil {
		m.cancelActiveQueries()
		m.result = Result{Outcome: OutcomeOpenDashboard, TargetRoute: route}
		return m, tea.Quit
	}
	m.infoMsg = "Standalone dashboard unavailable in modal (run: aide config)"
	return m, nil
}

func (m *Model) enterConfirmation() {
	m.confirming = true
	m.applying = false
	m.confirmErr = ""
	m.infoMsg = ""
	m.resumePrev = BuildResumePreviewWithDefault(m.draft.Baseline, m.draft.ChangeSetPtr(), m.draft.DefaultTransferMode())
	m.diffView.Wrap = true
	m.diffView.SetLines(m.buildConfirmDiff())
	m.syncSubSizes()
}

func (m Model) hasActionableEPERM() bool {
	return m.eperm.Primary != nil &&
		m.eperm.Primary.BlockedBy == "" &&
		!m.eperm.IsAlreadyStagedWithRegistry(m.draft, m.registry)
}

func (m *Model) quickStageEPERMTab() bool {
	if !m.hasActionableEPERM() {
		return false
	}
	if ok, action := m.eperm.QuickStage(m.draft); ok {
		m.perm.Refresh()
		if m.eperm.Primary != nil && m.eperm.Primary.Kind == EPERMKindCapability && m.eperm.Primary.PrimaryCap != "" {
			m.perm.SelectCapability(m.eperm.Primary.PrimaryCap)
		}
		m.rt.Refresh()
		m.status.Refresh()
		m.infoMsg = "Quick-staged " + action + " (press Enter/A to apply)"
		return true
	}
	return false
}

func (m *Model) quickStageEPERMPath() bool {
	if m.eperm.Primary == nil || m.eperm.Primary.BlockedBy != "" {
		return false
	}
	// If the user previously pressed Tab (+cap:<PrimaryCap>) and now presses P,
	// switch from the broad capability grant to the narrower single-path grant.
	if m.draft != nil && m.eperm.Primary.Kind == EPERMKindCapability && m.eperm.Primary.PrimaryCap != "" {
		if slices.Contains(m.draft.ChangeSet.WithCaps, m.eperm.Primary.PrimaryCap) {
			_ = m.draft.ToggleCapability(m.eperm.Primary.PrimaryCap)
		}
	}
	if ok, action := m.eperm.QuickStagePath(m.draft); ok {
		m.perm.Refresh()
		m.rt.Refresh()
		m.status.Refresh()
		m.infoMsg = "Quick-staged " + action + " (press Enter/A to apply)"
		return true
	}
	return false
}

func (m *Model) startCreateCapFromEPERM() tea.Cmd {
	if m.eperm.Primary == nil {
		return nil
	}
	tabCmd := m.selectTabByID(tabIDPermissions)
	m.perm.SelectSection("caps")
	capCmd := m.perm.StartCreateCapFromEPERM(*m.eperm.Primary)
	return tea.Batch(tabCmd, capCmd)
}

func (m *Model) selectTabByID(id string) tea.Cmd {
	m.tabBar.SelectByID(id)
	m.infoMsg = ""
	return m.refreshActiveTab()
}

func (m *Model) selectTab(idx int) tea.Cmd {
	m.tabBar.Select(idx)
	m.infoMsg = ""
	return m.refreshActiveTab()
}

func (m *Model) nextTab() tea.Cmd {
	m.tabBar.Next()
	m.infoMsg = ""
	return m.refreshActiveTab()
}

func (m *Model) prevTab() tea.Cmd {
	m.tabBar.Prev()
	m.infoMsg = ""
	return m.refreshActiveTab()
}

func (m Model) activeTabCanConsumeEnter() bool {
	switch m.activeTabID() {
	case tabIDAsk:
		return m.ask.CanConsumeEnter()
	case tabIDSwitch:
		return m.sessions.CanConsumeEnter()
	case tabIDPermissions:
		return m.perm.CanConsumeEnter()
	case tabIDRuntime:
		return m.rt.CanConsumeEnter()
	case tabIDUsage:
		return m.usage.CanConsumeEnter()
	case tabIDStatus:
		return m.status.CanConsumeEnter()
	default:
		return false
	}
}

func (m *Model) clearActiveTabFilter() bool {
	switch m.activeTabID() {
	case tabIDAsk:
		return m.ask.HandleEsc()
	case tabIDSwitch:
		return m.sessions.HandleEsc()
	case tabIDPermissions:
		return m.perm.ClearActiveFilter()
	case tabIDRuntime:
		return m.rt.ClearActiveFilter()
	case tabIDUsage:
		return m.usage.HandleEsc()
	case tabIDStatus:
		return m.status.HandleEsc()
	default:
		return false
	}
}

func (m *Model) refreshActiveTab() tea.Cmd {
	id := m.activeTabID()
	if id != tabIDSwitch {
		m.sessions.CancelJump()
	}
	usageCmd := m.usage.SetActive(id == tabIDUsage)
	var extraCmd tea.Cmd
	switch id {
	case tabIDAsk:
		extraCmd = m.ask.EnsureOpen()
	case tabIDSwitch:
		extraCmd = m.sessions.EnsureHistory()
	case tabIDPermissions:
		m.perm.Refresh()
	case tabIDRuntime:
		m.rt.Refresh()
	case tabIDStatus:
		m.status.Refresh()
	default:
	}
	if usageCmd != nil && extraCmd != nil {
		return tea.Batch(usageCmd, extraCmd)
	}
	if extraCmd != nil {
		return extraCmd
	}
	return usageCmd
}

func (m Model) forwardToActiveTab(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.activeTabID() {
	case tabIDAsk:
		m.ask, cmd = m.ask.Update(msg)
	case tabIDSwitch:
		m.sessions, cmd = m.sessions.Update(msg)
	case tabIDPermissions:
		m.perm, cmd = m.perm.Update(msg)
	case tabIDRuntime:
		m.rt, cmd = m.rt.Update(msg)
	case tabIDUsage:
		m.usage, cmd = m.usage.Update(msg)
	case tabIDStatus:
		beforeChanges, beforeTrust := m.status.draftMutationFingerprint()
		m.status, cmd = m.status.Update(msg)
		afterChanges, afterTrust := m.status.draftMutationFingerprint()
		if afterChanges != beforeChanges || afterTrust != beforeTrust {
			m.perm.Refresh()
			m.rt.Refresh()
		}
	default:
	}
	return m, cmd
}

func (m Model) boxGeometry() (outerW, outerH, innerW, innerH int) {
	w := max(m.width, 1)
	h := max(m.height, 1)

	frameW, frameH := m.theme.ModalBox.GetFrameSize()

	switch {
	case w >= 140:
		outerW = min(w-8, 160)
	case w >= 96:
		outerW = w - 6
	case w >= 32:
		outerW = w - 4
	case w >= 24:
		outerW = max(w-2, 1)
	default:
		outerW = w
	}

	switch {
	case h >= 12:
		outerH = min(h-2, 48)
	default:
		outerH = h
	}

	innerW = max(outerW-frameW, 1)
	innerH = max(outerH-frameH, 1)
	return outerW, outerH, innerW, innerH
}

func (m *Model) syncSubSizes() {
	_, _, innerW, innerH := m.boxGeometry()
	_, _, tabBodyH := m.tabLayoutBudget(innerW, innerH)
	wsMsg := tea.WindowSizeMsg{Width: innerW, Height: tabBodyH}
	m.perm, _ = m.perm.Update(wsMsg)
	m.rt, _ = m.rt.Update(wsMsg)
	m.usage, _ = m.usage.Update(wsMsg)
	m.sessions, _ = m.sessions.Update(wsMsg)
	m.status, _ = m.status.Update(wsMsg)
	m.ask, _ = m.ask.Update(wsMsg)

	m.diffView.Wrap = true
	m.syncConfirmDiffSize()
	m.ykModal.SetSize(innerW, max(innerH/2, 6))
}

func (m *Model) syncConfirmDiffSize() {
	_, _, innerW, innerH := m.boxGeometry()
	topLines, bottomLines := m.confirmLinesParts(innerW, innerH)
	diffH := max(innerH-len(topLines)-len(bottomLines), 1)
	m.diffView.Wrap = true
	m.diffView.SetSize(innerW, diffH)
}

// View renders the centered modal card composited over the dimmed VT backdrop.
func (m Model) View() tea.View {
	w := max(m.width, 1)
	h := max(m.height, 1)
	outerW, outerH, innerW, innerH := m.boxGeometry()

	var boxLines []string
	if m.confirming {
		boxLines = m.buildConfirmLines(innerW, innerH)
	} else {
		boxLines = m.buildTabLines(innerW, innerH)
	}

	// Ensure every inner line fits innerW and total inner rows == innerH so
	// switching tabs or sections never changes the modal's width or height.
	if len(boxLines) > innerH {
		boxLines = boxLines[:innerH]
	}
	for len(boxLines) < innerH {
		boxLines = append(boxLines, "")
	}
	for i := range boxLines {
		if lipgloss.Width(boxLines[i]) > innerW {
			boxLines[i] = tui.Truncate(boxLines[i], innerW)
		}
	}

	content := strings.Join(boxLines, "\n")

	var card string
	switch {
	case outerW < 8 || outerH < 4:
		card = content
	case outerW >= 48 && outerH >= 6:
		card = tui.RenderTitledBox(m.theme, "aide session", content, outerW, innerH, true)
	default:
		boxStyle := m.theme.ModalBox.Width(max(outerW, 1)).Height(max(outerH, 1))
		card = boxStyle.Render(content)
	}

	// Enforce hard bounds on rendered card against terminal dimensions.
	cardLines := strings.Split(card, "\n")
	if len(cardLines) > h {
		cardLines = cardLines[:h]
	}
	for i := range cardLines {
		if lipgloss.Width(cardLines[i]) > w {
			cardLines[i] = tui.Truncate(cardLines[i], w)
		}
	}
	card = strings.Join(cardLines, "\n")

	out := compositeBackdrop(m.req.PlainBackdrop, card, w, h, m.theme)
	if zone.DefaultManager != nil {
		out = zone.Scan(out)
	}
	v := tea.NewView(out)
	v.AltScreen = false
	v.DisableBracketedPasteMode = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

func (m Model) renderHeading(innerW int) []string {
	profile := "default"
	agent := "agent"
	if m.draft != nil {
		profile = nonEmptyStr(m.draft.Baseline.Profile, "default")
		agent = nonEmptyStr(m.draft.EffectiveHarness(), "agent")
	}
	left := tui.SanitizeText(fmt.Sprintf("aide · %s (%s)", profile, agent))
	right := "[Shift+O: Manual Settings]"
	if innerW < 58 {
		right = "[Shift+O: Settings]"
	}
	if m.width >= 80 && m.height >= 26 {
		if logo := tui.RenderLogo(m.theme, innerW, m.height); len(logo) == tui.LogoHeight {
			logoW := lipgloss.Width(logo[0])
			remW := innerW - logoW - 2
			if remW > 0 && lipgloss.Width(left)+2+lipgloss.Width(right) <= remW {
				row0 := logo[0] + "  " + renderHeadingBar(m.theme, left, right, m.SettingsZoneID(), remW)
				row1 := logo[1] + "  " + m.theme.Muted.Render(tui.Truncate("aide session", remW))
				return []string{row0, row1}
			}
		}
	}
	bar := renderHeadingBar(m.theme, left, right, m.SettingsZoneID(), innerW)
	return strings.Split(bar, "\n")
}

func (m Model) handleNavMouse(mc tea.MouseClickMsg) (int, bool) {
	if mc.Button != tea.MouseLeft || zone.DefaultManager == nil || m.zonePrefix == "" {
		return -1, false
	}
	for i := range 6 {
		if zone.Get(m.NavZoneID(i)).InBounds(mc) {
			return i, true
		}
	}
	return -1, false
}

func (m Model) navTabCounts() (permStaged, rtStaged, untrusted int, epermAlert bool) {
	epermAlert = m.hasActionableEPERM()
	if m.draft != nil {
		cs := m.draft.ChangeSet
		permStaged = len(cs.WithCaps) + len(cs.WithoutCaps) + len(cs.Variants) +
			len(cs.ExtraReadable) + len(cs.ExtraWritable) + len(cs.ExtraDenied) +
			len(cs.EnvAllow) + len(cs.UnsetEnvAllow) +
			len(cs.Unguard) + len(cs.Reguard) + len(cs.AllowPorts)
		if cs.NetworkMode != "" || cs.UnrestrictedNetwork != nil {
			permStaged++
		}
		rtStaged = len(cs.SessionEnv) + len(cs.UnsetSessionEnv) +
			len(cs.SessionSecretRefs) + len(cs.UnsetSecretRefs) +
			len(m.draft.TrustApprovals)
		if cs.AutoApprove != nil {
			rtStaged++
		}
		if cs.Gateway != "" {
			rtStaged++
		}
		if cs.Harness != "" {
			rtStaged++
		}
		for _, rev := range m.rt.trustReviews {
			if rev.Status != "trusted" {
				if !isTrustApprovalStaged(m.draft.TrustApprovals, rev.Path, m.draft.HomeDir) {
					untrusted++
				}
			}
		}
	}
	return permStaged, rtStaged, untrusted, epermAlert
}

func (m Model) renderNavRail(innerW int) []string {
	maxW := max(innerW, 1)
	activeIdx := m.tabBar.ActiveIndex()
	permStaged, rtStaged, untrusted, epermAlert := m.navTabCounts()

	type navEntry struct {
		id    string
		label string
		badge string
		alert bool
	}
	entries := []navEntry{
		{id: tabIDAsk, label: "1 Ask"},
		{id: tabIDSwitch, label: "2 Switch"},
		{id: tabIDPermissions, label: "3 Tools"},
		{id: tabIDRuntime, label: "4 Provider"},
		{id: tabIDUsage, label: "5 Usage"},
		{id: tabIDStatus, label: "6 Health"},
	}

	formatStatusBadge := func(alertCount, stagedCount int) (string, bool) {
		switch {
		case alertCount > 0 && stagedCount > 0:
			if m.theme.NoColor {
				return fmt.Sprintf("!%d *%d", alertCount, stagedCount), true
			}
			return fmt.Sprintf("!%d ●%d", alertCount, stagedCount), true
		case alertCount > 0:
			return fmt.Sprintf("!%d", alertCount), true
		case stagedCount > 0:
			if m.theme.NoColor {
				return fmt.Sprintf("*%d", stagedCount), false
			}
			return fmt.Sprintf("●%d", stagedCount), false
		default:
			return "", false
		}
	}

	permAlert := 0
	if epermAlert {
		permAlert = 1
	}
	for i := range entries {
		switch entries[i].id {
		case tabIDPermissions:
			entries[i].badge, entries[i].alert = formatStatusBadge(permAlert, permStaged)
		case tabIDRuntime:
			entries[i].badge, entries[i].alert = formatStatusBadge(untrusted, rtStaged)
		case tabIDSwitch:
			if n := len(m.sessions.entries); n > 0 {
				entries[i].badge = fmt.Sprintf("(%d)", n)
			}
		case tabIDStatus:
			if alertN := m.status.AlertCount(); alertN > 0 {
				entries[i].badge, entries[i].alert = formatStatusBadge(alertN, 0)
			}
		}
	}

	renderItem := func(idx int, ent navEntry, padInactive bool) (rendered string, width int) {
		active := idx == activeIdx
		badgePart := ""
		badgePlain := ""
		if ent.badge != "" {
			badgePlain = " " + ent.badge
			switch {
			case m.theme.NoColor:
				badgePart = badgePlain
			case ent.alert || strings.Contains(ent.badge, "●"):
				badgePart = " " + m.theme.StatusWarn.Render(ent.badge)
			default:
				badgePart = " " + m.theme.StatusInfo.Render(ent.badge)
			}
		}

		if m.theme.NoColor {
			var plain string
			switch {
			case active:
				plain = "[" + tui.CursorGlyph + ent.label + badgePlain + "]"
				rendered = m.theme.Title.Render(plain)
			case padInactive:
				// Match active "[▸ <label>]" width so tabs stay aligned.
				plain = "   " + ent.label + badgePlain + " "
				rendered = m.theme.Muted.Render(plain)
			default:
				plain = ent.label + badgePlain
				rendered = m.theme.Muted.Render(plain)
			}
			if zone.DefaultManager != nil && m.zonePrefix != "" && maxW >= 24 {
				rendered = zone.Mark(m.NavZoneID(idx), rendered)
			}
			return rendered, lipgloss.Width(plain)
		}

		var plainW int
		if active {
			lead := m.theme.Cursor.Render(tui.CursorGlyph)
			lbl := m.theme.TabActive.Padding(0, 0).Render(ent.label)
			rendered = lead + lbl + badgePart
			plainW = lipgloss.Width(tui.CursorGlyph + ent.label + badgePlain)
		} else {
			lead := ""
			if padInactive {
				// Reserve CursorGlyph width so inactive tabs don't shift on switch.
				lead = strings.Repeat(" ", lipgloss.Width(tui.CursorGlyph))
			}
			rendered = lead + m.theme.Muted.Render(ent.label) + badgePart
			plainW = lipgloss.Width(lead + ent.label + badgePlain)
		}
		if zone.DefaultManager != nil && m.zonePrefix != "" && maxW >= 24 {
			rendered = zone.Mark(m.NavZoneID(idx), rendered)
		}
		return rendered, plainW
	}

	// Pick separator & optional compact inactive labels to stay on 1 sleek line
	// across innerW >= 64 (including 72 cols), falling back to a single-line
	// numeric rail below 64 cols (e.g. 40x12).
	type renderedItem struct {
		styled string
		width  int
		entry  navEntry
	}
	type labelMode int
	const (
		labelFull labelMode = iota
		labelShortInactive
	)
	buildItems := func(mode labelMode, padInactive bool, sepWidth int) ([]renderedItem, int) {
		shortLabel := func(id, full string) string {
			if mode == labelFull {
				return full
			}
			switch id {
			case tabIDAsk:
				return "1 Ask"
			case tabIDSwitch:
				return "2 Sw"
			case tabIDPermissions:
				return "3 Tool"
			case tabIDRuntime:
				return "4 Prov"
			case tabIDUsage:
				return "5 Use"
			case tabIDStatus:
				return "6 Hlth"
			default:
				return full
			}
		}
		built := make([]renderedItem, len(entries))
		totalCompact := 0
		for i, ent := range entries {
			mod := ent
			if i != activeIdx {
				mod.label = shortLabel(ent.id, ent.label)
			}
			st, w := renderItem(i, mod, padInactive)
			built[i] = renderedItem{styled: st, width: w, entry: mod}
			totalCompact += w
			if i > 0 {
				totalCompact += sepWidth
			}
		}
		return built, totalCompact
	}

	items, totalCompact := buildItems(labelFull, true, 3)
	totalWide := totalCompact + (len(entries)-1)*2 // "  ·  " vs " · "
	sepText := "  ·  "
	sepW := 5
	fittedOneLine := maxW >= 90 && totalWide <= maxW
	if !fittedOneLine {
		sepText = " · "
		sepW = 3
		if maxW >= 64 && totalCompact <= maxW {
			fittedOneLine = true
		} else if maxW >= 64 {
			candidates := []struct {
				mode        labelMode
				padInactive bool
				sep         string
				sepW        int
			}{
				{labelFull, true, "  ", 2},
				{labelFull, true, " ", 1},
				{labelFull, false, " · ", 3},
				{labelFull, false, "  ", 2},
				{labelShortInactive, false, " · ", 3},
				{labelShortInactive, false, "  ", 2},
				{labelShortInactive, false, " ", 1},
			}
			for _, c := range candidates {
				if cand, candW := buildItems(c.mode, c.padInactive, c.sepW); candW <= maxW {
					items = cand
					sepText = c.sep
					sepW = c.sepW
					fittedOneLine = true
					break
				}
			}
		}
	}

	if !fittedOneLine {
		// Ultra-compact single-line numeric rail: "▸ 1:Ask 2 3 4 5 6"
		shortActive := []string{"1:Ask", "2:Sw", "3:Tools", "4:Prov", "5:Use", "6:Hlth"}
		compactItems := make([]renderedItem, len(entries))
		totalNumW := 0
		for i, ent := range entries {
			mod := navEntry{id: ent.id, label: fmt.Sprintf("%d", i+1)}
			if i == activeIdx {
				mod.label = shortActive[i]
				mod.badge = ent.badge
				mod.alert = ent.alert
			}
			st, w := renderItem(i, mod, false)
			compactItems[i] = renderedItem{styled: st, width: w, entry: mod}
			totalNumW += w
			if i > 0 {
				totalNumW++
			}
		}
		if totalNumW <= maxW {
			parts := make([]string, len(compactItems))
			for i, it := range compactItems {
				parts[i] = it.styled
			}
			return []string{strings.Join(parts, " ")}
		}
		act := compactItems[activeIdx]
		if act.width <= maxW {
			return []string{act.styled}
		}
		return []string{tui.Truncate(act.styled, maxW)}
	}

	sepStyled := m.theme.Muted.Render(sepText)

	var lines []string
	curLine := ""
	curW := 0
	flush := func() {
		if curLine != "" {
			lines = append(lines, curLine)
			curLine = ""
			curW = 0
		}
	}

	for i, it := range items {
		if it.width > maxW {
			flush()
			prefix := ""
			if i == activeIdx {
				prefix = tui.CursorGlyph
			}
			raw := prefix + it.entry.label
			if it.entry.badge != "" {
				raw += " " + it.entry.badge
			}
			for _, wl := range wrapStringClean(raw, maxW) {
				if i == activeIdx {
					lines = append(lines, m.theme.Cursor.Render(wl))
				} else {
					lines = append(lines, m.theme.Muted.Render(wl))
				}
			}
			continue
		}
		switch {
		case curW == 0:
			curLine = it.styled
			curW = it.width
		case curW+sepW+it.width <= maxW:
			curLine += sepStyled + it.styled
			curW += sepW + it.width
		default:
			flush()
			curLine = it.styled
			curW = it.width
		}
	}
	flush()
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

func (m Model) tabLayoutBudget(innerW, innerH int) (topLines, bottomLines []string, bodyH int) {
	headingLines := m.renderHeading(innerW)
	railLines := m.renderNavRail(innerW)
	footerLines := m.renderFooterLines(innerW)

	homeDir := ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
	}
	stagedAction, isStaged := m.eperm.StagedActionWithRegistry(m.draft, m.registry)
	banner := m.eperm.RenderBannerWithZones(m.theme, innerW, isStaged, homeDir, m.zonePrefix, stagedAction)
	var bannerLines []string
	if m.configUpdated {
		cfgBanner := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: "Config updated — restart session to apply",
		}.Render(m.theme, innerW)
		bannerLines = append(bannerLines, strings.Split(cfgBanner, "\n")...)
	}
	if banner != "" {
		bannerLines = append(bannerLines, strings.Split(banner, "\n")...)
	}

	var infoLines []string
	if m.infoMsg != "" && innerH >= 6 {
		for _, wl := range wrapStringClean(tui.SanitizeText(m.infoMsg), innerW) {
			infoLines = append(infoLines, m.theme.StatusInfo.Render(wl))
		}
	}

	hasHeaderDiv := innerH >= 24
	topLines = make([]string, 0, len(headingLines)+len(railLines)+len(bannerLines)+1)
	topLines = append(topLines, headingLines...)
	topLines = append(topLines, railLines...)
	if hasHeaderDiv {
		topLines = append(topLines, tui.RenderDivider(m.theme, innerW))
	}
	topLines = append(topLines, bannerLines...)

	hasFooterDiv := innerH >= 16
	bottomLines = make([]string, 0, len(infoLines)+1+len(footerLines))
	bottomLines = append(bottomLines, infoLines...)
	if hasFooterDiv {
		bottomLines = append(bottomLines, tui.RenderDivider(m.theme, innerW))
	}
	bottomLines = append(bottomLines, footerLines...)

	bodyH = max(innerH-len(topLines)-len(bottomLines), 1)
	if m.activeTabIsCapturing() && bodyH < 5 && len(bannerLines) > 1 {
		// On tight modal heights while an inline input prompt is active (3-4 lines),
		// collapse multi-line banners to a compact warning so form fields stay visible.
		var compactBanner []string
		if m.configUpdated {
			compactBanner = append(compactBanner, m.theme.StatusWarn.Render("! Config updated — restart to apply"))
		}
		if compactEPERM := m.eperm.RenderCompactWarning(m.theme, innerW, homeDir); compactEPERM != "" {
			compactBanner = append(compactBanner, strings.Split(compactEPERM, "\n")...)
		}
		if len(compactBanner) > 0 && len(compactBanner) < len(bannerLines) {
			topLines = make([]string, 0, len(headingLines)+len(railLines)+len(compactBanner))
			topLines = append(topLines, headingLines...)
			topLines = append(topLines, railLines...)
			topLines = append(topLines, compactBanner...)
			bodyH = max(innerH-len(topLines)-len(bottomLines), 1)
		}
	}
	if len(topLines)+len(bottomLines) >= innerH && len(infoLines) > 0 {
		// Reclaim info lines first on ultra-cramped heights so footer stays visible.
		bottomLines = bottomLines[len(infoLines):]
		bodyH = max(innerH-len(topLines)-len(bottomLines), 1)
	}
	return topLines, bottomLines, bodyH
}

func (m Model) buildTabLines(innerW, innerH int) []string {
	topLines, bottomLines, bodyH := m.tabLayoutBudget(innerW, innerH)

	var body string
	switch m.activeTabID() {
	case tabIDAsk:
		body = m.ask.View(innerW, bodyH)
	case tabIDSwitch:
		body = m.sessions.View(innerW, bodyH)
	case tabIDPermissions:
		body = m.perm.View(innerW, bodyH)
	case tabIDRuntime:
		body = m.rt.View(innerW, bodyH)
	case tabIDUsage:
		body = m.usage.View(innerW, bodyH)
	case tabIDStatus:
		body = m.status.View(innerW, bodyH)
	default:
	}

	var bodyLines []string
	if body != "" {
		bodyLines = strings.Split(body, "\n")
	}
	return assembleModalLines(topLines, bodyLines, bottomLines, innerH)
}

func (m Model) confirmLinesParts(innerW, innerH int) (topLines, bottomLines []string) {
	diff := m.buildConfirmDiff()
	rightBadge := ""
	if len(diff) > 0 {
		rightBadge = fmt.Sprintf("%d staged", len(diff))
	}
	headingLines := strings.Split(renderHeadingBar(m.theme, "Confirm Restart & Apply Changes", rightBadge, "", innerW), "\n")

	scope := session.ScopeSession
	if m.draft != nil {
		scope = m.draft.EffectiveScope()
	}
	scopeZone := ""
	if zone.DefaultManager != nil && innerW >= 24 && !m.applying {
		scopeZone = m.zonePrefix + "scope-sel"
	}
	scopeLines := splitAllLines([]string{renderScopeBar(m.theme, "Apply scope", scope, scopeZone, innerW)})

	var footerLines []string
	switch {
	case m.applying && m.ykVisible:
		for _, wl := range wrapStringClean("Validating with hardware key...", innerW) {
			footerLines = append(footerLines, m.theme.KeyBadge.Render(wl))
		}
	case m.applying:
		for _, wl := range wrapStringClean("Validating policy & config before restart...", innerW) {
			footerLines = append(footerLines, m.theme.KeyBadge.Render(wl))
		}
	default:
		footerLines = renderWrappedKeyHints(m.theme, "y/Enter:confirm  s:scope  n/Esc:back  j/k:scroll", innerW)
	}

	var warnLines []string
	if m.pendingRelaunch != nil && m.draft != nil && m.draft.HasPendingChanges() {
		n := m.draft.ChangeCount()
		msg := fmt.Sprintf("You have %d unapplied permission changes — press Enter/y to discard them and switch, or Esc to go back and apply them first.", n)
		warn := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: msg,
		}.Render(m.theme, innerW)
		warnLines = append(warnLines, strings.Split(warn, "\n")...)
	} else if m.draft != nil && m.draft.PendingResume != nil {
		n := m.draft.PendingDiscardCount
		if n <= 0 {
			n = m.draft.ChangeCount()
		}
		msg := fmt.Sprintf("You have %d unapplied permission changes — press Enter/y to discard them and switch, or Esc to go back and apply them first.", n)
		warn := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: msg,
		}.Render(m.theme, innerW)
		warnLines = append(warnLines, strings.Split(warn, "\n")...)
	}
	if highCaps := m.stagedHighAccessCaps(); len(highCaps) > 0 {
		notice := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: "Security Notice: staging high-access tool(s): " + strings.Join(highCaps, ", "),
		}.Render(m.theme, innerW)
		warnLines = append(warnLines, strings.Split(notice, "\n")...)
	}
	if m.resumePrev.FreshConversation && m.resumePrev.Warning != "" {
		warn := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: m.resumePrev.Warning,
		}.Render(m.theme, innerW)
		warnLines = append(warnLines, strings.Split(warn, "\n")...)
	}

	var cmdLines []string
	if m.resumePrev.Command != "" {
		cmdStr := "Resume: " + m.resumePrev.Command
		for _, wl := range wrapIndentedClean("", "  ", cmdStr, innerW) {
			cmdLines = append(cmdLines, m.theme.StatusInfo.Render(wl))
		}
	}

	var errLines []string
	if m.confirmErr != "" {
		eb := tui.Banner{
			Level:   tui.BannerError,
			Prefix:  "!",
			Message: m.confirmErr,
		}.Render(m.theme, innerW)
		errLines = strings.Split(eb, "\n")
	} else if !m.applying && m.infoMsg != "" {
		for _, wl := range wrapStringClean(tui.SanitizeText(m.infoMsg), innerW) {
			errLines = append(errLines, m.theme.StatusInfo.Render(wl))
		}
	}

	var ykLines []string
	if m.applying && m.ykVisible {
		if innerH >= 12 {
			ykLines = append(ykLines, tui.RenderDivider(m.theme, innerW))
		}
		ykLines = append(ykLines, m.ykModal.ViewLines(innerW, max(innerH/2, 4))...)
	}

	topLines = make([]string, 0, len(headingLines)+len(scopeLines)+len(warnLines)+2)
	topLines = append(topLines, headingLines...)
	topLines = append(topLines, scopeLines...)
	if innerH >= 12 {
		topLines = append(topLines, "") // replaced with Staged Changes subheading + scroll indicator
	} else if innerH >= 10 {
		topLines = append(topLines, tui.RenderDivider(m.theme, innerW))
	}
	topLines = append(topLines, warnLines...)

	bottomLines = make([]string, 0, len(cmdLines)+len(errLines)+len(ykLines)+len(footerLines)+1)
	bottomLines = append(bottomLines, cmdLines...)
	bottomLines = append(bottomLines, errLines...)
	bottomLines = append(bottomLines, ykLines...)
	if innerH >= 16 {
		bottomLines = append(bottomLines, tui.RenderDivider(m.theme, innerW))
	}
	bottomLines = append(bottomLines, footerLines...)
	return topLines, bottomLines
}

func (m Model) buildConfirmLines(innerW, innerH int) []string {
	topLines, bottomLines := m.confirmLinesParts(innerW, innerH)
	diffH := max(innerH-len(topLines)-len(bottomLines), 0)
	var diffLines []string
	scrollInd := ""
	if diffH > 0 {
		dv := m.diffView
		dv.Wrap = true
		dv.SetSize(innerW, diffH)
		scrollInd = dv.ScrollIndicator()
		diffLines = strings.Split(dv.View(), "\n")
	}
	if innerH >= 12 {
		if scrollInd != "" && 2+lipgloss.Width("Staged Changes")+2+lipgloss.Width(scrollInd) > innerW {
			scrollInd = ""
		}
		subLines := splitAllLines([]string{renderSubheadingBar(m.theme, "Staged Changes", scrollInd, innerW)})
		for i, l := range topLines {
			if l == "" {
				rest := append([]string(nil), topLines[i+1:]...)
				topLines = append(append(topLines[:i], subLines...), rest...)
				break
			}
		}
	}

	return assembleModalLines(topLines, diffLines, bottomLines, innerH)
}

func (m Model) renderFooterLines(innerW int) []string {
	maxW := max(innerW, 1)
	stagedCount := m.draft.ChangeCount()
	stagedLabel := fmt.Sprintf("%d staged", stagedCount)
	markApply := func(label string) string {
		rendered := m.theme.KeyBadge.Render(label)
		if zone.DefaultManager != nil && maxW >= 24 {
			return zone.Mark(m.ApplyZoneID(), rendered)
		}
		return rendered
	}

	type footerSeg struct {
		styled string
		plain  string
		isRaw  bool
		width  int
	}
	packSegs := func(segs []footerSeg) []string {
		var out []string
		var line []footerSeg
		curW := 0
		flush := func() {
			if len(line) == 0 {
				return
			}
			if !m.theme.NoColor {
				parts := make([]string, len(line))
				for i, s := range line {
					parts[i] = s.styled
				}
				out = append(out, strings.Join(parts, "  "))
			} else {
				var b strings.Builder
				var mutedRun []string
				flushMuted := func() {
					if len(mutedRun) > 0 {
						b.WriteString(m.theme.Muted.Render(strings.Join(mutedRun, "  ")))
						mutedRun = nil
					}
				}
				for i, s := range line {
					if !s.isRaw {
						if b.Len() > 0 && len(mutedRun) == 0 {
							b.WriteString("  ")
						}
						mutedRun = append(mutedRun, s.plain)
					} else {
						if len(mutedRun) > 0 {
							flushMuted()
							b.WriteString("  ")
						} else if i > 0 {
							b.WriteString("  ")
						}
						b.WriteString(s.styled)
					}
				}
				flushMuted()
				out = append(out, b.String())
			}
			line = nil
			curW = 0
		}
		for _, s := range segs {
			switch {
			case curW == 0:
				line = append(line, s)
				curW = s.width
			case curW+2+s.width <= maxW:
				line = append(line, s)
				curW += 2 + s.width
			default:
				flush()
				line = append(line, s)
				curW = s.width
			}
		}
		flush()
		return out
	}

	buildHintSegs := func(raw string) []footerSeg {
		tokens := strings.Split(raw, "  ")
		segs := make([]footerSeg, 0, len(tokens))
		for _, tok := range tokens {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			var styled string
			if m.theme.NoColor {
				styled = m.theme.Muted.Render(tok)
			} else if k, v, ok := strings.Cut(tok, ":"); ok && k != "" {
				styled = m.theme.KeyBadge.Render(k) + m.theme.KeyDesc.Render(":"+v)
			} else {
				styled = m.theme.KeyDesc.Render(tok)
			}
			segs = append(segs, footerSeg{styled: styled, plain: tok, width: lipgloss.Width(tok)})
		}
		return segs
	}

	if stagedCount > 0 {
		stagedStyled := m.theme.StatusWarn.Render(stagedLabel)
		applyText := "[ Enter/A: Apply & Restart ]"
		if lipgloss.Width(applyText) > maxW {
			applyText = "[ Apply ]"
		}
		segs := []footerSeg{
			{styled: stagedStyled, plain: stagedLabel, isRaw: true, width: lipgloss.Width(stagedLabel)},
			{styled: markApply(applyText), plain: applyText, isRaw: true, width: lipgloss.Width(applyText)},
		}
		hint := "1-6:tabs  Shift+O:settings  Esc:close"
		if maxW < 54 {
			hint = "1-6:tabs  Esc:close"
		} else if maxW < 84 {
			hint = "1-6:tabs  Shift+O:cfg  Esc:close"
		}
		segs = append(segs, buildHintSegs(hint)...)
		return packSegs(segs)
	}

	if m.configUpdated {
		stagedStyled := m.theme.Muted.Render(stagedLabel)
		restartText := "[ A: Restart ]"
		if lipgloss.Width(restartText) > maxW {
			restartText = "[Restart]"
		}
		segs := []footerSeg{
			{styled: stagedStyled, plain: stagedLabel, width: lipgloss.Width(stagedLabel)},
			{styled: markApply(restartText), plain: restartText, isRaw: true, width: lipgloss.Width(restartText)},
		}
		hint := "1-6:tabs  Shift+O:settings  Esc:close"
		if maxW < 54 {
			hint = "1-6:tabs  Esc:close"
		} else if maxW < 84 {
			hint = "1-6:tabs  Shift+O:cfg  Esc:close"
		}
		segs = append(segs, buildHintSegs(hint)...)
		return packSegs(segs)
	}

	stagedStyled := m.theme.Muted.Render(stagedLabel)
	segs := []footerSeg{
		{styled: stagedStyled, plain: stagedLabel, width: lipgloss.Width(stagedLabel)},
	}
	hint := "Enter:select  Tab:quick/next  1-6:tabs  Shift+O:settings  Esc:close"
	if maxW < 54 {
		hint = "1-6:tabs  O:cfg  Esc:close"
	} else if maxW < 84 {
		hint = "Enter:select  Tab:quick/next  1-6:tabs  Shift+O:cfg  Esc:close"
	}
	segs = append(segs, buildHintSegs(hint)...)
	return packSegs(segs)
}

func compositeBackdrop(plainBackdrop, card string, width, height int, theme tui.Theme) string {
	if strings.TrimSpace(plainBackdrop) == "" {
		return lipgloss.Place(width, height, lipgloss.Center, lipgloss.Center, card)
	}

	cardLines := strings.Split(card, "\n")
	cardH := len(cardLines)
	cardW := lipgloss.Width(card)
	startY := max((height-cardH)/2, 0)
	startX := max((width-cardW)/2, 0)

	norm := strings.ReplaceAll(plainBackdrop, "\r\n", "\n")
	bgLines := strings.Split(norm, "\n")
	for len(bgLines) > 0 && bgLines[len(bgLines)-1] == "" {
		bgLines = bgLines[:len(bgLines)-1]
	}
	if len(bgLines) > height {
		bgLines = bgLines[len(bgLines)-height:]
	}

	out := make([]string, height)
	for y := range height {
		bg := ""
		if y < len(bgLines) {
			bg = tui.SanitizeText(bgLines[y])
		}
		if y < startY || y >= startY+cardH {
			row := theme.Backdrop.Render(slicePlainCols(bg, 0, width))
			out[y] = tui.Truncate(row, width)
			continue
		}
		fg := cardLines[y-startY]
		fgW := lipgloss.Width(fg)
		left := slicePlainCols(bg, 0, startX)
		rightStart := startX + fgW
		right := ""
		if rightStart < width {
			right = slicePlainCols(bg, rightStart, width)
		}
		row := fg
		if left != "" {
			row = theme.Backdrop.Render(left) + row
		}
		if right != "" {
			row += theme.Backdrop.Render(right)
		}
		out[y] = tui.Truncate(row, width)
	}
	return strings.Join(out, "\n")
}

// slicePlainCols extracts plain-text columns [startCol, endCol), space-padding
// to endCol-startCol display columns without splitting multi-byte or wide runes.
func slicePlainCols(s string, startCol, endCol int) string {
	if endCol <= startCol {
		return ""
	}
	targetW := endCol - startCol
	var b strings.Builder
	b.Grow(targetW)
	col := 0
	written := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		rw := 1
		if r < 0x20 || r > 0x7E {
			rw = lipgloss.Width(string(r))
		}
		if rw <= 0 {
			continue
		}
		nextCol := col + rw
		if nextCol <= startCol {
			col = nextCol
			continue
		}
		if col < startCol && nextCol > startCol {
			// Wide rune straddles startCol: pad the overlapping columns with spaces.
			pad := min(nextCol-startCol, targetW-written)
			b.WriteString(strings.Repeat(" ", pad))
			written += pad
			col = nextCol
			continue
		}
		if written+rw > targetW {
			break
		}
		b.WriteRune(r)
		written += rw
		col = nextCol
		if written >= targetW {
			break
		}
	}
	if written < targetW {
		b.WriteString(strings.Repeat(" ", targetW-written))
	}
	return b.String()
}
