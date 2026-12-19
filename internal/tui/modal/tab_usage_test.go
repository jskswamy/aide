package modal_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/internal/usage"
)

func sampleModalCacheResult(scope usage.Scope, now time.Time, rep usage.Report) usage.CacheResult {
	rep.Scope = scope
	return usage.CacheResult{
		State: usage.CacheFresh,
		Snapshot: &usage.CachedSnapshot{
			SchemaVersion: usage.CacheSchemaVersion,
			Scope:         scope,
			UpdatedAt:     now.Add(-2 * time.Minute),
			LastAttemptAt: now.Add(-2 * time.Minute),
			Report:        rep,
		},
	}
}

func TestUsageModelLazyModalActivation(t *testing.T) {
	t.Parallel()

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "work",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	insp := modal.NewInspectFromSessionState(st)
	var loadCalls int
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)

	makeReq := func(initialTab string) modal.Request {
		return modal.Request{
			Cols:         100,
			Rows:         30,
			InitialTab:   initialTab,
			SessionState: st,
			Deps: modal.Deps{
				Inspect: &insp,
				Usage: modal.UsageDeps{
					Now: func() time.Time { return now },
					LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
						loadCalls++
						return sampleModalCacheResult(scope, now, usage.Report{TotalCostUSD: 4.56, TotalTokens: 1500})
					},
				},
			},
		}
	}

	// 1. Opening Tab 1 (Ctrl+]) must NOT invoke LoadUsage during Init().
	m1 := modal.NewModel(makeReq(""))
	if initCmd := m1.Init(); initCmd != nil {
		if batch, ok := initCmd().(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					_ = sub()
				}
			}
		}
	}
	if loadCalls != 0 {
		t.Fatalf("expected 0 LoadUsage calls on Tab 1 Init(), got %d", loadCalls)
	}

	// Switching to Tab 5 (Usage) via '5' triggers lazy load.
	var cur tea.Model = m1
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	if cmd == nil {
		t.Fatal("expected lazy LoadUsage tea.Cmd when switching to Tab 5")
	}
	cur, _ = cur.Update(cmd())
	if loadCalls != 1 {
		t.Fatalf("expected 1 LoadUsage call after switching to Tab 5, got %d", loadCalls)
	}
	if !strings.Contains(cur.View().Content, "$4.56") {
		t.Fatalf("expected Tab 5 view to render loaded spend:\n%s", cur.View().Content)
	}

	// 2. Opening directly to Tab 3 (InitialTab: "usage" / Ctrl+B d) loads on Init().
	loadCalls = 0
	mDirect := modal.NewModel(makeReq("usage"))
	if initCmd := mDirect.Init(); initCmd != nil {
		if batch, ok := initCmd().(tea.BatchMsg); ok {
			for _, sub := range batch {
				if sub != nil {
					_ = sub()
				}
			}
		}
	}
	if loadCalls != 1 {
		t.Fatalf("expected 1 LoadUsage call on direct InitialTab=usage Init(), got %d", loadCalls)
	}
}

func TestUsageModelScopesForceRefreshSparklineBlockAndDiagnose(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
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

	var scopesSeen []usage.Scope
	var forcedCalls []bool
	diagCalls := 0
	deps := modal.UsageDeps{
		Now: func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, forceRefresh bool) usage.CacheResult {
			scopesSeen = append(scopesSeen, scope)
			forcedCalls = append(forcedCalls, forceRefresh)
			if scope.Kind == usage.ScopeAll {
				return usage.CacheResult{
					State: usage.CacheUnavailable,
					Snapshot: &usage.CachedSnapshot{
						SchemaVersion: usage.CacheSchemaVersion,
						Scope:         scope,
						Report:        usage.Report{Scope: scope, Unavailable: usage.DefaultBackend().InstallHint},
					},
				}
			}
			return sampleModalCacheResult(scope, now, usage.Report{
				TotalCostUSD: 4.56,
				InputTokens:  1200,
				OutputTokens: 300,
				CacheRead:    1800,
				TotalTokens:  3300,
				Days: []usage.PeriodEntry{
					{Period: "2026-12-01", TotalCostUSD: 1.56, TotalTokens: 1100, Models: []string{"claude-sonnet-4"}},
					{Period: "2026-12-02", TotalCostUSD: 3.00, TotalTokens: 2200, Models: []string{"claude-sonnet-4"}},
				},
				ActiveBlock: &usage.BillingBlock{
					StartTime:             now.Add(-2 * time.Hour),
					EndTime:               now.Add(3 * time.Hour),
					IsActive:              true,
					CostUSD:               2.10,
					HasProjection:         true,
					BurnRateCostPerHour:   1.05,
					ProjectedTotalCostUSD: 5.25,
				},
			})
		},
		RunDiagnose: func(_ context.Context) (modal.DiagnoseResult, error) {
			diagCalls++
			return modal.DiagnoseResult{Path: "/tmp/cache/diagnose/report.md"}, nil
		},
	}

	th := tui.NewTheme()
	m := modal.NewUsageModel(draft, deps, th)
	m.SetTheme(th)
	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}

	out := m.View(100, 30)
	for _, want := range []string{"Updated @", "$3.00", "$4.56", "30d Spend", "5h Block", "Overview", "Trends", "Breakdown", "Sessions"} {
		if !strings.Contains(out, want) {
			t.Fatalf("Tab 3 Usage view missing %q:\n%s", want, out)
		}
	}

	// Force refresh via 'r' passes forceRefresh=true.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	if cmd == nil {
		t.Fatal("expected force-refresh cmd on 'r'")
	}
	m, _ = m.Update(cmd())
	if len(forcedCalls) < 2 || !forcedCalls[1] {
		t.Fatalf("expected second LoadUsage call to have forceRefresh=true, got %v", forcedCalls)
	}

	// Toggle scope to --all via 'p' -> degrades gracefully on missing ccusage.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
	if len(scopesSeen) != 3 || scopesSeen[2].Kind != usage.ScopeAll {
		t.Fatalf("scopesSeen = %+v, want last ScopeAll", scopesSeen)
	}
	if !strings.Contains(m.View(100, 30), "ccusage not found") {
		t.Fatalf("expected graceful missing ccusage hint:\n%s", m.View(100, 30))
	}

	// Switch to Diagnostics sub-mode via 'D' -> shows Effective Policy & Env Inspector.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if m.SubMode() != modal.UsageSubDiagnostics {
		t.Fatalf("expected UsageSubDiagnostics after 'D', got %v", m.SubMode())
	}
	diagOut := m.View(100, 30)
	for _, want := range []string{"Effective Policy & Env Inspector", "k8s", "E2E_EXPOSED_VAR", "SECRET_API_TOK"} {
		if !strings.Contains(diagOut, want) {
			t.Fatalf("Tab 3 Diagnostics view missing %q:\n%s", want, diagOut)
		}
	}

	// Trigger zero-restart diagnose via 'd' in Diagnostics sub-mode (returns no tea.Quit).
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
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
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if m.IsCapturingInput() {
		t.Fatal("Diagnostics sub-mode should not capture text input")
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
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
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
		Now: func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return sampleModalCacheResult(scope, now, usage.Report{
				TotalCostUSD: 9.99,
				TotalTokens:  5000,
				Days: []usage.PeriodEntry{
					{Period: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
					{Period: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
					{Period: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
					{Period: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
				},
			})
		},
	}

	m := modal.NewUsageModel(draft, deps, tui.NewTheme())
	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})

	before := m.View(60, 10)
	if strings.Contains(before, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF to start below fold at 60x10:\n%s", before)
	}

	// Scroll down via 'j', Down, and PgDown without needing WindowSizeMsg.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	afterJ := m.View(60, 10)
	if afterJ == before {
		t.Fatalf("View(60, 10) did not change after 'j':\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	bottom := m.View(60, 10)
	if !strings.Contains(bottom, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF after scrolling down at 60x10:\n%s", bottom)
	}

	// Scroll back up to top with PgUp / Up / 'k'.
	for i := 0; i < 4; i++ {
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if top := m.View(60, 10); top != before {
		t.Fatalf("expected scrolling back up to restore initial view:\ngot:\n%s\nwant:\n%s", top, before)
	}

	// WindowSizeMsg at 40x12 also scrolls cleanly.
	m, _ = m.Update(tea.WindowSizeMsg{Width: 40, Height: 12})
	b40 := m.View(40, 12)
	for i := 0; i < 4; i++ {
		m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	a40 := m.View(40, 12)
	if a40 == b40 || !strings.Contains(a40, "BOTTOM_SECRET_REF") {
		t.Fatalf("40x12 scrolling failed to reveal lower content:\nbefore:\n%s\nafter:\n%s", b40, a40)
	}
}

func TestUsageModelScrollingNoResizeFirstKeyUpAndModalSmallerThanTerminal(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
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
			Now: func() time.Time { return now },
			LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
				return sampleModalCacheResult(scope, now, usage.Report{
					TotalCostUSD: 9.99,
					TotalTokens:  5000,
					Days: []usage.PeriodEntry{
						{Period: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
						{Period: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
						{Period: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
						{Period: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
					},
				})
			},
		}
		m := modal.NewUsageModel(draft, deps, tui.NewTheme())
		if cmd := m.SetActive(true); cmd != nil {
			m, _ = m.Update(cmd())
		}
		m, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
		return m
	}

	for _, size := range [][2]int{{60, 10}, {40, 12}} {
		w, h := size[0], size[1]
		var tab modal.TabModel = makeModel(22)
		before := tab.View(w, h)
		if strings.Contains(before, "BOTTOM_SECRET_REF") {
			t.Fatalf("(%dx%d) expected BOTTOM_SECRET_REF below fold:\n%s", w, h, before)
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		for i := 0; i < 6; i++ {
			tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		bottom := tab.View(w, h)
		if !strings.Contains(bottom, "BOTTOM_SECRET_REF") {
			t.Fatalf("(%dx%d) expected BOTTOM_SECRET_REF at bottom:\n%s", w, h, bottom)
		}

		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'k', Text: "k"})
		if afterK := tab.View(w, h); afterK == bottom {
			t.Fatalf("(%dx%d) first 'k' after bottom did not scroll up:\n%s", w, h, afterK)
		}
		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: 'j', Text: "j"})
		if back := tab.View(w, h); back != bottom {
			t.Fatalf("(%dx%d) 'j' did not return to bottom", w, h)
		}
		tab, _ = tab.UpdateTab(tea.KeyPressMsg{Code: tea.KeyUp})
		if afterUp := tab.View(w, h); afterUp == bottom {
			t.Fatalf("(%dx%d) first Up after bottom did not scroll up:\n%s", w, h, afterUp)
		}
	}

	m := makeModel(4)
	m, _ = m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	full := m.View(80, 24)
	if !strings.Contains(full, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected body to fit inside 80x24:\n%s", full)
	}
	before := m.View(60, 10)
	if strings.Contains(before, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF below fold at 60x10:\n%s", before)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if afterJ := m.View(60, 10); afterJ == before {
		t.Fatalf("View(60, 10) failed to scroll on 'j' after WindowSizeMsg(80x24):\n%s", afterJ)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	afterPgDn := m.View(60, 10)
	if !strings.Contains(afterPgDn, "BOTTOM_SECRET_REF") {
		t.Fatalf("View(60, 10) failed to reveal BOTTOM_SECRET_REF after Down+PgDown:\n%s", afterPgDn)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m.View(60, 10); afterK == afterPgDn {
		t.Fatalf("View(60, 10) failed to scroll up on first 'k' after WindowSizeMsg(80x24):\n%s", afterK)
	}

	// Zero-value struct safety (nil lastRenderSize).
	var zero modal.UsageModel
	_ = zero.View(60, 10)
	zero, _ = zero.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	_ = zero.View(60, 10)
}

func TestUsageModelScrollingGrowAndWidenFirstKeyUp(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	makeModel := func() modal.UsageModel {
		st := session.State{
			AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
			Profile:       "work",
			Harness:       "claude",
			CWD:           "/tmp/proj",
		}
		insp := modal.NewInspectFromSessionState(st)
		for i := 1; i <= 60; i++ {
			insp.Effective.EnvNames = append(insp.Effective.EnvNames, fmt.Sprintf("ENV_%02d", i))
		}
		insp.Effective.SecretRefNames = []string{"BOTTOM_SECRET_REF"}
		draft := modal.NewDraftState(st, &insp, nil, "/tmp")
		deps := modal.UsageDeps{
			Now: func() time.Time { return now },
			LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
				return sampleModalCacheResult(scope, now, usage.Report{
					TotalCostUSD: 9.99,
					TotalTokens:  5000,
					Days: []usage.PeriodEntry{
						{Period: "2026-11-25", TotalCostUSD: 1.0, TotalTokens: 500, Models: []string{"claude"}},
						{Period: "2026-11-26", TotalCostUSD: 2.0, TotalTokens: 1000, Models: []string{"claude"}},
						{Period: "2026-11-27", TotalCostUSD: 3.0, TotalTokens: 1500, Models: []string{"claude"}},
						{Period: "2026-11-28", TotalCostUSD: 3.99, TotalTokens: 2000, Models: []string{"claude"}},
					},
				})
			},
		}
		m := modal.NewUsageModel(draft, deps, tui.NewTheme())
		if cmd := m.SetActive(true); cmd != nil {
			m, _ = m.Update(cmd())
		}
		m, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
		return m
	}

	scrollToBottom := func(m modal.UsageModel, w, h int) modal.UsageModel {
		_ = m.View(w, h)
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
		}
		for i := 0; i < 10; i++ {
			m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		}
		return m
	}

	m1 := scrollToBottom(makeModel(), 60, 10)
	if v := m1.View(60, 10); !strings.Contains(v, "BOTTOM_SECRET_REF") {
		t.Fatalf("expected BOTTOM_SECRET_REF at 60x10 bottom:\n%s", v)
	}
	grownBefore := m1.View(60, 16)
	m1, _ = m1.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m1.View(60, 16); afterK == grownBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16: very first 'k' did not scroll up")
	}

	m2 := scrollToBottom(makeModel(), 60, 10)
	m2, _ = m2.Update(tea.WindowSizeMsg{Width: 60, Height: 16})
	grownWSBefore := m2.View(60, 16)
	m2, _ = m2.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m2.View(60, 16); afterK == grownWSBefore {
		t.Fatalf("UsageModel 60x10 -> 60x16 (WindowSizeMsg): very first 'k' did not scroll up")
	}

	m3 := scrollToBottom(makeModel(), 40, 12)
	wideBefore := m3.View(80, 12)
	m3, _ = m3.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	if afterK := m3.View(80, 12); afterK == wideBefore {
		t.Fatalf("UsageModel 40x12 -> 80x12: very first 'k' did not scroll up")
	}
}

func TestUsageModel_HarnessBaselineFallbackAndDefaultCachedLoader(t *testing.T) {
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
	m, _ = m.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if out := m.View(100, 24); !strings.Contains(out, "harness=claude") {
		t.Fatalf("expected harness fallback to Baseline.Harness 'claude' in view:\n%s", out)
	}

	home := t.TempDir()
	stateDir := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	scope := usage.Scope{Kind: usage.ScopeProfile, Profile: "default"}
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
			TotalCostUSD: 0.42,
			TotalTokens:  15,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// DefaultUsageLoader reads cached snapshot instantly even with empty PATH.
	t.Setenv("PATH", t.TempDir())
	loader := modal.DefaultUsageLoader(stateDir, cfgDir, home)
	res := loader(context.Background(), scope, false)
	if res.State != usage.CacheFresh || res.Snapshot == nil || res.Snapshot.Report.TotalCostUSD != 0.42 {
		t.Fatalf("DefaultUsageLoader unexpected result: %+v", res)
	}
}

func TestUsageModelOverhaul_CompactSummaryAndDivider(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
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
		Now: func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return sampleModalCacheResult(scope, now, usage.Report{
				TotalCostUSD: 1234.56,
				InputTokens:  98765432,
				OutputTokens: 12345678,
				TotalTokens:  111111110,
			})
		},
	}

	noColor := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	m := modal.NewUsageModel(draft, deps, th)
	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}

	out70 := m.View(70, 24)
	assertBalancedANSI(t, "UsageModel 70x24", out70)
	if !strings.Contains(out70, "$1,234.56") || !strings.Contains(out70, "111.1M") {
		t.Fatalf("expected embedded usageview KPI summary unclipped at 70 cols:\n%s", out70)
	}
	if !strings.Contains(out70, strings.Repeat("─", 40)) {
		t.Fatalf("expected divider in embedded usageview:\n%s", out70)
	}

	// Verify Sessions '/' filter captures keys and HandleEsc clears it before closing modal.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"}) // Overview -> Sessions
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput()=true while typing in Sessions filter")
	}
	if !m.HandleEsc() {
		t.Fatal("expected HandleEsc()=true to clear active Sessions filter")
	}
	if m.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput()=false after HandleEsc()")
	}
}

func TestModalTab3_ForwardsUsageNavEnterAndConditionalD(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.UTC)
	diagCalls := 0
	req := modal.Request{
		Cols:       110,
		Rows:       32,
		InitialTab: "usage",
		SessionState: session.State{
			AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
			Profile:       "work",
			Harness:       "claude",
			CWD:           "/tmp/proj",
		},
		Deps: modal.Deps{
			HomeDir: "/Users/dev",
			Usage: modal.UsageDeps{
				Now: func() time.Time { return now },
				LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
					return sampleModalCacheResult(scope, now, usage.Report{
						TotalCostUSD: 25.0,
						TotalTokens:  5_000_000,
						Days: []usage.PeriodEntry{
							{Period: "2026-12-03", TotalCostUSD: 25.0, TotalTokens: 5_000_000},
						},
						Sessions: []usage.Session{
							{
								SessionID:    "sess-modal-1",
								Agent:        "claude",
								Project:      "/Users/dev/aide",
								Title:        "Modal parity check",
								LastActivity: "2026-12-03T17:00:00Z",
								Models:       []string{"claude-opus-5-5"},
								TotalCostUSD: 25.0,
								TotalTokens:  5_000_000,
							},
						},
					})
				},
				RunDiagnose: func(_ context.Context) (modal.DiagnoseResult, error) {
					diagCalls++
					return modal.DiagnoseResult{Path: "/tmp/diag.md"}, nil
				},
			},
		},
	}

	var mdl tea.Model = modal.NewModel(req)
	if initCmd := mdl.Init(); initCmd != nil {
		// Execute batch messages so usage snapshot loads.
		if batch, ok := initCmd().(tea.BatchMsg); ok {
			for _, fn := range batch {
				if fn != nil {
					mdl, _ = mdl.Update(fn())
				}
			}
		}
	}

	mustModal := func(v tea.Model) modal.Model {
		t.Helper()
		mm, ok := v.(modal.Model)
		if !ok {
			t.Fatalf("expected modal.Model, got %T", v)
		}
		return mm
	}

	// 1. Pressing 'l' on Tab 5 (Usage, idx 4) switches Usage sub-view Overview -> Trends (stays on Tab 5).
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m := mustModal(mdl)
	if m.ActiveTabIndex() != 4 {
		t.Fatalf("expected 'l' to stay on Tab 5 (idx 4), switched to tab %d", m.ActiveTabIndex())
	}
	if !strings.Contains(m.View().Content, "Trends: Daily") {
		t.Fatalf("expected Trends view after 'l' on Tab 3:\n%s", m.View().Content)
	}

	// 2. Pressing 'd' on Trends selects Daily and does NOT trigger RunDiagnose.
	mdl, cmd := mdl.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if cmd != nil {
		mdl, _ = mdl.Update(cmd())
	}
	if diagCalls != 0 {
		t.Fatalf("expected 'd' on Trends not to call RunDiagnose, got %d calls", diagCalls)
	}

	// 3. Pressing Right twice (Trends -> Breakdown -> Sessions) and Enter expands the session drawer.
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	view := mustModal(mdl).View().Content
	if !strings.Contains(view, "Folder: /Users/dev/aide") || !strings.Contains(view, "Session ID: sess-modal-1") {
		t.Fatalf("expected Enter on Tab 3 Sessions to expand drawer:\n%s", view)
	}

	// 4. Pressing 'h' (Sessions -> Breakdown -> Trends -> Overview) then 'd' triggers RunDiagnose.
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	mdl, _ = mdl.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	mdl, cmd = mdl.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if cmd == nil {
		t.Fatal("expected 'd' on Tab 3 Overview to return diagnose cmd")
	}
	mdl, _ = mdl.Update(cmd())
	if diagCalls != 1 {
		t.Fatalf("expected 1 RunDiagnose call from Tab 3 Overview 'd', got %d", diagCalls)
	}
	diagView := mustModal(mdl).View().Content
	if !strings.Contains(diagView, "/tmp/diag.md") {
		t.Fatalf("expected diagnose path in Diagnostics sub-mode:\n%s", diagView)
	}
}

func TestDefaultDiagnoseWriterFailsClosedOnEmptyOrRelativeCacheDir(t *testing.T) {
	for _, cacheDir := range []string{"", "   ", "rel/diagnose", "."} {
		t.Run("cacheDir="+cacheDir, func(t *testing.T) {
			cwd := t.TempDir()
			if err := os.Chmod(cwd, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Chdir(cwd)

			buildCalled := false
			writer := modal.DefaultDiagnoseWriter(cacheDir, func(_ context.Context) (string, error) {
				buildCalled = true
				return "# Aide Diagnose\nbody\n", nil
			})
			res, err := writer(context.Background())
			if err != nil {
				t.Fatalf("unexpected outer error: %v", err)
			}
			if buildCalled {
				t.Errorf("buildReport should not be called when cacheDir=%q", cacheDir)
			}
			if res.Err == nil {
				t.Fatalf("expected DiagnoseResult.Err for cacheDir=%q, got nil (path=%q)", cacheDir, res.Path)
			}
			if res.Path != "" {
				t.Errorf("expected empty DiagnoseResult.Path, got %q", res.Path)
			}

			info, statErr := os.Stat(cwd)
			if statErr != nil {
				t.Fatal(statErr)
			}
			if perm := info.Mode().Perm(); perm != 0o755 {
				t.Errorf("CWD permissions mutated: got %#o, want 0755", perm)
			}
			entries, readErr := os.ReadDir(cwd)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if len(entries) != 0 {
				t.Errorf("expected nothing written in CWD, found %d entries", len(entries))
			}
		})
	}
}
