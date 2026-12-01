package main

import (
	"os"
	"testing"

	"github.com/creack/pty"
)

func TestEffectiveBannerStyle_TTYPreservesPreference(t *testing.T) {
	got := effectiveBannerStyle("boxed", true, "")
	if got != "boxed" {
		t.Errorf("TTY + preference=boxed → %q, want boxed", got)
	}
}

func TestEffectiveBannerStyle_NonTTYForcesCompact(t *testing.T) {
	got := effectiveBannerStyle("boxed", false, "")
	if got != "compact" {
		t.Errorf("non-TTY + preference=boxed → %q, want compact", got)
	}
}

func TestEffectiveBannerStyle_ExplicitOverrideWinsOverNonTTY(t *testing.T) {
	got := effectiveBannerStyle("compact", false, "boxed")
	if got != "boxed" {
		t.Errorf("non-TTY + explicit boxed → %q, want boxed", got)
	}
}

func TestEffectiveBannerStyle_ExplicitOverrideWinsOverTTY(t *testing.T) {
	got := effectiveBannerStyle("clean", true, "compact")
	if got != "compact" {
		t.Errorf("TTY + explicit compact → %q, want compact", got)
	}
}

func TestIsInteractiveStdout(_ *testing.T) {
	_ = isInteractiveTerminal(os.Stdout)
}

func TestIsInteractiveTerminal(t *testing.T) {
	if isInteractiveTerminal(nil) {
		t.Error("isInteractiveTerminal(nil) = true, want false")
	}

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	defer func() { _ = devNull.Close() }()
	if isInteractiveTerminal(devNull) {
		t.Errorf("isInteractiveTerminal(%s) = true, want false (char device is not a TTY)", os.DevNull)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() {
		_ = pr.Close()
		_ = pw.Close()
	}()
	if isInteractiveTerminal(pr) || isInteractiveTerminal(pw) {
		t.Error("isInteractiveTerminal(pipe) = true, want false")
	}

	ptm, pts, err := pty.Open()
	if err != nil {
		t.Skipf("pty.Open unavailable: %v", err)
	}
	defer func() {
		_ = ptm.Close()
		_ = pts.Close()
	}()
	if !isInteractiveTerminal(pts) {
		t.Error("isInteractiveTerminal(pty slave) = false, want true")
	}
}
