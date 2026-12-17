package config

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/harness"
	"gopkg.in/yaml.v3"
)

// CredentialBackendAge is the only credential backend: an entry in an
// age/sops secret store (the same stores secret: names).
const CredentialBackendAge = "age"

// CredentialBinding is a profile-local named provider route: the key
// Key in secret store Store, injected per harness with the settings
// that harness needs to reach the provider. A binding without
// Backend/Store/Key is keyless (e.g. Bedrock via the aws capability).
type CredentialBinding struct {
	Backend string `yaml:"backend,omitempty"`
	// Store names a secret store the way secret: does (see
	// ResolveSecretPath).
	Store string `yaml:"store"`
	Key   string `yaml:"key"`
	// Env overrides the built-in env names; required for custom names.
	Env []string `yaml:"env,omitempty"`
	// Harnesses restricts the binding to these agents; required for
	// custom names. Empty on a built-in means every agent.
	Harnesses []string `yaml:"agents,omitempty"`
	// For gives each agent the binding serves its own route; it
	// replaces Env/Harnesses.
	For map[string]CredentialRoute `yaml:"for,omitempty"`
	// Capabilities are added to a launch that selects the binding.
	Capabilities []string `yaml:"capabilities,omitempty"`
}

// UnmarshalYAML decodes a credential binding, rejecting the retired
// harnesses: key fail-closed.
func (b *CredentialBinding) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.DocumentNode && len(node.Content) == 1 {
		node = node.Content[0]
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i].Value == "harnesses" {
				return fmt.Errorf("harnesses: retired in v4.0.0; use agents: (line %d)", node.Content[i].Line)
			}
		}
	}
	type plain CredentialBinding
	return node.Decode((*plain)(b))
}

// CredentialRoute is how one harness reaches a binding's provider: the
// variables the key is injected as, and non-secret settings such as
// the endpoint that must accompany it.
type CredentialRoute struct {
	Env []string          `yaml:"env,omitempty"`
	Set map[string]string `yaml:"set,omitempty"`
}

// Keyless reports whether the binding injects no secret.
func (b CredentialBinding) Keyless() bool {
	return b.Backend == "" && b.Store == "" && b.Key == ""
}

// Route returns the route binding name gives agent (a harness name or
// a path to its binary), and false when the binding does not serve it.
// A for: entry without env: on a keyed built-in uses the built-in
// variables; without for:, every allowed harness gets EnvNames.
func (b CredentialBinding) Route(name, agent string) (CredentialRoute, bool) {
	if len(b.For) == 0 {
		if !b.AllowsHarness(agent) {
			return CredentialRoute{}, false
		}
		if b.Keyless() {
			return CredentialRoute{}, true
		}
		return CredentialRoute{Env: b.EnvNames(name)}, true
	}
	h := canonicalHarness(filepath.Base(agent))
	for k, r := range b.For {
		if canonicalHarness(k) != h {
			continue
		}
		if len(r.Env) == 0 && !b.Keyless() {
			r.Env = builtinCredentialEnv[name]
		}
		return CredentialRoute{Env: slices.Clone(r.Env), Set: maps.Clone(r.Set)}, true
	}
	return CredentialRoute{}, false
}

// builtinCredentialEnv maps built-in binding names to the env vars
// their agents conventionally read. Only non-gateway Gemini key remains built-in.
var builtinCredentialEnv = map[string][]string{
	"gemini": {"GEMINI_API_KEY"},
}

// builtinCredentialURLs maps built-in provider names to their canonical
// upstream API endpoints.
var builtinCredentialURLs = map[string]string{
	"gemini": "https://generativelanguage.googleapis.com",
}

// builtinCredentialHarnesses maps built-in provider names to the
// agents that natively read their default environment variable when
// neither agents: nor for: is set on the binding.
var builtinCredentialHarnesses = map[string][]string{
	"gemini": {"gemini", "pi", "omp", "opencode"},
}

// retiredBuiltinCredentials lists the LLM provider names that used to be
// built-in credentials and were retired in v4.0.0 in favor of gateways:.
var retiredBuiltinCredentials = map[string]bool{
	"anthropic":  true,
	"codex":      true,
	"openai":     true,
	"openrouter": true,
}

// IsBuiltinCredential reports whether name has built-in env names.
func IsBuiltinCredential(name string) bool {
	_, ok := builtinCredentialEnv[name]
	return ok
}

// IsLLMProvider reports whether binding name is an LLM provider
// credential (a built-in provider name, a route that sets a provider
// endpoint URL, or a binding that injects a known provider env var).
func (b CredentialBinding) IsLLMProvider(name string) bool {
	if IsBuiltinCredential(name) {
		return true
	}
	for _, e := range b.EnvNames(name) {
		if envscrub.IsProviderName(e) {
			return true
		}
	}
	for _, r := range b.For {
		for k := range r.Set {
			if envscrub.IsProviderName(k) {
				return true
			}
		}
	}
	return false
}

// BuiltinCredentialURL returns the canonical upstream base URL for a
// built-in provider credential name, or "" for custom names.
func BuiltinCredentialURL(name string) string {
	return builtinCredentialURLs[name]
}

// EndpointURL returns the base URL that binding name targets on
// harnessName: an explicit endpoint in the route's Set map if present,
// else BuiltinCredentialURL(name).
func (b CredentialBinding) EndpointURL(name, harnessName string) string {
	if r, ok := b.Route(name, harnessName); ok {
		for _, k := range []string{"ANTHROPIC_BASE_URL", "OPENAI_BASE_URL", "GEMINI_BASE_URL"} {
			if v := strings.TrimSpace(r.Set[k]); v != "" {
				return v
			}
		}
	}
	return BuiltinCredentialURL(name)
}

// DefaultAllowsHarness reports whether binding name applies to agent by
// default (rather than by an explicit --credential). For a built-in
// provider credential with neither For nor Harnesses set, it restricts
// the default to the built-in harness set, so e.g. "gemini" does not
// claim "claude".
func (b CredentialBinding) DefaultAllowsHarness(name, agent string) bool {
	if len(b.For) == 0 && len(b.Harnesses) == 0 && len(b.Env) == 0 {
		if hs := builtinCredentialHarnesses[name]; len(hs) > 0 {
			h := canonicalHarness(filepath.Base(agent))
			return slices.Contains(hs, h)
		}
	}
	return b.AllowsHarness(agent)
}

// EnvNames returns the env vars binding name injects: Env when set,
// else the built-in names.
func (b CredentialBinding) EnvNames(name string) []string {
	if len(b.For) > 0 {
		var out []string
		for h := range b.For {
			r, _ := b.Route(name, h)
			out = append(out, r.Env...)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	if len(b.Env) > 0 {
		return slices.Clone(b.Env)
	}
	return slices.Clone(builtinCredentialEnv[name])
}

// AllowsHarness reports whether the binding may be injected into agent
// (a harness name or a path to its binary; resolve agents: aliases with
// Config.HarnessOf first).
func (b CredentialBinding) AllowsHarness(agent string) bool {
	if len(b.For) > 0 {
		_, ok := b.Route("", agent)
		return ok
	}
	if len(b.Harnesses) == 0 {
		return true
	}
	h := canonicalHarness(filepath.Base(agent))
	for _, allowed := range b.Harnesses {
		if canonicalHarness(allowed) == h {
			return true
		}
	}
	return false
}

// HarnessOf returns the harness agent runs: for an agents: entry, the
// harness its binary names (so an alias such as my-claude with binary
// claude is claude), otherwise the harness agent itself names. Names
// aide does not know are returned as given.
func (c *Config) HarnessOf(agent string) string {
	if def, ok := c.Agents[agent]; ok && def.Binary != "" {
		if d, ok := harness.Lookup(filepath.Base(def.Binary)); ok {
			return d.Name
		}
	}
	return canonicalHarness(filepath.Base(agent))
}

func canonicalHarness(name string) string {
	if d, ok := harness.Lookup(name); ok {
		return d.Name
	}
	return name
}

// ErrInvalidCredentials reports a malformed credentials: entry, or a
// provider endpoint or switch set where only a gateway may set one.
var ErrInvalidCredentials = errors.New("invalid credentials")

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// validateCredentials checks every profile's gateways, credential bindings,
// provider-setting isolation, and default route clashes.
func (c *Config) validateCredentials() error {
	for _, name := range sortedKeys(c.Contexts) {
		at := fmt.Sprintf("profiles.%s", name)
		orig := c.Contexts[name]
		if err := ValidateGateways(at, orig, c.NeverAllowEnv); err != nil {
			return err
		}
		for _, cred := range slices.Sorted(maps.Keys(orig.Credentials)) {
			if err := validateBinding(cred, orig.Credentials[cred]); err != nil {
				return fmt.Errorf("%w: %s: credentials.%s: %s", ErrInvalidCredentials, at, cred, err)
			}
		}
		if err := CheckNoProviderSettings(orig); err != nil {
			return fmt.Errorf("%w: %s: %w", ErrInvalidCredentials, at, err)
		}
		if err := checkRouteClashes(orig); err != nil {
			return fmt.Errorf("%w: %s: %s", ErrInvalidCredentials, at, err)
		}
	}
	return nil
}

// ProviderSettingError says why name may not be set in env: or
// credentials:, or nil when it may: a provider endpoint or switch
// (CLAUDE_CODE_USE_BEDROCK, ...) is a gateway's to set.
func ProviderSettingError(name string) error {
	if envscrub.IsProviderEndpointName(name) || strings.HasPrefix(name, "CLAUDE_CODE_USE_") {
		return fmt.Errorf("%s is a provider endpoint or switch, which only a gateway sets; add one with: aide gateway add", name)
	}
	return nil
}

// CheckNoProviderSettings rejects a provider endpoint, switch or secret key
// in env:, or a credential binding that sets a provider endpoint/switch or
// routes a gateway-preset key to a gateway-capable agent (claude, codex, pi,
// omp, opencode). Built-in credentials.gemini, env-only agent bindings, and
// plain non-LLM credentials remain valid.
func CheckNoProviderSettings(ctx Context) error {
	for _, k := range slices.Sorted(maps.Keys(ctx.Env)) {
		if err := ProviderSettingError(k); err != nil {
			return fmt.Errorf("env: %w", err)
		}
		if envscrub.IsProviderSecretName(k) {
			return fmt.Errorf("env: %s holds a provider key, which aide does not pass through env:; edit the profile by hand: "+
				"remove env.%s and put the key in a secret store, as a gateway (aide gateway add) or credentials: with env: [%s] and agents: [<agent>]", k, k, k)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(ctx.Credentials)) {
		b := ctx.Credentials[name]
		names := b.EnvNames(name)
		for _, r := range b.For {
			names = append(names, slices.Collect(maps.Keys(r.Set))...)
		}
		for _, k := range names {
			if err := ProviderSettingError(k); err != nil {
				return fmt.Errorf("credentials.%s: %w", name, err)
			}
		}
		if len(b.For) > 0 {
			for _, h := range slices.Sorted(maps.Keys(b.For)) {
				canon := canonicalHarness(h)
				if !slices.Contains(DefaultGatewayHarnesses, canon) {
					continue
				}
				r, ok := b.Route(name, canon)
				if !ok {
					continue
				}
				for _, e := range r.Env {
					if p, isPreset := GatewayPresetByShellVar(e); isPreset {
						return fmt.Errorf("credentials.%s: for.%s.env routes gateway-preset key %s to gateway-capable agent %s; retired in v4.0.0 — configure gateways: instead (e.g. 'aide gateway add %s')", name, h, e, canon, p.Name)
					}
				}
			}
			continue
		}
		for _, gh := range DefaultGatewayHarnesses {
			if !b.AllowsHarness(gh) {
				continue
			}
			for _, e := range b.EnvNames(name) {
				if p, isPreset := GatewayPresetByShellVar(e); isPreset {
					return fmt.Errorf("credentials.%s: env routes gateway-preset key %s to gateway-capable agent %s; retired in v4.0.0 — configure gateways: instead (e.g. 'aide gateway add %s')", name, e, gh, p.Name)
				}
			}
		}
	}
	return nil
}

// checkRouteClashes fails when two default credentials serving the
// same harness set the same variable, so switching harness never needs
// a --credential to resolve a clash.
func checkRouteClashes(ctx Context) error {
	for _, d := range harness.All() {
		if !d.Launchable() {
			continue
		}
		setBy := map[string]string{}
		for _, name := range slices.Compact(slices.Clone(ctx.DefaultCredentials)) {
			r, ok := ctx.Credentials[name].Route(name, d.Name)
			if !ok {
				continue
			}
			for _, e := range append(r.Env, slices.Sorted(maps.Keys(r.Set))...) {
				if other, dup := setBy[e]; dup && other != name {
					return fmt.Errorf("default_credentials %q and %q both set %s for %s; "+
						"keep one in default_credentials: or route them to different agents with for", other, name, e, d.Name)
				}
				setBy[e] = name
			}
		}
	}
	return nil
}

// isValidSecretStoreRef reports whether s is a valid secret store reference
// accepted by ResolveSecretPathFrom: either a clean absolute path (no ".."
// segments) or a bare store name (optionally suffixed with ".enc.yaml")
// matching IsGatewayName.
func isValidSecretStoreRef(s string) bool {
	if s == "" {
		return false
	}
	if filepath.IsAbs(s) {
		return !slices.Contains(strings.Split(filepath.ToSlash(s), "/"), "..")
	}
	return IsGatewayName(strings.TrimSuffix(s, ".enc.yaml"))
}

func validateBinding(name string, b CredentialBinding) error {
	if retiredBuiltinCredentials[name] {
		return fmt.Errorf("retired built-in LLM credential in v4.0.0; configure a gateway under gateways: instead (e.g. 'aide gateway add %s')", name)
	}
	keyless := b.Keyless()
	if !keyless {
		if b.Backend != CredentialBackendAge {
			return fmt.Errorf("backend: must be %q (got %q)", CredentialBackendAge, b.Backend)
		}
		if b.Store == "" {
			return errors.New("store: is required (the secret store holding the key, as named by secret:)")
		}
		if !isValidSecretStoreRef(b.Store) {
			return fmt.Errorf("store: %q must be a secret store name (letters, digits, '-' or '_') or absolute path", b.Store)
		}
		if b.Key == "" {
			return errors.New("key: is required (the key inside the secret store)")
		}
	}
	if len(b.For) > 0 {
		if len(b.Env) > 0 || len(b.Harnesses) > 0 {
			return errors.New("for: replaces env: and agents: (move them into for.<agent>.env)")
		}
		return validateRoutes(name, b)
	}
	if keyless {
		if len(b.Env) > 0 {
			return errors.New("env: needs a key (set backend, store and key)")
		}
		if len(b.Capabilities) == 0 {
			return errors.New("a binding without store and key needs for.<agent>.set or capabilities")
		}
	} else if !IsBuiltinCredential(name) {
		builtins := strings.Join(slices.Sorted(maps.Keys(builtinCredentialEnv)), ", ")
		if len(b.Env) == 0 {
			return fmt.Errorf("env: is required for a custom credential (built-in names: %s)", builtins)
		}
		if len(b.Harnesses) == 0 {
			return fmt.Errorf("agents: is required for a custom credential (built-in names: %s)", builtins)
		}
	}
	for _, e := range b.Env {
		if err := checkBindingEnv("env", e); err != nil {
			return err
		}
	}
	for _, h := range b.Harnesses {
		if _, ok := harness.Lookup(h); !ok {
			return fmt.Errorf("agents: %q is not a known agent", h)
		}
	}
	return nil
}

// validateRoutes checks a binding's for: entries.
func validateRoutes(name string, b CredentialBinding) error {
	keyless, effect := b.Keyless(), len(b.Capabilities) > 0
	for _, h := range slices.Sorted(maps.Keys(b.For)) {
		r := b.For[h]
		at := "for." + h
		if _, ok := harness.Lookup(h); !ok {
			return fmt.Errorf("%s: %q is not a known agent", at, h)
		}
		switch {
		case keyless && len(r.Env) > 0:
			return fmt.Errorf("%s.env: needs a key (set backend, store and key)", at)
		case !keyless && len(r.Env) == 0 && !IsBuiltinCredential(name):
			return fmt.Errorf("%s.env: is required for a custom credential", at)
		}
		for _, e := range r.Env {
			if err := checkBindingEnv(at+".env", e); err != nil {
				return err
			}
		}
		for _, k := range slices.Sorted(maps.Keys(r.Set)) {
			if err := checkBindingEnv(at+".set", k); err != nil {
				return err
			}
			if envscrub.IsProviderSecretName(k) && r.Set[k] != "" {
				return fmt.Errorf("%s.set: %s is a provider credential; set: may only blank it (\"\"), keys come from store and key", at, k)
			}
		}
		effect = effect || len(r.Set) > 0
	}
	if keyless && !effect {
		return errors.New("a binding without store and key needs for.<agent>.set or capabilities")
	}
	return nil
}

func checkBindingEnv(at, e string) error {
	if !envNameRE.MatchString(e) {
		return fmt.Errorf("%s: %q is not a valid variable name", at, e)
	}
	if reason := reservedEnvReason(e); reason != "" {
		return fmt.Errorf("%s: %s is %s and cannot be set by a credential", at, e, reason)
	}
	return nil
}

// reservedEssentialEnv are process essentials a binding must not
// replace.
var reservedEssentialEnv = []string{"PATH", "HOME", "USER", "SHELL", "TERM", "LANG", "TMPDIR"}

// reservedEnvReason says why a binding may not set e, or "".
func reservedEnvReason(e string) string {
	switch {
	case envscrub.IsSecretMaterialName(e):
		return "aide's own secret material"
	case envscrub.IsProtocolSecretName(e):
		return "aide's terminal resume protocol token"
	case strings.HasPrefix(e, "AIDE_"):
		return "reserved for aide"
	case slices.Contains(reservedEssentialEnv, e):
		return "a process essential"
	}
	for _, d := range harness.All() {
		if slices.Contains(d.ConfigEnvKeys, e) {
			return "a harness config-dir variable (set by the profile's config dir)"
		}
	}
	return ""
}

// CredentialScrubNames returns, sorted, the names to scrub from an
// inherited environment on top of the built-in registry: scrub_env:
// plus every env name any profile's credential binding or gateway
// injects, so a
// custom credential exported in the shell cannot reach an agent
// unselected.
func (c *Config) CredentialScrubNames() []string {
	seen := map[string]bool{}
	for _, n := range c.ScrubEnv {
		seen[n] = true
	}
	for _, ctx := range c.Contexts {
		for name, b := range ctx.Credentials {
			for _, e := range b.EnvNames(name) {
				seen[e] = true
			}
		}
		for name, gw := range ctx.Gateways {
			for _, e := range gatewayScrubNames(name, gw) {
				seen[e] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// ErrLegacyCredentialEnv reports a provider credential in repository config.
var ErrLegacyCredentialEnv = errors.New("provider credential in env")

// LegacyBindingName is the built-in name injecting exactly envVar, or
// envVar lowercased.
func LegacyBindingName(envVar string) string {
	for _, name := range slices.Sorted(maps.Keys(builtinCredentialEnv)) {
		if slices.Equal(builtinCredentialEnv[name], []string{envVar}) {
			return name
		}
	}
	return strings.ToLower(envVar)
}
