package modal_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/internal/usage"
	"github.com/muesli/termenv"
)

func TestParseCCUsageJSONAndZeroTotals(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"daily":[{"date":"2026-11-28","models":["claude-sonnet-4"],"inputTokens":1200,"outputTokens":300,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":1500,"totalCost":4.56}],"totals":{"inputTokens":1200,"outputTokens":300,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":1500,"totalCost":4.56}}`)
	rep, err := modal.ParseCCUsageJSON(raw, modal.UsageScopeProfile, "work")
	if err != nil {
		t.Fatalf("ParseCCUsageJSON: %v", err)
	}
	if rep.TotalCostUSD != 4.56 || rep.TotalTokens != 1500 || len(rep.Days) != 1 {
		t.Fatalf("unexpected parsed report: %+v", rep)
	}

	zeroRaw := []byte(`{"daily":[],"totals":{"inputTokens":0,"outputTokens":0,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":0,"totalCost":0}}`)
	repZero, err := modal.ParseCCUsageJSON(zeroRaw, modal.UsageScopeProfile, "default")
	if err != nil {
		t.Fatalf("ParseCCUsageJSON zero: %v", err)
	}
	if repZero.TotalCostUSD != 0 || repZero.TotalTokens != 0 {
		t.Fatalf("unexpected zero report: %+v", repZero)
	}
}

func TestUsageModelScopesFallbackInspectorAndDiagnose(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "work",
		Harness:       "claude",
		CWD:           "/tmp/proj",
		WithCaps:      []string{"k8s"},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.EnvNames = []string{"E2E_EXPOSED_VAR"}
	insp.Effective.SecretRefNames = []string{"SECRET_API_TOK"}
	draft := modal.NewDraftState(st, &insp, nil, "/tmp")

	var scopesSeen []modal.UsageScope
	diagCalls := 0
	deps := modal.UsageDeps{
		LoadUsage: func(_ context.Context, scope modal.UsageScope, profile string) (modal.UsageReport, error) {
			scopesSeen = append(scopesSeen, scope)
			if scope == modal.UsageScopeAll {
				return modal.UsageReport{
					Scope:       scope,
					Unavailable: usage.DefaultBackend().InstallHint,
				}, nil
			}
			return modal.UsageReport{
				Scope:        scope,
				ProfileName:  profile,
				TotalCostUSD: 4.56,
				InputTokens:  1200,
				OutputTokens: 300,
				TotalTokens:  1500,
			}, nil
		},
		RunDiagnose: func(_ context.Context) (modal.DiagnoseResult, error) {
			diagCalls++
			return modal.DiagnoseResult{Path: "/tmp/cache/diagnose/report.md"}, nil
		},
	}

	th := tui.NewTheme()
	m := modal.NewUsageModel(draft, deps, th)
	m.SetTheme(th)
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	out := m.View(100, 30)
	for _, want := range []string{"$4.56", "1,500", "k8s", "E2E_EXPOSED_VAR", "SECRET_API_TOK"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Tab 3 view missing %q:\n%s", want, out)
		}
	}

	// Toggle scope to --all via 'p' -> degrades gracefully on missing ccusage.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'p'}})
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	if len(scopesSeen) != 2 || scopesSeen[1] != modal.UsageScopeAll {
		t.Fatalf("scopesSeen = %v, want [profile all]", scopesSeen)
	}
	if !strings.Contains(m.View(100, 30), "ccusage not found") {
		t.Fatalf("expected graceful missing ccusage hint:\n%s", m.View(100, 30))
	}

	// Trigger zero-restart diagnose via 'd' (returns no tea.Quit).
	m, cmd = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'d'}})
	if cmd == nil {
		t.Fatal("expected async diagnose cmd")
	}
	msg := cmd()
	m, followCmd := m.Update(msg)
	if followCmd != nil {
		t.Fatalf("unexpected follow-up cmd after diagnose: %v", followCmd)
	}
	if diagCalls != 1 {
		t.Fatalf("diagCalls = %d, want 1", diagCalls)
	}
	if !strings.Contains(m.View(100, 30), "/tmp/cache/diagnose/report.md") {
		t.Fatalf("missing diagnose path in view:\n%s", m.View(100, 30))
	}

	// Small 40x12 viewport scrolling must work cleanly.
	if small := m.View(40, 12); small == "" {
		t.Fatal("empty 40x12 view")
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if m.IsCapturingInput() {
		t.Fatal("Tab 3 should never capture text input")
	}
}

func TestDefaultDiagnoseWriterPermissions0700And0600(t *testing.T) {
	t.Parallel()
	cacheDir := filepath.Join(t.TempDir(), "diagnose")
	writer := modal.DefaultDiagnoseWriter(cacheDir, func(_ context.Context) (string, error) {
		return "# Aide Diagnose\nredacted\n", nil
	})
	res, err := writer(context.Background())
	if err != nil || res.Err != nil || res.Path == "" {
		t.Fatalf("DefaultDiagnoseWriter failed: res=%+v err=%v", res, err)
	}
	dirInfo, err := os.Stat(cacheDir)
	if err != nil {
		t.Fatalf("stat dir: %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("diagnose dir mode = %#o, want 0700", perm)
	}
	fileInfo, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("stat file: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("diagnose file mode = %#o, want 0600", perm)
	}

	// Error propagation from buildReport.
	errWriter := modal.DefaultDiagnoseWriter(cacheDir, func(_ context.Context) (string, error) {
		return "", errors.New("boom")
	})
	resErr, _ := errWriter(context.Background())
	if resErr.Err == nil {
		t.Fatal("expected error from failing buildReport")
	}
}

func TestUsageModelScrollingAt60x10And40x12(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "work",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	insp := modal.NewInspectFromSessionState(st)
	for i := 1; i <= 22; i++ {
		insp.Effective.EnvNames = append(insp.Effective.EnvNames, fmt.Sprintf("E2E_ENV_VAR_%02d", i))
	}
	insp.Effective.SecretRefNames = []string{"BOTTOM_SECRET_REF"}
	draft := modal.NewDraftState(st, &insp, nil, "/tmp")

	deps := modal.UsageDeps{
		LoadUsage: func(_ context.Context, scope modal.UsageScope, profile string) (modal.UsageReport, error) {
			return modal.UsageReport{
				Scope:        scope,
				ProfileName:  profile,
				TotalCostUSD: 9.99,
				TotalTokens:  5000,
				Days: []modal.UsageDay{
					{Date: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
					{Date: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
					{Date: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
					{Date: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
				},
			}, nil
		},
	}

	m := modal.NewUsageModel(draft, deps, tui.NewTheme())
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	before := m.View(60, 10)
	if strings.Contains(before, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF to start below fold at 60x10:\n%s", before)
	}

	// Scroll down via 'j', Down, and PgDown without needing WindowSizeMsg.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	afterJ := m.View(60, 10)
	if afterJ == before {
		t.Fatalf("View(60, 10) did not change after 'j':\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	bottom := m.View(60, 10)
	if !strings.Contains(bottom, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF after scrolling down at 60x10:\n%s", bottom)
	}

	// Scroll back up to top with PgUp / Up / 'k'.
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgUp})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if top := m.View(60, 10); top != before {
		t.Fatalf("expected scrolling back up to restore initial view:\ngot:\n%s\nwant:\n%s", top, before)
	}

	// WindowSizeMsg at 40x12 also scrolls cleanly.
	m, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	b40 := m.View(40, 12)
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	a40 := m.View(40, 12)
	if a40 == b40 || !strings.Contains(a40, "BOTTOM_SECRET_REF") {
		t.Fatalf("40x12 scrolling failed to reveal lower content:\nbefore:\n%s\nafter:\n%s", b40, a40)
	}
}

func TestUsageModelScrollingNoResizeFirstKeyUpAndModalSmallerThanTerminal(t *testing.T) {
	t.Parallel()
	makeModel := func(envCount int) modal.UsageModel {
		st := session.State{
			AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
			Profile:       "work",
			Harness:       "claude",
			CWD:           "/tmp/proj",
		}
		insp := modal.NewInspectFromSessionState(st)
		for i := 1; i <= envCount; i++ {
			insp.Effective.EnvNames = append(insp.Effective.EnvNames, fmt.Sprintf("ENV_%02d", i))
		}
		insp.Effective.SecretRefNames = []string{"BOTTOM_SECRET_REF"}
		draft := modal.NewDraftState(st, &insp, nil, "/tmp")
		deps := modal.UsageDeps{
			LoadUsage: func(_ context.Context, scope modal.UsageScope, profile string) (modal.UsageReport, error) {
				return modal.UsageReport{
					Scope:        scope,
					ProfileName:  profile,
					TotalCostUSD: 9.99,
					TotalTokens:  5000,
					Days: []modal.UsageDay{
						{Date: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
						{Date: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
						{Date: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
						{Date: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
					},
				}, nil
			},
		}
		m := modal.NewUsageModel(draft, deps, tui.NewTheme())
		if cmd := m.Init(); cmd != nil {
			m, _ = m.Update(cmd())
		}
		return m
	}

	// Failure Mode A: !m.sized (no tea.WindowSizeMsg) at 60x10 and 40x12.
	// Overshooting past the bottom with PgDn/j must still scroll up on the VERY FIRST k/Up press.
	for _, size := range [][2]int{{60, 10}, {40, 12}} {
		w, h := size[0], size[1]
		var tab modal.TabModel = makeModel(22)
		before := tab.View(w, h)
		if strings.Contains(before, "BOTTOM_SECRET_REF") {
			t.Fatalf("(%dx%d) expected BOTTOM_SECRET_REF below fold:\n%s", w, h, before)
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyMsg{Type: tea.KeyPgDown})
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		}
		bottom := tab.View(w, h)
		if !strings.Contains(bottom, "BOTTOM_SECRET_REF") {
			t.Fatalf("(%dx%d) expected BOTTOM_SECRET_REF at bottom:\n%s", w, h, bottom)
		}

		// Very first 'k' must scroll up visibly.
		tab, _ = tab.UpdateTab(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
		afterK := tab.View(w, h)
		if afterK == bottom {
			t.Fatalf("(%dx%d) first 'k' after bottom did not scroll up:\n%s", w, h, afterK)
		}

		// Return to bottom with 'j', then very first KeyUp must scroll up visibly.
		tab, _ = tab.UpdateTab(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		if back := tab.View(w, h); back != bottom {
			t.Fatalf("(%dx%d) 'j' did not return to bottom:\ngot:\n%s\nwant:\n%s", w, h, back, bottom)
		}
		tab, _ = tab.UpdateTab(tea.KeyMsg{Type: tea.KeyUp})
		if afterUp := tab.View(w, h); afterUp == bottom {
			t.Fatalf("(%dx%d) first Up after bottom did not scroll up:\n%s", w, h, afterUp)
		}
	}

	// Failure Mode B: WindowSizeMsg(80x24) precedes centered modal View(60, 10) with 12-18 body lines.
	m := makeModel(4)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	full := m.View(80, 24)
	if !strings.Contains(full, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected 12-18 line body to fit inside 80x24:\n%s", full)
	}
	before := m.View(60, 10)
	if strings.Contains(before, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF below fold at 60x10:\n%s", before)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	afterJ := m.View(60, 10)
	if afterJ == before {
		t.Fatalf("View(60, 10) failed to scroll on 'j' after WindowSizeMsg(80x24):\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
	afterPgDn := m.View(60, 10)
	if !strings.Contains(afterPgDn, "BOTTOM_SECRET_REF") {
		t.Fatalf("View(60, 10) failed to reveal BOTTOM_SECRET_REF after Down+PgDown:\n%s", afterPgDn)
	}
	m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if afterK := m.View(60, 10); afterK == afterPgDn {
		t.Fatalf("View(60, 10) failed to scroll up on first 'k' after WindowSizeMsg(80x24):\n%s", afterK)
	}

	// Zero-value struct safety (nil lastRenderSize).
	var zero modal.UsageModel
	_ = zero.View(60, 10)
	zero, _ = zero.Update(tea.KeyMsg{Type: tea.KeyDown})
	_ = zero.View(60, 10)
}

func TestUsageModelScrollingGrowAndWidenFirstKeyUp(t *testing.T) {
	t.Parallel()
	makeModel := func() modal.UsageModel {
		st := session.State{
			AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
			Profile:       "work",
			Harness:       "claude",
			CWD:           "/tmp/proj",
		}
		insp := modal.NewInspectFromSessionState(st)
		for i := 1; i <= 26; i++ {
			insp.Effective.EnvNames = append(insp.Effective.EnvNames, fmt.Sprintf("ENV_%02d", i))
		}
		insp.Effective.SecretRefNames = []string{"BOTTOM_SECRET_REF"}
		draft := modal.NewDraftState(st, &insp, nil, "/tmp")
		deps := modal.UsageDeps{
			LoadUsage: func(_ context.Context, scope modal.UsageScope, profile string) (modal.UsageReport, error) {
				return modal.UsageReport{
					Scope:        scope,
					ProfileName:  profile,
					TotalCostUSD: 9.99,
					TotalTokens:  5000,
					Days: []modal.UsageDay{
						{Date: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
						{Date: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
						{Date: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
						{Date: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
					},
				}, nil
			},
		}
		m := modal.NewUsageModel(draft, deps, tui.NewTheme())
		if cmd := m.Init(); cmd != nil {
			m, _ = m.Update(cmd())
		}
		return m
	}

	scrollToBottom := func(m modal.UsageModel, w, h int) modal.UsageModel {
		_ = m.View(w, h)
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyMsg{Type: tea.KeyPgDown})
		}
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
		}
		return m
	}

	// 1a. Grow vertically 60x10 -> 60x16 WITHOUT WindowSizeMsg.
	m1 := scrollToBottom(makeModel(), 60, 10)
	if v := m1.View(60, 10); !strings.Contains(v, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF at 60x10 bottom:\n%s", v)
	}
	grownBefore := m1.View(60, 16)
	if !strings.Contains(grownBefore, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF visible after grow to 60x16:\n%s", grownBefore)
	}
	m1, _ = m1.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if afterK := m1.View(60, 16); afterK == grownBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16 (no WindowSizeMsg): very first 'k' did not scroll up:\n%s", afterK)
	}
	m1, _ = m1.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m1, _ = m1.Update(tea.KeyMsg{Type: tea.KeyUp})
	if afterUp := m1.View(60, 16); afterUp == grownBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16 (no WindowSizeMsg): very first Up did not scroll up:\n%s", afterUp)
	}

	// 1b. Grow vertically 60x10 -> 60x16 WITH WindowSizeMsg{60, 16}.
	m2 := scrollToBottom(makeModel(), 60, 10)
	m2, _ = m2.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	grownWSBefore := m2.View(60, 16)
	if !strings.Contains(grownWSBefore, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF visible after WindowSizeMsg 60x16:\n%s", grownWSBefore)
	}
	m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if afterK := m2.View(60, 16); afterK == grownWSBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16 (with WindowSizeMsg): very first 'k' did not scroll up:\n%s", afterK)
	}
	m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m2, _ = m2.Update(tea.KeyMsg{Type: tea.KeyUp})
	if afterUp := m2.View(60, 16); afterUp == grownWSBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16 (with WindowSizeMsg): very first Up did not scroll up:\n%s", afterUp)
	}

	// 2. Widen horizontally 40x12 -> 80x12 (wrapped lines unwrap, shrinking maxOffset).
	m3 := scrollToBottom(makeModel(), 40, 12)
	if v := m3.View(40, 12); !strings.Contains(v, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF at 40x12 bottom:\n%s", v)
	}
	wideBefore := m3.View(80, 12)
	if !strings.Contains(wideBefore, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF visible after widen to 80x12:\n%s", wideBefore)
	}
	m3, _ = m3.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'k'}})
	if afterK := m3.View(80, 12); afterK == wideBefore {
		t.Fatalf("UsageModel 40x12 -> 80x12: very first 'k' did not scroll up:\n%s", afterK)
	}
	m3, _ = m3.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'j'}})
	m3, _ = m3.Update(tea.KeyMsg{Type: tea.KeyUp})
	if afterUp := m3.View(80, 12); afterUp == wideBefore {
		t.Fatalf("UsageModel 40x12 -> 80x12: very first Up did not scroll up:\n%s", afterUp)
	}
}

// Keep unused sessionctl import check clean if needed.
var _ = sessionctl.SchemaVersion

func TestParseCCUsageJSON_PeriodAndModelsUsedFallback(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"daily":[{"period":"2026-11-06","modelsUsed":["claude-opus-5-5"],"inputTokens":100,"outputTokens":50,"cacheCreationTokens":10,"cacheReadTokens":20,"totalTokens":180,"totalCost":1.23}],"totals":{"inputTokens":100,"outputTokens":50,"cacheCreationTokens":10,"cacheReadTokens":20,"totalTokens":180,"totalCost":1.23}}`)
	rep, err := modal.ParseCCUsageJSON(raw, modal.UsageScopeProfile, "work")
	if err != nil {
		t.Fatalf("ParseCCUsageJSON: %v", err)
	}
	if len(rep.Days) != 1 || rep.Days[0].Date != "2026-11-06" {
		t.Fatalf("expected fallback Date=2026-11-06, got %+v", rep.Days)
	}
	if len(rep.Days[0].Models) != 1 || rep.Days[0].Models[0] != "claude-opus-5-5" {
		t.Fatalf("expected fallback Models=[claude-opus-5-5], got %+v", rep.Days[0].Models)
	}
}

func TestUsageModel_HarnessBaselineFallbackAndAntigravityScrub(t *testing.T) {
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "default",
		Harness:       "claude",
		CWD:           t.TempDir(),
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.Harness = ""
	draft := modal.NewDraftState(st, &insp, nil, t.TempDir())
	m := modal.NewUsageModel(draft, modal.UsageDeps{}, tui.NewTheme())
	if out := m.View(100, 24); !strings.Contains(out, "harness=claude") {
		t.Fatalf("expected harness fallback to Baseline.Harness 'claude' in view:\n%s", out)
	}

	// Fake ccusage binary checking ANTIGRAVITY_DATA_DIR=/nonexistent and returning period/modelsUsed JSON.
	binDir := t.TempDir()
	fakeCC := filepath.Join(binDir, "ccusage")
	script := `#!/bin/sh
if [ "$ANTIGRAVITY_DATA_DIR" != "/nonexistent" ]; then
  echo "bad ANTIGRAVITY_DATA_DIR=$ANTIGRAVITY_DATA_DIR" >&2
  exit 1
fi
echo '{"daily":[{"period":"2026-11-06","modelsUsed":["claude-opus-5-5"],"inputTokens":10,"outputTokens":5,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":15,"totalCost":0.42}],"totals":{"inputTokens":10,"outputTokens":5,"cacheCreationTokens":0,"cacheReadTokens":0,"totalTokens":15,"totalCost":0.42}}'
`
	if err := os.WriteFile(fakeCC, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	t.Setenv("ANTIGRAVITY_DATA_DIR", "/leaked/antigravity")

	loader := modal.DefaultUsageLoader(t.TempDir(), t.TempDir(), t.TempDir())
	rep, err := loader(context.Background(), modal.UsageScopeProfile, "")
	if err != nil {
		t.Fatalf("DefaultUsageLoader error: %v", err)
	}
	if rep.Unavailable != "" {
		t.Fatalf("DefaultUsageLoader unexpected Unavailable: %s", rep.Unavailable)
	}
	if len(rep.Days) != 1 || rep.Days[0].Date != "2026-11-06" || len(rep.Days[0].Models) != 1 || rep.Days[0].Models[0] != "claude-opus-5-5" {
		t.Fatalf("unexpected Days from DefaultUsageLoader: %+v", rep.Days)
	}
}

func TestUsageModelOverhaul_CompactSummaryAndDivider(t *testing.T) {
	t.Parallel()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "work",
		Harness:       "claude",
		CWD:           "/tmp/proj",
		WithCaps:      []string{"k8s"},
	}
	insp := modal.NewInspectFromSessionState(st)
	insp.Effective.EnvNames = []string{"E2E_ENV"}
	insp.Effective.SecretRefNames = []string{"API_TOK"}
	draft := modal.NewDraftState(st, &insp, nil, "/tmp")

	deps := modal.UsageDeps{
		LoadUsage: func(_ context.Context, scope modal.UsageScope, profile string) (modal.UsageReport, error) {
			return modal.UsageReport{
				Scope:        scope,
				ProfileName:  profile,
				TotalCostUSD: 1234.56,
				InputTokens:  98765432,
				OutputTokens: 12345678,
				TotalTokens:  111111110,
			}, nil
		},
	}

	var buf bytes.Buffer
	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor, Output: &buf})
	th.Renderer.SetColorProfile(termenv.TrueColor)
	m := modal.NewUsageModel(draft, deps, th)
	if cmd := m.Init(); cmd != nil {
		m, _ = m.Update(cmd())
	}

	out70 := m.View(70, 24)
	assertBalancedANSI(t, "UsageModel 70x24", out70)
	if !strings.Contains(out70, "tok: 98,765,432 in / 12,345,678 out)") {
		t.Fatalf("expected compact token summary unclipped at 70 cols:\n%s", out70)
	}
	if !strings.Contains(out70, strings.Repeat("─", 40)) {
		t.Fatalf("expected divider before Effective Policy & Env Inspector:\n%s", out70)
	}
}
