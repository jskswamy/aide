package config_test

import (
	"slices"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/harness"
)

// The spec's preset table (docs/designs/gateway-redesign.md, Built-in
// Presets) is the contract; this pins every column.
func TestGatewayPresets_MatchSpecTable(t *testing.T) {
	want := []config.GatewayPreset{
		{Name: "anthropic", Kind: config.GatewayKindStaticKey, BaseURL: "https://api.anthropic.com", API: config.GatewayAPIAnthropicMessages, Header: config.GatewayHeaderXAPIKey, Harnesses: []string{"claude", "pi", "omp", "opencode"}, ShellVars: []string{"ANTHROPIC_API_KEY"}},
		{Name: "openai", Kind: config.GatewayKindStaticKey, BaseURL: "https://api.openai.com/v1", API: config.GatewayAPIOpenAIResponses, Header: config.GatewayHeaderBearer, Harnesses: []string{"pi", "omp", "opencode", "codex"}, ShellVars: []string{"OPENAI_API_KEY"}},
		{Name: "codex", Kind: config.GatewayKindStaticKey, BaseURL: "https://api.openai.com/v1", API: config.GatewayAPIOpenAIResponses, Header: config.GatewayHeaderBearer, Harnesses: []string{"codex"}, ShellVars: []string{"CODEX_API_KEY"}},
		{Name: "openrouter", Kind: config.GatewayKindStaticKey, BaseURL: "https://openrouter.ai/api/v1", API: config.GatewayAPIOpenAIChat, Header: config.GatewayHeaderBearer, Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"OPENROUTER_API_KEY"}},
		{Name: "openrouter-anthropic", Kind: config.GatewayKindStaticKey, BaseURL: "https://openrouter.ai/api", API: config.GatewayAPIAnthropicMessages, Header: config.GatewayHeaderBearer, Harnesses: []string{"claude", "pi", "omp", "opencode"}, ShellVars: []string{"OPENROUTER_API_KEY"}},
		{Name: "opencode-go", Kind: config.GatewayKindStaticKey, BaseURL: "https://opencode.ai/zen/v1", API: config.GatewayAPIOpenAIChat, Header: config.GatewayHeaderBearer, Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"OPENCODE_API_KEY"}},
		{Name: "zai", Kind: config.GatewayKindStaticKey, BaseURL: "https://api.z.ai/api/paas/v4", API: config.GatewayAPIOpenAIChat, Header: config.GatewayHeaderBearer, Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"ZAI_API_KEY"}},
		{Name: "ollama", Kind: config.GatewayKindKeylessLoopback, BaseURL: "http://127.0.0.1:11434/v1", API: config.GatewayAPIOpenAIChat, Header: config.GatewayHeaderBearer, Harnesses: []string{"pi", "omp", "opencode"}},
		{Name: "bedrock", Kind: config.GatewayKindProviderSwitch, Harnesses: []string{"claude"}, Switch: &config.GatewaySwitchSpec{
			Env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, RegionEnv: "AWS_REGION", RequireRegion: true,
			Capability: "aws", PermitEnv: []string{"AWS_WEB_IDENTITY_TOKEN_FILE"},
		}},
		{Name: "vertex", Kind: config.GatewayKindProviderSwitch, Harnesses: []string{"claude"}, Switch: &config.GatewaySwitchSpec{
			Env: map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}, RegionEnv: "CLOUD_ML_REGION", ProjectEnv: "ANTHROPIC_VERTEX_PROJECT_ID",
			RequireRegion: true, RequireProject: true, Capability: "gcp",
			PermitEnv: []string{"CLOUD_ML_REGION", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION", "ANTHROPIC_VERTEX_PROJECT_ID"},
		}},
	}
	got := config.AllGatewayPresets()
	if len(got) != len(want) {
		t.Fatalf("AllGatewayPresets() has %d presets, want %d", len(got), len(want))
	}
	for i, w := range want {
		g := got[i]
		if g.Name != w.Name || g.Kind != w.Kind || g.BaseURL != w.BaseURL || g.API != w.API || g.Header != w.Header ||
			!slices.Equal(g.Harnesses, w.Harnesses) || !slices.Equal(g.ShellVars, w.ShellVars) {
			t.Errorf("preset %d = %+v\nwant %+v", i, g, w)
		}
		if (g.Switch == nil) != (w.Switch == nil) {
			t.Errorf("%s: Switch = %+v, want %+v", w.Name, g.Switch, w.Switch)
		} else if w.Switch != nil {
			gs, ws := *g.Switch, *w.Switch
			if gs.RegionEnv != ws.RegionEnv || gs.ProjectEnv != ws.ProjectEnv || gs.RequireRegion != ws.RequireRegion ||
				gs.RequireProject != ws.RequireProject || gs.Capability != ws.Capability ||
				!slices.Equal(gs.PermitEnv, ws.PermitEnv) || len(gs.Env) != len(ws.Env) {
				t.Errorf("%s: Switch = %+v, want %+v", w.Name, gs, ws)
			}
			for k, v := range ws.Env {
				if gs.Env[k] != v {
					t.Errorf("%s: Switch.Env[%s] = %q, want %q", w.Name, k, gs.Env[k], v)
				}
			}
		}
	}
}

func TestGatewayPresets_CodexOnlyOnResponses(t *testing.T) {
	// Codex 0.167 refuses wire_api = "chat".
	for _, p := range config.AllGatewayPresets() {
		if slices.Contains(p.Harnesses, "codex") && p.API != config.GatewayAPIOpenAIResponses {
			t.Errorf("%s lists codex with API %q", p.Name, p.API)
		}
	}
}

func TestGatewayPresets_ShellVarsAreScrubbed(t *testing.T) {
	for _, p := range config.AllGatewayPresets() {
		for _, v := range p.ShellVars {
			if !envscrub.IsProviderSecretName(v) {
				t.Errorf("%s: shell variable %s is not in envscrub's provider secret names", p.Name, v)
			}
		}
	}
}

func TestGatewayPresets_HarnessesAreKnown(t *testing.T) {
	for _, p := range config.AllGatewayPresets() {
		for _, h := range p.Harnesses {
			if _, ok := harness.Lookup(h); !ok {
				t.Errorf("%s: unknown harness %q", p.Name, h)
			}
		}
	}
}

func TestLookupGatewayPreset(t *testing.T) {
	if p, ok := config.LookupGatewayPreset("ollama"); !ok || p.Kind != config.GatewayKindKeylessLoopback {
		t.Errorf("LookupGatewayPreset(ollama) = %+v, %v", p, ok)
	}
	if _, ok := config.LookupGatewayPreset("nope"); ok {
		t.Error("LookupGatewayPreset(nope) found a preset")
	}
	p, _ := config.LookupGatewayPreset("anthropic")
	p.Harnesses[0] = "mutated"
	if q, _ := config.LookupGatewayPreset("anthropic"); q.Harnesses[0] != "claude" {
		t.Error("LookupGatewayPreset returned a preset sharing the catalog's slices")
	}
}

// Switch variables aide does not set itself (cloud names, not provider
// selectors) reach the agent only through the capability's env_allow.
func TestGatewayPresets_SwitchCloudVarsAllowedByCapability(t *testing.T) {
	caps := capability.Builtins()
	for _, p := range config.AllGatewayPresets() {
		if p.Switch == nil {
			continue
		}
		c, ok := caps[p.Switch.Capability]
		if !ok {
			t.Errorf("%s: unknown capability %q", p.Name, p.Switch.Capability)
			continue
		}
		for _, v := range p.Switch.PermitEnv {
			if !envscrub.IsProviderName(v) && !slices.Contains(c.EnvAllow, v) {
				t.Errorf("%s: %s is not in capability %s env_allow", p.Name, v, c.Name)
			}
		}
	}
}

func TestGatewayPresetByShellVar(t *testing.T) {
	if p, ok := config.GatewayPresetByShellVar("OPENROUTER_API_KEY"); !ok || p.Name != "openrouter" {
		t.Errorf("GatewayPresetByShellVar(OPENROUTER_API_KEY) = %q, %v; want openrouter", p.Name, ok)
	}
	if _, ok := config.GatewayPresetByShellVar("GITHUB_TOKEN"); ok {
		t.Error("GatewayPresetByShellVar(GITHUB_TOKEN) found a preset")
	}
}
