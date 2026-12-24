package guards_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/testutil"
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

func TestProjectSecrets_ExemptsRegularSingleLinkTemplates(t *testing.T) {
	projectDir := t.TempDir()
	templates := []string{".env.example", ".env.sample", ".env.template", ".env.dist"}
	denied := []string{".env", ".env.local", ".env.example.local", ".env.local.example", ".env.dist.bak"}
	for _, name := range append(slices.Clone(templates), denied...) {
		if err := os.WriteFile(filepath.Join(projectDir, name), []byte("X=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Put .ENV.EXAMPLE in its own subdir so case-insensitive APFS does not
	// overwrite the lowercase .env.example entry above.
	upperDir := filepath.Join(projectDir, "upper")
	if err := os.MkdirAll(upperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	upperTemplate := filepath.Join(upperDir, ".ENV.EXAMPLE")
	if err := os.WriteFile(upperTemplate, []byte("X=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	hardDir := filepath.Join(projectDir, "hard")
	if err := os.MkdirAll(hardDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hardLink := filepath.Join(hardDir, ".env.example")
	if err := os.Link(filepath.Join(projectDir, ".env"), hardLink); err != nil {
		t.Fatal(err)
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	output := renderTestRules(result.Rules)

	for _, name := range templates {
		full := filepath.Join(projectDir, name)
		if slices.Contains(result.Protected, full) {
			t.Errorf("template %q must not be in Protected: %v", name, result.Protected)
		}
		if slices.Contains(result.Allowed, full) {
			t.Errorf("template %q must not be in Allowed: %v", name, result.Allowed)
		}
		if !slices.Contains(result.Skipped, full+" (env template)") {
			t.Errorf("template %q missing from Skipped: %v", name, result.Skipped)
		}
	}
	if !slices.Contains(result.Protected, hardLink) {
		t.Errorf("hard-linked template %q must remain in Protected: %v", hardLink, result.Protected)
	}
	if !strings.Contains(output, upperTemplate+`"`) {
		t.Errorf("expected uppercase %q to remain denied, got:\n%s", upperTemplate, output)
	}
	for _, name := range denied {
		if !strings.Contains(output, filepath.Join(projectDir, name)+`"`) {
			t.Errorf("expected %q to remain denied, got:\n%s", name, output)
		}
	}
}

func TestProjectSecrets_OptOutParentCanonicalizationAndNoLeafWidening(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	realRepo := filepath.Join(tmp, "real-repo")
	linkRepo := filepath.Join(tmp, "link-repo")
	if err := os.MkdirAll(realRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatal(err)
	}
	envLocal := filepath.Join(realRepo, ".env.local")
	envSecret := filepath.Join(realRepo, ".env")
	leafLink := filepath.Join(realRepo, "safe-link")
	for _, p := range []string{envLocal, envSecret} {
		if err := os.WriteFile(p, []byte("S=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(envSecret, leafLink); err != nil {
		t.Fatal(err)
	}

	// Symlinked parent in ExtraReadable opts out canonical ProjectRoot file,
	// while leaf symlink and parent dir grant must NOT opt out .env.
	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:       "/Users/testuser",
		ProjectRoot:   realRepo,
		ExtraReadable: []string{filepath.Join(linkRepo, ".env.local"), leafLink, realRepo + "/"},
	})
	if !slices.Contains(result.Allowed, envLocal) {
		t.Errorf("expected symlinked-parent opt-out to allow %q; Allowed=%v", envLocal, result.Allowed)
	}
	if !slices.Contains(result.Protected, envSecret) {
		t.Errorf("leaf symlink or dir grant must NOT opt out %q; Protected=%v", envSecret, result.Protected)
	}

	// Reverse direction: canonical path in ExtraReadable opts out a repo
	// accessed through a symlinked parent directory (matching /tmp/repo).
	realParent := filepath.Join(tmp, "real-parent")
	linkParent := filepath.Join(tmp, "link-parent")
	realNested := filepath.Join(realParent, "repo")
	linkNested := filepath.Join(linkParent, "repo")
	if err := os.MkdirAll(realNested, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realParent, linkParent); err != nil {
		t.Fatal(err)
	}
	nestedRealEnv := filepath.Join(realNested, ".env.local")
	if err := os.WriteFile(nestedRealEnv, []byte("S=2"), 0o600); err != nil {
		t.Fatal(err)
	}
	resRev := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:       "/Users/testuser",
		ProjectRoot:   linkNested,
		ExtraReadable: []string{nestedRealEnv},
	})
	if !slices.Contains(resRev.Allowed, filepath.Join(linkNested, ".env.local")) {
		t.Errorf("expected canonical opt-out to match symlinked-parent ProjectRoot; Allowed=%v", resRev.Allowed)
	}
}

func TestProjectSecrets_ReadableExtraIsReadOnlyAndOverridesTemplate(t *testing.T) {
	projectDir := t.TempDir()
	envSecret := filepath.Join(projectDir, ".env")
	envExample := filepath.Join(projectDir, ".env.example")
	for _, p := range []string{envSecret, envExample} {
		if err := os.WriteFile(p, []byte("X=1"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Control-char non-template file opted in RO must stay in WriteProtected.
	crEnv := filepath.Join(projectDir, ".env.\revil")
	if err := os.WriteFile(crEnv, []byte("X=1"), 0o600); err != nil {
		t.Fatal(err)
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:       "/Users/testuser",
		ProjectRoot:   projectDir,
		ExtraReadable: []string{envSecret, envExample, crEnv},
	})
	output := renderTestRules(result.Rules)

	for _, p := range []string{envSecret, envExample} {
		if !slices.Contains(result.Allowed, p) || !slices.Contains(result.WriteProtected, p) {
			t.Errorf("expected %q in Allowed and WriteProtected; Allowed=%v WriteProtected=%v", p, result.Allowed, result.WriteProtected)
		}
		if strings.Contains(output, `deny file-read-data (literal "`+p+`")`) {
			t.Errorf("%q must not emit read deny:\n%s", p, output)
		}
		if !strings.Contains(output, `deny file-write* (literal "`+p+`")`) {
			t.Errorf("%q must emit write deny:\n%s", p, output)
		}
	}
	if !slices.Contains(result.WriteProtected, crEnv) {
		t.Errorf("control-char path %q must stay in WriteProtected so validation fails closed; got %v", crEnv, result.WriteProtected)
	}
}

func TestProjectSecrets_RefusesOptOutOnLeafSymlinkOrHardLink(t *testing.T) {
	tmp := t.TempDir()
	projectDir := filepath.Join(tmp, "repo")
	outsideDir := filepath.Join(tmp, "outside")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(target, []byte("TOPSECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	symEx := filepath.Join(projectDir, ".env.example")
	if err := os.Symlink(target, symEx); err != nil {
		t.Fatal(err)
	}
	hardDir := filepath.Join(projectDir, "hard")
	if err := os.MkdirAll(hardDir, 0o755); err != nil {
		t.Fatal(err)
	}
	hardEx := filepath.Join(hardDir, ".env.example")
	if err := os.Link(target, hardEx); err != nil {
		t.Fatal(err)
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:       "/Users/testuser",
		ProjectRoot:   projectDir,
		ExtraReadable: []string{symEx},
		ExtraWritable: []string{hardEx},
	})
	for _, p := range []string{symEx, hardEx} {
		if slices.Contains(result.Allowed, p) {
			t.Errorf("leaf symlink or hard-linked %q must not appear in Allowed; got %v", p, result.Allowed)
		}
		if !slices.Contains(result.Protected, p) {
			t.Errorf("leaf symlink or hard-linked %q must remain in Protected; got %v", p, result.Protected)
		}
	}
	if !slices.Contains(result.Protected, seatbelt.ResolveOrSelf(target)) {
		t.Errorf("resolved symlink target %q must remain in Protected; got %v", target, result.Protected)
	}
}

func TestProjectSecrets_SymlinkToDirTargetUsesSubpathDeny(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	projectDir := filepath.Join(tmp, "repo")
	secretDir := filepath.Join(tmp, "secret-dir")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretDir, "api_key"), []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	symEnv := filepath.Join(projectDir, ".env.example")
	if err := os.Symlink(secretDir, symEnv); err != nil {
		t.Fatal(err)
	}

	result := guards.ProjectSecretsGuard().Rules(&seatbelt.Context{
		HomeDir:     "/Users/testuser",
		ProjectRoot: projectDir,
	})
	var rules []string
	for _, r := range result.Rules {
		rules = append(rules, r.String())
	}
	joined := strings.Join(rules, "\n")
	wantRead := `(deny file-read-data (subpath "` + secretDir + `"))`
	wantWrite := `(deny file-write* (subpath "` + secretDir + `"))`
	if !strings.Contains(joined, wantRead) || !strings.Contains(joined, wantWrite) {
		t.Errorf("symlink-to-dir target must emit subpath denies (%q, %q), got:\n%s", wantRead, wantWrite, joined)
	}
}
