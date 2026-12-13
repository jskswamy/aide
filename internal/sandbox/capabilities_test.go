package sandbox

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/rtk"
)

func TestMergeCapNames_ContextOnly(t *testing.T) {
	got := MergeCapNames([]string{"k8s", "docker"}, nil, nil)
	if len(got) != 2 || got[0] != "k8s" || got[1] != "docker" {
		t.Errorf("expected [k8s docker], got %v", got)
	}
}

func TestMergeCapNames_WithFlags(t *testing.T) {
	got := MergeCapNames([]string{"k8s"}, []string{"docker", "ssh"}, nil)
	if len(got) != 3 {
		t.Errorf("expected 3 caps, got %v", got)
	}
}

func TestMergeCapNames_WithoutFlags(t *testing.T) {
	got := MergeCapNames([]string{"k8s", "docker", "ssh"}, nil, []string{"docker"})
	if len(got) != 2 || got[0] != "k8s" || got[1] != "ssh" {
		t.Errorf("expected [k8s ssh], got %v", got)
	}
}

func TestMergeCapNames_WithAndWithout(t *testing.T) {
	got := MergeCapNames([]string{"k8s"}, []string{"docker", "ssh"}, []string{"ssh"})
	if len(got) != 2 || got[0] != "k8s" || got[1] != "docker" {
		t.Errorf("expected [k8s docker], got %v", got)
	}
}

func TestMergeCapNames_Empty(t *testing.T) {
	got := MergeCapNames(nil, nil, nil)
	if len(got) != 0 {
		t.Errorf("expected empty, got %v", got)
	}
}

func TestApplyOverrides_NilConfig(t *testing.T) {
	var cfg *config.SandboxPolicy
	overrides := config.SandboxOverrides{
		ReadableExtra: []string{"~/.azure"},
	}
	ApplyOverrides(&cfg, overrides)

	if cfg == nil {
		t.Fatal("expected non-nil config after ApplyOverrides")
	}
	if len(cfg.ReadableExtra) != 1 || cfg.ReadableExtra[0] != "~/.azure" {
		t.Errorf("expected ReadableExtra [~/.azure], got %v", cfg.ReadableExtra)
	}
}

func TestApplyOverrides_ExistingConfig(t *testing.T) {
	cfg := &config.SandboxPolicy{
		ReadableExtra: []string{"~/.ssh"},
	}
	overrides := config.SandboxOverrides{
		ReadableExtra: []string{"~/.azure", "~/.terraform.d"},
		WritableExtra: []string{"/tmp/tf"},
	}
	ApplyOverrides(&cfg, overrides)

	if len(cfg.ReadableExtra) != 3 {
		t.Errorf("expected 3 readable, got %v", cfg.ReadableExtra)
	}
	if len(cfg.WritableExtra) != 1 || cfg.WritableExtra[0] != "/tmp/tf" {
		t.Errorf("expected WritableExtra [/tmp/tf], got %v", cfg.WritableExtra)
	}
}

func TestResolveCapabilities_Empty(t *testing.T) {
	cfg := &config.Config{}
	capSet, overrides, err := ResolveCapabilities(nil, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capSet != nil {
		t.Error("expected nil capSet for empty names")
	}
	if len(overrides.Unguard) != 0 {
		t.Error("expected empty overrides for empty names")
	}
}

func TestResolveCapabilities_BuiltinCaps(t *testing.T) {
	cfg := &config.Config{}
	capSet, overrides, err := ResolveCapabilities([]string{"azure", "terraform"}, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if capSet == nil {
		t.Fatal("expected non-nil capSet")
	}

	// Capabilities no longer have Unguard fields — they use Writable/Readable directly.
	if len(overrides.Unguard) != 0 {
		t.Errorf("expected 0 unguards (guards removed), got %v", overrides.Unguard)
	}
}

func TestResolveCapabilities_Unknown(t *testing.T) {
	cfg := &config.Config{}
	_, _, err := ResolveCapabilities([]string{"nonexistent"}, cfg)
	if err == nil {
		t.Error("expected error for unknown capability")
	}
}

func TestApplyOverrides_EnableGuard(t *testing.T) {
	cfg := &config.SandboxPolicy{}
	overrides := config.SandboxOverrides{
		EnableGuard: []string{"git-remote"},
	}
	ApplyOverrides(&cfg, overrides)
	if len(cfg.GuardsExtra) != 1 || cfg.GuardsExtra[0] != "git-remote" {
		t.Errorf("expected GuardsExtra [git-remote], got %v", cfg.GuardsExtra)
	}
}

func TestApplyOverrides_NetworkMode(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			Mode:      "outbound",
			DenyPorts: []int{22},
		},
	}
	overrides := config.SandboxOverrides{
		NetworkMode: "unrestricted",
	}
	ApplyOverrides(&cfg, overrides)

	// Explicit profile/preset Network.Mode must NOT be overwritten by capability NetworkMode.
	if cfg.Network == nil || cfg.Network.Mode != "outbound" {
		t.Errorf("expected explicit network mode outbound preserved, got %v", cfg.Network)
	}
	if len(cfg.Network.DenyPorts) != 1 || cfg.Network.DenyPorts[0] != 22 {
		t.Errorf("expected deny_ports [22] preserved, got %v", cfg.Network.DenyPorts)
	}

	// Empty Mode on an existing NetworkPolicy inherits capability NetworkMode.
	cfgEmptyMode := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			DenyPorts: []int{25},
		},
	}
	ApplyOverrides(&cfgEmptyMode, overrides)
	if cfgEmptyMode.Network.Mode != "unrestricted" || len(cfgEmptyMode.Network.DenyPorts) != 1 || cfgEmptyMode.Network.DenyPorts[0] != 25 {
		t.Errorf("expected empty Mode to adopt unrestricted while keeping ports, got %v", cfgEmptyMode.Network)
	}
}

func TestApplyOverrides_NetworkMode_NilNetwork(t *testing.T) {
	cfg := &config.SandboxPolicy{}
	overrides := config.SandboxOverrides{
		NetworkMode: "unrestricted",
	}
	ApplyOverrides(&cfg, overrides)

	if cfg.Network == nil || cfg.Network.Mode != "unrestricted" {
		t.Errorf("expected network mode unrestricted, got %v", cfg.Network)
	}
}

func TestApplyOverrides_NetworkMode_Empty(t *testing.T) {
	cfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{Mode: "outbound"},
	}
	overrides := config.SandboxOverrides{}
	ApplyOverrides(&cfg, overrides)

	if cfg.Network.Mode != "outbound" {
		t.Errorf("expected network mode unchanged, got %q", cfg.Network.Mode)
	}
}

// git-remote is retired: it never gated git remotes. Configs that list
// it still resolve, to nothing, and its guard name is ignored.
func TestRetiredGitRemote_ResolvesToNothing(t *testing.T) {
	capSet, overrides, err := ResolveCapabilities([]string{"git-remote"}, &config.Config{})
	if err != nil {
		t.Fatalf("a config listing git-remote must still resolve: %v", err)
	}
	if capSet == nil || len(overrides.EnableGuard) != 0 || overrides.NetworkMode != "" || len(overrides.ReadableExtra) != 0 {
		t.Errorf("git-remote must grant nothing, got overrides %+v", overrides)
	}
	if _, _, err := resolveGuards(&config.SandboxPolicy{GuardsExtra: []string{"git-remote"}}); err != nil {
		t.Errorf("guards_extra: [git-remote] must still load: %v", err)
	}
	if _, _, err := resolveGuards(&config.SandboxPolicy{Guards: []string{"git-remote"}}); err != nil {
		t.Errorf("guards: [git-remote] must still load: %v", err)
	}
}

func TestResolveCapabilities_SSH_PortsFromAideYAML(t *testing.T) {
	cfg := &config.Config{
		Capabilities: map[string]config.CapabilityDef{
			// User layers ports onto the builtin ssh. MergedRegistry merges
			// non-empty fields with the same-name builtin.
			"ssh": {Ports: []int{2222, 7022}},
		},
	}
	_, overrides, err := ResolveCapabilities([]string{"ssh"}, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !slices.Equal(overrides.SSHPorts, []int{2222, 7022}) {
		t.Errorf("expected SSHPorts [2222 7022], got %v", overrides.SSHPorts)
	}
	// Builtin's EnableGuard must still flow through after merge.
	if len(overrides.EnableGuard) != 1 || overrides.EnableGuard[0] != "ssh" {
		t.Errorf("expected builtin EnableGuard=[ssh] preserved, got %v", overrides.EnableGuard)
	}
	if !slices.Contains(overrides.EnvAllow, "SSH_AUTH_SOCK") {
		t.Error("expected builtin EnvAllow SSH_AUTH_SOCK preserved")
	}

	var sandboxCfg *config.SandboxPolicy
	ApplyOverrides(&sandboxCfg, overrides)
	if !slices.Equal(sandboxCfg.SSHPorts, []int{2222, 7022}) {
		t.Errorf("expected sandboxCfg.SSHPorts [2222 7022], got %v", sandboxCfg.SSHPorts)
	}
}

func TestResolveCapabilities_SSH_EnableGuardAndEnv(t *testing.T) {
	cfg := &config.Config{}
	_, overrides, err := ResolveCapabilities([]string{"ssh"}, cfg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(overrides.EnableGuard) != 1 || overrides.EnableGuard[0] != "ssh" {
		t.Errorf("expected EnableGuard [ssh], got %v", overrides.EnableGuard)
	}
	if !slices.Contains(overrides.EnvAllow, "SSH_AUTH_SOCK") {
		t.Error("expected SSH_AUTH_SOCK in EnvAllow for ssh capability")
	}

	var sandboxCfg *config.SandboxPolicy
	ApplyOverrides(&sandboxCfg, overrides)
	if len(sandboxCfg.GuardsExtra) != 1 || sandboxCfg.GuardsExtra[0] != "ssh" {
		t.Errorf("expected GuardsExtra [ssh], got %v", sandboxCfg.GuardsExtra)
	}
}

func TestNetworkCapability_EndToEnd(t *testing.T) {
	cfg := &config.Config{
		Capabilities: map[string]config.CapabilityDef{},
	}

	// Simulate --with network
	capNames := MergeCapNames(nil, []string{"network"}, nil)
	_, overrides, err := ResolveCapabilities(capNames, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if overrides.NetworkMode != "unrestricted" {
		t.Errorf("expected NetworkMode unrestricted, got %q", overrides.NetworkMode)
	}

	// Apply to a sandbox config with explicit outbound network + port deny list:
	// explicit profile Network.Mode takes precedence over capability NetworkMode.
	sandboxCfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			Mode:      "outbound",
			DenyPorts: []int{22},
		},
	}
	ApplyOverrides(&sandboxCfg, overrides)

	if sandboxCfg.Network.Mode != "outbound" {
		t.Errorf("expected explicit outbound preserved, got %q", sandboxCfg.Network.Mode)
	}
	if len(sandboxCfg.Network.DenyPorts) != 1 {
		t.Errorf("expected deny_ports preserved, got %v", sandboxCfg.Network.DenyPorts)
	}

	// Without an explicit Network.Mode, --with network enables unrestricted.
	var defaultCfg *config.SandboxPolicy
	ApplyOverrides(&defaultCfg, overrides)
	if defaultCfg.Network == nil || defaultCfg.Network.Mode != "unrestricted" {
		t.Errorf("expected unrestricted when profile has no network mode, got %v", defaultCfg)
	}
}

func TestUnrestrictedNetworkFlag_ClearsPortRules(t *testing.T) {
	sandboxCfg := &config.SandboxPolicy{
		Network: &config.NetworkPolicy{
			Mode:       "outbound",
			AllowPorts: []int{443, 8443},
			DenyPorts:  []int{22},
		},
	}

	// Simulate -N flag behavior
	sandboxCfg.Network.Mode = "unrestricted"
	sandboxCfg.Network.AllowPorts = nil
	sandboxCfg.Network.DenyPorts = nil

	if sandboxCfg.Network.Mode != "unrestricted" {
		t.Errorf("expected unrestricted, got %q", sandboxCfg.Network.Mode)
	}
	if sandboxCfg.Network.AllowPorts != nil {
		t.Error("expected AllowPorts nil")
	}
	if sandboxCfg.Network.DenyPorts != nil {
		t.Error("expected DenyPorts nil")
	}
}

func TestAddDynamicPaths_RtkProfileDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	caps := []capability.ResolvedCapability{{Name: "rtk", Sources: []string{"rtk"}}}
	AddDynamicPathsWithEnv(caps, &config.Config{}, func(k string) string {
		if k == "AIDE_PROFILE" {
			return "work"
		}
		return ""
	})
	if want := []string{rtk.ProfileDir(home, runtime.GOOS, "work")}; !slices.Equal(caps[0].Writable, want) || len(caps[0].Readable) != 0 {
		t.Errorf("Writable = %v Readable = %v, want only %v", caps[0].Writable, caps[0].Readable, want)
	}

	caps = []capability.ResolvedCapability{{Name: "rtk", Sources: []string{"rtk"}}}
	AddDynamicPathsWithEnv(caps, &config.Config{}, func(string) string { return "" })
	if len(caps[0].Writable) != 0 {
		t.Errorf("no profile: Writable = %v, want none", caps[0].Writable)
	}
}

func TestAddDynamicPaths_IgnoresSessionProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AIDE_PROFILE", "work") // as inside an aide session
	caps := []capability.ResolvedCapability{{Name: "rtk", Sources: []string{"rtk"}}}
	AddDynamicPaths(caps, &config.Config{})
	if len(caps[0].Writable) != 0 {
		t.Errorf("aide cap has no session profile; Writable = %v, want none", caps[0].Writable)
	}
}

func TestAddDynamicPaths_RtkRefusesSymlinkedProfileDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := rtk.ProfileDir(home, runtime.GOOS, "work")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, ".ssh"), dir); err != nil {
		t.Fatal(err)
	}
	caps := []capability.ResolvedCapability{{Name: "rtk", Sources: []string{"rtk"}}}
	AddDynamicPathsWithEnv(caps, &config.Config{}, func(k string) string {
		if k == "AIDE_PROFILE" {
			return "work"
		}
		return ""
	})
	if len(caps[0].Writable) != 0 {
		t.Errorf("Writable = %v, want no grant through a symlinked profile dir", caps[0].Writable)
	}
}

func TestResolveCapabilities_Nix_GrantedPathSet(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "source", "repo")
	if err := os.MkdirAll(proj, 0o755); err != nil {
		t.Fatal(err)
	}

	_, overrides, err := ResolveCapabilities([]string{"nix"}, &config.Config{})
	if err != nil {
		t.Fatalf("ResolveCapabilities(nix): %v", err)
	}
	if !slices.Contains(overrides.EnableGuard, "nix") {
		t.Fatalf("EnableGuard = %v, want nix", overrides.EnableGuard)
	}

	var sbCfg *config.SandboxPolicy
	ApplyOverrides(&sbCfg, overrides)
	policy, _, err := PolicyFromConfig(sbCfg, Paths{
		ProjectRoot: proj,
		RuntimeDir:  t.TempDir(),
		HomeDir:     home,
		TempDir:     os.TempDir(),
	})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}

	gps := DeriveGrantedPathSet(*policy)
	wantSock := resolveSymlink("/nix/var/nix/daemon-socket/socket")
	if !slices.Contains(gps.Writable, wantSock) {
		t.Errorf("expected daemon socket %q in GrantedPathSet.Writable, got %v", wantSock, gps.Writable)
	}
	for _, raw := range []string{"/etc/nix", "/etc/static/nix", "/nix/var/nix/db", "/nix/var/nix/profiles"} {
		want := resolveSymlink(raw)
		if !slices.Contains(gps.Readable, want) {
			t.Errorf("expected %q (from %q) in GrantedPathSet.Readable, got %v", want, raw, gps.Readable)
		}
	}
	if slices.Contains(gps.Readable, "/nix/var/nix") {
		t.Errorf("/nix/var/nix must not be in GrantedPathSet.Readable (bwrap overmount hazard): %v", gps.Readable)
	}
}
