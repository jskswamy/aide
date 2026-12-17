package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_SplitLayout(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "config.yaml"), "default_profile: work\nagents:\n  claude:\n    binary: claude\n")
	writeFile(t, filepath.Join(dir, "sandbox.yaml"), "never_allow:\n  - ~/.kube/prod\ncapabilities:\n  bazel:\n    writable: [~/.cache/bazel]\n")
	writeFile(t, filepath.Join(dir, "provisioning.yaml"), "plugins:\n  steveyegge/beads: [beads]\n")
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "profiles", "work.yaml"), "agent: claude\nconfig_dir_name: work\ncapabilities: [bazel]\n")
	writeFile(t, filepath.Join(dir, "profiles", "work.yaml.bak"), "agent: ignored\n")
	writeFile(t, filepath.Join(dir, "profiles", ".hidden.yaml"), "agent: ignored\n")

	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.DefaultContext != "work" {
		t.Errorf("DefaultContext = %q, want work", cfg.DefaultContext)
	}
	if len(cfg.Contexts) != 2 || cfg.Contexts["work"].Profile != "work" || !cfg.SynthesizedDefault || cfg.Contexts["default"].SelectsConfigDir() {
		t.Errorf("Contexts = %+v, want work profile (Profile=work) and synthesized default profile", cfg.Contexts)
	}
	if len(cfg.Capabilities) != 1 || len(cfg.NeverAllow) != 1 {
		t.Errorf("sandbox.yaml not merged: caps=%v never_allow=%v", cfg.Capabilities, cfg.NeverAllow)
	}
	if len(cfg.Plugins) != 1 {
		t.Errorf("provisioning.yaml not merged: plugins=%v", cfg.Plugins)
	}
}

func TestLoad_SplitLayoutWithoutConfigYAML(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "profiles", "work.yaml"), "agent: claude\nconfig_dir_name: work\n")

	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Contexts["work"].Agent != "claude" {
		t.Errorf("work agent = %q, want claude", cfg.Contexts["work"].Agent)
	}
}

func TestLoad_RejectsRetiredKeysInConfigYAML(t *testing.T) {
	// Even with a launchable agent on PATH, checkAllowedKeys must reject retired
	// v1-v3 keys BEFORE ensureBuiltinDefault() runs.
	binDir := t.TempDir()
	writeFile(t, filepath.Join(binDir, "claude"), "#!/bin/sh\n")
	t.Setenv("PATH", binDir)

	cases := map[string]struct {
		body string
		key  string
	}{
		"contexts":        {"contexts:\n  work:\n    agent: claude\n", "contexts"},
		"default_context": {"default_context: work\n", "default_context"},
		"profiles":        {"profiles:\n  work:\n    agent: claude\n", "profiles"},
		"never_allow":     {"never_allow: [~/.ssh]\n", "never_allow"},
		"never_allow_env": {"never_allow_env: [SECRET]\n", "never_allow_env"},
		"scrub_env":       {"scrub_env: [FOO]\n", "scrub_env"},
		"sandboxes":       {"sandboxes:\n  s: {}\n", "sandboxes"},
		"capabilities":    {"capabilities:\n  foo:\n    readable: [~/a]\n", "capabilities"},
		"custom_guards":   {"custom_guards:\n  g:\n    paths: [~/.g]\n", "custom_guards"},
		"guard_types":     {"guard_types:\n  g:\n    behavior: deny-write\n", "guard_types"},
		"plugins":         {"plugins:\n  a/b: [c]\n", "plugins"},
		"mcp_servers":     {"mcp_servers:\n  s:\n    command: echo\n", "mcp_servers"},
		"hooks":           {"hooks:\n  pre_tool: []\n", "hooks"},
		"v1 agent":        {"agent: claude\n", "agent"},
		"v1 secret":       {"secret: work\n", "secret"},
		"v1 env":          {"env:\n  FOO: bar\n", "env"},
		"v1 match":        {"match:\n  - path: ~/src\n", "match"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			cfgPath := filepath.Join(dir, "config.yaml")
			writeFile(t, cfgPath, tc.body)
			_, err := Load(dir, "")
			if err == nil {
				t.Fatalf("Load() succeeded for retired key %q, want error", tc.key)
			}
			for _, want := range []string{cfgPath, tc.key, "v4.0.0", "aide config migrate --write"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err, want)
				}
			}
		})
	}
}

func TestLoad_RejectsUnknownKeyInConfigYAML(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	writeFile(t, cfgPath, "totally_unknown_key: true\n")
	_, err := Load(dir, "")
	if err == nil {
		t.Fatal("Load() succeeded for unknown key, want error")
	}
	if !strings.Contains(err.Error(), "totally_unknown_key") || strings.Contains(err.Error(), "v4.0.0") {
		t.Errorf("error %q should name key without v4.0.0 retired hint", err)
	}
}

func TestLoad_RejectsRetiredKeysInProfileYAML(t *testing.T) {
	cases := map[string]struct {
		body string
		want []string
	}{
		"profile": {
			body: "agent: claude\nprofile: work\n",
			want: []string{"profile:", "config_dir_name:", "v4.0.0"},
		},
		"profile_dir": {
			body: "agent: claude\nprofile_dir: ~/.claude-work\n",
			want: []string{"profile_dir:", "config_dir:", "v4.0.0"},
		},
		"gateway base_url": {
			body: "agent: claude\ngateways:\n  corp:\n    base_url: https://gw.example.com\n    store: work\n    key: k\n",
			want: []string{"base_url:", "url:", "v4.0.0"},
		},
		"gateway harnesses": {
			body: "agent: claude\ngateways:\n  corp:\n    url: https://gw.example.com\n    store: work\n    key: k\n    harnesses: [claude]\n",
			want: []string{"harnesses:", "agents:", "v4.0.0"},
		},
		"credential harnesses": {
			body: "agent: claude\ncredentials:\n  github:\n    backend: age\n    store: work\n    key: gh\n    env: [GITHUB_TOKEN]\n    harnesses: [claude]\n",
			want: []string{"harnesses:", "agents:", "v4.0.0"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(dir, "profiles", "work.yaml"), tc.body)
			_, err := Load(dir, "")
			if err == nil {
				t.Fatalf("Load() succeeded for %s, want error", name)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q missing %q", err, w)
				}
			}
		})
	}
}

func TestLoad_RejectsMisplacedKeysInSplitFiles(t *testing.T) {
	t.Run("retired config_dir_name hint in profile file", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, "profiles"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, "profiles", "work.yaml"), "agent: claude\nprofile: work\n")
		_, err := Load(dir, "")
		if err == nil || !strings.Contains(err.Error(), "config_dir_name") {
			t.Fatalf("Load() error = %v, want config_dir_name hint", err)
		}
	})
	t.Run("unknown key in sandbox.yaml", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "sandbox.yaml"), "profiles:\n  work:\n    agent: claude\n")
		_, err := Load(dir, "")
		if err == nil {
			t.Fatal("expected error for profiles: inside sandbox.yaml")
		}
	})
	t.Run("unknown key in provisioning.yaml", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, "provisioning.yaml"), "never_allow: [~/.ssh]\n")
		_, err := Load(dir, "")
		if err == nil {
			t.Fatal("expected error for never_allow: inside provisioning.yaml")
		}
	})
}

func TestSplitRelativePathsAndEnumerate_RejectsNonAbsolute(t *testing.T) {
	// Even if CWD contains split config files, empty or relative configDir must
	// return nil from SplitRelativePaths and fail closed in enumerateConfigFiles/HasConfigFiles.
	cwd := t.TempDir()
	writeFile(t, filepath.Join(cwd, "sandbox.yaml"), "never_allow: [~/.ssh]\n")
	t.Chdir(cwd)

	for _, dir := range []string{"", ".", "relative/dir"} {
		if got := SplitRelativePaths(dir); got != nil {
			t.Errorf("SplitRelativePaths(%q) = %v, want nil", dir, got)
		}
		if _, err := enumerateConfigFiles(dir); err == nil {
			t.Errorf("enumerateConfigFiles(%q) = nil, want error", dir)
		}
		if !HasConfigFiles(dir) {
			t.Errorf("HasConfigFiles(%q) = false, want true (fail closed)", dir)
		}
	}
}

func TestLoad_UnreadableProfilesDirFailsClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	profDir := filepath.Join(dir, "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(profDir, "work.yaml"), "agent: claude\nconfig_dir_name: work\n")
	if err := os.Chmod(profDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(profDir, 0o700) })

	if _, err := Load(dir, ""); err == nil {
		t.Fatal("Load() = nil, want error for unreadable profiles/ directory")
	}
}
