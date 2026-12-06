package modal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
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
	Output             io.Writer
	ResizeCh           <-chan [2]int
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
}

// Result carries the modal's exit outcome and any confirmed mutations.
type Result struct {
	Outcome         Outcome
	ChangeSet       *session.ChangeSet
	ForwardBytes    []byte
	DirectoryGrants []DirectoryGrantIntent
	TrustApprovals  []TrustApproval
}

type validateRestartDoneMsg struct {
	err error
}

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

	width  int
	height int

	confirming    bool
	applying      bool
	applyState    *applySessionState
	ykModal       yubikey.Modal
	ykVisible     bool
	configUpdated bool
	confirmErr    string
	infoMsg       string
	diffView      tui.DiffView
	resumePrev    ResumePreview
	result        Result
	zonePrefix    string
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
		{ID: "permissions", Label: "Tools & Folders", Shortcut: "1"},
		{ID: "runtime", Label: "Agent & Provider", Shortcut: "2"},
		{ID: "usage", Label: "Usage", Shortcut: "3"},
		{ID: "sessions", Label: "Sessions", Shortcut: "4"},
	}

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
		width:         w,
		height:        h,
		applyState:    &applySessionState{},
		ykModal:       yubikey.NewModal(theme, "Unlocking Secrets", yubikey.DefaultTouchWaitMsg),
		configUpdated: req.ConfigUpdated,
		diffView:      tui.NewDiffView(theme, nil),
		result:        Result{Outcome: OutcomeClose},
		zonePrefix:    fmt.Sprintf("modal-%d-", atomic.AddUint64(&modalZoneSeq, 1)),
	}
	if req.Deps.CreateCustomCapability != nil {
		m.perm.SetCreateCapFunc(req.Deps.CreateCustomCapability)
	}
	if req.InitialTab != "" {
		m.tabBar.SelectByID(req.InitialTab)
	}
	_ = m.usage.SetActive(m.tabBar.ActiveIndex() == 2)
	if req.InitialSection != "" {
		if m.tabBar.ActiveIndex() == 1 {
			m.rt.SelectSection(req.InitialSection)
		} else {
			m.perm.SelectSection(req.InitialSection)
		}
	}
	m.syncSubSizes()
	return m
}

func buildModalTheme() tui.Theme {
	return tui.DefaultTheme()
}

// Init kicks off asynchronous data loading across active tabs. Tab 3 (Usage)
// loads lazily only when opened directly (e.g. InitialTab: "usage" / Ctrl+B d)
// so opening Tab 1 via Ctrl+] never triggers background usage spawns.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{
		m.perm.Init(),
		m.rt.Init(),
		m.sessions.Init(),
	}
	if m.ActiveTabIndex() == 2 {
		cmds = append(cmds, m.usage.Init())
	}
	return tea.Batch(cmds...)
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

// ActiveTabIndex returns the zero-based active tab index (0..3).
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

// ScopeZoneID returns the bubblezone ID for the clickable scope selector in Tab 1.
func (m Model) ScopeZoneID() string {
	return m.perm.ScopeZoneID()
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
		}
	}
	m.perm.Refresh()
	m.rt.Refresh()
}

func (m Model) activeTabIsCapturing() bool {
	switch m.tabBar.ActiveIndex() {
	case 0:
		return m.perm.IsCapturingInput()
	case 1:
		return m.rt.IsCapturingInput()
	case 2:
		return m.usage.IsCapturingInput()
	case 3:
		return m.sessions.IsCapturingInput()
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

	case validateRestartDoneMsg:
		return m.finishApplyValidation(msg.err)

	case yubikey.PromptMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m, nil
		}
		m.ykVisible = true
		_, _, innerW, innerH := m.boxGeometry()
		m.ykModal.SetSize(innerW, max(innerH/2, 6))
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m, nil
		}
		m.ykVisible = true
		_, _, innerW, innerH := m.boxGeometry()
		m.ykModal.SetSize(innerW, max(innerH/2, 6))
		m.ykModal.HandleEvent(msg.Event)
		return m, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.applyState == nil || msg.Session != m.applyState.session() {
			return m, nil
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

	case trustLoadedMsg, secretStoresLoadedMsg:
		var cmd tea.Cmd
		m.rt, cmd = m.rt.Update(msg)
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
		if m.confirming {
			if m.applying && m.ykVisible {
				var cmd tea.Cmd
				m.ykModal, cmd = m.ykModal.Update(msg, m.applyState.session())
				return m, cmd
			}
			return m, nil
		}
		if !m.activeTabIsCapturing() {
			if mc, ok := msg.(tea.MouseClickMsg); ok && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if m.canApply() && zone.Get(m.ApplyZoneID()).InBounds(mc) {
					m.enterConfirmation()
					return m, nil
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
			}
			if idx, clicked := m.tabBar.HandleMouse(msg); clicked {
				return m, m.selectTab(idx)
			}
		}
		return m.forwardToActiveTab(msg)

	case tea.PasteMsg:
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

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	if m.confirming && m.applying && m.ykVisible {
		var cmd tea.Cmd
		m.ykModal, cmd = m.ykModal.Update(msg, m.applyState.session())
		return m, cmd
	}
	// Forward remaining async messages (such as textinput blink) to the active tab.
	return m.forwardToActiveTab(msg)
}

func (m Model) handleKey(km tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// Never treat Esc (0x1b) as a forwarded hotkey when tui_key is "ctrl+[".
	if m.req.Hotkey != 0 && m.req.Hotkey != 0x1b && matchesControlByte(km, m.req.Hotkey) {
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
		return m.forwardToActiveTab(km)
	}

	switch km.String() {
	case "esc":
		if m.clearActiveTabFilter() {
			return m, nil
		}
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case "ctrl+c":
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit

	case "O":
		if m.req.Deps.OpenDashboard != nil {
			m.result = Result{Outcome: OutcomeOpenDashboard}
			return m, tea.Quit
		}
		m.infoMsg = "Standalone dashboard unavailable in modal (run: aide config)"
		return m, nil

	case "tab":
		if m.quickStageEPERMTab() {
			return m, nil
		}
		return m, m.nextTab()

	case "shift+tab":
		return m, m.prevTab()

	case "left", "right":
		if idx := m.tabBar.ActiveIndex(); idx == 0 || idx == 1 || (idx == 2 && m.usage.SubMode() == UsageSubUsage) {
			return m.forwardToActiveTab(km)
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
		if idx := m.tabBar.ActiveIndex(); idx == 0 || idx == 1 {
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
		if idx := m.tabBar.ActiveIndex(); idx == 3 || (idx == 2 && m.usage.SubMode() != UsageSubUsage) {
			if km.String() == "h" {
				return m, m.prevTab()
			}
			return m, m.nextTab()
		}
	case "q":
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
	case "ctrl+c":
		m.result = Result{Outcome: OutcomeClose}
		return m, tea.Quit
	case "esc":
		m.confirming = false
		m.confirmErr = ""
		return m, nil
	case "enter":
		return m.startApplyValidation()
	case "up", "down", "pgup", "pgdown":
		var cmd tea.Cmd
		m.diffView, cmd = m.diffView.Update(km)
		return m, cmd
	case "n", "N":
		m.confirming = false
		m.confirmErr = ""
		return m, nil
	case "y", "Y":
		return m.startApplyValidation()
	case "s":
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
	var next session.Scope
	switch m.draft.EffectiveScope() {
	case session.ScopeSession, "":
		next = session.ScopeProject
	case session.ScopeProject:
		next = session.ScopeProfile
	case session.ScopeProfile:
		next = session.ScopeSession
	default:
		next = session.ScopeSession
	}
	if err := m.draft.SetScope(next); err != nil {
		// Profile scope rejects capability variants; skip to Session so 's' never stalls.
		_ = m.draft.SetScope(session.ScopeSession)
		m.confirmErr = err.Error()
	} else {
		m.confirmErr = ""
	}
	m.perm.Refresh()
	m.rt.Refresh()
	m.diffView.SetLines(m.buildConfirmDiff())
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
		Outcome:         OutcomeRestart,
		ChangeSet:       m.draft.ChangeSetPtr(),
		DirectoryGrants: slices.Clone(m.draft.DirectoryGrants),
		TrustApprovals:  approvals,
	}
	return m, tea.Quit
}

func (m *Model) cancelApplyAndDrain() {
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

func (m *Model) enterConfirmation() {
	m.confirming = true
	m.applying = false
	m.confirmErr = ""
	m.infoMsg = ""
	m.resumePrev = BuildResumePreviewWithDefault(m.draft.Baseline, m.draft.ChangeSetPtr(), m.draft.DefaultTransferMode())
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
		m.infoMsg = "Quick-staged " + action + " (press Enter/A to apply)"
		return true
	}
	return false
}

func (m *Model) startCreateCapFromEPERM() tea.Cmd {
	if m.eperm.Primary == nil {
		return nil
	}
	tabCmd := m.selectTab(0)
	m.perm.SelectSection("caps")
	capCmd := m.perm.StartCreateCapFromEPERM(*m.eperm.Primary)
	return tea.Batch(tabCmd, capCmd)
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
	switch m.tabBar.ActiveIndex() {
	case 0:
		return m.perm.CanConsumeEnter()
	case 1:
		return m.rt.CanConsumeEnter()
	case 2:
		return m.usage.CanConsumeEnter()
	default:
		return false
	}
}

func (m *Model) clearActiveTabFilter() bool {
	switch m.tabBar.ActiveIndex() {
	case 0:
		return m.perm.ClearActiveFilter()
	case 1:
		return m.rt.ClearActiveFilter()
	case 2:
		return m.usage.HandleEsc()
	default:
		return false
	}
}

func (m *Model) refreshActiveTab() tea.Cmd {
	usageCmd := m.usage.SetActive(m.tabBar.ActiveIndex() == 2)
	switch m.tabBar.ActiveIndex() {
	case 0:
		m.perm.Refresh()
	case 1:
		m.rt.Refresh()
	default:
	}
	return usageCmd
}

func (m Model) forwardToActiveTab(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.tabBar.ActiveIndex() {
	case 0:
		m.perm, cmd = m.perm.Update(msg)
	case 1:
		m.rt, cmd = m.rt.Update(msg)
	case 2:
		m.usage, cmd = m.usage.Update(msg)
	case 3:
		m.sessions, cmd = m.sessions.Update(msg)
	default:
	}
	return m, cmd
}

func (m Model) boxGeometry() (outerW, outerH, innerW, innerH int) {
	w := max(m.width, 1)
	h := max(m.height, 1)

	frameW, frameH := m.theme.ModalBox.GetFrameSize()

	switch {
	case w >= 120:
		outerW = min(w-6, 160)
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
	tabBodyH := max(innerH-2, 1) // reserve header + footer
	wsMsg := tea.WindowSizeMsg{Width: innerW, Height: tabBodyH}
	m.perm, _ = m.perm.Update(wsMsg)
	m.rt, _ = m.rt.Update(wsMsg)
	m.usage, _ = m.usage.Update(wsMsg)
	m.sessions, _ = m.sessions.Update(wsMsg)

	diffH := max(innerH-5, 2)
	m.diffView.SetSize(innerW, diffH)
	m.ykModal.SetSize(innerW, max(innerH/2, 6))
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
		boxLines = clampBoxLines(boxLines, innerH)
	} else if len(boxLines) < innerH {
		boxLines = padBoxLines(boxLines, innerH)
	}
	for i := range boxLines {
		boxLines[i] = tui.Truncate(boxLines[i], innerW)
	}

	content := strings.Join(boxLines, "\n")

	var card string
	switch {
	case outerW < 8 || outerH < 4:
		card = content
	case outerW >= 48 && outerH >= 6:
		modalTitle := "aide session"
		if m.draft != nil {
			hName := nonEmptyStr(m.draft.EffectiveHarness(), "agent")
			pName := nonEmptyStr(m.draft.Baseline.Profile, "default")
			modalTitle = fmt.Sprintf("aide session • %s (%s)", hName, pName)
		}
		card = tui.RenderTitledBox(m.theme, modalTitle, content, outerW, innerH, true)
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
		cardLines[i] = tui.Truncate(cardLines[i], w)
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

func (m Model) buildTabLines(innerW, innerH int) []string {
	header := m.tabBar.View(innerW)
	footer := m.renderFooter(innerW)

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

	var infoLine string
	if m.infoMsg != "" && innerH >= 6 {
		infoLine = m.theme.StatusInfo.Render(tui.Truncate(m.infoMsg, innerW))
	}

	hasFooterDiv := innerH >= 16
	reserved := 2 + len(bannerLines) // header + footer + banner
	if hasFooterDiv {
		reserved++
	}
	if infoLine != "" {
		reserved++
	}
	bodyH := max(innerH-reserved, 1)

	var body string
	switch m.tabBar.ActiveIndex() {
	case 0:
		body = m.perm.View(innerW, bodyH)
	case 1:
		body = m.rt.View(innerW, bodyH)
	case 2:
		body = m.usage.View(innerW, bodyH)
	case 3:
		body = m.sessions.View(innerW, bodyH)
	default:
	}

	lines := []string{header}
	lines = append(lines, bannerLines...)
	var bodyLines []string
	if body != "" {
		bodyLines = strings.Split(body, "\n")
		if len(bodyLines) > bodyH {
			bodyLines = bodyLines[:bodyH]
		}
	}
	for len(bodyLines) < bodyH {
		bodyLines = append(bodyLines, "")
	}
	lines = append(lines, bodyLines...)
	if infoLine != "" {
		lines = append(lines, infoLine)
	}
	if hasFooterDiv {
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
	}
	lines = append(lines, footer)
	return lines
}

func (m Model) buildConfirmLines(innerW, innerH int) []string {
	header := m.theme.Header.Render(tui.Truncate("Confirm Restart & Apply Changes", innerW))
	scopeLine := m.theme.StatusInfo.Render(tui.Truncate("Apply scope: "+confirmScopeLabel(m.draft.EffectiveScope()), innerW))
	var footer string
	switch {
	case m.applying && m.ykVisible:
		footer = m.theme.KeyBadge.Render(tui.Truncate("Validating with hardware key...", innerW))
	case m.applying:
		footer = m.theme.KeyBadge.Render(tui.Truncate("Validating policy & config before restart...", innerW))
	default:
		footer = tui.RenderKeyHints(m.theme, "y/Enter:confirm  s:scope  n/Esc:back  j/k:scroll", innerW)
	}

	var warnLines []string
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
		for _, wl := range tui.WrapText(cmdStr, innerW) {
			cmdLines = append(cmdLines, m.theme.StatusInfo.Render(tui.Truncate(wl, innerW)))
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
	}

	var ykLines []string
	if m.applying && m.ykVisible {
		if innerH >= 12 {
			ykLines = append(ykLines, tui.RenderDivider(m.theme, innerW))
		}
		ykLines = append(ykLines, m.ykModal.ViewLines(innerW, max(innerH/2, 4))...)
	}

	hasTopDiv := innerH >= 10
	reserved := 3 + len(warnLines) + len(cmdLines) + len(errLines) + len(ykLines)
	if hasTopDiv {
		reserved++
	}
	diffH := max(innerH-reserved, 0)
	var diffLines []string
	if diffH > 0 {
		dv := m.diffView
		dv.SetSize(innerW, diffH)
		diffLines = strings.Split(dv.View(), "\n")
		if len(diffLines) > diffH {
			diffLines = diffLines[:diffH]
		}
		for len(diffLines) < diffH {
			diffLines = append(diffLines, "")
		}
	}

	lines := []string{header, scopeLine}
	if hasTopDiv {
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
	}
	lines = append(lines, warnLines...)
	lines = append(lines, diffLines...)
	lines = append(lines, cmdLines...)
	lines = append(lines, errLines...)
	lines = append(lines, ykLines...)
	lines = append(lines, footer)
	return lines
}

func (m Model) renderFooter(innerW int) string {
	stagedCount := m.draft.ChangeCount()
	stagedLabel := fmt.Sprintf("%d staged", stagedCount)
	markApply := func(label string) string {
		rendered := m.theme.KeyBadge.Render(label)
		if zone.DefaultManager != nil {
			return zone.Mark(m.ApplyZoneID(), rendered)
		}
		return rendered
	}

	if stagedCount > 0 {
		stagedStyled := m.theme.StatusWarn.Render(stagedLabel)
		candidates := []string{
			stagedStyled + "  " + markApply("[ Enter/A: Apply & Restart ]") + "  " + tui.RenderKeyHints(m.theme, "1-4:tab  O:settings  Esc:close", innerW),
			stagedStyled + "  " + markApply("[ Enter/A: Apply ]") + "  " + tui.RenderKeyHints(m.theme, "Esc:close", innerW),
			stagedStyled + " " + markApply("[Apply]") + " " + tui.RenderKeyHints(m.theme, "Esc", innerW),
		}
		for _, cand := range candidates {
			if lipgloss.Width(cand) <= innerW {
				return cand
			}
		}
		compact := stagedLabel + " " + m.theme.KeyBadge.Render("[Apply]")
		if lipgloss.Width(compact) <= innerW {
			return stagedLabel + " " + markApply("[Apply]")
		}
		return tui.Truncate(compact, innerW)
	}

	if m.configUpdated {
		stagedStyled := m.theme.Muted.Render(stagedLabel)
		candidates := []string{
			stagedStyled + "  " + markApply("[ A: Restart ]") + "  " + tui.RenderKeyHints(m.theme, "1-4:tab  O:settings  Esc:close", innerW),
			stagedStyled + "  " + markApply("[ A: Restart ]") + "  " + tui.RenderKeyHints(m.theme, "Esc:close", innerW),
			stagedStyled + " " + markApply("[Restart]") + " " + tui.RenderKeyHints(m.theme, "Esc", innerW),
		}
		for _, cand := range candidates {
			if lipgloss.Width(cand) <= innerW {
				return cand
			}
		}
		compact := stagedLabel + " " + m.theme.KeyBadge.Render("[Restart]")
		if lipgloss.Width(compact) <= innerW {
			return stagedLabel + " " + markApply("[Restart]")
		}
		return tui.Truncate(compact, innerW)
	}

	var hints string
	switch {
	case innerW >= 72:
		hints = "Enter:select  Tab:quick/next  1-4:tabs  O:settings  Esc:close"
	case innerW >= 50:
		hints = "Enter:sel 1-4:tab O:settings Esc:close"
	default:
		hints = "Ret:sel Esc:exit"
	}

	stagedStyled := m.theme.Muted.Render(stagedLabel)
	availW := max(innerW-lipgloss.Width(stagedLabel)-2, 1)
	full := stagedStyled + "  " + tui.RenderKeyHints(m.theme, hints, availW)
	if lipgloss.Width(full) <= innerW {
		return full
	}
	return tui.Truncate(stagedLabel+" "+hints, innerW)
}

func clampBoxLines(lines []string, maxRows int) []string {
	if maxRows <= 0 {
		return nil
	}
	if len(lines) <= maxRows {
		return lines
	}
	if maxRows == 1 {
		return []string{lines[len(lines)-1]}
	}
	if maxRows == 2 {
		return []string{lines[0], lines[len(lines)-1]}
	}
	out := make([]string, 0, maxRows)
	out = append(out, lines[:maxRows-1]...)
	out = append(out, lines[len(lines)-1])
	return out
}

func padBoxLines(lines []string, targetRows int) []string {
	if targetRows <= 0 || len(lines) >= targetRows {
		return lines
	}
	if len(lines) == 0 {
		return make([]string, targetRows)
	}
	out := make([]string, 0, targetRows)
	out = append(out, lines[:len(lines)-1]...)
	for len(out) < targetRows-1 {
		out = append(out, "")
	}
	out = append(out, lines[len(lines)-1])
	return out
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

func matchesControlByte(km tea.KeyPressMsg, b byte) bool {
	if b < 0x01 || b > 0x1f || b == 0x1b {
		return false
	}
	mod := km.Mod &^ (tea.ModCapsLock | tea.ModNumLock)
	switch b {
	case 0x09:
		return (mod == tea.ModCtrl && km.Code == 'i') || (mod == 0 && km.Code == tea.KeyTab)
	case 0x0d:
		return (mod == tea.ModCtrl && km.Code == 'm') || (mod == 0 && km.Code == tea.KeyEnter)
	case 0x1c:
		return mod == tea.ModCtrl && km.Code == '\\'
	case 0x1d:
		return mod == tea.ModCtrl && km.Code == ']'
	case 0x1e:
		return (mod == tea.ModCtrl || mod == tea.ModCtrl|tea.ModShift) && (km.Code == '^' || km.Code == '6')
	case 0x1f:
		return (mod == tea.ModCtrl || mod == tea.ModCtrl|tea.ModShift) && (km.Code == '_' || km.Code == '-')
	default:
		return mod == tea.ModCtrl && km.Code == rune('a'+(b-1))
	}
}
