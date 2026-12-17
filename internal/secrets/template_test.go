package secrets_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/jskswamy/aide/internal/secrets"
)

func repoTestdataDir(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("unable to determine test file path")
	}
	return filepath.Join(filepath.Dir(thisFile), "..", "..", "testdata")
}

func TestLoadSecretsMapWithUI_EmptyAndNonexistent(t *testing.T) {
	if _, err := secrets.LoadSecretsMapWithUI("", nil); err == nil || !strings.Contains(err.Error(), "store path cannot be empty") {
		t.Fatalf("LoadSecretsMapWithUI(empty) = %v, want empty path error", err)
	}
	if _, err := secrets.LoadSecretsMapWithUI("   ", nil); err == nil || !strings.Contains(err.Error(), "store path cannot be empty") {
		t.Fatalf("LoadSecretsMapWithUI(whitespace) = %v, want empty path error", err)
	}
	if _, err := secrets.LoadSecretsMapWithUI("/nonexistent/secrets.enc.yaml", nil); err == nil || !strings.Contains(err.Error(), "decrypting secrets") {
		t.Fatalf("LoadSecretsMapWithUI(nonexistent) = %v, want decrypting secrets error", err)
	}
}

func TestLoadSecretsMapWithUI_NoKeyAvailable(t *testing.T) {
	td := repoTestdataDir(t)
	encFile := filepath.Join(td, "test-secrets.enc.yaml")

	t.Setenv("PATH", "")
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	_, err := secrets.LoadSecretsMapWithUI(encFile, nil)
	if err == nil {
		t.Fatal("expected error when no age identity is discoverable")
	}
	if !strings.Contains(err.Error(), "decrypting secrets") {
		t.Errorf("expected decrypting secrets error, got: %v", err)
	}
}

func TestLoadSecretsMapWithUI_Success(t *testing.T) {
	td := repoTestdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	encFile := filepath.Join(td, "test-secrets.enc.yaml")
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)

	got, err := secrets.LoadSecretsMapWithUI(encFile, nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI: %v", err)
	}
	if got["anthropic_api_key"] == "" {
		t.Errorf("expected anthropic_api_key to be decrypted, got map: %+v", got)
	}
}

func TestLoadSecretsMapWithUI_RelativeAndExplicit(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("PATH", "")
	t.Setenv("SOPS_AGE_KEY_FILE", "")

	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SOPS_AGE_KEY", id.String())

	secretsDir := filepath.Join(xdg, "aide", "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(secretsDir, "work.enc.yaml")
	prepared, _, _, err := secrets.PrepareKeysWithUI(
		storePath,
		map[string][]byte{"token": []byte("sk-work-123")},
		[]string{id.Recipient().String()},
		secrets.NonTTYClientUI(),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(storePath, prepared, 0o600); err != nil {
		t.Fatal(err)
	}

	gotRel, err := secrets.LoadSecretsMapWithUI("work.enc.yaml", nil)
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI(rel): %v", err)
	}
	if gotRel["token"] != "sk-work-123" {
		t.Errorf("gotRel[token] = %q, want sk-work-123", gotRel["token"])
	}

	gotAbs, err := secrets.LoadSecretsMapWithUI(storePath, secrets.NonTTYClientUI())
	if err != nil {
		t.Fatalf("LoadSecretsMapWithUI(abs): %v", err)
	}
	if gotAbs["token"] != "sk-work-123" {
		t.Errorf("gotAbs[token] = %q, want sk-work-123", gotAbs["token"])
	}
}
