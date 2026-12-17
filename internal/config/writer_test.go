package config

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/schemas"
)

func TestWriteConfig_FullFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	allowSub := true
	cfg := &Config{
		Agents: map[string]AgentDef{
			"claude":  {Binary: "claude"},
			"copilot": {Binary: "gh-copilot"},
		},
		MCPServers: MCPServerMap{
			"myserver": {Command: "npx", Args: []string{"--yes", "mcp-server"}},
		},
		Contexts: map[string]Context{
			"work": {
				Agent:      "claude",
				Secret:     "work",
				Env:        map[string]string{"FOO": "bar"},
				MCPServers: []string{"myserver"},
			},
			"personal": {
				Agent: "copilot",
				Sandbox: &SandboxRef{Inline: &SandboxPolicy{
					Network:         &NetworkPolicy{Mode: "outbound"},
					AllowSubprocess: &allowSub,
				}},
			},
		},
		DefaultContext: "work",
	}

	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	// Read it back using Load (pass dir as configDir, empty projectDir)
	loaded, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Verify agents
	if len(loaded.Agents) != 2 {
		t.Errorf("expected 2 agents, got %d", len(loaded.Agents))
	}
	if loaded.Agents["claude"].Binary != "claude" {
		t.Errorf("agent claude binary = %q, want %q", loaded.Agents["claude"].Binary, "claude")
	}

	// Verify contexts (work, personal, plus synthesized default)
	if len(loaded.Contexts) != 3 || !loaded.SynthesizedDefault {
		t.Errorf("expected 3 contexts (with synthesized default), got %d (SynthesizedDefault=%v)", len(loaded.Contexts), loaded.SynthesizedDefault)
	}
	if loaded.Contexts["work"].Agent != "claude" {
		t.Errorf("context work agent = %q, want %q", loaded.Contexts["work"].Agent, "claude")
	}
	if loaded.Contexts["work"].Env["FOO"] != "bar" {
		t.Errorf("context work env FOO = %q, want %q", loaded.Contexts["work"].Env["FOO"], "bar")
	}

	// Verify default context
	if loaded.DefaultContext != "work" {
		t.Errorf("default_context = %q, want %q", loaded.DefaultContext, "work")
	}

	// Verify MCP servers
	if len(loaded.MCPServers) == 0 {
		t.Fatal("expected MCPServers to be non-empty")
	}
	if loaded.MCPServers["myserver"].Command != "npx" {
		t.Errorf("MCP server command = %q, want %q", loaded.MCPServers["myserver"].Command, "npx")
	}
}

func TestWriteConfig_SingleDefaultProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "default",
		Contexts: map[string]Context{
			"default": {
				Agent:  "claude",
				Env:    map[string]string{"KEY": "value"},
				Secret: "secrets",
			},
		},
	}

	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	loaded, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	defCtx, ok := loaded.Contexts["default"]
	if !ok {
		t.Fatal("expected 'default' profile to be written in profiles/default.yaml")
	}
	if defCtx.Agent != "claude" {
		t.Errorf("agent = %q, want %q", defCtx.Agent, "claude")
	}
	if defCtx.Env["KEY"] != "value" {
		t.Errorf("env KEY = %q, want %q", defCtx.Env["KEY"], "value")
	}
	if defCtx.Secret != "secrets" {
		t.Errorf("secret = %q, want %q", defCtx.Secret, "secrets")
	}
}

func TestWriteConfig_AtomicOnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only directory test not reliable on Windows")
	}
	if os.Getuid() == 0 {
		t.Skip("read-only directory test not reliable when running as root")
	}

	dir := t.TempDir()
	original := filepath.Join(dir, "config.yaml")

	// Write an original config
	origCfg := &Config{DefaultContext: "original"}
	if err := WriteConfigTo(origCfg, original); err != nil {
		t.Fatalf("initial WriteConfigTo() error = %v", err)
	}

	// Read original content
	origData, err := os.ReadFile(original)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	// Make the directory read-only so the .tmp file cannot be created
	readOnlyDir := filepath.Join(dir, "readonly")
	if err := os.MkdirAll(readOnlyDir, 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	readOnlyPath := filepath.Join(readOnlyDir, "config.yaml")

	// Write an original file in the read-only dir first
	if err := os.WriteFile(readOnlyPath, origData, 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	// Now make directory read-only
	if err := os.Chmod(readOnlyDir, 0555); err != nil {
		t.Fatalf("Chmod() error = %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnlyDir, 0755) })

	// Try to write a new config — should fail
	newCfg := &Config{DefaultContext: "modified"}
	err = WriteConfigTo(newCfg, readOnlyPath)
	if err == nil {
		t.Fatal("expected error writing to read-only directory, got nil")
	}

	// Verify original file is unchanged
	afterData, err := os.ReadFile(readOnlyPath)
	if err != nil {
		t.Fatalf("ReadFile() after failed write error = %v", err)
	}
	if string(afterData) != string(origData) {
		t.Errorf("original file was modified after failed write")
	}
}

func TestWriteConfig_CreatesDirectory(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "a", "b", "c")
	path := filepath.Join(nested, "config.yaml")

	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "default",
		Contexts:       map[string]Context{"default": {Agent: "claude"}},
	}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	// Verify file exists
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file to exist at %s, got error: %v", path, err)
	}

	// Verify content via Load
	loaded, err := Load(nested, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.Contexts["default"].Agent != "claude" {
		t.Errorf("agent = %q, want %q", loaded.Contexts["default"].Agent, "claude")
	}
}

func TestWriteConfig_Roundtrip(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, "config")
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	// Write initial split config files manually
	coreYAML := `agents:
  claude:
    binary: claude
  copilot:
    binary: gh-copilot
default_profile: work
`
	provYAML := `mcp_servers:
  myserver:
    command: npx
    args:
      - "--yes"
      - mcp-server
`
	workYAML := `agent: claude
env:
  API_KEY: secret123
`
	personalYAML := `agent: copilot
mcp_servers:
  - myserver
`
	configPath := filepath.Join(configDir, "config.yaml")
	if err := os.WriteFile(configPath, []byte(coreYAML), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "provisioning.yaml"), []byte(provYAML), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "work.yaml"), []byte(workYAML), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "profiles", "personal.yaml"), []byte(personalYAML), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	// Load
	loaded, err := Load(configDir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Write back
	if err := WriteConfigTo(loaded, configPath); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	// Load again
	reloaded, err := Load(configDir, "")
	if err != nil {
		t.Fatalf("second Load() error = %v", err)
	}

	// Compare key fields
	if len(reloaded.Agents) != len(loaded.Agents) {
		t.Errorf("agents count: got %d, want %d", len(reloaded.Agents), len(loaded.Agents))
	}
	if len(reloaded.Contexts) != len(loaded.Contexts) {
		t.Errorf("contexts count: got %d, want %d", len(reloaded.Contexts), len(loaded.Contexts))
	}
	if reloaded.DefaultContext != loaded.DefaultContext {
		t.Errorf("default_context: got %q, want %q", reloaded.DefaultContext, loaded.DefaultContext)
	}
	if reloaded.Contexts["work"].Env["API_KEY"] != "secret123" {
		t.Errorf("context work env API_KEY = %q, want %q", reloaded.Contexts["work"].Env["API_KEY"], "secret123")
	}
	if reloaded.Contexts["personal"].MCPServers[0] != "myserver" {
		t.Errorf("context personal mcp_servers[0] = %q, want %q", reloaded.Contexts["personal"].MCPServers[0], "myserver")
	}
}

func TestWriteConfig_RenameFailure_CleansTmpFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink/permission test not reliable on Windows")
	}

	dir := t.TempDir()

	// Create a subdirectory at the target path so rename(file, dir) fails
	targetPath := filepath.Join(dir, "config.yaml")
	if err := os.MkdirAll(targetPath, 0755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	// Put a file inside so the directory isn't empty (rename won't overwrite non-empty dir)
	if err := os.WriteFile(filepath.Join(targetPath, "blocker"), []byte("x"), 0644); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	cfg := &Config{DefaultContext: "default"}
	err := WriteConfigTo(cfg, targetPath)
	if err == nil {
		t.Fatal("expected error when rename target is a non-empty directory, got nil")
	}

	// Verify the .tmp file was cleaned up
	tmpPath := targetPath + ".tmp"
	if _, statErr := os.Stat(tmpPath); !os.IsNotExist(statErr) {
		t.Errorf("expected .tmp file to be cleaned up, but it still exists")
	}
}

func TestWriteConfigTo(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	path := FilePath()
	cfg := &Config{DefaultContext: "personal"}
	err := WriteConfigTo(cfg, path)
	if err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Errorf("config file not created at %s", path)
	}
}

func TestWriteConfig_RefusesConfigThatFailedToLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	orig := []byte("contexts:\n  work:\n    agent: claude\n")
	if err := os.WriteFile(path, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := FailedLoad(errors.New("boom"))
	cfg.Agents = map[string]AgentDef{"foo": {Binary: "foo"}}
	err := WriteConfigTo(cfg, path)
	if !errors.Is(err, ErrConfigNotLoaded) || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("WriteConfigTo() error = %v, want ErrConfigNotLoaded wrapping the load error", err)
	}
	got, _ := os.ReadFile(path)
	if !bytes.Equal(got, orig) {
		t.Errorf("config.yaml changed:\n%s", got)
	}
}

// A write that Load would then refuse would lock aide out of the config
// (even `aide env remove` loads it first), so it is refused up front.
func TestWriteConfig_RefusesConfigLoadWouldRefuse(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "config.yaml")
	const before = "profiles:\n  a: {agent: claude, config_dir_name: work}\n  b: {agent: claude}\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{ProfileSchema: true, Contexts: map[string]Context{
		"a": {Agent: "claude", Profile: "work"},
		"b": {Agent: "claude", Env: map[string]string{"CLAUDE_CONFIG_DIR": "~/.claude-work"}},
	}}
	if err := WriteConfigTo(cfg, path); !errors.Is(err, ErrProfileDirAlias) {
		t.Fatalf("WriteConfigTo() error = %v, want ErrProfileDirAlias", err)
	}
	if got, _ := os.ReadFile(path); string(got) != before {
		t.Errorf("refused write changed the file:\n%s", got)
	}
}

func TestWriteConfig_ScattersToSplitFilesAndPreservesUnchangedMtime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		NeverAllow:     []string{"~/.kube/prod"},
		Plugins:        PluginMap{"steveyegge/beads": PluginEntryMarketplace([]string{"beads"})},
		Contexts: map[string]Context{
			"work":     {Agent: "claude", Profile: "work"},
			"personal": {Agent: "claude", Profile: "personal"},
		},
	}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	// Verify all split files exist and config.yaml has no inline profiles/sandbox/plugins
	coreBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, avoid := range []string{"profiles:", "contexts:", "never_allow:", "plugins:"} {
		if strings.Contains(string(coreBytes), avoid) {
			t.Errorf("config.yaml still contains %q:\n%s", avoid, coreBytes)
		}
	}
	workPath := filepath.Join(dir, "profiles", "work.yaml")
	workBytes, err := os.ReadFile(workPath)
	if err != nil {
		t.Fatalf("missing profiles/work.yaml: %v", err)
	}
	if !strings.Contains(string(workBytes), "agent: claude") || strings.Contains(string(workBytes), "config_dir_name:") {
		t.Errorf("profiles/work.yaml unexpected content:\n%s", workBytes)
	}

	// Record mtime on profiles/work.yaml and sandbox.yaml, then update only personal
	sbxPath := filepath.Join(dir, "sandbox.yaml")
	past := time.Now().Add(-10 * time.Minute)
	_ = os.Chtimes(workPath, past, past)
	_ = os.Chtimes(sbxPath, past, past)
	workInfo1, _ := os.Stat(workPath)

	delete(cfg.Contexts, "personal")
	cfg.NeverAllow = nil // empty sandbox.yaml -> should be removed
	cfg.Plugins = nil    // empty provisioning.yaml -> should be removed
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("second WriteConfigTo() error = %v", err)
	}

	workInfo2, _ := os.Stat(workPath)
	if !workInfo1.ModTime().Equal(workInfo2.ModTime()) {
		t.Errorf("unchanged profiles/work.yaml was rewritten (mtime %v -> %v)", workInfo1.ModTime(), workInfo2.ModTime())
	}
	if _, err := os.Stat(filepath.Join(dir, "profiles", "personal.yaml")); !os.IsNotExist(err) {
		t.Errorf("deleted profile file personal.yaml still exists: %v", err)
	}
	if _, err := os.Stat(sbxPath); !os.IsNotExist(err) {
		t.Errorf("emptied sandbox.yaml still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "provisioning.yaml")); !os.IsNotExist(err) {
		t.Errorf("emptied provisioning.yaml still exists: %v", err)
	}
}

func TestWriteConfig_RefusesLegacyMonolithicConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	orig := "profiles:\n  work:\n    agent: claude\n"
	if err := os.WriteFile(path, []byte(orig), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	loaded.DefaultContext = "work"
	err = WriteConfigTo(loaded, path)
	if !errors.Is(err, ErrLegacyMonolithicConfig) {
		t.Fatalf("WriteConfigTo() error = %v, want ErrLegacyMonolithicConfig", err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != orig {
		t.Errorf("config.yaml was modified despite refusal:\n%s", got)
	}
}

func TestWriteConfig_RejectsInvalidProfileFilename(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{
		ProfileSchema: true,
		Contexts: map[string]Context{
			"bad.name": {Agent: "claude"},
		},
	}
	err := WriteConfigTo(cfg, filepath.Join(dir, "config.yaml"))
	if !errors.Is(err, ErrInvalidProfileFilename) {
		t.Fatalf("WriteConfigTo() error = %v, want ErrInvalidProfileFilename", err)
	}
}

func TestWriteConfig_TwoSpaceIndentAndPreservesUntouchedFiles(t *testing.T) {
	dir := t.TempDir()
	profDir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// Seed 2-space formatted files with comments, --- headers, and non-struct key order.
	const (
		coreSrc = "---\n# global config\nagents:\n  claude:\n    binary: claude\ndefault_profile: work\n"
		sbxSrc  = "---\n# sandbox rules\nnever_allow:\n  - ~/.kube/prod\ncapabilities:\n  k8s-dev:\n    extends: k8s\n"
		workSrc = "---\n# work profile\nagent: claude\nenv:\n  FOO: bar\n"
		persSrc = "---\n# personal profile\nagent: claude # personal agent\nconfig_dir_name: personal\nmatch:\n  - path: ~/personal/*\n"
	)
	files := map[string]string{
		filepath.Join(dir, "config.yaml"):       coreSrc,
		filepath.Join(dir, "sandbox.yaml"):      sbxSrc,
		filepath.Join(profDir, "work.yaml"):     workSrc,
		filepath.Join(profDir, "personal.yaml"): persSrc,
	}
	past := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	for p, body := range files {
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}

	// Mutate only personal profile.
	pers := cfg.Contexts["personal"]
	pers.Capabilities = []string{"k8s-dev"}
	pers.Env = map[string]string{"KEY": "val"}
	cfg.Contexts["personal"] = pers

	if err := WriteConfigTo(cfg, filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("WriteConfigTo() error = %v", err)
	}

	// Untouched files keep their exact bytes (comments, ---, key order) and mtime.
	for _, p := range []string{
		filepath.Join(dir, "config.yaml"),
		filepath.Join(dir, "sandbox.yaml"),
		filepath.Join(profDir, "work.yaml"),
	} {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != files[p] {
			t.Errorf("%s bytes changed:\ngot:\n%s\nwant:\n%s", filepath.Base(p), got, files[p])
		}
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().Equal(past) {
			t.Errorf("%s mtime = %v, want %v", filepath.Base(p), info.ModTime(), past)
		}
	}

	// Mutated profile is written with 2-space indentation, preserving its comments, --- header, and key order.
	persBytes, err := os.ReadFile(filepath.Join(profDir, "personal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	persOut := string(persBytes)
	if strings.Contains(persOut, "\n    ") {
		t.Errorf("personal.yaml contains 4-space indentation:\n%s", persOut)
	}
	for _, want := range []string{
		"---\n# personal profile\n",
		"agent: claude # personal agent\n",
		"env:\n  KEY: val\n",
	} {
		if !strings.Contains(persOut, want) {
			t.Errorf("personal.yaml missing %q:\n%s", want, persOut)
		}
	}
}

func TestFailedLoad_NilErrorAndSameYAMLFallbacks(t *testing.T) {
	cfg := FailedLoad(nil)
	if err := ValidateForWrite(cfg, ""); !errors.Is(err, ErrConfigNotLoaded) {
		t.Fatalf("ValidateForWrite(FailedLoad(nil)) = %v, want ErrConfigNotLoaded", err)
	}

	sameCore := sameStructYAML[CoreConfig]([]byte("default_profile: work\n"))
	for _, bad := range []string{
		":::invalid",
		"unknown_key: true\n",
		"default_profile: work\n---\ndefault_profile: other\n",
	} {
		if sameCore([]byte(bad)) {
			t.Errorf("sameStructYAML(%q) = true, want false", bad)
		}
	}

	sameProf := sameProfileYAML("work", []byte("agent: claude\n"))
	for _, bad := range []string{
		":::invalid",
		"unknown_key: true\n",
		"agent: claude\n---\nagent: codex\n",
	} {
		if sameProf([]byte(bad)) {
			t.Errorf("sameProfileYAML(%q) = true, want false", bad)
		}
	}
}

func TestWriteConfigTo_SynthesizedDefaultSkipVsMaterialize(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.SynthesizedDefault {
		t.Fatal("expected SynthesizedDefault = true")
	}

	// 1. Mutating unrelated state (adding custom profile "work") skips writing profiles/default.yaml.
	cfg.Agents = map[string]AgentDef{"claude": {Binary: "claude"}}
	cfg.Contexts["work"] = Context{Agent: "claude"}
	if err := WriteConfigTo(cfg, filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("WriteConfigTo (untouched default): %v", err)
	}
	if _, err := os.Stat(ProfileFilePath(dir, DefaultProfileName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected profiles/default.yaml not written when untouched, stat err = %v", err)
	}

	// 2. Mutating "default" (e.g. adding capability) materializes profiles/default.yaml and populates Agents.
	cfg2, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load 2: %v", err)
	}
	defCtx := cfg2.Contexts[DefaultProfileName]
	defCtx.Capabilities = []string{"docker"}
	cfg2.Contexts[DefaultProfileName] = defCtx
	orig2 := cfg2.Clone()
	if err := WriteConfigTo(cfg2, filepath.Join(dir, "config.yaml")); err != nil {
		t.Fatalf("WriteConfigTo (mutated default): %v", err)
	}
	if !configDeepEqual(cfg2, orig2) {
		t.Error("WriteConfigTo mutated caller cfg2")
	}
	if _, err := os.Stat(ProfileFilePath(dir, DefaultProfileName)); err != nil {
		t.Errorf("expected profiles/default.yaml written when mutated, stat err = %v", err)
	}
	reloaded, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load after materialize: %v", err)
	}
	if reloaded.SynthesizedDefault {
		t.Error("expected reloaded SynthesizedDefault = false after materializing mutated default")
	}
	if reloaded.Agents["claude"].Binary != "claude" {
		t.Errorf("expected discovered claude agent written to disk, got %+v", reloaded.Agents)
	}
}

func TestWriteConfigTo_SchemaModelineInjectAndPreserve(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]Context{
			"work": {Agent: "claude", Icon: "💼", Env: map[string]string{"A": "1"}},
		},
		NeverAllow: []string{"~/.ssh"},
		MCPServers: MCPServerMap{"srv": {Command: "npx"}},
	}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo: %v", err)
	}

	files := map[string]schemas.Kind{
		path:                                    schemas.KindConfig,
		ProfileFilePath(dir, "work"):            schemas.KindProfile,
		filepath.Join(dir, "sandbox.yaml"):      schemas.KindSandbox,
		filepath.Join(dir, "provisioning.yaml"): schemas.KindProvisioning,
	}
	for p, kind := range files {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", p, err)
		}
		wantPrefix := schemas.Modeline(schemas.DefaultURL(kind)) + "\n"
		if !strings.HasPrefix(string(got), wantPrefix) {
			t.Errorf("%s missing expected modeline prefix %q:\n%s", filepath.Base(p), wantPrefix, got)
		}
	}

	// Custom modeline on profiles/work.yaml must survive even when the first YAML key is removed.
	workPath := ProfileFilePath(dir, "work")
	customHeader := "# yaml-language-server: $schema=file:///custom/profile.schema.json"
	initial := customHeader + "\nicon: \"💼\"\nagent: claude\n"
	if err := os.WriteFile(workPath, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.Contexts["work"] = Context{Agent: "claude", Env: map[string]string{"A": "2"}}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo (preserve custom): %v", err)
	}
	after, err := os.ReadFile(workPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(after), customHeader+"\n") {
		t.Errorf("custom modeline was not preserved after first key removal:\n%s", after)
	}
	if strings.Count(string(after), "# yaml-language-server:") != 1 {
		t.Errorf("expected exactly 1 modeline, got:\n%s", after)
	}
}

func TestWriteConfigTo_RejectsInvalidTUIKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{
		ProfileSchema: true,
		Preferences:   &Preferences{TUIKey: "ctrl+space"},
	}
	if err := WriteConfigTo(cfg, path); err == nil {
		t.Fatal("expected WriteConfigTo to reject invalid preferences.tui_key")
	}
}

func TestValidateForWrite_ConfigDirNameValidation(t *testing.T) {
	for _, bad := range []string{"../../escape", "has space", "a/b", strings.Repeat("a", 65)} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		cfg := &Config{
			ProfileSchema:  true,
			DefaultContext: "work",
			Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
			Contexts: map[string]Context{
				"work": {Agent: "claude", Profile: bad},
			},
		}
		err := WriteConfigTo(cfg, path)
		if !errors.Is(err, ErrInvalidConfigDirName) {
			t.Fatalf("WriteConfigTo(%q) error = %v, want ErrInvalidConfigDirName", bad, err)
		}
		if _, statErr := os.Stat(ProfileFilePath(dir, "work")); !os.IsNotExist(statErr) {
			t.Fatalf("WriteConfigTo(%q) wrote profiles/work.yaml despite validation failure", bad)
		}
	}

	// Empty Profile clears config_dir_name back to profile default cleanly.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]Context{
			"work": {Agent: "claude", Profile: ""},
		},
	}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo(empty Profile) error = %v", err)
	}
	raw, err := os.ReadFile(ProfileFilePath(dir, "work"))
	if err != nil {
		t.Fatalf("read profiles/work.yaml: %v", err)
	}
	if strings.Contains(string(raw), "config_dir_name:") {
		t.Fatalf("expected omitted config_dir_name when reverted to default, got:\n%s", raw)
	}
}

func TestWriteConfigTo_PreservesUsageConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{
		ProfileSchema: true,
		Usage:         &UsageConfig{RefreshInterval: "10m"},
	}
	if err := WriteConfigTo(cfg, path); err != nil {
		t.Fatalf("WriteConfigTo: %v", err)
	}
	reloaded, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if reloaded.Usage == nil || reloaded.Usage.RefreshInterval != "10m" {
		t.Fatalf("reloaded.Usage = %#v, want RefreshInterval=10m", reloaded.Usage)
	}
}

func TestWriteConfigTo_RejectsInvalidUsageConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := &Config{
		ProfileSchema: true,
		Usage:         &UsageConfig{RefreshInterval: "29s"},
	}
	if err := WriteConfigTo(cfg, path); err == nil {
		t.Fatal("expected WriteConfigTo to reject usage.refresh_interval < 30s")
	}
}


func TestValidateForWrite_DoesNotMutateConfig(t *testing.T) {
	home := t.TempDir()
	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]Context{
			// Named profile with empty Profile & Name would be populated by applyDefaultProfileDirs.
			"work": {Agent: "claude"},
			// Default profile with config-dir overrides and env var would be stripped by stripDefaultConfigDirOverrides.
			"default": {
				Agent:      "claude",
				Profile:    "custom",
				ProfileDir: filepath.Join(home, ".claude-custom"),
				ConfigDirs: map[string]string{"claude": filepath.Join(home, ".claude-pinned")},
				Env: map[string]string{
					"CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude-env"),
					"KEEP_ME":           "1",
				},
			},
		},
	}
	orig := cfg.Clone()

	if err := ValidateForWrite(cfg, home); err != nil {
		t.Fatalf("ValidateForWrite() error = %v", err)
	}
	if !configDeepEqual(cfg, orig) {
		t.Fatalf("ValidateForWrite mutated caller Config:\ngot:  %#v\nwant: %#v", cfg, orig)
	}
}

func TestWriteConfigWithRollback_DoesNotMutateConfig(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	binDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	cfg := &Config{
		ProfileSchema:             true,
		DefaultContext:            DefaultProfileName,
		SynthesizedDefault:        true,
		SynthesizedDefaultContext: true,
		SynthesizedDefaultAgent:   "claude",
		Contexts: map[string]Context{
			// Non-bare synthesized default triggers harness discovery + flag clearing on local copy.
			DefaultProfileName: {
				Agent:        "claude",
				Capabilities: []string{"docker"},
				Env: map[string]string{
					"CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude-ignored"),
					"FOO":               "bar",
				},
			},
			// Named profile with empty Profile & Name triggers applyDefaultProfileDirs on local copy.
			"work": {Agent: "claude"},
		},
	}
	orig := cfg.Clone()

	if _, err := WriteConfigWithRollback(cfg, filepath.Join(dir, "config.yaml"), home); err != nil {
		t.Fatalf("WriteConfigWithRollback() error = %v", err)
	}
	if !configDeepEqual(cfg, orig) {
		t.Fatalf("WriteConfigWithRollback mutated caller Config:\ngot:  %#v\nwant: %#v", cfg, orig)
	}
}

func TestCanonicalSplit_PureDeterministicAndValidationFree(t *testing.T) {
	// Point PATH to an empty directory and HOME to a non-existent path to prove
	// CanonicalSplit performs zero filesystem I/O or exec.LookPath calls.
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", filepath.Join(t.TempDir(), "does-not-exist"))

	// Draft with intentionally invalid settings that ValidateForWrite would reject:
	// invalid tui_key, invalid usage.refresh_interval, invalid profile filename,
	// and loadErr set.
	cfg := &Config{
		ProfileSchema:             true,
		DefaultContext:            DefaultProfileName,
		SynthesizedDefault:        true,
		SynthesizedDefaultContext: true,
		SynthesizedDefaultAgent:   "claude",
		Agents:                    map[string]AgentDef{"claude": {Binary: "claude"}},
		Preferences:               &Preferences{TUIKey: "not-a-valid-key"},
		Usage:                     &UsageConfig{RefreshInterval: "1s"},
		Sandboxes:                 map[string]SandboxPolicy{"strict": {Writable: []string{"/tmp"}}},
		MCPServers:                MCPServerMap{"srv": {Command: "echo"}},
		Contexts: map[string]Context{
			DefaultProfileName: {
				Agent: "claude",
				Env:   map[string]string{"CLAUDE_CONFIG_DIR": "/tmp/ignored"},
			},
			"bad profile!": {Agent: "claude"},
		},
		loadErr: errors.New("load failed"),
	}
	orig := cfg.Clone()

	first, err := CanonicalSplit(cfg)
	if err != nil {
		t.Fatalf("CanonicalSplit(first) error = %v", err)
	}
	if !configDeepEqual(cfg, orig) {
		t.Fatal("CanonicalSplit mutated caller Config")
	}

	// Second call on an equal config must be byte-identical.
	second, err := CanonicalSplit(cfg.Clone())
	if err != nil {
		t.Fatalf("CanonicalSplit(second) error = %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("CanonicalSplit is not deterministic:\nfirst:  %v\nsecond: %v", first, second)
	}

	// Expected logical filenames present.
	for _, key := range []string{"config.yaml", "sandbox.yaml", "provisioning.yaml", "profiles/default.yaml", "profiles/bad profile!.yaml"} {
		if len(first[key]) == 0 {
			t.Errorf("CanonicalSplit missing expected key %q", key)
		}
	}

	// Undo round-trip: bare synthesized default -> edit -> revert back to bare
	// must produce byte-identical map to baseline.
	base := &Config{
		ProfileSchema:             true,
		DefaultContext:            DefaultProfileName,
		SynthesizedDefault:        true,
		SynthesizedDefaultContext: true,
		SynthesizedDefaultAgent:   "claude",
		Contexts: map[string]Context{
			DefaultProfileName: {Agent: "claude"},
		},
	}
	baseSplit, err := CanonicalSplit(base)
	if err != nil {
		t.Fatalf("CanonicalSplit(base) error = %v", err)
	}
	if _, hasDefault := baseSplit["profiles/default.yaml"]; hasDefault {
		t.Fatal("bare SynthesizedDefault should not emit profiles/default.yaml")
	}
	if _, hasSbx := baseSplit["sandbox.yaml"]; hasSbx {
		t.Fatal("empty sandbox should not emit sandbox.yaml")
	}
	if _, hasProv := baseSplit["provisioning.yaml"]; hasProv {
		t.Fatal("empty provisioning should not emit provisioning.yaml")
	}

	draft := base.Clone()
	dCtx := draft.Contexts[DefaultProfileName]
	dCtx.Capabilities = []string{"docker"}
	draft.Contexts[DefaultProfileName] = dCtx

	editedSplit, err := CanonicalSplit(draft)
	if err != nil {
		t.Fatalf("CanonicalSplit(edited) error = %v", err)
	}
	if _, hasDefault := editedSplit["profiles/default.yaml"]; !hasDefault {
		t.Fatal("edited SynthesizedDefault should emit profiles/default.yaml")
	}

	// Revert edit.
	dCtx.Capabilities = nil
	draft.Contexts[DefaultProfileName] = dCtx
	revertedSplit, err := CanonicalSplit(draft)
	if err != nil {
		t.Fatalf("CanonicalSplit(reverted) error = %v", err)
	}
	if !reflect.DeepEqual(baseSplit, revertedSplit) {
		t.Fatalf("reverted CanonicalSplit differs from baseline:\nbase:     %v\nreverted: %v", baseSplit, revertedSplit)
	}
}

func TestWriteConfigWithRollback_PreservesCommentsModelinesMtimeAndRestores(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	sbxPath := filepath.Join(dir, "sandbox.yaml")
	provPath := filepath.Join(dir, "provisioning.yaml")
	profDir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	workPath := filepath.Join(profDir, "work.yaml")
	keepPath := filepath.Join(profDir, "keep.yaml")
	stalePath := filepath.Join(profDir, "stale.yaml")
	addedPath := filepath.Join(profDir, "added.yaml")

	origCore := []byte("# yaml-language-server: $schema=https://custom.example/config.json\n# core comment\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	origSbx := []byte("# sbx comment\nnever_allow:\n  - ~/.ssh\n")
	origProv := []byte("# prov comment\nmcp_servers:\n  srv:\n    command: echo\n")
	origWork := []byte("# work comment\nagent: claude\nenv:\n  FOO: old\n")
	origKeep := []byte("# yaml-language-server: $schema=" + schemas.DefaultURL(schemas.KindProfile) + "\nagent: claude\n")
	origStale := []byte("# stale comment\nagent: claude\n")

	for _, f := range []struct {
		path string
		data []byte
		mode os.FileMode
	}{
		{cfgPath, origCore, 0o640},
		{sbxPath, origSbx, 0o644},
		{provPath, origProv, 0o644},
		{workPath, origWork, 0o640},
		{keepPath, origKeep, 0o600},
		{stalePath, origStale, 0o644},
	} {
		if err := os.WriteFile(f.path, f.data, f.mode); err != nil {
			t.Fatalf("WriteFile(%s): %v", f.path, err)
		}
	}

	// Set an older mtime on keep.yaml to verify unchanged files are not rewritten.
	past := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
	if err := os.Chtimes(keepPath, past, past); err != nil {
		t.Fatal(err)
	}
	keepStatBefore, err := os.Stat(keepPath)
	if err != nil {
		t.Fatal(err)
	}

	// Apply a change that:
	// - updates config.yaml (changes default_profile to "keep")
	// - empties sandbox.yaml and provisioning.yaml (both should be removed)
	// - updates profiles/work.yaml (preserving comment)
	// - leaves profiles/keep.yaml unchanged (preserving mtime)
	// - deletes profiles/stale.yaml
	// - creates profiles/added.yaml
	nextCfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "keep",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]Context{
			"work":  {Agent: "claude", Env: map[string]string{"FOO": "new"}},
			"keep":  {Agent: "claude"},
			"added": {Agent: "claude"},
		},
	}

	restore, err := WriteConfigWithRollback(nextCfg, cfgPath, home)
	if err != nil {
		t.Fatalf("WriteConfigWithRollback() error = %v", err)
	}

	// Verify comments and custom modeline preserved in updated files.
	gotCore, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotCore), "# yaml-language-server: $schema=https://custom.example/config.json") {
		t.Errorf("custom modeline lost in config.yaml:\n%s", gotCore)
	}
	if !strings.Contains(string(gotCore), "# core comment") {
		t.Errorf("YAML comment lost in config.yaml:\n%s", gotCore)
	}

	gotWork, err := os.ReadFile(workPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gotWork), "# work comment") {
		t.Errorf("YAML comment lost in profiles/work.yaml:\n%s", gotWork)
	}
	if !strings.Contains(string(gotWork), schemas.DefaultURL(schemas.KindProfile)) {
		t.Errorf("default modeline not injected in profiles/work.yaml:\n%s", gotWork)
	}

	// Verify unchanged keep.yaml mtime preserved.
	keepStatAfter, err := os.Stat(keepPath)
	if err != nil {
		t.Fatal(err)
	}
	if !keepStatAfter.ModTime().Equal(keepStatBefore.ModTime()) {
		t.Errorf("keep.yaml mtime changed: before=%v after=%v", keepStatBefore.ModTime(), keepStatAfter.ModTime())
	}

	// Verify emptied section files and stale profile were removed, and added profile was created.
	for _, removed := range []string{sbxPath, provPath, stalePath} {
		if _, err := os.Stat(removed); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s to be removed, stat err = %v", removed, err)
		}
	}
	if _, err := os.Stat(addedPath); err != nil {
		t.Errorf("expected %s to be created, stat err = %v", addedPath, err)
	}

	// Invoke restore() and verify byte-for-byte & permission restoration.
	if err := restore(); err != nil {
		t.Fatalf("restore() error = %v", err)
	}

	for _, f := range []struct {
		path string
		want []byte
		mode os.FileMode
	}{
		{cfgPath, origCore, 0o640},
		{sbxPath, origSbx, 0o644},
		{provPath, origProv, 0o644},
		{workPath, origWork, 0o640},
		{keepPath, origKeep, 0o600},
		{stalePath, origStale, 0o644},
	} {
		got, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatalf("ReadFile(%s) after restore: %v", f.path, err)
		}
		if !bytes.Equal(got, f.want) {
			t.Errorf("%s bytes mismatch after restore:\ngot:\n%s\nwant:\n%s", f.path, got, f.want)
		}
		if runtime.GOOS != "windows" {
			info, err := os.Stat(f.path)
			if err != nil {
				t.Fatalf("Stat(%s) after restore: %v", f.path, err)
			}
			if info.Mode().Perm() != f.mode {
				t.Errorf("%s perm after restore = %o, want %o", f.path, info.Mode().Perm(), f.mode)
			}
		}
	}
	if _, err := os.Stat(addedPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected newly created %s to be removed on restore, stat err = %v", addedPath, err)
	}
}

func TestWriteConfigWithRollback_MidWriteFailureRollsBackAutomatically(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory rename failure test not reliable on Windows")
	}

	dir := t.TempDir()
	home := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	profDir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}

	origCore := []byte("# yaml-language-server: $schema=" + schemas.DefaultURL(schemas.KindConfig) + "\ndefault_profile: work\nagents:\n  claude:\n    binary: claude\n")
	if err := os.WriteFile(cfgPath, origCore, 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a non-empty directory at profiles/zzfail.yaml so writing it fails
	// AFTER config.yaml and profiles/work.yaml have already been written.
	blockerDir := filepath.Join(profDir, "zzfail.yaml")
	if err := os.MkdirAll(blockerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(blockerDir, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	nextCfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "zzfail",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts: map[string]Context{
			"work":   {Agent: "claude"},
			"zzfail": {Agent: "claude"},
		},
	}

	restore, err := WriteConfigWithRollback(nextCfg, cfgPath, home)
	if err == nil {
		t.Fatal("expected WriteConfigWithRollback to fail on non-empty directory target")
	}
	if restore != nil {
		t.Error("expected nil restore closure on error")
	}

	// config.yaml must be rolled back to origCore, and newly created profiles/work.yaml removed.
	gotCore, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("ReadFile(config.yaml) after mid-write failure: %v", err)
	}
	if !bytes.Equal(gotCore, origCore) {
		t.Errorf("config.yaml was not rolled back:\ngot:\n%s\nwant:\n%s", gotCore, origCore)
	}
	if _, err := os.Stat(filepath.Join(profDir, "work.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("newly created profiles/work.yaml was not removed on rollback, stat err = %v", err)
	}
}

func TestWriteIfChangedWithUndo_ReadErrorDoesNotTreatAsAbsent(t *testing.T) {
	dir := t.TempDir()
	// A directory at the target path causes os.ReadFile to fail with a
	// non-ErrNotExist error (EISDIR) reliably across platforms and users.
	target := filepath.Join(dir, "config.yaml")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}

	undo, err := writeIfChangedWithUndo(target, schemas.KindConfig, []byte("default_profile: work\n"), nil)
	if err == nil {
		t.Fatal("expected writeIfChangedWithUndo to return an error when ReadFile fails")
	}
	if undo != nil {
		t.Error("expected nil undo func when ReadFile fails")
	}
	info, statErr := os.Stat(target)
	if statErr != nil || !info.IsDir() {
		t.Errorf("expected target directory to remain untouched, stat=%v err=%v", info, statErr)
	}
}

func TestValidateForWrite_SecretAndStoreNames(t *testing.T) {
	home := t.TempDir()
	for _, bad := range []string{"../escape", "a/b", "bad name", "-leading", "/abs/../escape.enc.yaml", ".enc.yaml"} {
		cfg := &Config{
			ProfileSchema:  true,
			DefaultContext: "work",
			Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
			Contexts: map[string]Context{
				"work": {Agent: "claude", Secret: bad},
			},
		}
		if err := ValidateForWrite(cfg, home); err == nil {
			t.Errorf("ValidateForWrite(Secret=%q) = nil, want error", bad)
		}

		credCfg := &Config{
			ProfileSchema:  true,
			DefaultContext: "work",
			Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
			Contexts: map[string]Context{
				"work": {
					Agent: "claude",
					Credentials: map[string]CredentialBinding{
						"anthropic": {Backend: CredentialBackendAge, Store: bad, Key: "api_key"},
					},
				},
			},
		}
		if err := ValidateForWrite(credCfg, home); err == nil {
			t.Errorf("ValidateForWrite(Credential.Store=%q) = nil, want error", bad)
		}
	}

	for _, good := range []string{"my-store_1", "my-store_1.enc.yaml", filepath.Join(home, "custom.enc.yaml")} {
		validCfg := &Config{
			ProfileSchema:  true,
			DefaultContext: "work",
			Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
			Contexts: map[string]Context{
				"work": {
					Agent:  "claude",
					Secret: good,
					Credentials: map[string]CredentialBinding{
						"anthropic": {Backend: CredentialBackendAge, Store: good, Key: "api_key"},
					},
				},
			},
		}
		if err := ValidateForWrite(validCfg, home); err != nil {
			t.Fatalf("ValidateForWrite(valid store ref %q) error = %v", good, err)
		}
	}
}

func TestWriteConfigTo_RejectsNonAbs(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	cfg := &Config{
		ProfileSchema:  true,
		DefaultContext: "work",
		Agents:         map[string]AgentDef{"claude": {Binary: "claude"}},
		Contexts:       map[string]Context{"work": {Agent: "claude"}},
	}

	for _, badPath := range []string{"", "relative/config.yaml", "config.yaml"} {
		err := WriteConfigTo(cfg, badPath)
		if err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("WriteConfigTo(cfg, %q) = %v, want error mentioning absolute", badPath, err)
		}
		if _, err := WriteConfigWithRollback(cfg, badPath, cwd); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("WriteConfigWithRollback(cfg, %q) = %v, want error mentioning absolute", badPath, err)
		}
	}

	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("WriteConfigTo created unexpected files in CWD: %v", entries)
	}
}
