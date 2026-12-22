package sessionhost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
	"golang.org/x/term"

	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

type fakeModalRunner struct {
	run func(ctx context.Context, req ModalRequest) (ModalResult, error)
}

func (f *fakeModalRunner) Run(ctx context.Context, req ModalRequest) (ModalResult, error) {
	return f.run(ctx, req)
}

func closeTestPTY(ptmx, tty *os.File, drainDone <-chan struct{}) {
	_, _ = ptmx.Write([]byte{'\n'})
	_ = tty.Close()
	if drainDone != nil {
		<-drainDone
	}
	_ = ptmx.Close()
}

func startTestHost(t *testing.T, ptmx, tty *os.File, drainDone <-chan struct{}, cfg Config) (<-chan error, func()) {
	t.Helper()

	var closePTYOnce sync.Once
	cleanupPTY := func() {
		closePTYOnce.Do(func() {
			closeTestPTY(ptmx, tty, drainDone)
		})
	}

	h, err := NewHost(cfg)
	if err != nil {
		cleanupPTY()
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		rerr := h.Run(runCtx)
		close(finished)
		errCh <- rerr
	}()

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			runCancel()
			select {
			case <-finished:
			case <-time.After(5 * time.Second):
				t.Errorf("timeout waiting for Host.Run exit during cleanup")
			}
			cleanupPTY()
		})
	}
	return errCh, cleanup
}

func testSessionState(t *testing.T) session.State {
	t.Helper()
	st, err := session.NewState(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = t.TempDir()
	st.ProjectRoot = st.CWD
	st.Profile = "work"
	st.Harness = "claude"
	return st
}

func TestHost_PassThroughEchoAndExit42(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "READY_PT") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	st := testSessionState(t)
	tok := "outer-token-123"
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterToken:  tok,
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary:      "/bin/sh",
			Args:        []string{"/bin/sh", "-c", "printf 'READY_PT\\n'; IFS= read -r line; printf 'ECHO:%s\\n' \"$line\"; exit 42"},
			Env:         []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:       st,
			KeptCLIArgs: []string{"--profile", "work"},
		},
	})
	defer cleanup()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for READY_PT")
	}

	_, _ = ptmx.Write([]byte("hello-host\n"))
	err = <-errCh
	cleanup()

	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 42 {
		t.Fatalf("Run err = %v, want ExitError(42)", err)
	}
	out := outBuf.String()
	if !strings.Contains(out, "ECHO:hello-host") {
		t.Errorf("missing ECHO:hello-host in %q", out)
	}
	if !strings.Contains(out, ":clear=1:mac=") {
		t.Errorf("normal non-zero exit must emit OSC 7577 clear=1; got %q", out)
	}
}

func TestHost_ModalOpen_DrainsLargeOutputAndRestoresVTOnEsc(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	trigger := filepath.Join(t.TempDir(), "go")
	doneFile := filepath.Join(t.TempDir(), "done")
	script := fmt.Sprintf(`printf 'READY_MODAL\n'
while [ ! -f %q ]; do sleep 0.02; done
i=0
while [ $i -lt 2000 ]; do
  printf 'LINE_%%04d_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ\n' $i
  i=$((i+1))
done
printf 'END_DRAIN_SENTINEL\n'
touch %q
IFS= read -r line
exit 0
`, trigger, doneFile)

	var outBuf syncBuffer
	ready := make(chan struct{})
	altEntered := make(chan struct{})
	altExited := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 8192)
		var r1, r2, r3 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "READY_MODAL") {
					r1 = true
					close(ready)
				}
				if !r2 && strings.Contains(snap, "\x1b[?1049h") {
					r2 = true
					close(altEntered)
				}
				if !r3 && strings.Contains(snap, "\x1b[?1049l") {
					r3 = true
					close(altExited)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-ready
	_, _ = ptmx.Write([]byte{0x1D})
	select {
	case <-altEntered:
	case <-time.After(5 * time.Second):
		t.Fatalf("modal did not enter alt-screen; out=%q", outBuf.String())
	}

	if err := os.WriteFile(trigger, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(8 * time.Second)
	drained := false
	for time.Now().Before(deadline) {
		if _, statErr := os.Stat(doneFile); statErr == nil {
			drained = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !drained {
		t.Fatal("child blocked on >128KB PTY write while ModalOpen")
	}

	_, _ = ptmx.Write([]byte{0x1B})
	select {
	case <-altExited:
	case <-time.After(5 * time.Second):
		t.Fatalf("Esc did not exit modal alt-screen; out=%q", outBuf.String())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Run error = %v", runErr)
	}
	cleanup()

	out := outBuf.String()
	idx := strings.LastIndex(out, "\x1b[?1049l")
	if idx < 0 || !strings.Contains(out[idx:], "END_DRAIN_SENTINEL") {
		t.Errorf("FormatterFormatVT restore missing END_DRAIN_SENTINEL after Esc")
	}
}

func TestHost_ModalOpen_HotkeyForwardsLiteralAndTail(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	logFile := filepath.Join(t.TempDir(), "in.log")
	script := fmt.Sprintf(`printf 'READY_FWD\n'
dd bs=1 count=2 2>/dev/null > %q
exit 0
`, logFile)

	var outBuf syncBuffer
	ready := make(chan struct{})
	altEntered := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var r1, r2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "READY_FWD") {
					r1 = true
					close(ready)
				}
				if !r2 && strings.Contains(snap, "\x1b[?1049h") {
					r2 = true
					close(altEntered)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-ready
	_, _ = ptmx.Write([]byte{0x1D})
	<-altEntered
	_, _ = ptmx.Write([]byte{0x1D, '\n'})

	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Run error = %v", runErr)
	}
	cleanup()

	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte{0x1D, '\n'}) {
		t.Errorf("forwarded bytes = %q, want {0x1D, '\\n'}", got)
	}
}

func TestHost_ModalOpen_KittyHotkeyForwardsAndEmitsPush1(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	logFile := filepath.Join(t.TempDir(), "in.log")
	script := fmt.Sprintf(`printf 'READY_KITTY\n'
dd bs=1 count=2 2>/dev/null > %q
exit 0
`, logFile)

	var outBuf syncBuffer
	ready := make(chan struct{})
	altEntered := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var r1, r2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "READY_KITTY") {
					r1 = true
					close(ready)
				}
				if !r2 && strings.Contains(snap, "\x1b[?1049h") && strings.Contains(snap, "\x1b[>1u") {
					r2 = true
					close(altEntered)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for READY_KITTY")
	}
	// Open modal via Kitty-encoded Ctrl+].
	_, _ = ptmx.Write([]byte("\x1b[93;5u"))
	select {
	case <-altEntered:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for modal alt-screen + \\x1b[>1u; out=%q", outBuf.String())
	}

	// Send Kitty Ctrl+] + '\n' while modal is open: must close modal and
	// forward literal 0x1D + '\n' to the child PTY. (Split-chunk CSI buffering
	// while StateModalOpen is deterministically covered in paste_test.go.)
	_, _ = ptmx.Write([]byte("\x1b[93;5u\n"))

	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("Run error = %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for Host.Run exit; out=%q", outBuf.String())
	}
	cleanup()
	if strings.Contains(outBuf.String(), "\x1b[>0u") {
		t.Fatalf("openModal emitted deprecated \\x1b[>0u push: %q", outBuf.String())
	}

	got, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte{0x1D, '\n'}) {
		t.Errorf("forwarded bytes = %q, want {0x1D, '\\n'}", got)
	}
}

func TestHost_ModalOpen_ChildExitsDuringModalCleansUp(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	modalStarted := make(chan struct{})
	modalCanceled := make(chan struct{})
	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "SHORT_CHILD") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		ModalRunner: &fakeModalRunner{
			run: func(ctx context.Context, _ ModalRequest) (ModalResult, error) {
				close(modalStarted)
				<-ctx.Done()
				close(modalCanceled)
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'SHORT_CHILD\\n'; sleep 0.25; exit 9"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-ready
	_, _ = ptmx.Write([]byte{0x1D})
	<-modalStarted
	err = <-errCh
	cleanup()

	select {
	case <-modalCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("modal was not canceled when child exited")
	}
	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 9 {
		t.Fatalf("err = %v, want ExitError(9)", err)
	}
	if !strings.Contains(outBuf.String(), "\x1b[?1049l") {
		t.Errorf("missing alt-screen exit when child died during modal")
	}
}

func TestHost_DefaultModalModel_RendersPermissionsAndHandlesKeys(t *testing.T) {
	t.Parallel()

	st := testSessionState(t)
	st.WithCaps = []string{"k8s"}
	st.Gateway = "corp"
	req := ModalRequest{
		PlainBackdrop: "BACKDROP_LINE_1\nBACKDROP_LINE_2",
		Cols:          80,
		Rows:          24,
		Hotkey:        0x1D,
		SessionState:  st,
		Staged:        &session.ChangeSet{WithCaps: []string{"docker"}},
	}

	m := newDefaultModalModel(req)
	v := m.View()
	if v.AltScreen || !v.DisableBracketedPasteMode || v.MouseMode != tea.MouseModeNone {
		t.Errorf("unexpected View options: AltScreen=%v DisableBracketedPasteMode=%v MouseMode=%v", v.AltScreen, v.DisableBracketedPasteMode, v.MouseMode)
	}
	view := v.Content
	if !strings.Contains(view, "Permissions") || !strings.Contains(view, "k8s") || !strings.Contains(view, "BACKDROP_LINE_1") {
		t.Errorf("modal View missing expected content:\n%s", view)
	}

	// Paste msg must be ignored (neither Esc nor restart).
	m2, cmd := m.Update(tea.PasteMsg{Content: "r"})
	dm2, ok := m2.(defaultModalModel)
	if !ok || cmd != nil || dm2.confirming {
		t.Errorf("pasted 'r' should not enter confirming state")
	}

	// Enter -> confirming, second Enter -> ModalOutcomeRestart.
	m3, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	dm3, ok := m3.(defaultModalModel)
	if !ok || !dm3.confirming {
		t.Fatal("expected Enter to open confirmation prompt")
	}
	if !strings.Contains(dm3.View().Content, "Restart harness") {
		t.Errorf("confirming view missing prompt")
	}
	m4, cmd4 := dm3.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	dm4, ok := m4.(defaultModalModel)
	if !ok || cmd4 == nil || dm4.result.Outcome != ModalOutcomeRestart {
		t.Errorf("second Enter should trigger ModalOutcomeRestart")
	}

	// Esc exits with ModalOutcomeClose.
	m5, cmd5 := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	dm5, ok := m5.(defaultModalModel)
	if !ok || cmd5 == nil || dm5.result.Outcome != ModalOutcomeClose {
		t.Errorf("Esc should trigger ModalOutcomeClose")
	}

	// Ctrl+] forwards hotkey byte.
	m6, cmd6 := m.Update(tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl})
	dm6, ok := m6.(defaultModalModel)
	if !ok || cmd6 == nil || dm6.result.Outcome != ModalOutcomeForwardHotkey {
		t.Errorf("Ctrl+] should trigger ModalOutcomeForwardHotkey")
	}

	// PlainBackdrop control characters (C0/C1/DEL/ESC) are stripped and tabs become spaces.
	dirtyReq := req
	dirtyReq.PlainBackdrop = "BG\t\x1b[31mRED\x07\x7f\u009bC1\r\nLINE2"
	dirtyView := newDefaultModalModel(dirtyReq).View().Content
	if strings.Contains(dirtyView, "\x07") || strings.Contains(dirtyView, "\x7f") || strings.Contains(dirtyView, "\u009b") || strings.Contains(dirtyView, "\t") {
		t.Errorf("PlainBackdrop leaked control characters in View:\n%q", dirtyView)
	}
	if !strings.Contains(dirtyView, "BG [31mREDC1") {
		t.Errorf("PlainBackdrop sanitized text missing in View:\n%q", dirtyView)
	}

	// Narrow and short viewports clamp every line to <= width and <= height rows.
	for _, sz := range [][2]int{{40, 12}, {18, 8}, {10, 24}} {
		smallReq := req
		smallReq.Cols = sz[0]
		smallReq.Rows = sz[1]
		smallReq.PlainBackdrop = strings.Repeat("X", 120) + "\n" + strings.Repeat("Y", 120)
		content := newDefaultModalModel(smallReq).View().Content
		lines := strings.Split(content, "\n")
		if len(lines) > sz[1] {
			t.Errorf("%dx%d: rendered %d rows, want <= %d", sz[0], sz[1], len(lines), sz[1])
		}
		for i, line := range lines {
			if w := lipgloss.Width(line); w > sz[0] {
				t.Errorf("%dx%d: row %d width = %d, want <= %d (%q)", sz[0], sz[1], i, w, sz[0], line)
			}
		}
	}
}

func TestHost_OuterOSC7577_TapUpdateSIGCONTAndSignalGating(t *testing.T) {
	t.Parallel()

	t.Run("tap updates session store and emits outer 7577; SIGCONT re-emits", func(t *testing.T) {
		t.Parallel()

		store := session.NewStore(t.TempDir())
		st := testSessionState(t)
		if err := store.Save(st); err != nil {
			t.Fatal(err)
		}

		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

		// Child reads its OSC7577_TOKEN from env, emits a valid signed 7577 + a forged 7577, then waits.
		script := `printf 'BOOT\n'
TOK="$OSC7577_TOKEN"
BODY="pid=$$:time=1700000000:argv=$(printf '%s' "claude --session-id child-id-99" | base64 | tr -d '\n')"
# Wait: each argv element is base64 comma-separated:
A1=$(printf 'claude' | base64 | tr -d '\n')
A2=$(printf '%s' '--resume' | base64 | tr -d '\n')
A3=$(printf 'child-id-99' | base64 | tr -d '\n')
BODY="pid=$$:time=1700000000:argv=$A1,$A2,$A3"
if command -v shasum >/dev/null 2>&1; then
  MAC=$(printf '%s' "${BODY}:${TOK}" | shasum -a 256 | awk '{print $1}')
else
  MAC=$(printf '%s' "${BODY}:${TOK}" | sha256sum | awk '{print $1}')
fi
printf '\033]7577;%s:mac=%s\033\\' "$BODY" "$MAC"
printf '\033]7577;pid=99:time=1:argv=Zm9yZ2Vk:mac=0000000000000000000000000000000000000000000000000000000000000000\033\\'
printf 'TAP_SENT\n'
IFS= read -r line
exit 0
`
		sigCh := make(chan os.Signal, 4)
		var outBuf syncBuffer
		tapSent := make(chan struct{})
		drainDone := make(chan struct{})
		go func() {
			defer close(drainDone)
			tmp := make([]byte, 4096)
			signaled := false
			for {
				n, rerr := ptmx.Read(tmp)
				if n > 0 {
					_, _ = outBuf.Write(tmp[:n])
					if !signaled && strings.Contains(outBuf.String(), "TAP_SENT") {
						signaled = true
						close(tapSent)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()

		outerToken := "host-outer-tok-1234567890"
		errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
			OuterToken:   outerToken,
			OuterStdin:   tty,
			OuterStdout:  tty,
			Stderr:       io.Discard,
			SessionStore: store,
			HomeDir:      t.TempDir(),
			SignalCh:     sigCh,
			Initial: &GenerationSpec{
				Binary:      "/bin/sh",
				Args:        []string{"/bin/sh", "-c", script},
				Env:         []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:       st,
				KeptCLIArgs: []string{"--profile", "work"},
			},
		})
		defer cleanup()

		<-tapSent
		waitCond := func(desc string, fn func() bool) {
			t.Helper()
			deadline := time.Now().Add(2 * time.Second)
			for !fn() {
				if time.Now().After(deadline) {
					t.Fatalf("timed out waiting for %s", desc)
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		waitCond("tap store update and initial outer frames", func() bool {
			loaded, lerr := store.Load(st.AideSessionID)
			return lerr == nil && loaded.HarnessSessionID == "child-id-99" &&
				strings.Count(outBuf.String(), "\x1b]7577;") >= 2
		})
		sigCh <- syscall.SIGCONT
		waitCond("SIGCONT outer OSC 7577 frame", func() bool {
			return strings.Count(outBuf.String(), "\x1b]7577;") >= 3
		})
		_, _ = ptmx.Write([]byte("DONE\n"))

		if err := <-errCh; err != nil {
			t.Fatalf("Run error = %v", err)
		}
		cleanup()

		loaded, err := store.Load(st.AideSessionID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.HarnessSessionID != "child-id-99" {
			t.Errorf("HarnessSessionID = %q, want child-id-99", loaded.HarnessSessionID)
		}
		out := outBuf.String()
		if strings.Contains(out, "Zm9yZ2Vk") {
			t.Errorf("forged child OSC 7577 leaked to outer stdout")
		}
		// Should have at least 3 non-clear outer frames (start, tap update, SIGCONT) + 1 clear=1 frame.
		if !strings.Contains(out, ":clear=1:mac=") {
			t.Errorf("missing clear=1 on normal exit")
		}
	})

	t.Run("SIGTERM never emits clear=1", func(t *testing.T) {
		t.Parallel()

		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

		sigCh := make(chan os.Signal, 2)
		var outBuf syncBuffer
		ready := make(chan struct{})
		drainDone := make(chan struct{})
		go func() {
			defer close(drainDone)
			tmp := make([]byte, 4096)
			signaled := false
			for {
				n, rerr := ptmx.Read(tmp)
				if n > 0 {
					_, _ = outBuf.Write(tmp[:n])
					if !signaled && strings.Contains(outBuf.String(), "ALIVE_SIG") {
						signaled = true
						close(ready)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()

		errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
			OuterToken:  "outer-tok-sig",
			OuterStdin:  tty,
			OuterStdout: tty,
			Stderr:      io.Discard,
			HomeDir:     t.TempDir(),
			SignalCh:    sigCh,
			Initial: &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "printf 'ALIVE_SIG\\n'; sleep 10"},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  testSessionState(t),
			},
		})
		defer cleanup()

		<-ready
		sigCh <- syscall.SIGTERM
		if termErr := <-errCh; termErr == nil {
			t.Errorf("expected non-zero exit error on SIGTERM")
		}
		cleanup()

		if strings.Contains(outBuf.String(), "clear=1") {
			t.Fatalf("SIGTERM must NEVER emit clear=1; got %q", outBuf.String())
		}
	})
}

func TestHost_TermiosMakeRawAndRestoreOnExitAndSIGTSTP(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var makeRawCount, restoreCount atomic.Int32
	sigCh := make(chan os.Signal, 4)
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	var outBuf syncBuffer
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "RAW_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		SignalCh:    sigCh,
		IsTerminal:  func(int) bool { return true },
		MakeRaw: func(int) (*term.State, error) {
			makeRawCount.Add(1)
			return &term.State{}, nil
		},
		RestoreTerm: func(int, *term.State) error {
			restoreCount.Add(1)
			return nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'RAW_READY\\n'; IFS= read -r l"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for RAW_READY")
	}

	waitCountAtLeast := func(counter *atomic.Int32, want int32, label string) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if counter.Load() >= want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %s >= %d (got %d)", label, want, counter.Load())
	}

	sigCh <- syscall.SIGTSTP
	waitCountAtLeast(&restoreCount, 1, "RestoreTerm after SIGTSTP")
	sigCh <- syscall.SIGCONT
	waitCountAtLeast(&makeRawCount, 2, "MakeRaw after SIGCONT")
	_, _ = ptmx.Write([]byte("bye\n"))
	if err := <-errCh; err != nil {
		t.Fatalf("Run error = %v", err)
	}
	cleanup()

	if makeRawCount.Load() < 2 {
		t.Errorf("MakeRaw count = %d, want >= 2 (start + SIGCONT)", makeRawCount.Load())
	}
	if restoreCount.Load() < 2 {
		t.Errorf("RestoreTerm count = %d, want >= 2 (SIGTSTP + exit)", restoreCount.Load())
	}
}

func TestHost_Restarting_ValidateBeforeKillSIGKILLAndDiagnose(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	store := session.NewStore(t.TempDir())
	st := testSessionState(t)
	_ = store.Save(st)

	// Gen 1 traps SIGTERM (to exercise SIGKILL escalation after GraceTimeout!) and echoes stdin.
	// Gen 2 reads extra fd 3 via sh and prints GEN2_OK + exits.
	gen1Script := `trap '' TERM
printf 'GEN1_LIVE\n'
while IFS= read -r line; do
  printf 'G1:%s\n' "$line"
done
`
	gen2Script := `printf 'GEN2_OK\n'
IFS= read -r line
exit 0
`

	// Prepare an extra file to verify ApplyResult.Close() is called immediately after start.
	extraF, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = extraF.Close() })

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 30, Cols: 100})

	var hostRef *Host
	hostReady := make(chan struct{})
	var failPrep atomic.Bool
	failPrep.Store(true)

	var gotGens []diag.GenerationReport
	var exitCalled atomic.Bool

	var outBuf syncBuffer
	g1Ready := make(chan struct{})
	g2Ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var b1, b2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !b1 && strings.Contains(snap, "GEN1_LIVE") {
					b1 = true
					close(g1Ready)
				}
				if !b2 && strings.Contains(snap, "GEN2_OK") {
					b2 = true
					close(g2Ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var stderrBuf syncBuffer
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterToken:   "outer-restart-tok",
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       &stderrBuf,
		SessionStore: store,
		HomeDir:      home,
		Diagnose:     true,
		GraceTimeout: 120 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef = h
			close(hostReady)
		},
		OnExit: func(_ int, gens []diag.GenerationReport) {
			gotGens = gens
			exitCalled.Store(true)
		},
		PrepareGeneration: func(_ context.Context, candidate session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			if failPrep.Load() {
				return nil, errors.New("simulated SOPS failure")
			}
			ef, oerr := os.Open(os.DevNull)
			if oerr != nil {
				return nil, oerr
			}
			args := []string{"/bin/sh", "-c", gen2Script}
			return &GenerationSpec{
				Binary:   "/bin/sh",
				Args:     args,
				Env:      []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", "OPENAI_API_KEY=sk-secret-value"},
				ApplyRes: sandbox.ApplyResult{ExtraFiles: []*os.File{ef}},
				State:    candidate,
				DiagPre: diag.PreInput{
					AgentBinary: "/bin/sh",
					Argv:        []string{"/bin/sh", "--api-key=sk-secret-value"},
					Env:         []string{"OPENAI_API_KEY=sk-secret-value"},
				},
			}, nil
		},
		Initial: &GenerationSpec{
			Binary:   "/bin/sh",
			Args:     []string{"/bin/sh", "-c", gen1Script},
			Env:      []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			ApplyRes: sandbox.ApplyResult{ExtraFiles: []*os.File{extraF}},
			State:    st,
			DiagPre: diag.PreInput{
				AgentBinary: "/bin/sh",
				Argv:        []string{"/bin/sh", "--token", "tok-gen1-secret"},
				Env:         []string{"ANTHROPIC_API_KEY=sk-gen1-secret"},
			},
		},
	})
	defer cleanup()

	<-hostReady
	<-g1Ready

	// Verify Gen 1 ExtraFiles was closed immediately after child started.
	if _, statErr := extraF.Stat(); statErr == nil {
		t.Errorf("Gen 1 ApplyRes.ExtraFiles handle was not closed after start")
	}

	// Stage -> emits OSC 7501 blocked.
	if err := hostRef.Stage(session.ChangeSet{WithCaps: []string{"k8s"}}); err != nil {
		t.Fatalf("Stage: %v", err)
	}

	// Failed PrepareGeneration must keep Gen 1 alive!
	if err := hostRef.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); err == nil {
		t.Fatal("expected error from failing PrepareGeneration")
	}
	_, _ = ptmx.Write([]byte("STILL_ALIVE\n"))
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(outBuf.String(), "G1:STILL_ALIVE") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(outBuf.String(), "G1:STILL_ALIVE") {
		t.Fatalf("live child was killed despite PrepareGeneration failure; out=%q", outBuf.String())
	}

	// Now allow PrepareGeneration to succeed; Gen 1 traps SIGTERM so SIGKILL escalation runs.
	failPrep.Store(false)
	if err := hostRef.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); err != nil {
		t.Fatalf("RequestRestart failed: %v", err)
	}

	select {
	case <-g2Ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("Gen 2 did not start; out=%q", outBuf.String())
	}

	_, _ = ptmx.Write([]byte("EXIT2\n"))
	if err := <-errCh; err != nil {
		t.Fatalf("Run error = %v", err)
	}
	cleanup()

	out := outBuf.String()
	if !strings.Contains(out, "Restarting claude") {
		t.Errorf("missing Restarting banner in %q", out)
	}
	if !strings.Contains(out, "\x1b]7501;state=blocked") || !strings.Contains(out, "\x1b]7501;state=clear") {
		t.Errorf("missing OSC 7501 blocked/clear frames in %q", out)
	}
	// Ensure clear=1 only appeared at final exit (count == 1), never on Gen 1 restart exit!
	if gotClears := strings.Count(out, ":clear=1:mac="); gotClears != 1 {
		t.Errorf("clear=1 count = %d, want exactly 1 (final exit only)", gotClears)
	}
	if !exitCalled.Load() || len(gotGens) != 2 {
		t.Fatalf("expected 2 generation telemetry records, got %d (exitCalled=%v)", len(gotGens), exitCalled.Load())
	}
	if !strings.Contains(stderrBuf.String(), "full report:") {
		t.Errorf("missing diagnose summary on stderr: %q", stderrBuf.String())
	}
	// Verify report file on disk redacted secrets.
	for _, line := range strings.Split(stderrBuf.String(), "\n") {
		if after, ok := strings.CutPrefix(line, "full report: "); ok {
			reportBytes, rerr := os.ReadFile(strings.TrimSpace(after))
			if rerr != nil {
				t.Fatalf("reading diagnose report: %v", rerr)
			}
			body := string(reportBytes)
			for _, sec := range []string{"sk-secret-value", "sk-gen1-secret", "tok-gen1-secret"} {
				if strings.Contains(body, sec) {
					t.Errorf("diagnose report leaked secret %q", sec)
				}
			}
			if !strings.Contains(body, "## Generations") || !strings.Contains(body, "OPENAI_API_KEY(len=15)") {
				t.Errorf("diagnose report missing multi-gen telemetry:\n%s", body)
			}
		}
	}
}

func TestHost_TUIKeyEsc_PassThroughAndModalCloseRace(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "ESC_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	st := testSessionState(t)
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'ESC_READY\\n'; while IFS= read -r line; do printf 'LINE:%s\\n' \"$line\"; [ \"$line\" = QUIT ] && exit 0; done"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
			TUIKey: 0x1b, // ctrl+[
		},
	})
	defer cleanup()

	<-ready

	// Repeatedly trigger 0x1b (wait >25ms so modal opens), send x, and close modal with Esc (0x1b).
	for iter := range 3 {
		prevAltEnter := strings.Count(outBuf.String(), "\x1b[?1049h")
		prevAltExit := strings.Count(outBuf.String(), "\x1b[?1049l")

		_, _ = ptmx.Write([]byte{0x1b})

		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), "\x1b[?1049h") > prevAltEnter {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if strings.Count(outBuf.String(), "\x1b[?1049h") <= prevAltEnter {
			t.Fatalf("iter %d: 0x1b did not open modal; out=%q", iter, outBuf.String())
		}

		_, _ = ptmx.Write([]byte{'x'})

		// Esc inside ModalOpen must NOT be swallowed; it must reach BubbleTea and close modal.
		_, _ = ptmx.Write([]byte{0x1b})
		deadline = time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), "\x1b[?1049l") > prevAltExit {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if strings.Count(outBuf.String(), "\x1b[?1049l") <= prevAltExit {
			t.Fatalf("iter %d: Esc inside ModalOpen was swallowed; out=%q", iter, outBuf.String())
		}
	}

	// CSI sequence (\x1b[A) in PassThrough must NOT open modal.
	altBeforeCSI := strings.Count(outBuf.String(), "\x1b[?1049h")
	_, _ = ptmx.Write([]byte("\x1b[A\n"))
	time.Sleep(50 * time.Millisecond)
	if strings.Count(outBuf.String(), "\x1b[?1049h") != altBeforeCSI {
		t.Errorf("CSI sequence unexpectedly opened modal")
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if err := <-errCh; err != nil {
		t.Fatalf("Run error = %v", err)
	}
	cleanup()
}

func TestHost_RestoreVTFromModal_OracleAndSIGWINCH(t *testing.T) {
	t.Parallel()

	winchLog := filepath.Join(t.TempDir(), "winch.log")
	script := fmt.Sprintf(`trap 'echo WINCH >> %q' WINCH
i=1
while [ $i -le 60 ]; do
  printf 'SCROLL_LINE_%%03d\r\n' $i
  i=$((i+1))
done
printf 'READY_SCROLL\r\n'
while :; do
  if IFS= read -r line; then
    [ "$line" = "GO_ALT" ] && break
  else
    sleep 0.02
  fi
done
printf '\033[?1049h\033[2J\033[1;1HALT_SCREEN_TEXT'
printf '\r\nREADY_ALT\r\n'
while :; do
  if IFS= read -r line; then
    [ "$line" = "GO_EXIT" ] && break
  else
    sleep 0.02
  fi
done
printf '\033[?1049lAFTER_ALT_EXIT\r\n'
exit 0
`, winchLog)

	outer, err := libghostty.NewTerminal(libghostty.WithSize(80, 24))
	if err != nil {
		t.Fatalf("outer NewTerminal: %v", err)
	}
	defer outer.Close()

	// Feed pre-session primary text into outer terminal (simulating shell output before aide).
	_, _ = outer.Write([]byte("PRE_SESSION_PRIMARY_TEXT\r\n"))

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outerMu sync.Mutex
	var outBuf syncBuffer
	readyScroll := make(chan struct{})
	readyAlt := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 8192)
		var r1, r2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				chunk := tmp[:n]
				outerMu.Lock()
				_, _ = outer.Write(chunk)
				outerMu.Unlock()
				_, _ = outBuf.Write(chunk)
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "READY_SCROLL") {
					r1 = true
					close(readyScroll)
				}
				if !r2 && strings.Contains(snap, "READY_ALT") {
					r2 = true
					close(readyAlt)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-readyScroll
	altExits := strings.Count(outBuf.String(), "\x1b[?1049l")
	_, _ = ptmx.Write([]byte{0x1D})
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(outBuf.String(), "Permissions") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = ptmx.Write([]byte{0x1B})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(outBuf.String(), "\x1b[?1049l") > altExits {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Verify scrollback was NOT duplicated after Esc on primary screen.
	outerMu.Lock()
	plainAfterPrimaryModal := formatOuterPlainAll(t, outer)
	outerMu.Unlock()
	if cnt := strings.Count(plainAfterPrimaryModal, "SCROLL_LINE_001"); cnt != 1 {
		t.Fatalf("SCROLL_LINE_001 count = %d, want 1\nplain:\n%s", cnt, plainAfterPrimaryModal)
	}

	// Advance child into alt-screen, open modal, close with Esc, then let child exit alt-screen.
	_, _ = ptmx.Write([]byte("GO_ALT\n"))
	<-readyAlt
	altBeforeModal2 := strings.Count(outBuf.String(), "Permissions")
	_, _ = ptmx.Write([]byte{0x1D})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Count(outBuf.String(), "Permissions") > altBeforeModal2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	_, _ = ptmx.Write([]byte{0x1B})
	time.Sleep(120 * time.Millisecond)

	_, _ = ptmx.Write([]byte("GO_EXIT\n"))
	if err := <-errCh; err != nil {
		t.Fatalf("Run error = %v", err)
	}
	cleanup()

	outerMu.Lock()
	finalPlain := formatOuterPlainAll(t, outer)
	outerMu.Unlock()
	if !strings.Contains(finalPlain, "PRE_SESSION_PRIMARY_TEXT") {
		t.Fatalf("outer primary screen wiped after alt-screen modal restore; plain=%q", finalPlain)
	}
	if !strings.Contains(finalPlain, "AFTER_ALT_EXIT") {
		t.Errorf("outer primary screen missing AFTER_ALT_EXIT; plain=%q", finalPlain)
	}

	winchData, werr := os.ReadFile(winchLog)
	if werr != nil || !strings.Contains(string(winchData), "WINCH") {
		t.Errorf("expected SIGWINCH delivery on modal Esc restore; err=%v data=%q", werr, string(winchData))
	}
}

func TestHost_RuntimeSessionIDSync_RestartAndExit(t *testing.T) {
	t.Parallel()

	t.Run("RequestRestart syncs runtime session_id unless switching harness", func(t *testing.T) {
		t.Parallel()

		rtDir := t.TempDir()
		store := session.NewStore(t.TempDir())
		st := testSessionState(t)
		st.HarnessSessionID = "initial-id"
		if err := store.Save(st); err != nil {
			t.Fatal(err)
		}

		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

		var hostRef *Host
		hostReady := make(chan struct{})
		g1Ready := make(chan struct{})
		g2Ready := make(chan struct{})
		drainDone := make(chan struct{})
		var outBuf syncBuffer
		go func() {
			defer close(drainDone)
			tmp := make([]byte, 4096)
			var b1, b2 bool
			for {
				n, rerr := ptmx.Read(tmp)
				if n > 0 {
					_, _ = outBuf.Write(tmp[:n])
					snap := outBuf.String()
					if !b1 && strings.Contains(snap, "G1_READY") {
						b1 = true
						close(g1Ready)
					}
					if !b2 && strings.Contains(snap, "G2_READY") {
						b2 = true
						close(g2Ready)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()

		var seenCandidateID atomic.Value
		errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
			OuterStdin:   tty,
			OuterStdout:  tty,
			Stderr:       io.Discard,
			SessionStore: store,
			RuntimeDir:   rtDir,
			HomeDir:      t.TempDir(),
			GraceTimeout: 100 * time.Millisecond,
			OnReady: func(h *Host) {
				hostRef = h
				close(hostReady)
			},
			PrepareGeneration: func(_ context.Context, candidate session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
				seenCandidateID.Store(candidate.HarnessSessionID)
				return &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", "printf 'G2_READY\\n'; IFS= read -r _; exit 0"},
					Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
					State:  candidate,
				}, nil
			},
			Initial: &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "printf 'G1_READY\\n'; sleep 10"},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  st,
			},
		})
		defer cleanup()

		<-hostReady
		<-g1Ready

		// Simulate aide hook session-track writing $AIDE_RUNTIME_DIR/session_id inside sandbox.
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("tracked-gen1-id\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Verify harness-switch rejection first (returns validation/prepare or preserves empty ID if switched).
		// Trigger actual restart without switching harness:
		if err := hostRef.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); err != nil {
			t.Fatalf("RequestRestart: %v", err)
		}
		<-g2Ready

		if got, _ := seenCandidateID.Load().(string); got != "tracked-gen1-id" {
			t.Errorf("PrepareGeneration saw HarnessSessionID = %q, want tracked-gen1-id", got)
		}
		loaded, err := store.Load(st.AideSessionID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.HarnessSessionID != "tracked-gen1-id" {
			t.Errorf("SessionStore after restart HarnessSessionID = %q, want tracked-gen1-id", loaded.HarnessSessionID)
		}

		// Update session_id again before normal exit and verify exit sync persists it.
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("tracked-exit-id\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _ = ptmx.Write([]byte("bye\n"))
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		cleanup()

		loadedExit, err := store.Load(st.AideSessionID)
		if err != nil {
			t.Fatal(err)
		}
		if loadedExit.HarnessSessionID != "tracked-exit-id" {
			t.Errorf("SessionStore after normal exit HarnessSessionID = %q, want tracked-exit-id", loadedExit.HarnessSessionID)
		}
	})

	t.Run("RequestRestart does not carry runtime session_id across harness switch", func(t *testing.T) {
		t.Parallel()

		rtDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("claude-only-id\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		store := session.NewStore(t.TempDir())
		st := testSessionState(t)
		st.Harness = "claude"
		st.HarnessSessionID = "claude-initial-id"
		if err := store.Save(st); err != nil {
			t.Fatal(err)
		}

		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

		var hostRef *Host
		hostReady := make(chan struct{})
		g1Ready := make(chan struct{})
		g2Ready := make(chan struct{})
		g3Ready := make(chan struct{})
		drainDone := make(chan struct{})
		var outBuf syncBuffer
		go func() {
			defer close(drainDone)
			tmp := make([]byte, 4096)
			var b1, b2, b3 bool
			for {
				n, rerr := ptmx.Read(tmp)
				if n > 0 {
					_, _ = outBuf.Write(tmp[:n])
					snap := outBuf.String()
					if !b1 && strings.Contains(snap, "SW1_READY") {
						b1 = true
						close(g1Ready)
					}
					if !b2 && strings.Contains(snap, "SW2_READY") {
						b2 = true
						close(g2Ready)
					}
					if !b3 && strings.Contains(snap, "SW3_READY") {
						b3 = true
						close(g3Ready)
					}
				}
				if rerr != nil {
					return
				}
			}
		}()

		var seenCandidateID atomic.Value
		errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
			OuterStdin:   tty,
			OuterStdout:  tty,
			Stderr:       io.Discard,
			SessionStore: store,
			RuntimeDir:   rtDir,
			HomeDir:      t.TempDir(),
			GraceTimeout: 100 * time.Millisecond,
			OnReady: func(h *Host) {
				hostRef = h
				close(hostReady)
			},
			PrepareGeneration: func(_ context.Context, candidate session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
				seenCandidateID.Store(candidate.HarnessSessionID)
				script := fmt.Sprintf("printf 'SW%d_READY\\n'; IFS= read -r _; exit 0", gen)
				if gen == 2 {
					script = "printf 'SW2_READY\\n'; sleep 10"
				}
				return &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", script},
					Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
					State:  candidate,
				}, nil
			},
			Initial: &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "printf 'SW1_READY\\n'; sleep 10"},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  st,
			},
		})
		defer cleanup()

		<-hostReady
		<-g1Ready

		if err := hostRef.RequestRestart(context.Background(), &session.ChangeSet{Harness: "codex"}); err != nil {
			t.Fatalf("RequestRestart(switch): %v", err)
		}
		<-g2Ready

		if got, _ := seenCandidateID.Load().(string); got != "" {
			t.Errorf("PrepareGeneration saw HarnessSessionID = %q on harness switch, want empty", got)
		}
		if _, statErr := os.Stat(filepath.Join(rtDir, "session_id")); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("RuntimeDir/session_id still exists after harness switch: err=%v", statErr)
		}

		// Subsequent non-switching restart on the new harness must not inherit the old session_id.
		if err := hostRef.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); err != nil {
			t.Fatalf("RequestRestart(same-harness after switch): %v", err)
		}
		<-g3Ready
		if got, _ := seenCandidateID.Load().(string); got != "" {
			t.Errorf("PrepareGeneration on gen 3 saw HarnessSessionID = %q, want empty", got)
		}

		_, _ = ptmx.Write([]byte("bye\n"))
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		cleanup()

		loaded, err := store.Load(st.AideSessionID)
		if err != nil {
			t.Fatal(err)
		}
		if loaded.Harness != "codex" {
			t.Errorf("SessionStore after switch+exit Harness = %q, want codex", loaded.Harness)
		}
		if loaded.HarnessSessionID != "" {
			t.Errorf("SessionStore after switch+exit HarnessSessionID = %q, want empty (stale claude ID leaked)", loaded.HarnessSessionID)
		}
	})

	t.Run("rejects invalid runtime session_id values", func(t *testing.T) {
		t.Parallel()

		rtDir := t.TempDir()
		for _, bad := range []string{"", "   ", ".", "..", "-leading-dash", "has/slash", `has\backslash`, "bad\x00nul", strings.Repeat("a", 257)} {
			if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte(bad), 0o600); err != nil {
				t.Fatal(err)
			}
			if got := readTrackedSessionID(rtDir); got != "" {
				t.Errorf("readTrackedSessionID(%q) = %q, want empty", bad, got)
			}
		}
		if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("valid-session_123\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := readTrackedSessionID(rtDir); got != "valid-session_123" {
			t.Errorf("readTrackedSessionID(valid) = %q, want valid-session_123", got)
		}
	})
}

func TestHost_DefaultModalModel_UTF8BackdropTruncation(t *testing.T) {
	t.Parallel()

	req := ModalRequest{
		PlainBackdrop: "🔧 🤖 📁 🛡 日本語テスト超長い行",
		Cols:          10,
		Rows:          24,
		Hotkey:        0x1D,
		SessionState:  testSessionState(t),
	}
	m := newDefaultModalModel(req)
	view := m.View().Content
	if !utf8.ValidString(view) {
		t.Fatalf("modal View produced invalid UTF-8: %q", view)
	}
	if strings.ContainsRune(view, utf8.RuneError) {
		t.Errorf("modal View produced replacement rune in %q", view)
	}
	firstLine := strings.Split(view, "\n")[0]
	if w := lipgloss.Width(firstLine); w > 10 {
		t.Errorf("firstLine display width = %d, want <= 10 (%q)", w, firstLine)
	}
}

func TestHost_RapidRestarts_GOMAXPROCS1_NoPrematureExit(t *testing.T) {
	prev := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(prev) })

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitForSubstring := func(substr string, count int) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), substr) >= count {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %q (count>=%d); out=%q", substr, count, outBuf.String())
	}

	var hostRef *Host
	hostReady := make(chan struct{})
	var gotGens []diag.GenerationReport
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		Diagnose:     true,
		GraceTimeout: 100 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef = h
			close(hostReady)
		},
		OnExit: func(_ int, gens []diag.GenerationReport) {
			gotGens = gens
		},
		PrepareGeneration: func(_ context.Context, candidate session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			script := fmt.Sprintf("printf 'GEN_%d_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done", gen)
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", script},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  candidate,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'GEN_1_READY\\n'; while IFS= read -r line; do [ \"$line\" = QUIT ] && exit 0; done"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-hostReady
	waitForSubstring("GEN_1_READY", 1)

	// 4 consecutive modal-driven hot restarts (Ctrl+] -> Enter -> Enter).
	for g := 2; g <= 5; g++ {
		altCount := strings.Count(outBuf.String(), "\x1b[?1049h")
		confirmCount := strings.Count(outBuf.String(), "Restart harness")
		_, _ = ptmx.Write([]byte{0x1D})
		waitForSubstring("\x1b[?1049h", altCount+1)
		_, _ = ptmx.Write([]byte{'\r'})
		waitForSubstring("Restart harness", confirmCount+1)
		_, _ = ptmx.Write([]byte{'\r'})
		waitForSubstring(fmt.Sprintf("GEN_%d_READY", g), 1)
	}

	// 4 consecutive tight-loop RequestRestart calls under GOMAXPROCS=1.
	for g := 6; g <= 9; g++ {
		if rerr := hostRef.RequestRestart(context.Background(), nil); rerr != nil {
			t.Fatalf("RequestRestart gen %d: %v", g, rerr)
		}
		waitForSubstring(fmt.Sprintf("GEN_%d_READY", g), 1)
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Run exited prematurely or failed: %v", runErr)
	}
	cleanup()

	if len(gotGens) != 9 {
		t.Fatalf("got %d generations, want 9", len(gotGens))
	}
}

func TestHost_DefaultModalModel_CtrlBracketEscCancelsConfirmAndCloses(t *testing.T) {
	t.Parallel()

	if tui.MatchesControlByte(tea.KeyPressMsg{Code: tea.KeyUp}, 0xff) {
		t.Errorf("tui.MatchesControlByte must reject non-control keys and out-of-range bytes")
	}

	req := ModalRequest{
		Cols:         80,
		Rows:         24,
		Hotkey:       0x1b,
		SessionState: testSessionState(t),
	}
	m := newDefaultModalModel(req)

	// Esc when not confirming closes modal without forwarding 0x1b.
	mClose, cmdClose := m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	dmClose, ok := mClose.(defaultModalModel)
	if !ok || cmdClose == nil || dmClose.result.Outcome != ModalOutcomeClose || len(dmClose.result.ForwardBytes) != 0 {
		t.Fatalf("Esc with Hotkey=0x1b got (%+v, cmd=%v), want ModalOutcomeClose with 0 ForwardBytes", dmClose.result, cmdClose != nil)
	}

	// Enter -> confirming -> Esc cancels confirmation and keeps modal open.
	mConf, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	dmConf, ok := mConf.(defaultModalModel)
	if !ok || !dmConf.confirming {
		t.Fatal("expected Enter to enter confirming state")
	}
	mCancel, cmdCancel := dmConf.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	dmCancel, ok := mCancel.(defaultModalModel)
	if !ok || cmdCancel != nil || dmCancel.confirming {
		t.Fatalf("Esc during confirming with Hotkey=0x1b should cancel confirmation and stay open; got ok=%v confirming=%v cmd=%v outcome=%v",
			ok, dmCancel.confirming, cmdCancel != nil, dmCancel.result.Outcome)
	}
}

func TestMatchesControlByte(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		km   tea.KeyPressMsg
		b    byte
		want bool
	}{
		{name: "ctrl+a", km: tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}, b: 0x01, want: true},
		{name: "ctrl+a with capslock and numlock", km: tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModCapsLock | tea.ModNumLock}, b: 0x01, want: true},
		{name: "ctrl+i 0x09", km: tea.KeyPressMsg{Code: 'i', Mod: tea.ModCtrl}, b: 0x09, want: true},
		{name: "tab 0x09", km: tea.KeyPressMsg{Code: tea.KeyTab}, b: 0x09, want: true},
		{name: "tab 0x09 with lock bits", km: tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModCapsLock | tea.ModNumLock}, b: 0x09, want: true},
		{name: "shift+tab 0x09 rejected", km: tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, b: 0x09, want: false},
		{name: "ctrl+m 0x0d", km: tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl}, b: 0x0d, want: true},
		{name: "enter 0x0d", km: tea.KeyPressMsg{Code: tea.KeyEnter}, b: 0x0d, want: true},
		{name: "enter 0x0d with lock bits", km: tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModCapsLock | tea.ModNumLock}, b: 0x0d, want: true},
		{name: "alt+enter 0x0d rejected", km: tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}, b: 0x0d, want: false},
		{name: "ctrl+z", km: tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl}, b: 0x1a, want: true},
		{name: "ctrl+shift+a rejected", km: tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModShift}, b: 0x01, want: false},
		{name: "esc 0x1b excluded", km: tea.KeyPressMsg{Code: '[', Mod: tea.ModCtrl}, b: 0x1b, want: false},
		{name: "ctrl+backslash", km: tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl}, b: 0x1c, want: true},
		{name: "ctrl+]", km: tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl}, b: 0x1d, want: true},
		{name: "ctrl+] with capslock", km: tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl | tea.ModCapsLock}, b: 0x1d, want: true},
		{name: "ctrl+] with numlock", km: tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl | tea.ModNumLock}, b: 0x1d, want: true},
		{name: "ctrl+alt+] rejected", km: tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl | tea.ModAlt}, b: 0x1d, want: false},
		{name: "ctrl+^", km: tea.KeyPressMsg{Code: '^', Mod: tea.ModCtrl}, b: 0x1e, want: true},
		{name: "ctrl+shift+^", km: tea.KeyPressMsg{Code: '^', Mod: tea.ModCtrl | tea.ModShift}, b: 0x1e, want: true},
		{name: "ctrl+6", km: tea.KeyPressMsg{Code: '6', Mod: tea.ModCtrl}, b: 0x1e, want: true},
		{name: "ctrl+shift+6 with lock bits", km: tea.KeyPressMsg{Code: '6', Mod: tea.ModCtrl | tea.ModShift | tea.ModCapsLock | tea.ModNumLock}, b: 0x1e, want: true},
		{name: "ctrl+alt+^ rejected", km: tea.KeyPressMsg{Code: '^', Mod: tea.ModCtrl | tea.ModAlt}, b: 0x1e, want: false},
		{name: "ctrl+_", km: tea.KeyPressMsg{Code: '_', Mod: tea.ModCtrl}, b: 0x1f, want: true},
		{name: "ctrl+shift+_", km: tea.KeyPressMsg{Code: '_', Mod: tea.ModCtrl | tea.ModShift}, b: 0x1f, want: true},
		{name: "ctrl+-", km: tea.KeyPressMsg{Code: '-', Mod: tea.ModCtrl}, b: 0x1f, want: true},
		{name: "ctrl+shift+- with lock bits", km: tea.KeyPressMsg{Code: '-', Mod: tea.ModCtrl | tea.ModShift | tea.ModCapsLock | tea.ModNumLock}, b: 0x1f, want: true},
		{name: "ctrl+alt+- rejected", km: tea.KeyPressMsg{Code: '-', Mod: tea.ModCtrl | tea.ModAlt}, b: 0x1f, want: false},
		{name: "zero byte rejected", km: tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl}, b: 0x00, want: false},
		{name: "printable byte rejected", km: tea.KeyPressMsg{Code: ' ', Mod: tea.ModCtrl}, b: 0x20, want: false},
		{name: "plain key without ctrl rejected", km: tea.KeyPressMsg{Code: ']'}, b: 0x1d, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.MatchesControlByte(tc.km, tc.b); got != tc.want {
				t.Errorf("tui.MatchesControlByte(%+v, 0x%02x) = %v, want %v", tc.km, tc.b, got, tc.want)
			}
		})
	}
}

func TestHost_TUIKeyEsc_ModalEscNoLeakAndConfirmCancel(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	stdinLog := filepath.Join(t.TempDir(), "child_stdin.log")
	script := fmt.Sprintf(`printf 'ESC_NOLEAK_READY\n'
while IFS= read -r line; do
  printf '%%s\n' "$line" >> %q
  case "$line" in *QUIT*) exit 0 ;; esac
done
`, stdinLog)

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "ESC_NOLEAK_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
			TUIKey: 0x1b,
		},
	})
	defer cleanup()

	<-ready

	waitCount := func(substr string, want int) {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), substr) >= want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for %q >= %d; out=%q", substr, want, outBuf.String())
	}

	// Cycle 1: open via Esc, enter confirming with Enter, cancel with Esc (modal stays open), then close with Esc.
	_, _ = ptmx.Write([]byte{0x1b})
	waitCount("\x1b[?1049h", 1)
	waitCount("Permissions", 1)
	_, _ = ptmx.Write([]byte{'x'})

	_, _ = ptmx.Write([]byte{'\r'})
	waitCount("Restart harness", 1)

	altExitsBeforeCancel := strings.Count(outBuf.String(), "\x1b[?1049l")
	escResumeBeforeCancel := strings.Count(outBuf.String(), "Esc: resume")
	_, _ = ptmx.Write([]byte{0x1b})
	waitCount("Esc: resume", escResumeBeforeCancel+1)
	if got := strings.Count(outBuf.String(), "\x1b[?1049l"); got != altExitsBeforeCancel {
		t.Fatalf("Esc in confirming state closed modal (altExits=%d -> %d)", altExitsBeforeCancel, got)
	}

	_, _ = ptmx.Write([]byte{0x1b})
	waitCount("\x1b[?1049l", altExitsBeforeCancel+1)

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if runErr := <-errCh; runErr != nil {
		t.Fatalf("Run error = %v", runErr)
	}
	cleanup()

	gotStdin, rerr := os.ReadFile(stdinLog)
	if rerr != nil {
		t.Fatalf("reading child stdin log: %v", rerr)
	}
	if bytes.Contains(gotStdin, []byte{0x1b}) || string(gotStdin) != "QUIT\n" {
		t.Fatalf("child PTY stdin received leaked bytes %x (%q), want %q", gotStdin, string(gotStdin), "QUIT\n")
	}
}

func TestHost_RunJoinsSignalAndRuntimeLoopsBeforeExit(t *testing.T) {
	t.Parallel()

	rtDir := t.TempDir()
	store := session.NewStore(t.TempDir())
	st := testSessionState(t)
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "JOIN_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	sigCh := make(chan os.Signal, 32)
	var exited, signalsSent atomic.Bool
	var postExitCalls atomic.Int32
	winchStarted := make(chan struct{})
	winchRelease := make(chan struct{})
	var winchOnce sync.Once

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		RuntimeDir:   rtDir,
		SessionStore: store,
		HomeDir:      t.TempDir(),
		SignalCh:     sigCh,
		IsTerminal:   func(int) bool { return true },
		MakeRaw: func(int) (*term.State, error) {
			if exited.Load() {
				postExitCalls.Add(1)
			}
			return &term.State{}, nil
		},
		RestoreTerm: func(int, *term.State) error {
			if exited.Load() {
				postExitCalls.Add(1)
			}
			return nil
		},
		GetWinsize: func(f *os.File) (*pty.Winsize, error) {
			if exited.Load() {
				postExitCalls.Add(1)
			}
			// On SIGWINCH (after Host.Run startup), pause briefly so child exit races signalLoop.
			if signalsSent.Load() {
				winchOnce.Do(func() {
					close(winchStarted)
					<-winchRelease
				})
			}
			return pty.GetsizeFull(f)
		},
		OnExit: func(_ int, _ []diag.GenerationReport) {
			exited.Store(true)
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'JOIN_READY\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	defer cleanup()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for JOIN_READY")
	}

	// Queue multiple signals including SIGWINCH and SIGCONT so signalLoop is actively
	// handling a signal while the child exits and Host.Run begins shutdown.
	signalsSent.Store(true)
	sigCh <- syscall.SIGWINCH
	sigCh <- syscall.SIGCONT
	sigCh <- syscall.SIGWINCH

	select {
	case <-winchStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for signalLoop GetWinsize")
	}

	_, _ = ptmx.Write([]byte("bye\n"))
	// Give waitLoop a moment to observe child exit and reach loopWG.Wait(), then release signalLoop.
	time.Sleep(25 * time.Millisecond)
	select {
	case rerr := <-errCh:
		t.Fatalf("Host.Run returned (%v) before signalLoop exited!", rerr)
	default:
	}

	close(winchRelease)
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("Run error = %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run after releasing signalLoop")
	}
	exited.Store(true)
	cleanup()

	if got := postExitCalls.Load(); got != 0 {
		t.Errorf("observed %d signal/termios callbacks after Host.Run exit/OnExit", got)
	}
}

func TestOutputRing_SingleOverLimitLineAndCombinedLineOverflow(t *testing.T) {
	t.Parallel()

	// 1. Single newline-terminated line exceeding byteLimit must be trimmed to byteLimit.
	ring := newOutputRing(2000, 64)
	longLine := strings.Repeat("a", 100) + "TAIL\n"
	ring.Write([]byte(longLine))
	snap, trunc := ring.Snapshot()
	if trunc != int64(len(longLine)-64) {
		t.Errorf("single line truncated = %d, want %d", trunc, len(longLine)-64)
	}
	if !strings.HasSuffix(snap, "TAIL\n") {
		t.Errorf("single line snap lost tail: %q", snap)
	}
	body := strings.SplitN(snap, "\n", 2)[1]
	if len(body) != 64 {
		t.Errorf("single line body len = %d, want 64 (%q)", len(body), body)
	}

	// 2. Completed line + curLine together exceeding byteLimit drops completed line.
	ring2 := newOutputRing(2000, 64)
	ring2.Write([]byte(strings.Repeat("b", 50) + "\n"))
	ring2.Write([]byte(strings.Repeat("c", 30)))
	snap2, trunc2 := ring2.Snapshot()
	if trunc2 != 51 {
		t.Errorf("combined truncated = %d, want 51", trunc2)
	}
	if !strings.HasSuffix(snap2, strings.Repeat("c", 30)) || strings.Contains(snap2, "bbbb") {
		t.Errorf("combined snap = %q, expected old line dropped and curLine preserved", snap2)
	}
}

func TestHost_PrefixConfig_ActionsDoublePrefixCancelAndDirectChord(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	stdinLog := filepath.Join(t.TempDir(), "child_stdin.log")
	scriptFor := func(gen int) string {
		return fmt.Sprintf(`printf 'PREFIX_GEN_%d\n'
while IFS= read -r line; do
  printf '%%s\n' "$line" >> %q
  case "$line" in *QUIT*) exit 0 ;; esac
done
`, gen, stdinLog)
	}

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var g1, g2 sync.Once
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				s := outBuf.String()
				if strings.Contains(s, "PREFIX_GEN_1") {
					g1.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(s, "PREFIX_GEN_2") {
					g2.Do(func() { close(gen2Ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	var modalActionsMu sync.Mutex
	var modalActions []HotkeyAction
	modalSeenCh := make(chan HotkeyAction, 16)

	prefixCfg := PrefixConfig{
		Enabled:   true,
		PrefixKey: 0x02, // ctrl+b
		Bindings: []ActionBindingSpec{
			{Action: HotkeyModal, Key: 0x10, IsDirectChord: true}, // ctrl+p direct
			{Action: HotkeyCapabilities, Key: 'c'},
			{Action: HotkeySandbox, Key: 's'},
			{Action: HotkeyGateway, Key: 'g'},
			{Action: HotkeyHarness, Key: 'h'},
			{Action: HotkeyDiagnostics, Key: 'd'},
			{Action: HotkeyReload, Key: 'r'},
			{Action: HotkeyConfig, Key: 'u'},
		},
	}

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:    tty,
		OuterStdout:   tty,
		Stderr:        io.Discard,
		HomeDir:       t.TempDir(),
		GraceTimeout:  500 * time.Millisecond,
		PrefixTimeout: 60 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		ModalRunnerWithAction: func(_ context.Context, _ ModalRequest, action HotkeyAction) (ModalResult, error) {
			modalActionsMu.Lock()
			modalActions = append(modalActions, action)
			modalActionsMu.Unlock()
			modalSeenCh <- action
			return ModalResult{Outcome: ModalOutcomeClose}, nil
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", scriptFor(gen)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
				Prefix: prefixCfg,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", scriptFor(1)},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
			Prefix: prefixCfg,
		},
	})
	defer cleanup()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PREFIX_GEN_1")
	}
	<-onReadyCh
	h := hostRef.Load()

	expectModalAction := func(want HotkeyAction, input []byte) {
		t.Helper()
		altBefore := strings.Count(outBuf.String(), "\x1b[?1049l")
		if _, werr := ptmx.Write(input); werr != nil {
			t.Fatalf("write %x: %v", input, werr)
		}
		select {
		case got := <-modalSeenCh:
			if got != want {
				t.Fatalf("modal action = %v, want %v", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timeout waiting for modal action %v", want)
		}
		if gotLast := h.LastHotkeyAction(); gotLast != want {
			t.Fatalf("LastHotkeyAction() = %v, want %v", gotLast, want)
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Count(outBuf.String(), "\x1b[?1049l") > altBefore {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timeout waiting for modal restore after %v", want)
	}

	// Prefix + action keys and direct chord ctrl+p.
	expectModalAction(HotkeyCapabilities, []byte{0x02, 'c'})
	expectModalAction(HotkeySandbox, []byte("\x1b[98;5:1u\x1b[98;5:3u\x1b[115;1u"))
	expectModalAction(HotkeyGateway, []byte{0x02, 'g'})
	expectModalAction(HotkeyHarness, []byte{0x02, 'h'})
	expectModalAction(HotkeyDiagnostics, []byte{0x02, 'd'})
	expectModalAction(HotkeyConfig, []byte{0x02, 'u'})
	expectModalAction(HotkeyModal, []byte{0x10}) // direct chord ctrl+p

	// Double-press ctrl+b forwards a single 0x02 byte to child PTY.
	if _, werr := ptmx.Write([]byte{0x02, 0x02, '\n'}); werr != nil {
		t.Fatalf("write double ctrl+b: %v", werr)
	}

	// Esc, unbound key, and PrefixTimeout cancel PrefixPending without leaking 0x02.
	if _, werr := ptmx.Write([]byte{0x02, 0x1b}); werr != nil {
		t.Fatalf("write ctrl+b Esc: %v", werr)
	}
	time.Sleep(40 * time.Millisecond)
	if _, werr := ptmx.Write([]byte{0x02, 'z'}); werr != nil {
		t.Fatalf("write ctrl+b z: %v", werr)
	}
	if _, werr := ptmx.Write([]byte{0x02}); werr != nil {
		t.Fatalf("write ctrl+b timeout: %v", werr)
	}
	time.Sleep(120 * time.Millisecond) // > 60ms PrefixTimeout

	// ctrl+b + r triggers quiet reload to Gen 2, and PrefixConfig stays active on Gen 2.
	if _, werr := ptmx.Write([]byte{0x02, 'r'}); werr != nil {
		t.Fatalf("write ctrl+b r: %v", werr)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PREFIX_GEN_2")
	}
	expectModalAction(HotkeyCapabilities, []byte{0x02, 'c'})

	if _, werr := ptmx.Write([]byte("QUIT\n")); werr != nil {
		t.Fatalf("write QUIT: %v", werr)
	}
	if rerr := <-errCh; rerr != nil {
		t.Fatalf("Host.Run err = %v", rerr)
	}
	cleanup()

	gotStdin, rerr := os.ReadFile(stdinLog)
	if rerr != nil {
		t.Fatalf("read child stdin log: %v", rerr)
	}
	wantStdin := "\x02\nQUIT\n"
	if string(gotStdin) != wantStdin {
		t.Fatalf("child stdin = %x (%q), want %x (%q)", gotStdin, string(gotStdin), wantStdin, wantStdin)
	}

	modalActionsMu.Lock()
	defer modalActionsMu.Unlock()
	if len(modalActions) != 8 {
		t.Fatalf("recorded modalActions = %v, want 8 actions", modalActions)
	}
}

func TestHost_NormalExitDiscoversAndPersistsCodexSessionID(t *testing.T) {
	t.Parallel()

	codexHome := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "proj-codex")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stateDir := shortCtlDir(t)
	store := session.NewStore(filepath.Join(stateDir, "sessions"))
	st, err := session.NewState(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = projDir
	st.ProjectRoot = projDir
	st.Harness = "codex"
	st.Agent = "codex"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}

	// Simulate a codex run writing a rollout JSONL file and exiting normally without restarting.
	sessDir := filepath.Join(codexHome, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join(sessDir, "rollout-2026-12-01.jsonl")
	script := fmt.Sprintf(
		`printf '{"type":"session_meta","payload":{"id":"codex-exit-id-42","cwd":"%s"}}\n' > %q; exit 0`,
		projDir, rollout,
	)

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		buf := make([]byte, 1024)
		for {
			if _, rerr := ptmx.Read(buf); rerr != nil {
				return
			}
		}
	}()

	codexDesc, ok := harness.Lookup("codex")
	if !ok {
		t.Fatal("codex harness missing")
	}

	var stderr bytes.Buffer
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       &stderr,
		SessionStore: store,
		StateDir:     stateDir,
		Initial: &GenerationSpec{
			Binary:         "/bin/sh",
			Args:           []string{"/bin/sh", "-c", script},
			Env:            append(os.Environ(), "CODEX_HOME="+codexHome),
			State:          st,
			HarnessDesc:    codexDesc,
			HasHarnessDesc: true,
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("Host.Run: %v", err)
	}
	closeTestPTY(ptmx, tty, drainDone)

	loaded, err := store.Load(st.AideSessionID)
	if err != nil {
		t.Fatalf("store.Load: %v", err)
	}
	if loaded.HarnessSessionID != "codex-exit-id-42" {
		t.Fatalf("saved HarnessSessionID after normal exit = %q, want codex-exit-id-42", loaded.HarnessSessionID)
	}
}

func TestHost_Control_ApplyReviewedRejectsStagedSwapTOCTOU(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	ready := make(chan struct{})
	var readyOnce sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		buf := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 && strings.Contains(string(buf[:n]), "TOCTOU_READY") {
				readyOnce.Do(func() { close(ready) })
			}
			if rerr != nil {
				return
			}
		}
	}()

	stateDir := shortCtlDir(t)
	st, err := session.NewState(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = t.TempDir()
	st.Harness = "claude"

	var stderr bytes.Buffer
	h, err := NewHost(Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      &stderr,
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'TOCTOU_READY\\n'; read _"},
			Env:    os.Environ(),
			State:  st,
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "exit 0"},
				Env:    os.Environ(),
				State:  cand,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- h.Run(context.Background()) }()
	defer func() {
		_, _ = ptmx.Write([]byte("bye\n"))
		if rerr := <-errCh; rerr != nil {
			t.Errorf("Host.Run: %v", rerr)
		}
		closeTestPTY(ptmx, tty, drainDone)
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for TOCTOU_READY")
	}

	hostPID := 99999
	srv, err := sessionctl.NewServer(sessionctl.ServerConfig{
		StateDir:   stateDir,
		PID:        hostPID,
		Controller: &hostController{host: h},
		Getuid:     os.Getuid,
		ParentPID:  func(int) (int, error) { return 1, nil },
		CredFromConn: func(net.Conn) (sessionctl.PeerCred, error) {
			return sessionctl.PeerCred{PID: 12345, UID: os.Getuid()}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	defer func() { _ = srv.Close() }()

	cli := sessionctl.NewClient(srv.SocketPath())
	key, err := sessionctl.ReadUIBridgeKey(stateDir)
	if err != nil {
		t.Fatalf("ReadUIBridgeKey: %v", err)
	}

	// 1. Stage benign change {WithCaps: ["go"]}.
	benign := session.ChangeSet{WithCaps: []string{"go"}}
	if _, err := cli.Stage(context.Background(), sessionctl.StageRequest{ChangeSet: benign}); err != nil {
		t.Fatalf("Stage benign: %v", err)
	}
	insp, err := cli.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect: %v", err)
	}
	reviewedCS := insp.Staged
	reviewedHash := reviewedCS.Hash()

	// 2. Raw nil Apply ("{}") MUST be rejected when non-empty staged changes exist.
	_, emptyErr := cli.Apply(context.Background(), key, hostPID, nil)
	var apiErr *sessionctl.APIError
	if !errors.As(emptyErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "hash_mismatch" {
		t.Fatalf("raw empty Apply with staged changes = %v, want 409 hash_mismatch", emptyErr)
	}

	// 3. Another pane replaces staged changes with {WithCaps: ["docker"]} while prompt is open.
	swapped := session.ChangeSet{WithCaps: []string{"docker"}}
	if _, err := cli.Stage(context.Background(), sessionctl.StageRequest{ChangeSet: swapped}); err != nil {
		t.Fatalf("Stage swapped: %v", err)
	}

	// 4. Confirming the previously inspected benign ChangeSet MUST fail with 409 hash_mismatch.
	_, toctouErr := cli.ApplyReviewed(context.Background(), key, hostPID, reviewedCS, reviewedHash, reviewedHash)
	if !errors.As(toctouErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "hash_mismatch" {
		t.Fatalf("ApplyReviewed after staging swap = %v, want 409 hash_mismatch", toctouErr)
	}

	// 5. Re-inspecting and confirming the current staged ChangeSet succeeds.
	insp2, err := cli.Inspect(context.Background())
	if err != nil {
		t.Fatalf("Inspect2: %v", err)
	}
	if _, err := cli.ApplyReviewed(context.Background(), key, hostPID, insp2.Staged, insp2.Staged.Hash(), insp2.Staged.Hash()); err != nil {
		t.Fatalf("ApplyReviewed with current staged hash = %v, want nil", err)
	}
}

func TestHost_SyncDiscoveredSessionID_IgnoresStaleGenAndExcludesSavedSibling(t *testing.T) {
	t.Parallel()

	codexHome := t.TempDir()
	projDir := filepath.Join(t.TempDir(), "proj-stale")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(codexHome, "sessions", "2026", "12", "01")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	staleFile := filepath.Join(sessDir, "rollout-stale.jsonl")
	_ = os.WriteFile(staleFile, []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":"codex-stale-1","cwd":%q,"timestamp":%q}}`+"\n", projDir, now.Format(time.RFC3339Nano))), 0o600)

	storeDir := t.TempDir()
	store := session.NewStore(storeDir)

	// Save another exited sibling session claiming "codex-sibling-99".
	siblingState, err := session.NewState(now)
	if err != nil {
		t.Fatal(err)
	}
	siblingState.CWD = projDir
	siblingState.Harness = "codex"
	siblingState.HarnessSessionID = "codex-sibling-99"
	if err := store.Save(siblingState); err != nil {
		t.Fatal(err)
	}
	siblingFile := filepath.Join(sessDir, "rollout-sibling.jsonl")
	_ = os.WriteFile(siblingFile, []byte(fmt.Sprintf(`{"type":"session_meta","payload":{"id":"codex-sibling-99","cwd":%q,"timestamp":%q}}`+"\n", projDir, now.Format(time.RFC3339Nano))), 0o600)

	codexDesc, _ := harness.Lookup("codex")
	geminiDesc, _ := harness.Lookup("gemini")

	st, err := session.NewState(now)
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = projDir
	st.ProjectRoot = projDir
	st.Harness = "codex"

	gen1Spec := &GenerationSpec{
		Binary:         "/bin/sh",
		Args:           []string{"/bin/sh"},
		Env:            []string{"CODEX_HOME=" + codexHome},
		State:          st,
		HarnessDesc:    codexDesc,
		HasHarnessDesc: true,
	}
	gen2State := st.Clone()
	gen2State.Harness = "gemini"
	gen2State.HarnessSessionID = ""
	gen2Spec := &GenerationSpec{
		Binary:         "/bin/sh",
		Args:           []string{"/bin/sh"},
		Env:            []string{"CODEX_HOME=" + codexHome},
		State:          gen2State,
		HarnessDesc:    geminiDesc,
		HasHarnessDesc: true,
	}

	h, err := NewHost(Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       io.Discard,
		SessionStore: store,
		Initial:      gen1Spec,
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	// 1. discoverSessionIDForGen excludes the saved sibling ID ("codex-sibling-99") and resolves "codex-stale-1".
	discovered, err := h.discoverSessionIDForGen(context.Background(), gen1Spec, now.Add(-5*time.Second))
	if err != nil || discovered != "codex-stale-1" {
		t.Fatalf("discoverSessionIDForGen = (%q, %v), want (codex-stale-1, nil)", discovered, err)
	}

	// 2. If h.curGen/h.activeSpec moved on to Gen 2 (gemini), scanning stale Gen 1 MUST NOT overwrite Gen 2's state.
	gen1 := &genHandle{started: now.Add(-5 * time.Second)}
	gen2 := &genHandle{started: now}
	h.stateMu.Lock()
	h.curGen = gen2
	h.activeSpec = gen2Spec
	h.sessionState = gen2State
	h.stateMu.Unlock()

	h.syncDiscoveredSessionID(context.Background(), gen1, false)

	h.stateMu.Lock()
	gotID := h.sessionState.HarnessSessionID
	h.stateMu.Unlock()
	if gotID != "" {
		t.Fatalf("stale Gen 1 scan overwrote Gen 2 HarnessSessionID with %q, want empty", gotID)
	}
}

func TestHost_ValidateRestartNonBlockingUnderRestartMu(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()

	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "exit 0"},
			State:  st,
		},
		PrepareGeneration: func(_ context.Context, _ session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			t.Fatal("PrepareGeneration must not run while restartMu is held")
			return nil, nil
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}
	h.stateMu.Lock()
	h.curGen = &genHandle{}
	h.stateMu.Unlock()

	h.restartMu.Lock()
	defer h.restartMu.Unlock()

	if verr := h.ValidateRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); !errors.Is(verr, errHostRestarting) {
		t.Fatalf("ValidateRestart while restartMu held = %v, want errHostRestarting", verr)
	}
}

func TestHost_ExternalSIGINTAndSIGQUITCleanupAndExitStatus(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		sig      syscall.Signal
		wantCode int
	}{
		{name: "SIGINT", sig: syscall.SIGINT, wantCode: 128 + int(syscall.SIGINT)},
		{name: "SIGQUIT", sig: syscall.SIGQUIT, wantCode: 128 + int(syscall.SIGQUIT)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ptmx, tty, err := pty.Open()
			if err != nil {
				t.Fatalf("pty.Open: %v", err)
			}
			_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

			var outBuf syncBuffer
			ready := make(chan struct{})
			var readyOnce sync.Once
			drainDone := make(chan struct{})
			go func() {
				defer close(drainDone)
				buf := make([]byte, 4096)
				for {
					n, rerr := ptmx.Read(buf)
					if n > 0 {
						_, _ = outBuf.Write(buf[:n])
						if strings.Contains(outBuf.String(), "SIG_CHILD_READY") {
							readyOnce.Do(func() { close(ready) })
						}
					}
					if rerr != nil {
						return
					}
				}
			}()

			sigCh := make(chan os.Signal, 4)
			stateDir, err := os.MkdirTemp("", "sh-sig-*")
			if err != nil {
				t.Fatalf("MkdirTemp: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
			st := testSessionState(t)
			h, err := NewHost(Config{
				OuterToken:   "outer-tok-sig-test",
				OuterStdin:   tty,
				OuterStdout:  tty,
				Stderr:       io.Discard,
				HomeDir:      t.TempDir(),
				StateDir:     stateDir,
				SignalCh:     sigCh,
				GraceTimeout: 300 * time.Millisecond,
				Initial: &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", "printf 'SIG_CHILD_READY\\n'; sleep 30"},
					Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
					State:  st,
				},
			})
			if err != nil {
				t.Fatalf("NewHost: %v", err)
			}

			errCh := make(chan error, 1)
			go func() { errCh <- h.Run(context.Background()) }()

			select {
			case <-ready:
			case <-time.After(5 * time.Second):
				t.Fatalf("child did not become ready; out=%q", outBuf.String())
			}

			sigCh <- tc.sig

			var runErr error
			select {
			case runErr = <-errCh:
			case <-time.After(5 * time.Second):
				t.Fatalf("Host.Run did not exit after %s", tc.name)
			}
			closeTestPTY(ptmx, tty, drainDone)

			var exitErr *ExitError
			if !errors.As(runErr, &exitErr) || exitErr.Code != tc.wantCode {
				t.Fatalf("Host.Run error after %s = %v, want ExitError{Code: %d}", tc.name, runErr, tc.wantCode)
			}
			if strings.Contains(outBuf.String(), "clear=1") {
				t.Fatalf("%s must not emit OSC 7577 clear=1; got %q", tc.name, outBuf.String())
			}
			ctlDir := filepath.Join(stateDir, "ctl", fmt.Sprintf("%d", os.Getpid()))
			if _, statErr := os.Stat(ctlDir); !os.IsNotExist(statErr) {
				t.Errorf("ctl dir %s not cleaned up after %s (err=%v)", ctlDir, tc.name, statErr)
			}
		})
	}
}

func TestHost_InterruptDuringRestartAbortsBeforeSpawningNewChild(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	var readyOnce sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		buf := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(buf)
			if n > 0 {
				_, _ = outBuf.Write(buf[:n])
				if strings.Contains(outBuf.String(), "INT_RESTART_G1") {
					readyOnce.Do(func() { close(ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	sigCh := make(chan os.Signal, 4)
	gen2Started := filepath.Join(t.TempDir(), "gen2-started")
	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		SignalCh:     sigCh,
		GraceTimeout: 300 * time.Millisecond,
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "trap 'sleep 0.2; exit 0' TERM; printf 'INT_RESTART_G1\\n'; sleep 30"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("touch %q; sleep 30", gen2Started)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	runErrCh := make(chan error, 1)
	go func() { runErrCh <- h.Run(context.Background()) }()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("gen1 did not start; out=%q", outBuf.String())
	}

	// Start restart in background; once h.restarting flips true while Gen 1 is
	// draining SIGTERM, deliver SIGINT to the host.
	restartErrCh := make(chan error, 1)
	go func() {
		restartErrCh <- h.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}})
	}()

	deadline := time.Now().Add(3 * time.Second)
	for !h.restarting.Load() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !h.restarting.Load() {
		t.Fatal("host never entered restarting state")
	}

	sigCh <- syscall.SIGINT

	select {
	case rerr := <-restartErrCh:
		if rerr == nil {
			t.Fatal("expected RequestRestart to abort when SIGINT arrived during restart")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RequestRestart did not return after SIGINT")
	}

	var runErr error
	select {
	case runErr = <-runErrCh:
	case <-time.After(5 * time.Second):
		t.Fatal("Host.Run did not exit after SIGINT during restart")
	}
	closeTestPTY(ptmx, tty, drainDone)

	if _, statErr := os.Stat(gen2Started); !os.IsNotExist(statErr) {
		t.Fatalf("Gen 2 child was spawned despite SIGINT during restart!")
	}
	var exitErr *ExitError
	wantCode := 128 + int(syscall.SIGINT)
	if !errors.As(runErr, &exitErr) || exitErr.Code != wantCode {
		t.Fatalf("Host.Run error = %v, want ExitError{Code: %d}", runErr, wantCode)
	}
}

func TestHost_ReapUnpublishedGenDoesNotHang(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()

	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 150 * time.Millisecond,
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "exit 0"},
			State:  st,
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	// Spawn a child without starting startGenerationPumps (so gen.waitDone is never closed),
	// trapping SIGINT to also exercise the SIGKILL escalation path.
	spec := &GenerationSpec{
		Binary: "/bin/sh",
		Args:   []string{"/bin/sh", "-c", "trap '' INT; sleep 30"},
		Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
		State:  st,
	}
	gen, err := h.spawnGeneration(spec, 2, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("spawnGeneration: %v", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		h.reapUnpublishedGen(gen, syscall.SIGINT)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("reapUnpublishedGen hung waiting on unpublished generation")
	}
}

func TestHost_BackgroundTask_RestoresTermBeforeWaitAndCancelsCleanly(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(io.Discard, ptmx)
	}()

	var restoreOrder atomic.Int64
	var bgDoneOrder atomic.Int64
	var seq atomic.Int64
	var restoreOnce sync.Once
	bgStarted := make(chan struct{})
	termRestored := make(chan struct{})

	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		IsTerminal:  func(int) bool { return true },
		MakeRaw:     func(int) (*term.State, error) { return &term.State{}, nil },
		RestoreTerm: func(int, *term.State) error {
			restoreOrder.CompareAndSwap(0, seq.Add(1))
			restoreOnce.Do(func() { close(termRestored) })
			return nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "read _ && exit 0"},
			State:  st,
		},
		BackgroundTask: func(bgCtx context.Context) {
			close(bgStarted)
			<-bgCtx.Done()
			// Wait for RestoreTerm via explicit signal (with safety timer so an
			// inverted defer order fails the order check instead of deadlocking).
			safety := time.NewTimer(2 * time.Second)
			defer safety.Stop()
			select {
			case <-termRestored:
			case <-safety.C:
			}
			bgDoneOrder.Store(seq.Add(1))
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	go func() {
		<-bgStarted
		_, _ = ptmx.Write([]byte("exit\n"))
	}()

	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("Host.Run: %v", err)
	}
	closeTestPTY(ptmx, tty, drainDone)

	select {
	case <-bgStarted:
	default:
		t.Fatal("BackgroundTask was never started")
	}
	if restoreOrder.Load() == 0 || bgDoneOrder.Load() == 0 {
		t.Fatalf("expected both restoreTerm (%d) and bgDone (%d) to run", restoreOrder.Load(), bgDoneOrder.Load())
	}
	if restoreOrder.Load() >= bgDoneOrder.Load() {
		t.Errorf("restoreTerm (%d) must run before BackgroundTask wait finishes (%d)", restoreOrder.Load(), bgDoneOrder.Load())
	}
}

func TestHost_InitialInput_Gen1DeliveredAndNotReplayedOnGen2(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(&outBuf, ptmx)
	}()

	gen1Log := filepath.Join(t.TempDir(), "gen1.log")
	gen2Log := filepath.Join(t.TempDir(), "gen2.log")
	readyCh := make(chan *Host, 1)

	makeSpec := func(logPath string, initialInput []byte) *GenerationSpec {
		return &GenerationSpec{
			Binary:       "/bin/sh",
			Args:         []string{"/bin/sh", "-c", "printf 'STARTED\\n' > '" + logPath + "'; printf 'READY\\n'; IFS= read -r line; printf 'GOT:%s\\n' \"$line\" >> '" + logPath + "'; sleep 5"},
			Env:          []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:        testSessionState(t),
			InitialInput: initialInput,
		}
	}

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		Initial:      makeSpec(gen1Log, []byte("hello\n")),
		OnReady:      func(h *Host) { readyCh <- h },
		PrepareGeneration: func(_ context.Context, _ session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return makeSpec(gen2Log, nil), nil
		},
	})
	defer cleanup()

	h := <-readyCh
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw, rerr := os.ReadFile(gen1Log); rerr == nil && strings.Contains(string(raw), "GOT:hello") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if raw, rerr := os.ReadFile(gen1Log); rerr != nil || !strings.Contains(string(raw), "GOT:hello") {
		t.Fatalf("Gen 1 did not receive InitialInput: raw=%q err=%v", string(raw), rerr)
	}

	// Trigger Gen 2 hot-restart and verify InitialInput is NOT replayed.
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{Quiet: true}); err != nil {
		t.Fatalf("RequestRestart: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	gen2Started := false
	for time.Now().Before(deadline) {
		raw2, rerr := os.ReadFile(gen2Log)
		if rerr == nil && strings.Contains(string(raw2), "STARTED") && HostState(h.state.Load()) == StatePassThrough {
			gen2Started = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !gen2Started {
		raw2, _ := os.ReadFile(gen2Log)
		t.Fatalf("Gen 2 did not enter StatePassThrough with STARTED log: raw=%q state=%v", string(raw2), HostState(h.state.Load()))
	}
	_, _ = ptmx.Write([]byte("probe2\n"))
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if raw2, rerr := os.ReadFile(gen2Log); rerr == nil && strings.Contains(string(raw2), "GOT:probe2") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	raw2, rerr := os.ReadFile(gen2Log)
	if rerr != nil || !strings.Contains(string(raw2), "GOT:probe2") {
		t.Fatalf("Gen 2 did not receive probe2: raw=%q err=%v", string(raw2), rerr)
	}
	if strings.Contains(string(raw2), "GOT:hello") {
		t.Fatalf("Gen 2 replayed InitialInput unexpectedly: %q", string(raw2))
	}

	h.stateMu.Lock()
	cur := h.curGen
	h.hostExiting = true
	h.stateMu.Unlock()
	if cur != nil {
		h.terminateGen(cur, syscall.SIGTERM)
	}
	select {
	case runErr := <-errCh:
		_ = runErr
	case <-time.After(3 * time.Second):
		t.Fatal("host did not exit")
	}
	cleanup()
}

func TestHost_ModalOpen_FlushesShadowVTPlainOnChildExit(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "BEFORE_MODAL") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	modalStarted := make(chan struct{})
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:  tty,
		OuterStdout: tty,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		ModalRunner: &fakeModalRunner{
			run: func(ctx context.Context, _ ModalRequest) (ModalResult, error) {
				close(modalStarted)
				<-ctx.Done()
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'BEFORE_MODAL\\n'; sleep 0.2; printf 'WHILE_MODAL_EXITED\\n'; exit 7"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  testSessionState(t),
		},
	})
	defer cleanup()

	<-ready
	_, _ = ptmx.Write([]byte{0x1D})
	<-modalStarted
	err = <-errCh
	cleanup()

	var exitErr *ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 {
		t.Fatalf("err = %v, want ExitError(7)", err)
	}
	out := outBuf.String()
	altExitIdx := strings.Index(out, "\x1b[?1049l")
	flushedIdx := strings.Index(out, "WHILE_MODAL_EXITED")
	if altExitIdx < 0 || flushedIdx < 0 || flushedIdx < altExitIdx {
		t.Fatalf("expected WHILE_MODAL_EXITED flushed after \\x1b[?1049l; altExit=%d flushed=%d out=%q", altExitIdx, flushedIdx, out)
	}
}

func TestRelaunchTargetError_Formatting(t *testing.T) {
	valid := RelaunchTarget{
		TargetCWD:        "/tmp/repo-b",
		Profile:          "work",
		Harness:          "opencode",
		HarnessSessionID: "ses_123",
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid.Validate() unexpected error: %v", err)
	}
	err := &RelaunchTargetError{Target: valid}
	if !strings.Contains(err.Error(), "/tmp/repo-b") || !strings.Contains(err.Error(), "opencode:ses_123") {
		t.Errorf("unexpected RelaunchTargetError.Error() = %q", err.Error())
	}
	for _, bad := range []RelaunchTarget{
		{TargetCWD: "relative/path", Profile: "work", Harness: "claude", HarnessSessionID: "abc"},
		{TargetCWD: "/tmp/repo\x1b[31m", Profile: "work", Harness: "claude", HarnessSessionID: "abc"},
		{TargetCWD: "/tmp/repo", Profile: "work", Harness: "claude", HarnessSessionID: "--dangerously-skip-permissions"},
		{TargetCWD: "/tmp/repo", Profile: "work", Harness: "agy", HarnessSessionID: "550e8400-e29b-41d4-a716-446655440000"},
	} {
		if bad.Validate() == nil {
			t.Errorf("expected Validate() error for %+v", bad)
		}
	}
}

func TestHost_TrackProcessSessionID_ExplicitTrackedLogFile(t *testing.T) {
	t.Parallel()
	agy, ok := harness.Lookup("agy")
	if !ok {
		t.Fatal("agy harness descriptor missing")
	}

	home := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const (
		convExplicit = "11111111-aaaa-4444-8888-222222222222"
		convDecoy    = "99999999-bbbb-4444-8888-333333333333"
		childPID     = 4242
	)
	if err := os.WriteFile(filepath.Join(logDir, "cli-20261222_084708.log"), []byte(
		"Starting language server process with pid "+strconv.Itoa(childPID)+"\n"+
			"Streaming conversation "+convDecoy+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	explicitDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	explicitLog := filepath.Join(explicitDir, "custom-agy.log")
	if err := os.WriteFile(explicitLog, []byte(
		"Starting language server process with pid "+strconv.Itoa(childPID)+"\n"+
			"Streaming conversation "+convExplicit+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	st := testSessionState(t)
	st.Harness = "agy"
	spec := &GenerationSpec{
		Env:                   []string{"HOME=" + home},
		State:                 st,
		HarnessDesc:           agy,
		HasHarnessDesc:        true,
		TrackedLogFile:        explicitLog,
		TrackedLogFileManaged: true,
	}
	h, err := NewHost(Config{
		HomeDir:     home,
		OuterStdin:  os.Stdin,
		OuterStdout: os.Stdout,
		Stderr:      io.Discard,
		Initial:     spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	gen := &genHandle{pid: childPID, started: time.Now().Add(-5 * time.Second)}

	got := h.trackProcessSessionID(context.Background(), spec, gen)
	if got != convExplicit {
		t.Fatalf("trackProcessSessionID = %q, want %q", got, convExplicit)
	}
	for _, kv := range spec.Env {
		if strings.HasPrefix(kv, harness.AgyTrackedLogFileEnv+"=") {
			t.Fatalf("host-only env key %s leaked into child spec.Env: %v", harness.AgyTrackedLogFileEnv, spec.Env)
		}
	}

	// Missing explicit log must never fall back to decoy cli-*.log.
	specMissing := *spec
	specMissing.TrackedLogFile = filepath.Join(explicitDir, "does-not-exist.log")
	if got := h.trackProcessSessionID(context.Background(), &specMissing, gen); got != "" {
		t.Fatalf("missing TrackedLogFile fell back to %q, want empty", got)
	}
}

func TestHost_TrackProcessSessionID_PeerOwnedDefense(t *testing.T) {
	t.Parallel()
	agy, ok := harness.Lookup("agy")
	if !ok {
		t.Fatal("agy harness descriptor missing")
	}

	home := t.TempDir()
	stateDir := t.TempDir()
	peerPID := os.Getpid()
	peerStart, err := sessionctl.ProcessStartTime(peerPID)
	if err != nil || peerStart <= 0 {
		t.Fatalf("ProcessStartTime(%d) = (%d, %v)", peerPID, peerStart, err)
	}

	const (
		myConvID     = "aaaaaaaa-1111-4444-8888-000000000001"
		peerConvID   = "bbbbbbbb-2222-4444-8888-000000000002"
		otherConvID  = "cccccccc-3333-4444-8888-000000000003"
		childPID     = 5151
		trackedLogFn = "tracked.log"
	)

	peerDir := filepath.Join(sessionctl.CtlDir(stateDir), strconv.Itoa(peerPID))
	if err := os.MkdirAll(peerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	peerMeta := sessionctl.Meta{
		SchemaVersion:    sessionctl.SchemaVersion,
		PID:              peerPID,
		StartTime:        peerStart,
		AideSessionID:    "peer-aide-id",
		Harness:          "agy",
		HarnessSessionID: peerConvID,
	}
	metaBytes, err := json.Marshal(peerMeta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(peerDir, sessionctl.MetaFileName), metaBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	logDirTmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(logDirTmp, trackedLogFn)
	writeLog := func(convID string) {
		t.Helper()
		content := "Starting language server process with pid " + strconv.Itoa(childPID) + "\n" +
			"Streaming conversation " + convID + "\n"
		if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	st := testSessionState(t)
	st.Harness = "agy"
	st.HarnessSessionID = myConvID
	spec := &GenerationSpec{
		Env:                   []string{"HOME=" + home},
		State:                 st,
		HarnessDesc:           agy,
		HasHarnessDesc:        true,
		TrackedLogFile:        logPath,
		TrackedLogFileManaged: false,
	}
	h, err := NewHost(Config{
		HomeDir:     home,
		StateDir:    stateDir,
		HostPID:     peerPID + 1,
		OuterStdin:  os.Stdin,
		OuterStdout: os.Stdout,
		Stderr:      io.Discard,
		Initial:     spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	gen := &genHandle{pid: childPID, started: time.Now().Add(-5 * time.Second)}

	// Unisolated log must refuse overwriting known myConvID with peerConvID.
	writeLog(peerConvID)
	if got := h.trackProcessSessionID(context.Background(), spec, gen); got != "" {
		t.Fatalf("unisolated log overwrote known ID with peer-owned %q, want empty", got)
	}

	// Unisolated log may still update to an unowned conversation ID.
	writeLog(otherConvID)
	if got := h.trackProcessSessionID(context.Background(), spec, gen); got != otherConvID {
		t.Fatalf("unisolated log unowned ID = %q, want %q", got, otherConvID)
	}

	// Unisolated log still reports our own existing ID.
	writeLog(myConvID)
	if got := h.trackProcessSessionID(context.Background(), spec, gen); got != myConvID {
		t.Fatalf("unisolated log own ID = %q, want %q", got, myConvID)
	}

	// Managed isolated log allows intentional /resume to a peer-owned conversation.
	writeLog(peerConvID)
	specManaged := *spec
	specManaged.TrackedLogFileManaged = true
	if got := h.trackProcessSessionID(context.Background(), &specManaged, gen); got != peerConvID {
		t.Fatalf("managed log peer-owned ID = %q, want %q", got, peerConvID)
	}

	// Fresh unmanaged session (curID == "") must ALSO refuse latching onto peerConvID.
	h.stateMu.Lock()
	h.sessionState.HarnessSessionID = ""
	h.stateMu.Unlock()
	if got := h.trackProcessSessionID(context.Background(), spec, gen); got != "" {
		t.Fatalf("fresh unisolated log latched onto peer-owned %q, want empty", got)
	}

	// Unmanaged session explicitly resumed to peerConvID (curID == peerConvID) still reports it.
	h.stateMu.Lock()
	h.sessionState.HarnessSessionID = peerConvID
	h.stateMu.Unlock()
	if got := h.trackProcessSessionID(context.Background(), spec, gen); got != peerConvID {
		t.Fatalf("unisolated log with matching curID = %q, want %q", got, peerConvID)
	}
}

func TestHost_TrackedLogFileBlocksHistoryFallbackAndScrubsAmbientKeys(t *testing.T) {
	t.Parallel()
	agy, ok := harness.Lookup("agy")
	if !ok {
		t.Fatal("agy harness descriptor missing")
	}

	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli")
	logDir := filepath.Join(cliDir, "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const (
		convHistory = "dddddddd-1111-4444-8888-000000000001"
		convDecoy   = "eeeeeeee-2222-4444-8888-000000000002"
		childPID    = 6262
	)

	// Shared history.jsonl has a matching conversation in workDir.
	nowMS := time.Now().UnixMilli()
	histLine := `{"display":"hi","timestamp":` + strconv.FormatInt(nowMS, 10) + `,"workspace":` + strconv.Quote(workDir) + `,"conversationId":"` + convHistory + `"}` + "\n"
	if err := os.WriteFile(filepath.Join(cliDir, "history.jsonl"), []byte(histLine), 0o600); err != nil {
		t.Fatal(err)
	}

	// Decoy log matching childPID inside logDir.
	decoyLog := filepath.Join(logDir, "cli-20261222_084708.log")
	if err := os.WriteFile(decoyLog, []byte(
		"Starting language server process with pid "+strconv.Itoa(childPID)+"\n"+
			"Streaming conversation "+convDecoy+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	// Managed explicit log exists but has no Streaming conversation yet (e.g. fresh/collided).
	managedLog := filepath.Join(logDir, "cli-20261222_084708-test-p1-g1.log")
	if err := os.WriteFile(managedLog, []byte(
		"Starting language server process with pid "+strconv.Itoa(childPID)+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	st := testSessionState(t)
	st.Harness = "agy"
	st.CWD = workDir
	st.ProjectRoot = workDir
	spec := &GenerationSpec{
		Env: []string{
			"HOME=" + home,
			// Attempted ambient spoofing in spec.Env:
			harness.AgyTrackedLogFileEnv + "=" + decoyLog,
			"AIDE_CHILD_PID=" + strconv.Itoa(childPID),
		},
		State:                 st,
		HarnessDesc:           agy,
		HasHarnessDesc:        true,
		TrackedLogFile:        managedLog,
		TrackedLogFileManaged: true,
	}
	h, err := NewHost(Config{
		HomeDir:     home,
		OuterStdin:  os.Stdin,
		OuterStdout: os.Stdout,
		Stderr:      io.Discard,
		Initial:     spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	gen := &genHandle{pid: childPID, started: time.Now().Add(-5 * time.Second)}
	h.stateMu.Lock()
	h.activeSpec = spec
	h.curGen = gen
	h.stateMu.Unlock()

	// 1. syncDiscoveredSessionID must NOT fall through to shared history.jsonl when TrackedLogFile is set.
	h.syncDiscoveredSessionID(context.Background(), gen, false)
	if got := h.State().HarnessSessionID; got != "" {
		t.Fatalf("syncDiscoveredSessionID fell through to %q when TrackedLogFile is set", got)
	}

	// 2. Ambient AIDE_AGY_LOG_FILE and AIDE_CHILD_PID in spec.Env are ignored by trackProcessSessionID (when TrackedLogFile == "").
	spoofDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	spoofLog := filepath.Join(spoofDir, "spoofed.log")
	if err := os.WriteFile(spoofLog, []byte(
		"Starting language server process with pid 99999\n"+
			"Streaming conversation "+convDecoy+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	specAmbient := *spec
	specAmbient.TrackedLogFile = ""
	specAmbient.TrackedLogFileManaged = false
	specAmbient.Env = []string{
		"HOME=" + home,
		harness.AgyTrackedLogFileEnv + "=" + spoofLog,
		"AIDE_CHILD_PID=" + strconv.Itoa(childPID),
	}
	if got := h.trackProcessSessionID(context.Background(), &specAmbient, &genHandle{pid: 99999, started: gen.started}); got != "" {
		t.Fatalf("trackProcessSessionID honored ambient AIDE_AGY_LOG_FILE: got %q", got)
	}
	// Verify discoverSessionIDForGen ignores ambient AIDE_CHILD_PID / AIDE_AGY_LOG_FILE.
	if err := os.Remove(filepath.Join(cliDir, "history.jsonl")); err != nil {
		t.Fatal(err)
	}
	if got, derr := h.discoverSessionIDForGen(context.Background(), &specAmbient, gen.started); derr != nil || got != "" {
		t.Fatalf("discoverSessionIDForGen honored ambient AIDE_CHILD_PID/AIDE_AGY_LOG_FILE: got (%q, %v)", got, derr)
	}

	// 3. isPeerOwnedSessionID fails closed (true) when StateDir triggers a sessionctl.Discover error.
	hRel, err := NewHost(Config{
		HomeDir:     home,
		StateDir:    "relative/state",
		OuterStdin:  os.Stdin,
		OuterStdout: os.Stdout,
		Stderr:      io.Discard,
		Initial:     spec,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !hRel.isPeerOwnedSessionID(convDecoy) {
		t.Fatal("isPeerOwnedSessionID returned false on invalid StateDir, want true (fail closed)")
	}

	// 3. ValidateRestart must NOT fall through to history.jsonl when TrackedLogFile is set.
	if err := os.WriteFile(filepath.Join(cliDir, "history.jsonl"), []byte(histLine), 0o600); err != nil {
		t.Fatal(err)
	}
	var seenCandidate session.State
	var seenDryRun bool
	h.cfg.PrepareGeneration = func(ctx context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
		seenCandidate = cand
		seenDryRun = IsDryRun(ctx)
		return &GenerationSpec{State: cand}, nil
	}
	if IsDryRun(context.Background()) || IsDryRun(nil) { //nolint:staticcheck // verifying nil safety
		t.Fatal("IsDryRun should be false for background/nil context")
	}
	if err := h.ValidateRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"github"}}); err != nil {
		t.Fatalf("ValidateRestart: %v", err)
	}
	if !seenDryRun {
		t.Fatal("ValidateRestart did not mark PrepareGeneration ctx with IsDryRun")
	}
	if seenCandidate.HarnessSessionID != "" {
		t.Fatalf("ValidateRestart fell through to history.jsonl: HarnessSessionID = %q", seenCandidate.HarnessSessionID)
	}

	// 4. TrackedLogDisabled must block both trackProcessSessionID and ValidateRestart fallback to history.jsonl.
	specDisabled := *spec
	specDisabled.TrackedLogFile = ""
	specDisabled.TrackedLogFileManaged = false
	specDisabled.TrackedLogDisabled = true
	h.stateMu.Lock()
	h.activeSpec = &specDisabled
	h.stateMu.Unlock()
	if got := h.trackProcessSessionID(context.Background(), &specDisabled, gen); got != "" {
		t.Fatalf("TrackedLogDisabled allowed trackProcessSessionID: got %q", got)
	}
	h.syncDiscoveredSessionID(context.Background(), gen, false)
	if got := h.State().HarnessSessionID; got != "" {
		t.Fatalf("TrackedLogDisabled allowed syncDiscoveredSessionID fallback: got %q", got)
	}
	seenCandidate = session.State{}
	if err := h.ValidateRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"github"}}); err != nil {
		t.Fatalf("ValidateRestart (disabled): %v", err)
	}
	if seenCandidate.HarnessSessionID != "" {
		t.Fatalf("TrackedLogDisabled allowed ValidateRestart fallback: HarnessSessionID = %q", seenCandidate.HarnessSessionID)
	}
}

func TestHost_BuildMetaIncludesConversationStore(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "opencode-work", "opencode.db")
	h, err := NewHost(Config{
		Initial: &GenerationSpec{
			Binary:            "/bin/sh",
			Args:              []string{"/bin/sh"},
			ConversationStore: storePath,
			State: session.State{
				Version:       1,
				AideSessionID: "11111111-1111-4111-8111-111111111111",
				Harness:       "opencode",
				Profile:       "work",
			},
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	h.stateMu.Lock()
	meta := h.buildMetaLocked()
	h.stateMu.Unlock()
	if meta.ConversationStore != storePath {
		t.Fatalf("meta.ConversationStore = %q, want %q", meta.ConversationStore, storePath)
	}

	// Nil activeSpec leaves ConversationStore empty without panicking.
	h.stateMu.Lock()
	h.activeSpec = nil
	metaNil := h.buildMetaLocked()
	h.stateMu.Unlock()
	if metaNil.ConversationStore != "" {
		t.Fatalf("nil activeSpec meta.ConversationStore = %q, want empty", metaNil.ConversationStore)
	}
}
