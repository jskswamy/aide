package launchhud_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui/launchhud"
	"github.com/jskswamy/aide/internal/ui"
	"go.mitchellh.com/libghostty"
	"golang.org/x/sys/unix"
)

type notifyBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	ch  chan struct{}
}

func newNotifyBuffer() *notifyBuffer {
	return &notifyBuffer{ch: make(chan struct{}, 64)}
}

func (w *notifyBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	w.mu.Unlock()
	select {
	case w.ch <- struct{}{}:
	default:
	}
	return n, err
}

func (w *notifyBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

func (w *notifyBuffer) waitFor(timeout time.Duration, pred func(string) bool) (string, bool) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for {
		cur := w.String()
		if pred(cur) {
			return cur, true
		}
		select {
		case <-w.ch:
		case <-deadline.C:
			cur = w.String()
			return cur, pred(cur)
		}
	}
}

func formatVTOracleScreen(t *testing.T, cols, rows int, raw string) string {
	t.Helper()
	term, err := libghostty.NewTerminal(libghostty.WithSize(uint16(cols), uint16(rows)))
	if err != nil {
		t.Fatalf("libghostty.NewTerminal(%dx%d): %v", cols, rows, err)
	}
	defer term.Close()
	if _, err := term.Write([]byte(raw)); err != nil {
		t.Fatalf("term.Write: %v", err)
	}
	f, err := libghostty.NewFormatter(
		term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(false),
	)
	if err != nil {
		t.Fatalf("libghostty.NewFormatter: %v", err)
	}
	defer f.Close()
	out, err := f.FormatString()
	if err != nil {
		t.Fatalf("FormatString: %v", err)
	}
	return out
}

func sampleSnapshot(withAlerts bool) *status.Snapshot {
	snap := &status.Snapshot{
		Profile:          "work",
		MatchReason:      "path ~/src/acme/*",
		Agent:            "claude",
		AgentBinaryPath:  "/usr/local/bin/claude",
		Harness:          "claude",
		HarnessConfigDir: "~/.claude-work",
		IsolationTier: &sandbox.IsolationTier{
			Tier:    sandbox.TierPrimary,
			Backend: sandbox.BackendSeatbelt,
		},
		NetworkMode: "outbound",
		Capabilities: []ui.CapabilityDisplay{
			{Name: "go", Source: "context config"},
		},
	}
	if withAlerts {
		snap.AutoApprove = true
		snap.PostureAlerts = []status.PostureAlert{
			{
				Severity: "warning",
				Code:     "auto_approve",
				Message:  "AUTO-APPROVE (--auto-approve) is enabled — agent runs without confirmation",
				NextStep: "Pass --no-auto-approve or set yolo: false",
			},
		}
	}
	return snap
}

func TestShouldShow_Matrix(t *testing.T) {
	t.Parallel()

	cleanSnap := sampleSnapshot(false)
	alertSnap := sampleSnapshot(true)
	noticeSnap := &status.Snapshot{PreLaunchNotices: []string{"inherited worktree grant"}}
	freshSnap := &status.Snapshot{Capabilities: []ui.CapabilityDisplay{{Name: "python", FreshGrant: true}}}

	cases := []struct {
		name       string
		mode       config.ShowInfoMode
		snap       *status.Snapshot
		positional bool
		want       bool
	}{
		{"always_clean", config.ShowInfoAlways, cleanSnap, false, true},
		{"always_positional", config.ShowInfoAlways, alertSnap, true, false},
		{"off_alerts", config.ShowInfoOff, alertSnap, false, false},
		{"warnings_clean", config.ShowInfoWarnings, cleanSnap, false, false},
		{"warnings_alerts", config.ShowInfoWarnings, alertSnap, false, true},
		{"warnings_notices", config.ShowInfoWarnings, noticeSnap, false, true},
		{"warnings_fresh_grant", config.ShowInfoWarnings, freshSnap, false, true},
		{"warnings_positional", config.ShowInfoWarnings, alertSnap, true, false},
		{"warnings_nil_snap", config.ShowInfoWarnings, nil, false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := launchhud.ShouldShow(tc.mode, tc.snap, tc.positional); got != tc.want {
				t.Errorf("ShouldShow(%q, ..., %v) = %v, want %v", tc.mode, tc.positional, got, tc.want)
			}
		})
	}
}

func TestLaunchHUD_InlineRenderVTOracleAndCleanErase(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	sizes := []struct {
		name string
		cols int
		rows int
	}{
		{"40x12", 40, 12},
		{"80x24", 80, 24},
		{"120x34", 120, 34},
		{"180x45", 180, 45},
	}

	for _, sz := range sizes {
		t.Run(sz.name, func(t *testing.T) {
			inR, inW := io.Pipe()
			defer func() { _ = inW.Close(); _ = inR.Close() }()
			out := newNotifyBuffer()

			resCh := make(chan launchhud.Result, 1)
			errCh := make(chan error, 1)
			go func() {
				res, err := launchhud.Run(context.Background(), launchhud.Request{
					Snapshot:    sampleSnapshot(true),
					Mode:        config.ShowInfoAlways,
					TUIKey:      0x1D,
					HotkeyLabel: "Ctrl+]",
					Cols:        sz.cols,
					Rows:        sz.rows,
					Timeout:     3 * time.Second,
					Input:       inR,
					Output:      out,
				})
				resCh <- res
				errCh <- err
			}()

			rendered, ok := out.waitFor(2*time.Second, func(s string) bool {
				return strings.Contains(s, "Ctrl+W")
			})
			if !ok {
				t.Fatalf("timed out waiting for initial HUD render at %s; got:\n%q", sz.name, rendered)
			}

			if strings.Contains(rendered, "\x1b[?1049h") || strings.Contains(rendered, "\x1b[?1049l") {
				t.Fatalf("HUD must be inline and never emit alt-screen escapes: %q", rendered)
			}

			screenBeforeErase := formatVTOracleScreen(t, sz.cols, sz.rows, rendered)
			if !strings.Contains(screenBeforeErase, "aide") || !strings.Contains(screenBeforeErase, "work") {
				t.Fatalf("VT screen missing profile heading at %s:\n%s", sz.name, screenBeforeErase)
			}
			if sz.cols >= 96 && !strings.Contains(screenBeforeErase, "│") {
				t.Fatalf("expected 2-column split divider │ at %s:\n%s", sz.name, screenBeforeErase)
			}

			// Trigger immediate exit with Enter and verify full inline erase.
			_, _ = inW.Write([]byte{'\r'})
			if err := <-errCh; err != nil {
				t.Fatalf("Run error: %v", err)
			}
			res := <-resCh
			if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
				t.Fatalf("Enter result = %+v, want OutcomeLaunch with empty TypeAhead", res)
			}

			rawAll := out.String()
			if strings.Contains(rawAll, "\x1b[?1049h") || strings.Contains(rawAll, "\x1b[?1049l") {
				t.Fatalf("HUD emitted alt-screen escape on exit: %q", rawAll)
			}
			screenAfterErase := formatVTOracleScreen(t, sz.cols, sz.rows, rawAll)
			if strings.TrimSpace(screenAfterErase) != "" {
				t.Fatalf("HUD left visual residue after exit at %s:\n%q", sz.name, screenAfterErase)
			}
		})
	}
}

var hudSGRColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)

func TestLaunchHUD_NoColorEmitsZeroColorEscapes(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	var out bytes.Buffer

	res, err := launchhud.Run(context.Background(), launchhud.Request{
		Snapshot: sampleSnapshot(true),
		Mode:     config.ShowInfoAlways,
		Cols:     100,
		Rows:     24,
		Timeout:  30 * time.Millisecond,
		Input:    inR,
		Output:   &out,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Outcome != launchhud.OutcomeLaunch {
		t.Fatalf("Outcome = %v, want OutcomeLaunch", res.Outcome)
	}
	if hudSGRColorRE.MatchString(out.String()) {
		t.Fatalf("NO_COLOR=1 emitted SGR color escapes: %q", out.String())
	}
}

func TestLaunchHUD_TypeAheadPreservedWithoutTriggeringHUDHotkeys(t *testing.T) {
	t.Parallel()

	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	out := newNotifyBuffer()

	cycled := false
	resCh := make(chan launchhud.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot: sampleSnapshot(false),
			Mode:     config.ShowInfoAlways,
			TUIKey:   0x1D,
			Cols:     100,
			Rows:     24,
			Timeout:  3 * time.Second,
			Input:    inR,
			Output:   out,
			OnCycleMode: func(config.ShowInfoMode) error {
				cycled = true
				return nil
			},
		})
		resCh <- res
		errCh <- err
	}()

	if _, ok := out.waitFor(2*time.Second, func(s string) bool {
		return strings.Contains(s, "aide")
	}); !ok {
		t.Fatal("timed out waiting for HUD render")
	}

	const want = "fix the status check\n"
	_, _ = inW.Write([]byte(want))

	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	res := <-resCh
	if cycled {
		t.Fatal("type-ahead must not trigger OnCycleMode")
	}
	if res.Outcome != launchhud.OutcomeLaunch {
		t.Fatalf("Outcome = %v, want OutcomeLaunch", res.Outcome)
	}
	if string(res.TypeAhead) != want {
		t.Fatalf("TypeAhead = %q, want %q", string(res.TypeAhead), want)
	}
}

func TestLaunchHUD_BracketedPasteTypeAhead(t *testing.T) {
	t.Parallel()

	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	out := newNotifyBuffer()

	resCh := make(chan launchhud.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot: sampleSnapshot(false),
			Mode:     config.ShowInfoAlways,
			Cols:     80,
			Rows:     24,
			Timeout:  3 * time.Second,
			Input:    inR,
			Output:   out,
		})
		resCh <- res
		errCh <- err
	}()

	if _, ok := out.waitFor(2*time.Second, func(s string) bool {
		return strings.Contains(s, "aide")
	}); !ok {
		t.Fatal("timed out waiting for HUD render")
	}

	const want = "\x1b[200~hello world\x1b[201~"
	_, _ = inW.Write([]byte(want))

	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	res := <-resCh
	if res.Outcome != launchhud.OutcomeLaunch || string(res.TypeAhead) != want {
		t.Fatalf("bracketed paste result = %+v, want TypeAhead=%q", res, want)
	}
}

func TestLaunchHUD_Hotkeys_ConfigCyclePauseEscCtrlCAndTimeout(t *testing.T) {
	t.Parallel()

	t.Run("CtrlBracketOpensConfig", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				TUIKey:   0x1D,
				Cols:     80,
				Rows:     24,
				Timeout:  3 * time.Second,
				Input:    inR,
				Output:   out,
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte{0x1D})

		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeOpenConfig {
			t.Fatalf("Outcome = %v, want OutcomeOpenConfig", res.Outcome)
		}
	})

	t.Run("CtrlWCyclesModeAndArrowPauses", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		var cycledMu sync.Mutex
		var cycled []config.ShowInfoMode
		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				TUIKey:   0x1D,
				Cols:     100,
				Rows:     24,
				Timeout:  120 * time.Millisecond,
				Input:    inR,
				Output:   out,
				OnCycleMode: func(next config.ShowInfoMode) error {
					cycledMu.Lock()
					cycled = append(cycled, next)
					cycledMu.Unlock()
					return nil
				},
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}

		// Arrow down pauses countdown even past 120ms timeout.
		_, _ = inW.Write([]byte("\x1b[B"))
		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "[paused]") }); !ok {
			t.Fatalf("expected [paused] after Down arrow, got:\n%s", out.String())
		}

		// Cycle always -> warnings -> off -> always.
		_, _ = inW.Write([]byte{0x17, 0x17, 0x17})
		if _, ok := out.waitFor(2*time.Second, func(string) bool {
			cycledMu.Lock()
			n := len(cycled)
			cycledMu.Unlock()
			return n == 3
		}); !ok {
			cycledMu.Lock()
			gotCycled := append([]config.ShowInfoMode(nil), cycled...)
			cycledMu.Unlock()
			t.Fatalf("expected 3 OnCycleMode calls, got %v", gotCycled)
		}
		wantSeq := []config.ShowInfoMode{config.ShowInfoWarnings, config.ShowInfoOff, config.ShowInfoAlways}
		cycledMu.Lock()
		for i, want := range wantSeq {
			if cycled[i] != want {
				t.Errorf("cycled[%d] = %q, want %q", i, cycled[i], want)
			}
		}
		cycledMu.Unlock()

		// Standalone Esc launches cleanly.
		_, _ = inW.Write([]byte{0x1B})
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeLaunch || res.Mode != config.ShowInfoAlways {
			t.Fatalf("result = %+v, want OutcomeLaunch + ShowInfoAlways", res)
		}
	})

	t.Run("CtrlCAborts", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		errCh := make(chan error, 1)
		go func() {
			_, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     80,
				Rows:     24,
				Timeout:  3 * time.Second,
				Input:    inR,
				Output:   out,
			})
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte{0x03})
		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Ctrl+C err = %v, want context.Canceled", err)
		}
	})

	t.Run("TimeoutAutoCloses", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		var out bytes.Buffer

		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot: sampleSnapshot(false),
			Mode:     config.ShowInfoAlways,
			Cols:     80,
			Rows:     24,
			Timeout:  40 * time.Millisecond,
			Input:    inR,
			Output:   &out,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
			t.Fatalf("Timeout result = %+v, want OutcomeLaunch empty TypeAhead", res)
		}
	})
}

func TestLaunchHUD_CancelReaderDoesNotStealSubsequentPTYInput(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() {
		_ = ptmx.Close()
		_ = tty.Close()
	}()
	_ = pty.Setsize(ptmx, &pty.Winsize{Cols: 80, Rows: 24})

	// Drain PTY output so writes never block.
	go func() {
		_, _ = io.Copy(io.Discard, ptmx)
	}()

	res, err := launchhud.Run(context.Background(), launchhud.Request{
		Snapshot: sampleSnapshot(false),
		Mode:     config.ShowInfoAlways,
		Cols:     80,
		Rows:     24,
		Timeout:  50 * time.Millisecond,
		Input:    tty,
		Output:   tty,
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Outcome != launchhud.OutcomeLaunch {
		t.Fatalf("Outcome = %v, want OutcomeLaunch", res.Outcome)
	}

	// Write a byte after HUD exits: canceled reader goroutine must NOT steal it!
	const msg = "after_hud\n"
	if _, err := ptmx.Write([]byte(msg)); err != nil {
		t.Fatalf("ptmx.Write: %v", err)
	}
	br := bufio.NewReader(tty)
	doneCh := make(chan string, 1)
	go func() {
		line, _ := br.ReadString('\n')
		doneCh <- line
	}()

	select {
	case got := <-doneCh:
		if !strings.Contains(got, "after_hud") {
			t.Fatalf("subsequent tty read = %q, want %q", got, msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out reading subsequent byte from tty (leaked reader?)")
	}
}

type chunkedTestReader struct {
	chunks [][]byte
	idx    int
	mu     sync.Mutex
	closed chan struct{}
}

func newChunkedTestReader(chunks [][]byte) *chunkedTestReader {
	return &chunkedTestReader{
		chunks: chunks,
		closed: make(chan struct{}),
	}
}

func (r *chunkedTestReader) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.idx < len(r.chunks) {
		ch := r.chunks[r.idx]
		r.idx++
		r.mu.Unlock()
		n := copy(p, ch)
		return n, nil
	}
	r.mu.Unlock()
	<-r.closed
	return 0, io.EOF
}

func (r *chunkedTestReader) Close() {
	select {
	case <-r.closed:
	default:
		close(r.closed)
	}
}

func (r *chunkedTestReader) Remaining() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []byte
	for i := r.idx; i < len(r.chunks); i++ {
		out = append(out, r.chunks[i]...)
	}
	return out
}

func TestLaunchHUD_InitialBufferedAndPTYPreservation(t *testing.T) {
	t.Parallel()

	t.Run("InitialBufferedMergedWithPTYTypeAhead", func(t *testing.T) {
		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		defer func() {
			_ = ptmx.Close()
			_ = tty.Close()
		}()
		_ = pty.Setsize(ptmx, &pty.Winsize{Cols: 80, Rows: 24})
		go func() {
			_, _ = io.Copy(io.Discard, ptmx)
		}()

		if _, err := ptmx.Write([]byte("world\n")); err != nil {
			t.Fatalf("ptmx.Write: %v", err)
		}
		// Wait deterministically for the PTY kernel buffer to deliver "world\n" to tty.
		fd := tty.Fd()
		if fd > math.MaxInt32 {
			t.Fatalf("tty fd %d overflows int32", fd)
		}
		pollFds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		for {
			n, perr := unix.Poll(pollFds, 1000)
			if perr == unix.EINTR {
				continue
			}
			if perr != nil {
				t.Fatalf("unix.Poll: %v", perr)
			}
			if n == 0 || pollFds[0].Revents&unix.POLLIN == 0 {
				t.Fatal("timed out waiting for PTY input readiness")
			}
			break
		}

		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot:        sampleSnapshot(false),
			Mode:            config.ShowInfoAlways,
			Cols:            80,
			Rows:            24,
			Timeout:         2 * time.Second,
			Input:           tty,
			InitialBuffered: []byte("hello "),
			Output:          tty,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Outcome != launchhud.OutcomeLaunch || string(res.TypeAhead) != "hello world\n" {
			t.Fatalf("result = %+v, want TypeAhead=%q", res, "hello world\n")
		}
	})

	t.Run("InitialBufferedArrowKeepsRawPTYCancelable", func(t *testing.T) {
		ptmx, tty, err := pty.Open()
		if err != nil {
			t.Fatalf("pty.Open: %v", err)
		}
		defer func() {
			_ = ptmx.Close()
			_ = tty.Close()
		}()
		_ = pty.Setsize(ptmx, &pty.Winsize{Cols: 80, Rows: 24})
		go func() {
			_, _ = io.Copy(io.Discard, ptmx)
		}()

		out := newNotifyBuffer()
		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, rerr := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot:        sampleSnapshot(false),
				Mode:            config.ShowInfoAlways,
				Cols:            80,
				Rows:            24,
				Timeout:         2 * time.Second,
				Input:           tty,
				InitialBuffered: []byte("\x1b[B"),
				Output:          out,
			})
			resCh <- res
			errCh <- rerr
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "[paused]") }); !ok {
			t.Fatalf("expected [paused] from InitialBuffered arrow, got:\n%s", out.String())
		}
		if _, err := ptmx.Write([]byte{'\r'}); err != nil {
			t.Fatalf("ptmx.Write Enter: %v", err)
		}
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res := <-resCh; res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
			t.Fatalf("result = %+v, want OutcomeLaunch empty TypeAhead", res)
		}

		// Verify cancelreader canceled the raw *os.File reader without stealing subsequent bytes.
		const after = "post_hud\n"
		if _, err := ptmx.Write([]byte(after)); err != nil {
			t.Fatalf("ptmx.Write after: %v", err)
		}
		br := bufio.NewReader(tty)
		gotCh := make(chan string, 1)
		go func() {
			line, _ := br.ReadString('\n')
			gotCh <- line
		}()
		select {
		case got := <-gotCh:
			if !strings.Contains(got, "post_hud") {
				t.Fatalf("subsequent tty read = %q, want %q", got, after)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("timed out reading subsequent tty input")
		}
	})
}

func TestLaunchHUD_RapidChunksShutdownNoDeadlockOrDroppedTypeAhead(t *testing.T) {
	t.Parallel()

	t.Run("TypeAheadCollects25RapidChunks", func(t *testing.T) {
		chunks := make([][]byte, 25)
		var want strings.Builder
		for i := range chunks {
			s := fmt.Sprintf("c%02d,", i)
			chunks[i] = []byte(s)
			want.WriteString(s)
		}
		r := newChunkedTestReader(chunks)
		defer r.Close()
		var out bytes.Buffer

		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot: sampleSnapshot(false),
			Mode:     config.ShowInfoAlways,
			Cols:     80,
			Rows:     24,
			Timeout:  2 * time.Second,
			Input:    r,
			Output:   &out,
		})
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		combined := string(res.TypeAhead) + string(r.Remaining())
		if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) == 0 || combined != want.String() {
			t.Fatalf("TypeAhead=%q + Remaining=%q = %q, want %q", string(res.TypeAhead), string(r.Remaining()), combined, want.String())
		}
	})

	t.Run("NonTypeAheadExitWith25QueuedChunksDoesNotDeadlock", func(t *testing.T) {
		chunks := make([][]byte, 26)
		chunks[0] = []byte{'\r'}
		for i := 1; i < len(chunks); i++ {
			chunks[i] = []byte("x")
		}
		r := newChunkedTestReader(chunks)
		defer r.Close()
		var out bytes.Buffer

		done := make(chan struct{})
		var res launchhud.Result
		var runErr error
		go func() {
			res, runErr = launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     80,
				Rows:     24,
				Timeout:  2 * time.Second,
				Input:    r,
				Output:   &out,
			})
			close(done)
		}()

		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("launchhud.Run deadlocked shutting down reader with >16 queued chunks")
		}
		if runErr != nil {
			t.Fatalf("Run: %v", runErr)
		}
		if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
			t.Fatalf("result = %+v, want OutcomeLaunch empty TypeAhead", res)
		}
	})
}

func TestLaunchHUD_EscAsTUIKey(t *testing.T) {
	t.Parallel()

	t.Run("ArrowScrollAndStandaloneEscOpensConfig", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot:    sampleSnapshot(true),
				Mode:        config.ShowInfoAlways,
				TUIKey:      0x1B,
				HotkeyLabel: "Esc",
				Cols:        100,
				Rows:        10,
				Timeout:     2 * time.Second,
				Input:       inR,
				Output:      out,
			})
			resCh <- res
			errCh <- err
		}()

		rendered, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "Esc config") })
		if !ok {
			t.Fatalf("timed out waiting for HUD render; got:\n%s", rendered)
		}
		if strings.Contains(rendered, "Enter/Esc launch") {
			t.Fatalf("footer should say 'Enter launch · Esc config', got:\n%s", rendered)
		}

		// Arrow down/up must scroll and pause rather than opening config on leading 0x1B.
		_, _ = inW.Write([]byte("\x1b[B"))
		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "[paused]") }); !ok {
			t.Fatalf("expected [paused] on Down arrow when TUIKey=Esc, got:\n%s", out.String())
		}
		_, _ = inW.Write([]byte("\x1b[A"))

		// Standalone Esc opens config.
		_, _ = inW.Write([]byte{0x1B})
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeOpenConfig {
			t.Fatalf("Outcome = %v, want OutcomeOpenConfig", res.Outcome)
		}
	})

	t.Run("BracketedPasteWithEscAsTUIKey", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot:    sampleSnapshot(false),
				Mode:        config.ShowInfoAlways,
				TUIKey:      0x1B,
				HotkeyLabel: "Esc",
				Cols:        100,
				Rows:        24,
				Timeout:     2 * time.Second,
				Input:       inR,
				Output:      out,
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		const want = "\x1b[200~pasted\x1b[201~"
		_, _ = inW.Write([]byte(want))
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeLaunch || string(res.TypeAhead) != want {
			t.Fatalf("result = %+v, want OutcomeLaunch + TypeAhead=%q", res, want)
		}
	})
}

func TestLaunchHUD_SplitEscapeSequencesAcrossChunks(t *testing.T) {
	t.Parallel()

	t.Run("SplitBracketedPaste", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     80,
				Rows:     24,
				Timeout:  2 * time.Second,
				EscWait:  300 * time.Millisecond,
				Input:    inR,
				Output:   out,
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte("\x1b["))
		_, _ = inW.Write([]byte("200~pasted\x1b[201~"))

		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		const want = "\x1b[200~pasted\x1b[201~"
		if res.Outcome != launchhud.OutcomeLaunch || string(res.TypeAhead) != want {
			t.Fatalf("result = %+v, want TypeAhead=%q", res, want)
		}
	})

	t.Run("SplitThreeChunkArrowDown", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     80,
				Rows:     24,
				Timeout:  2 * time.Second,
				EscWait:  300 * time.Millisecond,
				Input:    inR,
				Output:   out,
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte("\x1b"))
		_, _ = inW.Write([]byte("["))
		_, _ = inW.Write([]byte("B"))

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "[paused]") }); !ok {
			t.Fatalf("expected [paused] after 3-chunk split Down arrow, got:\n%s", out.String())
		}
		_, _ = inW.Write([]byte{'\r'})
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
			t.Fatalf("result = %+v, want OutcomeLaunch empty TypeAhead", res)
		}
	})
}

func TestLaunchHUD_Compact80x24ShowsFreshGrantNotice(t *testing.T) {
	t.Parallel()

	snap := sampleSnapshot(false)
	snap.Capabilities = append(snap.Capabilities, ui.CapabilityDisplay{Name: "python", FreshGrant: true})

	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	out := newNotifyBuffer()

	errCh := make(chan error, 1)
	go func() {
		_, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot: snap,
			Mode:     config.ShowInfoWarnings,
			Cols:     80,
			Rows:     24,
			Timeout:  2 * time.Second,
			Input:    inR,
			Output:   out,
		})
		errCh <- err
	}()

	rendered, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "Ctrl+W") })
	if !ok {
		t.Fatalf("timed out waiting for HUD render; got:\n%s", rendered)
	}
	screen := formatVTOracleScreen(t, 80, 24, rendered)
	if !strings.Contains(screen, "fresh grant: python") {
		t.Fatalf("expected 'fresh grant: python' in 80x24 1-col HUD, got:\n%s", screen)
	}
	_, _ = inW.Write([]byte{'\r'})
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestLaunchHUD_CtrlWExtendsTimerBrieflyAndAutoLaunches(t *testing.T) {
	t.Parallel()

	t.Run("AutoLaunchesAfterCtrlWWithoutPause", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		resCh := make(chan launchhud.Result, 1)
		errCh := make(chan error, 1)
		go func() {
			res, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     100,
				Rows:     24,
				Timeout:  80 * time.Millisecond,
				Input:    inR,
				Output:   out,
				OnCycleMode: func(config.ShowInfoMode) error {
					return nil
				},
			})
			resCh <- res
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte{0x17})

		select {
		case err := <-errCh:
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("Ctrl+W paused countdown indefinitely instead of auto-launching")
		}
		res := <-resCh
		if res.Outcome != launchhud.OutcomeLaunch || res.Mode != config.ShowInfoWarnings {
			t.Fatalf("result = %+v, want OutcomeLaunch + ShowInfoWarnings", res)
		}
		if strings.Contains(out.String(), "[paused]") {
			t.Fatalf("Ctrl+W should keep countdown active rather than showing [paused], got:\n%s", out.String())
		}
	})

	t.Run("SurfacesOnCycleModeError", func(t *testing.T) {
		inR, inW := io.Pipe()
		defer func() { _ = inW.Close(); _ = inR.Close() }()
		out := newNotifyBuffer()

		errCh := make(chan error, 1)
		go func() {
			_, err := launchhud.Run(context.Background(), launchhud.Request{
				Snapshot: sampleSnapshot(false),
				Mode:     config.ShowInfoAlways,
				Cols:     100,
				Rows:     24,
				Timeout:  2 * time.Second,
				Input:    inR,
				Output:   out,
				OnCycleMode: func(config.ShowInfoMode) error {
					return errors.New("disk full")
				},
			})
			errCh <- err
		}()

		if _, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "aide") }); !ok {
			t.Fatal("timed out waiting for HUD")
		}
		_, _ = inW.Write([]byte{0x17})
		rendered, ok := out.waitFor(2*time.Second, func(s string) bool { return strings.Contains(s, "disk full") })
		if !ok {
			t.Fatalf("expected OnCycleMode error in HUD footer, got:\n%s", rendered)
		}
		_, _ = inW.Write([]byte{'\r'})
		if err := <-errCh; err != nil {
			t.Fatalf("Run: %v", err)
		}
	})
}

func TestLaunchHUD_LiveResizeReflowsNarrowAndWide(t *testing.T) {
	t.Parallel()

	inR, inW := io.Pipe()
	defer func() { _ = inW.Close(); _ = inR.Close() }()
	out := newNotifyBuffer()
	resizeCh := make(chan [2]int, 4)
	defer close(resizeCh)

	resCh := make(chan launchhud.Result, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := launchhud.Run(context.Background(), launchhud.Request{
			Snapshot:    sampleSnapshot(true),
			Mode:        config.ShowInfoAlways,
			TUIKey:      0x1D,
			HotkeyLabel: "Ctrl+]",
			Cols:        68,
			Rows:        20,
			Timeout:     5 * time.Second,
			Input:       inR,
			Output:      out,
			ResizeCh:    resizeCh,
		})
		resCh <- res
		errCh <- err
	}()

	rendered, ok := out.waitFor(2*time.Second, func(s string) bool {
		return strings.Contains(s, "Startup HUD:")
	})
	if !ok {
		t.Fatalf("timed out waiting for initial 68x20 HUD render; got:\n%s", rendered)
	}
	if strings.Contains(rendered, "Alerts & Notices") {
		t.Fatalf("68x20 layout (< 96) should be single-column without 'Alerts & Notices':\n%s", rendered)
	}

	// Widen live to 120x30 -> must switch to split-pane layout with "Alerts & Notices" + "│".
	off1 := len(out.String())
	resizeCh <- [2]int{120, 30}
	wideOut, ok := out.waitFor(2*time.Second, func(s string) bool {
		if len(s) <= off1 {
			return false
		}
		delta := s[off1:]
		return strings.Contains(delta, "Alerts & Notices") && strings.Contains(delta, "│")
	})
	if !ok {
		t.Fatalf("timed out waiting for 120x30 split-pane redraw; delta:\n%s", wideOut[off1:])
	}

	// Narrow live to 52x16 -> must switch to < 64 compact hints ("cfg").
	off2 := len(out.String())
	resizeCh <- [2]int{52, 16}
	narrowOut, ok := out.waitFor(2*time.Second, func(s string) bool {
		if len(s) <= off2 {
			return false
		}
		delta := s[off2:]
		return strings.Contains(delta, "cfg") && !strings.Contains(delta, "Alerts & Notices")
	})
	if !ok {
		t.Fatalf("timed out waiting for 52x16 compact redraw; delta:\n%s", narrowOut[off2:])
	}

	// Verify reflowed erase upRows (> line count - 1) was emitted when narrowing from 120 -> 52.
	narrowDelta := narrowOut[off2:]
	if !strings.Contains(narrowDelta, "\x1b[J") {
		t.Fatalf("expected inline erase sequence on resize redraw, got %q", narrowDelta)
	}

	_, _ = inW.Write([]byte{'\r'})
	if err := <-errCh; err != nil {
		t.Fatalf("Run: %v", err)
	}
	res := <-resCh
	if res.Outcome != launchhud.OutcomeLaunch || len(res.TypeAhead) != 0 {
		t.Fatalf("Enter result = %+v, want OutcomeLaunch with empty TypeAhead", res)
	}
}

func TestLaunchHUD_LogoResponsiveAndNoColor(t *testing.T) {
	cases := []struct {
		name        string
		cols        int
		rows        int
		noColor     bool
		projectRoot string
		wantLogo    string
		hideLogo    bool
	}{
		{"40x12_hidden", 40, 12, false, "", "▄▀█", true},
		{"64x18_block_with_project", 64, 18, false, "/Users/alice/source/github.com/acme/payments", "▄▀█ █ █▀▄ █▀▀", false},
		{"80x24_block", 80, 24, false, "/Users/alice/source/github.com/acme/aide", "▄▀█ █ █▀▄ █▀▀", false},
		{"120x34_block", 120, 34, false, "/Users/alice/source/github.com/acme/aide", "▄▀█ █ █▀▄ █▀▀", false},
		{"180x45_block", 180, 45, false, "/Users/alice/source/github.com/acme/aide", "▄▀█ █ █▀▄ █▀▀", false},
		{"80x24_nocolor_ascii", 80, 24, true, "/Users/alice/source/github.com/acme/aide", `/__\ | (_| (/_`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noColor {
				t.Setenv("NO_COLOR", "1")
			} else {
				t.Setenv("NO_COLOR", "")
			}
			inR, inW := io.Pipe()
			defer func() { _ = inW.Close(); _ = inR.Close() }()
			out := newNotifyBuffer()

			snap := sampleSnapshot(false)
			if tc.projectRoot != "" {
				snap.ProjectRoot = tc.projectRoot
			}

			errCh := make(chan error, 1)
			go func() {
				_, err := launchhud.Run(context.Background(), launchhud.Request{
					Snapshot: snap,
					Mode:     config.ShowInfoAlways,
					TUIKey:   0x1D,
					Cols:     tc.cols,
					Rows:     tc.rows,
					Timeout:  3 * time.Second,
					Input:    inR,
					Output:   out,
				})
				errCh <- err
			}()

			rendered, ok := out.waitFor(2*time.Second, func(s string) bool {
				return strings.Contains(s, "Launching in")
			})
			if !ok {
				t.Fatalf("timed out waiting for Launch HUD render; got:\n%s", out.String())
			}
			_, _ = inW.Write([]byte{'\r'})
			if err := <-errCh; err != nil {
				t.Fatalf("Run: %v", err)
			}

			screen := formatVTOracleScreen(t, tc.cols, tc.rows, rendered)
			if tc.noColor && hudSGRColorRE.MatchString(rendered) {
				t.Fatalf("NO_COLOR=1 emitted SGR color escapes: %q", rendered)
			}
			if tc.hideLogo {
				if strings.Contains(screen, tc.wantLogo) {
					t.Fatalf("%s unexpectedly rendered logo:\n%s", tc.name, screen)
				}
				return
			}
			if !strings.Contains(screen, tc.wantLogo) {
				t.Fatalf("%s missing logo %q:\n%s", tc.name, tc.wantLogo, screen)
			}
			if tc.noColor && strings.Contains(screen, "▄▀█") {
				t.Fatalf("NO_COLOR unexpectedly emitted Unicode block logo:\n%s", screen)
			}
			if tc.projectRoot != "" && !strings.Contains(screen, "payments") && !strings.Contains(screen, "acme/aide") {
				t.Fatalf("%s missing project subtitle:\n%s", tc.name, screen)
			}
			firstLine := strings.Split(screen, "\n")[0]
			if strings.Contains(firstLine, "...") {
				t.Fatalf("%s truncated heading with '...': %q", tc.name, firstLine)
			}
		})
	}
}
