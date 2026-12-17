package secrets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"github.com/getsops/sops/v3"
	sopsage "github.com/getsops/sops/v3/age"
	"github.com/getsops/sops/v3/keyservice"
	"go.uber.org/mock/gomock"

	smocks "github.com/jskswamy/aide/internal/secrets/mocks"
)

// testCreateManager sets up an isolated Manager for create tests.
func testCreateManager(t *testing.T) (*Manager, string) {
	t.Helper()
	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Use the testdata age key for encryption/decryption.
	td := testdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	t.Setenv("PATH", "")
	t.Setenv("HOME", tmpDir)
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	t.Setenv("XDG_CONFIG_HOME", tmpDir)

	mgr := NewManager(secretsDir, runtimeDir)
	return mgr, tmpDir
}

// mockWriteEditor returns a Manager copy configured with a mock EditorRunner
// that overwrites the staged temp file with newContent.
func setMockWriteEditor(t *testing.T, mgr *Manager, newContent []byte) {
	t.Helper()
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)
	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, args []string, _ io.Reader, _, _ io.Writer) error {
			return os.WriteFile(args[0], newContent, 0o600)
		})
	mgr.editor = mockEditor
}

// createViaEditorForTest exercises the PrepareCreateTemp -> Editor().Run ->
// CreateFromContentWithUI flow used by the CLI.
func createViaEditorForTest(t *testing.T, mgr *Manager, name, secretsDir, agePublicKey string, ui *plugin.ClientUI) error {
	t.Helper()
	tmpFile, cleanup, err := mgr.PrepareCreateTemp(name, secretsDir)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := mgr.Editor().Run(resolveEditor(), []string{tmpFile}, os.Stdin, os.Stdout, os.Stderr); err != nil {
		return fmt.Errorf("editor exited with error: %w", err)
	}

	content, err := os.ReadFile(tmpFile)
	if err != nil {
		return fmt.Errorf("failed to read edited file: %w", err)
	}
	defer clear(content)

	return mgr.CreateFromContentWithUI(name, secretsDir, agePublicKey, content, ui)
}

// editViaEditorForTest exercises the PrepareEditWithUI -> RunEditor ->
// CommitWithUI flow used by the CLI.
func editViaEditorForTest(t *testing.T, mgr *Manager, name, secretsDir string, ui *plugin.ClientUI) (EditResult, error) {
	t.Helper()
	sess, err := mgr.PrepareEditWithUI(name, secretsDir, ui)
	if err != nil {
		return EditResult{}, err
	}
	defer sess.Close()

	if err := sess.RunEditor(os.Stdin, os.Stdout, os.Stderr); err != nil {
		return EditResult{}, err
	}
	return sess.CommitWithUI(ui)
}

// testAgePublicKey returns the public key from testdata.
func testAgePublicKey(t *testing.T) string {
	t.Helper()
	return "age1zljh2h78fslresdv3fuj2v6sed4k5eulf5m9zmn944yfhgd3y5ssrk6jmg"
}

func TestCreate_ValidContent(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	content := []byte("api_key: sk-test-12345\ndb_password: supersecret\n")

	err := mgr.CreateFromContentWithUI("test", secretsDir, pubKey, content, nil)
	if err != nil {
		t.Fatalf("Create with valid content failed: %v", err)
	}

	// Check encrypted file exists.
	encPath := filepath.Join(secretsDir, "test.enc.yaml")
	if _, err := os.Stat(encPath); os.IsNotExist(err) {
		t.Fatal("encrypted file was not created")
	}

	// Read and verify it contains sops metadata.
	data, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "sops:") {
		t.Error("encrypted file does not contain sops metadata")
	}
	if !strings.Contains(string(data), "ENC[AES256_GCM") {
		t.Error("encrypted file does not contain encrypted values")
	}

	// Verify round-trip: decrypt and check original values.
	secrets, err := LoadSecretsMapWithUI(encPath, nil)
	if err != nil {
		t.Fatalf("failed to decrypt created file: %v", err)
	}
	if secrets["api_key"] != "sk-test-12345" {
		t.Errorf("expected api_key=sk-test-12345, got %q", secrets["api_key"])
	}
	if secrets["db_password"] != "supersecret" {
		t.Errorf("expected db_password=supersecret, got %q", secrets["db_password"])
	}
}

func TestCreate_AlreadyExists(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Pre-create the file.
	encPath := filepath.Join(secretsDir, "existing.enc.yaml")
	if err := os.WriteFile(encPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}

	content := []byte("key: value\n")
	err := mgr.CreateFromContentWithUI("existing", secretsDir, pubKey, content, nil)
	if err == nil {
		t.Fatal("expected error for existing file, got nil")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("error should mention 'already exists', got: %v", err)
	}
}

func TestCreate_InvalidName(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)
	content := []byte("key: value\n")

	invalidNames := []string{
		"../escape",
		"has.dots",
		"has/slash",
		"has spaces",
		"has@special",
		"",
	}

	for _, name := range invalidNames {
		err := mgr.CreateFromContentWithUI(name, secretsDir, pubKey, content, nil)
		if err == nil {
			t.Errorf("expected error for invalid name %q, got nil", name)
		}
	}
}

func TestCreate_ValidNames(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)
	content := []byte("key: value\n")

	validNames := []string{
		"simple",
		"with-hyphens",
		"with_underscores",
		"Mixed123",
	}

	for _, name := range validNames {
		err := mgr.CreateFromContentWithUI(name, secretsDir, pubKey, content, nil)
		if err != nil {
			t.Errorf("unexpected error for valid name %q: %v", name, err)
		}
	}
}

func TestCreate_FlatYAMLValidation(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Nested YAML should be rejected.
	nested := []byte("parent:\n  child: value\n")
	err := mgr.CreateFromContentWithUI("nested-test", secretsDir, pubKey, nested, nil)
	if err == nil {
		t.Fatal("expected error for nested YAML, got nil")
	}
	if !strings.Contains(err.Error(), "flat key-value") {
		t.Errorf("error should mention 'flat key-value', got: %v", err)
	}

	// List YAML should be rejected.
	listYAML := []byte("- item1\n- item2\n")
	err = mgr.CreateFromContentWithUI("list-test", secretsDir, pubKey, listYAML, nil)
	if err == nil {
		t.Fatal("expected error for list YAML, got nil")
	}

	// Invalid YAML should be rejected.
	invalidYAML := []byte("[not: valid: flat: yaml")
	err = mgr.CreateFromContentWithUI("invalid-test", secretsDir, pubKey, invalidYAML, nil)
	if err == nil {
		t.Fatal("expected error for invalid YAML, got nil")
	}
}

func TestCreate_EmptyContent(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Empty content should be rejected.
	err := mgr.CreateFromContentWithUI("empty-test", secretsDir, pubKey, []byte(""), nil)
	if err == nil {
		t.Fatal("expected error for empty content, got nil")
	}
	if !strings.Contains(err.Error(), "no secrets entered") && !strings.Contains(err.Error(), "empty") {
		t.Errorf("error should mention empty/no secrets, got: %v", err)
	}

	// Comment-only content should be rejected.
	commentOnly := []byte("# just a comment\n# another comment\n")
	err = mgr.CreateFromContentWithUI("comment-test", secretsDir, pubKey, commentOnly, nil)
	if err == nil {
		t.Fatal("expected error for comment-only content, got nil")
	}
}

func TestCreate_TempFileCleanup(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	pubKey := testAgePublicKey(t)

	// Even after an error (invalid YAML), runtime dir should be clean.
	nested := []byte("parent:\n  child: value\n")
	setMockWriteEditor(t, mgr, nested)
	_ = createViaEditorForTest(t, mgr, "cleanup-test", secretsDir, pubKey, nil)

	// Check no temp files remain in runtime dir.
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "aide-secrets-") {
			t.Errorf("temp directory not cleaned up: %s", e.Name())
		}
	}
}

func TestCreate_NumberValues(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Numbers should be accepted (they're scalar values).
	content := []byte("port: 8080\napi_key: sk-test\n")
	err := mgr.CreateFromContentWithUI("number-test", secretsDir, pubKey, content, nil)
	if err != nil {
		t.Fatalf("unexpected error for number values: %v", err)
	}

	// Verify round-trip.
	encPath := filepath.Join(secretsDir, "number-test.enc.yaml")
	secrets, err := LoadSecretsMapWithUI(encPath, nil)
	if err != nil {
		t.Fatalf("failed to decrypt: %v", err)
	}
	if secrets["port"] != "8080" {
		t.Errorf("expected port=8080, got %q", secrets["port"])
	}
}

func TestCreate_SecretsDirCreated(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	pubKey := testAgePublicKey(t)

	// Use a secretsDir that doesn't exist yet.
	newSecretsDir := filepath.Join(tmpDir, "new-secrets-dir")
	content := []byte("key: value\n")

	err := mgr.CreateFromContentWithUI("auto-dir-test", newSecretsDir, pubKey, content, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The dir and file should have been created.
	encPath := filepath.Join(newSecretsDir, "auto-dir-test.enc.yaml")
	if _, err := os.Stat(encPath); os.IsNotExist(err) {
		t.Fatal("encrypted file was not created in new directory")
	}
}

// --- Edit tests ---

func TestEdit_ValidContent(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Create an encrypted file first.
	originalContent := []byte("api_key: sk-test-12345\ndb_password: supersecret\n")
	err := mgr.CreateFromContentWithUI("edit-test", secretsDir, pubKey, originalContent, nil)
	if err != nil {
		t.Fatalf("failed to create initial file: %v", err)
	}

	// Edit with new content that adds a key via mock EditorRunner.
	newContent := []byte("api_key: sk-test-12345\ndb_password: supersecret\nnew_key: new-value\n")
	setMockWriteEditor(t, mgr, newContent)
	res, err := editViaEditorForTest(t, mgr, "edit-test", secretsDir, nil)
	if err != nil {
		t.Fatalf("editViaEditorForTest failed: %v", err)
	}
	if !res.Changed || len(res.Added) != 1 || res.Added[0] != "new_key" {
		t.Errorf("editViaEditorForTest result = %+v, want Changed=true Added=[new_key]", res)
	}

	// Decrypt and verify the new content.
	encPath := filepath.Join(secretsDir, "edit-test.enc.yaml")
	secrets, err := LoadSecretsMapWithUI(encPath, nil)
	if err != nil {
		t.Fatalf("failed to decrypt edited file: %v", err)
	}
	if secrets["api_key"] != "sk-test-12345" {
		t.Errorf("expected api_key=sk-test-12345, got %q", secrets["api_key"])
	}
	if secrets["new_key"] != "new-value" {
		t.Errorf("expected new_key=new-value, got %q", secrets["new_key"])
	}
}

func TestEdit_FileNotFound(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")

	_, err := editViaEditorForTest(t, mgr, "nonexistent", secretsDir, nil)
	if err == nil {
		t.Fatal("expected error for nonexistent file, got nil")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention 'not found', got: %v", err)
	}
}

func TestEdit_PreservesRecipients(t *testing.T) {
	isolateAgeEnv(t)

	// Generate a fresh key and create encrypted file with it.
	primaryKey, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate primary key: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", primaryKey.String())

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(secretsDir, runtimeDir)

	// Create the file with the primary key.
	content := []byte("api_key: original\n")
	if err := mgr.CreateFromContentWithUI("preserve-test", secretsDir, primaryKey.Recipient().String(), content, nil); err != nil {
		t.Fatalf("failed to create initial file: %v", err)
	}
	encPath := filepath.Join(secretsDir, "preserve-test.enc.yaml")

	// Get recipients before edit.
	recipientsBefore, err := ListRecipients(encPath)
	if err != nil {
		t.Fatalf("failed to list recipients before: %v", err)
	}

	// Edit the file via EditSession.
	newContent := []byte("api_key: updated\n")
	setMockWriteEditor(t, mgr, newContent)
	if _, err := editViaEditorForTest(t, mgr, "preserve-test", secretsDir, nil); err != nil {
		t.Fatalf("editViaEditorForTest failed: %v", err)
	}

	// Get recipients after edit.
	recipientsAfter, err := ListRecipients(encPath)
	if err != nil {
		t.Fatalf("failed to list recipients after: %v", err)
	}

	// Recipients should be identical.
	if len(recipientsBefore) != len(recipientsAfter) {
		t.Fatalf("recipient count changed: before=%d, after=%d", len(recipientsBefore), len(recipientsAfter))
	}
	for i, r := range recipientsBefore {
		if recipientsAfter[i] != r {
			t.Errorf("recipient %d changed: before=%s, after=%s", i, r, recipientsAfter[i])
		}
	}

	// Verify the primary key can still decrypt.
	secrets, err := LoadSecretsMapWithUI(encPath, nil)
	if err != nil {
		t.Fatalf("primary key should still decrypt: %v", err)
	}
	if secrets["api_key"] != "updated" {
		t.Errorf("expected api_key=updated, got %q", secrets["api_key"])
	}
}

func TestEdit_TempFileCleanup(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	pubKey := testAgePublicKey(t)

	// Create an encrypted file first.
	content := []byte("api_key: test\n")
	err := mgr.CreateFromContentWithUI("cleanup-edit", secretsDir, pubKey, content, nil)
	if err != nil {
		t.Fatalf("failed to create initial file: %v", err)
	}

	// Edit with invalid YAML to trigger an error; temp should still be cleaned.
	invalidContent := []byte("parent:\n  child: nested\n")
	setMockWriteEditor(t, mgr, invalidContent)
	_, _ = editViaEditorForTest(t, mgr, "cleanup-edit", secretsDir, nil)

	// Check no temp files remain in runtime dir.
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "aide-secrets-") {
			t.Errorf("temp directory not cleaned up: %s", e.Name())
		}
	}
}

func TestValidateName(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{"valid simple", "personal", false},
		{"valid with hyphen", "my-secrets", false},
		{"valid with underscore", "my_secrets", false},
		{"valid with numbers", "secret123", false},
		{"empty", "", true},
		{"starts with hyphen", "-invalid", true},
		{"starts with underscore", "_invalid", true},
		{"has spaces", "my secrets", true},
		{"has dots", "my.secrets", true},
		{"has slash", "path/name", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateName(tt.input)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateName(%q) error = %v, wantErr %v", tt.input, err, tt.wantErr)
			}
		})
	}
}

func TestValidateContent(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		wantErr bool
	}{
		{"valid", []byte("key: value\n"), false},
		{"empty", []byte(""), true},
		{"whitespace only", []byte("   \n  \n"), true},
		{"comments only", []byte("# comment\n# another\n"), true},
		{"comments with value", []byte("# comment\nkey: value\n"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateContent(tt.content)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateContent() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateFlatYAML(t *testing.T) {
	tests := []struct {
		name    string
		content []byte
		wantErr bool
	}{
		{"flat map", []byte("key: value\nnum: 42\n"), false},
		{"boolean value", []byte("flag: true\n"), false},
		{"nested map", []byte("parent:\n  child: value\n"), true},
		{"list value", []byte("items:\n  - one\n  - two\n"), true},
		{"invalid yaml", []byte("not: valid: yaml: {{{\n"), true},
		{"scalar only", []byte("just a string\n"), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateFlatYAML(tt.content)
			if (err != nil) != tt.wantErr {
				t.Errorf("validateFlatYAML() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func TestResolveEditor(t *testing.T) {
	t.Run("EDITOR set", func(t *testing.T) {
		t.Setenv("EDITOR", "/usr/bin/nano")
		t.Setenv("VISUAL", "")
		got := resolveEditor()
		if got != "/usr/bin/nano" {
			t.Errorf("resolveEditor() = %q, want /usr/bin/nano", got)
		}
	})

	t.Run("VISUAL set no EDITOR", func(t *testing.T) {
		t.Setenv("EDITOR", "")
		t.Setenv("VISUAL", "/usr/bin/code")
		got := resolveEditor()
		if got != "/usr/bin/code" {
			t.Errorf("resolveEditor() = %q, want /usr/bin/code", got)
		}
	})

	t.Run("EDITOR takes precedence", func(t *testing.T) {
		t.Setenv("EDITOR", "/usr/bin/nano")
		t.Setenv("VISUAL", "/usr/bin/code")
		got := resolveEditor()
		if got != "/usr/bin/nano" {
			t.Errorf("resolveEditor() = %q, want /usr/bin/nano", got)
		}
	})

	t.Run("fallback to vi", func(t *testing.T) {
		t.Setenv("EDITOR", "")
		t.Setenv("VISUAL", "")
		got := resolveEditor()
		if got != "vi" {
			t.Errorf("resolveEditor() = %q, want vi", got)
		}
	})
}

func TestEdit_InvalidYAMLRejected(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	pubKey := testAgePublicKey(t)

	// Create an encrypted file first.
	content := []byte("api_key: test\n")
	err := mgr.CreateFromContentWithUI("invalid-edit", secretsDir, pubKey, content, nil)
	if err != nil {
		t.Fatalf("failed to create initial file: %v", err)
	}

	// Read original file bytes for comparison.
	encPath := filepath.Join(secretsDir, "invalid-edit.enc.yaml")
	originalBytes, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}

	// Edit with nested YAML (non-flat) should be rejected.
	nestedContent := []byte("parent:\n  child: nested\n")
	setMockWriteEditor(t, mgr, nestedContent)
	_, err = editViaEditorForTest(t, mgr, "invalid-edit", secretsDir, nil)
	if err == nil {
		t.Fatal("expected error for non-flat YAML, got nil")
	}

	// Original file should be unchanged.
	afterBytes, err := os.ReadFile(encPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(originalBytes) != string(afterBytes) {
		t.Error("original file was modified despite invalid edit content")
	}
}

func TestCreate_WithMockEditor(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Generate a real age key pair for encryption.
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	pubKey := identity.Recipient().String()

	// Mock editor writes valid YAML to the temp file.
	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, args []string, _ io.Reader, _, _ io.Writer) error {
			return os.WriteFile(args[0], []byte("api_key: sk-test-123\n"), 0o600)
		})

	t.Setenv("EDITOR", "fake-editor")
	mgr := NewManagerWithEditor(secretsDir, runtimeDir, mockEditor)
	err = createViaEditorForTest(t, mgr, "test", secretsDir, pubKey, nil)
	if err != nil {
		t.Fatalf("createViaEditorForTest() error = %v", err)
	}

	// Verify encrypted file was created.
	encPath := filepath.Join(secretsDir, "test.enc.yaml")
	if _, err := os.Stat(encPath); os.IsNotExist(err) {
		t.Error("encrypted file not created")
	}
}

func NewManagerWithEditor(secretsDir, runtimeDir string, editor EditorRunner) *Manager {
	return &Manager{
		secretsDir: secretsDir,
		runtimeDir: runtimeDir,
		editor:     editor,
	}
}

func TestCreate_EditorError(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(fmt.Errorf("editor crashed"))

	t.Setenv("EDITOR", "fake-editor")
	mgr := NewManagerWithEditor(secretsDir, runtimeDir, mockEditor)
	err = createViaEditorForTest(t, mgr, "test", secretsDir, identity.Recipient().String(), nil)
	if err == nil {
		t.Fatal("createViaEditorForTest() expected error when editor fails")
	}
	if !strings.Contains(err.Error(), "editor exited with error") {
		t.Errorf("unexpected error message: %v", err)
	}
}

func TestCreate_EditorEmptyContent(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, args []string, _ io.Reader, _, _ io.Writer) error {
			return os.WriteFile(args[0], []byte("# just comments\n"), 0o600)
		})

	t.Setenv("EDITOR", "fake-editor")
	mgr := NewManagerWithEditor(secretsDir, runtimeDir, mockEditor)
	err = createViaEditorForTest(t, mgr, "test", secretsDir, identity.Recipient().String(), nil)
	if err == nil {
		t.Fatal("createViaEditorForTest() expected error for empty content")
	}
	if !strings.Contains(err.Error(), "no secrets entered") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEdit_WithMockEditor(t *testing.T) {
	isolateAgeEnv(t)
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Generate age key
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	pubKey := identity.Recipient().String()

	// Create an initial encrypted file
	mgr := NewManagerWithEditor(secretsDir, runtimeDir, mockEditor)
	err = mgr.CreateFromContentWithUI("test", secretsDir, pubKey, []byte("old_key: old_value\n"), nil)
	if err != nil {
		t.Fatalf("CreateFromContentWithUI() setup error = %v", err)
	}

	// Set up env for decryption
	t.Setenv("SOPS_AGE_KEY", identity.String())
	t.Setenv("EDITOR", "fake-editor")

	// Mock editor modifies the temp file with new content
	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, args []string, _ io.Reader, _, _ io.Writer) error {
			return os.WriteFile(args[0], []byte("new_key: new_value\n"), 0o600)
		})

	if _, err := editViaEditorForTest(t, mgr, "test", secretsDir, nil); err != nil {
		t.Fatalf("editViaEditorForTest() error = %v", err)
	}

	// Verify the file was re-encrypted by decrypting it
	secrets, err := LoadSecretsMapWithUI(filepath.Join(secretsDir, "test.enc.yaml"), nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI() error = %v", err)
	}
	if secrets["new_key"] != "new_value" {
		t.Errorf("expected new_key=new_value, got %v", secrets)
	}
}

func TestCreate_InvalidNameViaCreate(t *testing.T) {
	// Test that PrepareCreateTemp rejects invalid names early.
	tmpDir := t.TempDir()
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager("", runtimeDir)

	err := createViaEditorForTest(t, mgr, "", filepath.Join(tmpDir, "secrets"), "age1fake", nil)
	if err == nil {
		t.Fatal("expected error for empty name in createViaEditorForTest, got nil")
	}
	if !strings.Contains(err.Error(), "invalid secrets name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCreate_AlreadyExistsViaCreate(t *testing.T) {
	// Test that PrepareCreateTemp rejects already-existing file.
	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Pre-create the encrypted file.
	encPath := filepath.Join(secretsDir, "existing.enc.yaml")
	if err := os.WriteFile(encPath, []byte("placeholder"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(secretsDir, runtimeDir)
	err := createViaEditorForTest(t, mgr, "existing", secretsDir, "age1fake", nil)
	if err == nil {
		t.Fatal("expected error for existing file in createViaEditorForTest, got nil")
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEdit_InvalidNameViaEdit(t *testing.T) {
	// Test that PrepareEditWithUI rejects invalid names early.
	tmpDir := t.TempDir()
	mgr := NewManager("", tmpDir)

	_, err := editViaEditorForTest(t, mgr, "../bad-name", filepath.Join(tmpDir, "secrets"), nil)
	if err == nil {
		t.Fatal("expected error for invalid name in editViaEditorForTest, got nil")
	}
	if !strings.Contains(err.Error(), "invalid secrets name") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestEdit_FileNotFoundViaEdit(t *testing.T) {
	// Test that PrepareEditWithUI returns error for non-existent file.
	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(secretsDir, tmpDir)

	_, err := editViaEditorForTest(t, mgr, "nonexistent", secretsDir, nil)
	if err == nil {
		t.Fatal("expected error for nonexistent file in editViaEditorForTest, got nil")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestSecureTempDir_InvalidBaseDir(t *testing.T) {
	mgr := NewManager("", "/nonexistent/path/for/test")
	_, _, err := mgr.secureTempDir("test-")
	if err == nil {
		t.Fatal("expected error for non-existent base dir, got nil")
	}
}

func TestEditSession_EmptyName(t *testing.T) {
	tmpDir := t.TempDir()
	mgr := NewManager("", tmpDir)

	if _, err := editViaEditorForTest(t, mgr, "", filepath.Join(tmpDir, "secrets"), nil); err == nil {
		t.Fatal("expected error for empty name in editViaEditorForTest, got nil")
	}
}

func TestSecureTempDir(t *testing.T) {
	t.Run("with runtime dir", func(t *testing.T) {
		runtimeDir := t.TempDir()
		mgr := NewManager("", runtimeDir)
		dir, cleanup, err := mgr.secureTempDir("test-")
		if err != nil {
			t.Fatalf("secureTempDir() error = %v", err)
		}
		defer cleanup()

		if !strings.HasPrefix(dir, runtimeDir) {
			t.Errorf("temp dir %q not under runtimeDir %q", dir, runtimeDir)
		}

		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o700 {
			t.Errorf("temp dir permissions = %o, want 700", info.Mode().Perm())
		}
	})

	t.Run("cleanup removes dir", func(t *testing.T) {
		runtimeDir := t.TempDir()
		mgr := NewManager("", runtimeDir)
		dir, cleanup, err := mgr.secureTempDir("test-")
		if err != nil {
			t.Fatal(err)
		}
		cleanup()

		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Error("cleanup did not remove temp dir")
		}
	})

	t.Run("fallback to os temp", func(t *testing.T) {
		mgr := NewManager("", "")
		dir, cleanup, err := mgr.secureTempDir("test-")
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()

		if dir == "" {
			t.Error("expected non-empty dir")
		}
	})
}

func TestEditSession_EmptyContent(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	if err := mgr.CreateFromContentWithUI("test", secretsDir, testAgePublicKey(t), []byte("api_key: val\n"), nil); err != nil {
		t.Fatal(err)
	}
	setMockWriteEditor(t, mgr, []byte(""))
	if _, err := editViaEditorForTest(t, mgr, "test", secretsDir, nil); err == nil {
		t.Fatal("expected error for empty content")
	}
}

func TestEditSession_NestedYAML(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	if err := mgr.CreateFromContentWithUI("test", secretsDir, testAgePublicKey(t), []byte("api_key: val\n"), nil); err != nil {
		t.Fatal(err)
	}
	setMockWriteEditor(t, mgr, []byte("key:\n  nested: val\n"))
	if _, err := editViaEditorForTest(t, mgr, "test", secretsDir, nil); err == nil {
		t.Fatal("expected error for nested YAML")
	}
}

// testKeyFile returns the testdata age identity file.
func testKeyFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(testdataDir(t), "age-key.txt")
}

func decryptStore(t *testing.T, path string) map[string]string {
	t.Helper()
	got, err := LoadSecretsMapWithUI(path, nil)
	if err != nil {
		t.Fatalf("decrypting %s: %v", path, err)
	}
	return got
}

// assertEmptyDir fails when dir holds any entry: SetKey and DeleteKey
// must never stage plaintext in a temp or runtime directory.
func assertEmptyDir(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%s holds %d entries, want none (plaintext staged?)", dir, len(entries))
	}
}

func TestAgeIdentity_Recipient(t *testing.T) {
	keyFile := testKeyFile(t)
	keyData, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	var secretLine string
	for _, line := range strings.Split(string(keyData), "\n") {
		if strings.HasPrefix(line, "AGE-SECRET-KEY-") {
			secretLine = line
		}
	}
	want := testAgePublicKey(t)
	for label, id := range map[string]*AgeIdentity{
		"env key":      {Source: SourceEnvKey, KeyData: secretLine},
		"env key file": {Source: SourceEnvKeyFile, KeyData: keyFile},
		"default file": {Source: SourceDefaultFile, KeyData: keyFile},
	} {
		got, err := id.Recipient()
		if err != nil || got != want {
			t.Errorf("%s: Recipient() = %q, %v; want %q", label, got, err, want)
		}
	}
	_, err = (&AgeIdentity{Source: SourceYubiKey}).Recipient()
	if err == nil || !strings.Contains(err.Error(), "--age-key") {
		t.Errorf("YubiKey Recipient() error = %v, want one naming --age-key", err)
	}
	for label, id := range map[string]*AgeIdentity{
		"unknown source": {Source: AgeKeySource(99)},
		"missing file":   {Source: SourceEnvKeyFile, KeyData: filepath.Join(t.TempDir(), "missing.txt")},
		"malformed key":  {Source: SourceEnvKey, KeyData: "AGE-SECRET-KEY-INVALID"},
		"comment only":   {Source: SourceEnvKey, KeyData: "# comment only\n"},
	} {
		if _, err := id.Recipient(); err == nil {
			t.Errorf("%s: Recipient() succeeded, want error", label)
		}
	}
}

func TestManager_SetDeleteKey_CreatesStore(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	t.Setenv("TMPDIR", t.TempDir())

	if err := mgr.SetKeyWithUI("work", secretsDir, "corp_token", []byte("tok-1"), "", nil); err != nil {
		t.Fatalf("SetKeyWithUI() on a new store: %v", err)
	}
	path := filepath.Join(secretsDir, "work.enc.yaml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("store mode = %v, want 0600", info.Mode().Perm())
	}
	if got := decryptStore(t, path); len(got) != 1 || got["corp_token"] != "tok-1" {
		t.Errorf("store = %v, want corp_token only", got)
	}
	recipients, err := ListRecipients(path)
	if err != nil || len(recipients) != 1 || recipients[0] != testAgePublicKey(t) {
		t.Errorf("recipients = %v, %v; want the discovered identity's", recipients, err)
	}
	assertEmptyDir(t, os.TempDir())
	assertEmptyDir(t, filepath.Join(tmpDir, "runtime"))
}

func TestManager_SetDeleteKey_ExplicitRecipient(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	other, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SetKeyWithUI("work", secretsDir, "corp_token", []byte("tok"), other.Recipient().String(), nil); err != nil {
		t.Fatalf("SetKeyWithUI(): %v", err)
	}
	recipients, err := ListRecipients(filepath.Join(secretsDir, "work.enc.yaml"))
	if err != nil || len(recipients) != 1 || recipients[0] != other.Recipient().String() {
		t.Errorf("recipients = %v, %v; want the explicit one", recipients, err)
	}
}

func TestManager_SetDeleteKey_UpdatesExistingStore(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	if err := mgr.CreateFromContentWithUI("work", secretsDir, testAgePublicKey(t), []byte("anthropic_api_key: sk-1\n"), nil); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", t.TempDir())

	tricky := "a: b # c 'd' \"e\" [f] {g}\nsecond line"
	if err := mgr.SetKeyWithUI("work", secretsDir, "corp_token", []byte(tricky), "", nil); err != nil {
		t.Fatalf("SetKeyWithUI(): %v", err)
	}
	if err := mgr.SetKeyWithUI("work", secretsDir, "corp_token", []byte(tricky+"!"), "", nil); err != nil {
		t.Fatalf("SetKeyWithUI() update: %v", err)
	}
	got := decryptStore(t, filepath.Join(secretsDir, "work.enc.yaml"))
	if got["anthropic_api_key"] != "sk-1" {
		t.Errorf("sibling key lost: %v", got)
	}
	if got["corp_token"] != tricky+"!" {
		t.Errorf("corp_token = %q, want %q", got["corp_token"], tricky+"!")
	}
	assertEmptyDir(t, os.TempDir())
	assertEmptyDir(t, filepath.Join(tmpDir, "runtime"))
}

func TestManager_SetDeleteKey_RejectsBadInput(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	if err := mgr.SetKeyWithUI("../x", secretsDir, "k", []byte("v"), "", nil); err == nil {
		t.Error("SetKeyWithUI() with a traversal store name succeeded")
	}
	if err := mgr.SetKeyWithUI("work", secretsDir, "", []byte("v"), "", nil); err == nil {
		t.Error("SetKeyWithUI() with an empty key succeeded")
	}
	if err := mgr.DeleteKeyWithUI("../x", secretsDir, "k", nil); err == nil {
		t.Error("DeleteKeyWithUI() with a traversal store name succeeded")
	}
}

func TestManager_SetDeleteKey_DeleteKey(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	path := filepath.Join(secretsDir, "work.enc.yaml")

	if err := mgr.DeleteKeyWithUI("work", secretsDir, "corp_token", nil); err != nil {
		t.Errorf("DeleteKeyWithUI() on a missing store = %v, want nil", err)
	}
	if err := mgr.CreateFromContentWithUI("work", secretsDir, testAgePublicKey(t), []byte("a: 1\ncorp_token: t\n"), nil); err != nil {
		t.Fatal(err)
	}
	if err := mgr.DeleteKeyWithUI("work", secretsDir, "absent", nil); err != nil {
		t.Errorf("DeleteKeyWithUI() of an absent key = %v, want nil", err)
	}
	if err := mgr.DeleteKeyWithUI("work", secretsDir, "corp_token", nil); err != nil {
		t.Fatalf("DeleteKeyWithUI(): %v", err)
	}
	if got := decryptStore(t, path); len(got) != 1 || got["a"] != "1" {
		t.Errorf("store after delete = %v, want only a", got)
	}
	if err := mgr.DeleteKeyWithUI("work", secretsDir, "a", nil); err != nil {
		t.Fatalf("DeleteKeyWithUI() of the last key: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("store still exists after its last key was deleted (stat err %v)", err)
	}
}

func TestManager_SetKeys_BatchNewStore(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")

	// Empty kv must error.
	if err := mgr.SetKeysWithUI("batch", secretsDir, nil, "", nil); err == nil {
		t.Fatal("expected error when SetKeysWithUI is called with empty map")
	}

	// Encrypt multiple keys in a single pass to an external recipient whose
	// private key is NOT in SOPS_AGE_KEY_FILE (proving no intermediate decrypt).
	extID, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	batch := map[string][]byte{
		"anthropic_api_key": []byte("sk-ant-batch"),
		"openai_api_key":    []byte("sk-oa-batch"),
	}
	if err := mgr.SetKeysWithUI("external", secretsDir, batch, extID.Recipient().String(), nil); err != nil {
		t.Fatalf("SetKeysWithUI() to external recipient failed: %v", err)
	}

	extPath := filepath.Join(secretsDir, "external.enc.yaml")
	t.Run("decrypt external store", func(t *testing.T) {
		t.Setenv("SOPS_AGE_KEY", extID.String())
		t.Setenv("SOPS_AGE_KEY_FILE", "")
		gotExt, err := LoadSecretsMapWithUI(extPath, nil)
		if err != nil {
			t.Fatalf("decrypting external store: %v", err)
		}
		if gotExt["anthropic_api_key"] != "sk-ant-batch" || gotExt["openai_api_key"] != "sk-oa-batch" {
			t.Errorf("decrypted external store = %v, want sk-ant-batch/sk-oa-batch", gotExt)
		}
	})

	// Also verify batch update on an existing store encrypted with the default test key.
	if err := mgr.SetKeysWithUI("work", secretsDir, map[string][]byte{"k1": []byte("v1"), "k2": []byte("v2")}, "", nil); err != nil {
		t.Fatalf("SetKeysWithUI() initial work store: %v", err)
	}
	if err := mgr.SetKeysWithUI("work", secretsDir, map[string][]byte{"k2": []byte("v2-updated"), "k3": []byte("v3")}, "", nil); err != nil {
		t.Fatalf("SetKeysWithUI() update work store: %v", err)
	}
	gotWork := decryptStore(t, filepath.Join(secretsDir, "work.enc.yaml"))
	if gotWork["k1"] != "v1" || gotWork["k2"] != "v2-updated" || gotWork["k3"] != "v3" {
		t.Errorf("updated work store = %v, want k1=v1, k2=v2-updated, k3=v3", gotWork)
	}
}

func TestManager_ReplaceKey_Restore(t *testing.T) {
	mgr, tmpDir := testCreateManager(t)
	secretsDir := filepath.Join(tmpDir, "secrets")
	path := filepath.Join(secretsDir, "work.enc.yaml")
	if err := mgr.CreateFromContentWithUI("work", secretsDir, testAgePublicKey(t), []byte("corp_token: old\nother: keep\n"), nil); err != nil {
		t.Fatal(err)
	}

	// Overwrite an existing key, then restore: the old value comes back.
	restore, err := mgr.ReplaceKeyWithUI("work", secretsDir, "corp_token", "new", "", nil)
	if err != nil {
		t.Fatalf("ReplaceKeyWithUI(): %v", err)
	}
	if got := decryptStore(t, path); got["corp_token"] != "new" {
		t.Fatalf("after ReplaceKeyWithUI store = %v, want corp_token=new", got)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore(): %v", err)
	}
	if got := decryptStore(t, path); got["corp_token"] != "old" || got["other"] != "keep" {
		t.Errorf("after restore store = %v, want corp_token=old other=keep", got)
	}

	// A key that did not exist is absent again after restore.
	restore, err = mgr.ReplaceKeyWithUI("work", secretsDir, "added", "v", "", nil)
	if err != nil {
		t.Fatalf("ReplaceKeyWithUI() new key: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore() new key: %v", err)
	}
	if got := decryptStore(t, path); len(got) != 2 || got["added"] != "" {
		t.Errorf("after restore store = %v, want added key gone", got)
	}

	// A store created by ReplaceKeyWithUI is removed again by restore.
	restore, err = mgr.ReplaceKeyWithUI("fresh", secretsDir, "k", "v", "", nil)
	if err != nil {
		t.Fatalf("ReplaceKeyWithUI() new store: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore() new store: %v", err)
	}
	if _, err := os.Stat(filepath.Join(secretsDir, "fresh.enc.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("new store still exists after restore: %v", err)
	}
}

type countingKeyServiceServer struct {
	keyservice.KeyServiceServer
	encryptCalls atomic.Int32
}

func (c *countingKeyServiceServer) Encrypt(ctx context.Context, req *keyservice.EncryptRequest) (*keyservice.EncryptResponse, error) {
	c.encryptCalls.Add(1)
	return c.KeyServiceServer.Encrypt(ctx, req)
}

func TestEncryptWithKeyGroupsWithServices_SingleEncryptCall(t *testing.T) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}

	srv := &countingKeyServiceServer{KeyServiceServer: newUIKeyServiceServer(nil)}
	client := keyservice.NewCustomLocalClient(srv)

	keyGroups := []sops.KeyGroup{{&sopsage.MasterKey{Recipient: id.Recipient().String()}}}
	encrypted, err := encryptWithKeyGroupsWithServices([]byte("api_key: sk-once\n"), keyGroups, []keyservice.KeyServiceClient{client})
	if err != nil {
		t.Fatalf("encryptWithKeyGroupsWithServices() error = %v", err)
	}
	if len(encrypted) == 0 {
		t.Fatal("expected non-empty encrypted output")
	}
	if got := srv.encryptCalls.Load(); got != 1 {
		t.Errorf("keyservice Encrypt called %d times, want 1 (redundant UpdateMasterKeysWithKeyServices call?)", got)
	}
}

func TestManager_EditSession_SinglePassDecryptAndDiff(t *testing.T) {
	ctrl := gomock.NewController(t)
	mockEditor := smocks.NewMockEditorRunner(ctrl)

	isolateAgeEnv(t)
	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	logPath := filepath.Join(t.TempDir(), "plugin.log")
	t.Setenv("MOCK_PLUGIN_LOG", logPath)

	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)

	var pinCalls, confirmCalls atomic.Int32
	ui := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm: func(_, _, _, _ string) (bool, error) {
			confirmCalls.Add(1)
			return true, nil
		},
		RequestValue: func(_, _ string, _ bool) (string, error) {
			pinCalls.Add(1)
			return "123456", nil
		},
	}

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	runtimeDir := filepath.Join(tmpDir, "runtime")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	mgr := NewManagerWithEditor(secretsDir, runtimeDir, mockEditor)
	if err := mgr.CreateFromContentWithUI("singlepass", secretsDir, pluginRecipient, []byte("keep_key: v1\nold_key: v2\n"), ui); err != nil {
		t.Fatalf("CreateFromContentWithUI(): %v", err)
	}

	// Reset log and counters before edit so we count strictly what edit invokes.
	_ = os.Remove(logPath)
	pinCalls.Store(0)
	confirmCalls.Store(0)
	t.Setenv("EDITOR", "fake-editor")

	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, args []string, _ io.Reader, _, _ io.Writer) error {
			return os.WriteFile(args[0], []byte("keep_key: v1\nadded_key: v3\n"), 0o600)
		})

	res, err := editViaEditorForTest(t, mgr, "singlepass", secretsDir, ui)
	if err != nil {
		t.Fatalf("editViaEditorForTest(): %v", err)
	}
	if !res.Changed {
		t.Error("expected Changed=true")
	}
	if len(res.Added) != 1 || res.Added[0] != "added_key" {
		t.Errorf("Added = %v, want [added_key]", res.Added)
	}
	if len(res.Removed) != 1 || res.Removed[0] != "old_key" {
		t.Errorf("Removed = %v, want [old_key]", res.Removed)
	}
	if pinCalls.Load() != 1 {
		t.Errorf("decrypt PIN prompt count = %d, want 1 (must decrypt once)", pinCalls.Load())
	}
	if confirmCalls.Load() != 1 {
		t.Errorf("encrypt Confirm count = %d, want 1", confirmCalls.Load())
	}
	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if gotLog := strings.TrimSpace(string(logBytes)); gotLog != "identity-v1\nrecipient-v1" {
		t.Errorf("plugin invocations =\n%s\nwant strictly 1 identity-v1 and 1 recipient-v1", gotLog)
	}

	// Verify unchanged edit triggers zero re-encryption calls.
	_ = os.Remove(logPath)
	pinCalls.Store(0)
	confirmCalls.Store(0)
	mockEditor.EXPECT().
		Run(gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any(), gomock.Any()).
		Return(nil)
	resNoop, err := editViaEditorForTest(t, mgr, "singlepass", secretsDir, ui)
	if err != nil {
		t.Fatalf("editViaEditorForTest(noop): %v", err)
	}
	if resNoop.Changed {
		t.Error("expected Changed=false for unchanged edit")
	}
	if pinCalls.Load() != 1 || confirmCalls.Load() != 0 {
		t.Errorf("noop editViaEditorForTest prompts: pin=%d confirm=%d, want 1 and 0", pinCalls.Load(), confirmCalls.Load())
	}
}

func TestManager_ReplaceKeyWithUI_PluginAndRestore(t *testing.T) {
	isolateAgeEnv(t)
	binDir := installMockPlugin(t, "testmock")
	t.Setenv("PATH", binDir)
	t.Setenv("MOCK_PLUGIN_MODE", "ok")

	pluginRecipient := plugin.EncodeRecipient("testmock", []byte("mock-recipient-data"))
	pluginIdentity := plugin.EncodeIdentity("testmock", []byte("mock-identity-data"))
	t.Setenv("SOPS_AGE_KEY", pluginIdentity)

	var confirmCount atomic.Int32
	ui := &plugin.ClientUI{
		DisplayMessage: func(_, _ string) error { return nil },
		Confirm: func(_, _, _, _ string) (bool, error) {
			confirmCount.Add(1)
			return true, nil
		},
		RequestValue: func(_, _ string, _ bool) (string, error) { return "123456", nil },
	}

	tmpDir := t.TempDir()
	secretsDir := filepath.Join(tmpDir, "secrets")
	mgr := NewManager(secretsDir, filepath.Join(tmpDir, "runtime"))

	restore, err := mgr.ReplaceKeyWithUI("default", secretsDir, "api_key", "sk-plugin", pluginRecipient, ui)
	if err != nil {
		t.Fatalf("ReplaceKeyWithUI(): %v", err)
	}
	if confirmCount.Load() != 1 {
		t.Errorf("confirmCount = %d, want 1", confirmCount.Load())
	}
	storePath := filepath.Join(secretsDir, "default.enc.yaml")
	got, err := LoadSecretsMapWithUI(storePath, ui)
	if err != nil || got["api_key"] != "sk-plugin" {
		t.Fatalf("LoadSecretsMapWithUI() = %v, %v", got, err)
	}
	if err := restore(); err != nil {
		t.Fatalf("restore(): %v", err)
	}
	if _, err := os.Stat(storePath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected store removed on restore, stat err = %v", err)
	}
}

func TestManager_RejectsNonAbsSecretsDir(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	// Place a dummy file in CWD so any CWD fallback would hit an existing file.
	if err := os.WriteFile(filepath.Join(cwd, "default.enc.yaml"), []byte("dummy"), 0o600); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager("", t.TempDir())
	pubKey := testAgePublicKey(t)

	for _, badDir := range []string{"", ".", "rel/secrets"} {
		if _, cleanup, err := mgr.PrepareCreateTemp("default", badDir); err == nil {
			cleanup()
			t.Errorf("PrepareCreateTemp(%q) = nil, want error", badDir)
		}
		if err := mgr.CreateFromContentWithUI("other", badDir, pubKey, []byte("k: v\n"), nil); err == nil {
			t.Errorf("CreateFromContentWithUI(%q) = nil, want error", badDir)
		}
		if _, err := mgr.PrepareEditWithUI("default", badDir, nil); err == nil {
			t.Errorf("PrepareEditWithUI(%q) = nil, want error", badDir)
		}
		if err := mgr.SetKeysWithUI("default", badDir, map[string][]byte{"k": []byte("v")}, pubKey, nil); err == nil {
			t.Errorf("SetKeysWithUI(%q) = nil, want error", badDir)
		}
		if _, err := mgr.ReplaceKeyWithUI("default", badDir, "k", "v", pubKey, nil); err == nil {
			t.Errorf("ReplaceKeyWithUI(%q) = nil, want error", badDir)
		}
		if err := mgr.DeleteKeyWithUI("default", badDir, "k", nil); err == nil {
			t.Errorf("DeleteKeyWithUI(%q) = nil, want error", badDir)
		}
	}
	if _, err := os.Stat(filepath.Join(cwd, "other.enc.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("CreateFromContentWithUI touched CWD! stat err = %v", err)
	}
}
