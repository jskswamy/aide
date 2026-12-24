package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestPolicyFromConfig_EnforcesCustomGuards(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	home := t.TempDir()
	for _, d := range []string{".config/audit", ".config/team-vault"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := guards.SetCustomGuards(map[string]guards.CustomGuardConfig{
		"audit-logs": {Type: "default", Paths: []string{"~/.config/audit"}},
		"team-vault": {Type: "opt-in", Paths: []string{"~/.config/team-vault"}},
	}); err != nil {
		t.Fatal(err)
	}

	policy, _, err := PolicyFromConfig(&config.SandboxPolicy{GuardsExtra: []string{"team-vault"}}, Paths{HomeDir: home, ProjectRoot: t.TempDir()})
	if err != nil {
		t.Fatalf("PolicyFromConfig: %v", err)
	}
	if len(policy.CustomGuards) != 2 {
		t.Errorf("policy.CustomGuards = %v, want both definitions for the sandbox child", policy.CustomGuards)
	}
	var protected []string
	for _, r := range EvaluateGuards(policy) {
		protected = append(protected, r.Protected...)
	}
	for _, want := range []string{filepath.Join(home, ".config/audit"), filepath.Join(home, ".config/team-vault")} {
		if !slices.Contains(protected, want) {
			t.Errorf("protected paths %v missing %s", protected, want)
		}
	}
}

func TestPolicyFromConfigWithCustomGuards_IsolatedFromGlobalRegistry(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	home := t.TempDir()
	proj := t.TempDir()
	for _, d := range []string{".config/global-stale", ".config/local-default", ".config/local-optin"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := guards.SetCustomGuards(map[string]guards.CustomGuardConfig{
		"global-stale": {Type: "default", Paths: []string{"~/.config/global-stale"}},
	}); err != nil {
		t.Fatal(err)
	}

	localDefs := map[string]guards.CustomGuardConfig{
		"local-default": {Type: "default", Paths: []string{"~/.config/local-default"}},
		"local-optin":   {Type: "opt-in", Paths: []string{"~/.config/local-optin"}},
	}

	policy, _, err := PolicyFromConfigWithCustomGuards(
		&config.SandboxPolicy{GuardsExtra: []string{"local-optin"}},
		Paths{HomeDir: home, ProjectRoot: proj},
		localDefs,
	)
	if err != nil {
		t.Fatalf("PolicyFromConfigWithCustomGuards: %v", err)
	}
	if slices.Contains(policy.Guards, "global-stale") {
		t.Errorf("policy.Guards leaked global-stale: %v", policy.Guards)
	}
	if _, leaked := policy.CustomGuards["global-stale"]; leaked {
		t.Errorf("policy.CustomGuards leaked global-stale: %v", policy.CustomGuards)
	}

	var protected []string
	for _, r := range EvaluateGuardsWithCustomGuards(policy, localDefs) {
		protected = append(protected, r.Protected...)
	}
	for _, want := range []string{filepath.Join(home, ".config/local-default"), filepath.Join(home, ".config/local-optin")} {
		if !slices.Contains(protected, want) {
			t.Errorf("protected %v missing %s", protected, want)
		}
	}
	if slices.Contains(protected, filepath.Join(home, ".config/global-stale")) {
		t.Errorf("protected %v leaked global-stale path", protected)
	}

	// nil SandboxPolicy still enforces type:default custom guards and ignores global-stale.
	nilPolicy, _, err := PolicyFromConfigWithCustomGuards(nil, Paths{HomeDir: home, ProjectRoot: proj}, localDefs)
	if err != nil {
		t.Fatalf("PolicyFromConfigWithCustomGuards(nil): %v", err)
	}
	if !slices.Contains(nilPolicy.Guards, "local-default") || slices.Contains(nilPolicy.Guards, "global-stale") {
		t.Errorf("nilPolicy.Guards = %v, want local-default without global-stale", nilPolicy.Guards)
	}

	// Invalid customDefs fails closed.
	if _, _, err := PolicyFromConfigWithCustomGuards(nil, Paths{HomeDir: home, ProjectRoot: proj}, map[string]guards.CustomGuardConfig{
		"bad": {Type: "always", Paths: []string{"~/.x"}},
	}); err == nil {
		t.Fatal("expected error for invalid customDefs with type always")
	}

	// Global registry must remain unchanged.
	if got := guards.CustomGuardConfigs(); len(got) != 1 || got["global-stale"].Type != "default" {
		t.Errorf("global registry mutated: %v", got)
	}

	// Concurrent evaluations with disjoint custom guard sets must be race-free.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := "local-default"
			dir := ".config/local-default"
			if idx%2 == 1 {
				name = "local-optin"
				dir = ".config/local-optin"
			}
			defs := map[string]guards.CustomGuardConfig{
				name: {Type: "default", Paths: []string{"~/" + dir}},
			}
			p, _, err := PolicyFromConfigWithCustomGuards(&config.SandboxPolicy{}, Paths{HomeDir: home, ProjectRoot: proj}, defs)
			if err != nil {
				t.Errorf("concurrent PolicyFromConfigWithCustomGuards: %v", err)
				return
			}
			_ = EvaluateGuardsWithCustomGuards(p, defs)
		}(i)
	}
	wg.Wait()
}

func TestDefaultGuardsWithCustom_EnforcedWithoutGlobalRegistration(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	if err := guards.SetCustomGuards(nil); err != nil {
		t.Fatalf("clear global custom guards: %v", err)
	}
	defs := map[string]guards.CustomGuardConfig{
		"repo-secret-subtree": {Type: "default", Paths: []string{"~/protected-subtree"}},
	}
	names := DefaultGuardsWithCustom(defs)
	found := false
	for _, n := range names {
		if n == "repo-secret-subtree" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected repo-secret-subtree in DefaultGuardsWithCustom, got %v", names)
	}
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "protected-subtree"), 0o700); err != nil {
		t.Fatal(err)
	}
	pol := Policy{
		Guards:       names,
		CustomGuards: defs,
		HomeDir:      home,
		ProjectRoot:  t.TempDir(),
	}
	if profile, err := NewSandbox().GenerateProfile(pol); err == nil && profile != "" {
		if !strings.Contains(profile, "protected-subtree") {
			t.Fatalf("expected generated profile to include unregistered custom guard path, got:\n%s", profile)
		}
	}
}

func TestDeriveGrantedPathSet_CustomGuardReadOnlyStripsAgentVouchedChild(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	proj := filepath.Join(base, "repo")
	privateDir := filepath.Join(proj, "private")
	privateClaude := filepath.Join(privateDir, "claude")
	aideClaude := filepath.Join(home, ".config", "aide", "claude")
	for _, d := range []string{privateClaude, aideClaude} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	defs := map[string]guards.CustomGuardConfig{
		"private-dir": {Type: "default", Paths: []string{privateDir}},
	}
	policy := Policy{
		Guards:        []string{"aide-control", "private-dir"},
		CustomGuards:  defs,
		HomeDir:       home,
		ProjectRoot:   proj,
		ExtraReadable: []string{privateDir},
		agentWritable: []string{privateClaude, aideClaude},
	}

	gps := DeriveGrantedPathSet(policy)
	if containsPath(gps.Writable, privateClaude) {
		t.Errorf("agent-vouched child %q inside read-only custom guard must NOT stay Writable: %v", privateClaude, gps.Writable)
	}
	if !containsPath(gps.Readable, privateDir) {
		t.Errorf("read-only custom guard %q must stay Readable: %v", privateDir, gps.Readable)
	}
	if !containsPath(gps.WriteDenied, privateDir) {
		t.Errorf("read-only custom guard %q must be in WriteDenied: %v", privateDir, gps.WriteDenied)
	}
	if !containsPath(gps.Writable, aideClaude) {
		t.Errorf("aide-control agent-vouched child %q must stay Writable: %v", aideClaude, gps.Writable)
	}
}
