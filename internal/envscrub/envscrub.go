// Package envscrub is the single registry of environment variables
// that must not leak from the user's shell into an agent: provider API
// keys, bearer/OAuth tokens, federation and cloud selectors, aide's own
// secret material, and (for launches that select a native config dir)
// harness config-dir redirects.
//
// Adding a name is a one-line change to the lists below. Harness
// config-dir redirects are not listed here; they are derived from the
// harness table (internal/harness ConfigEnvKeys).
//
// Limits: the registry can only match names it knows. Arbitrary
// variables holding credentials under unknown names pass through unless
// the user lists them (top-level scrub_env:), and files or keychains
// that scrubbed variables point at (~/.aws/credentials, gcloud ADC,
// system keychains) stay readable wherever the sandbox allows it.
package envscrub

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jskswamy/aide/internal/harness"
)

var validEnvPatternRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\*?$`)

// IsValidEnvPattern reports whether pattern is a valid environment variable
// name or single-trailing-wildcard prefix pattern (^[A-Za-z_][A-Za-z0-9_]*\*?$).
// A bare "*" is rejected.
func IsValidEnvPattern(pattern string) bool {
	return validEnvPatternRE.MatchString(pattern)
}

// MatchEnvPattern reports whether name matches pattern, where pattern is an
// exact variable name or a single trailing PREFIX_* wildcard validated by
// IsValidEnvPattern.
func MatchEnvPattern(pattern, name string) bool {
	if name == "" || !IsValidEnvPattern(pattern) {
		return false
	}
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return pattern == name
}

// MatchAnyEnvPattern reports whether name matches any pattern in patterns
// (exact variable name or trailing PREFIX_* wildcard).
func MatchAnyEnvPattern(patterns []string, name string) bool {
	for _, pat := range patterns {
		if MatchEnvPattern(pat, name) {
			return true
		}
	}
	return false
}

// PatternsOverlap reports whether two env patterns could match at least one
// common variable name. A bare "*" is treated as overlapping every valid pattern
// so defensive checks reject "*" consistently.
func PatternsOverlap(a, b string) bool {
	if a == "*" || b == "*" {
		return a != "" && b != ""
	}
	if !IsValidEnvPattern(a) || !IsValidEnvPattern(b) {
		return false
	}
	ap, aWild := strings.CutSuffix(a, "*")
	bp, bWild := strings.CutSuffix(b, "*")
	switch {
	case aWild && bWild:
		return strings.HasPrefix(ap, bp) || strings.HasPrefix(bp, ap)
	case aWild:
		return strings.HasPrefix(b, ap)
	case bWild:
		return strings.HasPrefix(a, bp)
	default:
		return a == b
	}
}

// providerSecretNames are secret-bearing provider credentials: API
// keys, bearer/OAuth tokens and auth-file/profile selectors. In a
// profile they are set only through credentials: bindings.
//
// Claude Code names follow https://code.claude.com/docs/en/env-vars,
// https://code.claude.com/docs/en/authentication and
// https://platform.claude.com/docs/en/manage-claude/wif-reference.
// Pi names follow https://pi.dev/docs/latest/providers (Pi's
// docs/providers.md).
var providerSecretNames = []string{
	// Anthropic / Claude Code
	"ANTHROPIC_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_REFRESH_TOKEN",
	"ANTHROPIC_PROFILE",
	"ANTHROPIC_IDENTITY_TOKEN",
	"ANTHROPIC_IDENTITY_TOKEN_FILE",
	"ANTHROPIC_FOUNDRY_API_KEY",
	"ANTHROPIC_FOUNDRY_AUTH_TOKEN",
	"ANTHROPIC_AWS_API_KEY",
	"AWS_BEARER_TOKEN_BEDROCK",
	// May carry an Authorization header.
	"ANTHROPIC_CUSTOM_HEADERS",
	// mTLS client key and its passphrase.
	"CLAUDE_CODE_CLIENT_KEY",
	"CLAUDE_CODE_CLIENT_KEY_PASSPHRASE",
	// OpenAI / Codex
	"CODEX_API_KEY",
	"CODEX_ACCESS_TOKEN",
	"OPENAI_API_KEY",
	"AZURE_OPENAI_API_KEY",
	// Other model providers
	"GEMINI_API_KEY",
	"GOOGLE_API_KEY",
	"OPENROUTER_API_KEY",
	"MISTRAL_API_KEY",
	"GROQ_API_KEY",
	"XAI_API_KEY",
	"DEEPSEEK_API_KEY",
	// Pi's remaining providers
	"ANTHROPIC_OAUTH_TOKEN",
	"ANT_LING_API_KEY",
	"NVIDIA_API_KEY",
	"GOOGLE_CLOUD_API_KEY",
	"COPILOT_GITHUB_TOKEN",
	"CEREBRAS_API_KEY",
	"CLOUDFLARE_API_KEY",
	"AI_GATEWAY_API_KEY",
	"ZAI_API_KEY",
	"ZAI_CODING_CN_API_KEY",
	"OPENCODE_API_KEY",
	"RADIUS_API_KEY",
	"TYPESAFE_API_KEY",
	"HF_TOKEN",
	"FIREWORKS_API_KEY",
	"TOGETHER_API_KEY",
	"BASETEN_API_KEY",
	"KIMI_API_KEY",
	"META_API_KEY",
	"MINIMAX_API_KEY",
	"MINIMAX_CN_API_KEY",
	"MOONSHOT_API_KEY",
	"QWEN_TOKEN_PLAN_API_KEY",
	"QWEN_TOKEN_PLAN_CN_API_KEY",
	"XIAOMI_API_KEY",
	"XIAOMI_TOKEN_PLAN_CN_API_KEY",
	"XIAOMI_TOKEN_PLAN_AMS_API_KEY",
	"XIAOMI_TOKEN_PLAN_SGP_API_KEY",
	// Oh My Pi (omp) auth broker and additional providers
	"OMP_AUTH_BROKER_TOKEN",
	"OPENAI_CODEX_OAUTH_TOKEN",
	"XAI_OAUTH_TOKEN",
	"QWEN_OAUTH_TOKEN",
	"QWEN_PORTAL_API_KEY",
	"HUGGINGFACE_HUB_TOKEN",
	"CURSOR_ACCESS_TOKEN",
	"CURSOR_API_KEY",
	"CLINE_API_KEY",
	"COMMAND_CODE_API_KEY",
	"COMMANDCODE_API_KEY",
	"CHARM_HYPER_API_KEY",
	"HYPER_API_KEY",
	"KILO_API_KEY",
	"ZHIPU_API_KEY",
	"UMANS_AI_CODING_PLAN_API_KEY",
	"MINIMAX_CODE_API_KEY",
	"MINIMAX_CODE_CN_API_KEY",
	"ABLITERATION_API_KEY",
	"ABLIT_KEY",
	"STEPFUN_API_KEY",
	"HELMCODE_API_KEY",
	"WAFER_SERVERLESS_API_KEY",
	"YOLO_AUTO_API_KEY",
	"SINGULARITYAPI_DEV_API_KEY",
	"SINGULARITYAPI_TECH_API_KEY",
	"SCW_SECRET_KEY",
	"SCW_API_KEY",
	"CLOUDFLARE_AI_GATEWAY_API_KEY",
	"CLOUDFLARE_API_TOKEN",
	"CLOUDFLARE_AUTH_TOKEN",
	"SNOWFLAKE_PAT",
	"VERCEL_AI_GATEWAY_API_KEY",
	"DEEPINFRA_API_KEY",
	"SILICONFLOW_API_KEY",
	"SILICONFLOW_CN_API_KEY",
	"SAMBANOVA_API_KEY",
	"LITELLM_API_KEY",
	"VENICE_API_KEY",
	"NOVITA_API_KEY",
	"NANO_GPT_API_KEY",
	"MODULAR_API_KEY",
	"INCEPTION_API_KEY",
	"DEVIN_API_KEY",
	"ZENMUX_API_KEY",
	"QIANFAN_API_KEY",
	"ALIBABA_CODING_PLAN_API_KEY",
	"ALIBABA_TOKEN_PLAN_API_KEY",
	"BAILIAN_TOKEN_PLAN_API_KEY",
	"CORAL_API_KEY",
	"CORALBRICKS_API_KEY",
	"COREWEAVE_API_KEY",
	"WANDB_API_KEY",
	"SAKANA_API_KEY",
	"FUGU_API_KEY",
	"AIAND_API_KEY",
	"GMI_API_KEY",
	"MODEL_API_KEY",
	"FIREPASS_API_KEY",
	"SYNTHETIC_API_KEY",
	"AIMLAPI_API_KEY",
	"OLLAMA_CLOUD_API_KEY",
	"OLLAMA_API_KEY",
	"LM_STUDIO_API_KEY",
	"LLAMA_CPP_API_KEY",
	"VLLM_API_KEY",
}

// providerSelectorNames are non-secret provider selectors, endpoints and
// federation identifiers. A profile may set them in env: as ordinary
// configuration; an inherited shell value is still scrubbed.
var providerSelectorNames = []string{
	"ANTHROPIC_FEDERATION_RULE_ID",
	"ANTHROPIC_ORGANIZATION_ID",
	"ANTHROPIC_SERVICE_ACCOUNT_ID",
	"ANTHROPIC_WORKSPACE_ID",
	"ANTHROPIC_AWS_WORKSPACE_ID",
	"ANTHROPIC_VERTEX_PROJECT_ID",
	"CLAUDE_CODE_OAUTH_SCOPES",
	"CLAUDE_CODE_CLIENT_CERT",
	// Where Anthropic profiles (keyless Console sign-in, ant CLI) live;
	// a profile may point it inside its own config dir.
	"ANTHROPIC_CONFIG_DIR",
	"CLAUDE_CODE_USE_BEDROCK",
	"CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY",
	"CLAUDE_CODE_USE_ANTHROPIC_AWS",
	"CLAUDE_CODE_USE_MANTLE",
	"CLAUDE_CODE_SKIP_BEDROCK_AUTH",
	"CLAUDE_CODE_SKIP_VERTEX_AUTH",
	"CLAUDE_CODE_SKIP_FOUNDRY_AUTH",
	"CLAUDE_CODE_SKIP_MANTLE_AUTH",
	"CLAUDE_CODE_SKIP_ANTHROPIC_AWS_AUTH",
	// Turns on Claude Code's /model discovery against ANTHROPIC_BASE_URL.
	"CLAUDE_CODE_ENABLE_GATEWAY_MODEL_DISCOVERY",
	// Pi's provider selectors
	"AZURE_OPENAI_DEPLOYMENT_NAME_MAP",
	"AZURE_OPENAI_API_VERSION",
	"GOOGLE_CLOUD_LOCATION",
	// Claude Code's Vertex region.
	"CLOUD_ML_REGION",
	// Oh My Pi (omp) auth broker and provider selectors
	"OMP_AUTH_BROKER_ACCOUNT_POOL_FILE",
	"OMP_AUTH_BROKER_SNAPSHOT_CACHE",
	"OMP_AUTH_BROKER_SNAPSHOT_TTL_MS",
	"SNOWFLAKE_ACCOUNT",
	"COREWEAVE_PROJECT",
	"WANDB_INFERENCE_PROJECT",
}

// providerEndpointNames are where a provider key is sent. They are
// provider selectors too; a profile sets them in a credential route's
// set: so an endpoint never receives another binding's key.
var providerEndpointNames = []string{
	"OPENAI_BASE_URL",
	"OPENAI_API_BASE",
	"ANTHROPIC_BASE_URL",
	"ANTHROPIC_BEDROCK_BASE_URL",
	"ANTHROPIC_BEDROCK_MANTLE_BASE_URL",
	"ANTHROPIC_AWS_BASE_URL",
	"ANTHROPIC_VERTEX_BASE_URL",
	"ANTHROPIC_FOUNDRY_BASE_URL",
	"ANTHROPIC_FOUNDRY_RESOURCE",
	"AZURE_OPENAI_ENDPOINT",
	"AZURE_OPENAI_BASE_URL",
	"AZURE_OPENAI_RESOURCE_NAME",
	"GOOGLE_GEMINI_BASE_URL",
	"CLOUDFLARE_ACCOUNT_ID",
	"CLOUDFLARE_GATEWAY_ID",
	"OMP_AUTH_BROKER_URL",
	"FOUNDRY_BASE_URL",
	"LITELLM_BASE_URL",
	"OLLAMA_BASE_URL",
	"OLLAMA_HOST",
	"LM_STUDIO_BASE_URL",
	"LLAMA_CPP_BASE_URL",
	"SAKANA_BASE_URL",
	"FUGU_BASE_URL",
}

// cloudNames are ambient cloud credentials and selectors. A trailing
// "*" matches a prefix. Unlike provider names, an active capability's
// env_allow (e.g. aws, gcp) may re-admit them: the user granted that
// cloud access to the agent explicitly.
var cloudNames = []string{
	"AWS_*",
	"CLOUDSDK_*",
	"GOOGLE_APPLICATION_CREDENTIALS",
	"GOOGLE_CLOUD_PROJECT",
	"GCLOUD_PROJECT",
	// Azure default credential chain (Microsoft Foundry).
	"AZURE_CLIENT_ID",
	"AZURE_TENANT_ID",
	"AZURE_CLIENT_SECRET",
	"AZURE_CLIENT_CERTIFICATE_PATH",
	"AZURE_CLIENT_CERTIFICATE_PASSWORD",
	"AZURE_FEDERATED_TOKEN_FILE",
	"AZURE_USERNAME",
	"AZURE_PASSWORD",
}

// gatewayKeyNames are the per-gateway key variables aide injects. An
// inherited value is never passed through.
var gatewayKeyNames = []string{"AIDE_GW_*"}

// secretMaterialNames are aide's own secret-decryption inputs. They are
// scrubbed on every route, including the no-config passthrough.
var secretMaterialNames = []string{
	"SOPS_AGE_KEY*",
}

// protocolSecretNames are aide's terminal-protocol authentication tokens.
// Pinned unconditionally in Credentials() so no capability or --clean-env
// override can pass the outer terminal's token into a restricted child.
var protocolSecretNames = []string{
	"OSC7577_TOKEN",
}

// internalTrackingNames are host-side session-tracking control keys that must
// never leak into child processes or be re-admitted by env_allow.
var internalTrackingNames = []string{
	"AIDE_AGY_LOG_FILE",
	"AIDE_CHILD_PID",
}

// multiplexerNames are terminal multiplexer control variables scrubbed by
// default during launch unless the matching opt-in capability (rex, herdr,
// tmux, wezterm, zellij, kitty) re-admits them via Permit.
var multiplexerNames = []string{
	// Rex
	"REX_SERVER",
	"REX_BLOCK",
	"REX_BIN_DIR",
	"REX_PANE",
	"REX_SESSION",
	"REX_TAB",
	// Herdr
	"HERDR_*",
	// tmux
	"TMUX",
	"TMUX_PANE",
	"TMUX_TMPDIR",
	// WezTerm
	"WEZTERM_UNIX_SOCKET",
	"WEZTERM_PANE",
	"WEZTERM_EXECUTABLE",
	"WEZTERM_CONFIG_FILE",
	"WEZTERM_CONFIG_DIR",
	// Zellij
	"ZELLIJ",
	"ZELLIJ_SESSION_NAME",
	"ZELLIJ_PANE_ID",
	"ZELLIJ_SOCKET_DIR",
	// Kitty
	"KITTY_LISTEN_ON",
	"KITTY_WINDOW_ID",
	"KITTY_PUBLIC_KEY",
	"KITTY_PID",
}

// MultiplexerNames returns a copy of the terminal multiplexer environment
// variable patterns scrubbed by default during launch.
func MultiplexerNames() []string {
	return slices.Clone(multiplexerNames)
}

// IsProviderSecretName reports whether name is a secret-bearing
// provider credential (API key, token, auth-file or profile selector).
// Such names reach an agent only through an explicit credential
// binding, never through a profile's general env:.
func IsProviderSecretName(name string) bool {
	return slices.Contains(providerSecretNames, name)
}

// IsProviderSelectorName reports whether name is a non-secret provider
// selector or endpoint, which a profile may set in env:.
func IsProviderSelectorName(name string) bool {
	return slices.Contains(providerSelectorNames, name) || IsProviderEndpointName(name)
}

// IsProviderEndpointName reports whether name is a provider endpoint:
// a variable that decides where a provider key is sent.
func IsProviderEndpointName(name string) bool {
	return slices.Contains(providerEndpointNames, name)
}

// IsProviderName reports whether name is a provider credential or a
// provider selector/endpoint. Repository config may set neither.
func IsProviderName(name string) bool {
	return IsProviderSecretName(name) || IsProviderSelectorName(name)
}

// IsSecretMaterialName reports whether name is aide's own secret
// material: any SOPS_AGE_KEY* variable.
func IsSecretMaterialName(name string) bool {
	if strings.HasPrefix(name, "SOPS_AGE_KEY") {
		return true
	}
	return slices.Contains(secretMaterialNames, name)
}

// IsProtocolSecretName reports whether name is an aide terminal-protocol
// authentication secret (such as OSC7577_TOKEN).
func IsProtocolSecretName(name string) bool {
	return slices.Contains(protocolSecretNames, name)
}

// nameSet holds exact names and prefixes (entries ending in "*").
type nameSet struct {
	exact    map[string]bool
	prefixes []string
}

func (n nameSet) with(names ...string) nameSet {
	out := nameSet{exact: maps.Clone(n.exact), prefixes: slices.Clone(n.prefixes)}
	if out.exact == nil {
		out.exact = map[string]bool{}
	}
	for _, name := range names {
		if p, ok := strings.CutSuffix(name, "*"); ok {
			if p != "" && !slices.Contains(out.prefixes, p) {
				out.prefixes = append(out.prefixes, p)
			}
			continue
		}
		if name != "" {
			out.exact[name] = true
		}
	}
	return out
}

func (n nameSet) matches(name string) bool {
	if n.exact[name] {
		return true
	}
	for _, p := range n.prefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// matchesPattern reports whether pattern overlaps any entry in n. A bare "*"
// overlaps any non-empty set.
func (n nameSet) matchesPattern(pattern string) bool {
	if pattern == "*" {
		return len(n.exact) > 0 || len(n.prefixes) > 0
	}
	if !IsValidEnvPattern(pattern) {
		return false
	}
	if prefix, ok := strings.CutSuffix(pattern, "*"); ok {
		for k := range n.exact {
			if strings.HasPrefix(k, prefix) {
				return true
			}
		}
		for _, np := range n.prefixes {
			if strings.HasPrefix(prefix, np) || strings.HasPrefix(np, prefix) {
				return true
			}
		}
		return false
	}
	return n.matches(pattern)
}

var (
	staticPinnedNames              nameSet
	staticPermittableNames         nameSet
	staticWildcardPermittableNames nameSet
)

func init() {
	staticPinnedNames = nameSet{}.
		with(secretMaterialNames...).
		with(protocolSecretNames...).
		with(internalTrackingNames...).
		with(gatewayKeyNames...).
		with(providerSelectorNames...).
		with(providerEndpointNames...).
		with(ConfigDirRedirects()...)
	staticPermittableNames = nameSet{}.with(cloudNames...).with(multiplexerNames...).with(providerSecretNames...)
	staticWildcardPermittableNames = nameSet{}.with(cloudNames...).with(multiplexerNames...)
}

// IsInternalTrackingName reports whether name is a host-side session-tracking
// control variable (such as AIDE_AGY_LOG_FILE or AIDE_CHILD_PID) that must
// never leak into child processes or be re-admitted by env_allow.
func IsInternalTrackingName(name string) bool {
	return slices.Contains(internalTrackingNames, name)
}

// IsPinnedEnvKey reports whether key belongs to any inviolable pinned category
// (provider selectors/endpoints, SOPS_AGE_KEY*, OSC7577_TOKEN, internal
// host-tracking keys AIDE_AGY_LOG_FILE and AIDE_CHILD_PID, AIDE_GW_*, or
// harness ConfigDirRedirects).
func IsPinnedEnvKey(key string) bool {
	if key == "" {
		return false
	}
	return staticPinnedNames.matches(key)
}

// MatchesPinnedPattern reports whether pattern ("*" or exact/PREFIX_* pattern)
// matches any pinned variable in IsPinnedEnvKey.
func MatchesPinnedPattern(pattern string) bool {
	return staticPinnedNames.matchesPattern(pattern)
}

// MatchesPermittablePattern reports whether pattern ("*" or exact/PREFIX_*
// pattern) matches any ambient cloudNames, multiplexerNames, or
// providerSecretNames entry.
func MatchesPermittablePattern(pattern string) bool {
	return staticPermittableNames.matchesPattern(pattern)
}

// ValidateEnvAllowPattern validates an env_allow pattern (`NAME` or `PREFIX_*`).
// When projectScoped is true (repository `.aide.yaml`), cloud, multiplexer, and
// provider credential patterns are also rejected.
func ValidateEnvAllowPattern(pattern string, projectScoped bool) error {
	if !IsValidEnvPattern(pattern) {
		return fmt.Errorf("invalid env pattern %q (expected NAME or PREFIX_*)", pattern)
	}
	if MatchesPinnedPattern(pattern) {
		return fmt.Errorf("pattern %q cannot override pinned secret, gateway, provider endpoint/selector, or config-dir variables", pattern)
	}
	if projectScoped && MatchesPermittablePattern(pattern) {
		return fmt.Errorf("pattern %q cannot re-admit cloud, multiplexer, or provider credential variables in project config (.aide.yaml); use --global or a user capability", pattern)
	}
	return nil
}

// Registry is a set of variable names (exact, or prefix when ending in
// "*") to scrub. Pinned names are always scrubbed; other names can be
// exempted with Permit. The zero value scrubs nothing. Methods never
// mutate the receiver.
type Registry struct {
	pinned    nameSet
	names     nameSet
	permitted nameSet
}

// New returns a registry of names.
func New(names ...string) Registry { return Registry{}.With(names...) }

// Credentials returns the registry for a configured launch: provider
// keys and tokens, federation and cloud selectors, protocol secrets,
// internal host-tracking keys (AIDE_AGY_LOG_FILE, AIDE_CHILD_PID), and
// secret material. Cloud names (and multiplexer names when layered with
// With(MultiplexerNames()...)) can be exempted with Permit via exact names
// or PREFIX_* wildcards; providerSecretNames can be exempted with Permit
// via exact variable names only.
func Credentials() Registry {
	return Registry{}.Pin(secretMaterialNames...).Pin(protocolSecretNames...).Pin(internalTrackingNames...).Pin(gatewayKeyNames...).Pin(providerSelectorNames...).Pin(providerEndpointNames...).With(providerSecretNames...).With(cloudNames...)
}

// ConfigDirRedirects returns, sorted, every harness config-dir redirect
// variable from the harness table. Scrub them only when the launch
// selects its own native config dir: otherwise a shell-exported
// redirect is the user's explicit global choice.
func ConfigDirRedirects() []string {
	seen := map[string]bool{}
	for _, d := range harness.All() {
		for _, k := range d.ConfigEnvKeys {
			seen[k] = true
		}
	}
	return slices.Sorted(maps.Keys(seen))
}

// With returns a copy of r that also matches names.
func (r Registry) With(names ...string) Registry {
	r.names = r.names.with(names...)
	return r
}

// Pin returns a copy of r that always matches names: Permit cannot
// exempt them. Provider credentials, secret material and the user's
// scrub_env names are pinned.
func (r Registry) Pin(names ...string) Registry {
	r.pinned = r.pinned.with(names...)
	return r
}

// Permit returns a copy of r that no longer matches those of names that
// are permitted:
//   - ambient cloud and multiplexer variables support both exact names and
//     PREFIX_* wildcards (intersected strictly against cloudNames and
//     multiplexerNames);
//   - providerSecretNames (e.g. GEMINI_API_KEY) support exact variable names
//     only — wildcards like AWS_* or GEMINI_* never re-admit provider secrets.
//
// Pinned names (SOPS_AGE_KEY*, OSC7577_TOKEN, internal host-tracking keys
// AIDE_AGY_LOG_FILE and AIDE_CHILD_PID, AIDE_GW_*, provider selectors and
// endpoints, ConfigDirRedirects, and user scrub_env) stay matched whenever
// they were pinned.
func (r Registry) Permit(patterns ...string) Registry {
	permitted := r.permitted
	for _, p := range patterns {
		if !IsValidEnvPattern(p) {
			continue
		}
		if prefix, isWild := strings.CutSuffix(p, "*"); isWild {
			// Intersect p exclusively against cloudNames and multiplexerNames so a
			// broad prefix never exempts pinned keys, provider secrets (such as
			// AWS_BEARER_TOKEN_BEDROCK), or arbitrary non-cloud names.
			for k := range staticWildcardPermittableNames.exact {
				if strings.HasPrefix(k, prefix) {
					permitted = permitted.with(k)
				}
			}
			for _, np := range staticWildcardPermittableNames.prefixes {
				switch {
				case strings.HasPrefix(prefix, np):
					permitted = permitted.with(p)
				case strings.HasPrefix(np, prefix):
					permitted = permitted.with(np + "*")
				}
			}
			continue
		}
		if staticPermittableNames.matches(p) {
			permitted = permitted.with(p)
		}
	}
	r.permitted = permitted
	return r
}

// Matches reports whether name is scrubbed by r.
func (r Registry) Matches(name string) bool {
	if r.pinned.matches(name) {
		return true
	}
	if IsProviderSecretName(name) {
		return !r.permitted.exact[name] && r.names.matches(name)
	}
	return !r.permitted.matches(name) && r.names.matches(name)
}

// MatchingNames returns, sorted, the keys of env that r matches. Used
// to flag legacy env: entries that carry credentials.
func (r Registry) MatchingNames(env map[string]string) []string {
	var out []string
	for k := range env {
		if r.Matches(k) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// ScrubCredentials returns env (KEY=VALUE entries) without the entries
// whose names reg or extra match. extra holds user-configured names in
// the same exact-or-prefix form; they are pinned, so no Permit on reg
// re-admits them. env is not modified.
func ScrubCredentials(env []string, reg Registry, extra []string) []string {
	if len(extra) > 0 {
		reg = reg.Pin(extra...)
	}
	out := make([]string, 0, len(env))
	for _, e := range env {
		k, _, _ := strings.Cut(e, "=")
		if !reg.Matches(k) {
			out = append(out, e)
		}
	}
	return out
}
