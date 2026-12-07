package dashboard_test

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui/dashboard"
	"github.com/jskswamy/aide/internal/tui/yubikey"
)

func TestSetupModalFullFlowWithEncryptedProviderAndNoProjectFile(t *testing.T) {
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
		ConfigDir:      configDir,
		CWD:            projectDir,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		Deps:           deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	// Step 1 -> Step 2 (Select AI Agent claude).
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Step 2") {
		t.Fatalf("expected Step 2 Keys & Provider view:\n%s", cur.View().Content)
	}

	// Open optional Provider Picker ('p'), move down from skip to anthropic, enter API key.
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "API Key") {
		t.Fatalf("expected secret prompt for anthropic:\n%s", cur.View().Content)
	}
	cur = sendRunes(t, cur, "sk-ant-test-secret")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Step 3") {
		t.Fatalf("expected Step 3 Review & Confirm:\n%s", cur.View().Content)
	}

	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "First-Run Setup complete") {
		t.Fatalf("expected setup completion:\n%s", cur.View().Content)
	}

	rawCfg, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawCfg), "sk-ant-test-secret") {
		t.Fatal("plaintext secret leaked into config.yaml")
	}
	encPath := filepath.Join(configDir, "secrets", "default.enc.yaml")
	dec, err := secrets.DecryptSecretsFile(encPath, &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: keyPath})
	if err != nil {
		t.Fatal(err)
	}
	if dec["anthropic_token"] != "sk-ant-test-secret" {
		t.Fatalf("decrypted anthropic_token = %q, want sk-ant-test-secret", dec["anthropic_token"])
	}
	if _, err := os.Stat(filepath.Join(projectDir, ".aide.yaml")); !os.IsNotExist(err) {
		t.Fatalf("setup must not create .aide.yaml")
	}
}

func TestSetupModalOverwriteGuardAndBackupWithForce(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, ".local", "state", "aide")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	configDir := filepath.Join(home, ".config", "aide")
	writeTestConfig(t, configDir)
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte("never_allow: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "extra.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// OpenSetupModal=true WITHOUT ForceOverwrite=true MUST refuse overwrite cleanly.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		StateDir:       stateDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		ForceOverwrite: false,
		Deps:           testStubDeps(),
	})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> Step 2
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 2 -> Step 3

	cur, cmd := cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if cmd != nil {
		cur = runModelCmd(t, cur, cmd)
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Existing configuration found") {
		t.Fatalf("expected overwrite refusal guard:\n%s", cur.View().Content)
	}

	// Toggle force ('f') -> apply ('a') backs up configDir and succeeds!
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'f', Text: "f"})
	cur, applyCmd := cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "First-Run Setup complete") {
		t.Fatalf("expected completion after force toggle:\n%s", cur.View().Content)
	}
	backups, err := os.ReadDir(filepath.Join(stateDir, "backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup directory in %s/backups, got err=%v len=%d", stateDir, err, len(backups))
	}
}

func TestSetupModalKeyGenerationManualAndYubiKeyPIN(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	configDir := filepath.Join(xdgConfig, "aide")

	ykRecip := "age1yubikey1q000000000000000000000000000000000000000000000000000abcdef"
	var gotPIN string
	deps := testStubDeps()
	deps.DiscoverYubiKey = func() ([]string, error) {
		return []string{ykRecip}, nil
	}
	deps.PrepareSecretKeys = func(_ string, kv map[string][]byte, recipients []string, ui *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		if len(recipients) != 1 || recipients[0] != ykRecip {
			t.Errorf("recipients = %v, want [%s]", recipients, ykRecip)
		}
		_ = ui.DisplayMessage("yubikey", "Touch YubiKey")
		pin, err := ui.RequestValue("yubikey", "Enter YubiKey PIN", true)
		if err != nil {
			return nil, [32]byte{}, false, err
		}
		gotPIN = pin
		if string(kv["anthropic_token"]) != "sk-yk-onboard" {
			t.Errorf("secret = %q, want sk-yk-onboard", kv["anthropic_token"])
		}
		return []byte("sops-yk-payload\n"), [32]byte{}, false, nil
	}

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		Deps:           deps,
	})
	cur = runModelCmd(t, cur, cur.Init())

	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> Step 2
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "YubiKey") {
		t.Fatalf("expected YubiKey recipient discovered:\n%s", cur.View().Content)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "sk-yk-onboard")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 3

	var cmd tea.Cmd
	cur, cmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	for range 6 {
		if cmd == nil {
			break
		}
		msg := cmd()
		cur, cmd = cur.Update(msg)
		if pm, ok := msg.(yubikey.PromptMsg); ok && pm.Prompt.Kind == yubikey.PromptRequestValue {
			break
		}
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "Enter YubiKey PIN") {
		t.Fatalf("expected inline YubiKey PIN modal in Setup:\n%s", cur.View().Content)
	}
	cur = sendRunes(t, cur, "654321")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = runModelCmd(t, cur, cmd)
	if gotPIN != "654321" {
		t.Fatalf("gotPIN = %q, want 654321", gotPIN)
	}
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "First-Run Setup complete") {
		t.Fatalf("expected completion:\n%s", cur.View().Content)
	}
}

func TestSetupModalCustomLoopbackRejectionAndZeroHTTP(t *testing.T) {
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

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	deps := testStubDeps()
	deps.GenerateAgeKey = func(_ string) (secrets.AgeRecipient, error) {
		return secrets.AgeRecipient{PublicKey: id.Recipient().String(), Source: "generated"}, nil
	}

	// Reject keyless non-loopback custom provider.
	var badCur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		Deps:           deps,
	})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> Step 2
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	badCur = sendRunes(t, badCur, "custom")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	badCur = sendRunes(t, badCur, "corp")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	badCur = sendRunes(t, badCur, "https://gateway.example.com")
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	badCur, _ = badCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if !strings.Contains(stripDashboardANSI(badCur.View().Content), "keyless") {
		t.Fatalf("expected non-loopback keyless rejection:\n%s", badCur.View().Content)
	}

	// Accept keyless loopback custom provider with 0 outbound HTTP calls.
	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		Deps:           deps,
	})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // Step 1 -> Step 2
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'g', Text: "g"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cur = sendRunes(t, cur, "custom")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "local-gw")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	cur = sendRunes(t, cur, srv.URL)
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter}) // empty secret -> loopback accepted
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "First-Run Setup complete") {
		t.Fatalf("expected completion for loopback custom provider:\n%s", cur.View().Content)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 HTTP requests, got %d", hits.Load())
	}
}

func TestSetupModalForceOverwriteReplacesStaleSecretStoreAndRollsBackOnError(t *testing.T) {
	home := t.TempDir()
	xdgConfig := filepath.Join(home, ".config")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_STATE_HOME", filepath.Dir(stateDir))
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	configDir := filepath.Join(xdgConfig, "aide")
	writeTestConfig(t, configDir)

	oldID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	newID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	newKeyPath := filepath.Join(home, "new-keys.txt")
	if err := os.WriteFile(newKeyPath, []byte(newID.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	secretsDir := filepath.Join(configDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	staleBytes, _, _, err := secrets.PrepareKeysWithUI(
		filepath.Join(t.TempDir(), "default.enc.yaml"),
		map[string][]byte{"stale_key": []byte("stale-val")},
		[]string{oldID.Recipient().String()},
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "default.enc.yaml")
	if err := os.WriteFile(storePath, staleBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Rollback when PrepareSecretKeys fails after removing stale store.
	failDeps := testStubDeps()
	failDeps.DiscoverAgeKey = func() (*secrets.AgeIdentity, error) {
		return &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: newKeyPath}, nil
	}
	failDeps.DiscoverRecipients = func() ([]secrets.AgeRecipient, error) {
		return []secrets.AgeRecipient{{PublicKey: newID.Recipient().String(), Source: newKeyPath}}, nil
	}
	failDeps.PrepareSecretKeys = func(_ string, _ map[string][]byte, _ []string, _ *plugin.ClientUI) ([]byte, [32]byte, bool, error) {
		return nil, [32]byte{}, false, errors.New("synthetic yubikey cancel")
	}

	var failCur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		StateDir:       stateDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		ForceOverwrite: true,
		Deps:           failDeps,
	})
	failCur = runModelCmd(t, failCur, failCur.Init())
	failCur, _ = failCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	failCur, _ = failCur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	failCur, _ = failCur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	failCur, _ = failCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	failCur = sendRunes(t, failCur, "sk-rollback-secret")
	failCur, _ = failCur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var failApply tea.Cmd
	failCur, failApply = failCur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	_ = runModelCmd(t, failCur, failApply)

	afterFailBytes, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatalf("stale store missing after rollback: %v", err)
	}
	if !bytes.Equal(afterFailBytes, staleBytes) {
		t.Fatalf("rollback did not restore original stale secret store bytes")
	}

	// 2. Successful forceOverwrite backs up stale store and creates fresh store encrypted for newID.
	okDeps := testStubDeps()
	okDeps.DiscoverAgeKey = failDeps.DiscoverAgeKey
	okDeps.DiscoverRecipients = failDeps.DiscoverRecipients
	// Leave PrepareSecretKeys nil so real secrets.PrepareKeysWithUI runs.

	var cur tea.Model = dashboard.NewModel(dashboard.Config{
		ConfigDir:      configDir,
		StateDir:       stateDir,
		CWD:            home,
		HomeDir:        home,
		Cols:           110,
		Rows:           32,
		OpenSetupModal: true,
		ForceOverwrite: true,
		Deps:           okDeps,
	})
	cur = runModelCmd(t, cur, cur.Init())
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'p', Text: "p"})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyDown})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	cur = sendRunes(t, cur, "sk-fresh-reset")
	cur, _ = cur.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	var applyCmd tea.Cmd
	cur, applyCmd = cur.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	cur = runModelCmd(t, cur, applyCmd)
	if !strings.Contains(stripDashboardANSI(cur.View().Content), "First-Run Setup complete") {
		t.Fatalf("expected setup completion after forceOverwrite reset:\n%s", cur.View().Content)
	}

	dec, err := secrets.DecryptSecretsFile(storePath, &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: newKeyPath})
	if err != nil {
		t.Fatalf("new store not decryptable by newID: %v", err)
	}
	if dec["anthropic_token"] != "sk-fresh-reset" || dec["stale_key"] != "" {
		t.Fatalf("unexpected decrypted keys after clean reset: %+v", dec)
	}

	oldKeyPath := filepath.Join(home, "old-keys.txt")
	if err := os.WriteFile(oldKeyPath, []byte(oldID.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := secrets.DecryptSecretsFile(storePath, &secrets.AgeIdentity{Source: secrets.SourceDefaultFile, KeyData: oldKeyPath}); err == nil {
		t.Fatal("freshly reset store must no longer be decryptable by oldID")
	}

	backups, err := os.ReadDir(filepath.Join(stateDir, "backups"))
	if err != nil || len(backups) == 0 {
		t.Fatalf("expected backups in %s/backups, got err=%v len=%d", stateDir, err, len(backups))
	}
	foundSecretBackup := false
	for _, entry := range backups {
		bPath := filepath.Join(stateDir, "backups", entry.Name(), "secrets", "default.enc.yaml")
		if got, rerr := os.ReadFile(bPath); rerr == nil && bytes.Equal(got, staleBytes) {
			foundSecretBackup = true
			break
		}
	}
	if !foundSecretBackup {
		t.Fatalf("expected backed-up stale secret store in %s/backups/*/secrets/default.enc.yaml", stateDir)
	}
}
