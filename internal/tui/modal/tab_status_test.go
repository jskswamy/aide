package modal_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/modal"
)

func TestStatusTab_SectionsShowInfoScopeAndDoctorStaging(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	aideYAML := filepath.Join(projDir, ".aide.yaml")
	aideBytes := []byte("capabilities:\n  - go\n")
	if err := os.WriteFile(aideYAML, aideBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	req := testModalRequest(home)
	req.Cols = 110
	req.Rows = 34
	req.InitialTab = "status"
	req.InitialSection = "posture"
	req.SessionState.Profile = "work"
	req.SessionState.CWD = projDir
	req.SessionState.ProjectRoot = projDir
	req.SessionState.NetworkMode = "unrestricted"
	req.SessionState.UnrestrictedNetwork = true
	req.Deps.Inspect.Effective.Profile = "work"
	req.Deps.Inspect.Effective.NetworkMode = "unrestricted"
	req.ObservedEPERMs = []modal.ObservedEPERM{
		{Path: filepath.Join(home, ".kube", "config"), Write: false, Line: "EPERM: open ~/.kube/config"},
	}

	req.Deps.Inspect.Effective.Generation = 3
	req.Deps.Inspect.Effective.StartTime = time.Now().Add(-5 * time.Minute)
	req.Deps.Inspect.Effective.MatchReason = "repo: .git"
	req.Deps.Inspect.Effective.HarnessConfigDir = "~/.claude-work"
	req.Deps.Inspect.Effective.IsolationTier = &sandbox.IsolationTier{
		Tier:    sandbox.TierPrimary,
		Backend: "seatbelt",
	}
	req.Deps.Inspect.Effective.SkippedGuards = []string{"ssh: disabled"}
	req.Deps.Inspect.Effective.GuardOverrides = []string{"NPM_CONFIG_CACHE=~/npm (overrides ~/.npm)"}
	req.Deps.Inspect.Effective.InheritedGrants = []string{"read:~/shared"}

	var cycleCalls atomic.Int32
	var diagCalls atomic.Int32
	var dashRoute string

	req.Deps.OpenDashboard = func(ctx context.Context) error {
		dashRoute = modal.DashboardRouteFromContext(ctx)
		return nil
	}
	req.Deps.Runtime.ListTrustReviews = func(_ context.Context) ([]modal.TrustFileReview, error) {
		return []modal.TrustFileReview{
			{
				Path:     aideYAML,
				Status:   "untrusted",
				SHA256:   trust.FileHash(aideYAML, aideBytes),
				RawBytes: aideBytes,
			},
		}, nil
	}
	req.Deps.Status = modal.StatusDeps{
		ShowInfoMode: config.ShowInfoAlways,
		BuildSnapshot: func(_ context.Context, draft *modal.DraftState) *status.Snapshot {
			net := "unrestricted"
			if draft != nil {
				net = draft.EffectiveNetworkMode()
			}
			return &status.Snapshot{
				Profile:          "work",
				Agent:            "claude",
				Harness:          "claude",
				HarnessConfigDir: "~/.claude-work",
				MatchReason:      "repo: .git",
				NetworkMode:      net,
				IsolationTier:    &sandbox.IsolationTier{Tier: sandbox.TierPrimary, Backend: "seatbelt"},
			}
		},
		LoadDoctor: func(_ context.Context, draft *modal.DraftState) (doctor.Report, error) {
			var findings []doctor.Finding
			findings = append(findings,
				doctor.Finding{
					ID:           "capability.suggested",
					Subject:      "go",
					Profile:      "work",
					Severity:     doctor.SeverityTip,
					WidensAccess: true,
					Message:      "go.mod found; suggest go capability",
				},
				doctor.Finding{
					ID:       "project.untrusted",
					Subject:  aideYAML,
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  aideYAML + " is untrusted",
				},
				doctor.Finding{
					ID:       "sandbox.network-unrestricted",
					Subject:  "work",
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  "network is unrestricted",
				},
				doctor.Finding{
					ID:       "sandbox.redundant-allow",
					Subject:  "~/repo/sub",
					Profile:  "work",
					Severity: doctor.SeverityTip,
					Message:  "redundant allow covered by parent",
				},
			)
			_ = draft
			return doctor.NewReport("test", &doctor.Directory{CWD: projDir, Profile: "work"}, findings), nil
		},
		CycleShowInfo: func(_ context.Context) (config.ShowInfoMode, error) {
			if cycleCalls.Add(1) == 1 {
				return config.ShowInfoWarnings, nil
			}
			return config.ShowInfoOff, nil
		},
		RunDiagnose: func(_ context.Context) (string, error) {
			diagCalls.Add(1)
			return filepath.Join(home, ".cache", "aide", "diagnose", "diag-1.md"), nil
		},
	}

	m := modal.NewModel(req)
	if cmd := m.Init(); cmd != nil {
		executeBatch(t, &m, cmd())
	}
	if m.ActiveTabIndex() != 4 {
		t.Fatalf("ActiveTabIndex() = %d, want 4", m.ActiveTabIndex())
	}

	// Section 0: Posture & Live
	v0 := stripModalANSI(m.View().Content)
	for _, want := range []string{"Posture & Live", "Health & Doctor (2)", "Diagnostics", "5 Status & Health"} {
		if !strings.Contains(v0, want) {
			t.Fatalf("Tab 5 Section 0 missing %q:\n%s", want, v0)
		}
	}

	// 'w' cycles show_info without breaking 's' Scope cycling.
	var tm tea.Model = m
	tm, wCmd := tm.Update(tea.KeyPressMsg{Code: 'w', Text: "w"})
	if wCmd != nil {
		tm, _ = tm.Update(wCmd())
	}
	if cycleCalls.Load() != 1 {
		t.Fatalf("CycleShowInfo calls = %d, want 1", cycleCalls.Load())
	}
	if vW := stripModalANSI(mustModel(t, tm).View().Content); !strings.Contains(vW, "Startup HUD: warnings") {
		t.Fatalf("expected 'Startup HUD: warnings' banner after 'w':\n%s", vW)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if got := mustModel(t, tm).Draft().EffectiveScope(); got != session.ScopeProject {
		t.Fatalf("pressing 's' on Tab 5 got scope %q, want project", got)
	}

	// ']' switches to Section 1: Health & Doctor
	tm, _ = tm.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	vDoc := stripModalANSI(mustModel(t, tm).View().Content)
	if !strings.Contains(vDoc, "go.mod found") {
		t.Fatalf("Tab 5 Section 1 missing capability.suggested finding:\n%s", vDoc)
	}

	// Sorted severity order: warnings first (project.untrusted, sandbox.network-unrestricted), then tips (capability.suggested, sandbox.redundant-allow).
	// 1. project.untrusted -> 'f' stages trust approval.
	tm, fCmd1 := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd1 != nil {
		if msg := fCmd1(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	if len(mustModel(t, tm).Draft().TrustApprovals) != 1 {
		t.Fatalf("expected 'f' on project.untrusted to stage 1 TrustApproval, got %d", len(mustModel(t, tm).Draft().TrustApprovals))
	}

	// 2. sandbox.network-unrestricted -> 'f' stages SetNetworkMode("outbound").
	tm, fCmd2 := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd2 != nil {
		if msg := fCmd2(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	if gotNet := mustModel(t, tm).Draft().EffectiveNetworkMode(); gotNet != "outbound" {
		t.Fatalf("expected 'f' on sandbox.network-unrestricted to stage outbound, got %q", gotNet)
	}

	// 3. capability.suggested -> 'f' stages +cap:go and refreshes live list.
	tm, fCmd3 := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd3 != nil {
		if msg := fCmd3(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	if !mustModel(t, tm).Draft().IsCapabilityEffective("go") {
		t.Fatal("expected 'f' on capability.suggested to stage 'go' capability")
	}

	// 4. sandbox.redundant-allow (non-stageable) -> 'f' opens dashboard on RouteProfileAccess!
	tmRoute, routeCmd := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if routeCmd != nil {
		if msg := routeCmd(); msg != nil {
			tmRoute, _ = tmRoute.Update(msg)
		}
	}
	resRoute := mustModel(t, tmRoute).Result()
	if resRoute.Outcome != modal.OutcomeOpenDashboard || resRoute.TargetRoute != string(dashboard.RouteProfileAccess) {
		t.Fatalf("non-stageable sandbox.redundant-allow result = %+v, want OutcomeOpenDashboard + %q", resRoute, dashboard.RouteProfileAccess)
	}
	_ = dashRoute

	// ']' from Section 1 switches to Section 2: Diagnostics
	tm, _ = tm.Update(tea.KeyPressMsg{Code: ']', Text: "]"})
	vDiag := stripModalANSI(mustModel(t, tm).View().Content)
	for _, want := range []string{"Generation", "primary (Seatbelt)", "ssh: disabled", "NPM_CONFIG_CACHE", "Observed EPERMs: 2"} {
		if !strings.Contains(vDiag, want) {
			t.Fatalf("Tab 5 Section 2 Diagnostics missing %q:\n%s", want, vDiag)
		}
	}
	tm, dCmd := tm.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	if dCmd == nil {
		t.Fatal("expected non-nil cmd when pressing 'd' in Tab 5 Diagnostics")
	}
	tm, _ = tm.Update(dCmd())
	if diagCalls.Load() != 1 {
		t.Fatalf("RunDiagnose calls = %d, want 1", diagCalls.Load())
	}
	if vDiagAfter := stripModalANSI(mustModel(t, tm).View().Content); !strings.Contains(vDiagAfter, "diag-1.md") {
		t.Fatalf("expected written diagnose path in Diagnostics view:\n%s", vDiagAfter)
	}
}

func TestModal_MergedObservedEPERMsFromSessionHost(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	req := testModalRequest(home)
	req.PlainBackdrop = "normal output\nno eperm in last 60 lines\n"
	req.CapabilityRegistry = capability.Builtins()
	req.ObservedEPERMs = []modal.ObservedEPERM{
		{
			Path:  filepath.Join(home, ".ssh", "id_ed25519"),
			Write: false,
			Line:  "open " + filepath.Join(home, ".ssh", "id_ed25519") + ": EPERM",
		},
	}

	m := modal.NewModel(req)
	res := m.EPERMResult()
	if res.Primary == nil || res.Primary.PrimaryCap != "ssh" {
		t.Fatalf("expected merged ObservedEPERM to produce primary ssh suggestion, got %+v", res)
	}
	plain := stripModalANSI(m.View().Content)
	if !strings.Contains(plain, "Sandbox Permission Denied") {
		t.Fatalf("expected EPERM banner from ObservedEPERMs:\n%s", plain)
	}
}

func TestStatusTab_BatchSafeFixStagesSafeAndSkipsWidensAccess(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	projDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	aideYAML := filepath.Join(projDir, ".aide.yaml")
	if err := os.WriteFile(aideYAML, []byte("capabilities:\n  - go\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req := testModalRequest(home)
	req.Cols = 110
	req.Rows = 34
	req.InitialTab = "status"
	req.InitialSection = "health"
	req.SessionState.Profile = "work"
	req.SessionState.CWD = projDir
	req.SessionState.ProjectRoot = projDir
	req.SessionState.NetworkMode = "unrestricted"
	req.SessionState.UnrestrictedNetwork = true
	req.Deps.Inspect.Effective.Profile = "work"
	req.Deps.Inspect.Effective.NetworkMode = "unrestricted"
	req.Deps.OpenDashboard = func(context.Context) error {
		t.Fatal("batch F must not exit to dashboard")
		return nil
	}
	req.Deps.Status = modal.StatusDeps{
		LoadDoctor: func(_ context.Context, _ *modal.DraftState) (doctor.Report, error) {
			return doctor.NewReport("test", &doctor.Directory{CWD: projDir, Profile: "work"}, []doctor.Finding{
				{
					ID:           "capability.suggested",
					Subject:      "go",
					Profile:      "work",
					Severity:     doctor.SeverityTip,
					WidensAccess: true,
					Message:      "go.mod found; suggest go capability",
				},
				{
					ID:       "project.untrusted",
					Subject:  aideYAML,
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  aideYAML + " is untrusted",
				},
				{
					ID:       "sandbox.network-unrestricted",
					Subject:  "work",
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  "network is unrestricted",
				},
				{
					ID:       "sandbox.redundant-allow",
					Subject:  "~/repo/sub",
					Profile:  "work",
					Severity: doctor.SeverityTip,
					Message:  "redundant allow covered by parent",
					Fix:      doctor.Fix{Argv: []string{"aide", "sandbox", "allow", "--remove", "~/repo/sub"}},
				},
			}), nil
		},
	}

	m := modal.NewModel(req)
	var tm tea.Model = m
	// Cycle Scope (s) to project before pressing 'F' so we verify scope is preserved.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if got := mustModel(t, tm).Draft().EffectiveScope(); got != session.ScopeProject {
		t.Fatalf("scope = %q, want project", got)
	}

	tm, fCmd := tm.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
	if fCmd != nil {
		if msg := fCmd(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}

	gotM := mustModel(t, tm)
	if gotM.Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatalf("batch F unexpectedly exited to dashboard: %+v", gotM.Result())
	}
	if got := gotM.Draft().EffectiveNetworkMode(); got != "outbound" {
		t.Fatalf("EffectiveNetworkMode() = %q, want outbound", got)
	}
	if got := gotM.Draft().EffectiveScope(); got != session.ScopeProject {
		t.Fatalf("EffectiveScope() = %q, want project", got)
	}
	if gotM.Draft().IsCapabilityEffective("go") {
		t.Fatal("batch F must skip WidensAccess capability.suggested")
	}
	if len(gotM.Draft().TrustApprovals) != 0 {
		t.Fatalf("batch F must skip project.untrusted, got TrustApprovals=%+v", gotM.Draft().TrustApprovals)
	}
	plain := stripModalANSI(gotM.View().Content)
	if strings.Contains(plain, "auto-fix runner unavailable") {
		t.Fatalf("batch F must not show 'auto-fix runner unavailable':\n%s", plain)
	}
	for _, want := range []string{"Staged 1 safe fix", "skipped 2 access-widening", "1 disk-only"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expected %q in view after batch F:\n%s", want, plain)
		}
	}

	// Pressing F again with only WidensAccess and disk-only findings remaining reports cleanly without erroring or exiting.
	tm, fCmd2 := tm.Update(tea.KeyPressMsg{Code: 'F', Text: "F"})
	if fCmd2 != nil {
		if msg := fCmd2(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	gotM2 := mustModel(t, tm)
	if gotM2.Result().Outcome == modal.OutcomeOpenDashboard {
		t.Fatalf("second batch F unexpectedly exited to dashboard: %+v", gotM2.Result())
	}
	plain2 := stripModalANSI(gotM2.View().Content)
	if strings.Contains(plain2, "auto-fix runner unavailable") {
		t.Fatalf("second batch F must not show 'auto-fix runner unavailable':\n%s", plain2)
	}
	if !strings.Contains(plain2, "skipped 2 access-widening") || !strings.Contains(plain2, "1 disk-only") {
		t.Fatalf("expected skipped/disk-only summary on second batch F:\n%s", plain2)
	}
}

func TestStatusTab_SymlinkProjectUntrustedCanonicalHashAndOverlay(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	realYAML := filepath.Join(realDir, ".aide.yaml")
	rawBytes := []byte("capabilities:\n  - docker\n")
	if err := os.WriteFile(realYAML, rawBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	aliasDir := filepath.Join(root, "alias")
	if err := os.Symlink(realDir, aliasDir); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	aliasYAML := filepath.Join(aliasDir, ".aide.yaml")
	canonicalYAML, err := trust.CanonicalPath(realYAML)
	if err != nil {
		t.Fatalf("CanonicalPath: %v", err)
	}

	req := testModalRequest(root)
	req.Cols = 110
	req.Rows = 34
	req.InitialTab = "status"
	req.InitialSection = "health"
	req.SessionState.Profile = "work"
	req.SessionState.CWD = aliasDir
	req.SessionState.ProjectRoot = aliasDir
	req.Deps.Inspect.Effective.Profile = "work"
	req.Deps.Status = modal.StatusDeps{
		LoadDoctor: func(_ context.Context, _ *modal.DraftState) (doctor.Report, error) {
			return doctor.NewReport("test", &doctor.Directory{CWD: aliasDir, Profile: "work"}, []doctor.Finding{
				{
					ID:       "project.untrusted",
					Subject:  aliasYAML,
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  aliasYAML + " is untrusted",
				},
			}), nil
		},
	}

	m := modal.NewModel(req)
	var tm tea.Model = m
	tm, fCmd := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd != nil {
		if msg := fCmd(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}

	gotM := mustModel(t, tm)
	approvals := gotM.Draft().TrustApprovals
	if len(approvals) != 1 {
		t.Fatalf("TrustApprovals len = %d, want 1", len(approvals))
	}
	appr, ok := approvals[canonicalYAML]
	if !ok {
		t.Fatalf("expected TrustApprovals keyed by canonical %q, got %+v", canonicalYAML, approvals)
	}
	wantHash := trust.FileHash(canonicalYAML, rawBytes)
	if appr.SHA256 != wantHash {
		t.Fatalf("approval SHA256 = %q, want canonical %q", appr.SHA256, wantHash)
	}
	if v := stripModalANSI(gotM.View().Content); strings.Contains(v, "is untrusted") {
		t.Fatalf("expected staged symlink approval to clear project.untrusted overlay:\n%s", v)
	}
}

func TestStatusTab_ReloadFromDashboardAndCycleConfirmScopeRefresh(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	req := testModalRequest(home)
	req.Cols = 110
	req.Rows = 34
	req.InitialTab = "status"
	req.InitialSection = "diagnostics"
	req.Deps.Inspect.Effective.ShowInfo = string(config.ShowInfoAlways)
	req.Deps.Inspect.Effective.ProvisionDrift = "config_changed"
	req.Deps.Inspect.Effective.ProvisionDriftMsg = "profile work changed since last sync"
	req.Deps.Inspect.Effective.ActiveGuards = []string{"ssh"}
	req.Deps.Inspect.Effective.IsolationTier = &sandbox.IsolationTier{
		Tier:    sandbox.TierDegraded,
		Backend: "seatbelt",
	}

	var buildCalls atomic.Int32
	req.Deps.Status = modal.StatusDeps{
		ShowInfoMode: config.ShowInfoAlways,
		BuildSnapshot: func(_ context.Context, _ *modal.DraftState) *status.Snapshot {
			buildCalls.Add(1)
			return &status.Snapshot{Profile: "work", Agent: "claude", Harness: "claude", NetworkMode: "outbound"}
		},
	}

	m := modal.NewModel(req)
	vBefore := stripModalANSI(m.View().Content)
	if !strings.Contains(vBefore, "Startup HUD: always") || !strings.Contains(vBefore, "Provision Drift:") {
		t.Fatalf("expected initial Startup HUD always & Provision Drift:\n%s", vBefore)
	}

	regUpdated := make(map[string]capability.Capability, len(req.CapabilityRegistry))
	maps.Copy(regUpdated, req.CapabilityRegistry)
	inspUpdated := *req.Deps.Inspect
	inspUpdated.Effective = sessionctl.InspectPolicy{
		Profile:           "work",
		Harness:           "claude",
		NetworkMode:       "outbound",
		ShowInfo:          string(config.ShowInfoOff),
		ProvisionDrift:    "",
		ProvisionDriftMsg: "",
		ActiveGuards:      []string{"ssh", "gpg"},
		IsolationTier: &sandbox.IsolationTier{
			Tier:      sandbox.TierPrimary,
			Backend:   sandbox.BackendLandlock,
			KernelABI: 4,
		},
	}
	m.ReloadFromDashboard(regUpdated, &inspUpdated)

	vAfter := stripModalANSI(m.View().Content)
	for _, want := range []string{"Startup HUD: off", "ssh, gpg", "primary (Landlock ABI 4)"} {
		if !strings.Contains(vAfter, want) {
			t.Fatalf("expected %q in Diagnostics after ReloadFromDashboard:\n%s", want, vAfter)
		}
	}
	if strings.Contains(vAfter, "Provision Drift:") {
		t.Fatalf("expected resolved Provision Drift cleared after ReloadFromDashboard:\n%s", vAfter)
	}

	// Stage a change, enter confirmation screen, and press 's' to cycle confirm scope -> refreshes StatusModel too.
	_ = m.Draft().SetNetworkMode("unrestricted")
	beforeScopeCalls := buildCalls.Load()
	var tm tea.Model = m
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 'A', Text: "A"})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected confirmation gate active after 'A'")
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 's', Text: "s"})
	if !mustModel(t, tm).Confirming() {
		t.Fatal("expected confirmation gate to remain active after cycling scope")
	}
	if buildCalls.Load() <= beforeScopeCalls {
		t.Fatalf("expected cycleConfirmScope to refresh StatusModel (BuildSnapshot calls before=%d after=%d)", beforeScopeCalls, buildCalls.Load())
	}
}

func TestCrossTab_TrustApprovalCanonicalSymlinkAndReloadFromDashboard(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realDir := filepath.Join(root, "real")
	aliasDir := filepath.Join(root, "alias")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, aliasDir); err != nil {
		t.Fatal(err)
	}
	realYAML := filepath.Join(realDir, ".aide.yaml")
	aliasYAML := filepath.Join(aliasDir, ".aide.yaml")
	if err := os.WriteFile(realYAML, []byte("capabilities: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	req := testModalRequest(root)
	req.Cols = 110
	req.Rows = 34
	req.InitialTab = "status"
	req.InitialSection = "health"
	req.SessionState.Profile = "work"
	req.SessionState.CWD = aliasDir
	req.SessionState.ProjectRoot = aliasDir
	req.Deps.Inspect.Effective.Profile = "work"
	req.Deps.Inspect.Effective.TrustFiles = []sessionctl.TrustSummary{
		{Path: aliasYAML, Status: "untrusted"},
	}

	var diskTrusted atomic.Bool
	req.Deps.Runtime = modal.RuntimeDeps{
		ListTrustReviews: func(_ context.Context) ([]modal.TrustFileReview, error) {
			st := "untrusted"
			if diskTrusted.Load() {
				st = "trusted"
			}
			return []modal.TrustFileReview{{Path: aliasYAML, Status: st}}, nil
		},
	}
	req.Deps.Status = modal.StatusDeps{
		LoadDoctor: func(_ context.Context, _ *modal.DraftState) (doctor.Report, error) {
			if diskTrusted.Load() {
				return doctor.NewReport("test", &doctor.Directory{CWD: aliasDir, Profile: "work"}, nil), nil
			}
			return doctor.NewReport("test", &doctor.Directory{CWD: aliasDir, Profile: "work"}, []doctor.Finding{
				{
					ID:       "project.untrusted",
					Subject:  aliasYAML,
					Profile:  "work",
					Severity: doctor.SeverityWarning,
					Message:  aliasYAML + " is untrusted",
				},
			}), nil
		},
	}

	m := modal.NewModel(req)
	var tm tea.Model = m
	var pumpCmd func(tea.Cmd)
	pumpCmd = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		if msg == nil {
			return
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			for _, sub := range batch {
				pumpCmd(sub)
			}
			return
		}
		var next tea.Cmd
		tm, next = tm.Update(msg)
		pumpCmd(next)
	}
	pumpCmd(tm.Init())

	// Before staging: Tab 2 nav rail shows !1 (untrusted).
	beforeNav := stripModalANSI(tm.View().Content)
	if !strings.Contains(beforeNav, "2 Agent & Provider") || !strings.Contains(beforeNav, "!1") {
		t.Fatalf("expected !1 untrusted count on Tab 2 before approval:\n%s", beforeNav)
	}

	// Stage trust approval from Tab 5 on symlinked aliasYAML (stored under canonical key).
	tm, fCmd := tm.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	if fCmd != nil {
		if msg := fCmd(); msg != nil {
			tm, _ = tm.Update(msg)
		}
	}
	if len(mustModel(t, tm).Draft().TrustApprovals) != 1 {
		t.Fatalf("expected 1 staged TrustApproval, got %+v", mustModel(t, tm).Draft().TrustApprovals)
	}

	// Cross-tab nav rail must clear !1 on Tab 2 and show ●1 staged!
	afterStageView := stripModalANSI(tm.View().Content)
	if !strings.Contains(afterStageView, "2 Agent & Provider ●1") {
		t.Fatalf("expected Tab 2 ●1 staged badge (without !1) after canonical Tab 5 trust approval:\n%s", afterStageView)
	}

	// Switch to Tab 2 -> Trust section ('t') and unstage via Space.
	tm, _ = tm.Update(tea.KeyPressMsg{Code: '2', Text: "2"})
	tm, _ = tm.Update(tea.KeyPressMsg{Code: 't', Text: "t"})
	rtTrustView := stripModalANSI(tm.View().Content)
	if !strings.Contains(rtTrustView, "APPROVED (staged)") {
		t.Fatalf("expected Tab 2 Trust row to reflect canonical Tab 5 staged approval:\n%s", rtTrustView)
	}
	tm, _ = tm.Update(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	if len(mustModel(t, tm).Draft().TrustApprovals) != 0 {
		t.Fatalf("expected Tab 2 unstage to clear canonical TrustApprovals, got %+v", mustModel(t, tm).Draft().TrustApprovals)
	}
	if vUnstaged := stripModalANSI(tm.View().Content); !strings.Contains(vUnstaged, "2 Agent & Provider !1") {
		t.Fatalf("expected !1 untrusted badge restored on Tab 2 after unstaging in Tab 2:\n%s", vUnstaged)
	}

	// Simulate trusting on disk in `aide config` and returning via ReloadFromDashboard.
	diskTrusted.Store(true)
	regUpdated := make(map[string]capability.Capability, len(req.CapabilityRegistry))
	maps.Copy(regUpdated, req.CapabilityRegistry)
	inspUpdated := *req.Deps.Inspect
	inspUpdated.Effective.TrustFiles = []sessionctl.TrustSummary{{Path: aliasYAML, Status: "trusted"}}

	gotM := mustModel(t, tm)
	gotM.ReloadFromDashboard(regUpdated, &inspUpdated)

	reloadedView := stripModalANSI(gotM.View().Content)
	if strings.Contains(reloadedView, "2 Agent & Provider !1") {
		t.Fatalf("expected ReloadFromDashboard to refresh Tab 2 trustReviews and clear !1:\n%s", reloadedView)
	}
	if strings.Contains(reloadedView, "[UNTRUSTED]") || !strings.Contains(reloadedView, "[TRUSTED]") {
		t.Fatalf("expected ReloadFromDashboard to update Tab 2 trust row from UNTRUSTED to TRUSTED:\n%s", reloadedView)
	}
}
