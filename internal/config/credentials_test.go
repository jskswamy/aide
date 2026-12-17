package config

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const credentialProfiles = `profiles:
  work:
    agent: claude
    secret: work
    credentials:
      gemini:
        backend: age
        store: work
        key: gemini_api_key
      corp:
        backend: age
        store: corp
        key: corp_token
        env: [CORP_LLM_TOKEN]
        agents: [pi]
    default_credentials: [gemini]
default_profile: work
`

func TestLoad_CredentialBindings(t *testing.T) {
	cfg, err := loadYAML(t, credentialProfiles)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	ctx := cfg.Contexts["work"]
	want := CredentialBinding{Backend: "age", Store: "work", Key: "gemini_api_key"}
	if got := ctx.Credentials["gemini"]; !equalBinding(got, want) {
		t.Errorf("credentials.gemini = %+v, want %+v", got, want)
	}
	corp := ctx.Credentials["corp"]
	if !slices.Equal(corp.Env, []string{"CORP_LLM_TOKEN"}) || !slices.Equal(corp.Harnesses, []string{"pi"}) {
		t.Errorf("credentials.corp = %+v", corp)
	}
	if !slices.Equal(ctx.DefaultCredentials, []string{"gemini"}) {
		t.Errorf("default_credentials = %v, want [gemini]", ctx.DefaultCredentials)
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("re-reading output: %v\n%s", err, out)
	}
	if got := back.Contexts["work"]; len(got.Credentials) != 2 || len(got.DefaultCredentials) != 1 {
		t.Errorf("round trip lost credentials or default_credentials:\n%s", out)
	}
}

func equalBinding(a, b CredentialBinding) bool {
	return a.Backend == b.Backend && a.Store == b.Store && a.Key == b.Key &&
		slices.Equal(a.Env, b.Env) && slices.Equal(a.Harnesses, b.Harnesses)
}

func TestLoad_InvalidCredentialsFail(t *testing.T) {
	cases := map[string]struct{ entry, want string }{
		"other backend":   {"credentials: {gemini: {backend: vault, store: w, key: k}}", "backend"},
		"missing backend": {"credentials: {gemini: {store: w, key: k}}", "backend"},
		"missing store":   {"credentials: {gemini: {backend: age, key: k}}", "store"},
		"missing key":     {"credentials: {gemini: {backend: age, store: w}}", "key"},
		"custom no env":   {"credentials: {corp: {backend: age, store: w, key: k, agents: [pi]}}", "env"},
		"custom no agent": {"credentials: {corp: {backend: age, store: w, key: k, env: [CORP_KEY]}}", "agents"},
		"unknown agent":   {"credentials: {gemini: {backend: age, store: w, key: k, agents: [nosuch]}}", "nosuch"},
		"bad env name":    {"credentials: {gemini: {backend: age, store: w, key: k, env: [\"BAD-NAME\"]}}", "BAD-NAME"},
		"secret material": {"credentials: {gemini: {backend: age, store: w, key: k, env: [SOPS_AGE_KEY]}}", "SOPS_AGE_KEY"},
		"sops family":     {"credentials: {gemini: {backend: age, store: w, key: k, env: [SOPS_AGE_KEY_CMD]}}", "SOPS_AGE_KEY_CMD"},
		"reserved PATH":   {"credentials: {gemini: {backend: age, store: w, key: k, env: [PATH]}}", "PATH"},
		"harness dir key": {"credentials: {gemini: {backend: age, store: w, key: k, env: [CLAUDE_CONFIG_DIR]}}", "CLAUDE_CONFIG_DIR"},
		"aide variable":   {"credentials: {gemini: {backend: age, store: w, key: k, env: [AIDE_PROFILE]}}", "AIDE_PROFILE"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    "+tc.entry+"\n")
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("Load() error = %v, want ErrInvalidCredentials", err)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "work") {
				t.Errorf("error %q should name profile work and %s", err, tc.want)
			}
		})
	}
}

func TestCredentialBinding_EnvNamesAndHarnesses(t *testing.T) {
	builtin := CredentialBinding{Backend: "age", Store: "w", Key: "k"}
	if got := builtin.EnvNames("gemini"); !slices.Equal(got, []string{"GEMINI_API_KEY"}) {
		t.Errorf("gemini env = %v", got)
	}
	if IsBuiltinCredential("anthropic") || IsBuiltinCredential("openai") || IsBuiltinCredential("openrouter") || IsBuiltinCredential("codex") {
		t.Error("retired LLM names must not be built-in credentials")
	}
	override := CredentialBinding{Env: []string{"MY_KEY"}}
	if got := override.EnvNames("gemini"); !slices.Equal(got, []string{"MY_KEY"}) {
		t.Errorf("override env = %v, want [MY_KEY]", got)
	}
	if !builtin.AllowsHarness("codex") {
		t.Error("a built-in without agents: should allow every harness")
	}
	restricted := CredentialBinding{Harnesses: []string{"pi"}}
	if !restricted.AllowsHarness("pi") || restricted.AllowsHarness("claude") {
		t.Error("agents: [pi] should allow only pi")
	}
	if !restricted.AllowsHarness("/opt/bin/pi") {
		t.Error("an agent path should match by its harness name")
	}
}

func TestConfig_HarnessOfResolvesAgentAliases(t *testing.T) {
	cfg := &Config{Agents: map[string]AgentDef{
		"my-claude": {Binary: "/opt/bin/claude"},
		"claude":    {Binary: "pi"},
		"wrapper":   {Binary: "/usr/bin/some-wrapper"},
	}}
	for agent, want := range map[string]string{
		"my-claude":    "claude",
		"claude":       "pi",
		"wrapper":      "wrapper",
		"codex":        "codex",
		"/usr/bin/pi":  "pi",
		"unknown-tool": "unknown-tool",
	} {
		if got := cfg.HarnessOf(agent); got != want {
			t.Errorf("HarnessOf(%q) = %q, want %q", agent, got, want)
		}
	}
}

func TestConfig_CredentialScrubNames(t *testing.T) {
	cfg, err := loadYAML(t, credentialProfiles+"scrub_env: [EXTRA_*]\n")
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.CredentialScrubNames()
	for _, w := range []string{"EXTRA_*", "CORP_LLM_TOKEN", "GEMINI_API_KEY"} {
		if !slices.Contains(got, w) {
			t.Errorf("CredentialScrubNames() = %v, missing %s", got, w)
		}
	}
}

func TestLoad_RejectsProviderSettingsAndRetiredBuiltinCredentials(t *testing.T) {
	cases := map[string]struct{ entry, want string }{
		"env endpoint without a key": {"env: {ANTHROPIC_BASE_URL: \"https://proxy.example.com\"}", "ANTHROPIC_BASE_URL"},
		"env switch alone":           {"env: {CLAUDE_CODE_USE_FOUNDRY: \"1\"}", "CLAUDE_CODE_USE_FOUNDRY"},
		"env literal key":            {"env: {OPENAI_API_KEY: sk-literal}", "OPENAI_API_KEY"},
		"env secret template":        {"env: {ANTHROPIC_API_KEY: \"{{ .secrets.k }}\"}", "ANTHROPIC_API_KEY"},
		"credential endpoint": {"credentials: {corp: {backend: age, store: w, key: k, for: {claude: {env: [GITHUB_TOKEN], " +
			"set: {ANTHROPIC_BASE_URL: \"https://gw.example.com\", CORP_TEAM: a}}}}}", "ANTHROPIC_BASE_URL"},
		"credential switch": {"credentials: {corp: {capabilities: [aws], for: {claude: {set: {CLAUDE_CODE_USE_BEDROCK: \"1\", AWS_PROFILE: dev}}}}}", "CLAUDE_CODE_USE_BEDROCK"},
		"retired builtin anthropic":  {"credentials: {anthropic: {backend: age, store: w, key: k}}", "v4.0.0"},
		"retired builtin openai":     {"credentials: {openai: {backend: age, store: w, key: k}}", "v4.0.0"},
		"retired builtin openrouter": {"credentials: {openrouter: {backend: age, store: w, key: k}}", "v4.0.0"},
		"retired builtin codex":      {"credentials: {codex: {backend: age, store: w, key: k}}", "v4.0.0"},
		"preset key via agents":      {"credentials: {custom_oa: {backend: age, store: w, key: k, env: [OPENAI_API_KEY], agents: [pi]}}", "OPENAI_API_KEY"},
		"preset key via for":         {"credentials: {custom_ant: {backend: age, store: w, key: k, for: {claude: {env: [ANTHROPIC_API_KEY]}}}}", "ANTHROPIC_API_KEY"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    secret: work\n    "+tc.entry+"\n")
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("Load() error = %v, want ErrInvalidCredentials", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Load() error = %q, want one naming %s", err, tc.want)
			}
			if strings.Contains(err.Error(), "sk-literal") {
				t.Errorf("error printed the key: %s", err)
			}
		})
	}
}

func TestLoad_AcceptsGeminiPlainAndEnvOnlyCredentials(t *testing.T) {
	cfg, err := loadYAML(t, `profiles:
  work:
    agent: gemini
    credentials:
      gemini:
        backend: age
        store: work
        key: gemini_key
      github:
        backend: age
        store: work
        key: gh_token
        env: [GITHUB_TOKEN]
        agents: [claude, pi]
      aider_openai:
        backend: age
        store: work
        key: oa_key
        env: [OPENAI_API_KEY]
        agents: [aider, goose]
      amp_route:
        backend: age
        store: work
        key: or_key
        for:
          amp:
            env: [OPENROUTER_API_KEY]
    default_credentials: [gemini, github]
default_profile: work
`)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.Contexts["work"].Credentials) != 4 {
		t.Errorf("expected 4 credentials loaded, got %d", len(cfg.Contexts["work"].Credentials))
	}
}

const routeProfiles = `profiles:
  work:
    agent: claude
    credentials:
      gemini:
        backend: age
        store: work
        key: gemini_api_key
        for:
          gemini: {}
      corp_api:
        backend: age
        store: work
        key: corp_token
        for:
          claude:
            env: [CORP_AUTH_TOKEN]
            set: {CORP_REGION: us, ANTHROPIC_API_KEY: ""}
          pi:
            env: [CORP_PI_KEY]
      cloud:
        capabilities: [aws]
        for:
          claude: {set: {AWS_PROFILE: dev}}
          pi: {set: {AWS_REGION: us-east-1}}
default_profile: work
`

func TestLoad_CredentialRoutes(t *testing.T) {
	cfg, err := loadYAML(t, routeProfiles)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	creds := cfg.Contexts["work"].Credentials
	corp := creds["corp_api"]
	if r, ok := corp.Route("corp_api", "claude"); !ok || !slices.Equal(r.Env, []string{"CORP_AUTH_TOKEN"}) ||
		r.Set["CORP_REGION"] != "us" {
		t.Errorf("corp_api claude route = %+v, %v", r, ok)
	}
	if r, ok := corp.Route("corp_api", "/usr/bin/pi"); !ok || !slices.Equal(r.Env, []string{"CORP_PI_KEY"}) || len(r.Set) != 0 {
		t.Errorf("corp_api pi route = %+v, %v", r, ok)
	}
	if corp.AllowsHarness("codex") {
		t.Error("a binding with for: should serve only its for: harnesses")
	}
	if got := corp.EnvNames("corp_api"); !slices.Equal(got, []string{"CORP_AUTH_TOKEN", "CORP_PI_KEY"}) {
		t.Errorf("EnvNames = %v, want every route's key variables", got)
	}
	if r, ok := creds["gemini"].Route("gemini", "gemini"); !ok || !slices.Equal(r.Env, []string{"GEMINI_API_KEY"}) {
		t.Errorf("a built-in route without env: should use the built-in variable, got %+v", r)
	}
	cloud := creds["cloud"]
	if !cloud.Keyless() || !slices.Equal(cloud.Capabilities, []string{"aws"}) {
		t.Errorf("cloud = %+v, want keyless with capabilities [aws]", cloud)
	}
	if r, _ := cloud.Route("cloud", "pi"); len(r.Env) != 0 || r.Set["AWS_REGION"] != "us-east-1" {
		t.Errorf("cloud pi route = %+v", r)
	}
	old := CredentialBinding{Backend: "age", Store: "w", Key: "k", Env: []string{"CORP"}, Harnesses: []string{"pi"}}
	if r, ok := old.Route("corp", "pi"); !ok || !slices.Equal(r.Env, []string{"CORP"}) {
		t.Errorf("env:/agents: shorthand route = %+v, %v", r, ok)
	}
	if _, ok := old.Route("corp", "claude"); ok {
		t.Error("shorthand route should not serve a harness outside agents:")
	}
}

func TestLoad_InvalidCredentialRoutesFail(t *testing.T) {
	cases := map[string]struct{ entry, want string }{
		"for with agents":   {"credentials: {gemini: {backend: age, store: w, key: k, agents: [pi], for: {pi: {}}}}", "for:"},
		"for with env":      {"credentials: {gemini: {backend: age, store: w, key: k, env: [X_KEY], for: {pi: {}}}}", "for:"},
		"for unknown":       {"credentials: {gemini: {backend: age, store: w, key: k, for: {nosuch: {}}}}", "nosuch"},
		"custom route env":  {"credentials: {corp: {backend: age, store: w, key: k, for: {pi: {}}}}", "env"},
		"keyless no effect": {"credentials: {bedrock: {for: {claude: {}}}}", "capabilities"},
		"keyless env":       {"credentials: {bedrock: {for: {claude: {env: [X_KEY], set: {A: b}}}}}", "store"},
		"set reserved":      {"credentials: {gemini: {backend: age, store: w, key: k, for: {claude: {set: {PATH: /x}}}}}", "PATH"},
		"set bad name":      {"credentials: {gemini: {backend: age, store: w, key: k, for: {claude: {set: {\"BAD-N\": x}}}}}", "BAD-N"},
		"set secret value":  {"credentials: {bedrock: {capabilities: [aws], for: {claude: {set: {ANTHROPIC_API_KEY: sk}}}}}", "ANTHROPIC_API_KEY"},
		"routes collide": {"credentials: {a: {backend: age, store: w, key: k, env: [TEAM_TOKEN], agents: [pi]}, " +
			"b: {backend: age, store: w, key: k2, env: [TEAM_TOKEN], agents: [pi]}}\n    default_credentials: [a, b]", "TEAM_TOKEN"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := loadYAML(t, "profiles:\n  work:\n    agent: claude\n    "+tc.entry+"\n")
			if !errors.Is(err, ErrInvalidCredentials) {
				t.Fatalf("Load() error = %v, want ErrInvalidCredentials", err)
			}
			if !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "work") {
				t.Errorf("error %q should name profile work and %s", err, tc.want)
			}
		})
	}
	// Blanking a key variable is allowed.
	if _, err := loadYAML(t, routeProfiles); err != nil {
		t.Errorf("set: ANTHROPIC_API_KEY: \"\" should load: %v", err)
	}
}

func TestLegacyBindingName(t *testing.T) {
	cases := map[string]string{
		"GEMINI_API_KEY": "gemini",
		"CORP_LLM_TOKEN": "corp_llm_token",
		"GROQ_API_KEY":   "groq_api_key",
	}
	for envVar, want := range cases {
		if got := LegacyBindingName(envVar); got != want {
			t.Errorf("LegacyBindingName(%q) = %q, want %q", envVar, got, want)
		}
	}
}

func TestCredentialBinding_UnmarshalYAML_MergeKeys(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		wrap bool
	}{
		{
			name: "inline merge harnesses",
			raw:  "store: work\nkey: tok\n<<: {harnesses: [claude]}\n",
		},
		{
			name: "sequence merge harnesses",
			raw:  "a: &a\n  store: work\nb: &b\n  harnesses: [claude]\nbind:\n  key: tok\n  <<: [*a, *b]\n",
			wrap: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if tc.wrap {
				var doc struct {
					A    map[string]any    `yaml:"a"`
					B    map[string]any    `yaml:"b"`
					Bind CredentialBinding `yaml:"bind"`
				}
				err = yaml.Unmarshal([]byte(tc.raw), &doc)
			} else {
				var b CredentialBinding
				err = yaml.Unmarshal([]byte(tc.raw), &b)
			}
			if err == nil || !strings.Contains(err.Error(), "harnesses: retired in v4.0.0") {
				t.Fatalf("yaml.Unmarshal() error = %v, want harnesses: retired in v4.0.0", err)
			}
		})
	}
}
