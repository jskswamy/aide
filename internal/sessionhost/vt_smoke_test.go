package sessionhost_test

import (
	"strings"
	"testing"

	"github.com/creack/pty"
	"go.mitchellh.com/libghostty"
)

func TestLibGhosttyVTSmoke(t *testing.T) {
	t.Parallel()

	term, err := libghostty.NewTerminal(libghostty.WithSize(80, 24))
	if err != nil {
		t.Fatalf("NewTerminal: %v", err)
	}
	defer term.Close()

	if _, err := term.Write([]byte("\x1b[32mhello aide\x1b[0m\r\n")); err != nil {
		t.Fatalf("Terminal.Write: %v", err)
	}

	if err := term.Resize(100, 30, 0, 0); err != nil {
		t.Fatalf("Terminal.Resize: %v", err)
	}

	plainFmt, err := libghostty.NewFormatter(
		term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(true),
	)
	if err != nil {
		t.Fatalf("NewFormatter(plain): %v", err)
	}
	defer plainFmt.Close()

	plainOut, err := plainFmt.FormatString()
	if err != nil {
		t.Fatalf("plain FormatString: %v", err)
	}
	if !strings.Contains(plainOut, "hello aide") {
		t.Errorf("plain formatter output %q does not contain %q", plainOut, "hello aide")
	}

	vtFmt, err := libghostty.NewFormatter(
		term,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatVT),
	)
	if err != nil {
		t.Fatalf("NewFormatter(vt): %v", err)
	}
	defer vtFmt.Close()

	vtOut, err := vtFmt.FormatString()
	if err != nil {
		t.Fatalf("vt FormatString: %v", err)
	}
	if !strings.Contains(vtOut, "hello aide") {
		t.Errorf("vt formatter output %q does not contain %q", vtOut, "hello aide")
	}
	if !strings.Contains(vtOut, "\x1b[") {
		t.Errorf("vt formatter output %q missing ANSI escape sequence", vtOut)
	}
}

func TestPTYOpenSmoke(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close() }()
	defer func() { _ = tty.Close() }()

	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80}); err != nil {
		t.Fatalf("pty.Setsize: %v", err)
	}
	rows, cols, err := pty.Getsize(ptmx)
	if err != nil {
		t.Fatalf("pty.Getsize: %v", err)
	}
	if rows != 24 || cols != 80 {
		t.Errorf("pty.Getsize = (%d, %d), want (24, 80)", rows, cols)
	}
}
