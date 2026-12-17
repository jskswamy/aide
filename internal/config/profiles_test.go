package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/harness"
	"gopkg.in/yaml.v3"
)

// loadYAML splits a test YAML document into config.yaml, sandbox.yaml,
// provisioning.yaml, and profiles/<name>.yaml in a fresh dir and loads it.
func loadYAML(t *testing.T, body string) (*Config, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	configDir := t.TempDir()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(body), &doc); err != nil || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		writeFile(t, filepath.Join(configDir, "config.yaml"), body)
		return Load(configDir, t.TempDir())
	}
	root := doc.Content[0]
	core := &yaml.Node{Kind: yaml.MappingNode}
	sbx := &yaml.Node{Kind: yaml.MappingNode}
	prov := &yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		switch {
		case k.Value == "profiles" && v.Kind == yaml.MappingNode:
			if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
				t.Fatal(err)
			}
			for j := 0; j+1 < len(v.Content); j += 2 {
				b, err := yaml.Marshal(v.Content[j+1])
				if err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(configDir, "profiles", v.Content[j].Value+".yaml"), string(b))
			}
		case slices.Contains(validSandboxFileKeys, k.Value):
			sbx.Content = append(sbx.Content, k, v)
		case slices.Contains(validProvisioningFileKeys, k.Value):
			prov.Content = append(prov.Content, k, v)
		default:
			core.Content = append(core.Content, k, v)
		}
	}
	if len(core.Content) > 0 {
		b, err := yaml.Marshal(core)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(configDir, "config.yaml"), string(b))
	}
	if len(sbx.Content) > 0 {
		b, err := yaml.Marshal(sbx)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(configDir, "sandbox.yaml"), string(b))
	}
	if len(prov.Content) > 0 {
		b, err := yaml.Marshal(prov)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(configDir, "provisioning.yaml"), string(b))
	}
	return Load(configDir, t.TempDir())
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoad_ProfilesNormalizeIntoContexts(t *testing.T) {
	cfg, err := loadYAML(t, `profiles:
  work:
    agent: claude
    config_dir_name: acme
    config_dir: ~/.claude-acme
    sandbox:
      profile: strict
  personal:
    agent: codex
default_profile: personal
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	work := cfg.Contexts["work"]
	if work.Profile != "acme" || work.ProfileDir != "~/.claude-acme" {
		t.Errorf("work native dir = %q/%q, want acme/~/.claude-acme", work.Profile, work.ProfileDir)
	}
	if work.Sandbox == nil || work.Sandbox.ProfileName != "strict" {
		t.Errorf("work sandbox policy = %+v, want named policy strict", work.Sandbox)
	}
	if cfg.Contexts["personal"].Agent != "codex" {
		t.Errorf("personal agent = %q, want codex", cfg.Contexts["personal"].Agent)
	}
	if cfg.DefaultContext != "personal" {
		t.Errorf("DefaultContext = %q, want personal", cfg.DefaultContext)
	}
}

func TestLoad_ProfilesRejectNestedLegacyDirKeys(t *testing.T) {
	cases := map[string]string{
		"profile:":     "config_dir_name:",
		"profile_dir:": "config_dir:",
	}
	for legacy, replacement := range cases {
		t.Run(legacy, func(t *testing.T) {
			_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    "+legacy+" acme\n")
			if err == nil {
				t.Fatal("Load() succeeded, want error")
			}
			for _, want := range []string{"work", legacy, replacement, "v4.0.0"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}
}

func TestWriteConfig_KeepsLoadedSchema(t *testing.T) {
	cases := map[string]struct {
		body        string
		want, avoid []string
	}{
		"profiles": {
			body:  "profiles:\n  work:\n    agent: claude\n    config_dir_name: acme\n    config_dir: ~/.claude-acme\n    config_dirs:\n      codex: ~/.codex-acme\n    sandbox:\n      profile: strict\ndefault_profile: work\n",
			want:  []string{"profiles:", "default_profile: work", "config_dir_name: acme", "config_dir: ~/.claude-acme", "profile: strict", "codex: ~/.codex-acme"},
			avoid: []string{"contexts:", "default_context:", "profile: acme", "profile_dir:"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadYAML(t, tc.body)
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			out, err := yaml.Marshal(cfg)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(string(out), w) {
					t.Errorf("output lacks %q:\n%s", w, out)
				}
			}
			for _, a := range tc.avoid {
				if strings.Contains(string(out), a) {
					t.Errorf("output contains %q:\n%s", a, out)
				}
			}
			var back Config
			if err := yaml.Unmarshal(out, &back); err != nil {
				t.Fatalf("re-reading output: %v", err)
			}
			if back.Contexts["work"].Profile != "acme" {
				t.Errorf("round trip lost native dir name: %+v", back.Contexts["work"])
			}
		})
	}
}

func TestLoad_ProfilesSharingResolvedDirFail(t *testing.T) {
	cases := map[string]func(t *testing.T, home string) (string, string){
		"symlinked dir": func(t *testing.T, home string) (string, string) {
			mkdir(t, filepath.Join(home, "real"))
			symlink(t, filepath.Join(home, "real"), filepath.Join(home, "link"))
			return "~/real", "~/link"
		},
		"not yet created": func(t *testing.T, home string) (string, string) {
			mkdir(t, filepath.Join(home, "real"))
			symlink(t, filepath.Join(home, "real"), filepath.Join(home, "link"))
			return "~/real/claude", "~/link/claude"
		},
		"same explicit dir": func(*testing.T, string) (string, string) {
			return "~/.claude-shared", "~/.claude-shared"
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			a, b := setup(t, home)
			configDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(configDir, "profiles", "a.yaml"), "agent: claude\nconfig_dir_name: a\nconfig_dir: "+a+"\n")
			writeFile(t, filepath.Join(configDir, "profiles", "b.yaml"), "agent: claude\nconfig_dir_name: b\nconfig_dir: "+b+"\n")
			_, err := Load(configDir, t.TempDir())
			if !errors.Is(err, ErrProfileDirAlias) {
				t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
			}
			for _, want := range []string{`"a"`, `"b"`, "config_dir"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}
}

func TestLoad_CrossAgentProfilesSharingDirExplainConfigDirsRemedy(t *testing.T) {
	_, err := loadYAML(t, "profiles:\n"+
		"  work-claude:\n    agent: claude\n    config_dir_name: work\n"+
		"  work-codex:\n    agent: codex\n    config_dir_name: work\n")
	if !errors.Is(err, ErrProfileDirAlias) {
		t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
	}
	for _, want := range []string{
		`"work-claude" (agent claude)`, `"work-codex" (agent codex)`, "--agent", "merge",
		`config_dir_name: work-codex, config_dirs: {codex: ~/.codex-work} on "work-codex"`,
		`config_dirs: {codex: ~/.codex-work-claude} on "work-claude"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %s", err, want)
		}
	}
	if strings.Contains(err.Error(), "profile_dir:") {
		t.Errorf("error %q suggests the all-harness pin", err)
	}

	// Following the suggested remedy loads and keeps both logins.
	cfg, err := loadYAML(t, "profiles:\n"+
		"  work-claude:\n    agent: claude\n    config_dir_name: work\n    config_dirs: {codex: ~/.codex-work-claude}\n"+
		"  work-codex:\n    agent: codex\n    config_dir_name: work-codex\n    config_dirs: {codex: ~/.codex-work}\n")
	if err != nil {
		t.Fatalf("remedied config: Load() error = %v", err)
	}
	home, _ := os.UserHomeDir()
	if got := cfg.Contexts["work-claude"].NativeConfigDir("claude", home); got != filepath.Join(home, ".claude-work") {
		t.Errorf("work-claude claude dir = %q, want its existing login dir", got)
	}
	if got := cfg.Contexts["work-codex"].NativeConfigDir("codex", home); got != filepath.Join(home, ".codex-work") {
		t.Errorf("work-codex codex dir = %q, want its existing login dir", got)
	}
}

func TestContextNativeConfigDirResolutionOrder(t *testing.T) {
	home := "/home/u"
	ctx := Context{Profile: "work", ProfileDir: "~/pinned", ConfigDirs: map[string]string{"claude": "~/claude-only"}}
	if got := ctx.NativeConfigDir("claude", home); got != "/home/u/claude-only" {
		t.Errorf("map entry: got %q", got)
	}
	if got := ctx.NativeConfigDir("codex", home); got != "/home/u/pinned" {
		t.Errorf("single pin: got %q", got)
	}
	ctx.ProfileDir = ""
	if got := ctx.NativeConfigDir("codex", home); got != "/home/u/.codex-work" {
		t.Errorf("derived: got %q", got)
	}
}

func TestLoad_InvalidConfigDirsFail(t *testing.T) {
	cases := map[string]struct{ entry, want string }{
		"unknown harness":      {"config_dir_name: w\n    config_dirs: {nosuch: ~/x}", "nosuch"},
		"harness w/o profiles": {"config_dir_name: w\n    config_dirs: {amp: ~/x}", "amp"},
		"outside home":         {"config_dir_name: w\n    config_dirs: {claude: /opt/x}", "$HOME"},
		"empty path":           {"config_dir_name: w\n    config_dirs: {claude: \"\"}", "claude"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    "+tc.entry+"\n")
			if !errors.Is(err, ErrInvalidConfigDirs) {
				t.Fatalf("Load() error = %v, want ErrInvalidConfigDirs", err)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "work") {
				t.Errorf("error %q should name profile work and %s", err, tc.want)
			}
		})
	}
}

func TestLoad_ExistingDirsComparedByIdentity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mkdir(t, filepath.Join(home, "real"))
	symlink(t, filepath.Join(home, "real"), filepath.Join(home, "link"))
	configDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(configDir, "profiles", "a.yaml"), "agent: claude\nconfig_dir_name: a\nconfig_dir: ~/real\n")
	writeFile(t, filepath.Join(configDir, "profiles", "b.yaml"), "agent: claude\nconfig_dir_name: b\nconfig_dir: ~/link\n")
	if _, err := Load(configDir, t.TempDir()); !errors.Is(err, ErrProfileDirAlias) {
		t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
	}
}

func TestLoad_ProfileEntryErrorNamesEntry(t *testing.T) {
	_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    bogus: 1\n")
	if err == nil || !strings.Contains(err.Error(), "profiles.work") {
		t.Fatalf("Load() error = %v, want it to name profiles.work", err)
	}
}

func TestLoad_ProfilesSharingNativeDirFail(t *testing.T) {
	_, err := loadYAML(t, "profiles:\n"+
		"  a:\n    agent: claude\n    config_dir_name: shared\n"+
		"  b:\n    agent: claude\n    config_dir_name: shared\n")
	if !errors.Is(err, ErrProfileDirAlias) {
		t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
	}
	if !strings.Contains(err.Error(), "config_dirs") {
		t.Errorf("guidance should mention config_dirs: %v", err)
	}
}

func TestLoad_DistinctProfileDirsPass(t *testing.T) {
	_, err := loadYAML(t, "profiles:\n"+
		"  a:\n    agent: claude\n    config_dir_name: a\n"+
		"  b:\n    agent: claude\n    config_dir_name: b\n"+
		"  c:\n    agent: claude\n")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoad_ProjectConfigMayReferenceProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir, projectDir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(configDir, "profiles", "work.yaml"), "agent: claude\n")
	writeFile(t, filepath.Join(projectDir, ProjectConfigFileName), "profile: work\n")
	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ProjectOverride.Profile != "work" {
		t.Errorf("ProjectOverride.Profile = %q, want work", cfg.ProjectOverride.Profile)
	}
}

// An unknown profile named in .aide.yaml loads without complaint: the
// reference never selects a profile, and the launch notice (see
// launcher.ProjectProfileNotice) explains it once, after resolution.
func TestLoad_ProjectConfigUnknownProfileLoads(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	configDir, projectDir := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(configDir, "profiles", "work.yaml"), "agent: claude\n")
	writeFile(t, filepath.Join(projectDir, ProjectConfigFileName), "profile: nope\n")
	cfg, err := Load(configDir, projectDir)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ProjectOverride.Profile != "nope" {
		t.Errorf("ProjectOverride.Profile = %q, want nope", cfg.ProjectOverride.Profile)
	}
}

func TestLoad_ProjectConfigDefiningProfileFails(t *testing.T) {
	bodies := map[string]string{
		"profiles:":            "profiles:\n  work:\n    agent: claude\n",
		"contexts:":            "contexts:\n  work:\n    agent: claude\n",
		"default_profile:":     "default_profile: work\n",
		"config_dir_name:":     "config_dir_name: acme\n",
		"config_dir:":          "config_dir: ~/.claude-acme\n",
		"config_dirs:":         "config_dirs: {claude: ~/.claude-acme}\n",
		"profile_dir:":         "profile_dir: ~/.claude-acme\n",
		"match:":               "match:\n  - path: ~/src\n",
		"credentials:":         "credentials:\n  openrouter: {}\n",
		"default_credentials:": "default_credentials: [openrouter]\n",
		"secret:":              "secret: personal\n",
	}
	for key, body := range bodies {
		t.Run(key, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			configDir, projectDir := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Join(configDir, "profiles"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeFile(t, filepath.Join(configDir, "profiles", "work.yaml"), "agent: claude\n")
			writeFile(t, filepath.Join(projectDir, ProjectConfigFileName), body)
			_, err := Load(configDir, projectDir)
			if !errors.Is(err, ErrProfileNotProjectScoped) {
				t.Fatalf("Load() error = %v, want ErrProfileNotProjectScoped", err)
			}
			if !strings.Contains(err.Error(), key) {
				t.Errorf("error %q does not name %s", err, key)
			}
			if !strings.Contains(err.Error(), "in your profile") {
				t.Errorf("error %q does not point at the profile", err)
			}
		})
	}
}

// A worktree-local .aide.yaml gets the same check: it may not pick
// the profile's secret store either.
func TestLoad_WorktreeFileMayNotSetSecret(t *testing.T) {
	_, wtDir := worktreeFixture(t)
	writeFile(t, filepath.Join(wtDir, ProjectConfigFileName), "secret: personal\n")
	_, err := Load(writeGlobal(t), wtDir)
	if !errors.Is(err, ErrProfileNotProjectScoped) {
		t.Fatalf("err = %v, want ErrProfileNotProjectScoped", err)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// Any profile that pins or resolves a harness's config dir to its global
// default dir (e.g. ~/.claude) is rejected at Load.
func TestLoad_ForbidsGlobalDefaultHarnessDir(t *testing.T) {
	for name, body := range map[string]string{
		"config_dirs": "profiles:\n  a:\n    agent: claude\n    config_dirs: {claude: ~/.claude}\n",
		"config_dir":  "profiles:\n  a:\n    agent: claude\n    config_dir: ~/.claude\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, body)
			if !errors.Is(err, ErrProfileDirAlias) {
				t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
			}
			for _, want := range []string{`"a"`, "~/.claude"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}
}

func TestLoad_DefaultProfileConfigDirName(t *testing.T) {
	cfg, err := loadYAML(t, "agents:\n  my-claude: {binary: claude}\nprofiles:\n"+
		"  work:\n    agent: claude\n"+
		"  aliased:\n    agent: my-claude\n"+
		"  explicit:\n    agent: claude\n    config_dir_name: custom\n"+
		"  redirected:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-r}\n"+
		"  nonprofile:\n    agent: aider\n")
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := cfg.Contexts["work"].Profile; got != "work" {
		t.Errorf("work.Profile = %q, want work", got)
	}
	if got := cfg.Contexts["aliased"].Profile; got != "aliased" {
		t.Errorf("aliased.Profile = %q, want aliased", got)
	}
	if got := cfg.Contexts["explicit"].Profile; got != "custom" {
		t.Errorf("explicit.Profile = %q, want custom", got)
	}
	if got := cfg.Contexts["redirected"]; got.Profile != "" || got.Env["CLAUDE_CONFIG_DIR"] != "~/.claude-r" {
		t.Errorf("redirected = %+v, want Profile empty and env CLAUDE_CONFIG_DIR preserved", got)
	}
	if got := cfg.Contexts["nonprofile"].Profile; got != "" {
		t.Errorf("nonprofile.Profile = %q, want empty for harness without profile support", got)
	}
}

func TestEncodeProfileYAML_OmitsDefaultConfigDirName(t *testing.T) {
	out, err := EncodeProfileYAML("work", Context{Agent: "claude", Profile: "work"})
	if err != nil {
		t.Fatalf("EncodeProfileYAML: %v", err)
	}
	if strings.Contains(string(out), "config_dir_name") {
		t.Errorf("EncodeProfileYAML included default config_dir_name:\n%s", out)
	}

	custom, err := EncodeProfileYAML("work", Context{Agent: "claude", Profile: "acme"})
	if err != nil {
		t.Fatalf("EncodeProfileYAML(custom): %v", err)
	}
	if !strings.Contains(string(custom), "config_dir_name: acme") {
		t.Errorf("EncodeProfileYAML omitted non-default config_dir_name:\n%s", custom)
	}
}

// A dir variable in env: that names a dir another profile also uses
// (through env: or its own config dir) shares that login, like two
// config_dirs naming one dir.
func TestLoad_EnvRedirectedDirsSharedByProfilesFail(t *testing.T) {
	cases := map[string]struct {
		body string
		want []string
	}{
		"same env dir": {
			"profiles:\n" +
				"  a:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-shared}\n" +
				"  b:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-shared}\n",
			[]string{`"a"`, `"b"`, "~/.claude-shared"},
		},
		"env dir is another profile's derived dir": {
			"profiles:\n" +
				"  a:\n    agent: claude\n    config_dir_name: work\n" +
				"  b:\n    agent: codex\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-work}\n",
			[]string{`"a"`, `"b"`, "~/.claude-work"},
		},
		"env dir is another profile's pinned dir": {
			"profiles:\n" +
				"  a:\n    agent: pi\n    config_dir_name: a\n    config_dirs: {pi: ~/pi-a}\n" +
				"  b:\n    agent: pi\n    env: {PI_CODING_AGENT_DIR: ~/pi-a}\n",
			[]string{`"a"`, `"b"`, "~/pi-a"},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, tc.body)
			if !errors.Is(err, ErrProfileDirAlias) {
				t.Fatalf("Load() error = %v, want ErrProfileDirAlias", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not mention %s", err, want)
				}
			}
		})
	}
}

func TestLoad_DistinctEnvRedirectedDirsLoad(t *testing.T) {
	_, err := loadYAML(t, "profiles:\n"+
		"  a:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-a}\n"+
		"  b:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: ~/.claude-b}\n"+
		"  c:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: \"{{ .ProjectRoot }}/.claude\"}\n"+
		"  d:\n    agent: claude\n    env: {CLAUDE_CONFIG_DIR: \"{{ .ProjectRoot }}/.claude\"}\n")
	if err != nil {
		t.Fatalf("Load() error = %v, want nil (distinct or templated dirs)", err)
	}
}

func TestLaunchConfigDir_AllHarnessesAndSandboxRedirect(t *testing.T) {
	home := t.TempDir()
	prev := harnessSandboxEnv
	t.Cleanup(func() { harnessSandboxEnv = prev })

	for _, d := range harness.All() {
		if !d.SupportsProfiles() || d.DefaultConfigDir == "" {
			continue
		}
		h := d.Name
		redirected := filepath.Join(home, ".config", "aide", h)
		harnessSandboxEnv = func(desc harness.Descriptor, _ string) map[string]string {
			return map[string]string{desc.ProfileEnvKey: "~/redirect-" + desc.Name}
		}

		noEnv := func(string) string { return "" }
		shellEnv := func(k string) string {
			if k == d.ProfileEnvKey {
				return "~/shell-" + h
			}
			return ""
		}

		// 1. Profile selecting its own config dir beats everything.
		isolated := Context{Profile: "work", Env: map[string]string{d.ProfileEnvKey: "~/env-" + h}}
		if got, want := isolated.LaunchConfigDir(h, home, shellEnv), filepath.Join(home, "."+h+"-work"); got != want {
			t.Errorf("%s isolated LaunchConfigDir = %q, want %q", h, got, want)
		}

		// 2. Unisolated profile env: beats shell env and sandbox redirect.
		withEnv := Context{Env: map[string]string{d.ProfileEnvKey: "~/env-" + h}}
		if got, want := withEnv.LaunchConfigDir(h, home, shellEnv), filepath.Join(home, "env-"+h); got != want {
			t.Errorf("%s env LaunchConfigDir = %q, want %q", h, got, want)
		}

		// 3. Exported shell env is ignored on unisolated Context (scrubbed on launch); falls through to sandbox redirect.
		if got, want := (Context{}).LaunchConfigDir(h, home, shellEnv), filepath.Join(home, "redirect-"+h); got != want {
			t.Errorf("%s shell LaunchConfigDir = %q, want %q", h, got, want)
		}

		// 4. Sandboxed launch without profile/env/shell override uses sandbox module redirect.
		if got, want := (Context{}).LaunchConfigDir(h, home, noEnv), filepath.Join(home, "redirect-"+h); got != want {
			t.Errorf("%s sandboxed LaunchConfigDir = %q, want %q", h, got, want)
		}

		// 5. Disabled sandbox (sandbox: false or profile: none) skips sandbox redirect and uses default dir.
		for label, sb := range map[string]*SandboxRef{
			"disabled": {Disabled: true},
			"none":     {ProfileName: "none"},
		} {
			unsandboxed := Context{Sandbox: sb}
			if got, want := unsandboxed.LaunchConfigDir(h, home, noEnv), d.DefaultDir(home); got != want {
				t.Errorf("%s (%s) LaunchConfigDir = %q, want %q (not %q)", h, label, got, want, redirected)
			}
		}
	}
	if got := (Context{}).LaunchConfigDir("aider", home, nil); got != "" {
		t.Errorf("aider LaunchConfigDir = %q, want empty", got)
	}
}

func TestDefaultProfile_NativeConfigDirLockAndStripping(t *testing.T) {
	home := t.TempDir()
	raw := "agent: claude\nconfig_dir_name: custom\nconfig_dir: ~/.claude-custom\nconfig_dirs:\n  claude: ~/.claude-pin\nenv:\n  CLAUDE_CONFIG_DIR: ~/.claude-env\n  OPENCODE_CONFIG: ~/.config/opencode-custom/opencode.jsonc\n  FOO: bar\n"
	var node yaml.Node
	if err := yaml.Unmarshal([]byte(raw), &node); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	ctx, err := DecodeProfileYAML(DefaultProfileName, &node)
	if err != nil {
		t.Fatalf("DecodeProfileYAML: %v", err)
	}
	if ctx.SelectsConfigDir() {
		t.Errorf("default profile SelectsConfigDir() = true, want false (%+v)", ctx)
	}
	if !ctx.IgnoredDefaultConfigDir {
		t.Error("expected IgnoredDefaultConfigDir = true when config_dir* or ConfigEnvKeys are present on default")
	}
	if _, hasClaudeEnv := ctx.Env["CLAUDE_CONFIG_DIR"]; hasClaudeEnv {
		t.Errorf("expected CLAUDE_CONFIG_DIR stripped from default env, got %v", ctx.Env)
	}
	if _, hasOpenCodeEnv := ctx.Env["OPENCODE_CONFIG"]; hasOpenCodeEnv {
		t.Errorf("expected OPENCODE_CONFIG stripped from default env, got %v", ctx.Env)
	}
	if ctx.Env["FOO"] != "bar" {
		t.Errorf("expected non-redirect env FOO=bar preserved, got %v", ctx.Env)
	}

	// Repeated ApplyDefaultProfileDir preserves IgnoredDefaultConfigDir == true.
	var cfg Config
	cfg.ApplyDefaultProfileDir(DefaultProfileName, &ctx)
	if !ctx.IgnoredDefaultConfigDir {
		t.Error("expected IgnoredDefaultConfigDir preserved across repeated ApplyDefaultProfileDir calls")
	}

	if got, want := ctx.NativeConfigDir("claude", home), filepath.Join(home, ".claude"); got != want {
		t.Errorf("default NativeConfigDir(claude) = %q, want %q", got, want)
	}

	encoded, err := EncodeProfileYAML(DefaultProfileName, ctx)
	if err != nil {
		t.Fatalf("EncodeProfileYAML: %v", err)
	}
	out := string(encoded)
	for _, forbidden := range []string{"config_dir_name", "config_dir", "config_dirs", "CLAUDE_CONFIG_DIR", "OPENCODE_CONFIG"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("EncodeProfileYAML(default) still contains %q:\n%s", forbidden, out)
		}
	}
}

func TestYAMLMergeKeys_ProfileAndProjectOverride(t *testing.T) {
	t.Run("ProjectOverride rejects merged gateways", func(t *testing.T) {
		var po ProjectOverride
		err := yaml.Unmarshal([]byte("profile: work\n<<: {gateways: {corp: {url: https://example.com}}}\n"), &po)
		if !errors.Is(err, ErrProfileNotProjectScoped) {
			t.Fatalf("yaml.Unmarshal() error = %v, want ErrProfileNotProjectScoped", err)
		}
	})

	t.Run("DecodeProfileYAML rejects merged retired profile key", func(t *testing.T) {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte("agent: claude\n<<: {profile: legacy}\n"), &node); err != nil {
			t.Fatalf("yaml.Unmarshal node: %v", err)
		}
		_, err := DecodeProfileYAML("work", &node)
		if err == nil || !strings.Contains(err.Error(), "profile: retired in v4.0.0") {
			t.Fatalf("DecodeProfileYAML() error = %v, want profile: retired in v4.0.0", err)
		}
	})

	t.Run("DecodeProfileYAML rejects merged unknown key", func(t *testing.T) {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte("agent: claude\n<<: {bogus_key: 1}\n"), &node); err != nil {
			t.Fatalf("yaml.Unmarshal node: %v", err)
		}
		_, err := DecodeProfileYAML("work", &node)
		if err == nil || !strings.Contains(err.Error(), `unknown key "bogus_key"`) {
			t.Fatalf("DecodeProfileYAML() error = %v, want unknown key bogus_key", err)
		}
	})

	t.Run("mappingKeyNodes terminates on alias cycles", func(t *testing.T) {
		root := &yaml.Node{Kind: yaml.MappingNode}
		mergeKey := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!merge", Value: "<<"}
		alias := &yaml.Node{Kind: yaml.AliasNode, Alias: root}
		nameKey := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "agent"}
		nameVal := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "claude"}
		root.Content = []*yaml.Node{mergeKey, alias, nameKey, nameVal}

		keys := mappingKeys(root)
		if !slices.Equal(keys, []string{"agent"}) {
			t.Fatalf("mappingKeys(cyclic) = %v, want [agent]", keys)
		}
	})
}
