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

func resolveAndCompileTangledProfile(t *testing.T, home, projectRoot, runtimeDir string, envLookup func(string) string) (*Policy, []string, string) {
	t.Helper()
	_, overrides, _, err := ResolveCapabilitiesWithVariants(
		[]string{"tangled"},
		&config.Config{},
		VariantSelectionOptions{ProjectRoot: projectRoot, EnvLookup: envLookup},
	)
	if err != nil {
		t.Fatalf("ResolveCapabilitiesWithVariants(tangled): %v", err)
	}
	var sbCfg *config.SandboxPolicy
	ApplyOverrides(&sbCfg, overrides)
	policy, warnings, err := PolicyFromConfig(sbCfg, Paths{
		ProjectRoot: projectRoot,
		RuntimeDir:  runtimeDir,
		HomeDir:     home,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	sb := &darwinSandbox{}
	profile, err := sb.GenerateProfile(*policy)
	if err != nil {
		t.Fatalf("GenerateProfile: %v", err)
	}
	assertSBPLCompiles(t, profile)
	return policy, warnings, profile
}

func TestContract_TangledCapability_FirstRunAndOptOut(t *testing.T) {
	freshHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(freshHome, "source", "org", "repo")
	if err := os.MkdirAll(projectRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	runtimeDir := t.TempDir()

	t.Setenv("HOME", freshHome)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("TANGLED_CONFIG", "")
	t.Setenv("TANGLED_CONFIG_DIR", "")
	t.Setenv("TANGLED_STATE_DIR", "")
	t.Setenv("TANGLED_CACHE_DIR", "")

	// 1. Uncreated default XDG dirs must survive validateAndFilterPaths with zero
	// "skipped: ... (not found)" warnings and emit Seatbelt RO/RW subpath rules.
	policy, warnings, profile := resolveAndCompileTangledProfile(t, freshHome, projectRoot, runtimeDir, nil)
	for _, w := range warnings {
		if strings.Contains(w, "tangled") && strings.Contains(w, "not found") {
			t.Errorf("unexpected not-found warning for uncreated tangled dir: %q", w)
		}
	}

	cfgDir := filepath.Join(freshHome, ".config", "tangled")
	stateDir := filepath.Join(freshHome, ".local", "state", "tangled")
	cacheDir := filepath.Join(freshHome, ".cache", "tangled")
	for _, dir := range []string{cfgDir, stateDir, cacheDir} {
		if !strings.Contains(profile, `(subpath "`+dir+`")`) {
			t.Errorf("expected subpath rule for %q in profile", dir)
		}
	}

	gps := DeriveGrantedPathSet(*policy)
	if !containsPath(gps.Readable, cfgDir) {
		t.Errorf("Readable missing %q: %v", cfgDir, gps.Readable)
	}
	if containsPath(gps.Writable, cfgDir) {
		t.Errorf("config dir %q must be Readable only, not Writable: %v", cfgDir, gps.Writable)
	}
	for _, w := range []string{stateDir, cacheDir} {
		if !containsPath(gps.Writable, w) {
			t.Errorf("Writable missing %q: %v", w, gps.Writable)
		}
	}

	// 2. Existing ~/.local/state/tangled/secrets.json is denied when tangled is NOT
	// enabled, and opted out as writable when tangled IS enabled.
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatal(err)
	}
	secretsFile := filepath.Join(stateDir, "secrets.json")
	if err := os.WriteFile(secretsFile, []byte(`{"token":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	sb := &darwinSandbox{}
	noTangledPolicy, _, err := PolicyFromConfig(&config.SandboxPolicy{}, Paths{
		ProjectRoot: projectRoot,
		RuntimeDir:  runtimeDir,
		HomeDir:     freshHome,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig(without tangled): %v", err)
	}
	noTangledProfile, err := sb.GenerateProfile(*noTangledPolicy)
	if err != nil {
		t.Fatalf("GenerateProfile(without tangled): %v", err)
	}
	assertSBPLCompiles(t, noTangledProfile)
	if !strings.Contains(noTangledProfile, `deny file-read-data (subpath "`+stateDir+`")`) {
		t.Errorf("expected dev-credentials read deny for %q when tangled is disabled", stateDir)
	}
	if !strings.Contains(noTangledProfile, `deny file-write* (subpath "`+stateDir+`")`) {
		t.Errorf("expected dev-credentials write deny for %q when tangled is disabled", stateDir)
	}
	noTangledGPS := DeriveGrantedPathSet(*noTangledPolicy)
	if !containsPath(noTangledGPS.Denied, stateDir) {
		t.Errorf("Denied missing %q when tangled is disabled: %v", stateDir, noTangledGPS.Denied)
	}
	if containsPath(noTangledGPS.Writable, stateDir) || containsPath(noTangledGPS.Readable, stateDir) {
		t.Errorf("%q must not be Readable or Writable when tangled is disabled", stateDir)
	}

	withTangledProfile, err := sb.GenerateProfile(*policy)
	if err != nil {
		t.Fatalf("GenerateProfile(with tangled): %v", err)
	}
	assertSBPLCompiles(t, withTangledProfile)
	if strings.Contains(withTangledProfile, `deny file-read-data (subpath "`+stateDir+`")`) ||
		strings.Contains(withTangledProfile, `deny file-write* (subpath "`+stateDir+`")`) {
		t.Errorf("dev-credentials must opt out %q when tangled is enabled", stateDir)
	}
	withTangledGPS := DeriveGrantedPathSet(*policy)
	if containsPath(withTangledGPS.Denied, stateDir) {
		t.Errorf("Denied must not contain %q when tangled is enabled: %v", stateDir, withTangledGPS.Denied)
	}
	if !containsPath(withTangledGPS.Writable, stateDir) {
		t.Errorf("Writable missing opted-out %q: %v", stateDir, withTangledGPS.Writable)
	}
}

func TestContract_TangledCapability_CustomOverridesAndHijackRejections(t *testing.T) {
	freshHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(freshHome, "project")
	customCfgDir := filepath.Join(freshHome, "custom-tangled-cfg")
	customStateDir := filepath.Join(freshHome, "custom-tangled-state")
	customCacheDir := filepath.Join(freshHome, "custom-tangled-cache")
	glabDir := filepath.Join(freshHome, ".config", "glab-cli")
	aideShareDir := filepath.Join(freshHome, ".local", "share", "aide")
	for _, d := range []string{projectRoot, customCfgDir, customStateDir, customCacheDir, glabDir, aideShareDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	customCfgFile := filepath.Join(freshHome, "tangled-override.toml")
	projectEnv := filepath.Join(projectRoot, ".env")
	for _, f := range []string{customCfgFile, projectEnv} {
		if err := os.WriteFile(f, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	runtimeDir := t.TempDir()

	t.Setenv("HOME", freshHome)

	// 1. Valid custom XDG/TANGLED_* overrides are granted end-to-end.
	validEnv := func(k string) string {
		switch k {
		case "TANGLED_CONFIG_DIR":
			return customCfgDir
		case "TANGLED_CONFIG":
			return customCfgFile
		case "TANGLED_STATE_DIR":
			return customStateDir
		case "TANGLED_CACHE_DIR":
			return customCacheDir
		}
		return ""
	}
	validPolicy, _, validProfile := resolveAndCompileTangledProfile(t, freshHome, projectRoot, runtimeDir, validEnv)

	for _, p := range []string{customCfgDir, customCfgFile, customStateDir, customCacheDir} {
		if !strings.Contains(validProfile, p) {
			t.Errorf("valid override %q missing from Seatbelt profile", p)
		}
	}
	validGPS := DeriveGrantedPathSet(*validPolicy)
	for _, r := range []string{customCfgDir, customCfgFile} {
		if !containsPath(validGPS.Readable, r) {
			t.Errorf("Readable missing custom override %q: %v", r, validGPS.Readable)
		}
	}
	for _, w := range []string{customStateDir, customCacheDir} {
		if !containsPath(validGPS.Writable, w) {
			t.Errorf("Writable missing custom override %q: %v", w, validGPS.Writable)
		}
	}

	// 2. Hijacked overrides must be rejected and remain protected end-to-end.
	for _, tc := range []struct {
		name string
		env  map[string]string
	}{
		{
			name: "TANGLED_CONFIG hijacked to project .env",
			env:  map[string]string{"TANGLED_CONFIG": projectEnv},
		},
		{
			name: "TANGLED_STATE_DIR hijacked to ~/.config/glab-cli",
			env:  map[string]string{"TANGLED_STATE_DIR": glabDir},
		},
		{
			name: "TANGLED_STATE_DIR hijacked to $HOME/.local/share",
			env:  map[string]string{"TANGLED_STATE_DIR": filepath.Join(freshHome, ".local", "share")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			policy, _, profile := resolveAndCompileTangledProfile(t, freshHome, projectRoot, runtimeDir, getenv)

			gps := DeriveGrantedPathSet(*policy)
			// .env must stay denied by project-secrets.
			if !containsPath(gps.Denied, projectEnv) || containsPath(gps.Readable, projectEnv) || containsPath(gps.Writable, projectEnv) {
				t.Errorf(".env %q must remain denied and ungranted; Denied=%v Readable=%v Writable=%v", projectEnv, gps.Denied, gps.Readable, gps.Writable)
			}
			if !strings.Contains(profile, `deny file-read-data (literal "`+projectEnv+`")`) {
				t.Errorf("Seatbelt profile must still deny .env %q", projectEnv)
			}
			// ~/.config/glab-cli must stay denied by dev-credentials.
			if !containsPath(gps.Denied, glabDir) || containsPath(gps.Writable, glabDir) || containsPath(gps.Readable, glabDir) {
				t.Errorf("glab-cli %q must remain denied and ungranted; Denied=%v Readable=%v Writable=%v", glabDir, gps.Denied, gps.Readable, gps.Writable)
			}
			// $HOME/.local/share and $HOME/.local/share/aide must not be granted.
			localShare := filepath.Join(freshHome, ".local", "share")
			if containsPath(gps.Writable, localShare) || containsPath(gps.Readable, localShare) {
				t.Errorf("$HOME/.local/share must not be granted; Readable=%v Writable=%v", gps.Readable, gps.Writable)
			}
			if !containsPath(gps.WriteDenied, aideShareDir) {
				t.Errorf("aide-control %q must remain WriteDenied: %v", aideShareDir, gps.WriteDenied)
			}
		})
	}
}
