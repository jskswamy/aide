package config

import (
	"errors"
	"fmt"
	"slices"
	"sort"

	"gopkg.in/yaml.v3"

	"github.com/jskswamy/aide/internal/yamlnode"
)

// Profile schema errors. Callers branch with errors.Is.
var (
	// ErrProfileNotProjectScoped: .aide.yaml tried to define a profile
	// or its native config dir. Project scope may only reference an
	// existing profile by name.
	ErrProfileNotProjectScoped = errors.New("profile not allowed in project override")
)

// Top-level keys of the two profile schemas. Both normalize into
// Config.Contexts / Config.DefaultContext.
const (
	keyProfiles       = "profiles"
	keyDefaultProfile = "default_profile"
	keyContexts       = "contexts"
	keyDefaultContext = "default_context"
)

// profileDirKeys maps each native config dir key a profiles: entry
// uses to the legacy contexts: key carrying the same value
// (Context.Profile / Context.ProfileDir).
var profileDirKeys = [][2]string{
	{"config_dir_name", "profile"},
	{"config_dir", "profile_dir"},
}

// projectDefiningKeys are .aide.yaml keys that would define a profile
// (or pick its secret store) rather than reference one.
var projectDefiningKeys = []string{
	keyProfiles, keyDefaultProfile, keyContexts, keyDefaultContext,
	"config_dir_name", "config_dir", "config_dirs", "profile_dir",
	"match", "credentials", "default_credentials", "secret", "gateways",
}

// UnmarshalYAML decodes a Config using the profiles:/default_profile: keys,
// rejecting retired contexts:/default_context: keys fail-closed.
func (c *Config) UnmarshalYAML(node *yaml.Node) error {
	for _, k := range mappingKeys(node) {
		if k == keyContexts || k == keyDefaultContext {
			return fmt.Errorf("%s: %s", k, v4UpgradeHint)
		}
	}
	type plain Config
	if err := node.Decode((*plain)(c)); err != nil {
		return err
	}
	var raw struct {
		Profiles       yaml.Node `yaml:"profiles"`
		DefaultProfile string    `yaml:"default_profile"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	profiles, err := decodeProfiles(&raw.Profiles)
	if err != nil {
		return err
	}
	c.Contexts = profiles
	c.DefaultContext = raw.DefaultProfile
	c.applyDefaultProfileDirs()
	return nil
}

// MarshalYAML writes Config using the profiles:/default_profile: keys.
func (c Config) MarshalYAML() (interface{}, error) {
	if len(c.Contexts) > 0 {
		cloned := make(map[string]Context, len(c.Contexts))
		for name, ctx := range c.Contexts {
			if IsDefaultProfile(name) {
				stripDefaultConfigDirOverrides(&ctx)
			} else if ctx.Profile == configDirName(name) {
				ctx.Profile = ""
			}
			cloned[name] = ctx
		}
		c.Contexts = cloned
	}
	type plain Config
	var node yaml.Node
	if err := node.Encode(plain(c)); err != nil {
		return nil, err
	}
	renameKey(&node, keyContexts, keyProfiles)
	renameKey(&node, keyDefaultContext, keyDefaultProfile)
	if profiles := yamlnode.Value(&node, keyProfiles); profiles != nil {
		for i := 1; i < len(profiles.Content); i += 2 {
			for _, k := range profileDirKeys {
				renameKey(profiles.Content[i], k[1], k[0])
			}
		}
	}
	return &node, nil
}

// decodeProfiles decodes a profiles: mapping into Contexts, rejecting
// the legacy nested profile:/profile_dir: keys and mapping
// config_dir_name:/config_dir: onto Context.Profile/ProfileDir.
func decodeProfiles(node *yaml.Node) (map[string]Context, error) {
	if node.Kind == 0 || node.Tag == "!!null" {
		return nil, nil
	}
	if node.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("profiles: expected a mapping (line %d)", node.Line)
	}
	out := make(map[string]Context, len(node.Content)/2)
	for i := 0; i+1 < len(node.Content); i += 2 {
		name := node.Content[i].Value
		ctx, err := DecodeProfileYAML(name, node.Content[i+1])
		if err != nil {
			return nil, err
		}
		out[name] = ctx
	}
	return out, nil
}

// validProfileEntryKeys are the YAML keys permitted inside a profile
// definition (under profiles.<name> or in profiles/<name>.yaml).
var validProfileEntryKeys = []string{
	"match", "agent", "icon", "secret", "env",
	"config_dir_name", "config_dir", "config_dirs",
	"credentials", "default_credentials", "gateways",
	"mcp_servers", "sandbox", "yolo", "capabilities",
	"plugins", "hooks", "gateway_choice",
}

// DecodeProfileYAML decodes a single profile YAML node (using the
// profiles: vocabulary: config_dir_name / config_dir) into a Context,
// rejecting legacy contexts: keys (profile / profile_dir) and unknown
// top-level keys.
func DecodeProfileYAML(name string, node *yaml.Node) (Context, error) {
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	if node.Kind == 0 || node.Tag == "!!null" {
		return Context{}, nil
	}
	if node.Kind != yaml.MappingNode {
		return Context{}, fmt.Errorf("profiles.%s: expected a mapping (line %d)", name, node.Line)
	}
	for _, k := range mappingKeyNodes(node) {
		for _, dir := range profileDirKeys {
			if k.Value == dir[1] {
				return Context{}, fmt.Errorf("profiles.%s: %s: retired in v4.0.0; use %s: (line %d)",
					name, dir[1], dir[0], k.Line)
			}
		}
		if !slices.Contains(validProfileEntryKeys, k.Value) {
			return Context{}, fmt.Errorf("profiles.%s: unknown key %q (line %d)", name, k.Value, k.Line)
		}
	}
	entry := *node
	entry.Content = slices.Clone(entry.Content)
	for j := 0; j+1 < len(entry.Content); j += 2 {
		key := entry.Content[j].Value
		for _, k := range profileDirKeys {
			if key == k[0] {
				renamed := *entry.Content[j]
				renamed.Value = k[1]
				entry.Content[j] = &renamed
			}
		}
	}
	var ctx Context
	if err := entry.Decode(&ctx); err != nil {
		return Context{}, fmt.Errorf("profiles.%s: %w", name, err)
	}
	applyDefaultProfileDir(name, &ctx, nil)
	return ctx, nil
}

// EncodeProfileYAML marshals a single Context into YAML bytes using
// the profiles: vocabulary (config_dir_name and config_dir), omitting
// config_dir_name when it matches the default derived from name.
func EncodeProfileYAML(name string, ctx Context) ([]byte, error) {
	if IsDefaultProfile(name) {
		stripDefaultConfigDirOverrides(&ctx)
	} else if name != "" && ctx.Profile == configDirName(name) {
		ctx.Profile = ""
	}
	var node yaml.Node
	if err := node.Encode(ctx); err != nil {
		return nil, err
	}
	for _, k := range profileDirKeys {
		renameKey(&node, k[1], k[0])
	}
	return yamlnode.Marshal(&node)
}

// UnmarshalYAML decodes .aide.yaml, rejecting keys that would define
// a profile. This is structural and independent of trust.
func (p *ProjectOverride) UnmarshalYAML(node *yaml.Node) error {
	for _, key := range mappingKeys(node) {
		if slices.Contains(projectDefiningKeys, key) {
			return fmt.Errorf("%w: %s: belongs to a profile; set it in your profile in the user config "+
				"(.aide.yaml may only name an existing profile with profile: <name>)", ErrProfileNotProjectScoped, key)
		}
	}
	type plain ProjectOverride
	return node.Decode((*plain)(p))
}

func mappingKeys(node *yaml.Node) []string {
	nodes := mappingKeyNodes(node)
	if len(nodes) == 0 {
		return nil
	}
	keys := make([]string, len(nodes))
	for i, k := range nodes {
		keys[i] = k.Value
	}
	return keys
}

// mappingKeyNodes returns all key nodes of a YAML mapping, recursively
// expanding YAML merge keys (`<<:`) across single mappings, aliases, and
// sequences while guarding against alias cycles.
func mappingKeyNodes(node *yaml.Node) []*yaml.Node {
	var out []*yaml.Node
	collectMappingKeyNodes(node, make(map[*yaml.Node]bool), &out)
	return out
}

func unwrapAlias(node *yaml.Node, visited map[*yaml.Node]bool) *yaml.Node {
	for node != nil && node.Kind == yaml.AliasNode {
		if visited[node] {
			return nil
		}
		visited[node] = true
		node = node.Alias
	}
	return node
}

func collectMappingKeyNodes(node *yaml.Node, visited map[*yaml.Node]bool, out *[]*yaml.Node) {
	if node == nil {
		return
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	node = unwrapAlias(node, visited)
	if node == nil || node.Kind != yaml.MappingNode || visited[node] {
		return
	}
	visited[node] = true
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i]
		v := node.Content[i+1]
		if k.ShortTag() == "!!merge" {
			v = unwrapAlias(v, visited)
			if v == nil {
				continue
			}
			switch v.Kind {
			case yaml.MappingNode:
				collectMappingKeyNodes(v, visited, out)
			case yaml.SequenceNode:
				for _, elem := range v.Content {
					elem = unwrapAlias(elem, visited)
					if elem != nil && elem.Kind == yaml.MappingNode {
						collectMappingKeyNodes(elem, visited, out)
					}
				}
			default:
				// Non-mapping merge targets have no keys to expand.
			}
			continue
		}
		*out = append(*out, k)
	}
}

func renameKey(node *yaml.Node, from, to string) {
	if node.Kind != yaml.MappingNode {
		return
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == from {
			node.Content[i].Value = to
		}
	}
}

func sortedKeys(m map[string]Context) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
