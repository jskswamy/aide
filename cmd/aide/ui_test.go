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
		"show":   false,
		"edit":   false,
		"schema": false,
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
	if !captured.UseAltScreen || captured.Embedded || captured.InitialRoute != dashboard.RouteSystemUsage || captured.OpenSetupModal || captured.ProfileHint != "work" {
		t.Fatalf("unexpected dashboard config for aide config --tab usage: %+v", captured)
	}

	// 2. aide config <section> (positional), --section, and --area
	for _, tc := range []struct {
		name      string
		args      []string
		wantRoute dashboard.Route
		wantSetup bool
	}{
		{"bare", []string{"config"}, "", false},
		{"positional", []string{"config", "capabilities"}, dashboard.RouteProfileTools, false},
		{"section flag secrets", []string{"config", "--section", "secrets"}, dashboard.RouteProfileProviders, false},
		{"section flag onboarding", []string{"config", "--section", "init"}, dashboard.RouteProfileOverview, true},
		{"area flag doctor", []string{"config", "--area", "doctor"}, dashboard.RouteSystemHealth, false},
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
		if !captured.UseAltScreen || captured.Embedded || captured.InitialRoute != tc.wantRoute || captured.OpenSetupModal != tc.wantSetup {
			t.Fatalf("%s: unexpected dashboard config: %+v (want InitialRoute=%q, OpenSetupModal=%v)", tc.name, captured, tc.wantRoute, tc.wantSetup)
		}
	}

	// 3a. aide init --ui (without --force keeps ForceOverwrite false)
	captured = dashboard.Config{}
	cmdInitNoForce := buildRootCmd(nil)
	cmdInitNoForce.SetIn(tty)
	cmdInitNoForce.SetOut(tty)
	cmdInitNoForce.SetErr(tty)
	cmdInitNoForce.SetArgs([]string{"init", "--ui"})
	if err := cmdInitNoForce.Execute(); err != nil {
		t.Fatalf("aide init --ui on PTY: %v", err)
	}
	if !captured.UseAltScreen || captured.Embedded || !captured.OpenSetupModal || captured.ForceOverwrite {
		t.Fatalf("aide init --ui must open setup WITHOUT ForceOverwrite: %+v", captured)
	}

	// 3b. aide init --ui --force
	captured = dashboard.Config{}
	cmdInit := buildRootCmd(nil)
	cmdInit.SetIn(tty)
	cmdInit.SetOut(tty)
	cmdInit.SetErr(tty)
	cmdInit.SetArgs([]string{"init", "--ui", "--force"})
	if err := cmdInit.Execute(); err != nil {
		t.Fatalf("aide init --ui --force on PTY: %v", err)
	}
	if !captured.UseAltScreen || captured.Embedded || captured.InitialRoute != dashboard.RouteProfileOverview || !captured.OpenSetupModal || !captured.ForceOverwrite {
		t.Fatalf("unexpected dashboard config for aide init --ui --force: %+v", captured)
	}

	// 4. aide config setup and aide config --section setup open setup modal WITHOUT ForceOverwrite
	for _, args := range [][]string{{"config", "setup"}, {"config", "--section", "setup"}} {
		captured = dashboard.Config{}
		cmdSetup := buildRootCmd(nil)
		cmdSetup.SetIn(tty)
		cmdSetup.SetOut(tty)
		cmdSetup.SetErr(tty)
		cmdSetup.SetArgs(args)
		if err := cmdSetup.Execute(); err != nil {
			t.Fatalf("aide %v on PTY: %v", args, err)
		}
		if !captured.UseAltScreen || captured.Embedded || captured.InitialRoute != dashboard.RouteProfileOverview || !captured.OpenSetupModal || captured.ForceOverwrite {
			t.Fatalf("unexpected dashboard config for aide %v: %+v", args, captured)
		}
	}
}

func TestResolveDashboardSectionFlagsErrorsAndAliases(t *testing.T) {
	t.Parallel()

	for _, conflict := range [][4]string{
		{"", "", "profiles", "usage"},
		{"profiles", "usage", "", ""},
		{"profiles", "", "usage", ""},
		{"", "profiles", "", "usage"},
	} {
		if _, _, err := resolveDashboardSectionFlags(conflict[0], conflict[1], conflict[2], conflict[3]); err == nil {
			t.Fatalf("expected conflict error for %v", conflict)
		}
	}
	if got, setup, err := resolveDashboardSectionFlags("profiles", "", "PROFILES", ""); err != nil || got != dashboard.RouteProfileGeneral || setup {
		t.Fatalf("matching case-insensitive flags returned (%q, %v, %v), want (%q, false, nil)", got, setup, err, dashboard.RouteProfileGeneral)
	}
	if _, _, err := resolveDashboardSectionFlags("bogus", "", "", ""); err == nil {
		t.Fatal("expected error for unknown section")
	}

	type wantAlias struct {
		route dashboard.Route
		setup bool
	}
	for in, want := range map[string]wantAlias{
		"":                 {route: "", setup: false},
		"auto":             {route: dashboard.RouteProfileOverview, setup: false},
		"home":             {route: dashboard.RouteProfileOverview, setup: false},
		"overview":         {route: dashboard.RouteProfileOverview, setup: false},
		"profile/overview": {route: dashboard.RouteProfileOverview, setup: false},
		"1":                {route: dashboard.RouteProfileOverview, setup: true},
		"onboard":          {route: dashboard.RouteProfileOverview, setup: true},
		"onboarding":       {route: dashboard.RouteProfileOverview, setup: true},
		"init":             {route: dashboard.RouteProfileOverview, setup: true},
		"setup":            {route: dashboard.RouteProfileOverview, setup: true},
		"2":                {route: dashboard.RouteProfileGeneral, setup: false},
		"profile":          {route: dashboard.RouteProfileGeneral, setup: false},
		"profiles":         {route: dashboard.RouteProfileGeneral, setup: false},
		"agents":           {route: dashboard.RouteProfileGeneral, setup: false},
		"general":          {route: dashboard.RouteProfileGeneral, setup: false},
		"profile/general":  {route: dashboard.RouteProfileGeneral, setup: false},
		"gateways":         {route: dashboard.RouteProfileProviders, setup: false},
		"gateway":          {route: dashboard.RouteProfileProviders, setup: false},
		"secrets":          {route: dashboard.RouteProfileProviders, setup: false},
		"vault":            {route: dashboard.RouteProfileProviders, setup: false},
		"providers":        {route: dashboard.RouteProfileProviders, setup: false},
		"3":                {route: dashboard.RouteProfileTools, setup: false},
		"cap":              {route: dashboard.RouteProfileTools, setup: false},
		"caps":             {route: dashboard.RouteProfileTools, setup: false},
		"capabilities":     {route: dashboard.RouteProfileTools, setup: false},
		"tools":            {route: dashboard.RouteProfileTools, setup: false},
		"sandbox":          {route: dashboard.RouteProfileAccess, setup: false},
		"access":           {route: dashboard.RouteProfileAccess, setup: false},
		"isolation":        {route: dashboard.RouteProfileAccess, setup: false},
		"blocked":          {route: dashboard.RouteSharedBlocked, setup: false},
		"shared/blocked":   {route: dashboard.RouteSharedBlocked, setup: false},
		"presets":          {route: dashboard.RouteSharedPresets, setup: false},
		"sandboxes":        {route: dashboard.RouteSharedPresets, setup: false},
		"4":                {route: dashboard.RouteSystemHealth, setup: false},
		"provision":        {route: dashboard.RouteSystemHealth, setup: false},
		"provisioning":     {route: dashboard.RouteSystemHealth, setup: false},
		"sync":             {route: dashboard.RouteSystemHealth, setup: false},
		"doctor":           {route: dashboard.RouteSystemHealth, setup: false},
		"health":           {route: dashboard.RouteSystemHealth, setup: false},
		"keys":             {route: dashboard.RouteSystemHealth, setup: false},
		"mux":              {route: dashboard.RouteSystemHealth, setup: false},
		"preferences":      {route: dashboard.RouteSystemHealth, setup: false},
		"5":                {route: dashboard.RouteSystemUsage, setup: false},
		"usage":            {route: dashboard.RouteSystemUsage, setup: false},
		"spend":            {route: dashboard.RouteSystemUsage, setup: false},
	} {
		got, setup, err := resolveDashboardSectionFlags(in, "", "", "")
		if err != nil || got != want.route || setup != want.setup {
			t.Fatalf("resolveDashboardSectionFlags(%q) = (%q, %v, %v), want (%q, %v, nil)", in, got, setup, err, want.route, want.setup)
		}
	}
	_ = os.DevNull
}
