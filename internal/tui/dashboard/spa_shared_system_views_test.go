package dashboard_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"filippo.io/age/plugin"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
)

func TestSPASharedAlwaysBlockedAndIsolationPresets(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	for _, dir := range []string{
		filepath.Join(home, ".existing-secret"),
		filepath.Join(home, "corp-ro"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sandboxYAML := strings.Join([]string{
		"never_allow:",
		"  - ~/.initial-block",
		"sandboxes:",
		"  strict:",
		"    readable_extra:",
		"      - ~/strict-ro",
		"  unused:",
		"    readable_extra:",
		"      - ~/unused-ro",
		"",
	}, "\n")
	setupTwoProfileTestConfig(t, configDir, "", "", "sandbox: strict\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSharedBlocked,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// Locked vault rule cannot be removed.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "cannot be removed") {
		t.Fatalf("expected locked vault removal error:\n%s", cur.View().Content)
	}

	// Rapid-add two Always Blocked folders back-to-back without reopening 'a', verifying [✓ exists] & [! not found], then blank Enter closes.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "~/.existing-secret")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Folder · blocked · ✓ exists") || !strings.Contains(plain, "+ Block Folder") || !strings.Contains(plain, "▎ Global Always-Blocked Rules") {
		t.Fatalf("expected [Folder · blocked · ✓ exists] with rapid-add composer open and list visible below:\n%s", plain)
	}
	cur = typeAndPump(t, cur, "~/.company-keys")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Folder · blocked · ! not found") {
		t.Fatalf("expected [Folder · blocked · ! not found] for ~/.company-keys:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // blank Enter closes composer
	if strings.Contains(stripDashboardANSI(cur.View().Content), "▎ + Block Folder") {
		t.Fatalf("expected blank Enter to close Always Blocked folder composer:\n%s", cur.View().Content)
	}

	// Add Always Blocked env var ('v'), close composer with Esc, then inline edit ('e') COMPANY_MASTER_KEY -> COMPANY_ROOT_KEY.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'v', Text: "v"})
	cur = typeAndPump(t, cur, "COMPANY_MASTER_KEY")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, len("COMPANY_MASTER_KEY"), "COMPANY_ROOT_KEY")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Navigate to ~/.initial-block, delete ('d'), verify 'u' undo restores it, then delete again cleanly.
	for range 6 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/.initial-block") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "~/.company-keys") || !strings.Contains(plain, "COMPANY_ROOT_KEY") || strings.Contains(plain, "COMPANY_MASTER_KEY") || strings.Contains(plain, "~/.initial-block ") {
		t.Fatalf("Always Blocked list state unexpected after delete:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'u', Text: "u"})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "~/.initial-block ") || !strings.Contains(plain, "Undid:") {
		t.Fatalf("expected 'u' undo to restore ~/.initial-block:\n%s", plain)
	}
	for range 6 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/.initial-block") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})

	// Switch to Isolation Presets via sidebar (Esc -> j -> Enter).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if dm := mustDashboardModel(t, cur); dm.ActiveRoute() != dashboard.RouteSharedPresets {
		t.Fatalf("expected RouteSharedPresets, got %s", dm.ActiveRoute())
	}

	// Attempt to delete 'strict' while 'work' uses it -> referential block!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "used by work") {
		t.Fatalf("expected referential delete refusal for strict:\n%s", cur.View().Content)
	}

	// Move to 'unused' and delete it cleanly ('j', 'D').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `Deleted isolation preset "unused"`) {
		t.Fatalf("expected unused preset deleted:\n%s", cur.View().Content)
	}

	// Create new preset 'corp-strict' ('n'), enter right panel ('Enter'), rapid-add folders with existence badges, test 'd'/'u', then env & protections.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = typeAndPump(t, cur, "corp-strict")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `Created isolation preset "corp-strict"`) {
		t.Fatalf("expected corp-strict created:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // focus right panel
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "~/corp-ro")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "READ-ONLY · ✓ exists") || !strings.Contains(plain, "+ Add Folder") {
		t.Fatalf("expected [READ-ONLY · ✓ exists] with inline composer staying open on Isolation Presets:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}) // Read & Write
	cur = typeAndPump(t, cur, "~/corp-missing-rw")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "READ & WRITE · ! not found") {
		t.Fatalf("expected [READ & WRITE · ! not found] in Isolation Presets:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	plain = stripDashboardANSI(cur.View().Content)
	if strings.Contains(plain, "~/corp-missing-rw ") || !strings.Contains(plain, "Folders (1)") {
		t.Fatalf("expected ~/corp-missing-rw removed after 'd':\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'u', Text: "u"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "~/corp-missing-rw ") || !strings.Contains(plain, "Folders (2)") || !strings.Contains(plain, "Undid:") {
		t.Fatalf("expected 'u' undo to restore ~/corp-missing-rw in Isolation Presets:\n%s", plain)
	}
	for range 5 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/corp-missing-rw") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	// Verify 'A' shortcut on Isolation Presets pre-selects [Read & Write] and Esc closes cleanly, then inline edit ('e') folder & env rules.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'A', Text: "A"})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "▎ + Add Folder") || !strings.Contains(plain, "[Read & Write]") {
		t.Fatalf("expected 'A' shortcut on Isolation Presets to open [Read & Write] composer:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	for range 6 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/corp-ro") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, len("~/corp-ro"), "~/corp-ro-edited")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "~/corp-ro-edited") || strings.Contains(plain, "~/corp-ro ") {
		t.Fatalf("expected inline edit of Isolation Presets folder ~/corp-ro -> ~/corp-ro-edited:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Env tab
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'C', Text: "C"}) // Strict CleanEnv
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "CORP_TOOL_FLAG")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close env composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = clearTextAndType(t, cur, len("CORP_TOOL_FLAG"), "CORP_TOOL_ENV")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "CORP_TOOL_ENV") || strings.Contains(plain, "CORP_TOOL_FLAG") {
		t.Fatalf("expected inline edit of Isolation Presets env CORP_TOOL_FLAG -> CORP_TOOL_ENV:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Protections tab (cursor starts on Network Access row)
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight})

	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(reloaded.NeverAllow, "~/.company-keys") || containsString(reloaded.NeverAllow, "~/.initial-block") {
		t.Fatalf("persisted NeverAllow = %v", reloaded.NeverAllow)
	}
	if !containsString(reloaded.NeverAllowEnv, "COMPANY_ROOT_KEY") || containsString(reloaded.NeverAllowEnv, "COMPANY_MASTER_KEY") {
		t.Fatalf("persisted NeverAllowEnv = %v", reloaded.NeverAllowEnv)
	}
	if _, exists := reloaded.Sandboxes["unused"]; exists {
		t.Fatalf("unused preset still exists on disk after delete")
	}
	cs, ok := reloaded.Sandboxes["corp-strict"]
	if !ok || cs.CleanEnv == nil || !*cs.CleanEnv || !containsString(cs.ReadableExtra, "~/corp-ro-edited") || !containsString(cs.EnvAllow, "CORP_TOOL_ENV") {
		t.Fatalf("persisted corp-strict = %+v, ok=%v", cs, ok)
	}
	if cs.Network == nil || cs.Network.Mode != "none" {
		t.Fatalf("corp-strict Network = %+v, want none", cs.Network)
	}
}

func TestSPAHealthDoctorJumpsFixesAndRefusal(t *testing.T) {
	t.Parallel()

	// 1. Verify deterministic Finding.ID -> Route mapping.
	jumpCases := []struct {
		id     string
		want   dashboard.Route
		wantOK bool
	}{
		{"credential.key-missing", dashboard.RouteProfileProviders, true},
		{"gateway.unreachable", dashboard.RouteProfileProviders, true},
		{"secret.store-locked", dashboard.RouteProfileProviders, true},
		{"config.secret-bad", dashboard.RouteProfileProviders, true},
		{"config.template-invalid", dashboard.RouteProfileProviders, true},
		{"sandbox.landlock-deny", dashboard.RouteProfileAccess, true},
		{"config.sandbox-missing", dashboard.RouteProfileAccess, true},
		{"capability.missing-binary", dashboard.RouteProfileTools, true},
		{"cap.deprecated", dashboard.RouteProfileTools, true},
		{"config.unknown-agent", dashboard.RouteProfileGeneral, true},
		{"config.no-match-rules", dashboard.RouteProfileGeneral, true},
		{"agent.not-found", dashboard.RouteProfileGeneral, true},
		{"profile.bad-dir", dashboard.RouteProfileGeneral, true},
		{"project.untrusted", dashboard.RouteProfileGeneral, true},
		{"project.parse-failed", "", false},
		{"provision.drifted", dashboard.RouteSystemHealth, true},
		{"skillshare.targets-drifted", dashboard.RouteSystemHealth, true},
		{"other.unmapped", "", false},
	}
	for _, tc := range jumpCases {
		got, ok := dashboard.RouteForDoctorFinding(tc.id)
		if ok != tc.wantOK || got != tc.want {
			t.Fatalf("RouteForDoctorFinding(%q) = (%q, %v), want (%q, %v)", tc.id, got, ok, tc.want, tc.wantOK)
		}
	}

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu         sync.Mutex
		ranFixes   []string
		openedFile string
		openedLine int
		insideSbx  bool
	)
	deps := testStubDeps()
	deps.OpenEditor = func(file string, line int) tea.Cmd {
		mu.Lock()
		openedFile = file
		openedLine = line
		mu.Unlock()
		return nil
	}
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		mu.Lock()
		inSbx := insideSbx
		mu.Unlock()
		rep := doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:       "credential.key-missing",
				Profile:  "default",
				Severity: doctor.SeverityError,
				Subject:  "anthropic",
				Message:  "Missing key for anthropic",
			},
			{
				ID:       "sandbox.overlap",
				Profile:  "default",
				Severity: doctor.SeverityWarning,
				Subject:  "sandbox",
				Message:  "Sandbox minor issue",
				Fix:      doctor.Fix{Argv: []string{"aide", "fix-sbx"}},
			},
			{
				ID:           "capability.missing",
				Profile:      "default",
				Severity:     doctor.SeverityWarning,
				Subject:      "docker",
				Message:      "Docker permission wide",
				WidensAccess: true,
				Fix:          doctor.Fix{Argv: []string{"aide", "fix-docker"}},
			},
			{
				ID:         "config.yaml-note",
				Profile:    "default",
				Severity:   doctor.SeverityTip,
				Subject:    "config.yaml",
				Message:    "Review config.yaml line",
				EditorFile: "/tmp/test-config.yaml",
				EditorLine: 7,
			},
			{
				ID:       "profile.other-only",
				Profile:  "work",
				Severity: doctor.SeverityError,
				Subject:  "work",
				Message:  "Other profile issue should be hidden on default",
			},
		})
		rep.InsideSandbox = inSbx
		return rep, nil
	}
	deps.RunDoctorFix = func(_ context.Context, argv []string) (string, int, error) {
		mu.Lock()
		ranFixes = append(ranFixes, strings.Join(argv, " "))
		mu.Unlock()
		return "ok", 0, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Missing key for anthropic") {
		t.Fatalf("expected default finding in Health tab:\n%s", cur.View().Content)
	}
	if strings.Contains(plain, "Other profile issue should be hidden") {
		t.Fatalf("other profile's finding leaked into activeProfile default Health view:\n%s", cur.View().Content)
	}

	// Deterministic jump ('g') on credential.key-missing -> RouteProfileProviders.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'g', Text: "g"})
	if dm := mustDashboardModel(t, cur); dm.ActiveRoute() != dashboard.RouteProfileProviders {
		t.Fatalf("expected jump to RouteProfileProviders, got %s", dm.ActiveRoute())
	}

	// Return to Health & Sync (via ':' command palette).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "health")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // capability.missing (sorted alphabetically within Warning)

	// 'f' on WidensAccess finding warns and 'n' cancels.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'f', Text: "f"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "widens what the sandboxed agent can access") {
		t.Fatalf("expected WidensAccess warning on fix-docker:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'n', Text: "n"})

	// 'F' queues only non-widening safe fixes ('aide fix-sbx', skipping 'aide fix-docker').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'F', Text: "F"})
	batchView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(batchView, "aide fix-sbx") || strings.Contains(batchView, "aide fix-docker") {
		t.Fatalf("expected 'F' to queue only non-widening safe fixes:\n%s", batchView)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'y', Text: "y"})

	mu.Lock()
	gotRuns := append([]string(nil), ranFixes...)
	mu.Unlock()
	if len(gotRuns) != 1 || gotRuns[0] != "aide fix-sbx" {
		t.Fatalf("ranFixes = %v, want [aide fix-sbx]", gotRuns)
	}

	// '→' switches scope from This Directory (ScopeHere) to Other Profiles (ScopeOther), revealing work finding.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight})
	otherPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(otherPlain, "Other profile issue should be hidden on default") {
		t.Fatalf("expected Other Profiles scope to reveal work profile finding:\n%s", otherPlain)
	}

	// '←' returns to This Directory (ScopeHere); Enter on EditorFile finding invokes Deps.OpenEditor.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyLeft})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // capability.missing
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // sandbox.overlap
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // config.yaml-note (EditorFile)
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	mu.Lock()
	gotFile, gotLine := openedFile, openedLine
	mu.Unlock()
	if gotFile != "/tmp/test-config.yaml" || gotLine != 7 {
		t.Fatalf("OpenEditor = (%q, %d), want (/tmp/test-config.yaml, 7)", gotFile, gotLine)
	}

	// InsideSandbox refusal on 'f' / 'F'.
	mu.Lock()
	insideSbx = true
	mu.Unlock()
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'r', Text: "r"})
	for _, k := range []tea.KeyPressMsg{{Code: 'f', Text: "f"}, {Code: 'F', Text: "F"}} {
		cur = pressKey(t, cur, k)
		if !strings.Contains(stripDashboardANSI(cur.View().Content), "inside an aide sandbox") {
			t.Fatalf("expected InsideSandbox refusal banner on %q:\n%s", k.String(), cur.View().Content)
		}
	}
}

func TestSPAHealthDoctor_DirtyGuardFKeysSyncSAndReload(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu        sync.Mutex
		ranFixes  []string
		forceSync []bool
		syncCalls int
	)
	deps := testStubDeps()
	deps.LoadProvisionPlan = nil
	deps.LoadProvisionPlanWithUI = func(_ context.Context, _, _, _, profile string, forceSecrets bool, _ *plugin.ClientUI) (dashboard.ProvisionSnapshot, error) {
		mu.Lock()
		syncCalls++
		forceSync = append(forceSync, forceSecrets)
		mu.Unlock()
		return dashboard.ProvisionSnapshot{ProfileName: profile, AgentName: "claude"}, nil
	}
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:       "sandbox.redundant-allow",
				Profile:  "default",
				Severity: doctor.SeverityWarning,
				Subject:  "~/sub",
				Message:  "Redundant rule ~/sub",
				Fix:      doctor.Fix{Argv: []string{"aide", "fix-safe"}},
			},
			{
				ID:           "capability.suggested",
				Profile:      "default",
				Severity:     doctor.SeverityTip,
				Subject:      "docker",
				Message:      "Docker suggestion",
				WidensAccess: true,
				Fix:          doctor.Fix{Argv: []string{"aide", "fix-widen"}},
			},
		}), nil
	}
	deps.RunDoctorFix = func(_ context.Context, argv []string) (string, int, error) {
		mu.Lock()
		ranFixes = append(ranFixes, strings.Join(argv, " "))
		mu.Unlock()
		// Simulate disk config mutation performed by the fix command.
		profPath := filepath.Join(configDir, "profiles", "work.yaml")
		if err := os.WriteFile(profPath, []byte("agent: codex\n"), 0o600); err != nil {
			return err.Error(), 1, err
		}
		return "ok", 0, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// Visit Sync tab once so syncLoaded=true for 'default', then return to Doctor tab.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	mu.Lock()
	syncBeforeFix := syncCalls
	mu.Unlock()

	// 1. Safe fix-all ('F') skips WidensAccess, runs fix-safe, reloads dashboardState, and invalidates syncLoaded!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'F', Text: "F"})
	confPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(confPlain, "aide fix-safe") || strings.Contains(confPlain, "aide fix-widen") {
		t.Fatalf("'F' should queue only non-widening safe fixes:\n%s", confPlain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'y', Text: "y"})
	mu.Lock()
	gotRuns := append([]string(nil), ranFixes...)
	mu.Unlock()
	if len(gotRuns) != 1 || gotRuns[0] != "aide fix-safe" {
		t.Fatalf("ranFixes = %v, want [aide fix-safe]", gotRuns)
	}

	// Switching to Sync tab on the same 'default' profile must reload because doctorFixDoneMsg cleared syncLoaded.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	mu.Lock()
	syncAfterSwitch := syncCalls
	mu.Unlock()
	if syncAfterSwitch <= syncBeforeFix {
		t.Fatalf("expected HealthTabSync reload after doctorFixDoneMsg (before=%d after=%d)", syncBeforeFix, syncAfterSwitch)
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "(S)") {
		t.Fatalf("expected Sync tab shortcut (S):\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'S', Text: "S"})
	mu.Lock()
	gotForce := append([]bool(nil), forceSync...)
	mu.Unlock()
	if len(gotForce) == 0 || !gotForce[len(gotForce)-1] {
		t.Fatalf("expected 'S' on Sync tab to toggle forceSecrets=true, got %v", gotForce)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["}) // back to Doctor

	// Verify dashboardState reloaded work.yaml -> codex by switching to work profile and checking Overview.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // default -> work
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'h', Text: "h"})
	for mustDashboardModel(t, cur).ActiveRoute() != dashboard.RouteProfileOverview {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"}) // back to Overview
	}
	if ovr := stripDashboardANSI(cur.View().Content); !strings.Contains(ovr, "codex") {
		t.Fatalf("expected dashboardState reload after doctor fix to show updated agent codex:\n%s", ovr)
	}

	// Switch back to default and Health & Sync.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"}) // work -> default
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "health")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// 2. Stage a preference edit -> dirty stage blocks 'f' and 'F' on HealthTabDoctor!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sync
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Prefs
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "ctrl+g")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["}) // Sync
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["}) // Doctor

	for _, key := range []tea.KeyPressMsg{{Code: 'f', Text: "f"}, {Code: 'F', Text: "F"}} {
		cur = pressKey(t, cur, key)
		plain := stripDashboardANSI(cur.View().Content)
		if !strings.Contains(plain, "save (w) or discard") {
			t.Fatalf("expected dirty stage to block %q with save/discard prompt:\n%s", key.String(), plain)
		}
	}
}

func TestSPAHealthDoctor_BatchConfirmPromptPinnedAtShortHeights(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var findings []doctor.Finding
	for i := range 20 {
		findings = append(findings, doctor.Finding{
			ID:       "sandbox.redundant-allow",
			Profile:  "default",
			Severity: doctor.SeverityWarning,
			Subject:  filepath.Join("~/pkg", string(rune('a'+i))),
			Message:  "Redundant allow #" + string(rune('A'+i)),
			Fix:      doctor.Fix{Argv: []string{"aide", "sandbox", "allow", "--rm", "pkg-" + string(rune('a'+i))}},
		})
	}
	findings = append(findings, doctor.Finding{
		ID:           "capability.suggested",
		Profile:      "default",
		Severity:     doctor.SeverityTip,
		Subject:      "docker",
		Message:      "Docker suggestion",
		WidensAccess: true,
		Fix:          doctor.Fix{Argv: []string{"aide", "cap", "enable", "docker"}},
	})

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, findings), nil
	}

	for _, sz := range [][2]int{{80, 24}, {40, 12}} {
		var cur tea.Model = dashboard.NewModel(dashboard.Config{
			ConfigDir:    configDir,
			CWD:          home,
			HomeDir:      home,
			Cols:         sz[0],
			Rows:         sz[1],
			InitialRoute: dashboard.RouteSystemHealth,
			Deps:         deps,
		})
		cur = runModelCmd(t, cur, cur.Init())
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'F', Text: "F"})

		plain := stripDashboardANSI(cur.View().Content)
		lines := strings.Split(plain, "\n")
		if len(lines) > sz[1] {
			t.Fatalf("%dx%d confirm exceeded height %d (%d lines):\n%s", sz[0], sz[1], sz[1], len(lines), plain)
		}
		if !strings.Contains(plain, "Apply all safe fixes? [y/n]") {
			t.Fatalf("%dx%d batch confirm clipped [y/n] prompt:\n%s", sz[0], sz[1], plain)
		}
	}
}

func TestSPAOverview_UnrelatedAgentNotOnPathDoesNotSuppressAgentError(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: claude\n  ghost:\n    binary: aide-nonexistent-ghost\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	// Profile 'default' references unknown agent 'bogus-agent', while unrelated 'ghost' is missing on PATH.
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: bogus-agent\nmatch:\n  - path: ~/proj\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "bogus-agent"}, []doctor.Finding{
			{
				ID:       "config.agent-not-on-path",
				Profile:  "",
				Subject:  "ghost",
				Severity: doctor.SeverityWarning,
				Message:  `agent "ghost" binary "aide-nonexistent-ghost" not found on PATH`,
			},
		}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Switch to Overview via sidebar so Health report is loaded and Overview computes profile health.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'h', Text: "h"})
	for range 7 {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	plain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(plain, "Everything looks good") {
		t.Fatalf("unrelated ghost agent-not-on-path suppressed default profile's unknown agent error:\n%s", plain)
	}
	if strings.Contains(plain, "aide-nonexistent-ghost") {
		t.Fatalf("unrelated ghost agent-not-on-path attached to default profile Overview:\n%s", plain)
	}
	if !strings.Contains(plain, "bogus-agent") {
		t.Fatalf("expected Overview health alert for bogus-agent:\n%s", plain)
	}
}

func TestSPASyncScopedToProfileWithYubiKeyAndApply(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu          sync.Mutex
		loadedProfs []string
		appliedProf string
		gotPIN      string
	)
	deps := testStubDeps()
	deps.LoadProvisionPlan = nil
	deps.LoadProvisionPlanWithUI = func(_ context.Context, _, _, _, profile string, _ bool, ui *plugin.ClientUI) (dashboard.ProvisionSnapshot, error) {
		mu.Lock()
		loadedProfs = append(loadedProfs, profile)
		mu.Unlock()
		if profile == "work" && ui != nil {
			pin, err := ui.RequestValue("yubikey", "Unlock Sync Vault PIN", true)
			if err != nil {
				return dashboard.ProvisionSnapshot{}, err
			}
			mu.Lock()
			gotPIN = pin
			mu.Unlock()
		}
		return dashboard.ProvisionSnapshot{
			ProfileName: profile,
			AgentName:   "claude",
			Plan: provision.Plan{
				Ops: []provision.Op{{
					Kind:   provision.KindPlugin,
					Name:   "test-skill-" + profile,
					OpKind: provision.OpInstall,
				}},
			},
			DiffLines: nil,
		}, nil
	}
	deps.ApplyProvision = func(_ context.Context, snap dashboard.ProvisionSnapshot) (provision.ApplyResult, error) {
		mu.Lock()
		appliedProf = snap.ProfileName
		mu.Unlock()
		return provision.ApplyResult{Performed: 1, Skipped: 0}, nil
	}

	// Launch cleanly via Init and drive YubiKey PIN prompt delivered on load.
	var m tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	initCmd := m.Init()
	// Drive init batch messages until RequestValue PIN prompt appears.
	var pending []tea.Cmd
	m, pending = driveUntilPromptOrDone(t, m, []tea.Cmd{initCmd})
	if !strings.Contains(stripDashboardANSI(m.View().Content), "Unlock Sync Vault PIN") {
		t.Fatalf("expected inline Sync YubiKey PIN prompt:\n%s", m.View().Content)
	}
	m = sendRunes(t, m, "778899")
	next, enterCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if enterCmd != nil {
		pending = append(pending, enterCmd)
	}
	m, _ = driveUntilPromptOrDone(t, next, pending)
	if !strings.Contains(stripDashboardANSI(m.View().Content), "test-skill-work") && gotPIN != "778899" {
		t.Fatalf("gotPIN=%q, want 778899", gotPIN)
	}

	// Switch to Sync sub-tab (']') and apply ('a' -> 'y').
	m = pressKey(t, m, tea.KeyPressMsg{Code: 'l', Text: "l"})
	m = pressKey(t, m, tea.KeyPressMsg{Code: ']', Text: "]"})
	if !strings.Contains(stripDashboardANSI(m.View().Content), "Target: work") {
		t.Fatalf("expected Sync tab scoped to Target: work:\n%s", m.View().Content)
	}
	m = pressKey(t, m, tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !strings.Contains(stripDashboardANSI(m.View().Content), `Apply sync plan for profile "work"`) {
		t.Fatalf("expected Sync apply confirm for work:\n%s", m.View().Content)
	}
	// Note: applying reloads plan for work, which will trigger RequestValue again; answer PIN cleanly!
	var applyCmd tea.Cmd
	m, applyCmd = m.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	m, pending = driveUntilPromptOrDone(t, m, []tea.Cmd{applyCmd})
	if strings.Contains(stripDashboardANSI(m.View().Content), "Unlock Sync Vault PIN") {
		m = sendRunes(t, m, "778899")
		next, eCmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		if eCmd != nil {
			pending = append(pending, eCmd)
		}
		m, _ = driveUntilPromptOrDone(t, next, pending)
	}
	mu.Lock()
	gotApplied := appliedProf
	mu.Unlock()
	if gotApplied != "work" {
		t.Fatalf("appliedProf = %q, want work", gotApplied)
	}

	// Switch profile via 'p' -> default -> Sync plan reloads scoped to default!
	m = pressKey(t, m, tea.KeyPressMsg{Code: 'p', Text: "p"})
	m = pressKey(t, m, tea.KeyPressMsg{Code: 'k', Text: "k"}) // work -> default
	m = pressKey(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(m.View().Content), "Target: default") {
		t.Fatalf("expected Sync tab updated to Target: default after profile switch:\n%s", m.View().Content)
	}
	mu.Lock()
	profs := append([]string(nil), loadedProfs...)
	mu.Unlock()
	if !containsString(profs, "work") || !containsString(profs, "default") {
		t.Fatalf("loadedProfs = %v, want both work and default", profs)
	}
}

func driveUntilPromptOrDone(t *testing.T, m tea.Model, queue []tea.Cmd) (tea.Model, []tea.Cmd) {
	t.Helper()
	for steps := 0; len(queue) > 0 && steps < 32; steps++ {
		c := queue[0]
		queue = queue[1:]
		if c == nil {
			continue
		}
		msg := c()
		if msg == nil {
			continue
		}
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		var nextCmd tea.Cmd
		m, nextCmd = m.Update(msg)
		if pm, ok := msg.(yubikey.PromptMsg); ok && pm.Prompt.Kind == yubikey.PromptRequestValue {
			if nextCmd != nil {
				queue = append(queue, nextCmd)
			}
			return m, queue
		}
		if nextCmd != nil {
			queue = append(queue, nextCmd)
		}
	}
	return m, nil
}

func TestSPAPreferencesAndMuxEditing(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sync
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Preferences & Mux

	// Row 1 (after subheader): Prefix Shortcut -> set "ctrl+g".
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "ctrl+g")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Row 2: Quick Menu Hotkey -> test invalid value "bogus-key" rejected cleanly!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "bogus-key")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "invalid") {
		t.Fatalf("expected invalid TUIKey rejection:\n%s", cur.View().Content)
	}

	// Move down cleanly to "Statusline Modules" and set "sandbox, context", then "tmux Integration" -> Enabled & "tmux Prefix" -> "C-b".
	for range 12 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "Statusline Modules") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "sandbox, context")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	for range 15 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "tmux Integration") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if !viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "tmux Integration") {
		t.Fatalf("failed to navigate to tmux Integration row:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight}) // Default -> Enabled
	afterCycle := stripDashboardANSI(cur.View().Content)
	if !viewHasCursorOnLine(afterCycle, "tmux Integration:") || !strings.Contains(afterCycle, "< Enabled >") {
		t.Fatalf("expected tmux Integration cycled to Enabled:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "C-b")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Preferences == nil || reloaded.Preferences.Prefix != "ctrl+g" {
		t.Fatalf("persisted Preferences = %+v, want Prefix ctrl+g", reloaded.Preferences)
	}
	if reloaded.Statusline == nil || len(reloaded.Statusline.Order) != 2 || reloaded.Statusline.Order[0] != "sandbox" {
		t.Fatalf("persisted Statusline = %+v", reloaded.Statusline)
	}
	tm, ok := reloaded.Mux["tmux"]
	if !ok || tm.Enabled == nil || !*tm.Enabled || tm.Prefix != "C-b" {
		t.Fatalf("persisted Mux[tmux] = %+v, ok=%v", tm, ok)
	}
}

func TestSPAUsageSyncedToActiveProfileWithBracketsAndW(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu          sync.Mutex
		loadedScope []usage.Scope
	)
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		mu.Lock()
		loadedScope = append(loadedScope, scope)
		mu.Unlock()
		return usage.CacheResult{
			State: usage.CacheFresh,
			Snapshot: &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				UpdatedAt:     time.Now().UTC(),
				Report: usage.Report{
					Scope:        scope,
					TotalCostUSD: 12.34,
					TotalTokens:  5000,
					Days: []usage.PeriodEntry{{
						Period:       time.Now().Format("2006-01-02"),
						TotalCostUSD: 12.34,
						TotalTokens:  5000,
						Models:       []string{"claude-sonnet"},
					}},
					Weeks: []usage.PeriodEntry{{
						Period:       "2026-W49",
						TotalCostUSD: 12.34,
						TotalTokens:  5000,
						Models:       []string{"claude-sonnet"},
					}},
				},
			},
		}
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteSystemUsage,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Usage & Cost › work") || !strings.Contains(plain, "[/]:view") {
		t.Fatalf("expected Usage & Cost synced to work with [/]:view footer:\n%s", cur.View().Content)
	}
	if strings.Contains(plain, "p:scope") {
		t.Fatalf("usageview footer should omit p:scope when DisableProfileSwitch is set:\n%s", cur.View().Content)
	}

	// Switch to Trends via ']' and press uppercase 'W' -> switches granularity to Weekly WITHOUT opening Review modal!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "d/W/m") {
		t.Fatalf("expected Trends footer hint d/W/m when SubTabBracketsOnly=true:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'W', Text: "W"})
	plain = stripDashboardANSI(cur.View().Content)
	if strings.Contains(plain, "Review & Save") || !strings.Contains(plain, "Weekly") {
		t.Fatalf("expected 'W' to switch to Weekly trends without opening Review modal:\n%s", cur.View().Content)
	}

	// Lowercase 'w' still opens Review & Save cleanly!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'w', Text: "w"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Review") {
		t.Fatalf("expected lowercase 'w' to open Review & Save modal:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Switch active profile via 'p' -> k (work -> default) -> Enter syncs Usage & Cost to 'default'!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Usage & Cost › default") {
		t.Fatalf("expected Usage & Cost synced to default:\n%s", cur.View().Content)
	}

	// 'P' toggles All Profiles <-> default, and clicking All Profiles pill via mouse works too!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'P', Text: "P"})
	viewOut := cur.View().Content
	dashboard.WaitZoneForTest(t, dashboard.SidebarRouteZoneIDForTest(dashboard.RouteProfileOverview))
	allX, allY, ok := findViewCoords(viewOut, "All Profiles")
	if !ok {
		t.Fatalf("expected All Profiles pill rendered:\n%s", viewOut)
	}
	// Click 'default' pill on the Usage scope row (not the top-bar profile switcher),
	// then click 'All Profiles' pill.
	plainLines := strings.Split(stripDashboardANSI(viewOut), "\n")
	if allY >= 0 && allY < len(plainLines) {
		if idx := strings.Index(plainLines[allY], "default"); idx >= 0 {
			cur = pressKeyClick(t, cur, idx+1, allY)
		}
	}
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, dashboard.SidebarRouteZoneIDForTest(dashboard.RouteProfileOverview))
	cur = pressKeyClick(t, cur, allX, allY)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "All Profiles") {
		t.Fatalf("expected All Profiles pill rendered:\n%s", cur.View().Content)
	}

	mu.Lock()
	scopes := append([]usage.Scope(nil), loadedScope...)
	mu.Unlock()
	var sawWork, sawDefault, sawAll bool
	for _, sc := range scopes {
		switch {
		case sc.Kind == usage.ScopeProfile && sc.Profile == "work":
			sawWork = true
		case sc.Kind == usage.ScopeProfile && sc.Profile == "default":
			sawDefault = true
		case sc.Kind == usage.ScopeAll:
			sawAll = true
		}
	}
	if !sawWork || !sawDefault || !sawAll {
		t.Fatalf("expected LoadUsage calls for work, default, and All; got %+v", scopes)
	}
}

func TestSPAUsageAllProfilesSwitchAndUnsavedProfileNoFlipFlop(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu          sync.Mutex
		loadedScope []usage.Scope
	)
	deps := testStubDeps()
	deps.LoadUsage = func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
		mu.Lock()
		loadedScope = append(loadedScope, scope)
		mu.Unlock()
		return usage.CacheResult{
			State: usage.CacheFresh,
			Snapshot: &usage.CachedSnapshot{
				SchemaVersion: usage.CacheSchemaVersion,
				Scope:         scope,
				UpdatedAt:     time.Now().UTC(),
				Report: usage.Report{
					Scope:        scope,
					TotalCostUSD: 5.0,
					TotalTokens:  1000,
				},
			},
		}
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteSystemUsage,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// 1. Toggle into All Profiles ('P'), then switch active profile to 'default':
	//    Scope bar must show 'default' (NOT stale 'work'), while heading stays 'All Profiles'.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'P', Text: "P"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"}) // work -> default
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Usage & Cost › All Profiles") {
		t.Fatalf("expected heading 'Usage & Cost › All Profiles':\n%s", plain)
	}
	scopeLine := ""
	for _, l := range strings.Split(plain, "\n") {
		if strings.Contains(l, "Scope:") {
			scopeLine = l
			break
		}
	}
	if !strings.Contains(scopeLine, "default") || strings.Contains(scopeLine, "work") {
		t.Fatalf("expected Scope bar in All Profiles mode to update to 'default' and drop stale 'work': %q", scopeLine)
	}

	// 2. Toggle back to profile scope ('P' -> default), then create a brand-new unsaved profile ("staging").
	//    Must switch cleanly once to All Profiles (no LoadUsage call for unsaved "staging", no flip-flop).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'P', Text: "P"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Usage & Cost › default") {
		t.Fatalf("expected 'P' to toggle back to default profile:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur = typeAndPump(t, cur, "staging")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Trigger consecutive syncs (navigate to Health & Sync and back to Usage without waiting
	// on the 30s idle poll tick returned by SetActive(true) when highlighting Usage & Cost).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Also verify pressing 'P' on an unsaved profile does not switch into an un-queryable ScopeProfile.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'P', Text: "P"})

	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "staging") || !strings.Contains(plain, "Usage & Cost › All Profiles") {
		t.Fatalf("expected unsaved profile 'staging' to remain cleanly in All Profiles:\n%s", plain)
	}
	for _, l := range strings.Split(plain, "\n") {
		if strings.Contains(l, "Scope:") && (strings.Contains(l, "default") || strings.Contains(l, "work") || strings.Contains(l, "staging")) {
			t.Fatalf("expected unsaved profile Scope bar to show only All Profiles without stale/unsaved profile pill: %q", l)
		}
	}
	mu.Lock()
	for _, sc := range loadedScope {
		if sc.Kind == usage.ScopeProfile && sc.Profile == "staging" {
			mu.Unlock()
			t.Fatalf("LoadUsage unexpectedly called for unsaved profile 'staging': %+v", loadedScope)
		}
	}
	mu.Unlock()
}

func pressKeyClick(t *testing.T, cur tea.Model, x, y int) tea.Model {
	t.Helper()
	next, cmd := cur.Update(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	cur = runModelCmd(t, next, cmd)
	next, cmd = cur.Update(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft})
	return runModelCmd(t, next, cmd)
}

func TestSPAHealthDoctorMouseRowSelection(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:       "credential.key-missing",
				Profile:  "default",
				Severity: doctor.SeverityError,
				Subject:  "anthropic",
				Message:  "Missing key for anthropic",
			},
			{
				ID:       "capability.missing",
				Profile:  "default",
				Severity: doctor.SeverityWarning,
				Subject:  "docker",
				Message:  "Docker permission wide",
			},
		}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "hlth-item-1")
	zHlt := zone.Get("hlth-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zHlt.StartX, Y: zHlt.StartY, Button: tea.MouseLeft})
	if plainHlt := stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plainHlt, "Docker permission wide") {
		t.Fatalf("expected click on hlth-item-1 to select Docker permission wide:\n%s", plainHlt)
	}
}

func TestSPAPrefs_StatuslineEnabledToggleReconcilesClaudeSettings(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	// Pre-seed a third-party statusLine in default Claude launch dir so toggling off later restores it.
	claudeDir := (config.Context{Agent: "claude"}).LaunchConfigDir("claude", home, nil)
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"statusLine":{"type":"command","command":"my-custom-status"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sync
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Preferences & Mux

	for range 12 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "Enable Native Statusline") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if !viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "Enable Native Statusline") {
		t.Fatalf("failed to navigate to Enable Native Statusline row:\n%s", cur.View().Content)
	}

	// Toggle true -> false, save, verify config.yaml has enabled: false and custom command remains untouched.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace})
	cur = commitViaReviewModal(t, cur)

	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Statusline == nil || reloaded.Statusline.Enabled == nil || *reloaded.Statusline.Enabled {
		t.Fatalf("expected Statusline.Enabled=false after toggle save, got %+v", reloaded.Statusline)
	}

	// Toggle false -> true, save, verify wrapper installed in ~/.claude/settings.json.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace})
	cur = commitViaReviewModal(t, cur)
	rawSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawSettings), "aide-statusline-wrapper.sh") {
		t.Fatalf("expected wrapper installed in ~/.claude/settings.json after enabling statusline:\n%s", string(rawSettings))
	}

	// Toggle true -> false again, save, verify custom command restored!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace})
	_ = commitViaReviewModal(t, cur)
	restoredSettings, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(restoredSettings), "my-custom-status") {
		t.Fatalf("expected my-custom-status restored in ~/.claude/settings.json after disabling statusline:\n%s", string(restoredSettings))
	}
}

func TestSPADashboard_UntrustedProjectOverrideGatedAndEmbeddedDisablesExecEditor(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	setupTwoProfileTestConfig(t, configDir, "preferences:\n  show_info: always\n  prefix: ctrl+a\n", "", "")

	// Untrusted .aide.yaml attempts to hijack active profile and preferences.
	untrustedYAML := filepath.Join(projDir, ".aide.yaml")
	if err := os.WriteFile(untrustedYAML, []byte("profile: work\npreferences:\n  show_info: off\n  prefix: ctrl+x\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ts := trust.NewStore(t.TempDir())
	deps := testStubDeps()
	deps.TrustStore = ts
	deps.OpenEditor = nil // verify Embedded:true suppresses tea.ExecProcess fallback
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:         "project.parse-failed",
				Profile:    "default",
				Severity:   doctor.SeverityError,
				Subject:    ".aide.yaml",
				EditorFile: untrustedYAML,
				EditorLine: 3,
				Message:    "Broken project YAML",
			},
		}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          projDir,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		Embedded:     true,
		InitialRoute: dashboard.RouteProfileOverview,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	if got := mustDashboardModel(t, cur).ActiveProfile(); got != "default" {
		t.Fatalf("ActiveProfile = %q, want default (untrusted .aide.yaml profile: work must not apply)", got)
	}

	// Test launch ('t') must not auto-match via untrusted .aide.yaml.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Text: "t"})
	if strings.Contains(stripDashboardANSI(cur.View().Content), `auto-matches "work"`) {
		t.Fatalf("untrusted .aide.yaml matched profile work in overview test launch:\n%s", stripDashboardANSI(cur.View().Content))
	}

	// Navigate to Health & Sync Doctor tab and press Enter on EditorFile finding.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "health")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	next, cmd := cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("expected info message cmd when Embedded:true blocks editor spawn")
	}
	msg := cmd()
	cur, follow := next.Update(msg)
	if follow != nil {
		t.Fatalf("expected no ExecProcess follow-up cmd when Embedded:true, got %v", follow)
	}
	// Extract right-pane text (sidebar sits in the left box on the same rows)
	// and collapse line wraps because TMPDIR length (e.g. /tmp/nix-shell.*)
	// can shift where the guidance banner wraps.
	view := stripDashboardANSI(cur.View().Content)
	var rightLines []string
	for _, line := range strings.Split(view, "\n") {
		if parts := strings.Split(line, "│"); len(parts) >= 4 {
			rightLines = append(rightLines, parts[3])
		}
	}
	collapsed := strings.Join(strings.Fields(strings.Join(rightLines, " ")), " ")
	if !strings.Contains(collapsed, "outside the active session, then press r to recheck") {
		t.Fatalf("expected embedded editor guidance banner, got:\n%s", view)
	}
}

func TestSPADashboard_DoctorReloadRepairsReadOnlyAndSyncsOverviewAndBadge(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")
	// Corrupt config.yaml so the dashboard starts in [Read-Only] with loadErr != "".
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(":::broken_yaml\n\t["), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		mu        sync.Mutex
		loadCalls int
	)
	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		mu.Lock()
		loadCalls++
		n := loadCalls
		mu.Unlock()
		if n == 1 {
			return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
				{
					ID:       "provision.drifted",
					Profile:  "default",
					Severity: doctor.SeverityWarning,
					Subject:  "claude",
					Message:  "Initial broken issue",
				},
			}), nil
		}
		if n == 2 {
			return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
				{
					ID:       "provision.drifted",
					Profile:  "default",
					Severity: doctor.SeverityWarning,
					Subject:  "claude",
					Message:  "Post-repair drift",
				},
			}), nil
		}
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, nil), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	initialPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(initialPlain, "[Read-Only]") {
		t.Fatalf("expected [Read-Only] banner/pill on broken config:\n%s", initialPlain)
	}

	// Repair disk config.yaml (simulating $EDITOR completion), then press 'r' in doctorview to reload.
	setupTwoProfileTestConfig(t, configDir, "", "", "")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'r', Text: "r"})

	reloadedPlain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(reloadedPlain, "[Read-Only]") {
		t.Fatalf("expected [Read-Only] cleared after repairing config and reloading doctorview:\n%s", reloadedPlain)
	}
	if !strings.Contains(reloadedPlain, "[✓ Saved w]") {
		t.Fatalf("expected [✓ Saved w] after config reload cleared loadErr:\n%s", reloadedPlain)
	}
	if !strings.Contains(reloadedPlain, "!1") {
		t.Fatalf("expected sidebar Health & Sync badge !1 from reloaded doctor.Report:\n%s", reloadedPlain)
	}

	// Reload once more with a clean report and verify sidebar badge clears to ✓ and Overview updates.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'r', Text: "r"})
	cleanPlain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(cleanPlain, "!1") {
		t.Fatalf("expected sidebar Health & Sync badge !1 cleared after clean doctor reload:\n%s", cleanPlain)
	}

	// Navigate to Overview and verify resolved drift issues are absent.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "overview")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	ovrPlain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(ovrPlain, "Post-repair drift") || strings.Contains(ovrPlain, "Initial broken issue") {
		t.Fatalf("expected Overview to drop resolved drift issues after doctor reload:\n%s", ovrPlain)
	}
}

func TestSPADashboard_DoctorReloadWhileDirtyPreservesEditsAndSyncsOverviewBadge(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")

	var (
		mu        sync.Mutex
		loadCalls int
	)
	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		mu.Lock()
		loadCalls++
		n := loadCalls
		mu.Unlock()
		if n == 1 {
			return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, nil), nil
		}
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{
			{
				ID:       "provision.drifted",
				Profile:  "default",
				Severity: doctor.SeverityWarning,
				Subject:  "claude",
				Message:  "Drifted after dirty edit",
			},
		}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteSystemHealth,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Make a staged edit in Health & Sync -> Preferences & Mux (keeps stage dirty).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Sync
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Preferences & Mux
	for range 12 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "Enable Native Statusline") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if !viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "Enable Native Statusline") {
		t.Fatalf("failed to navigate to Enable Native Statusline row:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "1 unsaved") {
		t.Fatalf("expected 1 unsaved staged change after toggling statusline:\n%s", cur.View().Content)
	}

	// Switch back to Doctor tab and press 'r' while stage is dirty.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'r', Text: "r"})

	afterReload := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(afterReload, "1 unsaved") {
		t.Fatalf("expected staged edit to be preserved after dirty doctor reload:\n%s", afterReload)
	}
	if !strings.Contains(afterReload, "!1") {
		t.Fatalf("expected sidebar Health & Sync badge !1 to update after dirty doctor reload:\n%s", afterReload)
	}

	// Navigate to Overview and verify the new doctor finding is reflected there too.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "overview")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	ovrPlain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(ovrPlain, "Drifted after dirty edit") {
		t.Fatalf("expected Overview cachedIssues to reflect new doctor report while dirty:\n%s", ovrPlain)
	}
}
