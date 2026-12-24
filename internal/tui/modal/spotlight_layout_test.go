package modal_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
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
	req.Deps.Sessions.StateDir = "/tmp/state"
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
		req.InitialTab = "permissions"
		m := modal.NewModel(req)
		if cmd := m.Init(); cmd != nil {
			executeBatch(t, &m, cmd())
		}

		// Tab 3 (Tools/Permissions): HeadingBar, NavRail with badges, SubheadingBar, full long capability desc & path.
		raw1 := m.View().Content
		assertBalancedANSI(t, fmt.Sprintf("Tab3-%dx%d", sz[0], sz[1]), raw1)
		assertBalancedZoneMarkers(t, fmt.Sprintf("Tab3-%dx%d", sz[0], sz[1]), raw1)
		v1 := stripModalANSI(raw1)
		for _, want := range []string{
			"aide · work (claude)",
			"[Shift+O: Manual Settings]",
			"1 Ask",
			"2 Switch",
			"3 Tools",
			"!1",
			"●1",
			"4 Provider",
			"5 Usage",
			"6 Health",
			"Active Tools",
		} {
			if !strings.Contains(v1, want) {
				t.Fatalf("%dx%d Tab 3 missing %q:\n%s", sz[0], sz[1], want, v1)
			}
		}
		if sz[0] >= 110 && !strings.Contains(v1, "4 Provider") {
			t.Fatalf("110x34 Tab 3 missing '4 Provider' rail item:\n%s", v1)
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

		// Tab 4 (Provider/Runtime): Overview + Gateways wrap long URL cleanly without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
		vRt := stripModalANSI(mustModel(t, tm).View().Content)
		if !strings.Contains(vRt, "Runtime Overview") {
			t.Fatalf("%dx%d Tab 2 missing SubheadingBar:\n%s", sz[0], sz[1], vRt)
		}
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
		// Move cursor to gw-long (default -> none -> gw-long) so detail box renders longURL.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		vGW := stripModalANSI(mustModel(t, tm).View().Content)
		for _, want := range []string{"Gateways", "/v1/", "anthropic/messages"} {
			if !strings.Contains(vGW, want) {
				t.Fatalf("%dx%d Tab 2 Gateways missing %q:\n%s", sz[0], sz[1], want, vGW)
			}
		}
		if strings.Contains(vGW, "...") {
			t.Fatalf("%dx%d Tab 2 Gateways unexpectedly truncated with '...':\n%s", sz[0], sz[1], vGW)
		}

		// Tab 5 Usage Diagnostics: Policy & Runtime Environment SubheadingBars, long env vars wrapped without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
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
		if sz[0] < 100 && strings.Contains(vDiag, "↓ ") {
			for range 4 {
				tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
			}
			vDiag = stripModalANSI(mustModel(t, tm).View().Content)
		}
		for _, want := range []string{"TRACE_COLLECTOR_ENDPOINT_SECONDARY", "STAGING_LEDGER_SERVICE_BUCKET", "STAGING_GATEWAY_TOKEN"} {
			if !strings.Contains(vDiag, want) {
				t.Fatalf("%dx%d Tab 3 Diagnostics missing %q:\n%s", sz[0], sz[1], want, vDiag)
			}
		}

		// Tab 2 Switch (Active peers sub-tab): SubheadingBar + wrapped long CWD without '...'.
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
		tm, _ = tm.Update(tea.KeyPressMsg{Code: '[', Text: "["})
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
		"[Shift+O: Manual Settings]",
		"[▸ 1 Ask]",
		"3 Tools !1",
		"Sandbox Permission Denied",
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
	reqNarrow := req
	reqNarrow.InitialTab = "permissions"
	mNarrow := modal.NewModel(reqNarrow)
	tm, _ := mNarrow.Update(tea.WindowSizeMsg{Width: 48, Height: 20})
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
	for _, want := range []string{"aide · work (codex)", "Esc:close"} {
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

	// 1. Only uppercase 'O' (Shift+O) opens Manual Settings; lowercase 'o' does NOT.
	mLower := modal.NewModel(makeReq())
	nextLower, _ := mLower.Update(tea.KeyPressMsg{Code: 'o', Text: "o"})
	if mustModel(t, nextLower).Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatal("lowercase 'o' must NOT open manual settings dashboard")
	}
	mUpper := modal.NewModel(makeReq())
	nextUpper, cmdUpper := mUpper.Update(tea.KeyPressMsg{Code: 'O', Text: "O"})
	if cmdUpper == nil || mustModel(t, nextUpper).Result().Outcome != modal.OutcomeOpenDashboard {
		t.Fatal("Shift+O ('O') on Tab 1 failed to open dashboard")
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

	// 3. On Tab 5 Usage > Sessions, lowercase 'o' cycles sort (does NOT open settings), while uppercase 'O' opens settings.
	mUsage := modal.NewModel(makeReq())
	if cmd := mUsage.Init(); cmd != nil {
		executeBatch(t, &mUsage, cmd())
	}
	var tu tea.Model = mUsage
	var lcmd tea.Cmd
	tu, lcmd = tu.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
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

func executeOneBatch(t *testing.T, m *modal.Model, cmd tea.Cmd) {
	t.Helper()
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				executeOneBatch(t, m, sub)
			}
		}
		return
	}
	if msg == nil {
		return
	}
	var tm tea.Model = *m
	next, _ := tm.Update(msg)
	*m = mustModel(t, next)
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

var spotlightSolidBGANSIRegex = regexp.MustCompile(`\x1b\[[0-9;]*(?:4[0-7]|10[0-7]|48;[0-9;]+)m`)

func assertModalVisualInvariants(t *testing.T, label, raw string, expectNoColor bool) {
	t.Helper()
	assertBalancedANSI(t, label, raw)
	assertBalancedZoneMarkers(t, label, raw)
	if m := spotlightSolidBGANSIRegex.FindString(raw); m != "" {
		t.Fatalf("%s leaked solid ANSI background fill %q:\n%s", label, m, stripModalANSI(raw))
	}
	if expectNoColor && modalSGRColorRE.MatchString(raw) {
		t.Fatalf("%s leaked ANSI color escape under NO_COLOR=1:\n%s", label, raw)
	}
	plain := stripModalANSI(raw)
	for i, line := range strings.Split(plain, "\n") {
		if strings.Contains(line, "│ ╭") || strings.Contains(line, "│╰") || strings.Contains(line, "╭─ ⚠") {
			t.Fatalf("%s rendered nested rounded box on line %d: %q\n%s", label, i, line, plain)
		}
	}
}

func findDividerRowIndex(plain string) int {
	longRule := strings.Repeat("─", 20)
	for i, line := range strings.Split(plain, "\n") {
		trim := strings.TrimSpace(line)
		// Strip outer modal box border chars when present.
		trim = strings.TrimPrefix(trim, "│")
		trim = strings.TrimSuffix(trim, "│")
		trim = strings.TrimSpace(trim)
		if trim != "" && strings.HasPrefix(trim, longRule) && strings.Trim(trim, "─") == "" {
			return i
		}
	}
	return -1
}

func TestSpotlight3WidthVisualAndScopeInvariants(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)

	waitZone := func(id string) *zone.ZoneInfo {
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

	buildReq := func(cols, rows int, home, yamlPath string, withEPERM bool) modal.Request {
		req := testModalRequest(home)
		req.Cols = cols
		req.Rows = rows
		if !withEPERM {
			req.PlainBackdrop = "normal output\nready\n"
		}
		req.CapabilityRegistry = map[string]capability.Capability{
			"aws":         capability.Builtins()["aws"],
			"beads":       capability.Builtins()["beads"],
			"docker":      capability.Builtins()["docker"],
			"python":      capability.Builtins()["python"],
			"custom-long": {Name: "custom-long", Description: "Extended custom tool reaching multiple directories for sandbox inspection testing across modal sizes.", Readable: []string{filepath.Join(home, "alpha-readable-dir")}},
		}
		req.Deps.Inspect.Effective.AllowPorts = []int{443, 8443}
		req.Deps.Inspect.Effective.TrustFiles = []sessionctl.TrustSummary{
			{Path: filepath.Join(home, ".aide.yaml"), Status: "trusted"},
			{Path: filepath.Join(home, "denied", ".aide.yaml"), Status: "denied"},
			{Path: yamlPath, Status: "untrusted"},
		}
		yamlBytes := []byte("capabilities:\n  - aws\nsandbox:\n  network:\n    mode: outbound\n")
		req.Deps.Runtime = modal.RuntimeDeps{
			ListTrustReviews: func(_ context.Context) ([]modal.TrustFileReview, error) {
				return []modal.TrustFileReview{
					{Path: filepath.Join(home, ".aide.yaml"), Status: "trusted", Summary: "Requests: capabilities"},
					{Path: filepath.Join(home, "denied", ".aide.yaml"), Status: "denied", Summary: "Requests: sandbox"},
					{Path: yamlPath, Status: "untrusted", Summary: "Requests: capabilities, sandbox", RawBytes: yamlBytes},
				}, nil
			},
			ListSecretStores: func() ([]string, error) { return []string{"work"}, nil },
			ListSecretKeys:   func(_ string) ([]string, error) { return []string{"api_key"}, nil },
		}
		req.Deps.Usage = modal.UsageDeps{
			Now: func() time.Time { return now },
			LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
				return sampleModalCacheResult(scope, now, usage.Report{
					TotalCostUSD:    4.56,
					TotalTokens:     12000,
					ByAgentIncluded: true,
					Agents: []usage.AgentEntry{
						{Agent: "claude", Days: 1, TotalCostUSD: 4.56, TotalTokens: 12000},
					},
					Sessions: []usage.Session{
						{SessionID: "s1", Agent: "claude", Project: filepath.Join(home, "proj"), TotalCostUSD: 4.56, TotalTokens: 12000, LastActivity: "2026-12-03T10:00:00Z"},
					},
				})
			},
		}
		req.Deps.Sessions.SelfPID = 4242
		req.Deps.Sessions.StateDir = "/tmp/state"
		req.Deps.Sessions.Discover = func(_ string) ([]sessionctl.Meta, error) {
			return []sessionctl.Meta{{
				SchemaVersion: 1,
				PID:           4242,
				Harness:       "claude",
				Profile:       "default",
				CWD:           filepath.Join(home, "proj"),
			}}, nil
		}
		return req
	}

	modes := []struct {
		name    string
		noColor string
	}{
		{name: "Color", noColor: ""},
		{name: "NO_COLOR", noColor: "1"},
	}
	sizes := [][2]int{{80, 24}, {120, 34}, {180, 45}}

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", mode.noColor)
			if mode.noColor == "" {
				t.Setenv("TERM", "xterm-256color")
			}
			expectNoColor := mode.noColor != ""

			for _, sz := range sizes {
				w, h := sz[0], sz[1]
				t.Run(fmt.Sprintf("%dx%d", w, h), func(t *testing.T) {
					home := t.TempDir()
					projDir := filepath.Join(home, "proj")
					if err := os.MkdirAll(projDir, 0o755); err != nil {
						t.Fatal(err)
					}
					yamlPath := filepath.Join(projDir, ".aide.yaml")
					if err := os.WriteFile(yamlPath, []byte("capabilities:\n  - aws\nsandbox:\n  network:\n    mode: outbound\n"), 0o600); err != nil {
						t.Fatal(err)
					}

					// 1. EPERM banner: zero nested rounded boxes, visible Scope (s):, zero Nav Rail desync.
					req := buildReq(w, h, home, yamlPath, true)
					req.InitialTab = "permissions"
					m := modal.NewModel(req)
					executeOneBatch(t, &m, m.Init())
					rawTab1 := m.View().Content
					assertModalVisualInvariants(t, "Tab1-EPERM", rawTab1, expectNoColor)
					plainTab1 := stripModalANSI(rawTab1)
					if !strings.Contains(plainTab1, "Scope (s): [this session only] · .aide.yaml · profile") {
						t.Fatalf("Tab 1 missing explicit Scope (s): bar:\n%s", plainTab1)
					}
					if !strings.Contains(plainTab1, "s:scope") {
						t.Fatalf("Tab 1 Caps footer missing s:scope:\n%s", plainTab1)
					}

					// Cycle scope via 's' without any other staged changes -> zero Nav Rail ●1 desync!
					var tm tea.Model = m
					tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
					mAfterScope := mustModel(t, tm)
					if mAfterScope.Draft().EffectiveScope() != session.ScopeProject {
						t.Fatalf("Tab 1 's' scope = %q, want project", mAfterScope.Draft().EffectiveScope())
					}
					plainAfterScope := stripModalANSI(mAfterScope.View().Content)
					if !strings.Contains(plainAfterScope, "[.aide.yaml]") || !strings.Contains(plainAfterScope, "0 staged") {
						t.Fatalf("Tab 1 scope cycle missing [.aide.yaml] or 0 staged:\n%s", plainAfterScope)
					}
					if strings.Contains(plainAfterScope, "●1") || strings.Contains(plainAfterScope, "*1") {
						t.Fatalf("Nav Rail desynced: showed staged dot when only Scope changed:\n%s", plainAfterScope)
					}

					// Verify Caps divider Y-position stays stable across j/k cursor moves.
					baseDivY := findDividerRowIndex(plainAfterScope)
					if baseDivY < 0 {
						t.Fatalf("expected Caps detail divider:\n%s", plainAfterScope)
					}
					for step := range 4 {
						tm, _ = tm.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
						rawMoved := mustModel(t, tm).View().Content
						assertModalVisualInvariants(t, fmt.Sprintf("Tab1-Caps-j%d", step), rawMoved, expectNoColor)
						if gotY := findDividerRowIndex(stripModalANSI(rawMoved)); gotY != baseDivY {
							t.Fatalf("Caps divider jittered at step %d: Y=%d != %d\n%s", step, gotY, baseDivY, stripModalANSI(rawMoved))
						}
					}

					// Check Tab 1 Network with active EPERM banner: ports 443 and 8443 remain visible even at 80x24.
					tmNet := tm
					tmNet, _ = tmNet.Update(tea.KeyPressMsg{Code: '[', Text: "["}) // Caps -> Network
					rawNet := mustModel(t, tmNet).View().Content
					assertModalVisualInvariants(t, "Tab1-Network", rawNet, expectNoColor)
					plainNet := stripModalANSI(rawNet)
					for _, want := range []string{"Allowed Outbound Ports", "443", "8443", "s:scope"} {
						if !strings.Contains(plainNet, want) {
							t.Fatalf("Tab 1 Network missing %q:\n%s", want, plainNet)
						}
					}
					// '5' inside Network must switch to Tab 5 Usage (not hijacked by dead network key).
					tmTab5Check, _ := tmNet.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
					if mustModel(t, tmTab5Check).ActiveTabIndex() != 4 {
						t.Fatalf("pressing '5' in Network did not switch to Tab 5 Usage (got %d)", mustModel(t, tmTab5Check).ActiveTabIndex())
					}

					// 2. Switch to Tab 4 (Provider/Runtime): shares Scope (.aide.yaml), 's' cycles to profile, does NOT open SOPS ref.
					tm, _ = tm.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
					rawTab2 := mustModel(t, tm).View().Content
					assertModalVisualInvariants(t, "Tab2-Overview", rawTab2, expectNoColor)
					plainTab2 := stripModalANSI(rawTab2)
					if !strings.Contains(plainTab2, "Scope (s): this session only · [.aide.yaml] · profile") || !strings.Contains(plainTab2, "s:scope") {
						t.Fatalf("Tab 2 Overview missing shared Scope bar or s:scope hint:\n%s", plainTab2)
					}
					tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
					mTab2Prof := mustModel(t, tm)
					if mTab2Prof.Draft().EffectiveScope() != session.ScopeProfile {
						t.Fatalf("Tab 2 's' scope = %q, want profile", mTab2Prof.Draft().EffectiveScope())
					}
					if strings.Contains(stripModalANSI(mTab2Prof.View().Content), "SOPS ref:") {
						t.Fatalf("Tab 2 's' still hijacked by SOPS ref input")
					}
					// Click ScopeZoneID on Tab 2 -> cycles profile -> session.
					zScope := waitZone(mTab2Prof.ScopeZoneID())
					tm, _ = tm.Update(tea.MouseClickMsg{X: zScope.StartX + 1, Y: zScope.StartY, Button: tea.MouseLeft})
					if got := mustModel(t, tm).Draft().EffectiveScope(); got != session.ScopeSession {
						t.Fatalf("clicking Tab 2 Scope bar got %q, want session", got)
					}

					// Tab 2 Env/SOPS: 'k' opens SOPS ref prompt.
					tmEnv := tm
					tmEnv, _ = tmEnv.Update(tea.KeyPressMsg{Code: 'e', Text: "e"})
					if !strings.Contains(stripModalANSI(mustModel(t, tmEnv).View().Content), "k:SOPS ref") {
						t.Fatalf("Env/SOPS footer missing k:SOPS ref:\n%s", stripModalANSI(mustModel(t, tmEnv).View().Content))
					}
					tmEnv, _ = tmEnv.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
					envCapturing := mustModel(t, tmEnv).View().Content
					assertModalVisualInvariants(t, "Tab2-Env-SOPSInput", envCapturing, expectNoColor)
					if !strings.Contains(stripModalANSI(envCapturing), "SOPS ref:") {
						t.Fatalf("pressing 'k' in Env/SOPS did not open SOPS ref input:\n%s", stripModalANSI(envCapturing))
					}

					// Tab 2 Harness: [● Transfer] vs [○ Fresh] styled individually in Color mode.
					tmHarn := tm
					tmHarn, _ = tmHarn.Update(tea.KeyPressMsg{Code: 'H', Text: "H"})
					tmHarn, _ = tmHarn.Update(tea.KeyPressMsg{Code: 'j', Text: "j"}) // codex
					tmHarn, _ = tmHarn.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
					rawHarn := mustModel(t, tmHarn).View().Content
					assertModalVisualInvariants(t, "Tab2-Harness", rawHarn, expectNoColor)
					if !expectNoColor {
						if !strings.Contains(rawHarn, "\x1b[1;38;5;2m[● Transfer]\x1b[m") && !strings.Contains(rawHarn, "\x1b[1;32m[● Transfer]\x1b[m") {
							t.Fatalf("expected active [● Transfer] green ANSI span:\n%q", rawHarn)
						}
						if !strings.Contains(rawHarn, "\x1b[38;5;8m[○ Fresh]\x1b[m") && !strings.Contains(rawHarn, "\x1b[90m[○ Fresh]\x1b[m") {
							t.Fatalf("expected inactive [○ Fresh] muted ANSI span (not solid green):\n%q", rawHarn)
						}
						tmHarn, _ = tmHarn.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
						rawHarnFresh := mustModel(t, tmHarn).View().Content
						if !strings.Contains(rawHarnFresh, "\x1b[1;38;5;3m[● Fresh]\x1b[m") && !strings.Contains(rawHarnFresh, "\x1b[1;33m[● Fresh]\x1b[m") {
							t.Fatalf("expected active [● Fresh] yellow ANSI span:\n%q", rawHarnFresh)
						}
					}

					// Tab 2 Trust: YAML indentation preserved, [DENIED] red in color mode, [UNTRUSTED] visible at 80x24.
					tmTrust := tm
					tmTrust, _ = tmTrust.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
					rawTrust := mustModel(t, tmTrust).View().Content
					assertModalVisualInvariants(t, "Tab2-Trust", rawTrust, expectNoColor)
					plainTrust := stripModalANSI(rawTrust)
					if !strings.Contains(plainTrust, ".aide.yaml") || !strings.Contains(plainTrust, "[UNTRUSTED]") {
						t.Fatalf("Tab 2 Trust missing visible .aide.yaml [UNTRUSTED] entry:\n%s", plainTrust)
					}
					if !expectNoColor {
						if !strings.Contains(rawTrust, "\x1b[1;38;5;1m[DENIED]\x1b[m") && !strings.Contains(rawTrust, "\x1b[1;31m[DENIED]\x1b[m") {
							t.Fatalf("expected [DENIED] rendered in red StatusErr:\n%q", rawTrust)
						}
					}
					// Move to untrusted item (3rd row) -> verify preserved nested YAML indent (scrolls with pgdn at 80x24 if card has 1 content line).
					tmTrust, _ = tmTrust.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
					tmTrust, _ = tmTrust.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
					plainTrustCard := stripModalANSI(mustModel(t, tmTrust).View().Content)
					if !strings.Contains(plainTrustCard, "File contents:") || !strings.Contains(plainTrustCard, "Approve & Trust") {
						t.Fatalf("Trust card missing File contents: or Approve action:\n%s", plainTrustCard)
					}
					if h <= 24 {
						for range 4 {
							tmTrust, _ = tmTrust.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
							plainTrustCard += "\n" + stripModalANSI(mustModel(t, tmTrust).View().Content)
						}
					}
					for _, wantYAML := range []string{"    - aws", "      mode: outbound"} {
						if !strings.Contains(plainTrustCard, wantYAML) {
							t.Fatalf("Trust File contents lost YAML indentation %q:\n%s", wantYAML, plainTrustCard)
						}
					}

					// 3. Tab 5 Usage: HideHeader=true avoids duplicate "Usage & Spend"; By Agent data visible at 80x24 without EPERM and scrollable with EPERM.
					tmTab3, cmd3 := tm.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
					m3 := mustModel(t, tmTab3)
					executeOneBatch(t, &m3, cmd3)
					rawTab3 := m3.View().Content
					assertModalVisualInvariants(t, "Tab3-Usage-EPERM", rawTab3, expectNoColor)
					plainTab3 := stripModalANSI(rawTab3)
					if strings.Contains(plainTab3, "Usage & Spend") {
						t.Fatalf("Tab 3 embedded Usage unexpectedly rendered duplicate Usage & Spend header:\n%s", plainTab3)
					}
					if !strings.Contains(plainTab3, "By Agent") {
						t.Fatalf("Tab 3 Usage missing By Agent heading:\n%s", plainTab3)
					}
					if h <= 24 && !strings.Contains(plainTab3, "claude") {
						tmTab3Scroll, _ := m3.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
						plainTab3 = stripModalANSI(mustModel(t, tmTab3Scroll).View().Content)
					}
					if !strings.Contains(plainTab3, "claude") {
						t.Fatalf("Tab 3 Usage missing By Agent claude data row:\n%s", plainTab3)
					}

					// Clean backdrop (no EPERM) shows By Agent + claude immediately at 80x24/120x34/180x45.
					m3CleanReq := buildReq(w, h, home, yamlPath, false)
					m3CleanReq.InitialTab = "usage"
					m3Clean := modal.NewModel(m3CleanReq)
					executeOneBatch(t, &m3Clean, m3Clean.Init())
					rawTab3Clean := m3Clean.View().Content
					assertModalVisualInvariants(t, "Tab3-Usage-Clean", rawTab3Clean, expectNoColor)
					plainTab3Clean := stripModalANSI(rawTab3Clean)
					if strings.Contains(plainTab3Clean, "Usage & Spend") || !strings.Contains(plainTab3Clean, "By Agent") || !strings.Contains(plainTab3Clean, "claude") {
						t.Fatalf("Tab 3 clean Usage unexpected header or missing By Agent data:\n%s", plainTab3Clean)
					}

					// 4. Tab 2 Switch (Active peers section): multi-part styling when staged + pgup/pgdn in footer.
					m4Req := buildReq(w, h, home, yamlPath, false)
					m4Req.InitialTab = "sessions"
					m4Req.InitialSection = "active"
					m4Req.Staged = &session.ChangeSet{WithCaps: []string{"aws"}}
					m4 := modal.NewModel(m4Req)
					executeOneBatch(t, &m4, m4.Init())
					rawTab4 := m4.View().Content
					assertModalVisualInvariants(t, "Tab4-Sessions", rawTab4, expectNoColor)
					plainTab4 := stripModalANSI(rawTab4)
					if !strings.Contains(plainTab4, "pgup/pgdn:page") {
						t.Fatalf("Tab 4 footer missing pgup/pgdn:page:\n%s", plainTab4)
					}
					if !expectNoColor {
						if !strings.Contains(rawTab4, "\x1b[1mPID 4242\x1b[m") || !strings.Contains(rawTab4, "\x1b[1;38;5;2m (this)\x1b[m") {
							t.Fatalf("Tab 4 staged self row lost multi-part styling:\n%q", rawTab4)
						}
					}

					// 5. Confirm Restart: Apply scope (s):, soft variant skip, home tilde collapse, overflowing scroll badge.
					confReq := buildReq(w, h, home, yamlPath, false)
					confReq.Staged = &session.ChangeSet{
						Variants: map[string][]string{"python": {"uv"}},
						ExtraReadable: []string{
							filepath.Join(home, "dir-01"), filepath.Join(home, "dir-02"), filepath.Join(home, "dir-03"),
							filepath.Join(home, "dir-04"), filepath.Join(home, "dir-05"), filepath.Join(home, "dir-06"),
							filepath.Join(home, "dir-07"), filepath.Join(home, "dir-08"), filepath.Join(home, "dir-09"),
							filepath.Join(home, "dir-10"), filepath.Join(home, "dir-11"), filepath.Join(home, "dir-12"),
							filepath.Join(home, "dir-13"), filepath.Join(home, "dir-14"), filepath.Join(home, "dir-15"),
							filepath.Join(home, "dir-16"),
						},
					}
					mConf := modal.NewModel(confReq)
					var tc tea.Model = mConf
					tc, _ = tc.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
					rawConf := mustModel(t, tc).View().Content
					assertModalVisualInvariants(t, "Confirm", rawConf, expectNoColor)
					plainConf := stripModalANSI(rawConf)
					if !strings.Contains(plainConf, "Apply scope (s): [this session only] · .aide.yaml · profile") {
						t.Fatalf("Confirm missing Apply scope (s): bar:\n%s", plainConf)
					}
					if !strings.Contains(plainConf, "~/dir-01") || strings.Contains(plainConf, filepath.Join(home, "dir-01")) {
						t.Fatalf("Confirm diff did not collapse home prefix:\n%s", plainConf)
					}
					if h <= 24 && !strings.Contains(plainConf, "Staged Changes") {
						t.Fatalf("Confirm missing Staged Changes heading:\n%s", plainConf)
					}
					if h <= 24 {
						if !strings.Contains(plainConf, "↓ 1-") {
							t.Fatalf("Confirm overflowing diff at %dx%d missing scroll badge:\n%s", w, h, plainConf)
						}
					}
					// 's' -> project, then 's' -> skips profile softly with infoMsg (NOT red error banner).
					tc, _ = tc.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
					if got := mustModel(t, tc).Draft().EffectiveScope(); got != session.ScopeProject {
						t.Fatalf("Confirm 1st 's' got %q, want project", got)
					}
					tc, _ = tc.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
					mSkip := mustModel(t, tc)
					if mSkip.Draft().EffectiveScope() != session.ScopeSession {
						t.Fatalf("Confirm 2nd 's' with variants got %q, want skipped to session", mSkip.Draft().EffectiveScope())
					}
					plainSkip := stripModalANSI(mSkip.View().Content)
					if !strings.Contains(plainSkip, "Skipped profile scope (capability variants staged)") || strings.Contains(plainSkip, "! profile scope does not support") {
						t.Fatalf("expected soft info message (not red error banner) on variant skip:\n%s", plainSkip)
					}

					// 6. Tab 2 Overview divider Y-position stays stable across j/k cursor moves (clean backdrop).
					mOv := modal.NewModel(buildReq(w, h, home, yamlPath, false))
					var tov tea.Model = mOv
					tov, _ = tov.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
					ovDiv0 := findDividerRowIndex(stripModalANSI(mustModel(t, tov).View().Content))
					if ovDiv0 < 0 {
						t.Fatalf("expected Overview detail divider at %dx%d:\n%s", w, h, stripModalANSI(mustModel(t, tov).View().Content))
					}
					for step := 1; step <= 4; step++ {
						tov, _ = tov.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
						rawOv := mustModel(t, tov).View().Content
						assertModalVisualInvariants(t, fmt.Sprintf("Tab2-Overview-j%d", step), rawOv, expectNoColor)
						if gotY := findDividerRowIndex(stripModalANSI(rawOv)); gotY != ovDiv0 {
							t.Fatalf("Overview divider jittered at row %d: Y=%d != %d\n%s", step, gotY, ovDiv0, stripModalANSI(rawOv))
						}
					}
				})
			}
		})
	}
}

func TestSpotlightFiveTabResponsiveBreakpointsAndDynamicHeights(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")

	home := t.TempDir()
	sizes := []struct {
		cols          int
		rows          int
		wantTab5Label string
		wantMinOuterW int
	}{
		{40, 12, "6:Hlth", 36},
		{64, 20, "6:Hlth", 60},
		{80, 24, "6 Health", 76},
		{120, 34, "6 Health", 114},
		{180, 45, "6 Health", 150},
	}

	for _, tc := range sizes {
		t.Run(fmt.Sprintf("%dx%d", tc.cols, tc.rows), func(t *testing.T) {
			req := testModalRequest(home)
			req.Cols = tc.cols
			req.Rows = tc.rows
			m := modal.NewModel(req)
			var tm tea.Model = m
			tm, _ = tm.Update(tea.KeyPressMsg{Code: '6', Text: "6"})
			m5 := mustModel(t, tm)
			if m5.ActiveTabIndex() != 5 {
				t.Fatalf("key '6' ActiveTabIndex = %d, want 5", m5.ActiveTabIndex())
			}

			raw := m5.View().Content
			assertModalVisualInvariants(t, fmt.Sprintf("5Tab-%dx%d", tc.cols, tc.rows), raw, false)
			plain := stripModalANSI(raw)
			lines := strings.Split(plain, "\n")
			if len(lines) > tc.rows {
				t.Fatalf("rows=%d > %d:\n%s", len(lines), tc.rows, plain)
			}
			for i, l := range lines {
				if lipgloss.Width(l) > tc.cols {
					t.Fatalf("row %d width=%d > %d: %q", i, lipgloss.Width(l), tc.cols, l)
				}
			}
			if !strings.Contains(plain, tc.wantTab5Label) {
				t.Fatalf("missing Tab 5 label %q:\n%s", tc.wantTab5Label, plain)
			}
			if !strings.Contains(plain, "Esc:close") {
				t.Fatalf("footer pushed off card (missing Esc:close):\n%s", plain)
			}
			if strings.Contains(plain, "...") {
				t.Fatalf("unexpected '...' truncation:\n%s", plain)
			}
			// Check outer box width scales responsively.
			for _, l := range lines {
				if strings.Contains(l, "╭") && strings.Contains(l, "╮") {
					start := strings.Index(l, "╭")
					end := strings.LastIndex(l, "╮")
					if start >= 0 && end > start {
						boxW := lipgloss.Width(l[start : end+len("╮")])
						if boxW < tc.wantMinOuterW {
							t.Fatalf("boxW = %d < wantMinOuterW %d:\n%s", boxW, tc.wantMinOuterW, plain)
						}
					}
					break
				}
			}
		})
	}
}

func TestQuickMenu_LogoHeaderResponsiveAndNoColor(t *testing.T) {
	cases := []struct {
		name     string
		cols     int
		rows     int
		noColor  bool
		wantLogo string
		hideLogo bool
	}{
		{"40x12_hidden", 40, 12, false, "▄▀█", true},
		{"80x24_hidden_compact_height", 80, 24, false, "▄▀█", true},
		{"80x26_block", 80, 26, false, "▄▀█ █ █▀▄ █▀▀", false},
		{"80x26_nocolor_ascii", 80, 26, true, `/__\ | (_| (/_`, false},
		{"120x34_block", 120, 34, false, "▄▀█ █ █▀▄ █▀▀", false},
		{"180x45_block", 180, 45, false, "▄▀█ █ █▀▄ █▀▀", false},
		{"120x34_nocolor_ascii", 120, 34, true, `/__\ | (_| (/_`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noColor {
				t.Setenv("NO_COLOR", "1")
			} else {
				t.Setenv("NO_COLOR", "")
			}
			req := testModalRequest(t.TempDir())
			req.Cols = tc.cols
			req.Rows = tc.rows
			m := modal.NewModel(req)
			raw := m.View().Content
			assertModalVisualInvariants(t, tc.name, raw, tc.noColor)
			plain := stripModalANSI(raw)

			if tc.hideLogo {
				if strings.Contains(plain, tc.wantLogo) {
					t.Fatalf("%s unexpectedly rendered logo:\n%s", tc.name, plain)
				}
				return
			}
			if !strings.Contains(plain, tc.wantLogo) {
				t.Fatalf("%s missing logo %q:\n%s", tc.name, tc.wantLogo, plain)
			}
			if tc.noColor && strings.Contains(plain, "▄▀█") {
				t.Fatalf("NO_COLOR emitted Unicode block logo:\n%s", plain)
			}
			if !strings.Contains(plain, "[Shift+O: Manual Settings]") || !strings.Contains(plain, "Esc:close") {
				t.Fatalf("%s pushed header/footer off card:\n%s", tc.name, plain)
			}
		})
	}
}

func TestNavRail_StableColumnPositionsAcrossTabs(t *testing.T) {
	labels := []string{"1 Ask", "2 Switch", "3 Tools", "4 Provider", "5 Usage", "6 Health"}
	cases := []struct {
		name    string
		cols    int
		rows    int
		noColor bool
	}{
		{"color_100x34", 100, 34, false},
		{"color_120x34", 120, 34, false},
		{"nocolor_120x34", 120, 34, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.noColor {
				t.Setenv("NO_COLOR", "1")
			} else {
				t.Setenv("NO_COLOR", "")
			}
			req := testModalRequest(t.TempDir())
			req.Cols = tc.cols
			req.Rows = tc.rows
			req.InitialTab = "ask"
			var tm tea.Model = modal.NewModel(req)
			if cmd := tm.Init(); cmd != nil {
				m := mustModel(t, tm)
				executeBatch(t, &m, cmd())
				tm = m
			}

			findRailLine := func(plain string) string {
				for _, line := range strings.Split(plain, "\n") {
					if strings.Contains(line, "1 Ask") && strings.Contains(line, "6 Health") {
						return line
					}
				}
				return ""
			}

			var baseline []int
			var baselineLine string
			for tab := 1; tab <= 6; tab++ {
				key := rune('0' + tab)
				tm, _ = tm.Update(tea.KeyPressMsg{Code: key, Text: string(key)})
				rail := findRailLine(stripModalANSI(mustModel(t, tm).View().Content))
				if rail == "" {
					t.Fatalf("%s tab %d: nav rail line not found", tc.name, tab)
				}
				cols := make([]int, len(labels))
				for i, lbl := range labels {
					idx := strings.Index(rail, lbl)
					if idx < 0 {
						t.Fatalf("%s tab %d: missing %q in %q", tc.name, tab, lbl, rail)
					}
					cols[i] = lipgloss.Width(rail[:idx])
				}
				t.Logf("tab %d: %s", tab, rail)
				if tab == 1 {
					baseline = cols
					baselineLine = rail
					continue
				}
				if !slices.Equal(cols, baseline) {
					t.Errorf("%s tab %d shifted columns:\n  tab 1 (%v): %s\n  tab %d (%v): %s", tc.name, tab, baseline, baselineLine, tab, cols, rail)
				}
			}
		})
	}
}
