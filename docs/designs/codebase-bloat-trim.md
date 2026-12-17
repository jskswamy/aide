# Codebase Trim and Legacy Sunset (v4.0)

* **Author:** Krishnaswamy Subramanian
* **Status:** Approved
* **Date:** 2026-12-17
* **Base Revision:** `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47` (`chore/trim-bloat`, rebased onto `main` from `f831b341cd6670b5ed447db6f2b08992bb9641f5`)
* **Review Mode:** Full — Elephant-Goldfish Model (EGM, a multi-persona specification review workflow) Stages 5–8 and Ponytail (a correctness, safety, and code-minimization review checklist) proposed-design review | Scope: dead-code and pre-`ClientUI` secrets removal, four single-file dependency removals, six single-file wrapper merges, and `v4.0.0` legacy configuration and CLI sunset | Outcomes: EGM Stages 5–8 PASS (`0 Blockers, 0 Majors`; `egm-inventive-catalyst`: no false compromise detected; all round-1/round-2 findings resolved), Ponytail PASS (`Looks good. Ship. 0 Must fix, 0 Should fix`) | Review status: Approved by Krishnaswamy Subramanian (2026-12-17).

--------------------------------------------------------------------------------

## Overview

`aide` launches target coding-agent CLIs — referred to throughout the codebase as *harnesses* (such as Claude Code, Codex, Gemini CLI, OpenCode, and Pi) — inside operating-system sandboxes (`sandbox-exec` / Seatbelt on macOS; Landlock, bubblewrap, and seccomp on Linux) with encrypted secret injection via SOPS (Secrets OPerationS, an encrypted YAML/JSON key-management format), capability grants, and pseudo-terminal (PTY) session supervision. Across versions `v1` through `v3.9.3`, the repository accumulated ~12,300 lines of code (LOC) of unreferenced Go helpers, an unused pre-TUI (Terminal User Interface) banner template engine, test-only pre-TUI secret wrappers, four single-purpose direct dependencies (`github.com/adrg/xdg`, `github.com/goccy/go-yaml`, `github.com/fatih/color`, `github.com/go-git/go-git/v5`), six single-file wrapper packages, nine intermediate EGM design-review working files in `docs/designs/gateway/`, and three generations of backward-compatibility configuration and CLI migration code.

This design removes those unused subsystems, single-call-site dependencies, wrapper packages, and `v1`–`v3` compatibility layers at the `v4.0.0` major-version boundary while preserving active `v4` functionality, multi-backend SOPS encryption (`github.com/getsops/sops/v3`, supporting `age` modern file-encryption keys, YubiKey hardware tokens, cloud Key Management Services [KMS], HashiCorp Vault, and Pretty Good Privacy [PGP]), OS sandbox guarantees, and finalized design documents in [docs/designs/](SITEMAP.md) and `docs/superpowers/specs/`.

## The Problem

Carrying unused code paths, duplicate internal APIs, single-call-site dependencies, and multi-era migration translators increases maintenance and audit surface across every change in `aide`:

1. **Unreferenced and test-only production code (~4,300 LOC):**
   * An older Go `text/template` launch-banner renderer in `internal/ui` (`ui.RenderBanner`, `ui.EffectiveBannerStyle`, `colorFuncMap`, `internal/ui/templates/*.tmpl`, and `cmd/aide:effectiveBannerStyle`, ~2,800 LOC including unit tests) has zero production callers because interactive launches use `internal/tui/launchhud` and static reports use `internal/tui/statusview`.
   * Production secret operations migrated to `plugin.ClientUI`-aware functions in `internal/secrets/clientui.go` (`plugin.ClientUI` is the `filippo.io/age/plugin` interactive prompt callback interface), leaving older non-UI functions (`DecryptSecretsFile`, `setupDecryptEnv` — which mutates process-wide `os.Setenv("SOPS_AGE_KEY", ...)` — `LoadSecretsMap`, `Manager.Create`/`Edit`/`SetKeys`/`CreateFromContent`/`EditFromContent`/`SetKey`/`ReplaceKey`/`DeleteKey`/`encryptWithAge`, and `secrets.Rotate`/`RotateWithUI`) alive only because unit tests still call them.
   * Thirteen additional symbols across `internal/` and `pkg/seatbelt/guards/` (including `config.RuntimeDir` and `config.RuntimeDirFrom` in `internal/config/paths.go`) have zero production callers.
2. **Single-purpose direct dependencies (4 modules):**
   * `github.com/adrg/xdg` is imported only in `internal/config/paths.go`, where macOS conventions (`~/Library/Application Support`) already required `aide` to bypass `adrg/xdg` for `~/.config`; once zero-caller `config.RuntimeDir` is deleted, `adrg/xdg` is referenced only in an error fallback branch of `configHome()`.
   * `github.com/goccy/go-yaml` adds a second YAML parser alongside `gopkg.in/yaml.v3` only for 25 lines of American National Standards Institute (ANSI) escape-code YAML coloring in `internal/display.HighlightYAML`, whose only remaining caller after `v1`–`v3` migration removal is `aide config show`.
   * `github.com/fatih/color` is imported only by the unused `internal/ui` banner template map and `internal/display.HighlightYAML`.
   * `github.com/go-git/go-git/v5` imports a pure-Go Git implementation only so `pkg/seatbelt/guards/gitconfig.go` can read seven INI sections and keys (`[include]`, `[includeIf]`, `core.excludesFile`, `core.attributesFile`, `commit.gpgsign`, `gpg.*`, and `user.signingkey`).
3. **Single-file wrapper packages (6 packages across 73 Go packages):** Single-file leaf packages (`internal/homepath` 65 LOC, `internal/statedir` 67 LOC, `internal/sliceutil` 24 LOC, `internal/hashutil` 50 LOC, `internal/approvalstore` 120 LOC, and `internal/gatewaypreset` 140 LOC) forward calls to sibling packages and require core packages (`cmd/aide`, `internal/launcher`, `internal/tui/dashboard`) to import 25–49 internal packages each.
4. **Multi-generation legacy migration code (~8,000 prod + test LOC):** At `v3.9.3`, config loading, deep-cloning, TUI staging, and CLI commands still carry in-memory converters and rewrite commands for `v1`/`v2` `contexts:` schemas, single-file `config.yaml` splitting (`internal/config/migrate.go`, `aide config migrate`, `aide profile migrate`), pre-gateway Large Language Model (LLM) credential auto-migration (`internal/gatewaymigrate`, `credential_convert.go`, `gateway_convert.go`), three hidden deprecated commands (`aide context`, `aide use`, `aide setup`), and 10 deprecated CLI flag names bound across 26+ Cobra subcommands.
5. **Committed EGM review working files in `docs/designs/gateway/` (9 files):** Nine intermediate EGM review and draft files (`concepts_brief.md`, `design_draft.md`, and seven `*_report.md` files) were committed next to [docs/designs/gateway/design.md](gateway/design.md), duplicating 114 KB of draft text and returning false-positive matches in repository searches.

The proposed solution removes these five categories in four sequential, independently verified vertical slices: three zero-UX-delta slices (with the five-tier `test/e2e` black-box suite held unmodified) followed by one isolated `v4.0.0` legacy-sunset slice guarded by fail-closed allowed-key validation on retired YAML and JSON keys.

## Goals

* **G1 — Eliminate unreferenced code, the unused `internal/ui` banner template engine, and test-only secret wrappers:** Delete the unused `internal/ui` banner template engine (`RenderBanner`, `EffectiveBannerStyle`, `cmd/aide:effectiveBannerStyle`, `colorFuncMap`, `internal/ui/templates/*.tmpl`, template-only helpers in `gateway_view.go`, and their unit tests after relocating live `TestSanitizeIcon` and `TestProvenanceTag` assertions into a retained `internal/ui` test file); delete the verified zero-caller production symbols (including `config.RuntimeDir` and `config.RuntimeDirFrom`); and delete the test-only non-UI secret entry points (`DecryptSecretsFile`, `setupDecryptEnv`, `LoadSecretsMap`, `Manager.Create`/`Edit`/`SetKeys`/`CreateFromContent`/`EditFromContent`/`SetKey`/`ReplaceKey`/`DeleteKey`/`encryptWithAge`, `reencryptInPlaceWithUI`, `secrets.Rotate`, `secrets.RotateWithUI`, `config.WriteConfig`, and `guards.ParseGitConfig`) after migrating unique test assertions onto their live `*WithUI` / `RotateKeysWithUI` / `WriteConfigTo` / `ParseGitConfigWithEnv` counterparts and relocating live `sopsErrorDetail` into `internal/secrets/clientui.go`.
* **G2 — Remove committed EGM scratch files without touching finalized design specs:** Delete the 9 intermediate review and draft files in `docs/designs/gateway/` while keeping [docs/designs/gateway/design.md](gateway/design.md), [docs/designs/SITEMAP.md](SITEMAP.md), all other `docs/designs/*.md` files, and all 79 `docs/superpowers/specs/*.md` files intact.
* **G3 — Drop four single-purpose direct dependencies from `go.mod`:** Remove all `aide` imports of `github.com/adrg/xdg`, `github.com/goccy/go-yaml`, `github.com/fatih/color`, and `github.com/go-git/go-git/v5` (removing `adrg/xdg` and `go-git/v5` from `go.mod`, and demoting both `fatih/color` and `goccy/go-yaml` to `// indirect` via `getsops/sops/v3`) by deleting `display.HighlightYAML` (emitting plain byte-exact YAML in `aide config show` and `profile_migrate.go`), hardening XDG config-home lookup without `adrg/xdg`, and replacing `go-git`'s INI decoder with a differential-fuzz-verified `git-config(1)` INI reader.
* **G4 — Consolidate six single-file wrapper packages without import cycles:** Fold `internal/homepath`, `internal/statedir`, and `internal/sliceutil` into `internal/fsutil`; fold `internal/hashutil` and `internal/approvalstore` into `internal/trust` (using `ApprovalStore` and `HashBuilder` names); and fold `internal/gatewaypreset` into `internal/config` (using `GatewayPreset*` names), updating `.greptile/` pre-push review rule scopes in the same slice.
* **G5 — Sunset `v1`–`v3` legacy configuration and CLI shims for `v4.0.0`:** Remove `contexts:`/`default_context:` YAML support, single-file `config.yaml` split-migration (`internal/config/migrate.go`, `aide config migrate`, `aide profile migrate`), pre-gateway LLM credential auto-migration (`internal/gatewaymigrate`, `credential_convert.go`, `gateway_convert.go` translation paths, `synthesizeGatewayCredentials`, `isolateNativeDirs`), hidden deprecated commands (`aide context`, `aide use`, `aide setup`), and all 10 deprecated CLI flag names (after aligning `aide gateway edit` flags with `aide gateway add`), enforcing fail-closed key validation on retired YAML/JSON keys and documenting all breaking removals in `v4.0.0` release notes.
* **G6 — Preserve test, coverage, lint, and security gates across every slice:** Keep `test/e2e` (`tier1` build/routing/resume/security/mux/TUI/docs, `tier2` core/control/mux/TUI boundaries, `tier3` cross-feature interactions, `tier4` end-to-end user scenarios, `tier5` security hardening) unmodified across Slices 1–3, maintain `.testcoverage.yml` thresholds (`>=80%` on `pkg/seatbelt`, `internal/sandbox`, `internal/secrets`, `internal/config`; `>=60%` overall), and pass `make all`, `make test/linux` (which runs the full Go unit and Landlock/seccomp integration suite inside a privileged Docker Linux container), `make lint`, `make security/gosec`, `make security/vuln`, and `make site/check` (which builds the Hugo static documentation site and validates internal links via `site/check.sh`).

## Non-Goals

* **NG1 — Replacing `github.com/getsops/sops/v3` or restricting SOPS to `age` keys:** `internal/secrets/clientui.go` (`uiKeyServiceServer`) embeds `keyservice.Server` so non-`age` SOPS backends (AWS KMS, GCP KMS, Azure Key Vault, HashiCorp Vault, PGP) work alongside `age` and `age-plugin-yubikey`. Multi-backend SOPS support stays unchanged.
* **NG2 — Deleting finalized design documents or architectural history:** No finalized design document in [docs/designs/](SITEMAP.md) or `docs/superpowers/specs/` will be deleted or moved.
* **NG3 — Removing valid `v4` `credentials:` bindings, YAML `yolo:` keys, `aide config setup` routing, or `--format json` output keys:**
  * Non-LLM secret bindings (`GITHUB_TOKEN`, custom tokens), built-in `credentials.gemini` (`GEMINI_API_KEY`), and API-key bindings targeting env-only harnesses (`gemini`, `aider`, `goose`, `amp`, `agy`, `copilot`, `cursor-agent`) or providers without a gateway preset remain active `v4` features (`internal/config/credentials.go`, `internal/launcher/credentials.go`).
  * The `yolo:` boolean YAML field (controlling harness auto-approval of tool prompts) across `config.yaml` / `profiles/*.yaml` / `.aide.yaml`, the `statusline` `"context"` module name (which displays active profile/LLM context metadata in the terminal status bar), `aide config setup` / `--section setup` TUI routing, and the internal Go struct name `config.Context` (which represents a resolved `v4` profile in memory) remain unchanged.
  * Machine-readable `--format json` CLI output field names remain unchanged (`GatewayListEntry`'s `"base_url"`, `json_profile_keys.go`'s dual `"context"`/`"profile"` keys, and `SetBannerCredentials` emitting `"auth_mode": "api"` whenever `len(plan.Bindings) > 0`).
* **NG4 — Rewriting TUI views, CLI command frameworks, provisioning drivers, or PTY supervision:** Structural rewrites of BubbleTea models (`internal/tui/*`), harness provisioning packages (`internal/provision/*`), or `internal/sessionhost` PTY/VT state machines are out of scope.

## Open Questions

None. All release-boundary, SOPS multi-backend, documentation-retention, plain-YAML output, and package-consolidation decisions were resolved during ideation and specification review.

## Critical User Journeys (CUJs)

### CUJ 1: Split-Config User Launches a Harness, Unlocks Multi-Backend SOPS Secrets, and Views Config

* **Given:** A user on `v4.0.0` has a modular `~/.config/aide/` directory (`config.yaml`, `sandbox.yaml`, `provisioning.yaml`, `profiles/work.yaml`) referencing a SOPS-encrypted store (`age`/YubiKey, AWS KMS, GCP KMS, Vault, or PGP) and `~/.gitconfig` `[include]` / `[includeIf "gitdir:~/work/"]` rules.
* **When:** The user runs `aide` (or `aide status`, `aide sandbox test`, `aide config show`) in an interactive terminal or piped non-TTY script.
* **Then:** `aide` decrypts the SOPS store via `clientui.go` (`keyservice.Server`), resolves all `[include]`/`[includeIf]` gitconfig paths in single-pass file order, prints plain byte-exact YAML from `aide config show` with zero extra YAML parser dependencies, and passes all five `test/e2e` tiers.

### CUJ 2: Upgrading User With Unmigrated Pre-v3 or Monolithic Configuration Runs `aide` v4.0

* **Given:** An upgrading user has an unmigrated `~/.config/aide/config.yaml` containing retired `contexts:` / `default_context:` or inline `sandboxes:` / `never_allow:` / `mcp_servers:` sections, a `profiles/work.yaml` containing `gateways.<name>.base_url:`, `harnesses:`, or retired `credentials.anthropic` gateway-capable bindings, or a `version: 1` `preferences.json`.
* **When:** The user runs `aide` (or any config-loading subcommand) on `v4.0.0`.
* **Then:** Instead of silently ignoring retired keys and launching a synthesized bare `default` profile without sandbox restrictions, `config.Load` / `prefs.Load` fails closed immediately with an error naming the file and retired key and instructing the user to migrate via an `aide v3.x` binary (`aide config migrate --write`) or update the file per the `v4.0.0` release notes.

### CUJ 3: User Edits Gateways With Unified Flags and Refreshes Multiplexer Resume Config

* **Given:** A user manages LLM gateways (which optionally reference built-in *gateway presets* — bundled provider definitions supplying default endpoint URLs, wire protocols, and standard API-key shell variable names) via CLI (`aide gateway add` and `aide gateway edit`), or resumes sessions via the Rex terminal multiplexer (`$XDG_CONFIG_HOME/rex/aide.lua`) and Operating System Command (OSC) 7577 terminal escape sequences (custom terminal sequences `aide` emits so multiplexers can record and replay `aide --resume <uuid>` commands).
* **When:** The user runs `aide gateway edit <name> --from-env` (with or without an explicit env var name), `--key-stdin`, `--refresh-ttl`, or `--secret-store`, runs `aide doctor --fix`, or passes a retired `v3` flag (`--context`, `--auth`, `--yolo`, `--token-stdin`).
* **Then:** `aide gateway add` and `aide gateway edit` accept identical flag names (resolving bare `--from-env` against the gateway's effective preset); Cobra rejects retired flags; newly installed Rex `aide.lua` and OSC 7577 resume argv reconstruction tables omit retired flags; and `aide doctor` emits an auto-fixable warning (`aide mux rex install`) when an older `$XDG_CONFIG_HOME/rex/aide.lua` still references retired `v3` flags.

## Technical Plan (Architecture)

### Observed Architecture & Grounding Evidence

* **Analyzed Scope & Index Provenance:** Grounded against the full semantic graph index at commit `f831b341cd6670b5ed447db6f2b08992bb9641f5` and re-verified after rebasing `chore/trim-bloat` onto `main` at `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47` (20,669 nodes, 111,011 edges; zero design-critical coverage gaps) plus direct source inspection across `cmd/aide`, `internal/*`, `pkg/seatbelt/*`, `schemas/`, `.greptile/`, and `test/e2e/`.
* **Dependency Direction & Layering:** Production imports flow top-down without Go package cycles (measured via Martin's Instability `I = Ce / (Ca + Ce)`):
  * **Entry layer (`cmd/aide`, `I = 1.00`):** Cobra CLI commands, flag parsing, and `--format text|json` output.
  * **Orchestration & UI layer (`internal/launcher` `I = 0.98`, `internal/tui/*` `I = 0.90–0.92`, `internal/sessionhost`, `internal/sessionctl`):** Resolves launch plans, supervises PTY child sessions, exposes the per-session Unix domain socket control plane (`sessionctl`), and drives BubbleTea TUIs.
  * **Domain & Adapter layer (`internal/sandbox` `I = 0.55`, `internal/config` `I = 0.34`, `internal/gateway`, `internal/secrets`, `internal/mux`, `internal/trust`, `internal/consent`):** Loads modular YAML files, decrypts SOPS stores via `plugin.ClientUI`, manages multiplexer integrations, and compiles OS sandbox policies.
  * **Foundation & Leaf layer (`internal/fsutil`, `pkg/seatbelt` `I = 0.00`, `pkg/landlock`, `schemas` `I = 0.00`):** Symlink-safe atomic file primitives, OS sandbox rule builders (`pkg/seatbelt` enforces zero `internal/*` imports), and embedded JSON Schema Draft 2020-12 definitions.
* **Existing Reuse Anchors:**
  * `internal/config/split.go` (`checkAllowedKeys` and `validCoreConfigKeys`) already validates top-level YAML keys for `sandbox.yaml` and `provisioning.yaml` and enumerates the six valid `config.yaml` keys (`default_profile`, `agents`, `preferences`, `mux`, `statusline`, `usage`).
  * `internal/launcher/runtime.go` (`NewRuntimeDir`, `CleanStale`), `internal/secrets/manager.go` (`secureTempDir`), and `cmd/aide/secrets.go` (`secretsStagingBaseDir`) already manage per-process runtime directories without `github.com/adrg/xdg`.
  * `internal/secrets/clientui.go` (`uiKeyServiceServer`) already handles all production SOPS encryption and decryption while delegating non-`age` master keys to SOPS's embedded `keyservice.Server`.
* **Local Pre-Push Review Configuration (`.greptile/` and `/gate:check`):** `.greptile/config.json`, `.greptile/files.json`, and `.greptile/skills/*.md` configure path-scoped security, hygiene, logic, and documentation-sync rules executed locally by the `/gate:check` pre-push review runner required by `AGENTS.md`.

### Proposed Component Architecture Across Four Sequential Slices

```mermaid
flowchart TD
    CLI["cmd/aide (Unified v4 Flags, No Legacy Migrate/Context/Use/Setup Cmds)"]
    LAUNCH["internal/launcher & internal/sessionhost (OSC 7577 v4 Argv Allowlist)"]
    MUX["internal/mux (Rex aide.lua v4 Flag Allowlist)"]
    CFG["internal/config (+ GatewayPreset*, checkAllowedKeys Fail-Closed v4 Validation)"]
    SEC["internal/secrets (ClientUI-Only Surface + getsops/sops/v3)"]
    DISP["internal/ui & internal/display (No Dead Banner Templates or YAML Lexer)"]
    TRUST["internal/trust (+ ApprovalStore & HashBuilder)"]
    SBX["internal/sandbox (OS Sandbox Policy Compiler)"]
    SEAT["pkg/seatbelt & guards (Owned Fail-Closed Gitconfig INI Reader, Zero internal/* Deps)"]
    FS["internal/fsutil (+ Home/XDG/StateDir/RuntimeBaseDir Helpers & Dedup)"]
    SCH["schemas (Embedded v4 JSON Schemas)"]

    CLI --> LAUNCH
    CLI --> CFG
    CLI --> SEC
    CLI --> DISP
    CLI --> MUX
    LAUNCH --> CFG
    LAUNCH --> SEC
    LAUNCH --> SBX
    LAUNCH --> TRUST
    CFG --> TRUST
    CFG --> FS
    CFG --> SCH
    SBX --> FS
    SBX --> SEAT
```

#### Slice 1: Dead Code, Unused Banner Templates, Pre-`ClientUI` Secrets & Scratch File Removal (Zero UX Delta)

* **Unused Banner Template Removal (`internal/ui` and `cmd/aide`):** Move `TestSanitizeIcon` and `TestProvenanceTag` out of `internal/ui/funcmap_test.go` into a retained `internal/ui` test file (preserving terminal-escape sanitization coverage on `.aide.yaml` icons), then delete `ui.RenderBanner`, `ui.EffectiveBannerStyle`, `cmd/aide:effectiveBannerStyle`, `colorFuncMap` (`internal/ui/funcmap.go`), `internal/ui/templates/*.tmpl`, template-only helpers in `internal/ui/gateway_view.go`, and their dead unit tests (`banner_test.go`, `banner_layers_test.go`, `funcmap_test.go`, `isolation_tier_test.go`, `cmd/aide/banner_integration_test.go`, `cmd/aide/banner_style_test.go`), while retaining live `ProvenanceTag`, `CredentialSummary`, `SanitizeIcon`, `SourceLabel`, `GatewaySummary`, `types.go`, `consentprompt.go`, `picker.go`, and `json_profile_keys.go`. This removes `github.com/fatih/color` from `internal/ui` without replacement code.
* **Secrets Surface Consolidation (`internal/secrets`):** Keep `clientui.go` as the single decryption and key-service path (preserving `getsops/sops/v3` multi-backend KMS/Vault/PGP/age support), relocate live `sopsErrorDetail` into `clientui.go` alongside retained `parseFlatSecretsYAML` and `resolveSecretsPath`, port unique scalar-coercion, nested-map rejection, plugin, and symlink assertions onto `DecryptSecretsWithUI`, `*WithUI` manager methods, and `RotateKeysWithUI`, and delete all test-only non-UI wrappers (`DecryptSecretsFile`, `setupDecryptEnv` — removing `sops/v3/decrypt` — `LoadSecretsMap`, `Manager.Create`/`Edit`/`SetKeys`/`CreateFromContent`/`EditFromContent`/`SetKey`/`ReplaceKey`/`DeleteKey`/`encryptWithAge`, `reencryptInPlaceWithUI`, `secrets.Rotate`, and `secrets.RotateWithUI`).
* **Zero-Caller Symbol & Doc Sync:** Delete the remaining zero-caller symbols (`MCPAggregator`, test-only `config.WriteConfig`, `config.RuntimeDir`, `config.RuntimeDirFrom`, `ProjectGate.SetBanner`, `EditSession.TempFile`, `MatchesNeverAllow`, `GuardDetail`, `KeyValueInput.ClearError`, `DiffView.TotalLines`, `yubikey.Modal.SetIdle`, `yubikey.RunAction`, `yubikey.RunDecrypt`, `guards.EnvOverridePath`, and test-only `guards.ParseGitConfig`). Update [DESIGN.md](../../DESIGN.md) (Design Decisions `DD-4` and `DD-8`) and `.greptile/config.json` (`secrets-ephemeral-and-redaction` prose referencing `sops/v3/decrypt`).
* **Scratch File Cleanup (`docs/designs/gateway/`):** Verify zero inbound links from enduring docs and delete the 9 intermediate EGM working files (`concepts_brief.md`, `design_draft.md`, and 7 `*_report.md` files), keeping [docs/designs/gateway/design.md](gateway/design.md) intact.

#### Slice 2: Single-Purpose Direct Dependency Removal (Zero UX Delta)

* **Drop `github.com/adrg/xdg` & Harden Fail-Closed Config Root Resolution (`internal/config/paths.go`, `internal/secrets`):** Remove `adrg/xdg` from `configHome()` by checking `$XDG_CONFIG_HOME` (when `filepath.IsAbs`) *before* resolving the home directory via `os.UserHomeDir()`, an absolute `$HOME`, or `user.Current().HomeDir`. When none yields an absolute directory, `configHome()` returns `""`, and `DirFrom`, `FilePathFrom`, `SecretsDirFrom`, and `ResolveSecretPathFrom` return `""` whenever `!filepath.IsAbs(base)` (never `filepath.Join("", "aide")`, which would resolve to a working-directory-relative `./aide/` path in an untrusted checkout). Require `config.Load`, config writers, and `secrets.resolveSecretsPath` (removing its relative `home = "~"` fallback) to reject empty or non-absolute config/secret directories with an explicit error. Update [DESIGN.md](../../DESIGN.md) (`Dependencies` and `DD-3`).
* **Drop direct `github.com/goccy/go-yaml` and `github.com/fatih/color` (`internal/display`, `cmd/aide`):** Delete `display.HighlightYAML` so `aide config show` (and `cmd/aide/profile_migrate.go` until Slice 4 deletes that file) writes plain byte-exact YAML, remove stale `fatih/color` exclusions from `.golangci.yml`, and run `go mod tidy` (`adrg/xdg` and `go-git/v5` disappear from `go.mod`; both `fatih/color` and `goccy/go-yaml` demote to `// indirect` via `getsops/sops/v3`).
* **Drop `github.com/go-git/go-git/v5` (`pkg/seatbelt/guards/gitconfig.go`):** Replace `go-git/v5/plumbing/format/config` with an owned `git-config(1)` INI reader returning an ordered list of `(section, subsection, key, value, hasValue)` entries (preserving duplicate `include.path` and `includeIf.*.path` options in single-pass file order, requiring `hasValue == true` on `path` options so value-less `[include]\n path` lines never grant `$HOME/true`, treating value-less `commit.gpgsign` as `true` while `gpgsign = false` resets `false`, and using last-one-wins lookup for scalar keys). Supported grammar covers case-insensitive sections and keys, case-sensitive quoted subsections (`[includeIf "gitdir:..."]`) plus legacy `[section.subsection]` dot headers, `#`/`;` comments outside quotes, trailing `\` line continuations, quoted value escapes (`\n`, `\t`, `\b`, `\"`, `\\`), and UTF-8 byte-order mark (BOM) stripping. On malformed syntax, `parseConfigFile` returns a `nil` `*gitConfig` struct pointer so `gitIntegrationGuard` grants zero unverified paths from corrupt files without crashing launch. Validate parity via a pre-removal differential `go test -fuzz` check against `go-git` scoped to single-file decoding on `go-git`'s supported subset (noting intentional `git-config(1)` bug fixes for interleaved `[include]`/`[includeIf]` order and multi-`path` `[includeIf]` subsections), and commit a permanent standalone `FuzzParseGitConfig` test and corpus in `pkg/seatbelt/guards` before removing `go-git/v5` from `go.mod`.

#### Slice 3: Cycle-Free Wrapper Package Consolidation (Zero UX Delta)

* **`internal/homepath` + `internal/statedir` + `internal/sliceutil` → `internal/fsutil`:** Move tilde/home/XDG helpers (`ExpandHome`, `CollapseHome`, `Tilde`, `TildeSlice`, `XDG`), XDG state/cache paths (`StateDir`, `StatePath`, `CacheRoot`, `DiagnoseDir`), unified `$XDG_RUNTIME_DIR` base resolution (`RuntimeBaseDir`, verifying `filepath.IsAbs` and an existing `os.Stat(base).IsDir()` directory with symlink canonicalization else `os.TempDir()`, shared across `launcher.NewRuntimeDir`, `launcher.CleanStale`, `secrets.Manager.secureTempDir`, and `cmd/aide/secrets.go:secretsStagingBaseDir`), and generic slice deduplication (`Dedup[T comparable]`) into `internal/fsutil`.
* **`internal/hashutil` + `internal/approvalstore` → `internal/trust`:** Fold length-prefixed SHA-256 digest framing (`HashBuilder` / `NewHashBuilder`) and JSON approval persistence (`ApprovalStore` / `NewApprovalStore`, hardening `DefaultRoot()` to require an absolute `$XDG_DATA_HOME` or resolved home directory rather than falling back to relative `.local/share/aide`) into `internal/trust` alongside `.aide.yaml` file-trust `Store`, updating `internal/consent` and `internal/session` callers.
* **`internal/gatewaypreset` → `internal/config`:** Fold static LLM gateway preset metadata into `internal/config` using `GatewayPreset*` exported names (`GatewayPreset`, `GatewayPresetKind`, `GatewayAPI`, `AllGatewayPresets`, `LookupGatewayPreset`, `GatewayPresetByShellVar`), keeping `internal/gateway -> internal/config` acyclic.
* **Pre-Push Gate Sync:** Update `.greptile/config.json`, `.greptile/files.json`, and `.greptile/skills/*.md` path globs and helper lists in lockstep.

#### Slice 4: `v4.0.0` Legacy Configuration & CLI Shim Sunset

* **Gateway & Plain Credential Contract Cleanup:** Move live `v4` helpers (`GatewayKeyVar`, `ChoiceIsUnset`, `GatewayCandidates`, `ValidateGatewayChoices`, and stale gateway-choice warnings) from `gateway_convert.go` into `internal/config/gateway.go`, and rewire runtime readers from `Context.ConvertedGateways` to `Context.Gateways`. Delete two `v3`-only migration helpers that have no `v4` role (`v4` `config_dir` / `config_dir_name` isolation and `validateProfileDirs` remain intact): `synthesizeGatewayCredentials` (which synthesized in-memory credential bindings solely for legacy pre-gateway profiles) and `Config.isolateNativeDirs` / `Context.IsolatedEnv` (which temporarily stripped native harness directory env vars in memory while awaiting `gatewaymigrate.Apply`). Retain `DefaultCredentialsForHarness` for plain `default_credentials:`, keep `SetBannerCredentials` emitting `"auth_mode": "api"` when `len(plan.Bindings) > 0`, and standardize `GatewayConfig` on `URL` (staying empty on disk for unmodified preset gateways) while routing every endpoint display, validation, binding, and cache-matching consumer across `internal/config`, `internal/launcher`, `internal/explain`, `internal/tui/dashboard`, `internal/tui/modal`, and `cmd/aide` through `gw.EndpointURL()` / `gateway.Endpoint(gw).BaseURL` (updating `schemas/profile.schema.json` in lockstep).
* **Fail-Closed Allowed-Key & Legacy-Provider Validation:**
  * Enforce `checkAllowedKeys` (`internal/config/split.go`) on `config.yaml` against `validCoreConfigKeys` (`default_profile`, `agents`, `preferences`, `mux`, `statusline`, `usage`), appending an actionable `v4.0.0` upgrade hint whenever a rejected key is a retired `v1`–`v3` key (`contexts`, `default_context`, `profiles`, any of the 7 `validSandboxFileKeys` including `never_allow*`/`scrub_env`, any of the 3 `validProvisioningFileKeys`, or `v1` flat `agent`/`secret`/`env`/`match`).
  * In `DecodeProfileYAML` and `validateCredentials` (at `config.Load` time), reject retired profile/gateway YAML keys (`base_url`, `harnesses`, `profile`, `profile_dir`), trim built-in `credentials:` provider definitions to `"gemini"` only (failing closed on retired built-in gateway names `anthropic`, `openai`, `openrouter`, and `codex` under `credentials:`), and enforce `CheckNoProviderSettings` at load time (rejecting profile `env:` provider secrets/endpoints and `credentials:` bindings that set provider endpoint/switch vars or route gateway-preset keys to gateway-capable harnesses `claude`, `codex`, `pi`, `omp`, and `opencode`, while keeping `credentials.gemini`, env-only harness bindings, and non-preset secrets valid and updating stale `harnesses:` error hints to `agents:`).
  * Delete `bytes.ReplaceAll(..., "harnesses:", "agents:")` in `writer.go`, collapse residual always-false migration flags and save wrappers (`Config.LegacyMonolithic`, `Config.NeedsGatewayMigration`, `Config.ProfileSchema`, `doctor.Report.{LegacyLayout,GatewayMigration}`, `internal/doctor/fix.go` legacy checks, `readOnlyMigrateHint`, and `cmd/aide/config_migrate_nudge.go`), and reject `version: 1` or legacy `"credentials"`/`"harness"` JSON keys in `preferences.json` (deleting `Preference.LegacyCredentials`, `Preference.LegacyHarness`, `prefs.Selection`, `prefs.SaveBackingUpTo` v1 backup paths, and orphaned `fsutil.BackupToDir`).
* **Retired CLI Commands, Flags & Configuration Reference Table:**

| Retired Surface (`v1`–`v3`) | Location / Scope | `v4.0.0` Replacement & Disposition |
| :--- | :--- | :--- |
| `aide context ...`, `aide use`, `aide setup` | Hidden deprecated Cobra commands (`cmd/aide`) | Use `aide profile ...` (`aide profile bind` / `create`); `aide config setup` dashboard section routing stays valid. |
| `aide config migrate`, `aide profile migrate` | `cmd/aide/profile_migrate.go`, `internal/config/migrate.go`, `internal/gatewaymigrate` | Removed; migrate unsplit/`v1`–`v3` configs with an `aide v3.x` binary or edit YAML keys per `v4.0.0` release notes. |
| `--context` (bound on 20+ subcommands) | Root, `sandbox`, `cap`, `env`, `hook`, `provision`, `status`, `statusline`, `sync`, `adopt`, `profile` | Use `--profile`. |
| `--auth` (`login` / `api`) & `launcher.AuthMode` | Root launch, `aide project set`, OSC 7577, Rex `aide.lua` | Removed; use `--gateway none` for native harness login (`"auth_mode": "api"` JSON output field stays intact when bindings are active). |
| `--yolo`, `--no-yolo` | Root launch, OSC 7577, Rex `aide.lua`, `doctor_eval.go` hints | Use `--auto-approve` / `--no-auto-approve` on CLI (YAML `yolo:` config keys remain unchanged). |
| `--harness`, `--harnesses` | `gateway add/edit/use`, `project set/clear`, `session stage/apply` | Use `--agent` and `--agents`. |
| `--token-stdin`, `--token-env`, `--ttl`, `--store` | `aide gateway add` (deprecated) and `aide gateway edit` (unified) | Both `gateway add` and `gateway edit` accept `--key-stdin`, `--from-env` (with bare `--from-env` auto-detecting the gateway's effective preset, matching `gateway add`), `--refresh-ttl`, and `--secret-store`. |
| `contexts:`, `default_context:`, inline monolithic blocks | `~/.config/aide/config.yaml` | Fail-closed error; move sections into `sandbox.yaml`, `provisioning.yaml`, and `profiles/<name>.yaml` (`default_profile:` in `config.yaml`). |
| `profile:`, `profile_dir:`, `gateways.*.base_url:`, `harnesses:` | `~/.config/aide/profiles/<name>.yaml` | Fail-closed error; use `config_dir_name:`, `config_dir:`, `gateways.<name>.url:`, and `agents:`. |
| `credentials.{anthropic,openai,openrouter,codex}` & gateway-harness LLM `credentials:`/`env:` | `~/.config/aide/profiles/<name>.yaml` | Fail-closed error; configure gateway-capable LLM providers under `gateways:` (`credentials.gemini`, env-only harness keys, and plain non-LLM `credentials:` stay valid). |
| `version: 1`, `"credentials"`, `"harness"` | `~/.local/state/aide/preferences.json` | Fail-closed error; use `version: 2` (`"agent"` and `"gateway"` keys). |

* **Multiplexer Resume Allowlists, `EvaluateDoctor` & Doc/E2E Sync:** Both `internal/sessionhost/osc_emit.go` (`BuildKeptAideArgv`) and `internal/mux/rex.go` (`rexAideLuaResumeBlock`) maintain static flag-arity allowlists to reconstruct `aide --resume <uuid>` commands from `os.Args`; remove `--context`, `--auth`, `--yolo`, and `--no-yolo` from both tables. In `internal/launcher/doctor_eval.go`, remove retired `config.legacy-layout` and `config.gateway-migration` findings, update stale `--yolo` hint text to `--auto-approve`, and add XDG-aware check `ID: "mux.rex.stale_flags"` (`SeverityWarning`, `WidensAccess: false`, `Fix.Argv: []string{"aide", "mux", "rex", "install"}`) inspecting `$XDG_CONFIG_HOME/rex/aide.lua` while ignoring `fs.ErrPermission` when `AIDE_SANDBOX=on`. In `test/e2e`, update the 14 active profile YAML fixtures from `base_url:`/`harnesses:` to `url:`/`agents:`, switch the 2 diagnose-redaction fixtures (`tier1` and `tier2`) from `credentials.anthropic`/`openai` to plain credential names (keeping all 16 plain-credential E2E tests passing), and update the 3 `aide setup` E2E tests to `aide config setup` / `aide config` alongside retired-flag E2E tests. Synchronize `schemas/*.schema.json`, `.greptile/`, [README.md](../../README.md), [DESIGN.md](../../DESIGN.md) (`DD-1`, `DD-12`, `DD-16`, `DD-40`), [docs/cli-reference.md](../cli-reference.md), [docs/configuration.md](../configuration.md), [docs/profiles.md](../profiles.md), [docs/gateways.md](../gateways.md), [docs/capabilities.md](../capabilities.md), [docs/profiles-verification.md](../profiles-verification.md), and `v4.0.0` release notes.

### Risks, Constraints & Testing Strategy

| Risk / Failure Mode | Affected Slice | Mitigation & Verification Contract |
| :--- | :--- | :--- |
| Unmigrated `config.yaml` (`contexts:` or inline `never_allow*`) silently unmarshals into an empty config and launches an unsandboxed `default` profile | Slice 4 | `checkAllowedKeys` enforces `validCoreConfigKeys` on `config.yaml` before `ensureBuiltinDefault()`, failing closed on every retired or misplaced key; verified by unit and E2E negative tests. |
| Removing `GatewayConfig.BaseURL` sends an empty endpoint URL or misses model caches on preset gateways omitting `url:` on disk | Slice 4 | Every URL display, validation, binding, and cache-matching consumer across `config`, `launcher`, `explain`, `tui`, and `cmd/aide` resolves effective endpoints via `EndpointURL()` / `gateway.Endpoint(gw).BaseURL`; verified with warm-cache preset tests. |
| Custom gitconfig INI reader diverges from `git-config(1)` on quotes, dot subsections, value-less keys, duplicate `path`, or corrupt files | Slice 2 | `hasValue` distinguishes value-less booleans from required `path =` assignments; differential `go test -fuzz` check against `go-git`'s supported subset runs prior to `go-git` removal; corrupt files return a `nil` `*gitConfig` pointer; standalone `FuzzParseGitConfig` corpus stays in `pkg/seatbelt/guards` with `>=80%` coverage. |
| Unresolved `$HOME` and `$XDG_CONFIG_HOME` produces a relative `./aide/` path in an untrusted working directory or shared `/tmp/.config` | Slices 2 & 3 | `configHome()` and `trust.DefaultRoot()` check absolute `$XDG_CONFIG_HOME` / `$XDG_DATA_HOME` first, then `os.UserHomeDir()` / absolute `$HOME` / `user.Current().HomeDir`; `*From` helpers return `""` on non-absolute bases; `config.Load`, writers, and `resolveSecretsPath` reject empty/relative directories. |
| Deleting pre-`WithUI` secret helpers or migration files drops package coverage below `.testcoverage.yml` `80%` gates or regresses live features | Slices 1–4 | Port unique assertions (`TestSanitizeIcon`, `TestProvenanceTag`, `*WithUI`, `RotateKeysWithUI`) first; keep `test/e2e` unmodified across Slices 1–3; in Slice 4 preserve all 16 plain-credential E2E tests while updating `base_url:`/`harnesses:`/`aide setup`/retired-flag fixtures; run `make all`, `make test/coverage`, `make test/linux`, `make lint`, `make security/gosec`, `make security/vuln`, `make site/check`, and `/gate:check`. |

## Alternatives Considered

### Alternative A: Replace `github.com/getsops/sops/v3` With an `age`-Only SOPS YAML Envelope

* **Pros:** Drops ~110 transitive cloud SDK, gRPC, Envoy control-plane, and database modules from `go.mod` and reduces symbol-table size in `bin/aide`.
* **Cons:** Restricts encrypted secret stores to `age` (`X25519`, hybrid post-quantum, SSH, and `age-plugin-yubikey`) stanzas only, breaking SOPS stores encrypted with AWS KMS, GCP KMS, Azure Key Vault, HashiCorp Vault, or PGP.
* **Reason for Rejection:** `aide` relies on SOPS `keyservice.Server` delegation in `internal/secrets/clientui.go` so users can encrypt secret stores with any backend SOPS supports, not only `age` keys.

### Alternative B: Delete Historical Specifications in `docs/superpowers/specs/` and Finalized `docs/designs/*.md`

* **Pros:** Removes 88 historical markdown files from the repository tree and prevents search tools from matching pre-v3 schema terms in older point-in-time design documents.
* **Cons:** Destroys architectural decision history (threat models, rejected alternatives, and security rationales not repeated in user reference docs), breaks active `spec_id` links on open Beads (`bd`, the repository's issue tracker) issues, and saves zero bytes of compiled Go code or runtime complexity.
* **Reason for Rejection:** Finalized design specifications in [docs/designs/](SITEMAP.md) and `docs/superpowers/specs/` provide essential architectural context for modifying the codebase safely; only the 9 intermediate EGM review working files in `docs/designs/gateway/` are removed.

### Alternative C: Retain `aide config migrate` and Pre-v3 In-Memory Translators Through `v4.x`

* **Pros:** Allows users upgrading directly from `v1`/`v2` `contexts:` configs or unsplit `v3` `config.yaml` files to run `aide` without migrating first on a `v3.x` binary or editing YAML keys manually.
* **Cons:** Preserves ~8,000 lines of multi-era conversion, deep-cloning, backup, and 24-hour stderr nudge code across `internal/config`, `internal/gatewaymigrate`, `internal/launcher`, and `cmd/aide`.
* **Reason for Rejection:** `v4.0.0` establishes a major-version breaking boundary documented in release notes; enforcing fail-closed `checkAllowedKeys` validation prevents silent profile or sandbox loss while removing ~8,000 lines of legacy translation code.

### Alternative D: Partial or Skipped Wrapper-Package Consolidation

* **Pros:** Folding only 3 packages (`homepath` + `statedir` into `internal/fsutil` and `gatewaypreset` into `internal/config`) or skipping package consolidation avoids renaming `approvalstore.Store` / `hashutil.Builder` and avoids `internal/consent` and `internal/session` importing `internal/trust`.
* **Cons:** Leaves 24–120 LOC single-file helper packages (`internal/sliceutil`, `internal/hashutil`, `internal/approvalstore`) separated across `internal/`.
* **Reason for Rejection:** Folding all 6 single-file wrapper and helper packages using collision-free exported names (`ApprovalStore`, `HashBuilder`, `GatewayPreset*`, `StateDir`, `RuntimeBaseDir`) reduces internal package count further while keeping the Go import graph acyclic.

### Alternative E: Re-Implement `display.HighlightYAML` With a Custom YAML Syntax Highlighter

* **Pros:** Preserves ANSI token coloring when running `aide config show` on interactive color terminals after `github.com/goccy/go-yaml` and `github.com/fatih/color` are removed.
* **Cons:** Requires writing and maintaining custom YAML lexing and `colorprofile` gating code for a single CLI command (`aide config show`), risking miscolored multiline block scalars, URLs, and `#` characters inside quoted strings.
* **Reason for Rejection:** Deleting `display.HighlightYAML` (alongside the unused `internal/ui` banner template engine) eliminates both `goccy/go-yaml` and direct `fatih/color` with zero replacement code while emitting byte-exact YAML from `aide config show`.

### Alternative F: 50% Codebase Rewrite Into Declarative TUI, CLI, and Provisioning Frameworks

* **Pros:** Could reduce total production Go LOC by ~50% by replacing BubbleTea views, Cobra mutation handlers, and per-harness adapters with custom schema-driven engines.
* **Cons:** High regression risk across narrow/standard/wide TUI layout tests ([docs/tui-design-system.md](../tui-design-system.md)), comment-preserving YAML writes, and harness-specific quirks, while introducing new internal framework abstractions.
* **Reason for Rejection:** The objective is deleting dead code, single-purpose dependencies, wrapper packages, and retired compatibility shims rather than rewriting working subsystems into new frameworks.

--------------------------------------------------------------------------------

## Non-Functional Requirements

* **Security & Sandbox Preservation:**
  * Removing `setupDecryptEnv` (`internal/secrets/sops.go`) eliminates process-wide `os.Setenv("SOPS_AGE_KEY", ...)` mutation during secret loading; live secret decryption continues to zeroize plaintext buffers (`defer clear(...)` / `ClearMapValues`), preserve per-key `sops.UserError` diagnostics via `sopsErrorDetail`, and route interactive hardware prompts through `plugin.ClientUI` without touching `/dev/tty` in headless contexts.
  * Unresolved `$HOME` and `$XDG_CONFIG_HOME` / `$XDG_DATA_HOME` environments must fail closed with an error rather than resolving config, secret, or approval paths relative to the current working directory or shared `/tmp/.config`.
  * The owned Git-config INI reader in `pkg/seatbelt/guards/gitconfig.go` must return a `nil` `*gitConfig` pointer on syntax corruption, require explicit `=` assignments on `path` keys, and resolve symlinks identically to the current implementation so `gitIntegrationGuard` never grants wider filesystem read paths than Git itself uses.
  * `config.Load` and `prefs.Load` must reject retired `v1`–`v3` keys fail-closed before `ensureBuiltinDefault()` runs, preventing silent fallback to an unconfigured `default` profile.
* **Rollout, Compatibility & Release Notes:**
  * Slices 1, 2, and 3 introduce zero CLI flag, JSON output, or configuration schema changes (`aide config show` prints plain byte-exact YAML) and keep `test/e2e` unmodified.
  * Slice 4 introduces `v4.0.0` breaking removals documented in `CHANGELOG` / release notes using the Retired `v4.0.0` CLI & Configuration Reference Table above, including `aide mux rex install` refresh guidance (`aide doctor --fix`).

--------------------------------------------------------------------------------

### Additional Resources

* [README.md](../../README.md) — Top-level overview and quickstart
* [DESIGN.md](../../DESIGN.md) — Architecture and Design Decisions (`DD-1`..`DD-43`)
* [docs/cli-reference.md](../cli-reference.md) — CLI command and flag reference
* [docs/configuration.md](../configuration.md) — Modular YAML configuration reference
* [docs/profiles.md](../profiles.md) — Profile matching, directories, and gateway bindings
* [docs/gateways.md](../gateways.md) and [docs/capabilities.md](../capabilities.md) — Gateway and capability user guides
* [docs/designs/gateway/design.md](gateway/design.md) and [docs/designs/gateway-redesign.md](gateway-redesign.md) — Multi-harness gateway architecture

--------------------------------------------------------------------------------

*Drafted with EGM.*
