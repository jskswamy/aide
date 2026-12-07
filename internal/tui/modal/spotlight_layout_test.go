package modal_test

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/modal"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestSpotlightQuickMenu_HeadingRailSubheadingsAndColors(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	home := t.TempDir()
	longPath := filepath.Join(home, "workspace", "organizations", "acme-cloud", "services", "payments-ledger-api-repository")
	longURL := "https://internal-llm-gateway.staging.platform.example.com/v1/anthropic/messages"

	req := testModalRequest(home)
	req.SessionState.Profile = "work"
	req.SessionState.Harness = "claude"
	req.Staged = &session.ChangeSet{WithCaps: []string{"k8s"}}
	req.CapabilityRegistry = map[string]capability.Capability{
		"k8s": capability.Builtins()["k8s"],
		"long-cap": {
			Name:        "long-cap",
			Description: "Extended sandbox capability providing access to distributed tracing endpoints and staging artifacts.",
			Readable:    []string{longPath},
		},
	}
	req.Deps.Inspect.Available.Capabilities = []sessionctl.CapabilitySummary{
		{Name: "k8s", Description: "Kubernetes CLI and cluster config"},
		{Name: "long-cap", Description: "Extended sandbox capability providing access to distributed tracing endpoints and staging artifacts.", ReadablePaths: []string{longPath}},
	}
	req.Deps.Inspect.Effective.ReadablePaths = []string{longPath}
	req.Deps.Inspect.Effective.EnvNames = []string{
		"TRACE_COLLECTOR_ENDPOINT_PRIMARY",
		"TRACE_COLLECTOR_ENDPOINT_SECONDARY",
		"STAGING_LEDGER_SERVICE_BUCKET",
	}
	req.Deps.Inspect.Effective.SecretRefNames = []string{"STAGING_GATEWAY_TOKEN"}
	req.Deps.Inspect.Available.Gateways = []sessionctl.GatewaySummary{
		{Name: "gw-long", Kind: "gateway", URL: longURL, Harnesses: []string{"claude", "codex"}, Active: true},
	}
	req.Deps.Sessions.SelfPID = 4242
	req.Deps.Sessions.Discover = func(_ string) ([]sessionctl.Meta, error) {
		return []sessionctl.Meta{
			{
				SchemaVersion: 1,
				PID:           4242,
				Harness:       "claude",
				Profile:       "work",
				CWD:           longPath,
				Panes:         sessionctl.Panes{TmuxPane: "%1", WeztermPane: "wez-12"},
			},
		}, nil
	}

	for _, sz := range [][2]int{{80, 24}, {110, 34}} {
		req.Cols = sz[0]
		req.Rows = sz[1]
		m := modal.NewModel(req)
		if cmd := m.Init(); cmd != nil {
			executeBatch(t, &m, cmd())
		}

		// Tab 1: HeadingBar, NavRail with badges, SubheadingBar, full long capability desc & path.
		raw1 := m.View().Content
		assertBalancedANSI(t, fmt.Sprintf("Tab1-%dx%d", sz[0], sz[1]), raw1)
		assertBalancedZoneMarkers(t, fmt.Sprintf("Tab1-%dx%d", sz[0], sz[1]), raw1)
		v1 := stripModalANSI(raw1)
		for _, want := range []string{
			"aide · work (claude)",
			"[O] Full Settings",
			"1 Tools & Folders",
			"!1",
			"●1",
			"2 Agent",
			"3 Usage",
			"4 Sessions",
			"Active Tools",
		} {
			if !strings.Contains(v1, want) {
				t.Fatalf("%dx%d Tab 1 missing %q:\n%s", sz[0], sz[1], want, v1)
			}
		}
		if sz[0] >= 110 && !strings.Contains(v1, "2 Agent & Provider") {
			t.Fatalf("110x34 Tab 1 missing full '2 Agent & Provider' rail item:\n%s", v1)
		}
		if strings.Contains(v1, "...") {
			t.Fatalf("%dx%d Tab 1 unexpectedly truncated with '...':\n%s", sz[0], sz[1], v1)
		}

		// Press Down to select long-cap -> wrapped detail card shows full description without '...'.
		var tm tea.Model = m
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		vLongCap := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"distributed", "tracing", "staging", "artifacts."} {
			if !strings.Contains(vLongCap, want) {
				t.Fatalf("%dx%d Tab 1 long-cap detail missing %q:\n%s", sz[0], sz[1], want, vLongCap)
			}
		}
		if strings.Contains(vLongCap, "...") {
			t.Fatalf("%dx%d Tab 1 long-cap detail truncated with '...':\n%s", sz[0], sz[1], vLongCap)
		}

		// Tab 1 Paths: long path tail preserved cleanly across wrapped lines without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
		vPaths := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"Session Folders", "payments-ledger-api-", "repository"} {
			if !strings.Contains(vPaths, want) {
				t.Fatalf("%dx%d Tab 1 Paths missing %q:\n%s", sz[0], sz[1], want, vPaths)
			}
		}
		if strings.Contains(vPaths, "...") {
			t.Fatalf("%dx%d Tab 1 Paths unexpectedly truncated with '...':\n%s", sz[0], sz[1], vPaths)
		}

		// Tab 2: Overview + Gateways wrap long URL cleanly without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
		vRt := stripModalANSI(mustModel(t, tm).View().Content)
		if !strings.Contains(vRt, "Agent & Provider ·") {
			t.Fatalf("%dx%d Tab 2 missing SubheadingBar:\n%s", sz[0], sz[1], vRt)
		}
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		vGW := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"Gateways", "/v1/", "anthropic/messages"} {
			if !strings.Contains(vGW, want) {
				t.Fatalf("%dx%d Tab 2 Gateways missing %q:\n%s", sz[0], sz[1], want, vGW)
			}
		}
		if strings.Contains(vGW, "...") {
			t.Fatalf("%dx%d Tab 2 Gateways unexpectedly truncated with '...':\n%s", sz[0], sz[1], vGW)
		}

		// Tab 3 Diagnostics: Policy & Runtime Environment SubheadingBars, long env vars wrapped without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
		vDiag := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{
			"Effective Policy & Env Inspector",
			"Runtime Environment",
			"TRACE_COLLECTOR_ENDPOINT_PRIMARY",
		} {
			if !strings.Contains(vDiag, want) {
				t.Fatalf("%dx%d Tab 3 Diagnostics missing %q:\n%s", sz[0], sz[1], want, vDiag)
			}
		}
		if strings.Contains(vDiag, "...") {
			t.Fatalf("%dx%d Tab 3 Diagnostics unexpectedly truncated with '...':\n%s", sz[0], sz[1], vDiag)
		}
		if sz[0] < 100 {
			// On 80x24 with EPERM banner, scrolling reveals remaining wrapped env/SOPS lines.
			if !strings.Contains(vDiag, "↓ ") {
				t.Fatalf("80x24 Tab 3 Diagnostics missing downward scroll indicator:\n%s", vDiag)
			}
			for range 4 {
				tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			}
			vDiag = stripModalANSI(mustModel(t, tm).View().Content)
		}
		for _, want := range []string{"TRACE_COLLECTOR_ENDPOINT_SECONDARY", "STAGING_LEDGER_SERVICE_BUCKET"} {
			if !strings.Contains(vDiag, want) {
				t.Fatalf("%dx%d Tab 3 Diagnostics (scrolled) missing %q:\n%s", sz[0], sz[1], want, vDiag)
			}
		}

		// Tab 4 Sessions: SubheadingBar + wrapped long CWD without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
		vSess := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"Active Sessions (1)", "payments-ledger-api-", "repository"} {
			if !strings.Contains(vSess, want) {
				t.Fatalf("%dx%d Tab 4 Sessions missing %q:\n%s", sz[0], sz[1], want, vSess)
			}
		}
		if strings.Contains(vSess, "...") {
			t.Fatalf("%dx%d Tab 4 Sessions unexpectedly truncated with '...':\n%s", sz[0], sz[1], vSess)
		}

		// Confirm Gate: HeadingBar + Staged Changes SubheadingBar.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
		vConf := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"Confirm Restart & Apply Changes", "Staged Changes", "+ cap: k8s"} {
			if !strings.Contains(vConf, want) {
				t.Fatalf("%dx%d Confirm view missing %q:\n%s", sz[0], sz[1], want, vConf)
			}
		}
	}
}

func TestSpotlightQuickMenu_NoColorAndNarrowWrapping(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 80
	req.Rows = 24
	req.SessionState.Profile = "work"
	req.SessionState.Harness = "codex"
	req.Deps.Inspect.Effective.Harness = "codex"
	req.PlainBackdrop = strings.Join([]string{
		"open " + filepath.Join(home, ".ssh", "id_ed25519") + ": EPERM",
		"write " + filepath.Join(home, "extra", "very-long-second-denial-folder", "data.json") + ": EPERM",
	}, "\n")

	m := modal.NewModel(req)
	out := m.View().Content
	assertBalancedANSI(t, "NoColor-80x24", out)
	plain := stripModalANSI(out)
	for _, want := range []string{
		"aide · work (codex)",
		"[O] Full Settings",
		"[▸ 1 Tools & Folders !1]",
		"Recent Sandbox Denials",
		"Also denied:",
		"very-long-second-denial-folder/data.json",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("NO_COLOR 80x24 view missing %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "...") {
		t.Fatalf("NO_COLOR 80x24 unexpectedly truncated with '...':\n%s", plain)
	}

	// Verify narrow 48x20 wraps heading/rail/footer cleanly without ellipsis clipping.
	tm, _ := m.Update(tea.WindowSizeMsg{Width: 48, Height: 20})
	narrow := mustModel(t, tm).View().Content
	assertBalancedANSI(t, "NoColor-48x20", narrow)
	narrowPlain := stripModalANSI(narrow)
	for i, line := range strings.Split(narrowPlain, "\n") {
		if lipgloss.Width(line) > 48 {
			t.Fatalf("48x20 line %d exceeded 48 cols (%d): %q", i, lipgloss.Width(line), line)
		}
	}
	if strings.Contains(narrowPlain, "...") {
		t.Fatalf("48x20 narrow view unexpectedly truncated with '...':\n%s", narrowPlain)
	}
	for _, want := range []string{"aide · work (codex)", "[O] Full Settings", "Esc:close"} {
		if !strings.Contains(narrowPlain, want) {
			t.Fatalf("48x20 narrow view missing %q:\n%s", want, narrowPlain)
		}
	}
}

func TestSpotlightQuickMenu_SettingsKeysAndClicksAndSessionsLowerO(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	makeReq := func() modal.Request {
		req := testModalRequest(t.TempDir())
		req.Cols = 100
		req.Rows = 30
		req.Deps.OpenDashboard = func(context.Context) error { return nil }
		req.Deps.Usage = modal.UsageDeps{
			Now: func() time.Time { return now },
			LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
				return sampleModalCacheResult(scope, now, usage.Report{
					TotalCostUSD: 12.34,
					TotalTokens:  50000,
					Sessions: []usage.Session{
						{SessionID: "s1", Agent: "claude", Project: "/tmp/p1", TotalCostUSD: 5.0, TotalTokens: 1000, LastActivity: "2026-12-03T10:00:00Z"},
						{SessionID: "s2", Agent: "claude", Project: "/tmp/p2", TotalCostUSD: 7.34, TotalTokens: 2000, LastActivity: "2026-12-03T11:00:00Z"},
					},
				})
			},
		}
		return req
	}

	// 1. Both 'o' and 'O' open settings on Tabs 1 and 2.
	for _, key := range []tea.KeyPressMsg{
		{Code: 'o', Text: "o"},
		{Code: 'O', Text: "O"},
	} {
		m := modal.NewModel(makeReq())
		next, cmd := m.Update(key)
		if cmd == nil || mustModel(t, next).Result().Outcome != modal.OutcomeOpenDashboard {
			t.Fatalf("key %q on Tab 1 failed to open dashboard", key.String())
		}
	}

	// 2. Clicking [O] Full Settings opens dashboard and clicking nav rail switches tabs.
	mClick := modal.NewModel(makeReq())
	_ = mClick.View().Content
	waitZ := func(id string) *zone.ZoneInfo {
		deadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if z := zone.Get(id); !z.IsZero() {
				return z
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for zone %q", id)
		return nil
	}

	zSessions := waitZ(mClick.NavZoneID(3))
	tm, _ := mClick.Update(tea.MouseClickMsg{X: zSessions.StartX + 1, Y: zSessions.StartY, Button: tea.MouseLeft})
	if mustModel(t, tm).ActiveTabIndex() != 3 {
		t.Fatalf("clicking Sessions nav item got tab %d, want 3", mustModel(t, tm).ActiveTabIndex())
	}

	zSettings := waitZ(mClick.SettingsZoneID())
	tmSettings, cmdSettings := tm.Update(tea.MouseClickMsg{X: zSettings.StartX + 1, Y: zSettings.StartY, Button: tea.MouseLeft})
	if cmdSettings == nil || mustModel(t, tmSettings).Result().Outcome != modal.OutcomeOpenDashboard {
		t.Fatal("clicking [O] Full Settings badge did not trigger OutcomeOpenDashboard")
	}

	// 3. On Tab 3 Usage > Sessions, lowercase 'o' cycles sort (does NOT open settings), while uppercase 'O' opens settings.
	mUsage := modal.NewModel(makeReq())
	if cmd := mUsage.Init(); cmd != nil {
		executeBatch(t, &mUsage, cmd())
	}
	var tu tea.Model = mUsage
	var lcmd tea.Cmd
	tu, lcmd = tu.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	if lcmd != nil {
		tu, _ = tu.Update(lcmd())
	}
	// Overview -> Sessions ('h' wraps left to Sessions)
	tu, _ = tu.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	tuLowerO, cmdLowerO := tu.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	_ = cmdLowerO
	if mustModel(t, tuLowerO).Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatal("lowercase 'o' inside Tab 3 Usage > Sessions must sort sessions, not open settings")
	}
	tuUpperO, cmdUpperO := tuLowerO.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if cmdUpperO == nil || mustModel(t, tuUpperO).Result().Outcome != modal.OutcomeOpenDashboard {
		t.Fatal("uppercase 'O' inside Tab 3 Usage > Sessions must still open settings")
	}
}

func TestSpotlightQuickMenu_VerticalScrollIndicatorWhenClipped(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Harness:       "claude",
		CWD:           home,
	}
	insp := modal.NewInspectFromSessionState(st)
	reg := make(map[string]capability.Capability)
	for i := 1; i <= 15; i++ {
		name := fmt.Sprintf("tool-%02d", i)
		desc := fmt.Sprintf("Extended capability %02d for testing vertical scroll indicator rendering without truncation.", i)
		reg[name] = capability.Capability{Name: name, Description: desc}
	}
	draft := modal.NewDraftState(st, &insp, nil, home)
	noColor := false
	m := modal.NewPermissionsModel(draft, reg, tui.NewTheme(tui.ThemeOptions{NoColor: &noColor}))

	view := stripModalANSI(m.View(64, 14))
	if !strings.Contains(view, "↓ ") {
		t.Fatalf("expected subtle downward scroll indicator when list overflows vertically:\n%s", view)
	}
	if strings.Contains(view, "...") {
		t.Fatalf("scrolled capability list unexpectedly truncated with '...':\n%s", view)
	}

	// Scroll down into the middle -> indicator changes to up/down ('↑↓') or up ('↑').
	for range 8 {
		m, _ = m.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	scrolled := stripModalANSI(m.View(64, 14))
	if !strings.Contains(scrolled, "↑") {
		t.Fatalf("expected upward scroll indicator after scrolling down:\n%s", scrolled)
	}
}

func executeBatch(t *testing.T, m *modal.Model, msg tea.Msg) {
	t.Helper()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				executeBatch(t, m, sub())
			}
		}
		return
	}
	if msg == nil {
		return
	}
	var tm tea.Model = *m
	next, follow := tm.Update(msg)
	*m = mustModel(t, next)
	if follow != nil {
		executeBatch(t, m, follow())
	}
}
