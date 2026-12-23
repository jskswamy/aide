package modal

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/permchat"
)

type askTabCloseMsg struct{}
type openAskTabMsg struct{}

// AskModel is the BubbleTea sub-model for Tab 1 (Ask).
// It hosts an embedded permchat.Model and preserves its warm helper session
// across tab switches until the modal exits or restarts.
type AskModel struct {
	draft      *DraftState
	theme      tui.Theme
	agentQuery AgentQueryDeps
	chat       *permchat.Model
	width      int
	height     int
}

// NewAskModel creates Tab 1's sub-model backed by draft and agentQuery deps.
func NewAskModel(draft *DraftState, deps AgentQueryDeps, theme tui.Theme) AskModel {
	return AskModel{
		draft:      draft,
		theme:      theme,
		agentQuery: deps,
	}
}

// EnsureOpen lazily creates and pre-warms the embedded permchat session.
// Subsequent calls reuse the live conversation and warm helper process.
func (m *AskModel) EnsureOpen() tea.Cmd {
	if m.draft == nil {
		return nil
	}
	if m.chat != nil {
		if m.width > 0 && m.height > 0 {
			m.chat.SetSize(m.width, m.height)
		}
		return nil
	}
	scope := m.draft.EffectiveScope()
	var sess *agentquery.Session
	var posture agentquery.PostureSnapshot
	var initErr string
	if m.agentQuery.Session != nil {
		s, p, err := m.agentQuery.Session(scope)
		if err != nil {
			initErr = err.Error()
		} else {
			sess = s
			posture = p
		}
	}
	harnessName := m.agentQuery.Harness
	if harnessName == "" {
		harnessName = posture.Harness
	}
	if harnessName == "" {
		harnessName = m.draft.Baseline.Harness
	}

	var chips []permchat.SuggestionChip
	if m.draft.Inspect != nil {
		for i, c := range m.draft.Inspect.Effective.SuggestedCaps {
			chips = append(chips, permchat.SuggestionChip{
				ID:     fmt.Sprintf("sug-%d", i),
				Kind:   session.ProposalKindCapability,
				Value:  c.Name,
				Source: "detected",
			})
		}
	}
	seenEPERM := make(map[string]bool, len(posture.ObservedEPERMs))
	for i, ep := range posture.ObservedEPERMs {
		if ep == "" || seenEPERM[ep] {
			continue
		}
		seenEPERM[ep] = true
		chips = append(chips, permchat.SuggestionChip{
			ID:     fmt.Sprintf("eperm-%d", i),
			Kind:   session.ProposalKindReadable,
			Value:  ep,
			Source: "eperm",
		})
	}

	var activeGuards []string
	if m.draft.Inspect != nil {
		activeGuards = m.draft.Inspect.Effective.ActiveGuards
	}
	w := m.width
	if w <= 0 {
		w = 72
	}
	h := m.height
	if h <= 0 {
		h = 18
	}
	pm := permchat.New(permchat.Config{
		Theme:               m.theme,
		ProfileName:         m.draft.Baseline.Profile,
		Harness:             harnessName,
		ProjectRoot:         m.draft.ProjectRoot,
		HomeDir:             m.draft.HomeDir,
		Config:              m.agentQuery.Config,
		PathVars:            m.draft.PathVars(),
		DefaultScope:        scope,
		LockScope:           false,
		StartUnfocused:      true,
		LazyWarm:            true,
		AllowPresetFork:     false,
		Embedded:            true,
		ActiveGuards:        activeGuards,
		DetectedSuggestions: chips,
		Session:             sess,
		Width:               w,
		Height:              h,
	})
	if initErr != "" {
		pm.SetError(initErr)
	}
	m.chat = &pm
	// LazyWarm keeps helper spawning deferred until the user submits a prompt.
	return nil
}

// FocusPromptLazy focuses the embedded permchat prompt without eagerly
// spawning the helper process.
func (m *AskModel) FocusPromptLazy() {
	if m.chat != nil {
		m.chat.FocusPromptLazy()
	}
}

// CloseSession cancels any in-flight query and tears down the persistent helper.
func (m *AskModel) CloseSession() {
	if m.chat != nil {
		m.chat.CloseSession()
		m.chat = nil
	}
}

// IsCapturingInput reports whether Tab 6 is actively capturing keyboard input.
func (m AskModel) IsCapturingInput() bool {
	return m.chat != nil && m.chat.IsCapturingInput()
}

// CanConsumeEnter reports whether Enter should be handled by Tab 6 directly.
func (m AskModel) CanConsumeEnter() bool {
	return m.chat != nil
}

// HandleEsc unwinds in-flight queries, details, or filters before leaving Tab 6.
func (m *AskModel) HandleEsc() bool {
	if m.chat != nil {
		return m.chat.HandleEsc()
	}
	return false
}

// Update processes resize, keyboard, mouse, and async permchat messages.
func (m AskModel) Update(msg tea.Msg) (AskModel, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		m.width = max(ws.Width, 1)
		m.height = max(ws.Height, 1)
		if m.chat != nil {
			m.chat.SetSize(m.width, m.height)
		}
		return m, nil
	}
	if m.chat == nil {
		return m, nil
	}
	switch pmsg := msg.(type) {
	case permchat.CloseMsg:
		m.chat.Cancel()
		return m, func() tea.Msg { return askTabCloseMsg{} }
	case permchat.ConfirmMsg:
		if m.draft != nil {
			if err := m.draft.StageProposal(pmsg.Result.Scope, pmsg.Result.Selected); err != nil {
				m.chat.SetError(err.Error())
				return m, nil
			}
		}
		return m, func() tea.Msg { return permChatConfirmedMsg{} }
	}
	pm, cmd := m.chat.Update(msg)
	m.chat = &pm
	return m, cmd
}

// View renders the embedded Ask Agent split-pane view.
func (m AskModel) View(width, height int) string {
	if m.chat == nil {
		return ""
	}
	pc := *m.chat
	pc.SetSize(max(width, 1), max(height, 1))
	return pc.View()
}
