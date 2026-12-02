package usageview

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
)

func sampleReport(now time.Time) usage.Report {
	today := now.In(time.Local).Format("2006-01-02")
	yest := now.In(time.Local).AddDate(0, 0, -1).Format("2006-01-02")
	old := now.In(time.Local).AddDate(0, 0, -20).Format("2006-01-02")
	return usage.Report{
		Scope:           usage.Scope{Kind: usage.ScopeAll},
		TotalCostUSD:    120.50,
		InputTokens:     1_000_000,
		OutputTokens:    500_000,
		CacheCreate:     500_000,
		CacheRead:       8_500_000,
		CacheTokens:     9_000_000,
		TotalTokens:     10_500_000,
		ByAgentIncluded: true,
		Days: []usage.PeriodEntry{
			{Period: old, TotalCostUSD: 50.0, TotalTokens: 4_000_000, Models: []string{"claude-sonnet-4-6"}},
			{Period: yest, TotalCostUSD: 40.5, TotalTokens: 3_500_000, InputTokens: 300_000, CacheRead: 2_700_000, Models: []string{"claude-opus-4-6"}},
			{Period: today, TotalCostUSD: 30.0, TotalTokens: 3_000_000, InputTokens: 200_000, CacheRead: 1_800_000, Models: []string{"claude-opus-4-6"}},
		},
		Weeks:  []usage.PeriodEntry{{Period: "2026-W49", TotalCostUSD: 70.5, TotalTokens: 6_500_000}},
		Months: []usage.PeriodEntry{{Period: "2026-12", TotalCostUSD: 120.5, TotalTokens: 10_500_000}},
		Agents: []usage.AgentEntry{
			{Agent: "claude", Days: 3, TotalCostUSD: 90.5, TotalTokens: 8_000_000, Models: []string{"claude-opus-4-6"}},
			{Agent: "codex", Days: 1, TotalCostUSD: 30.0, TotalTokens: 2_500_000, Models: []string{"gpt-5-codex"}},
		},
		Models: []usage.ModelEntry{
			{Model: "claude-opus-4-6", Days: 2, InputTokens: 500_000, OutputTokens: 300_000, CacheCreate: 200_000, CacheRead: 5_000_000, TotalCostUSD: 70.5, TotalTokens: 6_000_000},
			{Model: "claude-sonnet-4-6", Days: 1, InputTokens: 500_000, OutputTokens: 200_000, CacheRead: 3_500_000, TotalCostUSD: 50.0, TotalTokens: 4_500_000},
		},
		Sessions: []usage.Session{
			{
				SessionID: "sess-expensive", Agent: "claude", Project: "/src/aide", LastActivity: "2026-12-01T10:00:00Z",
				Models: []string{"claude-opus-4-6"}, TotalTokens: 2_000_000, TotalCostUSD: 50.0,
				ModelBreakdowns: []usage.ModelSlice{{ModelName: "claude-opus-4-6", InputTokens: 200_000, OutputTokens: 100_000, CacheRead: 1_700_000, TotalCostUSD: 50.0}},
			},
			{
				SessionID: "sess-newest", Agent: "codex", Project: "/src/other", LastActivity: "2026-12-02T12:00:00Z",
				Models: []string{"gpt-5-codex"}, TotalTokens: 5_000_000, TotalCostUSD: 20.0,
			},
		},
		ActiveBlock: &usage.BillingBlock{
			ID: "blk-1", StartTime: now.Add(-2 * time.Hour), EndTime: now.Add(3 * time.Hour),
			IsActive: true, CostUSD: 4.50, TotalTokens: 1_200_000,
			BurnRateCostPerHour: 2.25, ProjectedTotalCostUSD: 11.25, HasProjection: true,
		},
	}
}

func TestCharts_KPIsSparklineBarsHeatmapAndActiveBlockExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	rep := sampleReport(now)

	// Inclusive KPI windows: Today=30, Last 7d=70.5, Last 30d=120.5, All Time=120.5.
	kpis := ComputeKPIs(rep, now)
	if kpis[0].CostUSD != 30.0 || kpis[1].CostUSD != 70.5 || kpis[2].CostUSD != 120.5 || kpis[3].CostUSD != 120.5 {
		t.Fatalf("unexpected KPIs: %+v", kpis)
	}
	// Zero-denominator cache hit renders cleanly without NaN.
	if got := FormatCacheHit(0, 0, 0, false); got != "—" {
		t.Errorf("FormatCacheHit(0) color = %q, want —", got)
	}
	if got := FormatCacheHit(0, 0, 0, true); got != "-" {
		t.Errorf("FormatCacheHit(0) ASCII = %q, want -", got)
	}

	// Zero-filled daily series preserves exact count including zero gaps.
	labels, vals := ZeroFilledDailySeries(rep.Days, now, 14, true)
	if len(labels) != 14 || len(vals) != 14 || vals[13] != 30.0 || vals[12] != 40.5 || vals[0] != 0 {
		t.Fatalf("unexpected zero-filled series: len=%d last=%v prev=%v first=%v", len(vals), vals[13], vals[12], vals[0])
	}

	noColor := true
	asciiTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	colorOff := false
	colorTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &colorOff})

	// Sparkline & Bars in color and ASCII.
	if sp := RenderSparkline(asciiTheme, vals); len(sp) != 14 || strings.ContainsAny(sp, "▁▂▃▄▅▆▇█") {
		t.Errorf("ASCII sparkline unexpected: %q", sp)
	}
	if hb := RenderHBar(asciiTheme, 0.5, 10, asciiTheme.StatusOK); hb != "#####-----" {
		t.Errorf("ASCII HBar = %q, want #####-----", hb)
	}
	if sb := RenderStackedTokenBar(asciiTheme, 2, 3, 5, 10); sb != "IIOOOCCCCC" {
		t.Errorf("ASCII stacked bar = %q, want IIOOOCCCCC", sb)
	}

	// Vertical bar chart & calendar heatmap respect max width and ASCII fallbacks.
	vbars := RenderVBarChart(asciiTheme, labels, vals, 64, 6, true)
	if len(vbars) < 6 {
		t.Fatalf("expected vertical bar chart rows, got %d", len(vbars))
	}
	for _, line := range vbars {
		if lipgloss.Width(line) > 64 {
			t.Errorf("vbar line exceeds width 64: %q", line)
		}
	}
	hm := RenderCalendarHeatmap(asciiTheme, rep.Days, now, 64, true)
	if len(hm) != 8 {
		t.Fatalf("expected 8 heatmap rows (header + 7 weekdays), got %d", len(hm))
	}
	for _, line := range hm {
		if lipgloss.Width(line) > 64 {
			t.Errorf("heatmap line exceeds width 64: %q", line)
		}
	}

	// Active block: live countdown + projection; hidden when now >= EndTime.
	activeStr := RenderActiveBlockBar(colorTheme, rep.ActiveBlock, now, 100)
	if !strings.Contains(activeStr, "3h00m left") || !strings.Contains(activeStr, "$11.25") {
		t.Errorf("unexpected active block bar: %q", activeStr)
	}
	asciiBlock := RenderActiveBlockBar(asciiTheme, rep.ActiveBlock, now, 100)
	if !strings.Contains(asciiBlock, "->") || strings.Contains(asciiBlock, "→") {
		t.Errorf("expected ASCII arrow in NoColor block bar: %q", asciiBlock)
	}
	expired := RenderActiveBlockBar(colorTheme, rep.ActiveBlock, rep.ActiveBlock.EndTime.Add(time.Minute), 100)
	if expired != "" {
		t.Errorf("expected expired active block to be hidden, got %q", expired)
	}
}

func TestModel_ModesViewsScopeRaceFilterAndAutoReload(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	rep := sampleReport(now)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	inFlight := false
	statMT := now
	statSize := int64(100)

	makeModel := func(mode Mode) Model {
		m := New(Config{
			Mode:            mode,
			Theme:           theme,
			StateDir:        "/fake/state",
			InitialScope:    usage.Scope{Kind: usage.ScopeAll},
			ProfileList:     []string{"default", "work"},
			RefreshInterval: 5 * time.Minute,
			Now:             func() time.Time { return now },
			IsInFlight:      func(string) bool { return inFlight },
			StatSnapshot:    func(string, usage.Scope) (time.Time, int64, bool) { return statMT, statSize, true },
			LoadUsage: func(_ context.Context, scope usage.Scope, force bool) usage.CacheResult {
				r := rep
				r.Scope = scope
				return usage.CacheResult{
					State: usage.CacheFresh,
					Snapshot: &usage.CachedSnapshot{
						SchemaVersion: 1,
						Scope:         scope,
						UpdatedAt:     now.Add(-2 * time.Minute),
						Report:        r,
					},
					Refreshing:      force,
					SnapshotModTime: statMT,
					SnapshotSize:    statSize,
				}
			},
			LoadProfiles: func(_ context.Context, _ bool) ([]usage.ProfileSummary, bool) {
				return []usage.ProfileSummary{
					{Profile: "work", State: usage.CacheFresh, TotalCostUSD: 80.0, TotalTokens: 7_000_000},
					{Profile: "default", State: usage.CacheMiss},
				}, false
			},
		})
		m.SetSize(120, 36)
		return m
	}

	// 1. Embedded mode: starts inactive; 1-4, q, and top-level m do NOT switch views or quit.
	emb := makeModel(ModeEmbedded)
	if emb.active {
		t.Fatal("ModeEmbedded should start inactive until SetActive(true)")
	}
	_ = emb.SetActive(true)
	msg := emb.Init()()
	if !IsUsageMsg(msg) {
		t.Fatal("expected Init() message to satisfy IsUsageMsg")
	}
	emb, _ = emb.Update(msg)
	emb, cmd := emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("2")})
	if emb.view != ViewOverview || cmd != nil {
		t.Fatalf("ModeEmbedded must ignore digit '2', got view=%v", emb.view)
	}
	emb, _ = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	if emb.view != ViewOverview {
		t.Fatalf("ModeEmbedded must not cycle top-level view on 'm', got view=%v", emb.view)
	}
	// Navigate to Trends with 'l', then 'm' switches to Monthly cleanly.
	emb, _ = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	if emb.view != ViewTrends {
		t.Fatalf("expected ViewTrends after 'l', got %v", emb.view)
	}
	emb, _ = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("m")})
	if emb.granularity != GranularityMonthly {
		t.Fatalf("expected GranularityMonthly on 'm' in Trends, got %v", emb.granularity)
	}
	// Navigate to Breakdown with 'l', press 'c' for By Profile, then 'm' for By Model.
	emb, _ = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("l")})
	var profCmd tea.Cmd
	emb, profCmd = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("c")})
	if emb.breakdown != BreakdownProfile || profCmd == nil {
		t.Fatalf("expected BreakdownProfile + loadProfilesCmd")
	}
	emb, _ = emb.Update(profCmd())
	if viewStr := emb.View(120, 36); !strings.Contains(viewStr, "work") || !strings.Contains(viewStr, "(refreshing...)") {
		t.Errorf("expected By Profile rows in View:\n%s", viewStr)
	}
	// Switching scope out of All Profiles auto-switches Breakdown away from By Profile.
	emb, _ = emb.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if emb.scope.Kind != usage.ScopeProfile || emb.breakdown != BreakdownAgent {
		t.Fatalf("expected scope=profile & breakdown=Agent after 'p', got scope=%+v breakdown=%v", emb.scope, emb.breakdown)
	}

	// 2. Stale {Gen, ScopeKey} reply is dropped cleanly.
	staleReply := loadDoneMsg{
		gen:      emb.gen - 1,
		scopeKey: usage.Scope{Kind: usage.ScopeAll}.Key(),
		res:      usage.CacheResult{State: usage.CacheUnavailable},
	}
	emb, _ = emb.Update(staleReply)
	if emb.result.State == usage.CacheUnavailable {
		t.Fatal("stale gen reply overwrote active scope state")
	}

	// 3. Standalone mode: 1-4 work, Sessions sort/filter/expand, Esc clears filter before quitting.
	sa := makeModel(ModeStandalone)
	sa, _ = sa.Update(sa.Init()())
	sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("4")})
	if sa.view != ViewSessions {
		t.Fatalf("expected ViewSessions on '4' in standalone, got %v", sa.view)
	}
	// Expand detail with Enter.
	sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if out := sa.View(120, 36); !strings.Contains(out, "/src/aide") {
		t.Errorf("expected expanded session project in view:\n%s", out)
	}
	// Sort by Tokens ('o'), then Recent ('o').
	sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("o")})
	if sa.filteredSortedSessions()[0].SessionID != "sess-newest" {
		t.Errorf("expected sess-newest first when sorted by tokens")
	}
	// Filter '/' captures input, Enter confirms, first Esc clears filter (no quit), second Esc quits.
	sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("/")})
	if !sa.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true during filter")
	}
	for _, r := range "codex" {
		sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}})
	}
	sa, _ = sa.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if sa.IsCapturingInput() || len(sa.filteredSortedSessions()) != 1 {
		t.Fatalf("expected confirmed filter leaving 1 session, got capturing=%v count=%d", sa.IsCapturingInput(), len(sa.filteredSortedSessions()))
	}
	sa, escCmd1 := sa.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if escCmd1 != nil || sa.filterQuery != "" {
		t.Fatalf("first Esc should clear confirmed filter without quitting: query=%q cmd=%v", sa.filterQuery, escCmd1)
	}
	_, escCmd2 := sa.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if escCmd2 == nil {
		t.Fatal("second Esc in standalone should return tea.Quit")
	}

	// 4. Narrow 64x20 view renders cleanly without panic or overflow.
	if narrow := sa.View(64, 20); narrow == "" {
		t.Fatal("empty narrow render")
	}

	// 5. 2-consecutive-unlocked-ticks debounce: 1st unlocked tick keeps refreshing=true, 2nd stops fast poll.
	sa, rCmd := sa.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	sa, _ = sa.Update(rCmd())
	if !sa.refreshing {
		t.Fatal("expected refreshing=true after 'r'")
	}
	inFlight = false
	sa, _ = sa.Update(pollTickMsg{gen: sa.gen, fast: true})
	if !sa.refreshing || sa.unlockedStreak != 1 {
		t.Fatalf("expected 1st unlocked tick to keep refreshing (streak=1), got refreshing=%v streak=%d", sa.refreshing, sa.unlockedStreak)
	}
	sa, _ = sa.Update(pollTickMsg{gen: sa.gen, fast: true})
	if sa.refreshing || sa.unlockedStreak != 0 {
		t.Fatalf("expected 2nd unlocked tick to stop fast polling, got refreshing=%v streak=%d", sa.refreshing, sa.unlockedStreak)
	}
}
