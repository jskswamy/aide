package guards_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestProjectSecrets_DeniesEnvFiles(t *testing.T) {
	g := guards.ProjectSecretsGuard()

	if g.Type() != "default" {
		t.Errorf("expected type default, got %s", g.Type())
	}

	projectDir := t.TempDir()
	for _, f := range []struct{ name, content string }{
		{".env", "SECRET=foo"},
		{".env.local", "DB=bar"},
		{".envrc", "export X=1"},
		{"main.go", "package main"},
	} {
		if err := os.WriteFile(filepath.Join(projectDir, f.name), []byte(f.content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	ctx := &seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, ".env\"") {
		t.Error("expected .env to be denied")
	}
	if !strings.Contains(output, ".env.local") {
		t.Error("expected .env.local to be denied")
	}
	if !strings.Contains(output, ".envrc") {
		t.Error("expected .envrc to be denied")
	}
	if strings.Contains(output, "main.go") {
		t.Error("should NOT deny main.go")
	}
}

func TestProjectSecrets_DeniesGitHooksWrites(t *testing.T) {
	g := guards.ProjectSecretsGuard()

	projectDir := t.TempDir()
	gitHooksDir := filepath.Join(projectDir, ".git", "hooks")
	if err := os.MkdirAll(gitHooksDir, 0755); err != nil {
		t.Fatal(err)
	}

	ctx := &seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, "hooks") {
		t.Error("expected .git/hooks write deny")
	}
	if !strings.Contains(output, "deny file-write*") {
		t.Error("expected deny file-write* for hooks")
	}
}

func TestProjectSecrets_SkipsNodeModules(t *testing.T) {
	g := guards.ProjectSecretsGuard()

	projectDir := t.TempDir()
	nmDir := filepath.Join(projectDir, "node_modules", "pkg")
	if err := os.MkdirAll(nmDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nmDir, ".env"), []byte("LEAKED=1"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx := &seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if strings.Contains(output, "node_modules") {
		t.Error("should NOT scan inside node_modules")
	}
}

func TestProjectSecrets_RespectsWritableExtra(t *testing.T) {
	g := guards.ProjectSecretsGuard()

	projectDir := t.TempDir()
	envFile := filepath.Join(projectDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=foo"), 0644); err != nil {
		t.Fatal(err)
	}

	ctx := &seatbelt.Context{
		HomeDir:       "/Users/testuser",
		ProjectRoot:   projectDir,
		ExtraWritable: []string{envFile},
	}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if strings.Contains(output, ".env") {
		t.Error("should NOT deny .env when in ExtraWritable")
	}
}

func TestProjectSecrets_EscapesQuotesAndSkipsNewlineEnvFiles(t *testing.T) {
	g := guards.ProjectSecretsGuard()

	projectDir := t.TempDir()
	quotedEnv := `.env."evil`
	newlineEnv := ".env.\nevil"
	if err := os.WriteFile(filepath.Join(projectDir, quotedEnv), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, newlineEnv), []byte("SECRET=2"), 0o600); err != nil {
		t.Fatal(err)
	}

	result := g.Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, `.env.\"evil`) {
		t.Errorf("expected escaped quote for .env.\"evil in output:\n%s", output)
	}
	if strings.Contains(output, newlineEnv) {
		t.Errorf("newline env filename must be skipped from SBPL output:\n%s", output)
	}
	if len(guards.DenyFile("/tmp/bad\n.env")) != 0 {
		t.Error("DenyFile must return nil for path containing newline")
	}
}

func TestProjectSecrets_PreservesControlCharPathsInProtected(t *testing.T) {
	g := guards.ProjectSecretsGuard()
	projectDir := t.TempDir()

	newlineEnv := filepath.Join(projectDir, ".env.\nevil")
	crEnv := filepath.Join(projectDir, ".env.\revil")
	crSubdir := filepath.Join(projectDir, "sub\rdir")
	crEnvrc := filepath.Join(crSubdir, ".envrc")
	if err := os.MkdirAll(crSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{newlineEnv, crEnv, crEnvrc} {
		if err := os.WriteFile(p, []byte("SECRET=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	result := g.Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	protected := make(map[string]bool, len(result.Protected))
	for _, p := range result.Protected {
		protected[p] = true
	}
	for _, want := range []string{newlineEnv, crEnv, crEnvrc} {
		if !protected[want] {
			t.Errorf("Protected must include %q so Seatbelt profile generation fails closed; got %v", want, result.Protected)
		}
	}
}

func TestProjectSecrets_DeniesSymlinkTarget(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "repo")
	outsideDir := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(projectDir, ".env.example")
	if err := os.Symlink(outsideSecret, link); err != nil {
		t.Fatal(err)
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	output := renderTestRules(result.Rules)
	resolvedTarget := seatbelt.ResolveOrSelf(outsideSecret)

	if !slices.Contains(result.Protected, link) || !slices.Contains(result.Protected, resolvedTarget) {
		t.Errorf("Protected = %v, want both symlink %q and target %q", result.Protected, link, resolvedTarget)
	}
	if !strings.Contains(output, `(literal "`+resolvedTarget+`")`) {
		t.Errorf("expected deny rule for resolved symlink target %q, got:\n%s", resolvedTarget, output)
	}
}

func TestProjectSecrets_CaseInsensitiveEnvMatching(t *testing.T) {
	projectDir := t.TempDir()
	for _, name := range []string{".ENV", ".ENV.UNIQUE", ".Env.local", ".ENVRC", " .env"} {
		if err := os.WriteFile(filepath.Join(projectDir, name), []byte("SECRET=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	output := renderTestRules(result.Rules)

	for _, name := range []string{".ENV", ".ENV.UNIQUE", ".Env.local", ".ENVRC"} {
		if !strings.Contains(output, name+`"`) {
			t.Errorf("expected %q to be denied, got:\n%s", name, output)
		}
	}
	if strings.Contains(output, `" .env"`) || strings.Contains(output, `/ .env"`) {
		t.Errorf("leading-space filename should not be matched via TrimSpace, got:\n%s", output)
	}
}
