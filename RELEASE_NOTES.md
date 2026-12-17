## v4.0.0 (2026-12-17)

`v4.0.0` is a major cleanup release that sunsets `v1`–`v3` legacy configuration schemas, hidden migration commands, and deprecated CLI flags behind fail-closed validation, while trimming four single-purpose direct dependencies, six single-file wrapper packages, and unreferenced pre-TUI subsystems.

### ⚠️ Breaking Changes

`aide` no longer translates `v1`/`v2` `contexts:` schemas, monolithic `config.yaml` layouts, `base_url:`/`harnesses:` profile keys, or `version: 1` `preferences.json` files in memory. Loading an unmigrated configuration now fails closed with an error naming the file and retired key so a stale config never silently degrades to an unsandboxed `default` profile.

#### Retired `v1`–`v3` Surface Reference

| Retired Surface (`v1`–`v3`) | Location / Scope | `v4.0.0` Replacement & Disposition |
| :--- | :--- | :--- |
| `aide context ...`, `aide use`, `aide setup` | Hidden deprecated Cobra commands (`cmd/aide`) | Use `aide profile ...` (`aide profile bind` / `create`); `aide config setup` dashboard section routing stays valid. |
| `aide config migrate`, `aide profile migrate` | `cmd/aide` & `internal/config` / `internal/gatewaymigrate` | Removed; migrate unsplit/`v1`–`v3` configs with an `aide v3.x` binary or update YAML keys per the table below. |
| `--context` | Root, `which`, `doctor`, `sandbox`, `cap`, `env`, `hook`, `plugin list`, `mcp list`, `status`, `statusline`, `sync`, `adopt`, `profile` | Use `--profile`. |
| `--auth` (`login` / `api`) | Root launch, `aide project set`, OSC 7577, Rex `aide.lua` | Removed; use `--gateway none` for native harness login (`"auth_mode": "api"` JSON output field stays intact when bindings are active). |
| `--yolo`, `--no-yolo` | Root launch, OSC 7577, Rex `aide.lua`, doctor hints | Use `--auto-approve` / `--no-auto-approve` on the CLI (YAML `yolo:` config keys remain unchanged). |
| `--harness`, `--harnesses` | `gateway add/edit/use`, `project set/clear`, `session stage/apply` | Use `--agent` and `--agents`. |
| `--token-stdin`, `--token-env`, `--ttl`, `--store` | `aide gateway add` and `aide gateway edit` | Both `gateway add` and `gateway edit` accept `--key-stdin`, `--from-env` (bare `--from-env` auto-detects the gateway's effective preset), `--refresh-ttl`, and `--secret-store`. |
| `contexts:`, `default_context:`, inline monolithic blocks | `~/.config/aide/config.yaml` | Fail-closed error; move sections into `sandbox.yaml`, `provisioning.yaml`, and `profiles/<name>.yaml` (`default_profile:` in `config.yaml`). |
| `profile:`, `profile_dir:`, `gateways.*.base_url:`, `harnesses:` | `~/.config/aide/profiles/<name>.yaml` | Fail-closed error; use `config_dir_name:`, `config_dir:`, `gateways.<name>.url:`, and `agents:`. |
| `credentials.{anthropic,openai,openrouter,codex}` & gateway-harness LLM `credentials:`/`env:` | `~/.config/aide/profiles/<name>.yaml` | Fail-closed error; configure gateway-capable LLM providers under `gateways:` (`credentials.gemini`, env-only harness bindings, and plain non-LLM `credentials:` stay valid). |
| `version: 1`, `"credentials"`, `"harness"` | `~/.local/state/aide/preferences.json` | Fail-closed error; use `version: 2` (`"agent"` and `"gateway"` keys). |

#### Upgrade Instructions

1. **Unmigrated `v1`–`v3` configs:** Before upgrading (or using an `aide v3.x` binary), run `aide config migrate --write` to split monolithic configs and upgrade legacy keys automatically, or update your YAML files manually per the reference table above.
2. **Rex terminal multiplexer integration:** If you use Rex, run `aide doctor --fix` or `aide mux rex install` after upgrading to refresh `$XDG_CONFIG_HOME/rex/aide.lua` without retired `v3` resume flags (`mux.rex.stale_flags`).

### ✨ Improvements & Hardening

- **Fail-closed config and preference validation:** `config.Load` and `prefs.Load` enforce allowed top-level keys in `config.yaml`, reject retired profile/gateway/credential keys at load time, and require `version: 2` in `preferences.json`.
- **Unified `aide gateway edit` flags:** Aligned `aide gateway edit` with `aide gateway add` (`--key-stdin`, `--from-env` with bare preset auto-detection, `--refresh-ttl`, `--secret-store`).
- **Rex stale-flag detection (`mux.rex.stale_flags`):** Added an XDG-aware `aide doctor` check (auto-fixable via `aide doctor --fix` / `aide mux rex install`) when `$XDG_CONFIG_HOME/rex/aide.lua` still references retired `v3` flags, and removed retired flags from `OSC 7577` and Rex resume argv allowlists.
- **Trimmed dependency and package footprint:** Removed four single-purpose direct dependencies (`github.com/adrg/xdg` and `github.com/go-git/go-git/v5` removed from `go.mod`; `github.com/fatih/color` and `github.com/goccy/go-yaml` removed from direct imports and demoted to `// indirect` via `getsops/sops/v3`), consolidated six single-file wrapper packages into `internal/fsutil`, `internal/trust`, and `internal/config`, and removed unused pre-TUI banner templates, pre-`ClientUI` secret wrappers, and multi-era migration code (`aide config show` now emits plain byte-exact YAML).
- **Security & path-resolution hardening:** Replaced `go-git`'s INI decoder with a fuzz-verified `git-config(1)` INI reader that returns `nil` on syntax corruption and requires explicit `=` assignments on `[include]`/`[includeIf]` `path` options; hardened XDG/home/trust path resolution to fail closed instead of falling back to working-directory-relative `./aide/` paths; and preserved full multi-backend SOPS encryption (`age`, YubiKey, AWS/GCP/Azure KMS, Vault, and PGP) in `internal/secrets/clientui.go`.
