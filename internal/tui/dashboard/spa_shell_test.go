package dashboard_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/cursor"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

var (
	sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)
	dashANSIRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:[A-Za-z]|z)`)
)

func stripDashboardANSI(s string) string {
	return dashANSIRE.ReplaceAllString(s, "")
}

func writeTestConfig(t *testing.T, configDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	profYAML := "agent: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte(profYAML), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testStubDeps() dashboard.Deps {
	return dashboard.Deps{
		DiscoverAgeKey: func() (*secrets.AgeIdentity, error) {
			return nil, os.ErrNotExist
		},
		DiscoverRecipients: func() ([]secrets.AgeRecipient, error) {
			return nil, nil
		},
		DiscoverYubiKey: func() ([]string, error) {
			return nil, nil
		},
		ScanAgents: func() []string { return []string{"claude", "codex"} },
		LoadProvisionPlan: func(_ context.Context, _, _, _, profile string, _ bool) (dashboard.ProvisionSnapshot, error) {
			return dashboard.ProvisionSnapshot{ProfileName: profile, AgentName: "claude"}, nil
		},
		LoadDoctor: func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
			return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, nil), nil
		},
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     time.Now().UTC(),
					Report:        usage.Report{Scope: scope, TotalCostUSD: 4.56, TotalTokens: 1200},
				},
			}
		},
	}
}

func mustDashboardModel(t *testing.T, m tea.Model) dashboard.Model {
	t.Helper()
	dm, ok := m.(dashboard.Model)
	if !ok {
		t.Fatalf("unexpected model type %T", m)
	}
	return dm
}

func sendRunes(t *testing.T, m tea.Model, s string) tea.Model {
	t.Helper()
	cur := m
	for _, r := range s {
		cur, _ = cur.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return cur
}

func runModelCmd(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	return runModelCmdDepth(t, m, cmd, 0)
}

func runModelCmdDepth(t *testing.T, m tea.Model, cmd tea.Cmd, depth int) tea.Model {
	t.Helper()
	if cmd == nil || depth >= 24 {
		return m
	}
	if ptr := reflect.ValueOf(cmd).Pointer(); ptr != 0 {
		if fn := runtime.FuncForPC(ptr); fn != nil && strings.Contains(fn.Name(), ".Blink") {
			return m
		}
	}
	msg := cmd()
	if msg == nil {
		return m
	}
	if _, isBlink := msg.(cursor.BlinkMsg); isBlink {
		return m
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				m = runModelCmdDepth(t, m, sub, depth+1)
			}
		}
		return m
	}
	next, nextCmd := m.Update(msg)
	if nextCmd != nil && !usageview.IsUsageMsg(msg) {
		return runModelCmdDepth(t, next, nextCmd, depth+1)
	}
	return next
}

func commitViaReviewModal(t *testing.T, cur tea.Model) tea.Model {
	t.Helper()
	var cmd tea.Cmd
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	return runModelCmd(t, cur, cmd)
}

func findViewCoords(view, substr string) (x, y int, ok bool) {
	for row, line := range strings.Split(view, "\n") {
		plain := stripDashboardANSI(line)
		if idx := strings.Index(plain, substr); idx >= 0 {
			return lipgloss.Width(plain[:idx]), row, true
		}
	}
	return 0, 0, false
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

func TestSPARouteInitialAndEmbeddedNeverSetup(t *testing.T) {
	t.Parallel()

	emptyDir := t.TempDir()
	// 1. Standalone with empty configDir -> route=profile/overview + First-Run Setup modal active!
	mMissing := dashboard.NewModel(dashboard.Config{
		ConfigDir: emptyDir,
		CWD:       emptyDir,
		HomeDir:   emptyDir,
		Cols:      120,
		Rows:      36,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mMissing.ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("missing config route = %q, want %q", mMissing.ActiveRoute(), dashboard.RouteProfileOverview)
	}
	if !strings.Contains(stripDashboardANSI(mMissing.View().Content), "First-Run Setup") {
		t.Fatalf("expected First-Run Setup modal when config missing:\n%s", mMissing.View().Content)
	}

	// 2. Embedded on empty configDir (synthesized default) -> NEVER opens First-Run Setup!
	mEmbeddedMissing := dashboard.NewModel(dashboard.Config{
		ConfigDir: emptyDir,
		CWD:       emptyDir,
		HomeDir:   emptyDir,
		Cols:      120,
		Rows:      36,
		Embedded:  true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mEmbeddedMissing.ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("embedded route = %q, want %q", mEmbeddedMissing.ActiveRoute(), dashboard.RouteProfileOverview)
	}
	if strings.Contains(stripDashboardANSI(mEmbeddedMissing.View().Content), "First-Run Setup") {
		t.Fatalf("embedded dashboard must NEVER hijack into First-Run Setup:\n%s", mEmbeddedMissing.View().Content)
	}

	// 3. Existing configDir without Manual/InitialRoute -> Chat-first default (RouteProfileChat).
	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)
	mChat := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      120,
		Rows:      36,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mChat.ActiveRoute() != dashboard.RouteProfileChat {
		t.Fatalf("existing config default route = %q, want %q", mChat.ActiveRoute(), dashboard.RouteProfileChat)
	}

	// 4. Existing configDir with Manual: true -> profile/overview without Setup modal.
	mPresent := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      120,
		Rows:      36,
		Manual:    true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mPresent.ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("existing config manual route = %q, want %q", mPresent.ActiveRoute(), dashboard.RouteProfileOverview)
	}
	view := stripDashboardANSI(mPresent.View().Content)
	if strings.Contains(view, "First-Run Setup") || !strings.Contains(view, "Overview") {
		t.Fatalf("expected clean Overview landing view:\n%s", view)
	}
	// Verify zero Ctrl+ chords leaked into primary SPA chrome.
	if strings.Contains(view, "Ctrl+") || strings.Contains(view, "ctrl+") {
		t.Fatalf("SPA primary chrome must not display Ctrl+ shortcuts:\n%s", view)
	}
}

func TestSPANavigationAll9RoutesDrawerAndFocusUnwind(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      120,
		Rows:      36,
		Manual:    true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	// Starts in FocusCanvas on profile/overview. Esc unwinds FocusCanvas -> FocusSidebar.
	if got := mustDashboardModel(t, cur).ActiveFocus(); got != dashboard.FocusCanvas {
		t.Fatalf("initial focus = %v, want FocusCanvas", got)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if got := mustDashboardModel(t, cur).ActiveFocus(); got != dashboard.FocusSidebar {
		t.Fatalf("after Esc from FocusCanvas focus = %v, want FocusSidebar", got)
	}
	if !strings.Contains(cur.View().Content, "▸ Navigation") {
		t.Fatalf("expected NO_COLOR ▸ Navigation marker when FocusSidebar active:\n%s", cur.View().Content)
	}

	// Esc on base FocusSidebar is a strict NO-OP (never quits).
	var escCmd tea.Cmd
	cur, escCmd = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if escCmd != nil || mustDashboardModel(t, cur).ActiveFocus() != dashboard.FocusSidebar {
		t.Fatalf("Esc on base FocusSidebar must be a no-op, got cmd=%v focus=%v", escCmd, mustDashboardModel(t, cur).ActiveFocus())
	}

	// Walk all 9 routes down via 'j' while FocusSidebar is active.
	expectedRoutes := dashboard.AllRoutes()
	if len(expectedRoutes) != 9 {
		t.Fatalf("AllRoutes count = %d, want 9", len(expectedRoutes))
	}
	for i, want := range expectedRoutes {
		if got := mustDashboardModel(t, cur).ActiveRoute(); got != want {
			t.Fatalf("step %d: route = %q, want %q", i, got, want)
		}
		var stepCmd tea.Cmd
		cur, stepCmd = cur.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
		cur = runModelCmd(t, cur, stepCmd)
	}
	// Wrapped back to route 0.
	if got := mustDashboardModel(t, cur).ActiveRoute(); got != expectedRoutes[0] {
		t.Fatalf("wrap route = %q, want %q", got, expectedRoutes[0])
	}

	// Switch FocusSidebar <-> FocusCanvas with Tab, h, and l.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if mustDashboardModel(t, cur).ActiveFocus() != dashboard.FocusCanvas {
		t.Fatal("'l' from sidebar should move focus to FocusCanvas")
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if mustDashboardModel(t, cur).ActiveFocus() != dashboard.FocusSidebar {
		t.Fatal("'h' from canvas should move focus to FocusSidebar")
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if mustDashboardModel(t, cur).ActiveFocus() != dashboard.FocusCanvas {
		t.Fatal("Tab from sidebar should move focus to FocusCanvas")
	}

	// Verify narrow < 88 cols collapses sidebar into toggleable [=] drawer ('b').
	cur, _ = cur.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	narrowClosed := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(narrowClosed, "[=]") {
		t.Fatalf("expected [☰]/[=] drawer trigger button at 80x24:\n%s", narrowClosed)
	}
	if strings.Contains(narrowClosed, "ALL PROFILES") {
		t.Fatalf("did not expect permanent sidebar visible at 80x24 when drawer closed:\n%s", narrowClosed)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	narrowOpen := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(narrowOpen, "ALL PROFILES") || !strings.Contains(narrowOpen, "Always Blocked") {
		t.Fatalf("expected drawer open at 80x24 after 'b':\n%s", narrowOpen)
	}
	// Esc closes FocusCanvas -> FocusSidebar, and Enter on selected route closes drawer back to FocusCanvas.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	narrowAfterEnter := stripDashboardANSI(cur.View().Content)
	if strings.Contains(narrowAfterEnter, "ALL PROFILES") {
		t.Fatalf("expected Enter from drawer to close drawer to canvas:\n%s", narrowAfterEnter)
	}

	// 'q' when clean emits tea.Quit.
	_, qCmd := cur.Update(tea.KeyPressMsg{Code: 'q', Text: "q"})
	if qCmd == nil {
		t.Fatal("expected tea.Quit command on 'q' when clean")
	}
	if _, isQuit := qCmd().(tea.QuitMsg); !isQuit {
		t.Fatalf("expected QuitMsg on 'q'")
	}
}

func TestSPANoColorSmallViewportsAndBalancedZones(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("COLORFGBG", "0;15")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	sizes := [][2]int{{120, 36}, {80, 24}, {40, 12}, {18, 8}}
	for _, r := range dashboard.AllRoutes() {
		for _, sz := range sizes {
			m := dashboard.NewModel(dashboard.Config{
				ConfigDir:    cfgDir,
				CWD:          cfgDir,
				HomeDir:      cfgDir,
				Cols:         sz[0],
				Rows:         sz[1],
				InitialRoute: r,
				Output:       io.Discard,
				Deps:         testStubDeps(),
			})
			assertBalancedZoneMarkers(t, string(r), dashboard.RenderActiveCanvasPreScanForTest(m))
			view := m.View().Content
			if strings.TrimSpace(view) == "" {
				t.Fatalf("route=%s size=%dx%d rendered empty", r, sz[0], sz[1])
			}
			if sgrColorRE.MatchString(view) {
				t.Fatalf("NO_COLOR=1 route=%s size=%dx%d emitted SGR color:\n%q", r, sz[0], sz[1], view)
			}
			lines := strings.Split(view, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("route=%s size=%dx%d height %d > %d", r, sz[0], sz[1], len(lines), sz[1])
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > sz[0] {
					t.Fatalf("route=%s size=%dx%d line %d width %d > %d: %q", r, sz[0], sz[1], i, w, sz[0], l)
				}
			}

			// Also verify narrow drawer open fits within viewport bounds.
			if sz[0] < 88 {
				next, _ := m.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
				drawerView := mustDashboardModel(t, next).View().Content
				if sgrColorRE.MatchString(drawerView) {
					t.Fatalf("NO_COLOR=1 drawer size=%dx%d emitted SGR color", sz[0], sz[1])
				}
				dLines := strings.Split(drawerView, "\n")
				if len(dLines) > sz[1] {
					t.Fatalf("drawer size=%dx%d height %d > %d", sz[0], sz[1], len(dLines), sz[1])
				}
				for i, l := range dLines {
					if w := lipgloss.Width(l); w > sz[0] {
						t.Fatalf("drawer size=%dx%d line %d width %d > %d: %q", sz[0], sz[1], i, w, sz[0], l)
					}
				}
			}
		}
	}
}

func TestSPAProfileSwitcherNewSetDefaultDeleteFallbackAndCommandPalette(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
		Cols:      120,
		Rows:      36,
		Manual:    true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	// Open Profile Switcher ('p') and create profile "work" with agent "codex".
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	if !strings.Contains(cur.View().Content, "Switch Profile") {
		t.Fatalf("expected Profile Switcher modal:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = sendRunes(t, cur, "work")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "codex")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if got := mustDashboardModel(t, cur).ActiveProfile(); got != "work" {
		t.Fatalf("activeProfile = %q, want work", got)
	}

	// Dirty badge shows on "work" in topbar & Profile Switcher ('p'), plus set default ('s').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	swView := cur.View().Content
	if !strings.Contains(swView, "work") || !strings.Contains(swView, "●") {
		t.Fatalf("expected dirty ● badge on work inside Profile Switcher:\n%s", swView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 's', Text: "s"}) // set "work" as default
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Save to disk.
	cur = commitViaReviewModal(t, cur)

	// Reopen Profile Switcher: deleting built-in default is refused.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	// "default" is first row (alphabetical). Wait: cursor starts on active ("work"); move up to "default".
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !strings.Contains(cur.View().Content, "cannot be deleted") {
		t.Fatalf("expected built-in default refusal:\n%s", cur.View().Content)
	}

	// Move back to "work" (current default), press 'D' -> Replacement Default Picker -> Enter confirms fallback to "default".
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !strings.Contains(cur.View().Content, "Replace Default Profile") {
		t.Fatalf("expected default replacement picker:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := mustDashboardModel(t, cur).ActiveProfile(); got != "default" {
		t.Fatalf("after deleting active default profile, activeProfile = %q, want fallback default", got)
	}
	cur = commitViaReviewModal(t, cur)

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := loaded.Contexts["work"]; exists || loaded.DefaultContext != "default" {
		t.Fatalf("unexpected contexts/default after delete: default=%q contexts=%v", loaded.DefaultContext, loaded.Contexts)
	}

	// Filter inside Profile Switcher ('/') & cancel with two-step Esc.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "claude")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // clears filter
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // closes filter
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc}) // closes switcher

	// Open Command Palette (':'), filter to "Run First-Run Setup", press Enter -> opens Setup modal!
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ':', Text: ":"})
	if !strings.Contains(cur.View().Content, "Command Palette") {
		t.Fatalf("expected Command Palette modal:\n%s", cur.View().Content)
	}
	cur = sendRunes(t, cur, "First-Run")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "First-Run Setup") {
		t.Fatalf("expected First-Run Setup launched from Command Palette:\n%s", cur.View().Content)
	}
	// Esc unwinds back out of Setup modal to Overview canvas.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if strings.Contains(cur.View().Content, "Step 1") || mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("expected Esc to close Setup modal back to Overview:\n%s", cur.View().Content)
	}
	_ = slices.Contains([]string{"default"}, "default")
}

func TestSPAMouseTopBarDrawerAndSidebarClicks(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      120,
		Rows:      36,
		Manual:    true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	view := cur.View().Content
	dashboard.WaitZoneForTest(t, "spa-profile")
	dashboard.WaitZoneForTest(t, "spa-cmd")
	dashboard.WaitZoneForTest(t, dashboard.SidebarRouteZoneIDForTest(dashboard.RouteSharedBlocked))

	// Click "Always Blocked" in Sidebar -> switches route cleanly!
	rx, ry, ok := findViewCoords(view, "Always Blocked")
	if !ok {
		t.Fatalf("Always Blocked missing from sidebar:\n%s", view)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: rx, Y: ry, Button: tea.MouseLeft})
	if got := mustDashboardModel(t, cur).ActiveRoute(); got != dashboard.RouteSharedBlocked {
		t.Fatalf("clicking Always Blocked gave route %q, want %q", got, dashboard.RouteSharedBlocked)
	}

	// Click Profile pill in TopBar -> opens Profile Switcher.
	px, py, ok := findViewCoords(view, "▾ default")
	if !ok {
		t.Fatalf("profile pill missing in topbar:\n%s", view)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: px, Y: py, Button: tea.MouseLeft})
	if !strings.Contains(cur.View().Content, "Switch Profile") {
		t.Fatalf("clicking topbar profile pill did not open Switch Profile modal:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// Resize to <88 (80x24) and click [=] drawer trigger -> opens drawer!
	cur, _ = cur.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	narrow := cur.View().Content
	dashboard.WaitZoneForTest(t, "spa-drawer")
	dx, dy, ok := findViewCoords(narrow, "[=]")
	if !ok {
		t.Fatalf("[=] trigger missing at 80x24:\n%s", narrow)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: dx, Y: dy, Button: tea.MouseLeft})
	drawerView := cur.View().Content
	if !strings.Contains(drawerView, "Isolation Presets") {
		t.Fatalf("clicking [=] did not open drawer:\n%s", drawerView)
	}
}

func TestSPAViewFlagsAndPasteMsgRouting(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	standalone := dashboard.NewModel(dashboard.Config{
		ConfigDir:    cfgDir,
		CWD:          cfgDir,
		HomeDir:      cfgDir,
		Cols:         100,
		Rows:         30,
		UseAltScreen: true,
		Manual:       true,
		Embedded:     false,
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	sv := standalone.View()
	if !sv.AltScreen || sv.DisableBracketedPasteMode || sv.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("unexpected standalone view flags: alt=%v disablePaste=%v mouse=%v", sv.AltScreen, sv.DisableBracketedPasteMode, sv.MouseMode)
	}

	embedded := dashboard.NewModel(dashboard.Config{
		ConfigDir:    cfgDir,
		CWD:          cfgDir,
		HomeDir:      cfgDir,
		Cols:         100,
		Rows:         30,
		UseAltScreen: true,
		Embedded:     true,
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	ev := embedded.View()
	if ev.AltScreen || !ev.DisableBracketedPasteMode || ev.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("unexpected embedded view flags: alt=%v disablePaste=%v mouse=%v", ev.AltScreen, ev.DisableBracketedPasteMode, ev.MouseMode)
	}

	// PasteMsg when not capturing is swallowed cleanly without quitting or mutating.
	var cur tea.Model = standalone
	cur, cmd := cur.Update(tea.PasteMsg{Content: "qpw"})
	if cmd != nil || mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("unexpected action on uncaptured PasteMsg: cmd=%v route=%q", cmd, mustDashboardModel(t, cur).ActiveRoute())
	}
}
