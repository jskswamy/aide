package sessionhost

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"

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

func modalColorProfile() colorprofile.Profile {
	if os.Getenv("NO_COLOR") != "" {
		return colorprofile.ASCII
	}
	prof := colorprofile.Env(os.Environ())
	if prof < colorprofile.ANSI && os.Getenv("TERM") != "dumb" {
		prof = colorprofile.ANSI
	}
	return prof
}

// Run displays a centered modal with session permissions/status over a dimmed
// plain-text backdrop of the underlying VT screen.
func (d *defaultModalRunner) Run(ctx context.Context, req ModalRequest) (ModalResult, error) {
	subCtx, subCancel := context.WithCancel(ctx)
	defer subCancel()

	m := newDefaultModalModel(req)
	opts := []tea.ProgramOption{
		tea.WithContext(subCtx),
		tea.WithInput(req.Input),
		tea.WithOutput(req.Output),
		tea.WithColorProfile(modalColorProfile()),
		tea.WithoutSignalHandler(),
	}
	if req.Cols > 0 && req.Rows > 0 {
		opts = append(opts, tea.WithWindowSize(req.Cols, req.Rows))
	}
	prog := tea.NewProgram(m, opts...)

	var resizeDone chan struct{}
	if req.ResizeCh != nil {
		resizeDone = make(chan struct{})
		go func() {
			defer close(resizeDone)
			for {
				select {
				case <-subCtx.Done():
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
	subCancel()
	if resizeDone != nil {
		<-resizeDone
	}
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

	case tea.PasteMsg:
		// Ignore bracketed paste bursts in the default modal so pasted text
		// never triggers Esc, restart, or quit shortcuts.
		return m, nil

	case tea.KeyPressMsg:
		if m.req.Hotkey != 0 && m.req.Hotkey != 0x1b && matchesControlByte(msg, m.req.Hotkey) {
			m.result = ModalResult{
				Outcome:      ModalOutcomeForwardHotkey,
				ForwardBytes: []byte{m.req.Hotkey},
			}
			return m, tea.Quit
		}
		switch msg.Code {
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
		default:
			if msg.Mod&^(tea.ModShift|tea.ModCapsLock|tea.ModNumLock) != 0 {
				return m, nil
			}
			switch msg.Text {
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
		}
	}
	return m, nil
}

func matchesControlByte(km tea.KeyPressMsg, b byte) bool {
	if b < 0x01 || b > 0x1f || b == 0x1b {
		return false
	}
	mod := km.Mod &^ (tea.ModCapsLock | tea.ModNumLock)
	switch {
	case b == 0x09:
		return (mod == tea.ModCtrl && km.Code == 'i') || (mod == 0 && km.Code == tea.KeyTab)
	case b == 0x0d:
		return (mod == tea.ModCtrl && km.Code == 'm') || (mod == 0 && km.Code == tea.KeyEnter)
	case b <= 0x1a:
		return mod == tea.ModCtrl && km.Code == rune(b+0x60)
	case b == 0x1c, b == 0x1d:
		return mod == tea.ModCtrl && km.Code == rune(b+0x40)
	case b == 0x1e:
		if mod != tea.ModCtrl && mod != (tea.ModCtrl|tea.ModShift) {
			return false
		}
		return km.Code == '^' || km.Code == '6'
	case b == 0x1f:
		if mod != tea.ModCtrl && mod != (tea.ModCtrl|tea.ModShift) {
			return false
		}
		return km.Code == '_' || km.Code == '-'
	default:
		return false
	}
}

func (m defaultModalModel) View() tea.View {
	outerW := min(max(m.width-4, 16), 74)
	if m.width < outerW {
		outerW = max(m.width, 1)
	}

	titleStyle := lipgloss.NewStyle().Bold(true)
	dimStyle := lipgloss.NewStyle().Faint(true)
	boxStyle := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		Padding(1, 2).
		Width(outerW)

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

	lines := strings.Split(placed, "\n")
	if len(lines) > m.height {
		lines = lines[:m.height]
	}
	if strings.TrimSpace(m.req.PlainBackdrop) != "" {
		bgLines := strings.Split(m.req.PlainBackdrop, "\n")
		for i, fg := range lines {
			if strings.TrimSpace(fg) != "" {
				continue
			}
			if i < len(bgLines) {
				if cleanBG := sanitizeControlChars(bgLines[i]); cleanBG != "" {
					lines[i] = dimStyle.MaxWidth(m.width).Render(cleanBG)
				}
			}
		}
	}
	clampStyle := lipgloss.NewStyle().MaxWidth(m.width)
	for i, line := range lines {
		if lipgloss.Width(line) > m.width {
			lines[i] = clampStyle.Render(line)
		}
	}
	content := strings.Join(lines, "\n")

	v := tea.NewView(content)
	v.AltScreen = false
	v.DisableBracketedPasteMode = true
	v.MouseMode = tea.MouseModeNone
	return v
}

func sanitizeControlChars(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\t' {
			b.WriteByte(' ')
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func nonEmpty(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}
