package modal

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/mux"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
)

type sessionsLoadedMsg struct {
	entries []SessionEntry
	err     error
}

// SessionsModel is the read-only BubbleTea sub-model for Tab 4 (Active Sessions).
type SessionsModel struct {
	deps           SessionsDeps
	theme          tui.Theme
	loading        bool
	entries        []SessionEntry
	loadErr        string
	viewport       viewport.Model
	scrollOffset   int
	sized          bool
	lastRenderSize *atomic.Uint64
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
	vp := viewport.New(60, 12)
	theme.ApplyViewportStyles(&vp)
	m := SessionsModel{
		deps:           deps,
		theme:          theme,
		loading:        deps.Discover != nil,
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

// IsCapturingInput reports false because Tab 4 is read-only.
func (m SessionsModel) IsCapturingInput() bool {
	return false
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
		m.viewport.Width = maxW
		m.viewport.Height = max(maxH-2, 1)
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
	case tea.KeyMsg:
		switch msg.Type {
		case tea.KeyUp:
			m.scrollBy(-1)
			return m, nil
		case tea.KeyPgUp:
			m.scrollBy(-m.pageStep())
			return m, nil
		case tea.KeyDown:
			m.scrollBy(1)
			return m, nil
		case tea.KeyPgDown:
			m.scrollBy(m.pageStep())
			return m, nil
		case tea.KeyRunes:
			switch string(msg.Runes) {
			case "j":
				m.scrollBy(1)
				return m, nil
			case "k":
				m.scrollBy(-1)
				return m, nil
			case "r":
				return m, m.loadSessionsCmd()
			}
		default:
		}
	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-1)
		case tea.MouseButtonWheelDown:
			m.scrollBy(1)
		default:
		}
		return m, nil
	}
	return m, nil
}

func (m SessionsModel) renderDimensions() (int, int) {
	return resolveRenderDimensions(m.lastRenderSize, m.sized, m.viewport.Width, m.viewport.Height)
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
	m.viewport.Width = w
	m.viewport.Height = h
	m.viewport.SetContent(strings.Join(rendered, "\n"))
	m.viewport.SetYOffset(m.scrollOffset)
}

func (m *SessionsModel) loadSessionsCmd() tea.Cmd {
	if m.deps.Discover == nil {
		return nil
	}
	m.loading = true
	deps := m.deps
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

	title := fmt.Sprintf("Active Sessions (%d)", len(m.entries))
	header := m.theme.SectionHeader.Render(tui.Truncate(title, maxW))
	footer := tui.RenderKeyHints(m.theme, "r:refresh  j/k:scroll  (read-only)", maxW)

	rendered := splitRenderedLines(m.buildBodyLines(maxW))
	bodyH := max(maxH-2, 1)
	if m.lastRenderSize != nil {
		m.lastRenderSize.Store(packRenderSize(maxW, bodyH))
	}
	if len(rendered) <= bodyH {
		out := append([]string{header}, rendered...)
		out = append(out, footer)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	maxOffset := len(rendered) - bodyH
	offset := min(max(m.scrollOffset, 0), maxOffset)
	vp := m.viewport
	vp.Width = maxW
	vp.Height = bodyH
	vp.SetContent(strings.Join(rendered, "\n"))
	vp.SetYOffset(offset)
	return header + "\n" + vp.View() + "\n" + footer
}

func (m SessionsModel) buildBodyLines(maxW int) []string {
	if m.loading && len(m.entries) == 0 {
		return []string{m.theme.Muted.Render(tui.Truncate("discovering active sessions...", maxW))}
	}
	if m.loadErr != "" {
		return []string{tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.loadErr}.Render(m.theme, maxW)}
	}
	if len(m.entries) == 0 {
		return []string{m.theme.Muted.Render(tui.Truncate("(no active aide sessions)", maxW))}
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
		switch {
		case entry.HasStaged:
			head := fmt.Sprintf("PID %d%s  %s  profile=%s%s",
				mt.PID,
				selfMark,
				nonEmptyStr(mt.Harness, "unknown"),
				nonEmptyStr(mt.Profile, "default"),
				stagedBadge,
			)
			lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate(head, maxW)))
		case !m.theme.NoColor:
			pidPart := m.theme.Title.Render(fmt.Sprintf("PID %d", mt.PID))
			selfPart := ""
			if selfMark != "" {
				selfPart = m.theme.StatusOK.Render(selfMark)
			}
			harnessPart := m.theme.StatusInfo.Render(nonEmptyStr(mt.Harness, "unknown"))
			profilePart := m.theme.Text.Render("profile=" + nonEmptyStr(mt.Profile, "default"))
			lines = append(lines, tui.Truncate(pidPart+selfPart+"  "+harnessPart+"  "+profilePart, maxW))
		default:
			head := fmt.Sprintf("PID %d%s  %s  profile=%s",
				mt.PID,
				selfMark,
				nonEmptyStr(mt.Harness, "unknown"),
				nonEmptyStr(mt.Profile, "default"),
			)
			lines = append(lines, m.theme.Title.Render(tui.Truncate(head, maxW)))
		}

		cwd := mt.CWD
		if cwd == "" {
			cwd = mt.ProjectRoot
		}
		if home != "" && cwd != "" {
			cwd = homepath.Tilde(cwd, home)
		}
		if cwd != "" {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  cwd: "+cwd, maxW)))
		}

		if panes := mux.NonEmptyPanes(mt.Panes); len(panes) > 0 {
			for _, pLine := range wrapIndentedLine("  ", "panes: "+strings.Join(panes, ", "), maxW) {
				lines = append(lines, m.theme.Text.Render(pLine))
			}
		}
		if entry.InspectErr != "" {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  peer probe: unavailable", maxW)))
		}
	}
	return lines
}
