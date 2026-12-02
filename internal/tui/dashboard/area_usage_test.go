package dashboard_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/usage"
)

func sampleUsageResult(scope usage.Scope) usage.CacheResult {
	now := time.Now().UTC()
	return usage.CacheResult{
		State: usage.CacheFresh,
		Snapshot: &usage.CachedSnapshot{
			SchemaVersion: usage.CacheSchemaVersion,
			Scope:         scope,
			UpdatedAt:     now,
			LastAttemptAt: now,
			Report: usage.Report{
				Scope:           scope,
				ByAgentIncluded: true,
				TotalCostUSD:    12.34,
				InputTokens:     3000,
				OutputTokens:    1000,
				TotalTokens:     4000,
				Days: []usage.PeriodEntry{{
					Period:       "2026-11-28",
					Models:       []string{"claude-sonnet-4"},
					InputTokens:  3000,
					OutputTokens: 1000,
					TotalTokens:  4000,
					TotalCostUSD: 12.34,
				}},
				Agents: []usage.AgentEntry{{
					Agent:        "claude",
					Days:         1,
					Models:       []string{"claude-sonnet-4"},
					TotalTokens:  4000,
					TotalCostUSD: 12.34,
				}},
				Sessions: []usage.Session{{
					SessionID:    "sess-1",
					Agent:        "claude",
					LastActivity: "2026-11-28",
					Models:       []string{"claude-sonnet-4"},
					TotalTokens:  4000,
					TotalCostUSD: 12.34,
				}},
				Models: []usage.ModelEntry{{
					Model:        "claude-sonnet-4",
					Days:         1,
					InputTokens:  3000,
					OutputTokens: 1000,
					TotalTokens:  4000,
					TotalCostUSD: 12.34,
				}},
			},
		},
	}
}

func TestUsageModelScopesViewsFilterAndSetup(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	stateDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var scopes []usage.Scope
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		scopes = append(scopes, scope)
		return sampleUsageResult(scope)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		StateDir:    stateDir,
		CWD:         cfgDir,
		HomeDir:     cfgDir,
		Cols:        110,
		Rows:        34,
		InitialArea: dashboard.AreaUsage,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "$12.34") || !strings.Contains(view, "Overview") {
		t.Fatalf("expected overview usage view, got:\n%s", view)
	}

	// Cycle view mode with 'l': Overview -> Trends -> Breakdown -> Sessions.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "Trends: Daily") || !strings.Contains(view, "2026-11-28") {
		t.Fatalf("expected trends view, got:\n%s", view)
	}
	// 'm' in Trends switches granularity to Monthly without hijacking top-level views.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "Trends: Monthly") {
		t.Fatalf("expected monthly trends view after 'm', got:\n%s", view)
	}

	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "Breakdown: By Agent") {
		t.Fatalf("expected breakdown view, got:\n%s", view)
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "Breakdown: By Model") || !strings.Contains(view, "claude-sonnet-4") {
		t.Fatalf("expected breakdown by model view, got:\n%s", view)
	}

	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'l'}})
	if view := stripDashboardANSI(cur.View()); !strings.Contains(view, "sess-1") {
		t.Fatalf("expected sessions view, got:\n%s", view)
	}

	// Filter input ('/') captures 'q' and digits '1'-'5' so dashboard doesn't quit or switch area.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
	cur, quitCmd := cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if quitCmd != nil {
		// Ensure it's not tea.Quit.
		if _, isQuit := quitCmd().(tea.QuitMsg); isQuit {
			t.Fatal("'q' inside usage session filter unexpectedly quit dashboard")
		}
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'1'}})
	if mustDashboardModel(t, cur).ActiveArea() != dashboard.AreaUsage {
		t.Fatal("'1' inside usage session filter unexpectedly switched dashboard area")
	}
	// Esc clears filter while staying in AreaUsage.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if mustDashboardModel(t, cur).ActiveArea() != dashboard.AreaUsage {
		t.Fatal("Esc clearing usage filter unexpectedly left AreaUsage")
	}

	// Cycle scope ('p') -> switches to Profile scope and reloads.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	cur = runModelCmd(t, cur, cmd)
	if len(scopes) < 2 || scopes[1].Kind != usage.ScopeProfile {
		t.Fatalf("expected scope cycle to ScopeProfile, got %+v", scopes)
	}

	// Scroll ('j'/'k') and Setup Pi confirmation ('s' -> Esc, 's' -> 'y').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if !strings.Contains(cur.View(), "Pi named stores") {
		t.Fatalf("expected setup Pi confirmation prompt:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if mustDashboardModel(t, cur).ActiveArea() != dashboard.AreaUsage {
		t.Fatal("Esc closing Pi setup prompt unexpectedly left AreaUsage")
	}

	var setupCalled bool
	deps2 := deps
	deps2.SetupUsage = func(_ *config.Config, _ string, _ io.Reader, _ io.Writer, force, _ bool) error {
		setupCalled = force
		return nil
	}
	var cur2 tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		StateDir:    stateDir,
		CWD:         cfgDir,
		HomeDir:     cfgDir,
		Cols:        110,
		Rows:        34,
		InitialArea: dashboard.AreaUsage,
		Deps:        deps2,
	})
	cur2, _ = cur2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	cur2, cmd = cur2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'y'}})
	cur2 = runModelCmd(t, cur2, cmd)
	_ = cur2.View()
	if !setupCalled {
		t.Fatal("expected SetupUsage called on y confirmation")
	}
}

func TestUsageModelUnconditionalRoutingAndClickablePills(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	home := t.TempDir()
	stateDir := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, cfgDir)
	cfg, err := config.Load(cfgDir, home)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Contexts["work"] = config.Context{Agent: "codex", Profile: "work"}
	if err := config.WriteConfigTo(cfg, filepath.Join(cfgDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	var scopes []usage.Scope
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		scopes = append(scopes, scope)
		return sampleUsageResult(scope)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		StateDir:    stateDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        34,
		InitialArea: dashboard.AreaUsage,
		Deps:        deps,
	})
	initCmd := cur.Init()
	// Switch away to AreaProfiles BEFORE delivering the async usage load message,
	// verifying dashboard routes usageview.IsUsageMsg unconditionally.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'2'}})
	if mustDashboardModel(t, cur).ActiveArea() != dashboard.AreaProfiles {
		t.Fatalf("expected AreaProfiles, got %q", mustDashboardModel(t, cur).ActiveArea())
	}
	cur = runModelCmd(t, cur, initCmd)

	// Switch back to AreaUsage and confirm the previously delivered snapshot is visible.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'5'}})
	view := cur.View()
	for _, want := range []string{"Overview", "Trends", "Breakdown", "Sessions", "$12.34", "All Profiles", "work"} {
		if !strings.Contains(view, want) {
			t.Fatalf("Usage view missing %q:\n%s", want, view)
		}
	}

	time.Sleep(25 * time.Millisecond)
	// Click "Breakdown" pill.
	bx, by, ok := findViewCoords(view, "Breakdown")
	if !ok {
		t.Fatalf("missing Breakdown pill in:\n%s", view)
	}
	cur, _ = cur.Update(tea.MouseMsg{X: bx, Y: by, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(cur.View(), "Breakdown: By Agent") {
		t.Fatalf("expected clicking Breakdown pill to switch view, got:\n%s", cur.View())
	}

	// Click "work" scope pill.
	wx, wy, ok := findViewCoords(view, "work")
	if !ok {
		t.Fatalf("missing work scope pill in:\n%s", view)
	}
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.MouseMsg{X: wx, Y: wy, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	cur = runModelCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "claude") {
		t.Fatalf("expected Usage view to remain populated after clicking work pill, got:\n%s", cur.View())
	}
	if len(scopes) < 2 || scopes[len(scopes)-1].Kind != usage.ScopeProfile || scopes[len(scopes)-1].Profile != "work" {
		t.Fatalf("expected clicking work pill to load work profile, got scopes=%+v", scopes)
	}
}

func TestDefaultUsageLoaderCachedAndMissingBinary(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, cfgDir)

	// 1. Missing ccusage binary with empty cache returns CacheUnavailable cleanly.
	t.Setenv("PATH", t.TempDir())
	loader := dashboard.DefaultUsageLoader(stateDir, cfgDir, home)
	resMissing := loader(context.Background(), usage.Scope{Kind: usage.ScopeAll}, false)
	if resMissing.State != usage.CacheUnavailable || resMissing.Snapshot == nil || !strings.Contains(resMissing.Snapshot.Report.Unavailable, "ccusage") {
		t.Fatalf("expected CacheUnavailable with InstallHint, got %+v", resMissing)
	}

	// 2. Pre-populated valid snapshot returns CacheFresh immediately without ccusage.
	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	scope := usage.Scope{Kind: usage.ScopeAll}
	fp, err := usage.ConfigFingerprint(usage.DefaultBackend(), cfg, scope, home)
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := usage.CacheDir(stateDir)
	if err := os.MkdirAll(filepath.Join(cacheDir, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := usage.WriteSnapshot(cacheDir, usage.CachedSnapshot{
		SchemaVersion:     usage.CacheSchemaVersion,
		Scope:             scope,
		ConfigFingerprint: fp,
		UpdatedAt:         now,
		LastAttemptAt:     now,
		Report: usage.Report{
			Scope:        scope,
			TotalCostUSD: 42.50,
			TotalTokens:  9000,
		},
	}); err != nil {
		t.Fatal(err)
	}

	resHit := loader(context.Background(), scope, false)
	if resHit.State != usage.CacheFresh || resHit.Snapshot == nil || resHit.Snapshot.Report.TotalCostUSD != 42.50 {
		t.Fatalf("expected CacheFresh hit with $42.50, got %+v", resHit)
	}
}
