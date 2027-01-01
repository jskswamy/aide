package guards_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/testutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestDevCredentials_DeniesKnownCredFiles(t *testing.T) {
	g := guards.DevCredentialsGuard()

	if g.Type() != "default" {
		t.Errorf("expected type default, got %s", g.Type())
	}

	ctx := &seatbelt.Context{HomeDir: "/Users/testuser"}
	result := g.Rules(ctx)

	// Should have some combination of rules and skipped
	if len(result.Rules) == 0 && len(result.Skipped) == 0 {
		t.Error("expected either rules or skipped entries")
	}

	// Check that known cred paths are attempted
	output := renderTestRules(result.Rules)
	skipped := fmt.Sprintf("%v", result.Skipped)
	combined := output + skipped

	credPaths := []string{
		".config/gh",
		".cargo/credentials",
		".gradle/gradle.properties",
		".m2/settings.xml",
		".local/state/tangled",
	}
	for _, p := range credPaths {
		if !strings.Contains(combined, p) {
			t.Errorf("expected %s to be protected or skipped", p)
		}
	}
}

func TestDevCredentials_GitCredentials(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	credFile := filepath.Join(home, ".git-credentials")
	if err := os.WriteFile(credFile, []byte("https://user:token@github.com"), 0o600); err != nil {
		t.Fatal(err)
	}

	g := guards.DevCredentialsGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, credFile) {
		t.Errorf("expected .git-credentials path %q in deny rules", credFile)
	}
	if !strings.Contains(output, "deny file-read-data") {
		t.Error("expected deny file-read-data rule for .git-credentials")
	}
}

func TestDevCredentials_NilContext(t *testing.T) {
	g := guards.DevCredentialsGuard()
	result := g.Rules(nil)
	if len(result.Rules) != 0 {
		t.Error("expected no rules for nil context")
	}
}

func TestDevCredentials_EmptyHomeDir(t *testing.T) {
	g := guards.DevCredentialsGuard()
	ctx := &seatbelt.Context{HomeDir: ""}
	result := g.Rules(ctx)
	if len(result.Rules) != 0 {
		t.Error("expected no rules for empty HomeDir")
	}
}

func TestDevCredentials_OptOutReadable(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	ghDir := filepath.Join(home, ".config", "gh")
	if err := os.MkdirAll(ghDir, 0o755); err != nil {
		t.Fatal(err)
	}

	g := guards.DevCredentialsGuard()
	// Opt out the gh directory via ExtraReadable
	ctx := &seatbelt.Context{
		HomeDir:       home,
		ExtraReadable: []string{ghDir},
	}
	result := g.Rules(ctx)

	// gh dir should be in Allowed and WriteProtected (read-only), not Protected.
	if !slices.Contains(result.Allowed, ghDir) {
		t.Errorf("expected %s in Allowed, got Allowed=%v", ghDir, result.Allowed)
	}
	if !slices.Contains(result.WriteProtected, ghDir) {
		t.Errorf("expected %s in WriteProtected, got WriteProtected=%v", ghDir, result.WriteProtected)
	}
	if slices.Contains(result.Protected, ghDir) {
		t.Errorf("opt-out path %s should not appear in Protected", ghDir)
	}
	output := renderTestRules(result.Rules)
	if strings.Contains(output, `deny file-read-data (subpath "`+ghDir+`")`) {
		t.Errorf("readable opt-out path %s should not emit read deny:\n%s", ghDir, output)
	}
	if !strings.Contains(output, `deny file-write* (subpath "`+ghDir+`")`) {
		t.Errorf("readable opt-out path %s should emit write deny:\n%s", ghDir, output)
	}
}

func TestDevCredentials_OptOutWritable(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	credFile := filepath.Join(home, ".git-credentials")
	if err := os.WriteFile(credFile, []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}

	g := guards.DevCredentialsGuard()
	ctx := &seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{credFile},
	}
	result := g.Rules(ctx)

	if !slices.Contains(result.Allowed, credFile) {
		t.Errorf("expected %s in Allowed, got Allowed=%v", credFile, result.Allowed)
	}
}

func TestDevCredentials_DirNotFound(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Don't create any credential dirs or files

	g := guards.DevCredentialsGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)

	// All paths should be skipped since nothing exists
	if len(result.Rules) != 0 {
		t.Errorf("expected no deny rules for missing paths, got %d", len(result.Rules))
	}
	if len(result.Skipped) == 0 {
		t.Error("expected skipped entries for missing paths")
	}
}

func TestDevCredentials_DirExistsFileDoesNot(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")

	// Create a dir credential path (.config/gh) but NOT a file credential path (.cargo/credentials.toml)
	ghDir := filepath.Join(home, ".config", "gh")
	if err := os.MkdirAll(ghDir, 0o755); err != nil {
		t.Fatal(err)
	}

	g := guards.DevCredentialsGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)

	// gh dir should be protected
	output := renderTestRules(result.Rules)
	if !strings.Contains(output, ghDir) {
		t.Errorf("expected %s in deny rules", ghDir)
	}

	// .cargo/credentials.toml should be skipped
	cargoFile := filepath.Join(home, ".cargo/credentials.toml")
	skipped := fmt.Sprintf("%v", result.Skipped)
	if !strings.Contains(skipped, cargoFile) {
		t.Errorf("expected %s in skipped, got %v", cargoFile, result.Skipped)
	}
}

func TestDevCredentials_NameAndDescription(t *testing.T) {
	g := guards.DevCredentialsGuard()
	if g.Name() != "dev-credentials" {
		t.Errorf("expected Name() = %q, got %q", "dev-credentials", g.Name())
	}
	if g.Description() == "" {
		t.Error("expected non-empty Description()")
	}
}

func TestDevCredentials_SymlinkedHomeDeniesResolvedTarget(t *testing.T) {
	tmp := t.TempDir()
	realHome := filepath.Join(tmp, "real-home")
	linkHome := filepath.Join(tmp, "link-home")
	ghDir := filepath.Join(realHome, ".config", "gh")
	pypirc := filepath.Join(realHome, ".pypirc")
	if err := os.MkdirAll(ghDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pypirc, []byte("token=secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}

	result := guards.DevCredentialsGuard().Rules(&seatbelt.Context{HomeDir: linkHome})
	output := renderTestRules(result.Rules)

	wantGhReal := seatbelt.ResolveOrSelf(ghDir)
	wantPyReal := seatbelt.ResolveOrSelf(pypirc)
	for _, want := range []string{filepath.Join(linkHome, ".config", "gh"), wantGhReal, filepath.Join(linkHome, ".pypirc"), wantPyReal} {
		if !slices.Contains(result.Protected, want) {
			t.Errorf("Protected missing %q; got %v", want, result.Protected)
		}
		if !strings.Contains(output, want) {
			t.Errorf("rules missing %q; got:\n%s", want, output)
		}
	}
}

func TestDevCredentials_OptOutCanonicalParentAndSubtree(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	realHome := filepath.Join(tmp, "real-home")
	linkHome := filepath.Join(tmp, "link-home")
	ghDir := filepath.Join(realHome, ".config", "gh")
	glabDir := filepath.Join(realHome, ".config", "glab-cli")
	pypirc := filepath.Join(realHome, ".pypirc")
	leafToGlab := filepath.Join(tmp, "leaf-to-glab")
	for _, d := range []string{ghDir, glabDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(pypirc, []byte("token=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(glabDir, leafToGlab); err != nil {
		t.Fatal(err)
	}

	result := guards.DevCredentialsGuard().Rules(&seatbelt.Context{
		HomeDir: realHome,
		ExtraReadable: []string{
			filepath.Join(linkHome, ".config", "gh") + "/",
			filepath.Join(linkHome, ".pypirc"),
			leafToGlab + "/**",
			filepath.Join(realHome, ".config") + "/",
		},
	})
	if !slices.Contains(result.Allowed, ghDir) {
		t.Errorf("expected trailing-slash symlinked-parent opt-out to allow %q; Allowed=%v", ghDir, result.Allowed)
	}
	if !slices.Contains(result.Allowed, pypirc) {
		t.Errorf("expected symlinked-parent opt-out to allow %q; Allowed=%v", pypirc, result.Allowed)
	}
	if !slices.Contains(result.Protected, glabDir) {
		t.Errorf("leaf symlink subtree or parent dir grant must NOT opt out %q; Protected=%v", glabDir, result.Protected)
	}
}

func TestDevCredentials_RefusesOptOutOnLeafSymlinkEntry(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	otherSecret := filepath.Join(tmp, "other-secret")
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherSecret, 0o700); err != nil {
		t.Fatal(err)
	}
	ghLink := filepath.Join(home, ".config", "gh")
	if err := os.Symlink(otherSecret, ghLink); err != nil {
		t.Fatal(err)
	}

	result := guards.DevCredentialsGuard().Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{ghLink},
	})
	if slices.Contains(result.Allowed, ghLink) {
		t.Errorf("leaf symlink credential %q must not appear in Allowed; got %v", ghLink, result.Allowed)
	}
	for _, want := range []string{ghLink, seatbelt.ResolveOrSelf(otherSecret)} {
		if !slices.Contains(result.Protected, want) {
			t.Errorf("Protected missing %q; got %v", want, result.Protected)
		}
	}
}

func TestDevCredentials_DanglingSymlinkAndMissingReadOnlyAndRelativeOptOut(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o700); err != nil {
		t.Fatal(err)
	}
	danglingTarget := filepath.Join(tmp, "future-creds")
	danglingLink := filepath.Join(home, ".git-credentials")
	if err := os.Symlink(danglingTarget, danglingLink); err != nil {
		t.Fatal(err)
	}
	missingGH := filepath.Join(home, ".config", "gh")

	// Relative ".pypirc" must not anchor to cwd via ResolveNearest(".").
	t.Chdir(home)
	pypirc := filepath.Join(home, ".pypirc")
	if err := os.WriteFile(pypirc, []byte("token=1"), 0o600); err != nil {
		t.Fatal(err)
	}

	result := guards.DevCredentialsGuard().Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraReadable: []string{missingGH, danglingLink},
		ExtraWritable: []string{".pypirc"},
	})
	if !slices.Contains(result.Protected, danglingLink) {
		t.Errorf("dangling leaf symlink %q must stay in Protected; got %v", danglingLink, result.Protected)
	}
	if slices.Contains(result.Allowed, danglingLink) {
		t.Errorf("dangling leaf symlink %q must not appear in Allowed; got %v", danglingLink, result.Allowed)
	}
	if !slices.Contains(result.WriteProtected, missingGH) {
		t.Errorf("absent readable_extra target %q must be recorded in WriteProtected; got %v", missingGH, result.WriteProtected)
	}
	if slices.Contains(result.Allowed, missingGH) {
		t.Errorf("absent readable_extra target %q must not appear in Allowed; got %v", missingGH, result.Allowed)
	}
	if slices.Contains(result.Allowed, pypirc) || !slices.Contains(result.Protected, pypirc) {
		t.Errorf("relative opt-out .pypirc must not match %q; Allowed=%v Protected=%v", pypirc, result.Allowed, result.Protected)
	}
}

func TestDevCredentials_TangledStateDenyAndOptOut(t *testing.T) {
	home := testutil.CanonicalTempDir(t)
	tangledStateDir := filepath.Join(home, ".local", "state", "tangled")
	if err := os.MkdirAll(tangledStateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretsFile := filepath.Join(tangledStateDir, "secrets.json")
	if err := os.WriteFile(secretsFile, []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	g := guards.DevCredentialsGuard()

	// Default context denies ~/.local/state/tangled.
	defaultRes := g.Rules(&seatbelt.Context{HomeDir: home})
	if !slices.Contains(defaultRes.Protected, tangledStateDir) {
		t.Errorf("expected %q in Protected, got Protected=%v", tangledStateDir, defaultRes.Protected)
	}
	output := renderTestRules(defaultRes.Rules)
	if !strings.Contains(output, `deny file-read-data (subpath "`+tangledStateDir+`")`) {
		t.Errorf("expected deny file-read-data for %q, got:\n%s", tangledStateDir, output)
	}
	if !strings.Contains(output, `deny file-write* (subpath "`+tangledStateDir+`")`) {
		t.Errorf("expected deny file-write* for %q, got:\n%s", tangledStateDir, output)
	}

	// ExtraWritable opt-out allows ~/.local/state/tangled.
	optOutRes := g.Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{tangledStateDir},
	})
	if !slices.Contains(optOutRes.Allowed, tangledStateDir) {
		t.Errorf("expected %q in Allowed, got Allowed=%v", tangledStateDir, optOutRes.Allowed)
	}
	if slices.Contains(optOutRes.Protected, tangledStateDir) {
		t.Errorf("opt-out path %q should not appear in Protected, got Protected=%v", tangledStateDir, optOutRes.Protected)
	}
}
