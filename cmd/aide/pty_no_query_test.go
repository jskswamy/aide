package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

// TestCLI_RealPTY_ZeroTerminalQueriesAndFastExit proves that removing
// internal/tui/darkbg leaves fast non-TUI commands (`aide --version`,
// `aide prompt`) free of OSC 10/11/12, DA1/DA2, and Kitty capability queries
// on a real PTY and exiting well under the 500ms ceiling (guarding against any
// 5-second OSC 11 stall).
func TestCLI_RealPTY_ZeroTerminalQueriesAndFastExit(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping real-PTY binary build test in -short mode")
	}

	binPath := os.Getenv("AIDE_E2E_BIN")
	if binPath == "" {
		binPath = filepath.Join(t.TempDir(), "aide")
		buildCmd := exec.CommandContext(context.Background(), "go", "build", "-o", binPath, ".")
		if out, err := buildCmd.CombinedOutput(); err != nil {
			t.Fatalf("go build aide binary failed: %v\n%s", err, out)
		}
	}

	homeDir := t.TempDir()
	env := append(os.Environ(),
		"HOME="+homeDir,
		"XDG_CONFIG_HOME="+filepath.Join(homeDir, ".config"),
		"XDG_STATE_HOME="+filepath.Join(homeDir, ".local", "state"),
		"TERM=xterm-256color",
		"COLORTERM=truecolor",
	)

	// Warm up once via PTY to avoid macOS first-exec dyld/AMFI cold-cache overhead.
	warmCtx, warmCancel := context.WithTimeout(context.Background(), 5*time.Second)
	warmCmd := exec.CommandContext(warmCtx, binPath, "--version")
	warmCmd.Env = env
	if warmPtmx, err := pty.StartWithSize(warmCmd, &pty.Winsize{Rows: 24, Cols: 80}); err == nil {
		warmDrain := make(chan struct{})
		go func() {
			defer close(warmDrain)
			_, _ = io.Copy(io.Discard, warmPtmx)
		}()
		_ = warmCmd.Wait()
		_ = warmPtmx.Close()
		<-warmDrain
	}
	warmCancel()

	forbiddenQueries := []struct {
		name string
		seq  string
	}{
		{"OSC 10", "\x1b]10;?"},
		{"OSC 11", "\x1b]11;?"},
		{"OSC 12", "\x1b]12;?"},
		{"DA1", "\x1b[c"},
		{"DA1-0", "\x1b[0c"},
		{"DA2", "\x1b[>c"},
		{"DA2-0", "\x1b[>0c"},
		{"Kitty query", "\x1b[?u"},
	}

	cases := []struct {
		name string
		args []string
	}{
		{"version", []string{"--version"}},
		{"prompt", []string{"prompt"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			cmd := exec.CommandContext(ctx, binPath, tc.args...)
			cmd.Env = env

			start := time.Now()
			ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
			if err != nil {
				t.Fatalf("pty.StartWithSize: %v", err)
			}

			var buf bytes.Buffer
			readDone := make(chan struct{})
			go func() {
				defer close(readDone)
				_, _ = io.Copy(&buf, ptmx)
			}()

			waitErr := cmd.Wait()
			elapsed := time.Since(start)
			_ = ptmx.Close()
			<-readDone

			if waitErr != nil {
				t.Fatalf("aide %v exited with error: %v (output=%q)", tc.args, waitErr, buf.String())
			}
			out := buf.String()
			for _, f := range forbiddenQueries {
				if strings.Contains(out, f.seq) {
					t.Errorf("aide %v emitted forbidden %s query (%q) on real PTY: %q", tc.args, f.name, f.seq, out)
				}
			}
			t.Logf("aide %v real-PTY duration: %v", tc.args, elapsed)
			// Guard against any 5-second OSC 11 / terminal-query stall while
			// tolerating macOS/CI process-launch jitter on a CGo binary.
			if elapsed > 500*time.Millisecond {
				t.Errorf("aide %v took %v on real PTY, want <= 500ms (output=%q)", tc.args, elapsed, out)
			}
		})
	}
}
