package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func boolPtr(b bool) *bool { return &b }

func TestPolicyFromConfig_Nil_ReturnsDefaults(t *testing.T) {
	projectRoot := "/tmp/myproject"
	runtimeDir := "/tmp/aide-12345"
	homeDir := "/home/testuser"
	tempDir := "/tmp"

	policy, _, err := PolicyFromConfig(nil, Paths{ProjectRoot: projectRoot, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: tempDir})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if policy == nil {
		t.Fatal("expected non-nil policy for nil config")
		return
	}

	defaults := DefaultPolicy(Paths{ProjectRoot: projectRoot, RuntimeDir: runtimeDir, TempDir: tempDir}, nil)

	assertSliceEqual(t, policy.Guards, defaults.Guards, "Guards")

	if policy.Network != defaults.Network {
		t.Errorf("expected Network=%q, got %q", defaults.Network, policy.Network)
	}
	if policy.AllowSubprocess != defaults.AllowSubprocess {
		t.Errorf("expected AllowSubprocess=%v, got %v", defaults.AllowSubprocess, policy.AllowSubprocess)
	}
	if policy.CleanEnv != defaults.CleanEnv {
		t.Errorf("expected CleanEnv=%v, got %v", defaults.CleanEnv, policy.CleanEnv)
	}
}

func TestResolveSandboxRef_Disabled(t *testing.T) {
	ref := &config.SandboxRef{Disabled: true}

	_, disabled, err := ResolveSandboxRef(ref, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !disabled {
		t.Error("expected disabled=true for SandboxRef{Disabled: true}")
	}
}

func TestResolveSandboxRef_Nil_DefaultPolicy(t *testing.T) {
	cfg, disabled, err := ResolveSandboxRef(nil, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if disabled {
		t.Error("expected disabled=false for nil ref")
	}
	if cfg != nil {
		t.Error("expected nil config for nil ref (use defaults)")
	}
}

func TestResolveSandboxRef_ProfileNone_Disabled(t *testing.T) {
	ref := &config.SandboxRef{ProfileName: "none"}

	_, disabled, err := ResolveSandboxRef(ref, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !disabled {
		t.Error("expected disabled=true for profile 'none'")
	}
}

func TestResolveSandboxRef_ProfileDefault_DefaultPolicy(t *testing.T) {
	ref := &config.SandboxRef{ProfileName: "default"}

	cfg, disabled, err := ResolveSandboxRef(ref, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if disabled {
		t.Error("expected disabled=false for profile 'default'")
	}
	if cfg != nil {
		t.Error("expected nil config for profile 'default' (use defaults)")
	}
}

func TestResolveSandboxRef_NamedProfile(t *testing.T) {
	sandboxes := map[string]config.SandboxPolicy{
		"strict": {
			Network: &config.NetworkPolicy{Mode: "none"},
		},
	}
	ref := &config.SandboxRef{ProfileName: "strict"}

	cfg, disabled, err := ResolveSandboxRef(ref, sandboxes)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if disabled {
		t.Error("expected disabled=false for named profile")
	}
	if cfg == nil {
		t.Fatal("expected non-nil config for named profile")
		return
	}
	if cfg.Network == nil || cfg.Network.Mode != "none" {
		t.Errorf("expected network mode 'none', got %v", cfg.Network)
	}
}

func TestResolveSandboxRef_UnknownProfile_Error(t *testing.T) {
	ref := &config.SandboxRef{ProfileName: "nonexistent"}

	_, _, err := ResolveSandboxRef(ref, nil)
	if err == nil {
		t.Error("expected error for unknown profile, got nil")
	}
}

func TestResolveSandboxRef_Inline(t *testing.T) {
	ref := &config.SandboxRef{
		Inline: &config.SandboxPolicy{
			Writable: []string{"/custom"},
		},
	}

	cfg, disabled, err := ResolveSandboxRef(ref, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if disabled {
		t.Error("expected disabled=false for inline policy")
	}
	if cfg == nil || len(cfg.Writable) != 1 || cfg.Writable[0] != "/custom" {
		t.Errorf("expected Writable=[/custom], got %v", cfg)
	}
}

func TestPolicyFromConfig_NetworkOverride(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{Mode: "none"},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if policy.Network != NetworkNone {
		t.Errorf("expected Network=%q, got %q", NetworkNone, policy.Network)
	}
}

func TestPolicyFromConfig_AllowSubprocessOverride(t *testing.T) {
	cfg := &config.SandboxPolicy{
		AllowSubprocess: boolPtr(false),
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if policy.AllowSubprocess {
		t.Error("expected AllowSubprocess=false, got true")
	}
}

func TestPolicyFromConfig_CleanEnvOverride(t *testing.T) {
	cfg := &config.SandboxPolicy{
		CleanEnv: boolPtr(true),
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !policy.CleanEnv {
		t.Error("expected CleanEnv=true, got false")
	}
}

func TestPolicyFromConfig_PartialOverride(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{Mode: "none"},
	}

	projectRoot := "/tmp/proj"
	runtimeDir := "/tmp/rt"
	homeDir := "/home/user"
	tempDir := "/tmp"

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: projectRoot, RuntimeDir: runtimeDir, HomeDir: homeDir, TempDir: tempDir})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	defaults := DefaultPolicy(Paths{ProjectRoot: projectRoot, RuntimeDir: runtimeDir, TempDir: tempDir}, nil)

	// Network should be overridden
	if policy.Network != NetworkNone {
		t.Errorf("expected Network=%q, got %q", NetworkNone, policy.Network)
	}

	// Guards should be defaults
	assertSliceEqual(t, policy.Guards, defaults.Guards, "Guards")
	if policy.AllowSubprocess != defaults.AllowSubprocess {
		t.Errorf("expected AllowSubprocess=%v, got %v", defaults.AllowSubprocess, policy.AllowSubprocess)
	}
	if policy.CleanEnv != defaults.CleanEnv {
		t.Errorf("expected CleanEnv=%v, got %v", defaults.CleanEnv, policy.CleanEnv)
	}
}

func TestResolvePaths_InvalidTemplate(t *testing.T) {
	vars := map[string]string{
		"project_root": "/proj",
		"runtime_dir":  "/rt",
		"home":         "/home/user",
		"config_dir":   "/home/user/.config/aide",
	}

	_, err := ResolvePaths([]string{"{{ .nonexistent }}"}, vars)
	if err == nil {
		t.Error("expected error for invalid template variable, got nil")
	}
}

func TestResolvePaths_HomeTemplate(t *testing.T) {
	vars := map[string]string{
		"project_root": "/proj",
		"runtime_dir":  "/rt",
		"home":         "/home/user",
		"config_dir":   "/home/user/.config/aide",
	}

	result, err := ResolvePaths([]string{"{{ .home }}/.local"}, vars)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result) != 1 || result[0] != "/home/user/.local" {
		t.Errorf("expected [/home/user/.local], got %v", result)
	}
}

func TestResolvePaths_ConfigDir(t *testing.T) {
	vars := map[string]string{
		"project_root": "/proj",
		"runtime_dir":  "/rt",
		"home":         "/home/user",
		"config_dir":   "/home/user/.config/aide",
	}

	result, err := ResolvePaths([]string{"{{ .config_dir }}/plugins"}, vars)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(result) != 1 || result[0] != "/home/user/.config/aide/plugins" {
		t.Errorf("expected [/home/user/.config/aide/plugins], got %v", result)
	}
}

func TestValidateSandboxConfig_InvalidNetwork(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{Mode: "foobar"},
	}

	err := ValidateSandboxConfig(cfg)
	if err == nil {
		t.Error("expected validation error for invalid network mode, got nil")
	}
}

func TestValidateSandboxConfig_ValidModes(t *testing.T) {
	validModes := []string{"outbound", "none", "unrestricted", ""}
	for _, mode := range validModes {
		cfg := &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: mode}}
		if err := ValidateSandboxConfig(cfg); err != nil {
			t.Errorf("unexpected error for network mode %q: %v", mode, err)
		}
	}
}

func TestValidateSandboxConfig_Nil(t *testing.T) {
	if err := ValidateSandboxConfig(nil); err != nil {
		t.Errorf("unexpected error for nil config: %v", err)
	}
}

func TestValidateSandboxRef_Disabled(t *testing.T) {
	ref := &config.SandboxRef{Disabled: true}
	if err := ValidateSandboxRef(ref, nil); err != nil {
		t.Errorf("unexpected error for disabled sandbox ref: %v", err)
	}
}

func TestValidateSandboxRef_UnknownProfile(t *testing.T) {
	ref := &config.SandboxRef{ProfileName: "nonexistent"}
	if err := ValidateSandboxRef(ref, nil); err == nil {
		t.Error("expected error for unknown profile, got nil")
	}
}

func TestValidateSandboxRef_KnownProfile(t *testing.T) {
	sandboxes := map[string]config.SandboxPolicy{
		"strict": {Network: &config.NetworkPolicy{Mode: "none"}},
	}
	ref := &config.SandboxRef{ProfileName: "strict"}
	if err := ValidateSandboxRef(ref, sandboxes); err != nil {
		t.Errorf("unexpected error for known profile: %v", err)
	}
}

func TestPolicyFromConfig_DeniedAndDeniedExtra(t *testing.T) {
	homeDir := t.TempDir()
	kubeDir := homeDir + "/.kube"
	if err := os.MkdirAll(kubeDir, 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}

	// DeniedExtra should append to defaults
	cfg := &config.SandboxPolicy{
		DeniedExtra: []string{"~/.kube"},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: homeDir, TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	assertContains(t, policy.ExtraDenied, kubeDir, "ExtraDenied should contain extra entry ~/.kube")

	// Denied override should replace
	cfg2 := &config.SandboxPolicy{
		Denied: []string{"~/.custom_denied_*"},
	}

	policy2, _, err := PolicyFromConfig(cfg2, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(policy2.ExtraDenied) != 1 || policy2.ExtraDenied[0] != "/home/user/.custom_denied_*" {
		t.Errorf("expected ExtraDenied=[/home/user/.custom_denied_*], got %v", policy2.ExtraDenied)
	}

	// Both denied and denied_extra: additive merge (deduplicated)
	cfg3 := &config.SandboxPolicy{
		Denied:      []string{"~/.custom_denied_*"},
		DeniedExtra: []string{"~/.extra_denied_*", "~/.custom_denied_*"},
	}

	policy3, _, err := PolicyFromConfig(cfg3, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	wantDenied := []string{"/home/user/.custom_denied_*", "/home/user/.extra_denied_*"}
	if !slices.Equal(policy3.ExtraDenied, wantDenied) {
		t.Errorf("expected ExtraDenied=%v, got %v", wantDenied, policy3.ExtraDenied)
	}
}

func TestPolicyFromConfig_AdditiveExtraPaths(t *testing.T) {
	homeDir := t.TempDir()
	projDir := filepath.Join(homeDir, "proj")
	extraW := filepath.Join(homeDir, "extra_w")
	baseR := filepath.Join(homeDir, "base_r")
	extraR := filepath.Join(homeDir, "extra_r")
	for _, d := range []string{projDir, extraW, baseR, extraR} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	cfg := &config.SandboxPolicy{
		Writable:      []string{"{{ .project_root }}"},
		WritableExtra: []string{extraW, "{{ .project_root }}"},
		Readable:      []string{baseR},
		ReadableExtra: []string{extraR, baseR},
		Denied:        []string{"~/.ssh/*"},
		DeniedExtra:   []string{"~/.kube/*", "~/.ssh/*"},
	}
	policy, _, err := PolicyFromConfig(cfg, Paths{
		ProjectRoot: projDir,
		RuntimeDir:  filepath.Join(homeDir, "rt"),
		HomeDir:     homeDir,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	if want := []string{projDir, extraW}; !slices.Equal(policy.ExtraWritable, want) {
		t.Errorf("ExtraWritable = %v, want %v", policy.ExtraWritable, want)
	}
	if want := []string{baseR, extraR}; !slices.Equal(policy.ExtraReadable, want) {
		t.Errorf("ExtraReadable = %v, want %v", policy.ExtraReadable, want)
	}
	if want := []string{filepath.Join(homeDir, ".ssh", "*"), filepath.Join(homeDir, ".kube", "*")}; !slices.Equal(policy.ExtraDenied, want) {
		t.Errorf("ExtraDenied = %v, want %v", policy.ExtraDenied, want)
	}
}

func TestPolicyFromConfig_NetworkPorts_Extracted(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			Mode:       "outbound",
			AllowPorts: []int{443, 53},
		},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(policy.AllowPorts) != 2 || policy.AllowPorts[0] != 443 || policy.AllowPorts[1] != 53 {
		t.Errorf("expected AllowPorts=[443, 53], got %v", policy.AllowPorts)
	}

	if policy.DenyPorts != nil {
		t.Errorf("expected DenyPorts=nil, got %v", policy.DenyPorts)
	}
}

func TestValidateSandboxConfig_InvalidPort(t *testing.T) {
	tests := []struct {
		name  string
		ports []int
		field string
	}{
		{"AllowPorts with port 0", []int{443, 0}, "allow_ports"},
		{"AllowPorts with port 70000", []int{70000}, "allow_ports"},
		{"DenyPorts with port 0", []int{0, 53}, "deny_ports"},
		{"DenyPorts with port 70000", []int{70000, 443}, "deny_ports"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var cfg *config.SandboxPolicy
			if tt.field == "allow_ports" {
				cfg = &config.SandboxPolicy{
					Network: &config.NetworkPolicy{Mode: "outbound", AllowPorts: tt.ports},
				}
			} else {
				cfg = &config.SandboxPolicy{
					Network: &config.NetworkPolicy{Mode: "outbound", DenyPorts: tt.ports},
				}
			}
			result := ValidateSandboxConfigDetailed(cfg)
			if len(result.Errors) == 0 {
				t.Errorf("expected validation error for %s with ports %v, got none", tt.field, tt.ports)
			}
		})
	}
}

func TestValidateSandboxConfig_ValidPorts(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			Mode:       "outbound",
			AllowPorts: []int{443, 53},
		},
	}
	result := ValidateSandboxConfigDetailed(cfg)
	if len(result.Errors) != 0 {
		t.Errorf("expected no errors for valid ports, got: %v", result.Errors)
	}
}

func TestValidateSandboxConfig_BothDeniedAndExtra_Warning(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Denied:      []string{"/custom"},
		DeniedExtra: []string{"/extra"},
	}
	result := ValidateSandboxConfigDetailed(cfg)
	if len(result.Warnings) == 0 {
		t.Error("expected warning when both Denied and DeniedExtra are set, got none")
	}
	found := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "denied") && strings.Contains(w, "denied_extra") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected warning about denied + denied_extra, got: %v", result.Warnings)
	}
}

func TestValidateSandboxConfig_BroadWritable_Warning(t *testing.T) {
	tests := []struct {
		name     string
		writable []string
	}{
		{"tilde home", []string{"~"}},
		{"home dir path", []string{"/home/user"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.SandboxPolicy{
				Writable: tt.writable,
			}
			result := ValidateSandboxConfigDetailed(cfg)
			if len(result.Warnings) == 0 {
				t.Errorf("expected warning for broad writable %v, got none", tt.writable)
			}
		})
	}
}

func TestPolicyFromConfig_GlobsNotValidated(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Denied: []string{"~/.ssh/id_*", "~/.config/{foo}"},
	}
	policy, warnings, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(policy.ExtraDenied) != 2 {
		t.Errorf("expected 2 denied paths (globs pass through), got %d", len(policy.ExtraDenied))
	}
	if len(warnings) != 0 {
		t.Errorf("expected no warnings for glob paths, got %v", warnings)
	}
}

// --- Guard resolution tests ---

func TestPolicyFromConfig_GuardsOverridesDefault(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Guards: []string{"project-secrets", "aide-secrets"},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain always guards + listed guards
	for _, g := range guards.AllGuards() {
		if g.Type() == "always" {
			assertContains(t, policy.Guards, g.Name(), "Guards should contain always guard "+g.Name())
		}
	}
	assertContains(t, policy.Guards, "project-secrets", "Guards should contain project-secrets")
	assertContains(t, policy.Guards, "aide-secrets", "Guards should contain aide-secrets")

	// Should NOT contain default guards that weren't listed
	defaults := guards.DefaultGuardNames()
	for _, name := range defaults {
		g, _ := guards.GuardByName(name)
		if g.Type() == "default" && name != "project-secrets" && name != "aide-secrets" {
			for _, gn := range policy.Guards {
				if gn == name {
					t.Errorf("Guards should not contain default guard %q when guards is set", name)
				}
			}
		}
	}
}

func TestPolicyFromConfig_GuardsExtraAdds(t *testing.T) {
	cfg := &config.SandboxPolicy{
		GuardsExtra: []string{"project-secrets"},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Should contain all defaults
	defaults := guards.DefaultGuardNames()
	for _, name := range defaults {
		assertContains(t, policy.Guards, name, "Guards should contain default guard "+name)
	}
}

func TestPolicyFromConfig_UnguardRemoves(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Unguard: []string{"aide-secrets"},
	}

	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	for _, g := range policy.Guards {
		if g == "aide-secrets" {
			t.Error("Guards should not contain aide-secrets after unguard")
		}
	}
}

func TestPolicyFromConfig_UnguardAlways_Error(t *testing.T) {
	for _, guardName := range []string{"base", "aide-control"} {
		cfg := &config.SandboxPolicy{
			Unguard: []string{guardName},
		}

		_, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
		if err == nil {
			t.Errorf("expected error when unguarding always guard %q, got nil", guardName)
		}
		if err != nil && !strings.Contains(err.Error(), "cannot unguard") {
			t.Errorf("expected 'cannot unguard' error for %q, got: %v", guardName, err)
		}
	}

	// Unguarding aide-secrets succeeds, while aide-control still protects secrets.
	pol, _, err := PolicyFromConfig(&config.SandboxPolicy{
		Unguard: []string{"aide-secrets"},
	}, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unguard aide-secrets failed: %v", err)
	}
	gps := DeriveGrantedPathSet(*pol)
	if !slices.Contains(gps.Denied, "/home/user/.config/aide/secrets") {
		t.Errorf("aide-control must still protect secrets even when aide-secrets is unguarded; Denied=%v", gps.Denied)
	}
}

func TestPolicyFromConfig_GuardsAndGuardsExtraWarns(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Guards:      []string{"project-secrets"},
		GuardsExtra: []string{"aide-secrets"},
	}

	_, warnings, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	found := false
	for _, w := range warnings {
		if strings.Contains(w, "guards") && strings.Contains(w, "guards_extra") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected warning about guards + guards_extra, got: %v", warnings)
	}
}

func TestPolicyFromConfig_UnknownGuardName_Error(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Guards: []string{"nonexistent-guard"},
	}

	_, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/tmp/proj", RuntimeDir: "/tmp/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err == nil {
		t.Error("expected error for unknown guard name, got nil")
	}
	if !strings.Contains(err.Error(), "unknown guard name") {
		t.Errorf("expected 'unknown guard name' error, got: %v", err)
	}
}

func TestValidateSandboxConfig_UnknownGuardInValidation(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Guards: []string{"nonexistent"},
	}
	result := ValidateSandboxConfigDetailed(cfg)
	if len(result.Errors) == 0 {
		t.Error("expected validation error for unknown guard name")
	}
}

func TestValidateSandboxConfig_UnguardAlwaysInValidation(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Unguard: []string{"base"},
	}
	result := ValidateSandboxConfigDetailed(cfg)
	if len(result.Errors) == 0 {
		t.Error("expected validation error for unguarding always guard")
	}
}

func TestValidateSandboxConfig_BothGuardsAndGuardsExtra_Warning(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Guards:      []string{"project-secrets"},
		GuardsExtra: []string{"aide-secrets"},
	}
	result := ValidateSandboxConfigDetailed(cfg)
	found := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "guards") && strings.Contains(w, "guards_extra") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected warning about guards + guards_extra, got: %v", result.Warnings)
	}
}

func TestPolicyFromConfig_DuplicateGuardNames(t *testing.T) {
	cfg := &config.SandboxPolicy{Guards: []string{"project-secrets", "project-secrets"}}
	policy, _, err := PolicyFromConfig(cfg, Paths{ProjectRoot: "/proj", RuntimeDir: "/rt", HomeDir: "/home/user", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	count := 0
	for _, g := range policy.Guards {
		if g == "project-secrets" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected project-secrets once after dedup, got %d", count)
	}
}

func TestPolicyFromConfig_EnvAllowDenyAndSubtreePaths(t *testing.T) {
	home := t.TempDir()
	cfg := &config.SandboxPolicy{
		WritableExtra: []string{"~/future-out/"},
		ReadableExtra: []string{"{{ .home }}/future-ro/**"},
		DeniedExtra:   []string{"~/future-deny/**"},
		EnvAllow:      []string{"MY_TOOL_*"},
		EnvDeny:       []string{"SECRET_*"},
	}
	policy, warnings, err := PolicyFromConfig(cfg, Paths{
		ProjectRoot: t.TempDir(),
		RuntimeDir:  t.TempDir(),
		HomeDir:     home,
		TempDir:     "/tmp",
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("subtree patterns should not warn when uncreated: %v", warnings)
	}
	if want := filepath.Join(home, "future-out") + "/"; !slices.Contains(policy.ExtraWritable, want) {
		t.Errorf("ExtraWritable = %v, want %q (trailing slash preserved)", policy.ExtraWritable, want)
	}
	if want := filepath.Join(home, "future-ro") + "/**"; !slices.Contains(policy.ExtraReadable, want) {
		t.Errorf("ExtraReadable = %v, want %q", policy.ExtraReadable, want)
	}
	if want := filepath.Join(home, "future-deny") + "/**"; !slices.Contains(policy.ExtraDenied, want) {
		t.Errorf("ExtraDenied = %v, want %q", policy.ExtraDenied, want)
	}
	if !slices.Equal(policy.EnvAllow, []string{"MY_TOOL_*"}) {
		t.Errorf("EnvAllow = %v", policy.EnvAllow)
	}
	if !slices.Equal(policy.EnvDeny, []string{"SECRET_*"}) {
		t.Errorf("EnvDeny = %v", policy.EnvDeny)
	}
}

func TestValidateSandboxConfigDetailed_EnvAndMidPathDoubleStar(t *testing.T) {
	badPaths := ValidateSandboxConfigDetailed(&config.SandboxPolicy{
		WritableExtra: []string{"~/foo/**/bar"},
		DeniedExtra:   []string{"/etc/**/passwd"},
	})
	if len(badPaths.Errors) != 2 {
		t.Errorf("expected 2 mid-path ** errors, got: %v", badPaths.Errors)
	}

	badEnv := ValidateSandboxConfigDetailed(&config.SandboxPolicy{
		EnvAllow: []string{"*", "bad-key", "SOPS_*", "ANTHROPIC_*", "CLAUDE_CONFIG_DIR"},
		EnvDeny:  []string{"*", "1BAD"},
	})
	if len(badEnv.Errors) != 7 {
		t.Errorf("expected 7 env validation errors, got %d: %v", len(badEnv.Errors), badEnv.Errors)
	}

	good := ValidateSandboxConfigDetailed(&config.SandboxPolicy{
		WritableExtra: []string{"~/out/**", "~/work/**/", "~/dir/"},
		ReadableExtra: []string{"~/ro/*.txt"},
		Allow: []string{
			"mach-lookup",
			"iokit-open",
			"ipc-posix-shm*",
			"sysctl-read",
			"distributed-notification-post",
			"system-socket",
			`network-bind (local unix-socket (subpath "/private/var/folders"))`,
			`network-outbound (remote tcp "localhost:*")`,
		},
		EnvAllow: []string{"MY_TOOL_*", "GOPATH"},
		EnvDeny:  []string{"MY_TOOL_SECRET", "AWS_*"},
	})
	if len(good.Errors) != 0 {
		t.Errorf("expected no errors for valid config, got: %v", good.Errors)
	}
}

func TestValidateSandboxConfigDetailed_RejectsInvalidAllowAndRootDoubleStar(t *testing.T) {
	badAllow := []string{
		"default",
		`default (global-name "x")`,
		"file*",
		"file-read*",
		"process*",
		"process-exec",
		"network*",
		"network",
		"# comment",
		"mach-lookup default",
	}
	res := ValidateSandboxConfigDetailed(&config.SandboxPolicy{
		Allow: badAllow,
	})
	if len(res.Errors) != len(badAllow) {
		t.Errorf("expected %d sandbox.allow errors, got %d: %v", len(badAllow), len(res.Errors), res.Errors)
	}

	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/**", true},
		{"/**/", true},
		{"~/foo/**/bar", true},
		{"/**/**", true},
		{"~/work/**", false},
		{"~/work/**/", false},
		{"/", false},
	} {
		if got := HasMidPathDoubleStar(tc.path); got != tc.want {
			t.Errorf("HasMidPathDoubleStar(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}

	rootGlob := ValidateSandboxConfigDetailed(&config.SandboxPolicy{
		Readable:      []string{"/**"},
		WritableExtra: []string{"/**/"},
	})
	if len(rootGlob.Errors) != 2 {
		t.Errorf("expected 2 errors for bare /** and /**/, got %v", rootGlob.Errors)
	}
}

func TestResolveSandboxRef_ClonesPolicy(t *testing.T) {
	sandboxes := map[string]config.SandboxPolicy{
		"strict": {
			WritableExtra: []string{"~/a"},
			Network:       &config.NetworkPolicy{Mode: "outbound"},
		},
	}
	got, disabled, err := ResolveSandboxRef(&config.SandboxRef{ProfileName: "strict"}, sandboxes)
	if err != nil || disabled || got == nil {
		t.Fatalf("ResolveSandboxRef = (%v, %v, %v)", got, disabled, err)
	}
	got.WritableExtra[0] = "/mutated"
	got.Network.Mode = "unrestricted"
	if sandboxes["strict"].WritableExtra[0] != "~/a" || sandboxes["strict"].Network.Mode != "outbound" {
		t.Errorf("ResolveSandboxRef mutated sandboxes map entry: %+v", sandboxes["strict"])
	}
}

func TestPolicyFromConfig_CustomXDGConfigDir(t *testing.T) {
	home := t.TempDir()
	customXDG := t.TempDir()
	secretsDir := filepath.Join(customXDG, "aide", "secrets")
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", customXDG)

	cfg := &config.SandboxPolicy{
		Denied: []string{"{{ .config_dir }}/secrets"},
	}
	pol, warnings, err := PolicyFromConfig(cfg, Paths{
		ProjectRoot: t.TempDir(),
		RuntimeDir:  t.TempDir(),
		HomeDir:     home,
		TempDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig() error = %v", err)
	}
	if len(warnings) != 0 {
		t.Errorf("unexpected warnings: %v", warnings)
	}
	if !slices.Contains(pol.ExtraDenied, secretsDir) {
		t.Errorf("ExtraDenied = %v, want %q", pol.ExtraDenied, secretsDir)
	}

	// Relative XDG_CONFIG_HOME must be ignored per XDG spec, falling back to $HOME/.config/aide.
	fallbackSecrets := filepath.Join(home, ".config", "aide", "secrets")
	if err := os.MkdirAll(fallbackSecrets, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", "relative/config")
	polRel, _, err := PolicyFromConfig(cfg, Paths{
		ProjectRoot: t.TempDir(),
		RuntimeDir:  t.TempDir(),
		HomeDir:     home,
		TempDir:     t.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig(relative XDG_CONFIG_HOME) error = %v", err)
	}
	if !slices.Contains(polRel.ExtraDenied, fallbackSecrets) {
		t.Errorf("ExtraDenied = %v, want fallback %q", polRel.ExtraDenied, fallbackSecrets)
	}
}

func TestPolicyFromConfig_OmitsEmptyConfigDirFromTemplateVars(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Denied: []string{"{{ .config_dir }}/secrets"},
	}
	for _, xdgVal := range []string{"", "relative/config"} {
		t.Setenv("XDG_CONFIG_HOME", xdgVal)
		pol, _, err := PolicyFromConfig(cfg, Paths{
			ProjectRoot: t.TempDir(),
			RuntimeDir:  t.TempDir(),
			HomeDir:     "",
			TempDir:     t.TempDir(),
		})
		if err == nil {
			t.Fatalf("PolicyFromConfig(XDG_CONFIG_HOME=%q, HomeDir=%q) succeeded with ExtraDenied=%v, want error", xdgVal, "", pol.ExtraDenied)
		}
	}
}

func TestPathTemplateVars_OmitsEmptyEntries(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")

	vars := PathTemplateVars("", "", "")
	if len(vars) != 0 {
		t.Fatalf("PathTemplateVars(\"\", \"\", \"\") = %v, want empty map", vars)
	}
	for _, tmpl := range []string{
		"{{ .runtime_dir }}/secrets",
		"{{ .home }}/secrets",
		"{{ .project_root }}/secrets",
		"{{ .config_dir }}/secrets",
	} {
		if got, err := ResolvePaths([]string{tmpl}, vars); err == nil {
			t.Errorf("ResolvePaths(%q, empty) = %v, want error", tmpl, got)
		}
	}

	pol, _, err := PolicyFromConfig(&config.SandboxPolicy{
		Denied: []string{"{{ .runtime_dir }}/secrets"},
	}, Paths{
		ProjectRoot: t.TempDir(),
		HomeDir:     t.TempDir(),
		RuntimeDir:  "",
		TempDir:     t.TempDir(),
	})
	if err == nil {
		t.Fatalf("PolicyFromConfig with empty RuntimeDir succeeded (ExtraDenied=%v), want error", pol.ExtraDenied)
	}
}

// helper
func assertSliceEqual(t *testing.T, got, want []string, name string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: expected %d items, got %d\n  want: %v\n  got:  %v", name, len(want), len(got), want, got)
		return
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("%s[%d]: expected %q, got %q", name, i, want[i], got[i])
		}
	}
}

func TestReadOnlyWorkspace_DeriveGrantedPathSetAndContext(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	scratch := filepath.Join(home, ".local", "run", "aide", "hq-1-abcd")
	tmpDir := filepath.Join(scratch, "tmp")
	sock := filepath.Join(scratch, "s")
	for _, d := range []string{proj, tmpDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := Policy{
		HomeDir:           home,
		ProjectRoot:       proj,
		TempDir:           tmpDir,
		ScratchDir:        scratch,
		ExtraWritable:     []string{scratch},
		AllowUnixSockets:  []string{sock},
		ReadOnlyWorkspace: true,
		Network:           NetworkNone,
		Guards:            guards.DefaultGuardNames(),
	}
	ctx := p.ToSeatbeltContext()
	if !ctx.ReadOnlyWorkspace || ctx.ScratchDir != scratch || len(ctx.AllowUnixSockets) != 1 || ctx.AllowUnixSockets[0] != sock {
		t.Fatalf("ToSeatbeltContext did not propagate ReadOnlyQuery fields: %+v", ctx)
	}
	gps := DeriveGrantedPathSet(p)
	resolvedProj := resolveSymlink(proj)
	resolvedScratch := resolveSymlink(scratch)
	if slices.Contains(gps.Writable, resolvedProj) {
		t.Errorf("ProjectRoot must not be Writable in ReadOnlyWorkspace: %v", gps.Writable)
	}
	if !slices.Contains(gps.Readable, resolvedProj) {
		t.Errorf("ProjectRoot must be Readable in ReadOnlyWorkspace: %v", gps.Readable)
	}
	if !slices.Contains(gps.Writable, resolvedScratch) {
		t.Errorf("ScratchDir must remain Writable despite ~/.local/run/aide deny: %v", gps.Writable)
	}
}

func TestPolicyFromConfig_WarnsOnOptOutGlobsNotSubtrees(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}

	_, warnings, err := PolicyFromConfig(&config.SandboxPolicy{
		ReadableExtra: []string{"{{ .project_root }}/.env.*", "{{ .home }}/future-ro/**"},
		WritableExtra: []string{"{{ .home }}/configs/*.yaml"},
	}, Paths{HomeDir: home, ProjectRoot: proj, RuntimeDir: "/runtime", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	joined := strings.Join(warnings, "\n")
	if !strings.Contains(joined, "readable_extra") || !strings.Contains(joined, ".env.*") {
		t.Errorf("expected glob warning for readable_extra .env.*, got:\n%s", joined)
	}
	if !strings.Contains(joined, "writable_extra") || !strings.Contains(joined, "*.yaml") {
		t.Errorf("expected glob warning for writable_extra *.yaml, got:\n%s", joined)
	}
	if strings.Contains(joined, "future-ro/**") {
		t.Errorf("valid /** subtree pattern must not emit glob warning, got:\n%s", joined)
	}

	// Existing literal path containing "[" must not emit a glob warning.
	literalBracket := filepath.Join(proj, "app", "[id]", ".env")
	if err := os.MkdirAll(filepath.Dir(literalBracket), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(literalBracket, []byte("X=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, litWarnings, err := PolicyFromConfig(&config.SandboxPolicy{
		ReadableExtra: []string{literalBracket, filepath.Dir(literalBracket) + "/**"},
	}, Paths{HomeDir: home, ProjectRoot: proj, RuntimeDir: "/runtime", TempDir: "/tmp"})
	if err != nil {
		t.Fatalf("PolicyFromConfig (literal bracket): %v", err)
	}
	if len(litWarnings) != 0 {
		t.Errorf("existing literal path with [id] (exact or /**) should not warn, got: %v", litWarnings)
	}
}
