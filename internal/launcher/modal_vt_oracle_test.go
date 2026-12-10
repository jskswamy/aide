package launcher

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionhost"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"go.mitchellh.com/libghostty"
)

// TestEmbeddedInlineRenderer_LibGhosttyVTOracle verifies that BubbleTea v2's
// inline renderer (AltScreen=false) renders Rows-tall embedded modal and
// dashboard frames into a libghostty VT at 80x24 and 40x12 with:
//   - zero vertical scroll (top border / header stays at row 0),
//   - zero \x1b[?1049l emissions from embedded sub-programs, and
//   - color SGR sequences preserved through non-TTY writers when NO_COLOR="".
func TestEmbeddedInlineRenderer_LibGhosttyVTOracle(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("COLORTERM", "truecolor")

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
		t.Run("modal_status_"+sz.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			configDir := t.TempDir()
			projectDir := t.TempDir()
			writeMinimalConfig(t, configDir, "profiles:\n  work:\n    agent: claude\n    sandbox: false\ndefault_profile: work\n")

			l := &Launcher{ConfigDir: configDir, Version: "test"}
			runner, ok := l.newModalRunner(projectDir, home, projectDir).(*launcherModalRunner)
			if !ok {
				t.Fatal("expected *launcherModalRunner")
			}
			ctx, cancel := context.WithCancel(context.Background())
			inR, inW := io.Pipe()
			out := newNotifyWriter()

			errCh := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, err := runner.RunWithAction(ctx, sessionhost.ModalRequest{
					Cols:         sz.cols,
					Rows:         sz.rows,
					Hotkey:       0x1D,
					SessionState: session.State{Profile: "work", Harness: "claude"},
					Input:        inR,
					Output:       out,
					HomeDir:      home,
				}, sessionhost.HotkeyStatus)
				errCh <- err
			}()
			defer func() {
				cancel()
				_ = inW.Close()
				_ = inR.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
			}()

			rawBeforeClose, rendered := out.waitFor(3*time.Second, func(s string) bool {
				plain := stripLauncherANSI(s)
				return strings.Contains(s, "╭") && strings.Contains(s, "╰") && strings.Contains(plain, "Posture")
			})
			if !rendered {
				t.Fatalf("timed out waiting for Tab 5 Status modal frame (%s); got:\n%q", sz.name, out.String())
			}
			_, _ = inW.Write([]byte{0x1B})

			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("modal runner error: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for modal exit")
			}

			if strings.Contains(out.String(), "\x1b[?1049l") {
				t.Fatalf("embedded modal emitted \\x1b[?1049l: %q", out.String())
			}
			screen := formatVTOracleScreen(t, sz.cols, sz.rows, rawBeforeClose)
			lines := strings.Split(screen, "\n")
			topRow := -1
			bottomRow := -1
			for i, l := range lines {
				if topRow < 0 && strings.Contains(l, "╭") {
					topRow = i
				}
				if strings.Contains(l, "╰") {
					bottomRow = i
				}
			}
			if len(lines) > sz.rows || topRow < 0 || topRow > 1 || bottomRow < 0 || bottomRow >= sz.rows {
				t.Fatalf("Tab 5 %s exceeded bounds or scrolled: rows=%d topRow=%d bottomRow=%d\n%s",
					sz.name, len(lines), topRow, bottomRow, screen)
			}
			if strings.Contains(screen, "...") {
				t.Fatalf("Tab 5 %s unexpectedly truncated with '...':\n%s", sz.name, screen)
			}
		})

		if sz.cols > 80 {
			continue
		}
		t.Run("modal_"+sz.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			configDir := t.TempDir()
			projectDir := t.TempDir()
			writeMinimalConfig(t, configDir, "profiles:\n  work:\n    agent: claude\n    sandbox: false\ndefault_profile: work\n")

			l := &Launcher{ConfigDir: configDir, Version: "test"}
			ctx, cancel := context.WithCancel(context.Background())
			inR, inW := io.Pipe()
			out := newNotifyWriter()

			errCh := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				_, err := l.newModalRunner(projectDir, home, projectDir).Run(ctx, sessionhost.ModalRequest{
					Cols:         sz.cols,
					Rows:         sz.rows,
					Hotkey:       0x1D,
					SessionState: session.State{Profile: "work", Harness: "claude"},
					Input:        inR,
					Output:       out,
					HomeDir:      home,
				})
				errCh <- err
			}()
			defer func() {
				cancel()
				_ = inW.Close()
				_ = inR.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
			}()

			rawBeforeClose, rendered := out.waitFor(3*time.Second, func(s string) bool {
				return strings.Contains(s, "╭") && strings.Contains(s, "╰")
			})
			if !rendered {
				t.Fatalf("timed out waiting for complete modal frame (╭..╰); got:\n%q", out.String())
			}
			_, _ = inW.Write([]byte{0x1B})

			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("modal runner error: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for modal exit")
			}

			rawAll := out.String()
			if strings.Contains(rawAll, "\x1b[?1049l") {
				t.Fatalf("embedded modal emitted \\x1b[?1049l: %q", rawAll)
			}
			if !strings.Contains(rawBeforeClose, "\x1b[3") && !strings.Contains(rawBeforeClose, "\x1b[9") {
				t.Fatalf("expected ANSI color SGR sequences through non-TTY writer, got:\n%q", rawBeforeClose)
			}

			screen := formatVTOracleScreen(t, sz.cols, sz.rows, rawBeforeClose)
			lines := strings.Split(screen, "\n")
			topRow := -1
			bottomRow := -1
			for i, l := range lines {
				if topRow < 0 && strings.Contains(l, "╭") {
					topRow = i
				}
				if strings.Contains(l, "╰") {
					bottomRow = i
				}
			}
			if len(lines) > sz.rows || topRow < 0 || topRow > 1 || bottomRow < 0 || bottomRow >= sz.rows {
				t.Fatalf("expected centered modal frame within %d rows with zero vertical scroll, got rows=%d topRow=%d bottomRow=%d\nfull screen:\n%s",
					sz.rows, len(lines), topRow, bottomRow, screen)
			}
		})

		t.Run("dashboard_"+sz.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			configDir := t.TempDir()
			projectDir := t.TempDir()
			writeMinimalConfig(t, configDir, "profiles:\n  work:\n    agent: claude\n    sandbox: false\ndefault_profile: work\n")

			ctx, cancel := context.WithCancel(context.Background())
			inR, inW := io.Pipe()
			out := newNotifyWriter()

			errCh := make(chan error, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				errCh <- dashboard.Run(ctx, dashboard.Config{
					ConfigDir:    configDir,
					CWD:          projectDir,
					HomeDir:      home,
					Version:      "test",
					Embedded:     true,
					UseAltScreen: false,
					Cols:         sz.cols,
					Rows:         sz.rows,
					InitialRoute: dashboard.RouteProfileOverview,
					Input:        inR,
					Output:       out,
				})
			}()
			defer func() {
				cancel()
				_ = inW.Close()
				_ = inR.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
				}
			}()

			rawBeforeClose, rendered := out.waitFor(3*time.Second, func(s string) bool {
				plain := stripLauncherANSI(s)
				return strings.Contains(plain, "aide") && strings.Contains(plain, "q:back to modal")
			})
			if !rendered {
				t.Fatalf("timed out waiting for complete dashboard frame (header + footer); got:\n%q", out.String())
			}
			_, _ = inW.Write([]byte("q"))

			select {
			case err := <-errCh:
				if err != nil {
					t.Fatalf("dashboard.Run error: %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("timed out waiting for embedded dashboard exit")
			}

			rawAll := out.String()
			if strings.Contains(rawAll, "\x1b[?1049l") {
				t.Fatalf("embedded dashboard emitted \\x1b[?1049l: %q", rawAll)
			}

			screen := formatVTOracleScreen(t, sz.cols, sz.rows, rawBeforeClose)
			lines := strings.Split(screen, "\n")
			if len(lines) == 0 || !strings.Contains(lines[0], "aide") {
				t.Fatalf("expected dashboard header on VT row 0 (zero vertical scroll), got row 0 = %q\nfull screen:\n%s",
					firstLine(lines), screen)
			}
		})
	}
}

type notifyWriter struct {
	buf syncBuffer
	ch  chan struct{}
}

func newNotifyWriter() *notifyWriter {
	return &notifyWriter{ch: make(chan struct{}, 1)}
}

func (w *notifyWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	select {
	case w.ch <- struct{}{}:
	default:
	}
	return n, err
}

func (w *notifyWriter) String() string {
	return w.buf.String()
}

func (w *notifyWriter) waitFor(timeout time.Duration, pred func(string) bool) (string, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		s := w.buf.String()
		if pred(s) {
			return s, true
		}
		select {
		case <-w.ch:
		case <-timer.C:
			s = w.buf.String()
			return s, pred(s)
		}
	}
}

func formatVTOracleScreen(t *testing.T, cols, rows int, raw string) string {
	t.Helper()

	term, err := libghostty.NewTerminal(libghostty.WithSize(uint16(cols), uint16(rows)))
	if err != nil {
		t.Fatalf("libghostty.NewTerminal: %v", err)
	}
	defer term.Close()

	// Replay sessionhost openModal alt-screen reset + modalOutputWriter CRLF-normalized output.
	if _, err := term.Write([]byte("\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>1u")); err != nil {
		t.Fatalf("term.Write entry: %v", err)
	}
	if _, err := term.Write(normalizeBareLF(raw)); err != nil {
		t.Fatalf("term.Write output: %v", err)
	}

	plainFmt, err := libghostty.NewFormatter(
		term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
	)
	if err != nil {
		t.Fatalf("NewFormatter: %v", err)
	}
	defer plainFmt.Close()

	screen, err := plainFmt.FormatString()
	if err != nil {
		t.Fatalf("FormatString: %v", err)
	}
	return screen
}

func firstLine(lines []string) string {
	if len(lines) == 0 {
		return ""
	}
	return lines[0]
}

// normalizeBareLF mirrors sessionhost.modalOutputWriter's raw-TTY LF->CRLF
// translation so libghostty receives the exact wire bytes written to the outer
// raw-mode TTY.
func normalizeBareLF(s string) []byte {
	out := make([]byte, 0, len(s)+32)
	prevCR := false
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == '\n' && !prevCR {
			out = append(out, '\r', '\n')
			prevCR = false
			continue
		}
		out = append(out, b)
		prevCR = (b == '\r')
	}
	return out
}
