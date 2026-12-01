package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/launcher"
)

func TestNoSessionHostFlagParsingAndHelp(t *testing.T) {
	var gotLauncher *launcher.Launcher
	cmd := buildRootCmd(func(l *launcher.Launcher, _ string, _ string, _ []string, _, _ bool, _, _ []string) error {
		gotLauncher = l
		return nil
	})
	cmd.SetArgs([]string{"--no-session-host"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute(--no-session-host) error = %v", err)
	}
	if gotLauncher == nil || !gotLauncher.NoSessionHost {
		t.Fatalf("expected Launcher.NoSessionHost=true, got %+v", gotLauncher)
	}

	var helpBuf bytes.Buffer
	helpCmd := buildRootCmd(nil)
	helpCmd.SetOut(&helpBuf)
	helpCmd.SetArgs([]string{"--help"})
	if err := helpCmd.Execute(); err != nil {
		t.Fatalf("Execute(--help) error = %v", err)
	}
	if !strings.Contains(helpBuf.String(), "--no-session-host") {
		t.Errorf("--help output missing --no-session-host:\n%s", helpBuf.String())
	}
}
