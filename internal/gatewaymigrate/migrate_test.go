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
	return config.Context{Gateways: gws, Credentials: map[string]config.CredentialBinding{"github": {}}}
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
