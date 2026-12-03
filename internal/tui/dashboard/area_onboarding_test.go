package dashboard_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/usageview"
)

func sendRunes(t *testing.T, m tea.Model, s string) tea.Model {
	t.Helper()
	var cur = m
	for _, r := range s {
		cur, _ = cur.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	return cur
}

func runModelCmd(t *testing.T, m tea.Model, cmd tea.Cmd) tea.Model {
	t.Helper()
	if cmd == nil {
		return m
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, sub := range batch {
			if sub != nil {
				m = runModelCmd(t, m, sub)
			}
		}
		return m
	}
	next, nextCmd := m.Update(msg)
	if nextCmd != nil && !usageview.IsUsageMsg(msg) {
		return runModelCmd(t, next, nextCmd)
	}
	return next
}

func TestOnboardingWizardFullFlowWithEncryptedGatewayAndProjectTrust(t *testing.T) {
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

	deps := testStubDeps()
	deps.DiscoverAgeKey = func() (*secrets.AgeIdentity, error) {
		return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath}, nil
	}
	deps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{{PublicKey: id.Recipient().String(), Source: keyPath}}, nil
	}
	deps.GenerateAgeKey = func(_ string) (secrets.AgeRecipient, error) {
		return secrets.AgeRecipient{PublicKey: id.Recipient().String(), Source: keyPath}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         projectDir,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Step 1 -> Step 2 (Accept discovered age recipient).
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "2. Default Harness") {
		t.Fatalf("expected Step 2 Harness picker, got:\n%s", cur.View().Content)
	}

	// Step 2 -> Step 3 (Select default harness claude).
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "3. Gateway") {
		t.Fatalf("expected Step 3 Gateway picker, got:\n%s", cur.View().Content)
	}

	// Move down 1 from (skip) to "anthropic" and press Enter.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "API Key") {
		t.Fatalf("expected secret input for anthropic, got:\n%s", cur.View().Content)
	}

	// Enter secret value and submit.
	cur = sendRunes(t, cur, "sk-ant-test-secret")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(cur.View().Content, "4. Review & Write") {
		t.Fatalf("expected Step 4 Review & Write, got:\n%s", cur.View().Content)
	}

	// Apply ('a') — must NOT create/trust .aide.yaml.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)

	if !strings.Contains(cur.View().Content, "Onboarding complete!") {
		t.Fatalf("expected completion view, got:\n%s", cur.View().Content)
	}

	// Verify config.yaml has NO plaintext secret and loads cleanly.
	cfgPath := filepath.Join(configDir, "config.yaml")
	rawCfg, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if strings.Contains(string(rawCfg), "sk-ant-test-secret") {
		t.Fatal("plaintext secret leaked into config.yaml")
	}

	// Verify secrets/default.enc.yaml decrypts back to sk-ant-test-secret.
	encPath := filepath.Join(configDir, "secrets", "default.enc.yaml")
	dec, err := secrets.DecryptSecretsFile(encPath, &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath})
	if err != nil {
		t.Fatalf("DecryptSecretsFile: %v", err)
	}
	if dec["anthropic_token"] != "sk-ant-test-secret" {
		t.Fatalf("decrypted anthropic_token = %q, want sk-ant-test-secret", dec["anthropic_token"])
	}

	// Verify .aide.yaml was NOT created or auto-trusted during global onboarding.
	poPath := filepath.Join(projectDir, ".aide.yaml")
	if _, err := os.Stat(poPath); !os.IsNotExist(err) {
		t.Fatalf("expected .aide.yaml NOT to be created during onboarding, stat err=%v", err)
	}

	loaded, err := config.Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if loaded.Contexts["default"].Gateways["anthropic"].Store != "default" {
		t.Fatalf("unexpected gateway config: %+v", loaded.Contexts["default"].Gateways)
	}
}

func TestOnboardingExistingConfigOverwriteGuardAndForce(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, ".local", "state", "aide")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)
	// Also seed a non-default profile and sandbox.yaml to verify full-directory backup.
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte("never_allow: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "extra.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		StateDir:    stateDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        testStubDeps(),
	})

	// Non-destructive banner should be shown immediately on re-entry.
	if !strings.Contains(cur.View().Content, "destructive reset disabled") {
		t.Fatalf("expected non-destructive warning banner on re-entry, got:\n%s", cur.View().Content)
	}

	// Advance Step 1 -> Step 2 -> Step 3 -> Skip to Step 4.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 's', Text: "s"})

	// Attempting apply without force must refuse.
	cur, cmd := cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd != nil {
		cur = runModelCmd(t, cur, cmd)
	}
	if !strings.Contains(cur.View().Content, "destructive reset disabled") {
		t.Fatalf("expected overwrite guard error, got:\n%s", cur.View().Content)
	}

	// Toggle force ('f') and apply ('a') creates full-directory backup in stateDir/backups and succeeds.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	cur, applyCmd := cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(cur.View().Content, "Onboarding complete!") {
		t.Fatalf("expected completion with force overwrite, got:\n%s", cur.View().Content)
	}
	if _, err := os.Stat(filepath.Join(configDir, "config.yaml.bak")); !os.IsNotExist(err) {
		t.Fatalf("must not write config.yaml.bak inside configDir")
	}
	backups, err := os.ReadDir(filepath.Join(stateDir, "backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup directory in %s/backups, got err=%v len=%d", stateDir, err, len(backups))
	}
	bdir := filepath.Join(stateDir, "backups", backups[0].Name())
	for _, rel := range []string{"config.yaml", "sandbox.yaml", "profiles/extra.yaml"} {
		if _, err := os.Stat(filepath.Join(bdir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected %s in full backup %s: %v", rel, bdir, err)
		}
	}
}

func TestOnboardingKeyGenerationManualRecipientAndProviderSwitch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	configDir := filepath.Join(home, ".config", "aide")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	deps := testStubDeps()
	deps.GenerateAgeKey = func(_ string) (secrets.AgeRecipient, error) {
		return secrets.AgeRecipient{PublicKey: id.Recipient().String(), Source: "generated"}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        deps,
	})

	// Step 1: generate age key ('g') and also enter manual key ('k').
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	if !strings.Contains(cur.View().Content, id.Recipient().String()) {
		t.Fatalf("expected generated key shown:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'k', Text: "k"})
	cur = sendRunes(t, cur, id.Recipient().String())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Next to Step 2 ('n'), select harness ('Enter'), go to Step 3.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	// Filter for "bedrock" and enter region "us-east-1".
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "bedrock")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "us-east-1")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	if !strings.Contains(cur.View().Content, "4. Review & Write") || !strings.Contains(cur.View().Content, "bedrock") {
		t.Fatalf("expected Step 4 with bedrock gateway:\n%s", cur.View().Content)
	}
	// Back with Esc -> Step 3 -> custom gateway flow -> Esc back.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
	if !strings.Contains(cur.View().Content, "3. Gateway") {
		t.Fatalf("expected Esc to return to Step 3:\n%s", cur.View().Content)
	}
}

func TestOnboardingCustomKeylessLoopbackAndNonLoopbackRejection(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	configDir := filepath.Join(xdgConfig, "aide")

	// 1. Custom non-loopback gateway with empty token must be rejected cleanly.
	var badCur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        testStubDeps(),
	})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> 2
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 2 -> 3
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	badCur = sendRunes(t, badCur, "custom")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // select custom gateway...
	badCur = sendRunes(t, badCur, "corp")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // focus URL
	badCur = sendRunes(t, badCur, "https://gateway.example.com")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // -> secret prompt
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // submit empty secret

	badView := badCur.View().Content
	if strings.Contains(badView, "4. Review & Write") {
		t.Fatalf("non-loopback keyless custom gateway unexpectedly reached Step 4:\n%s", badView)
	}
	if !strings.Contains(badView, "keyless") {
		t.Fatalf("expected keyless non-loopback rejection error, got:\n%s", badView)
	}
	if _, err := os.Stat(filepath.Join(configDir, "config.yaml")); !os.IsNotExist(err) {
		t.Fatalf("config.yaml should not exist after rejected non-loopback keyless gateway")
	}

	// 2. Custom loopback gateway named "local" with empty bearer token reaches Step 4 and writes valid config.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        testStubDeps(),
	})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> 2
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 2 -> 3
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "custom")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // select custom gateway...
	cur = sendRunes(t, cur, "local")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // focus URL
	cur = sendRunes(t, cur, "http://127.0.0.1:8080")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // -> secret prompt
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // submit empty bearer token

	view := cur.View().Content
	if !strings.Contains(view, "4. Review & Write") || !strings.Contains(view, "local") {
		t.Fatalf("custom loopback keyless gateway did not reach Step 4:\n%s", view)
	}

	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(cur.View().Content, "Onboarding complete!") {
		t.Fatalf("expected completion view for custom loopback gateway, got:\n%s", cur.View().Content)
	}

	loaded, err := config.Load(configDir, home)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	gw, ok := loaded.Contexts["default"].Gateways["local"]
	if !ok {
		t.Fatalf("expected gateway 'local' in default profile: %+v", loaded.Contexts["default"].Gateways)
	}
	if gw.BaseURL != "http://127.0.0.1:8080" || gw.Store != "" || gw.Key != "" {
		t.Fatalf("unexpected custom loopback gateway config: %+v", gw)
	}
}

func TestOnboardingHumanFirstRecipientLabelAndFullID(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_DATA_HOME", filepath.Join(home, ".local", "share"))
	configDir := filepath.Join(xdgConfig, "aide")

	id1, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	id2, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(home, "keys.txt")
	if err := os.WriteFile(keyPath, []byte(id1.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	pub1 := id1.Recipient().String()
	pub2 := id2.Recipient().String()
	abbrev1 := pub1[:14] + "..." + pub1[len(pub1)-6:]
	abbrev2 := pub2[:14] + "..." + pub2[len(pub2)-6:]

	deps := testStubDeps()
	deps.DiscoverAgeKey = func() (*secrets.AgeIdentity, error) {
		return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath}, nil
	}
	deps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{
			{PublicKey: pub1, Source: "yubikey", Label: "YubiKey 5C Work"},
			{PublicKey: pub2, Source: "keys.txt", Label: ""},
		}, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        110,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	view := cur.View().Content
	if !strings.Contains(view, "YubiKey 5C Work") {
		t.Fatalf("expected human label 'YubiKey 5C Work' in Title, got:\n%s", view)
	}
	if !strings.Contains(view, abbrev1) || !strings.Contains(view, abbrev2) {
		t.Fatalf("expected abbreviated keys %q and %q in view, got:\n%s", abbrev1, abbrev2, view)
	}
	for _, line := range strings.Split(stripDashboardANSI(view), "\n") {
		if !strings.Contains(line, "Public key:") && strings.Contains(line, pub1) {
			t.Fatalf("did not expect full 62-char recipient %q in list row:\n%s", pub1, view)
		}
	}
	if !strings.Contains(stripDashboardANSI(view), "Public key: "+pub1) {
		t.Fatalf("expected Selected Key Inspector to show full recipient %q:\n%s", pub1, view)
	}

	// Select first item (YubiKey 5C Work) and complete onboarding with static-key gateway to prove ID holds full pub1.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown}) // anthropic
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "sk-ant-label-test")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(cur.View().Content, "Onboarding complete!") {
		t.Fatalf("expected onboarding completion using full recipient ID, got:\n%s", cur.View().Content)
	}
	dec, err := secrets.DecryptSecretsFile(
		filepath.Join(configDir, "secrets", "default.enc.yaml"),
		&secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath},
	)
	if err != nil {
		t.Fatalf("DecryptSecretsFile: %v", err)
	}
	if dec["anthropic_token"] != "sk-ant-label-test" {
		t.Fatalf("decrypted token = %q, want sk-ant-label-test", dec["anthropic_token"])
	}
}

func TestOnboardingApplyMakesZeroOutboundHTTPRequests(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	configDir := filepath.Join(xdgConfig, "aide")

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:   configDir,
		CWD:         home,
		HomeDir:     home,
		Cols:        100,
		Rows:        28,
		InitialArea: dashboard.AreaOnboarding,
		Deps:        testStubDeps(),
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Step 1 -> Step 2 -> Step 3 -> select custom gateway pointing at local httptest server.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "custom")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "local-gw")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	cur = sendRunes(t, cur, srv.URL)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	// Keyless loopback: submit empty secret to advance to Review & Write.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(cur.View().Content, "Onboarding complete!") {
		t.Fatalf("expected completion view, got:\n%s", cur.View().Content)
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("expected 0 outbound HTTP requests during onboarding Apply, got %d", got)
	}
}
