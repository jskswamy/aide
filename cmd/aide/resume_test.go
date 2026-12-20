package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/jskswamy/aide/internal/tui/launchhud"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"
	"github.com/spf13/cobra"
)

func setupResumeTestEnv(t *testing.T, showInfoYAML string) (home, cfgDir, repoDir string) {
	t.Helper()
	home = t.TempDir()
	xdg := filepath.Join(home, ".config")
	cfgDir = filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\n"
	if showInfoYAML != "" {
		cfgYAML += "preferences:\n  show_info: " + showInfoYAML + "\n"
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir = filepath.Join(home, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	return home, cfgDir, repoDir
}

func TestBareAide_ShowInfoMatrix(t *testing.T) {
	origFactory := rootLauncherFactory
	origPicker := runLaunchpadPicker
	origSettings := runLaunchpadSettings
	t.Cleanup(func() {
		rootLauncherFactory = origFactory
		runLaunchpadPicker = origPicker
		runLaunchpadSettings = origSettings
	})

	t.Run("always opens Launchpad on Row 0 and skips duplicate HUD", func(t *testing.T) {
		setupResumeTestEnv(t, "always")
		rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
			l := newInteractiveLauncher(forceNonTTY)
			l.Interactive = true
			return l
		}
		var gotOpts launchpadOptions
		pickerCalls := 0
		runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
			pickerCalls++
			gotOpts = opts
			return convsearch.LaunchAction{Kind: convsearch.LaunchNew, TargetHarness: "pi"}, true, nil
		}
		var gotAgent string
		var gotHUDOutcome launchhud.Outcome
		var hudCalled bool
		runLaunch := func(l *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
			gotAgent = agentOverride
			if l.LaunchHUDRunner != nil {
				hudCalled = true
				res, err := l.LaunchHUDRunner(context.Background(), launchhud.Request{InitialBuffered: []byte("hi")})
				if err != nil {
					return err
				}
				gotHUDOutcome = res.Outcome
				if string(res.TypeAhead) != "hi" {
					t.Errorf("expected type-ahead preserved, got %q", res.TypeAhead)
				}
			}
			return nil
		}
		cmd := buildRootCmd(runLaunch)
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("bare aide failed: %v", err)
		}
		if pickerCalls != 1 {
			t.Fatalf("pickerCalls = %d, want 1", pickerCalls)
		}
		if !gotOpts.ShowNewRow || gotOpts.InitialCursor != 0 {
			t.Fatalf("unexpected bare Launchpad opts: ShowNewRow=%v InitialCursor=%d",
				gotOpts.ShowNewRow, gotOpts.InitialCursor)
		}
		if gotAgent != "pi" {
			t.Fatalf("agent = %q, want pi", gotAgent)
		}
		if !hudCalled || gotHUDOutcome != launchhud.OutcomeLaunch {
			t.Fatalf("expected LaunchHUDRunner to be wired to skip HUD, called=%v outcome=%v", hudCalled, gotHUDOutcome)
		}
	})

	t.Run("always supports Shift+O LaunchSettings and returns to Launchpad", func(t *testing.T) {
		setupResumeTestEnv(t, "always")
		rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
			l := newInteractiveLauncher(forceNonTTY)
			l.Interactive = true
			return l
		}
		pickerCalls := 0
		settingsCalls := 0
		runLaunchpadPicker = func(_ *cobra.Command, _ launchpadOptions) (convsearch.LaunchAction, bool, error) {
			pickerCalls++
			if pickerCalls == 1 {
				return convsearch.LaunchAction{Kind: convsearch.LaunchSettings}, true, nil
			}
			return convsearch.LaunchAction{}, false, nil
		}
		runLaunchpadSettings = func(_ *cobra.Command, profileName, _ string) error {
			settingsCalls++
			if profileName != "default" {
				t.Errorf("profile = %q, want default", profileName)
			}
			return nil
		}
		cmd := buildRootCmd(func(*launcher.Launcher, string, string, []string, bool, bool, []string, []string) error {
			t.Fatal("runLaunch must not run when user cancels Launchpad")
			return nil
		})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("bare aide failed: %v", err)
		}
		if settingsCalls != 1 || pickerCalls != 2 {
			t.Fatalf("settingsCalls=%d pickerCalls=%d, want 1 and 2", settingsCalls, pickerCalls)
		}
	})

	t.Run("warnings skips Launchpad when clean", func(t *testing.T) {
		setupResumeTestEnv(t, "warnings")
		rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
			l := newInteractiveLauncher(forceNonTTY)
			l.Interactive = true
			return l
		}
		runLaunchpadPicker = func(*cobra.Command, launchpadOptions) (convsearch.LaunchAction, bool, error) {
			t.Fatal("clean show_info: warnings must skip Launchpad")
			return convsearch.LaunchAction{}, false, nil
		}
		launched := false
		cmd := buildRootCmd(func(l *launcher.Launcher, _ string, _ string, _ []string, _, _ bool, _, _ []string) error {
			launched = true
			if l.LaunchHUDRunner == nil {
				t.Error("expected skipLaunchHUDRunner when clean warnings skipped Launchpad")
			}
			return nil
		})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("bare aide failed: %v", err)
		}
		if !launched {
			t.Fatal("expected direct launch")
		}
	})

	t.Run("off launches directly without Launchpad", func(t *testing.T) {
		setupResumeTestEnv(t, "off")
		rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
			l := newInteractiveLauncher(forceNonTTY)
			l.Interactive = true
			return l
		}
		runLaunchpadPicker = func(*cobra.Command, launchpadOptions) (convsearch.LaunchAction, bool, error) {
			t.Fatal("show_info: off must skip Launchpad")
			return convsearch.LaunchAction{}, false, nil
		}
		launched := false
		cmd := buildRootCmd(func(l *launcher.Launcher, _ string, _ string, _ []string, _, _ bool, _, _ []string) error {
			launched = true
			if l.LaunchHUDRunner == nil {
				t.Error("expected skipLaunchHUDRunner for show_info: off")
			}
			return nil
		})
		cmd.SetArgs([]string{})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("bare aide failed: %v", err)
		}
		if !launched {
			t.Fatal("expected direct launch")
		}
	})

	t.Run("explicit --agent bypasses Launchpad", func(t *testing.T) {
		setupResumeTestEnv(t, "always")
		rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
			l := newInteractiveLauncher(forceNonTTY)
			l.Interactive = true
			return l
		}
		runLaunchpadPicker = func(*cobra.Command, launchpadOptions) (convsearch.LaunchAction, bool, error) {
			t.Fatal("explicit --agent must bypass Launchpad")
			return convsearch.LaunchAction{}, false, nil
		}
		var gotAgent string
		cmd := buildRootCmd(func(l *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
			gotAgent = agentOverride
			if l.LaunchHUDRunner != nil {
				t.Error("explicit --agent must preserve default launchhud behavior")
			}
			return nil
		})
		cmd.SetArgs([]string{"--agent", "claude"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("aide --agent claude failed: %v", err)
		}
		if gotAgent != "claude" {
			t.Fatalf("agent = %q, want claude", gotAgent)
		}
	})
}

func TestResumeCmd_PositionalPrecedenceAndHandoff(t *testing.T) {
	home, _, repoDir := setupResumeTestEnv(t, "always")
	// Seed two Claude JSONL transcripts for repoDir so latest / - / exact ID resolve headlessly.
	encoded := strings.ReplaceAll(repoDir, "/", "-")
	projDir := filepath.Join(home, ".claude", "projects", encoded)
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTranscript := func(id, text string, mtime time.Time) {
		path := filepath.Join(projDir, id+".jsonl")
		line := `{"type":"user","cwd":"` + repoDir + `","sessionId":"` + id + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().Truncate(time.Second)
	writeTranscript("sess-older", "older auth fix", now.Add(-10*time.Minute))
	writeTranscript("sess-newest", "newest billing work", now.Add(-1*time.Minute))

	// Also seed a session.Store entry for exact aide session ID lookup.
	store := session.NewStore(filepath.Join(home, ".local", "state", "aide", "sessions"))
	if err := store.Save(session.State{
		Version:          session.CurrentVersion,
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440000",
		Profile:          "default",
		Harness:          "claude",
		HarnessSessionID: "sess-older",
		CWD:              repoDir,
		ProjectRoot:      repoDir,
		UpdatedAt:        now,
	}); err != nil {
		t.Fatal(err)
	}

	origPicker := runLaunchpadPicker
	origLaunch := runSessionHistoryLaunch
	t.Cleanup(func() {
		runLaunchpadPicker = origPicker
		runSessionHistoryLaunch = origLaunch
	})

	runLaunchpadPicker = func(*cobra.Command, launchpadOptions) (convsearch.LaunchAction, bool, error) {
		t.Fatal("headless resume target must not open Launchpad")
		return convsearch.LaunchAction{}, false, nil
	}

	// 1. --last resolves most recent in $PWD.
	var gotL *launcher.Launcher
	var gotAgent string
	runSessionHistoryLaunch = func(l *launcher.Launcher, _ string, agentOverride string) error {
		gotL = l
		gotAgent = agentOverride
		return nil
	}
	for _, args := range [][]string{{"--last"}, {"-l"}, {"latest"}} {
		gotL, gotAgent = nil, ""
		cmd := resumeCmd()
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("aide resume %v failed: %v", args, err)
		}
		if gotL == nil || !gotL.ResumeSet || gotL.Resume != "sess-newest" || gotAgent != "claude" {
			t.Fatalf("aide resume %v: got launcher=%+v agent=%q, want sess-newest/claude", args, gotL, gotAgent)
		}
	}

	// 2. "-" resolves 2nd-most-recent in $PWD.
	gotL, gotAgent = nil, ""
	cmdPrev := resumeCmd()
	cmdPrev.SetArgs([]string{"-"})
	if err := cmdPrev.Execute(); err != nil {
		t.Fatalf("aide resume - failed: %v", err)
	}
	if gotL == nil || !gotL.ResumeSet || gotL.Resume != "sess-older" {
		t.Fatalf("aide resume -: got launcher=%+v, want sess-older", gotL)
	}

	// 3. Exact local ID with --agent pi triggers LaunchHandoff with HandoffSource!
	gotL, gotAgent = nil, ""
	cmdHandoff := resumeCmd()
	cmdHandoff.SetArgs([]string{"sess-newest", "--agent", "pi"})
	if err := cmdHandoff.Execute(); err != nil {
		t.Fatalf("aide resume sess-newest --agent pi failed: %v", err)
	}
	if gotL == nil || gotL.HandoffSource == nil || gotL.HandoffSource.Harness != "claude" || gotL.HandoffSource.SessionID != "sess-newest" || gotAgent != "pi" {
		t.Fatalf("expected cross-harness handoff claude:sess-newest -> pi, got launcher=%+v agent=%q", gotL, gotAgent)
	}

	// 4. Exact session.Store ID resolves headlessly.
	gotL, gotAgent = nil, ""
	cmdStore := resumeCmd()
	cmdStore.SetArgs([]string{"550e8400-e29b-41d4-a716-446655440000"})
	if err := cmdStore.Execute(); err != nil {
		t.Fatalf("aide resume <store-id> failed: %v", err)
	}
	if gotL == nil || !gotL.ResumeSet || gotL.Resume != "sess-older" {
		t.Fatalf("expected store ID lookup to resolve sess-older, got launcher=%+v", gotL)
	}

	// 5. Free-text query opens Launchpad with ShowNewRow=false, InitialQuery="auth fix", DefaultHarness="codex".
	var gotOpts launchpadOptions
	runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
		gotOpts = opts
		return convsearch.LaunchAction{}, false, nil
	}
	cmdQuery := resumeCmd()
	cmdQuery.SetArgs([]string{"--agent", "codex", "auth", "fix"})
	if err := cmdQuery.Execute(); err != nil {
		t.Fatalf("aide resume query failed: %v", err)
	}
	if gotOpts.ShowNewRow || gotOpts.InitialCursor != 0 || gotOpts.InitialQuery != "auth fix" || gotOpts.DefaultHarness != "codex" || !gotOpts.PinTargetHarness {
		t.Fatalf("unexpected query Launchpad opts: ShowNewRow=%v InitialCursor=%d InitialQuery=%q DefaultHarness=%q PinTargetHarness=%v",
			gotOpts.ShowNewRow, gotOpts.InitialCursor, gotOpts.InitialQuery, gotOpts.DefaultHarness, gotOpts.PinTargetHarness)
	}

	// 6. Without --agent, PinTargetHarness stays false so interactive cards resume natively in their own harness.
	gotOpts = launchpadOptions{}
	cmdUnpinned := resumeCmd()
	cmdUnpinned.SetArgs([]string{"auth", "fix"})
	if err := cmdUnpinned.Execute(); err != nil {
		t.Fatalf("aide resume unpinned query failed: %v", err)
	}
	if gotOpts.PinTargetHarness {
		t.Fatal("expected PinTargetHarness=false when --agent flag was not passed")
	}
}

func TestHelpGroupsStartHereAndHidesSessionHistory(t *testing.T) {
	root := buildRootCmd(nil)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatalf("aide --help failed: %v", err)
	}
	help := out.String()
	if !strings.Contains(help, "Start Here:") {
		t.Fatalf("aide --help missing 'Start Here:' group:\n%s", help)
	}
	startIdx := strings.Index(help, "Start Here:")
	availIdx := strings.Index(help, "Additional Commands:")
	if availIdx >= 0 && startIdx > availIdx {
		t.Fatalf("expected 'Start Here:' before 'Additional Commands:':\n%s", help)
	}
	section := help[startIdx:]
	if availIdx > startIdx {
		section = help[startIdx:availIdx]
	}
	for _, want := range []string{"resume", "config", "doctor"} {
		if !strings.Contains(section, want) {
			t.Errorf("Start Here group missing %q:\n%s", want, section)
		}
	}

	hist := sessionHistoryCmd()
	if !hist.Hidden || hist.Deprecated == "" {
		t.Fatalf("expected sessionHistoryCmd Hidden=true and Deprecated non-empty, got Hidden=%v Deprecated=%q", hist.Hidden, hist.Deprecated)
	}
}

func assertNoUnscannedZoneMarkers(t *testing.T, content string) {
	t.Helper()
	for i := 0; i < len(content)-2; i++ {
		if content[i] == '\x1b' && content[i+1] == '[' {
			j := i + 2
			for j < len(content) && content[j] >= '0' && content[j] <= '9' {
				j++
			}
			if j > i+2 && j < len(content) && content[j] == 'z' {
				t.Fatalf("View().Content contains unscanned bubblezone marker: %q", content[i:j+1])
			}
		}
	}
}

func TestStandaloneConvSearchModel_Layouts(t *testing.T) {
	zone.NewGlobal()
	makeModel := func(layout string) standaloneConvSearchModel {
		theme := tui.NewTheme(tui.ThemeOptions{})
		inner := convsearch.New(convsearch.Config{
			Theme:              theme,
			ProfileName:        "default",
			CurrentCWD:         t.TempDir(),
			Standalone:         true,
			ShowNewRow:         true,
			AvailableHarnesses: []string{"claude", "codex"},
			DefaultHarness:     "claude",
		})
		return standaloneConvSearchModel{inner: inner, layout: layout, theme: theme}
	}

	resize := func(m standaloneConvSearchModel, w, h int) standaloneConvSearchModel {
		t.Helper()
		updated, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
		sm, ok := updated.(standaloneConvSearchModel)
		if !ok {
			t.Fatalf("Update returned %T, want standaloneConvSearchModel", updated)
		}
		return sm
	}

	t.Run("centered default", func(t *testing.T) {
		m := resize(makeModel(""), 140, 40)
		v := m.View()
		if !v.AltScreen {
			t.Fatalf("centered AltScreen = false, want true")
		}
		if v.MouseMode != tea.MouseModeCellMotion {
			t.Fatalf("centered MouseMode = %v, want %v", v.MouseMode, tea.MouseModeCellMotion)
		}
		assertNoUnscannedZoneMarkers(t, v.Content)
		if !strings.Contains(v.Content, "╭") || !strings.Contains(v.Content, "╯") {
			t.Fatalf("centered view missing rounded border:\n%s", v.Content)
		}
		lines := strings.Split(v.Content, "\n")
		if len(lines) != 40 {
			t.Fatalf("centered view lines = %d, want 40", len(lines))
		}
		if strings.TrimSpace(lines[0]) != "" {
			t.Fatalf("expected top centering margin on line 0, got %q", lines[0])
		}
		if gotW := lipgloss.Width(lines[len(lines)/2]); gotW != 140 {
			t.Fatalf("centered line width = %d, want 140", gotW)
		}
		// Inner box is min(max(termW-6, 40), 132) x min(max(termH-4, 14), 30) => 132x30 at 140x40
		// (+ 4 horiz / 2 vert for border+padding => 136x32).
		foundTopBorder := false
		borderLines := 0
		for _, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				borderLines++
			}
			if strings.Contains(line, "╭") && !foundTopBorder {
				foundTopBorder = true
				if got := lipgloss.Width(trimmed); got != 136 {
					t.Fatalf("centered card outer width = %d, want 136 (132 inner + 4 border/pad)", got)
				}
			}
		}
		if !foundTopBorder {
			t.Fatal("centered view did not contain top border line")
		}
		if borderLines != 32 {
			t.Fatalf("centered card outer height = %d, want 32 (30 inner + 2 border)", borderLines)
		}
	})

	t.Run("inline", func(t *testing.T) {
		m := resize(makeModel(config.LaunchpadLayoutInline), 140, 40)
		v := m.View()
		if v.AltScreen {
			t.Fatalf("inline AltScreen = true, want false")
		}
		if v.MouseMode != tea.MouseModeCellMotion {
			t.Fatalf("inline MouseMode = %v, want %v", v.MouseMode, tea.MouseModeCellMotion)
		}
		assertNoUnscannedZoneMarkers(t, v.Content)
		if !strings.Contains(v.Content, "╭") || !strings.Contains(v.Content, "╯") {
			t.Fatalf("inline view missing rounded border:\n%s", v.Content)
		}
		lines := strings.Split(v.Content, "\n")
		// 22 inner rows + 2 border rows = 24 rows (not padded to 40).
		if len(lines) != 24 {
			t.Fatalf("inline view lines = %d, want 24", len(lines))
		}
		// Inner width is min(max(140-4, 40), 132) = 132 (+ 4 border/pad = 136).
		if got := lipgloss.Width(lines[0]); got != 136 {
			t.Fatalf("inline card outer width = %d, want 136", got)
		}
	})

	t.Run("fullscreen", func(t *testing.T) {
		m := resize(makeModel(config.LaunchpadLayoutFullscreen), 140, 40)
		v := m.View()
		if !v.AltScreen {
			t.Fatalf("fullscreen AltScreen = false, want true")
		}
		if v.MouseMode != tea.MouseModeCellMotion {
			t.Fatalf("fullscreen MouseMode = %v, want %v", v.MouseMode, tea.MouseModeCellMotion)
		}
		assertNoUnscannedZoneMarkers(t, v.Content)
		lines := strings.Split(v.Content, "\n")
		if len(lines) != 40 {
			t.Fatalf("fullscreen view lines = %d, want 40", len(lines))
		}
		if strings.HasPrefix(lines[0], "╭") {
			t.Fatalf("fullscreen view should not wrap in an outer rounded border:\n%s", lines[0])
		}
	})

	t.Run("tiny terminal clamps without overflow", func(t *testing.T) {
		w, h := launchpadInnerSize(config.LaunchpadLayoutCentered, 30, 10)
		if w != 26 || h != 8 {
			t.Fatalf("centered tiny size = %dx%d, want 26x8", w, h)
		}
		w, h = launchpadInnerSize(config.LaunchpadLayoutInline, 30, 10)
		if w != 26 || h != 8 {
			t.Fatalf("inline tiny size = %dx%d, want 26x8", w, h)
		}
		w, h = launchpadInnerSize(config.LaunchpadLayoutFullscreen, 30, 10)
		if w != 30 || h != 10 {
			t.Fatalf("fullscreen tiny size = %dx%d, want 30x10", w, h)
		}
	})
}

func TestBareAide_ReloadsLaunchpadLayoutAfterSettings(t *testing.T) {
	_, cfgDir, _ := setupResumeTestEnv(t, "always")
	origFactory := rootLauncherFactory
	origPicker := runLaunchpadPicker
	origSettings := runLaunchpadSettings
	t.Cleanup(func() {
		rootLauncherFactory = origFactory
		runLaunchpadPicker = origPicker
		runLaunchpadSettings = origSettings
	})
	rootLauncherFactory = func(forceNonTTY bool) *launcher.Launcher {
		l := newInteractiveLauncher(forceNonTTY)
		l.Interactive = true
		return l
	}

	var gotLayouts []string
	runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
		gotLayouts = append(gotLayouts, opts.Layout)
		if len(gotLayouts) == 1 {
			return convsearch.LaunchAction{Kind: convsearch.LaunchSettings}, true, nil
		}
		return convsearch.LaunchAction{}, false, nil
	}
	runLaunchpadSettings = func(_ *cobra.Command, _, _ string) error {
		updated := "default_profile: default\npreferences:\n  show_info: always\n  launchpad_layout: inline\n"
		return os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(updated), 0o600)
	}

	cmd := buildRootCmd(func(*launcher.Launcher, string, string, []string, bool, bool, []string, []string) error {
		t.Fatal("runLaunch must not run on cancel")
		return nil
	})
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("bare aide failed: %v", err)
	}
	if len(gotLayouts) != 2 || gotLayouts[0] != config.LaunchpadLayoutCentered || gotLayouts[1] != config.LaunchpadLayoutInline {
		t.Fatalf("layouts = %v, want [%q %q]", gotLayouts, config.LaunchpadLayoutCentered, config.LaunchpadLayoutInline)
	}
}

func TestMaybeRunBareLaunchpad_RespectsIgnoreProjectConfig(t *testing.T) {
	_, cfgDir, repoDir := setupResumeTestEnv(t, "off")
	// Add a project .aide.yaml that tries to override profile and show_info: always.
	projYAML := "profile: work\npreferences:\n  show_info: always\n"
	if err := os.WriteFile(filepath.Join(repoDir, ".aide.yaml"), []byte(projYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: codex\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origPicker := runLaunchpadPicker
	t.Cleanup(func() { runLaunchpadPicker = origPicker })
	runLaunchpadPicker = func(*cobra.Command, launchpadOptions) (convsearch.LaunchAction, bool, error) {
		t.Fatal("expected --ignore-project-config to drop .aide.yaml show_info: always override")
		return convsearch.LaunchAction{}, false, nil
	}

	l := newInteractiveLauncher(false)
	l.Interactive = true
	l.ConfigDir = cfgDir
	l.IgnoreProjectConfig = true

	launched := false
	handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
		func(*launcher.Launcher, string, string, []string, bool, bool, []string, []string) error {
			launched = true
			return nil
		},
	)
	if err != nil {
		t.Fatalf("maybeRunBareLaunchpad failed: %v", err)
	}
	if !handled || !launched {
		t.Fatalf("expected handled=true launched=true, got handled=%v launched=%v", handled, launched)
	}
}

func TestStandaloneConvSearchModel_JumpDoneMsgExitsCleanly(t *testing.T) {
	inner := convsearch.New(convsearch.Config{
		Theme:      tui.DefaultTheme(),
		Standalone: true,
		Width:      80,
		Height:     24,
	})
	sm := standaloneConvSearchModel{inner: inner, layout: config.LaunchpadLayoutCentered, theme: tui.DefaultTheme()}
	updated, cmd := sm.Update(convsearch.JumpDoneMsg{})
	if cmd == nil {
		t.Fatal("expected tea.Quit cmd on JumpDoneMsg")
	}
	got, ok := updated.(standaloneConvSearchModel)
	if !ok {
		t.Fatalf("unexpected model type %T", updated)
	}
	if !got.jumped || got.selected != nil {
		t.Fatalf("expected jumped=true selected=nil, got jumped=%v selected=%v", got.jumped, got.selected)
	}
}

func TestResumeAndBareLaunchpad_HoistedSecretCacheAndUnconditionalReset(t *testing.T) {
	_, cfgDir, repoDir := setupResumeTestEnv(t, "always")

	origPicker := runLaunchpadPicker
	origSettings := runLaunchpadSettings
	t.Cleanup(func() {
		runLaunchpadPicker = origPicker
		runLaunchpadSettings = origSettings
	})

	var seenCaches []*launcher.SecretCache
	call := 0
	runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
		call++
		if opts.SecretCache == nil {
			t.Fatal("expected hoisted SecretCache in launchpadOptions")
		}
		if opts.Launcher == nil || opts.Launcher.SecretCache != opts.SecretCache {
			t.Fatal("expected Launcher.SecretCache to share hoisted SecretCache")
		}
		seenCaches = append(seenCaches, opts.SecretCache)
		if call == 1 {
			return convsearch.LaunchAction{Kind: convsearch.LaunchSettings}, true, nil
		}
		return convsearch.LaunchAction{}, false, nil
	}
	runLaunchpadSettings = func(*cobra.Command, string, string) error {
		return nil
	}

	l := newInteractiveLauncher(false)
	l.Interactive = true
	l.ConfigDir = cfgDir

	handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
		func(*launcher.Launcher, string, string, []string, bool, bool, []string, []string) error {
			t.Fatal("runLaunch must not run when picker cancels")
			return nil
		},
	)
	if err != nil || !handled {
		t.Fatalf("maybeRunBareLaunchpad = (%v, %v), want (true, nil)", handled, err)
	}
	if len(seenCaches) != 2 || seenCaches[0] != seenCaches[1] {
		t.Fatalf("expected same hoisted SecretCache reused across Shift+O loop, got %v", seenCaches)
	}
}

func TestBareLaunchpad_HonorsTrustedProjectAgentAndReload(t *testing.T) {
	home, cfgDir, repoDir := setupResumeTestEnv(t, "always")
	projFile := filepath.Join(repoDir, ".aide.yaml")
	projContents := []byte("agent: codex\n")
	if err := os.WriteFile(projFile, projContents, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	canonProjFile, err := trust.CanonicalPath(projFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := trust.DefaultStore().Trust(canonProjFile, projContents); err != nil {
		t.Fatal(err)
	}

	origPicker := runLaunchpadPicker
	origSettings := runLaunchpadSettings
	t.Cleanup(func() {
		runLaunchpadPicker = origPicker
		runLaunchpadSettings = origSettings
	})

	var seenDefaults []string
	call := 0
	runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
		call++
		seenDefaults = append(seenDefaults, opts.DefaultHarness)
		if call == 1 {
			return convsearch.LaunchAction{Kind: convsearch.LaunchSettings}, true, nil
		}
		return convsearch.LaunchAction{Kind: convsearch.LaunchNew, TargetHarness: opts.DefaultHarness}, true, nil
	}
	runLaunchpadSettings = func(*cobra.Command, string, string) error {
		return nil
	}

	l := newInteractiveLauncher(false)
	l.Interactive = true
	l.ConfigDir = cfgDir

	var launchedAgent string
	handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
		func(_ *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
			launchedAgent = agentOverride
			return nil
		},
	)
	if err != nil || !handled {
		t.Fatalf("maybeRunBareLaunchpad = (%v, %v), want (true, nil)", handled, err)
	}
	if len(seenDefaults) != 2 || seenDefaults[0] != "codex" || seenDefaults[1] != "codex" {
		t.Fatalf("seenDefaults = %v, want [codex codex]", seenDefaults)
	}
	if launchedAgent != "codex" {
		t.Fatalf("launchedAgent = %q, want codex", launchedAgent)
	}
}

func TestBareLaunchpad_PreservesConfiguredCustomAgentBinary(t *testing.T) {
	_, cfgDir, repoDir := setupResumeTestEnv(t, "always")
	cfgYAML := "default_profile: default\npreferences:\n  show_info: always\nagents:\n  my-claude:\n    harness: claude\n    binary: /opt/company/bin/claude\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: my-claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	origPicker := runLaunchpadPicker
	t.Cleanup(func() { runLaunchpadPicker = origPicker })

	t.Run("keeps configured agent name on LaunchNew with default harness", func(t *testing.T) {
		var gotDefault string
		runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
			gotDefault = opts.DefaultHarness
			return convsearch.LaunchAction{Kind: convsearch.LaunchNew, TargetHarness: opts.DefaultHarness}, true, nil
		}

		l := newInteractiveLauncher(false)
		l.Interactive = true
		l.ConfigDir = cfgDir

		var launchedAgent string
		handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
			func(_ *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
				launchedAgent = agentOverride
				return nil
			},
		)
		if err != nil || !handled {
			t.Fatalf("maybeRunBareLaunchpad = (%v, %v), want (true, nil)", handled, err)
		}
		if gotDefault != "claude" {
			t.Fatalf("DefaultHarness = %q, want claude", gotDefault)
		}
		if launchedAgent != "my-claude" {
			t.Fatalf("launchedAgent = %q, want my-claude", launchedAgent)
		}
	})

	t.Run("overrides when user switches to a different harness", func(t *testing.T) {
		runLaunchpadPicker = func(_ *cobra.Command, _ launchpadOptions) (convsearch.LaunchAction, bool, error) {
			return convsearch.LaunchAction{Kind: convsearch.LaunchNew, TargetHarness: "codex"}, true, nil
		}

		l := newInteractiveLauncher(false)
		l.Interactive = true
		l.ConfigDir = cfgDir

		var launchedAgent string
		handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
			func(_ *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
				launchedAgent = agentOverride
				return nil
			},
		)
		if err != nil || !handled {
			t.Fatalf("maybeRunBareLaunchpad = (%v, %v), want (true, nil)", handled, err)
		}
		if launchedAgent != "codex" {
			t.Fatalf("launchedAgent = %q, want codex", launchedAgent)
		}
	})

	t.Run("preserves custom agent on LaunchResume and LaunchHandoff", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			action convsearch.LaunchAction
		}{
			{
				name: "resume",
				action: convsearch.LaunchAction{
					Kind:          convsearch.LaunchResume,
					TargetHarness: "claude",
					SourceHarness: "claude",
					SessionID:     "sess-123",
					Workspace:     repoDir,
					SameDir:       true,
				},
			},
			{
				name: "handoff",
				action: convsearch.LaunchAction{
					Kind:          convsearch.LaunchHandoff,
					TargetHarness: "claude",
					SourceHarness: "codex",
					SessionID:     "sess-456",
					Workspace:     repoDir,
					SameDir:       true,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				runLaunchpadPicker = func(_ *cobra.Command, _ launchpadOptions) (convsearch.LaunchAction, bool, error) {
					return tc.action, true, nil
				}
				l := newInteractiveLauncher(false)
				l.Interactive = true
				l.ConfigDir = cfgDir

				var launchedAgent string
				handled, err := maybeRunBareLaunchpad(&cobra.Command{}, l, repoDir, "", nil, false, false, nil, nil,
					func(_ *launcher.Launcher, _ string, agentOverride string, _ []string, _, _ bool, _, _ []string) error {
						launchedAgent = agentOverride
						return nil
					},
				)
				if err != nil || !handled {
					t.Fatalf("maybeRunBareLaunchpad = (%v, %v), want (true, nil)", handled, err)
				}
				if launchedAgent != "my-claude" {
					t.Fatalf("launchedAgent = %q, want my-claude", launchedAgent)
				}
			})
		}
	})
}

func TestResolveDirectResumeAction_BeyondDefaultCap(t *testing.T) {
	home, _, repoDir := setupResumeTestEnv(t, "always")
	otherDir := filepath.Join(home, "other-repo")
	if err := os.MkdirAll(otherDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeTranscript := func(ws, id, text string, mtime time.Time) {
		t.Helper()
		encoded := strings.ReplaceAll(ws, "/", "-")
		projDir := filepath.Join(home, ".claude", "projects", encoded)
		if err := os.MkdirAll(projDir, 0o755); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(projDir, id+".jsonl")
		line := `{"type":"user","cwd":"` + ws + `","sessionId":"` + id + `","message":{"role":"user","content":"` + text + `"}}` + "\n"
		if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().Truncate(time.Second)
	// Seed an older session in repoDir beyond the default 400-session cap.
	writeTranscript(repoDir, "sess-old-local", "old local conversation", now.Add(-10*time.Hour))
	// Seed 405 newer sessions in otherDir.
	for i := range 405 {
		writeTranscript(otherDir, fmt.Sprintf("sess-other-%03d", i), "other repo work", now.Add(-time.Duration(i)*time.Second))
	}

	cfgDir := filepath.Join(home, ".config", "aide")
	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	profileCtx := cfg.Contexts["default"]

	t.Run("latest finds current-folder session past 400 newer foreign sessions", func(t *testing.T) {
		action, matched, err := resolveDirectResumeAction(context.Background(), cfg, cfgDir, home, repoDir, "default", profileCtx, "latest", "")
		if err != nil {
			t.Fatalf("resolveDirectResumeAction(latest) failed: %v", err)
		}
		if !matched {
			t.Fatal("expected latest to match")
		}
		if action.SessionID != "sess-old-local" {
			t.Fatalf("SessionID = %q, want sess-old-local", action.SessionID)
		}
		if !action.SameDir {
			t.Fatal("expected SameDir=true for current-folder session")
		}
	})

	t.Run("exact session ID finds older session past 400 newest sessions", func(t *testing.T) {
		action, matched, err := resolveDirectResumeAction(context.Background(), cfg, cfgDir, home, otherDir, "default", profileCtx, "sess-old-local", "")
		if err != nil {
			t.Fatalf("resolveDirectResumeAction(sess-old-local) failed: %v", err)
		}
		if !matched {
			t.Fatal("expected exact session ID to match beyond default 400 cap")
		}
		if action.SessionID != "sess-old-local" {
			t.Fatalf("SessionID = %q, want sess-old-local", action.SessionID)
		}
	})
}
