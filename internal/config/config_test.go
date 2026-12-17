package config

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestLoad_FullConfig(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	configYAML := `default_profile: personal
agents:
  claude:
    binary: claude
`
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(configYAML), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "personal.yaml"), []byte("agent: claude\nenv:\n  KEY: value\nmcp_servers: [git]\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte("agent: claude\nenv:\n  KEY: work-value\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if len(cfg.Contexts) < 2 {
		t.Errorf("expected at least 2 contexts, got %d", len(cfg.Contexts))
	}
	if _, ok := cfg.Contexts["personal"]; !ok {
		t.Error("expected 'personal' context")
	}
	if _, ok := cfg.Contexts["work"]; !ok {
		t.Error("expected 'work' context")
	}
	if cfg.Agents["claude"].Binary != "claude" {
		t.Errorf("expected agent binary 'claude', got %q", cfg.Agents["claude"].Binary)
	}
}

func TestLoad_WithProjectOverride(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	// Global config
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: claude\nenv:\n  KEY: global-value\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Project override (.aide.yaml)
	overrideYAML := `agent: codex
env:
  PROJECT_KEY: project-value
mcp_servers: [git]
`
	if err := os.WriteFile(filepath.Join(projectDir, ".aide.yaml"), []byte(overrideYAML), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ProjectOverride == nil {
		t.Fatal("expected ProjectOverride to be non-nil")
	}
	if cfg.ProjectOverride.Agent != "codex" {
		t.Errorf("expected override agent 'codex', got %q", cfg.ProjectOverride.Agent)
	}
	if cfg.ProjectOverride.Env["PROJECT_KEY"] != "project-value" {
		t.Errorf("expected override env PROJECT_KEY='project-value', got %q", cfg.ProjectOverride.Env["PROJECT_KEY"])
	}
	if len(cfg.ProjectOverride.MCPServers) != 1 || cfg.ProjectOverride.MCPServers[0] != "git" {
		t.Errorf("expected override mcp_servers [git], got %v", cfg.ProjectOverride.MCPServers)
	}
}

func TestLoad_ProjectOverrideOnlyAgent(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0644); err != nil {
		t.Fatal(err)
	}

	overrideYAML := `agent: codex
`
	if err := os.WriteFile(filepath.Join(projectDir, ".aide.yaml"), []byte(overrideYAML), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ProjectOverride == nil {
		t.Fatal("expected ProjectOverride to be non-nil")
	}
	if cfg.ProjectOverride.Agent != "codex" {
		t.Errorf("expected override agent 'codex', got %q", cfg.ProjectOverride.Agent)
	}
	if len(cfg.ProjectOverride.Env) != 0 {
		t.Errorf("expected empty override env, got %v", cfg.ProjectOverride.Env)
	}
}

func TestLoad_NoConfigFile(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()
	t.Setenv("PATH", t.TempDir())

	// No config.yaml written and no known agent on PATH
	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("expected no error for missing config, got %v", err)
	}

	// Should return empty config when no agent is on PATH
	if len(cfg.Agents) != 0 || len(cfg.Contexts) != 0 {
		t.Errorf("expected empty config, got agents=%d contexts=%d", len(cfg.Agents), len(cfg.Contexts))
	}
}

func TestLoad_EmptyConfigDirSynthesizesDefaultAndLoadsProjectConfig(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)
	if err := os.WriteFile(filepath.Join(projectDir, ".aide.yaml"), []byte("capabilities:\n  - docker\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if !cfg.SynthesizedDefault || !cfg.SynthesizedDefaultContext {
		t.Errorf("SynthesizedDefault=%v SynthesizedDefaultContext=%v, want true/true", cfg.SynthesizedDefault, cfg.SynthesizedDefaultContext)
	}
	if cfg.DefaultContext != DefaultProfileName {
		t.Errorf("DefaultContext = %q, want %q", cfg.DefaultContext, DefaultProfileName)
	}
	if len(cfg.Agents) != 0 {
		t.Errorf("expected cfg.Agents not mutated in memory by Load, got %v", cfg.Agents)
	}
	defCtx, ok := cfg.Contexts[DefaultProfileName]
	if !ok || defCtx.Agent != "claude" || defCtx.SelectsConfigDir() {
		t.Errorf("Contexts[default] = %+v (ok=%v), want agent=claude SelectsConfigDir=false", defCtx, ok)
	}
	if cfg.ProjectOverride == nil || len(cfg.ProjectOverride.Capabilities) != 1 || cfg.ProjectOverride.Capabilities[0] != "docker" {
		t.Errorf("expected .aide.yaml loaded even when configDir is empty, got %+v", cfg.ProjectOverride)
	}
}

func TestLoad_NoProjectOverride(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ProjectOverride != nil {
		t.Error("expected ProjectOverride to be nil when no .aide.yaml exists")
	}
}

func TestLoad_InvalidYAML(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	invalidYAML := `{invalid: yaml: [broken`
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(invalidYAML), 0644); err != nil {
		t.Fatal(err)
	}

	_, err := Load(configDir, projectDir)
	if err == nil {
		t.Fatal("expected error for invalid YAML")
	}
}

func TestLoad_ProjectOverrideInParentDir(t *testing.T) {
	configDir := t.TempDir()

	// Create a git repo as the project root
	projectRoot := t.TempDir()
	gitDir := filepath.Join(projectRoot, ".git")
	if err := os.Mkdir(gitDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Create a subdirectory
	subDir := filepath.Join(projectRoot, "sub", "deep")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}

	// Write global config
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0644); err != nil {
		t.Fatal(err)
	}

	// Write .aide.yaml in the project root (parent of subDir)
	overrideYAML := `agent: codex
`
	if err := os.WriteFile(filepath.Join(projectRoot, ".aide.yaml"), []byte(overrideYAML), 0644); err != nil {
		t.Fatal(err)
	}

	// Load from subDir — should walk up and find .aide.yaml in projectRoot
	cfg, err := Load(configDir, subDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	if cfg.ProjectOverride == nil {
		t.Fatal("expected ProjectOverride to be non-nil (found in parent dir)")
	}
	if cfg.ProjectOverride.Agent != "codex" {
		t.Errorf("expected override agent 'codex', got %q", cfg.ProjectOverride.Agent)
	}
}

func TestLoad_PreferencesTUIKeyValidation(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	// Invalid global tui_key fails Load.
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("preferences:\n  tui_key: alt+x\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configDir, projectDir); err == nil {
		t.Fatal("expected Load error for invalid global preferences.tui_key")
	}

	// Valid global tui_key passes Load.
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("preferences:\n  tui_key: ctrl+k\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load valid tui_key error = %v", err)
	}
	if cfg.Preferences == nil || cfg.Preferences.TUIKey != "ctrl+k" {
		t.Errorf("Preferences.TUIKey = %+v, want ctrl+k", cfg.Preferences)
	}

	// Invalid project .aide.yaml tui_key fails Load and LoadProjectOverrideFile.
	projFile := filepath.Join(projectDir, ".aide.yaml")
	for _, bad := range []string{"   ", " ctrl+]", "ctrl+] ", "ctrl+\u212A"} {
		if err := os.WriteFile(projFile, []byte("preferences:\n  tui_key: "+fmt.Sprintf("%q", bad)+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadProjectOverrideFile(projFile); err == nil {
			t.Fatalf("expected LoadProjectOverrideFile error for invalid preferences.tui_key %q", bad)
		}
		if _, err := Load(configDir, projectDir); err == nil {
			t.Fatalf("expected Load error for invalid project preferences.tui_key %q", bad)
		}
	}
}

func TestParsePrefixKey(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in     string
		wantB  byte
		wantOK bool
	}{
		{"", 0, false},
		{"none", 0, false},
		{"NONE", 0, false},
		{"ctrl+b", 0x02, true},
		{"CTRL+]", 0x1D, true},
	} {
		b, ok, err := ParsePrefixKey(tc.in)
		if err != nil {
			t.Errorf("ParsePrefixKey(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if b != tc.wantB || ok != tc.wantOK {
			t.Errorf("ParsePrefixKey(%q) = (0x%02x, %v), want (0x%02x, %v)", tc.in, b, ok, tc.wantB, tc.wantOK)
		}
	}

	for _, bad := range []string{" ", " none", "none ", "alt+b", " ctrl+b", "ctrl+b ", "ctrl+space", "ctrl+\u212A"} {
		if _, _, err := ParsePrefixKey(bad); err == nil {
			t.Errorf("ParsePrefixKey(%q) = nil error, want error", bad)
		}
	}
}

func TestParseActionBinding(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want ActionBinding
	}{
		{"m", ActionBinding{Key: 'm', IsDirectChord: false}},
		{"M", ActionBinding{Key: 'm', IsDirectChord: false}},
		{"1", ActionBinding{Key: '1', IsDirectChord: false}},
		{"[", ActionBinding{Key: '[', IsDirectChord: false}},
		{"\\", ActionBinding{Key: '\\', IsDirectChord: false}},
		{"ctrl+p", ActionBinding{Key: 0x10, IsDirectChord: true}},
		{"CTRL+]", ActionBinding{Key: 0x1D, IsDirectChord: true}},
	} {
		got, err := ParseActionBinding(tc.in, "preferences.bindings.menu")
		if err != nil {
			t.Errorf("ParseActionBinding(%q) unexpected error: %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseActionBinding(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
	}

	for _, bad := range []string{"", " ", " m", "m ", "alt+c", "ab", "ctrl+", "ctrl+space", "\x01", "é"} {
		if got, err := ParseActionBinding(bad, "preferences.bindings.menu"); err == nil {
			t.Errorf("ParseActionBinding(%q) = %+v, want error", bad, got)
		}
	}
}

func TestPreferences_PrefixBindingsAndResolve(t *testing.T) {
	t.Parallel()

	def := ResolvePreferences(nil, nil)
	if def.Prefix != DefaultPrefixKey {
		t.Errorf("default Prefix = %q, want %q", def.Prefix, DefaultPrefixKey)
	}
	wantDef := DefaultKeyBindings()
	if def.Bindings == nil || *def.Bindings != wantDef {
		t.Errorf("default Bindings = %+v, want %+v", def.Bindings, wantDef)
	}

	global := &Preferences{
		Prefix:   "ctrl+a",
		Bindings: &KeyBindings{Menu: "p", Reload: "ctrl+r"},
	}
	project := &Preferences{
		Bindings: &KeyBindings{Sandbox: "x"},
	}
	resolved := ResolvePreferences(global, project)
	if resolved.Prefix != "ctrl+a" {
		t.Errorf("resolved Prefix = %q, want ctrl+a", resolved.Prefix)
	}
	if resolved.Bindings.Menu != "p" || resolved.Bindings.Reload != "ctrl+r" || resolved.Bindings.Sandbox != "x" || resolved.Bindings.Capabilities != "c" {
		t.Errorf("resolved Bindings = %+v", resolved.Bindings)
	}

	// Prefix "none" disables prefix and is preserved by ResolvePreferences.
	if disabled := ResolvePreferences(&Preferences{Prefix: "none"}, nil); disabled.Prefix != "none" {
		t.Errorf("disabled Prefix = %q, want none", disabled.Prefix)
	}

	// Validation: valid cases.
	for _, valid := range []*Preferences{
		{Prefix: "ctrl+b", Bindings: &KeyBindings{Menu: "b", Capabilities: "ctrl+c"}},
		{Prefix: "none", Bindings: &KeyBindings{Menu: "ctrl+b"}},
	} {
		if err := valid.Validate(); err != nil {
			t.Errorf("Validate(%+v) unexpected error: %v", valid, err)
		}
	}

	// Validation: invalid cases (bad prefix, bad binding, duplicates, conflict with prefix).
	for _, invalid := range []*Preferences{
		{Prefix: "alt+b"},
		{Bindings: &KeyBindings{Menu: "alt+m"}},
		{Bindings: &KeyBindings{Menu: "c", Capabilities: "C"}},
		{Bindings: &KeyBindings{Menu: "ctrl+p", Reload: "CTRL+P"}},
		{Prefix: "ctrl+p", Bindings: &KeyBindings{Menu: "CTRL+P"}},
	} {
		if err := invalid.Validate(); err == nil {
			t.Errorf("Validate(%+v) = nil, want error", invalid)
		}
	}
}

func TestLoad_PreferencesPrefixBindingsAndMuxValidation(t *testing.T) {
	configDir := t.TempDir()
	projectDir := t.TempDir()

	validYAML := `preferences:
  prefix: ctrl+a
  bindings:
    menu: p
    reload: ctrl+r
mux:
  rex:
    enabled: true
    resume: true
    actions: true
    prefix: "ctrl+a>a"
    keys:
      capabilities: c
      reload: r
  kitty:
    enabled: false
`
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(validYAML), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load valid prefix/bindings/mux error = %v", err)
	}
	if cfg.Preferences == nil || cfg.Preferences.Prefix != "ctrl+a" || cfg.Preferences.Bindings == nil || cfg.Preferences.Bindings.Menu != "p" {
		t.Errorf("unexpected Preferences = %+v", cfg.Preferences)
	}
	if cfg.Mux["rex"].Prefix != "ctrl+a>a" || cfg.Mux["rex"].Keys.Capabilities != "c" {
		t.Errorf("unexpected Mux[rex] = %+v", cfg.Mux["rex"])
	}

	for _, badYAML := range []string{
		"preferences:\n  prefix: alt+a\n",
		"preferences:\n  prefix: ctrl+p\n  bindings:\n    menu: ctrl+p\n",
		"mux:\n  screen:\n    enabled: true\n",
		"mux:\n  rex:\n    prefix: \" ctrl+a\"\n",
	} {
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(badYAML), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(configDir, projectDir); err == nil {
			t.Errorf("expected Load error for:\n%s", badYAML)
		}
	}
}

func TestLoad_ValidatesUsageConfig(t *testing.T) {
	configDir := t.TempDir()
	for _, validYAML := range []string{
		"usage:\n  refresh_interval: 5m\n",
		"usage:\n  refresh_interval: off\n",
		"usage:\n  refresh_interval: 0\n",
	} {
		if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(validYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(configDir, ""); err != nil {
			t.Errorf("Load(%q) unexpected error: %v", validYAML, err)
		}
	}

	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("usage:\n  refresh_interval: 15s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(configDir, ""); err == nil {
		t.Fatal("expected Load to reject usage.refresh_interval: 15s")
	}
}

func TestLoadQuiet_SkipsStderrGuardsAndEmptyProjectDir(t *testing.T) {
	t.Cleanup(func() { _ = guards.SetCustomGuards(nil) })
	if err := guards.SetCustomGuards(nil); err != nil {
		t.Fatal(err)
	}

	configDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte("usage:\n  refresh_interval: 10m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Remote keyless gateway triggers warnKeylessGateways under Load.
	profileYAML := `agent: claude
config_dir_name: work
gateways:
  remote-keyless:
    url: https://example.com
    agents: [claude]
`
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte(profileYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	sandboxYAML := `custom_guards:
  quiet-audit-logs:
    type: default
    paths: ["~/.config/quiet-audit"]
`
	if err := os.WriteFile(filepath.Join(configDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// Put a malformed .aide.yaml in CWD; LoadQuiet(configDir, "") must ignore it.
	badCWD := t.TempDir()
	if err := os.WriteFile(filepath.Join(badCWD, ProjectConfigFileName), []byte(":::not valid yaml[[["), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(badCWD)

	var warnBuf bytes.Buffer
	prevWarn := loadWarnings
	loadWarnings = &warnBuf
	t.Cleanup(func() { loadWarnings = prevWarn })

	cfg, err := LoadQuiet(configDir, "")
	if err != nil {
		t.Fatalf("LoadQuiet(configDir, \"\") unexpected error: %v", err)
	}
	if cfg.Usage == nil || cfg.Usage.RefreshInterval != "10m" {
		t.Fatalf("cfg.Usage = %#v, want RefreshInterval=10m", cfg.Usage)
	}
	if cfg.ProjectOverride != nil {
		t.Fatalf("cfg.ProjectOverride = %#v, want nil when projectDir is empty", cfg.ProjectOverride)
	}
	if warnBuf.Len() != 0 {
		t.Errorf("LoadQuiet wrote warnings to stderr: %q", warnBuf.String())
	}
	if _, ok := guards.GuardByName("quiet-audit-logs"); ok {
		t.Errorf("LoadQuiet mutated global guard registry with quiet-audit-logs")
	}
}
