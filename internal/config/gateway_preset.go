package config

import (
	"maps"
	"slices"
)

// GatewayPresetKind is how a built-in gateway authenticates and is delivered.
type GatewayPresetKind string

// Built-in gateway kinds.
const (
	// GatewayKindStaticKey sends a stored key to the gateway.
	GatewayKindStaticKey GatewayPresetKind = "static-key"
	// GatewayKindKeylessLoopback is a local server that needs no key.
	GatewayKindKeylessLoopback GatewayPresetKind = "keyless-loopback"
	// GatewayKindProviderSwitch turns on a harness's own cloud provider mode.
	GatewayKindProviderSwitch GatewayPresetKind = "provider-switch"
)

// GatewayAPI is the wire protocol a gateway speaks.
type GatewayAPI string

// Gateway wire protocols.
const (
	GatewayAPIAnthropicMessages GatewayAPI = "anthropic-messages"
	GatewayAPIOpenAIChat        GatewayAPI = "openai-chat"
	GatewayAPIOpenAIResponses   GatewayAPI = "openai-responses"
)

// GatewayHeader is how a static key is sent.
type GatewayHeader string

// Gateway auth headers.
const (
	GatewayHeaderXAPIKey GatewayHeader = "x-api-key"
	GatewayHeaderBearer  GatewayHeader = "bearer"
)

// GatewaySwitchSpec is what a provider-switch preset sets on the launch,
// after aide scrubs the inherited environment.
type GatewaySwitchSpec struct {
	// Env is set as given (for example CLAUDE_CODE_USE_BEDROCK=1).
	Env map[string]string
	// RegionEnv and ProjectEnv receive the gateway's region and project.
	RegionEnv, ProjectEnv         string
	RequireRegion, RequireProject bool
	// Capability is the cloud capability the switch opens.
	Capability string
	// PermitEnv are variables the switch lets through the scrub.
	PermitEnv []string
}

// GatewayPreset is one built-in gateway: one wire protocol at one exact base URL.
type GatewayPreset struct {
	Name      string
	Kind      GatewayPresetKind
	BaseURL   string        // empty for provider switches
	API       GatewayAPI    // empty for provider switches
	Header    GatewayHeader // empty for provider switches
	Harnesses []string
	// ShellVars are the shell variables that commonly hold this preset's
	// key; envscrub scrubs every one.
	ShellVars []string
	Switch    *GatewaySwitchSpec
}

var gatewayPresets = []GatewayPreset{
	{Name: "anthropic", Kind: GatewayKindStaticKey, BaseURL: "https://api.anthropic.com", API: GatewayAPIAnthropicMessages, Header: GatewayHeaderXAPIKey,
		Harnesses: []string{"claude", "pi", "omp", "opencode"}, ShellVars: []string{"ANTHROPIC_API_KEY"}},
	{Name: "openai", Kind: GatewayKindStaticKey, BaseURL: "https://api.openai.com/v1", API: GatewayAPIOpenAIResponses, Header: GatewayHeaderBearer,
		Harnesses: []string{"pi", "omp", "opencode", "codex"}, ShellVars: []string{"OPENAI_API_KEY"}},
	{Name: "codex", Kind: GatewayKindStaticKey, BaseURL: "https://api.openai.com/v1", API: GatewayAPIOpenAIResponses, Header: GatewayHeaderBearer,
		Harnesses: []string{"codex"}, ShellVars: []string{"CODEX_API_KEY"}},
	// Codex 0.167 refuses wire_api = "chat", so openai-chat presets never list codex.
	{Name: "openrouter", Kind: GatewayKindStaticKey, BaseURL: "https://openrouter.ai/api/v1", API: GatewayAPIOpenAIChat, Header: GatewayHeaderBearer,
		Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"OPENROUTER_API_KEY"}},
	{Name: "openrouter-anthropic", Kind: GatewayKindStaticKey, BaseURL: "https://openrouter.ai/api", API: GatewayAPIAnthropicMessages, Header: GatewayHeaderBearer,
		Harnesses: []string{"claude", "pi", "omp", "opencode"}, ShellVars: []string{"OPENROUTER_API_KEY"}},
	{Name: "opencode-go", Kind: GatewayKindStaticKey, BaseURL: "https://opencode.ai/zen/v1", API: GatewayAPIOpenAIChat, Header: GatewayHeaderBearer,
		Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"OPENCODE_API_KEY"}},
	{Name: "zai", Kind: GatewayKindStaticKey, BaseURL: "https://api.z.ai/api/paas/v4", API: GatewayAPIOpenAIChat, Header: GatewayHeaderBearer,
		Harnesses: []string{"pi", "omp", "opencode"}, ShellVars: []string{"ZAI_API_KEY"}},
	{Name: "ollama", Kind: GatewayKindKeylessLoopback, BaseURL: "http://127.0.0.1:11434/v1", API: GatewayAPIOpenAIChat, Header: GatewayHeaderBearer,
		Harnesses: []string{"pi", "omp", "opencode"}},
	{Name: "bedrock", Kind: GatewayKindProviderSwitch, Harnesses: []string{"claude"}, Switch: &GatewaySwitchSpec{
		Env: map[string]string{"CLAUDE_CODE_USE_BEDROCK": "1"}, RegionEnv: "AWS_REGION", RequireRegion: true,
		Capability: "aws", PermitEnv: []string{"AWS_WEB_IDENTITY_TOKEN_FILE"},
	}},
	{Name: "vertex", Kind: GatewayKindProviderSwitch, Harnesses: []string{"claude"}, Switch: &GatewaySwitchSpec{
		Env: map[string]string{"CLAUDE_CODE_USE_VERTEX": "1"}, RegionEnv: "CLOUD_ML_REGION", ProjectEnv: "ANTHROPIC_VERTEX_PROJECT_ID",
		RequireRegion: true, RequireProject: true, Capability: "gcp",
		PermitEnv: []string{"CLOUD_ML_REGION", "GOOGLE_CLOUD_PROJECT", "GOOGLE_CLOUD_LOCATION", "ANTHROPIC_VERTEX_PROJECT_ID"},
	}},
}

// AllGatewayPresets returns every built-in preset in catalog order. Callers
// may modify the result.
func AllGatewayPresets() []GatewayPreset {
	out := make([]GatewayPreset, len(gatewayPresets))
	for i, p := range gatewayPresets {
		out[i] = cloneGatewayPreset(p)
	}
	return out
}

// LookupGatewayPreset returns the built-in preset named name.
func LookupGatewayPreset(name string) (GatewayPreset, bool) {
	for _, p := range gatewayPresets {
		if p.Name == name {
			return cloneGatewayPreset(p), true
		}
	}
	return GatewayPreset{}, false
}

func cloneGatewayPreset(p GatewayPreset) GatewayPreset {
	p.Harnesses = slices.Clone(p.Harnesses)
	p.ShellVars = slices.Clone(p.ShellVars)
	if p.Switch != nil {
		s := *p.Switch
		s.Env = maps.Clone(s.Env)
		s.PermitEnv = slices.Clone(s.PermitEnv)
		p.Switch = &s
	}
	return p
}

// GatewayPresetByShellVar returns the first built-in preset, in catalog order,
// whose key commonly lives in the shell variable envName.
func GatewayPresetByShellVar(envName string) (GatewayPreset, bool) {
	for _, p := range gatewayPresets {
		if slices.Contains(p.ShellVars, envName) {
			return cloneGatewayPreset(p), true
		}
	}
	return GatewayPreset{}, false
}
