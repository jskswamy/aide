package usageview

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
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
	if len(hm) != 9 {
		t.Fatalf("expected 9 heatmap rows (header + month labels + 7 weekdays), got %d", len(hm))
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
	emb, cmd := emb.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	if emb.view != ViewOverview || cmd != nil {
		t.Fatalf("ModeEmbedded must ignore digit '2', got view=%v", emb.view)
	}
	emb, _ = emb.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if emb.view != ViewOverview {
		t.Fatalf("ModeEmbedded must not cycle top-level view on 'm', got view=%v", emb.view)
	}
	// Navigate to Trends with 'l', then 'm' switches to Monthly cleanly.
	emb, _ = emb.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if emb.view != ViewTrends {
		t.Fatalf("expected ViewTrends after 'l', got %v", emb.view)
	}
	emb, _ = emb.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if emb.granularity != GranularityMonthly {
		t.Fatalf("expected GranularityMonthly on 'm' in Trends, got %v", emb.granularity)
	}
	// Navigate to Breakdown with 'l', press 'c' for By Profile, then 'm' for By Model.
	emb, _ = emb.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	var profCmd tea.Cmd
	emb, profCmd = emb.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if emb.breakdown != BreakdownProfile || profCmd == nil {
		t.Fatalf("expected BreakdownProfile + loadProfilesCmd")
	}
	emb, _ = emb.Update(profCmd())
	if viewStr := emb.View(120, 36); !strings.Contains(viewStr, "work") || !strings.Contains(viewStr, "(refreshing...)") {
		t.Errorf("expected By Profile rows in View:\n%s", viewStr)
	}
	// Switching scope out of All Profiles auto-switches Breakdown away from By Profile.
	emb, _ = emb.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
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
	sa, _ = sa.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	if sa.view != ViewSessions {
		t.Fatalf("expected ViewSessions on '4' in standalone, got %v", sa.view)
	}
	// Expand detail with Enter.
	sa, _ = sa.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if out := sa.View(120, 36); !strings.Contains(out, "/src/aide") {
		t.Errorf("expected expanded session project in view:\n%s", out)
	}
	// Sort by Tokens ('o'), then Recent ('o').
	sa, _ = sa.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	if sa.filteredSortedSessions()[0].SessionID != "sess-newest" {
		t.Errorf("expected sess-newest first when sorted by tokens")
	}
	// Filter '/' captures input, Enter confirms, first Esc clears filter (no quit), second Esc quits.
	sa, _ = sa.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	if !sa.IsCapturingInput() {
		t.Fatal("expected IsCapturingInput=true during filter")
	}
	for _, r := range "codex" {
		sa, _ = sa.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	sa, _ = sa.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if sa.IsCapturingInput() || len(sa.filteredSortedSessions()) != 1 {
		t.Fatalf("expected confirmed filter leaving 1 session, got capturing=%v count=%d", sa.IsCapturingInput(), len(sa.filteredSortedSessions()))
	}
	sa, escCmd1 := sa.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd1 != nil || sa.filterQuery != "" {
		t.Fatalf("first Esc should clear confirmed filter without quitting: query=%q cmd=%v", sa.filterQuery, escCmd1)
	}
	_, escCmd2 := sa.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd2 == nil {
		t.Fatal("second Esc in standalone should return tea.Quit")
	}

	// 4. Narrow 64x20 view renders cleanly without panic or overflow.
	if narrow := sa.View(64, 20); narrow == "" {
		t.Fatal("empty narrow render")
	}

	// 5. 2-consecutive-unlocked-ticks debounce: 1st unlocked tick keeps refreshing=true, 2nd stops fast poll.
	sa, rCmd := sa.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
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

func TestUXPolish_ScrollingFormatUSDNonZeroBarsAndCompactKPIs(t *testing.T) {
	t.Parallel()

	// 1. FormatUSD adds thousands separators cleanly.
	if got := FormatUSD(2013.71); got != "$2,013.71" {
		t.Fatalf("FormatUSD(2013.71) = %q, want $2,013.71", got)
	}
	if got := FormatUSD(-1234.5); got != "-$1,234.50" {
		t.Fatalf("FormatUSD(-1234.5) = %q, want -$1,234.50", got)
	}

	// 2. Non-zero tiny bar next to huge bar renders at least bottom half-block (never invisible).
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	chart := RenderVBarChart(th, []string{"2026-11", "2026-12"}, []float64{1976.09, 37.62}, 70, 6, true)
	if len(chart) < 8 {
		t.Fatalf("expected >=8 lines in VBarChart, got %d", len(chart))
	}
	// Bottom bar row (index 5) must contain both bars (two groups of glyphs).
	bottomRow := chart[5]
	if !strings.Contains(bottomRow, "####") || !strings.Contains(bottomRow, "====") {
		t.Fatalf("expected bottom row to show full bar and non-zero half-block bar, got %q", bottomRow)
	}

	// 3. Real persistent scrolling in Sessions keeps cursor visible past row 20.
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	var sessions []usage.Session
	for i := range 30 {
		sessions = append(sessions, usage.Session{
			SessionID:    fmt.Sprintf("sess-%02d", i),
			Agent:        "antigravity",
			LastActivity: "2026-12-01T10:15:00Z",
			TotalCostUSD: float64(30 - i),
			TotalTokens:  int64((30 - i) * 1_000_000),
		})
	}
	m := New(Config{
		Mode:            ModeStandalone,
		Theme:           th,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     now.Add(-time.Minute),
					LastAttemptAt: now.Add(-time.Minute),
					Report: usage.Report{
						Scope:        scope,
						TotalCostUSD: 2013.71,
						TotalTokens:  10_100_000_000,
						Sessions:     sessions,
					},
				},
			}
		},
	})
	m, _ = m.Update(m.Init()())
	// 4-col KPI row at 74 cols keeps single horizontal row of cards.
	ov := m.View(74, 22)
	if !strings.Contains(ov, "$2,013.71") {
		t.Fatalf("expected comma-formatted $2,013.71 in 74-col Overview:\n%s", ov)
	}

	// Switch to Sessions and press 'j' 22 times; sess-22 MUST be visible with '>' cursor!
	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	before := m.View(80, 20)
	if !strings.Contains(before, "sess-00") || !strings.Contains(before, "antigravity") {
		t.Fatalf("expected initial sessions view with full agent name:\n%s", before)
	}
	for range 22 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	after := m.View(80, 20)
	if !strings.Contains(after, "▸ antigravity · sess-22") {
		t.Fatalf("expected scrolling to keep cursor '▸ antigravity · sess-22' visible:\n%s", after)
	}
	if strings.Contains(after, "sess-00") {
		t.Fatalf("expected viewport to have scrolled past sess-00:\n%s", after)
	}
}

func TestAllViewsFreshnessStatesAndEmbeddedLifecycle(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	rep := sampleReport(now)
	rep.Weeks = []usage.PeriodEntry{
		{Period: "2026-11-23", TotalCostUSD: 80.0, TotalTokens: 6_000_000, Models: []string{"claude-opus-4-6"}},
		{Period: "2026-11-30", TotalCostUSD: 40.5, TotalTokens: 4_500_000, Models: []string{"claude-sonnet-4-5"}},
	}
	rep.Months = []usage.PeriodEntry{
		{Period: "2026-11", TotalCostUSD: 95.0, TotalTokens: 8_000_000, Models: []string{"claude-opus-4-6"}},
		{Period: "2026-12", TotalCostUSD: 25.5, TotalTokens: 2_500_000, Models: []string{"claude-sonnet-4-5"}},
	}
	rep.Warnings = []string{"COPILOT_HOME accepts one directory"}

	state := usage.CacheFresh
	refreshing := false
	lastErr := ""
	setupCalls := 0

	m := New(Config{
		Mode:            ModeEmbedded,
		StateDir:        t.TempDir(),
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     []string{"default", "work"},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			snap := &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				LastError:     lastErr,
				Report:        rep,
			}
			if state != usage.CacheMiss {
				snap.UpdatedAt = now.Add(-10 * time.Minute)
				snap.LastAttemptAt = now.Add(-time.Minute)
			}
			if state == usage.CacheUnavailable {
				snap.Report.Unavailable = "ccusage not found"
			}
			return usage.CacheResult{
				State:      state,
				Snapshot:   snap,
				Refreshing: refreshing,
			}
		},
		LoadProfiles: func(_ context.Context, _ bool) ([]usage.ProfileSummary, bool) {
			return []usage.ProfileSummary{
				{Profile: "default", State: usage.CacheFresh, TotalCostUSD: 100, TotalTokens: 9_000_000},
				{Profile: "work", State: usage.CacheMiss, LastError: "timeout"},
			}, false
		},
		OnSetupPi: func() error {
			setupCalls++
			return nil
		},
	})

	m.SetSize(100, 28)
	m.SyncProfiles([]string{"default", "work", "personal"}, 5*time.Minute)
	if cmd := m.EnsureLoaded(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	_ = m.SetActive(true)

	// Overview wide (>=88 cols renders side-by-side By Agent & By Model).
	if ov := m.View(100, 28); !strings.Contains(ov, "By Agent") || !strings.Contains(ov, "By Model") {
		t.Fatalf("expected wide Overview side-by-side lists:\n%s", ov)
	}

	// Trends: Daily -> Weekly -> Monthly -> toggle Cost/Tokens + PgDn/PgUp + wheel.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	_ = m.View(100, 28)
	m, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if v := m.View(100, 28); !strings.Contains(v, "Trends: Weekly") {
		t.Fatalf("expected Weekly trends:\n%s", v)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m, _ = m.Update(tea.KeyPressMsg{Code: '$', Text: "$"})
	if v := m.View(100, 28); !strings.Contains(v, "Trends: Monthly") || !strings.Contains(v, "Tokens") {
		t.Fatalf("expected Monthly Tokens trends:\n%s", v)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})

	// Breakdown: By Agent -> By Model -> By Profile.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	_ = m.View(100, 28)
	m, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if v := m.View(100, 28); !strings.Contains(v, "Breakdown: By Model") {
		t.Fatalf("expected Breakdown By Model:\n%s", v)
	}
	var profCmd tea.Cmd
	m, profCmd = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if profCmd != nil {
		m, _ = m.Update(profCmd())
	}
	if v := m.View(100, 28); !strings.Contains(v, "Breakdown: By Profile") || !strings.Contains(v, "default") {
		t.Fatalf("expected Breakdown By Profile:\n%s", v)
	}

	// Sessions: sort cycling ('o' twice -> Tokens -> Recent) and Enter detail expand/collapse.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_ = m.View(100, 28)
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if v := m.View(100, 28); !strings.Contains(v, "Recent") || !strings.Contains(v, "Folder:") || !strings.Contains(v, "Session ID:") {
		t.Fatalf("expected Recent sort and expanded Folder/Session ID detail:\n%s", v)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Help overlay ('?' -> Esc) and Setup Pi ('s' -> 'y').
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if !strings.Contains(m.View(100, 28), "Usage Dashboard Shortcuts") {
		t.Fatal("expected help overlay")
	}
	_ = m.HandleEsc()
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	_ = m.View(100, 28)
	var setupCmd tea.Cmd
	m, setupCmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if setupCmd != nil {
		m, _ = m.Update(setupCmd())
	}
	if setupCalls != 1 {
		t.Fatalf("setupCalls = %d, want 1", setupCalls)
	}

	// Freshness states: CacheMiss (refreshing, error, disabled) + CacheUnavailable + CacheStale error.
	state = usage.CacheMiss
	refreshing = true
	if cmd := m.Invalidate(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	_ = m.View(80, 24)

	refreshing = false
	lastErr = "sqlite busy"
	if cmd := m.Invalidate(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if !strings.Contains(m.View(80, 24), "sqlite busy") {
		t.Fatal("expected CacheMiss LastError banner")
	}

	lastErr = ""
	m.SyncProfiles([]string{"default"}, 0)
	if cmd := m.Invalidate(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if !strings.Contains(m.View(80, 24), "disabled") {
		t.Fatal("expected disabled refresh message when interval=0")
	}

	state = usage.CacheUnavailable
	if cmd := m.Invalidate(); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if !strings.Contains(m.View(80, 24), "ccusage not found") {
		t.Fatal("expected CacheUnavailable banner")
	}
}

func TestTrendsHelpMouseDefaultsAndLifecycleHelpers(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	rep := sampleReport(now)
	rep.Weeks = []usage.PeriodEntry{{Period: "2026-11-24", TotalCostUSD: 80.0, TotalTokens: 5_000_000, Models: []string{"claude-opus-4-6"}}}
	rep.Months = []usage.PeriodEntry{{Period: "2026-11", TotalCostUSD: 120.5, TotalTokens: 10_000_000, Models: []string{"claude-opus-4-6"}}}
	rep.Agents = []usage.AgentEntry{{Agent: "claude", Days: 3, TotalCostUSD: 100, TotalTokens: 8_000_000, Models: []string{"claude-opus-4-6"}}}
	rep.Sessions = []usage.Session{{
		SessionID:    "sess-expand",
		Agent:        "claude",
		Project:      "/repo/aide",
		LastActivity: "2026-12-02T10:00:00Z",
		TotalCostUSD: 45.0,
		TotalTokens:  2_000_000,
		ModelBreakdowns: []usage.ModelSlice{{
			ModelName:    "claude-opus-4-6",
			InputTokens:  100_000,
			OutputTokens: 50_000,
			CacheRead:    1_850_000,
			TotalTokens:  2_000_000,
			TotalCostUSD: 45.0,
		}},
	}}

	var setupRan bool
	m := New(Config{
		Mode:            ModeStandalone,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     []string{"default", "work"},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		OnSetupPi:       func() error { setupRan = true; return nil },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     now.Add(-2 * time.Hour),
					LastAttemptAt: now.Add(-time.Minute),
					LastError:     "temporary failure on background refresh that is quite long to trigger shortError truncation",
					Report:        rep,
				},
			}
		},
		LoadProfiles: func(_ context.Context, _ bool) ([]usage.ProfileSummary, bool) {
			return []usage.ProfileSummary{
				{Profile: "default", State: usage.CacheFresh, TotalCostUSD: 90, TotalTokens: 7_000_000},
				{Profile: "work", State: usage.CacheMiss, LastError: "locked"},
			}, false
		},
	})
	m.SetSize(100, 26)
	if cmd := m.EnsureLoaded(); cmd != nil {
		msg := cmd()
		if !IsUsageMsg(msg) {
			t.Fatal("expected IsUsageMsg=true for loadDoneMsg")
		}
		m, _ = m.Update(msg)
	}
	// Overview wide (>=88 cols) renders By Agent & By Model side-by-side + preserved-cache error badge.
	ov := m.View(100, 26)
	if !strings.Contains(ov, "By Agent") || !strings.Contains(ov, "By Model") || !strings.Contains(ov, "refresh failed") {
		t.Fatalf("expected side-by-side Overview + error badge:\n%s", ov)
	}

	// Scroll Overview via j/k/PgDn/PgUp and mouse wheel.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})

	// Trends: Daily -> Weekly -> Monthly + Tokens toggle ('$').
	m, _ = m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	if tr := m.View(100, 28); !strings.Contains(tr, "Trends: Daily") || !strings.Contains(tr, "Activity Heatmap") {
		t.Fatalf("unexpected Daily Trends:\n%s", tr)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if trW := m.View(100, 28); !strings.Contains(trW, "Trends: Weekly") {
		t.Fatalf("unexpected Weekly Trends:\n%s", trW)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	m, _ = m.Update(tea.KeyPressMsg{Code: '$', Text: "$"})
	if trM := m.View(100, 28); !strings.Contains(trM, "Trends: Monthly") || !strings.Contains(trM, "Tokens") {
		t.Fatalf("unexpected Monthly Tokens Trends:\n%s", trM)
	}

	// Breakdown: Agent -> Model -> Profile ('c').
	m, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	_ = m.View(100, 28)
	m, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	if bm := m.View(100, 28); !strings.Contains(bm, "Breakdown: By Model") {
		t.Fatalf("unexpected Breakdown Model:\n%s", bm)
	}
	var profCmd tea.Cmd
	m, profCmd = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if profCmd != nil {
		pMsg := profCmd()
		if !IsUsageMsg(pMsg) {
			t.Fatal("expected IsUsageMsg=true for profilesDoneMsg")
		}
		m, _ = m.Update(pMsg)
	}
	if bp := m.View(100, 28); !strings.Contains(bp, "Breakdown: By Profile") || !strings.Contains(bp, "default") {
		t.Fatalf("unexpected Breakdown Profile:\n%s", bp)
	}

	// Sessions: sort cycling ('o') + Enter expand/collapse.
	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if sv := m.View(100, 28); !strings.Contains(sv, "/repo/aide") || !strings.Contains(sv, "in:100.0K") {
		t.Fatalf("expected expanded session drawer:\n%s", sv)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Help overlay ('?' -> Esc) and Pi setup confirmation ('s' -> 'y').
	m, _ = m.Update(tea.KeyPressMsg{Code: '?', Text: "?"})
	if hv := m.View(80, 24); !strings.Contains(hv, "Usage Dashboard Shortcuts") {
		t.Fatalf("expected help overlay:\n%s", hv)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	m, _ = m.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	_ = m.View(80, 24)
	var sCmd tea.Cmd
	m, sCmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	if sCmd != nil {
		sMsg := sCmd()
		if !IsUsageMsg(sMsg) {
			t.Fatal("expected IsUsageMsg=true for setupPiDoneMsg")
		}
		m, _ = m.Update(sMsg)
	}
	if !setupRan {
		t.Fatal("expected OnSetupPi to run")
	}

	// SyncProfiles, Invalidate, SetActive, setScope, and default loaders.
	m.SyncProfiles([]string{"default"}, 0)
	if invCmd := m.Invalidate(); invCmd == nil {
		t.Fatal("expected active Invalidate() to return reload cmd")
	}
	m, _ = m.setScope(usage.Scope{Kind: usage.ScopeProfile, Profile: "default"})

	// Default loaders with empty/temp dirs execute safely withoutccusage.
	t.Setenv("PATH", t.TempDir())
	defM := New(Config{
		Mode:            ModeEmbedded,
		StateDir:        t.TempDir(),
		ConfigDir:       t.TempDir(),
		HomeDir:         t.TempDir(),
		RefreshInterval: 0,
	})
	_ = defM.SetActive(true)
	if cmd := defM.Init(); cmd != nil {
		defM, _ = defM.Update(cmd())
	}
	_ = defM.View(80, 24)
	if pCmd := defM.loadProfilesCmd(false); pCmd != nil {
		defM, _ = defM.Update(pCmd())
	}
}

func TestIdleTickAndActivationRefreshExpiredSnapshots(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	updatedAt := now.Add(-time.Minute)
	lastAttemptAt := updatedAt
	lastErr := ""
	cost := 10.0
	loadCalls := 0

	m := New(Config{
		Mode:            ModeStandalone,
		StateDir:        t.TempDir(),
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			loadCalls++
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     updatedAt,
					LastAttemptAt: lastAttemptAt,
					LastError:     lastErr,
					Report: usage.Report{
						Scope:        scope,
						TotalCostUSD: cost,
						TotalTokens:  1000,
					},
				},
			}
		},
	})

	// 1. Initial load populates $10.00.
	m, _ = m.Update(m.Init()())
	if loadCalls != 1 {
		t.Fatalf("loadCalls = %d, want 1", loadCalls)
	}

	// 2. Idle tick before RefreshInterval elapses (age 2m <= 5m) does NOT reload.
	now = now.Add(time.Minute)
	var cmd tea.Cmd
	m, cmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if loadCalls != 1 {
		t.Fatalf("unexpected reload before TTL expiry: loadCalls=%d", loadCalls)
	}
	if cmd == nil {
		t.Fatal("expected idle tick to reschedule next idle tick")
	}

	// 3. Advance clock past RefreshInterval (age 6m > 5m) without disk mtime change:
	// idle tick MUST detect expiry and run LoadUsage.
	now = updatedAt.Add(6 * time.Minute)
	cost = 25.0
	updatedAt = now
	lastAttemptAt = now
	m, cmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected reload cmd when snapshot expired on idle tick")
	}
	m, _ = m.Update(cmd())
	if loadCalls != 2 {
		t.Fatalf("loadCalls = %d, want 2 after TTL expiry", loadCalls)
	}
	if v := m.View(80, 24); !strings.Contains(v, "$25.00") {
		t.Fatalf("expected updated $25.00 after idle-tick refresh:\n%s", v)
	}

	// 4. Failed refresh cooldown: when expired snapshot was attempted 10s ago (< 30s),
	// idle tick suppresses retry; after 30s cooldown, idle tick retries.
	updatedAt = now.Add(-10 * time.Minute)
	lastAttemptAt = now.Add(-10 * time.Second)
	lastErr = "rate limited"
	m.result.Snapshot.UpdatedAt = updatedAt
	m.result.Snapshot.LastAttemptAt = lastAttemptAt
	m, _ = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if loadCalls != 2 {
		t.Fatalf("expected cooldown to suppress reload, got loadCalls=%d", loadCalls)
	}
	now = lastAttemptAt.Add(usage.AutoRetryCooldown + time.Second)
	updatedAt = now
	lastAttemptAt = now
	lastErr = ""
	m, cmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected reload cmd once cooldown elapsed")
	}
	m, _ = m.Update(cmd())
	if loadCalls != 3 {
		t.Fatalf("loadCalls = %d, want 3 after cooldown", loadCalls)
	}

	// 5. Embedded SetActive(false) -> TTL expires -> SetActive(true) triggers reload.
	_ = m.SetActive(false)
	now = updatedAt.Add(6 * time.Minute)
	actCmd := m.SetActive(true)
	if actCmd == nil {
		t.Fatal("expected SetActive(true) to reload expired snapshot")
	}
	m, _ = m.Update(actCmd())
	if loadCalls != 4 {
		t.Fatalf("loadCalls = %d, want 4 after SetActive(true) expiry", loadCalls)
	}
}

func TestDefaultLoadProfilesDeduplicatesSpawnsCooldownAndSyncProfilesOff(t *testing.T) {
	home := t.TempDir()
	stateDir := t.TempDir()
	cfgDir := t.TempDir()
	binDir := t.TempDir()
	// Provide a stub ccusage on PATH so LoadCachedOrRefresh sees the backend installed.
	if err := os.WriteFile(filepath.Join(binDir, "ccusage"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nusage:\n  refresh_interval: 5m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	loadedCfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	cacheDir := usage.CacheDir(stateDir)
	if err := os.MkdirAll(filepath.Join(cacheDir, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	// Pre-seed fresh all.json so initial Overview load does not spawn a scope=all worker.
	fpAll, err := usage.ConfigFingerprint(usage.DefaultBackend(), loadedCfg, usage.Scope{Kind: usage.ScopeAll}, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := usage.WriteSnapshot(cacheDir, usage.CachedSnapshot{
		SchemaVersion:     usage.CacheSchemaVersion,
		Scope:             usage.Scope{Kind: usage.ScopeAll},
		ConfigFingerprint: fpAll,
		UpdatedAt:         now,
		LastAttemptAt:     now,
		Report:            usage.Report{Scope: usage.Scope{Kind: usage.ScopeAll}, TotalCostUSD: 42.0, TotalTokens: 4200},
	}); err != nil {
		t.Fatal(err)
	}

	inFlight := false
	var spawns []usage.SpawnOptions
	m := New(Config{
		Mode:            ModeStandalone,
		StateDir:        stateDir,
		ConfigDir:       cfgDir,
		HomeDir:         home,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     []string{"default", "work"},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		IsInFlight:      func(string) bool { return inFlight },
		Spawner: func(opts usage.SpawnOptions) error {
			spawns = append(spawns, opts)
			return nil
		},
	})

	m, _ = m.Update(m.Init()())
	if len(spawns) != 0 {
		t.Fatalf("expected 0 spawns for fresh all.json, got %d", len(spawns))
	}

	// 1. Navigate to Breakdown -> By Profile: spawns exactly ONE --all-profiles worker.
	m, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	var profCmd tea.Cmd
	m, profCmd = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if profCmd == nil {
		t.Fatal("expected loadProfilesCmd on pressing 'c'")
	}
	m, _ = m.Update(profCmd())
	if len(spawns) != 1 || !spawns[0].AllProfiles {
		t.Fatalf("spawns = %+v, want 1 AllProfiles spawn", spawns)
	}

	// 2. Even before the child acquires refresh.lock (inFlight=false), re-running
	// loadProfilesCmd(false) MUST NOT spawn a duplicate worker because pendingSince tracks it.
	if dupCmd := m.loadProfilesCmd(false); dupCmd != nil {
		m, _ = m.Update(dupCmd())
	}
	if len(spawns) != 1 {
		t.Fatalf("expected pending tracking to block duplicate spawn before lock acquisition, got %d spawns", len(spawns))
	}

	// 3. During 1s fast polling while worker holds refresh.lock, zero extra workers spawn.
	inFlight = true
	for range 4 {
		now = now.Add(time.Second)
		m, _ = m.Update(pollTickMsg{gen: m.gen, fast: true})
	}
	if len(spawns) != 1 {
		t.Fatalf("expected fast polling to read summaries without spawning, got %d spawns", len(spawns))
	}

	// 4. Simulate worker finishing: "default" succeeds ($42.00) and "work" records a failure.
	fpDef, err := usage.ConfigFingerprint(usage.DefaultBackend(), loadedCfg, usage.Scope{Kind: usage.ScopeProfile, Profile: "default"}, home)
	if err != nil {
		t.Fatal(err)
	}
	fpWork, err := usage.ConfigFingerprint(usage.DefaultBackend(), loadedCfg, usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}, home)
	if err != nil {
		t.Fatal(err)
	}
	if err := usage.WriteSnapshot(cacheDir, usage.CachedSnapshot{
		SchemaVersion:     usage.CacheSchemaVersion,
		Scope:             usage.Scope{Kind: usage.ScopeProfile, Profile: "default"},
		ConfigFingerprint: fpDef,
		UpdatedAt:         now,
		LastAttemptAt:     now,
		Report:            usage.Report{Scope: usage.Scope{Kind: usage.ScopeProfile, Profile: "default"}, TotalCostUSD: 42.0, TotalTokens: 4200},
	}); err != nil {
		t.Fatal(err)
	}
	workFailedAt := now
	if err := usage.WriteFailure(cacheDir, usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}, fpWork, "rate limited", workFailedAt); err != nil {
		t.Fatal(err)
	}

	inFlight = false
	now = now.Add(time.Second)
	m, _ = m.Update(pollTickMsg{gen: m.gen, fast: true})
	now = now.Add(time.Second)
	m, _ = m.Update(pollTickMsg{gen: m.gen, fast: true})
	if m.profilesRefreshing || m.refreshing {
		t.Fatalf("expected fast polling to finish after 2 unlocked ticks")
	}
	if v := m.View(100, 26); !strings.Contains(v, "$42.00") {
		t.Fatalf("expected By Profile view to pick up refreshed $42.00:\n%s", v)
	}

	// 5. Within 30s AutoRetryCooldown of "work" failure, idle tick MUST NOT respawn.
	now = workFailedAt.Add(10 * time.Second)
	m, _ = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if len(spawns) != 1 {
		t.Fatalf("expected 30s cooldown to suppress retry for failed profile, got %d spawns", len(spawns))
	}

	// Once 30s cooldown elapses, idle tick retries "work" via --all-profiles.
	now = workFailedAt.Add(usage.AutoRetryCooldown + time.Second)
	var retryCmd tea.Cmd
	m, retryCmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if retryCmd == nil {
		t.Fatal("expected retry cmd after AutoRetryCooldown elapsed")
	}
	m, _ = m.Update(retryCmd())
	if len(spawns) != 2 {
		t.Fatalf("spawns = %d, want 2 after cooldown", len(spawns))
	}

	// 6. Finding #4: Changing usage.refresh_interval to off via SyncProfiles(..., 0)
	// rebuilds default loaders so neither LoadProfiles nor LoadUsage spawns auto-workers.
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nusage:\n  refresh_interval: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.profileSpawnPending.Store(0)
	now = now.Add(10 * time.Minute)
	m.SyncProfiles([]string{"default", "work"}, 0)

	if offProfCmd := m.loadProfilesCmd(false); offProfCmd != nil {
		m, _ = m.Update(offProfCmd())
	}
	if offLoadCmd := m.reloadScope(false); offLoadCmd != nil {
		m, _ = m.Update(offLoadCmd())
	}
	if len(spawns) != 2 {
		t.Fatalf("expected 0 spawns after SyncProfiles(..., 0) set refresh_interval=off, got %d", len(spawns))
	}
}

func TestAutoRefreshPreservesScrollAndSessionCursorWhileScopeChangeResets(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	updatedAt := now
	prependTopSession := false

	buildReport := func(scope usage.Scope) usage.Report {
		days := make([]usage.PeriodEntry, 25)
		sessions := make([]usage.Session, 0, 26)
		if prependTopSession {
			sessions = append(sessions, usage.Session{
				SessionID:    "sess-top",
				Agent:        "claude",
				Project:      "/repo/new",
				LastActivity: "2026-12-02T14:29:00Z",
				TotalCostUSD: 999.0,
				TotalTokens:  999_000,
			})
		}
		for i := range 25 {
			days[i] = usage.PeriodEntry{
				Period:       fmt.Sprintf("2026-11-%02d", i+1),
				TotalCostUSD: float64(i + 1),
				TotalTokens:  int64((i + 1) * 1000),
				Models:       []string{"claude-sonnet-4-5"},
			}
			sessions = append(sessions, usage.Session{
				SessionID:    fmt.Sprintf("sess-%02d", i),
				Agent:        "claude",
				Project:      fmt.Sprintf("/repo/proj-%02d", i),
				LastActivity: fmt.Sprintf("2026-12-01T10:%02d:00Z", i),
				TotalCostUSD: float64(100 - i),
				TotalTokens:  int64((100 - i) * 1000),
				Models:       []string{"claude-sonnet-4-5"},
			})
		}
		return usage.Report{
			Scope:        scope,
			TotalCostUSD: 500.0,
			TotalTokens:  500_000,
			Days:         days,
			Sessions:     sessions,
		}
	}

	m := New(Config{
		Mode:            ModeStandalone,
		StateDir:        t.TempDir(),
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     []string{"default", "work"},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     updatedAt,
					LastAttemptAt: updatedAt,
					Report:        buildReport(scope),
				},
			}
		},
	})
	m, _ = m.Update(m.Init()())

	// 1. Trends view: scroll down so older rows are in view, then trigger automatic idle refresh.
	m, _ = m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	_ = m.View(80, 18)
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	trendsOffsetBefore := m.scrollOffset
	if trendsOffsetBefore == 0 {
		t.Fatal("expected non-zero scrollOffset on Trends after PgDown")
	}

	now = updatedAt.Add(6 * time.Minute)
	updatedAt = now
	var cmd tea.Cmd
	m, cmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected idle-tick reload cmd")
	}
	if m.scrollOffset != trendsOffsetBefore {
		t.Fatalf("reloadScope reset Trends scrollOffset immediately: got %d, want %d", m.scrollOffset, trendsOffsetBefore)
	}
	m, _ = m.Update(cmd())
	if m.scrollOffset != trendsOffsetBefore {
		t.Fatalf("loadDoneMsg lost Trends scrollOffset: got %d, want %d", m.scrollOffset, trendsOffsetBefore)
	}

	// 2. Sessions view: move down to sess-20 and expand detail, then prepend a newer top session on refresh.
	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	_ = m.View(80, 18)
	for range 20 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.sessionCursor != 20 || !m.hasExpandedSession || m.expandedSession.id != "sess-20" || m.scrollOffset == 0 {
		t.Fatalf("unexpected pre-refresh state: cursor=%d expanded=%+v scroll=%d", m.sessionCursor, m.expandedSession, m.scrollOffset)
	}

	prependTopSession = true
	now = updatedAt.Add(6 * time.Minute)
	updatedAt = now
	m, cmd = m.Update(pollTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected idle-tick reload cmd on Sessions")
	}
	if m.sessionCursor != 20 || m.scrollOffset == 0 {
		t.Fatalf("reloadScope reset Sessions position before load completed: cursor=%d scroll=%d", m.sessionCursor, m.scrollOffset)
	}
	m, _ = m.Update(cmd())
	if m.sessionCursor != 21 || !m.hasExpandedSession || m.expandedSession.id != "sess-20" {
		t.Fatalf("expected sess-20 selection & detail preserved at shifted index 21, got cursor=%d expanded=%+v", m.sessionCursor, m.expandedSession)
	}
	sessView := m.View(80, 18)
	if !strings.Contains(sessView, "▸ claude-sonnet-4-5 · sess-20") || !strings.Contains(sessView, "Folder: /repo/proj-20") {
		t.Fatalf("expected '▸ claude-sonnet-4-5 · sess-20' and expanded folder still visible after auto-refresh:\n%s", sessView)
	}

	// 3. Explicit scope change ('p') resets scrollOffset, sessionCursor, and expandedSession.
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if m.scrollOffset != 0 || m.sessionCursor != 0 || m.hasExpandedSession {
		t.Fatalf("expected scope change to reset position, got scroll=%d cursor=%d expanded=%+v", m.scrollOffset, m.sessionCursor, m.expandedSession)
	}
	if cmd != nil {
		m, _ = m.Update(cmd())
	}
}

func TestResponsiveTrendsAndHeatmap_FullWidthAndDataAware(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	noColor := true
	asciiTheme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	makeDays := func(span int) []usage.PeriodEntry {
		out := make([]usage.PeriodEntry, 0, span)
		for i := span - 1; i >= 0; i-- {
			d := now.AddDate(0, 0, -i).Format("2006-01-02")
			out = append(out, usage.PeriodEntry{
				Period:       d,
				TotalCostUSD: float64((i%7)+1) * 5.0,
				TotalTokens:  int64((i%7)+1) * 100_000,
			})
		}
		return out
	}

	// 1. dailyTrendWindow adapts to data span and viewport width (capped at 90d).
	if got := dailyTrendWindow(nil, now, 120); got != 30 {
		t.Errorf("dailyTrendWindow(empty, 120) = %d, want 30", got)
	}
	if got := dailyTrendWindow(makeDays(3), now, 120); got != 7 {
		t.Errorf("dailyTrendWindow(3d, 120) = %d, want 7 (min floor)", got)
	}
	if got := dailyTrendWindow(makeDays(28), now, 120); got != 28 {
		t.Errorf("dailyTrendWindow(28d, 120) = %d, want 28", got)
	}
	if got := dailyTrendWindow(makeDays(60), now, 160); got != 60 {
		t.Errorf("dailyTrendWindow(60d, 160) = %d, want 60", got)
	}
	if got := dailyTrendWindow(makeDays(120), now, 220); got != 90 {
		t.Errorf("dailyTrendWindow(120d, 220) = %d, want 90 (cap)", got)
	}

	// 2. RenderVBarChart scales bars to fill viewport width and preserves start/end ticks.
	for _, tc := range []struct {
		name  string
		count int
		width int
	}{
		{"1bar_64", 1, 64},
		{"3bars_100", 3, 100},
		{"14bars_100", 14, 100},
		{"30bars_120", 30, 120},
		{"60bars_160", 60, 160},
		{"90bars_190", 90, 190},
	} {
		t.Run("vbar_"+tc.name, func(t *testing.T) {
			days := makeDays(tc.count)
			labels, vals := ZeroFilledDailySeries(days, now, tc.count, true)
			rows := RenderVBarChart(asciiTheme, labels, vals, tc.width, 6, true)
			if len(rows) < 8 {
				t.Fatalf("expected >=8 rows, got %d", len(rows))
			}
			for _, r := range rows {
				if lipgloss.Width(r) > tc.width {
					t.Errorf("row exceeds width %d: len=%d %q", tc.width, lipgloss.Width(r), r)
				}
			}
			tickLine := rows[len(rows)-1]
			first := shortPeriodLabel(labels[0])
			last := shortPeriodLabel(labels[len(labels)-1])
			if !strings.Contains(tickLine, first) || !strings.Contains(tickLine, last) {
				t.Errorf("expected tick line to contain %q and %q, got %q", first, last, tickLine)
			}
			// For >=14 bars on wide viewports, x-axis should fill >=70% of available plot width.
			if tc.count >= 14 {
				xAxisW := lipgloss.Width(strings.TrimSpace(rows[6]))
				plotW := tc.width - 10
				if xAxisW < (plotW*7)/10 {
					t.Errorf("expected x-axis width %d to fill >=70%% of plotW %d", xAxisW, plotW)
				}
			}
		})
	}

	// 3. RenderCalendarHeatmap adapts week count and column stride to fill viewport.
	for _, tc := range []struct {
		name     string
		spanDays int
		width    int
		minFill  int
	}{
		{"5w_110", 30, 110, 85},
		{"20w_120", 140, 120, 95},
		{"52w_140", 360, 140, 100},
		{"narrow_64", 30, 64, 50},
	} {
		t.Run("heatmap_"+tc.name, func(t *testing.T) {
			hm := RenderCalendarHeatmap(asciiTheme, makeDays(tc.spanDays), now, tc.width, true)
			if len(hm) != 9 {
				t.Fatalf("expected 9 heatmap lines, got %d", len(hm))
			}
			for _, line := range hm {
				if lipgloss.Width(line) > tc.width {
					t.Errorf("heatmap line exceeds width %d: len=%d %q", tc.width, lipgloss.Width(line), line)
				}
			}
			// Monday row (index 2) should span at least minFill chars.
			monW := lipgloss.Width(hm[2])
			if monW < tc.minFill {
				t.Errorf("expected Mon row width %d >= %d (width=%d): %q", monW, tc.minFill, tc.width, hm[2])
			}
		})
	}
}

func TestGroupedSessions_FoldersTitlesFallbackSortAndFilter(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 3, 18, 0, 0, 0, time.Local)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	home := "/Users/dev"

	rep := usage.Report{
		Scope: usage.Scope{Kind: usage.ScopeAll},
		Sessions: []usage.Session{
			{
				SessionID:    "11111111-aaaa-bbbb-cccc-111111111111",
				Agent:        "claude",
				Project:      "/Users/dev/src/aide",
				Title:        "Responsive usage charts",
				LastActivity: "2026-12-03T12:00:00Z",
				Models:       []string{"claude-opus-5-5"},
				TotalCostUSD: 18.0,
				TotalTokens:  5_000_000,
			},
			{
				SessionID:    "22222222-aaaa-bbbb-cccc-222222222222",
				Agent:        "codex",
				Project:      "/Users/dev/src/aide",
				Title:        "Fix sandbox guard",
				LastActivity: "2026-12-02T10:00:00Z",
				Models:       []string{"gpt-5-codex"},
				TotalCostUSD: 12.0,
				TotalTokens:  9_000_000,
			},
			{
				SessionID:    "33333333-aaaa-bbbb-cccc-333333333333",
				Agent:        "claude",
				Project:      "/Users/dev/nixos-config",
				Title:        "Update flake inputs",
				LastActivity: "2026-12-03T17:30:00Z",
				Models:       []string{"claude-sonnet-5-5"},
				TotalCostUSD: 5.0,
				TotalTokens:  2_000_000,
			},
			{
				SessionID:    "44444444-aaaa-bbbb-cccc-444444444444",
				Agent:        "antigravity",
				Project:      "",
				Title:        "",
				LastActivity: "2026-12-01T08:00:00Z",
				Models:       []string{"gemini-4-pro"},
				TotalCostUSD: 3.0,
				TotalTokens:  1_000_000,
			},
		},
	}

	m := New(Config{
		Mode:            ModeStandalone,
		Theme:           th,
		HomeDir:         home,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     now,
					Report:        rep,
				},
			}
		},
	})
	m, _ = m.Update(m.Init()())
	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})

	// 1. Default Cost sort: ~/src/aide ($30, 2 sessions) first, then ~/nixos-config ($5), then (other / no folder) ($3).
	view := m.View(110, 28)
	for _, want := range []string{
		"~/src/aide", "(2 sessions)", "$30.00",
		"Responsive usage charts", "Fix sandbox guard",
		"~/nixos-config", "(1 session)", "Update flake inputs",
		ungroupedFolderLabel, "gemini-4-pro · 44444444",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("expected %q in grouped sessions view:\n%s", want, view)
		}
	}
	if strings.Index(view, "~/src/aide") > strings.Index(view, "~/nixos-config") {
		t.Errorf("expected ~/src/aide ($30) before ~/nixos-config ($5):\n%s", view)
	}

	// 2. Cycle to Recent sort ('o' twice): ~/nixos-config (17:30Z) should move ahead of ~/src/aide (12:00Z).
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	recentView := m.View(110, 28)
	if strings.Index(recentView, "~/nixos-config") > strings.Index(recentView, "~/src/aide") {
		t.Errorf("expected ~/nixos-config before ~/src/aide under Recent sort:\n%s", recentView)
	}

	// 3. Filter by folder name ('nixos') leaves only the matching folder and session.
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	for _, r := range "nixos" {
		m, _ = m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	filtered := m.View(110, 28)
	if !strings.Contains(filtered, "Update flake inputs") || strings.Contains(filtered, "Responsive usage charts") {
		t.Errorf("expected folder filter 'nixos' to match only nixos-config:\n%s", filtered)
	}

	// 4. Enter expands Folder + raw Session ID drawer.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	expanded := m.View(110, 28)
	if !strings.Contains(expanded, "Folder: /Users/dev/nixos-config") || !strings.Contains(expanded, "Session ID: 33333333-aaaa-bbbb-cccc-333333333333") {
		t.Errorf("expected expanded Folder and raw Session ID:\n%s", expanded)
	}

	// 5. Wide CJK titles pad by terminal display width so COST, TOKENS, and LAST ACTIVITY stay visible.
	wideRep := usage.Report{
		Scope: usage.Scope{Kind: usage.ScopeAll},
		Sessions: []usage.Session{
			{
				SessionID:    "wide-cjk-1",
				Agent:        "claude",
				Project:      "/Users/dev/aide",
				Title:        strings.Repeat("汉", 27), // 27 runes = 54 terminal columns
				LastActivity: "2026-12-03T12:00:00Z",
				TotalCostUSD: 42.50,
				TotalTokens:  8_400_000,
			},
		},
	}
	wm := New(Config{
		Mode:            ModeStandalone,
		Theme:           th,
		HomeDir:         home,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     now,
					Report:        wideRep,
				},
			}
		},
	})
	wm, _ = wm.Update(wm.Init()())
	wm, _ = wm.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	wideView := wm.View(110, 20)
	for _, want := range []string{"$42.50", "8.4M", "2026-12-03"} {
		if !strings.Contains(wideView, want) {
			t.Errorf("wide CJK title hid column %q at 110 cols:\n%s", want, wideView)
		}
	}
}

func TestSessionsFilterPasteAndStandaloneView(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	rep := sampleReport(now)
	noColor := true
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	m := New(Config{
		Mode:            ModeStandalone,
		Theme:           theme,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     []string{"default", "work"},
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			r := rep
			r.Scope = scope
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     now.Add(-time.Minute),
					Report:        r,
				},
			}
		},
	})
	m.SetSize(100, 28)
	m, _ = m.Update(m.Init()())

	// Standalone wrapper returns a BubbleTea v2 tea.View with alt-screen & cell-motion mouse.
	w := standaloneWrapper{model: m}
	v := w.View()
	if !v.AltScreen {
		t.Fatal("expected standaloneWrapper.View() to enable AltScreen")
	}
	if v.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("expected MouseModeCellMotion, got %v", v.MouseMode)
	}
	if !strings.Contains(v.Content, "All Profiles") || !strings.Contains(v.Content, "$120.50") {
		t.Fatalf("expected rendered usage view content, got:\n%s", v.Content)
	}

	// Switch to Sessions, move cursor to row 1, then paste into filter mode.
	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	if m.sessionCursor != 1 {
		t.Fatalf("expected sessionCursor=1 before filter paste, got %d", m.sessionCursor)
	}

	// Paste while NOT filtering is ignored.
	m, _ = m.Update(tea.PasteMsg{Content: "codex"})
	if m.filterQuery != "" {
		t.Fatalf("expected PasteMsg outside filter mode to be ignored, got %q", m.filterQuery)
	}

	// Enter filter mode and paste "codex": updates filterQuery, resets sessionCursor, filters sessions.
	m, _ = m.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	m, _ = m.Update(tea.PasteMsg{Content: "codex"})
	if m.filterQuery != "codex" {
		t.Fatalf("expected filterQuery=%q after PasteMsg, got %q", "codex", m.filterQuery)
	}
	if m.sessionCursor != 0 {
		t.Fatalf("expected sessionCursor reset to 0 after PasteMsg, got %d", m.sessionCursor)
	}
	filtered := m.filteredSortedSessions()
	if len(filtered) != 1 || filtered[0].Agent != "codex" {
		t.Fatalf("expected 1 filtered codex session after PasteMsg, got %+v", filtered)
	}

	// Mouse click outside any zone is handled cleanly without panic.
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m, _ = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: 0, Y: 0})
}

func assertBalancedZoneMarkers(t *testing.T, label, rawView string) {
	t.Helper()
	zoneMarkerRE := regexp.MustCompile(`\x1b\[(\d+)z`)
	counts := make(map[string]int)
	for _, m := range zoneMarkerRE.FindAllStringSubmatch(rawView, -1) {
		counts[m[1]]++
	}
	for id, n := range counts {
		if n%2 != 0 {
			t.Fatalf("%s has unbalanced zone marker id=%s (count=%d)", label, id, n)
		}
	}
}

func TestRenderScopePillsNarrowNoUnclosedZoneMarkers(t *testing.T) {
	zoneMarkerRE := regexp.MustCompile(`\x1b\[[0-9]+z`)
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	rep := sampleReport(now)

	longProfiles := []string{
		"default-engineering-workspace",
		"production-incident-response",
		"personal-sandbox-environment",
		"staging-release-verification",
	}

	for _, scope := range []usage.Scope{
		{Kind: usage.ScopeAll},
		{Kind: usage.ScopeProfile, Profile: longProfiles[1]},
	} {
		m := New(Config{
			Mode:            ModeStandalone,
			InitialScope:    scope,
			ProfileList:     longProfiles,
			RefreshInterval: 5 * time.Minute,
			Now:             func() time.Time { return now },
			LoadUsage: func(_ context.Context, sc usage.Scope, _ bool) usage.CacheResult {
				return usage.CacheResult{
					State: usage.CacheFresh,
					Snapshot: &usage.CachedSnapshot{
						SchemaVersion: usage.CacheSchemaVersion,
						Scope:         sc,
						UpdatedAt:     now,
						Report:        rep,
					},
				}
			},
		})
		m.SetSize(30, 14)
		if cmd := m.EnsureLoaded(); cmd != nil {
			m, _ = m.Update(cmd())
		}

		rawPills := m.renderScopePills(30)
		assertBalancedZoneMarkers(t, "renderScopePills(30)", rawPills)
		scannedPills := zone.Scan(rawPills)
		if zoneMarkerRE.MatchString(scannedPills) {
			t.Fatalf("renderScopePills(30) scope=%+v leaked unclosed zone marker: %q", scope, zoneMarkerRE.FindAllString(scannedPills, -1))
		}
		if lipgloss.Width(scannedPills) > 30 {
			t.Fatalf("renderScopePills(30) scope=%+v exceeded width 30: got %d (%q)", scope, lipgloss.Width(scannedPills), scannedPills)
		}

		rawView := m.View(30, 14)
		assertBalancedZoneMarkers(t, "View(30, 14)", rawView)
		scannedView := zone.Scan(rawView)
		if zoneMarkerRE.MatchString(scannedView) {
			t.Fatalf("View(30, 14) scope=%+v leaked unclosed zone marker: %q", scope, zoneMarkerRE.FindAllString(scannedView, -1))
		}
	}
}

func TestUsageViewHideHeaderAndSparklineWrap(t *testing.T) {
	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.Local)
	rep := sampleReport(now)
	rep.Days = append(rep.Days, usage.PeriodEntry{
		Period:       now.Format("2006-01-02"),
		TotalCostUSD: 205.90,
		TotalTokens:  4_000_000,
	})
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	m := New(Config{
		Mode:                 ModeEmbedded,
		Theme:                th,
		HideHeader:           true,
		SubTabBracketsOnly:   true,
		DisableProfileSwitch: true,
		InitialScope:         usage.Scope{Kind: usage.ScopeProfile, Profile: "default"},
		ProfileList:          []string{"default"},
		Now:                  func() time.Time { return now },
		LoadUsage: func(_ context.Context, sc usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         sc,
					UpdatedAt:     now.Add(-3 * time.Minute),
					Report:        rep,
				},
			}
		},
	})
	m.SetSize(52, 24)
	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}

	view := zone.Scan(m.View(52, 24))
	if strings.Contains(view, "Usage & Spend") {
		t.Fatalf("HideHeader=true should suppress 'Usage & Spend':\n%s", view)
	}
	if !strings.Contains(view, "Updated @") {
		t.Fatalf("HideHeader=true should preserve freshness status:\n%s", view)
	}
	if !strings.Contains(view, "peak $") || !strings.Contains(view, "avg $") || strings.Contains(view, "peak $205.90 (12-02) ·...") {
		t.Fatalf("expected wrapped 14d Spend peak/avg summary without truncation:\n%s", view)
	}
}

func TestRenderVBarChart_NilAndShortLabelsWithWideValues(t *testing.T) {
	t.Parallel()

	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})
	vals := make([]float64, 60)
	for i := range vals {
		vals[i] = float64(i + 1)
	}

	rows := RenderVBarChart(th, nil, vals, 40, 6, true)
	if len(rows) < 6 {
		t.Fatalf("expected vertical bar chart rows with nil labels, got %d", len(rows))
	}
	rowsShort := RenderVBarChart(th, []string{"2026-11-01", "2026-11-02"}, vals, 40, 6, true)
	if len(rowsShort) < 6 {
		t.Fatalf("expected vertical bar chart rows with len(labels) <= startIdx, got %d", len(rowsShort))
	}
}
