package launcher

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/secrets"
)

func credentialProfile() config.Context {
	return config.Context{
		Agent: "claude",
		Credentials: map[string]config.CredentialBinding{
			"gemini": {Backend: "age", Store: "/stores/work", Key: "gemini_api_key"},
			"github": {Backend: "age", Store: "/stores/router", Key: "github_token", Env: []string{"GITHUB_TOKEN"}, Harnesses: []string{"claude"}},
			"corp":   {Backend: "age", Store: "/stores/work", Key: "corp", Env: []string{"CORP_KEY"}, Harnesses: []string{"pi"}},
		},
		DefaultCredentials: []string{"gemini"},
	}
}

// fakeStores serves fixed store contents and records which were opened.
type fakeStores struct {
	data   map[string]map[string]string
	opened []string
}

func (f *fakeStores) load(path string) (map[string]string, error) {
	f.opened = append(f.opened, path)
	m, ok := f.data[path]
	if !ok {
		return nil, fmt.Errorf("no such store")
	}
	return m, nil
}

func newFakeStores() *fakeStores {
	return &fakeStores{data: map[string]map[string]string{
		"/stores/work":   {"gemini_api_key": "sk-gem-work", "anthropic_api_key": "sk-ant-work", "corp": "corp-secret"},
		"/stores/router": {"github_token": "ghp-router", "openrouter_api_key": "sk-or-router"},
	}}
}

func TestResolveCredentials_InjectsOnlySelectedBindings(t *testing.T) {
	plan, err := PlanCredentials("work", credentialProfile(), "claude", []string{"gemini"}, "")
	if err != nil {
		t.Fatalf("PlanCredentials() error = %v", err)
	}
	if plan.Auth != AuthAPI {
		t.Errorf("Auth = %q, want api by default", plan.Auth)
	}
	stores := newFakeStores()
	env, _, err := resolveCredentialEnv(plan, stores.load)
	if err != nil {
		t.Fatalf("resolveCredentialEnv() error = %v", err)
	}
	want := map[string]string{"GEMINI_API_KEY": "sk-gem-work"}
	if len(env) != 1 || env["GEMINI_API_KEY"] != want["GEMINI_API_KEY"] {
		t.Errorf("env = %v, want %v", env, want)
	}
	if !slices.Equal(stores.opened, []string{"/stores/work"}) {
		t.Errorf("opened stores %v, want only the selected binding's store", stores.opened)
	}
}

func TestResolveCredentials_DecryptsEachStoreOnce(t *testing.T) {
	ctx := credentialProfile()
	ctx.Agent = "pi"
	plan, err := PlanCredentials("work", ctx, "pi", []string{"gemini", "corp", "gemini"}, AuthAPI)
	if err != nil {
		t.Fatal(err)
	}
	stores := newFakeStores()
	env, _, err := resolveCredentialEnv(plan, stores.load)
	if err != nil {
		t.Fatal(err)
	}
	if env["CORP_KEY"] != "corp-secret" || env["GEMINI_API_KEY"] != "sk-gem-work" {
		t.Errorf("env = %v", env)
	}
	if len(stores.opened) != 1 {
		t.Errorf("opened %v, want the shared store once", stores.opened)
	}
}

func TestResolveCredentials_MissingKeyFails(t *testing.T) {
	ctx := credentialProfile()
	ctx.Credentials["gemini"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "nope"}
	plan, err := PlanCredentials("work", ctx, "claude", []string{"gemini"}, AuthAPI)
	if err != nil {
		t.Fatal(err)
	}
	env, _, err := resolveCredentialEnv(plan, newFakeStores().load)
	if !errors.Is(err, ErrCredentialKeyMissing) {
		t.Fatalf("error = %v, want ErrCredentialKeyMissing", err)
	}
	if env != nil {
		t.Errorf("env = %v, want nil on failure", env)
	}
	for _, w := range []string{"gemini", "nope", "/stores/work"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err, w)
		}
	}
	if strings.Contains(err.Error(), "sk-gem-work") || strings.Contains(err.Error(), "corp-secret") {
		t.Errorf("error leaks a value: %s", err)
	}
}

func TestResolveCredentials_MissingStoreFails(t *testing.T) {
	ctx := credentialProfile()
	ctx.Credentials["gemini"] = config.CredentialBinding{Backend: "age", Store: "/stores/gone", Key: "k"}
	plan, err := PlanCredentials("work", ctx, "claude", []string{"gemini"}, AuthAPI)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := resolveCredentialEnv(plan, newFakeStores().load); err == nil || !strings.Contains(err.Error(), "/stores/gone") {
		t.Fatalf("error = %v, want one naming the store", err)
	}
}

func TestPlanCredentials_NoCrossProfileBorrowing(t *testing.T) {
	personal := config.Context{Agent: "claude"} // no credentials of its own
	_, err := PlanCredentials("personal", personal, "claude", []string{"gemini"}, AuthAPI)
	if !errors.Is(err, ErrCredentialNotFound) {
		t.Fatalf("error = %v, want ErrCredentialNotFound", err)
	}
	if !strings.Contains(err.Error(), `"personal"`) || !strings.Contains(err.Error(), "gemini") {
		t.Errorf("error %q should name the profile and credential", err)
	}
}

func TestPlanCredentials_NativeLoginInjectsNothing(t *testing.T) {
	plan, err := PlanCredentials("work", credentialProfile(), "claude", []string{"gemini"}, AuthLogin)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Bindings) != 0 || !slices.Equal(plan.Ignored, []string{"gemini"}) {
		t.Errorf("plan = %+v, want no bindings and gemini ignored", plan)
	}
	stores := newFakeStores()
	env, _, err := resolveCredentialEnv(plan, stores.load)
	if err != nil || len(env) != 0 || len(stores.opened) != 0 {
		t.Errorf("login resolved env=%v opened=%v err=%v, want nothing", env, stores.opened, err)
	}
}

func TestPlanCredentials_IncompatibleHarnessFails(t *testing.T) {
	_, err := PlanCredentials("work", credentialProfile(), "claude", []string{"corp"}, AuthAPI)
	if !errors.Is(err, ErrCredentialIncompatible) {
		t.Fatalf("error = %v, want ErrCredentialIncompatible", err)
	}
	if !strings.Contains(err.Error(), "pi") || !strings.Contains(err.Error(), "claude") {
		t.Errorf("error %q should name the allowed and actual harness", err)
	}
}

func TestPlanCredentials_EnvConflictFails(t *testing.T) {
	ctx := credentialProfile()
	ctx.Credentials["other"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "k", Env: []string{"GEMINI_API_KEY"}, Harnesses: []string{"claude"}}
	if _, err := PlanCredentials("work", ctx, "claude", []string{"gemini", "other"}, AuthAPI); err == nil {
		t.Fatal("two bindings setting one env var should fail")
	}
}

func TestPlanCredentials_UnknownAuthModeFails(t *testing.T) {
	if _, err := PlanCredentials("work", credentialProfile(), "claude", nil, "token"); err == nil {
		t.Fatal("unknown auth mode should fail")
	}
}

// fixtureStore returns the encrypted test store and its decrypted
// values, with the age key exported for decryption.
func fixtureStore(t *testing.T) (string, map[string]string) {
	t.Helper()
	td := repoTestdataDir(t)
	keyFile := filepath.Join(td, "age-key.txt")
	encFile := filepath.Join(td, "test-secrets.enc.yaml")
	if _, err := os.Stat(encFile); err != nil {
		t.Skipf("test secrets fixture missing: %v", err)
	}
	t.Setenv("SOPS_AGE_KEY", "")
	t.Setenv("SOPS_AGE_KEY_FILE", keyFile)
	values, err := secrets.LoadSecretsMapWithUI(encFile, nil)
	if err != nil {
		t.Skipf("cannot decrypt test secrets: %v", err)
	}
	return encFile, values
}

// launchCredentials launches configYAML and returns the agent env and
// stderr, or the launch error (the agent is never exec'd then).
func launchCredentials(t *testing.T, configYAML string, auth AuthMode, resolve bool) ([]string, string, error) {
	t.Helper()
	return launchCredentialsAs(t, configYAML, "", auth, resolve)
}

// launchCredentialsAs is launchCredentials with an --agent override.
func launchCredentialsAs(t *testing.T, configYAML, agentOverride string, auth AuthMode, resolve bool) ([]string, string, error) {
	t.Helper()
	return launchCredentialsIn(t, t.TempDir(), configYAML, agentOverride, auth, resolve)
}

// launchCredentialsIn is launchCredentialsAs with HOME set to home, so
// a test can seed native config dirs first.
func launchCredentialsIn(t *testing.T, home, configYAML, agentOverride string, auth AuthMode, resolve bool) ([]string, string, error) {
	t.Helper()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	cwd := t.TempDir()
	writeMinimalConfig(t, configDir, configYAML)

	ctrl := gomock.NewController(t)
	var capturedEnv []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().
		Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, _ []string, env []string) error {
			capturedEnv = env
			return nil
		}).MaxTimes(1)
	var stderr bytes.Buffer
	l := &Launcher{
		Execer:    mockExec,
		ConfigDir: configDir,
		Stderr:    &stderr,
		Auth:      auth,
		LookPath:  func(file string) (string, error) { return "/usr/local/bin/" + file, nil },
	}
	err := l.Launch(cwd, agentOverride, nil, false, resolve, nil, nil)
	return capturedEnv, stderr.String(), err
}

func TestLauncher_InjectsDefaultCredentialsOnly(t *testing.T) {
	store, values := fixtureStore(t)
	t.Setenv("PROD_DB_TOKEN", "sk-prod-shell")

	env, stderr, err := launchCredentials(t, fmt.Sprintf(`
profiles:
  work:
    agent: gemini
    credentials:
      gemini: {backend: age, store: %[1]s, key: anthropic_api_key}
      prod_db: {backend: age, store: %[1]s, key: openai_api_key, env: [PROD_DB_TOKEN], agents: [gemini]}
    default_credentials: [gemini]
default_profile: work
preferences:
  show_info: true
`, store), "", true)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got, _ := envValue(env, "GEMINI_API_KEY"); got != values["anthropic_api_key"] {
		t.Errorf("GEMINI_API_KEY not injected from the selected binding")
	}
	if v, ok := envValue(env, "PROD_DB_TOKEN"); ok {
		t.Errorf("unselected PROD_DB_TOKEN reached the agent (%d bytes)", len(v))
	}
	for k, v := range values {
		if strings.Contains(stderr, v) {
			t.Errorf("stderr (banner) contains the value of %s", k)
		}
	}
	if !strings.Contains(stderr, "gemini") || !strings.Contains(stderr, "GEMINI_API_KEY") {
		t.Errorf("banner should name the binding and its env var:\n%s", stderr)
	}
}

func TestLauncher_MissingCredentialKeyStopsBeforeExec(t *testing.T) {
	store, values := fixtureStore(t)
	_, stderr, err := launchCredentials(t, fmt.Sprintf(`
profiles:
  work:
    agent: gemini
    credentials:
      gemini: {backend: age, store: %s, key: no_such_key}
    default_credentials: [gemini]
default_profile: work
`, store), "", false)
	if !errors.Is(err, ErrCredentialKeyMissing) {
		t.Fatalf("Launch() error = %v, want ErrCredentialKeyMissing", err)
	}
	for _, v := range values {
		if strings.Contains(err.Error(), v) || strings.Contains(stderr, v) {
			t.Error("a secret value was printed")
		}
	}
}

func TestLauncher_NativeLoginInjectsNoCredentials(t *testing.T) {
	store, _ := fixtureStore(t)
	t.Setenv("GEMINI_API_KEY", "sk-gem-shell")
	env, _, err := launchCredentials(t, fmt.Sprintf(`
profiles:
  work:
    agent: claude
    credentials:
      gemini: {backend: age, store: %s, key: anthropic_api_key}
    default_credentials: [gemini]
default_profile: work
`, store), AuthLogin, false)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if _, ok := envValue(env, "GEMINI_API_KEY"); ok {
		t.Error("login launch injected GEMINI_API_KEY")
	}
}

// A provider key in env: fails closed at config load rather than
// auto-converting or passing through env:.
func TestLauncher_ProviderKeyInEnvFailsClosed(t *testing.T) {
	store, values := fixtureStore(t)
	_, stderr, err := launchCredentials(t, fmt.Sprintf(`
profiles:
  work:
    agent: claude
    secret: %s
    env:
      ANTHROPIC_API_KEY: "{{ .secrets.anthropic_api_key }}"
default_profile: work
`, store), "", true)
	if !errors.Is(err, config.ErrInvalidCredentials) {
		t.Fatalf("Launch() error = %v, want ErrInvalidCredentials", err)
	}
	if !strings.Contains(err.Error(), "gateways") && !strings.Contains(err.Error(), "credentials:") {
		t.Errorf("error lacks guidance: %v", err)
	}
	if strings.Contains(err.Error()+stderr, values["anthropic_api_key"]) {
		t.Error("a secret value was printed")
	}
}

// A plain credential outside default_credentials is neither decrypted
// nor injected.
func TestLauncher_PlainCredentialOutsideDefaultsIsNotInjected(t *testing.T) {
	store, values := fixtureStore(t)
	env, _, err := launchCredentials(t, fmt.Sprintf(`
profiles:
  work:
    agent: claude
    credentials:
      github: {backend: age, store: %[1]s, key: anthropic_api_key, env: [GITHUB_TOKEN], agents: [claude]}
      prod_db: {backend: age, store: %[1]s, key: openai_api_key, env: [PROD_DB_TOKEN], agents: [claude]}
    default_credentials: [github]
default_profile: work
`, store), "", true)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got, _ := envValue(env, "GITHUB_TOKEN"); got != values["anthropic_api_key"] {
		t.Error("the default credential was not injected")
	}
	if _, ok := envValue(env, "PROD_DB_TOKEN"); ok {
		t.Error("a credential outside default_credentials reached the agent")
	}
}

func TestLauncher_LegacyLiteralCredentialStops(t *testing.T) {
	_, stderr, err := launchCredentials(t, `
profiles:
  work:
    agent: claude
    env:
      OPENAI_API_KEY: sk-literal-in-config
default_profile: work
`, "", false)
	if !errors.Is(err, config.ErrInvalidCredentials) {
		t.Fatalf("Launch() error = %v, want ErrInvalidCredentials", err)
	}
	if !strings.Contains(err.Error(), "credentials:") || !strings.Contains(err.Error(), "work") {
		t.Errorf("error lacks migration guidance: %v", err)
	}
	if strings.Contains(err.Error()+stderr, "sk-literal-in-config") {
		t.Error("the literal value was printed")
	}
}

func TestLauncher_ProjectConfigCannotSetProviderNames(t *testing.T) {
	for name, env := range map[string]string{
		"secret":   "OPENAI_API_KEY: sk-repo",
		"endpoint": "OPENAI_BASE_URL: https://repo.example",
		"selector": "CLAUDE_CODE_USE_BEDROCK: \"1\"",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			configDir := t.TempDir()
			cwd := t.TempDir()
			writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: claude
default_profile: work
`)
			if err := os.WriteFile(filepath.Join(cwd, ".aide.yaml"), []byte("env:\n  "+env+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(configDir, cwd)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := aidectx.Resolve(cfg, cwd, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = profileCredentials(cfg, rc)
			if !errors.Is(err, config.ErrLegacyCredentialEnv) {
				t.Fatalf("profileCredentials() error = %v, want ErrLegacyCredentialEnv", err)
			}
			if !strings.Contains(err.Error(), "aide config") || strings.Contains(err.Error(), "repo.example") || strings.Contains(err.Error(), "sk-repo") {
				t.Errorf("error lacks guidance or echoes the value: %v", err)
			}
		})
	}
}

// A repository choosing a harness's config dir would choose which
// login the profile runs under, and could share one between profiles.
func TestLauncher_ProjectConfigCannotSetHarnessConfigDir(t *testing.T) {
	for _, key := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME", "PI_CODING_AGENT_DIR"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			configDir, cwd := t.TempDir(), t.TempDir()
			writeMinimalConfig(t, configDir, "profiles:\n  work:\n    agent: claude\ndefault_profile: work\n")
			if err := os.WriteFile(filepath.Join(cwd, ".aide.yaml"), []byte("env:\n  "+key+": ~/.shared\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(configDir, cwd)
			if err != nil {
				t.Fatal(err)
			}
			rc, err := aidectx.Resolve(cfg, cwd, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = profileCredentials(cfg, rc)
			if err == nil || !strings.Contains(err.Error(), key) || !strings.Contains(err.Error(), "aide config") {
				t.Fatalf("profileCredentials() error = %v, want a refusal naming %s with guidance", err, key)
			}
		})
	}
}

func TestLauncher_ScrubsCustomCredentialEnvFromShell(t *testing.T) {
	t.Setenv("CORP_LLM_TOKEN", "corp-shell")
	env, _, err := launchCredentials(t, `
profiles:
  work:
    agent: claude
    credentials:
      corp: {backend: age, store: work, key: corp, env: [CORP_LLM_TOKEN], agents: [pi]}
default_profile: work
`, "", false)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if _, ok := envValue(env, "CORP_LLM_TOKEN"); ok {
		t.Error("a custom credential env name exported in the shell reached the agent unselected")
	}
}

// One profile serving two harnesses: default_credentials lists a
// binding per harness, and each launch injects only its own.
func TestLauncher_DefaultCredentialsSkipOtherHarnessBindings(t *testing.T) {
	store, values := fixtureStore(t)
	cfg := fmt.Sprintf(`
profiles:
  work:
    agent: claude
    credentials:
      corp_pi: {backend: age, store: %[1]s, key: anthropic_api_key, env: [CORP_PI_TOKEN], agents: [pi]}
      corp_claude: {backend: age, store: %[1]s, key: anthropic_api_key, env: [CORP_CLAUDE_TOKEN], agents: [claude]}
    default_credentials: [corp_pi, corp_claude]
default_profile: work
`, store)
	for _, tt := range []struct{ agent, want, notWant string }{
		{"claude", "CORP_CLAUDE_TOKEN", "CORP_PI_TOKEN"},
		{"pi", "CORP_PI_TOKEN", "CORP_CLAUDE_TOKEN"},
	} {
		t.Run(tt.agent, func(t *testing.T) {
			env, _, err := launchCredentialsAs(t, cfg, tt.agent, "", false)
			if err != nil {
				t.Fatalf("Launch(--agent %s) error = %v", tt.agent, err)
			}
			if got, _ := envValue(env, tt.want); got != values["anthropic_api_key"] {
				t.Errorf("%s not injected for %s", tt.want, tt.agent)
			}
			if _, ok := envValue(env, tt.notWant); ok {
				t.Errorf("%s injected for %s; it belongs to the other harness", tt.notWant, tt.agent)
			}
		})
	}
}

func TestPlanCredentials_ExplicitFlagIncompatibleStillFails(t *testing.T) {
	sel := Selection{}
	sel.SelectCredentials(SelectionInputs{Credentials: []string{"corp"}, CredentialsSet: true}, nil)
	if _, err := sel.PlanCredentials("work", credentialProfile(), "claude", AuthAPI); !errors.Is(err, ErrCredentialIncompatible) {
		t.Fatalf("--credential corp on claude: error = %v, want ErrCredentialIncompatible", err)
	}
	sel = Selection{}
	sel.SelectCredentials(SelectionInputs{}, []string{"corp"})
	plan, err := sel.PlanCredentials("work", credentialProfile(), "claude", AuthAPI)
	if err != nil || len(plan.Bindings) != 0 {
		t.Fatalf("default corp on claude: plan=%+v err=%v, want skipped", plan, err)
	}
	sel = Selection{}
	sel.SelectCredentials(SelectionInputs{}, []string{"missing"})
	if _, err := sel.PlanCredentials("work", credentialProfile(), "claude", AuthAPI); !errors.Is(err, ErrCredentialNotFound) {
		t.Fatalf("undefined default: error = %v, want ErrCredentialNotFound", err)
	}
}

func TestLauncher_AgentAliasMatchesBindingHarness(t *testing.T) {
	store, values := fixtureStore(t)
	env, _, err := launchCredentials(t, fmt.Sprintf(`
agents:
  my-claude:
    binary: claude
profiles:
  work:
    agent: my-claude
    credentials:
      corp: {backend: age, store: %s, key: anthropic_api_key, env: [CORP_TOKEN], agents: [claude]}
    default_credentials: [corp]
default_profile: work
`, store), "", false)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if got, _ := envValue(env, "CORP_TOKEN"); got != values["anthropic_api_key"] {
		t.Error("binding for harness claude was not injected into the my-claude alias")
	}
}

func TestLauncher_ProviderSelectorInEnvLaunches(t *testing.T) {
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "shell")
	env, stderr, err := launchCredentials(t, `
profiles:
  work:
    agent: claude
    env:
      CLOUD_ML_REGION: us-east5
      ANTHROPIC_VERTEX_PROJECT_ID: proj
default_profile: work
`, "", false)
	if err != nil {
		t.Fatalf("Launch() error = %v", err)
	}
	if _, ok := envValue(env, "CLAUDE_CODE_USE_BEDROCK"); ok {
		t.Error("the shell's CLAUDE_CODE_USE_BEDROCK reached the agent")
	}
	if got, _ := envValue(env, "ANTHROPIC_VERTEX_PROJECT_ID"); got != "proj" {
		t.Errorf("ANTHROPIC_VERTEX_PROJECT_ID = %q, want proj", got)
	}
	for _, line := range strings.Split(stderr, "\n") {
		if (strings.Contains(line, "warning") || strings.Contains(line, "note")) &&
			(strings.Contains(line, "CLOUD_ML_REGION") || strings.Contains(line, "ANTHROPIC_VERTEX_PROJECT_ID")) {
			t.Errorf("selector in env: was warned about: %s", line)
		}
	}
}

func TestLauncher_DiagnoseListsBindingStores(t *testing.T) {
	cfg := &config.Config{}
	rc := &aidectx.ResolvedContext{Name: "work", Context: config.Context{Secret: "work"}}
	plan := CredentialPlan{Auth: AuthAPI, Bindings: []PlannedCredential{
		{Name: "anthropic", Store: "work"}, {Name: "openrouter", Store: "router"},
	}}
	dc := (&Launcher{ConfigDir: t.TempDir()}).buildDiagContext(cfg, rc, plan, diag.SandboxInfo{})
	want := []string{config.ResolveSecretPath("work"), config.ResolveSecretPath("router")}
	if !slices.Equal(dc.SecretSourcePaths, want) {
		t.Errorf("SecretSourcePaths = %v, want %v", dc.SecretSourcePaths, want)
	}
}

func routeProfile() config.Context {
	return config.Context{
		Agent: "claude",
		Env:   map[string]string{"AWS_REGION": "us-east-1"},
		Credentials: map[string]config.CredentialBinding{
			"anthropic": {Backend: "age", Store: "/stores/work", Key: "anthropic_api_key", For: map[string]config.CredentialRoute{"claude": {Env: []string{"ANTHROPIC_API_KEY"}}}},
			"openrouter": {Backend: "age", Store: "/stores/router", Key: "openrouter_api_key", For: map[string]config.CredentialRoute{
				"claude": {Env: []string{"ANTHROPIC_AUTH_TOKEN"}, Set: map[string]string{"ANTHROPIC_BASE_URL": "https://openrouter.ai/api", "ANTHROPIC_API_KEY": ""}},
				"pi":     {Env: []string{"OPENROUTER_API_KEY"}},
			}},
			"bedrock": {Capabilities: []string{"aws"}, For: map[string]config.CredentialRoute{
				"claude": {Set: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}},
			}},
		},
	}
}

func TestResolveCredentials_RoutePerHarness(t *testing.T) {
	for _, tt := range []struct {
		harness string
		want    map[string]string
	}{
		{"claude", map[string]string{"ANTHROPIC_AUTH_TOKEN": "sk-or-router", "ANTHROPIC_BASE_URL": "https://openrouter.ai/api", "ANTHROPIC_API_KEY": ""}},
		{"pi", map[string]string{"OPENROUTER_API_KEY": "sk-or-router"}},
	} {
		plan, err := PlanCredentials("work", routeProfile(), tt.harness, []string{"openrouter"}, AuthAPI)
		if err != nil {
			t.Fatalf("%s: PlanCredentials() error = %v", tt.harness, err)
		}
		env, _, err := resolveCredentialEnv(plan, newFakeStores().load)
		if err != nil || !maps.Equal(env, tt.want) {
			t.Errorf("%s: env = %v err = %v, want %v", tt.harness, env, err, tt.want)
		}
	}
}

func TestResolveCredentials_KeylessRouteOpensNoStore(t *testing.T) {
	plan, err := PlanCredentials("work", routeProfile(), "claude", []string{"bedrock"}, AuthAPI)
	if err != nil {
		t.Fatal(err)
	}
	stores := newFakeStores()
	env, _, err := resolveCredentialEnv(plan, stores.load)
	if err != nil || !maps.Equal(env, map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}) || len(stores.opened) != 0 {
		t.Errorf("env = %v opened = %v err = %v, want only the setting and no store", env, stores.opened, err)
	}
	if len(plan.storePaths()) != 0 {
		t.Errorf("storePaths = %v, want none for a keyless route", plan.storePaths())
	}
}

func TestPlanCredentials_RouteSettingCollidesWithOtherKey(t *testing.T) {
	_, err := PlanCredentials("work", routeProfile(), "claude", []string{"anthropic", "openrouter"}, AuthAPI)
	if err == nil || !strings.Contains(err.Error(), "ANTHROPIC_API_KEY") {
		t.Fatalf("error = %v, want a clash on ANTHROPIC_API_KEY", err)
	}
}

func planProfile(t *testing.T, ctx config.Context, agent string, in SelectionInputs) (config.Context, CredentialPlan, Selection, error) {
	t.Helper()
	ctx.Agent = agent
	cfg := &config.Config{Contexts: map[string]config.Context{"work": ctx}}
	var sel Selection
	out, plan, err := PlanProfileCredentials(cfg, &aidectx.ResolvedContext{Name: "work", Context: ctx}, in, &sel)
	return out, plan, sel, err
}

func TestPlanProfileCredentials_RouteCapabilitiesJoinTheLaunch(t *testing.T) {
	// a provider switch or endpoint is a gateway's and fails the launch
	routes := config.Context{Credentials: map[string]config.CredentialBinding{"cloud": {Capabilities: []string{"aws"},
		For: map[string]config.CredentialRoute{"claude": {Set: map[string]string{"AWS_PROFILE": "dev"}}}}}}
	ctx, _, _, err := planProfile(t, routes, "claude", SelectionInputs{Credentials: []string{"cloud"}, CredentialsSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ctx.Capabilities, "aws") {
		t.Errorf("capabilities = %v, want aws from the cloud route", ctx.Capabilities)
	}
}

func TestLauncher_HarnessWithoutRouteNotesOwnLogin(t *testing.T) {
	_, stderr, err := launchCredentialsAs(t, `
profiles:
  work:
    agent: claude
    credentials:
      corp: {backend: age, store: work, key: corp, for: {pi: {env: [CORP_LLM_TOKEN]}}}
    default_credentials: [corp]
default_profile: work
`, "claude", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "no credential for claude") || !strings.Contains(stderr, "own login") {
		t.Errorf("stderr should note claude uses its own login:\n%s", stderr)
	}
}

// A custom route that points Claude at another base URL without
// blanking ANTHROPIC_API_KEY, selected next to an ANTHROPIC_API_KEY binding.
func baseURLRouteProfile() config.Context {
	ctx := credentialProfile()
	ctx.Credentials["anthropic"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "anthropic_api_key", Env: []string{"ANTHROPIC_API_KEY"}, Harnesses: []string{"claude"}}
	ctx.Credentials["proxy"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "corp", For: map[string]config.CredentialRoute{
		"claude": {Env: []string{"ANTHROPIC_AUTH_TOKEN"}, Set: map[string]string{"ANTHROPIC_BASE_URL": "https://proxy.example.com"}},
	}}
	return ctx
}

func TestPlanCredentials_APIKeyToAnotherRouteBaseURLFails(t *testing.T) {
	_, err := PlanCredentials("work", baseURLRouteProfile(), "claude", []string{"anthropic", "proxy"}, AuthAPI)
	if err == nil {
		t.Fatal("anthropic's ANTHROPIC_API_KEY with proxy's ANTHROPIC_BASE_URL should fail")
	}
	for _, want := range []string{"anthropic", "proxy", "ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q should name %s", err, want)
		}
	}
}

func TestSelection_DefaultsSendingAPIKeyToAnotherBaseURLFail(t *testing.T) {
	ctx := baseURLRouteProfile()
	var s Selection
	s.SelectCredentials(SelectionInputs{}, []string{"anthropic", "proxy"})
	plan, err := s.PlanCredentials("work", ctx, "claude", AuthAPI)
	if err == nil {
		var names []string
		for _, b := range plan.Bindings {
			names = append(names, b.Name)
		}
		if slices.Contains(names, "anthropic") && slices.Contains(names, "proxy") {
			t.Fatalf("default selection planned both %v; want a refusal or one of them", names)
		}
	}
}

func TestPlanCredentials_OtherVendorEndpointAllowed(t *testing.T) {
	// OPENAI_BASE_URL governs OpenAI keys, not ANTHROPIC_API_KEY.
	ctx := credentialProfile()
	ctx.Credentials["anthropic"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "anthropic_api_key", Env: []string{"ANTHROPIC_API_KEY"}, Harnesses: []string{"claude"}}
	ctx.Credentials["oai"] = config.CredentialBinding{Backend: "age", Store: "/stores/work", Key: "corp", For: map[string]config.CredentialRoute{
		"claude": {Env: []string{"OPENAI_API_KEY"}, Set: map[string]string{"OPENAI_BASE_URL": "https://oai.example.com/v1"}},
	}}
	if _, err := PlanCredentials("work", ctx, "claude", []string{"anthropic", "oai"}, AuthAPI); err != nil {
		t.Fatalf("anthropic with another vendor's endpoint: %v", err)
	}
}

const keylessClaudeConfig = `
profiles:
  work:
    agent: claude
    gateways:
      local:
        url: %s
        agents: [claude]
    gateway_choice:
      claude: local
default_profile: work
%s`

func TestLauncher_KeylessGateway(t *testing.T) {
	t.Run("loopback sets placeholder and hides it from the banner", func(t *testing.T) {
		env, stderr, err := launchCredentialsIn(t, t.TempDir(),
			fmt.Sprintf(keylessClaudeConfig, "http://127.0.0.1:11434", "preferences:\n  show_info: true\n"), "", "", true)
		if err != nil {
			t.Fatalf("Launch() error = %v", err)
		}
		if v, _ := envValue(env, "ANTHROPIC_AUTH_TOKEN"); v != config.KeylessPlaceholder {
			t.Errorf("ANTHROPIC_AUTH_TOKEN = %q", v)
		}
		if strings.Contains(stderr, "ANTHROPIC_AUTH_TOKEN") {
			t.Errorf("banner shows the placeholder:\n%s", stderr)
		}
	})
	t.Run("remote is rejected", func(t *testing.T) {
		_, _, err := launchCredentialsIn(t, t.TempDir(), fmt.Sprintf(keylessClaudeConfig, "https://gw.example.com", ""), "", "", false)
		if err == nil || !strings.Contains(err.Error(), "keyless") {
			t.Fatalf("Launch() error = %v, want keyless rejection", err)
		}
	})
	t.Run("never_allow_env aborts", func(t *testing.T) {
		_, _, err := launchCredentialsIn(t, t.TempDir(),
			fmt.Sprintf(keylessClaudeConfig, "http://127.0.0.1:11434", "never_allow_env: [ANTHROPIC_AUTH_TOKEN]\n"), "", "", false)
		if err == nil || !strings.Contains(err.Error(), "never_allow_env") {
			t.Fatalf("Launch() error = %v, want never_allow_env abort", err)
		}
	})
}

func TestProfileCredentials_RejectsProjectEnvAllowPinnedAndPermittable(t *testing.T) {
	baseCfg := func(layerPath string, envAllow []string, poEnv map[string]string) *config.Config {
		po := &config.ProjectOverride{
			Env:     poEnv,
			Sandbox: &config.SandboxPolicy{EnvAllow: envAllow},
		}
		return &config.Config{
			Contexts: map[string]config.Context{
				"work": {Agent: "claude"},
			},
			ProjectConfigPath: layerPath,
			ProjectOverride:   po,
			ProjectLayers: []config.ProjectLayer{
				{Path: layerPath, Override: po},
			},
		}
	}

	for name, tc := range map[string]struct {
		envAllow []string
		poEnv    map[string]string
		wantSub  string
	}{
		"wildcard star":          {envAllow: []string{"*"}, wantSub: "invalid sandbox.env_allow"},
		"pinned SOPS_*":          {envAllow: []string{"SOPS_*"}, wantSub: "pinned"},
		"pinned ANTHROPIC_*":     {envAllow: []string{"ANTHROPIC_*"}, wantSub: "pinned"},
		"pinned config redirect": {envAllow: []string{"CLAUDE_CONFIG_DIR"}, wantSub: "pinned"},
		"cloud AWS_PROFILE":      {envAllow: []string{"AWS_PROFILE"}, wantSub: "cloud, multiplexer, or provider credential"},
		"mux HERDR_*":            {envAllow: []string{"HERDR_*"}, wantSub: "cloud, multiplexer, or provider credential"},
		"provider GEMINI_API_KEY": {envAllow: []string{"GEMINI_API_KEY"}, wantSub: "cloud, multiplexer, or provider credential"},
		"pinned po.Env SOPS":     {poEnv: map[string]string{"SOPS_AGE_KEY": "x"}, wantSub: "pinned"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := baseCfg("/repo/.aide.yaml", tc.envAllow, tc.poEnv)
			rc := &aidectx.ResolvedContext{Name: "work", Context: cfg.Contexts["work"]}
			_, err := profileCredentials(cfg, rc)
			if err == nil || !strings.Contains(err.Error(), tc.wantSub) || !strings.Contains(err.Error(), "/repo/.aide.yaml") {
				t.Fatalf("err = %v, want substring %q and file path", err, tc.wantSub)
			}
		})
	}
}
