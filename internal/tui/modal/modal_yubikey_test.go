package modal_test

import (
	"bytes"
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"

	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

type cmdStepper struct {
	msgCh chan tea.Msg
}

func newCmdStepper() *cmdStepper {
	return &cmdStepper{msgCh: make(chan tea.Msg, 32)}
}

func (s *cmdStepper) dispatch(c tea.Cmd) {
	if c == nil {
		return
	}
	go func() {
		msg := c()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				s.dispatch(sub)
			}
			return
		}
		s.msgCh <- msg
	}()
}

func (s *cmdStepper) next(t *testing.T) tea.Msg {
	t.Helper()
	select {
	case msg := <-s.msgCh:
		return msg
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for next async BubbleTea message")
		return nil
	}
}

func (s *cmdStepper) pumpUntil(t *testing.T, m modal.Model, match func(tea.Msg) bool) (modal.Model, tea.Msg) {
	t.Helper()
	for {
		msg := s.next(t)
		tm, nextCmd := m.Update(msg)
		m = mustModel(t, tm)
		s.dispatch(nextCmd)
		if match(msg) {
			return m, msg
		}
	}
}

func TestModalRun_InlineYubiKeyPINAndRestartPTY(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}
	t.Parallel()

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 88})

	var outMu sync.Mutex
	var ptyOut bytes.Buffer
	confirmSeen := make(chan struct{})
	pinPromptSeen := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		var sentConfirm, sentPIN bool
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				outMu.Lock()
				ptyOut.Write(buf[:n])
				clean := stripModalANSI(ptyOut.String())
				outMu.Unlock()
				if !sentConfirm && strings.Contains(clean, "1 staged") {
					sentConfirm = true
					close(confirmSeen)
				}
				if !sentPIN && strings.Contains(clean, "Enter hardware PIN") {
					sentPIN = true
					close(pinPromptSeen)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var gotPIN atomic.Value
	req := testModalRequest(t.TempDir())
	req.Cols = 88
	req.Rows = 24
	req.Input = pts
	req.Output = pts
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
		ui, ok := secrets.ClientUIFromContext(ctx)
		if !ok {
			return errors.New("missing ClientUI in ValidateApply context")
		}
		pin, perr := ui.RequestValue("yubikey", "Enter hardware PIN", true)
		if perr != nil {
			return perr
		}
		gotPIN.Store(pin)
		if pin != "123456" {
			return errors.New("bad PIN")
		}
		return nil
	}

	resCh := make(chan modal.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, rerr := modal.Run(context.Background(), req)
		errCh <- rerr
		resCh <- res
	}()

	select {
	case <-confirmSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for initial modal render")
	}
	if _, err := ptmx.Write([]byte("A")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := ptmx.Write([]byte("y")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-pinPromptSeen:
	case <-time.After(5 * time.Second):
		outMu.Lock()
		snap := stripModalANSI(ptyOut.String())
		outMu.Unlock()
		t.Fatalf("timed out waiting for inline PIN prompt:\n%s", snap)
	}
	if _, err := ptmx.Write([]byte("123456\r")); err != nil {
		t.Fatal(err)
	}

	if rerr := <-errCh; rerr != nil {
		t.Fatalf("modal.Run error = %v", rerr)
	}
	res := <-resCh
	_ = pts.Close()
	_ = ptmx.Close()
	<-readerDone

	if res.Outcome != modal.OutcomeRestart {
		t.Fatalf("res.Outcome = %v, want OutcomeRestart", res.Outcome)
	}
	if got, _ := gotPIN.Load().(string); got != "123456" {
		t.Fatalf("captured PIN = %q, want 123456", got)
	}
}

func TestModalConfirm_EscDuringTouchWaitBlocksRetryUntilDone(t *testing.T) {
	t.Parallel()
	req := testModalRequest(t.TempDir())
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}

	releaseTouch := make(chan struct{})
	var attempt atomic.Int32
	req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
		n := attempt.Add(1)
		if n == 1 {
			ui, _ := secrets.ClientUIFromContext(ctx)
			_ = ui.DisplayMessage("yubikey", "Touch your YubiKey...")
			<-releaseTouch
			return errors.New("token interaction cancelled after timeout")
		}
		return nil
	}

	m := modal.NewModel(req)
	tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModel(t, tm)

	tm2, cmd := m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m = mustModel(t, tm2)

	stepper := newCmdStepper()
	stepper.dispatch(cmd)

	// Wait for EventMsg entering PromptNone touch wait.
	m, _ = stepper.pumpUntil(t, m, func(msg tea.Msg) bool {
		_, ok := msg.(yubikey.EventMsg)
		return ok
	})

	// Press Esc during PromptNone -> enters cancelling wait state & blocks retry.
	tmEsc, escCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m = mustModel(t, tmEsc)
	if escCmd != nil {
		t.Fatal("Esc during hardware touch wait must not immediately quit modal")
	}
	if view := stripModalANSI(m.View().Content); !strings.Contains(view, yubikey.CancellingTouchWaitMsg) {
		t.Fatalf("expected %q in view:\n%s", yubikey.CancellingTouchWaitMsg, view)
	}

	// Immediate retry must be blocked while background goroutine still holds hardware lock.
	tmRetry, retryCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModel(t, tmRetry)
	if retryCmd != nil {
		t.Fatal("immediate retry must be blocked before doneCh/DoneMsg completes")
	}
	if attempt.Load() != 1 {
		t.Fatalf("attempt count = %d, want 1 while still cancelling", attempt.Load())
	}

	// Hardware timeout unwinds -> DoneMsg arrives -> retry is now unlocked!
	close(releaseTouch)
	m, _ = stepper.pumpUntil(t, m, func(msg tea.Msg) bool {
		_, ok := msg.(yubikey.DoneMsg)
		return ok
	})
	if !m.Confirming() {
		t.Fatal("cancelled apply should stay on confirmation view so user can retry")
	}

	tm2nd, cmd2nd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = mustModel(t, tm2nd)
	if cmd2nd == nil {
		t.Fatal("retry after DoneMsg should now start second validation")
	}
	msgOK := cmd2nd()
	tmDone, quitCmd := m.Update(msgOK)
	m = mustModel(t, tmDone)
	if quitCmd == nil || m.Result().Outcome != modal.OutcomeRestart {
		t.Fatalf("expected OutcomeRestart after clean retry, got outcome=%v quit=%v", m.Result().Outcome, quitCmd != nil)
	}
}

func TestModalConfirm_DeadlinePausesDuringInteractivePromptsAndTouches(t *testing.T) {
	t.Run("PIN wait exceeding ValidateTimeout succeeds", func(t *testing.T) {
		t.Parallel()
		req := testModalRequest(t.TempDir())
		req.ValidateTimeout = 60 * time.Millisecond
		req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
		req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
			time.Sleep(15 * time.Millisecond)
			ui, _ := secrets.ClientUIFromContext(ctx)
			pin, err := ui.RequestValue("yubikey", "PIN", true)
			if err != nil {
				return err
			}
			if pin != "1234" {
				return errors.New("wrong pin")
			}
			time.Sleep(10 * time.Millisecond)
			return ctx.Err()
		}

		m := modal.NewModel(req)
		tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		tm2, cmd := mustModel(t, tm).Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		m = mustModel(t, tm2)

		stepper := newCmdStepper()
		stepper.dispatch(cmd)
		m, _ = stepper.pumpUntil(t, m, func(msg tea.Msg) bool {
			_, ok := msg.(yubikey.PromptMsg)
			return ok
		})

		// Deliberately wait well beyond 60ms ValidateTimeout while interactive PIN dialog is open.
		time.Sleep(140 * time.Millisecond)
		for _, r := range "1234" {
			nextTM, _ := m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			m = mustModel(t, nextTM)
		}
		submitTM, submitCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = mustModel(t, submitTM)
		stepper.dispatch(submitCmd)

		m, _ = stepper.pumpUntil(t, m, func(msg tea.Msg) bool {
			_, ok := msg.(yubikey.DoneMsg)
			return ok
		})
		if m.Result().Outcome != modal.OutcomeRestart {
			t.Fatalf("expected OutcomeRestart with paused deadline, got outcome=%v view:\n%s", m.Result().Outcome, stripModalANSI(m.View().Content))
		}
	})

	t.Run("touch wait exceeding ValidateTimeout succeeds", func(t *testing.T) {
		t.Parallel()
		req := testModalRequest(t.TempDir())
		req.ValidateTimeout = 60 * time.Millisecond
		req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
		req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
			ui, _ := secrets.ClientUIFromContext(ctx)
			_ = ui.DisplayMessage("yubikey", "Touch key...")
			time.Sleep(140 * time.Millisecond)
			return ctx.Err()
		}

		m := modal.NewModel(req)
		tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		tm2, cmd := mustModel(t, tm).Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		m = mustModel(t, tm2)

		stepper := newCmdStepper()
		stepper.dispatch(cmd)
		m, _ = stepper.pumpUntil(t, m, func(msg tea.Msg) bool {
			_, ok := msg.(yubikey.DoneMsg)
			return ok
		})
		if m.Result().Outcome != modal.OutcomeRestart {
			t.Fatalf("expected OutcomeRestart during touch wait, got outcome=%v view:\n%s", m.Result().Outcome, stripModalANSI(m.View().Content))
		}
	})

	t.Run("stuck non-interactive validation hits ValidateTimeout", func(t *testing.T) {
		t.Parallel()
		req := testModalRequest(t.TempDir())
		req.ValidateTimeout = 60 * time.Millisecond
		req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
		req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
				return nil
			}
		}

		m := modal.NewModel(req)
		tm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		tm2, cmd := mustModel(t, tm).Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
		m = mustModel(t, tm2)
		doneMsg := cmd()
		tmDone, quitCmd := m.Update(doneMsg)
		m = mustModel(t, tmDone)
		if quitCmd != nil {
			t.Fatal("timed out validation must keep confirm screen open")
		}
		if view := stripModalANSI(m.View().Content); !strings.Contains(view, "timed out") {
			t.Fatalf("expected timeout error in view:\n%s", view)
		}
	})
}

func TestModalRun_CtrlCDrainsInlineYubiKeySession(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("PTY test requires POSIX")
	}
	t.Parallel()

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 88})

	var outMu sync.Mutex
	var ptyOut bytes.Buffer
	promptSeen := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		var sawPrompt bool
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				outMu.Lock()
				ptyOut.Write(buf[:n])
				clean := stripModalANSI(ptyOut.String())
				outMu.Unlock()
				if !sawPrompt && strings.Contains(clean, "Blocking prompt") {
					sawPrompt = true
					close(promptSeen)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var workerCleaned atomic.Bool
	workerReturned := make(chan struct{})
	req := testModalRequest(t.TempDir())
	req.Cols = 88
	req.Rows = 24
	req.Input = pts
	req.Output = pts
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	req.ValidateApply = func(ctx context.Context, _ *modal.DraftState) error {
		defer close(workerReturned)
		ui, _ := secrets.ClientUIFromContext(ctx)
		_, _ = ui.RequestValue("yubikey", "Blocking prompt", true)
		time.Sleep(40 * time.Millisecond)
		workerCleaned.Store(true)
		return ctx.Err()
	}

	doneRun := make(chan modal.Result, 1)
	go func() {
		res, _ := modal.Run(context.Background(), req)
		doneRun <- res
	}()

	time.Sleep(40 * time.Millisecond)
	_, _ = ptmx.Write([]byte("Ay"))
	select {
	case <-promptSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for inline prompt")
	}

	// Ctrl+C must wait for workerReturned/WaitDrain before modal.Run returns.
	if _, err := ptmx.Write([]byte{0x03}); err != nil {
		t.Fatal(err)
	}
	res := <-doneRun
	_ = pts.Close()
	_ = ptmx.Close()
	<-readerDone

	if res.Outcome != modal.OutcomeClose {
		t.Fatalf("Ctrl+C outcome = %v, want OutcomeClose", res.Outcome)
	}
	if !workerCleaned.Load() {
		t.Fatal("modal.Run returned before WaitDrain let ValidateApply finish cleanup")
	}
	select {
	case <-workerReturned:
	default:
		t.Fatal("workerReturned not closed before modal.Run exited")
	}
}
