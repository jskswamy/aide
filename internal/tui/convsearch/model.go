// Package convsearch implements the shared BubbleTea v2 Cross-Harness
// Conversation Search sub-model used by both standalone `aide session history`
// and the `Ctrl+]` `4:Sessions` History sub-tab.
package convsearch

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/transcript"
	"github.com/jskswamy/aide/internal/tui"
)

// SelectMsg is emitted when the user confirms continuing a conversation.
type SelectMsg struct {
	Entry   transcript.SessionEntry
	SameDir bool
}

// CloseMsg is emitted when the user dismisses convsearch at the top level.
type CloseMsg struct{}

// LoadLocalFunc loads Gear 0 local file-based sessions for the active profile.
type LoadLocalFunc func(ctx context.Context) transcript.ListResult

// LoadOpenCodeFunc asynchronously hydrates OpenCode sessions for the active profile.
type LoadOpenCodeFunc func(ctx context.Context) ([]transcript.SessionEntry, error)

// DiscoverPeersFunc discovers live aide session hosts for collision warnings.
type DiscoverPeersFunc func() ([]sessionctl.Meta, error)

// AskFunc executes a Gear 1 natural-language conversation ranker query.
type AskFunc func(ctx context.Context, prompt string, sessions []transcript.SessionEntry, airGapConsented bool) (agentquery.AskResult, error)

// Config configures a convsearch.Model instance.
type Config struct {
	Theme         tui.Theme
	ProfileName   string
	CurrentCWD    string
	HomeDir       string
	StateDir      string
	Harness       string
	Standalone    bool
	LoadLocal     LoadLocalFunc
	LoadOpenCode  LoadOpenCodeFunc
	DiscoverPeers DiscoverPeersFunc
	Session       *agentquery.Session
	AskFunc       AskFunc
	Width         int
	Height        int
}

type viewMode int

const (
	modeList viewMode = iota
	modeFilter
	modeAsk
	modeAirGapConfirm
	modeConfirm
)

type initLoadMsg struct{}

// IsAsyncMsg reports whether msg is an internal asynchronous convsearch message
// that must be routed back to convsearch even when its host tab is inactive.
func IsAsyncMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case initLoadMsg, localLoadedMsg, openCodeLoadedMsg, askDoneMsg, spinTickMsg:
		return true
	default:
		return false
	}
}

type localLoadedMsg struct {
	seq   uint64
	res   transcript.ListResult
	peers []sessionctl.Meta
}

type openCodeLoadedMsg struct {
	seq     uint64
	entries []transcript.SessionEntry
	err     error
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

// Model is the shared BubbleTea v2 Conversation Search sub-model.
type Model struct {
	cfg             Config
	theme           tui.Theme
	mode            viewMode
	width           int
	height          int
	loaded          bool
	allSessions     []transcript.SessionEntry
	scannedHarness  int
	skippedHarness  map[string]string
	truncated       bool
	openCodePending bool
	openCodeErr     string
	peers           []sessionctl.Meta

	filterInput textinput.Model
	askInput    textinput.Model
	list        tui.FilterList

	rankedMatches []agentquery.ConversationMatch
	matchReason   map[string]string

	inFlight          bool
	localPending      bool
	askQueuedForLocal bool
	askSeq            uint64
	askStarted    time.Time
	localSeq      uint64
	ocSeq         uint64
	spinFrame     int
	cancelAskFn   context.CancelFunc
	cancelLocalFn context.CancelFunc
	cancelOCFn    context.CancelFunc
	pendingPrompt string
	airGapTarget  string
	airGapConsent bool

	confirmEntry transcript.SessionEntry
	confirmSame  bool
	confirmPeer  *sessionctl.Meta

	lastDiag    *agentquery.HelperDiag
	showDetails bool
	errMsg      string
	infoMsg     string
}

// New constructs a convsearch.Model. Call EnsureLoaded() or Init() to trigger
// lazy Gear 0 discovery and async OpenCode hydration.
func New(cfg Config) Model {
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
	fi.Placeholder = "filter by title, directory, or snippet..."
	cfg.Theme.ApplyTextInputStyles(&fi)

	ai := textinput.New()
	ai.Prompt = "? "
	ai.Placeholder = "Ask agent to find a conversation..."
	cfg.Theme.ApplyTextInputStyles(&ai)

	fl := tui.NewFilterList(cfg.Theme, nil)
	fl.ExternalFilter = true
	fl.HideDescription = false
	fl.EmptyText = "(no conversations found for this profile)"

	m := Model{
		cfg:            cfg,
		theme:          cfg.Theme,
		mode:           modeList,
		width:          w,
		height:         h,
		skippedHarness: map[string]string{},
		filterInput:    fi,
		askInput:       ai,
		list:           fl,
		matchReason:    map[string]string{},
	}
	m.SetSize(w, h)
	return m
}

// Init satisfies tea.Model and triggers initial Gear 0 load on the live model.
func (m Model) Init() tea.Cmd {
	return func() tea.Msg { return initLoadMsg{} }
}

// EnsureLoaded schedules one-time async Gear 0 local discovery and async
// OpenCode hydration off the UI thread. Safe to call repeatedly.
func (m *Model) EnsureLoaded() tea.Cmd {
	if m.loaded {
		return nil
	}
	m.loaded = true

	var cmds []tea.Cmd
	if m.cfg.LoadLocal != nil || m.cfg.DiscoverPeers != nil || m.cfg.StateDir != "" {
		m.localSeq++
		seq := m.localSeq
		m.localPending = true
		ctx, cancel := context.WithCancel(context.Background())
		m.cancelLocalFn = cancel
		loadLocal := m.cfg.LoadLocal
		discoverPeers := m.cfg.DiscoverPeers
		stateDir := m.cfg.StateDir
		cmds = append(cmds, func() tea.Msg {
			defer cancel()
			var res transcript.ListResult
			if loadLocal != nil {
				res = loadLocal(ctx)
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
			return localLoadedMsg{seq: seq, res: res, peers: peers}
		})
	} else {
		m.rebuildList()
	}

	if m.cfg.LoadOpenCode != nil {
		m.ocSeq++
		seq := m.ocSeq
		m.openCodePending = true
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		m.cancelOCFn = cancel
		loadOC := m.cfg.LoadOpenCode
		cmds = append(cmds, func() tea.Msg {
			defer cancel()
			entries, err := loadOC(ctx)
			return openCodeLoadedMsg{seq: seq, entries: entries, err: err}
		})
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

// SetSize updates viewport dimensions and refreshes ellipsized titles if width changed.
func (m *Model) SetSize(w, h int) {
	newW := max(w, 20)
	newH := max(h, 8)
	widthChanged := newW != m.width
	m.width = newW
	m.height = newH
	tui.FitTextInputWidth(&m.filterInput, m.width)
	tui.FitTextInputWidth(&m.askInput, m.width)
	m.list.SetSize(m.width, max(m.height-9, 3))
	if widthChanged && len(m.allSessions) > 0 {
		m.rebuildList()
	}
}

// Loaded reports whether Gear 0 discovery has run.
func (m Model) Loaded() bool { return m.loaded }

// InFlight reports whether a Gear 1 Ask() query is running.
func (m Model) InFlight() bool { return m.inFlight }

// IsCapturingInput reports whether convsearch is actively consuming keystrokes
// (filter input, Gear 1 ask prompt, air-gap consent, or continuation confirm).
func (m Model) IsCapturingInput() bool {
	return m.mode != modeList
}

// CanConsumeEnter reports whether pressing Enter should be handled by convsearch.
func (m Model) CanConsumeEnter() bool {
	if m.mode != modeList {
		return true
	}
	_, ok := m.list.SelectedItem()
	return ok
}

// Cancel terminates any in-flight Gear 1 Ask(), local discovery, and OpenCode hydration contexts.
func (m *Model) Cancel() {
	if m.cancelAskFn != nil {
		m.cancelAskFn()
		m.cancelAskFn = nil
	}
	if m.inFlight {
		m.askSeq++
	}
	m.inFlight = false
	m.askQueuedForLocal = false
	m.pendingPrompt = ""

	if m.cancelLocalFn != nil {
		m.cancelLocalFn()
		m.cancelLocalFn = nil
	}
	if m.localPending {
		m.localSeq++
		m.loaded = false
	}
	m.localPending = false

	if m.cancelOCFn != nil {
		m.cancelOCFn()
		m.cancelOCFn = nil
	}
	if m.openCodePending {
		m.ocSeq++
	}
	m.openCodePending = false
}

// CloseSession cancels in-flight queries and tears down any persistent helper
// worker, MCP socket, and copied ephemeral scratch credentials.
func (m *Model) CloseSession() {
	m.Cancel()
	if m.cfg.Session != nil {
		m.cfg.Session.Close()
	}
}

// HandleEsc unwinds one layer of state inside convsearch. Returns true when
// Esc was consumed internally, false when the parent should close/unwind.
func (m *Model) HandleEsc() bool {
	if m.showDetails {
		m.showDetails = false
		return true
	}
	if m.mode == modeAirGapConfirm {
		m.mode = modeAsk
		m.pendingPrompt = ""
		m.airGapTarget = ""
		m.infoMsg = "Air-gap network override cancelled"
		m.askInput.Focus()
		return true
	}
	if m.inFlight {
		if m.cancelAskFn != nil {
			m.cancelAskFn()
			m.cancelAskFn = nil
		}
		m.askSeq++
		m.inFlight = false
		m.askQueuedForLocal = false
		m.pendingPrompt = ""
		m.infoMsg = "Search cancelled"
		return true
	}
	if m.mode == modeConfirm {
		m.mode = modeList
		m.confirmPeer = nil
		return true
	}
	if m.mode == modeAsk {
		m.mode = modeList
		m.askInput.Blur()
		return true
	}
	if m.mode == modeFilter {
		m.mode = modeList
		m.filterInput.Blur()
		if m.filterInput.Value() != "" {
			m.filterInput.SetValue("")
			m.rebuildList()
		}
		return true
	}
	if m.filterInput.Value() != "" {
		m.filterInput.SetValue("")
		m.rebuildList()
		return true
	}
	if len(m.rankedMatches) > 0 {
		m.rankedMatches = nil
		m.matchReason = map[string]string{}
		m.infoMsg = "Cleared agent ranking"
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
		m.scannedHarness += msg.res.ScannedHarnesses
		if m.skippedHarness == nil {
			m.skippedHarness = make(map[string]string, len(msg.res.SkippedHarnesses))
		}
		for k, v := range msg.res.SkippedHarnesses {
			m.skippedHarness[k] = v
		}
		if msg.res.Truncated {
			m.truncated = true
		}
		m.peers = msg.peers
		if len(m.allSessions) == 0 {
			m.allSessions = slices.Clone(msg.res.Sessions)
		} else if len(msg.res.Sessions) > 0 {
			m.mergeSessions(msg.res.Sessions)
		}
		m.rebuildList()
		if m.askQueuedForLocal && m.inFlight && m.pendingPrompt != "" {
			m.askQueuedForLocal = false
			return m.startAsk(m.pendingPrompt)
		}
		return m, nil

	case openCodeLoadedMsg:
		if msg.seq != m.ocSeq {
			return m, nil
		}
		if m.cancelOCFn != nil {
			m.cancelOCFn()
			m.cancelOCFn = nil
		}
		m.openCodePending = false
		if msg.err != nil {
			m.openCodeErr = msg.err.Error()
			return m, nil
		}
		if len(msg.entries) > 0 {
			m.mergeSessions(msg.entries)
			if m.cfg.Session != nil {
				m.cfg.Session.SetSessions(slices.Clone(m.allSessions))
			}
			m.scannedHarness++
			m.rebuildList()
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
		m.inFlight = false
		m.airGapConsent = false
		if msg.res.Diag != nil {
			diagCopy := *msg.res.Diag
			m.lastDiag = &diagCopy
		}
		if msg.err != nil {
			m.errMsg = msg.err.Error()
			m.infoMsg = ""
			m.mode = modeList
			m.askInput.Blur()
			return m, nil
		}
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
		m.mode = modeList
		m.askInput.Blur()
		m.rankedMatches = slices.Clone(msg.res.Matches)
		m.matchReason = make(map[string]string, len(msg.res.Matches))
		for _, match := range msg.res.Matches {
			m.matchReason[sessionKey(match.Harness, match.SessionID)] = match.Reason
		}
		m.rebuildList()
		if len(m.rankedMatches) > 0 {
			m.list.SetCursor(0)
			m.infoMsg = fmt.Sprintf("Agent highlighted %d matching conversation(s)", len(m.rankedMatches))
		} else if txt := strings.TrimSpace(msg.res.Text); txt != "" {
			m.infoMsg = txt
		} else {
			m.infoMsg = "No matching conversations ranked by agent"
		}
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}

	switch m.mode {
	case modeFilter:
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(msg)
		return m, cmd
	case modeAsk:
		var cmd tea.Cmd
		m.askInput, cmd = m.askInput.Update(msg)
		return m, cmd
	case modeList, modeAirGapConfirm, modeConfirm:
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
			m.pendingPrompt = ""
			m.airGapTarget = ""
			m.infoMsg = "Air-gap network override cancelled"
			m.askInput.Focus()
			return m, nil
		}
		return m, nil

	case modeConfirm:
		switch strings.ToLower(km.String()) {
		case "enter", "y":
			entry := m.confirmEntry
			sameDir := m.confirmSame
			m.mode = modeList
			m.confirmPeer = nil
			return m, func() tea.Msg {
				return SelectMsg{Entry: entry, SameDir: sameDir}
			}
		case "n":
			m.mode = modeList
			m.confirmPeer = nil
			return m, nil
		}
		return m, nil

	case modeFilter:
		if km.Code == tea.KeyEnter {
			m.mode = modeList
			m.filterInput.Blur()
			return m, nil
		}
		prev := m.filterInput.Value()
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(km)
		if m.filterInput.Value() != prev {
			m.rebuildList()
		}
		return m, cmd

	case modeAsk:
		if m.inFlight {
			if km.String() == "d" && m.lastDiag != nil {
				m.showDetails = !m.showDetails
			}
			return m, nil
		}
		if km.Code == tea.KeyEnter {
			prompt := strings.TrimSpace(m.askInput.Value())
			if prompt == "" {
				m.mode = modeList
				m.askInput.Blur()
				return m, nil
			}
			if !m.canAskLLM() {
				m.errMsg = "Agent search is unavailable in this mode; use / for local search"
				m.mode = modeList
				m.askInput.Blur()
				return m, nil
			}
			m.askInput.SetValue("")
			return m.startAsk(prompt)
		}
		var cmd tea.Cmd
		m.askInput, cmd = m.askInput.Update(km)
		return m, cmd

	case modeList:
		if m.inFlight {
			if km.String() == "d" && m.lastDiag != nil {
				m.showDetails = !m.showDetails
			}
			return m, nil
		}
		switch km.String() {
		case "/":
			m.mode = modeFilter
			m.filterInput.Focus()
			return m, nil
		case "?":
			if !m.canAskLLM() {
				m.errMsg = "Agent search is unavailable in this mode; use / for local search"
				return m, nil
			}
			m.mode = modeAsk
			m.errMsg = ""
			m.askInput.Focus()
			return m, nil
		case "d":
			if m.lastDiag != nil {
				m.showDetails = !m.showDetails
			}
			return m, nil
		case "enter":
			it, ok := m.list.SelectedItem()
			if !ok {
				return m, nil
			}
			entry, ok := it.Meta.(transcript.SessionEntry)
			if !ok {
				return m, nil
			}
			if !harness.IsValidSessionToken(entry.SessionID) {
				m.errMsg = fmt.Sprintf("Cannot resume invalid session ID %q", entry.SessionID)
				return m, nil
			}
			if d, ok := harness.Lookup(entry.Harness); !ok || !d.EligibleForProfile(m.cfg.ProfileName) {
				m.errMsg = fmt.Sprintf("Harness %q is not eligible for profile %q", entry.Harness, m.cfg.ProfileName)
				return m, nil
			}
			m.confirmEntry = entry
			m.confirmSame = sameCleanDir(m.cfg.CurrentCWD, entry.Workspace)
			m.confirmPeer = m.findLivePeerCollision(entry)
			m.mode = modeConfirm
			m.errMsg = ""
			return m, nil
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(km)
		return m, cmd
	}
	return m, nil
}

func (m Model) canAskLLM() bool {
	return m.cfg.AskFunc != nil || m.cfg.Session != nil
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
	m.errMsg = ""
	m.infoMsg = ""
	m.spinFrame = 0
	if m.localPending {
		m.askQueuedForLocal = true
		m.mode = modeList
		m.askInput.Blur()
		return m, spinTickCmd(seq)
	}
	m.askQueuedForLocal = false

	ctx, cancel := context.WithCancel(context.Background())
	m.cancelAskFn = cancel

	airGap := m.airGapConsent
	askFn := m.cfg.AskFunc
	sess := m.cfg.Session
	snapshot := slices.Clone(m.allSessions)

	askCmd := func() tea.Msg {
		defer cancel()
		if askFn != nil {
			res, err := askFn(ctx, prompt, snapshot, airGap)
			return askDoneMsg{seq: seq, res: res, err: err}
		}
		sess.SetSessions(snapshot)
		sess.SetAirGapConsented(airGap)
		res, err := sess.Ask(ctx, prompt)
		return askDoneMsg{seq: seq, res: res, err: err}
	}
	return m, tea.Batch(askCmd, spinTickCmd(seq))
}

func spinTickCmd(seq uint64) tea.Cmd {
	return tea.Tick(120*time.Millisecond, func(time.Time) tea.Msg {
		return spinTickMsg{seq: seq}
	})
}

func (m *Model) mergeSessions(extra []transcript.SessionEntry) {
	byKey := make(map[string]transcript.SessionEntry, len(m.allSessions)+len(extra))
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
	merged := make([]transcript.SessionEntry, 0, len(byKey))
	for _, e := range byKey {
		merged = append(merged, e)
	}
	slices.SortFunc(merged, func(a, b transcript.SessionEntry) int {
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

func (m *Model) rebuildList() {
	filtered := transcript.FilterSessions(m.allSessions, m.filterInput.Value())

	// If Gear 1 ranked matches exist, hoist matched entries to the top in ranked order.
	if len(m.rankedMatches) > 0 {
		byKey := make(map[string]transcript.SessionEntry, len(filtered))
		for _, e := range filtered {
			byKey[sessionKey(e.Harness, e.SessionID)] = e
		}
		ordered := make([]transcript.SessionEntry, 0, len(filtered))
		seen := make(map[string]bool, len(m.rankedMatches))
		for _, rm := range m.rankedMatches {
			k := sessionKey(rm.Harness, rm.SessionID)
			if e, ok := byKey[k]; ok && !seen[k] {
				ordered = append(ordered, e)
				seen[k] = true
			}
		}
		for _, e := range filtered {
			k := sessionKey(e.Harness, e.SessionID)
			if !seen[k] {
				ordered = append(ordered, e)
			}
		}
		filtered = ordered
	}

	titleW := max(m.width-24, 16)
	items := make([]tui.ListItem, 0, len(filtered))
	for _, e := range filtered {
		key := sessionKey(e.Harness, e.SessionID)
		title := strings.TrimSpace(e.Title)
		if title == "" {
			title = strings.TrimSpace(e.FirstUserSnippet)
		}
		if title == "" {
			title = e.SessionID
		}
		title = tui.Truncate(tui.SanitizeText(title), titleW)

		ws := fsutil.Tilde(e.Workspace, m.cfg.HomeDir)
		wsShort := tui.MiddleEllipsizePath(ws, max(m.width/2, 16))

		var badgeParts []string
		badgeParts = append(badgeParts, e.Harness)
		if reason := m.matchReason[key]; reason != "" {
			badgeParts = append(badgeParts, "Match")
		}
		if sameCleanDir(m.cfg.CurrentCWD, e.Workspace) {
			badgeParts = append(badgeParts, "here")
		}
		if !e.UpdatedAt.IsZero() {
			badgeParts = append(badgeParts, formatRelTime(e.UpdatedAt))
		}

		desc := wsShort
		if reason := m.matchReason[key]; reason != "" {
			desc = tui.SanitizeText(reason) + " · " + wsShort
		} else if snip := strings.TrimSpace(e.LastTurnSnippet); snip != "" {
			desc = wsShort + " · " + tui.SanitizeText(snip)
		}

		items = append(items, tui.ListItem{
			ID:          key,
			Title:       title,
			Description: desc,
			Badge:       strings.Join(badgeParts, " · "),
			Meta:        e,
		})
	}
	m.list.SetItems(items)
}

func (m Model) findLivePeerCollision(entry transcript.SessionEntry) *sessionctl.Meta {
	for i := range m.peers {
		p := m.peers[i]
		if entry.SessionID != "" && p.HarnessSessionID == entry.SessionID && p.Harness == entry.Harness {
			cp := p
			return &cp
		}
		if p.Profile == m.cfg.ProfileName && p.Harness == entry.Harness && sameCleanDir(p.ProjectRoot, entry.Workspace) {
			cp := p
			return &cp
		}
	}
	return nil
}

func sessionKey(harnessName, sessionID string) string {
	return harnessName + "\x00" + sessionID
}

func sameCleanDir(a, b string) bool {
	if strings.TrimSpace(a) == "" || strings.TrimSpace(b) == "" {
		return false
	}
	return fsutil.SameDir(a, b)
}

func formatRelTime(ts time.Time) string {
	d := time.Since(ts)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}

// View renders the conversation search UI cleanly within width x height.
func (m Model) View() string {
	w := max(m.width, 20)
	h := max(m.height, 8)

	var lines []string

	// Header
	if m.cfg.Standalone {
		title := "Conversation History"
		if m.cfg.ProfileName != "" && w >= 45 {
			title += " · " + tui.SanitizeText(m.cfg.ProfileName)
		}
		lines = append(lines, tui.RenderHeading(m.theme, title, w)...)
	}

	// Banners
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
			hint = "d:details"
		}
		b := tui.Banner{Level: tui.BannerError, Message: m.errMsg, Hint: hint}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	case m.infoMsg != "":
		b := tui.Banner{Level: tui.BannerInfo, Message: m.infoMsg}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	}

	// Filter / Ask bar
	switch {
	case m.inFlight:
		spin := spinFrames[m.spinFrame%len(spinFrames)]
		elapsed := max(int(time.Since(m.askStarted).Seconds()), 0)
		stage := ""
		if m.cfg.Session != nil {
			stage = m.cfg.Session.Progress()
		}
		wait := fmt.Sprintf("%s Searching with %s (%ds)", spin, tui.SanitizeText(cmp.Or(m.cfg.Harness, "agent")), elapsed)
		if stage != "" {
			wait += " — " + tui.SanitizeText(stage)
		} else {
			wait += "..."
		}
		lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate(wait, w)))
	case m.mode == modeAsk:
		lines = append(lines, m.theme.Cursor.Render(tui.Truncate(m.askInput.View(), w)))
	case m.mode == modeFilter:
		lines = append(lines, m.theme.Cursor.Render(tui.Truncate(m.filterInput.View(), w)))
	case m.filterInput.Value() != "":
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("/ "+m.filterInput.Value(), w)))
	}

	// Optional diagnostics drawer
	if m.showDetails && m.lastDiag != nil {
		lines = append(lines, m.renderDiagDrawer(w)...)
	}

	// Provenance + Footer pinned to bottom
	provLine := m.theme.Muted.Render(tui.Truncate(m.provenanceSummary(), w))
	footerLine := m.renderFooter(w)
	bottomLines := []string{provLine, footerLine}

	if m.mode == modeConfirm {
		lines = append(lines, m.renderConfirmPanel(w)...)
	} else {
		availListH := max(h-len(lines)-len(bottomLines), 1)
		cl := m.list
		if m.localPending && len(m.allSessions) == 0 {
			cl.EmptyText = "(scanning local conversation history…)"
		}
		cl.SetSize(w, availListH)
		cl.HideCursor = m.mode != modeList
		listView := cl.View()
		if listView != "" {
			for _, ll := range strings.Split(listView, "\n") {
				if len(lines) < h-len(bottomLines) {
					lines = append(lines, tui.Truncate(ll, w))
				}
			}
		}
	}

	for len(lines) < h-len(bottomLines) {
		lines = append(lines, "")
	}
	if len(lines) > h-len(bottomLines) {
		lines = lines[:max(h-len(bottomLines), 0)]
	}
	lines = append(lines, bottomLines...)

	for i, l := range lines {
		if lipgloss.Width(l) > w {
			lines[i] = tui.Truncate(l, w)
		}
	}
	return strings.Join(lines, "\n")
}

func (m Model) renderConfirmPanel(w int) []string {
	e := m.confirmEntry
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Continue Conversation", w)...)
	out = append(out, m.theme.Title.Render(tui.Truncate(fmt.Sprintf("Harness: %s  Session: %s", e.Harness, e.SessionID), w)))
	ws := fsutil.Tilde(e.Workspace, m.cfg.HomeDir)
	out = append(out, m.theme.Text.Render(tui.Truncate("Directory: "+tui.MiddleEllipsizePath(ws, max(w-12, 12)), w)))
	if e.Title != "" {
		out = append(out, m.theme.Muted.Render(tui.Truncate("Title: "+tui.SanitizeText(e.Title), w)))
	}
	if m.confirmSame {
		out = append(out, m.theme.StatusInfo.Render(tui.Truncate("Same directory — will restart in place and resume this conversation.", w)))
	} else {
		out = append(out, m.theme.StatusWarn.Render(tui.Truncate("Cross-directory — will re-anchor into this directory and launch "+e.Harness+".", w)))
	}
	if m.confirmPeer != nil {
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Message: fmt.Sprintf("Live peer collision: PID %d is already running %s in this workspace", m.confirmPeer.PID, m.confirmPeer.Harness),
		}
		out = append(out, strings.Split(b.Render(m.theme, w), "\n")...)
	}
	return out
}

func (m Model) renderDiagDrawer(w int) []string {
	d := m.lastDiag
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Search Details (redacted)", w)...)
	meta := fmt.Sprintf("harness=%s exit=%d dur=%s tools=%d",
		tui.SanitizeText(d.Harness), d.ExitCode, d.Duration.Round(time.Millisecond), len(d.ToolCalls))
	out = append(out, m.theme.Muted.Render(tui.Truncate(meta, w)))
	if strings.TrimSpace(d.StderrTail) != "" {
		out = append(out, m.theme.Muted.Render(tui.Truncate("stderr: "+tui.SanitizeText(strings.TrimSpace(d.StderrTail)), w)))
	}
	return out
}

func (m Model) provenanceSummary() string {
	var parts []string
	parts = append(parts, fmt.Sprintf("%d harnesses (%d convs)", m.scannedHarness, len(m.allSessions)))
	if m.truncated {
		parts = append(parts, fmt.Sprintf("capped at %d", transcript.DefaultMaxFiles))
	}
	if len(m.skippedHarness) > 0 {
		keys := make([]string, 0, len(m.skippedHarness))
		for k := range m.skippedHarness {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("skipped %s: %s", k, m.skippedHarness[k]))
		}
	}
	if m.localPending {
		parts = append(parts, "local: loading")
	}
	if m.openCodePending {
		parts = append(parts, "opencode: loading")
	} else if m.openCodeErr != "" {
		parts = append(parts, "opencode: unavailable")
	}
	return strings.Join(parts, " · ")
}

func (m Model) renderFooter(w int) string {
	var hints []string
	switch {
	case m.mode == modeAirGapConfirm:
		hints = []string{"y:allow", "n:cancel", "esc:back"}
	case m.mode == modeConfirm:
		hints = []string{"enter/y:continue", "n/esc:back"}
	case m.inFlight:
		hints = []string{"esc:cancel"}
		if m.lastDiag != nil {
			hints = append(hints, "d:details")
		}
	case m.mode == modeFilter:
		hints = []string{"enter:apply", "esc:clear"}
	case m.mode == modeAsk:
		hints = []string{"enter:search", "esc:back"}
	default:
		hints = []string{"enter:continue", "/:filter"}
		if m.canAskLLM() {
			hints = append(hints, "?:ask agent")
		}
		if m.lastDiag != nil {
			hints = append(hints, "d:details")
		}
		hints = append(hints, "esc:back")
	}
	return tui.RenderKeyHints(m.theme, strings.Join(hints, "  "), w)
}
