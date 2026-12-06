package yubikey

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

// Modal renders and drives age-plugin prompts (PIN/value input, yes/no
// confirmation, touch wait, and cancelling drain status) either as a standalone
// floating box (View) or embedded inline inside another modal (ViewLines).
type Modal struct {
	theme      tui.Theme
	idleTitle  string
	idleStatus string
	statusMsg  string
	prompt     Prompt
	cancelling bool
	kvInput    tui.KeyValueInput
	width      int
	height     int
}

// NewModal constructs a YubiKey / age-plugin Modal with configurable idle text.
func NewModal(theme tui.Theme, idleTitle, idleStatus string) Modal {
	if strings.TrimSpace(idleTitle) == "" {
		idleTitle = "Unlocking Secrets"
	}
	if strings.TrimSpace(idleStatus) == "" {
		idleStatus = DefaultTouchWaitMsg
	}
	return Modal{
		theme:      theme,
		idleTitle:  idleTitle,
		idleStatus: idleStatus,
		statusMsg:  idleStatus,
		kvInput:    tui.NewKeyValueInput(theme),
	}
}

// Reset clears active prompts, cancelling state, and input focus back to idle.
func (m *Modal) Reset() {
	m.statusMsg = m.idleStatus
	m.prompt = Prompt{}
	m.cancelling = false
	m.kvInput.Blur()
}

// SetIdle updates the idle title and status used when no prompt is active.
func (m *Modal) SetIdle(title, status string) {
	if strings.TrimSpace(title) != "" {
		m.idleTitle = title
	}
	if strings.TrimSpace(status) != "" {
		m.idleStatus = status
		if m.prompt.Kind == PromptNone && !m.cancelling {
			m.statusMsg = status
		}
	}
}

// SetSize adjusts the Modal's viewport bounds and input field width.
func (m *Modal) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 8)
	_, _, innerW, _, _, _ := modalFrameDims(m.width, m.height)
	m.kvInput.SetWidth(max(innerW, 12))
}

// Cancelling reports whether the user pressed Esc and the modal is still
// waiting for the background hardware plugin goroutine (doneCh) to exit.
func (m Modal) Cancelling() bool {
	return m.cancelling
}

// Prompt returns the currently active Prompt.
func (m Modal) Prompt() Prompt {
	return m.prompt
}

// StatusMsg returns the current status message shown in PromptNone state.
func (m Modal) StatusMsg() string {
	return m.statusMsg
}

// KVInput exposes the internal KeyValueInput for integration inspection.
func (m Modal) KVInput() tui.KeyValueInput {
	return m.kvInput
}

// HandleEvent updates status text from non-blocking DisplayMessage or WaitTimer
// callbacks. While cancelling (waiting on hardware timeout), status is preserved.
func (m *Modal) HandleEvent(ev Event) {
	if m.cancelling {
		return
	}
	if ev.IsWaitTimer {
		m.statusMsg = DefaultTouchWaitMsg
		return
	}
	msg := tui.SanitizeText(ev.Message)
	if strings.TrimSpace(msg) != "" {
		m.statusMsg = msg
	} else {
		m.statusMsg = DefaultTouchWaitMsg
	}
}

// HandlePrompt activates the UI input or confirmation prompt for p. Ignored once
// the modal has entered cancelling state.
func (m *Modal) HandlePrompt(p Prompt) tea.Cmd {
	if m.cancelling {
		return nil
	}
	p.PluginName = tui.SanitizeText(p.PluginName)
	p.Prompt = tui.SanitizeText(p.Prompt)
	p.Yes = tui.SanitizeText(p.Yes)
	p.No = tui.SanitizeText(p.No)
	m.prompt = p
	_, _, innerW, _, _, _ := modalFrameDims(m.width, m.height)
	m.kvInput.SetWidth(max(innerW, 12))
	if p.Kind == PromptRequestValue {
		promptLabel := strings.TrimSpace(p.Prompt)
		if promptLabel == "" {
			promptLabel = "PIN"
		}
		if !strings.HasSuffix(promptLabel, ":") && !strings.HasSuffix(promptLabel, ": ") {
			promptLabel += ": "
		} else if strings.HasSuffix(promptLabel, ":") {
			promptLabel += " "
		}
		if p.Secret {
			return m.kvInput.FocusSecret(promptLabel, "")
		}
		return m.kvInput.FocusSingle(promptLabel, "")
	}
	m.kvInput.Blur()
	return nil
}

// Update handles keyboard input while a Session is running. Mouse events are
// always swallowed to prevent click-through.
func (m Modal) Update(msg tea.Msg, sess *Session) (Modal, tea.Cmd) {
	return m.UpdateWithHandlers(
		msg,
		func() { sess.Cancel() },
		func(r Reply) { sess.SendReply(r) },
	)
}

// UpdateWithHandlers handles keyboard input using explicit cancel and reply
// callbacks (allowing callers such as dashboard commitSession to share one
// prompt/Esc state machine cleanly).
func (m Modal) UpdateWithHandlers(msg tea.Msg, onCancel func(), onReply func(Reply)) (Modal, tea.Cmd) {
	if _, isMouse := msg.(tea.MouseMsg); isMouse {
		return m, nil
	}

	cancel := func() {
		if onCancel != nil {
			onCancel()
		}
	}
	reply := func(r Reply) {
		if onReply != nil {
			onReply(r)
		}
	}

	switch m.prompt.Kind {
	case PromptRequestValue:
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.kvInput, sub, cmd = m.kvInput.Update(msg)
		if sub.Cancelled {
			m.kvInput.Blur()
			m.prompt = Prompt{}
			m.cancelling = true
			m.statusMsg = "Cancelling..."
			cancel()
			reply(Reply{Err: ErrCancelled})
			return m, cmd
		}
		if sub.Submitted {
			val := sub.Value
			m.kvInput.Blur()
			m.prompt = Prompt{}
			m.statusMsg = DefaultTouchWaitMsg
			reply(Reply{Value: val})
			return m, cmd
		}
		return m, cmd

	case PromptConfirm:
		km, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return m, nil
		}
		switch strings.ToLower(km.String()) {
		case "y", "enter":
			m.prompt = Prompt{}
			m.statusMsg = DefaultTouchWaitMsg
			reply(Reply{ChoseYes: true})
		case "n":
			m.prompt = Prompt{}
			m.statusMsg = "Declined..."
			reply(Reply{ChoseYes: false})
		case "esc":
			m.prompt = Prompt{}
			m.cancelling = true
			m.statusMsg = "Cancelling..."
			cancel()
			reply(Reply{Err: ErrCancelled})
		}
		return m, nil

	case PromptNone:
		km, ok := msg.(tea.KeyPressMsg)
		if !ok {
			return m, nil
		}
		if strings.ToLower(km.String()) == "esc" && !m.cancelling {
			m.cancelling = true
			m.statusMsg = CancellingTouchWaitMsg
			cancel()
		}
		return m, nil
	}
	return m, nil
}

// ViewLines renders the modal's title, prompt/input/status body, and hints as
// styled lines suitable for inline embedding (e.g. inside Quick Menu).
func (m Modal) ViewLines(innerW, innerH int) []string {
	innerW = max(innerW, 12)
	innerH = max(innerH, 3)

	title := nonEmpty(m.idleTitle, "Unlocking Secrets")
	if m.cancelling {
		title = "Cancelling Hardware Prompt"
	} else if m.prompt.Kind != PromptNone {
		title = "YubiKey / Age Prompt"
		if m.prompt.PluginName != "" {
			title = "Age Plugin (" + m.prompt.PluginName + ")"
		}
	}

	var lines []string
	lines = append(lines, m.theme.Title.Render(tui.Truncate(title, innerW)))

	switch m.prompt.Kind {
	case PromptRequestValue:
		if m.prompt.Prompt != "" && innerH >= 4 {
			for _, w := range tui.WrapText(m.prompt.Prompt, innerW) {
				lines = append(lines, m.theme.Text.Render(tui.Truncate(w, innerW)))
			}
		}
		lines = append(lines, strings.Split(m.kvInput.View(innerW), "\n")...)
		lines = append(lines, tui.RenderKeyHints(m.theme, "Enter:submit  Esc:cancel", innerW))

	case PromptConfirm:
		for _, w := range tui.WrapText(m.prompt.Prompt, innerW) {
			lines = append(lines, m.theme.Text.Render(tui.Truncate(w, innerW)))
		}
		yesLabel := nonEmpty(m.prompt.Yes, "yes")
		noLabel := nonEmpty(m.prompt.No, "no")
		hint := fmt.Sprintf("y:%s  n:%s  Esc:cancel", yesLabel, noLabel)
		lines = append(lines, tui.RenderKeyHints(m.theme, hint, innerW))

	default:
		status := nonEmpty(m.statusMsg, m.idleStatus)
		statusStyle := m.theme.StatusInfo
		hint := "Esc:cancel  Ctrl+C:cancel & quit"
		if m.cancelling {
			statusStyle = m.theme.StatusWarn
			hint = "Waiting for hardware touch/timeout...  Ctrl+C:force quit"
		}
		for _, w := range tui.WrapText(status, innerW) {
			lines = append(lines, statusStyle.Render(tui.Truncate(w, innerW)))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, hint, innerW))
	}

	return lines
}

// View renders the centered YubiKey modal box sized for termW x termH.
func (m Modal) View(termW, termH int) string {
	termW = max(termW, 12)
	termH = max(termH, 6)
	boxW, boxH, innerW, innerH, useBorder, padX := modalFrameDims(termW, termH)

	lines := m.ViewLines(innerW, innerH)
	contentH := min(len(lines), innerH)
	content := clampModalLines(strings.Join(lines, "\n"), innerW, contentH)

	var rendered string
	if useBorder {
		rendered = m.theme.ModalBox.Padding(0, padX).Width(boxW).Render(content)
	} else {
		rendered = content
	}
	return clampViewport(rendered, boxW, min(contentH+2, boxH))
}

func modalFrameDims(termW, termH int) (boxW, boxH, innerW, innerH int, useBorder bool, padX int) {
	termW = max(termW, 1)
	termH = max(termH, 1)

	switch {
	case termW >= 28 && termH >= 10:
		boxW = min(termW-4, 76)
		boxH = min(termH-2, 20)
		useBorder = true
		padX = 1
		innerW = max(boxW-4, 1)
		innerH = max(boxH-2, 1)
	case termW >= 12 && termH >= 6:
		boxW = termW
		boxH = termH
		useBorder = true
		padX = 0
		innerW = max(boxW-2, 1)
		innerH = max(boxH-2, 1)
	default:
		boxW = termW
		boxH = termH
		useBorder = false
		padX = 0
		innerW = termW
		innerH = termH
	}
	return boxW, boxH, innerW, innerH, useBorder, padX
}

func clampModalLines(s string, width, height int) string {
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

func clampViewport(s string, maxW, maxH int) string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > maxH {
		raw = raw[:maxH]
	}
	for i := range raw {
		if lipgloss.Width(raw[i]) > maxW {
			raw[i] = tui.Truncate(raw[i], maxW)
		}
	}
	return strings.Join(raw, "\n")
}

func nonEmpty(v, fallback string) string {
	if strings.TrimSpace(v) != "" {
		return v
	}
	return fallback
}
