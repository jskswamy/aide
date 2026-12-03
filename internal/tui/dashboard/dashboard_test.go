package dashboard_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/usage"
)

var sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)

var dashANSIRE = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

func stripDashboardANSI(s string) string {
	return dashANSIRE.ReplaceAllString(s, "")
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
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
		ScanAgents: func() []string { return []string{"claude"} },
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
					Report:        usage.Report{Scope: scope, TotalCostUSD: 1.23, TotalTokens: 100},
				},
			}
		},
	}
}

func TestDashboardAutoAreaSelection(t *testing.T) {
	t.Parallel()

	emptyDir := t.TempDir()
	mMissing := dashboard.NewModel(dashboard.Config{
		ConfigDir: emptyDir,
		CWD:       emptyDir,
		HomeDir:   emptyDir,
		Cols:      100,
		Rows:      28,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mMissing.ActiveArea() != dashboard.AreaOnboarding {
		t.Fatalf("missing config.yaml selected %q, want AreaOnboarding", mMissing.ActiveArea())
	}

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)
	mPresent := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      100,
		Rows:      28,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mPresent.ActiveArea() != dashboard.AreaHome {
		t.Fatalf("existing config.yaml selected %q, want AreaHome", mPresent.ActiveArea())
	}

	mEmbedded := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      100,
		Rows:      28,
		Embedded:  true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	if mEmbedded.ActiveArea() != dashboard.AreaProfiles {
		t.Fatalf("embedded existing config.yaml selected %q, want AreaProfiles", mEmbedded.ActiveArea())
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

func TestDashboardNavigationAndRapidDigitBurst(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var usageCalled int
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		usageCalled++
		return usage.CacheResult{
			State: usage.CacheFresh,
			Snapshot: &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				UpdatedAt:     time.Now().UTC(),
				Report:        usage.Report{Scope: scope, TotalCostUSD: 9.87, TotalTokens: 2500},
			},
		}
	}

	m := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      110,
		Rows:      32,
		Output:    io.Discard,
		Deps:      deps,
	})

	// Rapid "2","3","4","5" digit burst must land on Usage and return loadUsage cmd.
	var cur tea.Model = m
	var lastCmd tea.Cmd
	for _, r := range []rune{'2', '3', '4', '5'} {
		cur, lastCmd = cur.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	dm := mustDashboardModel(t, cur)
	if dm.ActiveArea() != dashboard.AreaUsage {
		t.Fatalf("after 2,3,4,5 burst ActiveArea() = %q, want AreaUsage", dm.ActiveArea())
	}
	if lastCmd == nil {
		t.Fatal("expected AreaUsage activation to return loadUsage tea.Cmd")
	}
	msg := lastCmd()
	cur, _ = dm.Update(msg)
	dm = mustDashboardModel(t, cur)
	view := dm.View().Content
	if !strings.Contains(view, "$9.87") || !strings.Contains(view, "2.5K") {
		t.Fatalf("AreaUsage view missing loaded spend/tokens:\n%s", view)
	}
	if usageCalled == 0 {
		t.Fatal("expected LoadUsage callback to run")
	}

	// Tab and Shift+Tab wrap cleanly through 0:Home.
	cur, _ = dm.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaHome {
		t.Fatalf("Tab from AreaUsage = %q, want AreaHome", got)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaUsage {
		t.Fatalf("Shift+Tab from AreaHome = %q, want AreaUsage", got)
	}

	// Bracketed paste when not capturing input is swallowed and does not trigger navigation or quit.
	cur, lastCmd = cur.Update(tea.PasteMsg{Content: "q1234"})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaUsage {
		t.Fatalf("after PasteMsg while not capturing ActiveArea() = %q, want AreaUsage", got)
	}
	if lastCmd != nil {
		t.Fatalf("expected nil cmd after swallowed PasteMsg, got %v", lastCmd)
	}
}

func TestDashboardNoColorAndSmallViewports(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("COLORFGBG", "0;15")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	for _, area := range []dashboard.Area{
		dashboard.AreaHome,
		dashboard.AreaOnboarding,
		dashboard.AreaProfiles,
		dashboard.AreaCapabilities,
		dashboard.AreaProvision,
		dashboard.AreaUsage,
	} {
		for _, sz := range [][2]int{{80, 24}, {40, 12}, {18, 8}, {110, 32}} {
			m := dashboard.NewModel(dashboard.Config{
				ConfigDir:   cfgDir,
				CWD:         cfgDir,
				HomeDir:     cfgDir,
				Cols:        sz[0],
				Rows:        sz[1],
				InitialArea: area,
				Output:      io.Discard,
				Deps:        testStubDeps(),
			})
			view := m.View().Content
			if strings.TrimSpace(view) == "" {
				t.Fatalf("area=%s size=%dx%d rendered empty view", area, sz[0], sz[1])
			}
			if sgrColorRE.MatchString(view) {
				t.Fatalf("NO_COLOR=1 area=%s size=%dx%d emitted SGR color:\n%q", area, sz[0], sz[1], view)
			}
			lines := strings.Split(view, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("area=%s size=%dx%d exceeded height: %d > %d", area, sz[0], sz[1], len(lines), sz[1])
			}
			for i, line := range lines {
				if w := lipgloss.Width(line); w > sz[0] {
					t.Fatalf("area=%s size=%dx%d line %d width %d > %d: %q", area, sz[0], sz[1], i, w, sz[0], line)
				}
			}
		}
	}
}

func TestDashboardRunEmbeddedAndResizeNoAltScreenLeak(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	inR, inW := io.Pipe()
	resizeCh := make(chan [2]int, 2)
	var out syncBuffer

	errCh := make(chan error, 1)
	go func() {
		errCh <- dashboard.Run(context.Background(), dashboard.Config{
			ConfigDir:    cfgDir,
			CWD:          cfgDir,
			HomeDir:      cfgDir,
			Cols:         90,
			Rows:         24,
			Embedded:     true,
			UseAltScreen: false,
			Input:        inR,
			Output:       &out,
			ResizeCh:     resizeCh,
			Deps:         testStubDeps(),
		})
	}()

	resizeCh <- [2]int{80, 22}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(stripDashboardANSI(out.String()), "Profiles & Match Rules") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(stripDashboardANSI(out.String()), "Profiles & Match Rules") {
		t.Fatalf("embedded Run did not render:\n%q", out.String())
	}

	_, _ = inW.Write([]byte("q"))
	close(resizeCh)

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("dashboard.Run error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for dashboard.Run exit on q")
	}
	_ = inW.Close()

	if strings.Contains(out.String(), "\x1b[?1049l") {
		t.Fatalf("embedded dashboard emitted \\x1b[?1049l:\n%q", out.String())
	}
	if !strings.Contains(out.String(), "\x1b[?1002h") {
		t.Fatalf("embedded dashboard did not enable mouse cell motion (\\x1b[?1002h):\n%q", out.String())
	}
	if !strings.Contains(out.String(), "\x1b[?1002l") {
		t.Fatalf("embedded dashboard did not disable mouse cell motion on exit (\\x1b[?1002l):\n%q", out.String())
	}
	if !strings.Contains(stripDashboardANSI(out.String()), "q/Esc/Ctrl+C:back to modal") {
		t.Fatalf("embedded footer hint mismatch:\n%s", out.String())
	}
}

func TestDashboardReloadsStateAfterOnboardingApply(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	xdgData := filepath.Join(home, ".local", "share")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_DATA_HOME", xdgData)

	configDir := filepath.Join(xdgConfig, "aide")
	projectDir := t.TempDir()

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(home, "keys.txt")
	if err := os.WriteFile(keyPath, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var docCalls, usageCalls int
	deps := testStubDeps()
	deps.DiscoverAgeKey = func() (*secrets.AgeIdentity, error) {
		return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath}, nil
	}
	deps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{{PublicKey: id.Recipient().String(), Source: keyPath}}, nil
	}
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		docCalls++
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, nil), nil
	}
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		usageCalls++
		return usage.CacheResult{
			State: usage.CacheFresh,
			Snapshot: &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				UpdatedAt:     time.Now().UTC(),
				Report:        usage.Report{Scope: scope, TotalCostUSD: 1.23, TotalTokens: 100},
			},
		}
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: configDir,
		CWD:       projectDir,
		HomeDir:   home,
		Cols:      110,
		Rows:      32,
		Output:    io.Discard,
		Deps:      deps,
	})
	if !strings.Contains(cur.View().Content, "uninitialized") {
		t.Fatalf("expected uninitialized header before onboarding:\n%s", cur.View().Content)
	}

	cur = runModelCmd(t, cur, cur.Init())
	// Visit Area 4 and Area 5 before onboarding so their loaded flags are initially true.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	cur = runModelCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	cur = runModelCmd(t, cur, cmd)
	if docCalls != 1 || usageCalls != 1 {
		t.Fatalf("expected initial Area 4/5 loads once, got doc=%d usage=%d", docCalls, usageCalls)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '1', Text: "1"})

	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> 2
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 2 -> 3
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})  // anthropic
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // secret input
	cur = sendRunes(t, cur, "sk-ant-reload-check")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 4
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)

	viewAfter := cur.View().Content
	if strings.Contains(viewAfter, "uninitialized") {
		t.Fatalf("header still says uninitialized after onboarding apply:\n%s", viewAfter)
	}
	headerLine := strings.Split(viewAfter, "\n")[0]
	if !strings.Contains(headerLine, "aide config  config: ") {
		t.Fatalf("header missing config prefix after onboarding apply:\n%s", headerLine)
	}

	// Switch to Area 2 (Profiles) without pressing Ctrl+R and inspect Secret & Gateways.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	profView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(profView, "Secret (k): default") {
		t.Fatalf("Area 2 did not reflect newly onboarded secret store without Ctrl+R:\n%s", profView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"}) // Match Rules
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"}) // Sandbox
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"}) // Gateways
	gwView := cur.View().Content
	if !strings.Contains(gwView, "anthropic") {
		t.Fatalf("Area 2 Gateways did not reflect newly onboarded anthropic gateway without Ctrl+R:\n%s", gwView)
	}

	// Saving ('w') in Area 2 must NOT clobber the newly onboarded config.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	_ = cur.View().Content
	loaded, err := config.Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("config.Load after Area 2 save: %v", err)
	}
	if loaded.Contexts["default"].Secret != "default" {
		t.Fatalf("default.Secret = %q, want default (clobbered by stale state?)", loaded.Contexts["default"].Secret)
	}
	if _, ok := loaded.Contexts["default"].Gateways["anthropic"]; !ok {
		t.Fatalf("default.Gateways missing anthropic after Area 2 save: %+v", loaded.Contexts["default"].Gateways)
	}

	// Visiting Area 4 and Area 5 after onboarding apply must reload against the new config.
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	cur = runModelCmd(t, cur, cmd)
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	cur = runModelCmd(t, cur, cmd)
	_ = cur.View().Content
	if docCalls != 2 || usageCalls != 2 {
		t.Fatalf("expected Area 4/5 reload after onboarding apply, got doc=%d usage=%d", docCalls, usageCalls)
	}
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

func TestDashboardHomeScreenAndMouseInteraction(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      110,
		Rows:      34,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	homeView := cur.View().Content
	for _, want := range []string{
		"Default Agent: claude (Standard)",
		"Profiles: 1",
		"1. Onboarding, Secrets & Age Key",
		"2. Default Agent & Profiles",
		"3. Capabilities & Tool Packs",
		"4. Skillshare, MCP & Doctor",
		"5. Usage & Spend",
		"6. Sandbox, Guards & Network",
		"7. LLM Gateways & Routing",
	} {
		if !strings.Contains(homeView, want) {
			t.Fatalf("Home view missing %q:\n%s", want, homeView)
		}
	}

	// Wait briefly for bubblezone's background worker to process zone.Scan from homeView.
	time.Sleep(25 * time.Millisecond)

	// 1. Click on "3:Capabilities" in TabBar -> switches to AreaCapabilities.
	tabX, tabY, ok := findViewCoords(homeView, "3:Capabilities")
	if !ok {
		t.Fatalf("missing 3:Capabilities tab in view:\n%s", homeView)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: tabX, Y: tabY, Button: tea.MouseLeft})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaCapabilities {
		t.Fatalf("after clicking 3:Capabilities tab ActiveArea() = %q, want AreaCapabilities", got)
	}

	// 2. Render Capabilities view, wheel down to move selection, then click a list item.
	capView1 := cur.View().Content
	time.Sleep(25 * time.Millisecond)
	cur, _ = cur.Update(tea.MouseWheelMsg{X: 10, Y: 10, Button: tea.MouseWheelDown})
	capView2 := cur.View().Content
	if capView2 == capView1 {
		t.Fatalf("expected mouse wheel down to advance capability cursor/detail:\n%s", capView2)
	}

	// Find a non-selected capability row (starts with "  " inside left panel) and click it.
	var itemX, itemY int
	var itemLabel string
	for row, line := range strings.Split(capView2, "\n") {
		if row < 5 || !strings.Contains(line, "[builtin]") {
			continue
		}
		if strings.Contains(line, "> ") {
			continue
		}
		// Locate "[builtin]" which is always inside the left box item row.
		if idx := strings.Index(line, "[builtin]"); idx > 0 {
			itemX = len([]rune(line[:idx]))
			itemY = row
			leftText := strings.Split(line, "[builtin]")[0]
			itemLabel = strings.TrimSpace(strings.TrimLeft(leftText, "│┃ "))
			itemLabel = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(itemLabel, "[ ]"), "[x]"))
			break
		}
	}
	if itemLabel == "" {
		t.Fatalf("could not find non-selected [builtin] item row in:\n%s", capView2)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: itemX, Y: itemY, Button: tea.MouseLeft})
	capView3 := cur.View().Content
	if !strings.Contains(capView3, "> [x] "+itemLabel) && !strings.Contains(capView3, "> [ ] "+itemLabel) {
		t.Fatalf("expected left click at (%d,%d) to select/toggle %q, got:\n%s", itemX, itemY, itemLabel, capView3)
	}

	// 3. Pressing Esc from a sub-area returns to AreaHome; clicking Home card 6 opens Capabilities -> Guards & Network.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaHome {
		t.Fatalf("Esc from AreaCapabilities = %q, want AreaHome", got)
	}
	homeView2 := cur.View().Content
	time.Sleep(25 * time.Millisecond)
	cardX, cardY, ok := findViewCoords(homeView2, "6. Sandbox, Guards & Network")
	if !ok {
		t.Fatalf("missing Home card 6 in:\n%s", homeView2)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: cardX, Y: cardY, Button: tea.MouseLeft})
	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaCapabilities {
		t.Fatalf("clicking Home card 6 opened %q, want AreaCapabilities", got)
	}
	if !strings.Contains(cur.View().Content, "Left/Right:target") {
		t.Fatalf("expected Home card 6 to open Guards & Network section, got:\n%s", cur.View().Content)
	}
}

func TestDashboardHomeShortcutsAndNoHKeyHijack(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	newHome := func() tea.Model {
		return dashboard.NewModel(dashboard.Config{
			ConfigDir: cfgDir,
			CWD:       cfgDir,
			HomeDir:   cfgDir,
			Cols:      110,
			Rows:      34,
			Output:    io.Discard,
			Deps:      testStubDeps(),
		})
	}

	// Home shortcuts 1..5 match top tabs 1..5; 'h' inside sub-area stays in sub-area; '0' returns Home.
	cases := []struct {
		key  rune
		want dashboard.Area
	}{
		{'1', dashboard.AreaOnboarding},
		{'2', dashboard.AreaProfiles},
		{'3', dashboard.AreaCapabilities},
		{'4', dashboard.AreaProvision},
		{'5', dashboard.AreaUsage},
		{'6', dashboard.AreaCapabilities},
		{'7', dashboard.AreaProfiles},
	}
	for _, tc := range cases {
		m := newHome()
		cur, _ := m.Update(tea.KeyPressMsg{Code: tc.key, Text: string(tc.key)})
		if got := mustDashboardModel(t, cur).ActiveArea(); got != tc.want {
			t.Fatalf("Home key %q opened %q, want %q", tc.key, got, tc.want)
		}
		// Pressing 'h' must NOT jump back to AreaHome.
		cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
		if got := mustDashboardModel(t, cur).ActiveArea(); got != tc.want {
			t.Fatalf("pressing 'h' inside %q jumped to %q", tc.want, got)
		}
		// Pressing '0' returns to AreaHome.
		cur, _ = cur.Update(tea.KeyPressMsg{Code: '0', Text: "0"})
		if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaHome {
			t.Fatalf("pressing '0' inside %q went to %q, want AreaHome", tc.want, got)
		}
	}
}

func TestDashboardSectionNavigationKeysAndMousePills(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      110,
		Rows:      34,
		Embedded:  true,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})

	if got := mustDashboardModel(t, cur).ActiveArea(); got != dashboard.AreaProfiles {
		t.Fatalf("embedded initial area = %q, want AreaProfiles", got)
	}

	// Verify 2:Profiles renders updated section hint and starts on Identity.
	v0 := cur.View().Content
	if !strings.Contains(v0, "(←/→ or [/]:section  f:pane)") {
		t.Fatalf("expected updated Profiles section pill hint, got:\n%s", v0)
	}
	if !strings.Contains(v0, "Agent (a):") {
		t.Fatalf("expected initial Identity section content, got:\n%s", v0)
	}

	// Forward navigation: Right -> Match Rules, l -> Sandbox, ] -> Gateways, Right -> wraps to Identity.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(cur.View().Content, "t:test CWD") {
		t.Fatalf("expected Right to enter Match Rules section, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !strings.Contains(cur.View().Content, "Sandbox mode (m):") {
		t.Fatalf("expected 'l' to enter Sandbox section, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if !strings.Contains(cur.View().Content, "u:gateway_choice") {
		t.Fatalf("expected ']' to enter Gateways section, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(cur.View().Content, "Agent (a):") {
		t.Fatalf("expected Right from Gateways to wrap to Identity, got:\n%s", cur.View().Content)
	}

	// Backward navigation: Left -> Gateways, h -> Sandbox, [ -> Match Rules, Left -> Identity.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if !strings.Contains(cur.View().Content, "u:gateway_choice") {
		t.Fatalf("expected Left from Identity to wrap to Gateways, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if !strings.Contains(cur.View().Content, "Sandbox mode (m):") {
		t.Fatalf("expected 'h' from Gateways to enter Sandbox, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	if !strings.Contains(cur.View().Content, "t:test CWD") {
		t.Fatalf("expected '[' from Sandbox to enter Match Rules, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if !strings.Contains(cur.View().Content, "Agent (a):") {
		t.Fatalf("expected Left from Match Rules to enter Identity, got:\n%s", cur.View().Content)
	}

	// Mouse clicks on all 4 section pills in 2:Profiles.
	pillCases := []struct {
		label string
		want  string
	}{
		{"Match Rules", "t:test CWD"},
		{"Sandbox", "Sandbox mode (m):"},
		{"Gateways", "u:gateway_choice"},
		{"Identity", "Agent (a):"},
	}
	for _, pc := range pillCases {
		v := cur.View().Content
		time.Sleep(25 * time.Millisecond)
		var px, py int
		var ok bool
		for row, line := range strings.Split(v, "\n") {
			if strings.Contains(line, "Section:") {
				if idx := strings.Index(line, pc.label); idx >= 0 {
					px = len([]rune(line[:idx]))
					py = row
					ok = true
					break
				}
			}
		}
		if !ok {
			t.Fatalf("could not find section pill %q in view:\n%s", pc.label, v)
		}
		cur, _ = cur.Update(tea.MouseClickMsg{X: px, Y: py, Button: tea.MouseLeft})
		if !strings.Contains(cur.View().Content, pc.want) {
			t.Fatalf("clicking %q pill did not switch section (want %q), got:\n%s", pc.label, pc.want, cur.View().Content)
		}
	}

	// Switch to 4:Provision & Doctor and verify '[' / ']' and Doctor Left/Right/h/l switching.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	cur = runModelCmd(t, cur, cmd)
	// Narrow width (< 88) renders only the focused pane so Sync vs Doctor focus is directly observable.
	cur, _ = cur.Update(tea.WindowSizeMsg{Width: 76, Height: 28})
	if !strings.Contains(cur.View().Content, "Provisioning Sync") {
		t.Fatalf("expected initial Sync pane in narrow 4:Provision & Doctor, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	if !strings.Contains(cur.View().Content, "Doctor: 0 err") {
		t.Fatalf("expected ']' to switch to Doctor pane, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '[', Text: "["})
	if !strings.Contains(cur.View().Content, "Provisioning Sync") {
		t.Fatalf("expected '[' to switch back to Sync pane, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if !strings.Contains(cur.View().Content, "Provisioning Sync") {
		t.Fatalf("expected Left from Doctor pane to switch to Sync pane, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h', Text: "h"})
	if !strings.Contains(cur.View().Content, "Provisioning Sync") {
		t.Fatalf("expected 'h' from Doctor pane to switch to Sync pane, got:\n%s", cur.View().Content)
	}

	// 3:Capabilities: Custom Caps and never_allow sections support Left/Right/h/l switching.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: ']', Text: "]"}) // Custom Caps
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyRight})                     // -> never_allow
	if !strings.Contains(cur.View().Content, "never_allow_env") {
		t.Fatalf("expected Right in Custom Caps to enter never_allow, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h', Text: "h"}) // -> Custom Caps
	if !strings.Contains(cur.View().Content, "n:new  Enter/e:edit") {
		t.Fatalf("expected 'h' in never_allow to return to Custom Caps, got:\n%s", cur.View().Content)
	}

	// 5:Usage: Left/Right/h/l/[/] cycle Overview -> Trends -> Breakdown -> Sessions.
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '5', Text: "5"})
	cur = runModelCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	if !strings.Contains(cur.View().Content, "Trends: Daily") {
		t.Fatalf("expected Right in Usage to switch to Trends view, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'l', Text: "l"})
	if !strings.Contains(cur.View().Content, "Breakdown: By Agent") {
		t.Fatalf("expected 'l' in Usage to switch to Breakdown view, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	if !strings.Contains(cur.View().Content, "Trends: Daily") {
		t.Fatalf("expected Left in Usage to switch back to Trends view, got:\n%s", cur.View().Content)
	}
}

func TestDashboardViewFlagsStandaloneVsEmbedded(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)

	standalone := dashboard.NewModel(dashboard.Config{
		ConfigDir:    cfgDir,
		CWD:          cfgDir,
		HomeDir:      cfgDir,
		Cols:         80,
		Rows:         24,
		UseAltScreen: true,
		Embedded:     false,
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	sv := standalone.View()
	if !sv.AltScreen {
		t.Fatal("standalone View().AltScreen = false, want true")
	}
	if sv.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("standalone View().MouseMode = %v, want MouseModeCellMotion", sv.MouseMode)
	}
	if sv.DisableBracketedPasteMode {
		t.Fatal("standalone View().DisableBracketedPasteMode = true, want false")
	}
	if sv.KeyboardEnhancements != (tea.KeyboardEnhancements{}) {
		t.Fatalf("standalone View().KeyboardEnhancements = %+v, want zero value", sv.KeyboardEnhancements)
	}

	embedded := dashboard.NewModel(dashboard.Config{
		ConfigDir:    cfgDir,
		CWD:          cfgDir,
		HomeDir:      cfgDir,
		Cols:         80,
		Rows:         24,
		UseAltScreen: true,
		Embedded:     true,
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	ev := embedded.View()
	if ev.AltScreen {
		t.Fatal("embedded View().AltScreen = true, want false")
	}
	if !ev.DisableBracketedPasteMode {
		t.Fatal("embedded View().DisableBracketedPasteMode = false, want true")
	}
	if ev.MouseMode != tea.MouseModeCellMotion {
		t.Fatalf("embedded View().MouseMode = %v, want MouseModeCellMotion", ev.MouseMode)
	}
	if ev.KeyboardEnhancements != (tea.KeyboardEnhancements{}) {
		t.Fatalf("embedded View().KeyboardEnhancements = %+v, want zero value", ev.KeyboardEnhancements)
	}
}

func TestDashboardPasteMsgFilterRouting(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)
	cfg, err := config.Load(cfgDir, cfgDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Contexts["work"] = config.Context{Agent: "codex", Profile: "work"}
	if err := config.WriteConfigTo(cfg, filepath.Join(cfgDir, "config.yaml")); err != nil {
		t.Fatal(err)
	}

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{ID: "find-alpha", Severity: doctor.SeverityWarning, Message: "Alpha warning"},
			{ID: "find-zebra", Severity: doctor.SeverityWarning, Message: "Zebra warning"},
		}), nil
	}
	deps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{
			{PublicKey: "age1alpha000000000000000000000000000000000000000000000000000000", Label: "alpha-key"},
			{PublicKey: "age1zebra000000000000000000000000000000000000000000000000000000", Label: "zebra-key"},
		}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       cfgDir,
		HomeDir:   cfgDir,
		Cols:      110,
		Rows:      34,
		Output:    io.Discard,
		Deps:      deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// 1. HomeModel: paste into filter bar filters cards and resets cursor/offset.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur, _ = cur.Update(tea.PasteMsg{Content: "Gateways"})
	homeView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(homeView, "7. LLM Gateways & Routing") || strings.Contains(homeView, "1. Onboarding, Secrets & Age Key") {
		t.Fatalf("expected Home filter paste to show only Gateways card:\n%s", homeView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 2. AreaCapabilities: paste into capList filter bar.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur, _ = cur.Update(tea.PasteMsg{Content: "github"})
	capView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(capView, "github") {
		t.Fatalf("expected AreaCapabilities filter paste to match github:\n%s", capView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 3. AreaProfiles: paste into profileList filter bar.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur, _ = cur.Update(tea.PasteMsg{Content: "work"})
	profView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(profView, "work") || strings.Contains(profView, "> default") {
		t.Fatalf("expected AreaProfiles filter paste to filter to work:\n%s", profView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 4. AreaProvision: paste into Doctor findingList filter bar.
	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
	cur = runModelCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur, _ = cur.Update(tea.PasteMsg{Content: "Zebra"})
	provView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(provView, "Zebra warning") || strings.Contains(provView, "Alpha warning") {
		t.Fatalf("expected AreaProvision Doctor filter paste to filter to Zebra warning:\n%s", provView)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})

	// 5. AreaOnboarding: paste into ageList filter bar.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '1', Text: "1"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur, _ = cur.Update(tea.PasteMsg{Content: "zebra-key"})
	onbView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(onbView, "zebra-key") || strings.Contains(onbView, "alpha-key") {
		t.Fatalf("expected AreaOnboarding ageList filter paste to filter to zebra-key:\n%s", onbView)
	}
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

func TestDashboardShortAndNarrowNoUnclosedZoneMarkers(t *testing.T) {
	t.Setenv("NO_COLOR", "1")

	cfgDir := t.TempDir()
	writeTestConfig(t, cfgDir)
	// Add a second profile so narrow AreaProfiles FilterList rows reach 20+ cols.
	extraCfg := "default_profile: work\nprofiles:\n  work:\n    agent: claude\n    sandbox: false\n  personal:\n    agent: codex\n    sandbox: false\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(extraCfg), 0o600); err != nil {
		t.Fatalf("write multi-profile config: %v", err)
	}

	sizes := [][2]int{
		{80, 14},
		{80, 10},
		{40, 12},
		{24, 12},
		{18, 8},
	}

	mustDash := func(t *testing.T, tm tea.Model) dashboard.Model {
		t.Helper()
		dm, ok := tm.(dashboard.Model)
		if !ok {
			t.Fatalf("expected dashboard.Model, got %T", tm)
		}
		return dm
	}

	for _, sz := range sizes {
		cols, rows := sz[0], sz[1]
		newDash := func() tea.Model {
			return dashboard.NewModel(dashboard.Config{
				ConfigDir: cfgDir,
				CWD:       cfgDir,
				HomeDir:   cfgDir,
				Cols:      cols,
				Rows:      rows,
				Output:    io.Discard,
				Deps:      testStubDeps(),
			})
		}

		// 1. AreaHome (normal + filtering mode).
		home := newDash()
		assertBalancedZoneMarkers(t, "AreaHome", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, home)))
		home, _ = home.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
		assertBalancedZoneMarkers(t, "AreaHome filtering", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, home)))

		// 2. AreaProfiles (left pane focused + right pane focused).
		prof := newDash()
		prof, _ = prof.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
		assertBalancedZoneMarkers(t, "AreaProfiles left", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, prof)))
		prof, _ = prof.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
		assertBalancedZoneMarkers(t, "AreaProfiles right", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, prof)))

		// 3. AreaCapabilities (Browse + Custom Caps sections).
		caps := newDash()
		caps, _ = caps.Update(tea.KeyPressMsg{Code: '3', Text: "3"})
		assertBalancedZoneMarkers(t, "AreaCapabilities browse", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, caps)))
		caps, _ = caps.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
		assertBalancedZoneMarkers(t, "AreaCapabilities custom", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, caps)))

		// 4. AreaProvision (Sync + Doctor panes).
		prov := newDash()
		prov, _ = prov.Update(tea.KeyPressMsg{Code: '4', Text: "4"})
		assertBalancedZoneMarkers(t, "AreaProvision sync", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, prov)))
		prov, _ = prov.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
		assertBalancedZoneMarkers(t, "AreaProvision doctor", dashboard.RenderActiveAreaPreScanForTest(mustDash(t, prov)))
	}
}
