package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"
)

// testdataDir returns the absolute path to the repo-root testdata/ directory.
func testdataDir(t *testing.T) string {
	t.Helper()
	// This file is at internal/secrets/sops_test.go.
	// The testdata directory is at the repo root: ../../testdata/
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to determine test file path")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "testdata")
}

func TestDecryptSecretsWithUI_Success(t *testing.T) {
	isolateAgeEnv(t)
	td := testdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	encFile := filepath.Join(td, "test-secrets.enc.yaml")

	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	raw, err := DecryptSecretsWithUI(encFile, nil)
	if err != nil {
		t.Fatalf("DecryptSecretsWithUI failed: %v", err)
	}
	defer ClearMapValues(raw)

	expectedKeys := []string{"anthropic_api_key", "openai_api_key", "context7_token"}
	for _, key := range expectedKeys {
		if _, ok := raw[key]; !ok {
			t.Errorf("expected key %q in decrypted secrets, got: %v", key, raw)
		}
	}
	for k, v := range raw {
		if len(v) == 0 {
			t.Errorf("expected non-empty value for key %q", k)
		}
	}
}

func TestLoadSecretsMapWithUI_RelativePath(t *testing.T) {
	isolateAgeEnv(t)
	td := testdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")

	xdgDir := t.TempDir()
	secretsDir := filepath.Join(xdgDir, "aide", "secrets")
	if err := os.MkdirAll(secretsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	encData, err := os.ReadFile(filepath.Join(td, "test-secrets.enc.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "test-secrets.enc.yaml"), encData, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	secrets, err := LoadSecretsMapWithUI("test-secrets.enc.yaml", nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI with relative path failed: %v", err)
	}

	if _, ok := secrets["anthropic_api_key"]; !ok {
		t.Errorf("expected anthropic_api_key in secrets, got: %v", mapKeys(secrets))
	}
}

func TestLoadSecretsMapWithUI_AbsolutePath(t *testing.T) {
	isolateAgeEnv(t)
	td := testdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	encFile := filepath.Join(td, "test-secrets.enc.yaml")

	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	secrets, err := LoadSecretsMapWithUI(encFile, nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI with absolute path failed: %v", err)
	}
	if len(secrets) == 0 {
		t.Error("expected non-empty secrets map")
	}
}

func TestDecryptSecretsWithUI_FileNotFound(t *testing.T) {
	isolateAgeEnv(t)

	if _, err := DecryptSecretsWithUI("", nil); err == nil {
		t.Fatal("expected error for empty path, got nil")
	}

	_, err := DecryptSecretsWithUI("/nonexistent/secrets.enc.yaml", nil)
	if err == nil {
		t.Fatal("expected error for missing file, got nil")
	}
	if !strings.Contains(err.Error(), "/nonexistent/secrets.enc.yaml") {
		t.Errorf("error should contain file path, got: %v", err)
	}
}

func TestDecryptSecretsWithUI_WrongKey_SurfacesDetailedError(t *testing.T) {
	isolateAgeEnv(t)
	td := testdataDir(t)
	encFile := filepath.Join(td, "test-secrets.enc.yaml")

	wrongIdentity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", wrongIdentity.String())

	_, err = DecryptSecretsWithUI(encFile, nil)
	if err == nil {
		t.Fatal("expected error when decrypting with wrong key, got nil")
	}

	errMsg := err.Error()

	// The error should contain the detailed sops UserError output showing
	// per-key failure reasons, not just "0 successful groups required, got 0".
	if strings.Contains(errMsg, "0 successful groups required") {
		t.Errorf("error should surface detailed sops error, not the summary. Got: %s", errMsg)
	}

	// Should contain actual failure detail from the age key decryption.
	if !strings.Contains(errMsg, "FAILED") && !strings.Contains(errMsg, "failed") {
		t.Errorf("error should contain failure details from sops, got: %s", errMsg)
	}

	// Should NOT contain any hardcoded YubiKey message when the identity is not a YubiKey.
	if strings.Contains(errMsg, "YubiKey plugged in") {
		t.Errorf("non-YubiKey decryption error should not mention YubiKey, got: %s", errMsg)
	}

	// Plain non-sops.UserError should pass through sopsErrorDetail unchanged.
	if got := sopsErrorDetail(errors.New("plain failure")); got != "plain failure" {
		t.Errorf("sopsErrorDetail(plain) = %q, want %q", got, "plain failure")
	}
}

func TestDecryptSecretsWithUI_NonSopsAndCorruptFiles(t *testing.T) {
	isolateAgeEnv(t)
	td := testdataDir(t)
	t.Setenv("SOPS_AGE_KEY_FILE", filepath.Join(td, "age-key.txt"))

	tmpDir := t.TempDir()
	plainFile := filepath.Join(tmpDir, "plain.enc.yaml")
	if err := os.WriteFile(plainFile, []byte("key:\n  nested: value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptSecretsWithUI(plainFile, nil); err == nil {
		t.Fatal("expected error for non-sops YAML file, got nil")
	}

	badFile := filepath.Join(tmpDir, "bad.enc.yaml")
	if err := os.WriteFile(badFile, []byte("this is not valid sops yaml at all!!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := DecryptSecretsWithUI(badFile, nil); err == nil {
		t.Fatal("expected error for corrupted file, got nil")
	}
}

func TestDecryptSecretsWithUI_ScalarTypes(t *testing.T) {
	isolateAgeEnv(t)
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate age key: %v", err)
	}
	pubKey := identity.Recipient().String()
	t.Setenv("SOPS_AGE_KEY", identity.String())

	tmpDir := t.TempDir()
	mgr := NewManager(tmpDir, tmpDir)
	content := []byte("int_val: 42\nbool_val: true\nfloat_val: 3.14\nnil_val: ~\nstr_val: hello\n")
	if err := mgr.CreateFromContentWithUI("scalars", tmpDir, pubKey, content, nil); err != nil {
		t.Fatalf("CreateFromContentWithUI failed: %v", err)
	}

	encFile := filepath.Join(tmpDir, "scalars.enc.yaml")
	secrets, err := LoadSecretsMapWithUI(encFile, nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI failed: %v", err)
	}

	if secrets["int_val"] != "42" {
		t.Errorf("int_val = %q, want %q", secrets["int_val"], "42")
	}
	if secrets["bool_val"] != "true" {
		t.Errorf("bool_val = %q, want %q", secrets["bool_val"], "true")
	}
	if secrets["float_val"] != "3.14" {
		t.Errorf("float_val = %q, want %q", secrets["float_val"], "3.14")
	}
	if secrets["nil_val"] != "" {
		t.Errorf("nil_val = %q, want empty string", secrets["nil_val"])
	}
	if secrets["str_val"] != "hello" {
		t.Errorf("str_val = %q, want %q", secrets["str_val"], "hello")
	}
}

func TestDecryptSecretsWithUI_NestedMapAndListRejected(t *testing.T) {
	isolateAgeEnv(t)
	identity, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatalf("failed to generate age key: %v", err)
	}
	pubKey := identity.Recipient().String()
	t.Setenv("SOPS_AGE_KEY", identity.String())

	tmpDir := t.TempDir()
	mgr := NewManager(tmpDir, tmpDir)

	// CreateFromContentWithUI rejects nested map and list YAML prior to encryption.
	if err := mgr.CreateFromContentWithUI("nested-create", tmpDir, pubKey, []byte("nested:\n  child: deep\n"), nil); err == nil {
		t.Fatal("expected CreateFromContentWithUI to reject nested map")
	}
	if err := mgr.CreateFromContentWithUI("list-create", tmpDir, pubKey, []byte("items:\n  - a\n  - b\n"), nil); err == nil {
		t.Fatal("expected CreateFromContentWithUI to reject list value")
	}

	// An externally SOPS-encrypted file containing a nested map or list must also
	// be rejected on decryption via DecryptSecretsWithUI / LoadSecretsMapWithUI.
	for name, body := range map[string]string{
		"nested": "flat_key: value\nnested:\n  child: deep\n",
		"list":   "flat_key: value\nitems:\n  - one\n  - two\n",
	} {
		encrypted, err := encryptWithAgeUI([]byte(body), pubKey, nil)
		if err != nil {
			t.Fatalf("encryptWithAgeUI(%s) failed: %v", name, err)
		}
		encFile := filepath.Join(tmpDir, name+".enc.yaml")
		if err := os.WriteFile(encFile, encrypted, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadSecretsMapWithUI(encFile, nil); err == nil || !strings.Contains(err.Error(), "non-string value") {
			t.Errorf("LoadSecretsMapWithUI(%s) = %v, want non-string value error", name, err)
		}
	}

	if _, err := parseFlatSecretsYAML([]byte("[not: valid: yaml: {{{")); err == nil {
		t.Error("expected parseFlatSecretsYAML to reject malformed YAML")
	}
}

// mapKeys returns the keys of a map for diagnostic output.
func mapKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func TestResolveSecretsPath(t *testing.T) {
	t.Run("absolute path", func(t *testing.T) {
		got, err := resolveSecretsPath("/absolute/path/secrets.enc.yaml")
		if err != nil {
			t.Fatalf("resolveSecretsPath() error = %v", err)
		}
		if got != "/absolute/path/secrets.enc.yaml" {
			t.Errorf("resolveSecretsPath() = %q, want absolute path unchanged", got)
		}
	})

	t.Run("relative path with XDG", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/custom/config")
		got, err := resolveSecretsPath("work.enc.yaml")
		if err != nil {
			t.Fatalf("resolveSecretsPath() error = %v", err)
		}
		want := "/custom/config/aide/secrets/work.enc.yaml"
		if got != want {
			t.Errorf("resolveSecretsPath() = %q, want %q", got, want)
		}
	})

	t.Run("absolute XDG_CONFIG_HOME with unset HOME", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("XDG_CONFIG_HOME", "/custom/xdg")
		got, err := resolveSecretsPath("work.enc.yaml")
		if err != nil {
			t.Fatalf("resolveSecretsPath() error = %v", err)
		}
		want := "/custom/xdg/aide/secrets/work.enc.yaml"
		if got != want {
			t.Errorf("resolveSecretsPath() = %q, want %q", got, want)
		}
	})

	t.Run("relative path without XDG", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		got, err := resolveSecretsPath("personal.enc.yaml")
		if err != nil {
			t.Fatalf("resolveSecretsPath() error = %v", err)
		}
		if !strings.HasSuffix(got, ".config/aide/secrets/personal.enc.yaml") {
			t.Errorf("resolveSecretsPath() = %q, want suffix .config/aide/secrets/personal.enc.yaml", got)
		}
	})

	t.Run("relative XDG_CONFIG_HOME is ignored", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "rel/config")
		want := filepath.Join(home, ".config", "aide", "secrets", "work.enc.yaml")
		got, err := resolveSecretsPath("work.enc.yaml")
		if err != nil {
			t.Fatalf("resolveSecretsPath() error = %v", err)
		}
		if got != want {
			t.Errorf("resolveSecretsPath() = %q, want %q", got, want)
		}
	})

	t.Run("fail closed when config home cannot be determined", func(t *testing.T) {
		for _, cfgHome := range []string{"", "relative/config", "."} {
			got, err := resolveSecretsPathFrom("work.enc.yaml", cfgHome)
			if err == nil {
				t.Fatalf("resolveSecretsPathFrom(%q) expected error, got path %q", cfgHome, got)
			}
			if strings.Contains(got, "~") {
				t.Errorf("must not fall back to ~, got %q", got)
			}
		}
	})
}
