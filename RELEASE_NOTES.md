## v3.9.4 (2026-12-24)

> Security patch release for the `3.x` series backporting fail-closed secret-guard fixes from `v4.0` (PR #83) without changing `readable_extra` writability or `.env` template behavior.

### Security Fixes

- **`project-secrets`:** Emit deny rules for both literal and canonical symlink targets (`pathVariants`), use `DenyDir` (`subpath`) when a symlinked `.env*` points at a directory, refuse leaf-symlink opt-outs, and case-fold `isEnvFile` so standalone uppercase `.ENV*`/`.ENVRC` files are denied.
- **`dev-credentials`:** Emit deny rules on both literal and canonical path variants so guards do not fail open under symlinked `HOME`, and keep leaf symlinks (including dangling links) denied even when listed in `ExtraReadable`/`ExtraWritable`.
- **`multiplexer`:** Refuse leaf-symlink opt-outs on `~/.local/state/herdr/client` and deny the resolved target (guarded by `!IsBroadMuxDir`) so symlinked `client` entries cannot carve out `herdr` state or sibling sockets.
- **`custom_guards`:** Use `os.Lstat` on cleaned paths so dangling leaf symlinks stay denied instead of being skipped as missing.

---

## v3.9.3 (2026-12-16)

### 🐛 Bug Fixes

- **Gateway model capabilities and pricing in Pi, Oh My Pi, and OpenCode**: Fixed gateway model discovery and harness config generation so Pi (`models.json`), Oh My Pi (`models.yml`), and OpenCode (`opencode.jsonc`) receive reasoning/thinking, Anthropic `max_input_tokens`, and token/cache pricing metadata from `/v1/models` (Anthropic, OpenRouter, LiteLLM, and generic shapes), with a conservative prefix-stripping model-ID fallback when gateways omit metadata. Pi and Oh My Pi also receive image input (`["text", "image"]`).
- **Pi Anthropic adaptive-thinking compatibility**: Scoped `compat.forceAdaptiveThinking` and `compat.supportsTemperature: false` to `anthropic-messages` gateways in Pi's `models.json` so newer Claude models (Opus 4.6+/4.7+, Sonnet 4.6+/5.x, Haiku 5.5+) do not fail with HTTP 400 errors when thinking is enabled.
- **Automatic gateway cache schema upgrade (v2)**: Bumped `CachedCatalogue` to `schema_version: 2` so existing v1 caches automatically refresh on next launch or `aide gateway sync` while remaining usable as offline fallback and without stamping relocated v1 caches during metadata-only `aide gateway edit`.
