package usageview

import (
	"context"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
)

func newSPATestModel(t *testing.T, subBracketsOnly, disableProfSwitch bool, initial usage.Scope) Model {
	t.Helper()
	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	rep := sampleReport(now)
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	m := New(Config{
		Mode:                 ModeEmbedded,
		Theme:                th,
		InitialScope:         initial,
		ProfileList:          []string{"default", "work", "personal"},
		RefreshInterval:      5 * time.Minute,
		SubTabBracketsOnly:   subBracketsOnly,
		DisableProfileSwitch: disableProfSwitch,
		Now:                  func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			r := rep
			r.Scope = scope
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: 1,
					Scope:         scope,
					UpdatedAt:     now.Add(-time.Minute),
					Report:        r,
				},
			}
		},
		LoadProfiles: func(_ context.Context, _ bool) ([]usage.ProfileSummary, bool) {
			return []usage.ProfileSummary{
				{Profile: "default", State: usage.CacheFresh, TotalCostUSD: 30, TotalTokens: 1_000_000},
				{Profile: "work", State: usage.CacheFresh, TotalCostUSD: 90, TotalTokens: 9_000_000},
			}, false
		},
	})
	m.SetSize(120, 36)
	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}
	return m
}

func waitZoneBounds(t *testing.T, id string) *zone.ZoneInfo {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		z := zone.Get(id)
		if !z.IsZero() {
			return z
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for bubblezone %q", id)
	return nil
}

func TestModel_ModeEmbeddedQuickMenuUnchanged(t *testing.T) {
	t.Parallel()
	m := newSPATestModel(t, false, false, usage.Scope{Kind: usage.ScopeAll})

	// Quick Menu Tab 3 keeps h/l/left/right sub-tab switching.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if m.ActiveView() != ViewTrends {
		t.Fatalf("ModeEmbedded 'l' -> view=%v, want ViewTrends", m.ActiveView())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if m.ActiveView() != ViewOverview {
		t.Fatalf("ModeEmbedded 'h' -> view=%v, want ViewOverview", m.ActiveView())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if m.ActiveView() != ViewTrends {
		t.Fatalf("ModeEmbedded Right -> view=%v, want ViewTrends", m.ActiveView())
	}

	// Quick Menu Tab 3 keeps lowercase 'w' for Weekly trend and ignores 'W'.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'W', Text: "W"})
	if m.granularity != GranularityDaily {
		t.Fatalf("ModeEmbedded 'W' unexpectedly changed granularity to %v", m.granularity)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if m.granularity != GranularityWeekly {
		t.Fatalf("ModeEmbedded 'w' -> granularity=%v, want GranularityWeekly", m.granularity)
	}

	// Quick Menu Tab 3 keeps 'p' for cycling profile scope.
	var cmd tea.Cmd
	m, cmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if m.Scope().Kind != usage.ScopeProfile || m.Scope().Profile != "default" || cmd == nil {
		t.Fatalf("ModeEmbedded 'p' -> scope=%+v cmd=%v, want default profile + reload cmd", m.Scope(), cmd)
	}
}

func TestModel_SPASubTabBracketsOnlyAndDisableProfileSwitch(t *testing.T) {
	m := newSPATestModel(t, true, true, usage.Scope{Kind: usage.ScopeProfile, Profile: "work"})

	initView := m.View(120, 36)
	for _, want := range []string{"([/] or click)", "(P:toggle All Profiles)", "P:scope", "[/]:view"} {
		if !strings.Contains(initView, want) {
			t.Fatalf("SPA usage view missing %q:\n%s", want, initView)
		}
	}
	for _, unwanted := range []string{"h/l:view", "p:scope", "(p / click)"} {
		if strings.Contains(initView, unwanted) {
			t.Fatalf("SPA usage view unexpectedly contains %q:\n%s", unwanted, initView)
		}
	}

	// h/l and left/right MUST NOT switch sub-views when SubTabBracketsOnly is true.
	for _, k := range []tea.KeyPressMsg{
		{Code: 'l', Text: "l"},
		{Code: 'h', Text: "h"},
		{Code: tea.KeyRight},
		{Code: tea.KeyLeft},
	} {
		var cmd tea.Cmd
		m, cmd = m.Update(k)
		if m.ActiveView() != ViewOverview || cmd != nil {
			t.Fatalf("SubTabBracketsOnly key %q changed view=%v or returned cmd=%v", k.String(), m.ActiveView(), cmd)
		}
	}

	// '[' and ']' switch sub-views cleanly.
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if m.ActiveView() != ViewTrends {
		t.Fatalf("']' -> view=%v, want ViewTrends", m.ActiveView())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	if m.ActiveView() != ViewOverview {
		t.Fatalf("'[' -> view=%v, want ViewOverview", m.ActiveView())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if m.ActiveView() != ViewTrends {
		t.Fatalf("']' -> view=%v, want ViewTrends", m.ActiveView())
	}

	// Lowercase 'w' MUST NOT switch to Weekly (reserved for SPA Review & Save); uppercase 'W' switches to Weekly.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if m.granularity != GranularityDaily {
		t.Fatalf("SubTabBracketsOnly lowercase 'w' changed granularity to %v", m.granularity)
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'W', Text: "W"})
	if m.granularity != GranularityWeekly {
		t.Fatalf("SubTabBracketsOnly uppercase 'W' -> granularity=%v, want GranularityWeekly", m.granularity)
	}
	trendsView := m.View(120, 36)
	if !strings.Contains(trendsView, "W:weekly") || !strings.Contains(trendsView, "d/W/m") {
		t.Fatalf("SPA trends view missing W:weekly / d/W/m hints:\n%s", trendsView)
	}

	// DisableProfileSwitch: 'p' is NOT intercepted by usageview.
	var pCmd tea.Cmd
	m, pCmd = m.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if pCmd != nil || m.Scope() != (usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}) {
		t.Fatalf("DisableProfileSwitch 'p' intercepted: scope=%+v cmd=%v", m.Scope(), pCmd)
	}

	// Breakdown 'c' notice tells user to click All Profiles instead of press p.
	m, _ = m.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if m.ActiveView() != ViewBreakdown {
		t.Fatalf("expected ViewBreakdown, got %v", m.ActiveView())
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if !strings.Contains(m.infoMsg, "All Profiles") || strings.Contains(m.infoMsg, "press p") {
		t.Fatalf("unexpected infoMsg on Breakdown 'c': %q", m.infoMsg)
	}

	// Clicking All Profiles pill toggles between All Profiles and active profile ("work").
	_ = zone.Scan(m.View(120, 36))
	allZone := waitZoneBounds(t, m.zonePrefix+"scope-all")
	var clickCmd tea.Cmd
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: allZone.StartX, Y: allZone.StartY})
	if m.Scope().Kind != usage.ScopeAll || clickCmd == nil {
		t.Fatalf("clicking All Profiles pill -> scope=%+v cmd=%v, want ScopeAll", m.Scope(), clickCmd)
	}
	m, _ = m.Update(clickCmd())

	// Inactive profile pills ("default", "personal") are hidden when DisableProfileSwitch is true,
	// and clicking the active profile pill ("work") switches back to it cleanly.
	scopeView := m.View(120, 36)
	scopeLine := ""
	for _, l := range strings.Split(scopeView, "\n") {
		if strings.Contains(l, "Scope:") {
			scopeLine = l
			break
		}
	}
	if strings.Contains(scopeLine, "personal") || strings.Contains(scopeLine, "default") {
		t.Fatalf("DisableProfileSwitch Scope bar should not render unselectable profiles: %q", scopeLine)
	}
	zone.Clear(m.zonePrefix + "scope-active")
	_ = zone.Scan(scopeView)
	activeProfZone := waitZoneBounds(t, m.zonePrefix+"scope-active")
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: activeProfZone.StartX, Y: activeProfZone.StartY})
	if m.Scope() != (usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}) || clickCmd == nil {
		t.Fatalf("clicking active profile pill -> scope=%+v, want work", m.Scope())
	}
	m, _ = m.Update(clickCmd())

	// Clicking All Profiles pill again toggles back to All Profiles.
	zone.Clear(m.zonePrefix + "scope-all")
	_ = zone.Scan(m.View(120, 36))
	allZone = waitZoneBounds(t, m.zonePrefix+"scope-all")
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: allZone.StartX, Y: allZone.StartY})
	if m.Scope().Kind != usage.ScopeAll || clickCmd == nil {
		t.Fatalf("clicking All Profiles pill -> scope=%+v, want ScopeAll", m.Scope())
	}
	m, _ = m.Update(clickCmd())
	// Clicking All Profiles once more toggles back to last profile ("work").
	zone.Clear(m.zonePrefix + "scope-all")
	_ = zone.Scan(m.View(120, 36))
	allZone = waitZoneBounds(t, m.zonePrefix+"scope-all")
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: allZone.StartX, Y: allZone.StartY})
	if m.Scope() != (usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}) || clickCmd == nil {
		t.Fatalf("second click on All Profiles pill -> scope=%+v, want work", m.Scope())
	}
	m, _ = m.Update(clickCmd())

	// Parent SPA global Profile Switcher updates scope cleanly via SetScope.
	if cmd := m.SetScope(usage.Scope{Kind: usage.ScopeProfile, Profile: "personal"}); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if m.Scope() != (usage.Scope{Kind: usage.ScopeProfile, Profile: "personal"}) {
		t.Fatalf("SetScope(personal) -> %+v", m.Scope())
	}
}

func TestModel_SanitizesCSIAndOSCSequencesInView(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 14, 0, 0, 0, time.Local)
	osc := "\x1b]52;c;cHduZWQ=\x07"
	csi := "\x1b[2J"
	noColor := true
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	makeModel := func(state usage.CacheState) Model {
		rep := usage.Report{
			Scope:           usage.Scope{Kind: usage.ScopeAll},
			TotalCostUSD:    42.0,
			TotalTokens:     1000,
			ByAgentIncluded: true,
			Warnings:        []string{"warn" + osc + csi},
			Days: []usage.PeriodEntry{
				{Period: "2026-12-02" + csi, TotalCostUSD: 42.0, TotalTokens: 1000, Models: []string{"m-day" + osc}},
			},
			Weeks: []usage.PeriodEntry{
				{Period: "2026-W49" + osc, TotalCostUSD: 42.0, TotalTokens: 1000, Models: []string{"m-wk" + csi}},
			},
			Agents: []usage.AgentEntry{
				{Agent: "ag" + osc, Days: 1, TotalCostUSD: 42.0, TotalTokens: 1000, Models: []string{"m-ag" + csi}},
			},
			Models: []usage.ModelEntry{
				{Model: "mod" + osc + csi, Days: 1, TotalCostUSD: 42.0, TotalTokens: 1000},
			},
			Sessions: []usage.Session{
				{
					SessionID:       "sess" + osc + csi,
					Agent:           "claude" + csi,
					Project:         "/tmp/proj" + osc,
					LastActivity:    "bad-ts" + csi,
					Models:          []string{"mod-list" + osc},
					TotalCostUSD:    42.0,
					TotalTokens:     1000,
					ModelBreakdowns: []usage.ModelSlice{{ModelName: "mb" + osc + csi, TotalCostUSD: 42.0}},
				},
			},
		}
		m := New(Config{
			Mode:            ModeStandalone,
			Theme:           th,
			InitialScope:    usage.Scope{Kind: usage.ScopeAll},
			ProfileList:     []string{"default" + csi},
			RefreshInterval: 5 * time.Minute,
			Now:             func() time.Time { return now },
			LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
				return usage.CacheResult{
					State: state,
					Snapshot: &usage.CachedSnapshot{
						SchemaVersion: usage.CacheSchemaVersion,
						Scope:         scope,
						UpdatedAt:     now.Add(-time.Minute),
						LastError:     "boom" + osc + csi,
						Report:        rep,
					},
				}
			},
			LoadProfiles: func(_ context.Context, _ bool) ([]usage.ProfileSummary, bool) {
				return []usage.ProfileSummary{
					{Profile: "prof" + osc, State: usage.CacheMiss, LastError: "fail" + csi},
					{Profile: "okprof" + csi, State: usage.CacheFresh, TotalCostUSD: 10, TotalTokens: 100},
				}, false
			},
		})
		m.SetSize(120, 36)
		m, _ = m.Update(m.Init()())
		return m
	}

	sgrRE := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	assertClean := func(label, out string) {
		t.Helper()
		stripped := sgrRE.ReplaceAllString(zone.Scan(out), "")
		for _, bad := range []string{"\x1b", "\x07", "\r", osc, csi} {
			if strings.Contains(stripped, bad) {
				t.Fatalf("%s leaked terminal control sequence %q:\n%q", label, bad, out)
			}
		}
	}

	// 1. CacheMiss LastError in both header badge and body banner.
	miss := makeModel(usage.CacheMiss)
	assertClean("CacheMiss", miss.View(120, 36))

	// 2. CacheFresh across Overview, Trends (Daily + Weekly), Breakdown (Agent, Model, Profile), Sessions (including expanded drawer).
	m := makeModel(usage.CacheFresh)
	assertClean("Overview", m.View(120, 36))

	m, _ = m.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	assertClean("TrendsDaily", m.View(120, 36))
	m, _ = m.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	assertClean("TrendsWeekly", m.View(120, 36))

	m, _ = m.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	assertClean("BreakdownAgent", m.View(120, 36))
	m, _ = m.Update(tea.KeyPressMsg{Code: 'm', Text: "m"})
	assertClean("BreakdownModel", m.View(120, 36))
	var profCmd tea.Cmd
	m, profCmd = m.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})
	if profCmd != nil {
		m, _ = m.Update(profCmd())
	}
	assertClean("BreakdownProfile", m.View(120, 36))

	m, _ = m.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // expand session detail
	assertClean("SessionsExpanded", m.View(120, 36))
}

func TestModel_SetHostProfilePreservedInAllProfilesMode(t *testing.T) {
	t.Parallel()
	m := newSPATestModel(t, true, true, usage.Scope{Kind: usage.ScopeProfile, Profile: "work"})

	// Toggle to All Profiles, then switch host profile to "default" and sync profiles.
	m, _ = m.Update(tea.KeyPressMsg{Code: 'P', Text: "P"})
	if m.Scope().Kind != usage.ScopeAll {
		t.Fatalf("expected ScopeAll after P, got %+v", m.Scope())
	}
	m.SetHostProfile("default")
	m.SyncProfiles([]string{"default", "work", "personal"}, 5*time.Minute)

	scopeLine := ""
	for _, l := range strings.Split(m.View(120, 36), "\n") {
		if strings.Contains(l, "Scope:") {
			scopeLine = l
			break
		}
	}
	if !strings.Contains(scopeLine, "default") || strings.Contains(scopeLine, "work") {
		t.Fatalf("expected Scope bar to show SetHostProfile('default') and drop stale 'work': %q", scopeLine)
	}
}

func TestUsageView_StandaloneLogoResponsiveAndEmbeddedHidden(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	newModel := func(mode Mode, noColor bool) Model {
		m := New(Config{
			Mode:  mode,
			Theme: tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}),
			Now:   func() time.Time { return now },
		})
		return m
	}

	// Standalone 80x24 shows half-block logo; 40x12 hides it.
	standalone := newModel(ModeStandalone, false)
	if out := standalone.View(80, 24); !strings.Contains(out, "▄▀█ █ █▀▄ █▀▀") {
		t.Fatalf("standalone 80x24 missing logo:\n%s", out)
	}
	if out := standalone.View(40, 12); strings.Contains(out, "▄▀█") {
		t.Fatalf("standalone 40x12 unexpectedly rendered logo:\n%s", out)
	}

	// Standalone NO_COLOR uses ASCII fallback with zero Unicode block chars or SGR colors.
	sgrColorRE := regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	noColor := newModel(ModeStandalone, true)
	outNC := noColor.View(80, 24)
	if sgrColorRE.MatchString(outNC) {
		t.Fatalf("standalone NO_COLOR 80x24 emitted SGR color escapes: %q", outNC)
	}
	if !strings.Contains(outNC, `/__\ | (_| (/_`) || strings.Contains(outNC, "▄▀█") {
		t.Fatalf("standalone NO_COLOR 80x24 unexpected logo:\n%s", outNC)
	}

	// Embedded mode (inside aide config / Ctrl+] modal) never duplicates the logo.
	embedded := newModel(ModeEmbedded, false)
	if out := embedded.View(120, 34); strings.Contains(out, "▄▀█") {
		t.Fatalf("embedded usageview unexpectedly rendered logo:\n%s", out)
	}
}
