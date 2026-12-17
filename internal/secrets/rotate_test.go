package secrets

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

// createEncryptedTestFile creates a sops-encrypted YAML file using the given
// age identity and returns the file path. This is a helper used by rotate tests.
func createEncryptedTestFile(t *testing.T, dir string, name string, identity *age.X25519Identity) string {
	t.Helper()

	td := testdataDir(t)
	srcFile := filepath.Join(td, "test-secrets.enc.yaml")
	keyFile := filepath.Join(td, "age-key.txt")

	var secrets map[string]string
	t.Run("load-fixture", func(t *testing.T) {
		t.Setenv("SOPS_AGE_KEY", "")
		t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
		var err error
		secrets, err = LoadSecretsMapWithUI(srcFile, nil)
		if err != nil {
			t.Fatalf("failed to decrypt test fixture: %v", err)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	var plaintext strings.Builder
	for k, v := range secrets {
		plaintext.WriteString(k + ": " + v + "\n")
	}

	mgr := NewManager(dir, dir)
	if err := mgr.CreateFromContentWithUI(name, dir, identity.Recipient().String(), []byte(plaintext.String()), nil); err != nil {
		t.Fatalf("failed to encrypt test file: %v", err)
	}

	return filepath.Join(dir, name+".enc.yaml")
}

func TestRotateKeysWithUI_AddKey(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate primary key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	secondKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate second key: %v", err)
	}

	if err := RotateKeysWithUI(filePath, []string{secondKey.Recipient().String()}, nil, nil); err != nil {
		t.Fatalf("RotateKeysWithUI add key failed: %v", err)
	}

	recipients, err := ListRecipients(filePath)
	if err != nil {
		t.Fatalf("ListRecipients failed: %v", err)
	}
	if len(recipients) != 2 {
		t.Fatalf("expected 2 recipients, got %d: %v", len(recipients), recipients)
	}

	// Verify both keys can decrypt independently.
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())
	if _, err := LoadSecretsMapWithUI(filePath, nil); err != nil {
		t.Errorf("primary key should still decrypt: %v", err)
	}

	t.Setenv("SOPS_AGE_KEY", secondKey.String())
	if _, err := LoadSecretsMapWithUI(filePath, nil); err != nil {
		t.Errorf("newly added key should decrypt: %v", err)
	}
}

func TestRotateKeysWithUI_RemoveKey(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate primary key: %v", err)
	}
	secondKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate second key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	if err := RotateKeysWithUI(filePath, []string{secondKey.Recipient().String()}, nil, nil); err != nil {
		t.Fatalf("RotateKeysWithUI add failed: %v", err)
	}

	if err := RotateKeysWithUI(filePath, nil, []string{secondKey.Recipient().String()}, nil); err != nil {
		t.Fatalf("RotateKeysWithUI remove failed: %v", err)
	}

	recipients, err := ListRecipients(filePath)
	if err != nil {
		t.Fatalf("ListRecipients failed: %v", err)
	}
	if len(recipients) != 1 {
		t.Fatalf("expected 1 recipient, got %d: %v", len(recipients), recipients)
	}
	if recipients[0] != primaryKey.Recipient().String() {
		t.Errorf("remaining recipient should be primary key, got %s", recipients[0])
	}

	// Removing a key that is not a recipient must fail.
	if err := RotateKeysWithUI(filePath, nil, []string{secondKey.Recipient().String()}, nil); err == nil || !strings.Contains(err.Error(), "not a recipient") {
		t.Errorf("RotateKeysWithUI(non-recipient) = %v, want not a recipient error", err)
	}
}

func TestRotateKeysWithUI_FileNotFound(t *testing.T) {
	if err := RotateKeysWithUI("", nil, nil, nil); err == nil {
		t.Fatal("expected error for empty store path")
	}

	err := RotateKeysWithUI("/nonexistent/file.enc.yaml", []string{"age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq2cg5d5"}, nil, nil)
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
	if !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("error should indicate file not found, got: %v", err)
	}
}

func TestRotateKeysWithUI_AddDuplicate(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	if err := RotateKeysWithUI(filePath, []string{primaryKey.Recipient().String()}, nil, nil); err != nil {
		t.Fatalf("RotateKeysWithUI with duplicate should not error: %v", err)
	}

	recipients, err := ListRecipients(filePath)
	if err != nil {
		t.Fatalf("ListRecipients failed: %v", err)
	}
	if len(recipients) != 1 {
		t.Errorf("expected 1 recipient after duplicate add, got %d", len(recipients))
	}
}

func TestRotateKeysWithUI_RemoveLastKey(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	err = RotateKeysWithUI(filePath, nil, []string{primaryKey.Recipient().String()}, nil)
	if err == nil {
		t.Fatal("expected error when removing last recipient")
	}
	if !strings.Contains(err.Error(), "cannot remove all recipients") {
		t.Errorf("error should mention cannot remove all recipients, got: %v", err)
	}
}

func TestRotateKeysWithUI_InvalidKeyFormat(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	err = RotateKeysWithUI(filePath, []string{"not-a-valid-key"}, nil, nil)
	if err == nil {
		t.Fatal("expected error for invalid key format")
	}
	if !strings.Contains(strings.ToLower(err.Error()), "invalid") {
		t.Errorf("error should mention invalid key, got: %v", err)
	}
}

func TestRotateKeysWithUI_DataIntegrity(t *testing.T) {
	isolateAgeEnv(t)

	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	before, err := LoadSecretsMapWithUI(filePath, nil)
	if err != nil {
		t.Fatalf("failed to decrypt before rotation: %v", err)
	}

	secondKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate second key: %v", err)
	}
	if err := RotateKeysWithUI(filePath, []string{secondKey.Recipient().String()}, nil, nil); err != nil {
		t.Fatalf("RotateKeysWithUI failed: %v", err)
	}

	after, err := LoadSecretsMapWithUI(filePath, nil)
	if err != nil {
		t.Fatalf("failed to decrypt after rotation: %v", err)
	}

	if len(before) != len(after) {
		t.Fatalf("key count changed: before=%d, after=%d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("value changed for key %q: before=%q, after=%q", k, v, after[k])
		}
	}
}

func TestRotateKeysWithUI_PluginRecipientAndNoOp(t *testing.T) {
	isolateAgeEnv(t)

	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	primaryID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", primaryID.String()+"\n"+pluginIdentity)

	var confirmCount, pinCount atomic.Int32
	ui := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm: func(_, _, _, _ string) (bool, error) {
			confirmCount.Add(1)
			return true, nil
		},
		RequestValue: func(_, _ string, _ bool) (string, error) {
			pinCount.Add(1)
			return "123456", nil
		},
	}

	dir := t.TempDir()
	storePath := createEncryptedTestFile(t, dir, "plugin-rotate", primaryID)

	// Add pluginRecipient alongside the X25519 recipient.
	if err := RotateKeysWithUI(storePath, []string{pluginRecipient}, nil, ui); err != nil {
		t.Fatalf("RotateKeysWithUI(add plugin): %v", err)
	}
	if confirmCount.Load() != 1 {
		t.Errorf("Confirm calls = %d, want 1", confirmCount.Load())
	}

	recs, err := ListRecipients(storePath)
	if err != nil {
		t.Fatalf("ListRecipients: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("recipients = %v, want 2", recs)
	}

	// Remove primaryID leaving exclusively pluginRecipient, then decrypt using only pluginIdentity.
	if err := RotateKeysWithUI(storePath, nil, []string{primaryID.Recipient().String()}, ui); err != nil {
		t.Fatalf("RotateKeysWithUI(remove primary): %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)
	dec, err := DecryptSecretsWithUI(storePath, ui)
	if err != nil {
		t.Fatalf("DecryptSecretsWithUI after rotate: %v", err)
	}
	defer ClearMapValues(dec)
	if string(dec["anthropic_api_key"]) == "" {
		t.Errorf("missing expected decrypted secret after rotation: %v", dec)
	}
	if pinCount.Load() != 1 {
		t.Errorf("PIN prompts = %d, want 1", pinCount.Load())
	}

	// Re-adding pluginRecipient when already sole recipient is a no-op with zero extra confirm prompts.
	beforeConfirm := confirmCount.Load()
	if err := RotateKeysWithUI(storePath, []string{pluginRecipient}, nil, ui); err != nil {
		t.Fatalf("RotateKeysWithUI(noop): %v", err)
	}
	if confirmCount.Load() != beforeConfirm {
		t.Errorf("expected zero confirm prompts on no-op RotateKeysWithUI")
	}

	ykRec := plugin.EncodeRecipient("yubikey", []byte("slot-1-yk"))
	if err := ValidateRecipient(ykRec); err != nil {
		t.Fatalf("ValidateRecipient(age1yubikey1...): %v", err)
	}
}

func TestRotateKeysWithUI_RejectsSymlinkAndEmptyRecipients(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks require elevated privileges on Windows")
	}
	isolateAgeEnv(t)

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	dir := t.TempDir()
	realPath := createEncryptedTestFile(t, dir, "real", id)
	linkPath := filepath.Join(dir, "link.enc.yaml")
	if err := os.Symlink(realPath, linkPath); err != nil {
		t.Fatal(err)
	}

	if err := RotateKeysWithUI(linkPath, []string{id.Recipient().String()}, nil, NonTTYClientUI()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("RotateKeysWithUI(symlink) = %v, want symlink error", err)
	}
	if err := RotateKeysWithUI(realPath, nil, []string{id.Recipient().String()}, NonTTYClientUI()); err == nil || !strings.Contains(err.Error(), "cannot remove all recipients") {
		t.Fatalf("RotateKeysWithUI(remove sole recipient) = %v, want cannot remove all recipients", err)
	}
}
