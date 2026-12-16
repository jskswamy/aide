## v3.9.3 (2026-12-16)

### 🐛 Bug Fixes

- **Gateway model capabilities and pricing in Pi, Oh My Pi, and OpenCode**: Fixed gateway model discovery and harness config generation so Pi (`models.json`), Oh My Pi (`models.yml`), and OpenCode (`opencode.jsonc`) receive reasoning/thinking, Anthropic `max_input_tokens`, and token/cache pricing metadata from `/v1/models` (Anthropic, OpenRouter, LiteLLM, and generic shapes), with a conservative prefix-stripping model-ID fallback when gateways omit metadata. Pi and Oh My Pi also receive image input (`["text", "image"]`).
- **Pi Anthropic adaptive-thinking compatibility**: Scoped `compat.forceAdaptiveThinking` and `compat.supportsTemperature: false` to `anthropic-messages` gateways in Pi's `models.json` so newer Claude models (Opus 4.6+/4.7+, Sonnet 4.6+/5.x, Haiku 5.5+) do not fail with HTTP 400 errors when thinking is enabled.
- **Automatic gateway cache schema upgrade (v2)**: Bumped `CachedCatalogue` to `schema_version: 2` so existing v1 caches automatically refresh on next launch or `aide gateway sync` while remaining usable as offline fallback and without stamping relocated v1 caches during metadata-only `aide gateway edit`.
