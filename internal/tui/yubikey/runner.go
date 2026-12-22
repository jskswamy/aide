package yubikey

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"golang.org/x/term"

	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
)

const fastPathDelay = 80 * time.Millisecond

// IsInteractiveTerminal reports whether both in and out are OS files attached
// to interactive terminals (TTY). Non-TTY callers must fail fast without ANSI.
func IsInteractiveTerminal(in io.Reader, out io.Writer) bool {
	inF, inOK := in.(*os.File)
	outF, outOK := out.(*os.File)
	if !inOK || !outOK {
		return false
	}
	inFd, outFd := inF.Fd(), outF.Fd()
	if inFd > math.MaxInt || outFd > math.MaxInt {
		return false
	}
	return term.IsTerminal(int(inFd)) && term.IsTerminal(int(outFd))
}

// RunActionWithIO executes fn using a YubiKey-aware *plugin.ClientUI inside a
// standalone BubbleTea overlay over explicit input/output streams (for Cobra
// CLI commands and creack/pty tests). Fails fast with ErrNotTTY (emitting zero
// ANSI) when either stream is not an interactive terminal.
func RunActionWithIO(ctx context.Context, in io.Reader, out io.Writer, title string, fn func(ui *plugin.ClientUI) error) error {
	_, err := RunActionWithIOResult(ctx, in, out, title, fn)
	return err
}

// RunActionWithIOResult behaves like RunActionWithIO and also reports whether
// the interactive BubbleTea overlay was launched (prompted == true). Fast-path
// completions within fastPathDelay and early errors (ErrNotTTY, nil fn) return
// prompted == false.
func RunActionWithIOResult(ctx context.Context, in io.Reader, out io.Writer, title string, fn func(ui *plugin.ClientUI) error) (prompted bool, err error) {
	if !IsInteractiveTerminal(in, out) {
		return false, ErrNotTTY
	}
	if fn == nil {
		return false, errors.New("yubikey action function cannot be nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sess := Start(ctx, func(_ context.Context, ui *plugin.ClientUI) error {
		return fn(ui)
	})

	// Allow fast software X25519 keys or immediate errors to complete without
	// flashing the terminal alternate screen.
	var firstPrompt *Prompt
	var firstEvent *Event
	timer := time.NewTimer(fastPathDelay)
	defer timer.Stop()

	select {
	case err := <-sess.errCh:
		if sess.IsCancelled() && err == nil {
			return false, ErrCancelled
		}
		return false, err
	case p := <-sess.promptCh:
		firstPrompt = &p
	case ev := <-sess.eventCh:
		select {
		case err := <-sess.errCh:
			if sess.IsCancelled() && err == nil {
				return false, ErrCancelled
			}
			return false, err
		default:
		}
		firstEvent = &ev
	case <-timer.C:
	}

	w, h := terminalSize(in, out)
	theme := tui.DefaultTheme()
	m := newRunnerModel(sess, theme, title, w, h, firstPrompt, firstEvent)

	progCtx, progCancel := context.WithCancel(ctx)
	defer progCancel()

	prog := tea.NewProgram(
		m,
		tea.WithContext(progCtx),
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithColorProfile(tui.EnvColorProfile()),
		tea.WithWindowSize(w, h),
	)

	finalModel, runErr := prog.Run()
	progCancel()

	var fm runnerModel
	if parsed, ok := finalModel.(runnerModel); ok {
		fm = parsed
	} else {
		fm = m
	}

	if fm.done {
		if sess.IsCancelled() && fm.doneErr == nil {
			return true, ErrCancelled
		}
		return true, fm.doneErr
	}

	// Program aborted early (e.g. Ctrl+C or context cancellation): signal
	// cancel and wait briefly for background goroutine cleanup.
	sess.Cancel()
	sess.WaitDrain(DefaultDrainTimeout)
	if err := sess.Err(); err != nil {
		return true, err
	}
	if runErr != nil {
		if errors.Is(runErr, tea.ErrProgramKilled) || errors.Is(runErr, tea.ErrInterrupted) {
			return true, ErrCancelled
		}
		return true, runErr
	}
	return true, ErrCancelled
}

// RunDecryptWithIO decrypts storePath interactively via RunActionWithIO.
func RunDecryptWithIO(ctx context.Context, in io.Reader, out io.Writer, storePath string) (map[string]string, error) {
	values, _, err := RunDecryptWithIOResult(ctx, in, out, storePath)
	return values, err
}

// RunDecryptWithIOResult decrypts storePath interactively via
// RunActionWithIOResult and reports whether the BubbleTea overlay was shown.
func RunDecryptWithIOResult(ctx context.Context, in io.Reader, out io.Writer, storePath string) (values map[string]string, prompted bool, err error) {
	var result map[string]string
	prompted, err = RunActionWithIOResult(ctx, in, out, "Unlocking Secrets", func(ui *plugin.ClientUI) error {
		loaded, decErr := secrets.LoadSecretsMapWithUI(storePath, ui)
		if decErr != nil {
			return decErr
		}
		result = loaded
		return nil
	})
	if err != nil {
		clear(result)
		return nil, prompted, err
	}
	return result, prompted, nil
}

type runnerModel struct {
	sess    *Session
	theme   tui.Theme
	modal   Modal
	initCmd tea.Cmd
	width   int
	height  int
	done    bool
	doneErr error
}

func newRunnerModel(sess *Session, theme tui.Theme, title string, w, h int, firstPrompt *Prompt, firstEvent *Event) runnerModel {
	if strings.TrimSpace(title) == "" {
		title = "Hardware Key Prompt"
	}
	modal := NewModal(theme, title, DefaultTouchWaitMsg)
	modal.SetSize(w, h)
	if firstEvent != nil {
		modal.HandleEvent(*firstEvent)
	}
	var initCmd tea.Cmd
	if firstPrompt != nil {
		initCmd = modal.HandlePrompt(*firstPrompt)
	}
	return runnerModel{
		sess:    sess,
		theme:   theme,
		modal:   modal,
		initCmd: initCmd,
		width:   max(w, 16),
		height:  max(h, 8),
	}
}

func (m runnerModel) Init() tea.Cmd {
	if m.initCmd != nil {
		return tea.Batch(m.initCmd, m.sess.WaitCmd())
	}
	return m.sess.WaitCmd()
}

func (m runnerModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(msg.Width, 16)
		m.height = max(msg.Height, 8)
		m.modal.SetSize(m.width, m.height)
		return m, nil

	case PromptMsg:
		if msg.Session != m.sess {
			return m, nil
		}
		cmd := m.modal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, m.sess.WaitCmd())

	case EventMsg:
		if msg.Session != m.sess {
			return m, nil
		}
		m.modal.HandleEvent(msg.Event)
		return m, m.sess.WaitCmd()

	case DoneMsg:
		if msg.Session != m.sess {
			return m, nil
		}
		m.done = true
		m.doneErr = msg.Err
		return m, tea.Quit

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			m.sess.Cancel()
			return m, tea.Quit
		}
		var cmd tea.Cmd
		m.modal, cmd = m.modal.Update(msg, m.sess)
		return m, cmd
	}
	return m, nil
}

func (m runnerModel) View() tea.View {
	rendered := m.modal.View(m.width, m.height)
	centered := lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, rendered)
	v := tea.NewView(centered)
	v.AltScreen = true
	return v
}

func terminalSize(in io.Reader, out io.Writer) (int, int) {
	for _, stream := range []any{out, in} {
		if f, ok := stream.(*os.File); ok {
			fd := f.Fd()
			if fd <= math.MaxInt {
				if w, h, err := term.GetSize(int(fd)); err == nil && w > 0 && h > 0 {
					return w, h
				}
			}
		}
	}
	return 80, 24
}
