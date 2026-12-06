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
	filePath := filepath.Join(dir, name+".enc.yaml")

	// Use the existing test fixture as a template - copy it to target dir
	td := testdataDir(t)
	srcFile := filepath.Join(td, "test-secrets.enc.yaml")

	// We need to re-encrypt with the provided identity's public key.
	// Decrypt with the testdata key, then re-encrypt with the new identity.
	keyFile := filepath.Join(td, "age-key.txt")
	ageIdentity := &AgeIdentity{
		Source:  SourceEnvKeyFile,
		KeyData: keyFile,
	}
	secrets, err := DecryptSecretsFile(srcFile, ageIdentity)
	if err != nil {
		t.Fatalf("failed to decrypt test fixture: %v", err)
	}

	// Build plaintext YAML from secrets
	var plaintext strings.Builder
	for k, v := range secrets {
		plaintext.WriteString(k + ": " + v + "\n")
	}

	// Encrypt with the provided identity's recipient
	encrypted, err := encryptWithAge([]byte(plaintext.String()), identity.Recipient().String())
	if err != nil {
		t.Fatalf("failed to encrypt test file: %v", err)
	}

	if err := os.WriteFile(filePath, encrypted, 0600); err != nil {
		t.Fatalf("failed to write encrypted file: %v", err)
	}

	return filePath
}

func TestRotate_AddKey(t *testing.T) {
	// Generate primary key and create encrypted file
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate primary key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	// Generate a second key to add
	secondKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate second key: %v", err)
	}

	// Rotate: add the second key
	err = Rotate(filePath, []string{secondKey.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("Rotate add key failed: %v", err)
	}

	// Verify: list recipients should show both keys
	recipients, err := ListRecipients(filePath)
	if err != nil {
		t.Fatalf("ListRecipients failed: %v", err)
	}
	if len(recipients) != 2 {
		t.Fatalf("expected 2 recipients, got %d: %v", len(recipients), recipients)
	}

	// Verify: both keys can decrypt
	ident := &AgeIdentity{Source: SourceEnvKey, KeyData: primaryKey.String()}
	_, err = DecryptSecretsFile(filePath, ident)
	if err != nil {
		t.Errorf("primary key should still decrypt: %v", err)
	}

	ident2 := &AgeIdentity{Source: SourceEnvKey, KeyData: secondKey.String()}
	_, err = DecryptSecretsFile(filePath, ident2)
	if err != nil {
		t.Errorf("newly added key should decrypt: %v", err)
	}
}

func TestRotate_RemoveKey(t *testing.T) {
	// Generate two keys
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

	// First add the second key
	err = Rotate(filePath, []string{secondKey.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("Rotate add failed: %v", err)
	}

	// Now remove the second key
	err = Rotate(filePath, nil, []string{secondKey.Recipient().String()})
	if err != nil {
		t.Fatalf("Rotate remove failed: %v", err)
	}

	// Verify only one recipient remains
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
}

func TestRotate_FileNotFound(t *testing.T) {
	err := Rotate("/nonexistent/file.enc.yaml", []string{"age1qqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqqq2cg5d5"}, nil)
	if err == nil {
		t.Fatal("expected error for nonexistent file")
	}
	if !strings.Contains(err.Error(), "no such file") && !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("error should indicate file not found, got: %v", err)
	}
}

func TestRotate_AddDuplicate(t *testing.T) {
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	// Add the same key that's already a recipient - should be no-op
	err = Rotate(filePath, []string{primaryKey.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("Rotate with duplicate should not error: %v", err)
	}

	// Verify still only one recipient
	recipients, err := ListRecipients(filePath)
	if err != nil {
		t.Fatalf("ListRecipients failed: %v", err)
	}
	if len(recipients) != 1 {
		t.Errorf("expected 1 recipient after duplicate add, got %d", len(recipients))
	}
}

func TestRotate_RemoveLastKey(t *testing.T) {
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	// Try to remove the only recipient
	err = Rotate(filePath, nil, []string{primaryKey.Recipient().String()})
	if err == nil {
		t.Fatal("expected error when removing last recipient")
	}
	if !strings.Contains(err.Error(), "cannot remove all recipients") && !strings.Contains(err.Error(), "Cannot remove all recipients") {
		t.Errorf("error should mention cannot remove all recipients, got: %v", err)
	}
}

func TestRotate_InvalidKeyFormat(t *testing.T) {
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	err = Rotate(filePath, []string{"not-a-valid-key"}, nil)
	if err == nil {
		t.Fatal("expected error for invalid key format")
	}
	if !strings.Contains(err.Error(), "invalid") && !strings.Contains(err.Error(), "Invalid") {
		t.Errorf("error should mention invalid key, got: %v", err)
	}
}

func TestRotate_DataIntegrity(t *testing.T) {
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	dir := t.TempDir()
	filePath := createEncryptedTestFile(t, dir, "test", primaryKey)

	// Decrypt before rotation
	ident := &AgeIdentity{Source: SourceEnvKey, KeyData: primaryKey.String()}
	before, err := DecryptSecretsFile(filePath, ident)
	if err != nil {
		t.Fatalf("failed to decrypt before rotation: %v", err)
	}

	// Add a second key
	secondKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate second key: %v", err)
	}
	err = Rotate(filePath, []string{secondKey.Recipient().String()}, nil)
	if err != nil {
		t.Fatalf("Rotate failed: %v", err)
	}

	// Decrypt after rotation and compare
	after, err := DecryptSecretsFile(filePath, ident)
	if err != nil {
		t.Fatalf("failed to decrypt after rotation: %v", err)
	}

	// Compare all keys and values
	if len(before) != len(after) {
		t.Fatalf("key count changed: before=%d, after=%d", len(before), len(after))
	}
	for k, v := range before {
		if after[k] != v {
			t.Errorf("value changed for key %q: before=%q, after=%q", k, v, after[k])
		}
	}
}

func TestRotateWithUI_PluginAndYubiKeyRecipients(t *testing.T) {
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

	// RotateWithUI adding a plugin recipient alongside the X25519 recipient.
	if err := RotateWithUI(storePath, []string{primaryID.Recipient().String(), pluginRecipient}, ui); err != nil {
		t.Fatalf("RotateWithUI(add plugin): %v", err)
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

	// Rotate to exclusively the plugin recipient (dropping primaryID), then decrypt using only pluginIdentity.
	if err := RotateWithUI(storePath, []string{pluginRecipient}, ui); err != nil {
		t.Fatalf("RotateWithUI(plugin only): %v", err)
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

	// Verify RotateWithUI no-op when recipients are unchanged (zero extra prompts).
	beforeConfirm := confirmCount.Load()
	if err := RotateWithUI(storePath, []string{pluginRecipient}, ui); err != nil {
		t.Fatalf("RotateWithUI(noop): %v", err)
	}
	if confirmCount.Load() != beforeConfirm {
		t.Errorf("expected zero confirm prompts on no-op RotateWithUI")
	}

	// Verify age1yubikey1... recipient format is accepted by RotateKeysWithUI validation
	// (validates before touching keyservice when file is checked).
	ykRec := plugin.EncodeRecipient("yubikey", []byte("slot-1-yk"))
	if err := ValidateRecipient(ykRec); err != nil {
		t.Fatalf("ValidateRecipient(age1yubikey1...): %v", err)
	}
}

func TestRotateWithUI_RejectsSymlinkAndEmpty(t *testing.T) {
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

	if err := RotateWithUI(linkPath, []string{id.Recipient().String()}, NonTTYClientUI()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("RotateWithUI(symlink) = %v, want symlink error", err)
	}
	if err := RotateWithUI(realPath, nil, NonTTYClientUI()); err == nil || !strings.Contains(err.Error(), "cannot remove all recipients") {
		t.Fatalf("RotateWithUI(empty) = %v, want cannot remove all recipients", err)
	}
}
