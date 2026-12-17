package provision_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/provision"
)

// minimal config: one context with one declared plugin. The
// declare-only shape is sufficient for desired-set computation; the
// drift check only cares about key membership, not shape.
func driftTestConfig(t *testing.T, dir string, contextName string, plugins []string) (*config.Config, string) {
	t.Helper()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("agents:\n  claude:\n    binary: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "profiles", contextName+".yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(plugins) > 0 {
		body := "plugins:\n"
		for _, p := range plugins {
			body += "  " + p + ": ~\n"
		}
		if err := os.WriteFile(filepath.Join(dir, "provisioning.yaml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	return cfg, cfgPath
}

func TestDriftPerContextHash(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := driftTestConfig(t, dir, "alpha", nil)
	statePath := filepath.Join(dir, "managed.json")
	h, _ := provision.ConfigHash(cfgPath)
	_ = provision.SaveState(statePath, &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"alpha": {ConfigHash: h, SyncedAt: time.Now()},
		},
	})

	got, err := provision.DriftStatus(cfg, cfgPath, statePath, "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftNone {
		t.Errorf("expected DriftNone immediately after sync, got %v", got)
	}

	if err := os.WriteFile(filepath.Join(dir, "profiles", "beta.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg2, err := config.Load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err = provision.DriftStatus(cfg2, cfgPath, statePath, "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftConfigChanged {
		t.Errorf("expected DriftConfigChanged after config edit, got %v", got)
	}
}

// Bug case: when default-context sync writes its own hash, prod's
// drift status must NOT switch to "none". Pre-fix, ConfigHash lived
// at state root so default's sync clobbered prod's signal.
func TestDriftPerContextIsolatedFromOtherContexts(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("agents:\n  claude:\n    binary: claude\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "profiles"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "profiles", "prod.yaml"), []byte("agent: claude\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "provisioning.yaml"), []byte("plugins:\n  jskswamy/aide: ~\n"), 0o600)
	cfg, err := config.Load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "managed.json")
	h, _ := provision.ConfigHash(cfgPath)
	// default synced, prod never did.
	_ = provision.SaveState(statePath, &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"default": {
				ConfigHash:   h,
				SyncedAt:     time.Now(),
				Marketplaces: map[string]provision.ManagedItem{"jskswamy/aide": {InstalledAt: time.Now()}},
			},
		},
	})

	got, err := provision.DriftStatus(cfg, cfgPath, statePath, "prod", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftNeverSynced {
		t.Errorf("expected DriftNeverSynced for prod (default's sync should not affect prod), got %v", got)
	}
}

// Per-context shortfall: state.Contexts[ctx] exists, hash matches,
// but the managed set is smaller than desired (e.g. user added a
// plugin to config without running sync). DriftStatus should still
// fire DriftConfigChanged because there is install work pending.
func TestDriftShortfallWhenManagedSetIncomplete(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := driftTestConfig(t, dir, "alpha", []string{"foo/marketplace-a", "foo/marketplace-b"})
	statePath := filepath.Join(dir, "managed.json")
	h, _ := provision.ConfigHash(cfgPath)
	// state records only one of the two declared marketplaces.
	_ = provision.SaveState(statePath, &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"alpha": {
				ConfigHash:   h,
				SyncedAt:     time.Now(),
				Marketplaces: map[string]provision.ManagedItem{"foo/marketplace-a": {InstalledAt: time.Now()}},
			},
		},
	})

	got, err := provision.DriftStatus(cfg, cfgPath, statePath, "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftConfigChanged {
		t.Errorf("expected DriftConfigChanged for shortfall, got %v", got)
	}
}

func TestDriftShortfallWhenHookNotSynced(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("agents:\n  claude:\n    binary: claude\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "profiles"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "profiles", "alpha.yaml"), []byte("agent: claude\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "provisioning.yaml"), []byte("hooks:\n  pre_tool:\n    - command: rtk hook claude\n"), 0o600)
	cfg, err := config.Load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "managed.json")
	h, _ := provision.ConfigHash(cfgPath)
	// Hash matches (looks current) but no hooks in managed state.
	_ = provision.SaveState(statePath, &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"alpha": {ConfigHash: h, SyncedAt: time.Now()},
		},
	})

	got, err := provision.DriftStatus(cfg, cfgPath, statePath, "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftConfigChanged {
		t.Errorf("expected DriftConfigChanged for hook shortfall, got %v", got)
	}
}

func TestDriftMissingStateEmptyDesiredMeansNone(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := driftTestConfig(t, dir, "alpha", nil)
	got, err := provision.DriftStatus(cfg, cfgPath, filepath.Join(dir, "absent.json"), "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftNone {
		t.Errorf("expected DriftNone when desired set is empty, got %v", got)
	}
}

func TestDriftMissingStateWithDesiredMeansNeverSynced(t *testing.T) {
	dir := t.TempDir()
	cfg, cfgPath := driftTestConfig(t, dir, "alpha", []string{"foo/marketplace-a"})
	got, err := provision.DriftStatus(cfg, cfgPath, filepath.Join(dir, "absent.json"), "alpha", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftNeverSynced {
		t.Errorf("expected DriftNeverSynced when desired items exist, got %v", got)
	}
}

// TestDriftStatusAgentDirHookNoFalsePositive verifies that when a hook
// command uses {agent_dir} in config and managed state records the resolved
// path, DriftStatus returns DriftNone (not DriftConfigChanged).
// Without the fix (passing agentDir to ResolveDesired), the desired set
// contains "{agent_dir}/hooks/my-hook" which never matches the managed
// "/home/user/.claude/hooks/my-hook", producing a false positive.
func TestDriftStatusAgentDirHookNoFalsePositive(t *testing.T) {
	fakeHome := "/home/user"
	fakeAgentDir := fakeHome + "/.claude"

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	_ = os.WriteFile(cfgPath, []byte("agents:\n  claude:\n    binary: claude\n"), 0o600)
	_ = os.MkdirAll(filepath.Join(dir, "profiles"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "profiles", "alpha.yaml"), []byte("agent: claude\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "provisioning.yaml"), []byte("hooks:\n  pre_tool:\n    - command: \"{agent_dir}/hooks/my-hook\"\n"), 0o600)
	cfg, err := config.Load(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "managed.json")
	h, _ := provision.ConfigHash(cfgPath)
	// Managed state records the resolved absolute path (as sync would write it).
	resolvedCmd := fakeAgentDir + "/hooks/my-hook"
	_ = provision.SaveState(statePath, &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"alpha": {
				ConfigHash: h,
				SyncedAt:   time.Now(),
				Hooks: []provision.ManagedHook{
					{Event: "pre_tool", Command: resolvedCmd},
				},
			},
		},
	})

	got, err := provision.DriftStatus(cfg, cfgPath, statePath, "alpha", fakeAgentDir, fakeHome)
	if err != nil {
		t.Fatal(err)
	}
	if got != provision.DriftNone {
		t.Errorf("expected DriftNone (no false positive for {agent_dir} hook), got %v", got)
	}
}

func TestConfigHash_IncludesSplitFiles(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	workPath := filepath.Join(dir, "profiles", "work.yaml")
	if err := os.WriteFile(workPath, []byte("agent: claude\nconfig_dir_name: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h1, err := provision.ConfigHash(cfgPath)
	if err != nil || h1 == "" {
		t.Fatalf("ConfigHash() = %q, %v", h1, err)
	}
	// Editing profiles/work.yaml must change ConfigHash even when config.yaml is untouched
	if err := os.WriteFile(workPath, []byte("agent: claude\nconfig_dir_name: work\ncapabilities: [docker]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h2, err := provision.ConfigHash(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h2 {
		t.Errorf("ConfigHash did not change when profiles/work.yaml changed: %s", h1)
	}
}
