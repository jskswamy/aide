package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

func TestChangeSetValidate(t *testing.T) {
	if !(ChangeSet{}).IsEmpty() {
		t.Error("zero ChangeSet should report IsEmpty() == true")
	}

	tr := true
	valid := ChangeSet{
		WithCaps:          []string{"k8s"},
		WithoutCaps:       []string{"docker"},
		Variants:          map[string][]string{"python": {"uv"}},
		ExtraReadable:     []string{"~/docs"},
		ExtraWritable:     []string{"~/out"},
		ExtraDenied:       []string{"~/.ssh"},
		NetworkMode:       "outbound",
		AllowPorts:        []int{443},
		Unguard:           []string{"project-secrets"},
		Reguard:           []string{"dev-credentials"},
		AutoApprove:       &tr,
		Gateway:           "corp",
		Harness:           "claude",
		Scope:             ScopeSession,
		SessionEnv:        map[string]string{"FOO": "bar"},
		SessionSecretRefs: map[string]SecretRef{"TOK": {Store: "work", Key: "tok"}},
	}
	if valid.IsEmpty() {
		t.Error("populated ChangeSet reported IsEmpty() == true")
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid ChangeSet failed Validate(): %v", err)
	}

	invalidCases := []struct {
		name string
		cs   ChangeSet
	}{
		{"invalid scope", ChangeSet{Scope: "global"}},
		{"invalid network", ChangeSet{NetworkMode: "magic"}},
		{"conflict unrestricted + outbound", ChangeSet{UnrestrictedNetwork: &tr, NetworkMode: "outbound"}},
		{"port 0", ChangeSet{AllowPorts: []int{0}}},
		{"port 70000", ChangeSet{AllowPorts: []int{70000}}},
		{"cap overlap", ChangeSet{WithCaps: []string{"k8s"}, WithoutCaps: []string{"k8s"}}},
		{"always guard aide-control", ChangeSet{Unguard: []string{"aide-control"}}},
		{"always guard base", ChangeSet{Unguard: []string{"base"}}},
		{"unknown guard", ChangeSet{Unguard: []string{"bogus"}}},
		{"guard overlap", ChangeSet{Unguard: []string{"project-secrets"}, Reguard: []string{"project-secrets"}}},
		{"secret env key", ChangeSet{SessionEnv: map[string]string{"OPENAI_API_KEY": "sk-123"}}},
		{"bad secret ref", ChangeSet{SessionSecretRefs: map[string]SecretRef{"TOK": {Store: "../bad", Key: "k"}}}},
	}
	for _, tc := range invalidCases {
		if err := tc.cs.Validate(); err == nil {
			t.Errorf("%s: expected validation error, got nil", tc.name)
		}
	}
}

func TestChangeSetValidateWithConfig(t *testing.T) {
	cfg := &config.Config{
		NeverAllow: []string{"~/.ssh"},
		Contexts: map[string]config.Context{
			"work": {
				Gateways: map[string]config.GatewayConfig{"corp": {}},
			},
		},
	}

	okCS := ChangeSet{
		WithCaps:      []string{"k8s"},
		ExtraReadable: []string{"~/src"},
		Gateway:       "corp",
	}
	if err := okCS.ValidateWithConfig(cfg, "work"); err != nil {
		t.Fatalf("ValidateWithConfig valid failed: %v", err)
	}

	for _, bad := range []ChangeSet{
		{WithCaps: []string{"no-such-cap"}},
		{Variants: map[string][]string{"python": {"no-such-variant"}}},
		{ExtraWritable: []string{"~/.ssh"}},
		{ExtraReadable: []string{"~/.ssh/id_ed25519"}},
		{ExtraWritable: []string{"~/.ssh/nested/config"}},
		{Gateway: "missing-gw"},
	} {
		if err := bad.ValidateWithConfig(cfg, "work"); err == nil {
			t.Errorf("ValidateWithConfig(%+v) unexpectedly passed", bad)
		}
	}

	// Sibling prefix (~/.ssh_other) must NOT be falsely blocked by ~/.ssh.
	if err := (ChangeSet{ExtraReadable: []string{"~/.ssh_other/key"}}).ValidateWithConfig(cfg, "work"); err != nil {
		t.Errorf("sibling path ~/.ssh_other/key unexpectedly blocked: %v", err)
	}
}

func TestChangeSetValidateWithConfig_NeverAllowSymlinkAndSubpath(t *testing.T) {
	root := t.TempDir()
	realDir := filepath.Join(root, "real-ssh")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	realKey := filepath.Join(realDir, "id_ed25519")
	if err := os.WriteFile(realKey, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "link-ssh")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{NeverAllow: []string{realDir}}
	blockedPaths := []string{
		realDir,
		realKey,
		filepath.Join(realDir, "does-not-exist-yet"),
		linkDir,
		filepath.Join(linkDir, "id_ed25519"),
		filepath.Join(linkDir, "nonexistent-under-symlink"),
	}
	for _, p := range blockedPaths {
		if err := (ChangeSet{ExtraReadable: []string{p}}).ValidateWithConfig(cfg, ""); err == nil {
			t.Errorf("ExtraReadable %q should be blocked by never_allow %q", p, realDir)
		}
		if err := (ChangeSet{ExtraWritable: []string{p}}).ValidateWithConfig(cfg, ""); err == nil {
			t.Errorf("ExtraWritable %q should be blocked by never_allow %q", p, realDir)
		}
	}

	// Sibling outside realDir must still be allowed.
	sibling := filepath.Join(root, "real-ssh-public", "readme")
	if err := (ChangeSet{ExtraReadable: []string{sibling}}).ValidateWithConfig(cfg, ""); err != nil {
		t.Errorf("sibling path %q unexpectedly blocked: %v", sibling, err)
	}
}

func TestChangeSetApply_UnrestrictedFalseResetsUnrestrictedMode(t *testing.T) {
	base := validTestState(t)
	base.NetworkMode = "unrestricted"
	base.UnrestrictedNetwork = true

	fa := false
	next, err := (ChangeSet{UnrestrictedNetwork: &fa}).Apply(base)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if next.UnrestrictedNetwork {
		t.Error("expected UnrestrictedNetwork = false")
	}
	if next.NetworkMode != "outbound" {
		t.Errorf("NetworkMode = %q, want %q", next.NetworkMode, "outbound")
	}

	// Explicit NetworkMode ("none") should be preserved over "outbound" fallback.
	baseNone := validTestState(t)
	baseNone.NetworkMode = "none"
	baseNone.UnrestrictedNetwork = false
	nextNone, err := (ChangeSet{UnrestrictedNetwork: &fa}).Apply(baseNone)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if nextNone.NetworkMode != "none" {
		t.Errorf("NetworkMode = %q, want %q", nextNone.NetworkMode, "none")
	}
}

func TestChangeSetApply(t *testing.T) {
	base := validTestState(t)
	base.WithCaps = []string{"docker"}
	base.WithoutCaps = []string{"k8s"}
	base.Unguard = []string{"project-secrets", "dev-credentials"}
	base.SessionEnv = map[string]string{"KEEP": "1", "DROP": "2"}
	base.SessionSecretRefs = map[string]SecretRef{"K1": {Store: "work", Key: "k1"}, "K2": {Store: "work", Key: "k2"}}

	tr := true
	cs := ChangeSet{
		WithCaps:          []string{"k8s"},
		WithoutCaps:       []string{"docker"},
		Reguard:           []string{"dev-credentials"},
		NetworkMode:       "unrestricted",
		AllowPorts:        []int{5432, 443, 5432},
		AutoApprove:       &tr,
		Gateway:           "corp",
		Harness:           "pi", // switch harness from claude -> pi; must clear HarnessSessionID
		UnsetSessionEnv:   []string{"DROP"},
		SessionEnv:        map[string]string{"ADD": "3"},
		UnsetSecretRefs:   []string{"K2"},
		SessionSecretRefs: map[string]SecretRef{"K3": {Store: "work", Key: "k3"}},
	}

	next, err := cs.Apply(base)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}

	// Base must remain unmutated.
	if base.Harness != "claude" || base.HarnessSessionID == "" {
		t.Errorf("Apply mutated base state: %+v", base)
	}
	if next.Harness != "pi" || next.HarnessSessionID != "" {
		t.Errorf("harness switch did not clear HarnessSessionID: %+v", next)
	}
	if len(next.WithCaps) != 1 || next.WithCaps[0] != "k8s" {
		t.Errorf("WithCaps = %v, want [k8s]", next.WithCaps)
	}
	if len(next.WithoutCaps) != 1 || next.WithoutCaps[0] != "docker" {
		t.Errorf("WithoutCaps = %v, want [docker]", next.WithoutCaps)
	}
	if len(next.Unguard) != 1 || next.Unguard[0] != "project-secrets" {
		t.Errorf("Unguard = %v, want [project-secrets]", next.Unguard)
	}
	if !next.UnrestrictedNetwork || next.NetworkMode != "unrestricted" {
		t.Errorf("network = (%q, %v)", next.NetworkMode, next.UnrestrictedNetwork)
	}
	if len(next.AllowPorts) != 2 || next.AllowPorts[0] != 443 || next.AllowPorts[1] != 5432 {
		t.Errorf("AllowPorts = %v, want [443 5432]", next.AllowPorts)
	}
	if next.SessionEnv["KEEP"] != "1" || next.SessionEnv["ADD"] != "3" || next.SessionEnv["DROP"] != "" {
		t.Errorf("SessionEnv = %v", next.SessionEnv)
	}
	if _, hasK2 := next.SessionSecretRefs["K2"]; hasK2 || next.SessionSecretRefs["K3"].Key != "k3" {
		t.Errorf("SessionSecretRefs = %v", next.SessionSecretRefs)
	}

	// Error must not mutate base.
	if _, err := (ChangeSet{Unguard: []string{"aide-control"}}).Apply(base); err == nil {
		t.Error("expected Apply error for always guard")
	}
}

func TestChangeSetApply_WithoutCapsDeletesVariants(t *testing.T) {
	base := validTestState(t)
	base.WithCaps = []string{"python", "node"}
	base.Variants = map[string][]string{
		"python": {"uv"},
		"node":   {"pnpm"},
	}

	next, err := (ChangeSet{WithoutCaps: []string{"python"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	if _, exists := next.Variants["python"]; exists {
		t.Errorf("expected python variant deleted when python disabled, got %v", next.Variants)
	}
	if !slices.Equal(next.Variants["node"], []string{"pnpm"}) {
		t.Errorf("expected node variant preserved, got %v", next.Variants)
	}
	if !slices.Equal(base.Variants["python"], []string{"uv"}) {
		t.Errorf("Apply mutated base Variants: %v", base.Variants)
	}

	// Disabling the last remaining capability with a variant clears Variants cleanly.
	nextAllOff, err := (ChangeSet{WithoutCaps: []string{"node"}}).Apply(next)
	if err != nil {
		t.Fatalf("Apply() second disable error = %v", err)
	}
	if len(nextAllOff.Variants) != 0 {
		t.Errorf("expected empty Variants after disabling all variant caps, got %v", nextAllOff.Variants)
	}

	// Simultaneous WithoutCaps and Variants for the same capability must not retain the variant.
	nextBoth, err := (ChangeSet{
		WithoutCaps: []string{"python"},
		Variants:    map[string][]string{"python": {"uv"}},
	}).Apply(base)
	if err != nil {
		t.Fatalf("Apply() simultaneous error = %v", err)
	}
	if _, exists := nextBoth.Variants["python"]; exists {
		t.Errorf("expected python variant deleted when simultaneously in WithoutCaps, got %v", nextBoth.Variants)
	}
}

func TestChangeSetHash_CanonicalDeterminism(t *testing.T) {
	tr := true
	fa := false

	cs1 := ChangeSet{
		WithCaps:      []string{"k8s", "docker", "k8s"},
		WithoutCaps:   []string{},
		Variants:      map[string][]string{"python": {"uv", "pip"}, "node": {"pnpm"}},
		AllowPorts:    []int{5432, 443},
		SessionEnv:    map[string]string{"B": "2", "A": "1"},
		AutoApprove:   &tr,
		ExtraReadable: []string{},
	}
	cs2 := ChangeSet{
		WithCaps:    []string{"docker", "k8s"},
		WithoutCaps: nil,
		Variants:    map[string][]string{"node": {"pnpm"}, "python": {"pip", "uv"}, "empty": {}},
		AllowPorts:  []int{443, 5432, 443},
		SessionEnv:  map[string]string{"A": "1", "B": "2"},
		AutoApprove: &tr,
	}

	h1 := cs1.Hash()
	h2 := cs2.Hash()
	if len(h1) != 64 || h1 != h2 {
		t.Errorf("canonical hashes differ: %s vs %s", h1, h2)
	}

	// JSON round-trip must preserve exact hash.
	raw, err := json.Marshal(cs1)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ChangeSet
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Hash() != h1 {
		t.Errorf("hash changed across JSON roundtrip: %s vs %s", decoded.Hash(), h1)
	}

	// Distinct boolean pointer states (*true vs *false vs nil) must hash differently.
	hFalse := (ChangeSet{AutoApprove: &fa}).Hash()
	hTrue := (ChangeSet{AutoApprove: &tr}).Hash()
	hNil := (ChangeSet{}).Hash()
	if hFalse == hTrue || hTrue == hNil || hFalse == hNil {
		t.Errorf("AutoApprove states collided: false=%s true=%s nil=%s", hFalse, hTrue, hNil)
	}
}

func TestChangeSetValidateWithConfig_HarnessAndNeverAllowTemplates(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfg := &config.Config{
		NeverAllow: []string{"{{ .home }}/.ssh"},
		Agents: map[string]config.AgentDef{
			"custom-agent": {Binary: "/usr/bin/true"},
		},
	}

	if err := (ChangeSet{Harness: "no-such-harness"}).ValidateWithConfig(cfg, ""); err == nil {
		t.Error("expected unknown harness error")
	}
	if err := (ChangeSet{Harness: "hermes"}).ValidateWithConfig(cfg, ""); err == nil {
		t.Error("expected non-launchable harness hermes to be rejected")
	}
	if err := (ChangeSet{Harness: "codex"}).ValidateWithConfig(cfg, ""); err != nil {
		t.Errorf("launchable harness codex rejected: %v", err)
	}
	if err := (ChangeSet{Harness: "custom-agent"}).ValidateWithConfig(cfg, ""); err != nil {
		t.Errorf("configured agent alias custom-agent rejected: %v", err)
	}
	if err := (ChangeSet{ExtraReadable: []string{filepath.Join(home, ".ssh", "id_rsa")}}).ValidateWithConfig(cfg, ""); err == nil {
		t.Error("expected {{ .home }}/.ssh never_allow template to block subpath")
	}

	projRoot := t.TempDir()
	rtDir := t.TempDir()
	cfgProj := &config.Config{
		NeverAllow: []string{"{{ .project_root }}/topsecret", "{{ .runtime_dir }}/tok"},
	}
	vars := PathVars{Home: home, ProjectRoot: projRoot, RuntimeDir: rtDir}
	if err := (ChangeSet{ExtraWritable: []string{filepath.Join(projRoot, "topsecret")}}).ValidateWithConfigVars(cfgProj, "", vars); err == nil {
		t.Error("expected {{ .project_root }}/topsecret never_allow template to block project subpath")
	}
	if err := (ChangeSet{ExtraReadable: []string{filepath.Join(projRoot, "topsecret", "nested")}}).ValidateWithConfigVars(cfgProj, "", vars); err == nil {
		t.Error("expected {{ .project_root }}/topsecret never_allow template to block nested subpath")
	}
	if err := (ChangeSet{ExtraReadable: []string{filepath.Join(rtDir, "tok")}}).ValidateWithConfigVars(cfgProj, "", vars); err == nil {
		t.Error("expected {{ .runtime_dir }}/tok never_allow template to block runtime subpath")
	}
	if err := (ChangeSet{ExtraWritable: []string{filepath.Join(projRoot, "public")}}).ValidateWithConfigVars(cfgProj, "", vars); err != nil {
		t.Errorf("sibling path under project_root unexpectedly blocked: %v", err)
	}
}

func TestFilterNeverAllowPaths(t *testing.T) {
	home := t.TempDir()
	sshKey := filepath.Join(home, ".ssh", "id_ed25519")
	safeDir := filepath.Join(home, "docs")
	paths := []string{sshKey, safeDir, "{{ .home }}/.ssh/config"}
	filtered := FilterNeverAllowPaths(paths, []string{"{{ .home }}/.ssh"}, home)
	if !slices.Equal(filtered, []string{safeDir}) {
		t.Errorf("FilterNeverAllowPaths = %v, want [%s]", filtered, safeDir)
	}
	if got := FilterNeverAllowPaths(nil, []string{"~/.ssh"}, home); got != nil {
		t.Errorf("FilterNeverAllowPaths(nil) = %v, want nil", got)
	}
	if got := FilterNeverAllowPaths(paths, nil, home); !slices.Equal(got, paths) {
		t.Errorf("FilterNeverAllowPaths(empty neverAllow) = %v, want %v", got, paths)
	}
}

func TestChangeSet_QuietDoesNotAffectIsEmptyOrHash(t *testing.T) {
	if !(ChangeSet{Quiet: true}).IsEmpty() {
		t.Error("ChangeSet{Quiet: true}.IsEmpty() = false, want true")
	}
	base := ChangeSet{WithCaps: []string{"k8s"}}
	withQuiet := ChangeSet{WithCaps: []string{"k8s"}, Quiet: true}
	if base.Hash() != withQuiet.Hash() {
		t.Errorf("Hash mismatch with Quiet: base=%s quiet=%s", base.Hash(), withQuiet.Hash())
	}
	if (ChangeSet{}).Hash() != (ChangeSet{Quiet: true}).Hash() {
		t.Error("empty ChangeSet Hash differs when Quiet=true")
	}
}

func TestCheckControlPlanePath(t *testing.T) {
	home := t.TempDir()
	projRoot := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	stateDir := filepath.Join(home, ".local", "state", "aide")
	shareDir := filepath.Join(home, ".local", "share", "aide")
	xdgState := t.TempDir()
	xdgConfig := t.TempDir()
	xdgData := t.TempDir()
	t.Setenv("XDG_STATE_HOME", xdgState)
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_DATA_HOME", xdgData)

	// Symlinked ~/.config/aide -> ~/nixos-config/modules/shared/config/aide
	nixDir := filepath.Join(home, "nixos-config", "modules", "shared", "config", "aide")
	if err := os.MkdirAll(nixDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(cfgDir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(nixDir, cfgDir); err != nil {
		t.Fatal(err)
	}

	vars := PathVars{Home: home, ConfigDir: cfgDir, ProjectRoot: projRoot}

	// Read+Write blocked paths.
	rwBlocked := []string{
		stateDir,
		filepath.Join(stateDir, "sessions.json"),
		"~/.local/state/aide",
		filepath.Join(xdgState, "aide", "ui-bridge.key"),
		filepath.Join(cfgDir, "secrets"),
		filepath.Join(cfgDir, "secrets", "sops.yaml"),
		"~/.config/aide/secrets",
		filepath.Join(nixDir, "secrets", "key.age"),
		filepath.Join(xdgConfig, "aide", "secrets", "prod"),
	}
	for _, p := range rwBlocked {
		for _, write := range []bool{false, true} {
			err := CheckControlPlanePath(p, write, vars)
			if err == nil || !strings.Contains(err.Error(), "aide-control") || !strings.Contains(err.Error(), "read and write") {
				t.Errorf("CheckControlPlanePath(%q, write=%v) = %v, want read+write aide-control error", p, write, err)
			}
		}
	}

	// Write-only blocked paths (writes blocked, reads allowed).
	woBlocked := []string{
		cfgDir,
		filepath.Join(cfgDir, "config.yaml"),
		"~/.config/aide",
		"~/.config/aide/config.yaml",
		filepath.Join(nixDir, "config.yaml"),
		filepath.Join(xdgConfig, "aide", "config.yaml"),
		shareDir,
		filepath.Join(shareDir, "approvals.db"),
		"~/.local/share/aide",
		filepath.Join(xdgData, "aide", "trust.json"),
		filepath.Join(projRoot, ".aide.yaml"),
		".aide.yaml",
	}
	for _, p := range woBlocked {
		if err := CheckControlPlanePath(p, true, vars); err == nil || !strings.Contains(err.Error(), "aide-control") || !strings.Contains(err.Error(), "aide config") {
			t.Errorf("CheckControlPlanePath(%q, write=true) = %v, want write aide-control error", p, err)
		}
		if err := CheckControlPlanePath(p, false, vars); err != nil {
			t.Errorf("CheckControlPlanePath(%q, write=false) = %v, want nil", p, err)
		}
	}

	// Sibling & unrelated paths must be allowed.
	allowed := []string{
		filepath.Join(home, ".config", "aide_other", "config.yaml"),
		filepath.Join(home, "projects", "app"),
		filepath.Join(projRoot, "src", "main.go"),
	}
	for _, p := range allowed {
		for _, write := range []bool{false, true} {
			if err := CheckControlPlanePath(p, write, vars); err != nil {
				t.Errorf("CheckControlPlanePath(%q, write=%v) unexpectedly blocked: %v", p, write, err)
			}
		}
	}

	// ChangeSet.ValidateWithConfigVars rejects control-plane paths.
	if err := (ChangeSet{ExtraWritable: []string{"~/.config/aide/config.yaml"}}).ValidateWithConfigVars(&config.Config{}, "", vars); err == nil {
		t.Error("ValidateWithConfigVars should reject ExtraWritable ~/.config/aide/config.yaml")
	}
	if err := (ChangeSet{ExtraReadable: []string{"~/.config/aide/secrets"}}).ValidateWithConfigVars(&config.Config{}, "", vars); err == nil {
		t.Error("ValidateWithConfigVars should reject ExtraReadable ~/.config/aide/secrets")
	}
}

func TestCheckGuardPathWarning(t *testing.T) {
	home := t.TempDir()
	projRoot := t.TempDir()
	vars := PathVars{Home: home, ProjectRoot: projRoot}

	if got := CheckGuardPathWarning(filepath.Join(projRoot, ".git", "hooks"), true, []string{"project-secrets"}, vars); !strings.Contains(got, "project-secrets") {
		t.Errorf("expected project-secrets warning for .git/hooks write, got %q", got)
	}
	if got := CheckGuardPathWarning(".git/hooks/pre-commit", true, []string{"project-secrets"}, vars); !strings.Contains(got, "project-secrets") {
		t.Errorf("expected project-secrets warning for relative .git/hooks/pre-commit write, got %q", got)
	}
	if got := CheckGuardPathWarning(filepath.Join(projRoot, ".git", "hooks"), true, nil, vars); got != "" {
		t.Errorf("expected no warning when project-secrets inactive, got %q", got)
	}
	if got := CheckGuardPathWarning("~/.config/aide", false, nil, vars); !strings.Contains(got, "already readable by default") {
		t.Errorf("expected already-readable notice for ~/.config/aide read, got %q", got)
	}
	if got := CheckGuardPathWarning("~/.config/aide/secrets", false, nil, vars); got != "" {
		t.Errorf("expected no read warning for secrets, got %q", got)
	}
	if got := CheckGuardPathWarning("~/.local/state/herdr", true, []string{"multiplexer"}, vars); !strings.Contains(got, "multiplexer") {
		t.Errorf("expected multiplexer warning for ~/.local/state/herdr, got %q", got)
	}
	if got := CheckGuardPathWarning("~/.local/state/herdr/client", false, []string{"multiplexer"}, vars); got != "" {
		t.Errorf("expected no multiplexer warning for ~/.local/state/herdr/client, got %q", got)
	}
}

func TestMatchesNeverAllowWithVars_SubtreeGlobProjectRelativeAndAncestors(t *testing.T) {
	home := t.TempDir()
	projRoot := t.TempDir()
	vars := PathVars{Home: home, ProjectRoot: projRoot}
	neverAllow := []string{
		"~/.ssh/**",
		"{{ .home }}/.config/secret/**/",
		"{{ .project_root }}/topsecret/**",
	}

	mustMatch := []string{
		"~/.ssh",
		"~/.ssh/id_rsa",
		filepath.Join(home, ".ssh", "config"),
		"~/.config/secret/token",
		"topsecret",
		"topsecret/key.pem",
		"./topsecret/nested/key",
		"topsecret/**",
		// Ancestors enclosing never_allow entries must also match.
		"/",
		"/**",
		"/**/",
		"~",
		"~/**",
		"~/.config",
	}
	for _, target := range mustMatch {
		if !MatchesNeverAllowWithVars(target, neverAllow, vars) {
			t.Errorf("MatchesNeverAllowWithVars(%q) = false, want true", target)
		}
	}

	mustNotMatch := []string{
		"~/.ssh_public/id.pub",
		"public/key.pem",
		filepath.Join(home, "docs"),
		filepath.Join(projRoot, "topsecret_backup", "ok.txt"),
	}
	for _, target := range mustNotMatch {
		if MatchesNeverAllowWithVars(target, neverAllow, vars) {
			t.Errorf("MatchesNeverAllowWithVars(%q) = true, want false", target)
		}
	}

	cfg := &config.Config{NeverAllow: neverAllow}
	for _, cs := range []ChangeSet{
		{ExtraReadable: []string{"/"}},
		{ExtraReadable: []string{"/**"}},
		{ExtraWritable: []string{"~"}},
		{ExtraWritable: []string{"topsecret/sub"}},
	} {
		if err := cs.ValidateWithConfigVars(cfg, "", vars); err == nil {
			t.Errorf("ValidateWithConfigVars(%+v) expected error, got nil", cs)
		}
	}
}

func TestCheckControlPlanePath_RootAndAncestorGrants(t *testing.T) {
	home := t.TempDir()
	projParent := t.TempDir()
	projRoot := filepath.Join(projParent, "repo")
	if err := os.MkdirAll(projRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_DATA_HOME", "")

	vars := PathVars{Home: home, ProjectRoot: projRoot}

	for _, ancestor := range []string{"/", "/**", "/**/", "~", "~/**", "~/.config", "~/.local"} {
		for _, write := range []bool{false, true} {
			err := CheckControlPlanePath(ancestor, write, vars)
			if err == nil || !strings.Contains(err.Error(), "read and write") {
				t.Errorf("CheckControlPlanePath(%q, write=%v) = %v, want read+write aide-control error", ancestor, write, err)
			}
		}
	}

	// ~/.local/share encloses ~/.local/share/aide (write-denied dir).
	if err := CheckControlPlanePath("~/.local/share", false, vars); err != nil {
		t.Errorf("CheckControlPlanePath(~/.local/share, write=false) = %v, want nil", err)
	}
	if err := CheckControlPlanePath("~/.local/share", true, vars); err == nil || !strings.Contains(err.Error(), "aide config") {
		t.Errorf("CheckControlPlanePath(~/.local/share, write=true) = %v, want write aide-control error", err)
	}

	// Parent of ProjectRoot must remain allowed even though <ProjectRoot>/.aide.yaml is write-denied.
	if err := CheckControlPlanePath(projParent, true, vars); err != nil {
		t.Errorf("CheckControlPlanePath(projParent=%q, write=true) = %v, want nil", projParent, err)
	}

	// ChangeSet validation rejects / and /** as well.
	for _, cs := range []ChangeSet{
		{ExtraReadable: []string{"/"}},
		{ExtraReadable: []string{"/**"}},
		{ExtraWritable: []string{"/"}},
		{ExtraWritable: []string{"/**"}},
	} {
		if err := cs.ValidateWithConfigVars(&config.Config{}, "", vars); err == nil {
			t.Errorf("ValidateWithConfigVars(%+v) should reject root/wildcard control-plane enclosure", cs)
		}
	}
}

func TestChangeSetValidateAndApply_RejectsControlChars(t *testing.T) {
	base := validTestState(t)
	ctrlSamples := []struct {
		name string
		seq  string
	}{
		{"nul", "\x00"},
		{"bel", "\x07"},
		{"tab", "\t"},
		{"lf", "\n"},
		{"cr", "\r"},
		{"esc", "\x1b"},
		{"del", "\x7f"},
		{"c1_raw", "\x9b"},
		{"c1_utf8", "\u009b"},
	}

	for _, sample := range ctrlSamples {
		t.Run(sample.name, func(t *testing.T) {
			cases := []struct {
				field string
				cs    ChangeSet
			}{
				{"SessionEnv", ChangeSet{SessionEnv: map[string]string{"SAFE_VAR": "val" + sample.seq + "x"}}},
				{"ExtraReadable", ChangeSet{ExtraReadable: []string{"~/docs/" + sample.seq + "a"}}},
				{"ExtraWritable", ChangeSet{ExtraWritable: []string{"~/out/" + sample.seq + "a"}}},
				{"ExtraDenied", ChangeSet{ExtraDenied: []string{"~/.ssh/" + sample.seq + "a"}}},
				{"SessionSecretRefs.Store", ChangeSet{SessionSecretRefs: map[string]SecretRef{"TOK": {Store: "work" + sample.seq, Key: "k"}}}},
				{"SessionSecretRefs.Key", ChangeSet{SessionSecretRefs: map[string]SecretRef{"TOK": {Store: "work", Key: "k" + sample.seq}}}},
			}
			for _, tc := range cases {
				if err := tc.cs.Validate(); err == nil {
					t.Errorf("%s (%s): Validate() = nil, want error", tc.field, sample.name)
				}
				if _, err := tc.cs.Apply(base); err == nil {
					t.Errorf("%s (%s): Apply() = nil, want error", tc.field, sample.name)
				}
			}
		})
	}
}

func TestChangeSet_LocalRunAideControlPlaneAndEnvAllowAndResumeTarget(t *testing.T) {
	home := t.TempDir()
	checker := NewControlPlaneChecker(PathVars{Home: home})
	runPath := filepath.Join(home, ".local", "run", "aide", "hq-1", "s")
	if err := checker.Check(runPath, false); err == nil {
		t.Errorf("expected ~/.local/run/aide read blocked by NewControlPlaneChecker")
	}
	if err := checker.Check(runPath, true); err == nil {
		t.Errorf("expected ~/.local/run/aide write blocked by NewControlPlaneChecker")
	}

	// EnvAllow + UnsetEnvAllow hashing and DD-43 validation.
	cs1 := ChangeSet{EnvAllow: []string{"RUST_LOG", "MY_APP_*"}, Scope: ScopeSession}
	cs2 := ChangeSet{EnvAllow: []string{"MY_APP_*", "RUST_LOG"}, Scope: ScopeSession}
	if cs1.Hash() != cs2.Hash() {
		t.Error("ChangeSet.Hash must be order-independent for EnvAllow")
	}
	cfg := &config.Config{NeverAllowEnv: []string{"CORP_*"}}
	if err := (ChangeSet{EnvAllow: []string{"CORP_TOKEN"}}).ValidateWithConfig(cfg, "work"); err == nil {
		t.Error("expected never_allow_env to block CORP_TOKEN")
	}
	if err := (ChangeSet{EnvAllow: []string{"AWS_PROFILE"}, Scope: ScopeProject}).Validate(); err == nil {
		t.Error("expected ScopeProject to reject cloud credential AWS_PROFILE")
	}

	// ResumeTarget exclusivity, token validation, EligibleForProfile, and Apply.
	rtCS := ChangeSet{
		ResumeTarget: &ResumeTarget{Harness: "opencode", HarnessSessionID: "ses_01JXYZ"},
	}
	if err := rtCS.ValidateWithConfig(cfg, "work"); err != nil {
		t.Fatalf("valid ResumeTarget failed ValidateWithConfig: %v", err)
	}
	if err := (ChangeSet{
		ResumeTarget: &ResumeTarget{Harness: "agy", HarnessSessionID: "550e8400-e29b-41d4-a716-446655440000"},
	}).ValidateWithConfig(cfg, "work"); err == nil {
		t.Error("expected agy ResumeTarget rejected on named profile work")
	}
	if err := (ChangeSet{
		ResumeTarget: &ResumeTarget{Harness: "claude", HarnessSessionID: "../escape"},
	}).Validate(); err == nil {
		t.Error("expected invalid session token rejected")
	}
	if err := (ChangeSet{
		WithCaps:     []string{"docker"},
		ResumeTarget: &ResumeTarget{Harness: "claude", HarnessSessionID: "550e8400-e29b-41d4-a716-446655440000"},
	}).Validate(); err == nil {
		t.Error("expected ResumeTarget + WithCaps rejected as mutually exclusive")
	}
	if err := (ChangeSet{
		Scope:        ScopeProject,
		ResumeTarget: &ResumeTarget{Harness: "claude", HarnessSessionID: "550e8400-e29b-41d4-a716-446655440000"},
	}).Validate(); err == nil {
		t.Error("expected ResumeTarget with ScopeProject rejected")
	}

	base, err := NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base.CWD = "/tmp/repo"
	base.ProjectRoot = "/tmp/repo"
	base.Harness = "claude"
	base.Gateway = "anthropic"
	base.UserArgs = []string{"--model", "opus"}
	next, err := rtCS.Apply(base)
	if err != nil {
		t.Fatalf("Apply(ResumeTarget) error: %v", err)
	}
	if next.Agent != "opencode" || next.Harness != "opencode" || next.HarnessSessionID != "ses_01JXYZ" || next.Gateway != "" || len(next.UserArgs) != 0 {
		t.Errorf("unexpected Apply(ResumeTarget) state: %+v", next)
	}
}

func TestCheckControlPlanePath_TrimsWhitespaceXDGEnv(t *testing.T) {
	home := t.TempDir()
	projRoot := t.TempDir()
	xdgState := t.TempDir()
	xdgConfig := t.TempDir()
	xdgData := t.TempDir()

	t.Setenv("XDG_STATE_HOME", " "+xdgState+" ")
	t.Setenv("XDG_CONFIG_HOME", "\t"+xdgConfig+"\t")
	t.Setenv("XDG_DATA_HOME", "  "+xdgData+"  ")

	vars := PathVars{Home: home, ProjectRoot: projRoot}

	for _, rw := range []string{
		filepath.Join(xdgState, "aide", "ui-bridge.key"),
		filepath.Join(xdgConfig, "aide", "secrets", "prod"),
	} {
		if err := CheckControlPlanePath(rw, false, vars); err == nil || !strings.Contains(err.Error(), "aide-control") {
			t.Errorf("CheckControlPlanePath(%q, write=false) = %v, want aide-control error", rw, err)
		}
	}
	for _, wo := range []string{
		filepath.Join(xdgConfig, "aide", "config.yaml"),
		filepath.Join(xdgData, "aide", "trust.json"),
	} {
		if err := CheckControlPlanePath(wo, true, vars); err == nil || !strings.Contains(err.Error(), "aide-control") {
			t.Errorf("CheckControlPlanePath(%q, write=true) = %v, want aide-control error", wo, err)
		}
	}
	if got := CheckGuardPathWarning(filepath.Join(xdgState, "herdr"), true, []string{"multiplexer"}, vars); !strings.Contains(got, "multiplexer") {
		t.Errorf("CheckGuardPathWarning(herdr) = %q, want multiplexer warning", got)
	}
}

func TestResumeTarget_ThreeModesValidateHashAndApply(t *testing.T) {
	cfg := &config.Config{}

	// 1. Validate all 3 modes + rejection cases.
	validCases := []struct {
		name string
		cs   ChangeSet
	}{
		{
			name: "native",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeNative, Harness: "claude", HarnessSessionID: "sess-1"}},
		},
		{
			name: "fresh empty session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "claude"}},
		},
		{
			name: "fresh with valid session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "codex", HarnessSessionID: "sess-ignored"}},
		},
		{
			name: "cross-harness handoff",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude", HarnessSessionID: "sess-src-1"}},
		},
		{
			name: "same-harness handoff",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "claude", SourceHarness: "claude", HarnessSessionID: "sess-src-1"}},
		},
	}
	for _, tc := range validCases {
		t.Run("valid/"+tc.name, func(t *testing.T) {
			if err := tc.cs.ValidateWithConfig(cfg, "work"); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}

	invalidCases := []struct {
		name string
		cs   ChangeSet
	}{
		{
			name: "native empty session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeNative, Harness: "claude"}},
		},
		{
			name: "handoff missing source harness",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", HarnessSessionID: "sess-1"}},
		},
		{
			name: "handoff missing session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude"}},
		},
		{
			name: "handoff invalid session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude", HarnessSessionID: "../escape"}},
		},
		{
			name: "handoff control char source harness",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude\n", HarnessSessionID: "sess-1"}},
		},
		{
			name: "fresh invalid session id",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "claude", HarnessSessionID: "../escape"}},
		},
		{
			name: "unknown mode",
			cs:   ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeMode(99), Harness: "claude", HarnessSessionID: "sess-1"}},
		},
		{
			name: "handoff mutually exclusive with Gateway",
			cs:   ChangeSet{Gateway: "gw", ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude", HarnessSessionID: "sess-1"}},
		},
		{
			name: "fresh mutually exclusive with WithCaps",
			cs:   ChangeSet{WithCaps: []string{"k8s"}, ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "claude"}},
		},
	}
	for _, tc := range invalidCases {
		t.Run("invalid/"+tc.name, func(t *testing.T) {
			if err := tc.cs.Validate(); err == nil {
				t.Fatalf("expected Validate() error for %+v", tc.cs.ResumeTarget)
			}
		})
	}

	// Ineligible source_harness rejected by ValidateWithConfig.
	ineligSrc := ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "claude", SourceHarness: "agy", HarnessSessionID: "550e8400-e29b-41d4-a716-446655440000"}}
	if err := ineligSrc.ValidateWithConfig(cfg, "work"); err == nil {
		t.Fatal("expected ineligible source_harness agy rejected on profile work")
	}

	// 2. Hash determinism across JSON round-trip and distinctness across all fields.
	csNative := ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeNative, Harness: "claude", HarnessSessionID: "s1"}}
	csFresh := ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "claude", HarnessSessionID: "s1"}}
	csHandoffA := ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "claude", HarnessSessionID: "s1", SourceHarness: "codex"}}
	csHandoffB := ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "claude", HarnessSessionID: "s1", SourceHarness: "pi"}}
	hashes := map[string]string{
		"nil":      (ChangeSet{}).Hash(),
		"native":   csNative.Hash(),
		"fresh":    csFresh.Hash(),
		"handoffA": csHandoffA.Hash(),
		"handoffB": csHandoffB.Hash(),
	}
	seen := make(map[string]string)
	for k, h := range hashes {
		if prev, dup := seen[h]; dup {
			t.Fatalf("hash collision between %s and %s: %s", prev, k, h)
		}
		seen[h] = k
	}
	raw, err := json.Marshal(csHandoffA)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ChangeSet
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Hash() != csHandoffA.Hash() {
		t.Fatalf("hash changed across JSON round-trip: %s vs %s", decoded.Hash(), csHandoffA.Hash())
	}

	// 3. Apply semantics: gateway preserved on same harness, cleared on different harness,
	// and HarnessSessionID cleared for Fresh and CrossHarnessHandoff.
	base, err := NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base.CWD = "/tmp/repo"
	base.ProjectRoot = "/tmp/repo"
	base.Agent = "claude"
	base.Harness = "claude"
	base.HarnessSessionID = "old-claude-sid"
	base.Gateway = "anthropic-gw"
	base.UserArgs = []string{"--model", "opus"}

	nextNativeSame, err := (ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeNative, Harness: "claude", HarnessSessionID: "new-claude-sid"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply native same-harness: %v", err)
	}
	if nextNativeSame.Gateway != "anthropic-gw" || nextNativeSame.HarnessSessionID != "new-claude-sid" || len(nextNativeSame.UserArgs) != 0 {
		t.Fatalf("unexpected native same-harness state: %+v", nextNativeSame)
	}

	nextFreshSame, err := (ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "claude", HarnessSessionID: "should-be-cleared"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply fresh same-harness: %v", err)
	}
	if nextFreshSame.Gateway != "anthropic-gw" || nextFreshSame.HarnessSessionID != "" || len(nextFreshSame.UserArgs) != 0 {
		t.Fatalf("unexpected fresh same-harness state: %+v", nextFreshSame)
	}

	nextFreshDiff, err := (ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeFresh, Harness: "codex"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply fresh diff-harness: %v", err)
	}
	if nextFreshDiff.Gateway != "" || nextFreshDiff.Harness != "codex" || nextFreshDiff.HarnessSessionID != "" {
		t.Fatalf("unexpected fresh diff-harness state: %+v", nextFreshDiff)
	}

	nextHandoffSame, err := (ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "claude", SourceHarness: "codex", HarnessSessionID: "foreign-codex-sid"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply handoff same-harness: %v", err)
	}
	if nextHandoffSame.Gateway != "anthropic-gw" || nextHandoffSame.Harness != "claude" || nextHandoffSame.HarnessSessionID != "" {
		t.Fatalf("unexpected handoff same-harness state: %+v", nextHandoffSame)
	}

	nextHandoffDiff, err := (ChangeSet{ResumeTarget: &ResumeTarget{Mode: ResumeModeCrossHarnessHandoff, Harness: "codex", SourceHarness: "claude", HarnessSessionID: "foreign-claude-sid"}}).Apply(base)
	if err != nil {
		t.Fatalf("Apply handoff diff-harness: %v", err)
	}
	if nextHandoffDiff.Gateway != "" || nextHandoffDiff.Harness != "codex" || nextHandoffDiff.HarnessSessionID != "" {
		t.Fatalf("unexpected handoff diff-harness state: %+v", nextHandoffDiff)
	}
}

func TestMatchesPathContainedWithVars(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	secretSub := filepath.Join(repo, ".secret")
	hooksDir := filepath.Join(repo, ".git", "hooks")
	clientRestricted := filepath.Join(home, "clients", "acme", "restricted")
	clientRestrictedSub := filepath.Join(clientRestricted, "nested")
	clientOpen := filepath.Join(home, "clients", "acme", "open")
	clientSibling := filepath.Join(home, "clients", "acme", "restricted-other")
	runtimeDir := filepath.Join(home, "run")
	runtimeSecret := filepath.Join(runtimeDir, "secret")
	realDenied := filepath.Join(home, "real-denied")
	linkToDenied := filepath.Join(home, "link-denied")

	for _, d := range []string{secretSub, hooksDir, clientRestrictedSub, clientOpen, clientSibling, runtimeSecret, realDenied} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realDenied, linkToDenied); err != nil {
		t.Fatal(err)
	}

	vars := PathVars{Home: home, ProjectRoot: repo, RuntimeDir: runtimeDir}

	tests := []struct {
		name   string
		target string
		denied []string
		want   bool
	}{
		{"exact denied", clientRestricted, []string{"~/clients/acme/restricted"}, true},
		{"descendant of denied", clientRestrictedSub, []string{"~/clients/acme/restricted"}, true},
		{"sibling prefix not denied", clientSibling, []string{"~/clients/acme/restricted"}, false},
		{"subpath inside target not matched (reverse)", repo, []string{"{{ .project_root }}/.secret", ".git/hooks"}, false},
		{"exact subpath denied", secretSub, []string{"{{ .project_root }}/.secret"}, true},
		{"glob matches exact", clientRestricted, []string{"~/clients/*/restricted"}, true},
		{"glob matches descendant", clientRestrictedSub, []string{"~/clients/*/restricted"}, true},
		{"glob with trailing subtree matches", clientRestrictedSub, []string{"~/clients/*/restricted/**"}, true},
		{"glob does not match open sibling", clientOpen, []string{"~/clients/*/restricted"}, false},
		{"unmatched glob returns false", clientOpen, []string{"~/clients/*/nope"}, false},
		{"runtime_dir template expansion", runtimeSecret, []string{"{{ .runtime_dir }}/secret"}, true},
		{"symlink target resolves to denied", linkToDenied, []string{realDenied}, true},
		{"symlink denied matches real target", realDenied, []string{linkToDenied}, true},
		{"empty target", "", []string{"~/clients"}, false},
		{"empty denied", repo, nil, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := MatchesPathContainedWithVars(tc.target, tc.denied, vars)
			if got != tc.want {
				t.Errorf("MatchesPathContainedWithVars(%q, %v) = %v, want %v", tc.target, tc.denied, got, tc.want)
			}
		})
	}
}
