// Package permchat implements the shared BubbleTea Permission Assistant
// sub-model used by both `aide config` (Profile scope) and `Ctrl+]` (Session /
// Project / Profile scopes).
package permchat

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/pkg/conversation"

	"filippo.io/age/plugin"
)

const secretPasteWarning = "Do not paste API keys in chat — press Shift+O → AI Providers & Keys to store credentials safely."

var defaultAllowedScopes = []session.Scope{session.ScopeSession, session.ScopeProject, session.ScopeProfile}

// SuggestionChip is a zero-LLM permission suggestion derived from project
// marker detection (DetectProject) or observed sandbox EPERM denials.
type SuggestionChip struct {
	ID     string
	Kind   session.ProposalItemKind
	Value  string
	Source string // "detected" or "eperm"
	Reason string
}

// ConfirmResult carries the user-approved permission items and target scope
// back to the embedding host (`dashboard` or `modal`).
type ConfirmResult struct {
	Scope              session.Scope
	Proposal           session.ValidatedProposal
	Selected           []session.ValidatedProposalItem
	RequiresPresetFork bool
}

// ConfirmMsg is emitted when the user confirms selected permission grants.
type ConfirmMsg struct {
	Result ConfirmResult
}

// CloseMsg is emitted when the user dismisses the permission assistant.
type CloseMsg struct{}

// AskFunc executes a single permission-advisor query. When nil, Model falls
// back to Config.Session.
type AskFunc func(ctx context.Context, prompt string, scope session.Scope, airGapConsented bool) (agentquery.AskResult, error)

// LockedStoreInfo carries recoverable hardware-key lock metadata extracted from
// an Ask error without coupling permchat to internal/launcher.
type LockedStoreInfo struct {
	StoreName string
	StorePath string
	Unplugged bool
	Err       error
}

// Config configures a permchat.Model instance.
type Config struct {
	Theme               tui.Theme
	ProfileName         string
	Harness             string
	ProjectRoot         string
	HomeDir             string
	Config              *config.Config
	PathVars            session.PathVars
	DefaultScope         session.Scope
	AllowedScopes        []session.Scope
	LockScope            bool
	StartUnfocused       bool
	LazyWarm             bool
	AllowPresetFork      bool
	AllowProfileSettings bool
	Embedded             bool
	ActiveGuards         []string
	DetectedSuggestions []SuggestionChip
	Session             *agentquery.Session
	AskFunc             AskFunc
	// ExtractLockedStore classifies an Ask error as a recoverable store lock.
	ExtractLockedStore func(err error) (LockedStoreInfo, bool)
	// UnlockStore decrypts storePath using the ClientUI attached to ctx.
	UnlockStore func(ctx context.Context, storePath string) error
	Width       int
	Height      int
}

type focusMode int

const (
	modePrompt focusMode = iota
	modeChecklist
	modeAirGapConfirm
)

type askDoneMsg struct {
	chatID uint64
	seq    uint64
	res    agentquery.AskResult
	err    error
}

type spinTickMsg struct {
	chatID uint64
	seq    uint64
}

type warmDoneMsg struct {
	res agentquery.WarmResult
	err error
}

// IsAsyncMsg reports whether msg is an internal permchat async message
// (pre-warm completion, query completion, spinner tick, or inline YubiKey
// session message) that should be routed back to the permchat model even when
// another tab/route is active.
func IsAsyncMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case warmDoneMsg, askDoneMsg, spinTickMsg, yubikey.PromptMsg, yubikey.EventMsg, yubikey.DoneMsg:
		return true
	default:
		return false
	}
}

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type checklistItemMeta struct {
	Item session.ValidatedProposalItem
}

type chatTurn struct {
	User      string
	Assistant string
	Tools     []agentquery.ToolCallDiag
	Err       string
}

// Model is the shared BubbleTea v2 Permission Assistant sub-model.
type Model struct {
	cfg           Config
	theme         tui.Theme
	scope         session.Scope
	mode          focusMode
	promptInput   textarea.Model
	checklist     tui.FilterList
	width         int
	height        int
	inFlight      bool
	warmArmed     bool
	chatID        uint64
	askSeq        uint64
	askStarted    time.Time
	spinFrame     int
	cancelFn      context.CancelFunc
	pendingPrompt string
	activeUser    string
	turns         []chatTurn
	chatScroll    int
	airGapTarget  string
	airGapConsent bool

	lastProposal *session.SandboxProposal
	outOfScope   []string
	validated    session.ValidatedProposal
	userToggles  map[string]bool // itemKey -> explicit user toggle state
	sourceByKey  map[string]string
	reasonByKey  map[string]string
	lastDiag     *agentquery.HelperDiag
	showDetails  bool
	errMsg       string
	infoMsg      string
	zonePrefix   string

	ykActive    bool
	ykModal     yubikey.Modal
	ykSess      *yubikey.Session
	ykStoreName string
	ykStorePath string
	ykPending   string
	ykAttempted map[string]bool
}

var permchatZoneSeq uint64

// New constructs a permchat.Model initialized with any zero-LLM suggestion chips.
func New(cfg Config) Model {
	tui.EnsureZoneManager()
	allowed := normalizeAllowedScopes(cfg.AllowedScopes)
	scope := cfg.DefaultScope
	if scope == "" {
		switch {
		case len(allowed) > 0:
			scope = allowed[0]
		case cfg.LockScope:
			scope = session.ScopeProfile
		default:
			scope = session.ScopeSession
		}
	} else if len(allowed) > 0 && !slices.Contains(allowed, scope) {
		scope = allowed[0]
	}
	w := cfg.Width
	if w <= 0 {
		w = 80
	}
	h := cfg.Height
	if h <= 0 {
		h = 20
	}

	ta := textarea.New()
	ta.ShowLineNumbers = false
	ta.EndOfBufferCharacter = ' '
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = 4
	ta.CharLimit = 0
	ta.KeyMap.InsertNewline.SetEnabled(false)
	ta.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "? "
		}
		return "  "
	})
	ta.Placeholder = "Describe what you need (e.g. \"run docker and read ~/.kube\")"
	cfg.Theme.ApplyTextAreaStyles(&ta)
	ta.Focus()

	fl := tui.NewFilterList(cfg.Theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no permission suggestions yet — ask the agent above)"

	m := Model{
		cfg:         cfg,
		theme:       cfg.Theme,
		scope:       scope,
		mode:        modePrompt,
		promptInput: ta,
		checklist:   fl,
		width:       w,
		height:      h,
		warmArmed:   !cfg.StartUnfocused && !cfg.LazyWarm,
		userToggles: make(map[string]bool),
		sourceByKey: make(map[string]string),
		reasonByKey: make(map[string]string),
		chatID:      atomic.AddUint64(&permchatZoneSeq, 1),
		zonePrefix:  fmt.Sprintf("permchat-%d-", atomic.AddUint64(&permchatZoneSeq, 1)),
		ykModal:     yubikey.NewModal(cfg.Theme, "Unlocking Secrets", yubikey.DefaultTouchWaitMsg),
	}
	m.rebuildProposal()
	if cfg.StartUnfocused || (!m.canAskLLM() && len(m.validated.Items) > 0) {
		m.mode = modeChecklist
		m.promptInput.Blur()
	}
	m.SetSize(w, h)
	return m
}

// Init satisfies tea.Model.
func (m Model) Init() tea.Cmd {
	return nil
}

// SetSize updates the sub-model viewport dimensions.
func (m *Model) SetSize(w, h int) {
	newW := max(w, 20)
	newH := max(h, 8)
	widthChanged := newW != m.width
	m.width = newW
	m.height = newH
	m.ykModal.SetSize(m.width, m.height)
	m.syncPromptSize()
	m.syncChecklistSize()
	if widthChanged && len(m.validated.Items) > 0 {
		m.rebuildProposal()
	}
}

func (m *Model) syncChecklistSize() {
	_, _, bodyH := m.computeChrome(m.width, m.height)
	gw, gh := m.grantsPaneDims(m.width, bodyH)
	listH := max(gh-5, 2)
	if gh < 7 {
		headerH := 0
		if gh >= 2 {
			headerH = 1
		}
		listH = max(gh-headerH, 1)
	}
	m.checklist.SetSize(gw, listH)
}

// SetError displays an inline error banner without clearing chat or checklist state.
func (m *Model) SetError(msg string) {
	m.errMsg = strings.TrimSpace(msg)
	if m.errMsg != "" {
		m.infoMsg = ""
	}
}

func (m Model) stackedPaneHeights(bodyH int) (chatH, grantsH int) {
	if bodyH <= 2 {
		grantsH = min(1, bodyH)
		return max(bodyH-grantsH, 1), grantsH
	}
	rows := max(len(m.checklist.Items()), m.visibleGrantCount())
	// Header + visible grants + 1 spacer, minimum 3, capped at 45% of bodyH.
	needed := max(1+rows+1, 3)
	capH := max(bodyH*45/100, 3)
	grantsH = min(needed, capH)
	// Enforce chatH >= 3 when bodyH >= 4 and guarantee chatH + grantsH == bodyH.
	maxAllowed := max(bodyH-3, 1)
	if grantsH > maxAllowed {
		grantsH = maxAllowed
	}
	chatH = bodyH - grantsH
	return chatH, grantsH
}

func (m Model) grantsPaneDims(w, bodyH int) (int, int) {
	switch {
	case w >= 96:
		leftW := max((w-3)*58/100, 32)
		return max(w-3-leftW, 24), bodyH
	case w >= 60:
		_, grantsH := m.stackedPaneHeights(bodyH)
		return w, grantsH
	default:
		return w, max(bodyH-1, 1)
	}
}

func (m Model) visibleGrantCount() int {
	n := 0
	for _, li := range m.checklist.Items() {
		if !li.NonSelectable {
			n++
		}
	}
	return n
}

// Scope returns the currently selected target scope.
func (m Model) Scope() session.Scope {
	return m.scope
}

// InFlight reports whether an Ask() query is currently executing.
func (m Model) InFlight() bool {
	return m.inFlight
}

// Validated returns the latest Go-validated proposal.
func (m Model) Validated() session.ValidatedProposal {
	return m.validated
}

// HasActiveYubiKeyModal reports whether an inline YubiKey unlock modal is active.
func (m Model) HasActiveYubiKeyModal() bool {
	return m.ykActive
}

// YubiKeyStatusHint returns concise footer key hints for the active YubiKey modal.
func (m Model) YubiKeyStatusHint() string {
	return m.ykModal.StatusHint()
}

// CancelAndDrainYubiKey cancels any active inline YubiKey session and waits up
// to yubikey.DefaultDrainTimeout for its goroutine to release PC/SC handles.
func (m *Model) CancelAndDrainYubiKey() {
	if m.ykSess != nil {
		m.ykSess.Cancel()
		m.ykSess.WaitDrain(yubikey.DefaultDrainTimeout)
		m.ykSess = nil
	}
	m.ykActive = false
	m.ykStoreName = ""
	m.ykStorePath = ""
	m.ykPending = ""
	m.ykAttempted = nil
	m.ykModal.Reset()
}

// IsCapturingInput reports whether the sub-model is actively consuming text
// input or a modal confirmation prompt (suppressing parent global hotkeys).
func (m Model) IsCapturingInput() bool {
	if m.ykActive || m.mode == modePrompt || m.mode == modeAirGapConfirm {
		return true
	}
	return m.checklist.IsFiltering()
}

// Cancel terminates any in-flight Ask() context without emitting messages
// and bumps askSeq so any racing askDoneMsg/spinTickMsg is ignored.
func (m *Model) Cancel() {
	if m.cancelFn != nil {
		m.cancelFn()
		m.cancelFn = nil
	}
	if m.inFlight {
		m.askSeq++
	}
	m.inFlight = false
	m.pendingPrompt = ""
	m.activeUser = ""
}

// HandleEsc unwinds one layer of state inside permchat. It returns true when
// Esc was consumed internally and false when the parent should close permchat.
func (m *Model) HandleEsc() bool {
	if m.ykActive {
		if m.ykModal.HasRetryError() {
			m.dismissYubiKeyModal("Unlock cancelled")
			return true
		}
		if m.ykSess != nil && !m.ykModal.Cancelling() {
			var cmd tea.Cmd
			m.ykModal, cmd = m.ykModal.Update(tea.KeyPressMsg{Code: tea.KeyEsc}, m.ykSess)
			_ = cmd
		}
		return true
	}
	if m.showDetails {
		m.showDetails = false
		return true
	}
	if m.mode == modeAirGapConfirm {
		m.mode = modePrompt
		m.pendingPrompt = ""
		m.airGapTarget = ""
		m.infoMsg = "Air-gap network override cancelled"
		m.promptInput.Focus()
		return true
	}
	if m.inFlight {
		restored := m.pendingPrompt
		m.Cancel()
		if restored != "" {
			m.mode = modePrompt
			m.promptInput.SetValue(restored)
			m.promptInput.CursorEnd()
			m.promptInput.Focus()
		}
		m.infoMsg = "Query cancelled"
		return true
	}
	if m.checklist.IsFiltering() || m.checklist.FilterValue() != "" {
		m.checklist.ClearFilter()
		return true
	}
	if m.mode == modePrompt {
		if m.promptInput.Value() != "" {
			m.promptInput.SetValue("")
			return true
		}
		if len(m.validated.Items) > 0 {
			m.mode = modeChecklist
			m.promptInput.Blur()
			return true
		}
	}
	return false
}

// CloseSession cancels any in-flight Ask() and tears down the persistent
// helper process, MCP socket, and scratch directories.
func (m *Model) CloseSession() {
	m.CancelAndDrainYubiKey()
	m.Cancel()
	m.airGapConsent = false
	if m.cfg.Session != nil {
		m.cfg.Session.Close()
	}
}

// WarmCmd returns a BubbleTea command that pre-warms the persistent helper
// process in the background while the user types (no-op for Tier 2 CLIs).
func (m Model) WarmCmd() tea.Cmd {
	sess := m.cfg.Session
	if sess == nil || !m.warmArmed {
		return nil
	}
	return func() tea.Msg {
		res, err := sess.Warm(context.Background())
		return warmDoneMsg{res: res, err: err}
	}
}

func (m *Model) focusPrompt() tea.Cmd {
	m.mode = modePrompt
	if !m.inFlight {
		m.promptInput.Focus()
	}
	if !m.warmArmed && !m.cfg.LazyWarm {
		m.warmArmed = true
		return m.WarmCmd()
	}
	return nil
}

// FocusPromptLazy moves focus back to the prompt input without eagerly
// spawning the helper process (warming remains deferred until Enter).
func (m *Model) FocusPromptLazy() {
	if m.ykActive || m.mode == modeAirGapConfirm {
		return
	}
	m.mode = modePrompt
	if !m.inFlight {
		m.promptInput.Focus()
	}
}

// SelectedItems returns all currently checked, non-blocked validated items.
func (m Model) SelectedItems() []session.ValidatedProposalItem {
	var out []session.ValidatedProposalItem
	for _, li := range m.checklist.Items() {
		if li.Locked || !li.Selected {
			continue
		}
		if meta, ok := li.Meta.(checklistItemMeta); ok && meta.Item.Status != session.Blocked {
			out = append(out, meta.Item)
		}
	}
	return out
}

func (m Model) canAskLLM() bool {
	return m.cfg.AskFunc != nil || m.cfg.Session != nil
}

// Update handles BubbleTea messages for the permission assistant.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case yubikey.PromptMsg:
		if !m.ykActive || m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		return m, tea.Batch(m.ykModal.HandlePrompt(msg.Prompt), m.ykSess.WaitCmd())

	case yubikey.EventMsg:
		if !m.ykActive || m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		m.ykModal.HandleEvent(msg.Event)
		return m, m.ykSess.WaitCmd()

	case yubikey.DoneMsg:
		if !m.ykActive || m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		cancelling := m.ykModal.Cancelling()
		m.ykSess = nil
		if msg.Err == nil {
			prompt := m.ykPending
			m.ykPending = ""
			m.ykActive = false
			m.ykStoreName = ""
			m.ykStorePath = ""
			m.ykModal.Reset()
			if strings.TrimSpace(prompt) != "" {
				return m.startAsk(prompt)
			}
			m.mode = modePrompt
			m.promptInput.Focus()
			return m, nil
		}
		if cancelling {
			m.dismissYubiKeyModal("Unlock cancelled")
			return m, nil
		}
		if secrets.IsUnpluggedTokenError(msg.Err) || (m.cfg.ExtractLockedStore != nil && func() bool {
			info, ok := m.cfg.ExtractLockedStore(msg.Err)
			return ok && info.Unplugged
		}()) {
			m.ykModal.SetRetryError(msg.Err.Error())
			return m, nil
		}
		pending := m.ykPending
		m.ykPending = ""
		m.ykActive = false
		m.ykStoreName = ""
		m.ykStorePath = ""
		m.ykModal.Reset()
		if pending != "" {
			m.turns = append(m.turns, chatTurn{User: pending, Err: msg.Err.Error()})
			m.chatScroll = 0
		}
		m.errMsg = msg.Err.Error()
		m.infoMsg = ""
		return m, nil

	case spinTickMsg:
		if !m.inFlight || msg.chatID != m.chatID || msg.seq != m.askSeq {
			return m, nil
		}
		m.spinFrame = (m.spinFrame + 1) % len(spinFrames)
		return m, spinTickCmd(m.chatID, m.askSeq)

	case warmDoneMsg:
		if msg.res.NeedsAirGapConsent && m.mode == modePrompt && !m.inFlight {
			m.mode = modeAirGapConfirm
			m.airGapTarget = msg.res.AirGapTarget
			m.promptInput.Blur()
		}
		return m, nil

	case askDoneMsg:
		if msg.chatID != m.chatID || msg.seq != m.askSeq {
			return m, nil
		}
		if m.cancelFn != nil {
			m.cancelFn()
			m.cancelFn = nil
		}
		m.inFlight = false
		var turnTools []agentquery.ToolCallDiag
		if msg.res.Diag != nil {
			diagCopy := *msg.res.Diag
			m.lastDiag = &diagCopy
			turnTools = slices.Clone(msg.res.Diag.ToolCalls)
		}
		if msg.err != nil {
			if m.cfg.ExtractLockedStore != nil && m.cfg.UnlockStore != nil {
				if info, ok := m.cfg.ExtractLockedStore(msg.err); ok && info.StorePath != "" {
					if m.ykAttempted == nil {
						m.ykAttempted = make(map[string]bool)
					}
					if !m.ykAttempted[info.StorePath] {
						m.ykAttempted[info.StorePath] = true
						m.ykPending = m.activeUser
						m.activeUser = ""
						return m.startYubiKeyUnlock(info.StoreName, info.StorePath)
					}
				}
			}
			if m.activeUser != "" {
				m.turns = append(m.turns, chatTurn{User: m.activeUser, Tools: turnTools, Err: msg.err.Error()})
				m.activeUser = ""
				m.chatScroll = 0
			}
			m.errMsg = msg.err.Error()
			m.infoMsg = ""
			return m, nil
		}
		if msg.res.NeedsAirGapConsent {
			m.mode = modeAirGapConfirm
			m.airGapTarget = msg.res.AirGapTarget
			m.promptInput.Blur()
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		}
		m.errMsg = ""
		m.pendingPrompt = ""
		answer := strings.TrimSpace(msg.res.Text)
		if m.activeUser != "" {
			m.turns = append(m.turns, chatTurn{
				User:      m.activeUser,
				Assistant: answer,
				Tools:     turnTools,
			})
			m.activeUser = ""
			m.chatScroll = 0
		}
		m.outOfScope = slices.Clone(msg.res.OutOfScopeNotes)
		if msg.res.Proposal != nil {
			pCopy := *msg.res.Proposal
			m.lastProposal = &pCopy
			m.rebuildProposal()
		}
		switch {
		case msg.res.Proposal != nil && m.visibleGrantCount() > 0:
			m.mode = modeChecklist
			m.promptInput.Blur()
			m.promptInput.Placeholder = "Ask a follow-up or press Tab to review grants..."
			m.infoMsg = fmt.Sprintf("Proposed %d permission item(s) — review details and press Enter to stage", m.visibleGrantCount())
		case answer != "":
			m.mode = modePrompt
			m.promptInput.Focus()
			m.promptInput.Placeholder = "Reply to agent..."
			m.infoMsg = ""
		default:
			m.infoMsg = "No additional permissions proposed"
		}
		return m, nil

	case tea.MouseWheelMsg:
		if m.ykActive {
			return m, nil
		}
		return m.handleMouseWheel(msg)

	case tea.MouseClickMsg:
		if m.ykActive {
			return m, nil
		}
		return m.handleMouseClick(msg)

	case tea.KeyPressMsg:
		if m.ykActive {
			return m.updateYubiKeyModal(msg)
		}
		return m.handleKey(msg)
	}

	if m.ykActive {
		return m.updateYubiKeyModal(msg)
	}
	if m.mode == modePrompt {
		var cmd tea.Cmd
		m.promptInput, cmd = m.promptInput.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) updateYubiKeyModal(msg tea.Msg) (Model, tea.Cmd) {
	var retried, dismissed bool
	var cmd tea.Cmd
	m.ykModal, cmd = m.ykModal.UpdateWithRetry(
		msg,
		m.ykSess,
		func() tea.Cmd {
			retried = true
			return nil
		},
		func() {
			dismissed = true
		},
	)
	if retried {
		return m.startYubiKeyUnlock(m.ykStoreName, m.ykStorePath)
	}
	if dismissed {
		m.dismissYubiKeyModal("Unlock cancelled")
		return m, nil
	}
	return m, cmd
}

func (m Model) handleMouseWheel(mw tea.MouseWheelMsg) (Model, tea.Cmd) {
	if m.mode == modeAirGapConfirm {
		return m, nil
	}
	inGrants := zone.DefaultManager != nil && m.zonePrefix != "" && zone.Get(m.zonePrefix+"grants-pane").InBounds(mw)
	if inGrants && m.visibleGrantCount() > 0 {
		var cmd tea.Cmd
		m.checklist, _, cmd = m.checklist.Update(mw)
		return m, cmd
	}
	const scrollStep = 3
	switch mw.Button {
	case tea.MouseWheelUp:
		m.chatScroll = m.clampChatScroll(m.chatScroll + scrollStep)
	case tea.MouseWheelDown:
		m.chatScroll = max(m.chatScroll-scrollStep, 0)
	default:
	}
	return m, nil
}

func (m Model) handleMouseClick(mc tea.MouseClickMsg) (Model, tea.Cmd) {
	if m.mode == modeAirGapConfirm || mc.Button != tea.MouseLeft || zone.DefaultManager == nil || m.zonePrefix == "" {
		return m, nil
	}
	if zone.Get(m.zonePrefix+"grants-pane").InBounds(mc) && m.visibleGrantCount() > 0 {
		m.mode = modeChecklist
		m.promptInput.Blur()
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.checklist, toggled, cmd = m.checklist.Update(mc)
		m.recordToggle(toggled)
		return m, cmd
	}
	if zone.Get(m.zonePrefix + "chat-pane").InBounds(mc) {
		return m, m.focusPrompt()
	}
	return m, nil
}

func (m Model) handleKey(km tea.KeyPressMsg) (Model, tea.Cmd) {
	if km.Code == tea.KeyEsc {
		if m.HandleEsc() {
			return m, nil
		}
		m.Cancel()
		return m, func() tea.Msg { return CloseMsg{} }
	}

	if m.mode == modeAirGapConfirm {
		switch strings.ToLower(km.String()) {
		case "y":
			m.airGapConsent = true
			m.mode = modePrompt
			prompt := m.pendingPrompt
			m.pendingPrompt = ""
			if strings.TrimSpace(prompt) == "" {
				m.promptInput.Focus()
				if m.cfg.Session != nil {
					m.cfg.Session.SetAirGapConsented(true)
				}
				return m, m.WarmCmd()
			}
			return m.startAsk(prompt)
		case "n":
			m.mode = modePrompt
			m.pendingPrompt = ""
			m.airGapTarget = ""
			m.infoMsg = "Air-gap network override cancelled"
			m.promptInput.Focus()
			return m, nil
		}
		return m, nil
	}

	// Global Ctrl+S (cycle scope) and Ctrl+O (toggle redacted query details)
	// work in every mode—including while typing in modePrompt or inFlight.
	// Ctrl+D is intentionally not intercepted in idle modePrompt so Readline
	// forward-delete works natively inside textarea.
	switch km.String() {
	case "ctrl+s":
		if !m.scopeLocked() {
			m.scope = nextScope(m.scope, m.effectiveAllowedScopes())
			m.rebuildProposal()
			m.infoMsg = fmt.Sprintf("Target scope set to %s", m.scope)
		}
		return m, nil
	case "ctrl+o":
		if m.lastDiag != nil {
			m.showDetails = !m.showDetails
		}
		return m, nil
	case "ctrl+d":
		if (m.mode != modePrompt || m.inFlight) && m.lastDiag != nil {
			m.showDetails = !m.showDetails
			return m, nil
		}
	}

	if m.inFlight {
		switch km.Code {
		case tea.KeyPgUp:
			m.chatScroll = m.clampChatScroll(m.chatScroll + 4)
		case tea.KeyPgDown:
			m.chatScroll = max(m.chatScroll-4, 0)
		default:
			if km.String() == "d" && m.lastDiag != nil {
				m.showDetails = !m.showDetails
			}
		}
		return m, nil
	}

	if m.mode == modePrompt {
		switch km.Code {
		case tea.KeyPgUp:
			m.chatScroll = m.clampChatScroll(m.chatScroll + 4)
			return m, nil
		case tea.KeyPgDown:
			m.chatScroll = max(m.chatScroll-4, 0)
			return m, nil
		case tea.KeyTab:
			if m.visibleGrantCount() > 0 {
				m.mode = modeChecklist
				m.promptInput.Blur()
			}
			return m, nil
		case tea.KeyDown:
			if m.visibleGrantCount() > 0 && (m.promptInput.Value() == "" || isOnLastVisualLine(m.promptInput)) {
				m.mode = modeChecklist
				m.promptInput.Blur()
				return m, nil
			}
		case tea.KeyEnter:
			prompt := strings.TrimSpace(m.promptInput.Value())
			if prompt == "" {
				if len(m.validated.Items) > 0 {
					m.mode = modeChecklist
					m.promptInput.Blur()
				}
				return m, nil
			}
			if conversation.ScrubText(prompt, nil) != prompt {
				m.promptInput.SetValue("")
				m.errMsg = secretPasteWarning
				m.infoMsg = ""
				return m, nil
			}
			if !m.canAskLLM() {
				m.errMsg = "Agent query is unavailable in this mode; toggle detected suggestions below"
				return m, nil
			}
			m.promptInput.SetValue("")
			m.ykAttempted = nil
			return m.startAsk(prompt)
		}
		var cmd tea.Cmd
		m.promptInput, cmd = m.promptInput.Update(km)
		return m, cmd
	}

	// modeChecklist
	if m.checklist.IsFiltering() {
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.checklist, toggled, cmd = m.checklist.Update(km)
		m.recordToggle(toggled)
		return m, cmd
	}

	switch km.String() {
	case "tab", "i", "?":
		return m, m.focusPrompt()
	case "s":
		if !m.scopeLocked() {
			m.scope = nextScope(m.scope, m.effectiveAllowedScopes())
			m.rebuildProposal()
			m.infoMsg = fmt.Sprintf("Target scope set to %s", m.scope)
		}
		return m, nil
	case "d":
		if m.lastDiag != nil {
			m.showDetails = !m.showDetails
		}
		return m, nil
	case "enter":
		if m.visibleGrantCount() == 0 {
			return m, m.focusPrompt()
		}
		selected := m.SelectedItems()
		if len(selected) == 0 {
			m.errMsg = "Select at least one permission item with Space before staging"
			return m, nil
		}
		res := ConfirmResult{
			Scope:              m.scope,
			Proposal:           m.validated,
			Selected:           selected,
			RequiresPresetFork: anyRequiresPresetFork(selected),
		}
		return m, func() tea.Msg { return ConfirmMsg{Result: res} }
	}

	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.checklist, toggled, cmd = m.checklist.Update(km)
	m.recordToggle(toggled)
	return m, cmd
}

func (m *Model) recordToggle(toggled *tui.ListItem) {
	if toggled == nil || toggled.Locked {
		return
	}
	m.userToggles[toggled.ID] = toggled.Selected
}

func (m Model) startAsk(prompt string) (Model, tea.Cmd) {
	m.Cancel()
	m.warmArmed = true
	m.askSeq++
	chatID := m.chatID
	seq := m.askSeq
	m.inFlight = true
	m.askStarted = time.Now()
	m.pendingPrompt = prompt
	m.activeUser = prompt
	m.chatScroll = 0
	m.errMsg = ""
	m.infoMsg = ""
	m.spinFrame = 0

	ctx, cancel := context.WithCancel(context.Background())
	m.cancelFn = cancel

	scope := m.scope
	airGap := m.airGapConsent
	askFn := m.cfg.AskFunc
	sess := m.cfg.Session

	askCmd := func() tea.Msg {
		defer cancel()
		if askFn != nil {
			res, err := askFn(ctx, prompt, scope, airGap)
			return askDoneMsg{chatID: chatID, seq: seq, res: res, err: err}
		}
		sess.SetScope(scope)
		sess.SetAirGapConsented(airGap)
		res, err := sess.Ask(ctx, prompt)
		return askDoneMsg{chatID: chatID, seq: seq, res: res, err: err}
	}
	return m, tea.Batch(askCmd, spinTickCmd(chatID, seq))
}

func spinTickCmd(chatID, seq uint64) tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg {
		return spinTickMsg{chatID: chatID, seq: seq}
	})
}

func normalizeAllowedScopes(in []session.Scope) []session.Scope {
	if len(in) == 0 {
		return nil
	}
	out := make([]session.Scope, 0, len(in))
	for _, s := range in {
		if s == "" || slices.Contains(out, s) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func (m Model) effectiveAllowedScopes() []session.Scope {
	if allowed := normalizeAllowedScopes(m.cfg.AllowedScopes); len(allowed) > 0 {
		return allowed
	}
	return defaultAllowedScopes
}

func (m Model) scopeLocked() bool {
	return m.cfg.LockScope || len(m.effectiveAllowedScopes()) <= 1
}

func nextScope(s session.Scope, allowed []session.Scope) session.Scope {
	if len(allowed) == 0 {
		allowed = defaultAllowedScopes
	}
	idx := slices.Index(allowed, s)
	if idx < 0 {
		return allowed[0]
	}
	return allowed[(idx+1)%len(allowed)]
}

func anyRequiresPresetFork(items []session.ValidatedProposalItem) bool {
	for _, it := range items {
		if it.RequiresPresetFork {
			return true
		}
	}
	return false
}

func proposalItemKey(kind session.ProposalItemKind, val string) string {
	return string(kind) + ":" + val
}

func (m *Model) rebuildProposal() {
	combined := session.SandboxProposal{}
	if m.lastProposal != nil {
		combined = *m.lastProposal
	}

	m.sourceByKey = make(map[string]string, len(m.cfg.DetectedSuggestions))
	m.reasonByKey = make(map[string]string, len(m.cfg.DetectedSuggestions))
	seen := make(map[string]bool)
	markProposal := func(p *session.SandboxProposal) {
		for _, c := range p.Capabilities {
			seen[proposalItemKey(session.ProposalKindCapability, strings.TrimSpace(c))] = true
		}
		for _, r := range p.Readable {
			seen[proposalItemKey(session.ProposalKindReadable, strings.TrimSpace(r))] = true
		}
		for _, w := range p.Writable {
			seen[proposalItemKey(session.ProposalKindWritable, strings.TrimSpace(w))] = true
		}
		for _, d := range p.Deny {
			seen[proposalItemKey(session.ProposalKindDeny, strings.TrimSpace(d))] = true
		}
		if p.NetworkMode != "" {
			seen[proposalItemKey(session.ProposalKindNetworkMode, strings.TrimSpace(p.NetworkMode))] = true
		}
		for _, pt := range p.AllowPorts {
			seen[proposalItemKey(session.ProposalKindAllowPort, strconv.Itoa(pt))] = true
		}
		for _, e := range p.EnvAllow {
			seen[proposalItemKey(session.ProposalKindEnvAllow, strings.TrimSpace(e))] = true
		}
		for _, u := range p.Unguard {
			seen[proposalItemKey(session.ProposalKindUnguard, strings.TrimSpace(u))] = true
		}
	}
	markProposal(&combined)

	for _, chip := range m.cfg.DetectedSuggestions {
		val := strings.TrimSpace(chip.Value)
		if val == "" {
			continue
		}
		key := proposalItemKey(chip.Kind, val)
		if chip.Source != "" {
			m.sourceByKey[key] = chip.Source
		}
		if r := strings.TrimSpace(chip.Reason); r != "" {
			m.reasonByKey[key] = r
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		switch chip.Kind {
		case session.ProposalKindCapability:
			combined.Capabilities = append(combined.Capabilities, val)
		case session.ProposalKindReadable:
			combined.Readable = append(combined.Readable, val)
		case session.ProposalKindWritable:
			combined.Writable = append(combined.Writable, val)
		case session.ProposalKindDeny:
			combined.Deny = append(combined.Deny, val)
		case session.ProposalKindNetworkMode:
			if combined.NetworkMode == "" {
				combined.NetworkMode = val
			}
		case session.ProposalKindAllowPort:
			if port, err := strconv.Atoi(val); err == nil && port > 0 {
				combined.AllowPorts = append(combined.AllowPorts, port)
			}
		case session.ProposalKindEnvAllow:
			combined.EnvAllow = append(combined.EnvAllow, val)
		case session.ProposalKindUnguard:
			combined.Unguard = append(combined.Unguard, val)
		case session.ProposalKindNewCapability, session.ProposalKindMatchRule, session.ProposalKindDefaultAgent:
			// Not sourced from zero-LLM suggestion chips.
		}
	}

	opts := session.ValidateOptions{
		AllowPresetFork:      m.cfg.AllowPresetFork,
		AllowProfileSettings: m.cfg.AllowProfileSettings,
		ActiveGuards:         m.cfg.ActiveGuards,
	}
	m.validated = session.ValidateProposal(combined, m.scope, m.cfg.Config, m.cfg.ProfileName, m.cfg.PathVars, opts)

	// Collapse duplicate attach rows for newly created capabilities into one
	// atomic `[ ] Create & attach capability: <name> [global def + <scope>]` row.
	newCapNames := map[string]bool{}
	for _, it := range m.validated.Items {
		if it.Kind == session.ProposalKindNewCapability && it.Status != session.Blocked {
			newCapNames[it.Value] = true
		}
	}

	var newCapItems, sandboxItems, profileItems []tui.ListItem
	grantsW, _ := m.grantsPaneDims(m.width, max(m.height-5, 2))
	titleMaxW := max(grantsW-18, 12)
	for _, it := range m.validated.Items {
		if it.Kind == session.ProposalKindCapability && newCapNames[it.Value] {
			continue
		}
		key := proposalItemKey(it.Kind, it.Value)
		title := formatItemTitle(it, titleMaxW)
		badge := formatItemBadge(it, m.sourceByKey[key], grantsW)
		desc := formatItemDesc(it)

		selected := it.Status == session.SelectableChecked && !it.HighAccess
		if prev, ok := m.userToggles[key]; ok && it.Status != session.Blocked {
			selected = prev
		}
		locked := it.Status == session.Blocked
		if locked {
			selected = false
		}

		li := tui.ListItem{
			ID:          key,
			Title:       title,
			Description: desc,
			Badge:       badge,
			Checkable:   true,
			Selected:    selected,
			Locked:      locked,
			SearchText:  string(it.Kind) + " " + it.Value + " " + badge + " " + desc,
			Meta:        checklistItemMeta{Item: it},
		}
		switch it.Kind {
		case session.ProposalKindNewCapability:
			newCapItems = append(newCapItems, li)
		case session.ProposalKindMatchRule, session.ProposalKindDefaultAgent:
			profileItems = append(profileItems, li)
		case session.ProposalKindCapability, session.ProposalKindReadable, session.ProposalKindWritable,
			session.ProposalKindDeny, session.ProposalKindNetworkMode, session.ProposalKindAllowPort,
			session.ProposalKindEnvAllow, session.ProposalKindUnguard:
			sandboxItems = append(sandboxItems, li)
		}
	}

	groupCount := 0
	for _, g := range [][]tui.ListItem{newCapItems, sandboxItems, profileItems} {
		if len(g) > 0 {
			groupCount++
		}
	}
	items := make([]tui.ListItem, 0, len(newCapItems)+len(sandboxItems)+len(profileItems)+groupCount)
	appendGroup := func(id, header string, grp []tui.ListItem) {
		if len(grp) == 0 {
			return
		}
		if groupCount > 1 {
			items = append(items, tui.ListItem{
				ID:            "hdr:" + id,
				Title:         "── " + header,
				NonSelectable: true,
			})
		}
		items = append(items, grp...)
	}
	appendGroup("new_caps", "New Capabilities", newCapItems)
	appendGroup("sandbox", "Sandbox & Paths", sandboxItems)
	appendGroup("profile", "Profile Settings", profileItems)
	m.checklist.SetItems(items)
	m.syncChecklistSize()
}

func formatItemTitle(it session.ValidatedProposalItem, maxW int) string {
	val := it.Value
	switch it.Kind {
	case session.ProposalKindNewCapability:
		return "+ tool: " + val
	case session.ProposalKindMatchRule:
		return "match: " + tui.MiddleEllipsizePath(val, maxW)
	case session.ProposalKindDefaultAgent:
		return "agent: " + val
	case session.ProposalKindReadable, session.ProposalKindWritable, session.ProposalKindDeny:
		val = tui.MiddleEllipsizePath(val, maxW)
	case session.ProposalKindCapability, session.ProposalKindNetworkMode, session.ProposalKindAllowPort, session.ProposalKindEnvAllow, session.ProposalKindUnguard:
	}
	return fmt.Sprintf("%s: %s", kindLabel(it.Kind), val)
}

func kindLabel(k session.ProposalItemKind) string {
	switch k {
	case session.ProposalKindCapability:
		return "tool"
	case session.ProposalKindReadable:
		return "read"
	case session.ProposalKindWritable:
		return "write"
	case session.ProposalKindDeny:
		return "deny"
	case session.ProposalKindNetworkMode:
		return "network"
	case session.ProposalKindAllowPort:
		return "port"
	case session.ProposalKindEnvAllow:
		return "env"
	case session.ProposalKindUnguard:
		return "unguard"
	default:
		return string(k)
	}
}

func formatItemBadge(it session.ValidatedProposalItem, source string, paneW int) string {
	var parts []string
	if it.Kind == session.ProposalKindNewCapability && it.Status != session.Blocked {
		parts = append(parts, "+global")
	}
	switch source {
	case "eperm":
		parts = append(parts, "EPERM")
	case "detected":
		parts = append(parts, "Detected")
	}
	switch it.Status {
	case session.Blocked:
		parts = append(parts, "Blocked")
	case session.SelectableUnchecked:
		if it.HighAccess {
			if it.Kind == session.ProposalKindNewCapability && paneW < 64 {
				parts = append(parts, "High")
			} else {
				parts = append(parts, "High Access")
			}
		}
	case session.SelectableChecked:
	}
	if it.RequiresPresetFork {
		parts = append(parts, "Preset Fork")
	}
	return strings.Join(parts, " · ")
}

func formatItemDesc(it session.ValidatedProposalItem) string {
	var out []string
	if it.Status == session.Blocked && it.BlockReason != "" {
		out = append(out, "Blocked: "+tui.SanitizeText(it.BlockReason))
	}
	if it.Kind == session.ProposalKindNewCapability && it.NewCapability != nil {
		var rules []string
		if len(it.NewCapability.Writable) > 0 {
			rules = append(rules, "write:"+strings.Join(it.NewCapability.Writable, ","))
		}
		if len(it.NewCapability.Readable) > 0 {
			rules = append(rules, "read:"+strings.Join(it.NewCapability.Readable, ","))
		}
		if len(it.NewCapability.Deny) > 0 {
			rules = append(rules, "deny:"+strings.Join(it.NewCapability.Deny, ","))
		}
		if len(it.NewCapability.EnvAllow) > 0 {
			rules = append(rules, "env:"+strings.Join(it.NewCapability.EnvAllow, ","))
		}
		if len(rules) > 0 {
			out = append(out, tui.SanitizeText(strings.Join(rules, "  ")))
		}
	}
	if it.Warning != "" {
		out = append(out, "Note: "+tui.SanitizeText(it.Warning))
	}
	if it.RequiresPresetFork {
		out = append(out, "Detaches profile from named sandbox preset into an inline sandbox copy")
	}
	return strings.Join(out, " | ")
}

func (m *Model) startYubiKeyUnlock(storeName, storePath string) (Model, tea.Cmd) {
	unlockFn := m.cfg.UnlockStore
	if unlockFn == nil || strings.TrimSpace(storePath) == "" {
		return *m, nil
	}
	title := "Unlocking Secrets"
	if strings.TrimSpace(storeName) != "" {
		title = "Unlocking " + tui.SanitizeText(storeName)
	}
	m.ykStoreName = storeName
	m.ykStorePath = storePath
	m.ykActive = true
	m.errMsg = ""
	m.infoMsg = ""
	m.ykModal = yubikey.NewModal(m.theme, title, yubikey.DefaultTouchWaitMsg)
	m.ykModal.SetSize(m.width, m.height)
	m.ykSess = yubikey.Start(context.Background(), func(ctx context.Context, ui *plugin.ClientUI) error {
		return unlockFn(secrets.WithClientUI(ctx, ui), storePath)
	})
	return *m, m.ykSess.WaitCmd()
}

func (m *Model) dismissYubiKeyModal(infoMsg string) {
	restored := m.ykPending
	m.ykPending = ""
	m.ykActive = false
	m.ykSess = nil
	m.ykStoreName = ""
	m.ykStorePath = ""
	m.ykModal.Reset()
	if restored != "" {
		m.mode = modePrompt
		m.promptInput.SetValue(restored)
		m.promptInput.CursorEnd()
		m.promptInput.Focus()
	}
	if infoMsg != "" {
		m.infoMsg = infoMsg
	}
}

// View renders the permission assistant cleanly within width x height.
func (m Model) View() string {
	w := max(m.width, 20)
	h := max(m.height, 8)
	if m.ykActive {
		modal := m.ykModal
		modal.SetSize(w, h)
		return lipgloss.Place(w, h, lipgloss.Center, lipgloss.Center, modal.View(w, h))
	}

	lines, footerLines, bodyH := m.computeChrome(w, h)
	var bodyLines []string
	switch {
	case w >= 96:
		// Option A Wide: Responsive Split-Pane (Conversation left ~58%, Proposed Grants right ~42%).
		leftW := max((w-3)*58/100, 32)
		rightW := max(w-3-leftW, 24)
		leftLines := m.renderChatPane(leftW, bodyH)
		rightLines := m.renderGrantsPane(rightW, bodyH)
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			leftBlock := zone.Mark(m.zonePrefix+"chat-pane", padLinesToBlock(leftLines, leftW, bodyH))
			rightBlock := zone.Mark(m.zonePrefix+"grants-pane", padLinesToBlock(rightLines, rightW, bodyH))
			divLines := make([]string, bodyH)
			sep := " " + m.theme.Muted.Render("│") + " "
			for i := range divLines {
				divLines[i] = sep
			}
			joined := lipgloss.JoinHorizontal(lipgloss.Top, leftBlock, strings.Join(divLines, "\n"), rightBlock)
			bodyLines = strings.Split(joined, "\n")
		} else {
			bodyLines = tui.RenderSplitPane(m.theme, leftLines, rightLines, leftW, rightW, bodyH)
		}
	case w >= 60:
		// Option A Medium: Clean Stacked (Conversation above, Proposed Grants below).
		chatH, grantsH := m.stackedPaneHeights(bodyH)
		chatLines := m.renderChatPane(w, chatH)
		grantLines := m.renderGrantsPane(w, grantsH)
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			bodyLines = append(bodyLines, strings.Split(zone.Mark(m.zonePrefix+"chat-pane", padLinesToBlock(chatLines, w, chatH)), "\n")...)
			bodyLines = append(bodyLines, strings.Split(zone.Mark(m.zonePrefix+"grants-pane", padLinesToBlock(grantLines, w, grantsH)), "\n")...)
		} else {
			bodyLines = append(bodyLines, chatLines...)
			bodyLines = append(bodyLines, grantLines...)
		}
	default:
		// Option A Narrow (<60 cols, e.g. 40x12): Tabbed [Chat] / Grants (N).
		chatActive := m.mode != modeChecklist
		visCount := m.visibleGrantCount()
		var pillHints []string
		if visCount > 0 {
			pillHints = []string{"(Tab)"}
		}
		pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
			Names:  []string{"Chat", fmt.Sprintf("Grants (%d)", visCount)},
			Active: boolToInt(!chatActive),
			Hints:  pillHints,
		}, w)
		bodyLines = append(bodyLines, pills)
		innerH := max(bodyH-1, 1)
		if chatActive {
			chatLines := m.renderChatPane(w, innerH)
			if zone.DefaultManager != nil && m.zonePrefix != "" {
				bodyLines = append(bodyLines, strings.Split(zone.Mark(m.zonePrefix+"chat-pane", padLinesToBlock(chatLines, w, innerH)), "\n")...)
			} else {
				bodyLines = append(bodyLines, chatLines...)
			}
		} else {
			grantLines := m.renderGrantsPane(w, innerH)
			if zone.DefaultManager != nil && m.zonePrefix != "" {
				bodyLines = append(bodyLines, strings.Split(zone.Mark(m.zonePrefix+"grants-pane", padLinesToBlock(grantLines, w, innerH)), "\n")...)
			} else {
				bodyLines = append(bodyLines, grantLines...)
			}
		}
	}
	lines = append(lines, bodyLines...)

	for len(lines) < h-len(footerLines) {
		lines = append(lines, "")
	}
	if len(lines) > h-len(footerLines) {
		lines = lines[:max(h-len(footerLines), 0)]
	}
	lines = append(lines, footerLines...)

	// Final width clamp to guarantee zero overflow at 40x12.
	for i, l := range lines {
		if lipgloss.Width(l) > w {
			lines[i] = tui.Truncate(l, w)
		}
	}
	return strings.Join(lines, "\n")
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func padLinesToBlock(lines []string, w, h int) string {
	out := make([]string, h)
	for i := range h {
		var l string
		if i < len(lines) {
			l = lines[i]
		}
		lw := lipgloss.Width(l)
		if lw > w {
			l = tui.Truncate(l, w)
		} else if lw < w {
			l += strings.Repeat(" ", w-lw)
		}
		out[i] = l
	}
	return strings.Join(out, "\n")
}

func (m Model) computeChrome(w, h int) (topLines, footerLines []string, bodyH int) {
	topLines = m.renderTopChrome(w, h)
	footerLines = m.renderFooterLines(w)
	bodyH = max(h-len(topLines)-len(footerLines), 2)
	return topLines, footerLines, bodyH
}

func (m Model) renderTopChrome(w, h int) []string {
	var lines []string

	if !m.cfg.Embedded {
		title := "Ask Agent · Permissions"
		if m.cfg.Harness != "" && w >= 50 {
			title += " (" + tui.SanitizeText(m.cfg.Harness) + ")"
		}
		lines = append(lines, tui.RenderHeading(m.theme, title, w)...)
	}

	allowed := m.effectiveAllowedScopes()
	var scopeText string
	switch {
	case m.cfg.LockScope:
		scopeText = fmt.Sprintf("Scope: %s (profile-locked)", m.scope)
	case len(allowed) <= 1:
		scopeText = fmt.Sprintf("Scope: %s", m.scope)
	default:
		scopeHint := "s"
		if m.mode == modePrompt {
			scopeHint = "Ctrl+S"
		}
		scopeText = fmt.Sprintf("Scope (%s): %s", scopeHint, formatScopeChoices(m.scope, allowed))
	}
	if m.cfg.ProfileName != "" && !m.cfg.Embedded {
		scopeText += " · Profile: " + tui.SanitizeText(m.cfg.ProfileName)
	}
	if m.cfg.Session != nil {
		switch m.cfg.Session.WarmState() {
		case agentquery.WarmIdle:
		case agentquery.WarmWarming:
			scopeText += " · warming " + tui.SanitizeText(m.cfg.Harness) + "…"
		case agentquery.WarmReady:
			scopeText += " · ready"
		}
	}
	lines = append(lines, m.theme.Muted.Render(tui.Truncate(scopeText, w)))

	switch {
	case m.mode == modeAirGapConfirm:
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Message: fmt.Sprintf("Profile uses network: none. Allow one-shot query to %s?", tui.SanitizeText(m.airGapTarget)),
			Hint:    "y:allow  n:cancel",
		}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	case m.errMsg != "":
		hint := ""
		if m.lastDiag != nil {
			hint = "Ctrl+O:details"
			if m.mode == modeChecklist {
				hint = "d:details"
			}
		}
		b := tui.Banner{
			Level:   tui.BannerError,
			Message: m.errMsg,
			Hint:    hint,
		}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	case m.infoMsg != "":
		b := tui.Banner{
			Level:   tui.BannerInfo,
			Message: m.infoMsg,
		}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	}

	if len(m.outOfScope) > 0 {
		note := strings.Join(m.outOfScope, "; ")
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Message: "Out of scope: " + note,
		}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	}

	if m.showDetails && m.lastDiag != nil {
		lines = append(lines, m.renderDiagDrawer(w)...)
	}
	if h >= 14 {
		lines = append(lines, "")
	}
	return lines
}

func promptMaxHeight(chatH int) int {
	switch {
	case chatH < 8:
		return 1
	case chatH < 14:
		return 3
	default:
		return 4
	}
}

func isOnLastVisualLine(ta textarea.Model) bool {
	if ta.Line() < ta.LineCount()-1 {
		return false
	}
	li := ta.LineInfo()
	return li.RowOffset >= li.Height-1
}

func (m *Model) syncPromptSize() {
	chatW, chatH := m.chatPaneBounds(max(m.width, 20), max(m.height, 8))
	m.promptInput.MaxHeight = promptMaxHeight(chatH)
	m.promptInput.SetWidth(max(chatW, 12))
}

func (m Model) chatPaneBounds(w, h int) (chatW, chatH int) {
	_, _, bodyH := m.computeChrome(w, h)
	switch {
	case w >= 96:
		chatW = max((w-3)*58/100, 32)
		chatH = bodyH
	case w >= 60:
		chatW = w
		chatH, _ = m.stackedPaneHeights(bodyH)
	default:
		chatW = w
		chatH = max(bodyH-1, 1)
	}
	return chatW, chatH
}

func (m Model) buildPromptLines(w, h int) []string {
	if m.inFlight {
		spin := spinFrames[m.spinFrame%len(spinFrames)]
		elapsed := max(int(time.Since(m.askStarted).Seconds()), 0)
		stage := ""
		if m.cfg.Session != nil {
			stage = m.cfg.Session.Live().Stage
		}
		waitLine := fmt.Sprintf("%s Asking %s (%ds)", spin, tui.SanitizeText(m.cfg.Harness), elapsed)
		if stage != "" {
			waitLine += " — " + tui.SanitizeText(stage)
		} else {
			waitLine += "..."
		}
		return []string{m.theme.StatusInfo.Render(tui.Truncate(waitLine, w))}
	}
	pi := m.promptInput
	pi.MaxHeight = promptMaxHeight(h)
	pi.SetWidth(max(w, 12))
	rawLines := strings.Split(pi.View(), "\n")
	for len(rawLines) > 1 && strings.TrimSpace(tui.StripANSI(rawLines[len(rawLines)-1])) == "" {
		rawLines = rawLines[:len(rawLines)-1]
	}
	lines := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		pv := tui.Truncate(rl, w)
		if m.mode == modePrompt {
			lines = append(lines, pv)
		} else {
			lines = append(lines, m.theme.Muted.Render(pv))
		}
	}
	if len(lines) == 0 {
		return []string{""}
	}
	return lines
}

// chatPaneLayoutWithInput computes the shared vertical line budget inside a
// chat pane of height chatH for an input block of inputH lines so View(),
// chatPaneDims(), and renderChatPane() stay synchronized.
func chatPaneLayoutWithInput(chatH, inputH int) (headerH, gapH, transcriptH int) {
	if chatH >= 4 {
		headerH = 1
	}
	if chatH >= 6 {
		gapH = 1
	}
	inputH = max(inputH, 1)
	transcriptH = max(chatH-headerH-gapH-inputH, 0)
	return headerH, gapH, transcriptH
}

func (m Model) chatPaneDims() (chatW, chatH, transcriptH int) {
	w := max(m.width, 20)
	h := max(m.height, 8)
	chatW, chatH = m.chatPaneBounds(w, h)
	inputLines := m.buildPromptLines(chatW, chatH)
	_, _, transcriptH = chatPaneLayoutWithInput(chatH, len(inputLines))
	return chatW, chatH, transcriptH
}

func (m Model) clampChatScroll(target int) int {
	if target <= 0 {
		return 0
	}
	chatW, _, transcriptH := m.chatPaneDims()
	logLines := m.buildTranscriptLines(chatW)
	maxScroll := max(len(logLines)-transcriptH, 0)
	return min(target, maxScroll)
}

func (m Model) renderChatPane(w, h int) []string {
	logLines := m.buildTranscriptLines(w)
	inputLines := m.buildPromptLines(w, h)
	headerH, _, transcriptH := chatPaneLayoutWithInput(h, len(inputLines))

	var out []string
	if headerH > 0 {
		hint := ""
		if len(logLines) > transcriptH && transcriptH > 0 {
			maxScroll := len(logLines) - transcriptH
			scroll := min(max(m.chatScroll, 0), maxScroll)
			above := maxScroll - scroll
			switch {
			case w >= 42 && scroll > 0:
				hint = fmt.Sprintf("↑%d ↓%d · Scroll/PgUp", above, scroll)
			case w >= 38 && above > 0:
				hint = fmt.Sprintf("↑%d · Scroll/PgUp", above)
			case w >= 28:
				hint = "↑↓ Scroll"
			}
		} else if (m.mode == modePrompt || m.inFlight) && w >= 38 {
			hint = "PgUp/PgDn"
		}
		sub := tui.RenderSubheadingWithRight(m.theme, "Conversation", hint, w)
		if len(sub) > 1 {
			sub = sub[:1]
		}
		out = append(out, sub...)
	}

	if transcriptH > 0 {
		if len(logLines) > transcriptH {
			if len(m.turns) == 0 && !m.inFlight {
				logLines = logLines[:transcriptH]
			} else {
				maxScroll := len(logLines) - transcriptH
				scroll := min(max(m.chatScroll, 0), maxScroll)
				start := maxScroll - scroll
				logLines = logLines[start : start+transcriptH]
			}
		}
		out = append(out, logLines...)
	}
	targetBeforeInput := max(h-len(inputLines), len(out))
	for len(out) < targetBeforeInput {
		out = append(out, "")
	}
	out = append(out, inputLines...)
	if len(out) > h {
		out = out[:h]
	}
	return out
}

func (m Model) buildTranscriptLines(w int) []string {
	var lines []string
	harnessLabel := tui.SanitizeText(m.cfg.Harness)
	if harnessLabel == "" {
		harnessLabel = "agent"
	}

	if len(m.turns) == 0 && !m.inFlight {
		hint := "Describe what tools or folders you need, or press Tab to review suggestions."
		for _, wl := range tui.WrapPathOrText(hint, w, w) {
			lines = append(lines, m.theme.Muted.Render(wl))
		}
		return lines
	}

	for i, t := range m.turns {
		userPrefix := "You: "
		for i, wl := range tui.WrapPathOrText(tui.SanitizeText(t.User), max(w-len(userPrefix), 8), w) {
			if i == 0 {
				lines = append(lines, m.theme.Cursor.Render(userPrefix)+m.theme.Text.Render(wl))
			} else {
				lines = append(lines, m.theme.Text.Render("  "+wl))
			}
		}
		for _, tc := range t.Tools {
			mark := "✓"
			st := m.theme.StatusOK
			if tc.Status != "ok" {
				mark = "!"
				st = m.theme.StatusWarn
			}
			lines = append(lines, st.Render(tui.Truncate(fmt.Sprintf("  %s %s", mark, tui.SanitizeText(tc.Name)), w)))
		}
		if t.Err != "" {
			for _, wl := range tui.WrapPathOrText("Error: "+tui.SanitizeText(t.Err), w, w) {
				lines = append(lines, m.theme.StatusErr.Render(wl))
			}
		} else if t.Assistant != "" {
			lines = append(lines, renderAssistantMarkdown(m.theme, harnessLabel, t.Assistant, w, false)...)
		}
		if i < len(m.turns)-1 || m.inFlight {
			lines = append(lines, "")
		}
	}

	// Render live streaming turn when inFlight.
	if m.inFlight {
		if m.activeUser != "" {
			userPrefix := "You: "
			for i, wl := range tui.WrapPathOrText(tui.SanitizeText(m.activeUser), max(w-len(userPrefix), 8), w) {
				if i == 0 {
					lines = append(lines, m.theme.Cursor.Render(userPrefix)+m.theme.Text.Render(wl))
				} else {
					lines = append(lines, m.theme.Text.Render("  "+wl))
				}
			}
		}
		var live agentquery.LiveSnapshot
		if m.cfg.Session != nil {
			live = m.cfg.Session.Live()
		}
		spin := spinFrames[m.spinFrame%len(spinFrames)]
		for _, tc := range live.Tools {
			switch tc.Status {
			case "ok":
				lines = append(lines, m.theme.StatusOK.Render(tui.Truncate("  ✓ "+tui.SanitizeText(tc.Name), w)))
			case "error":
				lines = append(lines, m.theme.StatusErr.Render(tui.Truncate("  ! "+tui.SanitizeText(tc.Name), w)))
			default:
				lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("  "+spin+" "+tui.SanitizeText(tc.Name)+"...", w)))
			}
		}
		if liveText := strings.TrimSpace(live.Text); liveText != "" {
			lines = append(lines, renderAssistantMarkdown(m.theme, harnessLabel, liveText, w, true)...)
		} else if live.Stage != "" {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  "+spin+" "+tui.SanitizeText(live.Stage), w)))
		}
	}
	return lines
}

func (m Model) renderGrantsPane(w, h int) []string {
	var out []string
	visCount := m.visibleGrantCount()
	if h >= 2 {
		title := fmt.Sprintf("Proposed Grants (%d)", visCount)
		hint := "Tab:focus"
		if m.mode == modeChecklist {
			hint = "Space:toggle"
		}
		// Gate visibility against the widest focus hint so toggling focus never
		// wraps the subheading onto two lines at narrow widths.
		if visCount == 0 || lipgloss.Width("▎ "+title)+2+lipgloss.Width("Space:toggle") > w {
			hint = ""
		}
		sub := tui.RenderSubheadingWithRight(m.theme, title, hint, w)
		if len(sub) > 1 {
			sub = sub[:1]
		}
		out = append(out, sub...)
	}
	detailH := min(4, max(h-len(out)-3, 0))
	if detailH < 2 {
		detailH = 0
	}
	detailLines := m.renderSelectedGrantDetail(w, detailH)
	listH := max(h-len(out)-len(detailLines), 1)
	cl := m.checklist
	cl.SetSize(w, listH)
	cl.HideCursor = m.mode != modeChecklist
	listView := cl.View()
	if listView != "" {
		for _, ll := range strings.Split(listView, "\n") {
			if len(out) < h-len(detailLines) {
				out = append(out, tui.Truncate(ll, w))
			}
		}
	}
	for len(out) < h-len(detailLines) {
		out = append(out, "")
	}
	out = append(out, detailLines...)
	if len(out) > h {
		out = out[:h]
	}
	return out
}

func (m Model) renderSelectedGrantDetail(w, maxH int) []string {
	if maxH < 2 || m.visibleGrantCount() == 0 {
		return nil
	}
	sel, ok := m.checklist.SelectedItem()
	if !ok || sel.NonSelectable {
		return nil
	}
	meta, isMeta := sel.Meta.(checklistItemMeta)
	if !isMeta {
		return nil
	}
	it := meta.Item
	desc := formatItemDesc(it)
	if desc == "" {
		desc = m.reasonByKey[proposalItemKey(it.Kind, it.Value)]
	}
	if desc == "" {
		return nil
	}

	out := make([]string, 0, maxH)
	out = append(out, m.theme.Muted.Render(strings.Repeat("─", max(w, 1))))

	var head string
	switch it.Kind {
	case session.ProposalKindNewCapability:
		sc := string(m.scope)
		if sc == "" {
			sc = string(session.ScopeSession)
		}
		head = fmt.Sprintf("New tool %s (global + %s · High Access)", tui.SanitizeText(it.Value), sc)
	default:
		head = fmt.Sprintf("%s: %s", kindLabel(it.Kind), tui.SanitizeText(it.Value))
	}
	out = append(out, m.theme.Title.Render(tui.Truncate(head, w)))

	if len(out) < maxH {
		st := m.theme.StatusInfo
		if it.Status == session.Blocked {
			st = m.theme.StatusErr
		} else if it.Warning != "" || it.RequiresPresetFork {
			st = m.theme.StatusWarn
		}
		for _, wl := range tui.WrapPathOrText(desc, w, w) {
			if len(out) >= maxH {
				break
			}
			out = append(out, st.Render(tui.Truncate(wl, w)))
		}
	}
	// Lock detail box to exact maxH rows so moving across items with
	// descriptions never shifts the checklist height or bottom divider.
	for len(out) < maxH {
		out = append(out, "")
	}
	if len(out) > maxH {
		out = out[:maxH]
	}
	return out
}

func (m Model) renderDiagDrawer(w int) []string {
	d := m.lastDiag
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Query Details (redacted)", w)...)
	meta := fmt.Sprintf("harness=%s exit=%d dur=%s tools=%d",
		tui.SanitizeText(d.Harness), d.ExitCode, d.Duration.Round(time.Millisecond), len(d.ToolCalls))
	out = append(out, m.theme.Muted.Render(tui.Truncate(meta, w)))
	if len(d.ToolCalls) > 0 {
		var calls []string
		for _, tc := range d.ToolCalls {
			calls = append(calls, fmt.Sprintf("%s(%s)", tui.SanitizeText(tc.Name), tui.SanitizeText(tc.Status)))
		}
		out = append(out, m.theme.Muted.Render(tui.Truncate("calls: "+strings.Join(calls, ", "), w)))
	}
	if strings.TrimSpace(d.StderrTail) != "" {
		tail := tui.SanitizeText(strings.TrimSpace(d.StderrTail))
		out = append(out, m.theme.Muted.Render(tui.Truncate("stderr: "+tail, w)))
	}
	return out
}

func (m Model) renderFooterLines(w int) []string {
	if m.cfg.Embedded {
		return nil
	}
	return strings.Split(m.renderFooter(w), "\n")
}

func (m Model) renderFooter(w int) string {
	var hints []string
	narrow := w < 50
	switch {
	case m.mode == modeAirGapConfirm:
		hints = []string{"y:allow", "n:cancel", "esc:back"}
	case m.inFlight:
		hints = []string{"esc:cancel"}
		if m.lastDiag != nil {
			hints = append(hints, "ctrl+o:details")
		}
	case m.mode == modePrompt:
		if narrow {
			hints = []string{"Ent:ask"}
			if m.visibleGrantCount() > 0 {
				hints = append(hints, "Tab:grants")
			}
			if !m.cfg.Embedded {
				hints = append(hints, "Esc:back")
			}
		} else {
			hints = []string{"enter:ask"}
			if m.visibleGrantCount() > 0 {
				hints = append(hints, "tab:checklist")
			}
			if !m.scopeLocked() {
				hints = append(hints, "ctrl+s:scope")
			}
			if m.lastDiag != nil {
				hints = append(hints, "ctrl+o:details")
			}
			if !m.cfg.Embedded {
				hints = append(hints, "esc:back")
			}
		}
	default:
		switch {
		case m.visibleGrantCount() == 0:
			hints = []string{"?:ask", "tab:ask"}
			if !m.scopeLocked() {
				hints = append(hints, "s:scope")
			}
			if m.lastDiag != nil {
				hints = append(hints, "d:details")
			}
			if !m.cfg.Embedded {
				hints = append(hints, "esc:close")
			}
		case narrow:
			hints = []string{"Spc:tog", "Ent:stage", "Tab:ask"}
			if !m.cfg.Embedded {
				hints = append(hints, "Esc:close")
			}
		default:
			hints = []string{"space:toggle", "enter:stage"}
			if !m.scopeLocked() {
				hints = append(hints, "s:scope")
			}
			hints = append(hints, "/:filter", "tab:ask")
			if m.lastDiag != nil {
				hints = append(hints, "d:details")
			}
			if !m.cfg.Embedded {
				hints = append(hints, "esc:close")
			}
		}
	}
	return tui.RenderKeyHints(m.theme, strings.Join(hints, "  "), w)
}

func formatScopeChoices(active session.Scope, allowed []session.Scope) string {
	scopes := allowed
	if len(scopes) == 0 {
		scopes = defaultAllowedScopes
	}
	parts := make([]string, len(scopes))
	for i, s := range scopes {
		if s == active {
			parts[i] = "[" + string(s) + "]"
		} else {
			parts[i] = string(s)
		}
	}
	return strings.Join(parts, " · ")
}
