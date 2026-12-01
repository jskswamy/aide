package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/creack/pty"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func TestConfigCommandNonTTYFailsCleanly(t *testing.T) {
	t.Parallel()

	cmd := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"config"})

	code := runMain(cmd)
	if code == 0 {
		t.Fatalf("expected non-zero exit for non-TTY aide config, got 0 (out=%q err=%q)", out.String(), errBuf.String())
	}
	combined := strings.ToLower(out.String() + errBuf.String())
	if !strings.Contains(combined, "tty") && !strings.Contains(combined, "terminal") {
		t.Fatalf("expected TTY error message, got %q", combined)
	}
}

func TestConfigCommandNonInteractiveFlagFailsCleanly(t *testing.T) {
	t.Parallel()

	cmd := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"config", "--non-interactive"})

	if code := runMain(cmd); code == 0 {
		t.Fatal("expected non-zero exit for aide config --non-interactive")
	}
}

func TestInitUICommandNonTTYFailsCleanly(t *testing.T) {
	t.Parallel()

	cmd := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(&out)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"init", "--ui"})

	if code := runMain(cmd); code == 0 {
		t.Fatal("expected non-zero exit for non-TTY aide init --ui")
	}
}

func TestUICommandRemovedAndConfigRegistered(t *testing.T) {
	t.Parallel()

	root := buildRootCmd(nil)
	for _, sub := range root.Commands() {
		if sub.Name() == "ui" {
			t.Fatal("ui subcommand must be removed from root command")
		}
	}

	var helpOut bytes.Buffer
	root.SetOut(&helpOut)
	root.SetErr(&helpOut)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("--help failed: %v", err)
	}
	if !strings.Contains(helpOut.String(), "  config ") {
		t.Fatalf("root --help missing config command:\n%s", helpOut.String())
	}
	if strings.Contains(helpOut.String(), "\n  ui ") {
		t.Fatalf("root --help must not list ui command:\n%s", helpOut.String())
	}

	// Executing `aide ui` must fail as an unknown command.
	cmdUI := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	cmdUI.SetOut(&out)
	cmdUI.SetErr(&errBuf)
	cmdUI.SetArgs([]string{"ui"})
	if code := runMain(cmdUI); code == 0 {
		t.Fatal("expected non-zero exit for removed aide ui command")
	}
}

func TestConfigSubcommandsPreserved(t *testing.T) {
	t.Parallel()

	cfgCmd := configCmd()
	wantSubs := map[string]bool{
		"show":    false,
		"edit":    false,
		"migrate": false,
		"schema":  false,
	}
	for _, sub := range cfgCmd.Commands() {
		if _, ok := wantSubs[sub.Name()]; ok {
			wantSubs[sub.Name()] = true
		}
	}
	for name, found := range wantSubs {
		if !found {
			t.Fatalf("configCmd missing subcommand %q", name)
		}
	}
}

func TestStandaloneDashboardPTYDispatchForConfigInitAndSetup(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("pty.Open unavailable: %v", err)
	}
	defer func() {
		_ = ptmx.Close()
		_ = tty.Close()
	}()

	var captured dashboard.Config
	origRun := runDashboard
	runDashboard = func(_ context.Context, cfg dashboard.Config) error {
		captured = cfg
		return nil
	}
	t.Cleanup(func() { runDashboard = origRun })

	// 1. aide config --tab usage --profile work
	cmdCfgTab := buildRootCmd(nil)
	cmdCfgTab.SetIn(tty)
	cmdCfgTab.SetOut(tty)
	cmdCfgTab.SetErr(tty)
	cmdCfgTab.SetArgs([]string{"config", "--tab", "usage", "--profile", "work"})
	if err := cmdCfgTab.Execute(); err != nil {
		t.Fatalf("aide config --tab usage on PTY: %v", err)
	}
	if !captured.UseAltScreen || captured.Embedded || captured.InitialArea != dashboard.AreaUsage || captured.ProfileHint != "work" {
		t.Fatalf("unexpected dashboard config for aide config --tab usage: %+v", captured)
	}

	// 2. aide config <section> (positional), --section, and --area
	for _, tc := range []struct {
		name     string
		args     []string
		wantArea dashboard.Area
	}{
		{"bare", []string{"config"}, dashboard.AreaAuto},
		{"positional", []string{"config", "capabilities"}, dashboard.AreaCapabilities},
		{"section flag", []string{"config", "--section", "secrets"}, dashboard.AreaOnboarding},
		{"area flag", []string{"config", "--area", "doctor"}, dashboard.AreaProvision},
	} {
		captured = dashboard.Config{}
		cmdCfg := buildRootCmd(nil)
		cmdCfg.SetIn(tty)
		cmdCfg.SetOut(tty)
		cmdCfg.SetErr(tty)
		cmdCfg.SetArgs(tc.args)
		if err := cmdCfg.Execute(); err != nil {
			t.Fatalf("aide %v on PTY: %v", tc.args, err)
		}
		if !captured.UseAltScreen || captured.Embedded || captured.InitialArea != tc.wantArea {
			t.Fatalf("%s: unexpected dashboard config: %+v (want InitialArea=%q)", tc.name, captured, tc.wantArea)
		}
	}

	// 3. aide init --ui --force
	captured = dashboard.Config{}
	cmdInit := buildRootCmd(nil)
	cmdInit.SetIn(tty)
	cmdInit.SetOut(tty)
	cmdInit.SetErr(tty)
	cmdInit.SetArgs([]string{"init", "--ui", "--force"})
	if err := cmdInit.Execute(); err != nil {
		t.Fatalf("aide init --ui --force on PTY: %v", err)
	}
	if !captured.UseAltScreen || captured.Embedded || captured.InitialArea != dashboard.AreaOnboarding || !captured.ForceInit {
		t.Fatalf("unexpected dashboard config for aide init --ui: %+v", captured)
	}

	// 4. aide setup on PTY routes to standalone dashboard while remaining Hidden: true
	if !setupCmd().Hidden {
		t.Fatal("setupCmd must stay Hidden: true")
	}
	captured = dashboard.Config{}
	cmdSetup := buildRootCmd(nil)
	cmdSetup.SetIn(tty)
	cmdSetup.SetOut(tty)
	cmdSetup.SetErr(tty)
	cmdSetup.SetArgs([]string{"setup"})
	if err := cmdSetup.Execute(); err != nil {
		t.Fatalf("aide setup on PTY: %v", err)
	}
	if !captured.UseAltScreen || captured.Embedded || captured.InitialArea != dashboard.AreaAuto {
		t.Fatalf("unexpected dashboard config for aide setup: %+v", captured)
	}
}

func TestResolveDashboardAreaFlagsErrors(t *testing.T) {
	t.Parallel()

	for _, conflict := range [][4]string{
		{"", "", "profiles", "usage"},
		{"profiles", "usage", "", ""},
		{"profiles", "", "usage", ""},
		{"", "profiles", "", "usage"},
	} {
		if _, err := resolveDashboardAreaFlags(conflict[0], conflict[1], conflict[2], conflict[3]); err == nil {
			t.Fatalf("expected conflict error for %v", conflict)
		}
	}
	if got, err := resolveDashboardAreaFlags("profiles", "", "PROFILES", ""); err != nil || got != dashboard.AreaProfiles {
		t.Fatalf("matching case-insensitive flags returned (%q, %v), want (%q, nil)", got, err, dashboard.AreaProfiles)
	}
	if _, err := resolveDashboardAreaFlags("bogus", "", "", ""); err == nil {
		t.Fatal("expected error for unknown area")
	}
	for in, want := range map[string]dashboard.Area{
		"":             dashboard.AreaAuto,
		"auto":         dashboard.AreaAuto,
		"home":         dashboard.AreaAuto,
		"1":            dashboard.AreaOnboarding,
		"onboard":      dashboard.AreaOnboarding,
		"onboarding":   dashboard.AreaOnboarding,
		"init":         dashboard.AreaOnboarding,
		"secrets":      dashboard.AreaOnboarding,
		"vault":        dashboard.AreaOnboarding,
		"2":            dashboard.AreaProfiles,
		"profile":      dashboard.AreaProfiles,
		"profiles":     dashboard.AreaProfiles,
		"agents":       dashboard.AreaProfiles,
		"gateways":     dashboard.AreaProfiles,
		"gateway":      dashboard.AreaProfiles,
		"3":            dashboard.AreaCapabilities,
		"cap":          dashboard.AreaCapabilities,
		"caps":         dashboard.AreaCapabilities,
		"capabilities": dashboard.AreaCapabilities,
		"sandbox":      dashboard.AreaCapabilities,
		"4":            dashboard.AreaProvision,
		"provision":    dashboard.AreaProvision,
		"provisioning": dashboard.AreaProvision,
		"sync":         dashboard.AreaProvision,
		"doctor":       dashboard.AreaProvision,
		"health":       dashboard.AreaProvision,
		"keys":         dashboard.AreaProvision,
		"mux":          dashboard.AreaProvision,
		"preferences":  dashboard.AreaProvision,
		"5":            dashboard.AreaUsage,
		"usage":        dashboard.AreaUsage,
		"spend":        dashboard.AreaUsage,
	} {
		got, err := resolveDashboardAreaFlags(in, "", "", "")
		if err != nil || got != want {
			t.Fatalf("resolveDashboardAreaFlags(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}
	_ = os.DevNull
}
