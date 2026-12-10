package config

import (
	"maps"
	"slices"
)

// Clone returns a deep copy of c with zero shared mutable maps, slices, or
// pointers. A nil receiver returns nil.
func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	out := *c

	out.Agents = maps.Clone(c.Agents)
	out.Contexts = cloneContexts(c.Contexts)
	out.Sandboxes = cloneSandboxes(c.Sandboxes)
	out.CustomGuards = cloneCustomGuards(c.CustomGuards)
	out.GuardTypes = maps.Clone(c.GuardTypes)
	out.Capabilities = cloneCapabilities(c.Capabilities)
	out.NeverAllow = slices.Clone(c.NeverAllow)
	out.NeverAllowEnv = slices.Clone(c.NeverAllowEnv)
	out.ScrubEnv = slices.Clone(c.ScrubEnv)
	out.Plugins = clonePluginMap(c.Plugins)
	out.MCPServers = cloneMCPServerMap(c.MCPServers)
	out.Hooks = cloneHooksMap(c.Hooks)
	out.Preferences = clonePreferences(c.Preferences)
	out.Mux = cloneMuxMap(c.Mux)
	out.Statusline = cloneStatusline(c.Statusline)
	out.Usage = cloneUsage(c.Usage)

	out.ProjectOverride = cloneProjectOverride(c.ProjectOverride)
	out.ProjectLayers = cloneProjectLayers(c.ProjectLayers)
	out.ProjectConfigWarnings = slices.Clone(c.ProjectConfigWarnings)
	out.LegacyRenames = cloneLegacyRenames(c.LegacyRenames)

	return &out
}

// Clone returns a deep copy of ctx with zero shared mutable maps, slices, or
// pointers.
func (ctx Context) Clone() Context {
	out := ctx
	out.Match = slices.Clone(ctx.Match)
	out.Env = maps.Clone(ctx.Env)
	out.ConfigDirs = maps.Clone(ctx.ConfigDirs)
	out.Credentials = cloneCredentials(ctx.Credentials)
	out.DefaultCredentials = slices.Clone(ctx.DefaultCredentials)
	out.Gateways = cloneGateways(ctx.Gateways)
	out.GatewayChoice = maps.Clone(ctx.GatewayChoice)
	out.ConvertedGateways = cloneGateways(ctx.ConvertedGateways)
	out.DerivedChoice = maps.Clone(ctx.DerivedChoice)
	out.ConvertedCredentials = slices.Clone(ctx.ConvertedCredentials)
	out.ConvertedEnv = slices.Clone(ctx.ConvertedEnv)
	out.MovedCredentials = cloneLegacyCredentials(ctx.MovedCredentials)
	out.MCPServers = slices.Clone(ctx.MCPServers)
	out.MCPServersOverride = cloneContextOverride(ctx.MCPServersOverride, cloneMCPServer)
	out.Sandbox = cloneSandboxRef(ctx.Sandbox)
	out.Yolo = cloneBoolPtr(ctx.Yolo)
	out.Capabilities = slices.Clone(ctx.Capabilities)
	out.Plugins = cloneContextOverride(ctx.Plugins, clonePluginEntry)
	out.Hooks = cloneHooksOverride(ctx.Hooks)
	out.IsolatedEnv = slices.Clone(ctx.IsolatedEnv)
	return out
}

func cloneBoolPtr(p *bool) *bool {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func cloneContexts(m map[string]Context) map[string]Context {
	if m == nil {
		return nil
	}
	out := make(map[string]Context, len(m))
	for k, v := range m {
		out[k] = v.Clone()
	}
	return out
}

func cloneSandboxes(m map[string]SandboxPolicy) map[string]SandboxPolicy {
	if m == nil {
		return nil
	}
	out := make(map[string]SandboxPolicy, len(m))
	for k, v := range m {
		out[k] = cloneSandboxPolicyValue(v)
	}
	return out
}

// Clone returns a deep copy of p with zero shared mutable slices or pointers.
func (p SandboxPolicy) Clone() SandboxPolicy {
	return cloneSandboxPolicyValue(p)
}

func cloneSandboxPolicyValue(p SandboxPolicy) SandboxPolicy {
	out := p
	out.Writable = slices.Clone(p.Writable)
	out.Readable = slices.Clone(p.Readable)
	out.Denied = slices.Clone(p.Denied)
	out.WritableExtra = slices.Clone(p.WritableExtra)
	out.ReadableExtra = slices.Clone(p.ReadableExtra)
	out.DeniedExtra = slices.Clone(p.DeniedExtra)
	out.EnvAllow = slices.Clone(p.EnvAllow)
	out.EnvDeny = slices.Clone(p.EnvDeny)
	out.Network = cloneNetworkPolicy(p.Network)
	out.AllowSubprocess = cloneBoolPtr(p.AllowSubprocess)
	out.CleanEnv = cloneBoolPtr(p.CleanEnv)
	out.Guards = slices.Clone(p.Guards)
	out.GuardsExtra = slices.Clone(p.GuardsExtra)
	out.Unguard = slices.Clone(p.Unguard)
	out.Allow = slices.Clone(p.Allow)
	out.SSHPorts = slices.Clone(p.SSHPorts)
	out.AllowedMultiplexers = slices.Clone(p.AllowedMultiplexers)
	return out
}

// CloneSandboxPolicy returns a deep copy of p, or nil when p is nil.
func CloneSandboxPolicy(p *SandboxPolicy) *SandboxPolicy {
	return cloneSandboxPolicyPtr(p)
}

func cloneSandboxPolicyPtr(p *SandboxPolicy) *SandboxPolicy {
	if p == nil {
		return nil
	}
	cp := cloneSandboxPolicyValue(*p)
	return &cp
}

func cloneNetworkPolicy(p *NetworkPolicy) *NetworkPolicy {
	if p == nil {
		return nil
	}
	return &NetworkPolicy{
		Mode:       p.Mode,
		AllowPorts: slices.Clone(p.AllowPorts),
		DenyPorts:  slices.Clone(p.DenyPorts),
	}
}

func cloneSandboxRef(r *SandboxRef) *SandboxRef {
	if r == nil {
		return nil
	}
	return &SandboxRef{
		Disabled:    r.Disabled,
		ProfileName: r.ProfileName,
		Inline:      cloneSandboxPolicyPtr(r.Inline),
	}
}

func cloneCustomGuards(m map[string]CustomGuard) map[string]CustomGuard {
	if m == nil {
		return nil
	}
	out := make(map[string]CustomGuard, len(m))
	for k, v := range m {
		v.Paths = slices.Clone(v.Paths)
		v.Allowed = slices.Clone(v.Allowed)
		out[k] = v
	}
	return out
}

func cloneCapabilities(m map[string]CapabilityDef) map[string]CapabilityDef {
	if m == nil {
		return nil
	}
	out := make(map[string]CapabilityDef, len(m))
	for k, v := range m {
		v.Combines = slices.Clone(v.Combines)
		v.Readable = slices.Clone(v.Readable)
		v.Writable = slices.Clone(v.Writable)
		v.Deny = slices.Clone(v.Deny)
		v.EnvAllow = slices.Clone(v.EnvAllow)
		v.Allow = slices.Clone(v.Allow)
		v.Ports = slices.Clone(v.Ports)
		out[k] = v
	}
	return out
}

func clonePluginEntry(p PluginEntry) PluginEntry {
	return PluginEntry{
		shape:   p.shape,
		Plugins: slices.Clone(p.Plugins),
		Source:  p.Source,
	}
}

func clonePluginMap(m PluginMap) PluginMap {
	if m == nil {
		return nil
	}
	out := make(PluginMap, len(m))
	for k, v := range m {
		out[k] = clonePluginEntry(v)
	}
	return out
}

func cloneMCPServer(s MCPServer) MCPServer {
	return MCPServer{
		Command: s.Command,
		URL:     s.URL,
		Args:    slices.Clone(s.Args),
		Env:     maps.Clone(s.Env),
	}
}

func cloneMCPServerMap(m MCPServerMap) MCPServerMap {
	if m == nil {
		return nil
	}
	out := make(MCPServerMap, len(m))
	for k, v := range m {
		out[k] = cloneMCPServer(v)
	}
	return out
}

func cloneHooksMap(m HooksMap) HooksMap {
	if m == nil {
		return nil
	}
	out := make(HooksMap, len(m))
	for k, v := range m {
		out[k] = slices.Clone(v)
	}
	return out
}

func cloneHooksOverride(h *HooksOverride) *HooksOverride {
	if h == nil {
		return nil
	}
	return &HooksOverride{
		Exclude:      slices.Clone(h.Exclude),
		ExcludeHooks: cloneStringSliceMap(h.ExcludeHooks),
		Extra:        cloneHooksMap(h.Extra),
	}
}

func cloneContextOverride[T any](ov *ContextOverride[T], cloneVal func(T) T) *ContextOverride[T] {
	if ov == nil {
		return nil
	}
	var extra map[string]T
	if ov.Extra != nil {
		extra = make(map[string]T, len(ov.Extra))
		for k, v := range ov.Extra {
			extra[k] = cloneVal(v)
		}
	}
	return &ContextOverride[T]{
		Only:    slices.Clone(ov.Only),
		Exclude: slices.Clone(ov.Exclude),
		Extra:   extra,
	}
}

func cloneCredentials(m map[string]CredentialBinding) map[string]CredentialBinding {
	if m == nil {
		return nil
	}
	out := make(map[string]CredentialBinding, len(m))
	for k, v := range m {
		out[k] = cloneCredentialBinding(v)
	}
	return out
}

func cloneCredentialBinding(b CredentialBinding) CredentialBinding {
	out := b
	out.Env = slices.Clone(b.Env)
	out.Harnesses = slices.Clone(b.Harnesses)
	out.Capabilities = slices.Clone(b.Capabilities)
	if b.For != nil {
		out.For = make(map[string]CredentialRoute, len(b.For))
		for k, r := range b.For {
			out.For[k] = CredentialRoute{
				Env: slices.Clone(r.Env),
				Set: maps.Clone(r.Set),
			}
		}
	}
	return out
}

func cloneLegacyCredentials(s []LegacyCredential) []LegacyCredential {
	if s == nil {
		return nil
	}
	out := make([]LegacyCredential, len(s))
	for i, c := range s {
		c.Binding = cloneCredentialBinding(c.Binding)
		out[i] = c
	}
	return out
}

func cloneGateways(m map[string]GatewayConfig) map[string]GatewayConfig {
	if m == nil {
		return nil
	}
	out := make(map[string]GatewayConfig, len(m))
	for k, v := range m {
		v.Harnesses = slices.Clone(v.Harnesses)
		out[k] = v
	}
	return out
}

func cloneShowInfoModePtr(p *ShowInfoMode) *ShowInfoMode {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func clonePreferences(p *Preferences) *Preferences {
	if p == nil {
		return nil
	}
	out := *p
	out.ShowInfo = cloneShowInfoModePtr(p.ShowInfo)
	out.Yolo = cloneBoolPtr(p.Yolo)
	out.PromptGateway = cloneBoolPtr(p.PromptGateway)
	if p.Bindings != nil {
		b := *p.Bindings
		out.Bindings = &b
	}
	return &out
}

func cloneMuxMap(m map[string]MuxIntegrationConfig) map[string]MuxIntegrationConfig {
	if m == nil {
		return nil
	}
	out := make(map[string]MuxIntegrationConfig, len(m))
	for k, v := range m {
		v.Enabled = cloneBoolPtr(v.Enabled)
		v.Resume = cloneBoolPtr(v.Resume)
		v.Actions = cloneBoolPtr(v.Actions)
		out[k] = v
	}
	return out
}

func cloneModuleConfig(m *ModuleConfig) *ModuleConfig {
	if m == nil {
		return nil
	}
	out := *m
	out.Disabled = cloneBoolPtr(m.Disabled)
	return &out
}

func cloneStatusline(s *StatuslineConfig) *StatuslineConfig {
	if s == nil {
		return nil
	}
	return &StatuslineConfig{
		Enabled:     cloneBoolPtr(s.Enabled),
		Order:       slices.Clone(s.Order),
		Sandbox:     cloneModuleConfig(s.Sandbox),
		Network:     cloneModuleConfig(s.Network),
		Caps:        cloneModuleConfig(s.Caps),
		Trust:       cloneModuleConfig(s.Trust),
		Context:     cloneModuleConfig(s.Context),
		AutoApprove: cloneModuleConfig(s.AutoApprove),
		Agent:       cloneModuleConfig(s.Agent),
		Gateway:     cloneModuleConfig(s.Gateway),
	}
}

func cloneUsage(u *UsageConfig) *UsageConfig {
	if u == nil {
		return nil
	}
	cp := *u
	return &cp
}

func cloneProjectOverride(p *ProjectOverride) *ProjectOverride {
	if p == nil {
		return nil
	}
	return &ProjectOverride{
		Profile:              p.Profile,
		Agent:                p.Agent,
		Env:                  maps.Clone(p.Env),
		MCPServers:           slices.Clone(p.MCPServers),
		Sandbox:              cloneSandboxPolicyPtr(p.Sandbox),
		Preferences:          clonePreferences(p.Preferences),
		Statusline:           cloneStatusline(p.Statusline),
		Yolo:                 cloneBoolPtr(p.Yolo),
		Capabilities:         slices.Clone(p.Capabilities),
		DisabledCapabilities: slices.Clone(p.DisabledCapabilities),
		CapabilityVariants:   cloneStringSliceMap(p.CapabilityVariants),
	}
}

func cloneProjectLayers(layers []ProjectLayer) []ProjectLayer {
	if layers == nil {
		return nil
	}
	out := make([]ProjectLayer, len(layers))
	for i, l := range layers {
		l.Contents = slices.Clone(l.Contents)
		l.Override = cloneProjectOverride(l.Override)
		out[i] = l
	}
	return out
}

func cloneStringSliceMap(m map[string][]string) map[string][]string {
	if m == nil {
		return nil
	}
	out := make(map[string][]string, len(m))
	for k, v := range m {
		out[k] = slices.Clone(v)
	}
	return out
}

func cloneLegacyRenames(m map[string]map[string]map[string]string) map[string]map[string]map[string]string {
	if m == nil {
		return nil
	}
	out := make(map[string]map[string]map[string]string, len(m))
	for k1, m2 := range m {
		if m2 == nil {
			out[k1] = nil
			continue
		}
		c2 := make(map[string]map[string]string, len(m2))
		for k2, m3 := range m2 {
			c2[k2] = maps.Clone(m3)
		}
		out[k1] = c2
	}
	return out
}
