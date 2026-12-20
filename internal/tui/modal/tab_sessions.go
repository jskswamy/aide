package modal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
)

type sessionsSection int

const (
	sessionsSecActive sessionsSection = iota
	sessionsSecHistory
	sessionsSecCount
)

type sessionsLoadedMsg struct {
	entries []SessionEntry
	err     error
}

var detectMuxSwitcher = mux.DetectSwitcher

// SessionsModel is the BubbleTea sub-model for Tab 4 (Sessions: Active & History).
type SessionsModel struct {
	deps           SessionsDeps
	theme          tui.Theme
	section        sessionsSection
	loading        bool
	entries        []SessionEntry
	loadErr        string
	viewport       viewport.Model
	scrollOffset   int
	sized          bool
	lastRenderSize *atomic.Uint64
	convSearch     *convsearch.Model
	lastW          int
	lastH          int
}

// NewSessionsModel creates Tab 4's sub-model backed by deps.
func NewSessionsModel(deps SessionsDeps, theme tui.Theme) SessionsModel {
	if deps.Discover == nil {
		deps.Discover = sessionctl.Discover
	}
	if deps.InspectPeer == nil {
		deps.InspectPeer = func(ctx context.Context, sockPath string) (sessionctl.InspectResponse, error) {
			return sessionctl.NewClient(sockPath).Inspect(ctx)
		}
	}
	vp := viewport.New(viewport.WithWidth(60), viewport.WithHeight(12))
	theme.ApplyViewportStyles(&vp)
	m := SessionsModel{
		deps:           deps,
		theme:          theme,
		loading:        deps.Discover != nil && strings.TrimSpace(deps.StateDir) != "",
		viewport:       vp,
		lastRenderSize: &atomic.Uint64{},
	}
	m.scrollBy(0)
	return m
}

// Init asynchronously discovers active aide sessions.
func (m SessionsModel) Init() tea.Cmd {
	return m.loadSessionsCmd()
}

// SetTheme updates styles on the model and viewport.
func (m *SessionsModel) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.theme.ApplyViewportStyles(&m.viewport)
}

// HasActiveYubiKeyModal reports whether the embedded Switch/History view has an
// active inline YubiKey unlock modal.
func (m SessionsModel) HasActiveYubiKeyModal() bool {
	return m.convSearch != nil && m.convSearch.HasActiveYubiKeyModal()
}

// CancelAndDrainYubiKey cancels any active inline YubiKey session in Switch and
// waits for its background goroutine to exit.
func (m *SessionsModel) CancelAndDrainYubiKey() {
	if m.convSearch != nil {
		m.convSearch.CancelAndDrainYubiKey()
	}
}

// IsCapturingInput reports whether the History sub-tab is actively capturing input.
func (m SessionsModel) IsCapturingInput() bool {
	if m.HasActiveYubiKeyModal() {
		return true
	}
	if m.section == sessionsSecHistory && m.convSearch != nil {
		return m.convSearch.IsCapturingInput()
	}
	return false
}

// CanConsumeEnter reports whether Enter should be routed to Tab 4 (History selection).
func (m SessionsModel) CanConsumeEnter() bool {
	if m.section == sessionsSecHistory && m.convSearch != nil {
		return m.convSearch.CanConsumeEnter()
	}
	return false
}

// HandleEsc unwinds active History filter/search/confirm layers before closing modal.
func (m *SessionsModel) HandleEsc() bool {
	if m.section == sessionsSecHistory && m.convSearch != nil {
		return m.convSearch.HandleEsc()
	}
	return false
}

// CancelJump cancels any in-flight pane jump when leaving Switch/History.
func (m *SessionsModel) CancelJump() {
	if m.convSearch != nil {
		m.convSearch.CancelJump()
	}
}

// Cancel cancels any in-flight Gear 1 conversation search or OpenCode hydration
// and tears down any persistent helper worker / ephemeral scratch credentials.
func (m *SessionsModel) Cancel() {
	if m.convSearch != nil {
		m.convSearch.CloseSession()
	}
	if m.deps.CloseRanker != nil {
		m.deps.CloseRanker()
	}
}

// SetError records an inline error message (e.g. failed workspace validation).
func (m *SessionsModel) SetError(msg string) {
	m.loadErr = msg
}

// InHistorySection reports whether Tab 2 is currently displaying the Switch/History sub-tab.
func (m SessionsModel) InHistorySection() bool {
	return m.section == sessionsSecHistory
}

// EnsureHistory switches to the Switch/History sub-tab and lazily initializes
// the embedded convsearch.Model on first activation.
func (m *SessionsModel) EnsureHistory() tea.Cmd {
	m.section = sessionsSecHistory
	return m.ensureHistory()
}

// setSectionViewOnly updates the active section pill without triggering any
// filesystem or helper initialization (safe to call from NewModel).
func (m *SessionsModel) setSectionViewOnly(name string) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "history", "switch", "":
		m.section = sessionsSecHistory
	case "active":
		m.CancelJump()
		m.section = sessionsSecActive
	}
}

// SelectSection switches between "active" and "history"/"switch" sub-tabs, lazily loading
// the Switch conversation list on first activation.
func (m *SessionsModel) SelectSection(name string) tea.Cmd {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "history", "switch":
		m.section = sessionsSecHistory
		return m.ensureHistory()
	case "active":
		m.CancelJump()
		m.section = sessionsSecActive
	}
	return nil
}

func (m *SessionsModel) ensureHistory() tea.Cmd {
	if m.convSearch != nil {
		return m.convSearch.RefreshLivePeers()
	}
	var profileName, currentCWD, homeDir, harnessName string
	if m.deps.Draft != nil {
		profileName = m.deps.Draft.Baseline.Profile
		if m.deps.Draft.Inspect != nil && m.deps.Draft.Inspect.Meta.CWD != "" {
			currentCWD = m.deps.Draft.Inspect.Meta.CWD
		}
		if currentCWD == "" {
			currentCWD = m.deps.Draft.Baseline.CWD
		}
		if currentCWD == "" {
			currentCWD = m.deps.Draft.ProjectRoot
		}
		if currentCWD == "" {
			currentCWD = m.deps.Draft.Baseline.ProjectRoot
		}
		homeDir = m.deps.Draft.HomeDir
		harnessName = m.deps.Draft.Baseline.Harness
	}
	if currentCWD == "" && m.deps.CurrentSession != nil {
		currentCWD = m.deps.CurrentSession.Workspace
	}
	defHarness := strings.TrimSpace(m.deps.DefaultHarness)
	if defHarness == "" {
		defHarness = harnessName
	}
	w := max(m.lastW, 40)
	h := max(m.lastH-1, 4)
	var ranker *agentquery.Session
	if m.deps.AskFunc == nil && m.deps.RankerSession != nil {
		ranker = m.deps.RankerSession()
	}
	cs := convsearch.New(convsearch.Config{
		Theme:              m.theme,
		ProfileName:        profileName,
		CurrentCWD:         currentCWD,
		HomeDir:            homeDir,
		StateDir:           m.deps.StateDir,
		SelfPID:            m.deps.SelfPID,
		Harness:            harnessName,
		Standalone:         false,
		Embedded:           true,
		ShowNewRow:         true,
		CurrentSession:     m.deps.CurrentSession,
		AvailableHarnesses: m.deps.AvailableHarnesses,
		DefaultHarness:     defHarness,
		ValidateWorkspace:  m.deps.ValidateWorkspace,
		LoadSessions:       m.deps.LoadSessions,
		DiscoverPeers:      func() ([]sessionctl.Meta, error) { return m.deps.Discover(m.deps.StateDir) },
		Switcher:           detectMuxSwitcher(nil),
		Session:            ranker,
		AskFunc:            m.deps.AskFunc,
		WarmFunc:           m.deps.WarmFunc,
		LiveFunc:           m.deps.LiveFunc,
		Width:              w,
		Height:             h,
	})
	cmd := cs.EnsureLoaded()
	m.convSearch = &cs
	return cmd
}

// Entries returns a copy of the currently loaded session entries.
func (m SessionsModel) Entries() []SessionEntry {
	out := make([]SessionEntry, len(m.entries))
	copy(out, m.entries)
	return out
}

// UpdateTab implements TabModel for polymorphic modal hosting.
func (m SessionsModel) UpdateTab(msg tea.Msg) (TabModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next, cmd
}

// Update handles async discovery results, manual refresh ('r'), and scrolling.
func (m SessionsModel) Update(msg tea.Msg) (SessionsModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.sized = true
		maxW := max(msg.Width, 20)
		maxH := max(msg.Height, 4)
		m.lastW = maxW
		m.lastH = maxH
		m.viewport.SetWidth(maxW)
		m.viewport.SetHeight(max(maxH-2, 1))
		if m.convSearch != nil {
			m.convSearch.SetSize(maxW, max(maxH-1, 4))
		}
		m.scrollBy(0)
		return m, nil
	case sessionsLoadedMsg:
		m.loading = false
		if msg.err != nil {
			m.loadErr = msg.err.Error()
		} else {
			m.loadErr = ""
			m.entries = msg.entries
		}
		m.scrollBy(0)
		return m, nil
	case tea.KeyPressMsg:
		if m.HasActiveYubiKeyModal() {
			cs, cmd := m.convSearch.Update(msg)
			m.convSearch = &cs
			return m, cmd
		}
		if !m.IsCapturingInput() {
			switch msg.String() {
			case "[":
				m.section = (m.section - 1 + sessionsSecCount) % sessionsSecCount
				if m.section == sessionsSecHistory {
					return m, m.ensureHistory()
				}
				return m, nil
			case "]":
				m.section = (m.section + 1) % sessionsSecCount
				if m.section == sessionsSecHistory {
					return m, m.ensureHistory()
				}
				return m, nil
			}
		}
		if m.section == sessionsSecHistory && m.convSearch != nil {
			cs, cmd := m.convSearch.Update(msg)
			m.convSearch = &cs
			return m, cmd
		}
		switch msg.String() {
		case "up", "k":
			m.scrollBy(-1)
			return m, nil
		case "pgup":
			m.scrollBy(-m.pageStep())
			return m, nil
		case "down", "j":
			m.scrollBy(1)
			return m, nil
		case "pgdown":
			m.scrollBy(m.pageStep())
			return m, nil
		case "r":
			return m, m.loadSessionsCmd()
		}
	case tea.MouseWheelMsg:
		if m.section == sessionsSecHistory && m.convSearch != nil {
			cs, cmd := m.convSearch.Update(msg)
			m.convSearch = &cs
			return m, cmd
		}
		switch msg.Button {
		case tea.MouseWheelUp:
			m.scrollBy(-1)
		case tea.MouseWheelDown:
			m.scrollBy(1)
		default:
		}
		return m, nil
	case tea.MouseClickMsg:
		if m.section == sessionsSecHistory && m.convSearch != nil {
			cs, cmd := m.convSearch.Update(msg)
			m.convSearch = &cs
			return m, cmd
		}
		return m, nil
	default:
		if m.convSearch != nil {
			cs, cmd := m.convSearch.Update(msg)
			m.convSearch = &cs
			return m, cmd
		}
	}
	return m, nil
}

func (m SessionsModel) renderDimensions() (int, int) {
	return resolveRenderDimensions(m.lastRenderSize, m.sized, m.viewport.Width(), m.viewport.Height())
}

func (m SessionsModel) pageStep() int {
	_, h := m.renderDimensions()
	if h > 1 {
		return h - 1
	}
	return 5
}

func (m *SessionsModel) scrollBy(delta int) {
	w, h := m.renderDimensions()
	rendered := splitRenderedLines(m.buildBodyLines(w))
	maxOffset := max(len(rendered)-h, 0)
	cur := min(max(m.scrollOffset, 0), maxOffset)
	m.scrollOffset = min(max(cur+delta, 0), maxOffset)
	m.viewport.SetWidth(w)
	m.viewport.SetHeight(h)
	m.viewport.SetContent(strings.Join(rendered, "\n"))
	m.viewport.SetYOffset(m.scrollOffset)
}

func (m *SessionsModel) loadSessionsCmd() tea.Cmd {
	if m.deps.Discover == nil {
		return nil
	}
	deps := m.deps
	if strings.TrimSpace(deps.StateDir) == "" {
		m.loading = false
		return func() tea.Msg {
			return sessionsLoadedMsg{err: errors.New("session state directory is unset (set HOME or XDG_STATE_HOME)")}
		}
	}
	m.loading = true
	return func() tea.Msg {
		metas, err := deps.Discover(deps.StateDir)
		if err != nil {
			return sessionsLoadedMsg{err: err}
		}
		entries := make([]SessionEntry, 0, len(metas))
		for _, meta := range metas {
			entry := SessionEntry{
				Meta:   meta,
				IsSelf: deps.SelfPID > 0 && meta.PID == deps.SelfPID,
			}
			if entry.IsSelf {
				// Never dial own api.sock (peer-PID check rejects selfPID with 403).
				if deps.Draft != nil {
					entry.StagedCount = deps.Draft.ChangeCount()
					entry.HasStaged = deps.Draft.HasPendingChanges()
				}
			} else if meta.Socket != "" && deps.InspectPeer != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
				resp, perr := deps.InspectPeer(ctx, meta.Socket)
				cancel()
				if perr != nil {
					entry.InspectErr = perr.Error()
				} else if resp.Staged != nil && !resp.Staged.IsEmpty() {
					probe := NewDraftState(resp.State, &resp, resp.Staged, "")
					entry.StagedCount = probe.ChangeCount()
					entry.HasStaged = entry.StagedCount > 0
				}
			}
			entries = append(entries, entry)
		}
		return sessionsLoadedMsg{entries: entries}
	}
}

// View renders Tab 4 safely within width x height.
func (m SessionsModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		Names:  []string{"Active", "Switch"},
		Active: int(m.section),
		Hints:  []string{"([/])"},
	}, maxW)

	if m.section == sessionsSecHistory {
		bodyH := max(maxH-1, 4)
		var body string
		if m.convSearch != nil {
			cs := *m.convSearch
			cs.SetSize(maxW, bodyH)
			body = cs.View()
		} else {
			body = m.theme.Muted.Render("(loading conversations...)")
		}
		return pills + "\n" + body
	}

	title := fmt.Sprintf("Active Sessions (%d)", len(m.entries))
	footerLines := renderWrappedKeyHints(m.theme, "[/]:Active/Switch  r:refresh  j/k:scroll  pgup/pgdn:page", maxW)
	rendered := splitRenderedLines(m.buildBodyLines(maxW))

	headerRows := 2
	bodyH := max(maxH-headerRows-len(footerLines), 1)
	if m.lastRenderSize != nil {
		m.lastRenderSize.Store(packRenderSize(maxW, bodyH))
	}

	scrollInd := ""
	offset := 0
	if len(rendered) > bodyH {
		maxOffset := len(rendered) - bodyH
		offset = min(max(m.scrollOffset, 0), maxOffset)
		scrollInd = tui.FormatScrollBadge(offset, bodyH, len(rendered))
		if scrollInd != "" {
			padW := m.theme.SubheadingBar.GetHorizontalPadding()
			if lipgloss.Width(title)+2+lipgloss.Width(scrollInd) > maxW-padW {
				scrollInd = ""
			}
		}
	}

	headerLines := splitAllLines([]string{pills, renderSubheadingBar(m.theme, title, scrollInd, maxW)})

	if len(rendered) <= bodyH {
		out := assembleModalLines(headerLines, rendered, footerLines, maxH)
		return strings.Join(out, "\n")
	}

	vp := m.viewport
	vp.SetWidth(maxW)
	vp.SetHeight(bodyH)
	vp.SetContent(strings.Join(rendered, "\n"))
	vp.SetYOffset(offset)
	bodySlice := strings.Split(vp.View(), "\n")
	out := assembleModalLines(headerLines, bodySlice, footerLines, maxH)
	return strings.Join(out, "\n")
}

func (m SessionsModel) buildBodyLines(maxW int) []string {
	if m.loading && len(m.entries) == 0 {
		out := wrapStringClean("discovering active sessions...", maxW)
		for i, l := range out {
			out[i] = m.theme.Muted.Render(l)
		}
		return out
	}
	if m.loadErr != "" {
		return []string{tui.Banner{Level: tui.BannerError, Prefix: "!", Message: tui.SanitizeText(m.loadErr)}.Render(m.theme, maxW)}
	}
	if len(m.entries) == 0 {
		out := wrapStringClean("(no active aide sessions)", maxW)
		for i, l := range out {
			out[i] = m.theme.Muted.Render(l)
		}
		return out
	}

	home := ""
	if m.deps.Draft != nil {
		home = m.deps.Draft.HomeDir
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	var lines []string
	for i, entry := range m.entries {
		if len(m.entries) > 1 && i > 0 {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
		}
		mt := entry.Meta
		selfMark := ""
		if entry.IsSelf {
			selfMark = " (this)"
		}
		if entry.IsSelf && m.deps.Draft != nil {
			entry.StagedCount = m.deps.Draft.ChangeCount()
			entry.HasStaged = m.deps.Draft.HasPendingChanges()
		}
		stagedBadge := ""
		if entry.HasStaged {
			stagedBadge = fmt.Sprintf(" [staged: %d]", entry.StagedCount)
		}
		harness := tui.SanitizeText(nonEmptyStr(mt.Harness, "unknown"))
		profile := tui.SanitizeText(nonEmptyStr(mt.Profile, "default"))
		plainHead := fmt.Sprintf("PID %d%s  %s  profile=%s%s", mt.PID, selfMark, harness, profile, stagedBadge)
		switch {
		case lipgloss.Width(plainHead) > maxW:
			for _, hl := range wrapIndentedClean("", "  ", plainHead, maxW) {
				if entry.HasStaged && !m.theme.NoColor {
					if idx := strings.Index(hl, "[staged:"); idx >= 0 {
						lines = append(lines, m.theme.Title.Render(hl[:idx])+m.theme.StatusWarn.Render(hl[idx:]))
						continue
					}
				}
				lines = append(lines, m.theme.Title.Render(hl))
			}
		case !m.theme.NoColor:
			pidPart := m.theme.Title.Render(fmt.Sprintf("PID %d", mt.PID))
			selfPart := ""
			if selfMark != "" {
				selfPart = m.theme.StatusOK.Render(selfMark)
			}
			harnessPart := m.theme.StatusInfo.Render(harness)
			profilePart := m.theme.Text.Render("profile=" + profile)
			stagedPart := ""
			if stagedBadge != "" {
				stagedPart = m.theme.StatusWarn.Render(stagedBadge)
			}
			lines = append(lines, pidPart+selfPart+"  "+harnessPart+"  "+profilePart+stagedPart)
		default:
			lines = append(lines, m.theme.Title.Render(plainHead))
		}

		cwd := mt.CWD
		if cwd == "" {
			cwd = mt.ProjectRoot
		}
		if home != "" && cwd != "" {
			cwd = fsutil.Tilde(cwd, home)
		}
		cwd = tui.SanitizeText(cwd)
		if cwd != "" {
			for _, cl := range wrapIndentedClean("  ", "    ", "cwd: "+cwd, maxW) {
				lines = append(lines, m.theme.Muted.Render(cl))
			}
		}

		if panes := mux.NonEmptyPanes(mt.Panes); len(panes) > 0 {
			sanitizedPanes := make([]string, len(panes))
			for j, p := range panes {
				sanitizedPanes[j] = tui.SanitizeText(p)
			}
			for _, pLine := range wrapIndentedClean("  ", "    ", "panes: "+strings.Join(sanitizedPanes, ", "), maxW) {
				lines = append(lines, m.theme.Text.Render(pLine))
			}
		}
		if entry.InspectErr != "" {
			for _, el := range wrapIndentedClean("  ", "    ", "peer probe: unavailable", maxW) {
				lines = append(lines, m.theme.Muted.Render(el))
			}
		}
	}
	return lines
}
