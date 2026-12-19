package dashboard_test

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"filippo.io/age"
	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	zone "github.com/lrstanley/bubblezone/v2"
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
		"1 item needs attention",
		"0 folder rules · 0 env rules",
		"k8s",
	} {
		if !strings.Contains(plain, want) {
			t.Fatalf("Overview missing %q:\n%s", want, cur.View().Content)
		}
	}
	for _, unwanted := range []string{"[? Ask Agent]  [▶ Test / Launch]", "Quick Actions", "?:ask agent  Enter:open"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("Overview must not contain redundant %q:\n%s", unwanted, plain)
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

	// Add Folder Auto-Switch Rule ('a'): ~/.config/aide is NOT blocked by sandbox aide-control,
	// reject invalid glob bracket, then add ~/code/work/**.
	if err := os.MkdirAll(filepath.Join(configDir, "secrets"), 0o755); err != nil {
		t.Fatal(err)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "~/.config/aide")
	if strings.Contains(stripDashboardANSI(cur.View().Content), "aide-control") {
		t.Fatalf("openMatchModal should not apply sandbox aide-control blocking to match.path suggestions:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "Enter:add rule")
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

	// Create '+ New Custom' tool ('c'): name "dev-tool", desc "Local dev cache tool", folder "~/dev-cache" (RW), env "DEV_TOOL_PORT", auto-enabled on work.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Tools & Integrations › New Custom Tool") {
		t.Fatalf("expected full-canvas New Custom Tool editor:\n%s", cur.View().Content)
	}
	cur = typeAndPump(t, cur, "dev-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "Local dev cache tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}) // Read & Write
	cur = typeAndPump(t, cur, "~/dev-cache")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "READ & WRITE") {
		t.Fatalf("expected ~/dev-cache READ & WRITE row in editor:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})     // close rapid-add composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"}) // Env Vars tab
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "DEV_TOOL_PORT")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // back to Catalog Mode
	if !viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "dev-tool") {
		t.Fatalf("expected dev-tool selected on Catalog Mode return:\n%s", cur.View().Content)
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
	if len(reloaded.Capabilities["dev-tool"].EnvAllow) != 1 || reloaded.Capabilities["dev-tool"].EnvAllow[0] != "DEV_TOOL_PORT" {
		t.Fatalf("dev-tool EnvAllow = %v, want [DEV_TOOL_PORT]", reloaded.Capabilities["dev-tool"].EnvAllow)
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

	presets := config.AllGatewayPresets()
	bedrockIdx := indexOfPreset(presets, "bedrock")
	anthropicIdx := indexOfPreset(presets, "anthropic")
	if bedrockIdx < 0 || anthropicIdx < 0 {
		t.Fatalf("expected bedrock and anthropic presets in config.AllGatewayPresets()")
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
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", keyPath)
	dec, err := secrets.LoadSecretsMapWithUI(encPath, nil)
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

	// 2. [Folders]: Inline rapid-add composer + existence badges + A (+Allow RW) + d/u undo.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyF2})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "+ Add Folder") || !strings.Contains(plain, "[Read & Write]") || strings.Contains(plain, "Allow Folder ›") {
		t.Fatalf("expected inline + Add Folder composer with [Read & Write]:\n%s", plain)
	}
	cur = typeAndPump(t, cur, "~/.config/aide")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "! ") || !strings.Contains(stripDashboardANSI(cur.View().Content), "blocked") {
		t.Fatalf("expected control-plane ~/.config/aide allow blocked:\n%s", cur.View().Content)
	}
	// Two-step Esc after typing: 1st Esc dismisses suggestions while keeping composer open, 2nd Esc closes composer.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "▎ + Add Folder") {
		t.Fatalf("expected 1st Esc to dismiss suggestions while keeping composer open:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	if strings.Contains(stripDashboardANSI(cur.View().Content), "▎ + Add Folder") {
		t.Fatalf("expected 2nd Esc to close inline composer:\n%s", cur.View().Content)
	}

	// Open with 'a', toggle RW (F2), add existing ~/workspace/shared -> forks Standard -> Custom, shows [READ & WRITE · ✓ exists], stays open for rapid-add!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyF2})
	cur = typeAndPump(t, cur, "~/workspace/shared")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Switched default to Custom isolation (forked from Standard)") || !strings.Contains(plain, "READ & WRITE · ✓ exists") {
		t.Fatalf("expected Standard -> Custom fork with [READ & WRITE · ✓ exists] ~/workspace/shared:\n%s", plain)
	}
	if !strings.Contains(plain, "+ Add Folder") || !strings.Contains(plain, "▎ Folder Rules") {
		t.Fatalf("expected inline composer to stay open with Folder Rules list visible below:\n%s", plain)
	}

	// Rapid-add second folder without reopening 'a': toggle Ctrl+T twice (RW -> Blocked -> Read-Only), add ~/missing-rapid-dir -> [READ-ONLY · ! not found], blank Enter closes!
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	cur = typeAndPump(t, cur, "~/missing-rapid-dir")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "~/workspace/shared") || !strings.Contains(plain, "READ-ONLY · ! not found") {
		t.Fatalf("expected both rapid-added rules visible with [READ-ONLY · ! not found]:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter}) // blank Enter closes composer
	if strings.Contains(stripDashboardANSI(cur.View().Content), "▎ + Add Folder") {
		t.Fatalf("expected blank Enter to close inline composer:\n%s", cur.View().Content)
	}

	// Verify 'd' removes selected ~/missing-rapid-dir and 'u' immediately restores it, then navigate to ~/missing-rapid-dir and remove it cleanly.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if strings.Contains(stripDashboardANSI(cur.View().Content), "~/missing-rapid-dir ") || !strings.Contains(stripDashboardANSI(cur.View().Content), "Folders (1)") {
		t.Fatalf("expected ~/missing-rapid-dir removed after 'd':\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'u', Text: "u"})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "~/missing-rapid-dir") || !strings.Contains(plain, "READ-ONLY · ! not found") || !strings.Contains(plain, "Undid:") {
		t.Fatalf("expected 'u' undo to restore ~/missing-rapid-dir:\n%s", plain)
	}
	for range 5 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/missing-rapid-dir") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})

	// Verify 'A' shortcut opens composer pre-set to [Read & Write], Esc closes.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'A', Text: "A"})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "+ Add Folder") || !strings.Contains(plain, "[Read & Write]") {
		t.Fatalf("expected 'A' shortcut to open composer in [Read & Write] mode:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// Block Folder ('x'): aide-control already always blocked, custom ~/private-notes succeeds with [! not found].
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "~/.config/aide/secrets")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "already always blocked") {
		t.Fatalf("expected always blocked guard message:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "▎ + Add Folder")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "~/private-notes")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "~/private-notes") || !strings.Contains(plain, "BLOCKED · ! not found") {
		t.Fatalf("expected ~/private-notes blocked rule with [! not found]:\n%s", plain)
	}
	cur = closeModalViaEsc(t, cur, "▎ + Add Folder")

	// Navigate to locked ~/.corp-vault and verify removal refusal with All Profiles > Always Blocked hint.
	for range 5 {
		if viewHasCursorOnLine(stripDashboardANSI(cur.View().Content), "~/.corp-vault") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'k', Text: "k"})
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "All Profiles > Always Blocked") {
		t.Fatalf("expected locked rule removal hint:\n%s", cur.View().Content)
	}

	// 3. [Environment]: key-only host env autocomplete never exposes values, rapid-adds non-secret (✓ set) & secret key, blocks pinned, and closes via Esc.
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
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "ALLOWED · secret key · ✓ set") || !strings.Contains(plain, "▎ + Add Variable") {
		t.Fatalf("expected [ALLOWED · secret key · ✓ set] badge and rapid-add composer still open:\n%s", plain)
	}
	cur = typeAndPump(t, cur, "MY_SECRET_TOKEN")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "ALLOWED · secret key") {
		t.Fatalf("expected secret key badge on MY_SECRET_TOKEN:\n%s", cur.View().Content)
	}
	cur = typeAndPump(t, cur, "ANTHROPIC_BASE_URL")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "protected aide/provider credential key") {
		t.Fatalf("expected pinned key block:\n%s", cur.View().Content)
	}
	cur = closeModalViaEsc(t, cur, "▎ + Add Variable")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'x', Text: "x"})
	cur = typeAndPump(t, cur, "EXTRA_BLOCKED_VAR")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = closeModalViaEsc(t, cur, "▎ + Add Variable")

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

	// Open '+ New Custom' tool ('c'), enter name "bad-tool", submit to open inline '+ Add Folder' composer.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	cur = typeAndPump(t, cur, "bad-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "Blocked tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Folder "~/.corp-vault/keys" -> blocked by never_allow!
	cur = typeAndPump(t, cur, "~/.corp-vault/keys")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "never_allow") {
		t.Fatalf("expected never_allow error in inline folder composer:\n%s", cur.View().Content)
	}

	// Control-plane secret vault path "~/.config/aide/secrets" -> blocked by aide-control in Read-Only!
	cur = clearTextAndType(t, cur, len("~/.corp-vault/keys"), "~/.config/aide/secrets")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "aide-control") {
		t.Fatalf("expected aide-control error in inline folder composer:\n%s", cur.View().Content)
	}

	// Replace folder with mid-path '**' glob ("~/cache/**/tmp") -> rejected!
	cur = clearTextAndType(t, cur, len("~/.config/aide/secrets"), "~/cache/**/tmp")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "mid-path '**'") {
		t.Fatalf("expected mid-path '**' error in inline folder composer:\n%s", cur.View().Content)
	}

	// Replace folder with valid trailing '/**' ("~/cache/**") -> succeeds and commits cleanly!
	cur = clearTextAndType(t, cur, len("~/cache/**/tmp"), "~/cache/**")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "~/cache/**") {
		t.Fatalf("expected ~/cache/** added to tool folders:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // return to Catalog Mode
	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after custom tool commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Capabilities["bad-tool"].Readable) != 1 || reloaded.Capabilities["bad-tool"].Readable[0] != "~/cache/**" {
		t.Fatalf("bad-tool Readable = %v, want [~/cache/**]", reloaded.Capabilities["bad-tool"].Readable)
	}
}

func TestSPAProvidersAddHyphenatedKeysAndIncompatibleHarnessGuard(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "gateways:\n  my-custom:\n    url: https://gw.example.com\n    api: anthropic-messages\n")

	presets := config.AllGatewayPresets()
	openrouterAntIdx := indexOfPreset(presets, "openrouter-anthropic")
	opencodeGoIdx := indexOfPreset(presets, "opencode-go")
	if openrouterAntIdx < 0 || opencodeGoIdx < 0 {
		t.Fatalf("expected openrouter-anthropic and opencode-go in config.AllGatewayPresets()")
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

func indexOfPreset(presets []config.GatewayPreset, name string) int {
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

func TestToolEditor_FullCanvasLifecycleBuiltInGuardAnd3Widths(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "", "capabilities:\n  - k8s\n")
	for _, dir := range []string{
		filepath.Join(home, "existing-alpha"),
		filepath.Join(home, "existing-beta"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		ProfileHint:  "work",
		InitialRoute: dashboard.RouteProfileTools,
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// 1. 'c' opens New Custom Tool; immediate 'Esc' cancels cleanly with !Dirty and zero empty capability keys.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	if plain := stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "Tools & Integrations › New Custom Tool") {
		t.Fatalf("expected full-canvas New Custom Tool header:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	if plain := stripDashboardANSI(cur.View().Content); strings.Contains(plain, "Tools & Integrations › New Custom Tool") || !strings.Contains(plain, "Tools & Integrations › work") {
		t.Fatalf("expected Esc to cancel New Custom Tool back to Catalog Mode:\n%s", plain)
	}
	if plain := stripDashboardANSI(cur.View().Content); strings.Contains(plain, "unsaved") || !strings.Contains(plain, "Saved") {
		t.Fatalf("expected clean stage in top bar after cancelling uncommitted New Custom Tool:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'w', Text: "w"})
	if plain := stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "no pending changes") {
		t.Fatalf("expected clean stage (no pending changes) after cancelling uncommitted New Custom Tool:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// 2. Built-in collision guard: entering "aws" shows inline error without clobbering aws.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	cur = typeAndPump(t, cur, "aws")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if plain := stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "cannot overwrite built-in tool") {
		t.Fatalf("expected built-in collision error for aws:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})

	// 3. Create "dev-tool", auto-open '+ Add Folder' composer, rapid-add RW missing path, Space cycle, Env Vars add/delete/undo, Esc back with dev-tool selected.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'c', Text: "c"})
	cur = typeAndPump(t, cur, "dev-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyTab})
	cur = typeAndPump(t, cur, "Local dev cache tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if plain := stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "+ Add Folder") {
		t.Fatalf("expected auto-opened + Add Folder composer after creating dev-tool:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}) // Read & Write
	cur = typeAndPump(t, cur, "~/dev-cache")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "READ & WRITE · ! not found") {
		t.Fatalf("expected [READ & WRITE · ! not found] badge:\n%s", plain)
	}
	if !strings.Contains(plain, "+ Add Folder") {
		t.Fatalf("expected composer to remain open for rapid-add:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close composer

	// Space cycles folder row permission: READ & WRITE -> BLOCKED -> READ-ONLY -> READ & WRITE.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "BLOCKED · ! not found") {
		t.Fatalf("expected Space to cycle READ & WRITE -> BLOCKED:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "READ-ONLY · ! not found") {
		t.Fatalf("expected Space to cycle BLOCKED -> READ-ONLY:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "READ & WRITE · ! not found") {
		t.Fatalf("expected Space to cycle READ-ONLY -> READ & WRITE:\n%s", cur.View().Content)
	}

	// ']' switches to Env Vars, 'a' + "DEV_TOOL_PORT" + Enter adds env var; Esc closes composer; 'd' deletes and 'u' restores.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = typeAndPump(t, cur, "DEV_TOOL_PORT")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "DEV_TOOL_PORT") {
		t.Fatalf("expected DEV_TOOL_PORT in Env Vars:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // close env composer
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Env Vars (0)") {
		t.Fatalf("expected Env Vars (0) after 'd' delete:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'u', Text: "u"})
	if plain = stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "Env Vars (1)") || !strings.Contains(plain, "DEV_TOOL_PORT") {
		t.Fatalf("expected 'u' undo to restore DEV_TOOL_PORT:\n%s", plain)
	}

	// Esc returns to Screen 1 with dev-tool selected.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})
	if plain = stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plain, "dev-tool") {
		t.Fatalf("expected Screen 1 cursor preserved on dev-tool:\n%s", plain)
	}

	// 4. Built-in guard on 'ssh': open 'e', built-in ~/.ssh refuses 'd' and 'Space', ']]' -> Advanced -> SSH Ports "22, 2222", 'R' resets & prunes.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "SSH keys")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Customize Built-In: ssh") || !strings.Contains(plain, "built-in") {
		t.Fatalf("expected Customize Built-In: ssh with built-in row:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'd', Text: "d"})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "press x to block a sub-path") {
		t.Fatalf("expected built-in d refusal hint:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ' ', Text: " "})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "press x to block a sub-path") {
		t.Fatalf("expected built-in Space refusal hint:\n%s", cur.View().Content)
	}

	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // SSH Ports row
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "22, 2222")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "22, 2222") {
		t.Fatalf("expected SSH Ports 22, 2222 on Advanced tab:\n%s", cur.View().Content)
	}

	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'R', Text: "R"})
	if plain = stripDashboardANSI(cur.View().Content); strings.Contains(plain, "22, 2222") {
		t.Fatalf("expected R to reset SSH overrides:\n%s", plain)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // return to Screen 1
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // clear filter

	// Also verify Command Palette 'New Custom Tool Integration' enters full-canvas editor and Advanced Extends/Combines/Delete work.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "New Custom Tool Integration")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Tools & Integrations › New Custom Tool") {
		t.Fatalf("expected Command Palette New Custom Tool Integration to open full-canvas editor:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc}) // cancel back to Catalog Mode

	// Re-open dev-tool via 'e', verify Extends + Combines mutual exclusion, then delete via 'D' -> confirm 'y'.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "dev-tool")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // Extends cycle row
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyRight})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"}) // Combines text row
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = typeAndPump(t, cur, "docker")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "mutually exclusive") {
		t.Fatalf("expected Extends + Combines mutual exclusion error:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'D', Text: "D"}) // in-use delete prompt
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Delete Custom Tool In Use?") {
		t.Fatalf("expected Delete Custom Tool In Use modal from Screen 2:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'n', Text: "n"}) // keep dev-tool
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})     // back to Screen 1
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEsc})     // clear filter

	cur = commitViaReviewModal(t, cur)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Saved") {
		t.Fatalf("expected Saved status after commit:\n%s", cur.View().Content)
	}
	reloaded, err := config.LoadQuiet(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, hasEmpty := reloaded.Capabilities[""]; hasEmpty {
		t.Fatalf("unexpected empty capability key in saved config: %+v", reloaded.Capabilities)
	}
	if _, hasSSH := reloaded.Capabilities["ssh"]; hasSSH {
		t.Fatalf("expected Capabilities[\"ssh\"] pruned after R reset, got %+v", reloaded.Capabilities["ssh"])
	}

	// 5. Visual invariants on Screen 2 across 80x24, 120x34, and 180x45 (Color and NO_COLOR=1), composer closed & open with path suggestions.
	widths := [][2]int{{80, 24}, {120, 34}, {180, 45}}
	for _, noColor := range []bool{false, true} {
		modeLbl := "color"
		if noColor {
			modeLbl = "nocolor"
		}
		for _, sz := range widths {
			nc := noColor
			var ed tea.Model = dashboard.NewModel(dashboard.Config{
				ConfigDir:    configDir,
				CWD:          home,
				HomeDir:      home,
				Cols:         sz[0],
				Rows:         sz[1],
				ProfileHint:  "work",
				InitialRoute: dashboard.RouteProfileTools,
				NoColor:      &nc,
				Output:       io.Discard,
				Deps:         testStubDeps(),
			})
			ed = runModelCmd(t, ed, ed.Init())
			ed = pressKey(t, ed, tea.KeyPressMsg{Code: 'e', Text: "e"}) // Edit/Customize first tool (aws)
			lblBase := modeLbl + " tool-editor-closed " + strconv.Itoa(sz[0]) + "x" + strconv.Itoa(sz[1])
			assertVisualInvariantsForView(t, lblBase, mustDashboardModel(t, ed), sz[0], sz[1], noColor)

			ed = pressKey(t, ed, tea.KeyPressMsg{Code: 'a', Text: "a"})
			ed = typeAndPump(t, ed, "~/")
			lblOpen := modeLbl + " tool-editor-composer " + strconv.Itoa(sz[0]) + "x" + strconv.Itoa(sz[1])
			assertVisualInvariantsForView(t, lblOpen, mustDashboardModel(t, ed), sz[0], sz[1], noColor)
		}
	}
}

func TestToolEditor_MouseRowSelectAndAdvancedDeleteRowAction(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	sandboxYAML := strings.Join([]string{
		"capabilities:",
		"  mouse-tool:",
		"    description: Mouse test tool",
		"    readable:",
		"      - ~/first-dir",
		"      - ~/second-dir",
		"    env_allow:",
		"      - FIRST_VAR",
		"      - SECOND_VAR",
		"",
	}, "\n")
	setupTwoProfileTestConfig(t, configDir, "", "", "")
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
		Output:       io.Discard,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Open mouse-tool from Custom category ('[', 'e').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '[', Text: "["})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "te-fld-item-1")
	zFld := zone.Get("te-fld-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zFld.StartX, Y: zFld.StartY, Button: tea.MouseLeft})
	if plain := stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plain, "~/second-dir") {
		t.Fatalf("expected mouse click on te-fld-item-1 to select ~/second-dir:\n%s", plain)
	}

	// Switch to Env Vars (']') and mouse-click second env row.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "te-env-item-1")
	zEnv := zone.Get("te-env-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zEnv.StartX, Y: zEnv.StartY, Button: tea.MouseLeft})
	if plain := stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plain, "SECOND_VAR") {
		t.Fatalf("expected mouse click on te-env-item-1 to select SECOND_VAR:\n%s", plain)
	}

	// Switch to Advanced (']'), navigate to [Delete Custom Tool (D)] RowAction, and press Enter on unused mouse-tool.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	for range 5 {
		if strings.Contains(stripDashboardANSI(cur.View().Content), "▸ [Delete Custom Tool (D)]") {
			break
		}
		cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'j', Text: "j"})
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "▸ [Delete Custom Tool (D)]") {
		t.Fatalf("expected cursor on [Delete Custom Tool (D)] RowAction:\n%s", cur.View().Content)
	}
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})

	// Screen 1 must sync immediately: show deletion banner and remove mouse-tool from catalog list.
	plain := stripDashboardANSI(cur.View().Content)
	if strings.Contains(plain, "Edit Tool: mouse-tool") {
		t.Fatalf("expected return to Screen 1 Catalog Mode after RowAction delete:\n%s", plain)
	}
	if !strings.Contains(plain, `Deleted custom tool "mouse-tool"`) {
		t.Fatalf("expected deletion banner on Screen 1:\n%s", plain)
	}
	if strings.Contains(plain, "mouse-tool  ") || strings.Contains(plain, "[ ] mouse-tool") {
		t.Fatalf("expected mouse-tool removed immediately from Screen 1 catalog list:\n%s", plain)
	}
}

func TestSPAMouseListRowClicksAcrossToolsGeneralAndProviders(t *testing.T) {
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(
		t,
		configDir,
		"",
		strings.Join([]string{
			"match:",
			"  - path: ~/proj-alpha",
			"  - path: ~/proj-beta",
			"gateways:",
			"  alpha-gw:",
			"    url: http://127.0.0.1:11434/v1",
			"    api: openai-chat",
			"    no_auth: true",
			"  beta-gw:",
			"    url: http://127.0.0.1:11435/v1",
			"    api: openai-chat",
			"    no_auth: true",
			"",
		}, "\n"),
		"",
	)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         36,
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// 1. Tools & Integrations: click row 1 ('tools-item-1') selects second tool, second click toggles it.
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "tools-item-1")
	zTool := zone.Get("tools-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zTool.StartX, Y: zTool.StartY, Button: tea.MouseLeft})
	plainTools := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plainTools, "▸ [ ] ") {
		t.Fatalf("expected click on tools-item-1 to move cursor to unchecked tool row:\n%s", plainTools)
	}
	cur, _ = cur.Update(tea.MouseClickMsg{X: zTool.StartX, Y: zTool.StartY, Button: tea.MouseLeft})
	plainToolsAfter := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plainToolsAfter, "▸ [x] ") {
		t.Fatalf("expected second click on tools-item-1 to toggle selected tool:\n%s", plainToolsAfter)
	}

	// 2. General & Auto-Switch: click rule row 1 ('gen-item-1') focuses rules and selects ~/proj-beta.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "general")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "gen-item-1")
	zGen := zone.Get("gen-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zGen.StartX, Y: zGen.StartY, Button: tea.MouseLeft})
	if plain := stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plain, "~/proj-beta") {
		t.Fatalf("expected click on gen-item-1 to select ~/proj-beta:\n%s", plain)
	}

	// 3. AI Providers & Keys: click provider card 1 ('prov-item-1') selects beta-gw.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ':', Text: ":"})
	cur = typeAndPump(t, cur, "providers")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	_ = cur.View().Content
	dashboard.WaitZoneForTest(t, "prov-item-1")
	zProv := zone.Get("prov-item-1")
	cur, _ = cur.Update(tea.MouseClickMsg{X: zProv.StartX, Y: zProv.StartY, Button: tea.MouseLeft})
	if plain := stripDashboardANSI(cur.View().Content); !viewHasCursorOnLine(plain, "beta-gw") {
		t.Fatalf("expected click on prov-item-1 to select beta-gw:\n%s", plain)
	}
}

func TestSPAToolEditor_UndefinedCapabilityAdvancedToggleKeepsEditorOpen(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	setupTwoProfileTestConfig(t, configDir, "", "capabilities:\n  - ghost-cap\n", "")

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          home,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Filter to ghost-cap and open full-canvas editor ('e').
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = typeAndPump(t, cur, "ghost-cap")
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'e', Text: "e"})
	if plain := stripDashboardANSI(cur.View().Content); !strings.Contains(plain, "Edit Tool: ghost-cap") {
		t.Fatalf("expected full-canvas editor opened on ghost-cap:\n%s", plain)
	}

	// Switch to Advanced tab (']', ']') and toggle "Enabled on default" (Space).
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: ']', Text: "]"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})

	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Edit Tool: ghost-cap") {
		t.Fatalf("toggling Advanced enablement on undefined capability falsely closed editor:\n%s", plain)
	}
	if strings.Contains(plain, "Deleted custom tool") {
		t.Fatalf("unexpected 'Deleted custom tool' banner when toggling undefined capability:\n%s", plain)
	}
	if !strings.Contains(plain, "Disabled ghost-cap on default") {
		t.Fatalf("expected disable status banner inside editor:\n%s", plain)
	}

	// Toggle back on (Space) still stays open and re-enables on profile.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Edit Tool: ghost-cap") || !strings.Contains(plain, "Enabled ghost-cap on default") {
		t.Fatalf("expected re-enabling undefined capability to stay open with enabled banner:\n%s", plain)
	}
}

func TestProfileViews_AskAgentPermChatStagesIntoReviewModal(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	configDir := filepath.Join(home, ".config", "aide")
	projectDir := filepath.Join(home, "goapp")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "go.mod"), []byte("module example.com/goapp\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeTestConfig(t, configDir)

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          projectDir,
		ProjectRoot:  projectDir,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteProfileTools,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Verify 'G' still jumps in Tools list before pressing '?'.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'G', Text: "G"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 'g', Text: "g"})

	// Press '?' to open Chat-first Permission Assistant.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '?', Text: "?"})
	plain := stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Config Assistant") || !strings.Contains(plain, "[project] · profile") {
		t.Fatalf("expected Config Assistant with project/profile scopes from RouteProfileTools:\n%s", plain)
	}
	if !strings.Contains(plain, "tool: go") {
		t.Fatalf("expected zero-LLM detected go capability chip:\n%s", plain)
	}

	// Switch scope to profile ('s') and press Enter to stage detected 'go' chip -> opens Review & Save modal.
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: 's', Text: "s"})
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: tea.KeyEnter})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Review & Save") {
		t.Fatalf("expected Review & Save modal after confirming permchat:\n%s", plain)
	}

	// Switch to RouteProfileAccess and verify '?' opens Config Assistant there too.
	cur = dashboard.NewModel(dashboard.Config{
		ConfigDir:    configDir,
		CWD:          projectDir,
		ProjectRoot:  projectDir,
		HomeDir:      home,
		Cols:         120,
		Rows:         34,
		InitialRoute: dashboard.RouteProfileAccess,
		Deps:         testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur = pressKey(t, cur, tea.KeyPressMsg{Code: '?', Text: "?"})
	plain = stripDashboardANSI(cur.View().Content)
	if !strings.Contains(plain, "Config Assistant") || !strings.Contains(plain, "[project] · profile") {
		t.Fatalf("expected Config Assistant from RouteProfileAccess:\n%s", plain)
	}
}
