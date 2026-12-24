//go:build darwin

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

// Contract tests verify that config fields actually produce rules in the
// rendered seatbelt profile. Catches "parsed but dropped" bugs.

func renderProfileFromConfig(t *testing.T, cfg *config.SandboxPolicy) string {
	t.Helper()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/project", RuntimeDir: "/runtime", HomeDir: home, TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("PolicyFromConfig failed: %v", err)
	}
	sb := &darwinSandbox{}
	profile, err := sb.GenerateProfile(*policy)
	if err != nil {
		t.Fatalf("GenerateProfile failed: %v", err)
	}
	return profile
}

func TestContract_WritableExtraProducesRule(t *testing.T) {
	dir := t.TempDir()
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		WritableExtra: []string{dir},
	})
	if !strings.Contains(profile, dir) {
		t.Error("writable_extra path not found in rendered profile")
	}
	if !strings.Contains(profile, "file-write*") {
		t.Error("expected file-write* rule for writable_extra")
	}
}

func TestContract_ReadableExtraProducesRule(t *testing.T) {
	dir := t.TempDir()
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		ReadableExtra: []string{dir},
	})
	if !strings.Contains(profile, dir) {
		t.Error("readable_extra path not found in rendered profile")
	}
}

func TestContract_DeniedExtraProducesRule(t *testing.T) {
	dir := t.TempDir()
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		DeniedExtra: []string{dir},
	})
	if !strings.Contains(profile, dir) {
		t.Error("denied_extra path not found in rendered profile")
	}
	if !strings.Contains(profile, "deny file-read-data") {
		t.Error("expected deny file-read-data for denied path")
	}
	if !strings.Contains(profile, "deny file-write*") {
		t.Error("expected deny file-write* for denied path")
	}
}

func TestContract_AllowSubprocessFalseProducesDenyFork(t *testing.T) {
	f := false
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		AllowSubprocess: &f,
	})
	if !strings.Contains(profile, "(deny process-fork)") {
		t.Error("allow_subprocess: false should produce deny process-fork")
	}
	if strings.Contains(profile, "(allow process-fork)") {
		t.Error("allow_subprocess: false should NOT produce allow process-fork")
	}
}

func TestContract_AllowSubprocessTrueDefault(t *testing.T) {
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{})
	if !strings.Contains(profile, "(allow process-fork)") {
		t.Error("default policy should have allow process-fork")
	}
}

func TestContract_NetworkModeApplied(t *testing.T) {
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		Network: &config.NetworkPolicy{Mode: "none"},
	})
	if strings.Contains(profile, "(allow network-outbound)") {
		t.Error("network: none should NOT have allow network-outbound")
	}
}

func TestContract_ReadableExtraOptOutsDeny(t *testing.T) {
	// Create a temp project dir with a .env file
	projectDir := t.TempDir()
	envFile := filepath.Join(projectDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=val"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Render with the .env file in readable_extra — the project-secrets guard
	// should skip it instead of denying it.
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	policy, _, err := PolicyFromConfig(&config.SandboxPolicy{
		ReadableExtra: []string{envFile},
	}, Paths{ProjectRoot: projectDir, RuntimeDir: "/runtime", HomeDir: home, TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("PolicyFromConfig failed: %v", err)
	}
	sb := &darwinSandbox{}
	profile, err := sb.GenerateProfile(*policy)
	if err != nil {
		t.Fatalf("GenerateProfile failed: %v", err)
	}

	// readable_extra should emit a read allow line (no deny file-read-data)
	// while keeping writes denied (deny file-write*) on envFile.
	hasReadAllow := false
	hasWriteDeny := false
	for _, line := range strings.Split(profile, "\n") {
		if !strings.Contains(line, envFile) {
			continue
		}
		if strings.Contains(line, "deny file-read-data") {
			t.Errorf("readable_extra path %q should not emit read deny, found: %s", envFile, strings.TrimSpace(line))
		}
		if strings.Contains(line, "deny file-write*") {
			hasWriteDeny = true
		}
		if strings.Contains(line, "allow file-read") {
			hasReadAllow = true
		}
	}
	if !hasReadAllow {
		t.Errorf("readable_extra path %q should emit an allow file-read rule", envFile)
	}
	if !hasWriteDeny {
		t.Errorf("readable_extra path %q should emit deny file-write* (read-only)", envFile)
	}

	// writable_extra should emit an allow rule and no deny rule on envFile.
	wPolicy, _, err := PolicyFromConfig(&config.SandboxPolicy{
		WritableExtra: []string{envFile},
	}, Paths{ProjectRoot: projectDir, RuntimeDir: "/runtime", HomeDir: home, TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("PolicyFromConfig (writable_extra) failed: %v", err)
	}
	wProfile, err := sb.GenerateProfile(*wPolicy)
	if err != nil {
		t.Fatalf("GenerateProfile (writable_extra) failed: %v", err)
	}
	hasWritableAllow := false
	inRWBlock := false
	parenDepth := 0
	litTarget := fmt.Sprintf(`(literal %q)`, envFile)
	subTarget := fmt.Sprintf(`(subpath %q)`, envFile)
	for _, line := range strings.Split(wProfile, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inRWBlock && strings.HasPrefix(trimmed, "(allow file-read* file-write*") {
			inRWBlock = true
			parenDepth = 0
		}
		if inRWBlock {
			if strings.Contains(trimmed, litTarget) || strings.Contains(trimmed, subTarget) {
				hasWritableAllow = true
			}
			parenDepth += strings.Count(trimmed, "(") - strings.Count(trimmed, ")")
			if parenDepth <= 0 {
				inRWBlock = false
			}
		}
		if strings.Contains(line, envFile) && strings.Contains(line, "deny") {
			t.Errorf("writable_extra path %q should emit no deny rules, found: %s", envFile, trimmed)
		}
	}
	if !hasWritableAllow {
		t.Errorf("writable_extra path %q should appear as (literal)/(subpath) inside an (allow file-read* file-write* ...) rule", envFile)
	}
}

func TestContract_ScopedHomeReads(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{})

	// Narrow baseline: filesystem guard provides minimal scoped reads
	for _, dir := range []string{".config/aide", ".cache"} {
		expected := filepath.Join(home, dir)
		if !strings.Contains(profile, expected) {
			t.Errorf("default profile should contain scoped home read for %q", expected)
		}
	}

	// Should NOT contain ~/Documents as a subpath
	docsPath := filepath.Join(home, "Documents")
	if strings.Contains(profile, `(subpath "`+docsPath+`")`) {
		t.Error("default profile should NOT allow reads to ~/Documents")
	}
}

func TestContract_NeverAllowOverridesCapability(t *testing.T) {
	// denied_extra should still deny the path regardless of other config.
	denied := t.TempDir()
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{
		DeniedExtra: []string{denied},
	})
	if !strings.Contains(profile, denied) {
		t.Error("denied_extra should deny the path")
	}
	// Verify it's actually a deny rule, not just any mention
	foundDeny := false
	for _, line := range strings.Split(profile, "\n") {
		if strings.Contains(line, "deny") && strings.Contains(line, denied) {
			foundDeny = true
			break
		}
	}
	if !foundDeny {
		t.Error("denied_extra path should appear as a deny rule in the profile")
	}
}

func TestContract_CrossGuardSafety_NodeToolchain(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{})

	// Node-toolchain write paths (.npm, .yarn, .nvm) should appear as
	// allow rules and must NOT be denied by any deny guard.
	for _, dir := range []string{".npm", ".yarn", ".nvm"} {
		full := filepath.Join(home, dir)
		if !strings.Contains(profile, full) {
			t.Errorf("default profile should contain node-toolchain path %q", full)
		}
		// Check that no deny rule targets this specific path
		denyPattern := `deny file-write* (subpath "` + full + `")`
		if strings.Contains(profile, denyPattern) {
			t.Errorf("node-toolchain path %q should NOT be denied by any guard", full)
		}
	}
}

func TestContract_CrossGuardSafety_NixToolchain(t *testing.T) {
	if _, err := os.Stat("/nix/store"); err != nil {
		t.Skip("/nix/store not found — nix not installed")
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	profile := renderProfileFromConfig(t, &config.SandboxPolicy{})

	// Baseline nix-toolchain grants read-only ~/.nix-profile and denies nix-daemon.
	full := filepath.Join(home, ".nix-profile")
	if !strings.Contains(profile, full) {
		t.Errorf("default profile should contain nix-toolchain path %q", full)
	}
	denyPattern := `deny file-read-data (subpath "` + full + `")`
	if strings.Contains(profile, denyPattern) {
		t.Errorf("nix-toolchain path %q should NOT be denied by any guard", full)
	}
	if !strings.Contains(profile, `(deny network-outbound`) || !strings.Contains(profile, `/nix/var/nix/daemon-socket/socket`) {
		t.Errorf("default profile without nix capability should deny nix-daemon socket")
	}
}

func TestContract_NixCapability_ActivatesGuardAndPreservesFirstRunDirs(t *testing.T) {
	freshHome := t.TempDir()
	projectRoot := filepath.Join(freshHome, "source", "org", "repo")
	if err := os.MkdirAll(projectRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	runtimeDir := t.TempDir()

	_, overrides, _, err := ResolveCapabilitiesWithVariants(
		[]string{"nix"},
		&config.Config{},
		VariantSelectionOptions{
			ProjectRoot:  projectRoot,
			CLIOverrides: map[string][]string{"nix": {"devenv"}},
		},
	)
	if err != nil {
		t.Fatalf("ResolveCapabilitiesWithVariants(nix): %v", err)
	}

	var sbCfg *config.SandboxPolicy
	ApplyOverrides(&sbCfg, overrides)

	policy, _, err := PolicyFromConfig(sbCfg, Paths{
		ProjectRoot: projectRoot,
		RuntimeDir:  runtimeDir,
		HomeDir:     freshHome,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	if !policy.ToSeatbeltContext().AllowNixDaemon {
		t.Error("expected AllowNixDaemon == true when nix capability is enabled")
	}

	sb := &darwinSandbox{}
	profile, err := sb.GenerateProfile(*policy)
	if err != nil {
		t.Fatalf("GenerateProfile: %v", err)
	}

	// Daemon socket must be allowed, not denied.
	if !strings.Contains(profile, `(allow network-outbound`) || !strings.Contains(profile, `/nix/var/nix/daemon-socket/socket`) {
		t.Errorf("expected nix-daemon allow rule in profile:\n%s", profile)
	}
	if strings.Contains(profile, ";; Nix daemon socket (opt-in via nix capability)") {
		t.Errorf("expected no nix-daemon deny section when nix capability is enabled")
	}

	// First-run uncreated dirs with trailing '/' must survive validateAndFilterPaths.
	for _, rel := range []string{".local/state/nix", ".local/share/devenv"} {
		want := filepath.Join(freshHome, rel)
		if !strings.Contains(profile, want) {
			t.Errorf("expected uncreated first-run dir %q in profile", want)
		}
	}

	// Ancestor dirs must appear as literals, never subpaths.
	anc := filepath.Join(freshHome, "source")
	if !strings.Contains(profile, `(literal "`+anc+`")`) {
		t.Errorf("expected ancestor literal %q in profile", anc)
	}
	if strings.Contains(profile, `(subpath "`+anc+`")`) {
		t.Errorf("ancestor %q must not appear as subpath in profile", anc)
	}
}
