package dashboard_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
)

func setupTwoProfileTestConfig(t *testing.T, configDir, extraCfg, extraDefault, extraWork string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	cfgYAML := "default_profile: default\nagents:\n  claude:\n    binary: /bin/sh\n  codex:\n    binary: /bin/sh\n" + extraCfg
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	defYAML := "agent: claude\n" + extraDefault
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte(defYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	workYAML := "agent: claude\n" + extraWork
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte(workYAML), 0o600); err != nil {
		t.Fatal(err)
	}
}

func pressKey(t *testing.T, cur tea.Model, km tea.KeyPressMsg) tea.Model {
	t.Helper()
	next, cmd := cur.Update(km)
	return runModelCmd(t, next, cmd)
}

func typeAndPump(t *testing.T, cur tea.Model, s string) tea.Model {
	t.Helper()
	for _, r := range s {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return cur
}

func clearTextAndType(t *testing.T, cur tea.Model, nBackspace int, s string) tea.Model {
	t.Helper()
	for range nBackspace {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyBackspace})
	}
	return typeAndPump(t, cur, s)
}

func TestSPAProfileOverviewAndGeneralAutoSwitch(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	workCWD := filepath.Join(home, "code", "work", "repo")
	if err := os.MkdirAll(workCWD, 0o755); err != nil {
		t.Fatal(err)
	}
	setupTwoProfileTestConfig(t, configDir, "", "", "capabilities:\n  - k8s\ngateways:\n  anthropic:\n    preset: anthropic\n    store: default\n    key: anthropic_token\n")

	deps := testStubDeps()
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          workCWD,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteProfileOverview,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	plain := stripDashboardANSI(cur.View().Content)
	for _, want := range []string{
		"Overview › work",
		"[▶ Test / Launch]",
		"item(s) need attention",
		"k8s",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("Overview missing %q:\n%s", want, cur.View().Content)
		}
	}

	// Test / Launch ('R') and jump to first issue ('f').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'R', Text: "R"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Ready: aide --profile work") {
		t.Fatalf("expected launch banner:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'f', Text: "f"})
	if dm := mustDashboardModel(t, cur); dm.ActiveRoute() != dashboard.RouteProfileProviders {
		t.Fatalf("expected 'f' to jump to RouteProfileProviders, got %s", dm.ActiveRoute())
	}

	// Jump to General & Auto-Switch via Esc -> k -> k -> Enter.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	if dm := mustDashboardModel(t, cur); dm.ActiveRoute() != dashboard.RouteProfileGeneral || dm.ActiveFocus() != dashboard.FocusCanvas {
		t.Fatalf("expected RouteProfileGeneral+FocusCanvas, got %s %v", dm.ActiveRoute(), dm.ActiveFocus())
	}

	// Edit Settings Folder Name: reject traversal first, then set valid "work-cfg".
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // row 1: Settings Folder Name
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = clearTextAndType(t, cur, 4, "../bad")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "..") {
		t.Fatalf("expected traversal error for ../bad:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // start editing again (submitted blurred kv)
	cur = clearTextAndType(t, cur, 4, "work-cfg")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Move to Approval Mode ('j') and cycle right; then ★ Set as Default ('j', Enter).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Default Profile") {
		t.Fatalf("expected work set as default profile:\n%s", cur.View().Content)
	}

	// Add Folder Auto-Switch Rule ('a'): reject invalid glob bracket, then add ~/code/work/**.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "~/code/[unclosed")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "invalid path glob") {
		t.Fatalf("expected invalid glob error in match modal:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "Enter:add rule")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "~/code/work/**")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "~/code/work/**") {
		t.Fatalf("expected ~/code/work/** rule added:\n%s", cur.View().Content)
	}

	// Add Git Repo Auto-Switch Rule ('g').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'g', Text: "g"})
	cur = typeAndPump(t, cur, "github.com/acme/work")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "github.com/acme/work") {
		t.Fatalf("expected git remote rule added:\n%s", cur.View().Content)
	}

	// Test Current Folder ('t').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Text: "t"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `activates profile "work"`) {
		t.Fatalf("expected Test Current Folder to resolve profile work:\n%s", cur.View().Content)
	}

	// Commit to disk via Review & Save ('w' -> Enter).
	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after tools commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.DefaultContext != "work" {
		t.Fatalf("persisted DefaultContext = %q, want work", reloaded.DefaultContext)
	}
	wCtx := reloaded.Contexts["work"]
	if wCtx.Profile != "work-cfg" {
		t.Fatalf("persisted work.Profile = %q, want work-cfg", wCtx.Profile)
	}
	if wCtx.Yolo == nil || *wCtx.Yolo {
		t.Fatalf("persisted work.Yolo = %v, want false (Ask before risky actions)", wCtx.Yolo)
	}
	if len(wCtx.Match) != 2 {
		t.Fatalf("persisted work.Match len = %d, want 2: %+v", len(wCtx.Match), wCtx.Match)
	}
	_ = cur
}

func TestSPAProfileToolsUnifiedCatalogAndCustomLifecycle(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	sandboxYAML := "capabilities:\n  corp-cli:\n    description: Internal CLI wrapper\n    readable:\n      - ~/corp-cli\n"
	setupTwoProfileTestConfig(t, configDir, "", "capabilities:\n  - corp-cli\n", "capabilities:\n  - k8s\n")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// Cycle category pills with ']': All -> Enabled -> Cloud -> Dev -> System -> Custom.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Enabled (only k8s on work)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "k8s") {
		t.Fatalf("expected k8s in Enabled pill:\n%s", cur.View().Content)
	}
	// Open progressive-disclosure details ('Enter').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "[High Access]") || !strings.Contains(plain, "Used by:") || !strings.Contains(plain, "Hide folders & env") {
		t.Fatalf("expected expanded High Access inspector with Used by & Hide toggle:\n%s", cur.View().Content)
	}

	// Cycle to Cloud (']'), filter for aws ('/'), toggle aws (' '), clear filter ('Esc').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "aws")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Enabled aws on work") {
		t.Fatalf("expected aws enabled:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Switch to Custom category (Cloud -> Enabled -> All -> Custom).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	// Attempt referential delete ('D') of corp-cli while default still uses it -> prompts confirm-and-detach dialog; cancel with Esc.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'D', Text: "D"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "used by profile default") {
		t.Fatalf("expected referential delete prompt on corp-cli:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Create '+ New Custom' tool ('c'): name "dev-tool", folder "~/dev-cache", env "DEV_TOOL_PORT", auto-enabled on work.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	cur = typeAndPump(t, cur, "dev-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "Local dev cache tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "~/dev-cache")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "}) // Read & Write
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "DEV_TOOL_PORT")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `Created custom tool "dev-tool"`) {
		t.Fatalf("expected new custom tool created:\n%s", cur.View().Content)
	}

	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after tools commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reloaded.Capabilities["dev-tool"]; !ok {
		t.Fatalf("expected dev-tool in saved sandbox.yaml capabilities")
	}
	if !containsString(reloaded.Contexts["work"].Capabilities, "dev-tool") || !containsString(reloaded.Contexts["work"].Capabilities, "aws") {
		t.Fatalf("work capabilities = %v, want dev-tool & aws", reloaded.Contexts["work"].Capabilities)
	}
	if len(reloaded.Capabilities["dev-tool"].Writable) != 1 || reloaded.Capabilities["dev-tool"].Writable[0] != "~/dev-cache" {
		t.Fatalf("dev-tool Writable = %v, want [~/dev-cache]", reloaded.Capabilities["dev-tool"].Writable)
	}
}

func TestToolsModel_LocalServicesSystemCategoryAndAllowInspector(t *testing.T) {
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
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	// Cycle All -> Custom -> System, then filter to local-services and expand details.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "local-services")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	view := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(view, "[High Access]") {
		t.Errorf("expected [High Access] badge for local-services in System category:\n%s", view)
	}
	if !strings.Contains(view, "Sandbox allow:") || !strings.Contains(view, "ipc-sysv-shm") {
		t.Errorf("expected Sandbox allow: rules in inspector:\n%s", view)
	}
}

func TestSPAProfileProvidersAndMaskedKeyLifecycle(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	configDir := filepath.Join(xdgConfig, "aide")
	writeTestConfig(t, configDir)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(home, "age-keys.txt")
	if err := os.WriteFile(keyPath, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	deps := testStubDeps()
	deps.DiscoverAgeKey = func() (*secrets.AgeIdentity, error) {
		return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath}, nil
	}
	deps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{{PublicKey: id.Recipient().String(), Source: keyPath}}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteProfileProviders,
		Deps:         deps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	presets := gatewaypreset.All()
	bedrockIdx := indexOfPreset(presets, "bedrock")
	anthropicIdx := indexOfPreset(presets, "anthropic")
	if bedrockIdx < 0 || anthropicIdx < 0 {
		t.Fatalf("expected bedrock and anthropic presets in gatewaypreset.All()")
	}

	// Add bedrock -> verify inline missing tool warning for aws and quick-enable via 'e'.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range bedrockIdx {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `needs the "aws" tool enabled`) {
		t.Fatalf("expected missing aws tool warning for bedrock:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `Enabled "aws" tool`) {
		t.Fatalf("expected 'e' quick-enable toast for aws:\n%s", cur.View().Content)
	}

	// Add anthropic -> open masked API key modal ('Enter'), verify pinned store:key & never plaintext.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range anthropicIdx {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "key missing") {
		t.Fatalf("expected anthropic key missing badge:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	tokView := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(tokView, "default › default:ANTHROPIC_API_KEY") {
		t.Fatalf("expected pinned profile › store:key in token modal:\n%s", cur.View().Content)
	}
	const secretVal = "sk-ant-super-secret-xyz"
	cur = typeAndPump(t, cur, secretVal)
	if strings.Contains(cur.View().Content, secretVal) {
		t.Fatalf("plaintext secret leaked in masked token modal View!")
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if strings.Contains(cur.View().Content, secretVal) {
		t.Fatalf("plaintext secret leaked in provider view after staging!")
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "key staged") {
		t.Fatalf("expected 'key staged' status badge:\n%s", cur.View().Content)
	}

	// Test 'E' Edit sheet -> Esc returns cleanly.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'E', Text: "E"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Endpoint URL") {
		t.Fatalf("expected provider edit sheet on 'E':\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Commit via 'w' -> ensure review modal hides secret -> verify encrypted vault on disk!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'w', Text: "w"})
	if strings.Contains(cur.View().Content, secretVal) {
		t.Fatalf("plaintext secret leaked in Review & Save modal!")
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	encPath := filepath.Join(configDir, "secrets", "default.enc.yaml")
	dec, err := secrets.DecryptSecretsFile(encPath, &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath})
	if err != nil {
		t.Fatal(err)
	}
	if dec["ANTHROPIC_API_KEY"] != secretVal {
		t.Fatalf("decrypted ANTHROPIC_API_KEY = %q, want %s", dec["ANTHROPIC_API_KEY"], secretVal)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(reloaded.Contexts["default"].Capabilities, "aws") {
		t.Fatalf("expected aws persisted on default capabilities: %v", reloaded.Contexts["default"].Capabilities)
	}
	_ = cur
}

func TestSPAProfileAccessForkPostureFoldersEnvAndProtections(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	const hostSecretEnvVal = "HOST_ENV_VALUE_DO_NOT_LEAK_XYZ"
	t.Setenv("AIDE_TEST_VISIBLE_KEY", hostSecretEnvVal)

	configDir := filepath.Join(home, ".config", "aide")
	sharedDir := filepath.Join(home, "workspace", "shared")
	if err := os.MkdirAll(sharedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	setupTwoProfileTestConfig(t, configDir, "", "", "sandbox: strict\n")
	sandboxYAML := "never_allow:\n  - ~/.corp-vault\nnever_allow_env:\n  - CORP_SECRET\nsandboxes:\n  strict:\n    readable_extra:\n      - ~/preset-dir\n"
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteProfileAccess,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// 1. Focus Mode Selector ('m'): h/l cycles Selector without dropping back to sidebar!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'm', Text: "m"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})
	if dm := mustDashboardModel(t, cur); dm.ActiveFocus() != dashboard.FocusCanvas {
		t.Fatalf("Selector should consume 'l' while staying on FocusCanvas")
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'h', Text: "h"}) // back to Standard
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})    // unfocus Selector

	// 2. [Folders]: Add Read & Write folder (F2 toggles RW), verify control-plane refusal, then fork Standard -> Custom.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyF2})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "[Read & Write]") {
		t.Fatalf("expected F2 to toggle Read & Write:\n%s", cur.View().Content)
	}
	cur = typeAndPump(t, cur, "~/.config/aide")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "blocked") {
		t.Fatalf("expected control-plane ~/.config/aide allow blocked:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "Allow Folder ›")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyF2})
	cur = typeAndPump(t, cur, "~/workspace/shared")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Switched default to Custom isolation (forked from Standard)") || !strings.Contains(plain, "READ & WRITE") {
		t.Fatalf("expected Standard -> Custom fork with READ & WRITE ~/workspace/shared:\n%s", cur.View().Content)
	}

	// Block Folder ('x'): aide-control already always blocked, custom ~/private-notes succeeds.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "~/.config/aide/secrets")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "already always blocked") {
		t.Fatalf("expected always blocked guard message:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "Block Folder ›")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "~/private-notes")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "~/private-notes") {
		t.Fatalf("expected ~/private-notes blocked rule added:\n%s", cur.View().Content)
	}

	// Verify locked ~/.corp-vault refuses removal with All Profiles > Always Blocked hint.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "All Profiles > Always Blocked") {
		t.Fatalf("expected locked rule removal hint:\n%s", cur.View().Content)
	}

	// 3. [Environment]: key-only host env autocomplete never exposes values, allows non-secret & secret key, blocks Always Blocked & pinned.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "AIDE_TEST_")
	if strings.Contains(cur.View().Content, hostSecretEnvVal) {
		t.Fatalf("host env value leaked in HostEnvKeySource suggestions!")
	}
	cur = typeAndPump(t, cur, "VISIBLE_KEY")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if strings.Contains(cur.View().Content, hostSecretEnvVal) {
		t.Fatalf("host env value leaked after adding key!")
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "MY_SECRET_TOKEN")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "ALLOWED · secret key") {
		t.Fatalf("expected secret key badge on MY_SECRET_TOKEN:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "ANTHROPIC_API_KEY")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "protected aide/provider credential key") {
		t.Fatalf("expected pinned key block:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "Allow Environment Variable ›")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "EXTRA_BLOCKED_VAR")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// 4. [Protections]: plain-English labels & SSH keys & agent toggle.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	plain = stripDashboardANSI(cur.View().Content)
	for _, want := range []string{"Project .env files", "SSH keys & agent", "protected (blocked)"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("Protections view missing %q:\n%s", want, cur.View().Content)
		}
	}
	for range 12 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "SSH keys & agent") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "unprotected (SSH allowed)") {
		t.Fatalf("expected SSH keys & agent toggled to unprotected (SSH allowed):\n%s", cur.View().Content)
	}

	// 5. Switch to "work" (preset:strict) via Profile Switcher ('p') and test CleanEnv posture fork + clean nil toggle-off!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'C', Text: "C"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Switched work to Custom isolation (forked from preset:strict)") || !strings.Contains(plain, "Blocked by default (strict)") {
		t.Fatalf("expected preset:strict fork with strict env posture:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'C', Text: "C"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Normal vars passed (secrets hidden)") {
		t.Fatalf("expected CleanEnv cleared back to Normal vars passed:\n%s", cur.View().Content)
	}

	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after tools commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defPol := reloaded.Contexts["default"].Sandbox.Inline
	if defPol == nil || !containsString(defPol.WritableExtra, "~/workspace/shared") || !containsString(defPol.DeniedExtra, "~/private-notes") {
		t.Fatalf("default inline sandbox folders not persisted: %+v", defPol)
	}
	if !containsString(defPol.EnvAllow, "AIDE_TEST_VISIBLE_KEY") || !containsString(defPol.EnvDeny, "EXTRA_BLOCKED_VAR") {
		t.Fatalf("default inline env rules not persisted: %+v", defPol)
	}
	workPol := reloaded.Contexts["work"].Sandbox.Inline
	if workPol == nil || !containsString(workPol.ReadableExtra, "~/preset-dir") || workPol.CleanEnv != nil {
		t.Fatalf("work forked sandbox = %+v, want ReadableExtra [~/preset-dir] and CleanEnv == nil", workPol)
	}
	_ = cur
}

func TestSPAProfileToolsCustomValidationNeverAllowAndDoubleStar(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "")
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte("never_allow:\n  - ~/.corp-vault/**\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "default",
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	// Open '+ New Custom' tool ('c'), enter name "bad-tool", folder "~/.corp-vault/keys" -> blocked by never_allow!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	cur = typeAndPump(t, cur, "bad-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "Blocked tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "~/.corp-vault/keys")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "never_allow") {
		t.Fatalf("expected never_allow error in new tool modal:\n%s", cur.View().Content)
	}

	// Replace folder with mid-path '**' glob ("~/cache/**/tmp") -> rejected!
	cur = clearTextAndType(t, cur, len("~/.corp-vault/keys"), "~/cache/**/tmp")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "mid-path ** glob") {
		t.Fatalf("expected mid-path ** glob error in new tool modal:\n%s", cur.View().Content)
	}

	// Replace folder with valid trailing '/**' ("~/cache/**") -> succeeds and commits cleanly!
	cur = clearTextAndType(t, cur, len("~/cache/**/tmp"), "~/cache/**")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), `Created custom tool "bad-tool"`) {
		t.Fatalf("expected custom tool created with valid trailing /**:\n%s", cur.View().Content)
	}
	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after custom tool commit:\n%s", cur.View().Content)
	}
}

func TestSPAProvidersAddHyphenatedKeysAndIncompatibleHarnessGuard(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "gateways:\n  my-custom:\n    url: https://gw.example.com\n    api: anthropic-messages\n")

	presets := gatewaypreset.All()
	openrouterAntIdx := indexOfPreset(presets, "openrouter-anthropic")
	opencodeGoIdx := indexOfPreset(presets, "opencode-go")
	if openrouterAntIdx < 0 || opencodeGoIdx < 0 {
		t.Fatalf("expected openrouter-anthropic and opencode-go in gatewaypreset.All()")
	}

	// 1. On default (agent: claude), add opencode-go FIRST (incompatible with claude!).
	//    Verify key is OPENCODE_GO_API_KEY (normalized '_') and gateway_choice["claude"] stays unset!
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "default",
		InitialRoute: dashboard.RouteProfileProviders,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'l', Text: "l"})

	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range opencodeGoIdx {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "OPENCODE_GO_API_KEY") {
		t.Fatalf("expected normalized OPENCODE_GO_API_KEY:\n%s", cur.View().Content)
	}
	if strings.Contains(plain, "OPENCODE-GO_API_KEY") {
		t.Fatalf("invalid hyphenated key OPENCODE-GO_API_KEY generated:\n%s", cur.View().Content)
	}
	if strings.Contains(plain, "active ·") {
		t.Fatalf("incompatible opencode-go should NOT be auto-activated on claude:\n%s", cur.View().Content)
	}

	// Pressing Space to activate opencode-go on claude must display inline error and leave it inactive.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "does not support agent") {
		t.Fatalf("expected incompatible agent error banner on toggleActive:\n%s", cur.View().Content)
	}
	if strings.Contains(plain, "active ·") {
		t.Fatalf("opencode-go became active despite incompatible agent:\n%s", cur.View().Content)
	}

	// 2. Add openrouter-anthropic (compatible with claude) -> key OPENROUTER_ANTHROPIC_API_KEY and auto-activated!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range openrouterAntIdx {
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyDown})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "OPENROUTER_ANTHROPIC_API_KEY") || !strings.Contains(plain, "active ·") {
		t.Fatalf("expected OPENROUTER_ANTHROPIC_API_KEY and active badge:\n%s", cur.View().Content)
	}

	// 3. Switch to "work" and press 'K' on "my-custom" (empty Key) -> openTokenModal normalizes to my_custom_token.
	//    Remove "my-custom" after verifying so Review & Save commits cleanly on default.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'K', Text: "K"})
	if tokPlain := stripDashboardANSI(cur.View().Content); !strings.Contains(tokPlain, "work › default:my_custom_token") {
		t.Fatalf("expected normalized token key work › default:my_custom_token:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})

	// Commit and verify persisted config passes Load and has normalized keys & valid gateway_choice.
	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after provider commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	defCtx := reloaded.Contexts["default"]
	if defCtx.Gateways["opencode-go"].Key != "OPENCODE_GO_API_KEY" {
		t.Fatalf("opencode-go.Key = %q, want OPENCODE_GO_API_KEY", defCtx.Gateways["opencode-go"].Key)
	}
	if defCtx.Gateways["openrouter-anthropic"].Key != "OPENROUTER_ANTHROPIC_API_KEY" {
		t.Fatalf("openrouter-anthropic.Key = %q, want OPENROUTER_ANTHROPIC_API_KEY", defCtx.Gateways["openrouter-anthropic"].Key)
	}
	if defCtx.GatewayChoice["claude"] != "openrouter-anthropic" {
		t.Fatalf("GatewayChoice[claude] = %q, want openrouter-anthropic", defCtx.GatewayChoice["claude"])
	}
}

func closeModalViaEsc(t *testing.T, cur tea.Model, titleSubstr string) tea.Model {
	t.Helper()
	for range 3 {
		if !strings.Contains(stripDashboardANSI(cur.View().Content), titleSubstr) {
			return cur
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	}
	return cur
}

func viewHasCursorOnLine(plainView, target string) bool {
	for _, line := range strings.Split(plainView, "\n") {
		for _, pfx := range []string{"> ", "> [ ] ", "> [x] ", "▸ ", "▸ [ ] ", "▸ [x] "} {
			if strings.Contains(line, pfx+target) {
				return true
			}
		}
	}
	return false
}

func indexOfPreset(presets []gatewaypreset.Preset, name string) int {
	for i, p := range presets {
		if p.Name == name {
			return i
		}
	}
	return -1
}

func containsString(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
