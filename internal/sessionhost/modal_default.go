package sessionhost

import (
	"context"
	"fmt"
	"io"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

// ModalOutcome describes why a ModalRunner exited.
type ModalOutcome int

const (
	// ModalOutcomeClose returns to PassThrough and restores the shadow VT screen.
	ModalOutcomeClose ModalOutcome = iota
	// ModalOutcomeForwardHotkey returns to PassThrough, restores VT, and forwards ForwardBytes to the child PTY.
	ModalOutcomeForwardHotkey
	// ModalOutcomeRestart confirms a validated hot restart with optional ChangeSet.
	ModalOutcomeRestart
	// ModalOutcomeOpenDashboard requests launching the standalone dashboard.
	ModalOutcomeOpenDashboard
)

// ModalRequest carries the snapshot and callbacks passed to a ModalRunner.
type ModalRequest struct {
	PlainBackdrop   string
	Cols            int
	Rows            int
	Hotkey          byte
	SessionState    session.State
	Staged          *session.ChangeSet
	Inspect         *sessionctl.InspectResponse
	HostPID         int
	StateDir        string
	HomeDir         string
	RuntimeDir      string
	Input           io.Reader
	Output          io.Writer
	ResizeCh        <-chan [2]int
	OnStage         func(cs session.ChangeSet) error
	OnDiscard       func() error
	BuildDiagnose   func(ctx context.Context) (string, error)
	ValidateRestart func(ctx context.Context, cs *session.ChangeSet) error
}

// ModalResult captures the user's decision when the modal closes.
type ModalResult struct {
	Outcome       ModalOutcome
	ChangeSet     *session.ChangeSet
	ForwardBytes  []byte
	BeforeRestart func(ctx context.Context) (rollback func(), err error)
	AfterRestart  func(ctx context.Context) error
}

// ModalRunner runs the interactive mid-session modal inside the host-managed
// alternate screen (\x1b[?1049h .. \x1b[?1049l).
type ModalRunner interface {
	Run(ctx context.Context, req ModalRequest) (ModalResult, error)
}

type defaultModalRunner struct{}

// Run displays a centered modal with session permissions/status over a dimmed
// plain-text backdrop of the underlying VT screen.
func (d *defaultModalRunner) Run(ctx context.Context, req ModalRequest) (ModalResult, error) {
	m := newDefaultModalModel(req)
	opts := []tea.ProgramOption{
		tea.WithContext(ctx),
		tea.WithInput(req.Input),
		tea.WithOutput(req.Output),
		tea.WithoutSignalHandler(),
		tea.WithoutBracketedPaste(),
	}
	prog := tea.NewProgram(m, opts...)

	if req.ResizeCh != nil {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case sz, ok := <-req.ResizeCh:
					if !ok {
						return
					}
					prog.Send(tea.WindowSizeMsg{Width: sz[0], Height: sz[1]})
				}
			}
		}()
	}

	finalModel, err := prog.Run()
	if err != nil && ctx.Err() == nil {
		return ModalResult{Outcome: ModalOutcomeClose}, err
	}
	if fm, ok := finalModel.(defaultModalModel); ok {
		return fm.result, nil
	}
	return ModalResult{Outcome: ModalOutcomeClose}, nil
}

type defaultModalModel struct {
	req        ModalRequest
	width      int
	height     int
	confirming bool
	result     ModalResult
}

func newDefaultModalModel(req ModalRequest) defaultModalModel {
	w, h := req.Cols, req.Rows
	if w <= 0 {
		w = 80
	}
	if h <= 0 {
		h = 24
	}
	return defaultModalModel{
		req:    req,
		width:  w,
		height: h,
		result: ModalResult{Outcome: ModalOutcomeClose},
	}
}

func (m defaultModalModel) Init() tea.Cmd {
	return nil
}

func (m defaultModalModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		return m, nil

	case tea.KeyMsg:
		if msg.Paste {
			// Ignore bracketed paste bursts in the default modal so pasted text
			// never triggers Esc, restart, or quit shortcuts.
			return m, nil
		}
		if m.req.Hotkey != 0 && m.req.Hotkey != 0x1b && len(msg.Runes) == 0 && isControlKey(msg.Type, m.req.Hotkey) {
			m.result = ModalResult{
				Outcome:      ModalOutcomeForwardHotkey,
				ForwardBytes: []byte{m.req.Hotkey},
			}
			return m, tea.Quit
		}
		switch msg.Type {
		case tea.KeyEsc:
			if m.confirming {
				m.confirming = false
				return m, nil
			}
			m.result = ModalResult{Outcome: ModalOutcomeClose}
			return m, tea.Quit
		case tea.KeyEnter:
			if !m.confirming {
				m.confirming = true
				return m, nil
			}
			m.result = ModalResult{
				Outcome:   ModalOutcomeRestart,
				ChangeSet: m.req.Staged,
			}
			return m, tea.Quit
		case tea.KeyRunes:
			s := string(msg.Runes)
			switch s {
			case "q":
				m.result = ModalResult{Outcome: ModalOutcomeClose}
				return m, tea.Quit
			case "r":
				m.confirming = true
				return m, nil
			case "y", "Y":
				if m.confirming {
					m.result = ModalResult{
						Outcome:   ModalOutcomeRestart,
						ChangeSet: m.req.Staged,
					}
					return m, tea.Quit
				}
			case "n", "N":
				if m.confirming {
					m.confirming = false
					return m, nil
				}
			}
		default:
		}
	}
	return m, nil
}

func isControlKey(kt tea.KeyType, b byte) bool {
	return kt >= 0x01 && kt <= 0x1f && byte(kt) == b // #nosec G115 -- KeyType bounded to 0x01..0x1f
}

func (m defaultModalModel) View() string {
	boxWidth := min(max(m.width-8, 44), 72)

	titleStyle := lipgloss.NewStyle().Bold(true)
	dimStyle := lipgloss.NewStyle().Faint(true)
	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(boxWidth)

	st := m.req.SessionState
	caps := "none"
	if len(st.WithCaps) > 0 {
		caps = strings.Join(st.WithCaps, ", ")
	}
	netMode := st.NetworkMode
	if netMode == "" {
		if st.UnrestrictedNetwork {
			netMode = "unrestricted"
		} else {
			netMode = "outbound"
		}
	}

	var body strings.Builder
	body.WriteString(titleStyle.Render("Permissions  |  Runtime  |  Diagnostics  |  Sessions"))
	body.WriteString("\n\n")
	fmt.Fprintf(&body, "Profile:  %s\n", nonEmpty(st.Profile, "default"))
	fmt.Fprintf(&body, "Harness:  %s\n", nonEmpty(st.Harness, "unknown"))
	fmt.Fprintf(&body, "Caps:     %s\n", caps)
	fmt.Fprintf(&body, "Network:  %s\n", netMode)
	if st.Gateway != "" {
		fmt.Fprintf(&body, "Gateway:  %s\n", st.Gateway)
	}
	if m.req.Staged != nil && !m.req.Staged.IsEmpty() {
		body.WriteString("\nStaged changes pending confirmation.\n")
	}
	body.WriteString("\n")
	if m.confirming {
		body.WriteString(titleStyle.Render("Restart harness with current permissions? [Enter/y: confirm, Esc/n: cancel]"))
	} else {
		body.WriteString(dimStyle.Render("Esc: resume  •  r/Enter: restart  •  Ctrl+]: forward key"))
	}

	card := boxStyle.Render(body.String())
	placed := lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, card)

	if strings.TrimSpace(m.req.PlainBackdrop) == "" {
		return placed
	}

	bgLines := strings.Split(m.req.PlainBackdrop, "\n")
	fgLines := strings.Split(placed, "\n")
	out := make([]string, len(fgLines))
	for i, fg := range fgLines {
		if strings.TrimSpace(fg) != "" {
			out[i] = fg
			continue
		}
		if i < len(bgLines) && bgLines[i] != "" {
			out[i] = dimStyle.MaxWidth(m.width).Render(bgLines[i])
		}
	}
	return strings.Join(out, "\n")
}

func nonEmpty(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}
