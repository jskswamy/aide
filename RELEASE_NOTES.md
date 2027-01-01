## v4.0.0-beta.4 (2027-01-01)

> **Pre-release (`beta.4`):** Follow-up beta release for `v4.0.0` adding the built-in `tangled` capability, `pathguard` dynamic-grant hardening, `agy 1.6+` launch isolation and `brain/` symlink hardening, and unified Nix devshell CI workflows. Install via `curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh` or `brew install jskswamy/tap/aide-beta` (the stable `aide` Homebrew cask is untouched by `-beta.*` tags).

### What's New Since `v4.0.0-beta.3`

- **Built-in `tangled` capability & `pathguard` hardening (PR #88):** Adds an explicit opt-in `tangled` capability (`--with tangled` or `capabilities: [tangled]`) that auto-suggests for repositories with `.tangled/workflows/` or `.git/config` references to `tangled.org`/`tangled.sh`. Grants `~/.config/tangled/` read-only, `~/.local/state/tangled/` and `~/.cache/tangled/` read/write, and dynamically resolves existing custom `XDG_*_HOME`, `TANGLED_*_DIR`, and `TANGLED_CONFIG` overrides through `pathguard`. Protects `~/.local/state/tangled` in the default `dev-credentials` guard when `tangled` is inactive, and hardens `pathguard.Checker` to guard all `dev-credentials`, shared capability credential paths (`npm`, `vault`, `digitalocean`, `oci`), SOPS age key locations, `never_allow`, custom guards, `.env*` files, globs, and host system roots.
- **`agy 1.6+` launch isolation, flag parsing, and `brain/` scan hardening (PR #86):** Prepends `--no-server` for interactive `agy` launches (and refines `--standalone` detection for `opencode`) unless explicitly overridden before `--` so shared-server attach/auto-start cannot bypass per-session sandbox or log isolation. Hardens `StripConflictingArgs` for bool/value/mandatory-operand flags (`--server`, `--sandbox`, `--hub-port`, `--log-file`) and switches `agy` `brain/` session discovery to `os.Root` + `O_NOFOLLOW` to reject intra-root and leaf symlinks.
- **Unified Nix devshells & CI workflows (PR #87):** Standardizes local `nix develop`, pre-commit hooks, and CI check/security/site workflows on a single flake-pinned toolchain (prebuilt `nixpkgs` Go 1.26, Nix-built static `libghostty-vt`, `golangci-lint`, `gosec`, `govulncheck`) while GoReleaser release builds continue to use `actions/setup-go`, `mlugg/setup-zig`, and `scripts/build-libghostty-vt.sh --all`; also makes file-mode, usage, dashboard, and Landlock socket tests portable across umasks and Nix shells.

---

## v4.0.0-beta.3 (2026-12-24)

> **Pre-release (`beta.3`):** Follow-up beta release for `v4.0.0` with `.env` template exemptions, unified parent-only secret-guard opt-out matching, read-only guard opt-outs (`readable`/`readable_extra`), Ask prompt wrapping and shortcuts, and aligned navigation bars. Install via `curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh` or `brew install jskswamy/tap/aide-beta` (the stable `aide` Homebrew cask is untouched by `-beta.*` tags).

### What's New Since `v4.0.0-beta.2`

- **`.env` template exemptions & unified opt-out matching (PR #83):** Exact lowercase regular single-link placeholder files (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`) are now exempt from `project-secrets` denies and listed under `Skipped` (`(env template)`), while symlinks and hardlinks (`Nlink > 1` on Unix) stay blocked along with their resolved targets. `project-secrets`, `dev-credentials`, `custom_guards`, and `multiplexer` now share a parent-only canonical `optOutMatcher` that rejects relative cwd anchoring, refuses leaf-symlink opt-outs (and denies `herdr/client` symlink targets), and keeps trailing `/` / `/**` directory patterns scoped to directories.
- **Read-only guard opt-outs & guard hardening (PR #83):** Guard-protected paths opted out only via `readable`/`readable_extra` now emit `file-write*` denies (`WriteProtected`) on macOS Seatbelt and Linux bubblewrap (scoping `agentVouchedWritable` strictly to `aide-control`, so use `writable`/`writable_extra` when edits to those guarded paths are needed). Ordinary project files listed in `readable_extra` still inherit `ProjectRoot`'s write access. Also fixes `dev-credentials` denies under symlinked `HOME` and dangling leaf symlinks, `project-secrets` `DenyDir` handling on symlink-to-directory targets, case-folded `isEnvFile` matching, non-`/**` glob opt-out warnings (ignoring existing literal `[`/`{` paths), and `never_allow` / stderr warning parity in `aide sandbox show` and `aide sandbox test`.
- **Ask prompt wrapping, direct shortcuts, and handoff polish (PR #82):** Long prompts in `permchat` now wrap cleanly with synced `convsearch` viewport height; adds `Ctrl+B a` (`preferences.bindings.ask`, with customized-over-default precedence in both directions), `H` jump to `4 Provider > Harnesses`, focused `?` jump to `1 Ask`, highlighted handoff hints on active `2 Switch` rows, validated mux Ask bindings, and `LazyWarm` enforcement while keeping `Ctrl+]` defaulting to `3 Tools`.
- **Aligned navigation rail and section pills (PR #82):** Reserves cursor width on inactive `renderNavRail` items (`2` cols in color mode, `3` leading + `1` trailing in `NO_COLOR`) and bracket width on inactive `tui.RenderSectionPills` items so switching tabs or sections no longer shifts neighboring labels horizontally (falling back to unpadded/compact labels on narrow terminals such as `80x24`).

---

## v4.0.0-beta.2 (2026-12-23)

> **Pre-release (`beta.2`):** Follow-up beta release for `v4.0.0` with Launchpad filter/input polish, isolated per-generation `agy` log tracking, store-scoped live sibling guards, and instant resume/post-YubiKey launches. Install via `curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh` or `brew install jskswamy/tap/aide-beta` (the stable `aide` Homebrew cask is untouched by `-beta.*` tags).

### What's New Since `v4.0.0-beta.1`

- **Isolated `agy` resume log tracking (PR #80):** Managed interactive `agy` launches now inject a unique per-generation `--log-file` under `~/.gemini/antigravity-cli/log/` (without persisting it to `UserArgs`) so concurrent same-second restarts cannot interleave logs or attach to another session's conversation ID. User-supplied `--log-file` paths are preserved and tracked; `AIDE_AGY_LOG_FILE` and `AIDE_CHILD_PID` are pinned/scrubbed; symlinked ancestors, `never_allow`, denied paths, and `aide-control` fail closed with `TrackedLogDisabled`.
- **Store-scoped live sibling guard (PR #80):** `sessionctl.Meta` now records the canonical effective `conversation_store` path (synced from `sessionhost.GenerationSpec` using the assembled child environment and unwrapped harness args). `hasLiveSiblingSession` compares effective stores via `fsutil.ResolveNearest`, so isolated profiles (e.g., separate `OPENCODE_DB` or `CLAUDE_CONFIG_DIR`) no longer block each other, differently named profiles sharing a store still block, and unknown/legacy/remote stores fail closed.
- **Instant Launch HUD bypass on resume & YubiKey unlock (PR #80):** `aide --resume` launches and launches that just completed an interactive YubiKey unlock skip the 3-second Pre-Spawn Launch HUD wait (preserving explicit `--resolve` and buffered type-ahead forwarding).
- **Launchpad filters & `?` textarea polish (PR #79):** Attached the conversation filter strip (`Folder`, `From`, `When` calendar-day buckets, `Live`, and `/ filter`) directly under `Recent conversations`, wrapped `?` AI search prompts in a styled textarea using shared `ApplyTextAreaStyles` cursor behavior, hid `+ Start new conversation` while composing `?`, fixed `Esc` filter clearing and empty-`?` exit, tightened `Live` matching to exact live peers, surfaced YubiKey modal hints in the chat shell footer, and removed a duplicate trailing blank line in `permchat` transcripts.

---

## v4.0.0-beta.1 (2026-12-20)

> **Pre-release (`beta.1`):** This is the first beta release of `v4.0.0`, focused on the chat-based conversation selector (Launchpad & `aide resume`) and chat-first configuration (`aide config`), alongside inline YubiKey unlock, live multiplexer pane switching, and the `v1`–`v3` legacy config/CLI sunset.

### 🚀 What's New in `v4.0`

- **Unified Launchpad & `aide resume`:** Running bare `aide` in an interactive terminal opens the Launchpad picker to start a new conversation or filter, search, and resume past conversations across your active profile's harnesses with zero-SOPS fast launch preview, single-Enter resume, cross-folder re-anchoring, cross-harness handoff (`←`/`→` + `Enter`), and `Shift+O` settings access. Direct CLI shortcuts: `aide resume -l` (`latest`), `aide resume <id>`, and `aide resume <query>`.
- **Chat-first `aide config` & Ask Agent (`Ctrl+B m` → `1 Ask`):** Interactive `aide config` now opens in chat-first mode (with Manual Settings one keypress away via `Shift+O` or `aide config --manual`), featuring grouped Proposed Grants checklists, Confirm Gate diff review, and `Ctrl+O` redacted query details (`Ctrl+D` remains Readline forward-delete while typing). Helper queries automatically downshift reasoning effort across supported harnesses.
- **Inline YubiKey unlock & live multiplexer pane switching:** Locked SOPS/YubiKey secret stores now unlock inline inside Launchpad search and `aide config` chat and reuse decrypted credentials for the launched session without a second touch. Selecting a live conversation in Launchpad or `2 Switch` jumps directly to its running **Rex** (including cross-session GUI focus), **tmux**, or **Herdr** pane after fail-closed PID + start-time verification.
- **Shared `pkg/conversation` library:** Replaced `internal/transcript` with a standalone, root-confined Go library covering Claude, Codex, Pi, OMP, OpenCode, Antigravity (`agy`), Gemini, and Aider with in-place read-only SQLite VFS locking and uniform secret scrubbing.
- **3-mode resume handoff & 6-tab Quick Menu:** Mid-session Quick Menu (`Ctrl+B m` / `Ctrl+]`) exposes `1 Ask`, `2 Switch` (`Active` / `Switch`), `3 Tools`, `4 Provider`, `5 Usage`, and `6 Health`, with explicit resume, fresh-start, and cross-harness handoff modes.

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
