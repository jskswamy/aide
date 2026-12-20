package dashboard_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/permchat"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestChatFirstDefaultLandingAndZeroEagerWarm(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/repo\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	deps := testStubDeps()
	deps.AgentQuery = func(cfg *config.Config, profileName, projectRoot, _ string, posture agentquery.PostureSnapshot) (*agentquery.Session, error) {
		return agentquery.NewSession(agentquery.SessionConfig{
			Role:        agentquery.RolePermissionAdvisor,
			Harness:     posture.Harness,
			ProfileName: profileName,
			ProjectRoot: projectRoot,
			Config:      cfg,
			Posture:     posture,
		}), nil
	}

	m := dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	if m.ActiveRoute() != dashboard.RouteProfileChat {
		t.Fatalf("default landing route = %q, want %q", m.ActiveRoute(), dashboard.RouteProfileChat)
	}

	// Init() must NOT emit any eager WarmCmd.
	initCmd := m.Init()
	var cur tea.Model = m
	cur = runModelCmd(t, cur, initCmd)

	plain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(plain, "ALL PROFILES") || strings.Contains(plain, "Always Blocked") {
		t.Fatalf("chat-first view must NOT render manual sidebar:\n%s", plain)
	}
	if !strings.Contains(plain, "Config Assistant") || !strings.Contains(plain, "Profile (p): default") {
		t.Fatalf("chat-first header missing title or Profile (p):\n%s", plain)
	}
	if !strings.Contains(plain, "[Shift+O: Manual Settings]") {
		t.Fatalf("chat-first header missing [Shift+O: Manual Settings]:\n%s", plain)
	}
	// 2-row ASCII wordmark rendered at 120x36 with NO_COLOR=1.
	if !strings.Contains(plain, `/__\ | (_| (/_`) {
		t.Fatalf("expected 2-row aide wordmark at 120x36:\n%s", plain)
	}
	if strings.Contains(plain, "warming ") {
		t.Fatalf("chat-first landing must NOT eagerly warm helper:\n%s", plain)
	}
	if strings.Contains(plain, "Shift+O:manual") {
		t.Fatalf("chat-first status bar must not duplicate Shift+O:manual:\n%s", plain)
	}
	if !strings.Contains(plain, "tab:grants") {
		t.Fatalf("chat-first status bar must include tab:grants:\n%s", plain)
	}
}

func TestChatFirstToggleManualAndPreserveStage(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        testStubDeps(),
	})
	if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileChat {
		t.Fatalf("expected Chat-first start, got %q", mustDashboardModel(t, cur).ActiveRoute())
	}

	// Shift+O toggles to Manual Settings (without Ask Agent in sidebar).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'O', Text: "O"})
	if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileOverview {
		t.Fatalf("after Shift+O route = %q, want %q", mustDashboardModel(t, cur).ActiveRoute(), dashboard.RouteProfileOverview)
	}
	manualView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(manualView, "ALL PROFILES") {
		t.Fatalf("expected manual sidebar after Shift+O:\n%s", manualView)
	}
	for _, r := range dashboard.AllRoutes() {
		if r == dashboard.RouteProfileChat {
			t.Fatalf("AllRoutes() must NOT include RouteProfileChat")
		}
	}

	// Switch to Tools & Integrations and stage an unsaved change via 'Space' (or mutate via stage).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // FocusSidebar
	for mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileTools {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // FocusCanvas
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "}) // toggle first tool (dirty stage)

	// Press '?' to switch back to Chat-first mode preserving unsaved stage edits.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '?', Text: "?"})
	if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileChat {
		t.Fatalf("after '?' route = %q, want %q", mustDashboardModel(t, cur).ActiveRoute(), dashboard.RouteProfileChat)
	}
	chatView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(chatView, "*1") {
		t.Fatalf("expected unsaved dirty badge (*1) preserved in Chat header:\n%s", chatView)
	}

	// Shift+O returns to the last manual route (Tools & Integrations) with stage preserved.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'O', Text: "O"})
	if mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileTools {
		t.Fatalf("after Shift+O return route = %q, want %q", mustDashboardModel(t, cur).ActiveRoute(), dashboard.RouteProfileTools)
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "unsaved") {
		t.Fatalf("expected unsaved stage indicator preserved after round-trip")
	}
}

func TestManualAndEmbeddedAndExplicitRouteLanding(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	writeTestConfig(t, cfgDir)

	cases := []struct {
		name string
		cfg  dashboard.Config
		want dashboard.Route
	}{
		{
			name: "embedded empty initial route",
			cfg:  dashboard.Config{ConfigDir: cfgDir, CWD: home, HomeDir: home, Embedded: true},
			want: dashboard.RouteProfileOverview,
		},
		{
			name: "manual flag true",
			cfg:  dashboard.Config{ConfigDir: cfgDir, CWD: home, HomeDir: home, Manual: true},
			want: dashboard.RouteProfileOverview,
		},
		{
			name: "explicit providers route",
			cfg:  dashboard.Config{ConfigDir: cfgDir, CWD: home, HomeDir: home, InitialRoute: dashboard.RouteProfileProviders},
			want: dashboard.RouteProfileProviders,
		},
		{
			name: "open setup modal",
			cfg:  dashboard.Config{ConfigDir: cfgDir, CWD: home, HomeDir: home, OpenSetupModal: true},
			want: dashboard.RouteProfileOverview,
		},
	}
	for _, tc := range cases {
		tc.cfg.Cols = 110
		tc.cfg.Rows = 32
		tc.cfg.Output = io.Discard
		tc.cfg.Deps = testStubDeps()
		m := dashboard.NewModel(tc.cfg)
		if m.ActiveRoute() != tc.want {
			t.Errorf("%s: ActiveRoute() = %q, want %q", tc.name, m.ActiveRoute(), tc.want)
		}
	}
}

func TestNeutralDirRestrictsScopeAndClearsProjectRoot(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	writeTestConfig(t, cfgDir)

	for _, tc := range []struct {
		name string
		dir  string
	}{
		{name: "HOME", dir: home},
		{name: "tmp", dir: "/tmp"},
		{name: "os.TempDir", dir: os.TempDir()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var capturedRoot string
			deps := testStubDeps()
			deps.PostureBuilder = func(_ *config.Config, profileName, projectRoot, _ string) agentquery.PostureSnapshot {
				capturedRoot = projectRoot
				return agentquery.PostureSnapshot{
					Profile:     profileName,
					Harness:     "claude",
					ProjectRoot: projectRoot,
				}
			}

			var cur tea.Model = dashboard.NewModel(dashboard.Config{
				ConfigDir: cfgDir,
				CWD:       tc.dir,
				HomeDir:   home,
				Cols:      100,
				Rows:      30,
				NoColor:   &noColor,
				Output:    io.Discard,
				Deps:      deps,
			})
			if capturedRoot != "" {
				t.Fatalf("neutral dir %q leaked projectRoot=%q", tc.dir, capturedRoot)
			}
			plain := stripDashboardANSI(cur.View().Content)
			if !strings.Contains(plain, "Scope: profile") {
				t.Fatalf("expected neutral dir to restrict scope to profile:\n%s", plain)
			}
			if strings.Contains(plain, "project") {
				t.Fatalf("neutral dir must not offer project scope:\n%s", plain)
			}

			// Attempt to confirm ScopeProject anyway -> refused, no ~/.aide.yaml created.
			cur, _ = cur.Update(permchat.ConfirmMsg{
				Result: permchat.ConfirmResult{
					Scope: session.ScopeProject,
					Selected: []session.ValidatedProposalItem{
						{Kind: session.ProposalKindCapability, Value: "go", Status: session.SelectableChecked},
					},
				},
			})
			if _, err := os.Stat(filepath.Join(tc.dir, ".aide.yaml")); err == nil {
				t.Fatalf("must NEVER create .aide.yaml in neutral dir %q", tc.dir)
			}
			if !strings.Contains(stripDashboardANSI(cur.View().Content), "neutral directory") {
				t.Fatalf("expected refusal banner for neutral dir:\n%s", stripDashboardANSI(cur.View().Content))
			}
		})
	}
}

func TestChatFirstScopeProjectApprovalWritesAideYAMLAndTrust(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "myrepo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/myrepo\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	ts := trust.NewStore(t.TempDir())
	deps := testStubDeps()
	deps.TrustStore = ts

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        34,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "[project] · profile") {
		t.Fatalf("expected valid project dir to offer [project] · profile scopes:\n%s", plain)
	}

	// Approve ScopeProject proposal with capability "docker" and readable path.
	cur, _ = cur.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "docker", Status: session.SelectableChecked},
				{Kind: session.ProposalKindReadable, Value: "~/certs", Status: session.SelectableChecked},
			},
		},
	})

	poPath := filepath.Join(projDir, ".aide.yaml")
	po, err := config.LoadProjectOverrideFile(poPath)
	if err != nil {
		t.Fatalf("LoadProjectOverrideFile: %v", err)
	}
	if len(po.Capabilities) != 1 || po.Capabilities[0] != "docker" {
		t.Fatalf("saved capabilities = %v, want [docker]", po.Capabilities)
	}
	if po.Sandbox == nil || len(po.Sandbox.ReadableExtra) != 1 || po.Sandbox.ReadableExtra[0] != "~/certs" {
		t.Fatalf("saved sandbox readable_extra = %+v, want [~/certs]", po.Sandbox)
	}
	fc, err := ts.CheckFile(poPath)
	if err != nil || fc.Status != trust.Trusted {
		t.Fatalf("expected newly saved .aide.yaml to be trusted, got status=%v err=%v", fc.Status, err)
	}
	afterView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(afterView, "Saved to ./.aide.yaml. Press Ctrl+] in any running session to reload.") {
		t.Fatalf("missing post-save notice:\n%s", afterView)
	}

	// Pre-existing untrusted file must NOT be silently trusted.
	untrustedDir := filepath.Join(home, "untrusted")
	if err := os.MkdirAll(untrustedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	untrustedPath := filepath.Join(untrustedDir, ".aide.yaml")
	if err := os.WriteFile(untrustedPath, []byte("capabilities:\n  - git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var cur2 tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         untrustedDir,
		ProjectRoot: untrustedDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        34,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	cur2, _ = cur2.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "go", Status: session.SelectableChecked},
			},
		},
	})
	fc2, err := ts.CheckFile(untrustedPath)
	if err != nil || fc2.Status == trust.Trusted {
		t.Fatalf("externally modified/untrusted .aide.yaml must NOT be auto-trusted: status=%v err=%v", fc2.Status, err)
	}
	if !strings.Contains(stripDashboardANSI(cur2.View().Content), "aide trust") {
		t.Fatalf("expected 'aide trust' notice for untrusted existing file:\n%s", stripDashboardANSI(cur2.View().Content))
	}
}

func TestChatFirstNewFileTrustsExactApprovedBytes(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "toctou-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/toctou\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	ts := trust.NewStore(t.TempDir())
	deps := testStubDeps()
	deps.TrustStore = ts

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        34,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	cur.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "docker", Status: session.SelectableChecked},
			},
		},
	})

	poPath := filepath.Join(projDir, ".aide.yaml")
	approvedBytes, err := os.ReadFile(poPath)
	if err != nil {
		t.Fatalf("ReadFile(.aide.yaml): %v", err)
	}
	canonical, err := trust.CanonicalPath(poPath)
	if err != nil {
		t.Fatalf("CanonicalPath: %v", err)
	}
	if got := ts.Check(canonical, approvedBytes); got != trust.Trusted {
		t.Fatalf("exact approved bytes should be trusted, got %v", got)
	}

	// Simulate an attacker replacing .aide.yaml on disk after approval.
	tampered := []byte("capabilities:\n  - docker\n  - unapproved\n")
	if err := os.WriteFile(poPath, tampered, 0o600); err != nil {
		t.Fatalf("WriteFile(tampered): %v", err)
	}
	fc, err := ts.CheckFile(poPath)
	if err != nil {
		t.Fatalf("CheckFile(tampered): %v", err)
	}
	if fc.Status != trust.Untrusted {
		t.Fatalf("tampered .aide.yaml must be untrusted, got %v", fc.Status)
	}
	if got := ts.Check(canonical, approvedBytes); got != trust.Trusted {
		t.Fatalf("approved bytes hash should remain trusted after disk tamper, got %v", got)
	}
}

func TestChatFirstEnableCapabilityRemovesFromDisabledCapabilities(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "reenable-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/reenable\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	poPath := filepath.Join(projDir, ".aide.yaml")
	initial := []byte("disabled_capabilities:\n  - docker\n  - aws\n")
	if err := os.WriteFile(poPath, initial, 0o600); err != nil {
		t.Fatal(err)
	}

	ts := trust.NewStore(t.TempDir())
	canonical, err := trust.CanonicalPath(poPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Trust(canonical, initial); err != nil {
		t.Fatal(err)
	}
	deps := testStubDeps()
	deps.TrustStore = ts

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        34,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	cur.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "docker", Status: session.SelectableChecked},
			},
		},
	})

	po, err := config.LoadProjectOverrideFile(poPath)
	if err != nil {
		t.Fatalf("LoadProjectOverrideFile: %v", err)
	}
	if len(po.Capabilities) != 1 || po.Capabilities[0] != "docker" {
		t.Fatalf("Capabilities = %v, want [docker]", po.Capabilities)
	}
	if len(po.DisabledCapabilities) != 1 || po.DisabledCapabilities[0] != "aws" {
		t.Fatalf("DisabledCapabilities = %v, want [aws]", po.DisabledCapabilities)
	}
	// Also test clearing the last remaining entry in disabled_capabilities.
	cur.Update(permchat.ConfirmMsg{
		Result: permchat.ConfirmResult{
			Scope: session.ScopeProject,
			Selected: []session.ValidatedProposalItem{
				{Kind: session.ProposalKindCapability, Value: "aws", Status: session.SelectableChecked},
			},
		},
	})
	po2, err := config.LoadProjectOverrideFile(poPath)
	if err != nil {
		t.Fatalf("LoadProjectOverrideFile (second): %v", err)
	}
	if len(po2.DisabledCapabilities) != 0 {
		t.Fatalf("DisabledCapabilities after re-enabling all = %v, want empty", po2.DisabledCapabilities)
	}
	if len(po2.Capabilities) != 2 || po2.Capabilities[0] != "docker" || po2.Capabilities[1] != "aws" {
		t.Fatalf("Capabilities after re-enabling all = %v, want [docker aws]", po2.Capabilities)
	}
}

func TestChatFirstNoAssistantConfiguredShowsHint(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: \"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	m := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir,
		CWD:       home,
		HomeDir:   home,
		Cols:      100,
		Rows:      30,
		NoColor:   &noColor,
		Output:    io.Discard,
		Deps:      testStubDeps(),
	})
	plain := stripDashboardANSI(m.View().Content)
	if !strings.Contains(plain, "Shift+O → AI Providers & Keys") {
		t.Fatalf("expected Shift+O → AI Providers & Keys hint when no assistant configured:\n%s", plain)
	}

	// AgentQuery error also surfaces the hint.
	cfgDir2 := filepath.Join(home, "cfg2")
	writeTestConfig(t, cfgDir2)
	deps := testStubDeps()
	deps.AgentQuery = func(_ *config.Config, _, _, _ string, _ agentquery.PostureSnapshot) (*agentquery.Session, error) {
		return nil, errors.New("gateway token locked")
	}
	m2 := dashboard.NewModel(dashboard.Config{
		ConfigDir: cfgDir2,
		CWD:       home,
		HomeDir:   home,
		Cols:      100,
		Rows:      30,
		NoColor:   &noColor,
		Output:    io.Discard,
		Deps:      deps,
	})
	plain2 := stripDashboardANSI(m2.View().Content)
	if !strings.Contains(plain2, "gateway token locked") || !strings.Contains(plain2, "Shift+O → AI Providers & Keys") {
		t.Fatalf("expected error + Shift+O hint on AgentQuery failure:\n%s", plain2)
	}
}

func TestChatFirstFourWidthVisualInvariants(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/proj\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, cfgDir)

	for _, nc := range []bool{false, true} {
		for _, sz := range [][2]int{{40, 12}, {80, 24}, {100, 30}, {120, 40}} {
			m := dashboard.NewModel(dashboard.Config{
				ConfigDir:   cfgDir,
				CWD:         projDir,
				ProjectRoot: projDir,
				HomeDir:     home,
				Cols:        sz[0],
				Rows:        sz[1],
				NoColor:     &nc,
				Output:      io.Discard,
				Deps:        testStubDeps(),
			})
			raw := m.View().Content
			lines := strings.Split(raw, "\n")
			if len(lines) > sz[1] {
				t.Fatalf("nc=%v size=%dx%d: lines=%d > %d:\n%s", nc, sz[0], sz[1], len(lines), sz[1], stripDashboardANSI(raw))
			}
			for i, ln := range lines {
				if lw := lipgloss.Width(ln); lw > sz[0] {
					t.Fatalf("nc=%v size=%dx%d line %d width=%d > %d: %q", nc, sz[0], sz[1], i, lw, sz[0], stripDashboardANSI(ln))
				}
			}
			plain := stripDashboardANSI(raw)
			if strings.Contains(plain, "ALL PROFILES") {
				t.Fatalf("nc=%v size=%dx%d: sidebar leaked into chat-first view", nc, sz[0], sz[1])
			}
			if sz[0] >= 64 && sz[1] >= 18 {
				if !strings.Contains(plain, "Manual Settings") {
					t.Fatalf("nc=%v size=%dx%d: missing Manual Settings badge:\n%s", nc, sz[0], sz[1], plain)
				}
			} else if !strings.Contains(plain, "[O: Settings]") {
				t.Fatalf("nc=%v size=%dx%d: missing compact [O: Settings] badge:\n%s", nc, sz[0], sz[1], plain)
			}
		}
	}
}

func TestChatFirstFiltersAlreadyEnabledCapabilities(t *testing.T) {
	t.Parallel()
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\ncapabilities:\n  - go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nmatch:\n  - path: ~/other-repo\ncapabilities:\n  - go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	poPath := filepath.Join(projDir, ".aide.yaml")
	poData := []byte("capabilities:\n  - docker\n")
	if err := os.WriteFile(poPath, poData, 0o600); err != nil {
		t.Fatal(err)
	}
	ts := trust.NewStore(t.TempDir())
	canonPoPath, err := trust.CanonicalPath(poPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := ts.Trust(canonPoPath, poData); err != nil {
		t.Fatal(err)
	}

	deps := testStubDeps()
	deps.TrustStore = ts
	deps.PostureBuilder = func(_ *config.Config, profileName, projectRoot, _ string) agentquery.PostureSnapshot {
		return agentquery.PostureSnapshot{
			Profile:         profileName,
			Harness:         "claude",
			ProjectRoot:     projectRoot,
			DetectedMarkers: []string{"go", "docker", "rust"},
		}
	}

	// Matching profile ("default") -> project scope: both profile ("go") and .aide.yaml ("docker") filtered out.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "tool: rust") {
		t.Fatalf("expected undetected-enabled tool rust to be proposed:\n%s", plain)
	}
	if strings.Contains(plain, "tool: go") || strings.Contains(plain, "tool: docker") {
		t.Fatalf("expected already-enabled tools (go, docker) to be filtered out in project scope:\n%s", plain)
	}

	// Non-matching profile ("work") -> profile scope: "go" filtered, "docker" (only in .aide.yaml) still offered.
	curWork := dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		ProfileHint: "work",
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        deps,
	})
	workPlain := stripDashboardANSI(curWork.View().Content)
	if strings.Contains(workPlain, "tool: go") {
		t.Fatalf("expected profile-enabled tool go to be filtered out in profile scope:\n%s", workPlain)
	}
	if !strings.Contains(workPlain, "tool: docker") || !strings.Contains(workPlain, "tool: rust") {
		t.Fatalf("expected docker and rust to be proposed in profile scope:\n%s", workPlain)
	}
}

func TestChatFirstProfileSwitchNonMatchingDefaultsToScopeProfileAndWideZone(t *testing.T) {
	// Not parallel: reads process-global bubblezone DefaultManager ("spa-profile").
	noColor := true
	home := t.TempDir()
	cfgDir := filepath.Join(home, "cfg")
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nmatch:\n  - path: ~/other-repo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   cfgDir,
		CWD:         projDir,
		ProjectRoot: projDir,
		HomeDir:     home,
		Cols:        120,
		Rows:        36,
		NoColor:     &noColor,
		Output:      io.Discard,
		Deps:        testStubDeps(),
	})
	zone.DefaultManager.Clear("spa-profile")
	initPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(initPlain, "[project] · profile") {
		t.Fatalf("expected matching default profile to default to [project] · profile:\n%s", initPlain)
	}

	// Verify wide RenderLogoHeading path marks Profile (p): <name> with clickable "spa-profile" zone.
	dashboard.WaitZoneForTest(t, "spa-profile")
	zp := zone.Get("spa-profile")
	if zp.IsZero() {
		t.Fatalf("expected spa-profile zone in wide RenderLogoHeading chat header")
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: zp.StartX, Y: zp.StartY, Button: tea.MouseLeft})
	modalPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(modalPlain, "Switch Profile") {
		t.Fatalf("clicking wide-header Profile (p) zone did not open profile switcher:\n%s", modalPlain)
	}

	// Switch to non-matching profile "work" (sorted after "default").
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := mustDashboardModel(t, cur).ActiveProfile(); got != "work" {
		t.Fatalf("ActiveProfile() = %q, want work", got)
	}
	afterPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(afterPlain, "project · [profile]") {
		t.Fatalf("expected non-matching profile switch to default scope to project · [profile]:\n%s", afterPlain)
	}
}
