# Gateway Model Capabilities & Harness Config Enrichment

**Date:** 2026-12-16
**Status:** Approved
**Review mode:** Full — user selected Engineering Goldfish Method (EGM) + Ponytail | Scope: `internal/gateway` model capability discovery, cache schema v2, and Pi/OMP/OpenCode writers | Review status: Approved

---

## 1. Problem & Intent

When `aide` discovers models from a configured LLM gateway (`/v1/models`) and writes per-harness model configs (`models.json` for Pi, `models.yml` for Oh My Pi, `opencode.jsonc` for OpenCode), it drops all capability metadata and writes only `id`, `name`, `contextWindow`, and `maxTokens`.

This causes four concrete user-facing bugs:

1. **Thinking / reasoning is disabled in Pi, OMP, and OpenCode**:
   - Pi (`pi-coding-agent 1.10.0`, `provider-composer.js`) defaults `reasoning` to `false`. Without `"reasoning": true`, `/thinking` and thinking-level controls are completely disabled for every gateway model.
   - Oh My Pi (`omp 19.7.0`) likewise defaults `reasoning` to `false` in `models.yml`.
   - OpenCode (`opencode 2.5.1`, `Config.Model`) requires `capabilities.reasoning: { "supported": true }` to expose reasoning/thinking controls on custom provider models.
   - On `anthropic-messages` gateways, Pi 1.10.0 sends legacy budget-based thinking (`thinking: { type: "enabled", budget_tokens }`) and `temperature` unless `compat.forceAdaptiveThinking: true` and `compat.supportsTemperature: false` are set. Newer Claude models (Opus 4.6+/4.7+, Sonnet 4.6+/5.x, Haiku 5.5+) reject legacy budget thinking and/or `temperature` with HTTP 400 errors.
2. **Vision / image attachments are disabled in Pi and OMP**:
   - Both Pi and OMP default `input` to `["text"]`. Omitting `input` blocks image attachments for every gateway model. (OpenCode already defaults `capabilities.input` to `["text", "image"]`.)
3. **Anthropic's `max_input_tokens` is ignored**:
   - `parseModels` in `internal/gateway/fetch.go` checks `max_context_tokens`, `context_window`, and `context_length`, missing Anthropic's `max_input_tokens`. Anthropic-compatible gateways returning `max_input_tokens` get `ContextWindow = 0` and fall back to Pi's 128K default instead of 200K/1M.
4. **Pricing is missing in Pi, OMP, and OpenCode**:
   - `fetch.go` already parses `Model.Cost` (`InputPerMtok`, `OutputPerMtok`) for Claude's `modelPicker`, but Pi, OMP, and OpenCode writers omit `cost`, leaving session cost tracking at `$0`.

---

## 2. Goals, Non-Goals, and Anti-Goals

### Goals
- Parse reasoning/thinking, image-input capability, `max_input_tokens`, and cache read/write pricing from `/v1/models` responses across Anthropic, OpenRouter, LiteLLM, and generic/models.dev shapes.
- Fall back to a conservative, prefix-stripping model-ID matcher when a gateway omits capability metadata (e.g. OpenAI `/v1/models` or minimal corporate proxies), while always letting explicit gateway metadata win.
- Emit complete model capability entries in Pi (`models.json`), OMP (`models.yml`), and OpenCode (`opencode.jsonc`), including Anthropic-specific Pi `compat` flags (`forceAdaptiveThinking`, `supportsTemperature: false`) scoped strictly to `anthropic-messages` gateways.
- Bump gateway cache schema version (`schema_version: 2`) so existing v1 caches automatically refresh on next launch or `aide gateway sync` (with existing offline fallback preserved).
- Ensure `InspectHarness` / `mismatch()` detects drift on all newly emitted fields so existing harness configs are rewritten on sync/launch.

### Non-Goals
- Adding new wire protocols (such as native `google-generative-ai`) to `gatewaypreset.API`. (`aide` presets use `anthropic-messages`, `openai-chat` — mapped to Pi/OMP's `openai-completions` — and `openai-responses`.) Gemini and other models continue to work through `openai-chat` / `openai-responses` gateways (OpenRouter, LiteLLM, corporate proxies).
- Changing `config.yaml` schema or adding per-model user override knobs to `GatewayConfig`.
- Modifying Claude Code's `modelPicker` format (`model`, `label`, `description`) or Codex's `[model_providers.*]` (neither carries per-model capability fields).
- Fetching external catalogs (e.g. `models.dev`) at sync or launch time.

### Anti-Goals
- **No external network calls**: `aide` must only ever talk to the configured gateway's `ModelsURL()` (preserves airgapped/corporate sandbox posture and strict host-isolation invariant).
- **No untrusted strings passed through**: capability fields emitted into harness configs must be strictly typed booleans, finite non-negative floats, or allowlisted constants (`["text", "image"]`), never raw upstream strings.
- **No silent breakage of existing offline/cached launches**: v1 cache files (`schema_version == 0`) must still deserialize cleanly and serve as fallback if the gateway is unreachable during refresh.

---

## 3. Architecture & Grounding Evidence

### Provenance
- **Code revision**: `5a33935` (clean working tree)
- **Analysis method**: Scoped direct source inspection (`codebase-memory-mcp` unavailable in toolset) plus direct schema verification against installed harness binaries (`pi-coding-agent 1.10.0`, `omp 19.7.0`, `opencode 2.5.1`, `codex 0.178.0`, `claude-code 2.1.348`).
- **Analyzed paths**:
  - `internal/gateway/model.go` — `Model`, `ModelCost`, `CachedCatalogue`
  - `internal/gateway/fetch.go` — `FetchModels`, `parseModels`, `parseCost`, `newModelCost`, `firstInt`
  - `internal/gateway/cache.go` — `ReadCache`, `WriteCache`, `IsExpired`
  - `internal/gateway/sync.go` — `Sync`
  - `internal/gateway/writers.go` — `piFile`, `ompFile`, `openCodeFile`, `claudeFile`, `codexFile`
  - `internal/gateway/endpoint.go` — `EndpointSpec`, `Endpoint`
  - `internal/launcher/gateway.go` — `syncGateway` (calls `IsExpired`, `Sync`, `InspectHarness`, `MaterializeHarness`)
  - `cmd/aide/gateway.go` — `aide gateway list` / `aide gateway sync` / `applyGatewayEdit` (which constructs a fresh `verifiedCat` on live-sync edits and relocates `oldCat` on metadata-only edits)
  - `docs/configuration.md` — gateway agent file reference table
- **Coverage gaps**: None within `internal/gateway` and its callers.

### Observed Structure & Reuse
- `internal/gateway` is self-contained: `FetchModels` → `CachedCatalogue` → `MaterializeHarness` / `InspectHarness`.
- `internal/launcher/gateway.go` (`syncGateway`) already treats `gateway.IsExpired(cat, ttl, now)` as the single refresh trigger with graceful offline fallback to `cat` when `Sync` fails.
- `internal/gateway/writers.go` already owns per-harness serialization and drift detection (`mismatch()`), with `piFile`, `ompFile`, and `openCodeFile` as the three harnesses writing per-model entries.
- `cmd/aide/gateway.go` (`GatewayListEntry.Models []gateway.Model`) serializes `gateway.Model` directly in `aide gateway list --models --format json`; the new `omitempty` fields surface there automatically in a backward-compatible way.

---

## 4. Approaches Considered

### Approach A — Parse `/v1/models` + conservative model-ID fallback *(Selected)*
Parse explicit capability metadata from `/v1/models` (Anthropic, OpenRouter, LiteLLM, generic/models.dev), and fall back to a small, prefix-stripping model-ID matcher when a gateway omits capability fields.
- **Pros**: Zero extra network calls, zero binary bloat, works in airgapped/corporate proxy environments, explicit gateway metadata always wins.
- **Cons**: Small model-family matcher table to maintain as major new model generations ship.

### Approach B — Strictly parse `/v1/models` only (no fallback)
Only set `reasoning`, `input`, and `compat` when explicitly present in `/v1/models`.
- **Rejected because**: OpenAI's `/v1/models` returns only `{id, object, created, owned_by}`, and many corporate/custom proxies strip metadata. Pi thinking and vision would remain broken on those gateways.

### Approach C — Enrich from `models.dev` (live fetch or embedded snapshot)
Look up each model ID in `models.dev` to fill in capabilities, limits, and pricing.
- **Rejected because**: Live fetch violates `aide`'s gateway host-isolation and airgapped/sandbox guarantees; an embedded catalog bloats the binary and drifts between `aide` releases.

---

## 5. Detailed Design

### 5.1 Data Model (`internal/gateway/model.go`)

Extend `ModelCost`, `Model`, and `CachedCatalogue` with backward-compatible `omitempty` JSON fields:

```go
// CurrentCacheSchemaVersion is bumped when CachedCatalogue/Model gains
// fields that require re-fetching /v1/models to populate.
const CurrentCacheSchemaVersion = 2

type ModelCost struct {
    InputPerMtok      float64 `json:"input_per_mtok"`
    OutputPerMtok     float64 `json:"output_per_mtok"`
    CacheReadPerMtok  float64 `json:"cache_read_per_mtok,omitempty"`
    CacheWritePerMtok float64 `json:"cache_write_per_mtok,omitempty"`
}

type Model struct {
    ID                 string     `json:"id"`
    DisplayName        string     `json:"display_name"`
    Provider           string     `json:"provider,omitempty"`
    ContextWindow      int        `json:"context_window,omitempty"`
    MaxOutputTokens    int        `json:"max_output_tokens,omitempty"`
    Cost               *ModelCost `json:"cost,omitempty"`
    Reasoning          bool       `json:"reasoning,omitempty"`
    SupportsImages     bool       `json:"supports_images,omitempty"`
    AdaptiveThinking   bool       `json:"adaptive_thinking,omitempty"`
    RejectsTemperature bool       `json:"rejects_temperature,omitempty"`
}

type CachedCatalogue struct {
    SchemaVersion int       `json:"schema_version,omitempty"`
    Profile       string    `json:"profile"`
    Gateway       string    `json:"gateway"`
    BaseURL       string    `json:"base_url"`
    FetchedAt     time.Time `json:"fetched_at"`
    Models        []Model   `json:"models"`
}
```

**Design choices**:
- `SupportsImages bool` (rather than `Input []string`) keeps `Model` comparable in Go (`==`, `slices.Equal`) and enforces an allowlist by construction — untrusted gateway modality strings can never enter harness config files.
- `AdaptiveThinking` and `RejectsTemperature` are normalized on `Model` so Pi's writer stays purely declarative and deterministic.
- Invariant: `AdaptiveThinking` is always `false` whenever `Reasoning` is `false`.

### 5.2 Cache Schema Versioning (`internal/gateway/cache.go`, `sync.go`, `cmd/aide/gateway.go`)

- **`WriteCache` MUST NOT mutate `cat.SchemaVersion`.** `applyGatewayEdit` (`cmd/aide/gateway.go`) relocates an existing `oldCat` on metadata-only edits (`--name`, `--ttl`, `--agents`) without re-fetching `/v1/models`; preserving `cat.SchemaVersion` ensures a relocated v1 cache (`SchemaVersion == 0`) stays v1 and still refreshes on next launch/sync.
- Set `SchemaVersion: CurrentCacheSchemaVersion` explicitly at fresh-fetch construction sites only:
  - `Sync` (`internal/gateway/sync.go`)
  - `verifiedCat` in `applyGatewayEdit` (`cmd/aide/gateway.go`, constructed right after a live `FetchModels` call)
- `IsExpired(cat, ttl, now)` returns `true` when `cat == nil || cat.SchemaVersion < CurrentCacheSchemaVersion || now.Sub(cat.FetchedAt) > ttl`.
- Consequence: pre-existing v1 caches (`SchemaVersion == 0`) deserialize cleanly in `ReadCache`, trigger a refresh on the next `aide` launch or `aide gateway sync`, and still act as offline fallback if the gateway is unreachable.
- In `internal/launcher/gateway.go` (`syncGateway`), when `cat != nil && cat.SchemaVersion < CurrentCacheSchemaVersion`, log `"cache schema outdated; refreshing models..."` instead of `"cache expired (last synced ...)"` to avoid confusing users whose cache age is shorter than TTL.

### 5.3 Model Discovery & Fallback (`internal/gateway/fetch.go`)

#### Context window & `firstInt` hardening
Extend `firstInt` lookup to include Anthropic's `max_input_tokens`:
```go
ContextWindow: firstInt(e, "max_context_tokens", "context_window", "context_length", "max_input_tokens"),
```
Update `firstInt` to skip non-positive (`f <= 0`), non-finite (`math.IsNaN`/`math.IsInf`), or out-of-range (`f > math.MaxInt32`) values so `{"context_window": 0, "max_input_tokens": 200000}` falls through to `200000` and huge JSON floats cannot overflow `int`.

#### Cache pricing in `parseCost`
- `ModelCost` is only populated when **both** `input` and `output` prices are present and valid (cache-only pricing without input/output returns `nil`).
- Optional cache read/write rates are extracted when present, scaled (`× 1e6` for per-token schemas), rounded via `roundPrice`, and individually sanitized: if `math.IsNaN(v) || math.IsInf(v, 0) || v < 0`, clamp that optional rate to `0` so `+Inf` never reaches `json.Marshal`.
- Schema sources (evaluated in existing `parseCost` order):
  - **OpenRouter (`pricing`)**: `input_cache_read` / `cache_read`, `input_cache_write` / `cache_write` (USD/token × `1e6`)
  - **LiteLLM**: `cache_read_input_token_cost`, `cache_creation_input_token_cost` (USD/token × `1e6`) — check top-level `e` first, falling back to `model_info` if absent at top-level
  - **models.dev / Pi / OpenCode (`cost`)**: `cache_read` / `cacheRead`, `cache_write` / `cacheWrite` (USD/Mtok)

#### Explicit capability parsing (precedence over fallback)
Each capability parser returns `(value bool, known bool)` and evaluates sources **strictly top-to-bottom** (first `known == true` wins). An explicit `false` (`(false, true)`) is respected and never overridden by the model-ID fallback.

1. **`parseReasoning(e map[string]any) (bool, bool)`** (top-to-bottom):
   1. Top-level booleans: `reasoning`, `supports_reasoning`, `supports_thinking`, `thinking`, `extended_thinking`
   2. `model_info.supports_reasoning` (bool — LiteLLM)
   3. `capabilities.reasoning`: `bool` → `(b, true)`; or object with `supported: bool` → `(supported, true)`
   4. `capabilities.thinking` (Anthropic `/v1/models`):
      - `bool` → `(b, true)`
      - object with `supported: bool` → `(supported, true)`
      - object with `types` map (`map[string]any`): if any key other than `"disabled"` has `supported: true`, return `(true, true)`; otherwise if any entry in `types` has a `bool` `supported` field (including `disabled: {supported: true}` or all entries `supported: false`), return `(false, true)`; otherwise `(false, false)`.
   5. `supported_parameters` (`[]any` — OpenRouter): only if the slice contains at least one string element, return `(contains("reasoning" | "include_reasoning" | "reasoning_effort"), true)`.

2. **`parseSupportsImages(e map[string]any) (bool, bool)`** (top-to-bottom):
   1. Top-level booleans: `supports_vision`, `vision`, `image_input`
   2. `model_info.supports_vision` (bool — LiteLLM)
   3. `capabilities.image_input`: `bool` → `(b, true)`; or object with `supported: bool` → `(supported, true)`
   4. `architecture.input_modalities` (OpenRouter), `modalities.input` (models.dev), or `input` (Pi/OMP): only if the slice contains at least one string element, return `(contains("image"), true)`.

3. **`parseAdaptiveThinking(e map[string]any) (bool, bool)`**:
   - `capabilities.thinking.types.adaptive.supported` (bool — Anthropic `/v1/models`) → `(b, true)`.

4. **`parseRejectsTemperature(e map[string]any) (bool, bool)`**:
   - `capabilities.temperature.supported` (bool): if `false`, return `(true, true)`; if `true`, return `(false, true)`.

5. **Post-parse invariant**:
   - After resolving explicit + fallback values, enforce `if !m.Reasoning { m.AdaptiveThinking = false }`.

#### Conservative model-ID fallback (used only when `known == false`)
Normalize `id` before matching (`normalizeModelID(id string) string`):
1. Lowercase `id`.
2. If `/` is present, take the substring after the last `/` (strips `anthropic/`, `openai/`, `google/`, `vertex_ai/`, `openrouter/`, etc.).
3. Iteratively strip known leading region/vendor dot-prefixes from the **left** (`us.`, `eu.`, `ap.`, `global.`, `anthropic.`, `openai.`, `google.`, `deepseek.`, `qwen.`, `moonshot.`, `moonshotai.`, `zai.`, `z-ai.`, `meta.`, `bedrock.`, `vertex_ai.`) — never split on the last `.`, so dotted versions like `us.anthropic.claude-opus-4.7` normalize to `claude-opus-4.7` and `google.gemini-2.5-pro` normalizes to `gemini-2.5-pro`.

Boundary helper `hasTokenPrefix(normID, prefix string) bool`:
- Applied consistently to **all** prefix rules below: matches when `normID == prefix` or `normID` starts with `prefix` followed immediately by one of `-`, `.`, `_`, `:`, `@` (handles version suffixes, `:free`, `@20260205`, etc.).

Family rules:
- **`inferReasoning(normID)`**:
  - Anthropic Claude: `claude-3-7`, `claude-3.7`, `claude-sonnet-4`, `claude-opus-4`, `claude-haiku-4-5`, `claude-haiku-4.5`, `claude-haiku-5`, `claude-sonnet-5`, `claude-opus-5`, `claude-fable-5`, `claude-mythos`
  - OpenAI: `o1`, `o3`, `o4`, `gpt-5`, `gpt-6`
  - Google Gemini: `gemini-2.5`, `gemini-2-5`, `gemini-3`, `gemini-4`, or contains `-thinking`
  - DeepSeek: `deepseek-r1`, `deepseek-reasoner`, `deepseek-v3.1`, `deepseek-v3-1`, `deepseek-v3.2`, `deepseek-v3-2`, `deepseek-v4`
  - Qwen: `qwq`, `qwen3`, `qwen-3`, `qwen3.5`, `qwen3.6` — excluding `embedding` / `rerank` substrings
  - Z.AI / GLM: `glm-4.5`, `glm-4-5`, `glm-4.6`, `glm-4-6`, `glm-4.7`, `glm-4-7`, `glm-5`
  - Moonshot / Kimi: `kimi-k2-thinking`, `kimi-k2.5`, `kimi-k2-5`, `kimi-k3`
- **`inferSupportsImages(normID)`**:
  - Anthropic Claude: `claude-3`, `claude-sonnet-4`, `claude-opus-4`, `claude-haiku-4`, `claude-sonnet-5`, `claude-opus-5`, `claude-haiku-5`, `claude-fable-5`, `claude-mythos`
  - OpenAI: `gpt-4o`, `gpt-4.1`, `gpt-4.5`, `gpt-5`, `gpt-6`, `o1`, `o3`, `o4` — **excluding** `o1-mini`, `o1-preview`, `o3-mini` (via `hasTokenPrefix`, text-only)
  - Google Gemini: `gemini-1.5`, `gemini-1-5`, `gemini-2`, `gemini-3`, `gemini-4`
- **`inferAdaptiveThinking(normID)`** (only applied when `Reasoning` is true):
  - Claude 4.6+ / 5.x: `claude-opus-4-6`, `claude-opus-4.6`, `claude-opus-4-7`, `claude-opus-4.7`, `claude-opus-4-8`, `claude-opus-4.8`, `claude-sonnet-4-6`, `claude-sonnet-4.6`, `claude-opus-5`, `claude-sonnet-5`, `claude-haiku-5`, `claude-fable-5`, `claude-mythos`
- **`inferRejectsTemperature(normID)`**:
  - Claude Opus 4.7+ / Claude 5.x: `claude-opus-4-7`, `claude-opus-4.7`, `claude-opus-4-8`, `claude-opus-4.8`, `claude-opus-5`, `claude-sonnet-5`, `claude-haiku-5-5`, `claude-haiku-5.5`

### 5.4 Harness Writers (`internal/gateway/writers.go`)

Let `ep := Endpoint(gw)` be the gateway's resolved `EndpointSpec` (`ep.API` is one of `anthropic-messages`, `openai-chat`, `openai-responses`).

#### Pi (`piFile` → `<pi-dir>/models.json`)
```go
type piModel struct {
    ID            string         `json:"id"`
    Name          string         `json:"name"`
    Reasoning     bool           `json:"reasoning,omitempty"`
    Input         []string       `json:"input,omitempty"`
    Cost          *piModelCost   `json:"cost,omitempty"`
    ContextWindow int            `json:"contextWindow,omitempty"`
    MaxTokens     int            `json:"maxTokens,omitempty"`
    Compat        *piModelCompat `json:"compat,omitempty"`
}

type piModelCost struct {
    Input      float64 `json:"input"`
    Output     float64 `json:"output"`
    CacheRead  float64 `json:"cacheRead"`
    CacheWrite float64 `json:"cacheWrite"`
}

type piModelCompat struct {
    ForceAdaptiveThinking bool  `json:"forceAdaptiveThinking,omitempty"`
    SupportsTemperature   *bool `json:"supportsTemperature,omitempty"`
}
```
- Update `piModels(models []Model, ep EndpointSpec)` (matching `openCodeModels(models []Model, ep EndpointSpec)`).
- `Reasoning`: `m.Reasoning`.
- `Input`: `[]string{"text", "image"}` when `m.SupportsImages` is true (omitted when false, matching Pi's `["text"]` default).
- `Cost`: populated when `m.Cost != nil` (all four required Pi fields `input`, `output`, `cacheRead`, `cacheWrite` always serialized; `cacheRead`/`cacheWrite` are `0` if gateway didn't advertise cache pricing).
- `Compat`: **only populated when `ep.API == gatewaypreset.APIAnthropicMessages`** and (`m.AdaptiveThinking` or `m.RejectsTemperature`):
  - `ForceAdaptiveThinking: m.AdaptiveThinking`
  - `SupportsTemperature: ptr(false)` when `m.RejectsTemperature`
- `piFile.mismatch`: replace `slices.Equal` with `slices.EqualFunc(..., piModelEqual)` comparing all fields, including **by-value** comparison of `*bool` `Compat.SupportsTemperature` (`(a == nil) == (b == nil) && (a == nil || *a == *b)`), `slices.Equal` for `Input`, and by-value comparison of `*piModelCost`.

#### Oh My Pi (`ompFile` → `<omp-dir>/models.yml`)
```go
type ompModel struct {
    ID            string        `yaml:"id"`
    Name          string        `yaml:"name"`
    Reasoning     bool          `yaml:"reasoning,omitempty"`
    Input         []string      `yaml:"input,omitempty"`
    Cost          *ompModelCost `yaml:"cost,omitempty"`
    ContextWindow int           `yaml:"contextWindow,omitempty"`
    MaxTokens     int           `yaml:"maxTokens,omitempty"`
}

type ompModelCost struct {
    Input      float64 `yaml:"input"`
    Output     float64 `yaml:"output"`
    CacheRead  float64 `yaml:"cacheRead"`
    CacheWrite float64 `yaml:"cacheWrite"`
}
```
- `ompFile.mismatch`: replace `slices.Equal` with `slices.EqualFunc(..., ompModelEqual)` comparing all fields by value.
- **Why `ompModel` omits `AdaptiveThinking` / `RejectsTemperature`**: Verified against installed `omp 19.7.0` — OMP resolves Anthropic thinking mode (`anthropicThinking`: `adaptive` / `adaptive-summarized` / `budget-interleaved` / `budget-effort`) and temperature handling internally by model family rather than from Pi's `compat.forceAdaptiveThinking` / `compat.supportsTemperature` flags.

#### OpenCode (`openCodeFile` → `<opencode-dir>/opencode.jsonc`)
Verified against installed `opencode 2.5.1` (`Config.Model`, `Config.Model.Capabilities`, `Config.Model.Reasoning`, `Config.Model.Cost`):
```go
type openCodeModel struct {
    Name          string                `json:"name"`
    Limit         *openCodeLimit        `json:"limit,omitempty"`
    Capabilities  *openCodeCapabilities `json:"capabilities,omitempty"`
    Cost          *openCodeCost         `json:"cost,omitempty"`
    Compatibility *openCodeCompat       `json:"compatibility,omitempty"`
}

type openCodeCapabilities struct {
    Reasoning *openCodeReasoning `json:"reasoning,omitempty"`
}

type openCodeReasoning struct {
    Supported bool `json:"supported"`
}

type openCodeCost struct {
    Input  float64            `json:"input"`
    Output float64            `json:"output"`
    Cache  *openCodeCostCache `json:"cache,omitempty"`
}

type openCodeCostCache struct {
    Read  float64 `json:"read"`
    Write float64 `json:"write"`
}
```
- `Capabilities`: set `&openCodeCapabilities{Reasoning: &openCodeReasoning{Supported: true}}` when `m.Reasoning` is true.
- `Cost`: set when `m.Cost != nil`; set `Cache` when `CacheReadPerMtok > 0 || CacheWritePerMtok > 0` (both `read` and `write` always serialized when `Cache != nil` to satisfy OpenCode's schema).
- **Why `openCodeModel` omits `AdaptiveThinking` / `RejectsTemperature`**: OpenCode 2.5.1 handles Anthropic adaptive thinking and temperature internally; `Compatibility` continues to carry `supportsThinkingBlockBinding: false` for `anthropic-messages` gateways.
- `openCodeFile.mismatch` & `openCodeModelEqual`: update `openCodeModelEqual` to compare `Name`, `Limit`, `Capabilities`, `Cost`, and `Compatibility` by value, and remove the now-redundant separate `Compatibility` loop in `openCodeFile.mismatch` (`writers.go:1090-1094`).

---

## 6. Risks, Edge Cases & Testing Strategy

### Risks & Mitigations
1. **False positive `reasoning` / `supports_images` on non-capable models**:
   - Explicit gateway `false` always overrides the model-ID heuristic.
   - Heuristic uses strict token-boundary matching and explicitly excludes text-only `o1-mini`/`o1-preview`/`o3-mini`, base `kimi-k2-instruct`, and `qwen3-embedding`/`rerank`.
2. **Existing v1 caches on disk**:
   - `WriteCache` preserves `cat.SchemaVersion` unchanged (preventing `applyGatewayEdit` from stamping v1 caches as v2).
   - Fresh fetches stamp `SchemaVersion: CurrentCacheSchemaVersion` (`2`); `IsExpired` refreshes v1 caches automatically while keeping them readable as offline fallback.
3. **Existing tests constructing `CachedCatalogue` or asserting zero-capability `Model`s**:
   - Update `TestFetchModels_OpenAIFormat` (`gateway_test.go`), `newFixture` (`gateway_test.go`), `TestCache_RoundTripAndExpiry` (`gateway_test.go`), and launcher cache test helpers (`internal/launcher/gateway_test.go`, `gateway_linux_test.go`) to set `SchemaVersion: CurrentCacheSchemaVersion` and expected capability fields.
4. **Pi `compat` pointer equality & non-Anthropic isolation**:
   - `piModel.Compat` is gated on `ep.API == gatewaypreset.APIAnthropicMessages`, and `piModelEqual` compares `*bool` by value.
5. **Documentation sync**:
   - Update `docs/configuration.md` gateway section if any user-visible description of written harness config fields changes.

### Testing Strategy
- **`internal/gateway/gateway_test.go`**:
  - `parseModels` tests for Anthropic (`capabilities.thinking` bool / `supported: false` / `types` maps, `capabilities.image_input`, `max_input_tokens`, `context_window: 0` fallthrough), OpenRouter (`supported_parameters` including `reasoning_effort` & malformed non-string arrays, `architecture.input_modalities`, cache `pricing` including overflow `"1e305"`), LiteLLM (`supports_reasoning`, `supports_vision`, split top-level + `model_info` cache costs), generic/models.dev (`reasoning`, `input`, `cost`), explicit `false` overriding heuristic, `AdaptiveThinking` cleared when `Reasoning == false`, and fallback matcher (including `us.anthropic.claude-opus-4.7`, `google.gemini-2.5-pro`, `openai/o3:free`, `o1-mini` no-vision, `kimi-k2-instruct` no-reasoning).
  - Cache schema v1 (`SchemaVersion == 0`) → `IsExpired == true`, `WriteCache` preserves v1 `SchemaVersion == 0`, `Sync` writes `SchemaVersion == 2`.
  - Writer round-trip (`MaterializeHarness` → `InspectHarness` → drift detection on `reasoning`/`input`/`cost`/`compat` including `RejectsTemperature: true` `*bool` round-trip) for Pi, OMP, and OpenCode.
- **`internal/gateway/writers_wire_test.go`**:
  - Verify `pi` Anthropic gateway emits `reasoning`, `input`, `cost`, `compat.forceAdaptiveThinking`, `compat.supportsTemperature: false`, while `pi` OpenAI-chat (`openai-completions`) and OpenAI-responses gateways omit Anthropic `compat`.
- **Full verification**: `make test/unit`, `make lint`, `make security/gosec`.

---

## 7. Review Records

- **Review mode**: Full — user selected Engineering Goldfish Method (EGM) + Ponytail
- **Scope**: `internal/gateway` model capability discovery, cache schema v2, and Pi/OMP/OpenCode writers
- **Reviewed candidate**: `docs/superpowers/specs/2026-12-16-gateway-model-capabilities-design.md`
- **Evidence provenance**: `5a33935` (direct source inspection + installed harness binaries)
- **Round 1 Outcomes & Dispositions**:
  - **EGM Comprehension**: 1 Blocker (dot-prefix stripping), 5 Major (`capabilities.thinking` ambiguity, parser precedence/`parseCost`, boundary-checking scope, `WriteCache` stamping, OMP/OpenCode compat rationale), 2 Nit (draft prose, undefined refs) → **All fixed in revision**.
  - **EGM Design Critic**: 1 Blocker (`WriteCache` corrupting v1 caches on `applyGatewayEdit`), 7 Major (`capabilities.thinking` false positives, cache-price `+Inf` overflow & split LiteLLM, normalization & `o1-mini`/`kimi-k2` false positives, `openCodeCostCache` `omitempty`, OMP compat verification, `firstInt` zero/overflow, `AdaptiveThinking` invariant & non-string arrays), 1 Nit (schema-upgrade log & doc sync) → **All fixed in revision**.
  - **EGM Codebase Details**: 0 Blocker, 5 Major (`WriteCache` stamping, dot-prefix stripping, `capabilities.thinking.types`, existing test updates, cache-price overflow), 2 Nit (`piModels` signature & redundant OpenCode loop, draft prose & JSON output note) → **All fixed in revision**.
  - **Ponytail Design Review**: 3 Must fix (→ Blocker: `WriteCache` stamping, dot-prefix stripping, `capabilities.thinking`), 3 Should fix (→ Major: `piModelEqual` `*bool` pointer comparison, cache-price `+Inf`, `kimi-k2` & boundary check), 1 Nice to have (→ Nit: remove redundant OpenCode loop) → **All fixed in revision**.
- **Round 2 Re-Review Outcomes**:
  - **EGM Design Critic**: PASS — 0 Blockers, 0 Majors, 0 Nits.
  - **EGM Comprehension**: PASS — 0 Blockers, 0 Majors, 1 Nit (`hasTokenPrefix` on OpenAI vision exclusions → fixed).
  - **Ponytail Design Review**: Approve — 0 Must fix, 0 Should fix, 0 Nice to have.
- **Final user approval**: Approved (2026-12-16)
