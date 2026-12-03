package dashboard_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/provision"
	_ "github.com/jskswamy/aide/internal/provision/agents/claude"
	"github.com/jskswamy/aide/internal/provision/provisiontest"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func TestProvisionSyncPlanApplyAndDoctorFixFlow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	fakeProv := &provisiontest.FakeProvisioner{
		AgentName:    "claude",
		SupportsPlug: true,
	}

	var applied bool
	var fixCalledWith []string
	var docRuns int

	deps := testStubDeps()
	deps.LoadProvisionPlan = func(_ context.Context, _, _, homeDir, profile string, force bool) (dashboard.ProvisionSnapshot, error) {
		pCtx := provision.Context{Name: profile, Agent: "claude", HomeDir: homeDir}
		desired := provision.Desired{
			Plugins: map[string]provision.Plugin{
				"beads": {Key: "beads", Source: "marketplace", Name: "beads@steveyegge/beads"},
			},
		}
		var installed provision.Installed
		if applied {
			installed.Plugins = []string{"beads"}
		}
		plan := provision.ComputePlan(pCtx, desired, installed, provision.ContextState{})
		var diffLines []tui.DiffLine
		for _, op := range plan.Ops {
			diffLines = append(diffLines, tui.DiffLine{
				Kind:    tui.DiffAdded,
				Section: op.Kind.String(),
				Label:   op.Name,
				Detail:  op.OpKind.String(),
			})
		}
		return dashboard.ProvisionSnapshot{
			ProfileName:  profile,
			AgentName:    "claude",
			ForceSecrets: force,
			StatePath:    provision.DefaultStatePath(homeDir),
			ManagedState: &provision.ManagedState{Version: provision.StateVersion},
			Provisioner:  fakeProv,
			ProvContext:  pCtx,
			Desired:      desired,
			Plan:         plan,
			DiffLines:    diffLines,
		}, nil
	}
	deps.ApplyProvision = func(_ context.Context, snap dashboard.ProvisionSnapshot) (provision.ApplyResult, error) {
		res, err := provision.Apply(snap.Provisioner, snap.Plan, provision.ApplyOptions{})
		if err == nil {
			applied = true
		}
		return res, err
	}
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		docRuns++
		var findings []doctor.Finding
		if len(fixCalledWith) == 0 {
			findings = append(findings, doctor.Finding{
				ID:           "cap.suggest",
				Subject:      "go",
				Profile:      "default",
				Severity:     doctor.SeverityTip,
				WidensAccess: true,
				Message:      "go toolchain detected; enable go capability",
				Fix: doctor.Fix{
					Argv:        []string{"aide", "cap", "enable", "go"},
					SideEffects: []string{"updates default profile"},
				},
			})
		}
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, findings), nil
	}
	deps.RunDoctorFix = func(_ context.Context, argv []string) (string, int, error) {
		fixCalledWith = append([]string{}, argv...)
		return "enabled go", 0, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	if !strings.Contains(cur.View().Content, "beads") {
		t.Fatalf("expected beads plugin op in sync diff:\n%s", cur.View().Content)
	}

	// Prompt apply ('a') then confirm ('y').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if !strings.Contains(cur.View().Content, "Apply sync plan") {
		t.Fatalf("expected sync apply confirmation prompt, got:\n%s", cur.View().Content)
	}
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cur = runModelCmd(t, cur, applyCmd)
	if !applied || len(fakeProv.InstallCalls) != 1 {
		t.Fatalf("expected provision.Apply to install beads, applied=%v calls=%d", applied, len(fakeProv.InstallCalls))
	}

	// Switch focus to Doctor ('d'), prompt fix ('x'), check WidensAccess warning, confirm ('y').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	view := cur.View().Content
	if !strings.Contains(view, "aide cap enable go") || !strings.Contains(view, "widens") {
		t.Fatalf("expected doctor fix confirmation with WidensAccess warning, got:\n%s", view)
	}
	var fixCmd tea.Cmd
	cur, fixCmd = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cur = runModelCmd(t, cur, fixCmd)
	_ = cur.View().Content
	if len(fixCalledWith) != 4 || fixCalledWith[3] != "go" {
		t.Fatalf("RunDoctorFix called with %v, want [aide cap enable go]", fixCalledWith)
	}
	if docRuns < 2 {
		t.Fatalf("expected doctor recheck after fix, docRuns=%d", docRuns)
	}
}

func TestProvisionDoctorInsideSandboxRefusesFixes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		r := doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{{
			ID:       "x",
			Severity: doctor.SeverityWarning,
			Message:  "something",
			Fix:      doctor.Fix{Argv: []string{"aide", "cap", "enable", "go"}},
		}})
		r.InsideSandbox = true
		return r, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if !strings.Contains(cur.View().Content, "inside an aide sandbox") && !strings.Contains(cur.View().Content, "inside aide sandbox") {
		t.Fatalf("expected inside-sandbox fix refusal, got:\n%s", cur.View().Content)
	}
}

func TestProvisionDefaultLoadersWithRealConfigAndProjectMarker(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	// Add a go.mod marker so defaultLoadDoctor detects "go" capability.
	projDir := filepath.Join(home, "proj")
	if err := os.MkdirAll(projDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, "go.mod"), []byte("module example.com/test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Nil Deps exercises defaultLoadProvisionPlan + defaultLoadDoctor.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         projDir,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
	})
	cur = runModelCmd(t, cur, cur.Init())
	view := cur.View().Content
	if !strings.Contains(view, "Provisioning Sync") || !strings.Contains(view, "Doctor (") {
		t.Fatalf("expected default loaders to render Sync and Doctor panes:\n%s", view)
	}
	// Toggle force secrets ('f') and switch to Doctor ('d') + prompt fix-all ('X') + decline ('n').
	cur, cmd := cur.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	cur = runModelCmd(t, cur, cmd)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	_ = cur.View().Content
}

func TestProvisionDoctorFixAllQueuesAllConfirmedFixes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	var appliedCaps []string
	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		var findings []doctor.Finding
		if !slices.Contains(appliedCaps, "go") {
			findings = append(findings, doctor.Finding{
				ID:           "cap.suggest",
				Subject:      "go",
				Profile:      "default",
				Severity:     doctor.SeverityTip,
				WidensAccess: true,
				Message:      "go toolchain detected; enable go capability",
				Fix:          doctor.Fix{Argv: []string{"aide", "cap", "enable", "go"}},
			})
		}
		if !slices.Contains(appliedCaps, "rust") {
			findings = append(findings, doctor.Finding{
				ID:           "cap.suggest",
				Subject:      "rust",
				Profile:      "default",
				Severity:     doctor.SeverityTip,
				WidensAccess: true,
				Message:      "rust toolchain detected; enable rust capability",
				Fix:          doctor.Fix{Argv: []string{"aide", "cap", "enable", "rust"}},
			})
		}
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, findings), nil
	}
	deps.RunDoctorFix = func(_ context.Context, argv []string) (string, int, error) {
		if len(argv) >= 4 {
			appliedCaps = append(appliedCaps, argv[3])
		}
		return "enabled", 0, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'd', Text: "d"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})

	// Prompt 1 must be for "go".
	if v := cur.View().Content; !strings.Contains(v, "aide cap enable go") {
		t.Fatalf("expected first fix-all prompt for go, got:\n%s", v)
	}
	var cmd1 tea.Cmd
	cur, cmd1 = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cur = runModelCmd(t, cur, cmd1)

	// Immediately after first 'y' completes, Prompt 2 must be shown for "rust".
	if v := cur.View().Content; !strings.Contains(v, "aide cap enable rust") {
		t.Fatalf("expected second fix-all prompt for rust after first y, got:\n%s", v)
	}
	var cmd2 tea.Cmd
	cur, cmd2 = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cur = runModelCmd(t, cur, cmd2)

	if !slices.Equal(appliedCaps, []string{"go", "rust"}) {
		t.Fatalf("appliedCaps = %v, want [go rust]", appliedCaps)
	}
	finalView := cur.View().Content
	if !strings.Contains(finalView, "Last fix cap.suggest (go): ran") || !strings.Contains(finalView, "Last fix cap.suggest (rust): ran") {
		t.Fatalf("expected both fix results accumulated in view, got:\n%s", finalView)
	}

	// Also verify X -> y -> Esc cancels the second prompt cleanly after running the first.
	appliedCaps = nil
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'r', Text: "r"})
	// Reload via Init/LoadDoctor msg:
	cur = runModelCmd(t, cur, cur.Init())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'X', Text: "X"})
	cur, cmd1 = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	cur = runModelCmd(t, cur, cmd1)
	if !strings.Contains(cur.View().Content, "aide cap enable rust") {
		t.Fatalf("expected second prompt before Esc, got:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if strings.Contains(cur.View().Content, "Apply fix?") || !slices.Equal(appliedCaps, []string{"go"}) {
		t.Fatalf("expected Esc on second prompt to exit confirm with only go applied (%v):\n%s", appliedCaps, cur.View().Content)
	}
}

func TestProvisionApplySyncDefaultBackendInTempDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	fakeProv := &provisiontest.FakeProvisioner{
		AgentName:    "claude",
		SupportsPlug: true,
	}
	statePath := filepath.Join(home, ".local", "state", "aide", "provision-state.json")

	var installedDone bool
	deps := testStubDeps()
	// Leave ApplyProvision nil so defaultApplyProvision runs end-to-end in temp dir.
	deps.ApplyProvision = nil
	deps.LoadProvisionPlan = func(_ context.Context, _, _, homeDir, profile string, force bool) (dashboard.ProvisionSnapshot, error) {
		pCtx := provision.Context{Name: profile, Agent: "claude", HomeDir: homeDir}
		desired := provision.Desired{
			Plugins: map[string]provision.Plugin{
				"beads": {Key: "beads", Source: "marketplace", Name: "beads@steveyegge/beads"},
			},
		}
		var installed provision.Installed
		if installedDone {
			installed.Plugins = []string{"beads"}
		}
		plan := provision.ComputePlan(pCtx, desired, installed, provision.ContextState{})
		return dashboard.ProvisionSnapshot{
			ProfileName:  profile,
			AgentName:    "claude",
			AgentDir:     filepath.Join(homeDir, ".claude"),
			ForceSecrets: force,
			StatePath:    statePath,
			ManagedState: &provision.ManagedState{Version: provision.StateVersion},
			Provisioner:  fakeProv,
			ProvContext:  pCtx,
			Desired:      desired,
			Plan:         plan,
			DiffLines:    []tui.DiffLine{{Kind: tui.DiffAdded, Section: "plugin", Label: "beads", Detail: "install"}},
		}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Cancel sync confirm with 'n'.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	if !strings.Contains(cur.View().Content, "Sync apply cancelled") || len(fakeProv.InstallCalls) != 0 {
		t.Fatalf("expected cancelled sync apply, calls=%d, view:\n%s", len(fakeProv.InstallCalls), cur.View().Content)
	}

	// Confirm sync apply with 'y' -> invokes real defaultApplyProvision and writes state.json.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'y', Text: "y"})
	installedDone = true
	cur = runModelCmd(t, cur, applyCmd)

	if len(fakeProv.InstallCalls) != 1 {
		t.Fatalf("expected 1 Install call, got %d", len(fakeProv.InstallCalls))
	}
	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected provision state written to %s: %v", statePath, err)
	}
	if !strings.Contains(cur.View().Content, "Sync applied: 1 performed") {
		t.Fatalf("expected Sync applied banner, got:\n%s", cur.View().Content)
	}
}

func TestProvisionFullWidthSelectedFindingAndSessionPrefix(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\npreferences:\n  prefix: ctrl+a\nagents:\n  claude:\n    binary: claude\n"
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	longMsg := "kubernetes kubeconfig and cluster context detected in project workspace"
	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{{
			ID:       "cap.suggest",
			Subject:  "kubernetes-ctx",
			Profile:  "default",
			Severity: doctor.SeverityTip,
			Message:  longMsg,
			Fix:      doctor.Fix{Argv: []string{"aide", "cap", "enable", "k8s"}},
		}}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        32,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	view := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(view, longMsg) {
		t.Fatalf("expected full untruncated finding message %q in view, got:\n%s", longMsg, view)
	}
	if !strings.Contains(view, "kubernetes-ctx") {
		t.Fatalf("expected finding subject 'kubernetes-ctx' in view, got:\n%s", view)
	}
	if !strings.Contains(view, "Auto-Fix Available (press x): aide cap enable k8s") {
		t.Fatalf("expected Auto-Fix Available line in view, got:\n%s", view)
	}
	if !strings.Contains(view, "Session Prefix: ctrl+a (c:caps s:sandbox g:gateway d:diag r:reload u:config)") {
		t.Fatalf("expected Session Prefix summary line in view, got:\n%s", view)
	}

	// 80-column terminal renders both Sync and Doctor panes side by side without clipping footer.
	cur, _ = cur.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	view80 := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(view80, "Provisioning Sync") || !strings.Contains(view80, "Doctor (") {
		t.Fatalf("expected 80-col view to show Sync and Doctor side-by-side:\n%s", view80)
	}
	if !strings.Contains(view80, "s:sync") {
		t.Fatalf("expected footer hints preserved at 80x24:\n%s", view80)
	}
}

func TestProvisionDoesNotDuplicateSubjectInFindingLine(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)

	deps := testStubDeps()
	deps.LoadDoctor = func(_ context.Context, cwd, _, _ string) (doctor.Report, error) {
		return doctor.NewReport("test", &doctor.Directory{CWD: cwd, Profile: "default", Agent: "claude"}, []doctor.Finding{{
			ID:       "skillshare.sync",
			Subject:  "beads",
			Profile:  "default",
			Severity: doctor.SeverityWarning,
			Message:  "beads skill drift detected",
		}}), nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaProvision,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	view := cur.View().Content
	if strings.Contains(view, "[beads]") {
		t.Fatalf("did not expect duplicate [beads] suffix when subject is already in message:\n%s", view)
	}
}
