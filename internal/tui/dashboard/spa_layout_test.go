package dashboard_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/usage"
)

func setupHeavyLayoutTestConfig(t *testing.T) (home, configDir string, deps dashboard.Deps) {
	t.Helper()
	home = t.TempDir()
	configDir = filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := strings.Join([]string{
		"default_profile: default",
		"agents:",
		"  claude:",
		"    binary: claude",
		"  codex:",
		"    binary: codex",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	defYAML := strings.Join([]string{
		"agent: claude",
		"match:",
		"  - path: ~/source/github.com/jskswamy/capacities-sync-workspace",
		"  - path: ~/source/github.com/jskswamy/aide-long-rule-path",
		"  - remote: github.com/jskswamy/very-long-repository-name",
		"  - path: ~/work/alpha",
		"  - path: ~/work/beta",
		"capabilities:",
		"  - aws",
		"  - docker",
		"  - git",
		"  - go",
		"  - helm",
		"  - k8s",
		"  - npm",
		"  - python",
		"  - rust",
		"  - ssh",
		"  - terraform",
		"  - uv",
		"  - vault",
		"gateways:",
		"  local:",
		"    no_auth: true",
		"    url: http://127.0.0.1:11434/v1/local-custom-inference-endpoint",
		"sandbox:",
		"  readable_extra:",
		"    - ~/source/github.com/jskswamy/capacities-sync-workspace",
		"    - ~/source/github.com/jskswamy/reference-docs-archive",
		"    - ~/extra/r1",
		"    - ~/extra/r2",
		"    - ~/extra/r3",
		"    - ~/extra/r4",
		"    - ~/extra/r5",
		"    - ~/extra/r6",
		"    - ~/extra/r7",
		"    - ~/extra/r8",
		"  writable_extra:",
		"    - ~/source/github.com/jskswamy/aide/.worktrees/config-profile-editor",
		"    - ~/extra/w1",
		"    - ~/extra/w2",
		"    - ~/extra/w3",
		"    - ~/extra/w4",
		"    - ~/extra/w5",
		"    - ~/extra/w6",
		"    - ~/extra/w7",
		"    - ~/extra/w8",
		"  denied_extra:",
		"    - ~/private/super-secret-company-keys",
		"    - ~/extra/d1",
		"    - ~/extra/d2",
		"    - ~/extra/d3",
		"    - ~/extra/d4",
		"  env_allow:",
		"    - AIDE_CUSTOM_ENDPOINT_OVERRIDE",
		"    - BUILD_CACHE_DIR",
		"    - GOPROXY_MIRROR",
		"  env_deny:",
		"    - INTERNAL_RELEASE_SIGNING_TOKEN",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte(defYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	sandboxYAML := strings.Join([]string{
		"never_allow:",
		"  - ~/.aws/production-credentials-vault",
		"  - ~/source/github.com/jskswamy/private-audit-archive",
		"never_allow_env:",
		"  - CORP_PROD_DEPLOY_TOKEN",
		"  - LEGACY_BILLING_SECRET",
		"sandboxes:",
		"  strict-corp:",
		"    readable_extra:",
		"      - ~/source/github.com/jskswamy/shared-corp-configs",
		"    env_allow:",
		"      - CORP_REGION",
		"  airgap:",
		"    network:",
		"      mode: none",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	deps = testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:       "credential.key-missing",
				Profile:  "default",
				Severity: doctor.SeverityError,
				Subject:  "anthropic-production-gateway",
				Message:  "API key is missing for anthropic-production-gateway in encrypted secret store default",
			},
			{
				ID:       "sandbox.overlap",
				Profile:  "default",
				Severity: doctor.SeverityWarning,
				Subject:  "~/source/github.com/jskswamy/capacities-sync-workspace",
				Message:  "Denied path overlaps with parent writable workspace directory and requires explicit ordering",
				Fix:      doctor.Fix{Argv: []string{"aide", "doctor", "--fix", "sandbox.overlap", "--profile", "default"}},
			},
		}), nil
	}
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		return usage.CacheResult{
			State: usage.CacheFresh,
			Snapshot: &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				UpdatedAt:     now.Add(-2 * time.Minute),
				Report: usage.Report{
					Scope:           scope,
					TotalCostUSD:    205.90,
					TotalTokens:     12_500_000,
					ByAgentIncluded: true,
					Days: []usage.PeriodEntry{
						{
							Period:       now.Format("2006-01-02"),
							TotalCostUSD: 205.90,
							TotalTokens:  12_500_000,
							InputTokens:  2_000_000,
							CacheCreate:  500_000,
							CacheRead:    10_000_000,
							Models:       []string{"claude-opus-4-6"},
						},
					},
					Weeks: []usage.PeriodEntry{
						{
							Period:       now.Format("2006-01-02"),
							TotalCostUSD: 205.90,
							TotalTokens:  12_500_000,
							Models:       []string{"claude-opus-4-6"},
						},
					},
					Agents: []usage.AgentEntry{
						{Agent: "claude", Days: 1, TotalCostUSD: 205.90, TotalTokens: 12_500_000, Models: []string{"claude-opus-4-6"}},
					},
					Models: []usage.ModelEntry{
						{Model: "claude-opus-4-6", Days: 1, TotalCostUSD: 205.90, TotalTokens: 12_500_000},
					},
					Sessions: []usage.Session{
						{
							SessionID:    "sess-layout-01",
							Agent:        "claude",
							Project:      filepath.Join(home, "source", "github.com", "jskswamy", "aide"),
							Title:        "Migrate dashboard to design system",
							LastActivity: now.Format(time.RFC3339),
							TotalCostUSD: 150.40,
							TotalTokens:  9_000_000,
							Models:       []string{"claude-opus-4-6"},
						},
						{
							SessionID:    "sess-layout-02",
							Agent:        "codex",
							Project:      filepath.Join(home, "source", "github.com", "jskswamy", "capacities-sync-workspace"),
							Title:        "Review sandbox rules",
							LastActivity: now.Add(-1 * time.Hour).Format(time.RFC3339),
							TotalCostUSD: 55.50,
							TotalTokens:  3_500_000,
							Models:       []string{"gpt-5.4"},
						},
					},
				},
			},
		}
	}
	return home, configDir, deps
}

func TestSPASidebarZeroTruncationAllRoutesAndBadges(t *testing.T) {
	t.Parallel()
	noColor := true
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	expectedRoutes := []struct {
		route dashboard.Route
		label string
		badge string
	}{
		{dashboard.RouteProfileOverview, "Overview", ""},
		{dashboard.RouteProfileGeneral, "General & Auto-Switch", "5"},
		{dashboard.RouteProfileTools, "Tools & Integrations", "13"},
		{dashboard.RouteProfileProviders, "AI Providers & Keys", "1"},
		{dashboard.RouteProfileAccess, "Access & Isolation", "28"},
		{dashboard.RouteSharedBlocked, "Always Blocked", "4"},
		{dashboard.RouteSharedPresets, "Isolation Presets", "2"},
		{dashboard.RouteSystemHealth, "Health & Sync", ""},
		{dashboard.RouteSystemUsage, "Usage & Cost", ""},
	}

	for _, sz := range [][2]int{{110, 34}, {90, 30}} {
		for _, er := range expectedRoutes {
			var cur tea.Model = dashboard.NewModel(dashboard.Config{
				ConfigDir:    configDir,
				CWD:          home,
				HomeDir:      home,
				Cols:         sz[0],
				Rows:         sz[1],
				InitialRoute: er.route,
				NoColor:      &noColor,
				Output:       io.Discard,
				Deps:         deps,
			})
			cur = runModelCmd(t, cur, cur.Init())
			plain := stripDashboardANSI(cur.View().Content)
			for _, check := range expectedRoutes {
				if !strings.Contains(plain, check.label) {
					t.Fatalf("size=%dx%d active=%s: sidebar missing label %q:\n%s", sz[0], sz[1], er.route, check.label, plain)
				}
				if check.badge != "" && !strings.Contains(plain, check.badge) {
					t.Fatalf("size=%dx%d active=%s: sidebar missing badge %q for %q:\n%s", sz[0], sz[1], er.route, check.badge, check.label, plain)
				}
			}
			// Sidebar border column spans left ~32 chars; ensure no '...' appears inside sidebar lines.
			for rowIdx, line := range strings.Split(plain, "\n") {
				if rowIdx == 0 || rowIdx >= sz[1]-1 {
					continue
				}
				sbPrefix := line
				if r := []rune(line); len(r) > 32 {
					sbPrefix = string(r[:32])
				}
				if strings.Contains(sbPrefix, "...") {
					t.Fatalf("size=%dx%d active=%s: sidebar row %d truncated: %q", sz[0], sz[1], er.route, rowIdx, sbPrefix)
				}
			}
		}
	}

	// Narrow 80x24 drawer open: all route labels fit without truncation!
	var narrow tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir: configDir,
		CWD:       home,
		HomeDir:   home,
		Cols:      80,
		Rows:      24,
		Manual:    true,
		NoColor:   &noColor,
		Output:    io.Discard,
		Deps:      deps,
	})
	narrow = runModelCmd(t, narrow, narrow.Init())
	narrow = pressKey(t, narrow, tea.KeyPressMsg{Code: 'b', Text: "b"})
	plainDrawer := stripDashboardANSI(narrow.View().Content)
	for _, er := range expectedRoutes {
		if !strings.Contains(plainDrawer, er.label) {
			t.Fatalf("80x24 drawer missing route label %q:\n%s", er.label, plainDrawer)
		}
	}
}

func TestSPAHeadingBarAndSubheadingBarColorAndNoColor(t *testing.T) {
	t.Parallel()
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	// Color mode: verify HeadingBar (blue background 44) and SubheadingBar (cyan 36 / bg 40) appear.
	colorMode := false
	for _, r := range dashboard.AllRoutes() {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         110,
			Rows:         34,
			InitialRoute: r,
			NoColor:      &colorMode,
			Output:       io.Discard,
			Deps:         deps,
		})
		cur = runModelCmd(t, cur, cur.Init())
		raw := cur.View().Content
		if !sgrColorRE.MatchString(raw) {
			t.Fatalf("color mode route=%s emitted no SGR color codes", r)
		}
		if !strings.Contains(raw, "38;5;12") {
			t.Fatalf("color mode route=%s missing HeadingBar bright-blue foreground SGR:\n%q", r, raw)
		}
		if !strings.Contains(raw, "38;5;6") {
			t.Fatalf("color mode route=%s missing SubheadingBar cyan foreground SGR:\n%q", r, raw)
		}
		if strings.Contains(raw, "48;5;4") || strings.Contains(raw, "48;5;0") {
			t.Fatalf("color mode route=%s unexpectedly emitted solid ANSI background fill:\n%q", r, raw)
		}
	}

	// NO_COLOR mode: zero SGR colors across all 9 routes.
	noColorMode := true
	for _, r := range dashboard.AllRoutes() {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         110,
			Rows:         34,
			InitialRoute: r,
			NoColor:      &noColorMode,
			Output:       io.Discard,
			Deps:         deps,
		})
		cur = runModelCmd(t, cur, cur.Init())
		raw := cur.View().Content
		if sgrColorRE.MatchString(raw) {
			t.Fatalf("NO_COLOR=1 route=%s emitted forbidden SGR color:\n%q", r, raw)
		}
	}
}

func TestSPAZeroTruncationAndWrappingAt80x24And110x34(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	for _, sz := range [][2]int{{110, 34}, {80, 24}} {
		// 1. Overview: full labels, wrapped rules & tool chips.
		mOvr := runModelCmd(t, dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileOverview, Output: io.Discard, Deps: deps,
		}), nil)
		mOvr = runModelCmd(t, mOvr, mOvr.Init())
		ovrPlain := stripDashboardANSI(mOvr.View().Content)
		for _, want := range []string{
			"Overview › default",
			"AI Agent & Settings Folder",
			"Tools & Integrations (13)",
			"capacities-sync-workspace",
			"vault",
		} {
			if !strings.Contains(ovrPlain, want) {
				t.Fatalf("Overview %dx%d missing %q:\n%s", sz[0], sz[1], want, ovrPlain)
			}
		}

		// 2. General & Auto-Switch: unclipped heading, Default badge, wrapped action buttons, full rule path.
		mGen := dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileGeneral, Output: io.Discard, Deps: deps,
		})
		genPlain := stripDashboardANSI(mGen.View().Content)
		for _, want := range []string{
			"General & Auto-Switch › default",
			"Default Profile",
			"[+ Folder Rule (a)]",
			"[+ Git Repo Rule (g)]",
			"[Test Current Folder (t)]",
			"capacities-sync-workspace",
		} {
			if !strings.Contains(genPlain, want) {
				t.Fatalf("General %dx%d missing %q:\n%s", sz[0], sz[1], want, genPlain)
			}
		}

		// 3. Tools & Integrations: inspector visible even when narrow (80x24) or sidebar open (110x34); hints wrapped.
		var mTools tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileTools, Output: io.Discard, Deps: deps,
		})
		toolsPlain := stripDashboardANSI(mTools.View().Content)
		for _, want := range []string{
			"Tools & Integrations › default",
			"[+ New Custom (c)]",
			"Used by:",
			"D:delete custom",
			"c:+new custom",
		} {
			if !strings.Contains(toolsPlain, want) {
				t.Fatalf("Tools %dx%d missing %q:\n%s", sz[0], sz[1], want, toolsPlain)
			}
		}
		// Press Enter to expand details; verify folder/env detail labels show.
		mTools = pressKey(t, mTools, tea.KeyPressMsg{Code: tea.KeyEnter})
		toolsExpanded := stripDashboardANSI(mTools.View().Content)
		if !strings.Contains(toolsExpanded, "Read-only folders:") && !strings.Contains(toolsExpanded, "Hide folders & env") {
			t.Fatalf("Tools %dx%d expanded details missing expected labels:\n%s", sz[0], sz[1], toolsExpanded)
		}

		// 4. AI Providers & Keys: full custom endpoint URL wrapped across lines with zero '...'.
		mProv := dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileProviders, Output: io.Discard, Deps: deps,
		})
		provPlain := stripDashboardANSI(mProv.View().Content)
		for _, want := range []string{
			"AI Providers & Keys › default",
			"local [Custom Endpoint]",
			"no key needed",
			"http://127.0.0.1:11434/v1/local-custom-inference-endpoint",
		} {
			if !strings.Contains(provPlain, want) {
				t.Fatalf("Providers %dx%d missing %q:\n%s", sz[0], sz[1], want, provPlain)
			}
		}
		if strings.Contains(provPlain, "http:...") || strings.Contains(provPlain, "11434/...") {
			t.Fatalf("Providers %dx%d truncated endpoint URL:\n%s", sz[0], sz[1], provPlain)
		}

		// 5. Access & Isolation: wrapped posture pills, full long folder paths, full footer hints.
		var mAcc tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileAccess, Output: io.Discard, Deps: deps,
		})
		accPlain := stripDashboardANSI(mAcc.View().Content)
		for _, want := range []string{
			"Access & Isolation › default",
			"Folders: blocked unless allowed",
			"[Environment: Normal vars passed (secrets hidden) (C)]",
			"Esc:sidebar",
		} {
			if !strings.Contains(accPlain, want) {
				t.Fatalf("Access %dx%d missing %q:\n%s", sz[0], sz[1], want, accPlain)
			}
		}
		// On Linux at 80x24, the extra Landlock warning banner reduces the
		// visible list viewport to ~3 lines; page down until the long folder
		// rule enters the viewport to verify it renders without truncation.
		accCheck := accPlain
		for range 15 {
			if strings.Contains(accCheck, "capacities-sync-workspace") {
				break
			}
			mAcc = pressKey(t, mAcc, tea.KeyPressMsg{Code: tea.KeyPgDown})
			next := stripDashboardANSI(mAcc.View().Content)
			if next == accCheck {
				break
			}
			accCheck = next
		}
		if !strings.Contains(accCheck, "capacities-sync-workspace") {
			t.Fatalf("Access %dx%d missing %q:\n%s", sz[0], sz[1], "capacities-sync-workspace", accCheck)
		}

		// 6. Health & Sync: unclipped doctorview scope pills, wrapped finding, and Enter:open hint.
		var mHealth tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteSystemHealth, Output: io.Discard, Deps: deps,
		})
		mHealth = runModelCmd(t, mHealth, mHealth.Init())
		healthPlain := stripDashboardANSI(mHealth.View().Content)
		for _, want := range []string{
			"Health & Sync › default",
			"This Dir",
			"Enter:open",
			"anthropic-production-gateway",
		} {
			if !strings.Contains(healthPlain, want) {
				t.Fatalf("Health %dx%d missing %q:\n%s", sz[0], sz[1], want, healthPlain)
			}
		}

		// 7. Usage & Cost: no duplicate "Usage & Spend" heading, wrapped 14d Spend summary.
		var mUsage tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteSystemUsage, Output: io.Discard, Deps: deps,
		})
		mUsage = runModelCmd(t, mUsage, mUsage.Init())
		usagePlain := stripDashboardANSI(mUsage.View().Content)
		if !strings.Contains(usagePlain, "Usage & Cost › default") {
			t.Fatalf("Usage %dx%d missing primary HeadingBar:\n%s", sz[0], sz[1], usagePlain)
		}
		if strings.Contains(usagePlain, "Usage & Spend") {
			t.Fatalf("Usage %dx%d still shows duplicate 'Usage & Spend':\n%s", sz[0], sz[1], usagePlain)
		}
		if !strings.Contains(usagePlain, "peak $205.90") || !strings.Contains(usagePlain, "avg $") {
			t.Fatalf("Usage %dx%d clipped 14d Spend summary:\n%s", sz[0], sz[1], usagePlain)
		}

		// Every view must strictly stay within terminal dimensions.
		for _, viewOut := range []string{ovrPlain, genPlain, toolsPlain, provPlain, accPlain, healthPlain, usagePlain} {
			lines := strings.Split(viewOut, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("size %dx%d exceeded height %d (%d lines)", sz[0], sz[1], sz[1], len(lines))
			}
			for i, l := range lines {
				if w := lipgloss.Width(l); w > sz[0] {
					t.Fatalf("size %dx%d line %d width %d > %d: %q", sz[0], sz[1], i, w, sz[0], l)
				}
			}
		}
	}
}

func TestSPAVerticalScrollingAndIndicators(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	// Access & Isolation at 80x24 has >26 wrapped rules -> must show scroll indicator and respond to PgDn / PgUp / cursor navigation.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         80,
		Rows:         24,
		InitialRoute: dashboard.RouteProfileAccess,
		Output:       io.Discard,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	initial := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(initial, "↓ ") {
		t.Fatalf("expected scroll indicator when Access rules exceed 80x24 height:\n%s", initial)
	}
	if strings.Contains(initial, "INTERNAL_RELEASE_SIGNING_TOKEN") {
		t.Fatal("unrelated env tab item shouldn't appear on Folders tab")
	}
	// Scroll down via PgDn and verify later items become visible.
	afterPgDn := initial
	for range 20 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyPgDown})
		afterPgDn = stripDashboardANSI(cur.View().Content)
		if strings.Contains(afterPgDn, "~/extra/d4") || strings.Contains(afterPgDn, "~/extra/w8") {
			break
		}
	}
	if afterPgDn == initial {
		t.Fatalf("PgDn did not scroll Access folders view:\n%s", afterPgDn)
	}
	if !strings.Contains(afterPgDn, "~/extra/d4") && !strings.Contains(afterPgDn, "~/extra/w8") {
		t.Fatalf("expected bottom folder rules visible after PgDn:\n%s", afterPgDn)
	}

	// PgUp scrolls back toward the top.
	afterPgUp := afterPgDn
	for range 20 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyPgUp})
		afterPgUp = stripDashboardANSI(cur.View().Content)
		if strings.Contains(afterPgUp, "~/.config/aide/secrets") {
			break
		}
	}
	if !strings.Contains(afterPgUp, "~/.config/aide/secrets") {
		t.Fatalf("expected top locked rule visible again after PgUp:\n%s", afterPgUp)
	}

	// Overview at 80x24 fits without redundant Quick Actions; shorter viewport still scrolls cleanly.
	var ovr tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         80,
		Rows:         24,
		InitialRoute: dashboard.RouteProfileOverview,
		Output:       io.Discard,
		Deps:         deps,
	})
	ovr = runModelCmd(t, ovr, ovr.Init())
	ovrInit := stripDashboardANSI(ovr.View().Content)
	if strings.Contains(ovrInit, "Quick Actions") {
		t.Fatalf("expected redundant Quick Actions removed from Overview:\n%s", ovrInit)
	}
	if !strings.Contains(ovrInit, "24 folder rules") {
		t.Fatalf("expected natural pluralization on Overview:\n%s", ovrInit)
	}
	var shortOvr tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         80,
		Rows:         14,
		InitialRoute: dashboard.RouteProfileOverview,
		Output:       io.Discard,
		Deps:         deps,
	})
	shortOvr = runModelCmd(t, shortOvr, shortOvr.Init())
	shortInit := stripDashboardANSI(shortOvr.View().Content)
	if !strings.Contains(shortInit, "↓ ") {
		t.Fatalf("expected scroll indicator on heavy Overview at 80x14:\n%s", shortInit)
	}
	for range 5 {
		shortOvr = pressKey(t, shortOvr, tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	shortDown := stripDashboardANSI(shortOvr.View().Content)
	if !strings.Contains(shortDown, "Tools & Integrations") {
		t.Fatalf("expected Tools & Integrations revealed after PgDn on Overview at 80x14:\n%s", shortDown)
	}
}

func assertVisualInvariantsForView(t *testing.T, label string, m dashboard.Model, cols, rows int, noColor bool) {
	t.Helper()
	rawFull := m.View().Content
	plainFull := stripDashboardANSI(rawFull)
	rawCanvas := dashboard.RenderOnlyActiveCanvasForTest(m)
	plainCanvas := stripDashboardANSI(rawCanvas)

	if noColor {
		if sgrColorRE.MatchString(rawFull) {
			t.Fatalf("%s: NO_COLOR=1 emitted SGR color codes:\n%q", label, rawFull)
		}
	} else {
		if strings.Contains(rawFull, "\x1b[48;5;4m") || strings.Contains(rawFull, "\x1b[48;5;0m") ||
			strings.Contains(rawFull, "48;5;4") || strings.Contains(rawFull, "48;5;0") {
			t.Fatalf("%s: emitted forbidden solid ANSI background fill:\n%q", label, rawFull)
		}
	}

	fullLines := strings.Split(plainFull, "\n")
	if len(fullLines) > rows {
		t.Fatalf("%s: height %d > max rows %d", label, len(fullLines), rows)
	}
	for i, line := range fullLines {
		if w := lipgloss.Width(line); w > cols {
			t.Fatalf("%s: line %d width %d > cols %d: %q", label, i, w, cols, line)
		}
		if strings.Contains(line, "│ ╭─") || strings.Contains(line, "│╭─") {
			t.Fatalf("%s: detected nested rounded border at line %d: %q", label, i, line)
		}
	}

	// Inside the canvas interior, zero rounded borders may exist, and at most one
	// cursor glyph ("▸ ") may be visible.
	canvasLines := strings.Split(plainCanvas, "\n")
	cursorCount := 0
	for i, line := range canvasLines {
		if strings.Contains(line, "╭─") || strings.Contains(line, "╰─") {
			t.Fatalf("%s: canvas interior contains nested rounded border at line %d: %q\n%s", label, i, line, plainCanvas)
		}
		if strings.Contains(line, "▸ ") {
			cursorCount++
		}
		if strings.Contains(line, "LAST ACT...") {
			t.Fatalf("%s: truncated Sessions column header %q", label, line)
		}
		// Check headings (before rule) and subheadings (▎ ...) never truncate with '...'.
		if i == 0 || strings.HasPrefix(line, "▎ ") {
			if strings.Contains(line, "...") {
				t.Fatalf("%s: truncated heading/subheading line %d: %q", label, i, line)
			}
		}
	}
	if cursorCount > 1 {
		t.Fatalf("%s: dual/multiple cursors (%d) inside canvas:\n%s", label, cursorCount, plainCanvas)
	}
}

func findSubstrLineIndex(lines []string, substr string, startAt int) int {
	for i := startAt; i < len(lines); i++ {
		if strings.Contains(lines[i], substr) {
			return i
		}
	}
	return -1
}

func TestSPAVisualInvariantsAcrossThreeWidths(t *testing.T) {
	t.Parallel()
	home, configDir, deps := setupHeavyLayoutTestConfig(t)
	widths := [][2]int{{80, 24}, {120, 34}, {180, 45}}

	for _, noColor := range []bool{false, true} {
		modeLbl := "color"
		if noColor {
			modeLbl = "nocolor"
		}

		for _, sz := range widths {
			subName := modeLbl + "-" + strconv.Itoa(sz[0]) + "x" + strconv.Itoa(sz[1])
			t.Run(subName, func(t *testing.T) {
				t.Parallel()
				nc := noColor

				// Check all 9 initial routes.
				for _, route := range dashboard.AllRoutes() {
					var cur tea.Model = dashboard.NewModel(dashboard.Config{
						ConfigDir:    configDir,
						CWD:          home,
						HomeDir:      home,
						Cols:         sz[0],
						Rows:         sz[1],
						InitialRoute: route,
						NoColor:      &nc,
						Output:       io.Discard,
						Deps:         deps,
					})
					cur = runModelCmd(t, cur, cur.Init())
					m := mustDashboardModel(t, cur)
					lbl := modeLbl + " " + string(route) + " " + strconv.Itoa(sz[0]) + "x" + strconv.Itoa(sz[1])
					assertVisualInvariantsForView(t, lbl, m, sz[0], sz[1], noColor)

					// Verify bottom-pinned canvas footer on 120x34 and 180x45.
					if sz[0] >= 120 {
						cLines := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(m)), "\n")
						if len(cLines) == 0 || strings.TrimSpace(cLines[len(cLines)-1]) == "" {
							t.Fatalf("%s: bottom canvas footer is blank (floating footer):\n%s", lbl, strings.Join(cLines, "\n"))
						}
					}
				}

				// General focus switch: ']' moves cursor from PropertySheet to Rules without dual cursors.
				var gen tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteProfileGeneral, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				gen = runModelCmd(t, gen, gen.Init())
				gen = pressKey(t, gen, tea.KeyPressMsg{Code: ']', Text: "]"})
				assertVisualInvariantsForView(t, modeLbl+" general-rules "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, gen), sz[0], sz[1], noColor)

				// Access mode focus + sub-tabs ('m', ']').
				var acc tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteProfileAccess, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				acc = runModelCmd(t, acc, acc.Init())
				acc = pressKey(t, acc, tea.KeyPressMsg{Code: 'm', Text: "m"})
				assertVisualInvariantsForView(t, modeLbl+" access-mode "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, acc), sz[0], sz[1], noColor)
				acc = pressKey(t, acc, tea.KeyPressMsg{Code: ']', Text: "]"}) // Env
				assertVisualInvariantsForView(t, modeLbl+" access-env "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, acc), sz[0], sz[1], noColor)
				acc = pressKey(t, acc, tea.KeyPressMsg{Code: ']', Text: "]"}) // Protections
				assertVisualInvariantsForView(t, modeLbl+" access-prot "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, acc), sz[0], sz[1], noColor)

				// Presets focus switch (Enter -> right pane, ']').
				var prs tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteSharedPresets, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				prs = runModelCmd(t, prs, prs.Init())
				prs = pressKey(t, prs, tea.KeyPressMsg{Code: tea.KeyEnter})
				assertVisualInvariantsForView(t, modeLbl+" presets-right "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, prs), sz[0], sz[1], noColor)
				prs = pressKey(t, prs, tea.KeyPressMsg{Code: ']', Text: "]"}) // Env
				prs = pressKey(t, prs, tea.KeyPressMsg{Code: ']', Text: "]"}) // Protections
				assertVisualInvariantsForView(t, modeLbl+" presets-prot "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, prs), sz[0], sz[1], noColor)

				// Usage sub-views: Trends, Breakdown, Sessions (check LAST ACTIVE / LAST ACTIVITY).
				var usg tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteSystemUsage, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				usg = runModelCmd(t, usg, usg.Init())
				usg = pressKey(t, usg, tea.KeyPressMsg{Code: ']', Text: "]"}) // Trends
				assertVisualInvariantsForView(t, modeLbl+" usage-trends "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, usg), sz[0], sz[1], noColor)
				usg = pressKey(t, usg, tea.KeyPressMsg{Code: ']', Text: "]"}) // Breakdown
				assertVisualInvariantsForView(t, modeLbl+" usage-breakdown "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, usg), sz[0], sz[1], noColor)
				usg = pressKey(t, usg, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sessions
				assertVisualInvariantsForView(t, modeLbl+" usage-sessions "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, usg), sz[0], sz[1], noColor)
				sessCanvas := stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, usg)))
				if sz[0] < 180 {
					if !strings.Contains(sessCanvas, "LAST ACTIVE") {
						t.Fatalf("%s usage-sessions %dx%d missing 'LAST ACTIVE':\n%s", modeLbl, sz[0], sz[1], sessCanvas)
					}
				} else if !strings.Contains(sessCanvas, "LAST ACTIVITY") {
					t.Fatalf("%s usage-sessions %dx%d missing 'LAST ACTIVITY':\n%s", modeLbl, sz[0], sz[1], sessCanvas)
				}

				// Health & Sync: divider row stays rock-solid on j/k, and Sync/Prefs tabs fit cleanly.
				var hlth tea.Model = dashboard.NewModel(dashboard.Config{
					ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
					InitialRoute: dashboard.RouteSystemHealth, NoColor: &nc, Output: io.Discard, Deps: deps,
				})
				hlth = runModelCmd(t, hlth, hlth.Init())
				hLines0 := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, hlth))), "\n")
				div0 := findSubstrLineIndex(hLines0, strings.Repeat("─", 20), 3)
				sub0 := findSubstrLineIndex(hLines0, "This Dir", 0)
				hlth = pressKey(t, hlth, tea.KeyPressMsg{Code: 'j', Text: "j"})
				hLines1 := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, hlth))), "\n")
				div1 := findSubstrLineIndex(hLines1, strings.Repeat("─", 20), 3)
				sub1 := findSubstrLineIndex(hLines1, "This Dir", 0)
				if sub0 < 0 || sub0 != sub1 {
					t.Fatalf("%s health %dx%d sticky scope bar shifted (%d -> %d)", modeLbl, sz[0], sz[1], sub0, sub1)
				}
				if div0 > 0 && div1 != div0 {
					t.Fatalf("%s health %dx%d detail divider jittered on j/k (%d -> %d)", modeLbl, sz[0], sz[1], div0, div1)
				}
				hlth = pressKey(t, hlth, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sync
				assertVisualInvariantsForView(t, modeLbl+" health-sync "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, hlth), sz[0], sz[1], noColor)
				hlth = pressKey(t, hlth, tea.KeyPressMsg{Code: ']', Text: "]"}) // Prefs
				assertVisualInvariantsForView(t, modeLbl+" health-prefs "+strconv.Itoa(sz[0])+"x"+strconv.Itoa(sz[1]), mustDashboardModel(t, hlth), sz[0], sz[1], noColor)

				// Overview: bottom row Y position stays stable on j/k across rows at wide sizes.
				if sz[0] >= 120 {
					var ovr tea.Model = dashboard.NewModel(dashboard.Config{
						ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
						InitialRoute: dashboard.RouteProfileOverview, NoColor: &nc, Output: io.Discard, Deps: deps,
					})
					ovr = runModelCmd(t, ovr, ovr.Init())
					o0 := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, ovr))), "\n")
					if findSubstrLineIndex(o0, "Quick Actions", 0) >= 0 {
						t.Fatalf("%s overview %dx%d must not render Quick Actions", modeLbl, sz[0], sz[1])
					}
					lastRow0 := findSubstrLineIndex(o0, "Access & Isolation", 0)
					for step := 1; step <= 5; step++ {
						ovr = pressKey(t, ovr, tea.KeyPressMsg{Code: 'j', Text: "j"})
						oN := strings.Split(stripDashboardANSI(dashboard.RenderOnlyActiveCanvasForTest(mustDashboardModel(t, ovr))), "\n")
						lastRowN := findSubstrLineIndex(oN, "Access & Isolation", 0)
						if lastRow0 < 0 || lastRowN != lastRow0 {
							t.Fatalf("%s overview %dx%d Access & Isolation shifted at j step %d (%d -> %d)", modeLbl, sz[0], sz[1], step, lastRow0, lastRowN)
						}
					}
				}

				// Overlays: Profile Switcher ('p'), Command Palette (':'), and Review ('w') fit cleanly.
				for _, overlayKey := range []tea.KeyPressMsg{{Code: 'p', Text: "p"}, {Code: ':', Text: ":"}, {Code: 'w', Text: "w"}} {
					var base tea.Model = dashboard.NewModel(dashboard.Config{
						ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
						InitialRoute: dashboard.RouteProfileOverview, NoColor: &nc, Output: io.Discard, Deps: deps,
					})
					base = runModelCmd(t, base, base.Init())
					base = pressKey(t, base, overlayKey)
					rawM := base.View().Content
					plainM := stripDashboardANSI(rawM)
					if !noColor && (strings.Contains(rawM, "48;5;4") || strings.Contains(rawM, "48;5;0")) {
						t.Fatalf("%s overlay %q emitted solid ANSI background:\n%q", modeLbl, overlayKey.String(), rawM)
					}
					if noColor && sgrColorRE.MatchString(rawM) {
						t.Fatalf("%s overlay %q emitted SGR in NO_COLOR:\n%q", modeLbl, overlayKey.String(), rawM)
					}
					if overlayKey.String() == ":" {
						if sz[1] <= 24 {
							if !strings.Contains(plainM, "↓ ") {
								t.Fatalf("%s Command Palette overflow missing scroll badge at %dx%d:\n%s", modeLbl, sz[0], sz[1], plainM)
							}
						} else if !strings.Contains(plainM, "Run First-Run Setup Wizard") && !strings.Contains(plainM, "Go to Usage & Cost") && !strings.Contains(plainM, "↓ ") {
							t.Fatalf("%s Command Palette clipped items without scroll badge at %dx%d:\n%s", modeLbl, sz[0], sz[1], plainM)
						}
					}
					if overlayKey.String() == "w" && strings.Contains(plainM, "X:Discard All") {
						t.Fatalf("%s clean Review modal unexpectedly shows X:Discard All:\n%s", modeLbl, plainM)
					}
					mLines := strings.Split(plainM, "\n")
					if len(mLines) > sz[1] {
						t.Fatalf("%s overlay %q exceeded rows %d (%d)", modeLbl, overlayKey.String(), sz[1], len(mLines))
					}
					for li, ml := range mLines {
						if w := lipgloss.Width(ml); w > sz[0] {
							t.Fatalf("%s overlay %q line %d exceeded cols %d (%d)", modeLbl, overlayKey.String(), li, sz[0], w)
						}
					}
				}
			})
		}
	}
}

func TestBadgeStyleUnifiedSeverityPrecedence(t *testing.T) {
	noColor := false
	theme := tui.NewTheme(tui.ThemeOptions{NoColor: &noColor})

	cases := []struct {
		badge  string
		locked bool
		want   lipgloss.Style
	}{
		{"active", true, theme.Muted},
		{"Folder · locked", false, theme.Muted},
		{"BLOCKED · All Profiles (locked)", false, theme.Muted},
		{"builtin", false, theme.Muted},
		{"baseline", false, theme.Muted},
		{"denied", false, theme.StatusErr},
		{"deny", false, theme.StatusErr},
		{"BLOCKED", false, theme.StatusErr},
		{"Folder · blocked", false, theme.StatusErr},
		{"Env · blocked", false, theme.StatusErr},
		{"active · key missing", false, theme.StatusErr},
		{"staged -rm", false, theme.StatusErr},
		{"High Access", false, theme.StatusErr},
		{"unset", false, theme.StatusErr},
		{"ALLOWED · secret key", false, theme.StatusWarn},
		{"ALLOWED · ! not found", false, theme.StatusWarn},
		{"READ-ONLY · ! not found", false, theme.StatusWarn},
		{"READ-ONLY", false, theme.StatusWarn},
		{"staged", false, theme.StatusWarn},
		{"RW", false, theme.StatusWarn},
		{"ALLOWED", false, theme.StatusOK},
		{"active · key saved", false, theme.StatusOK},
		{"trusted", false, theme.StatusOK},
		{"✓ exists", false, theme.StatusOK},
		{"✓ file", false, theme.StatusOK},
		{"✓ base exists", false, theme.StatusOK},
		{"✓ set", false, theme.StatusOK},
		{"READ-ONLY · ✓ exists", false, theme.StatusWarn},
		{"BLOCKED · ✓ exists", false, theme.StatusErr},
		{"custom", false, theme.StatusInfo},
	}

	for _, tc := range cases {
		got := tui.BadgeStyle(theme, tc.badge, tc.locked).Render("X")
		want := tc.want.Render("X")
		if got != want {
			t.Errorf("BadgeStyle(%q, locked=%v).Render = %q, want %q", tc.badge, tc.locked, got, want)
		}
	}
}

func TestSPADashboard_SidebarLogoResponsiveAndNoColor(t *testing.T) {
	t.Parallel()
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	cases := []struct {
		name     string
		cols     int
		rows     int
		noColor  bool
		wantLogo string
		hideLogo bool
	}{
		{"40x12_hidden", 40, 12, false, "▄▀█", true},
		{"80x24_sidebar_collapsed", 80, 24, false, "▄▀█", true},
		{"120x34_block", 120, 34, false, "▄▀█ █ █▀▄ █▀▀", false},
		{"180x45_block", 180, 45, false, "▄▀█ █ █▀▄ █▀▀", false},
		{"120x34_nocolor_ascii", 120, 34, true, `/__\ | (_| (/_`, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			nc := tc.noColor
			var cur tea.Model = dashboard.NewModel(dashboard.Config{
				ConfigDir:    configDir,
				CWD:          home,
				HomeDir:      home,
				Cols:         tc.cols,
				Rows:         tc.rows,
				InitialRoute: dashboard.RouteProfileOverview,
				NoColor:      &nc,
				Output:       io.Discard,
				Deps:         deps,
			})
			cur = runModelCmd(t, cur, cur.Init())
			if tc.cols >= 80 {
				assertVisualInvariantsForView(t, tc.name, mustDashboardModel(t, cur), tc.cols, tc.rows, tc.noColor)
			}
			plain := stripDashboardANSI(cur.View().Content)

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
			if !strings.Contains(plain, "Usage & Cost") {
				t.Fatalf("%s sidebar clipped bottom route after adding logo:\n%s", tc.name, plain)
			}
		})
	}
}
