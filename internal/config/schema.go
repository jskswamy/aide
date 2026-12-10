package config

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"

	"gopkg.in/yaml.v3"
)

// Config is the top-level configuration.
type Config struct {
	Agents         map[string]AgentDef             `yaml:"agents,omitempty"`
	Contexts       map[string]Context              `yaml:"contexts,omitempty"`
	DefaultContext string                          `yaml:"default_context,omitempty"`
	Sandboxes      map[string]SandboxPolicy        `yaml:"sandboxes,omitempty"`
	CustomGuards   map[string]CustomGuard          `yaml:"custom_guards,omitempty"`
	GuardTypes     map[string]GuardType            `yaml:"guard_types,omitempty"`
	Capabilities   map[string]CapabilityDef        `yaml:"capabilities,omitempty"`
	NeverAllow     []string                        `yaml:"never_allow,omitempty"`
	NeverAllowEnv  []string                        `yaml:"never_allow_env,omitempty"`
	ScrubEnv       []string                        `yaml:"scrub_env,omitempty"` // extra names for internal/envscrub
	Plugins        PluginMap                       `yaml:"plugins,omitempty"`
	MCPServers     MCPServerMap                    `yaml:"mcp_servers,omitempty"`
	Hooks          HooksMap                        `yaml:"hooks,omitempty"`
	Preferences    *Preferences                    `yaml:"preferences,omitempty"`
	Mux            map[string]MuxIntegrationConfig `yaml:"mux,omitempty"`
	Statusline     *StatuslineConfig               `yaml:"statusline,omitempty"`
	Usage          *UsageConfig                    `yaml:"usage,omitempty"`

	// --- Project override (populated by loader, not from YAML) ---
	// Holds .aide.yaml data to be merged on top of the matched context at
	// resolution time. Not serialized to YAML.
	// ProjectOverride is the merge of ProjectLayers; the trust gate
	// re-merges it from the layers it keeps.
	ProjectOverride   *ProjectOverride `yaml:"-"`
	ProjectConfigPath string           `yaml:"-"` // nearest .aide.yaml (local, else inherited), if found
	// ProjectLayers are the .aide.yaml files that apply, inherited
	// (a linked worktree's main checkout) first, then local.
	ProjectLayers []ProjectLayer `yaml:"-"`
	// ProjectConfigErr is set when a linked worktree's main checkout
	// cannot be read (ErrMainCheckoutUnavailable). The trust gate
	// reports it; launches stop unless project config is ignored.
	ProjectConfigErr error `yaml:"-"`
	// ProjectConfigWarnings explain project files that were left out:
	// a checkout not registered with the repository it names (see
	// ProjectDiscovery.Warning), or a file whose relative paths have
	// no determinable anchor.
	ProjectConfigWarnings []string `yaml:"-"`

	// ProfileSchema is true when the file declared profiles: /
	// default_profile: rather than the legacy contexts: /
	// default_context:. Both load into Contexts/DefaultContext;
	// MarshalYAML writes the schema the file was loaded in, so saves
	// never convert a file implicitly.
	ProfileSchema bool `yaml:"-"`

	// LegacyMonolithic is true when config.yaml was loaded from disk and
	// still contains inline profiles/contexts, sandbox settings, or
	// provisioning settings (or uses the legacy contexts: schema).
	// WriteConfig refuses LegacyMonolithic configs until migrated.
	LegacyMonolithic bool `yaml:"-"`

	// LegacyRenames records, per profile, harness then old name to the
	// gateway that now serves it after ConvertLegacyGateways. Derived
	// at load, never serialized.
	LegacyRenames map[string]map[string]map[string]string `yaml:"-"`

	// NeedsGatewayMigration is true when a profile still has a legacy
	// gateway (base_url:), which Load translates in memory only.
	// WriteConfigTo refuses such a config until gatewaymigrate.Apply
	// has rewritten it.
	NeedsGatewayMigration bool `yaml:"-"`

	// SynthesizedDefault is true when cfg.Contexts["default"] was synthesized
	// in memory during Load because profiles/default.yaml did not exist on disk.
	SynthesizedDefault bool `yaml:"-"`

	// SynthesizedDefaultAgent records the fallback agent assigned when
	// SynthesizedDefault was set during Load.
	SynthesizedDefaultAgent string `yaml:"-"`

	// SynthesizedDefaultContext is true when cfg.DefaultContext was defaulted to
	// "default" in memory during Load because default_profile was unset on disk.
	SynthesizedDefaultContext bool `yaml:"-"`

	// loadErr is set on the FailedLoad placeholder; writers refuse it.
	loadErr error
}

// CapabilityDef defines a reusable capability that grants filesystem and
// environment access. Capabilities can extend a single parent or combine
// multiple peers, and declare readable/writable/deny path lists plus
// environment variable allow-lists.
type CapabilityDef struct {
	Extends     string   `yaml:"extends,omitempty"`
	Combines    []string `yaml:"combines,omitempty"`
	Description string   `yaml:"description,omitempty"`
	Readable    []string `yaml:"readable,omitempty"`
	Writable    []string `yaml:"writable,omitempty"`
	Deny        []string `yaml:"deny,omitempty"`
	EnvAllow    []string `yaml:"env_allow,omitempty"`
	Allow       []string `yaml:"allow,omitempty"`
	// Ports is a capability-specific port list. Currently consumed only by
	// the ssh capability (capabilities.ssh.ports: [22, 2222]) where it is
	// unioned with auto-detected channels. Other capabilities ignore it.
	Ports []int `yaml:"ports,omitempty"`
}

// AgentDef defines an agent binary. Agents carry no env or secrets (DD-5).
type AgentDef struct {
	Binary string `yaml:"binary"`
	Icon   string `yaml:"icon,omitempty"`
}

// Context holds everything needed to launch an agent in a specific environment.
// Env, secrets, and MCP selection live here, not on the agent (DD-5).
type Context struct {
	Match  []MatchRule       `yaml:"match,omitempty"`
	Agent  string            `yaml:"agent"`
	Icon   string            `yaml:"icon,omitempty"`
	Secret string            `yaml:"secret,omitempty"`
	Env    map[string]string `yaml:"env,omitempty"`
	// Profile selects a per-context agent config directory. When set,
	// the agent driver injects its env var (CLAUDE_CONFIG_DIR for
	// claude, GEMINI_HOME for gemini, etc.) pointing at
	// ~/.<agent>-<profile> (or ProfileDir when supplied).
	Profile    string `yaml:"profile,omitempty"`
	ProfileDir string `yaml:"profile_dir,omitempty"`
	// ConfigDirs pins the config dir for individual harnesses, keyed by
	// canonical harness name; it wins over ProfileDir for that harness.
	// See NativeConfigDir for the resolution order.
	ConfigDirs map[string]string `yaml:"config_dirs,omitempty"`
	// Credentials are the profile's plain credential bindings;
	// DefaultCredentials names the ones a launch injects when nothing
	// else selects. See credentials.go.
	Credentials        map[string]CredentialBinding `yaml:"credentials,omitempty"`
	DefaultCredentials []string                     `yaml:"default_credentials,omitempty"`
	// Gateways are custom LLM gateways; each injects through a
	// credential binding of the same name synthesized at load time
	// (see gateway.go), never written back as credentials:.
	Gateways map[string]GatewayConfig `yaml:"gateways,omitempty"`
	// GatewayChoice is the gateway each harness uses: "<gw>", "none",
	// or absent for unset.
	GatewayChoice map[string]string `yaml:"gateway_choice,omitempty"`
	// ConvertedGateways is Gateways in the one-API-per-gateway form,
	// derived at load and never serialized.
	ConvertedGateways map[string]GatewayConfig `yaml:"-"`
	// DerivedChoice is the choice per harness that the legacy default
	// rules make, ConvertedCredentials and ConvertedEnv the credentials:
	// names and env: keys that became gateways. All derived at load by
	// ConvertLegacy and never serialized (see Residual).
	DerivedChoice        map[string]string `yaml:"-"`
	ConvertedCredentials []string          `yaml:"-"`
	ConvertedEnv         []string          `yaml:"-"`
	// MovedCredentials are env: provider keys no gateway can carry
	// (gemini, a key with no preset) that become credentials: entries,
	// selected by default, so they keep being injected.
	MovedCredentials []LegacyCredential `yaml:"-"`
	// MCPServers retains the v1 list-of-names form for the per-context
	// selection of which MCP servers (declared at the top level) are
	// enabled in this context. The v2 ContextOverride[MCPServer]
	// delta form is captured by MCPServersOverride; one of the two is
	// non-empty depending on how the user wrote the YAML.
	MCPServers         []string                    `yaml:"-"`
	MCPServersOverride *ContextOverride[MCPServer] `yaml:"-"`
	Sandbox            *SandboxRef                 `yaml:"sandbox,omitempty"`
	Yolo               *bool                       `yaml:"yolo,omitempty"`
	Capabilities       []string                    `yaml:"capabilities,omitempty"`
	// Plugins is populated by UnmarshalYAML when the per-context
	// `plugins:` value is a mapping (v2 delta form). The yaml tag is
	// "-" because UnmarshalYAML handles it directly.
	Plugins *ContextOverride[PluginEntry] `yaml:"-"`
	// Hooks is populated by UnmarshalYAML when the per-context
	// `hooks:` value is a mapping (v2 delta form). The yaml tag is
	// "-" because UnmarshalYAML handles it directly.
	Hooks *HooksOverride `yaml:"-"`
	// IgnoredDefaultConfigDir is true when config_dir_name, config_dir,
	// config_dirs, profile, profile_dir, or harness config-dir redirect
	// env vars were stripped from the built-in "default" profile.
	IgnoredDefaultConfigDir bool `yaml:"-"`

	// Name is the profile's own name, set at load; gateway writers use it
	// to refuse a native dir shared with other profiles.
	Name string `yaml:"-"`
	// IsolatedEnv lists the env: dir variables isolateNativeDirs removed
	// from a named profile that pinned a native dir; migration writes that.
	IsolatedEnv []string `yaml:"-"`
}

// MarshalYAML emits the Context with mcp_servers/plugins serialized
// from whichever shape is populated (legacy list, v2 override, etc.).
func (c Context) MarshalYAML() (interface{}, error) {
	out := map[string]interface{}{}
	if len(c.Match) > 0 {
		out["match"] = c.Match
	}
	if c.Agent != "" {
		out["agent"] = c.Agent
	}
	if c.Icon != "" {
		out["icon"] = c.Icon
	}
	if c.Secret != "" {
		out["secret"] = c.Secret
	}
	if len(c.Env) > 0 {
		out["env"] = c.Env
	}
	if c.Profile != "" {
		out["profile"] = c.Profile
	}
	if c.ProfileDir != "" {
		out["profile_dir"] = c.ProfileDir
	}
	if len(c.ConfigDirs) > 0 {
		out["config_dirs"] = c.ConfigDirs
	}
	if len(c.Credentials) > 0 {
		out["credentials"] = c.Credentials
	}
	if len(c.DefaultCredentials) > 0 {
		out["default_credentials"] = c.DefaultCredentials
	}
	if len(c.Gateways) > 0 {
		out["gateways"] = c.Gateways
	}
	if len(c.GatewayChoice) > 0 {
		out["gateway_choice"] = c.GatewayChoice
	}
	if c.Sandbox != nil {
		out["sandbox"] = c.Sandbox
	}
	if c.Yolo != nil {
		out["yolo"] = c.Yolo
	}
	if len(c.Capabilities) > 0 {
		out["capabilities"] = c.Capabilities
	}
	if len(c.MCPServers) > 0 {
		out["mcp_servers"] = c.MCPServers
	} else if c.MCPServersOverride != nil {
		out["mcp_servers"] = c.MCPServersOverride
	}
	if c.Plugins != nil {
		out["plugins"] = c.Plugins
	}
	if c.Hooks != nil {
		out["hooks"] = c.Hooks
	}
	return out, nil
}

// UnmarshalYAML decodes a Context, routing the polymorphic
// `mcp_servers:` field into either MCPServers (legacy list-of-names)
// or MCPServersOverride (v2 delta block). Same for `plugins:` — the
// generic ContextOverride[PluginEntry] handles the v2 mapping form;
// the legacy `[]string` selection list is captured in PluginsList.
func (c *Context) UnmarshalYAML(node *yaml.Node) error {
	// plain decodes every statically typed field; the polymorphic
	// fields are tagged yaml:"-" on Context and decoded from r below.
	type plain Context
	if err := node.Decode((*plain)(c)); err != nil {
		return err
	}
	var r struct {
		MCPServers yaml.Node `yaml:"mcp_servers,omitempty"`
		Plugins    yaml.Node `yaml:"plugins,omitempty"`
		Hooks      yaml.Node `yaml:"hooks,omitempty"`
	}
	if err := node.Decode(&r); err != nil {
		return err
	}

	switch r.MCPServers.Kind {
	case 0:
		// absent
	case yaml.SequenceNode:
		if err := r.MCPServers.Decode(&c.MCPServers); err != nil {
			return fmt.Errorf("context.mcp_servers: %w", err)
		}
	case yaml.MappingNode:
		var ov ContextOverride[MCPServer]
		if err := r.MCPServers.Decode(&ov); err != nil {
			return fmt.Errorf("context.mcp_servers: %w", err)
		}
		c.MCPServersOverride = &ov
	default:
		return fmt.Errorf("context.mcp_servers: unsupported YAML kind %v", r.MCPServers.Kind)
	}

	switch r.Plugins.Kind {
	case 0:
		// absent
	case yaml.MappingNode:
		var ov ContextOverride[PluginEntry]
		if err := r.Plugins.Decode(&ov); err != nil {
			return fmt.Errorf("context.plugins: %w", err)
		}
		c.Plugins = &ov
	case yaml.SequenceNode:
		// Legacy: list-of-names selection. v2 stub — store in Capabilities-like
		// slice? We currently don't expose this on Context; tolerate by
		// dropping the list form silently. ResolveDesired in Task 9
		// reconstructs the desired set from the polymorphic top-level.
	default:
		return fmt.Errorf("context.plugins: unsupported YAML kind %v", r.Plugins.Kind)
	}

	switch r.Hooks.Kind {
	case 0:
		// absent
	case yaml.MappingNode:
		var ov HooksOverride
		if err := r.Hooks.Decode(&ov); err != nil {
			return fmt.Errorf("context.hooks: %w", err)
		}
		c.Hooks = &ov
	default:
		return fmt.Errorf("context.hooks: unsupported YAML kind %v", r.Hooks.Kind)
	}
	return nil
}

// ContextOverride captures a per-context delta over a top-level map.
// The type parameter T is the value type of the map (PluginEntry for
// plugins, MCPServer for mcp_servers). Exactly one of {Only, Exclude+Extra}
// patterns produces the resolved set; see internal/provision/desired.go
// for the composition logic.
type ContextOverride[T any] struct {
	// Only, if non-empty, replaces the inherited default set entirely.
	// Path syntax: `repo` (marketplace key) or `name` (other entry key)
	// or `repo/plugin` (entry-and-subentry).
	Only []string `yaml:"only,omitempty"`
	// Exclude removes paths from the inherited (or Only-replaced) set.
	// Same path syntax as Only.
	Exclude []string `yaml:"exclude,omitempty"`
	// Extra adds entries on top of the resolved set. Same shape as the
	// top-level map of T (e.g. map[string]PluginEntry for plugins).
	Extra map[string]T `yaml:"extra,omitempty"`
}

// MatchRule is a single rule in a context's match list.
// Exactly one of Remote or Path should be set per rule.
type MatchRule struct {
	Remote     string `yaml:"remote,omitempty"`
	Path       string `yaml:"path,omitempty"`
	RemoteName string `yaml:"remote_name,omitempty"` // defaults to "origin"
}

// MCPServerMap is the polymorphic top-level mcp_servers map. It
// decodes both the v2 mapping form and the legacy minimal-format
// list-of-names form (the latter is stashed on Config.MCPServerMinimal
// by the parent decoder so existing normalizeMinimal callers keep
// working until that path is rewritten).
type MCPServerMap map[string]MCPServer

// UnmarshalYAML decodes either a mapping or a sequence. Sequence form
// returns a sentinel map with a single empty-key entry whose source
// node is the original sequence; Config.UnmarshalYAML re-routes that
// into MCPServerMinimal. The simpler approach: detect sequence at the
// Config level. (Implemented in Config.UnmarshalYAML below.)
func (m *MCPServerMap) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.MappingNode:
		out := MCPServerMap{}
		for i := 0; i+1 < len(node.Content); i += 2 {
			key := node.Content[i].Value
			var srv MCPServer
			if err := node.Content[i+1].Decode(&srv); err != nil {
				return fmt.Errorf("mcp_servers[%q]: %w", key, err)
			}
			out[key] = srv
		}
		*m = out
		return nil
	case yaml.SequenceNode:
		// Minimal-format list of names; values must be stored
		// elsewhere. Decode names into a placeholder map with empty
		// MCPServer values so callers can re-route via the keys.
		out := MCPServerMap{}
		for _, c := range node.Content {
			out[c.Value] = MCPServer{}
		}
		*m = out
		return nil
	default:
		return fmt.Errorf("mcp_servers: expected mapping or sequence, got %v", node.Kind)
	}
}

// MCPServer defines a single MCP server.
type MCPServer struct {
	Command string            `yaml:"command,omitempty"`
	URL     string            `yaml:"url,omitempty"`
	Args    []string          `yaml:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty"`
}

// PluginShape enumerates the value-shape categories for entries in the
// top-level `plugins:` block. Each entry has exactly one shape, picked
// at YAML-decode time from the value's type.
type PluginShape int

const (
	// PluginShapeMarketplace indicates a value that is a YAML sequence
	// of plugin names; the key is interpreted as a repo path
	// (owner/repo or full URL).
	PluginShapeMarketplace PluginShape = iota
	// PluginShapeURLDirect indicates a value that is a string install
	// reference; the key is a plugin name chosen by the user for
	// readability.
	PluginShapeURLDirect
	// PluginShapeDeclareOnly indicates a null value. The key is a
	// repo path for marketplace agents; signals "ensure marketplace
	// cached, install nothing from it."
	PluginShapeDeclareOnly
)

// String returns the lowercase shape name used in validation messages.
func (s PluginShape) String() string {
	switch s {
	case PluginShapeMarketplace:
		return "marketplace"
	case PluginShapeURLDirect:
		return "url-direct"
	case PluginShapeDeclareOnly:
		return "declare-only"
	default:
		return "unknown"
	}
}

// PluginEntry is one entry in the polymorphic top-level `plugins:`
// block. The Shape determines which of Plugins/Source is populated:
//   - Marketplace: Plugins is set, Source is empty
//   - URLDirect:   Source is set, Plugins is nil
//   - DeclareOnly: both are empty/nil
type PluginEntry struct {
	shape   PluginShape
	Plugins []string // populated only when Shape == Marketplace
	Source  string   // populated only when Shape == URLDirect
}

// Shape returns the entry's resolved shape, set at YAML decode time.
func (p PluginEntry) Shape() PluginShape { return p.shape }

// PluginEntryURLDirect constructs a URL-direct PluginEntry from the
// given install reference. Convenience for callers (e.g. adopt) that
// need to synthesise entries outside the YAML decode path.
func PluginEntryURLDirect(source string) PluginEntry {
	return PluginEntry{shape: PluginShapeURLDirect, Source: source}
}

// PluginEntryMarketplace constructs a marketplace PluginEntry from
// the given plugin list.
func PluginEntryMarketplace(plugins []string) PluginEntry {
	return PluginEntry{shape: PluginShapeMarketplace, Plugins: plugins}
}

// PluginEntryDeclareOnly constructs a declare-only PluginEntry.
func PluginEntryDeclareOnly() PluginEntry {
	return PluginEntry{shape: PluginShapeDeclareOnly}
}

// MarshalYAML emits a PluginEntry in the v2 polymorphic shape that
// round-trips through UnmarshalYAML. List for Marketplace, string for
// URL-direct, null for declare-only.
func (p PluginEntry) MarshalYAML() (interface{}, error) {
	switch p.shape {
	case PluginShapeMarketplace:
		return p.Plugins, nil
	case PluginShapeURLDirect:
		return p.Source, nil
	case PluginShapeDeclareOnly:
		return nil, nil
	}
	return nil, nil
}

// PluginMap is the polymorphic top-level plugins map. It exists as a
// named type so we can implement UnmarshalYAML at map level — yaml.v3
// skips a value-level UnmarshalYAML when the YAML value is null, so
// shape detection for `key: ~` (declare-only) must happen here.
type PluginMap map[string]PluginEntry

// HookEntry is one entry in the normalized hooks map.
type HookEntry struct {
	Name    string `yaml:"name,omitempty"`
	Matcher string `yaml:"matcher,omitempty"`
	Command string `yaml:"command"`
	Timeout int    `yaml:"timeout,omitempty"` // seconds; 0 means use the driver's default
}

// HooksMap maps a normalized event name to its list of HookEntry values.
type HooksMap map[string][]HookEntry

// HooksOverride holds per-context additions and removals over the top-level
// hooks block. Exclude lists event names to suppress; Extra adds entries.
type HooksOverride struct {
	Exclude      []string            `yaml:"exclude,omitempty"`
	ExcludeHooks map[string][]string `yaml:"exclude_hooks,omitempty"`
	Extra        HooksMap            `yaml:"extra,omitempty"`
}

// UnmarshalYAML decodes a mapping node into the polymorphic plugin map.
// Iterates the mapping pairs explicitly so null-valued entries are
// detected (yaml.v3 skips per-value UnmarshalYAML on null values).
func (m *PluginMap) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("plugins: expected a mapping, got %v", node.Kind)
	}
	out := PluginMap{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		keyNode := node.Content[i]
		valNode := node.Content[i+1]
		var entry PluginEntry
		if valNode.Kind == yaml.ScalarNode && (valNode.Tag == "!!null" || valNode.Value == "" || valNode.Value == "~") {
			entry.shape = PluginShapeDeclareOnly
		} else {
			if err := valNode.Decode(&entry); err != nil {
				return fmt.Errorf("plugins[%q]: %w", keyNode.Value, err)
			}
		}
		out[keyNode.Value] = entry
	}
	*m = out
	return nil
}

// UnmarshalYAML implements custom decoding: the value's YAML type
// (sequence / scalar-string / null) determines the entry's shape.
// Key-vs-value-shape consistency is checked by ValidatePlugins after
// decode (so we can produce errors that name the offending key —
// yaml.v3's per-field unmarshaller doesn't carry the key down).
func (p *PluginEntry) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.SequenceNode:
		p.shape = PluginShapeMarketplace
		return node.Decode(&p.Plugins)
	case yaml.ScalarNode:
		if node.Tag == "!!null" || node.Value == "" {
			p.shape = PluginShapeDeclareOnly
			return nil
		}
		p.shape = PluginShapeURLDirect
		return node.Decode(&p.Source)
	case yaml.MappingNode:
		return fmt.Errorf("plugin entry must be a list, string, or null — got mapping (did you mean to add this under `mcp_servers:`?)")
	default:
		return fmt.Errorf("plugin entry has unsupported YAML kind %v", node.Kind)
	}
}

// ValidatePlugins runs v2 schema-level checks:
//   - Marketplace entries (list-valued) have keys shaped like "owner/repo"
//     or a URL; URL-direct entries (string-valued) have keys without "/".
//   - DeclareOnly entries (null-valued) have keys shaped like a repo.
//   - Per-context exclude/only paths resolve to a declared entry
//     (considering extra: additions).
//
// Returns nil on success.
func (c *Config) ValidatePlugins() error {
	for key, entry := range c.Plugins {
		switch entry.Shape() {
		case PluginShapeMarketplace, PluginShapeDeclareOnly:
			if !looksLikeRepo(key) {
				return fmt.Errorf("plugin entry %q has %s shape (list or null value) but its key does not look like a repo path (owner/repo or URL)", key, entry.Shape())
			}
		case PluginShapeURLDirect:
			if strings.Contains(key, "/") {
				return fmt.Errorf("plugin entry %q has URL-direct shape (string value) but its key contains '/' — pick a plain name (the value carries the source)", key)
			}
		}
	}
	for ctxName, ctx := range c.Contexts {
		if ctx.Plugins == nil {
			continue
		}
		merged := mergeKeysForValidation(c.Plugins, ctx.Plugins.Extra)
		paths := append(append([]string{}, ctx.Plugins.Exclude...), ctx.Plugins.Only...)
		for _, path := range paths {
			parts := strings.SplitN(path, "/", 3)
			topKey := parts[0]
			if len(parts) >= 2 && looksLikeRepo(parts[0]+"/"+parts[1]) {
				topKey = parts[0] + "/" + parts[1]
			}
			if _, ok := merged[topKey]; !ok {
				return fmt.Errorf("context %q references unknown plugin path %q (not in top-level plugins or extras)", ctxName, path)
			}
		}
	}
	return nil
}

// ValidateHooks checks that every name listed in a context's
// exclude_hooks resolves to a declared hook name in the merged set
// (top-level hooks + that context's extra hooks) for the given event.
func (c *Config) ValidateHooks() error {
	for ctxName, ctx := range c.Contexts {
		if ctx.Hooks == nil || len(ctx.Hooks.ExcludeHooks) == 0 {
			continue
		}
		for event, names := range ctx.Hooks.ExcludeHooks {
			declared := collectHookNames(c.Hooks[event], ctx.Hooks.Extra[event])
			for _, name := range names {
				if !declared[name] {
					return fmt.Errorf("context %q exclude_hooks[%q]: unknown hook name %q",
						ctxName, event, name)
				}
			}
		}
	}
	return nil
}

// collectHookNames returns the set of non-empty names across two
// slices of HookEntry (top-level entries and per-context extras).
func collectHookNames(top, extra []HookEntry) map[string]bool {
	out := map[string]bool{}
	for _, e := range top {
		if e.Name != "" {
			out[e.Name] = true
		}
	}
	for _, e := range extra {
		if e.Name != "" {
			out[e.Name] = true
		}
	}
	return out
}

// LooksLikeRepo reports whether key is shaped like a repo path that can be
// used as a plugins-map key (owner/repo, github:owner/repo, or a URL).
// Name-only strings (e.g. "rfctl-local") return false.
func LooksLikeRepo(key string) bool {
	return looksLikeRepo(key)
}

func looksLikeRepo(key string) bool {
	if strings.HasPrefix(key, "github:") || strings.HasPrefix(key, "git:") || strings.HasPrefix(key, "https://") || strings.HasPrefix(key, "http://") {
		return true
	}
	return strings.Count(key, "/") >= 1
}

func mergeKeysForValidation(top PluginMap, extras map[string]PluginEntry) map[string]struct{} {
	out := make(map[string]struct{}, len(top)+len(extras))
	for k := range top {
		out[k] = struct{}{}
	}
	for k := range extras {
		out[k] = struct{}{}
	}
	return out
}

// MCPAggregator defines an MCP aggregator (e.g. 1mcp).
type MCPAggregator struct {
	Command string `yaml:"command,omitempty"`
	URL     string `yaml:"url,omitempty"`
}

// NetworkPolicy defines the network access policy for a sandboxed agent.
// It supports both a simple string form (e.g. "outbound") and a structured
// form with port filtering (DD-19).
type NetworkPolicy struct {
	Mode       string `yaml:"mode,omitempty"`
	AllowPorts []int  `yaml:"allow_ports,omitempty"`
	DenyPorts  []int  `yaml:"deny_ports,omitempty"`
}

// UnmarshalYAML handles both `network: outbound` (string) and
// `network: {mode: outbound, allow_ports: [443]}` (map) forms.
func (n *NetworkPolicy) UnmarshalYAML(unmarshal func(interface{}) error) error {
	var s string
	if err := unmarshal(&s); err == nil {
		n.Mode = s
		return nil
	}
	type alias NetworkPolicy
	return unmarshal((*alias)(n))
}

// SandboxOverrides carries external overrides (typically from resolved
// capabilities) to merge into a SandboxPolicy before policy evaluation.
type SandboxOverrides struct {
	Unguard             []string
	ReadableExtra       []string
	WritableExtra       []string
	DeniedExtra         []string
	EnvAllow            []string
	EnableGuard         []string
	Allow               []string
	NetworkMode         string   // "unrestricted" or "" (no override)
	SSHPorts            []int    // ports for the ssh guard, from capabilities.ssh.ports
	AllowedMultiplexers []string // multiplexer names opted-in via capabilities
}

// (SandboxPolicy continues below.)

// SandboxPolicy defines the OS-native sandbox constraints for an agent.
// A nil pointer means "use defaults". The bool variant (sandbox: false)
// is handled during YAML unmarshalling by setting Disabled = true.
type SandboxPolicy struct {
	// Disabled is true when the user writes `sandbox: false`.
	Disabled bool `yaml:"-"`

	Writable        []string       `yaml:"writable,omitempty"`
	Readable        []string       `yaml:"readable,omitempty"`
	Denied          []string       `yaml:"denied,omitempty"`
	WritableExtra   []string       `yaml:"writable_extra,omitempty"`
	ReadableExtra   []string       `yaml:"readable_extra,omitempty"`
	DeniedExtra     []string       `yaml:"denied_extra,omitempty"`
	EnvAllow        []string       `yaml:"env_allow,omitempty"`
	EnvDeny         []string       `yaml:"env_deny,omitempty"`
	Network         *NetworkPolicy `yaml:"network,omitempty"`
	AllowSubprocess *bool          `yaml:"allow_subprocess,omitempty"`
	CleanEnv        *bool          `yaml:"clean_env,omitempty"`

	// Guard configuration
	Guards      []string `yaml:"guards,omitempty"`
	GuardsExtra []string `yaml:"guards_extra,omitempty"`
	Unguard     []string `yaml:"unguard,omitempty"`
	Allow       []string `yaml:"allow,omitempty"`

	// SSHPorts is the resolved port list for the ssh guard, populated from
	// capabilities.ssh.ports (and unioned with auto-detected channels at
	// guard time). Not directly settable in sandbox YAML.
	SSHPorts []int `yaml:"-"`

	// AllowedMultiplexers lists multiplexer names opted-in via capabilities
	// (rex, herdr, tmux, wezterm, zellij, kitty). Not settable in sandbox YAML.
	AllowedMultiplexers []string `yaml:"-"`
}

// UnmarshalYAML handles both `sandbox: false` (bool) and `sandbox: { ... }` (map).
func (s *SandboxPolicy) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Try bool first
	var b bool
	if err := unmarshal(&b); err == nil {
		if !b {
			s.Disabled = true
			return nil
		}
		return fmt.Errorf("sandbox: expected false or a mapping, got true")
	}

	// Otherwise decode as struct (use alias to avoid recursion)
	type alias SandboxPolicy
	return unmarshal((*alias)(s))
}

// SandboxRef references a sandbox configuration. A context uses this to
// point to either a named profile (from Config.Sandboxes), an inline policy,
// or to disable sandboxing entirely.
type SandboxRef struct {
	// Disabled is true when the user writes `sandbox: false`.
	Disabled bool `yaml:"-"`

	// ProfileName references a named profile from Config.Sandboxes.
	// Special values: "default" uses DefaultPolicy, "none" disables sandbox.
	ProfileName string `yaml:"profile,omitempty"`

	// Inline is an inline sandbox policy definition.
	Inline *SandboxPolicy `yaml:"inline,omitempty"`
}

// MarshalYAML flattens the SandboxRef for clean YAML output.
// Inline policies are serialized directly (no "inline:" wrapper).
func (r SandboxRef) MarshalYAML() (interface{}, error) {
	if r.Disabled {
		return false, nil
	}
	if r.ProfileName != "" {
		return map[string]string{"profile": r.ProfileName}, nil
	}
	if r.Inline != nil {
		return r.Inline, nil
	}
	return nil, nil
}

// UnmarshalYAML handles multiple forms:
//   - `sandbox: false` (bool) — disables sandbox
//   - `sandbox: "profile-name"` (string) — references a named profile
//   - `sandbox: { profile: "name" }` — references a named profile via mapping
//   - `sandbox: { writable: [...], network: ... }` — inline policy (SandboxPolicy fields)
func (r *SandboxRef) UnmarshalYAML(unmarshal func(interface{}) error) error {
	// Try bool first
	var b bool
	if err := unmarshal(&b); err == nil {
		if !b {
			r.Disabled = true
			return nil
		}
		return fmt.Errorf("sandbox: expected false, a string, or a mapping, got true")
	}

	// Try string (profile name)
	var str string
	if err := unmarshal(&str); err == nil {
		r.ProfileName = str
		return nil
	}

	// Try as SandboxRef struct first (has "profile" or "inline" keys)
	type alias SandboxRef
	var ref alias
	if err := unmarshal(&ref); err == nil && (ref.ProfileName != "" || ref.Inline != nil) {
		*r = SandboxRef(ref)
		return nil
	}

	// Fall back to treating the entire mapping as an inline SandboxPolicy.
	// This handles the common case: sandbox: { writable: [...], network: outbound }
	var sp SandboxPolicy
	if err := unmarshal(&sp); err != nil {
		return fmt.Errorf("sandbox: cannot decode as ref or inline policy: %w", err)
	}
	r.Inline = &sp
	return nil
}

// CustomGuard defines a user-specified guard in the config file.
type CustomGuard struct {
	Type        string   `yaml:"type,omitempty"`
	Description string   `yaml:"description,omitempty"`
	Paths       []string `yaml:"paths"`
	EnvOverride string   `yaml:"env_override,omitempty"`
	Allowed     []string `yaml:"allowed,omitempty"`
}

// GuardType defines a custom guard type with behavior and description.
type GuardType struct {
	Behavior    string `yaml:"behavior"`
	Description string `yaml:"description"`
}

// ProjectOverride holds per-project override data from .aide.yaml.
// It is NOT stored as a context. Instead, the resolver merges it on top
// of whichever global context matches.
type ProjectOverride struct {
	// Profile references a profile the user config defines, by name.
	// .aide.yaml can never define a profile (see UnmarshalYAML).
	Profile              string            `yaml:"profile,omitempty"`
	Agent                string            `yaml:"agent,omitempty"`
	Env                  map[string]string `yaml:"env,omitempty"`
	MCPServers           []string          `yaml:"mcp_servers,omitempty"`
	Sandbox              *SandboxPolicy    `yaml:"sandbox,omitempty"`
	Preferences          *Preferences      `yaml:"preferences,omitempty"`
	Statusline           *StatuslineConfig `yaml:"statusline,omitempty"`
	Yolo                 *bool             `yaml:"yolo,omitempty"`
	Capabilities         []string          `yaml:"capabilities,omitempty"`
	DisabledCapabilities []string          `yaml:"disabled_capabilities,omitempty"`
	// CapabilityVariants pins specific variants for named capabilities,
	// bypassing the detection/consent flow. Keys must appear in
	// Capabilities (or be activated via --with). Values are variant
	// names declared on the built-in or user-defined capability.
	CapabilityVariants map[string][]string `yaml:"capability_variants,omitempty"`
}

// DefaultPrefixKey is the default leader prefix key for mid-session actions.
const DefaultPrefixKey = "ctrl+b"

// DefaultTUIKey is the default hotkey for opening the mid-session aide modal.
const DefaultTUIKey = "ctrl+]"

// DefaultReloadKey is the default hotkey for triggering a silent hot-reload of
// the running session without opening the modal.
const DefaultReloadKey = "ctrl+\\"

// KeyBindings maps mid-session actions to either single printable ASCII keys
// (relative to Preferences.Prefix) or direct ctrl+<key> chords.
type KeyBindings struct {
	Menu         string `yaml:"menu,omitempty" json:"menu,omitempty"`
	Capabilities string `yaml:"capabilities,omitempty" json:"capabilities,omitempty"`
	Sandbox      string `yaml:"sandbox,omitempty" json:"sandbox,omitempty"`
	Gateway      string `yaml:"gateway,omitempty" json:"gateway,omitempty"`
	Harness      string `yaml:"harness,omitempty" json:"harness,omitempty"`
	Diagnostics  string `yaml:"diagnostics,omitempty" json:"diagnostics,omitempty"`
	Info         string `yaml:"info,omitempty" json:"info,omitempty"`
	Reload       string `yaml:"reload,omitempty" json:"reload,omitempty"`
	Config       string `yaml:"config,omitempty" json:"config,omitempty"`
}

// DefaultKeyBindings returns the default mid-session action bindings.
func DefaultKeyBindings() KeyBindings {
	return KeyBindings{
		Menu:         "m",
		Capabilities: "c",
		Sandbox:      "s",
		Gateway:      "g",
		Harness:      "h",
		Diagnostics:  "d",
		Info:         "i",
		Reload:       "r",
		Config:       "u",
	}
}

// MuxIntegrationConfig configures integration behavior for a single terminal
// multiplexer under top-level `mux.<name>`.
type MuxIntegrationConfig struct {
	Enabled *bool       `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Resume  *bool       `yaml:"resume,omitempty" json:"resume,omitempty"`
	Actions *bool       `yaml:"actions,omitempty" json:"actions,omitempty"`
	Prefix  string      `yaml:"prefix,omitempty" json:"prefix,omitempty"`
	Keys    KeyBindings `yaml:"keys,omitempty" json:"keys,omitempty"`
}

// ActionBinding is a parsed mid-session action key binding.
type ActionBinding struct {
	Key           byte
	IsDirectChord bool
}

// HarnessSwitchTransfer and HarnessSwitchFresh are the valid values for
// Preferences.HarnessSwitch.
const (
	HarnessSwitchTransfer = "transfer"
	HarnessSwitchFresh    = "fresh"
)

// ShowInfoMode controls when the launch summary HUD/banner is displayed.
type ShowInfoMode string

// Valid ShowInfoMode values controlling pre-spawn launch HUD visibility.
const (
	ShowInfoAlways   ShowInfoMode = "always"
	ShowInfoWarnings ShowInfoMode = "warnings"
	ShowInfoOff      ShowInfoMode = "off"
)

// ShowInfoModePtr returns a pointer to m.
func ShowInfoModePtr(m ShowInfoMode) *ShowInfoMode { return &m }

// ShowInfoBool converts a legacy bool show_info setting to *ShowInfoMode.
func ShowInfoBool(b bool) *ShowInfoMode {
	if b {
		return ShowInfoModePtr(ShowInfoAlways)
	}
	return ShowInfoModePtr(ShowInfoOff)
}

func parseShowInfoMode(raw string) (ShowInfoMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ShowInfoAlways):
		return ShowInfoAlways, nil
	case string(ShowInfoWarnings):
		return ShowInfoWarnings, nil
	case string(ShowInfoOff):
		return ShowInfoOff, nil
	default:
		return "", fmt.Errorf("invalid preferences.show_info %q (expected boolean or \"always\", \"warnings\", or \"off\")", raw)
	}
}

// EffectiveMode resolves nil or empty ShowInfoMode to ShowInfoAlways.
func (m *ShowInfoMode) EffectiveMode() ShowInfoMode {
	if m == nil {
		return ShowInfoAlways
	}
	s := strings.ToLower(strings.TrimSpace(string(*m)))
	if s == "" {
		return ShowInfoAlways
	}
	if parsed, err := parseShowInfoMode(s); err == nil {
		return parsed
	}
	return *m
}

// Enabled reports whether startup info display is not off.
func (m *ShowInfoMode) Enabled() bool {
	return m.EffectiveMode() != ShowInfoOff
}

// UnmarshalYAML accepts boolean true/false or string "always"|"warnings"|"off".
func (m *ShowInfoMode) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("invalid preferences.show_info: expected boolean or \"always\", \"warnings\", or \"off\"")
	}
	if node.Tag == "!!null" {
		*m = ""
		return nil
	}
	if node.Tag == "!!bool" {
		var b bool
		if err := node.Decode(&b); err != nil {
			return err
		}
		if b {
			*m = ShowInfoAlways
		} else {
			*m = ShowInfoOff
		}
		return nil
	}
	if node.Tag != "" && node.Tag != "!!str" {
		return fmt.Errorf("invalid preferences.show_info %q: expected boolean or \"always\", \"warnings\", or \"off\"", node.Value)
	}
	var s string
	if err := node.Decode(&s); err != nil {
		return err
	}
	parsed, err := parseShowInfoMode(s)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// MarshalYAML serializes ShowInfoMode as a canonical YAML string.
func (m ShowInfoMode) MarshalYAML() (any, error) {
	return string(m), nil
}

// UnmarshalJSON accepts JSON true/false or string "always"|"warnings"|"off".
func (m *ShowInfoMode) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "null" {
		*m = ""
		return nil
	}
	var b bool
	if err := json.Unmarshal(data, &b); err == nil {
		if b {
			*m = ShowInfoAlways
		} else {
			*m = ShowInfoOff
		}
		return nil
	}
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		parsed, err := parseShowInfoMode(s)
		if err != nil {
			return err
		}
		*m = parsed
		return nil
	}
	return fmt.Errorf("invalid preferences.show_info %s: expected boolean or \"always\", \"warnings\", or \"off\"", trimmed)
}

// MarshalJSON serializes ShowInfoMode as a JSON string.
func (m ShowInfoMode) MarshalJSON() ([]byte, error) {
	return json.Marshal(string(m))
}

// Preferences holds global display/behavior settings.
type Preferences struct {
	ShowInfo      *ShowInfoMode `yaml:"show_info,omitempty"`
	InfoStyle     string        `yaml:"info_style,omitempty"`
	InfoDetail    string        `yaml:"info_detail,omitempty"`
	Yolo          *bool         `yaml:"yolo,omitempty"`
	PromptGateway *bool         `yaml:"prompt_gateway,omitempty"`
	Prefix        string        `yaml:"prefix,omitempty"`
	Bindings      *KeyBindings  `yaml:"bindings,omitempty"`
	TUIKey        string        `yaml:"tui_key,omitempty"`
	ReloadKey     string        `yaml:"reload_key,omitempty"`
	HarnessSwitch string        `yaml:"harness_switch,omitempty"`
}

// ParsePrefixKey parses a leader prefix specification (e.g. "ctrl+b").
// Empty string or "none" (case-insensitive) disables the prefix and returns (0, false, nil).
func ParsePrefixKey(raw string) (byte, bool, error) {
	if raw == "" || strings.EqualFold(raw, "none") {
		return 0, false, nil
	}
	b, err := parseCtrlKey(raw, "preferences.prefix", DefaultPrefixKey)
	if err != nil {
		return 0, false, err
	}
	return b, true, nil
}

// ParseActionBinding parses a single binding value into either a single printable
// ASCII byte (normalized lowercase) or a direct ctrl+<key> modifier chord.
func ParseActionBinding(raw, fieldName string) (ActionBinding, error) {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return ActionBinding{}, fmt.Errorf("invalid %s %q: expected single printable ASCII character or ctrl+<key>", fieldName, raw)
	}
	if len(raw) >= len("ctrl+") && isCtrlPrefix(raw[:len("ctrl+")]) {
		b, err := parseCtrlKey(raw, fieldName, "ctrl+p")
		if err != nil {
			return ActionBinding{}, err
		}
		return ActionBinding{Key: b, IsDirectChord: true}, nil
	}
	if len(raw) != 1 || raw[0] < 0x21 || raw[0] > 0x7E {
		return ActionBinding{}, fmt.Errorf("invalid %s %q: expected single printable ASCII character or ctrl+<key>", fieldName, raw)
	}
	ch := raw[0]
	if ch >= 'A' && ch <= 'Z' {
		ch += 'a' - 'A'
	}
	return ActionBinding{Key: ch, IsDirectChord: false}, nil
}

// ParseTUIKey parses a hotkey specification (e.g. "ctrl+]", "ctrl+k") into
// its single-byte ASCII control character (0x01–0x1F).
//
// Validation matches the JSON Schema pattern ^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])$
// strictly: no surrounding whitespace and single ASCII byte after "ctrl+".
func ParseTUIKey(raw string) (byte, error) {
	return parseCtrlKey(raw, "preferences.tui_key", DefaultTUIKey)
}

// ParseReloadKey parses a silent-reload hotkey specification into a 1- or 2-byte
// sequence. Supported forms are a single control key (e.g. "ctrl+\\") or a
// 2-key chord (e.g. "ctrl+]>r", "ctrl+a>ctrl+r").
//
// Validation matches the JSON Schema pattern
// ^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])(>([Cc][Tt][Rr][Ll]\+)?([A-Za-z\[\\\]\^_]))?$
// strictly: no surrounding whitespace.
func ParseReloadKey(raw string) ([]byte, error) {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return nil, fmt.Errorf("invalid preferences.reload_key %q: expected ctrl+<key> or ctrl+<key>><key> (e.g. %q)", raw, DefaultReloadKey)
	}
	firstRaw, secondRaw, hasChord := strings.Cut(raw, ">")
	if !hasChord {
		first, err := parseCtrlKey(raw, "preferences.reload_key", DefaultReloadKey)
		if err != nil {
			return nil, err
		}
		return []byte{first}, nil
	}
	first, err := parseCtrlKey(firstRaw, "preferences.reload_key", DefaultReloadKey)
	if err != nil {
		return nil, err
	}
	if secondRaw == "" || secondRaw != strings.TrimSpace(secondRaw) {
		return nil, fmt.Errorf("invalid preferences.reload_key %q: expected ctrl+<key>><key> (e.g. %q)", raw, DefaultReloadKey)
	}
	if len(secondRaw) >= len("ctrl+") && isCtrlPrefix(secondRaw[:len("ctrl+")]) {
		second, err := parseCtrlKey(secondRaw, "preferences.reload_key", DefaultReloadKey)
		if err != nil {
			return nil, fmt.Errorf("invalid preferences.reload_key %q: invalid second key %q (e.g. %q)", raw, secondRaw, DefaultReloadKey)
		}
		return []byte{first, second}, nil
	}
	if len(secondRaw) != 1 {
		return nil, fmt.Errorf("invalid preferences.reload_key %q: invalid second key %q (e.g. %q)", raw, secondRaw, DefaultReloadKey)
	}
	second, ok := normalizePlainHotkeyByte(secondRaw[0])
	if !ok {
		return nil, fmt.Errorf("invalid preferences.reload_key %q: unsupported second key %q (e.g. %q)", raw, secondRaw, DefaultReloadKey)
	}
	return []byte{first, second}, nil
}

func parseCtrlKey(raw, fieldName, example string) (byte, error) {
	if raw == "" || raw != strings.TrimSpace(raw) {
		return 0, fmt.Errorf("invalid %s %q: expected ctrl+<key> (e.g. %q)", fieldName, raw, example)
	}
	const prefixLen = len("ctrl+")
	if len(raw) < prefixLen+1 || !isCtrlPrefix(raw[:prefixLen]) {
		return 0, fmt.Errorf("invalid %s %q: expected ctrl+<key> (e.g. %q)", fieldName, raw, example)
	}
	rest := raw[prefixLen:]
	if len(rest) != 1 || rest[0] > 0x7F {
		return 0, fmt.Errorf("invalid %s %q: expected ctrl+<key> (e.g. %q)", fieldName, raw, example)
	}
	ch, ok := normalizePlainHotkeyByte(rest[0])
	if !ok {
		return 0, fmt.Errorf("invalid %s %q: unsupported control key %q (e.g. %q)", fieldName, raw, rest, example)
	}
	if ch >= 'a' && ch <= 'z' {
		return ch - 'a' + 1, nil
	}
	return ch - '@', nil
}

func normalizePlainHotkeyByte(ch byte) (byte, bool) {
	if ch >= 'A' && ch <= 'Z' {
		ch += 'a' - 'A'
	}
	if (ch >= 'a' && ch <= 'z') || ch == '[' || ch == '\\' || ch == ']' || ch == '^' || ch == '_' {
		return ch, true
	}
	return 0, false
}

func isCtrlPrefix(prefix string) bool {
	return len(prefix) == 5 &&
		(prefix[0] == 'c' || prefix[0] == 'C') &&
		(prefix[1] == 't' || prefix[1] == 'T') &&
		(prefix[2] == 'r' || prefix[2] == 'R') &&
		(prefix[3] == 'l' || prefix[3] == 'L') &&
		prefix[4] == '+'
}

// Validate checks that any configured preference fields are syntactically valid.
func (p *Preferences) Validate() error {
	if p == nil {
		return nil
	}
	if p.ShowInfo != nil && *p.ShowInfo != "" {
		if _, err := parseShowInfoMode(string(*p.ShowInfo)); err != nil {
			return err
		}
	}
	var prefixByte byte
	var hasPrefix bool
	if p.Prefix != "" {
		b, ok, err := ParsePrefixKey(p.Prefix)
		if err != nil {
			return err
		}
		prefixByte = b
		hasPrefix = ok
	}
	if p.Bindings != nil {
		fields := []struct {
			name string
			val  string
		}{
			{"menu", p.Bindings.Menu},
			{"capabilities", p.Bindings.Capabilities},
			{"sandbox", p.Bindings.Sandbox},
			{"gateway", p.Bindings.Gateway},
			{"harness", p.Bindings.Harness},
			{"diagnostics", p.Bindings.Diagnostics},
			{"info", p.Bindings.Info},
			{"reload", p.Bindings.Reload},
			{"config", p.Bindings.Config},
		}
		seen := make(map[ActionBinding]string, len(fields))
		for _, f := range fields {
			if f.val == "" {
				continue
			}
			b, err := ParseActionBinding(f.val, "preferences.bindings."+f.name)
			if err != nil {
				return err
			}
			if prev, dup := seen[b]; dup {
				return fmt.Errorf("invalid preferences.bindings.%s %q: duplicates preferences.bindings.%s", f.name, f.val, prev)
			}
			seen[b] = f.name
			if b.IsDirectChord && hasPrefix && b.Key == prefixByte {
				return fmt.Errorf("invalid preferences.bindings.%s %q: cannot match preferences.prefix %q", f.name, f.val, p.Prefix)
			}
		}
	}
	var tuiByte byte
	var hasTUI bool
	if p.TUIKey != "" {
		b, err := ParseTUIKey(p.TUIKey)
		if err != nil {
			return err
		}
		tuiByte = b
		hasTUI = true
	}
	if p.ReloadKey != "" {
		seq, err := ParseReloadKey(p.ReloadKey)
		if err != nil {
			return err
		}
		if hasTUI && len(seq) == 1 && seq[0] == tuiByte {
			return fmt.Errorf("invalid preferences.reload_key %q: cannot match preferences.tui_key %q", p.ReloadKey, p.TUIKey)
		}
	}
	switch p.HarnessSwitch {
	case "", HarnessSwitchTransfer, HarnessSwitchFresh:
	default:
		return fmt.Errorf("invalid preferences.harness_switch %q (expected %q or %q)", p.HarnessSwitch, HarnessSwitchTransfer, HarnessSwitchFresh)
	}
	return nil
}

var knownMuxNames = []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"}

// ValidateMuxKeyToken rejects mux prefix or key values that contain control
// characters, whitespace, quotes, '#', or ';'.
func ValidateMuxKeyToken(field, val string) error {
	for _, r := range val {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) || r == '"' || r == '\'' || r == '#' || r == ';' {
			return fmt.Errorf("invalid %s %q: contains forbidden character %q", field, val, r)
		}
	}
	return nil
}

// ValidateMux checks that top-level mux entries use known multiplexer names
// and that configured prefixes and key tokens do not contain surrounding
// whitespace or forbidden syntax characters.
func (c *Config) ValidateMux() error {
	for _, name := range slices.Sorted(maps.Keys(c.Mux)) {
		if !slices.Contains(knownMuxNames, name) {
			return fmt.Errorf("unknown mux %q (expected one of: %s)", name, strings.Join(knownMuxNames, ", "))
		}
		m := c.Mux[name]
		if m.Prefix != strings.TrimSpace(m.Prefix) {
			return fmt.Errorf("invalid mux.%s.prefix %q: must not have surrounding whitespace", name, m.Prefix)
		}
		if err := ValidateMuxKeyToken("mux."+name+".prefix", m.Prefix); err != nil {
			return err
		}
		for _, kv := range []struct {
			field string
			val   string
		}{
			{"menu", m.Keys.Menu},
			{"capabilities", m.Keys.Capabilities},
			{"sandbox", m.Keys.Sandbox},
			{"gateway", m.Keys.Gateway},
			{"harness", m.Keys.Harness},
			{"diagnostics", m.Keys.Diagnostics},
			{"info", m.Keys.Info},
			{"reload", m.Keys.Reload},
			{"config", m.Keys.Config},
		} {
			if err := ValidateMuxKeyToken("mux."+name+".keys."+kv.field, kv.val); err != nil {
				return err
			}
		}
	}
	return nil
}

// ValidatePreferences validates global and project-override preferences.
func (c *Config) ValidatePreferences() error {
	if err := c.Preferences.Validate(); err != nil {
		return err
	}
	if c.ProjectOverride != nil {
		if err := c.ProjectOverride.Preferences.Validate(); err != nil {
			return err
		}
	}
	return nil
}

// DefaultUsageRefreshInterval is the default cadence for background usage cache refreshes.
const (
	DefaultUsageRefreshInterval = 5 * time.Minute
	minUsageRefreshInterval     = 30 * time.Second
)

// UsageConfig holds usage reporting and background cache refresh settings.
type UsageConfig struct {
	RefreshInterval string `yaml:"refresh_interval,omitempty"`
}

func parseUsageRefreshInterval(raw string) (time.Duration, bool, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultUsageRefreshInterval, true, nil
	}
	if strings.EqualFold(s, "off") || s == "0" {
		return 0, false, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, false, fmt.Errorf("invalid usage.refresh_interval %q: expected Go duration >= 30s, \"0\", or \"off\": %w", raw, err)
	}
	if d < 0 {
		return 0, false, fmt.Errorf("invalid usage.refresh_interval %q: must not be negative", raw)
	}
	if d == 0 {
		return 0, false, nil
	}
	if d < minUsageRefreshInterval {
		return 0, false, fmt.Errorf("invalid usage.refresh_interval %q: must be at least %s (or \"0\"/\"off\" to disable)", raw, minUsageRefreshInterval)
	}
	return d, true, nil
}

// ValidateUsage validates global usage configuration.
func (c *Config) ValidateUsage() error {
	if c == nil || c.Usage == nil {
		return nil
	}
	_, _, err := parseUsageRefreshInterval(c.Usage.RefreshInterval)
	return err
}

// UsageRefreshInterval returns the configured background usage refresh cadence
// and whether background refreshing is enabled. Never returns (0, true).
func (c *Config) UsageRefreshInterval() (time.Duration, bool) {
	if c == nil || c.Usage == nil {
		return DefaultUsageRefreshInterval, true
	}
	d, enabled, err := parseUsageRefreshInterval(c.Usage.RefreshInterval)
	if err != nil {
		return DefaultUsageRefreshInterval, true
	}
	return d, enabled
}

func mergeKeyBindings(base, top *KeyBindings) *KeyBindings {
	if base == nil && top == nil {
		return nil
	}
	var out KeyBindings
	for _, src := range []*KeyBindings{base, top} {
		if src == nil {
			continue
		}
		out.Menu = firstNonEmpty(src.Menu, out.Menu)
		out.Capabilities = firstNonEmpty(src.Capabilities, out.Capabilities)
		out.Sandbox = firstNonEmpty(src.Sandbox, out.Sandbox)
		out.Gateway = firstNonEmpty(src.Gateway, out.Gateway)
		out.Harness = firstNonEmpty(src.Harness, out.Harness)
		out.Diagnostics = firstNonEmpty(src.Diagnostics, out.Diagnostics)
		out.Info = firstNonEmpty(src.Info, out.Info)
		out.Reload = firstNonEmpty(src.Reload, out.Reload)
		out.Config = firstNonEmpty(src.Config, out.Config)
	}
	return &out
}

// ResolvePreferences merges global and project preferences,
// applying defaults for unset fields.
func ResolvePreferences(global, project *Preferences) Preferences {
	defaultBindings := DefaultKeyBindings()
	result := Preferences{
		ShowInfo:      ShowInfoModePtr(ShowInfoAlways),
		InfoStyle:     "compact",
		InfoDetail:    "normal",
		Prefix:        DefaultPrefixKey,
		Bindings:      &defaultBindings,
		TUIKey:        DefaultTUIKey,
		ReloadKey:     DefaultReloadKey,
		HarnessSwitch: HarnessSwitchTransfer,
	}
	for _, p := range []*Preferences{global, project} {
		if p == nil {
			continue
		}
		if p.ShowInfo != nil {
			v := *p.ShowInfo
			result.ShowInfo = &v
		}
		if p.InfoStyle != "" {
			result.InfoStyle = p.InfoStyle
		}
		if p.InfoDetail != "" {
			result.InfoDetail = p.InfoDetail
		}
		if p.PromptGateway != nil {
			result.PromptGateway = p.PromptGateway
		}
		if p.Prefix != "" {
			result.Prefix = p.Prefix
		}
		if p.Bindings != nil {
			result.Bindings = mergeKeyBindings(result.Bindings, p.Bindings)
		}
		if p.TUIKey != "" {
			result.TUIKey = p.TUIKey
		}
		if p.ReloadKey != "" {
			result.ReloadKey = p.ReloadKey
		}
		if p.HarnessSwitch != "" {
			result.HarnessSwitch = p.HarnessSwitch
		}
	}
	if (global == nil || global.ReloadKey == "") && (project == nil || project.ReloadKey == "") {
		if tb, err1 := ParseTUIKey(result.TUIKey); err1 == nil {
			if rb, err2 := ParseReloadKey(result.ReloadKey); err2 == nil && len(rb) == 1 && rb[0] == tb {
				result.ReloadKey = ""
			}
		}
	}
	return result
}

// ResolveYolo resolves the effective yolo setting from three layers:
// preferences (global default), context-level, and project override.
// Later layers override earlier ones. If all are nil, returns false.
func ResolveYolo(preferences, context, project *bool) bool {
	result := false
	if preferences != nil {
		result = *preferences
	}
	if context != nil {
		result = *context
	}
	if project != nil {
		result = *project
	}
	return result
}

// StatuslineConfig holds statusline display configuration.
// Lives under the top-level "statusline:" key in both global aide config
// and .aide.yaml. Merge: order replaced wholesale; module fields merged
// field-by-field (project wins over global, global wins over built-in default).
type StatuslineConfig struct {
	Enabled     *bool         `yaml:"enabled,omitempty" json:"enabled,omitempty"`
	Order       []string      `yaml:"order,omitempty"`
	Sandbox     *ModuleConfig `yaml:"sandbox,omitempty"`
	Network     *ModuleConfig `yaml:"network,omitempty"`
	Caps        *ModuleConfig `yaml:"caps,omitempty"`
	Trust       *ModuleConfig `yaml:"trust,omitempty"`
	Context     *ModuleConfig `yaml:"context,omitempty"`
	AutoApprove *ModuleConfig `yaml:"auto_approve,omitempty"`
	Agent       *ModuleConfig `yaml:"agent,omitempty"`
	Gateway     *ModuleConfig `yaml:"gateway,omitempty"`
}

// IsEnabled reports whether statusline rendering is enabled (defaults to true when unset).
func (c StatuslineConfig) IsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// ModuleConfig holds per-module statusline display configuration.
// State fields (On, Off, etc.) are the full rendered string for that state.
// Empty string suppresses the state. Icon is a prefix for list-type modules.
// Disabled uses *bool so project config can re-enable a globally disabled
// module by setting disabled: false.
type ModuleConfig struct {
	Disabled     *bool  `yaml:"disabled,omitempty"`
	Icon         string `yaml:"icon,omitempty"`
	On           string `yaml:"on,omitempty"`
	Off          string `yaml:"off,omitempty"`
	Outbound     string `yaml:"outbound,omitempty"`
	Unrestricted string `yaml:"unrestricted,omitempty"`
	Untrusted    string `yaml:"untrusted,omitempty"`
	Unmanaged    string `yaml:"unmanaged,omitempty"`
	Value        string `yaml:"value,omitempty"`
}

func defaultStatuslineConfig() StatuslineConfig {
	disabled := true
	return StatuslineConfig{
		Order:       []string{"sandbox", "network", "caps", "trust", "context"},
		Sandbox:     &ModuleConfig{On: "🔒", Off: "🔓", Unmanaged: "💀"},
		Network:     &ModuleConfig{Outbound: "🌐", Unrestricted: "🌍", Unmanaged: "🌫️"},
		Caps:        &ModuleConfig{Icon: "⚡"},
		Trust:       &ModuleConfig{Untrusted: "⚠️"},
		Context:     &ModuleConfig{Icon: "📁"},
		AutoApprove: &ModuleConfig{Value: "🚨"},
		Gateway:     &ModuleConfig{Disabled: &disabled, Icon: "⇄"},
	}
}

// ResolveStatusline merges global and project statusline configs over
// built-in defaults.
func ResolveStatusline(global, project *StatuslineConfig) StatuslineConfig {
	result := defaultStatuslineConfig()
	if global != nil {
		applyStatuslineOverride(&result, global)
	}
	if project != nil {
		applyStatuslineOverride(&result, project)
	}
	if result.Gateway != nil && result.Gateway.Disabled != nil && !*result.Gateway.Disabled && !slices.Contains(result.Order, "gateway") {
		result.Order = append(result.Order, "gateway")
	}
	return result
}

func applyStatuslineOverride(dst *StatuslineConfig, src *StatuslineConfig) {
	if src.Enabled != nil {
		v := *src.Enabled
		dst.Enabled = &v
	}
	if src.Order != nil { // nil = unset; []string{} = explicitly empty
		dst.Order = make([]string, len(src.Order))
		copy(dst.Order, src.Order)
		if slices.Contains(src.Order, "gateway") && (src.Gateway == nil || src.Gateway.Disabled == nil) {
			if dst.Gateway == nil {
				dst.Gateway = &ModuleConfig{}
			}
			f := false
			dst.Gateway.Disabled = &f
		}
	}
	applyModuleOverride(&dst.Sandbox, src.Sandbox)
	applyModuleOverride(&dst.Network, src.Network)
	applyModuleOverride(&dst.Caps, src.Caps)
	applyModuleOverride(&dst.Trust, src.Trust)
	applyModuleOverride(&dst.Context, src.Context)
	applyModuleOverride(&dst.AutoApprove, src.AutoApprove)
	applyModuleOverride(&dst.Gateway, src.Gateway)
}

func applyModuleOverride(dst **ModuleConfig, src *ModuleConfig) {
	if src == nil {
		return
	}
	if *dst == nil {
		*dst = &ModuleConfig{}
	}
	d := *dst
	if src.Disabled != nil {
		d.Disabled = src.Disabled
	}
	if src.Icon != "" {
		d.Icon = src.Icon
	}
	if src.On != "" {
		d.On = src.On
	}
	if src.Off != "" {
		d.Off = src.Off
	}
	if src.Outbound != "" {
		d.Outbound = src.Outbound
	}
	if src.Unrestricted != "" {
		d.Unrestricted = src.Unrestricted
	}
	if src.Untrusted != "" {
		d.Untrusted = src.Untrusted
	}
	if src.Unmanaged != "" {
		d.Unmanaged = src.Unmanaged
	}
	if src.Value != "" {
		d.Value = src.Value
	}
}
