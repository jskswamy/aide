package gatewaymigrate

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/prefs"
)

func ctxWith(gws map[string]config.GatewayConfig) config.Context {
	return config.Context{ConvertedGateways: gws, Credentials: map[string]config.CredentialBinding{"github": {}}}
}

func TestTranslatePreference(t *testing.T) {
	ctx := ctxWith(map[string]config.GatewayConfig{
		"corp":       {Harnesses: []string{"claude", "pi"}},
		"corp-codex": {Harnesses: []string{"codex"}},
		"claude-gw":  {Harnesses: []string{"claude"}},
	})
	renames := map[string]map[string]string{"codex": {"corp": "corp-codex"}}
	tests := []struct {
		name       string
		rec        prefs.Preference
		want       map[string]string
		wantNotice string
	}{
		{"unset stays untouched", prefs.Preference{Harness: "pi"}, nil, ""},
		{"empty selection is none for the slot harnesses", prefs.Preference{LegacyCredentials: prefs.Selection()},
			map[string]string{"claude": "none", "codex": "none"}, ""},
		{"empty selection for pi sets nothing", prefs.Preference{Harness: "pi", LegacyCredentials: prefs.Selection()}, nil, ""},
		{"gateway follows each harness it serves", prefs.Preference{LegacyCredentials: prefs.Selection("corp")},
			map[string]string{"claude": "corp", "pi": "corp", "codex": "corp-codex"}, ""},
		{"record harness limits the translation", prefs.Preference{Harness: "codex", LegacyCredentials: prefs.Selection("corp")},
			map[string]string{"codex": "corp-codex"}, ""},
		{"plain credential selection is none without a notice", prefs.Preference{Harness: "claude", LegacyCredentials: prefs.Selection("github")},
			map[string]string{"claude": "none"}, ""},
		{"unknown credential is none with a notice", prefs.Preference{Harness: "claude", LegacyCredentials: prefs.Selection("anthropic")},
			map[string]string{"claude": "none"}, `"anthropic"`},
		{"gateway that no longer serves the harness is dropped", prefs.Preference{Harness: "codex", LegacyCredentials: prefs.Selection("claude-gw")},
			map[string]string{"codex": "none"}, "aide gateway add"},
		{"an existing choice wins", prefs.Preference{Harness: "claude", Gateway: map[string]string{"claude": "none"}, LegacyCredentials: prefs.Selection("corp")},
			map[string]string{"claude": "none"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, notices := TranslatePreference(tt.rec, ctx, renames)
			if len(got.Gateway) != len(tt.want) {
				t.Fatalf("Gateway = %v, want %v", got.Gateway, tt.want)
			}
			for h, v := range tt.want {
				if got.Gateway[h] != v {
					t.Errorf("Gateway[%s] = %q, want %q", h, got.Gateway[h], v)
				}
			}
			// Only plain credentials (and an explicit empty selection) stay saved.
			if tt.rec.LegacyCredentials != nil {
				wantKept := slices.DeleteFunc(slices.Clone(*tt.rec.LegacyCredentials), func(c string) bool { return c != "github" })
				if keep := len(wantKept) > 0 || len(*tt.rec.LegacyCredentials) == 0; keep != (got.LegacyCredentials != nil) ||
					keep && !slices.Equal(*got.LegacyCredentials, wantKept) {
					t.Errorf("LegacyCredentials = %v, want only the plain %v", got.LegacyCredentials, wantKept)
				}
			}
			if tt.wantNotice == "" && len(notices) != 0 || tt.wantNotice != "" && !slices.ContainsFunc(notices, func(n string) bool { return strings.Contains(n, tt.wantNotice) }) {
				t.Errorf("notices = %q, want one containing %q", notices, tt.wantNotice)
			}
		})
	}
}

const legacyProfile = `agent: claude
config_dir_name: work
credentials:
  github: {backend: age, store: work, key: gh, env: [GITHUB_TOKEN], harnesses: [claude]}
default_credentials: [corp]
gateways:
  corp:
    base_url: https://gw.example.com
    store: work
    key: corp_token
    harnesses: [claude, pi]
  alpha:
    base_url: https://alpha.example.com
    store: work
    key: alpha_token
    harnesses: [opencode, codex]
`

type fakeCaches map[string]string

func (f fakeCaches) DefaultModel(profile, gw string) string { return f[profile+"/"+gw] }

func (f fakeCaches) PinnedModel(_ config.Context, gw string) string { return f["pin/"+gw] }

func loadLegacy(t *testing.T, body string) (cfgDir string, cfg *config.Config) {
	t.Helper()
	cfgDir = writeLegacy(t, body)
	cfg, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	return cfgDir, cfg
}

// writeLegacy writes body as the profile work under a fresh HOME.
func writeLegacy(t *testing.T, body string) (cfgDir string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfgDir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgDir
}

func TestPlanGatewayMigration(t *testing.T) {
	_, cfg := loadLegacy(t, legacyProfile)
	if !cfg.NeedsGatewayMigration {
		t.Fatal("legacy gateways must flag the config")
	}
	plan, err := PlanGatewayMigration(cfg, fakeCaches{"work/corp": "claude-sonnet-4-5"})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Contexts["work"].Gateways["corp"].BaseURL == "" || !cfg.NeedsGatewayMigration {
		t.Error("planning changed the loaded config")
	}
	got := plan.Config.Contexts["work"]
	if plan.Config.NeedsGatewayMigration {
		t.Error("the planned config is still flagged")
	}
	if got.GatewayChoice["claude"] != "corp" || got.GatewayChoice["pi"] != "corp" || got.GatewayChoice["opencode"] != "alpha" || got.GatewayChoice["codex"] != "alpha" {
		t.Errorf("gateway_choice = %v", got.GatewayChoice)
	}
	if len(got.DefaultCredentials) != 0 || got.Credentials["github"].Key != "gh" {
		t.Errorf("default_credentials = %v, credentials = %v; the gateway name goes, plain credentials stay opt-in", got.DefaultCredentials, got.Credentials)
	}
	if got.Gateways["corp"].API != "anthropic-messages" || got.Gateways["corp"].Model != "claude-sonnet-4-5" ||
		got.Gateways["alpha"].API != "anthropic-messages" || got.Gateways["alpha"].URL != "https://alpha.example.com" ||
		!slices.Equal(got.Gateways["alpha"].Harnesses, []string{"opencode", "codex"}) {
		t.Errorf("gateways = %+v", got.Gateways)
	}
	if _, ok := got.Gateways["alpha-codex"]; ok {
		t.Errorf("unexpected alpha-codex sibling in %+v", got.Gateways)
	}
	var inherited bool
	for _, n := range plan.Notes {
		inherited = inherited || strings.Contains(n, "opencode now uses gateway \"alpha\", inherited from the old sorted gateway order")
		if strings.Contains(n, `claude now uses`) {
			t.Errorf("a choice named in default_credentials is not inherited: %s", n)
		}
	}
	if !inherited {
		t.Errorf("notes = %v, want opencode flagged as inherited", plan.Notes)
	}
}

func TestPlanNotesCodexLostWithUseCommand(t *testing.T) {
	// alpha claims codex, so corp (every harness by default) loses it.
	_, cfg := loadLegacy(t, strings.NewReplacer("default_credentials: [corp]\n", "", "    harnesses: [claude, pi]\n", "").Replace(legacyProfile))
	plan, _ := PlanGatewayMigration(cfg, nil)
	want := "profile \"work\": gateway \"corp\" no longer serves codex"
	if len(plan.Notes) == 0 || !strings.Contains(strings.Join(plan.Notes, "\n"), want) {
		t.Errorf("notes = %v, want %q", plan.Notes, want)
	}
}

func TestPlanCollapsesExistingCodexSibling(t *testing.T) {
	_, cfg := loadLegacy(t, `agent: claude
config_dir_name: work
gateway_choice:
  claude: corp
  codex: corp-codex
  pi: corp
gateways:
  corp:
    url: https://gw.example.com
    api: anthropic-messages
    store: work
    key: corp_token
    harnesses: [claude, pi, omp, opencode]
  corp-codex:
    url: https://gw.example.com/v1
    api: openai-responses
    store: work
    key: corp_token
    harnesses: [codex]
`)
	if !cfg.NeedsGatewayMigration {
		t.Fatal("a split <gw>-codex sibling must flag NeedsGatewayMigration")
	}
	plan, err := PlanGatewayMigration(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := plan.Config.Contexts["work"]
	if _, ok := got.Gateways["corp-codex"]; ok {
		t.Errorf("corp-codex was not collapsed: %+v", got.Gateways)
	}
	if !slices.Contains(got.Gateways["corp"].Harnesses, "codex") {
		t.Errorf("corp.Harnesses = %v, want codex merged in", got.Gateways["corp"].Harnesses)
	}
	if got.GatewayChoice["codex"] != "corp" {
		t.Errorf("gateway_choice.codex = %q, want corp", got.GatewayChoice["codex"])
	}
}

func TestApplyBacksUpWritesAndIsIdempotent(t *testing.T) {
	cfgDir, cfg := loadLegacy(t, legacyProfile)
	state := t.TempDir()
	prefsPath := filepath.Join(state, "preferences.json")
	if err := os.WriteFile(prefsPath, []byte(`{"version":1,"profiles":{"work":{"github.com/o/r":{"harness":"pi","credentials":["corp"]}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Migrate(cfg, nil, cfgDir, state)
	if err != nil || res.ReadOnly {
		t.Fatalf("Migrate() = %+v, %v", res, err)
	}
	for _, f := range []string{"config.yaml.bak", "profiles/work.yaml.bak", "preferences.json.bak"} {
		if _, err := os.Stat(filepath.Join(res.BackupDir, f)); err != nil {
			t.Errorf("missing backup %s: %v", f, err)
		}
	}
	if !strings.Contains(res.Summary, res.BackupDir) || !strings.Contains(res.Summary, "inherited") {
		t.Errorf("summary = %q", res.Summary)
	}
	if cfg.NeedsGatewayMigration || cfg.Contexts["work"].GatewayChoice["claude"] != "corp" {
		t.Error("Migrate must leave cfg as the migrated config")
	}
	loaded, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.NeedsGatewayMigration || loaded.Contexts["work"].GatewayChoice["pi"] != "corp" || loaded.Contexts["work"].GatewayChoice["codex"] != "alpha" {
		t.Errorf("reloaded = %+v", loaded.Contexts["work"])
	}
	pf, err := prefs.Load(prefsPath)
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := pf.Get(prefs.Key{Profile: "work", Remote: "github.com/o/r"}); p.LegacyCredentials != nil || p.Gateway["pi"] != "corp" {
		t.Errorf("preference = %+v, want translated to a pi choice", p)
	}
	// A second run changes nothing and backs up nothing.
	res2, err := Migrate(loaded, nil, cfgDir, state)
	if err != nil || res2.BackupDir != "" || res2.Summary != "" {
		t.Errorf("second Migrate() = %+v, %v", res2, err)
	}
}

func TestApplyReadOnlyConfigDirKeepsInMemoryTranslation(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0o500 directory permissions")
	}
	cfgDir, cfg := loadLegacy(t, legacyProfile)
	for _, d := range []string{filepath.Join(cfgDir, "profiles"), cfgDir} {
		if err := os.Chmod(d, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o700) })
	}
	state := t.TempDir()
	res, err := Migrate(cfg, nil, cfgDir, state)
	if err != nil || !res.ReadOnly || !strings.Contains(res.Summary, "aide config migrate") || !strings.HasSuffix(res.Summary, "\n") {
		t.Fatalf("Migrate() = %+v, %v; want a read-only result with the hint", res, err)
	}
	if _, err := os.Stat(filepath.Join(state, "migrations")); !os.IsNotExist(err) {
		t.Errorf("a read-only dir left backups behind: %v", err)
	}
	if !cfg.NeedsGatewayMigration {
		t.Error("cfg must stay as loaded when nothing was written")
	}
	if b, _ := os.ReadFile(filepath.Join(cfgDir, "profiles", "work.yaml")); !strings.Contains(string(b), "base_url") {
		t.Error("the read-only config changed")
	}
}

// The model OpenCode pins to a gateway becomes its model, ahead of the
// catalogue default.
func TestPlanGatewayMigration_PinnedModelWins(t *testing.T) {
	_, cfg := loadLegacy(t, legacyProfile)
	plan, err := PlanGatewayMigration(cfg, fakeCaches{"work/alpha": "claude-sonnet-4-5", "pin/alpha": "claude-opus-4"})
	if err != nil {
		t.Fatal(err)
	}
	if got := plan.Config.Contexts["work"].Gateways["alpha"].Model; got != "claude-opus-4" {
		t.Errorf("alpha model = %q, want the pinned claude-opus-4", got)
	}
}

const legacyCredentialProfile = `agent: claude
config_dir_name: work
secret: work
env:
  CLAUDE_CODE_USE_VERTEX: "1"
  CLOUD_ML_REGION: us-east5
  ANTHROPIC_VERTEX_PROJECT_ID: acme-ml
  EDITOR: vim
credentials:
  anthropic: {backend: age, store: work, key: anthropic_api_key}
  openrouter: {backend: age, store: work, key: openrouter_api_key}
  gemini: {backend: age, store: work, key: gemini_key}
  github: {backend: age, store: work, key: gh, env: [GITHUB_TOKEN], harnesses: [claude]}
  corp:
    backend: age
    store: work
    key: corp_token
    for:
      pi: {env: [CORP_KEY], set: {OPENAI_BASE_URL: "https://llm.corp/v1"}}
      codex: {env: [CORP_KEY], set: {OPENAI_BASE_URL: "https://llm.corp/v1"}}
default_credentials: [anthropic, openrouter, gemini, github]
`

func TestPlanConvertsProviderCredentials(t *testing.T) {
	_, cfg := loadLegacy(t, legacyCredentialProfile)
	if !cfg.NeedsGatewayMigration {
		t.Fatal("provider credentials must flag the config")
	}
	plan, err := PlanGatewayMigration(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := plan.Config.Contexts["work"]
	for _, name := range []string{"anthropic", "openrouter", "corp", "vertex"} {
		if _, ok := got.Gateways[name]; !ok {
			t.Errorf("gateway %q missing from %v", name, got.Gateways)
		}
	}
	if _, ok := got.Gateways["corp-codex"]; ok {
		t.Errorf("unexpected corp-codex in %v", got.Gateways)
	}
	if len(got.Credentials) != 2 || got.Credentials["gemini"].Key != "gemini_key" || got.Credentials["github"].Key != "gh" {
		t.Errorf("credentials = %v, want gemini and github only", got.Credentials)
	}
	if !slices.Equal(got.DefaultCredentials, []string{"gemini", "github"}) || len(got.Env) != 3 || got.Env["EDITOR"] != "vim" || got.Env["CLOUD_ML_REGION"] == "" {
		t.Errorf("default_credentials = %v, env = %v", got.DefaultCredentials, got.Env)
	}
	// The vertex switch wins for claude, as it did; the rest follow default_credentials
	// (corp is not default-selected, so codex keeps its own login).
	want := map[string]string{"claude": "vertex", "pi": "anthropic", "omp": "anthropic", "opencode": "anthropic", "codex": "none"}
	for h, v := range want {
		if got.GatewayChoice[h] != v {
			t.Errorf("gateway_choice[%s] = %q, want %q", h, got.GatewayChoice[h], v)
		}
	}
	notes := strings.Join(plan.Notes, "\n")
	for _, w := range []string{
		`credential "anthropic" became gateway "anthropic"`,
		`credential "openrouter" no longer serves codex`,
		`env: CLAUDE_CODE_USE_VERTEX became gateway "vertex"`,
	} {
		if !strings.Contains(notes, w) {
			t.Errorf("notes lack %q:\n%s", w, notes)
		}
	}
}

func TestApplyPersistsProviderCredentialsOnce(t *testing.T) {
	cfgDir, cfg := loadLegacy(t, legacyCredentialProfile)
	state := t.TempDir()
	res, err := Migrate(cfg, nil, cfgDir, state)
	if err != nil || res.ReadOnly {
		t.Fatalf("Migrate() = %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(res.BackupDir, "profiles/work.yaml.bak")); err != nil {
		t.Errorf("the profile was not backed up: %v", err)
	}
	loaded, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatalf("the migrated config must load: %v", err)
	}
	got := loaded.Contexts["work"]
	if loaded.NeedsGatewayMigration || len(got.ConvertedCredentials) != 0 || len(got.ConvertedEnv) != 0 || len(got.DerivedChoice) != 0 {
		t.Errorf("reloaded profile still converts: %+v", got)
	}
	if got.GatewayChoice["claude"] != "vertex" || got.Gateways["vertex"].Project != "acme-ml" || got.Gateways["anthropic"].Preset != "anthropic" {
		t.Errorf("reloaded = %+v", got)
	}
	body, _ := os.ReadFile(filepath.Join(cfgDir, "profiles", "work.yaml"))
	if strings.Contains(string(body), "CLAUDE_CODE_USE_VERTEX") || strings.Contains(string(body), "anthropic_api_key: ") {
		t.Errorf("migrated profile keeps converted entries:\n%s", body)
	}
	if res2, err := Migrate(loaded, nil, cfgDir, state); err != nil || res2.BackupDir != "" {
		t.Errorf("second Migrate() = %+v, %v", res2, err)
	}
}

func TestMigrateIsolatesEnvPinnedNativeDir(t *testing.T) {
	cfgDir, cfg := loadLegacy(t, "agent: claude\nenv:\n  CLAUDE_CONFIG_DIR: ~/.claude\n  PI_CODING_AGENT_DIR: ~/custom-pi\n")
	res, err := Migrate(cfg, nil, cfgDir, t.TempDir())
	if err != nil || res.ReadOnly || res.BackupDir == "" {
		t.Fatalf("Migrate() = %+v, %v", res, err)
	}
	if !strings.Contains(res.Summary, "profile \"work\": CLAUDE_CONFIG_DIR") {
		t.Errorf("summary lacks the isolation note:\n%s", res.Summary)
	}
	body, _ := os.ReadFile(filepath.Join(cfgDir, "profiles", "work.yaml"))
	if strings.Contains(string(body), "CLAUDE_CONFIG_DIR") || !strings.Contains(string(body), "omp: ~/custom-pi") {
		t.Errorf("migrated profile:\n%s", body)
	}
	loaded, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatalf("the migrated config must load: %v", err)
	}
	got := loaded.Contexts["work"]
	if loaded.NeedsGatewayMigration || got.Profile != "work" || got.ConfigDirs["omp"] != "~/custom-pi" || len(got.IsolatedEnv) != 0 {
		t.Errorf("reloaded = %+v (needs migration %v)", got, loaded.NeedsGatewayMigration)
	}
}

// A named profile whose env: only pins a custom dir is isolated too, so
// every harness it runs has its own dir; the migration persists the
// same result the in-memory translation has.
func TestMigrateIsolatesCustomEnvPin(t *testing.T) {
	cfgDir, cfg := loadLegacy(t, "agent: claude\nenv:\n  CLAUDE_CONFIG_DIR: ~/claude-work\n")
	home, _ := os.UserHomeDir()
	before := cfg.Contexts["work"]
	if dir := before.LaunchConfigDir("pi", home, nil); dir != filepath.Join(home, ".pi-work") {
		t.Errorf("pi dir before migration = %q, want ~/.pi-work", dir)
	}
	if _, err := Migrate(cfg, nil, cfgDir, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(cfgDir, "")
	if err != nil {
		t.Fatalf("the migrated config must load: %v", err)
	}
	got := loaded.Contexts["work"]
	if loaded.NeedsGatewayMigration || got.Profile != "work" || got.ConfigDirs["claude"] != "~/claude-work" || len(got.Env) != 0 ||
		got.LaunchConfigDir("pi", home, nil) != filepath.Join(home, ".pi-work") {
		t.Errorf("reloaded = %+v (needs migration %v)", got, loaded.NeedsGatewayMigration)
	}
}

// A dir variable that cannot move into config_dirs (outside $HOME here)
// isolates nothing: the native pin keeps failing the load with the hand
// edit to make, rather than migrating to a config that is not isolated.
func TestUnmovableDirVariableIsNotIsolated(t *testing.T) {
	cfgDir := writeLegacy(t, "agent: claude\nenv:\n  CLAUDE_CONFIG_DIR: ~/.claude\n  CODEX_HOME: /data/codex\n")
	_, err := config.Load(cfgDir, "")
	if !errors.Is(err, config.ErrProfileDirAlias) || !strings.Contains(err.Error(), "config_dirs") {
		t.Fatalf("Load() error = %v, want ErrProfileDirAlias asking for a hand edit into config_dirs", err)
	}
}
