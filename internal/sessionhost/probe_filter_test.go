package sessionhost

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"golang.org/x/term"
)

func TestStripTerminalProbeReplies(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain_text", "hello world\r\n", "hello world\r\n"},
		{"rex_xtversion_and_da1", "\x1bP>|rex 1.0.1\x1b\\\x1b[?62;22c", ""},
		{"surrounded_by_user_input", "abc\x1bP>|rex 1.0.1\x1b\\\x1b[?62;22cdef\r", "abcdef\r"},
		{"da2_and_da3", "\x1b[>0;10;1c\x1b[=0c", ""},
		{"preserves_arrow_keys", "\x1b[A\x1b[B\x1b[1;5C", "\x1b[A\x1b[B\x1b[1;5C"},
		{"preserves_bare_esc", "\x1b", "\x1b"},
		{"preserves_osc", "\x1b]0;title\x07", "\x1b]0;title\x07"},
		{"preserves_bare_da_no_digits", "\x1b[?c", "\x1b[?c"},
		{"preserves_semicolon_only_da", "\x1b[?;c", "\x1b[?;c"},
		{"preserves_malformed_xtversion", "\x1bP>|rex\x00bad\x1b\\", "\x1bP>|rex\x00bad\x1b\\"},
		{"preserves_unterminated_xtversion", "\x1bP>|rex 1.0.1", "\x1bP>|rex 1.0.1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := stripTerminalProbeReplies([]byte(tc.in))
			if !bytes.Equal(got, []byte(tc.want)) {
				t.Fatalf("stripTerminalProbeReplies(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestPTYEchoEnabledReflectsRawMode(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()

	if !ptyEchoEnabled(int(ptmx.Fd())) {
		t.Fatal("expected freshly opened PTY to have ECHO enabled")
	}
	if _, err := term.MakeRaw(int(tty.Fd())); err != nil {
		t.Fatalf("MakeRaw: %v", err)
	}
	if ptyEchoEnabled(int(ptmx.Fd())) {
		t.Fatal("expected raw-mode PTY to have ECHO disabled")
	}
}

func TestWaitDrainStdin_InvalidFDAndRealPipe(t *testing.T) {
	t.Parallel()

	// Invalid fd and zero timeouts return without hanging.
	waitDrainStdin(-1, 20*time.Millisecond, 40*time.Millisecond)
	waitDrainStdin(0, 0, 0)

	// Closed writer (POLLHUP without POLLIN) returns immediately rather than spinning maxWait.
	rClosed, wClosed, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	_ = wClosed.Close()
	defer func() { _ = rClosed.Close() }()
	startHup := time.Now()
	waitDrainStdin(int(rClosed.Fd()), 50*time.Millisecond, 500*time.Millisecond)
	if elapsed := time.Since(startHup); elapsed >= 300*time.Millisecond {
		t.Fatalf("waitDrainStdin spun on POLLHUP for %v, expected immediate return", elapsed)
	}

	// Readable pipe (POLLIN) waits briefly while a reader consumes the incoming bytes.
	rData, wData, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = rData.Close(); _ = wData.Close() }()
	if _, err := wData.Write([]byte("\x1bP>|rex 1.0.1\x1b\\")); err != nil {
		t.Fatalf("write pipe: %v", err)
	}
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		buf := make([]byte, 64)
		_, _ = rData.Read(buf)
	}()
	waitDrainStdin(int(rData.Fd()), 20*time.Millisecond, 100*time.Millisecond)
	<-drained
}

func TestHost_DispatchStdinChunk_CookedStripsProbesRawForwardsAndExitDrains(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = tty.Close() }()

	h := &Host{
		ptmx:   ptmx,
		tuiKey: 0x1d,
	}
	h.state.Store(int32(StatePassThrough))
	filter := newPasteFilterWithReload(0x1d, nil)

	// 1. Child PTY in cooked mode (ECHO ON): XTVERSION + DA1 stripped, user text preserved.
	probe := "\x1bP>|rex 1.0.1\x1b\\\x1b[?62;22c"
	h.dispatchStdinChunk(context.Background(), filter, []byte(probe+"hi\n"))
	gotCooked := readPTYUntil(t, tty, "hi", time.Second)
	if bytes.Contains(gotCooked, []byte("rex 1.0.1")) || bytes.Contains(gotCooked, []byte("?62;22c")) {
		t.Fatalf("cooked mode leaked probe reply to child PTY: %q", gotCooked)
	}

	// 2. Child PTY in raw mode (ECHO OFF): XTVERSION + DA1 forwarded untouched.
	if _, err := term.MakeRaw(int(tty.Fd())); err != nil {
		t.Fatalf("MakeRaw: %v", err)
	}
	h.dispatchStdinChunk(context.Background(), filter, []byte(probe))
	gotRaw := readPTYUntil(t, tty, "?62;22c", time.Second)
	if !bytes.Contains(gotRaw, []byte("\x1bP>|rex 1.0.1\x1b\\")) || !bytes.Contains(gotRaw, []byte("\x1b[?62;22c")) {
		t.Fatalf("raw mode did not forward probe reply untouched: %q", gotRaw)
	}

	// 3. drainingExit discards all stdin chunks without writing to child PTY.
	h.drainingExit.Store(true)
	h.dispatchStdinChunk(context.Background(), filter, []byte("should-not-arrive\n"))
	h.drainingExit.Store(false)
	h.dispatchStdinChunk(context.Background(), filter, []byte("SENTINEL\n"))
	gotAfter := readPTYUntil(t, tty, "SENTINEL", time.Second)
	if bytes.Contains(gotAfter, []byte("should-not-arrive")) {
		t.Fatalf("drainingExit leaked bytes to child PTY: %q", gotAfter)
	}
}

func readPTYUntil(t *testing.T, f *os.File, needle string, timeout time.Duration) []byte {
	t.Helper()
	_ = f.SetReadDeadline(time.Now().Add(timeout))
	defer func() { _ = f.SetReadDeadline(time.Time{}) }()
	var acc []byte
	buf := make([]byte, 256)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			if bytes.Contains(acc, []byte(needle)) {
				return acc
			}
		}
		if err != nil {
			t.Fatalf("readPTYUntil(%q) failed after %q: %v", needle, acc, err)
		}
	}
}

func TestHost_Run_DrainsLateProbeRepliesBeforeRestoreTerm(t *testing.T) {
	t.Parallel()

	outerPTMX, outerTTY, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	var outBuf syncBuffer
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		_, _ = io.Copy(&outBuf, outerPTMX)
	}()

	var restored atomic.Bool
	var injected atomic.Bool
	ready := make(chan struct{})

	cfg := Config{
		Initial: &GenerationSpec{
			Binary:   "/bin/sh",
			Args:     []string{"/bin/sh", "-c", "printf 'READY_TO_EXIT\\n'; sleep 0.05"},
			Env:      os.Environ(),
			ApplyRes: sandbox.ApplyResult{},
			State:    session.State{Profile: "test", Harness: "sh"},
		},
		OuterStdin:  outerTTY,
		OuterStdout: outerTTY,
		Stderr:      outerTTY,
		IsTerminal:  term.IsTerminal,
		MakeRaw:     term.MakeRaw,
		RestoreTerm: func(fd int, state *term.State) error {
			restored.Store(true)
			return term.Restore(fd, state)
		},
		OnReady: func(*Host) {
			close(ready)
		},
	}

	errCh, cleanup := startTestHost(t, outerPTMX, outerTTY, drainDone, cfg)
	defer cleanup()

	<-ready
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(outBuf.String(), "READY_TO_EXIT") {
			if injected.CompareAndSwap(false, true) {
				// Inject Rex XTVERSION+DA1 right as the child is exiting so it lands
				// during the exit drain window before RestoreTerm re-enables ECHO.
				_, _ = outerPTMX.Write([]byte("\x1bP>|rex 1.0.1\x1b\\\x1b[?62;22c"))
			}
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !injected.Load() {
		t.Fatalf("timed out waiting for READY_TO_EXIT; out=%q", outBuf.String())
	}

	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("Host.Run: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Host.Run exit")
	}

	if !restored.Load() {
		t.Fatal("expected RestoreTerm to be called on Host.Run exit")
	}
	gotOut := outBuf.String()
	if strings.Contains(gotOut, "rex 1.0.1") || strings.Contains(gotOut, "?62;22c") {
		t.Fatalf("late probe reply leaked/echoed into outer terminal on exit: %q", gotOut)
	}
}
