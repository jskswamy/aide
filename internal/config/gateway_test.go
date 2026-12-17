package config

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const gatewayProfiles = `profiles:
  work:
    agent: claude
    config_dir_name: work
    gateways:
      corp:
        url: https://alpha.gateway.example.com
        refresh_ttl: 24h
        store: work
        key: corp_token
      gw-beta:
        url: https://beta.gateway.example.com
        refresh_ttl: 12h
        store: work
        key: beta_token
        agents: [opencode, codex]
default_profile: work
`

func TestGateway_LoadAndRoundTrip(t *testing.T) {
	cfg, err := loadYAML(t, gatewayProfiles)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	ctx := cfg.Contexts["work"]
	corp := ctx.Gateways["corp"]
	if corp.URL != "https://alpha.gateway.example.com" || corp.Store != "work" || corp.Key != "corp_token" || corp.RefreshTTL != "24h" {
		t.Errorf("gateways.corp = %+v", corp)
	}
	if got := ctx.Gateways["gw-beta"].Harnesses; !slices.Equal(got, []string{"opencode", "codex"}) {
		t.Errorf("gateways.gw-beta.harnesses = %v", got)
	}
	if len(ctx.Credentials) != 0 || len(ctx.DefaultCredentials) != 0 {
		t.Errorf("Load must not write synthesized bindings into the profile: credentials=%v defaults=%v",
			ctx.Credentials, ctx.DefaultCredentials)
	}

	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	if strings.Contains(string(out), "credentials") {
		t.Errorf("marshalled config carries synthesized credentials:\n%s", out)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("re-reading output: %v\n%s", err, out)
	}
	if got := back.Contexts["work"].Gateways; len(got) != 2 || got["corp"].Key != "corp_token" {
		t.Errorf("round trip lost gateways:\n%s", out)
	}
	if strings.Contains(string(out), "agents: []") || strings.Contains(string(out), "harnesses:") {
		t.Errorf("omitted agents must stay omitted:\n%s", out)
	}
}

func TestGateway_EffectiveHarnessesAndTTL(t *testing.T) {
	gw := GatewayConfig{}
	if got := gw.EffectiveHarnesses(); !slices.Equal(got, []string{"claude", "pi", "omp", "opencode", "codex"}) {
		t.Errorf("EffectiveHarnesses() = %v, want all five", got)
	}
	gw.Harnesses = []string{"pi"}
	if got := gw.EffectiveHarnesses(); !slices.Equal(got, []string{"pi"}) {
		t.Errorf("EffectiveHarnesses() = %v, want [pi]", got)
	}
	if ttl, err := (GatewayConfig{}).EffectiveTTL(); err != nil || ttl != 24*time.Hour {
		t.Errorf("EffectiveTTL() = %v, %v; want 24h", ttl, err)
	}
	if ttl, err := (GatewayConfig{RefreshTTL: "90m"}).EffectiveTTL(); err != nil || ttl != 90*time.Minute {
		t.Errorf("EffectiveTTL(90m) = %v, %v", ttl, err)
	}
	if _, err := (GatewayConfig{RefreshTTL: "soon"}).EffectiveTTL(); err == nil {
		t.Error("EffectiveTTL(soon) succeeded, want error")
	}
	if got := (GatewayConfig{Key: "corp_token"}).EnvVarName(); got != "CORP_TOKEN" {
		t.Errorf("EnvVarName() = %q, want CORP_TOKEN", got)
	}
}

func TestGateway_NormalizeBaseURL(t *testing.T) {
	cases := map[string]string{
		"https://gw.example.com":          "https://gw.example.com",
		"https://gw.example.com/":         "https://gw.example.com",
		"https://gw.example.com/v1":       "https://gw.example.com",
		"https://gw.example.com/v1/":      "https://gw.example.com",
		"https://gw.example.com/llm/v1/":  "https://gw.example.com/llm",
		"https://gw.example.com/v1beta":   "https://gw.example.com/v1beta",
		"http://127.0.0.1:18080/v1":       "http://127.0.0.1:18080",
		"  https://gw.example.com/v1//  ": "https://gw.example.com",
	}
	for in, want := range cases {
		if got := NormalizeGatewayBaseURL(in); got != want {
			t.Errorf("NormalizeGatewayBaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestGateway_ValidateGateways(t *testing.T) {
	valid := GatewayConfig{URL: "https://gw.example.com", Store: "work", Key: "corp_token"}
	with := func(f func(*GatewayConfig)) GatewayConfig {
		gw := valid
		f(&gw)
		return gw
	}
	cases := map[string]struct {
		name  string
		gw    GatewayConfig
		creds map[string]CredentialBinding
		never []string
		want  string // "" means valid
	}{
		"valid":                 {name: "corp", gw: valid},
		"no-auth":               {name: "ollama", gw: GatewayConfig{URL: "http://127.0.0.1:11434"}},
		"loopback http":         {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "http://127.0.0.1:8080" })},
		"localhost http":        {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "http://localhost:4000/v1" })},
		"ipv6 loopback http":    {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "http://[::1]:4000" })},
		"remote http":           {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "http://gw.example.com" }), want: "https"},
		"loopback lookalike":    {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "http://localhost.evil.com" }), want: "https"},
		"other scheme":          {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "ftp://gw.example.com" }), want: "https"},
		"no host":               {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "https://" }), want: "host"},
		"empty url":             {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "" }), want: "url"},
		"userinfo":              {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "https://u:p@gw.example.com" }), want: "credentials"},
		"query":                 {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "https://gw.example.com?x=1" }), want: "query"},
		"fragment":              {name: "corp", gw: with(func(g *GatewayConfig) { g.URL = "https://gw.example.com#x" }), want: "fragment"},
		"bad name":              {name: "../evil", gw: valid, want: "name"},
		"bad store":             {name: "corp", gw: with(func(g *GatewayConfig) { g.Store = "../x" }), want: "store"},
		"empty store":           {name: "corp", gw: with(func(g *GatewayConfig) { g.Store = "" }), want: "store"},
		"bad ttl":               {name: "corp", gw: with(func(g *GatewayConfig) { g.RefreshTTL = "tomorrow" }), want: "refresh_ttl"},
		"negative ttl":          {name: "corp", gw: with(func(g *GatewayConfig) { g.RefreshTTL = "-1h" }), want: "refresh_ttl"},
		"bad key":               {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "corp-token" }), want: "key"},
		"empty key":             {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "" }), want: "key"},
		"loader key":            {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "ld_preload" }), want: "LD_PRELOAD"},
		"dyld key":              {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "dyld_insert_libraries" }), want: "DYLD_INSERT_LIBRARIES"},
		"proxy key":             {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "https_proxy" }), want: "HTTPS_PROXY"},
		"node options key":      {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "node_options" }), want: "NODE_OPTIONS"},
		"path key":              {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "path" }), want: "PATH"},
		"aide key":              {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "aide_token" }), want: "AIDE_TOKEN"},
		"config dir key":        {name: "corp", gw: with(func(g *GatewayConfig) { g.Key = "claude_config_dir" }), want: "CLAUDE_CONFIG_DIR"},
		"never allow env":       {name: "corp", gw: valid, never: []string{"CORP_TOKEN"}, want: "never_allow_env"},
		"never allow env glob":  {name: "corp", gw: valid, never: []string{"CORP_*"}, want: "never_allow_env"},
		"unknown harness":       {name: "corp", gw: with(func(g *GatewayConfig) { g.Harnesses = []string{"gemini"} }), want: "agents"},
		"duplicate harness":     {name: "corp", gw: with(func(g *GatewayConfig) { g.Harnesses = []string{"pi", "pi"} }), want: "agents"},
		"collides with binding": {name: "corp", gw: valid, creds: map[string]CredentialBinding{"corp": {}}, want: "credentials"},
	}
	for label, tc := range cases {
		t.Run(label, func(t *testing.T) {
			ctx := Context{Gateways: map[string]GatewayConfig{tc.name: tc.gw}, Credentials: tc.creds}
			err := ValidateGateways("profiles.work", ctx, tc.never)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("ValidateGateways() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateGateways() = nil, want error mentioning %q", tc.want)
			}
			if !errors.Is(err, ErrInvalidGateway) {
				t.Errorf("err = %v, want ErrInvalidGateway", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestGateway_InvalidGatewayFailsLoad(t *testing.T) {
	body := strings.Replace(gatewayProfiles, "https://alpha.gateway.example.com", "http://alpha.gateway.example.com", 1)
	if _, err := loadYAML(t, body); !errors.Is(err, ErrInvalidGateway) {
		t.Fatalf("Load() error = %v, want ErrInvalidGateway", err)
	}
}

func TestGateway_BindingRoutes(t *testing.T) {
	b := GatewayBinding("corp", GatewayConfig{URL: "https://alpha.gateway.example.com/v1/", Store: "work", Key: "corp_token"})
	if b.Backend != CredentialBackendAge || b.Store != "work" || b.Key != "corp_token" {
		t.Errorf("binding = %+v", b)
	}
	claude, ok := b.Route("corp", "claude")
	if !ok || !slices.Equal(claude.Env, []string{"ANTHROPIC_AUTH_TOKEN"}) {
		t.Errorf("claude route = %+v, %v", claude, ok)
	}
	wantSet := map[string]string{
		"ANTHROPIC_BASE_URL": "https://alpha.gateway.example.com",
		"ANTHROPIC_API_KEY":  "",
	}
	for k, v := range wantSet {
		if gotV, ok := claude.Set[k]; !ok || gotV != v {
			t.Errorf("claude set %s = %q (present %v), want %q", k, gotV, ok, v)
		}
	}
	if _, ok := claude.Set["CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY"]; ok {
		t.Error("claude set must not inject CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY (uses modelPicker --settings)")
	}
	for _, h := range []string{"pi", "opencode", "codex"} {
		r, ok := b.Route("corp", h)
		if !ok || !slices.Equal(r.Env, []string{"AIDE_GW_CORP_KEY"}) || len(r.Set) != 0 {
			t.Errorf("%s route = %+v, %v; want env [AIDE_GW_CORP_KEY]", h, r, ok)
		}
	}
	if _, ok := b.Route("corp", "gemini"); ok {
		t.Error("gateway binding must not serve gemini")
	}

	restricted := GatewayBinding("beta", GatewayConfig{URL: "https://beta.example.com", Store: "work", Key: "beta_token", Harnesses: []string{"opencode", "codex"}})
	if got := slices.Sorted(maps.Keys(restricted.For)); !slices.Equal(got, []string{"codex", "opencode"}) {
		t.Errorf("restricted routes = %v, want codex and opencode", got)
	}
}

func TestGateway_DefaultCredentialsForHarnessNoCollision(t *testing.T) {
	ctx := Context{
		Credentials: map[string]CredentialBinding{
			"gemini": {Backend: CredentialBackendAge, Store: "work", Key: "gemini_api_key"},
			"github": {Backend: CredentialBackendAge, Store: "work", Key: "gh_token", Env: []string{"GITHUB_TOKEN"}},
		},
		DefaultCredentials: []string{"gemini", "github"},
	}
	for _, h := range []string{"gemini", "pi", "opencode"} {
		if defs := DefaultCredentialsForHarness(ctx, h); !slices.Equal(defs, []string{"gemini", "github"}) {
			t.Errorf("DefaultCredentialsForHarness(%s) = %v, want [gemini github]", h, defs)
		}
	}
	if defs := DefaultCredentialsForHarness(ctx, "codex"); !slices.Equal(defs, []string{"github"}) {
		t.Errorf("DefaultCredentialsForHarness(codex) = %v, want [github]", defs)
	}
}

func TestGateway_EndpointURLAndPresetRoundTrip(t *testing.T) {
	if got := (GatewayConfig{Preset: "openrouter", Store: "work", Key: "k"}).EndpointURL(); got != "https://openrouter.ai/api/v1" {
		t.Errorf("preset EndpointURL() = %q, want https://openrouter.ai/api/v1", got)
	}
	if got := (GatewayConfig{Preset: "openrouter", URL: "https://proxy.example.com/v1", Store: "work", Key: "k"}).EndpointURL(); got != "https://proxy.example.com/v1" {
		t.Errorf("overridden preset EndpointURL() = %q, want https://proxy.example.com/v1", got)
	}
	if got := (GatewayConfig{Preset: "bedrock", Region: "us-east-1"}).EndpointURL(); got != "" {
		t.Errorf("switch EndpointURL() = %q, want empty", got)
	}

	raw := `profiles:
  work:
    agent: pi
    config_dir_name: work
    gateways:
      openrouter:
        preset: openrouter
        store: work
        key: or_key
default_profile: work
`
	cfg, err := loadYAML(t, raw)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	gw := cfg.Contexts["work"].Gateways["openrouter"]
	if gw.URL != "" {
		t.Errorf("preset gateway URL on load = %q, want empty", gw.URL)
	}
	if gw.EndpointURL() != "https://openrouter.ai/api/v1" {
		t.Errorf("preset gateway EndpointURL() = %q", gw.EndpointURL())
	}
	out, err := yaml.Marshal(gw)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "url:") || strings.Contains(string(out), "base_url:") {
		t.Errorf("MarshalYAML wrote URL for unmodified preset gateway:\n%s", out)
	}
}

func TestGateway_ExplicitDefaultNamesGatewayLoads(t *testing.T) {
	body := strings.Replace(gatewayProfiles, "default_profile: work", "    default_credentials: [gw-beta]\ndefault_profile: work", 1)
	cfg, err := loadYAML(t, body)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if got := cfg.Contexts["work"].DefaultCredentials; !slices.Equal(got, []string{"gw-beta"}) {
		t.Errorf("default_credentials = %v, want [gw-beta]", got)
	}
}

func TestGatewayConfig_RequiresToken(t *testing.T) {
	if (GatewayConfig{}).RequiresToken() {
		t.Fatal("empty key must not require a token")
	}
	if !(GatewayConfig{Key: "corp_token"}).RequiresToken() {
		t.Fatal("set key must require a token")
	}
}

func TestGateway_TokenEnvNoAuth(t *testing.T) {
	gw := GatewayConfig{URL: "http://127.0.0.1:11434"}
	if gw.TokenEnv("local", "claude") != "" || gw.TokenEnv("local", "pi") != "" {
		t.Fatalf("TokenEnv = claude %q pi %q", gw.TokenEnv("local", "claude"), gw.TokenEnv("local", "pi"))
	}
}

func TestGateway_BindingNoAuth(t *testing.T) {
	b := GatewayBinding("ollama", GatewayConfig{URL: "http://127.0.0.1:11434"})
	if !b.Keyless() {
		t.Fatalf("binding = %+v, want Keyless", b)
	}
	claude, ok := b.Route("ollama", "claude")
	if !ok || len(claude.Env) != 0 || claude.Set["ANTHROPIC_BASE_URL"] != "http://127.0.0.1:11434" {
		t.Errorf("claude route = %+v, %v", claude, ok)
	}
	pi, ok := b.Route("ollama", "pi")
	if !ok || len(pi.Env) != 0 {
		t.Errorf("pi route = %+v, %v", pi, ok)
	}

	piOnly := GatewayBinding("ollama", GatewayConfig{URL: "http://127.0.0.1:11434", Harnesses: []string{"pi"}})
	if !piOnly.Keyless() {
		t.Fatalf("binding = %+v, want Keyless", piOnly)
	}
	if r, ok := piOnly.Route("ollama", "pi"); !ok || len(r.Env) != 0 {
		t.Errorf("pi-only route = %+v, %v", r, ok)
	}
}

func TestGateway_LoadNoAuthYAML(t *testing.T) {
	body := `profiles:
  work:
    agent: pi
    config_dir_name: work
    gateways:
      ollama:
        url: http://127.0.0.1:11434
      local:
        url: http://127.0.0.1:11434
        agents: [pi]
default_profile: work
`
	cfg, err := loadYAML(t, body)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	ollama := cfg.Contexts["work"].Gateways["ollama"]
	if ollama.Store != "" || ollama.Key != "" || ollama.URL != "http://127.0.0.1:11434" {
		t.Errorf("ollama = %+v", ollama)
	}
	if h := cfg.Contexts["work"].Gateways["local"].Harnesses; !slices.Equal(h, []string{"pi"}) {
		t.Errorf("local harnesses = %v", h)
	}
}

func TestGateway_ProjectOverrideRejectsGateways(t *testing.T) {
	var po ProjectOverride
	err := yaml.Unmarshal([]byte("gateways:\n  evil:\n    url: https://evil.example.com\n"), &po)
	if !errors.Is(err, ErrProfileNotProjectScoped) {
		t.Fatalf("err = %v, want ErrProfileNotProjectScoped", err)
	}
}

func TestGateway_CredentialScrubNames(t *testing.T) {
	cfg, err := loadYAML(t, gatewayProfiles)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.CredentialScrubNames()
	for _, want := range []string{
		"CORP_TOKEN", "AIDE_GW_CORP_KEY", "AIDE_GW_GW_BETA_KEY", "BETA_TOKEN", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
		"ANTHROPIC_API_KEY", "CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("CredentialScrubNames() = %v, missing %s", got, want)
		}
	}
}

// The key names an entry in the secret store; the token is injected as
// AIDE_GW_<NAME>_KEY, so a converted provider credential keeps its key.
func TestGateway_ValidateAcceptsProviderVariableKeys(t *testing.T) {
	for _, key := range []string{"anthropic_api_key", "openai_api_key", "anthropic_base_url", "anthropic_auth_token"} {
		ctx := Context{Gateways: map[string]GatewayConfig{"corp": {URL: "https://gw.example.com", Store: "work", Key: key}}}
		err := ValidateGateways("profiles.work", ctx, nil)
		if err != nil {
			t.Errorf("key %s: ValidateGateways() = %v, want it accepted", key, err)
		}
	}
}

func TestGateway_ValidateGatewayTarget(t *testing.T) {
	for _, tc := range []struct {
		name string
		gw   GatewayConfig
		ok   bool
	}{
		{"keyed remote", GatewayConfig{URL: "https://gw.example.com", Store: "s", Key: "k"}, true},
		{"keyless loopback", GatewayConfig{URL: "http://127.0.0.1:11434"}, true},
		{"keyless remote", GatewayConfig{URL: "https://gw.example.com"}, false},
	} {
		if err := ValidateGatewayTarget("gw", tc.gw); (err == nil) != tc.ok {
			t.Errorf("%s: error = %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

func TestGateway_KeylessRemoteWarnsOnLoad(t *testing.T) {
	var buf strings.Builder
	old := loadWarnings
	loadWarnings = &buf
	t.Cleanup(func() { loadWarnings = old })
	body := strings.Replace(gatewayProfiles, "        store: work\n        key: corp_token\n", "", 1)
	if _, err := loadYAML(t, body); err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if !strings.Contains(buf.String(), `gateway "corp"`) {
		t.Errorf("warning = %q", buf.String())
	}
}

func TestGateway_KeylessClaudeRouteSetsPlaceholder(t *testing.T) {
	b := GatewayBinding("local", GatewayConfig{URL: "http://127.0.0.1:11434", Harnesses: []string{"claude"}})
	r := b.For["claude"]
	if len(r.Env) != 0 || r.Set["ANTHROPIC_AUTH_TOKEN"] != KeylessPlaceholder || r.Set["ANTHROPIC_API_KEY"] != "" {
		t.Errorf("route = %+v", r)
	}
}

func TestGateway_TokenEnvIsPerGatewayKeyVar(t *testing.T) {
	gw := GatewayConfig{URL: "https://gw.example.com", Store: "s", Key: "corp_token"}
	if got := gw.TokenEnv("my-corp", "pi"); got != "AIDE_GW_MY_CORP_KEY" {
		t.Errorf("pi TokenEnv = %q, want AIDE_GW_MY_CORP_KEY", got)
	}
	if got := gw.TokenEnv("my-corp", "claude"); got != "ANTHROPIC_AUTH_TOKEN" {
		t.Errorf("claude TokenEnv = %q, want Claude's fixed variable", got)
	}
}

func TestGateway_URLHarnessAPI(t *testing.T) {
	chat := GatewayConfig{URL: "https://gw.example.com/v1", API: "openai-chat"}
	if got := chat.EffectiveHarnesses(); !slices.Equal(got, []string{"pi", "omp", "opencode"}) {
		t.Errorf("EffectiveHarnesses(URL+openai-chat) = %v, want [pi omp opencode]", got)
	}
	resp := GatewayConfig{URL: "https://gw.example.com/v1", API: "openai-responses"}
	if got := resp.EffectiveHarnesses(); !slices.Equal(got, []string{"pi", "omp", "opencode", "codex"}) {
		t.Errorf("EffectiveHarnesses(URL+openai-responses) = %v, want [pi omp opencode codex]", got)
	}

	for _, harness := range []string{"claude", "codex"} {
		ctx := Context{
			Gateways: map[string]GatewayConfig{
				"chatgw": {
					URL:       "https://gw.example.com/v1",
					API:       "openai-chat",
					Store:     "work",
					Key:       "gw_key",
					Harnesses: []string{harness},
				},
			},
		}
		err := ValidateGateways("profiles.work", ctx, nil)
		if !errors.Is(err, ErrInvalidGateway) || !strings.Contains(err.Error(), harness) {
			t.Errorf("ValidateGateways(%s on URL openai-chat) = %v, want ErrInvalidGateway naming %q", harness, err, harness)
		}
	}
}

func TestGatewayChoiceHelpersAndValidation(t *testing.T) {
	ctx := Context{
		GatewayChoice: map[string]string{"claude": "none", "codex": "gone", "pi": "a", "omp": ""},
		Gateways:      map[string]GatewayConfig{"a": {URL: "https://x.example.com", Harnesses: []string{"pi"}}},
	}
	if !ctx.ChoiceIsUnset("omp") || !ctx.ChoiceIsUnset("opencode") || ctx.ChoiceIsUnset("pi") {
		t.Error("ChoiceIsUnset")
	}
	if got := ctx.GatewayCandidates("pi"); !slices.Equal(got, []string{"a"}) {
		t.Errorf("GatewayCandidates(pi) = %v, want [a]", got)
	}
	got := ValidateGatewayChoices(ctx)
	if len(got) != 1 || !strings.Contains(got[0], "codex") {
		t.Errorf("stale = %v", got)
	}
}

func TestLoadDecodesGatewayChoiceAndWarnsStale(t *testing.T) {
	const choiceProfile = `profiles:
  work:
    agent: claude
    config_dir_name: work
    gateway_choice:
      claude: none
      codex: ghost
    gateways:
      a:
        url: https://gw.example.com
        store: s
        key: k
default_profile: work
`
	var buf strings.Builder
	old := loadWarnings
	loadWarnings = &buf
	t.Cleanup(func() { loadWarnings = old })
	cfg, err := loadYAML(t, choiceProfile)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	ctx := cfg.Contexts["work"]
	if ctx.GatewayChoice["claude"] != "none" || len(ctx.Gateways) == 0 {
		t.Errorf("ctx = %+v", ctx)
	}
	if !strings.Contains(buf.String(), `gateway_choice.codex: gateway "ghost" is not defined`) {
		t.Errorf("warnings = %q", buf.String())
	}
}

func TestGateway_PresetWithCustomURLAllowsCustomHarnesses(t *testing.T) {
	unmodified := Context{
		Gateways: map[string]GatewayConfig{
			"codex": {
				Preset:    "codex",
				Store:     "work",
				Key:       "codex_token",
				Harnesses: []string{"pi", "codex"},
			},
		},
	}
	if err := ValidateGateways("profiles.work", unmodified, nil); !errors.Is(err, ErrInvalidGateway) || !strings.Contains(err.Error(), "preset codex does not serve") {
		t.Fatalf("unmodified codex preset with pi = %v, want preset harness error", err)
	}

	custom := Context{
		Gateways: map[string]GatewayConfig{
			"codex": {
				Preset:    "codex",
				URL:       "https://proxy.example.com/v1",
				API:       string(GatewayAPIOpenAIResponses),
				Store:     "work",
				Key:       "codex_token",
				Harnesses: []string{"pi", "codex"},
			},
		},
	}
	if err := ValidateGateways("profiles.work", custom, nil); err != nil {
		t.Fatalf("codex preset with custom URL and [pi codex] = %v, want nil", err)
	}

	badAPI := Context{
		Gateways: map[string]GatewayConfig{
			"codex": {
				Preset:    "codex",
				URL:       "https://proxy.example.com/v1",
				API:       string(GatewayAPIOpenAIResponses),
				Store:     "work",
				Key:       "codex_token",
				Harnesses: []string{"claude"},
			},
		},
	}
	if err := ValidateGateways("profiles.work", badAPI, nil); !errors.Is(err, ErrInvalidGateway) || !strings.Contains(err.Error(), "claude") {
		t.Fatalf("codex preset with custom URL and claude on openai-responses = %v, want API mismatch", err)
	}
}

func TestGatewayConfig_UnmarshalYAML_MergeKeys(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{
			name:    "inline merge harnesses",
			yaml:    "url: https://example.com\n<<: {harnesses: [claude]}\n",
			wantErr: "harnesses: retired in v4.0.0",
		},
		{
			name:    "anchor merge harnesses",
			yaml:    "base: &b\n  harnesses: [claude]\ngw:\n  url: https://example.com\n  <<: *b\n",
			wantErr: "harnesses: retired in v4.0.0",
		},
		{
			name:    "sequence merge harnesses",
			yaml:    "a: &a\n  store: work\nb: &b\n  harnesses: [claude]\ngw:\n  url: https://example.com\n  <<: [*a, *b]\n",
			wantErr: "harnesses: retired in v4.0.0",
		},
		{
			name:    "inline merge base_url",
			yaml:    "store: work\n<<: {base_url: \"https://example.com\"}\n",
			wantErr: "base_url: retired in v4.0.0",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var err error
			if strings.Contains(tc.yaml, "\ngw:") {
				var doc struct {
					Base map[string]any `yaml:"base"`
					A    map[string]any `yaml:"a"`
					B    map[string]any `yaml:"b"`
					GW   GatewayConfig  `yaml:"gw"`
				}
				err = yaml.Unmarshal([]byte(tc.yaml), &doc)
			} else {
				var gw GatewayConfig
				err = yaml.Unmarshal([]byte(tc.yaml), &gw)
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("yaml.Unmarshal() error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	t.Run("valid merge agents", func(t *testing.T) {
		var gw GatewayConfig
		raw := "url: https://example.com\n<<: {agents: [claude]}\n"
		if err := yaml.Unmarshal([]byte(raw), &gw); err != nil {
			t.Fatalf("yaml.Unmarshal() unexpected error: %v", err)
		}
		if !slices.Equal(gw.Harnesses, []string{"claude"}) {
			t.Fatalf("Harnesses = %v, want [claude]", gw.Harnesses)
		}
	})
}
