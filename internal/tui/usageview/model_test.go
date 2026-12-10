package usageview

import (
	"context"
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
	_ = zone.Scan(scopeView)
	activeProfZone := waitZoneBounds(t, m.zonePrefix+"scope-active")
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: activeProfZone.StartX, Y: activeProfZone.StartY})
	if m.Scope() != (usage.Scope{Kind: usage.ScopeProfile, Profile: "work"}) || clickCmd == nil {
		t.Fatalf("clicking active profile pill -> scope=%+v, want work", m.Scope())
	}
	m, _ = m.Update(clickCmd())

	// Clicking All Profiles pill again toggles back to All Profiles.
	_ = zone.Scan(m.View(120, 36))
	allZone = waitZoneBounds(t, m.zonePrefix+"scope-all")
	m, clickCmd = m.Update(tea.MouseClickMsg{Button: tea.MouseLeft, X: allZone.StartX, Y: allZone.StartY})
	if m.Scope().Kind != usage.ScopeAll || clickCmd == nil {
		t.Fatalf("clicking All Profiles pill -> scope=%+v, want ScopeAll", m.Scope())
	}
	m, _ = m.Update(clickCmd())
	// Clicking All Profiles once more toggles back to last profile ("work").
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
