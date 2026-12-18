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

func TestGuard_GitIntegration_Metadata(t *testing.T) {
	g := guards.GitIntegrationGuard()
	if g.Name() != "git-integration" {
		t.Errorf("expected Name() = %q, got %q", "git-integration", g.Name())
	}
	if g.Type() != "always" {
		t.Errorf("expected Type() = %q, got %q", "always", g.Type())
	}
	if g.Description() == "" {
		t.Error("expected non-empty Description()")
	}
}

func resolveSymlinkOrSelf(p string) string {
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return p
	}
	return resolved
}

func TestGuard_GitIntegration_WellKnownPaths(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home, ProjectRoot: "/project"}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	expectedPaths := []string{
		resolveSymlinkOrSelf(filepath.Join(home, ".gitconfig")),
		resolveSymlinkOrSelf(filepath.Join(home, ".config", "git", "config")),
		resolveSymlinkOrSelf(filepath.Join(home, ".config", "git", "ignore")),
		resolveSymlinkOrSelf(filepath.Join(home, ".config", "git", "attributes")),
		resolveSymlinkOrSelf(filepath.Join(home, ".gitignore")),
	}
	for _, p := range expectedPaths {
		if !strings.Contains(output, `"`+p+`"`) {
			t.Errorf("expected output to contain path %q", p)
		}
	}

	if !strings.Contains(output, "file-read*") {
		t.Error("expected file-read* rule")
	}
	if strings.Contains(output, "file-write*") {
		t.Error("git config paths should be read-only")
	}
}

// TestGuard_GitIntegration_PopulatesReadableForLandlock pins the cross-platform
// grant: the git config files must appear in result.Readable, not only in the
// Seatbelt Rules s-expression. The Linux Landlock backend reads the structured
// Readable field; if the guard populated only Rules, git inside the sandbox
// would fail to read ~/.gitconfig with EACCES.
func TestGuard_GitIntegration_PopulatesReadableForLandlock(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home, ProjectRoot: "/project"}
	result := g.Rules(ctx)

	want := resolveSymlinkOrSelf(filepath.Join(home, ".gitconfig"))
	if !slices.Contains(result.Readable, want) {
		t.Errorf("expected %q in result.Readable (Landlock read grant); got %v", want, result.Readable)
	}
	// Read-only grant must not leak into Writable.
	if slices.Contains(result.Writable, want) {
		t.Errorf("git config must be read-only, not in Writable: %v", result.Writable)
	}
}

func TestGuard_GitIntegration_CustomExcludes(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\texcludesFile = ~/custom-ignores\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	customPath := resolveSymlinkOrSelf(filepath.Join(home, "custom-ignores"))
	if !strings.Contains(output, `"`+customPath+`"`) {
		t.Errorf("expected custom excludesFile path %q in output", customPath)
	}
}

func TestGuard_GitIntegration_EnvOverride(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	customConfig := filepath.Join(home, "custom-gitconfig")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(customConfig, []byte("[user]\n\tname = Custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{
		HomeDir: home,
		Env:     []string{"GIT_CONFIG_GLOBAL=" + customConfig},
	}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if !strings.Contains(output, `"`+resolveSymlinkOrSelf(customConfig)+`"`) {
		t.Errorf("expected GIT_CONFIG_GLOBAL path %q in output", customConfig)
	}
	if len(result.Overrides) == 0 {
		t.Error("expected override for GIT_CONFIG_GLOBAL")
	}
}

func TestGuard_GitIntegration_InvalidEnvOverrideNotReportedAndSkipped(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\tname = Default\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	result := g.Rules(&seatbelt.Context{
		HomeDir: home,
		Env:     []string{"GIT_CONFIG_GLOBAL=/etc/passwd"},
	})

	for _, ov := range result.Overrides {
		if ov.EnvVar == "GIT_CONFIG_GLOBAL" {
			t.Errorf("rejected GIT_CONFIG_GLOBAL must not appear in Overrides: %+v", result.Overrides)
		}
	}
	hasSkipped := false
	for _, s := range result.Skipped {
		if strings.Contains(s, "GIT_CONFIG_GLOBAL") && strings.Contains(s, "/etc/passwd") {
			hasSkipped = true
			break
		}
	}
	if !hasSkipped {
		t.Errorf("expected rejected GIT_CONFIG_GLOBAL warning in Skipped, got %v", result.Skipped)
	}
	for _, s := range result.Skipped {
		if strings.Contains(s, "no global gitconfig found") {
			t.Errorf("benign warning should not be forwarded to Skipped: %v", result.Skipped)
		}
	}
}

func TestGuard_GitIntegration_GPGSigning(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home, ProjectRoot: "/project"}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	// Should have GPG read-write access
	if !strings.Contains(output, ".gnupg") {
		t.Error("expected .gnupg path in rules when gpgsign is enabled")
	}
	if !strings.Contains(output, "file-write*") {
		t.Error("expected file-write* for .gnupg (GPG needs write access)")
	}
	// Should have GPG agent socket
	if !strings.Contains(output, "S.gpg-agent") {
		t.Error("expected GPG agent socket rule")
	}
}

func TestGuard_GitIntegration_GNUPGHomeValidation(t *testing.T) {
	setupHome := func(t *testing.T) (string, string) {
		t.Helper()
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return tmp, home
	}

	assertFallbackToDefaultGNUPG := func(t *testing.T, res seatbelt.GuardResult, home string, forbidden ...string) {
		t.Helper()
		output := renderTestRules(res.Rules)
		defaultDir := resolveSymlinkOrSelf(filepath.Join(home, ".gnupg"))
		if !slices.Contains(res.Writable, defaultDir) {
			t.Errorf("expected fallback default %q in Writable; got %v", defaultDir, res.Writable)
		}
		if !strings.Contains(output, `(subpath "`+defaultDir+`")`) {
			t.Errorf("expected fallback default subpath %q in Rules:\n%s", defaultDir, output)
		}
		if !strings.Contains(output, filepath.Join(defaultDir, "S.gpg-agent")) {
			t.Errorf("expected fallback default S.gpg-agent in Rules:\n%s", output)
		}
		for _, bad := range forbidden {
			if strings.Contains(output, bad) {
				t.Errorf("forbidden path %q leaked into Rules:\n%s", bad, output)
			}
			for _, w := range res.Writable {
				if strings.Contains(w, bad) {
					t.Errorf("forbidden path %q leaked into Writable: %v", bad, res.Writable)
				}
			}
		}
		if len(res.Skipped) == 0 {
			t.Error("expected warning in Skipped for rejected GNUPGHOME")
		}
	}

	t.Run("valid custom GNUPGHOME inside HOME", func(t *testing.T) {
		_, home := setupHome(t)
		customDir := filepath.Join(home, "custom-gnupg")
		if err := os.MkdirAll(customDir, 0o700); err != nil {
			t.Fatal(err)
		}
		ctx := &seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=~/custom-gnupg"},
		}
		res := guards.GitIntegrationGuard().Rules(ctx)
		output := renderTestRules(res.Rules)

		resolvedCustom := resolveSymlinkOrSelf(customDir)
		if !slices.Contains(res.Writable, resolvedCustom) {
			t.Errorf("expected %q in Writable; got %v", resolvedCustom, res.Writable)
		}
		if !strings.Contains(output, `(subpath "`+resolvedCustom+`")`) {
			t.Errorf("expected custom subpath %q in Rules:\n%s", resolvedCustom, output)
		}
		if !strings.Contains(output, filepath.Join(resolvedCustom, "S.gpg-agent")) {
			t.Errorf("expected custom S.gpg-agent in Rules:\n%s", output)
		}
		if len(res.Skipped) != 0 {
			t.Errorf("unexpected Skipped warnings: %v", res.Skipped)
		}
	})

	t.Run("GNUPGHOME outside HOME (/etc) rejected", func(t *testing.T) {
		_, home := setupHome(t)
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=/etc"},
		})
		assertFallbackToDefaultGNUPG(t, res, home, `"/etc"`, "/etc/S.gpg-agent", "/private/etc")
	})

	t.Run("GNUPGHOME parent traversal (~/../outside) rejected", func(t *testing.T) {
		tmp, home := setupHome(t)
		outside := filepath.Join(tmp, "outside")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=~/../outside"},
		})
		assertFallbackToDefaultGNUPG(t, res, home, "outside")
	})

	t.Run("GNUPGHOME symlink inside HOME pointing outside HOME rejected", func(t *testing.T) {
		tmp, home := setupHome(t)
		outside := filepath.Join(tmp, "outside-gpg")
		if err := os.MkdirAll(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(home, "gpg-link")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=" + link},
		})
		assertFallbackToDefaultGNUPG(t, res, home, "outside-gpg", "gpg-link")
	})

	t.Run("relative GNUPGHOME rejected", func(t *testing.T) {
		_, home := setupHome(t)
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=relative/gnupg"},
		})
		assertFallbackToDefaultGNUPG(t, res, home, "relative/gnupg")
	})

	t.Run("control-char GNUPGHOME rejected", func(t *testing.T) {
		_, home := setupHome(t)
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=~/gpg\n(allow default)"},
		})
		assertFallbackToDefaultGNUPG(t, res, home, "(allow default)")
	})

	t.Run("GNUPGHOME equal to HOME rejected", func(t *testing.T) {
		_, home := setupHome(t)
		for _, val := range []string{"~", home} {
			res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
				HomeDir: home,
				Env:     []string{"GNUPGHOME=" + val},
			})
			assertFallbackToDefaultGNUPG(t, res, home)
			resolvedHome := resolveSymlinkOrSelf(home)
			if slices.Contains(res.Writable, resolvedHome) {
				t.Errorf("GNUPGHOME=%q must not grant RW to HOME itself: %v", val, res.Writable)
			}
			if strings.Contains(renderTestRules(res.Rules), `(subpath "`+resolvedHome+`")`) {
				t.Errorf("GNUPGHOME=%q must not emit subpath for HOME itself", val)
			}
		}
	})

	t.Run("default ~/.gnupg symlink to HOME skipped", func(t *testing.T) {
		_, home := setupHome(t)
		if err := os.Symlink(home, filepath.Join(home, ".gnupg")); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		if len(res.Writable) != 0 {
			t.Errorf("expected no Writable grant when ~/.gnupg links to HOME, got %v", res.Writable)
		}
		rendered := renderTestRules(res.Rules)
		if strings.Contains(rendered, "file-write*") || strings.Contains(rendered, "S.gpg-agent") {
			t.Errorf("must not emit GPG write or socket rule when ~/.gnupg links to HOME:\n%s", rendered)
		}
		if len(res.Skipped) == 0 {
			t.Error("expected warning in Skipped when ~/.gnupg links to HOME")
		}
	})

	t.Run("default ~/.gnupg symlink outside HOME skipped", func(t *testing.T) {
		tmp, home := setupHome(t)
		outside := filepath.Join(tmp, "outside-gnupg")
		if err := os.MkdirAll(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(home, ".gnupg")); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		if len(res.Writable) != 0 {
			t.Errorf("expected no Writable grant when ~/.gnupg links outside HOME, got %v", res.Writable)
		}
		rendered := renderTestRules(res.Rules)
		if strings.Contains(rendered, "file-write*") || strings.Contains(rendered, "outside-gnupg") || strings.Contains(rendered, "S.gpg-agent") {
			t.Errorf("must not emit GPG rules when ~/.gnupg links outside HOME:\n%s", rendered)
		}
		if len(res.Skipped) == 0 {
			t.Error("expected warning in Skipped when ~/.gnupg links outside HOME")
		}
	})

	t.Run("rejected GNUPGHOME does not fall back to unsafe ~/.gnupg symlink", func(t *testing.T) {
		tmp, home := setupHome(t)
		outside := filepath.Join(tmp, "outside-fallback")
		if err := os.MkdirAll(outside, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(home, ".gnupg")); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
			HomeDir: home,
			Env:     []string{"GNUPGHOME=/etc"},
		})
		if len(res.Writable) != 0 {
			t.Errorf("expected no Writable grant when both GNUPGHOME and ~/.gnupg are unsafe, got %v", res.Writable)
		}
		rendered := renderTestRules(res.Rules)
		if strings.Contains(rendered, "file-write*") || strings.Contains(rendered, "outside-fallback") || strings.Contains(rendered, "S.gpg-agent") {
			t.Errorf("must not emit GPG rules when fallback ~/.gnupg is unsafe:\n%s", rendered)
		}
	})
}

func TestGuard_GitIntegration_NoGPGWhenNotConfigured(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[user]\n\tname = Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if strings.Contains(output, ".gnupg") {
		t.Error("should NOT have .gnupg rules when gpgsign is not enabled")
	}
}

func TestGuard_GitIntegration_SSHSigningKey(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_ed25519_signing")
	if err := os.WriteFile(keyPath, []byte("priv"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath+".pub", []byte("ssh-ed25519 AAAA..."), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = "+keyPath+".pub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	resolvedPriv := resolveSymlinkOrSelf(keyPath)
	resolvedPub := resolveSymlinkOrSelf(keyPath + ".pub")
	if !strings.Contains(output, `"`+resolvedPriv+`"`) {
		t.Errorf("expected private key path %q in rules", resolvedPriv)
	}
	if !strings.Contains(output, `"`+resolvedPub+`"`) {
		t.Errorf("expected .pub path %q in rules", resolvedPub)
	}
	knownHosts := resolveSymlinkOrSelf(filepath.Join(sshDir, "known_hosts"))
	if !strings.Contains(output, knownHosts) {
		t.Errorf("expected known_hosts path %q in rules", knownHosts)
	}
	// known_hosts is read-write (TOFU). The same rule must mention file-write*.
	if !strings.Contains(output, "file-write*") {
		t.Error("expected file-write* on known_hosts")
	}
}

func TestGuard_GitIntegration_SSHSigningKeyPrivatePath(t *testing.T) {
	// user.signingkey can point at the private key directly (without .pub).
	// We must still grant both the private and the .pub sibling.
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(sshDir, "id_ed25519_signing")
	if err := os.WriteFile(keyPath, []byte("priv"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = "+keyPath+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	resolvedPriv := resolveSymlinkOrSelf(keyPath)
	resolvedPub := resolveSymlinkOrSelf(filepath.Dir(keyPath)) + "/" + filepath.Base(keyPath) + ".pub"
	if !strings.Contains(output, `"`+resolvedPriv+`"`) {
		t.Errorf("expected private key path %q in rules", resolvedPriv)
	}
	if !strings.Contains(output, `"`+resolvedPub+`"`) {
		t.Errorf("expected derived .pub path %q in rules", resolvedPub)
	}
}

func TestGuard_GitIntegration_SSHSigningKeyLiteralPubkey(t *testing.T) {
	// user.signingkey = "ssh-ed25519 AAAA…" is the literal pubkey form (no file).
	// No file rule should be emitted; the case is recorded in Skipped.
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = ssh-ed25519 AAAAC3NzaC1lZDI1NTE5\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	// known_hosts rule should still be present.
	if !strings.Contains(output, "known_hosts") {
		t.Error("expected known_hosts rule even with literal pubkey signingkey")
	}
	// But no signing-key allow rule for any literal file path.
	if strings.Contains(output, "id_ed25519") {
		t.Error("literal pubkey form must not produce a signing key file rule")
	}
	// And a Skipped note should explain why.
	hasNote := false
	for _, s := range result.Skipped {
		if strings.Contains(s, "literal pubkey") {
			hasNote = true
		}
	}
	if !hasNote {
		t.Errorf("expected Skipped note about literal pubkey, got %v", result.Skipped)
	}
}

func TestGuard_GitIntegration_SSHSigningKeyEscapesHome(t *testing.T) {
	// T3/T4 defense in depth: even if signingkey somehow resolves outside HOME,
	// refuse to emit a rule for it. Production path (repo-local config blocked)
	// is covered separately; this guards against future regressions.
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = /etc/shadow.pub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if strings.Contains(output, "/etc/shadow") {
		t.Error("signingkey outside HOME must not produce a rule")
	}
	hasNote := false
	for _, s := range result.Skipped {
		if strings.Contains(s, "outside HOME") {
			hasNote = true
		}
	}
	if !hasNote {
		t.Errorf("expected Skipped note about HOME escape, got %v", result.Skipped)
	}
}

func TestGuard_GitIntegration_SSHSigningKeyBrokenSymlinkSkipped(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	brokenKey := filepath.Join(sshDir, "broken_signing_key")
	if err := os.Symlink(filepath.Join(tmp, "nonexistent_target"), brokenKey); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = "+brokenKey+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
	output := renderTestRules(res.Rules)
	if strings.Contains(output, "broken_signing_key") || strings.Contains(output, "nonexistent_target") {
		t.Fatalf("broken symlink signingkey must not appear in Rules:\n%s", output)
	}
	for _, r := range res.Readable {
		if strings.Contains(r, "broken_signing_key") || strings.Contains(r, "nonexistent_target") {
			t.Fatalf("broken symlink signingkey must not appear in Readable: %v", res.Readable)
		}
	}
	hasNote := false
	for _, s := range res.Skipped {
		if strings.Contains(s, "broken symlink") {
			hasNote = true
			break
		}
	}
	if !hasNote {
		t.Errorf("expected Skipped note about broken symlink, got %v", res.Skipped)
	}
}

func TestGuard_GitIntegration_SSHSigningSiblingValidation(t *testing.T) {
	t.Run("pub signingkey with private sibling symlink outside HOME is refused", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		outsideSecret := filepath.Join(tmp, "outside_secret")
		if err := os.WriteFile(outsideSecret, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
		pubPath := filepath.Join(sshDir, "id_ed25519.pub")
		if err := os.WriteFile(pubPath, []byte("ssh-ed25519 AAAA"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outsideSecret, filepath.Join(sshDir, "id_ed25519")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
			"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = ~/.ssh/id_ed25519.pub\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		for _, bad := range []string{"id_ed25519", "outside_secret"} {
			if strings.Contains(output, bad) {
				t.Fatalf("refused key/target %q leaked into Rules:\n%s", bad, output)
			}
			for _, r := range res.Readable {
				if strings.Contains(r, bad) {
					t.Fatalf("refused key/target %q leaked into Readable: %v", bad, res.Readable)
				}
			}
		}
		hasWarning := false
		for _, s := range res.Skipped {
			if strings.Contains(s, "outside HOME") {
				hasWarning = true
				break
			}
		}
		if !hasWarning {
			t.Errorf("expected outside HOME warning in Skipped, got %v", res.Skipped)
		}
	})

	t.Run("pub signingkey with broken symlink private sibling is refused", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		pubPath := filepath.Join(sshDir, "id_ed25519.pub")
		if err := os.WriteFile(pubPath, []byte("ssh-ed25519 AAAA"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(tmp, "missing_priv"), filepath.Join(sshDir, "id_ed25519")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
			"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = ~/.ssh/id_ed25519.pub\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		for _, bad := range []string{"id_ed25519", "missing_priv"} {
			if strings.Contains(output, bad) {
				t.Fatalf("broken sibling key/target %q leaked into Rules:\n%s", bad, output)
			}
			for _, r := range res.Readable {
				if strings.Contains(r, bad) {
					t.Fatalf("broken sibling key/target %q leaked into Readable: %v", bad, res.Readable)
				}
			}
		}
		hasWarning := false
		for _, s := range res.Skipped {
			if strings.Contains(s, "broken symlink") {
				hasWarning = true
				break
			}
		}
		if !hasWarning {
			t.Errorf("expected broken symlink warning in Skipped, got %v", res.Skipped)
		}
	})
}

func TestGuard_GitIntegration_NoSSHRulesWhenFormatNotSSH(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n[gpg]\n\tformat = openpgp\n[user]\n\tsigningkey = ABC123\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	g := guards.GitIntegrationGuard()
	ctx := &seatbelt.Context{HomeDir: home}
	result := g.Rules(ctx)
	output := renderTestRules(result.Rules)

	if strings.Contains(output, "known_hosts") {
		t.Error("known_hosts rule must not appear when gpg.format != ssh")
	}
	if strings.Contains(output, "SSH commit signing key") {
		t.Error("SSH signing section must not appear when gpg.format != ssh")
	}
}

func TestGuard_GitIntegration_NilContext(t *testing.T) {
	g := guards.GitIntegrationGuard()
	result := g.Rules(nil)
	if len(result.Rules) != 0 {
		t.Error("expected no rules for nil context")
	}
}

// Git Credential Manager's config moved here from the retired git-remote guard.
func TestGuard_GitIntegration_GrantsCredentialManagerConfig(t *testing.T) {
	home := t.TempDir()
	gcm := filepath.Join(home, ".config", "git-credential-manager")
	if err := os.MkdirAll(gcm, 0o750); err != nil {
		t.Fatal(err)
	}
	ctx := &seatbelt.Context{HomeDir: home}
	got := guards.GitIntegrationGuard().Rules(ctx)
	if !slices.Contains(got.Readable, gcm) {
		t.Errorf("Readable = %v, want %s", got.Readable, gcm)
	}
}

func TestGuard_GitIntegration_SBPLInjectionPrevented(t *testing.T) {
	t.Run("double quote in excludesFile is safely SBPL-quoted", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		// Craft a value containing an escaped quote that tries to inject an SBPL rule.
		cfg := "[core]\n\texcludesFile = \"~/evil\\\") (allow file-write* (subpath \\\"/\\\")) (literal \\\"x\"\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		if strings.Contains(output, `evil")`) || strings.Contains(output, "\n(allow file-write*") {
			t.Fatalf("crafted quote broke out of SBPL string literal:\n%s", output)
		}
		// The injected quotes must appear escaped inside the single (literal "...") arg.
		if !strings.Contains(output, `evil\") (allow file-write* (subpath \"/\")) (literal \"x"`) {
			t.Fatalf("expected SBPL-escaped quotes in output, got:\n%s", output)
		}
	})

	t.Run("newline in excludesFile is skipped from Rules and Readable", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		// Escaped \n produces a literal newline in the parsed value, or raw \n/\r fails parse.
		cfg := "[core]\n\texcludesFile = \"~/evil\\n(allow file-write* (subpath \\\"/\\\"))\"\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		if strings.Contains(output, "evil") {
			t.Fatalf("newline-containing path must not appear in SBPL output:\n%s", output)
		}
		for _, r := range res.Readable {
			if strings.Contains(r, "evil") {
				t.Fatalf("newline-containing path must not appear in Readable: %v", res.Readable)
			}
		}
	})

	t.Run("symlinked user.signingkey with newline does not emit uncommented allow default", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		sshDir := filepath.Join(home, ".ssh")
		if err := os.MkdirAll(sshDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cleanKey := filepath.Join(sshDir, "id_ed25519_clean")
		if err := os.WriteFile(cleanKey, []byte("priv"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cleanKey+".pub", []byte("ssh-ed25519 AAAA"), 0o644); err != nil {
			t.Fatal(err)
		}
		// Symlink whose name itself contains "\n(allow default)" resolving to a clean key:
		// previously bypassed QuoteSBPL and injected an uncommented line via SectionAllow.
		evilLink := filepath.Join(sshDir, "key\n(allow default)")
		if err := os.Symlink(cleanKey, evilLink); err != nil {
			t.Fatal(err)
		}
		cfg := "[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = \"~/.ssh/key\\n(allow default)\"\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		for _, line := range strings.Split(output, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, ";;") {
				continue
			}
			if strings.Contains(trimmed, "(allow default)") {
				t.Fatalf("emitted uncommented (allow default) line %q in:\n%s", line, output)
			}
		}
		for _, r := range res.Readable {
			if r == cleanKey || r == cleanKey+".pub" {
				t.Fatalf("rejected signingkey must not populate Readable: %v", res.Readable)
			}
		}
	})

	t.Run("newline in HomeDir skips empty HomeSubpath for credential manager", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home\n(allow default)")
		gcm := filepath.Join(home, ".config", "git-credential-manager")
		if err := os.MkdirAll(gcm, 0o750); err != nil {
			t.Fatal(err)
		}
		res := guards.GitIntegrationGuard().Rules(&seatbelt.Context{HomeDir: home})
		output := renderTestRules(res.Rules)
		if strings.Contains(output, "(allow file-read* )") {
			t.Fatalf("empty HomeSubpath must not emit malformed rule:\n%s", output)
		}
		if slices.Contains(res.Readable, gcm) {
			t.Fatalf("empty HomeSubpath must not add %q to Readable: %v", gcm, res.Readable)
		}
	})
}

func TestGuard_GitIntegration_ReadOnlyWorkspaceOmitsSigningWrites(t *testing.T) {
	home := t.TempDir()
	sshKey := filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(sshKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sshKey, []byte("PRIVATE KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitconfig := "[commit]\n\tgpgsign = true\n[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = " + sshKey + "\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(gitconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	got := guards.GitIntegrationGuard().Rules(&seatbelt.Context{
		HomeDir:           home,
		ReadOnlyWorkspace: true,
	})
	if len(got.Writable) != 0 {
		t.Errorf("expected empty Writable in ReadOnlyWorkspace, got %v", got.Writable)
	}
	if slices.Contains(got.Readable, sshKey) {
		t.Errorf("private SSH signing key must not be in Readable in ReadOnlyWorkspace: %v", got.Readable)
	}
	out := renderTestRules(got.Rules)
	if strings.Contains(out, "file-write*") || strings.Contains(out, ".gnupg") || strings.Contains(out, "known_hosts") || strings.Contains(out, "id_ed25519") {
		t.Errorf("expected GPG, known_hosts, and SSH private signing key omitted in ReadOnlyWorkspace:\n%s", out)
	}
}
