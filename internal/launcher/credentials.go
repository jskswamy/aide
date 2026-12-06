package launcher

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sliceutil"
	"github.com/jskswamy/aide/internal/ui"
)

// AuthMode is how a launch authenticates the harness.
type AuthMode string

const (
	// AuthAPI injects the selected credential bindings. It is the
	// default.
	AuthAPI AuthMode = "api"
	// AuthLogin uses the harness's native login state and injects no
	// provider credentials; a credential selection is ignored.
	AuthLogin AuthMode = "login"
)

// Credential resolution errors. Callers branch with errors.Is.
var (
	ErrCredentialNotFound     = errors.New("credential binding not found")
	ErrCredentialIncompatible = errors.New("credential binding not usable with harness")
	ErrCredentialKeyMissing   = errors.New("credential key missing from secret store")
)

// CredentialPlan is what a launch injects: binding and env var names,
// never values, so it is safe to display.
type CredentialPlan struct {
	Auth     AuthMode
	Bindings []PlannedCredential
	// Ignored is the selection a login launch did not inject.
	Ignored []string
	// Skipped is the saved or default selection that has no route for
	// the launched harness.
	Skipped []string
}

// PlannedCredential is one selected binding's route for the launched
// harness. Store is empty for a keyless route.
type PlannedCredential struct {
	Name         string
	Env          []string
	Set          map[string]string
	Store        string
	Key          string
	Capabilities []string
	// Permit are variables a provider switch lets through the scrub.
	Permit []string
	// Optional marks a gateway a multi harness merely offers: its
	// store failing to open withholds it instead of stopping the launch.
	Optional bool
}

// PlanCredentials checks selection (binding names, from whatever
// source chose them) against the profile ctx and the final harness
// (Config.HarnessOf the launching agent), without decrypting anything. Bindings resolve only from
// ctx: a name another profile defines is not found. An empty auth means
// AuthAPI.
func PlanCredentials(profile string, ctx config.Context, harnessName string, selection []string, auth AuthMode) (CredentialPlan, error) {
	switch auth {
	case "", AuthAPI:
		auth = AuthAPI
	case AuthLogin:
		return CredentialPlan{Auth: AuthLogin, Ignored: sliceutil.Dedup(selection)}, nil
	default:
		return CredentialPlan{}, fmt.Errorf("unknown auth mode %q (use %s or %s)", auth, AuthAPI, AuthLogin)
	}
	plan := CredentialPlan{Auth: auth}
	injectedBy := map[string]string{}
	for _, name := range sliceutil.Dedup(selection) {
		b, ok := ctx.Credentials[name]
		if !ok {
			defined := "none"
			if len(ctx.Credentials) > 0 {
				defined = strings.Join(slices.Sorted(maps.Keys(ctx.Credentials)), ", ")
			}
			return CredentialPlan{}, fmt.Errorf("%w: profile %q has no credential %q (defined: %s); "+
				"credentials resolve only from the selected profile, so define it in that profile's credentials map",
				ErrCredentialNotFound, profile, name, defined)
		}
		route, ok := b.Route(name, harnessName)
		if !ok {
			return CredentialPlan{}, fmt.Errorf("%w: profile %q credential %q is for harnesses %s, not %s; "+
				"select another credential or launch a listed harness",
				ErrCredentialIncompatible, profile, name, strings.Join(servedHarnesses(b), ", "), harnessName)
		}
		for _, e := range append(slices.Clone(route.Env), slices.Sorted(maps.Keys(route.Set))...) {
			if other, dup := injectedBy[e]; dup {
				return CredentialPlan{}, fmt.Errorf("profile %q credentials %q and %q both set %s; select only one",
					profile, other, name, e)
			}
			injectedBy[e] = name
		}
		plan.Bindings = append(plan.Bindings, PlannedCredential{
			Name: name, Env: route.Env, Set: route.Set, Store: b.Store, Key: b.Key, Capabilities: slices.Clone(b.Capabilities),
		})
	}
	if err := checkKeyStaysWithEndpoint(profile, plan.Bindings); err != nil {
		return CredentialPlan{}, err
	}
	return plan, nil
}

// checkKeyStaysWithEndpoint refuses a plan where one binding points a
// vendor's endpoint (ANTHROPIC_BASE_URL) somewhere and another injects
// that vendor's key (ANTHROPIC_API_KEY): the harness would send the
// second binding's key to the first binding's server.
func checkKeyStaysWithEndpoint(profile string, bindings []PlannedCredential) error {
	for _, a := range bindings {
		for _, endpoint := range slices.Sorted(maps.Keys(a.Set)) {
			if a.Set[endpoint] == "" || !envscrub.IsProviderEndpointName(endpoint) {
				continue
			}
			vendor, _, _ := strings.Cut(endpoint, "_")
			for _, b := range bindings {
				if b.Name == a.Name {
					continue
				}
				injected := slices.Clone(b.Env)
				for k, v := range b.Set {
					if v != "" {
						injected = append(injected, k)
					}
				}
				for _, k := range slices.Sorted(slices.Values(injected)) {
					if strings.HasPrefix(k, vendor+"_") && envscrub.IsProviderSecretName(k) {
						return fmt.Errorf("profile %q credentials %q and %q cannot be used together: %q sets %s, so %q's %s would be sent to %s; select only one",
							profile, a.Name, b.Name, a.Name, endpoint, b.Name, k, a.Set[endpoint])
					}
				}
			}
		}
	}
	return nil
}

// servedHarnesses names the harnesses b has a route for.
func servedHarnesses(b config.CredentialBinding) []string {
	if len(b.For) > 0 {
		return slices.Sorted(maps.Keys(b.For))
	}
	return b.Harnesses
}

// StoreLoader returns the decrypted key/value map of the secret store
// at path.
type StoreLoader func(path string) (map[string]string, error)

// resolveCredentialEnv decrypts the stores of plan's bindings, and only
// those, one at a time (decryption mutates the process env), and
// returns the env vars to inject. An Optional binding whose store or
// key cannot be read is withheld (reported by name in withheld) instead
// of failing; non-optional missing stores or keys fail without
// returning any value.
func resolveCredentialEnv(plan CredentialPlan, load StoreLoader) (env map[string]string, withheld map[string]error, err error) {
	load = CachingStoreLoader(load)
	env = map[string]string{}
	for _, b := range plan.Bindings {
		if b.Store == "" {
			maps.Copy(env, b.Set)
			continue
		}
		v, err := ResolveStoreKey(load, fmt.Sprintf("credential %q", b.Name), b.Store, b.Key)
		if err != nil {
			if !b.Optional {
				return nil, nil, err
			}
			if withheld == nil {
				withheld = map[string]error{}
			}
			withheld[b.Name] = err
			continue
		}
		maps.Copy(env, b.Set)
		for _, e := range b.Env {
			env[e] = v
		}
	}
	return env, withheld, nil
}

// ResolveStoreKey decrypts store via load and returns the value of key.
func ResolveStoreKey(load StoreLoader, label, store, key string) (string, error) {
	data, err := load(config.ResolveSecretPath(store))
	if err != nil {
		return "", fmt.Errorf("%s: secret store %q: %w", label, store, err)
	}
	v, ok := data[key]
	if !ok {
		return "", fmt.Errorf("%w: %s: key %q is not in secret store %q (list keys with: aide secrets keys %s)",
			ErrCredentialKeyMissing, label, key, store, store)
	}
	return v, nil
}

// CachingStoreLoader wraps load so each store path is decrypted at most
// once.
func CachingStoreLoader(load StoreLoader) StoreLoader {
	cache := map[string]map[string]string{}
	return func(path string) (map[string]string, error) {
		if m, ok := cache[path]; ok {
			return m, nil
		}
		m, err := load(path)
		if err != nil {
			return nil, err
		}
		cache[path] = m
		return m, nil
	}
}

// loadSecretStore is an optional test seam replacing secret-store decryption
// when non-nil. Production code routes through sessionSecretCache and
// secrets.LoadSecretsMapWithUI.
var loadSecretStore StoreLoader

// profileCredentials returns rc's profile without what became a gateway
// (the gateway injects that). .aide.yaml may not set provider
// credentials, selectors or endpoints (an endpoint could redirect the
// profile's key to a repository-chosen host), nor a harness config-dir
// variable (that picks the login the profile runs under).
func profileCredentials(cfg *config.Config, rc *aidectx.ResolvedContext) (config.Context, error) {
	label := profileLabel(cfg, rc.Name)
	for _, layer := range activeProjectOverrides(cfg) {
		po := layer.Override
		if po == nil {
			continue
		}
		for _, k := range slices.Sorted(maps.Keys(po.Env)) {
			if envscrub.IsProviderName(k) {
				return config.Context{}, fmt.Errorf("%w: %s sets %s; repository config cannot set provider credentials, "+
					"selectors or endpoints. Remove it there; a provider endpoint is a gateway in your aide config "+
					"(aide gateway add)",
					config.ErrLegacyCredentialEnv, projectFileSettingEnv(cfg, k), k)
			}
			if slices.Contains(envscrub.ConfigDirRedirects(), k) {
				return config.Context{}, fmt.Errorf("%s sets %s; repository config cannot choose a harness's config dir, "+
					"which holds its login. Remove it there and give %s its dir in your aide config "+
					"(config_dir_name:, config_dir: or config_dirs:)",
					projectFileSettingEnv(cfg, k), k, label)
			}
			if envscrub.IsPinnedEnvKey(k) {
				return config.Context{}, fmt.Errorf("%s sets %s; repository config cannot set pinned aide or protocol secret variables",
					projectFileSettingEnv(cfg, k), k)
			}
		}
		if po.Sandbox != nil {
			for _, p := range po.Sandbox.EnvAllow {
				switch {
				case !envscrub.IsValidEnvPattern(p):
					return config.Context{}, fmt.Errorf("%s sets invalid sandbox.env_allow pattern %q", layer.Path, p)
				case envscrub.MatchesPinnedPattern(p):
					return config.Context{}, fmt.Errorf("%s sets sandbox.env_allow pattern %q; repository config cannot allow pinned secret, gateway, or config-dir variables", layer.Path, p)
				case envscrub.MatchesPermittablePattern(p):
					return config.Context{}, fmt.Errorf("%s sets sandbox.env_allow pattern %q; repository config cannot re-admit cloud or multiplexer credentials via env_allow (use capabilities)", layer.Path, p)
				}
			}
		}
	}
	res := rc.Context.Residual()
	if err := config.CheckNoProviderSettings(res); err != nil {
		return config.Context{}, fmt.Errorf("%w: %s: %s", config.ErrInvalidCredentials, label, err)
	}
	return res, nil
}

func activeProjectOverrides(cfg *config.Config) []config.ProjectLayer {
	if len(cfg.ProjectLayers) > 0 {
		var active []config.ProjectLayer
		for _, l := range cfg.ProjectLayers {
			if !l.Rejected && l.Override != nil {
				active = append(active, l)
			}
		}
		return active
	}
	if cfg.ProjectOverride != nil {
		return []config.ProjectLayer{{Path: cfg.ProjectConfigPath, Override: cfg.ProjectOverride}}
	}
	return nil
}

// projectFileSettingEnv names the .aide.yaml whose env: sets key.
func projectFileSettingEnv(cfg *config.Config, key string) string {
	return cfg.ProjectFileSetting(func(po *config.ProjectOverride) bool {
		_, ok := po.Env[key]
		return ok
	})
}

// storePaths returns the secret store paths plan decrypts, in order,
// without duplicates.
func (p CredentialPlan) storePaths() []string {
	var out []string
	for _, b := range p.Bindings {
		if b.Store == "" {
			continue
		}
		if path := config.ResolveSecretPath(b.Store); !slices.Contains(out, path) {
			out = append(out, path)
		}
	}
	return out
}

// PlanProfileCredentials plans rc's credentials without decrypting
// anything, for a launch and for which/status: it applies in's
// credential precedence to sel, resolves the harness's gateway choice
// into sel.Gateway (once per harness; asking through sel's prompter on
// a launch, passively otherwise) and plans the gateways that choice
// injects by the harness's reach. It returns the profile with its
// gateways in the one-API-per-gateway form, and the plan.
func PlanProfileCredentials(cfg *config.Config, rc *aidectx.ResolvedContext, in SelectionInputs, sel *Selection) (config.Context, CredentialPlan, error) {
	ctx, err := profileCredentials(cfg, rc)
	if err != nil {
		return rc.Context, CredentialPlan{}, err
	}
	harnessName := cfg.HarnessOf(ctx.Agent)
	if sel.gatewayFor != harnessName {
		if sel.Gateway, sel.ChoiceNotices, err = ResolveChoice(cfg, rc.Name, ctx, harnessName, in, sel.prompt); err != nil {
			return ctx, CredentialPlan{}, err
		}
		sel.gatewayFor = harnessName
		sel.Choices = passiveChoices(cfg, rc.Name, ctx, in)
		sel.Choices[harnessName] = ResolvedChoice{sel.Gateway, sel.ChoiceNotices}
	}
	if in.CredentialsSet && len(in.Credentials) == 1 && in.Credentials[0] != gatewayNone && isGatewayName(ctx, in.Credentials[0]) {
		in.CredentialsSet = false // --gateway <gw> chooses the gateway only; plain credentials keep their default
	}
	sel.SelectCredentials(in, ctx.DefaultCredentials)
	sel.dropGatewayNames(ctx)
	plan, err := sel.PlanCredentials(rc.Name, ctx, harnessName, in.Auth)
	if err != nil {
		return ctx, plan, err
	}
	ctx.Gateways = launchGateways(ctx)
	ctx.Credentials = maps.Clone(ctx.Credentials)
	if ctx.Credentials == nil {
		ctx.Credentials = map[string]config.CredentialBinding{}
	}
	for name, gw := range ctx.Gateways {
		ctx.Credentials[name] = config.GatewayBinding(name, gw)
	}
	if in.Auth != AuthLogin {
		plan.Bindings = append(plan.Bindings, gatewayBindings(ctx, harnessName, sel.Gateway)...)
		err = checkKeyStaysWithEndpoint(rc.Name, plan.Bindings)
	}
	if err != nil {
		return ctx, plan, err
	}
	for _, b := range plan.Bindings {
		for _, c := range b.Capabilities {
			if !slices.Contains(ctx.Capabilities, c) {
				ctx.Capabilities = append(slices.Clip(ctx.Capabilities), c)
			}
		}
	}
	return ctx, plan, nil
}

// passiveChoices resolves every gateway-capable harness's choice
// without asking. A choice that cannot be resolved is shown unset with
// the reason. The --gateway flag and auth mode only affect the launched
// harness, so the others resolve from saved choices alone.
func passiveChoices(cfg *config.Config, profile string, ctx config.Context, in SelectionInputs) map[string]ResolvedChoice {
	out := map[string]ResolvedChoice{}
	for _, d := range harness.All() {
		if d.Reach == harness.ReachNone {
			continue
		}
		c, notices, err := ResolveChoice(cfg, profile, ctx, d.Name, SelectionInputs{Saved: in.Saved}, nil)
		if err != nil {
			c, notices = Choice{Source: SourceUnset}, append(notices, err.Error())
		}
		out[d.Name] = ResolvedChoice{c, notices}
	}
	return out
}

// SetBannerCredentials records plan on data by name only. A launch
// without bindings in API mode shows nothing.
func SetBannerCredentials(data *ui.BannerData, plan CredentialPlan) {
	if plan.Auth == AuthLogin || len(plan.Bindings) > 0 {
		data.AuthMode = string(plan.Auth)
	}
	data.Credentials = nil
	for _, b := range plan.Bindings {
		names := slices.Clone(b.Env)
		for _, k := range slices.Sorted(maps.Keys(b.Set)) {
			if b.Set[k] != "" && b.Set[k] != config.KeylessPlaceholder {
				names = append(names, k)
			}
		}
		data.Credentials = append(data.Credentials, ui.CredentialInfo{
			Name:  b.Name,
			Env:   names,
			Store: b.Store,
			Key:   b.Key,
		})
	}
}

// launchGateways returns ctx's converted gateways in the form key
// routes and harness-file writers read, with the endpoint in BaseURL.
func launchGateways(ctx config.Context) map[string]config.GatewayConfig {
	out := make(map[string]config.GatewayConfig, len(ctx.ConvertedGateways))
	for name, gw := range ctx.ConvertedGateways {
		if gw.URL != "" {
			gw.BaseURL = gw.URL
		}
		out[name] = gw
	}
	return out
}

// gatewayBindings plans the gateways harnessName injects: a slot
// harness the chosen one, a multi harness every gateway marked for it
// (the chosen one required, the others Optional). ctx is the profile
// with its gateways in launch form.
func gatewayBindings(ctx config.Context, harnessName string, choice Choice) []PlannedCredential {
	d, _ := harness.Lookup(harnessName)
	var names []string
	switch {
	case d.Reach == harness.ReachMulti:
		names = ctx.GatewayCandidates(harnessName)
	case d.Reach == harness.ReachSlot && choice.Value != "" && choice.Value != gatewayNone:
		names = []string{choice.Value}
	}
	var out []PlannedCredential
	for _, name := range names {
		gw := ctx.Gateways[name]
		binding := config.GatewayBinding(name, gw)
		route, ok := binding.Route(name, harnessName)
		if !ok {
			continue
		}
		pc := PlannedCredential{
			Name: name, Env: route.Env, Set: route.Set, Store: gw.Store, Key: gw.Key,
			Capabilities: binding.Capabilities,
			Optional:     d.Reach == harness.ReachMulti && name != choice.Value,
		}
		if sw := gw.SwitchSpec(); sw != nil {
			pc.Permit = sw.PermitEnv
		}
		out = append(out, pc)
	}
	return out
}
