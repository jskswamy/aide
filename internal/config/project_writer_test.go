package config

import (
	"github.com/jskswamy/aide/internal/testutil"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/schemas"
	"gopkg.in/yaml.v3"
)

func TestWriteProjectOverride_CreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectConfigFileName)

	po := &ProjectOverride{
		Capabilities: []string{"k8s"},
		Env:          map[string]string{"FOO": "bar"},
	}
	if err := WriteProjectOverride(path, po); err != nil {
		t.Fatalf("WriteProjectOverride() error = %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if strings.Contains(string(data), "\n    ") || !strings.Contains(string(data), "env:\n  FOO: bar\n") {
		t.Errorf("expected 2-space YAML in %s, got:\n%s", path, data)
	}
	var loaded ProjectOverride
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if len(loaded.Capabilities) != 1 || loaded.Capabilities[0] != "k8s" {
		t.Errorf("expected capabilities [k8s], got %v", loaded.Capabilities)
	}
	if loaded.Env["FOO"] != "bar" {
		t.Errorf("expected env FOO=bar, got %v", loaded.Env)
	}
}

func TestWriteProjectOverride_Atomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectConfigFileName)

	po1 := &ProjectOverride{Capabilities: []string{"docker"}}
	if err := WriteProjectOverride(path, po1); err != nil {
		t.Fatalf("initial write error = %v", err)
	}

	po2 := &ProjectOverride{Capabilities: []string{"k8s", "aws"}}
	if err := WriteProjectOverride(path, po2); err != nil {
		t.Fatalf("update write error = %v", err)
	}

	loaded, err := LoadProjectOverrideFile(path)
	if err != nil {
		t.Fatalf("LoadProjectOverrideFile() error = %v", err)
	}
	if len(loaded.Capabilities) != 2 {
		t.Errorf("expected 2 capabilities after update, got %v", loaded.Capabilities)
	}
}

func TestProjectConfigWriteTarget_ExistingFile(t *testing.T) {
	dir := t.TempDir()
	aidePath := filepath.Join(dir, ProjectConfigFileName)
	if err := os.WriteFile(aidePath, []byte("agent: claude\n"), 0644); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(dir, "sub")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	got, err := ProjectConfigWriteTarget(subdir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != aidePath {
		t.Errorf("expected %q, got %q", aidePath, got)
	}
}

func TestProjectConfigWriteTarget_GitRoot(t *testing.T) {
	dir := t.TempDir()
	gitDir := filepath.Join(dir, ".git")
	if err := os.MkdirAll(gitDir, 0755); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(dir, "src", "pkg")
	if err := os.MkdirAll(subdir, 0755); err != nil {
		t.Fatal(err)
	}

	got, err := ProjectConfigWriteTarget(subdir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := filepath.Join(dir, ProjectConfigFileName)
	if got != expected {
		t.Errorf("expected %q (git root), got %q", expected, got)
	}
}

func TestProjectConfigWriteTarget_FallbackToCwd(t *testing.T) {
	dir := t.TempDir()
	got, err := ProjectConfigWriteTarget(dir, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	expected := filepath.Join(dir, ProjectConfigFileName)
	if got != expected {
		t.Errorf("expected %q (cwd fallback), got %q", expected, got)
	}
}

func TestWriteProjectOverrideWithTrust_AutoReTrust(t *testing.T) {
	dir := testutil.CanonicalTempDir(t)
	trustDir := t.TempDir()
	store := trust.NewStore(trustDir)

	path := filepath.Join(dir, ProjectConfigFileName)

	// Write initial content and trust it.
	po1 := &ProjectOverride{Capabilities: []string{"go"}}
	if err := WriteProjectOverride(path, po1); err != nil {
		t.Fatalf("initial write error: %v", err)
	}
	content1, _ := os.ReadFile(path)
	if err := store.Trust(path, content1); err != nil {
		t.Fatalf("trust error: %v", err)
	}
	if store.Check(path, content1) != trust.Trusted {
		t.Fatal("should be trusted before modification")
	}

	// Write new content via trust-aware writer.
	po2 := &ProjectOverride{Capabilities: []string{"go", "docker"}}
	if err := WriteProjectOverrideWithTrust(path, po2, store); err != nil {
		t.Fatalf("trust-aware write error: %v", err)
	}

	// New content should be auto-re-trusted.
	content2, _ := os.ReadFile(path)
	if store.Check(path, content2) != trust.Trusted {
		t.Error("should be auto-re-trusted after aide-initiated modification")
	}
}

func TestWriteProjectOverrideWithTrust_NoAutoReTrustIfExternallyModified(t *testing.T) {
	dir := t.TempDir()
	trustDir := t.TempDir()
	store := trust.NewStore(trustDir)

	path := filepath.Join(dir, ProjectConfigFileName)

	// Write initial content and trust it.
	po1 := &ProjectOverride{Capabilities: []string{"go"}}
	if err := WriteProjectOverride(path, po1); err != nil {
		t.Fatalf("initial write error: %v", err)
	}
	content1, _ := os.ReadFile(path)
	if err := store.Trust(path, content1); err != nil {
		t.Fatalf("trust error: %v", err)
	}

	// Simulate external modification (e.g., git pull changed the file).
	externalContent := []byte("capabilities:\n  - go\n  - aws\n")
	if err := os.WriteFile(path, externalContent, 0644); err != nil {
		t.Fatalf("external write error: %v", err)
	}
	// External content should be untrusted.
	if store.Check(path, externalContent) != trust.Untrusted {
		t.Fatal("externally modified content should be untrusted")
	}

	// Now aide writes via trust-aware writer.
	po2 := &ProjectOverride{Capabilities: []string{"go", "docker"}}
	if err := WriteProjectOverrideWithTrust(path, po2, store); err != nil {
		t.Fatalf("trust-aware write error: %v", err)
	}

	// New content should NOT be auto-re-trusted (pre-modification was untrusted).
	content2, _ := os.ReadFile(path)
	if store.Check(path, content2) != trust.Untrusted {
		t.Error("should NOT be auto-re-trusted when pre-modification content was untrusted")
	}
}

func TestWriteProjectOverrideWithTrust_NewFile(t *testing.T) {
	dir := t.TempDir()
	trustDir := t.TempDir()
	store := trust.NewStore(trustDir)

	path := filepath.Join(dir, ProjectConfigFileName)

	// Write to a path that doesn't exist yet — no prior trust.
	po := &ProjectOverride{Capabilities: []string{"go"}}
	if err := WriteProjectOverrideWithTrust(path, po, store); err != nil {
		t.Fatalf("trust-aware write error: %v", err)
	}

	// New file should NOT be auto-trusted (no prior trust).
	content, _ := os.ReadFile(path)
	if store.Check(path, content) != trust.Untrusted {
		t.Error("new file should not be auto-trusted")
	}
}

func TestWriteProjectOverride_SchemaModelineInjectAndPreserve(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ProjectConfigFileName)

	if err := WriteProjectOverride(path, &ProjectOverride{Agent: "claude", Capabilities: []string{"go"}}); err != nil {
		t.Fatalf("WriteProjectOverride: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wantPrefix := schemas.Modeline(schemas.DefaultURL(schemas.KindProject)) + "\n"
	if !strings.HasPrefix(string(got), wantPrefix) {
		t.Errorf(".aide.yaml missing expected modeline prefix %q:\n%s", wantPrefix, got)
	}

	// Custom modeline must survive even when the first YAML key ("agent") is removed.
	customHeader := "# yaml-language-server: $schema=file:///custom/project.schema.json"
	if err := os.WriteFile(path, []byte(customHeader+"\nagent: claude\ncapabilities:\n  - go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := WriteProjectOverride(path, &ProjectOverride{Capabilities: []string{"go", "docker"}}); err != nil {
		t.Fatalf("WriteProjectOverride (preserve custom): %v", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), customHeader+"\n") {
		t.Errorf("custom modeline lost after first key removal:\n%s", after)
	}
	if strings.Count(string(after), "# yaml-language-server:") != 1 {
		t.Errorf("expected exactly 1 modeline, got:\n%s", after)
	}
}

func TestWriteProjectOverride_RejectsSymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "victim.yaml")
	if err := os.WriteFile(outside, []byte("untouched: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir := t.TempDir()
	link := filepath.Join(repoDir, ProjectConfigFileName)
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}

	if err := WriteProjectOverride(link, &ProjectOverride{Capabilities: []string{"go"}}); err == nil {
		t.Fatal("expected WriteProjectOverride to reject symlinked .aide.yaml")
	}

	store := trust.NewStore(t.TempDir())
	if err := WriteProjectOverrideWithTrust(link, &ProjectOverride{Capabilities: []string{"go"}}, store); err == nil {
		t.Fatal("expected WriteProjectOverrideWithTrust to reject symlinked .aide.yaml")
	}

	got, _ := os.ReadFile(outside)
	if string(got) != "untouched: true\n" {
		t.Fatalf("symlink target was modified: %q", got)
	}
}
