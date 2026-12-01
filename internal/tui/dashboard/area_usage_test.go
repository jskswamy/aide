package dashboard_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func TestUsageModelScopesViewsAndFallback(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var scopes []dashboard.UsageScope
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope dashboard.UsageScope, profile string) (dashboard.UsageReport, error) {
		scopes = append(scopes, scope)
		return dashboard.UsageReport{
			Scope:        scope,
			ProfileName:  profile,
			TotalCostUSD: 12.34,
			InputTokens:  3000,
			OutputTokens: 1000,
			TotalTokens:  4000,
			Days: []dashboard.UsageDay{{
				Date:         "2026-11-28",
				Models:       []string{"claude-sonnet-4"},
				TotalTokens:  4000,
				TotalCostUSD: 12.34,
			}},
			Sessions: []dashboard.UsageSession{{
				SessionID:    "sess-1",
				LastActivity: "2026-11-28",
				TotalTokens:  4000,
				TotalCostUSD: 12.34,
			}},
			Models: []dashboard.UsageModelEntry{{
				Model:        "claude-sonnet-4",
				Days:         1,
				TotalTokens:  4000,
				TotalCostUSD: 12.34,
			}},
		}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         cfgDir,
		HomeDir:     cfgDir,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaUsage,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	if !strings.Contains(cur.View(), "12.34") || !strings.Contains(cur.View(), "2026-11-28") {
		t.Fatalf("expected daily usage view, got:\n%s", cur.View())
	}

	// Cycle view mode ('m') -> Sessions -> Models -> Daily.
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if !strings.Contains(cur.View(), "sess-1") {
		t.Fatalf("expected session view, got:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'m'}})
	if !strings.Contains(cur.View(), "claude-sonnet-4") {
		t.Fatalf("expected model view, got:\n%s", cur.View())
	}

	// Cycle scope ('p') -> switches to Profile scope and reloads.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	cur = runModelCmd(t, cur, cmd)
	if len(scopes) < 2 || scopes[1] != dashboard.UsageScopeProfile {
		t.Fatalf("expected scope cycle to UsageScopeProfile, got %v", scopes)
	}

	// Scroll ('j'/'k') and Setup Pi confirmation ('s' -> 'n', 's' -> 'y').
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'s'}})
	if !strings.Contains(cur.View(), "Pi named stores") {
		t.Fatalf("expected setup Pi confirmation prompt:\n%s", cur.View())
	}
	cur, _ = cur.Update(tea.KeyMsg{Type: tea.KeyEsc})
	_ = cur.View()

	// Test SetupUsage callback execution ('s' -> 'y').
	var setupCalled bool
	deps2 := deps
	deps2.SetupUsage = func(_ *config.Config, _ string, _ io.Reader, _ io.Writer, force, _ bool) error {
		setupCalled = force
		return nil
	}
	var cur2 tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         cfgDir,
		HomeDir:     cfgDir,
		Cols:        110,
		Rows:        32,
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

func TestParseCCUsageSessionJSON(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"sessions":[{"sessionId":"abc","lastActivity":"2026-11-28","modelsUsed":["claude-opus-4"],"totalTokens":123,"totalCost":0.45}]}`)
	got, err := dashboard.ParseCCUsageSessionJSON(raw)
	if err != nil {
		t.Fatalf("ParseCCUsageSessionJSON: %v", err)
	}
	if len(got) != 1 || got[0].SessionID != "abc" || got[0].TotalCostUSD != 0.45 {
		t.Fatalf("unexpected sessions: %+v", got)
	}
}

func TestDefaultUsageLoaderWithStubAndMissingBinary(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	cfgDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, cfgDir)

	// 1. Missing ccusage binary returns InstallHint cleanly.
	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	loader := dashboard.DefaultUsageLoader(cfgDir, home, home)
	repMissing, err := loader(context.Background(), dashboard.UsageScopeAll, "")
	if err != nil {
		t.Fatalf("unexpected error when ccusage missing: %v", err)
	}
	if !strings.Contains(repMissing.Unavailable, "ccusage") {
		t.Fatalf("expected InstallHint in Unavailable, got %q", repMissing.Unavailable)
	}

	// 2. Fake ccusage handling daily --json and failing session --json degrades gracefully.
	binDir := t.TempDir()
	script := filepath.Join(binDir, "ccusage")
	sh := `#!/bin/sh
if [ "$1" = "daily" ]; then
  printf '{"daily":[{"date":"2026-11-28","models":["claude-opus-4"],"inputTokens":2000,"outputTokens":500,"totalTokens":2500,"totalCost":9.87}],"totals":{"inputTokens":2000,"outputTokens":500,"totalTokens":2500,"totalCost":9.87}}\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(script, []byte(sh), 0o755); err != nil { // #nosec G306 -- executable test stub script
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	rep, err := loader(context.Background(), dashboard.UsageScopeAll, "")
	if err != nil {
		t.Fatalf("DefaultUsageLoader failed: %v", err)
	}
	if rep.TotalCostUSD != 9.87 || rep.TotalTokens != 2500 || len(rep.Models) != 1 {
		t.Fatalf("unexpected parsed report: %+v", rep)
	}

	// 3. Fake ccusage v20+ using "period" & "modelsUsed", failing once with "database is locked" unless ANTIGRAVITY_DATA_DIR=/nonexistent.
	shV20 := `#!/bin/sh
if [ "$1" = "daily" ]; then
  if [ "$ANTIGRAVITY_DATA_DIR" != "/nonexistent" ]; then
    echo "Error: SQLITE_BUSY: database is locked" >&2
    exit 1
  fi
  printf '{"daily":[{"period":"2026-11-06","modelsUsed":["claude-opus-5-5"],"inputTokens":1000,"outputTokens":500,"totalTokens":1500,"totalCost":21.66}],"totals":{"inputTokens":1000,"outputTokens":500,"totalTokens":1500,"totalCost":21.66}}\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(script, []byte(shV20), 0o755); err != nil { // #nosec G306 -- executable test stub script
		t.Fatal(err)
	}
	repV20, err := loader(context.Background(), dashboard.UsageScopeAll, "")
	if err != nil {
		t.Fatalf("DefaultUsageLoader v20 retry failed: %v", err)
	}
	if repV20.Unavailable != "" {
		t.Fatalf("expected locked-DB retry to succeed, got Unavailable=%q", repV20.Unavailable)
	}
	if len(repV20.Days) != 1 || repV20.Days[0].Date != "2026-11-06" || !slices.Equal(repV20.Days[0].Models, []string{"claude-opus-5-5"}) {
		t.Fatalf("unexpected v20 parsed day: %+v", repV20.Days)
	}
	if len(repV20.Models) != 1 || repV20.Models[0].Model != "claude-opus-5-5" {
		t.Fatalf("unexpected v20 parsed models: %+v", repV20.Models)
	}
}

func TestParseCCUsageDailyJSONv20AndClickablePills(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	raw := []byte(`{"daily":[{"period":"2026-11-06","modelBreakdowns":[{"modelName":"claude-opus-5-5","cost":21.66,"totalTokens":30524981}],"totalTokens":30524981,"totalCost":21.66}],"totals":{"totalTokens":30524981,"totalCost":21.66}}`)
	rep, err := dashboard.ParseCCUsageDailyJSON(raw, dashboard.UsageScopeAll, "")
	if err != nil {
		t.Fatalf("ParseCCUsageDailyJSON: %v", err)
	}
	if len(rep.Days) != 1 || rep.Days[0].Date != "2026-11-06" || !slices.Equal(rep.Days[0].Models, []string{"claude-opus-5-5"}) {
		t.Fatalf("expected period & modelBreakdowns fallback, got: %+v", rep.Days)
	}

	home := t.TempDir()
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

	var scopes []dashboard.UsageScope
	var profs []string
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope dashboard.UsageScope, profile string) (dashboard.UsageReport, error) {
		scopes = append(scopes, scope)
		profs = append(profs, profile)
		return rep, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaUsage,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	view := cur.View()
	for _, want := range []string{"DATE", "COST", "TOKENS", "MODELS", "2026-11-06", "21.66", "30,524,981", "claude-opus-5-5", "All Profiles", "work"} {
		if !strings.Contains(view, want) {
			t.Fatalf("Usage view missing %q:\n%s", want, view)
		}
	}

	time.Sleep(25 * time.Millisecond)
	// Click "Models" pill.
	mx, my, ok := findViewCoords(view, "Models")
	if !ok {
		t.Fatalf("missing Models pill in:\n%s", view)
	}
	cur, _ = cur.Update(tea.MouseMsg{X: mx, Y: my, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	if !strings.Contains(cur.View(), "(1 day)") {
		t.Fatalf("expected clicking Models pill to switch to Models view, got:\n%s", cur.View())
	}

	// Click "work" scope pill.
	wx, wy, ok := findViewCoords(view, "work")
	if !ok {
		t.Fatalf("missing work scope pill in:\n%s", view)
	}
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.MouseMsg{X: wx, Y: wy, Button: tea.MouseButtonLeft, Action: tea.MouseActionPress})
	cur = runModelCmd(t, cur, cmd)
	if !strings.Contains(cur.View(), "claude-opus-5-5") {
		t.Fatalf("expected Usage view to remain populated after clicking work pill, got:\n%s", cur.View())
	}
	if len(scopes) < 2 || scopes[len(scopes)-1] != dashboard.UsageScopeProfile || profs[len(profs)-1] != "work" {
		t.Fatalf("expected clicking work pill to load work profile, got scopes=%v profs=%v", scopes, profs)
	}
}
