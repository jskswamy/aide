package launcher

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/mock/gomock"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/gateway"
	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/ui"
)

const gatewayTestToken = "gw-token-value"

// gatewayServer serves a /v1/models list, counting requests; failing
// makes every request a 502.
type gatewayServer struct {
	*httptest.Server
	hits    atomic.Int32
	failing atomic.Bool
}

func newGatewayServer(t *testing.T, body string) *gatewayServer {
	t.Helper()
	gs := &gatewayServer{}
	gs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gs.hits.Add(1)
		if gs.failing.Load() || r.Header.Get("Authorization") != "Bearer "+gatewayTestToken {
			http.Error(w, "unavailable", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(gs.Close)
	return gs
}

// fakeGatewayStore makes every secret store hold the gateway token.
func fakeGatewayStore(t *testing.T) {
	t.Helper()
	prev := loadSecretStore
	loadSecretStore = func(string) (map[string]string, error) {
		return map[string]string{"corp_token": gatewayTestToken, "beta_token": gatewayTestToken}, nil
	}
	t.Cleanup(func() { loadSecretStore = prev })
}

func gatewayConfig(url string) string {
	return fmt.Sprintf(`
profiles:
  work:
    agent: pi
    config_dir_name: work
    gateway_choice:
      claude: corp
      codex: corp
    gateways:
      corp:
        url: %s
        store: work
        key: corp_token
default_profile: work
`, url)
}

// launchGateway launches cfg as agent with HOME=home and returns the
// agent env and stderr.
func launchGateway(t *testing.T, home, cfg, agent string, auth AuthMode, creds ...string) ([]string, string) {
	t.Helper()
	env, _, stderr := launchGatewayArgs(t, home, cfg, agent, auth, creds...)
	return env, stderr
}

// launchGatewayArgs is launchGateway that also returns the agent's args.
func launchGatewayArgs(t *testing.T, home, cfg, agent string, auth AuthMode, creds ...string) ([]string, []string, string) {
	t.Helper()
	t.Setenv("HOME", home)
	configDir := t.TempDir()
	writeMinimalConfig(t, configDir, cfg)
	ctrl := gomock.NewController(t)
	var env, args []string
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).
		DoAndReturn(func(_ string, a []string, e []string) error { args, env = a, e; return nil }).MaxTimes(1)
	var stderr bytes.Buffer
	l := &Launcher{
		Execer:    mockExec,
		ConfigDir: configDir,
		Stderr:    &stderr,
		Auth:      auth,
		LookPath:  func(file string) (string, error) { return "/usr/local/bin/" + file, nil },
	}
	if len(creds) > 0 {
		l.Credentials, l.CredentialsSet = creds, true
	}
	if err := l.Launch(t.TempDir(), agent, nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v\nstderr:\n%s", err, stderr.String())
	}
	if strings.Contains(stderr.String(), gatewayTestToken) {
		t.Error("stderr contains the gateway token")
	}
	return env, args, stderr.String()
}

func seedCache(t *testing.T, home, baseURL string, age time.Duration, ids ...string) {
	t.Helper()
	seedGatewayCache(t, home, "corp", baseURL, age, ids...)
}

func seedGatewayCache(t *testing.T, home, name, baseURL string, age time.Duration, ids ...string) {
	t.Helper()
	cat := &gateway.CachedCatalogue{SchemaVersion: gateway.CurrentCacheSchemaVersion, Profile: "work", Gateway: name, BaseURL: baseURL, FetchedAt: time.Now().Add(-age)}
	for _, id := range ids {
		cat.Models = append(cat.Models, gateway.Model{ID: id, DisplayName: id})
	}
	if err := gateway.WriteCache(home, cat); err != nil {
		t.Fatal(err)
	}
}

// piModelIDs reads providers.aide-corp's model ids from Pi's models.json.
func piModelIDs(t *testing.T, home string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, ".pi-work", "models.json"))
	if err != nil {
		t.Fatalf("reading models.json: %v", err)
	}
	if strings.Contains(string(data), gatewayTestToken) {
		t.Error("models.json contains the token")
	}
	var doc struct {
		Providers map[string]struct {
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"providers"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range doc.Providers["aide-corp"].Models {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestLauncher_GatewayNoAuthRefreshesWithoutToken(t *testing.T) {
	gs := &gatewayServer{}
	gs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gs.hits.Add(1)
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"local"}]}`))
	}))
	t.Cleanup(gs.Close)
	home := t.TempDir()
	cfg := fmt.Sprintf(`
profiles:
  work:
    agent: pi
    config_dir_name: work
    gateways:
      corp:
        url: %s
default_profile: work
`, gs.URL)
	_, stderr := launchGateway(t, home, cfg, "pi", AuthAPI)
	if gs.hits.Load() == 0 {
		t.Fatalf("expected a models fetch; stderr:\n%s", stderr)
	}
	if ids := piModelIDs(t, home); len(ids) != 1 || ids[0] != "local" {
		t.Errorf("models = %v", ids)
	}
}

func TestLauncher_GatewayWarmLaunchMakesNoRequest(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[{"id":"fresh"}]}`)
	home := t.TempDir()
	seedCache(t, home, gs.URL, time.Hour, "cached")

	// First launch materializes Pi's file from the fresh cache.
	env, stderr := launchGateway(t, home, gatewayConfig(gs.URL), "", "")
	if got, _ := envValue(env, "AIDE_GW_CORP_KEY"); got != gatewayTestToken {
		t.Errorf("AIDE_GW_CORP_KEY = %q, want the gateway token", got)
	}
	if !strings.Contains(stderr, `materialized 1 cached models for gateway "corp"`) {
		t.Errorf("no materialize notice:\n%s", stderr)
	}
	if ids := piModelIDs(t, home); len(ids) != 1 || ids[0] != "cached" {
		t.Errorf("pi models = %v, want [cached]", ids)
	}

	// Second launch finds it synced and stays quiet.
	_, stderr = launchGateway(t, home, gatewayConfig(gs.URL), "", "")
	if strings.Contains(stderr, `for gateway "corp"`) {
		t.Errorf("warm launch printed gateway output:\n%s", stderr)
	}
	if n := gs.hits.Load(); n != 0 {
		t.Errorf("gateway requests = %d, want 0", n)
	}
}

func TestLauncher_GatewayHarnessSwitchMaterializes(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[]}`)
	home := t.TempDir()
	seedCache(t, home, gs.URL, time.Hour, "m1", "m2")

	for _, agent := range []string{"pi", "opencode", "codex", "claude"} {
		_, stderr := launchGateway(t, home, gatewayConfig(gs.URL), agent, "")
		if !strings.Contains(stderr, "materialized 2 cached models") {
			t.Errorf("%s: no materialize notice:\n%s", agent, stderr)
		}
	}
	for _, f := range []string{".pi-work/models.json", ".opencode-work/opencode.jsonc", ".codex-work/config.toml", ".claude-work/cache/aide-gateway-corp.json"} {
		if _, err := os.Stat(filepath.Join(home, f)); err != nil {
			t.Errorf("%s not materialized: %v", f, err)
		}
	}
	if n := gs.hits.Load(); n != 0 {
		t.Errorf("gateway requests = %d, want 0", n)
	}
}

func TestLauncher_GatewayExpiredCacheRefreshes(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[{"id":"new-a"},{"id":"new-b"}]}`)
	home := t.TempDir()
	seedCache(t, home, gs.URL, 30*time.Hour, "old")

	_, stderr := launchGateway(t, home, gatewayConfig(gs.URL), "", "")
	if !strings.Contains(stderr, `gateway "corp" cache expired (last synced 30h ago, ttl 24h); refreshing models from `+gs.URL+"/v1/models") {
		t.Errorf("no refresh progress:\n%s", stderr)
	}
	if !strings.Contains(stderr, `synced 2 models for gateway "corp" -> ~/.pi-work/models.json`) {
		t.Errorf("no synced line:\n%s", stderr)
	}
	if n := gs.hits.Load(); n != 1 {
		t.Errorf("gateway requests = %d, want 1", n)
	}
	if ids := piModelIDs(t, home); len(ids) != 2 || ids[0] != "new-a" {
		t.Errorf("pi models = %v, want the refreshed list", ids)
	}
	cat, err := gateway.ReadCache(home, "work", "corp")
	if err != nil || cat == nil || time.Since(cat.FetchedAt) > time.Minute {
		t.Errorf("cache not refreshed: %+v, %v", cat, err)
	}
}

func TestLauncher_GatewayOfflineFallsBackToCache(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[]}`)
	gs.failing.Store(true)
	home := t.TempDir()
	seedCache(t, home, gs.URL, 30*time.Hour, "cached-a", "cached-b")

	_, stderr := launchGateway(t, home, gatewayConfig(gs.URL), "", "")
	if !strings.Contains(stderr, `aide: warning: could not refresh gateway "corp"`) ||
		!strings.Contains(stderr, "using cached catalogue from 30h ago (2 models)") {
		t.Errorf("no fallback warning:\n%s", stderr)
	}
	if ids := piModelIDs(t, home); len(ids) != 2 {
		t.Errorf("pi models = %v, want the cached list", ids)
	}
}

func TestLauncher_GatewayColdLaunchFailureStillLaunches(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[]}`)
	gs.failing.Store(true)
	home := t.TempDir()

	env, stderr := launchGateway(t, home, gatewayConfig(gs.URL), "", "")
	if !strings.Contains(stderr, `aide: warning: could not fetch initial models for gateway "corp"`) {
		t.Errorf("no cold-launch warning:\n%s", stderr)
	}
	if got, _ := envValue(env, "AIDE_GW_CORP_KEY"); got != gatewayTestToken {
		t.Error("launch without a catalogue dropped the token")
	}
}

func TestLauncher_GatewayNativeLoginSkipsSync(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[{"id":"m"}]}`)
	home := t.TempDir()
	_, stderr := launchGateway(t, home, gatewayConfig(gs.URL), "", AuthLogin)
	if n := gs.hits.Load(); n != 0 {
		t.Errorf("login launch made %d gateway requests", n)
	}
	if strings.Contains(stderr, "materialized") || strings.Contains(stderr, "refreshing") {
		t.Errorf("login launch synced:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi-work", "models.json")); !os.IsNotExist(err) {
		t.Error("login launch wrote models.json")
	}
}

func TestLauncher_GatewayCredentialSwitchRewritesClaude(t *testing.T) {
	fakeGatewayStore(t)
	gs := newGatewayServer(t, `{"data":[]}`)
	home := t.TempDir()
	betaURL := strings.Replace(gs.URL, "127.0.0.1", "localhost", 1)
	seedCache(t, home, gs.URL, time.Hour, "corp-model")
	beta := &gateway.CachedCatalogue{SchemaVersion: gateway.CurrentCacheSchemaVersion, Profile: "work", Gateway: "gw-beta", BaseURL: betaURL, FetchedAt: time.Now(),
		Models: []gateway.Model{{ID: "beta-model", DisplayName: "beta-model"}}}
	if err := gateway.WriteCache(home, beta); err != nil {
		t.Fatal(err)
	}
	cfg := strings.Replace(gatewayConfig(gs.URL), "default_profile: work", fmt.Sprintf(`      gw-beta:
        url: %s
        store: work
        key: beta_token
default_profile: work`, betaURL), 1)

	corpFile := filepath.Join(home, ".claude-work", "cache", "aide-gateway-corp.json")
	betaFile := filepath.Join(home, ".claude-work", "cache", "aide-gateway-gw-beta.json")
	env, _ := launchGateway(t, home, cfg, "claude", "")
	if got, _ := envValue(env, "ANTHROPIC_BASE_URL"); got != gs.URL {
		t.Errorf("default launch ANTHROPIC_BASE_URL = %q, want corp's", got)
	}
	if data, _ := os.ReadFile(corpFile); !strings.Contains(string(data), "corp-model") {
		t.Errorf("default launch wrote %s", data)
	}

	env, _ = launchGateway(t, home, cfg, "claude", "", "gw-beta")
	if got, _ := envValue(env, "ANTHROPIC_BASE_URL"); got != betaURL {
		t.Errorf("--credential gw-beta ANTHROPIC_BASE_URL = %q, want beta's", got)
	}
	if data, _ := os.ReadFile(betaFile); !strings.Contains(string(data), "beta-model") {
		t.Errorf("--credential gw-beta wrote %s", data)
	}
	// Switching to gw-beta leaves corp's settings file intact for concurrent launches.
	if data, _ := os.ReadFile(corpFile); !strings.Contains(string(data), "corp-model") {
		t.Errorf("--credential gw-beta clobbered corp file: %s", data)
	}
}

func TestEnrichBannerHarnessesAndGateways_OmitsMismatchedCacheBaseURL(t *testing.T) {
	home := t.TempDir()
	seedCache(t, home, "https://old-gw.example.com", time.Minute, "m1", "m2")
	configDir := t.TempDir()
	writeMinimalConfig(t, configDir, gatewayConfig("https://new-gw.example.com"))
	cfg, err := config.Load(configDir, "config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	rc := &aidectx.ResolvedContext{Name: "work", Context: cfg.Contexts["work"]}
	data := &ui.BannerData{Credentials: []ui.CredentialInfo{{Name: "corp"}}}
	EnrichBannerHarnessesAndGateways(data, cfg, rc, "pi", home, nil, nil)
	if data.Credentials[0].ModelCount != 0 || data.Credentials[0].ModelAge != "" {
		t.Fatalf("banner credential = %+v, want ModelCount=0 and empty ModelAge on URL mismatch", data.Credentials[0])
	}
}

// --gateway <gateway> chooses the gateway only; the profile's default
// plain credentials are still injected.
func TestLauncher_GatewayFlagKeepsDefaultCredentials(t *testing.T) {
	fakeGatewayStore(t)
	srv := newGatewayServer(t, `{"data":[{"id":"m1"}]}`)
	cfg := gatewayConfig(srv.URL) + `
`
	cfg = strings.Replace(cfg, "    gateways:", `    credentials:
      github: {backend: age, store: work, key: corp_token, env: [GITHUB_TOKEN], harnesses: [pi]}
    default_credentials: [github]
    gateways:`, 1)
	env, _ := launchGateway(t, t.TempDir(), cfg, "", AuthAPI, "corp")
	if got, _ := envValue(env, "GITHUB_TOKEN"); got != gatewayTestToken {
		t.Errorf("GITHUB_TOKEN = %q, want the default credential kept under --gateway corp", got)
	}
}

func TestApplyClaudeGatewaySettings(t *testing.T) {
	home := t.TempDir()
	ctx := config.Context{
		Name:    "work",
		Profile: "work",
		Gateways: map[string]config.GatewayConfig{
			"corp":    {URL: "https://gw.example.com", Store: "work", Key: "corp_token"},
			"bedrock": {Preset: "bedrock", Region: "us-east-1"},
		},
	}
	cat := &gateway.CachedCatalogue{
		SchemaVersion: gateway.CurrentCacheSchemaVersion,
		Profile:       "work",
		Gateway:   "corp",
		BaseURL:   "https://gw.example.com",
		FetchedAt: time.Now(),
		Models:    []gateway.Model{{ID: "zai-org/GLM-5.3-Flash", DisplayName: "GLM 5.3 Flash"}},
	}
	if err := gateway.WriteCache(home, cat); err != nil {
		t.Fatal(err)
	}
	st, err := gateway.MaterializeHarness(ctx, "corp", ctx.Gateways["corp"], cat, "claude", home, true)
	if err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	l := &Launcher{Stderr: &stderr}

	// Normal session launch prepends --settings <path>.
	got, _ := l.applyGatewayChoice("work", "claude", ctx, Choice{Value: "corp"}, home, []string{"-p", "hi"})
	if len(got) != 4 || got[0] != "--settings" || got[1] != st.FilePath || got[2] != "-p" || got[3] != "hi" {
		t.Errorf("applyGatewayChoice() = %v, want [--settings %s -p hi]", got, st.FilePath)
	}

	// Stale settings file from a previous URL is not injected when the gateway URL changed.
	movedCtx := ctx
	movedCtx.Gateways = map[string]config.GatewayConfig{
		"corp": {URL: "https://new-gw.example.com", Store: "work", Key: "corp_token"},
	}
	got, _ = l.applyGatewayChoice("work", "claude", movedCtx, Choice{Value: "corp"}, home, []string{"-p", "hi"})
	if len(got) != 2 || got[0] != "-p" {
		t.Errorf("mismatched URL injected stale --settings: %v", got)
	}

	// User-supplied --settings wins with a note.
	stderr.Reset()
	got, _ = l.applyGatewayChoice("work", "claude", ctx, Choice{Value: "corp"}, home, []string{"--settings", "/tmp/mine.json"})
	if len(got) != 2 || got[0] != "--settings" || got[1] != "/tmp/mine.json" {
		t.Errorf("user --settings overwritten: %v", got)
	}
	if !strings.Contains(stderr.String(), "claude sets --settings") {
		t.Errorf("expected note about --settings, got: %q", stderr.String())
	}

	// Management subcommands do not receive --settings.
	for _, sub := range []string{"doctor", "mcp", "plugin", "auth"} {
		got, _ = l.applyGatewayChoice("work", "claude", ctx, Choice{Value: "corp"}, home, []string{sub})
		if len(got) != 1 || got[0] != sub {
			t.Errorf("subcommand %q received gateway flags: %v", sub, got)
		}
	}

	// Provider switch gateways do not inject --settings.
	got, _ = l.applyGatewayChoice("work", "claude", ctx, Choice{Value: "bedrock"}, home, []string{"-p", "hi"})
	if len(got) != 2 || got[0] != "-p" {
		t.Errorf("provider switch injected flags: %v", got)
	}
}

func TestPresetGatewayEmptyURL_MatchesWarmCacheAndEnrichesBanner(t *testing.T) {
	home := t.TempDir()
	seedGatewayCache(t, home, "or", "https://openrouter.ai/api", time.Minute, "openai/gpt-5", "anthropic/claude-sonnet-4")
	configDir := t.TempDir()
	writeMinimalConfig(t, configDir, `
profiles:
  work:
    agent: pi
    config_dir_name: work
    gateways:
      or:
        preset: openrouter
        store: work
        key: corp_token
    gateway_choice:
      pi: or
default_profile: work
`)
	cfg, err := config.Load(configDir, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Contexts["work"].Gateways["or"].URL; got != "" {
		t.Fatalf("preset gateway URL on disk = %q, want empty", got)
	}
	rc := &aidectx.ResolvedContext{Name: "work", Context: cfg.Contexts["work"]}
	_, plan, err := PlanProfileCredentials(cfg, rc, SelectionInputs{}, &Selection{})
	if err != nil {
		t.Fatalf("PlanProfileCredentials: %v", err)
	}
	data := &ui.BannerData{}
	SetBannerCredentials(data, plan)
	if data.AuthMode != "api" {
		t.Errorf("SetBannerCredentials AuthMode = %q, want api", data.AuthMode)
	}
	EnrichBannerHarnessesAndGateways(data, cfg, rc, "pi", home, nil, map[string]ResolvedChoice{
		"pi": {Choice: Choice{Value: "or", Source: SourceProfile}},
	})
	if len(data.Credentials) != 1 || data.Credentials[0].URL != "https://openrouter.ai/api/v1" || data.Credentials[0].ModelCount != 2 || data.Credentials[0].ModelAge == "" {
		t.Fatalf("banner credential for preset gateway = %+v, want URL=https://openrouter.ai/api/v1, ModelCount=2, non-empty ModelAge", data.Credentials)
	}

	// Warm launch materializes Pi's models.json from the matched cache without hitting the network.
	fakeGatewayStore(t)
	t.Setenv("HOME", home)
	ctrl := gomock.NewController(t)
	mockExec := mocks.NewMockExecer(ctrl)
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil).MaxTimes(1)
	var stderr bytes.Buffer
	l := &Launcher{
		Execer:    mockExec,
		ConfigDir: configDir,
		Stderr:    &stderr,
		LookPath:  func(file string) (string, error) { return "/usr/local/bin/" + file, nil },
	}
	if err := l.Launch(t.TempDir(), "pi", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch() error = %v\n%s", err, stderr.String())
	}
	if !strings.Contains(stderr.String(), `materialized 2 cached models for gateway "or"`) {
		t.Errorf("expected warm cache materialization for preset gateway, stderr:\n%s", stderr.String())
	}
}
