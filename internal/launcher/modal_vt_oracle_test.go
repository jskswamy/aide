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
		{"80x24", 80, 24},
		{"40x12", 40, 12},
	}

	for _, sz := range sizes {
		t.Run("modal_"+sz.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			configDir := t.TempDir()
			projectDir := t.TempDir()
			writeMinimalConfig(t, configDir, "profiles:\n  work:\n    agent: claude\n    sandbox: false\ndefault_profile: work\n")

			l := &Launcher{ConfigDir: configDir, Version: "test"}
			inR, inW := io.Pipe()
			defer func() {
				_ = inR.Close()
				_ = inW.Close()
			}()
			var out syncBuffer

			errCh := make(chan error, 1)
			go func() {
				_, err := l.newModalRunner(projectDir, home, projectDir).Run(context.Background(), sessionhost.ModalRequest{
					Cols:         sz.cols,
					Rows:         sz.rows,
					Hotkey:       0x1D,
					SessionState: session.State{Profile: "work", Harness: "claude"},
					Input:        inR,
					Output:       &out,
					HomeDir:      home,
				})
				errCh <- err
			}()

			deadline := time.Now().Add(3 * time.Second)
			rendered := false
			for time.Now().Before(deadline) {
				s := out.String()
				if strings.Contains(s, "╭") && strings.Contains(s, "╰") {
					rendered = true
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !rendered {
				t.Fatalf("timed out waiting for complete modal frame (╭..╰); got:\n%q", out.String())
			}
			rawBeforeClose := out.String()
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

			term, err := libghostty.NewTerminal(libghostty.WithSize(uint16(sz.cols), uint16(sz.rows)))
			if err != nil {
				t.Fatalf("libghostty.NewTerminal: %v", err)
			}
			defer term.Close()

			// Replay sessionhost openModal alt-screen reset + modalOutputWriter CRLF-normalized output.
			if _, err := term.Write([]byte("\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>0u")); err != nil {
				t.Fatalf("term.Write entry: %v", err)
			}
			if _, err := term.Write(normalizeBareLF(rawBeforeClose)); err != nil {
				t.Fatalf("term.Write modal output: %v", err)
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

			inR, inW := io.Pipe()
			defer func() {
				_ = inR.Close()
				_ = inW.Close()
			}()
			var out syncBuffer

			errCh := make(chan error, 1)
			go func() {
				errCh <- dashboard.Run(context.Background(), dashboard.Config{
					ConfigDir:    configDir,
					CWD:          projectDir,
					HomeDir:      home,
					Version:      "test",
					Embedded:     true,
					UseAltScreen: false,
					Cols:         sz.cols,
					Rows:         sz.rows,
					Input:        inR,
					Output:       &out,
				})
			}()

			deadline := time.Now().Add(3 * time.Second)
			rendered := false
			for time.Now().Before(deadline) {
				plain := stripLauncherANSI(out.String())
				if strings.Contains(plain, "aide") && strings.Contains(plain, "0-5/Tab:areas") {
					rendered = true
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !rendered {
				t.Fatalf("timed out waiting for complete dashboard frame (header + footer); got:\n%q", out.String())
			}
			rawBeforeClose := out.String()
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

			term, err := libghostty.NewTerminal(libghostty.WithSize(uint16(sz.cols), uint16(sz.rows)))
			if err != nil {
				t.Fatalf("libghostty.NewTerminal: %v", err)
			}
			defer term.Close()

			if _, err := term.Write([]byte("\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>0u")); err != nil {
				t.Fatalf("term.Write entry: %v", err)
			}
			if _, err := term.Write(normalizeBareLF(rawBeforeClose)); err != nil {
				t.Fatalf("term.Write dashboard output: %v", err)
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
			lines := strings.Split(screen, "\n")
			if len(lines) == 0 || !strings.Contains(lines[0], "aide") {
				t.Fatalf("expected dashboard header on VT row 0 (zero vertical scroll), got row 0 = %q\nfull screen:\n%s",
					firstLine(lines), screen)
			}
		})
	}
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
