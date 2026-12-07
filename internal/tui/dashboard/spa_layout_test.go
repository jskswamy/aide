package dashboard_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/doctor"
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
							Models:       []string{"claude-opus-4-6"},
						},
					},
					Agents: []usage.AgentEntry{
						{Agent: "claude", Days: 1, TotalCostUSD: 205.90, TotalTokens: 12_500_000, Models: []string{"claude-opus-4-6"}},
					},
					Models: []usage.ModelEntry{
						{Model: "claude-opus-4-6", Days: 1, TotalCostUSD: 205.90, TotalTokens: 12_500_000},
					},
				},
			},
		}
	}
	return home, configDir, deps
}

func TestSPASidebarZeroTruncationAllRoutesAndBadges(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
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
	home, configDir, deps := setupHeavyLayoutTestConfig(t)

	// Color mode: verify HeadingBar (blue background 44) and SubheadingBar (cyan 36 / bg 40) appear.
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")

	for _, r := range dashboard.AllRoutes() {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         110,
			Rows:         34,
			InitialRoute: r,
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
	t.Setenv("NO_COLOR", "1")
	for _, r := range dashboard.AllRoutes() {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         110,
			Rows:         34,
			InitialRoute: r,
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
		mAcc := dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteProfileAccess, Output: io.Discard, Deps: deps,
		})
		accPlain := stripDashboardANSI(mAcc.View().Content)
		for _, want := range []string{
			"Access & Isolation › default",
			"[Folders: blocked unless allowed]",
			"[Environment: Normal vars passed (secrets hidden) (e)]",
			"capacities-sync-workspace",
			"Esc:sidebar",
		} {
			if !strings.Contains(accPlain, want) {
				t.Fatalf("Access %dx%d missing %q:\n%s", sz[0], sz[1], want, accPlain)
			}
		}

		// 6. Health & Sync: unclipped [Open Section to Fix -> (Enter)] button & wrapped finding.
		var mHealth tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir: configDir, CWD: home, HomeDir: home, Cols: sz[0], Rows: sz[1],
			InitialRoute: dashboard.RouteSystemHealth, Output: io.Discard, Deps: deps,
		})
		mHealth = runModelCmd(t, mHealth, mHealth.Init())
		healthPlain := stripDashboardANSI(mHealth.View().Content)
		for _, want := range []string{
			"Health & Sync › default",
			"[Open Section to Fix -> (Enter)]",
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
	if !strings.Contains(initial, "scroll ") {
		t.Fatalf("expected scroll indicator when Access rules exceed 80x24 height:\n%s", initial)
	}
	if strings.Contains(initial, "INTERNAL_RELEASE_SIGNING_TOKEN") {
		t.Fatal("unrelated env tab item shouldn't appear on Folders tab")
	}
	// Scroll down via PgDn and verify later items become visible.
	for range 4 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyPgDown})
	}
	afterPgDn := stripDashboardANSI(cur.View().Content)
	if afterPgDn == initial {
		t.Fatalf("PgDn did not scroll Access folders view:\n%s", afterPgDn)
	}
	if !strings.Contains(afterPgDn, "~/extra/d4") && !strings.Contains(afterPgDn, "~/extra/w8") {
		t.Fatalf("expected bottom folder rules visible after PgDn:\n%s", afterPgDn)
	}

	// PgUp scrolls back toward the top.
	for range 4 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyPgUp})
	}
	afterPgUp := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(afterPgUp, "~/.config/aide/secrets") {
		t.Fatalf("expected top locked rule visible again after PgUp:\n%s", afterPgUp)
	}

	// Overview at 80x24 scrolls via PgDn to reveal Quick Actions below Profile Summary.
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
	if !strings.Contains(ovrInit, "scroll ") {
		t.Fatalf("expected scroll indicator on heavy Overview at 80x24:\n%s", ovrInit)
	}
	ovr = pressKey(t, ovr, tea.KeyPressMsg{Code: tea.KeyPgDown})
	ovrDown := stripDashboardANSI(ovr.View().Content)
	if !strings.Contains(ovrDown, "Quick Actions") {
		t.Fatalf("expected Quick Actions revealed after PgDn on Overview at 80x24:\n%s", ovrDown)
	}
}
