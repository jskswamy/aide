// Package convsearch implements the shared BubbleTea v2 Launchpad & Switch
// sub-model used by standalone `aide`, `aide resume`, `aide session history`,
// and the in-session `Ctrl+]` quick menu.
package convsearch

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/pkg/conversation"
)

// LaunchKind classifies the user's chosen action from the Launchpad or Switch UI.
type LaunchKind int

const (
	// LaunchNew starts a clean-slate session (no handoff).
	LaunchNew LaunchKind = iota
	// LaunchResume natively resumes a conversation on the same assistant.
	LaunchResume
	// LaunchHandoff transfers conversation context into a different assistant.
	LaunchHandoff
	// LaunchSettings opens Chat-first `aide config` via Shift+O.
	LaunchSettings
)

// LaunchAction carries the validated target and launch mode emitted on SelectMsg.
type LaunchAction struct {
	Kind          LaunchKind
	TargetHarness string
	SourceHarness string
	SessionID     string
	Workspace     string
	SameDir       bool
}

// CurrentSessionEntry represents the live conversation pinned as Row 1 inside
// the in-session `Ctrl+]` Switch tab.
type CurrentSessionEntry struct {
	Harness          string
	SessionID        string
	Workspace        string
	Title            string
	FirstUserSnippet string
	LastTurnSnippet  string
	UpdatedAt        time.Time
}

// SelectMsg is emitted when the user confirms an action (new, resume, handoff, or settings).
type SelectMsg struct {
	Action  LaunchAction
	Entry   conversation.Session
	SameDir bool
}

// CloseMsg is emitted when the user dismisses convsearch at the top level.
type CloseMsg struct{}

// JumpDoneMsg is emitted after Switcher.Focus succeeds while convsearch is
// still mounted, signaling the host to exit (Launchpad) or close the overlay (Ctrl+]).
type JumpDoneMsg struct{}

// LoadSessionsFunc loads Gear 0 conversations across all eligible providers for
// the active profile.
type LoadSessionsFunc func(ctx context.Context) conversation.ListResult

// DiscoverPeersFunc discovers live aide session hosts for collision warnings.
type DiscoverPeersFunc func() ([]sessionctl.Meta, error)

// AskFunc executes a lazy assistant-ranked search against the selected targetHarness.
type AskFunc func(ctx context.Context, targetHarness, query string, entries []conversation.Session, airGapConsented bool) (agentquery.AskResult, error)

// Config configures a convsearch.Model instance.
type Config struct {
	Theme              tui.Theme
	ProfileName        string
	CurrentCWD         string
	HomeDir            string
	StateDir           string
	SelfPID            int
	Harness            string
	Standalone         bool
	Embedded           bool
	ShowNewRow         bool
	CurrentSession     *CurrentSessionEntry
	InitialCursor      int
	AvailableHarnesses []string
	DefaultHarness     string
	PinTargetHarness   bool
	LoadSessions       LoadSessionsFunc
	DiscoverPeers      DiscoverPeersFunc
	Switcher           mux.PaneSwitcher
	Session            *agentquery.Session
	AskFunc            AskFunc
	WarmFunc           func(targetHarness string) tea.Cmd
	LiveFunc           func() agentquery.LiveSnapshot
	LaunchPreview      func(targetHarness string) *status.Snapshot
	ValidateWorkspace  func(targetCWD string) (string, error)
	Width              int
	Height             int
}

type viewMode int

const (
	modeList viewMode = iota
	modeFilter
	modeAsk
	modeAirGapConfirm
	modeConfirm
)

type folderScope int

const (
	folderThis folderScope = iota
	folderAll
)

type whenFilter int

const (
	whenAny whenFilter = iota
	whenToday
	whenYesterday
	whenWeek
	whenMonth
)

func (wf whenFilter) label() string {
	switch wf {
	case whenToday:
		return "Today"
	case whenYesterday:
		return "Yesterday"
	case whenWeek:
		return "7d"
	case whenMonth:
		return "30d"
	default:
		return "Any"
	}
}

func matchesWhenFilter(updatedAt, now time.Time, wf whenFilter) bool {
	if wf == whenAny {
		return true
	}
	if updatedAt.IsZero() {
		return false
	}
	loc := now.Location()
	n := now.In(loc)
	u := updatedAt.In(loc)
	todayStart := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, loc)
	switch wf {
	case whenToday:
		return !u.Before(todayStart)
	case whenYesterday:
		yStart := todayStart.AddDate(0, 0, -1)
		return !u.Before(yStart) && u.Before(todayStart)
	case whenWeek:
		return !u.Before(todayStart.AddDate(0, 0, -6))
	case whenMonth:
		return !u.Before(todayStart.AddDate(0, 0, -29))
	default:
		return true
	}
}

type rowKind int

const (
	rowNew rowKind = iota
	rowCurrent
	rowSession
)

type listRow struct {
	kind             rowKind
	id               string
	zoneID           string
	entry            conversation.Session
	peer             *sessionctl.Meta
	jumpLoc          *mux.PaneLocation
	jumpMux          string
	missing          bool
	hName            string
	crossDir         bool
	folderTag        string
	tildeWS          string
	shortDir         string
	timeStatic       string
	userText         string
	replyText        string
	matchText        string
	replyPfx         string
	replyPfxW        int
	hasDistinctReply bool
	replyIsUser      bool
}

type cachedCleanSnippets struct {
	rawTitle         string
	rawFirst         string
	rawLast          string
	userText         string
	replyText        string
	hasDistinctReply bool
}

var nextRowsRev atomic.Uint64

type initLoadMsg struct{}

// IsAsyncMsg reports whether msg is an internal asynchronous convsearch message
// that must be routed back to convsearch even when its host tab is inactive.
func IsAsyncMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case initLoadMsg, localLoadedMsg, panesLoadedMsg, peersRefreshedMsg, jumpResultMsg,
		askDoneMsg, spinTickMsg, previewsWarmedMsg,
		yubikey.PromptMsg, yubikey.EventMsg, yubikey.DoneMsg:
		return true
	default:
		return false
	}
}

type panesLoadedMsg struct {
	seq   uint64
	panes map[string]mux.PaneLocation
	err   error
}

type peersRefreshedMsg struct {
	seq   uint64
	peers []sessionctl.Meta
}

type jumpResultMsg struct {
	seq     uint64
	peerPID int
	paneID  string
	muxName string
	action  LaunchAction
	entry   conversation.Session
	sameDir bool
	err     error
}

type ykAskOutcome struct {
	mu  sync.Mutex
	res agentquery.AskResult
	err error
	ran bool
}

type previewsWarmedMsg struct {
	snaps map[string]*status.Snapshot
}

type localLoadedMsg struct {
	seq      uint64
	res      conversation.ListResult
	peers    []sessionctl.Meta
	wsExists map[string]bool
}

type askDoneMsg struct {
	seq uint64
	res agentquery.AskResult
	err error
}

type spinTickMsg struct {
	seq uint64
}

var spinFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// Model is the shared BubbleTea v2 Launchpad & Switch sub-model.
type Model struct {
	cfg            Config
	theme          tui.Theme
	mode           viewMode
	width          int
	height         int
	loaded         bool
	allSessions    []conversation.Session
	scannedHarness int
	skippedHarness map[string]string
	warnings       map[string]string
	truncated      bool
	peers          []sessionctl.Meta
	wsExists       map[string]bool
	livePanes      map[string]mux.PaneLocation
	panesLoaded    bool
	panesSeq       uint64
	peersSeq       uint64
	cancelPanesFn  context.CancelFunc
	verifyLiveFn   func(sessionctl.Meta) bool

	ykModal           yubikey.Modal
	ykVisible         bool
	ykSess            *yubikey.Session
	ykResult          *ykAskOutcome
	askUnlockedStores map[string]bool

	availableHarnesses []string
	defaultHarness     string
	newTargetIdx       int
	cardOverrideIdx    int
	previewCache       map[string]*status.Snapshot

	folderScope          folderScope
	liveOnly             bool
	whenFilter           whenFilter
	folderUserToggled    bool
	filterHarness        string // "" means All
	lastFilterHarness    string // remembered for constant-width toggle display
	filteredSessionCount int

	filterInput textinput.Model
	askInput    textarea.Model
	rows        []listRow
	cursor      int
	scrollY     int

	showStatus    bool
	statusScrollY int

	initialCursorApplied bool
	userMovedCursor      bool

	rankedMatches []agentquery.ConversationMatch
	matchReason   map[string]string
	lastAskQuery  string
	askNotes      string

	inFlight          bool
	localPending      bool
	askQueuedForLocal bool
	askSeq            uint64
	askStarted        time.Time
	askFromNewRow     bool
	askTargetHarness  string
	localSeq          uint64
	spinFrame         int
	cancelAskFn       context.CancelFunc
	cancelLocalFn     context.CancelFunc
	jumpSeq           uint64
	jumpPending       bool
	cancelJumpFn      context.CancelFunc
	pendingPrompt     string
	airGapTarget      string
	airGapConsent     bool

	confirmAction LaunchAction
	confirmEntry  conversation.Session
	confirmSame   bool
	confirmPeer   *sessionctl.Meta

	lastDiag    *agentquery.HelperDiag
	showDetails bool
	errMsg      string
	infoMsg     string

	canonPaths              map[string]string
	canonCurrentCWD         string
	canonCurrentRepoRoot    string
	currentCWDWT            string
	tildeCurrentCWD         string
	cleanSnippets           map[string]cachedCleanSnippets
	cachedHarnessChoices    []string
	cachedChoicesSessionLen int
	rowsRev                 uint64
	lastRankedIdx           int
	geomCache               *feedGeomCache
}

// New constructs a convsearch.Model. Call EnsureLoaded() or Init() to trigger
// lazy Gear 0 discovery and async OpenCode hydration.
func New(cfg Config) Model {
	tui.EnsureZoneManager()
	w := cfg.Width
	if w <= 0 {
		w = 80
	}
	h := cfg.Height
	if h <= 0 {
		h = 20
	}

	fi := textinput.New()
	fi.Prompt = "/ "
	fi.Placeholder = "filter conversations..."
	cfg.Theme.ApplyTextInputStyles(&fi)

	ai := textarea.New()
	ai.ShowLineNumbers = false
	ai.EndOfBufferCharacter = ' '
	ai.DynamicHeight = true
	ai.MinHeight = 1
	ai.MaxHeight = 3
	ai.CharLimit = 0
	ai.KeyMap.InsertNewline.SetEnabled(false)
	ai.SetPromptFunc(2, func(info textarea.PromptInfo) string {
		if info.LineNumber == 0 {
			return "? "
		}
		return "  "
	})
	ai.Placeholder = "describe a conversation to find…"
	cfg.Theme.ApplyTextAreaStyles(&ai)

	avail := normalizeHarnesses(cfg.AvailableHarnesses)
	defH := strings.TrimSpace(cfg.DefaultHarness)
	if defH == "" {
		defH = strings.TrimSpace(cfg.Harness)
	}
	if len(avail) == 0 && defH != "" {
		avail = []string{defH}
	}
	if defH == "" && len(avail) > 0 {
		defH = avail[0]
	}
	targetIdx := 0
	if defH != "" {
		if idx := slices.Index(avail, defH); idx >= 0 {
			targetIdx = idx
		}
	}

	fScope := folderAll
	if strings.TrimSpace(cfg.CurrentCWD) != "" {
		fScope = folderThis
	}

	cardOverrideIdx := -1
	if cfg.PinTargetHarness {
		cardOverrideIdx = targetIdx
	}

	theme := tui.ResolveViewTheme(cfg.Theme)
	m := Model{
		cfg:                cfg,
		theme:              theme,
		mode:               modeList,
		width:              w,
		height:             h,
		skippedHarness:     map[string]string{},
		wsExists:           map[string]bool{},
		livePanes:          map[string]mux.PaneLocation{},
		verifyLiveFn:       sessionctl.VerifyLive,
		ykModal:            yubikey.NewModal(theme, "Unlocking Secrets", yubikey.DefaultTouchWaitMsg),
		availableHarnesses: avail,
		defaultHarness:     defH,
		newTargetIdx:       targetIdx,
		cardOverrideIdx:    cardOverrideIdx,
		previewCache:       map[string]*status.Snapshot{},
		folderScope:        fScope,
		lastFilterHarness:  defH,
		filterInput:        fi,
		askInput:           ai,
		matchReason:        map[string]string{},
		canonPaths:         make(map[string]string, 32),
		cleanSnippets:      make(map[string]cachedCleanSnippets, 64),
		lastRankedIdx:      -1,
		geomCache:          &feedGeomCache{},
	}
	m.canonCurrentCWD = m.canonPath(cfg.CurrentCWD)
	m.canonCurrentRepoRoot = m.canonRepoRoot(cfg.CurrentCWD)
	_, m.currentCWDWT = workspaceParts(cfg.CurrentCWD, cfg.HomeDir)
	m.tildeCurrentCWD = fsutil.Tilde(cfg.CurrentCWD, cfg.HomeDir)
	m.cachedHarnessChoices = m.computeFilterHarnessChoices()
	m.cachedChoicesSessionLen = 0
	m.ensurePreviewCached(m.targetHarness())
	m.SetSize(w, h)
	m.rebuildList()
	if m.cfg.LoadSessions == nil {
		m.applyInitialCursor()
	}
	m.ensurePreviewCached(m.targetHarness())
	return m
}

func normalizeHarnesses(in []string) []string {
	var out []string
	seen := make(map[string]bool, len(in))
	for _, h := range in {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	return out
}

// Init satisfies tea.Model and triggers initial Gear 0 load on the live model.
func (m Model) Init() tea.Cmd {
	return func() tea.Msg { return initLoadMsg{} }
}

// EnsureLoaded schedules one-time async Gear 0 conversation discovery off the
// UI thread. Safe to call repeatedly.
func (m *Model) EnsureLoaded() tea.Cmd {
	if m.loaded {
		return nil
	}
	m.loaded = true

	var cmds []tea.Cmd
	if m.cfg.LoadSessions != nil || m.cfg.DiscoverPeers != nil || m.cfg.StateDir != "" {
		m.localSeq++
		seq := m.localSeq
		m.localPending = true
		ctx, cancel := context.WithCancel(context.Background())
		m.cancelLocalFn = cancel
		loadSessions := m.cfg.LoadSessions
		discoverPeers := m.cfg.DiscoverPeers
		stateDir := m.cfg.StateDir
		var extraWS string
		if m.cfg.CurrentSession != nil {
			extraWS = m.cfg.CurrentSession.Workspace
		}
		cmds = append(cmds, func() tea.Msg {
			defer cancel()
			var res conversation.ListResult
			if loadSessions != nil {
				res = loadSessions(ctx)
			}
			if ctx.Err() != nil {
				return localLoadedMsg{seq: seq}
			}
			var peers []sessionctl.Meta
			if discoverPeers != nil {
				if p, err := discoverPeers(); err == nil {
					peers = p
				}
			} else if stateDir != "" {
				if p, err := sessionctl.Discover(stateDir); err == nil {
					peers = p
				}
			}
			wsExists := probeCurrentWorkspace(extraWS)
			return localLoadedMsg{seq: seq, res: res, peers: peers, wsExists: wsExists}
		})
	} else {
		m.rebuildList()
		m.applyInitialCursor()
	}

	if m.cfg.LaunchPreview != nil && len(m.availableHarnesses) > 1 {
		var uncached []string
		for _, h := range m.availableHarnesses {
			if h != "" {
				if _, ok := m.previewCache[h]; !ok {
					uncached = append(uncached, h)
				}
			}
		}
		if len(uncached) > 0 {
			previewFn := m.cfg.LaunchPreview
			cmds = append(cmds, func() tea.Msg {
				snaps := make(map[string]*status.Snapshot, len(uncached))
				for _, h := range uncached {
					snaps[h] = previewFn(h)
				}
				return previewsWarmedMsg{snaps: snaps}
			})
		}
	}

	if paneCmd := m.startListLivePanes(); paneCmd != nil {
		cmds = append(cmds, paneCmd)
	}

	switch len(cmds) {
	case 0:
		return nil
	case 1:
		return cmds[0]
	default:
		return tea.Batch(cmds...)
	}
}

func (m *Model) startListLivePanes() tea.Cmd {
	if m.cfg.Switcher == nil {
		return nil
	}
	if m.cancelPanesFn != nil {
		m.cancelPanesFn()
		m.cancelPanesFn = nil
	}
	m.panesSeq++
	seq := m.panesSeq
	ctx, cancel := context.WithCancel(context.Background())
	m.cancelPanesFn = cancel
	switcher := m.cfg.Switcher
	return func() tea.Msg {
		defer cancel()
		panes, err := switcher.ListLive(ctx)
		if ctx.Err() != nil {
			return panesLoadedMsg{seq: seq, err: ctx.Err()}
		}
		return panesLoadedMsg{seq: seq, panes: panes, err: err}
	}
}

// RefreshLivePeers triggers a fresh async sessionctl.Discover and
// Switcher.ListLive pass without clearing loaded conversations (used when
// re-entering Ctrl+] -> 2 Switch).
func (m *Model) RefreshLivePeers() tea.Cmd {
	if !m.loaded {
		return m.EnsureLoaded()
	}
	var cmds []tea.Cmd
	if m.cfg.DiscoverPeers != nil || m.cfg.StateDir != "" {
		m.peersSeq++
		seq := m.peersSeq
		discoverPeers := m.cfg.DiscoverPeers
		stateDir := m.cfg.StateDir
		cmds = append(cmds, func() tea.Msg {
			var peers []sessionctl.Meta
			if discoverPeers != nil {
				if p, err := discoverPeers(); err == nil {
					peers = p
				}
			} else if stateDir != "" {
				if p, err := sessionctl.Discover(stateDir); err == nil {
					peers = p
				}
			}
			return peersRefreshedMsg{seq: seq, peers: peers}
		})
	}
	if paneCmd := m.startListLivePanes(); paneCmd != nil {
		cmds = append(cmds, paneCmd)
	}
	switch len(cmds) {
	case 0:
		return nil
	case 1:
		return cmds[0]
	default:
		return tea.Batch(cmds...)
	}
}

func probeCurrentWorkspace(ws string) map[string]bool {
	ws = strings.TrimSpace(ws)
	if ws == "" {
		return nil
	}
	info, err := os.Stat(ws)
	return map[string]bool{ws: err == nil && info.IsDir()}
}

// SetSize updates viewport dimensions and keeps the active row visible.
func (m *Model) SetSize(w, h int) {
	m.width = max(w, 20)
	m.height = max(h, 8)
	m.syncInputWidths()
	m.clampStatusScroll()
	if m.scrollY == 0 && m.notesAtTop() {
		return
	}
	m.ensureCursorVisible()
}

func (m *Model) syncInputWidths() {
	tui.FitTextInputWidth(&m.filterInput, m.omniboxInputWidth(m.width))
	_, _, bodyBudget := m.computeChrome(max(m.width, 20), max(m.height, 8))
	maxH := 3
	if bodyBudget < 10 {
		maxH = 1
	}
	m.askInput.MaxHeight = maxH
	m.askInput.SetWidth(max(m.width-2, 12))
}

// Loaded reports whether Gear 0 discovery has run.
func (m Model) Loaded() bool { return m.loaded }

// InFlight reports whether a Gear 1 Ask() query is running.
func (m Model) InFlight() bool { return m.inFlight }

// TargetHarness returns the currently selected Target Assistant name.
func (m Model) TargetHarness() string { return m.targetHarness() }

func (m Model) newTargetHarness() string {
	if len(m.availableHarnesses) == 0 {
		return cmp.Or(m.defaultHarness, m.cfg.Harness)
	}
	idx := min(max(m.newTargetIdx, 0), len(m.availableHarnesses)-1)
	return m.availableHarnesses[idx]
}

func (m Model) searchHarness() string {
	if !m.cfg.ShowNewRow && m.cardOverrideIdx >= 0 && len(m.availableHarnesses) > 0 {
		idx := min(max(m.cardOverrideIdx, 0), len(m.availableHarnesses)-1)
		return m.availableHarnesses[idx]
	}
	return cmp.Or(m.newTargetHarness(), m.defaultHarness, m.cfg.Harness)
}

func (m Model) liveSnapshot() agentquery.LiveSnapshot {
	if m.cfg.LiveFunc != nil {
		return m.cfg.LiveFunc()
	}
	if m.cfg.Session != nil {
		return m.cfg.Session.Live()
	}
	return agentquery.LiveSnapshot{}
}

func (m Model) activeCardRow() (listRow, bool) {
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		r := m.rows[m.cursor]
		if r.kind == rowSession || r.kind == rowCurrent {
			return r, true
		}
	}
	return listRow{}, false
}

func (m Model) targetHarness() string {
	if r, onCard := m.activeCardRow(); onCard {
		if m.cardOverrideIdx >= 0 && len(m.availableHarnesses) > 0 {
			idx := min(max(m.cardOverrideIdx, 0), len(m.availableHarnesses)-1)
			return m.availableHarnesses[idx]
		}
		if m.cfg.PinTargetHarness && len(m.availableHarnesses) == 0 {
			return cmp.Or(m.defaultHarness, m.cfg.Harness)
		}
		h := strings.TrimSpace(r.entry.Harness)
		if len(m.availableHarnesses) == 0 {
			if h != "" {
				return h
			}
			return cmp.Or(m.defaultHarness, m.cfg.Harness)
		}
		if slices.Contains(m.availableHarnesses, h) {
			return h
		}
		return m.newTargetHarness()
	}
	return m.newTargetHarness()
}

func (m Model) activeTargetSlotIdx() int {
	if len(m.availableHarnesses) == 0 {
		return 0
	}
	if th := m.targetHarness(); th != "" {
		if idx := slices.Index(m.availableHarnesses, th); idx >= 0 {
			return idx
		}
	}
	return min(max(m.newTargetIdx, 0), len(m.availableHarnesses)-1)
}

func (m *Model) ensurePreviewCached(target string) {
	if target == "" || m.cfg.LaunchPreview == nil {
		return
	}
	if _, cached := m.previewCache[target]; !cached {
		m.previewCache[target] = m.cfg.LaunchPreview(target)
	}
}

func (m *Model) resetCardOverride() {
	if !m.cfg.PinTargetHarness {
		m.cardOverrideIdx = -1
	}
	m.ensurePreviewCached(m.targetHarness())
}

func (m Model) starHarness() string {
	if m.cfg.CurrentSession != nil && strings.TrimSpace(m.cfg.CurrentSession.Harness) != "" {
		return strings.TrimSpace(m.cfg.CurrentSession.Harness)
	}
	return cmp.Or(m.defaultHarness, m.cfg.Harness)
}

func (m *Model) stepTarget(delta int) {
	if len(m.availableHarnesses) == 0 {
		return
	}
	m.setTargetIdx(m.activeTargetSlotIdx() + delta)
}

func (m *Model) setTargetIdx(idx int) {
	if len(m.availableHarnesses) == 0 {
		return
	}
	n := len(m.availableHarnesses)
	next := ((idx % n) + n) % n
	prevTarget := m.targetHarness()
	prevNewIdx := m.newTargetIdx
	if r, onCard := m.activeCardRow(); onCard {
		chosen := m.availableHarnesses[next]
		if !m.cfg.PinTargetHarness && chosen == strings.TrimSpace(r.entry.Harness) {
			m.cardOverrideIdx = -1
		} else {
			m.cardOverrideIdx = next
		}
		if m.cfg.PinTargetHarness {
			m.newTargetIdx = next
		}
	} else {
		m.newTargetIdx = next
		if m.cfg.PinTargetHarness {
			m.cardOverrideIdx = next
		}
	}
	target := m.targetHarness()
	m.ensurePreviewCached(target)
	if target == prevTarget {
		return
	}
	m.cancelJump()
	if m.inFlight && m.newTargetIdx != prevNewIdx && m.askTargetHarness != "" && m.askTargetHarness != m.searchHarness() {
		m.cancelAsk(true)
	}
	m.clampStatusScroll()
	m.ensureCursorVisible()
}

func (m Model) currentPreview() *status.Snapshot {
	target := m.targetHarness()
	if target == "" {
		return nil
	}
	return m.previewCache[target]
}

// HasActiveYubiKeyModal reports whether an inline YubiKey unlock modal is active.
func (m Model) HasActiveYubiKeyModal() bool {
	return m.ykVisible
}

// CancelAndDrainYubiKey cancels any active inline YubiKey session and waits up
// to yubikey.DefaultDrainTimeout for its background goroutine to exit.
func (m *Model) CancelAndDrainYubiKey() {
	sess := m.ykSess
	m.ykSess = nil
	m.ykResult = nil
	m.ykVisible = false
	m.ykModal.Reset()
	if sess != nil {
		sess.Cancel()
		sess.WaitDrain(yubikey.DefaultDrainTimeout)
	}
}

// IsCapturingInput reports whether convsearch is actively consuming keystrokes
// (YubiKey modal, filter input, assistant search prompt, air-gap consent, or continuation confirm).
func (m Model) IsCapturingInput() bool {
	return m.ykVisible || m.mode != modeList
}

// CanConsumeEnter reports whether pressing Enter should be handled by convsearch.
func (m Model) CanConsumeEnter() bool {
	if m.mode != modeList || m.showStatus {
		return true
	}
	return len(m.rows) > 0 && m.cursor >= 0 && m.cursor < len(m.rows)
}

// Cancel terminates any in-flight jump, search, local discovery, and OpenCode hydration contexts.
func (m *Model) Cancel() {
	m.cancelJump()
	m.cancelAsk(false)

	if m.cancelLocalFn != nil {
		m.cancelLocalFn()
		m.cancelLocalFn = nil
	}
	if m.cancelPanesFn != nil {
		m.cancelPanesFn()
		m.cancelPanesFn = nil
	}
	if m.localPending {
		m.localSeq++
		m.loaded = false
	}
	m.localPending = false
}

// CancelJump cancels any in-flight multiplexer pane Focus call and invalidates
// its pending result so a late jumpResultMsg cannot act after the user leaves.
func (m *Model) CancelJump() {
	m.cancelJump()
}

func (m *Model) cancelJump() {
	if m.cancelJumpFn != nil {
		m.cancelJumpFn()
		m.cancelJumpFn = nil
	}
	if m.jumpPending {
		m.jumpSeq++
		m.jumpPending = false
	}
}

func (m *Model) cancelAsk(restorePrompt bool) {
	if m.cancelAskFn != nil {
		m.cancelAskFn()
		m.cancelAskFn = nil
	}
	if m.inFlight {
		m.askSeq++
	}
	if restorePrompt && m.pendingPrompt != "" {
		m.askInput.SetValue(m.pendingPrompt)
	}
	m.inFlight = false
	m.askQueuedForLocal = false
	m.pendingPrompt = ""
	m.askTargetHarness = ""
	m.askUnlockedStores = nil
	m.airGapConsent = false
}

// CloseSession cancels in-flight queries, drains any active YubiKey session,
// and tears down any persistent helper worker, MCP socket, and copied ephemeral
// scratch credentials.
func (m *Model) CloseSession() {
	m.CancelAndDrainYubiKey()
	m.Cancel()
	if m.cfg.Session != nil {
		m.cfg.Session.Close()
	}
}

// HandleEsc unwinds one layer of state inside convsearch. Returns true when
// Esc was consumed internally, false when the parent should close/unwind.
func (m *Model) HandleEsc() bool {
	if m.ykVisible {
		if m.ykModal.HasRetryError() {
			m.ykVisible = false
			m.ykModal.Reset()
			m.inFlight = false
			m.pendingPrompt = ""
			m.askUnlockedStores = nil
			m.airGapConsent = false
			m.infoMsg = "Unlock cancelled"
			return true
		}
		if m.ykSess != nil {
			m.ykModal, _ = m.ykModal.Update(tea.KeyPressMsg{Code: tea.KeyEsc}, m.ykSess)
			return true
		}
		return true
	}
	if m.showDetails {
		m.showDetails = false
		return true
	}
	if m.showStatus {
		m.showStatus = false
		m.statusScrollY = 0
		return true
	}
	if m.mode == modeAirGapConfirm {
		m.mode = modeAsk
		if m.pendingPrompt != "" {
			m.askInput.SetValue(m.pendingPrompt)
		}
		m.pendingPrompt = ""
		m.airGapTarget = ""
		m.infoMsg = "Network override cancelled"
		m.askInput.Focus()
		return true
	}
	if m.jumpPending {
		m.cancelJump()
		m.infoMsg = "Jump cancelled"
		return true
	}
	if m.inFlight {
		m.cancelAsk(true)
		m.infoMsg = "Search cancelled"
		return true
	}
	if m.mode == modeConfirm {
		m.mode = modeList
		m.confirmPeer = nil
		return true
	}
	if m.mode == modeAsk {
		m.exitAskMode()
		return true
	}
	if m.mode == modeFilter {
		m.mode = modeList
		m.filterInput.Blur()
		return true
	}
	if m.filterInput.Value() != "" {
		m.filterInput.SetValue("")
		m.rebuildList()
		return true
	}
	if m.liveOnly || m.whenFilter != whenAny {
		m.liveOnly = false
		m.whenFilter = whenAny
		m.rebuildList()
		return true
	}
	if len(m.rankedMatches) > 0 || m.askNotes != "" {
		hadMatches := len(m.rankedMatches) > 0
		m.rankedMatches = nil
		m.matchReason = map[string]string{}
		m.lastAskQuery = ""
		m.askNotes = ""
		if hadMatches {
			m.infoMsg = "Cleared search ranking"
		} else {
			m.infoMsg = "Cleared assistant notes"
		}
		m.rebuildList()
		return true
	}
	return false
}

// Update handles BubbleTea messages for convsearch.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case initLoadMsg:
		return m, m.EnsureLoaded()

	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case localLoadedMsg:
		if msg.seq != m.localSeq {
			return m, nil
		}
		if m.cancelLocalFn != nil {
			m.cancelLocalFn()
			m.cancelLocalFn = nil
		}
		m.localPending = false
		m.scannedHarness += msg.res.ScannedProviders
		if m.skippedHarness == nil && len(msg.res.SkippedProviders) > 0 {
			m.skippedHarness = make(map[string]string, len(msg.res.SkippedProviders))
		}
		for k, v := range msg.res.SkippedProviders {
			m.skippedHarness[k] = v
		}
		if len(msg.res.Warnings) > 0 {
			if m.warnings == nil {
				m.warnings = make(map[string]string, len(msg.res.Warnings))
			}
			for k, v := range msg.res.Warnings {
				if clean := conversation.SanitizeControlChars(v); clean != "" {
					m.warnings[k] = clean
				}
			}
		}
		if msg.res.Truncated {
			m.truncated = true
		}
		m.peers = msg.peers
		m.mergeWSExists(msg.wsExists)
		if len(m.allSessions) == 0 {
			m.allSessions = slices.Clone(msg.res.Sessions)
		} else if len(msg.res.Sessions) > 0 {
			m.mergeSessions(msg.res.Sessions)
		}
		m.maybeAutoWidenFolder()
		m.rebuildList()
		m.applyInitialCursor()
		if m.askQueuedForLocal && m.inFlight && m.pendingPrompt != "" {
			m.askQueuedForLocal = false
			return m.startAsk(m.pendingPrompt)
		}
		return m, nil

	case panesLoadedMsg:
		if msg.seq != m.panesSeq {
			return m, nil
		}
		if m.cancelPanesFn != nil {
			m.cancelPanesFn()
			m.cancelPanesFn = nil
		}
		if msg.err == nil {
			m.livePanes = msg.panes
			if m.livePanes == nil {
				m.livePanes = map[string]mux.PaneLocation{}
			}
		} else {
			m.livePanes = map[string]mux.PaneLocation{}
		}
		m.panesLoaded = true
		m.rebuildList()
		return m, nil

	case peersRefreshedMsg:
		if msg.seq != m.peersSeq {
			return m, nil
		}
		m.peers = msg.peers
		m.rebuildList()
		return m, nil

	case jumpResultMsg:
		if !m.jumpPending || msg.seq != m.jumpSeq {
			return m, nil
		}
		if m.cancelJumpFn != nil {
			m.cancelJumpFn()
			m.cancelJumpFn = nil
		}
		m.jumpPending = false
		if msg.err == nil {
			m.cancelAsk(false)
			return m, func() tea.Msg { return JumpDoneMsg{} }
		}
		if errors.Is(msg.err, mux.ErrPartialFocus) {
			m.errMsg = fmt.Sprintf("Focus shifted partially in %s — check target pane before resuming", tui.SanitizeText(msg.muxName))
			m.infoMsg = ""
			return m, nil
		}
		if msg.paneID != "" {
			delete(m.livePanes, msg.paneID)
		}
		m.rebuildList()
		switch {
		case errors.Is(msg.err, mux.ErrPaneNotFound):
			m.infoMsg = "Pane is no longer open — resuming here"
		case errors.Is(msg.err, mux.ErrUnsupportedMux):
			m.infoMsg = fmt.Sprintf("Jump unavailable in %s — resuming here", tui.SanitizeText(msg.muxName))
		default:
			m.infoMsg = "Could not focus pane — resuming here"
		}
		m.errMsg = ""
		return m.proceedAfterJumpFallback(msg.action, msg.entry, msg.sameDir)

	case yubikey.PromptMsg:
		if m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		m.ykVisible = true
		m.ykModal.SetSize(max(m.width-4, 16), max(m.height/2, 8))
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		m.ykVisible = true
		m.ykModal.SetSize(max(m.width-4, 16), max(m.height/2, 8))
		m.ykModal.HandleEvent(msg.Event)
		return m, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.ykSess == nil || msg.Session != m.ykSess {
			return m, nil
		}
		wasCancelling := m.ykModal.Cancelling()
		m.ykSess = nil
		outcome := m.ykResult
		m.ykResult = nil
		var res agentquery.AskResult
		var ran bool
		if outcome != nil {
			outcome.mu.Lock()
			res = outcome.res
			ran = outcome.ran
			outcome.mu.Unlock()
		}
		if !wasCancelling && secrets.IsUnpluggedTokenError(msg.Err) {
			m.inFlight = false
			m.ykVisible = true
			m.ykModal.SetSize(max(m.width-4, 16), max(m.height/2, 8))
			m.ykModal.SetRetryError(msg.Err.Error())
			return m, nil
		}
		m.ykVisible = false
		m.ykModal.Reset()
		if wasCancelling || errors.Is(msg.Err, yubikey.ErrCancelled) || errors.Is(msg.Err, context.Canceled) {
			m.inFlight = false
			m.pendingPrompt = ""
			m.askTargetHarness = ""
			m.askUnlockedStores = nil
			m.airGapConsent = false
			m.infoMsg = "Unlock cancelled"
			return m, nil
		}
		if msg.Err != nil {
			seq := m.askSeq
			return m, func() tea.Msg { return askDoneMsg{seq: seq, res: res, err: msg.Err} }
		}
		if ran {
			seq := m.askSeq
			return m, func() tea.Msg { return askDoneMsg{seq: seq, res: res} }
		}
		if m.pendingPrompt != "" {
			return m.startAsk(m.pendingPrompt)
		}
		m.inFlight = false
		return m, nil

	case previewsWarmedMsg:
		if m.previewCache == nil {
			m.previewCache = make(map[string]*status.Snapshot, len(msg.snaps))
		}
		for h, snap := range msg.snaps {
			if _, exists := m.previewCache[h]; !exists {
				m.previewCache[h] = snap
			}
		}
		return m, nil

	case spinTickMsg:
		if !m.inFlight || msg.seq != m.askSeq {
			return m, nil
		}
		m.spinFrame = (m.spinFrame + 1) % len(spinFrames)
		return m, spinTickCmd(m.askSeq)

	case askDoneMsg:
		if msg.seq != m.askSeq {
			return m, nil
		}
		if m.cancelAskFn != nil {
			m.cancelAskFn()
			m.cancelAskFn = nil
		}
		usedTarget := cmp.Or(m.askTargetHarness, m.searchHarness(), "assistant")
		m.inFlight = false
		m.askTargetHarness = ""
		if msg.res.Diag != nil {
			diagCopy := *msg.res.Diag
			m.lastDiag = &diagCopy
		} else if m.cfg.Session != nil {
			if d := m.cfg.Session.LastDiag(); d != nil {
				m.lastDiag = d
			}
		}
		if msg.err != nil {
			if isStoreLockedErr(msg.err) {
				storeKey := lockedStoreKey(msg.err)
				if !m.askUnlockedStores[storeKey] && m.pendingPrompt != "" {
					if m.askUnlockedStores == nil {
						m.askUnlockedStores = make(map[string]bool)
					}
					m.askUnlockedStores[storeKey] = true
					return m.startYubiKeyUnlock(m.pendingPrompt)
				}
			}
			m.airGapConsent = false
			if isDeadlineExceededErr(msg.err) {
				errText := fmt.Sprintf("Search with %s timed out — try a shorter query or switch assistant with ←/→", usedTarget)
				if m.lastDiag != nil {
					errText += " (d:details)"
				}
				m.errMsg = errText
			} else {
				m.errMsg = msg.err.Error()
			}
			m.infoMsg = ""
			if m.askNotes != "" {
				m.askNotes = ""
				m.bumpRowsRev()
			}
			m.mode = modeList
			m.askInput.Blur()
			return m, nil
		}
		m.airGapConsent = false
		if msg.res.NeedsAirGapConsent {
			m.mode = modeAirGapConfirm
			m.airGapTarget = msg.res.AirGapTarget
			m.askInput.Blur()
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		}
		m.errMsg = ""
		m.pendingPrompt = ""
		m.askUnlockedStores = nil
		m.mode = modeList
		m.askInput.Blur()
		m.askNotes = strings.TrimSpace(msg.res.Text)
		m.rankedMatches = slices.Clone(msg.res.Matches)
		m.matchReason = make(map[string]string, len(msg.res.Matches))
		for _, match := range msg.res.Matches {
			m.matchReason[sessionKey(match.Harness, match.SessionID)] = match.Reason
		}
		m.maybeAutoWidenForRankedMatches()
		m.rebuildList()
		switch {
		case len(m.rankedMatches) > 0:
			m.focusFirstSessionRow()
			if m.lastAskQuery == "" {
				m.infoMsg = fmt.Sprintf("Found %d matching conversation(s)", len(m.rankedMatches))
			} else {
				m.infoMsg = ""
			}
		case m.askNotes != "":
			m.scrollY = 0
			m.infoMsg = "No exact match selected — see assistant notes below (Esc to clear)"
		default:
			m.infoMsg = "No matching conversations found"
		}
		return m, nil

	case tea.MouseWheelMsg:
		if m.ykVisible {
			return m, nil
		}
		if m.mode == modeConfirm || m.mode == modeAirGapConfirm {
			return m, nil
		}
		switch msg.Button {
		case tea.MouseWheelUp:
			if m.showStatus {
				m.scrollStatusBy(-3)
			} else {
				m.scrollFeedLines(-3)
			}
		case tea.MouseWheelDown:
			if m.showStatus {
				m.scrollStatusBy(3)
			} else {
				m.scrollFeedLines(3)
			}
		default:
		}
		return m, nil

	case tea.MouseClickMsg:
		if m.ykVisible {
			return m, nil
		}
		return m.handleMouseClick(msg)

	case tea.KeyPressMsg:
		if m.ykVisible {
			return m.updateYubiKeyModal(msg)
		}
		return m.handleKey(msg)
	}

	if m.ykVisible {
		return m.updateYubiKeyModal(msg)
	}

	switch m.mode {
	case modeFilter:
		prev := m.filterInput.Value()
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(msg)
		m.applyFilterInputChange(prev)
		return m, cmd
	case modeAsk:
		var cmd tea.Cmd
		m.askInput, cmd = m.askInput.Update(msg)
		return m, cmd
	case modeList, modeAirGapConfirm, modeConfirm:
	}
	return m, nil
}

func (m *Model) applyFilterInputChange(prev string) {
	if m.filterInput.Value() == prev {
		return
	}
	m.cancelJump()
	m.rebuildList()
	if m.filterInput.Value() != "" && m.cursor == 0 && m.hasPinnedNewRow() {
		for i := 1; i < len(m.rows); i++ {
			if m.rows[i].kind == rowSession {
				m.setCursor(i)
				break
			}
		}
	}
}

func (m Model) handleMouseClick(mm tea.MouseClickMsg) (Model, tea.Cmd) {
	if m.mode == modeConfirm || m.mode == modeAirGapConfirm {
		return m, nil
	}
	if mm.Button != tea.MouseLeft || zone.DefaultManager == nil {
		return m, nil
	}
	for i := range m.availableHarnesses {
		if zone.Get(targetZoneID(i)).InBounds(mm) {
			m.setTargetIdx(i)
			return m, nil
		}
	}
	if m.mode == modeList && m.cfg.LaunchPreview != nil && zone.Get("cs-status").InBounds(mm) {
		m.toggleStatusDrawer()
		return m, nil
	}
	if zone.Get("cs-folder").InBounds(mm) {
		m.toggleFolder()
		return m, nil
	}
	if zone.Get("cs-filter").InBounds(mm) {
		m.cycleFilterHarness()
		return m, nil
	}
	if m.showStatus {
		return m, nil
	}
	if m.hasPinnedNewRow() && zone.Get(m.rows[0].zoneID).InBounds(mm) {
		wasSel := m.cursor == 0
		m.setCursor(0)
		if wasSel {
			return m.activateSelected()
		}
		return m, nil
	}
	fg := m.currentFeedGeom()
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	off := min(max(m.scrollY, 0), maxScroll)
	winEnd := off + fg.viewportH
	for idx := fg.firstItemIntersecting(off); idx < len(fg.items); idx++ {
		item := fg.items[idx]
		if item.start >= winEnd {
			break
		}
		if item.kind != feedItemCard || item.rowIdx < 0 || item.rowIdx >= len(m.rows) {
			continue
		}
		if zone.Get(m.rows[item.rowIdx].zoneID).InBounds(mm) {
			wasSel := m.cursor == item.rowIdx
			m.setCursor(item.rowIdx)
			if wasSel {
				return m.activateSelected()
			}
			return m, nil
		}
	}
	return m, nil
}

func (m Model) handleKey(km tea.KeyPressMsg) (Model, tea.Cmd) {
	if km.Code == tea.KeyEsc {
		if m.HandleEsc() {
			return m, nil
		}
		m.Cancel()
		if m.cfg.Standalone {
			return m, func() tea.Msg { return CloseMsg{} }
		}
		return m, nil
	}

	switch m.mode {
	case modeAirGapConfirm:
		switch strings.ToLower(km.String()) {
		case "y":
			m.airGapConsent = true
			m.mode = modeAsk
			prompt := m.pendingPrompt
			m.pendingPrompt = ""
			return m.startAsk(prompt)
		case "n":
			m.mode = modeAsk
			if m.pendingPrompt != "" {
				m.askInput.SetValue(m.pendingPrompt)
			}
			m.pendingPrompt = ""
			m.airGapTarget = ""
			m.infoMsg = "Network override cancelled"
			m.askInput.Focus()
			return m, nil
		}
		return m, nil

	case modeConfirm:
		switch strings.ToLower(km.String()) {
		case "enter", "y":
			action := m.confirmAction
			entry := m.confirmEntry
			sameDir := m.confirmSame
			m.mode = modeList
			m.confirmPeer = nil
			m.cancelAsk(false)
			return m, func() tea.Msg {
				return SelectMsg{Action: action, Entry: entry, SameDir: sameDir}
			}
		case "n":
			m.mode = modeList
			m.confirmPeer = nil
			return m, nil
		}
		return m, nil

	case modeFilter:
		switch km.String() {
		case "tab":
			m.mode = modeList
			m.filterInput.Blur()
			return m, nil
		case "up", "ctrl+p":
			m.moveCursor(-1)
			return m, nil
		case "down", "ctrl+n":
			m.moveCursor(1)
			return m, nil
		case "enter":
			m.mode = modeList
			m.filterInput.Blur()
			if len(m.rows) > 0 {
				return m.activateSelected()
			}
			return m, nil
		}
		prev := m.filterInput.Value()
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(km)
		m.applyFilterInputChange(prev)
		return m, cmd

	case modeAsk:
		switch km.String() {
		case "up", "ctrl+p":
			m.moveCursor(-1)
			return m, nil
		case "down", "ctrl+n":
			m.moveCursor(1)
			return m, nil
		case "enter":
			prompt := strings.TrimSpace(m.askInput.Value())
			if prompt == "" {
				m.exitAskMode()
				return m, nil
			}
			if !m.canAskLLM() {
				m.errMsg = "Assistant search is unavailable here; use / to filter locally"
				m.exitAskMode()
				return m, nil
			}
			m.lastAskQuery = prompt
			m.askInput.SetValue("")
			m.askUnlockedStores = nil
			return m.startAsk(prompt)
		}
		var cmd tea.Cmd
		m.askInput, cmd = m.askInput.Update(km)
		return m, cmd

	case modeList:
		switch km.String() {
		case "left", "h":
			m.stepTarget(-1)
			return m, nil
		case "right", "l":
			m.stepTarget(1)
			return m, nil
		case "i":
			if m.cfg.LaunchPreview != nil {
				m.toggleStatusDrawer()
			}
			return m, nil
		case "up", "k", "ctrl+p":
			if m.showStatus {
				m.scrollStatusBy(-1)
			} else {
				m.moveCursor(-1)
			}
			return m, nil
		case "down", "j", "ctrl+n":
			if m.showStatus {
				m.scrollStatusBy(1)
			} else {
				m.moveCursor(1)
			}
			return m, nil
		case "pgup", "ctrl+u":
			if m.showStatus {
				m.scrollStatusBy(-m.statusPageStep())
			} else {
				m.pageFeed(-1)
			}
			return m, nil
		case "pgdown", "ctrl+d":
			if m.showStatus {
				m.scrollStatusBy(m.statusPageStep())
			} else {
				m.pageFeed(1)
			}
			return m, nil
		case "home", "g":
			if m.showStatus {
				m.statusScrollY = 0
			} else {
				m.setCursor(0)
				m.scrollY = 0
			}
			return m, nil
		case "end", "G":
			if m.showStatus {
				m.scrollStatusToEnd()
			} else if len(m.rows) > 0 {
				m.setCursor(len(m.rows) - 1)
			}
			return m, nil
		case "f":
			m.showStatus = false
			m.statusScrollY = 0
			m.toggleFolder()
			return m, nil
		case "a":
			m.showStatus = false
			m.statusScrollY = 0
			m.cycleFilterHarness()
			return m, nil
		case "s":
			m.showStatus = false
			m.statusScrollY = 0
			m.toggleLiveOnly()
			return m, nil
		case "t":
			m.showStatus = false
			m.statusScrollY = 0
			m.cycleWhenFilter()
			return m, nil
		case "c":
			if m.hasNarrowFilters() {
				m.showStatus = false
				m.statusScrollY = 0
				m.clearNarrowFilters()
				return m, nil
			}
			return m, nil
		case "O":
			if !m.cfg.Embedded {
				m.cancelJump()
				m.cancelAsk(false)
				action := LaunchAction{
					Kind:          LaunchSettings,
					TargetHarness: m.targetHarness(),
					Workspace:     m.cfg.CurrentCWD,
					SameDir:       true,
				}
				return m, func() tea.Msg {
					return SelectMsg{Action: action}
				}
			}
			return m, nil
		case "/":
			m.cancelJump()
			m.showStatus = false
			m.statusScrollY = 0
			m.mode = modeFilter
			m.filterInput.Focus()
			return m, nil
		case "?":
			if !m.canAskLLM() {
				m.errMsg = "Assistant search is unavailable here; use / to filter locally"
				return m, nil
			}
			m.cancelJump()
			m.showStatus = false
			m.statusScrollY = 0
			m.askFromNewRow = m.hasPinnedNewRow() && m.cursor == 0
			m.mode = modeAsk
			m.errMsg = ""
			m.askInput.Focus()
			m.rebuildList()
			return m, m.warmCmd()
		case "d":
			if m.lastDiag != nil {
				m.showDetails = !m.showDetails
			}
			return m, nil
		case "enter":
			if m.showStatus {
				m.showStatus = false
				m.statusScrollY = 0
				return m, nil
			}
			return m.activateSelected()
		}
		return m, nil
	}
	return m, nil
}

func (m Model) emitLaunchNew() (Model, tea.Cmd) {
	action := LaunchAction{
		Kind:          LaunchNew,
		TargetHarness: m.newTargetHarness(),
		Workspace:     m.cfg.CurrentCWD,
		SameDir:       true,
	}
	return m, func() tea.Msg {
		return SelectMsg{Action: action, SameDir: true}
	}
}

func (m Model) activateSelected() (Model, tea.Cmd) {
	m.cancelJump()
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return m, nil
	}
	row := m.rows[m.cursor]
	target := m.targetHarness()

	switch row.kind {
	case rowNew:
		m.cancelAsk(false)
		return m.emitLaunchNew()

	case rowCurrent:
		cs := m.cfg.CurrentSession
		if cs == nil {
			return m, nil
		}
		if target == "" || target == cs.Harness {
			m.infoMsg = "Use ←/→ to pick a different assistant to continue this conversation"
			return m, nil
		}
		if !harness.IsValidSessionToken(cs.SessionID) {
			m.errMsg = fmt.Sprintf("Cannot resume invalid session ID %q", cs.SessionID)
			return m, nil
		}
		ws := cs.Workspace
		if m.cfg.ValidateWorkspace != nil && strings.TrimSpace(ws) != "" {
			canonWS, err := m.cfg.ValidateWorkspace(ws)
			if err != nil {
				m.errMsg = err.Error()
				return m, nil
			}
			ws = canonWS
		}
		sameDir := m.sameDirCWD(ws)
		entry := row.entry
		entry.Workspace = ws
		action := LaunchAction{
			Kind:          LaunchHandoff,
			TargetHarness: target,
			SourceHarness: cs.Harness,
			SessionID:     cs.SessionID,
			Workspace:     ws,
			SameDir:       sameDir,
		}
		m.cancelAsk(false)
		return m, func() tea.Msg {
			return SelectMsg{Action: action, Entry: entry, SameDir: sameDir}
		}

	case rowSession:
		entry := row.entry
		if !harness.IsValidSessionToken(entry.SessionID) {
			m.errMsg = fmt.Sprintf("Cannot resume invalid session ID %q", entry.SessionID)
			return m, nil
		}
		if d, ok := harness.Lookup(entry.Harness); !ok || !d.EligibleForProfile(m.cfg.ProfileName) {
			m.errMsg = fmt.Sprintf("Assistant %q is not eligible for profile %q", entry.Harness, m.cfg.ProfileName)
			return m, nil
		}
		ws := entry.Workspace
		if m.cfg.ValidateWorkspace != nil {
			canonWS, err := m.cfg.ValidateWorkspace(entry.Workspace)
			if err != nil {
				m.errMsg = err.Error()
				return m, nil
			}
			ws = canonWS
		}
		entry.Workspace = ws
		sameDir := m.sameDirCWD(ws)
		kind := LaunchResume
		if target != "" && target != entry.Harness {
			kind = LaunchHandoff
		}
		effTarget := target
		if effTarget == "" {
			effTarget = entry.Harness
		}
		action := LaunchAction{
			Kind:          kind,
			TargetHarness: effTarget,
			SourceHarness: entry.Harness,
			SessionID:     entry.SessionID,
			Workspace:     ws,
			SameDir:       sameDir,
		}
		if kind == LaunchResume && row.jumpLoc != nil && row.peer != nil && m.cfg.Switcher != nil {
			if !m.verifyLive(*row.peer) {
				m.evictDeadPeer(row.peer.PID, m.cfg.Switcher.PaneID(row.peer.Panes))
				m.infoMsg = "Session is no longer running — resuming here"
				m.errMsg = ""
				m.rebuildList()
			} else if exactPeer, loc, canJump := m.findExactLivePeer(entry); canJump {
				m.cancelJump()
				jumpCtx, cancelJump := context.WithCancel(context.Background())
				m.jumpSeq++
				seq := m.jumpSeq
				m.jumpPending = true
				m.cancelJumpFn = cancelJump
				switcher := m.cfg.Switcher
				paneID := loc.PaneID
				peerPID := exactPeer.PID
				muxName := switcher.Name()
				m.errMsg = ""
				m.infoMsg = ""
				return m, func() tea.Msg {
					err := switcher.Focus(jumpCtx, loc)
					return jumpResultMsg{
						seq:     seq,
						peerPID: peerPID,
						paneID:  paneID,
						muxName: muxName,
						action:  action,
						entry:   entry,
						sameDir: sameDir,
						err:     err,
					}
				}
			}
		}
		exactPeer, _, canJump := m.findExactLivePeer(entry)
		if kind == LaunchResume && exactPeer != nil && !canJump && m.cfg.Switcher == nil {
			if unsupported := unsupportedMuxName(exactPeer.Panes); unsupported != "" {
				m.infoMsg = fmt.Sprintf("Jump unavailable in %s — resuming here", unsupported)
			}
		}
		peer := m.findWorkspacePeerCollision(entry)
		if exactPeer != nil {
			peer = exactPeer
		}
		// Happy-path single-Enter launch (standalone native resume with no peer collision),
		// or embedded in-session same-dir Switch where modal.go renders its own single confirmation screen.
		if (sameDir && m.cfg.Embedded) || (kind == LaunchResume && peer == nil && m.cfg.Standalone) {
			m.cancelAsk(false)
			return m, func() tea.Msg {
				return SelectMsg{Action: action, Entry: entry, SameDir: sameDir}
			}
		}
		m.confirmAction = action
		m.confirmEntry = entry
		m.confirmSame = sameDir
		m.confirmPeer = peer
		m.showStatus = false
		m.statusScrollY = 0
		m.mode = modeConfirm
		m.errMsg = ""
		return m, nil
	}
	return m, nil
}

func (m Model) proceedAfterJumpFallback(action LaunchAction, entry conversation.Session, sameDir bool) (Model, tea.Cmd) {
	exactPeer, _, _ := m.findExactLivePeer(entry)
	peer := m.findWorkspacePeerCollision(entry)
	if exactPeer != nil {
		peer = exactPeer
	}
	if (sameDir && m.cfg.Embedded) || (action.Kind == LaunchResume && peer == nil && m.cfg.Standalone) {
		m.cancelAsk(false)
		return m, func() tea.Msg {
			return SelectMsg{Action: action, Entry: entry, SameDir: sameDir}
		}
	}
	m.confirmAction = action
	m.confirmEntry = entry
	m.confirmSame = sameDir
	m.confirmPeer = peer
	m.showStatus = false
	m.statusScrollY = 0
	m.mode = modeConfirm
	return m, nil
}

func unsupportedMuxName(p sessionctl.Panes) string {
	switch {
	case p.ZellijPane != "":
		return mux.MuxZellij
	case p.WeztermPane != "":
		return mux.MuxWezterm
	case p.KittyWindow != "":
		return mux.MuxKitty
	default:
		return ""
	}
}

func (m *Model) exitAskMode() {
	m.mode = modeList
	m.askInput.Blur()
	m.rebuildList()
	if m.askFromNewRow && m.hasPinnedNewRow() {
		m.cursor = 0
	}
	m.askFromNewRow = false
}

func (m *Model) toggleFolder() {
	if strings.TrimSpace(m.cfg.CurrentCWD) == "" {
		return
	}
	m.cancelJump()
	m.folderUserToggled = true
	if m.folderScope == folderThis {
		m.folderScope = folderAll
	} else {
		m.folderScope = folderThis
	}
	m.rebuildList()
}

func (m Model) hasNarrowFilters() bool {
	return m.filterHarness != "" || m.liveOnly || m.whenFilter != whenAny || strings.TrimSpace(m.filterInput.Value()) != ""
}

func (m *Model) toggleLiveOnly() {
	m.cancelJump()
	m.liveOnly = !m.liveOnly
	m.rebuildList()
}

func (m *Model) cycleWhenFilter() {
	m.cancelJump()
	switch m.whenFilter {
	case whenAny:
		m.whenFilter = whenToday
	case whenToday:
		m.whenFilter = whenYesterday
	case whenYesterday:
		m.whenFilter = whenWeek
	case whenWeek:
		m.whenFilter = whenMonth
	default:
		m.whenFilter = whenAny
	}
	m.rebuildList()
}

func (m *Model) clearNarrowFilters() {
	m.cancelJump()
	m.filterHarness = ""
	m.liveOnly = false
	m.whenFilter = whenAny
	m.filterInput.SetValue("")
	m.rebuildList()
}

func (m Model) filterHarnessChoices() []string {
	if m.cachedHarnessChoices != nil && m.cachedChoicesSessionLen == len(m.allSessions) {
		return m.cachedHarnessChoices
	}
	return m.computeFilterHarnessChoices()
}

func (m Model) computeFilterHarnessChoices() []string {
	seen := map[string]bool{}
	var out []string
	add := func(h string) {
		h = strings.TrimSpace(h)
		if h == "" || seen[h] {
			return
		}
		seen[h] = true
		out = append(out, h)
	}
	if len(m.allSessions) > 0 {
		present := make(map[string]bool, len(m.allSessions))
		for _, e := range m.allSessions {
			if h := strings.TrimSpace(e.Harness); h != "" {
				present[h] = true
			}
		}
		if present[strings.TrimSpace(m.defaultHarness)] {
			add(m.defaultHarness)
		}
		for _, h := range m.availableHarnesses {
			if present[strings.TrimSpace(h)] {
				add(h)
			}
		}
		for _, e := range m.allSessions {
			add(e.Harness)
		}
		return out
	}
	add(m.defaultHarness)
	for _, h := range m.availableHarnesses {
		add(h)
	}
	return out
}

func (m *Model) cycleFilterHarness() {
	choices := m.filterHarnessChoices()
	if len(choices) == 0 {
		return
	}
	m.cancelJump()
	if m.filterHarness == "" {
		m.filterHarness = choices[0]
		m.lastFilterHarness = choices[0]
	} else if idx := slices.Index(choices, m.filterHarness); idx >= 0 && idx+1 < len(choices) {
		m.filterHarness = choices[idx+1]
		m.lastFilterHarness = choices[idx+1]
	} else {
		m.filterHarness = ""
		m.lastFilterHarness = choices[0]
	}
	m.rebuildList()
}

func (m *Model) maybeAutoWidenFolder() {
	if m.folderUserToggled || m.folderScope != folderThis || m.canonCurrentCWD == "" {
		return
	}
	for _, e := range m.allSessions {
		if m.sameWorkspaceCWD(e.Workspace) {
			return
		}
	}
	if len(m.allSessions) > 0 {
		m.folderScope = folderAll
	}
}

func (m *Model) maybeAutoWidenForRankedMatches() {
	if len(m.rankedMatches) == 0 || m.folderScope != folderThis || m.canonCurrentCWD == "" {
		return
	}
	byKey := make(map[string]conversation.Session, len(m.allSessions))
	for _, e := range m.allSessions {
		byKey[sessionKey(e.Harness, e.SessionID)] = e
	}
	for _, rm := range m.rankedMatches {
		if e, ok := byKey[sessionKey(rm.Harness, rm.SessionID)]; ok {
			if m.sameWorkspaceCWD(e.Workspace) {
				return
			}
		}
	}
	m.folderScope = folderAll
}

func (m *Model) applyInitialCursor() {
	if m.initialCursorApplied || m.userMovedCursor {
		return
	}
	m.initialCursorApplied = true
	if m.cfg.InitialCursor > 0 && len(m.rows) > 0 {
		next := min(m.cfg.InitialCursor, len(m.rows)-1)
		if next != m.cursor {
			m.cursor = next
			m.resetCardOverride()
		}
		m.ensureCursorVisible()
	}
	m.ensurePreviewCached(m.targetHarness())
}

func (m *Model) focusFirstSessionRow() {
	for i, r := range m.rows {
		if r.kind == rowSession {
			m.setCursor(i)
			return
		}
	}
	m.setCursor(0)
}

func (m *Model) setCursor(idx int) {
	if len(m.rows) == 0 {
		m.cursor = 0
		m.scrollY = 0
		m.resetCardOverride()
		return
	}
	clamped := min(max(idx, 0), len(m.rows)-1)
	changed := clamped != m.cursor
	if changed {
		m.cancelJump()
		m.userMovedCursor = true
	}
	m.cursor = clamped
	if changed {
		m.resetCardOverride()
	}
	m.ensureCursorVisible()
}

func (m *Model) moveCursor(delta int) {
	if len(m.rows) == 0 {
		m.cursor = 0
		m.scrollY = 0
		return
	}
	fg := m.currentFeedGeom()
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	off := min(max(m.scrollY, 0), maxScroll)
	winEnd := off + fg.viewportH

	if m.cursor == 0 && m.hasPinnedNewRow() && off > 0 {
		if delta > 0 {
			if idx := m.findVisibleCardInWindow(fg, off, winEnd, true); idx >= 0 {
				m.setCursor(idx)
				return
			}
		} else if delta < 0 {
			m.cancelJump()
			m.scrollY = 0
			return
		}
	}
	if rng, ok := fg.rowRange(m.cursor); ok {
		if rng.end <= off || rng.start >= winEnd {
			if idx := m.findVisibleCardInWindow(fg, off, winEnd, delta > 0); idx >= 0 {
				m.setCursor(idx)
				return
			}
		}
	}
	m.setCursor(m.cursor + delta)
}

func (m *Model) toggleStatusDrawer() {
	if m.cfg.LaunchPreview == nil {
		return
	}
	m.cancelJump()
	m.showStatus = !m.showStatus
	m.statusScrollY = 0
}

func (m Model) statusPageStep() int {
	_, availLines := m.statusDrawerMetrics()
	return max(availLines-1, 1)
}

func (m *Model) clampStatusScroll() {
	totalLines, availLines := m.statusDrawerMetrics()
	maxScroll := max(totalLines-availLines, 0)
	m.statusScrollY = min(max(m.statusScrollY, 0), maxScroll)
}

func (m *Model) scrollStatusBy(delta int) {
	totalLines, availLines := m.statusDrawerMetrics()
	maxScroll := max(totalLines-availLines, 0)
	m.statusScrollY = min(max(m.statusScrollY+delta, 0), maxScroll)
}

func (m *Model) scrollStatusToEnd() {
	totalLines, availLines := m.statusDrawerMetrics()
	m.statusScrollY = max(totalLines-availLines, 0)
}

func (m Model) notesAtTop() bool {
	return m.inFlight || (m.askNotes != "" && m.lastRankedRowIndex() < 0)
}

func (m *Model) ensureCursorVisible() {
	if len(m.rows) == 0 {
		m.scrollY = 0
		return
	}
	if m.cursor == 0 && m.rows[0].kind == rowNew {
		m.scrollY = 0
		return
	}
	fg := m.currentFeedGeom()
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	off := min(max(m.scrollY, 0), maxScroll)
	if rng, ok := fg.rowRange(m.cursor); ok {
		switch {
		case rng.start < off, rng.end-rng.start > fg.viewportH:
			off = rng.start
		case rng.end > off+fg.viewportH:
			off = rng.end - fg.viewportH
		}
	}
	m.scrollY = min(max(off, 0), maxScroll)
}

func (m *Model) scrollFeedLines(delta int) {
	if len(m.rows) == 0 && m.askNotes == "" && !m.inFlight {
		m.scrollY = 0
		return
	}
	fg := m.currentFeedGeom()
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	if maxScroll <= 0 {
		m.scrollY = 0
		return
	}
	prevOff := min(max(m.scrollY, 0), maxScroll)
	m.scrollY = min(max(prevOff+delta, 0), maxScroll)
	if m.scrollY != prevOff {
		m.cancelJump()
	}
}

func (m *Model) pageFeed(dir int) {
	if len(m.rows) == 0 && m.askNotes == "" && !m.inFlight {
		m.scrollY = 0
		return
	}
	fg := m.currentFeedGeom()
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	if maxScroll <= 0 {
		if dir < 0 {
			m.setCursor(0)
		} else if dir > 0 && len(m.rows) > 0 {
			m.setCursor(len(m.rows) - 1)
		}
		return
	}
	step := max(fg.viewportH-1, 1)
	prevOff := min(max(m.scrollY, 0), maxScroll)
	nextOff := min(max(prevOff+dir*step, 0), maxScroll)
	if nextOff == prevOff {
		if dir < 0 {
			m.setCursor(0)
			m.scrollY = 0
		} else if dir > 0 && len(m.rows) > 0 {
			m.setCursor(len(m.rows) - 1)
		}
		return
	}
	m.cancelJump()
	m.scrollY = nextOff
	m.syncCursorToScrollWindow(fg, nextOff, dir > 0)
}

func (m Model) findVisibleCardInWindow(fg *feedGeom, off, winEnd int, first bool) int {
	startIdx := 0
	if m.hasPinnedNewRow() {
		startIdx = 1
	}
	if first {
		for i := startIdx; i < len(m.rows); i++ {
			if rng, ok := fg.rowRange(i); ok && rng.start >= off && rng.start < winEnd {
				return i
			}
		}
		for i := startIdx; i < len(m.rows); i++ {
			if rng, ok := fg.rowRange(i); ok && rng.end > off && rng.start < winEnd {
				return i
			}
		}
	} else {
		for i := len(m.rows) - 1; i >= startIdx; i-- {
			if rng, ok := fg.rowRange(i); ok && rng.end <= winEnd && rng.end > off {
				return i
			}
		}
		for i := len(m.rows) - 1; i >= startIdx; i-- {
			if rng, ok := fg.rowRange(i); ok && rng.end > off && rng.start < winEnd {
				return i
			}
		}
	}
	return -1
}

func (m *Model) syncCursorToScrollWindow(fg *feedGeom, off int, down bool) {
	if len(m.rows) == 0 {
		return
	}
	winEnd := off + fg.viewportH
	if down && off >= max(fg.totalLines-fg.viewportH, 0) && len(m.rows) > 0 {
		// Keep current cursor if still visible; otherwise advance into bottom window.
		if rng, ok := fg.rowRange(m.cursor); ok && rng.end > off && rng.start < winEnd {
			return
		}
	}
	if !down && off == 0 && m.notesAtTop() {
		return
	}
	if rng, ok := fg.rowRange(m.cursor); ok {
		if rng.start >= off && rng.end <= winEnd {
			return
		}
	}
	if m.rows[0].kind == rowNew && !down && off == 0 {
		return
	}
	if idx := m.findVisibleCardInWindow(fg, off, winEnd, down); idx >= 0 {
		changed := m.cursor != idx
		m.cursor = idx
		if changed {
			m.resetCardOverride()
		}
		m.userMovedCursor = true
	}
}

func (m Model) canAskLLM() bool {
	return m.cfg.AskFunc != nil || m.cfg.Session != nil
}

func (m Model) warmCmd() tea.Cmd {
	target := m.searchHarness()
	if m.cfg.WarmFunc != nil {
		return m.cfg.WarmFunc(target)
	}
	if sess := m.cfg.Session; sess != nil {
		return func() tea.Msg {
			_, _ = sess.Warm(context.Background())
			return nil
		}
	}
	return nil
}

func (m Model) startAsk(prompt string) (Model, tea.Cmd) {
	if m.cancelAskFn != nil {
		m.cancelAskFn()
		m.cancelAskFn = nil
	}
	m.askSeq++
	seq := m.askSeq
	m.inFlight = true
	m.askStarted = time.Now()
	m.pendingPrompt = prompt
	m.askTargetHarness = m.searchHarness()
	m.errMsg = ""
	m.infoMsg = ""
	if m.askNotes != "" {
		m.askNotes = ""
	}
	m.bumpRowsRev()
	m.spinFrame = 0
	m.scrollY = 0
	// Immediately return focus to the list so navigation & launching stay live.
	m.exitAskMode()
	if m.localPending {
		m.askQueuedForLocal = true
		return m, spinTickCmd(seq)
	}
	m.askQueuedForLocal = false

	ctx, cancel := context.WithCancel(context.Background())
	m.cancelAskFn = cancel

	target := m.askTargetHarness
	airGap := m.airGapConsent
	askFn := m.cfg.AskFunc
	sess := m.cfg.Session
	snapshot := slices.Clone(m.allSessions)

	askCmd := func() tea.Msg {
		defer cancel()
		if askFn != nil {
			res, err := askFn(ctx, target, prompt, snapshot, airGap)
			return askDoneMsg{seq: seq, res: res, err: err}
		}
		sess.SetSessions(snapshot)
		sess.SetAirGapConsented(airGap)
		res, err := sess.Ask(ctx, prompt)
		return askDoneMsg{seq: seq, res: res, err: err}
	}
	return m, tea.Batch(askCmd, spinTickCmd(seq))
}

func (m Model) updateYubiKeyModal(msg tea.Msg) (Model, tea.Cmd) {
	var (
		doRetry   bool
		doDismiss bool
		cmd       tea.Cmd
	)
	m.ykModal, cmd = m.ykModal.UpdateWithRetry(
		msg,
		m.ykSess,
		func() tea.Cmd {
			doRetry = true
			return nil
		},
		func() {
			doDismiss = true
		},
	)
	if doRetry {
		return m.startYubiKeyUnlock(m.pendingPrompt)
	}
	if doDismiss {
		m.ykVisible = false
		m.ykModal.Reset()
		m.inFlight = false
		m.pendingPrompt = ""
		m.askTargetHarness = ""
		m.askUnlockedStores = nil
		m.airGapConsent = false
		m.infoMsg = "Unlock cancelled"
		return m, nil
	}
	return m, cmd
}

func (m Model) startYubiKeyUnlock(prompt string) (Model, tea.Cmd) {
	m.CancelAndDrainYubiKey()
	if m.cancelAskFn != nil {
		m.cancelAskFn()
		m.cancelAskFn = nil
	}
	m.askSeq++
	m.inFlight = true
	m.pendingPrompt = prompt
	m.askStarted = time.Now()
	m.askTargetHarness = m.searchHarness()
	m.errMsg = ""
	m.infoMsg = ""
	m.ykVisible = true
	m.ykModal.Reset()
	m.ykModal.SetSize(max(m.width-4, 16), max(m.height/2, 8))

	target := m.askTargetHarness
	airGap := m.airGapConsent
	askFn := m.cfg.AskFunc
	sess := m.cfg.Session
	snapshot := slices.Clone(m.allSessions)
	outcome := &ykAskOutcome{}
	m.ykResult = outcome

	ykSess := yubikey.Start(context.Background(), func(sctx context.Context, ui *plugin.ClientUI) error {
		ctx := secrets.WithClientUI(sctx, ui)
		var (
			res agentquery.AskResult
			err error
		)
		if askFn != nil {
			res, err = askFn(ctx, target, prompt, snapshot, airGap)
		} else {
			sess.SetSessions(snapshot)
			sess.SetAirGapConsented(airGap)
			res, err = sess.Ask(ctx, prompt)
		}
		outcome.mu.Lock()
		outcome.res = res
		outcome.err = err
		outcome.ran = true
		outcome.mu.Unlock()
		return err
	})
	m.ykSess = ykSess
	return m, ykSess.WaitCmd()
}

func isStoreLockedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, secrets.ErrNoTTYPrompt) {
		return true
	}
	if secrets.IsPermanentStoreError(err) {
		return false
	}
	return secrets.IsUnpluggedTokenError(err)
}

func lockedStoreKey(err error) string {
	if err == nil {
		return ""
	}
	const prefix = `secret store "`
	msg := err.Error()
	if idx := strings.Index(msg, prefix); idx >= 0 {
		rest := msg[idx+len(prefix):]
		if end := strings.IndexByte(rest, '"'); end > 0 {
			return rest[:end]
		}
	}
	return "__default__"
}

func isDeadlineExceededErr(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		strings.Contains(strings.ToLower(err.Error()), "context deadline exceeded")
}

func spinTickCmd(seq uint64) tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg {
		return spinTickMsg{seq: seq}
	})
}

func (m *Model) mergeWSExists(extra map[string]bool) {
	if len(extra) == 0 {
		return
	}
	if m.wsExists == nil {
		m.wsExists = make(map[string]bool, len(extra))
	}
	for k, v := range extra {
		m.wsExists[k] = v
	}
}

func (m *Model) mergeSessions(extra []conversation.Session) {
	byKey := make(map[string]conversation.Session, len(m.allSessions)+len(extra))
	for _, e := range m.allSessions {
		byKey[sessionKey(e.Harness, e.SessionID)] = e
	}
	for _, e := range extra {
		k := sessionKey(e.Harness, e.SessionID)
		if prev, ok := byKey[k]; ok && !e.UpdatedAt.After(prev.UpdatedAt) {
			continue
		}
		byKey[k] = e
	}
	merged := make([]conversation.Session, 0, len(byKey))
	for _, e := range byKey {
		merged = append(merged, e)
	}
	slices.SortFunc(merged, func(a, b conversation.Session) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Harness, b.Harness); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	m.allSessions = merged
}

func (m *Model) bumpRowsRev() {
	m.rowsRev = nextRowsRev.Add(1)
}

func (m *Model) rebuildList() {
	var currentID string
	if m.cursor >= 0 && m.cursor < len(m.rows) {
		currentID = m.rows[m.cursor].id
	}

	m.cachedHarnessChoices = m.computeFilterHarnessChoices()
	m.cachedChoicesSessionLen = len(m.allSessions)
	choices := m.cachedHarnessChoices
	if m.filterHarness != "" && !slices.Contains(choices, m.filterHarness) {
		m.filterHarness = ""
	}
	if m.filterHarness == "" && len(choices) > 0 {
		m.lastFilterHarness = choices[0]
	}

	filtered := conversation.Filter(m.allSessions, m.filterInput.Value())
	if m.filterHarness != "" {
		scoped := make([]conversation.Session, 0, len(filtered))
		for _, e := range filtered {
			if strings.EqualFold(e.Harness, m.filterHarness) {
				scoped = append(scoped, e)
			}
		}
		filtered = scoped
	}
	if m.liveOnly || m.whenFilter != whenAny {
		now := time.Now()
		scoped := make([]conversation.Session, 0, len(filtered))
		for _, e := range filtered {
			if m.liveOnly {
				if exactPeer, _, _ := m.findExactLivePeer(e); exactPeer == nil {
					continue
				}
			}
			if !matchesWhenFilter(e.UpdatedAt, now, m.whenFilter) {
				continue
			}
			scoped = append(scoped, e)
		}
		filtered = scoped
	}
	if m.folderScope == folderThis && m.canonCurrentCWD != "" {
		scoped := make([]conversation.Session, 0, len(filtered))
		for _, e := range filtered {
			if m.matchesFolder(e.Workspace) {
				scoped = append(scoped, e)
			}
		}
		if len(scoped) > 0 || strings.TrimSpace(m.filterInput.Value()) == "" {
			filtered = scoped
		}
	}

	m.filteredSessionCount = len(filtered)

	// If ranked matches exist, narrow to the matched entries in ranked order
	// (Esc clears search ranking and restores the full list).
	if len(m.rankedMatches) > 0 {
		byKey := make(map[string]conversation.Session, len(filtered))
		for _, e := range filtered {
			byKey[sessionKey(e.Harness, e.SessionID)] = e
		}
		ordered := make([]conversation.Session, 0, len(m.rankedMatches))
		seen := make(map[string]bool, len(m.rankedMatches))
		for _, rm := range m.rankedMatches {
			k := sessionKey(rm.Harness, rm.SessionID)
			if e, ok := byKey[k]; ok && !seen[k] {
				ordered = append(ordered, e)
				seen[k] = true
			}
		}
		if len(ordered) > 0 {
			filtered = ordered
			m.filteredSessionCount = len(filtered)
		}
	}

	rows := make([]listRow, 0, len(filtered)+2)

	if m.cfg.ShowNewRow && m.mode != modeAsk {
		rows = append(rows, listRow{
			kind:   rowNew,
			id:     "new\x00",
			zoneID: rowZoneID(0),
		})
	}

	var curHarness, curSessionID string
	if cs := m.cfg.CurrentSession; cs != nil {
		curHarness = strings.TrimSpace(cs.Harness)
		curSessionID = strings.TrimSpace(cs.SessionID)
		curEntry := conversation.Session{
			Harness:          cs.Harness,
			SessionID:        cs.SessionID,
			Workspace:        cs.Workspace,
			Title:            cs.Title,
			FirstUserSnippet: cs.FirstUserSnippet,
			LastTurnSnippet:  cs.LastTurnSnippet,
			UpdatedAt:        cs.UpdatedAt,
		}
		if curHarness != "" && curSessionID != "" {
			for _, e := range m.allSessions {
				if strings.EqualFold(strings.TrimSpace(e.Harness), curHarness) && strings.TrimSpace(e.SessionID) == curSessionID {
					if (strings.TrimSpace(curEntry.Title) == "" || curEntry.Title == "Current conversation") && strings.TrimSpace(e.Title) != "" {
						curEntry.Title = e.Title
					}
					if strings.TrimSpace(curEntry.FirstUserSnippet) == "" {
						curEntry.FirstUserSnippet = e.FirstUserSnippet
					}
					if strings.TrimSpace(curEntry.LastTurnSnippet) == "" {
						curEntry.LastTurnSnippet = e.LastTurnSnippet
						curEntry.LastTurnRole = e.LastTurnRole
					} else if curEntry.LastTurnRole == "" {
						curEntry.LastTurnRole = e.LastTurnRole
					}
					if curEntry.UpdatedAt.IsZero() {
						curEntry.UpdatedAt = e.UpdatedAt
					}
					if strings.TrimSpace(curEntry.Workspace) == "" {
						curEntry.Workspace = e.Workspace
					}
					break
				}
			}
		}
		id := "current\x00" + cs.Harness + "\x00" + cs.SessionID
		rows = append(rows, m.buildConfiguredRow(len(rows), rowCurrent, id, curEntry, nil, nil, ""))
	}

	for _, e := range filtered {
		if curHarness != "" && curSessionID != "" &&
			strings.EqualFold(strings.TrimSpace(e.Harness), curHarness) &&
			strings.TrimSpace(e.SessionID) == curSessionID {
			continue
		}
		key := sessionKey(e.Harness, e.SessionID)
		exactPeer, loc, canJump := m.findExactLivePeer(e)
		var jumpLoc *mux.PaneLocation
		var jumpMux string
		if canJump && m.cfg.Switcher != nil {
			locCopy := loc
			jumpLoc = &locCopy
			jumpMux = m.cfg.Switcher.Name()
		}
		rows = append(rows, m.buildConfiguredRow(len(rows), rowSession, key, e, exactPeer, jumpLoc, jumpMux))
	}

	m.rows = rows
	m.lastRankedIdx = m.computeLastRankedRowIndex()
	m.bumpRowsRev()
	m.syncInputWidths()

	if currentID != "" {
		if idx := slices.IndexFunc(m.rows, func(r listRow) bool { return r.id == currentID }); idx >= 0 {
			m.cursor = idx
			m.ensurePreviewCached(m.targetHarness())
			m.ensureCursorVisible()
			return
		}
	}
	if len(m.rows) == 0 {
		m.cursor = 0
		m.scrollY = 0
		m.resetCardOverride()
		return
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.resetCardOverride()
	m.ensureCursorVisible()
}

func (m *Model) buildConfiguredRow(rowIdx int, kind rowKind, id string, entry conversation.Session, peer *sessionctl.Meta, jumpLoc *mux.PaneLocation, jumpMux string) listRow {
	hName := tui.SanitizeText(cmp.Or(strings.TrimSpace(entry.Harness), "assistant"))
	rawWS := strings.TrimSpace(entry.Workspace)
	sameAsCWD := rawWS != "" && m.canonCurrentCWD != "" && m.sameDirCWD(rawWS)
	crossDir := m.canonCurrentCWD != "" && rawWS != "" && !sameAsCWD
	missing := false
	if rawWS != "" && !sameAsCWD {
		if ok, seen := m.wsExists[rawWS]; seen && !ok {
			missing = true
		}
	}

	var tildeWS, shortDir, folderTag string
	if rawWS != "" {
		tildeWS = tui.SanitizeText(strings.TrimSpace(fsutil.Tilde(rawWS, m.cfg.HomeDir)))
		shortDir = shortFolderName(rawWS, m.cfg.HomeDir)
		folderTag = m.computeFolderTag(rawWS, sameAsCWD)
	}

	var timeStatic string
	switch {
	case kind == rowCurrent:
		timeStatic = "· active"
	case peer != nil:
		timeStatic = "· active in PID " + strconv.Itoa(peer.PID)
	}

	userText, replyText, hasDistinctReply := m.cleanedSnippets(id, entry)
	var matchText string
	if rawReason := m.matchReason[id]; rawReason != "" {
		matchText = cleanConversationText(rawReason)
	}
	replyIsUser := strings.EqualFold(strings.TrimSpace(entry.LastTurnRole), "user")
	var replyPfx string
	var replyPfxW int
	if hasDistinctReply {
		if replyIsUser {
			replyPfx = "Latest (you): "
			replyPfxW = 14
		} else {
			replyPfx = hName + ": "
			replyPfxW = lipgloss.Width(replyPfx)
		}
	}

	return listRow{
		kind:             kind,
		id:               id,
		zoneID:           rowZoneID(rowIdx),
		entry:            entry,
		peer:             peer,
		jumpLoc:          jumpLoc,
		jumpMux:          jumpMux,
		missing:          missing,
		hName:            hName,
		crossDir:         crossDir,
		folderTag:        folderTag,
		tildeWS:          tildeWS,
		shortDir:         shortDir,
		timeStatic:       timeStatic,
		userText:         userText,
		replyText:        replyText,
		matchText:        matchText,
		replyPfx:         replyPfx,
		replyPfxW:        replyPfxW,
		hasDistinctReply: hasDistinctReply,
		replyIsUser:      replyIsUser,
	}
}

func (m *Model) cleanedSnippets(id string, entry conversation.Session) (userText, replyText string, hasDistinctReply bool) {
	if m.cleanSnippets != nil {
		if c, ok := m.cleanSnippets[id]; ok &&
			c.rawTitle == entry.Title &&
			c.rawFirst == entry.FirstUserSnippet &&
			c.rawLast == entry.LastTurnSnippet {
			return c.userText, c.replyText, c.hasDistinctReply
		}
	}
	replyText = cleanConversationText(entry.LastTurnSnippet)
	userText = cleanConversationText(entry.FirstUserSnippet)
	if userText == "" || isUUIDLike(userText) {
		cleanTitle := strings.TrimSpace(reUUIDSuffix.ReplaceAllString(cleanConversationText(entry.Title), ""))
		switch {
		case cleanTitle != "" && !isUUIDLike(cleanTitle):
			userText = cleanTitle
		case replyText != "" && !isUUIDLike(replyText):
			userText = replyText
			replyText = ""
		default:
			userText = displaySessionTitle(entry.Title, "", "", entry.SessionID)
		}
	}
	hasDistinctReply = replyText != "" && replyText != userText
	if m.cleanSnippets == nil {
		m.cleanSnippets = make(map[string]cachedCleanSnippets, 64)
	}
	m.cleanSnippets[id] = cachedCleanSnippets{
		rawTitle:         entry.Title,
		rawFirst:         entry.FirstUserSnippet,
		rawLast:          entry.LastTurnSnippet,
		userText:         userText,
		replyText:        replyText,
		hasDistinctReply: hasDistinctReply,
	}
	return userText, replyText, hasDistinctReply
}

func (m *Model) computeFolderTag(entryWS string, sameAsCWD bool) string {
	if entryWS == "" {
		return ""
	}
	repoName, wtName := workspaceParts(entryWS, m.cfg.HomeDir)
	if m.folderScope == folderThis {
		if m.canonCurrentCWD == "" || sameAsCWD {
			return ""
		}
		if m.sameWorkspaceCWD(entryWS) {
			if wtName != "" {
				return "· wt:" + wtName
			}
			if m.currentCWDWT != "" && canonDirEqual(m.canonPath(entryWS), m.canonCurrentRepoRoot) {
				return "· main"
			}
		}
		if wtName != "" && repoName != "" {
			return "· " + repoName + "/" + wtName
		}
		if repoName != "" {
			return "· " + repoName
		}
		return ""
	}
	if wtName != "" && repoName != "" {
		return "· " + repoName + "/" + wtName
	}
	if repoName != "" {
		return "· " + repoName
	}
	return ""
}

func (m Model) verifyLive(meta sessionctl.Meta) bool {
	if m.verifyLiveFn != nil {
		return m.verifyLiveFn(meta)
	}
	return sessionctl.VerifyLive(meta)
}

func (m *Model) evictDeadPeer(pid int, paneID string) {
	if pid > 0 {
		m.peers = slices.DeleteFunc(m.peers, func(p sessionctl.Meta) bool {
			return p.PID == pid
		})
	}
	if paneID != "" && m.livePanes != nil {
		delete(m.livePanes, paneID)
	}
}

func (m *Model) findExactLivePeer(entry conversation.Session) (*sessionctl.Meta, mux.PaneLocation, bool) {
	if entry.SessionID == "" {
		return nil, mux.PaneLocation{}, false
	}
	for i := range m.peers {
		p := m.peers[i]
		if m.cfg.SelfPID > 0 && p.PID == m.cfg.SelfPID {
			continue
		}
		if p.HarnessSessionID != entry.SessionID || !strings.EqualFold(p.Harness, entry.Harness) {
			continue
		}
		if !m.verifyLive(p) {
			continue
		}
		cp := p
		if m.cfg.Switcher == nil || !m.panesLoaded {
			return &cp, mux.PaneLocation{}, false
		}
		paneID := m.cfg.Switcher.PaneID(p.Panes)
		if paneID == "" {
			return &cp, mux.PaneLocation{}, false
		}
		loc, ok := m.livePanes[paneID]
		if !ok {
			return &cp, mux.PaneLocation{}, false
		}
		if m.cfg.Switcher.Name() == mux.MuxTmux && !mux.MatchesTTY(p.TTY, loc.TTY) {
			return &cp, mux.PaneLocation{}, false
		}
		return &cp, loc, true
	}
	return nil, mux.PaneLocation{}, false
}

func (m *Model) findWorkspacePeerCollision(entry conversation.Session) *sessionctl.Meta {
	for i := range m.peers {
		p := m.peers[i]
		if m.cfg.SelfPID > 0 && p.PID == m.cfg.SelfPID {
			continue
		}
		if p.Profile == m.cfg.ProfileName && strings.EqualFold(p.Harness, entry.Harness) && m.sameDirPaths(p.ProjectRoot, entry.Workspace) {
			cp := p
			return &cp
		}
	}
	return nil
}

func sessionKey(harnessName, sessionID string) string {
	return harnessName + "\x00" + sessionID
}

func (m *Model) matchesFolder(workspace string) bool {
	if m.folderScope != folderThis || m.canonCurrentCWD == "" {
		return true
	}
	return m.sameWorkspaceCWD(workspace)
}

const caseInsensitiveDirs = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

func canonDirEqual(ca, cb string) bool {
	if ca == "" || cb == "" {
		return false
	}
	if ca == cb {
		return true
	}
	if caseInsensitiveDirs {
		return strings.EqualFold(ca, cb)
	}
	return false
}

func (m *Model) canonPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if m.canonPaths != nil {
		if c, ok := m.canonPaths[p]; ok {
			return c
		}
	}
	clean := filepath.Clean(p)
	if m.canonPaths != nil {
		if c, ok := m.canonPaths[clean]; ok {
			m.canonPaths[p] = c
			return c
		}
	}
	canon := clean
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		canon = filepath.Clean(resolved)
	}
	if m.canonPaths == nil {
		m.canonPaths = make(map[string]string, 32)
	}
	m.canonPaths[clean] = canon
	m.canonPaths[p] = canon
	return canon
}

func (m *Model) canonRepoRoot(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	rr := workspaceRepoRoot(p)
	crr := m.canonPath(rr)
	if rr2 := workspaceRepoRoot(crr); rr2 != crr {
		return m.canonPath(rr2)
	}
	return crr
}

func (m *Model) sameDirCWD(ws string) bool {
	return canonDirEqual(m.canonCurrentCWD, m.canonPath(ws))
}

func (m *Model) sameDirPaths(a, b string) bool {
	return canonDirEqual(m.canonPath(a), m.canonPath(b))
}

func (m *Model) sameWorkspaceCWD(ws string) bool {
	if m.sameDirCWD(ws) {
		return true
	}
	if m.canonCurrentRepoRoot == "" {
		return false
	}
	return canonDirEqual(m.canonCurrentRepoRoot, m.canonRepoRoot(ws))
}

func workspaceRepoRoot(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	clean := filepath.ToSlash(filepath.Clean(p))
	if idx := strings.Index(clean, "/.worktrees/"); idx > 0 {
		clean = clean[:idx]
	} else if strings.HasSuffix(clean, "/.worktrees") && len(clean) > len("/.worktrees") {
		clean = strings.TrimSuffix(clean, "/.worktrees")
	}
	return filepath.FromSlash(clean)
}

var precomputedTargetZones = [16]string{
	"cs-target-0", "cs-target-1", "cs-target-2", "cs-target-3",
	"cs-target-4", "cs-target-5", "cs-target-6", "cs-target-7",
	"cs-target-8", "cs-target-9", "cs-target-10", "cs-target-11",
	"cs-target-12", "cs-target-13", "cs-target-14", "cs-target-15",
}

func targetZoneID(idx int) string {
	if idx >= 0 && idx < len(precomputedTargetZones) {
		return precomputedTargetZones[idx]
	}
	return "cs-target-" + strconv.Itoa(idx)
}

func rowZoneID(idx int) string { return "cs-row-" + strconv.Itoa(idx) }
