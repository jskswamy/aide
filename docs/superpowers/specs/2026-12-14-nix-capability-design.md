# Built-in `nix` Capability (with `devenv` and `devbox` Variants)

**Date:** 2026-12-14
**Tracking Issue:** `AIDE-ija6`
**Status:** Approved (2026-12-14)
**Code Revision:** `418093bf7092b8c0f48098c333c5c85c71114f5f` (clean working tree)

---

## 1. Intent & Problem Statement

Projects using Nix-based development environments (`nix develop`, `nix flake check`, `nix eval`, `devenv`, `devbox`) fail inside an `aide` sandbox on macOS and lack built-in capability support on Linux:

1. **macOS APFS ancestor traversal (`opendir`):** Nix's path canonicalization on case-insensitive APFS opens each ancestor directory along a path to verify exact casing and resolve symlinks. `aide`'s `filesystem` guard only grants `file-read-data` on `$HOME` (literal) and `file-read-metadata` on `(subpath "$HOME")`, so commands like `nix eval`, `devenv tasks list`, or `devbox run` fail with:
   ```text
   error: opening directory '<home>/<ancestor>': Operation not permitted
   ```
2. **Impure `nixpkgs` evaluation (`~/.config` literal + `~/.config/nixpkgs`):** Any impure Nix evaluation (`devenv`, `nix-shell`, `nix eval --impure`) imports `nixpkgs/pkgs/top-level/impure-overlays.nix`, which calls `builtins.pathExists ~/.config/nixpkgs/overlays.nix`. On macOS/APFS this requires `file-read-data` on the literal config parent directory (`$XDG_CONFIG_HOME` or `~/.config`) and read access to `<configBase>/nixpkgs`.
3. **Unenforced privilege boundary in `nix-toolchain`:** Today, `pkg/seatbelt/guards/guard_nix_toolchain.go` is an `always` guard (active whenever `/nix/store` exists) that unconditionally grants `nix-daemon` socket access, writable `~/.local/state/nix`, `~/.cache/nix`, and `~/.nix-profile`, and readable `~/.config/nix` (which routinely stores `access-tokens` GitHub/GitLab PATs) — even in non-Nix repos, and despite the TUI (`internal/tui/dashboard/view_access.go`) describing `nix-toolchain` as `"Nix store (read-only)"`. Furthermore, on macOS under the default `network: outbound` policy, `guard_network.go` emits an unfiltered `(allow network-outbound)`, which permits all `AF_UNIX` `connect()` calls unless explicitly denied.
4. **Missing wrapper state, env vars, and Linux parity:** `devenv` (`~/.local/share/devenv`, `~/.cache/devenv`, `~/.config/devenv`) and `devbox` (`~/.local/share/devbox`, `~/.cache/devbox`, `~/Library/Caches/devbox` on macOS) fail without their state/cache paths; `clean_env` (optional environment scrubbing that strips non-allowlisted host variables) strips `NIX_*`, `DEVENV_*`, and `DEVBOX_*`; and Linux Landlock/`bwrap` only allow `/nix/store` in `linuxSystemReadable`, missing `/nix/var/nix/*`, `/etc/nix`, and `/nix/var/nix/daemon-socket/socket`.

### Goals
- Provide a first-class, built-in `nix` capability with `nix` (default), `devenv`, and `devbox` variants that work for **any user, any `$HOME`, any `ProjectRoot` (including external volumes, symlinks, and linked git worktrees), and custom `XDG_CONFIG_HOME`** for Nix/`nixpkgs` config (with standard XDG default locations for `devenv`/`devbox` wrappers).
- Enforce a real security boundary: trim `nix-toolchain` (`always`) to read-only `~/.nix-profile` for running Nix-installed host tools, **explicitly deny** `nix-daemon` socket connections on macOS when the opt-in `nix` guard is inactive, and move `nix-daemon`, `~/.config/nix`, `~/.nix-defexpr`, writable Nix/wrapper state, and ancestor `file-read-data` traversal behind the opt-in, high-access `nix` capability.
- Guarantee zero sibling-path leakage on macOS: ancestor and config-parent rules use `(literal ...)` exclusively, never `(subpath ...)`.
- Provide Linux Landlock and `bwrap` parity via `GuardResult.Readable` / `GuardResult.Writable` without `bwrap` mount shadowing.

### Non-Goals & Anti-Goals
- **Non-goal (host-side daemon network isolation):** `nix-daemon` runs on the host outside Seatbelt, Landlock, and `bwrap --unshare-net`. Substituter binary-cache fetches (`cache.nixos.org`, `devenv.cachix.org`) and Fixed-Output Derivations (FODs) execute in the **host** network namespace, bypassing `aide`'s `network: none` and `allow_ports` restrictions. Client-side flake input fetches (e.g. `github.com` via `libgit2`) still follow the sandbox's network policy.
- **Non-goal (single-user / non-daemon Nix builds):** Single-user Nix installations that write directly to `/nix/store` or `/nix/var/nix/db` without a daemon are unsupported; `/nix/store` and `/nix/var/nix/*` remain read-only.
- **Non-goal (Determinate Nix Crashpad telemetry):** Determinate Nix 3.x logs a non-fatal `bootstrap_check_in org.chromium.crashpad.child_port_handshake.*: Permission denied (1100)` stderr message on macOS under Seatbelt (commands still exit `0`). We will not open broad Mach bootstrap registration for Crashpad.
- **Non-goal (automatic `local-services`):** `local-services` is an existing opt-in capability granting SysV/POSIX shared memory and temp Unix-socket binds for local databases/daemons on macOS. Users running `devenv up` or `devbox services` compose `nix` + `local-services` explicitly.
- **Anti-goal:** Hardcoding any user home path, `/Users/<name>/source`, or emitting `(subpath ...)` on ancestor directories or `$XDG_CONFIG_HOME` / `~/.config`.

---

## 2. Architecture Grounding & Evidence

- **Scope analyzed:** `internal/capability/`, `internal/sandbox/`, `pkg/seatbelt/guards/`, `internal/tui/dashboard/view_access.go`, `internal/tui/modal/`, `schemas/`.
- **Evidence provenance:** Direct source inspection at commit `418093bf7092b8c0f48098c333c5c85c71114f5f` (no uncommitted changes) + live empirical verification with `/usr/bin/sandbox-exec` against Determinate Nix 3.24.1 (`nix 2.35.3`), `devenv 2.4.0`, and `devbox 0.22.0` on macOS (arm64).
- **Coverage gap:** Graph index refresh via `codebase-memory-mcp` failed (`index_repository` exit 1: `CBM index worker could not start: active daemon coordination could not be verified safely`). Cross-package dependencies and callers were verified directly via `go list` and `rg` across `internal/`, `pkg/`, `cmd/`, and `schemas/`.

### Observed Architecture & Seams
- **Dependency direction (acyclic DAG):**
  - `internal/capability` → `internal/config`, `internal/consent`, `internal/envscrub` (no dependency on `internal/sandbox` or `pkg/seatbelt/guards`).
  - `internal/sandbox` → `internal/capability`, `internal/config`, `pkg/seatbelt`, `pkg/seatbelt/guards`, `internal/envscrub`.
  - `pkg/seatbelt/guards` → `pkg/seatbelt` only (leaf package).
- **Capability → Sandbox seam:** `capability.Set.ToSandboxOverrides()` ([internal/capability/capability.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/capability/capability.go#L401-L443)) maps `EnableGuard`, `Readable`, `Writable`, `EnvAllow` into `config.SandboxOverrides` (applying `NeverAllowEnv`, the user-configured denylist of blocked env patterns, to `EnvAllow`). `sandbox.ApplyOverrides()` ([internal/sandbox/capabilities.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/capabilities.go#L28-L48)) merges `Unguard`, `ReadableExtra`, `WritableExtra`, `DeniedExtra`, `GuardsExtra`, `Allow`, `SSHPorts`, `AllowedMultiplexers`, and `NetworkMode` into `SandboxPolicy`; callers pass `overrides.EnvAllow` separately into `Policy.EnvAllow`.
- **Guard → Multi-Backend seam:** `seatbelt.Guard.Rules(*seatbelt.Context) GuardResult` feeds all three sandbox backends from one definition:
  - **macOS Seatbelt:** renders `GuardResult.Rules` as Seatbelt Profile Language (SBPL) expressions ([internal/sandbox/darwin.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/darwin.go#L109-L131)).
  - **Linux Landlock:** `DeriveGrantedPathSet` ([internal/sandbox/sandbox.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/sandbox.go#L433-L520)) collects `GuardResult.Readable` / `GuardResult.Writable`; `buildLandlockFSRulesWithWarnings` ([internal/sandbox/linux.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/linux.go#L580-L624)) emits `landlock.RWFiles(p)` for non-directory paths (such as Unix sockets) and `RWDirs(p).WithRefer()` / `RODirs(p)` for directories.
  - **Linux `bwrap`:** `applyBwrap` ([internal/sandbox/linux.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/linux.go#L931-L944)) binds all `Writable` paths (`--bind-try`) **before** all `Readable` paths (`--ro-bind-try`), so a readable parent must never enclose a writable child.
- **Path validation seam (`validateAndFilterPaths`):** `PolicyFromConfig` ([internal/sandbox/policy.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/sandbox/policy.go#L249-L263)) drops non-existent plain paths from `ReadableExtra`/`WritableExtra` unless they end in `/` or `/**` (`SplitSubtreePath`). Directory paths that may not exist on fresh machines must use a trailing `/` so first-run creation succeeds.
- **Existing Nix & filesystem rules:**
  - `guard_system_runtime.go` (`always`): grants `(allow file-read* (subpath "/nix") (subpath "/etc") ...)` and `file-read-metadata`/`file-read-data` on `(literal "/")`, `(literal "/Users")`, and `filepath.Dir(HomeDir)` when outside `/Users`.
  - `guard_network.go` (`always`): under default `network: outbound` (no `AllowPorts`), emits `(allow network-outbound)`, which permits all `AF_UNIX` `connect()` calls unless an explicit `(deny network-outbound (remote unix-socket ...))` overrides it (Seatbelt deny-wins, as used by `guard_aide_control.go` and `guard_multiplexer.go`).
  - `guard_filesystem.go` (`always`): grants macOS-only `file-read* file-write*` on `~/.cache` and `~/Library/Caches` (Linux Landlock/`bwrap` do **not** get blanket `~/.cache`), `file-read-data (literal "$HOME")`, and `file-read-metadata (subpath "$HOME")`. Its `IsValidExtraAllowOp` validator restricts raw SBPL strings in `Capability.Allow` (the capability field for non-filesystem macOS operations like `mach-lookup` or scoped `network-bind`) and deliberately rejects arbitrary `file-read-data (literal ...)` rules. It also defines `safeResolvedWidening(path, home)` — a symlink-widening helper that resolves symlinks via `EvalSymlinks` and returns the resolved target **only** if it remains inside `$HOME` (preventing symlinks from silently widening access outside `$HOME`).
  - `guard_aide_control.go`: defines reusable helpers `xdgBase(ctx, envKey, relDefault)` (returns `filepath.Clean(val)` if `envKey` is an absolute path in `ctx.Env`, else `ctx.HomePath(relDefault)`) and `pathVariants(p)` (returns cleaned, `ResolveNearest`, and `ResolveOrSelf` symlink variants).
- **Variant & schema seams:** `Capability.Markers` uses **OR** semantics; `Variant.Markers` uses **AND** semantics ([internal/capability/detect_variants.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/capability/detect_variants.go#L29-L54)). `IsHighAccess(c, isCustom)` (`isCustom == false` for built-ins) checks `highAccessBuiltins` ([internal/capability/capability.go](file:///Users/subramk/source/github.com/jskswamy/aide/internal/capability/capability.go#L55-L66)). `TestBuiltins_SchemaCapabilityNameParity` enforces exact parity between `Builtins()` keys and `$defs.CapabilityName.anyOf[0].enum` in `schemas/profile.schema.json` and `schemas/project.schema.json`.
- **TUI Protections polarity:** `internal/tui/dashboard/view_access.go` (`syncProtections`, lines 411–427) renders `[x]` as "Protected / Blocked" and currently hardcodes `if gName == "ssh"` to invert polarity for opt-in allow guards.

---

## 3. Approaches Considered

### Approach 1: Split `nix-toolchain` (`always`, read-only + default daemon deny) + Opt-in `nix` Guard + `nix` Capability with Variants *(Selected)*
- Trim `nix-toolchain` (`always`) to read-only `~/.nix-profile`, plus an explicit macOS Seatbelt `DenyRule` on `/nix/var/nix/daemon-socket/socket` whenever the opt-in `nix` guard is inactive (`!ctx.AllowNixDaemon`).
- Add an opt-in `nix` guard (`pkg/seatbelt/guards/guard_nix.go`, `Type() == "opt-in"`) registered alongside `SSHGuard()`, activated by `nix` capability's `EnableGuard: []string{"nix"}`.
- Add built-in `nix` capability (with `nix`, `devenv`, `devbox` variants) to `internal/capability/builtin.go`, add `"nix"` to `highAccessBuiltins`, and add `"nix"` to the embedded JSON schemas' `CapabilityName` enum (no new YAML config keys).
- **Why selected:** Reuses existing seams (`EnableGuard`, `GuardResult` → Seatbelt + Landlock + `bwrap`, `Variant` consent flow, `IsHighAccess`), enforces a real macOS daemon-socket deny boundary under default `network: outbound`, keeps `IsValidExtraAllowOp` narrow, and aligns `nix-toolchain` with its `"Nix store (read-only)"` UI label.

### Approach 2: Keep `nix-toolchain` Unchanged + Additive `nix` Capability *(Rejected)*
- Leaves `nix-daemon` socket, `~/.config/nix` (potential `access-tokens`), and writable `~/.local/state/nix` open in the `always` guard on macOS.
- **Why rejected:** Undermines classifying `nix` as `highAccessBuiltins` — every macOS sandbox on a Nix host could still talk to `nix-daemon` and read `~/.config/nix/nix.conf` without opting into `nix`.

### Approach 3: Dynamic Paths in `AddDynamicPathsWithEnv` + Widen `IsValidExtraAllowOp` *(Rejected)*
- `AddDynamicPathsWithEnv` (`internal/sandbox/capabilities.go`) injects runtime-computed paths/rules into resolved capabilities at launch; using it here would require relaxing `IsValidExtraAllowOp` so `Capability.Allow` accepts `file-read-data (literal ...)`.
- **Why rejected:** Widens `IsValidExtraAllowOp` for all custom capabilities and splits Nix sandbox logic across `capabilities.go` and `guard_filesystem.go` instead of keeping it self-contained in an opt-in guard like `ssh`.

---

## 4. Detailed Design

### 4.1. `seatbelt.Context` Flag & `nix-toolchain` Guard Trim
1. **`pkg/seatbelt/module.go` & `internal/sandbox/sandbox.go`:**
   - Add `AllowNixDaemon bool` to `seatbelt.Context`.
   - In `Policy.ToSeatbeltContext()`, set `AllowNixDaemon: slices.Contains(p.Guards, "nix")`.
2. **`pkg/seatbelt/guards/guard_nix_toolchain.go` (`always`, gated on `dirExists(nixStoreDir)`):**
   - **Read-only host binary support:** When `ctx.HomeDir != ""`, emit only `file-read*` on `seatbelt.HomeSubpath(home, ".nix-profile")` (and `result.Readable = []string{filepath.Join(home, ".nix-profile")}` for Linux Landlock/`bwrap`). Gate only the `~/.nix-profile` rule on `ctx.HomeDir != ""` (not the entire guard) so the daemon-socket deny below still emits when `HomeDir` is empty.
   - **Explicit macOS `nix-daemon` deny when inactive:** When `!ctx.AllowNixDaemon`, emit a `DenyRule` blocking `/nix/var/nix/daemon-socket/socket` (and any distinct `pathVariants` target):
     ```scheme
     (deny network-outbound
         (remote unix-socket (path-literal "/nix/var/nix/daemon-socket/socket"))
     )
     ```
     This overrides `guard_network.go`'s unfiltered `(allow network-outbound)` under default `network: outbound` (and `unrestricted` / `deny_ports`).
   - **Removed from `nix-toolchain`:**
     - `~/.config/nix` and `~/.nix-defexpr` → moved to opt-in `nix` guard so `~/.config/nix/nix.conf` (`access-tokens`) is never exposed to non-Nix repos.
     - Writable `~/.nix-profile` (remains read-only; Nix daemon manages profile writes), `~/.local/state/nix`, and `~/.cache/nix` → `~/.cache/nix/` and `~/.local/state/nix/` move to the `nix` capability. *(Note: On macOS, `guard_filesystem.go` (`always`) still grants read-write `~/.cache`; moving `~/.cache/nix/` out of `nix-toolchain` gates it on Linux Landlock/`bwrap`.)*

### 4.2. New Opt-in `nix` Guard (`pkg/seatbelt/guards/guard_nix.go`)
Registered in `pkg/seatbelt/guards/registry.go` in the `opt-in` section alongside `SSHGuard()`:
- `Name()`: `"nix"`
- `Type()`: `"opt-in"`
- `Description()`: `"Nix daemon socket, workspace ancestor traversal, and Nix/nixpkgs config access"`
- **`Rules(ctx *seatbelt.Context) seatbelt.GuardResult`:**
  1. If `ctx == nil`, return empty `GuardResult{}`.
  2. **Nix daemon socket:**
     - macOS Seatbelt: emit `(allow network-outbound (remote unix-socket (path-literal "/nix/var/nix/daemon-socket/socket")))` (plus any distinct `pathVariants` target). Required when `AllowPorts` or `network: none` is active; when `nix` is active, `nix-toolchain` omits its deny rule.
     - Linux Landlock / `bwrap`: append `/nix/var/nix/daemon-socket/socket` to `result.Writable` (Landlock emits `landlock.RWFiles`; `bwrap` emits `--bind-try`; absent sockets are skipped without warning because guard-origin paths are silent in `recordMissing`).
  3. **Linux Nix system config & DB (`GuardResult.Readable`):**
     - Append `/etc/nix`, `/etc/static/nix` (NixOS symlink target for `/etc/nix/nix.conf` under `bwrap`; silently skipped on non-NixOS hosts), `/nix/var/nix/db`, `/nix/var/nix/profiles`, `/nix/var/nix/gcroots`, and `/nix/var/nix/temproots` to `result.Readable`.
     - **Why subdirectories instead of `/nix/var/nix`:** `applyBwrap` emits writable `--bind-try` before readable `--ro-bind-try`. Listing non-overlapping subdirectories ensures `/nix/var/nix/daemon-socket/socket` is never shadowed by a read-only `/nix/var/nix` mount.
  4. **Nix & `nixpkgs` user config (XDG-aware, safe on empty `HomeDir`):**
     - Resolve `cfgBase := xdgBase(ctx, "XDG_CONFIG_HOME", ".config")` (reusing `xdgBase` from `guard_aide_control.go`).
     - **Empty `HomeDir` guard:** Only emit config rules when `filepath.IsAbs(cfgBase)` (prevents relative `".config"` rules when `ctx.HomeDir == ""` and `XDG_CONFIG_HOME` is unset, keeping `TestGuardRobustness_EmptyHomeDir` green).
     - Collect config bases: `cfgBase`, plus `ctx.HomePath(".config")` if `ctx.HomeDir != ""` and distinct.
     - For each config base `cb`:
       - Grant read-only `(subpath "<cb>/nix")` and `(subpath "<cb>/nixpkgs")` on macOS (plus `safeResolvedWidening` under `$HOME` so home-manager / nix-darwin symlinks work), and add `<cb>/nix`, `<cb>/nixpkgs` to `result.Readable` for Linux.
     - When `ctx.HomeDir != ""`, also grant read-only `~/.nix-defexpr` (Seatbelt `(subpath ...)` + `safeResolvedWidening` + `result.Readable`).
  5. **Unified Dynamic Ancestor Traversal (macOS APFS, any user/path/worktree/XDG):**
     - Feed **all** targets that Nix APFS canonicalization walks into one shared strict-ancestor collector:
       - `ctx.ProjectRoot`
       - `ctx.MainWorktree` (non-empty only for linked git worktrees; empty for normal repos)
       - `<cb>/nix` and `<cb>/nixpkgs` for each active config base `cb` (which automatically includes `cb` itself and any intermediate parents of a custom or external-volume `XDG_CONFIG_HOME`!)
     - For each target, expand via `pathVariants(target)` (`guard_aide_control.go`, covering cleaned, `ResolveNearest`, and `ResolveOrSelf` symlink variants even when the leaf does not exist yet), then walk `filepath.Dir(p)` upward until `"/"` or `"."`.
     - Exclude `"/"`, `"/Users"` (already in `system-runtime`), and `filepath.Clean(ctx.HomeDir)` when non-empty (already in `filesystem`).
     - Deduplicate, sort lexicographically, and quote via `seatbelt.QuoteSBPL` (skipping control-char paths).
     - Emit **only `(literal ...)`** — never `(subpath ...)`:
       ```scheme
       (allow file-read-metadata file-read-data
           (literal "<ancestor-1>")
           (literal "<ancestor-2>")
           ...
       )
       ```
     - Including `file-read-metadata` alongside `file-read-data` guarantees workspaces and `XDG_CONFIG_HOME` directories located outside `$HOME` (e.g., `/Volumes/Work/org/repo`) work identically to workspaces under `$HOME`.

### 4.3. Built-in `nix` Capability & Variants (`internal/capability/builtin.go`)
Constructed via `nixCapability(runtime.GOOS)` (matching `gpuCapability(goos)` so macOS-only cache paths are OS-gated and never emit Linux Landlock `paths-missing` warnings). Registered as `"nix"` in `builtins` and added to `highAccessBuiltins` in `internal/capability/capability.go`:

| Level | Markers | `EnableGuard` | `Readable` | `Writable` (trailing `/` for first-run creation) | `EnvAllow` |
|---|---|---|---|---|---|
| **`nix` (base)** | OR: `flake.nix`, `shell.nix`, `default.nix`, `devenv.nix`, `devenv.yaml`, `devbox.json` | `["nix"]` | *(none — owned by `nix-toolchain` & `nix` guard to avoid duplicates/warnings)* | `~/.cache/nix/`, `~/.local/state/nix/` | `NIX_PATH`, `NIX_PROFILES`, `NIX_SSL_CERT_FILE`, `NIX_CONF_DIR`, `NIX_USER_CONF_FILES` |
| **Variant: `nix`** *(default)* | *(none — safe fallback)* | — | — | — | — |
| **Variant: `devenv`** | AND: `devenv.nix` | — | `~/.config/devenv/` | `~/.cache/devenv/`, `~/.local/share/devenv/` | `DEVENV_ROOT`, `DEVENV_STATE`, `DEVENV_DOTFILE` |
| **Variant: `devbox`** | AND: `devbox.json` | — | — | `~/.cache/devbox/`, `~/.local/share/devbox/` (+ `~/Library/Caches/devbox/` when `goos == "darwin"`) | `DEVBOX_PROJECT_ROOT` |

- `DefaultVariants: []string{"nix"}`.
- **Single-owner path contract:** `nix-toolchain` owns `~/.nix-profile` (ro); `guard_nix.go` owns `<cfgBase>/nix`, `<cfgBase>/nixpkgs`, `~/.nix-defexpr` (ro, XDG-aware), `/etc/nix`, `/nix/var/nix/{db,profiles,gcroots,temproots}` (ro), and `/nix/var/nix/daemon-socket/socket`; `builtin.go` owns writable Nix/devenv/devbox caches/state and `devenv`'s `~/.config/devenv/`. No path is duplicated across guards and capability `Readable`, preventing spurious `skipped: ~/.config/nixpkgs (not found)` warnings on flake-only repos.
- **Trailing `/` on directory grants:** Ensures `validateAndFilterPaths` (`SplitSubtreePath`) retains uncreated directories on fresh machines instead of dropping them on first run.
- **`devenv` marker note:** `Variant.Markers` uses AND semantics, so `devenv` uses `{File: "devenv.nix"}` alone; projects with only `devenv.yaml` still auto-detect `nix` (defaulting to the `nix` variant) and can pin `devenv` via `--variant nix=devenv` (CLI override) or `capability_variants` in `.aide.yaml`.
- **`local-services` composition:** `local-services` keeps its `{Contains: {File: "devbox.json", Pattern: "postgresql"}}` marker unchanged and composes cleanly with `nix`.

### 4.4. TUI, JSON Schemas, Migration & Documentation Sync
1. **TUI Access & Protections (`internal/tui/dashboard/view_access.go`):**
   - Replace `if gName == "ssh"` in `syncProtections` (line 411) with a helper `isOptInAllowGuard(gName)` matching only the built-in opt-in allow guards (`"ssh"` and `"nix"`) — **not** `g.Type() == "opt-in"`, because `guards.AllGuards()` also includes user-defined custom `opt-in` *deny* guards whose polarity must stay normal. Both `"ssh"` and `"nix"` invert checkbox polarity (`[x]` = Protected / Blocked, `[ ]` = Allowed) with clear badges (`"protected (blocked)"` vs `"unprotected (Nix allowed)"` / `"unprotected (SSH allowed)"`).
   - Add `"nix"` to `guardPlainLabel` (`"Nix daemon & environment"`).
   - Add `"nix"` to `guardPlainDesc` matching `"ssh"`'s framing: `"Block nix-daemon socket, workspace ancestor traversal, and Nix config unless unchecked"`.
2. **Embedded JSON Schemas (`schemas/profile.schema.json`, `schemas/project.schema.json`):**
   - Add `"nix"` to `$defs.CapabilityName.anyOf[0].enum` in both files (maintains `TestBuiltins_SchemaCapabilityNameParity`).
3. **Migration / Breaking Change Note:**
   - Trimming `nix-toolchain` and denying `nix-daemon` by default means existing Nix users who ran `nix build` / `nix develop` inside `aide` without enabling `nix` must now enable it (`--with nix` or `capabilities: [nix]`; auto-detected on Nix project markers). Running Nix-installed host binaries (`go`, `git`, `claude`) continues to work without enabling `nix`.
4. **Documentation (`docs/capabilities.md`, `docs/sandbox.md`):**
   - Document `nix` capability, `nix`/`devenv`/`devbox` variants, `IsHighAccess` classification, host-side `nix-daemon` network bypass and `trusted-users` caveats, `local-services` composition, migration note, and benign Determinate Nix Crashpad stderr noise.

---

## 5. Security & Threat Model

1. **Daemon Socket Privilege Boundary (`IsHighAccess` + Default Deny):**
   - `/nix/var/nix/daemon-socket/socket` talks to a privileged host daemon outside the sandbox. When the host user is in Nix's `trusted-users` (default `@admin` on macOS Determinate Nix / nix-darwin), talking to `nix-daemon` permits `--option sandbox false`, `--option extra-sandbox-paths`, or build hooks — effectively unsandboxed host execution. Additionally, daemon-side substituter fetches and FODs run in the host network namespace, bypassing `network: none` and `allow_ports`.
   - **Mitigation:** `nix-toolchain` explicitly denies the daemon socket on macOS unless `nix` guard is active; Linux Landlock/`bwrap` omit the socket unless `nix` guard is active; `"nix"` is in `highAccessBuiltins` so users see high-access badges/consent prompts and must opt in.
2. **Config Credential Isolation:**
   - Moving `~/.config/nix` out of `always` `nix-toolchain` into opt-in `nix` guard prevents `~/.config/nix/nix.conf` (`access-tokens`, `netrc-file`) from leaking into non-Nix sessions.
3. **Ancestor Traversal & Sibling Isolation:**
   - Every ancestor and config-parent rule uses `(literal "<dir>")` — **never** `(subpath ...)`.
   - **What `(literal)` exposes:** Immediate child entry names (`readdir`) of ancestor directories along the path to `ProjectRoot` / `MainWorktree` / `<cfgBase>`.
   - **What `(literal)` does NOT expose:** Opening, listing, or reading any sibling directory or file inside those ancestors (empirically verified: `ls` and `cat` on sibling repos, `~/.config/gh`, and `~/.config/aide/secrets` all return `Operation not permitted`).
4. **Symlinks, Worktrees & SBPL Injection:**
   - `pathVariants` (`ResolveNearest` + `ResolveOrSelf`) covers symlinked ancestors even for uncreated paths; `safeResolvedWidening` handles home-manager / nix-darwin symlinks under `$HOME`; `seatbelt.QuoteSBPL` rejects control characters (NUL/CR/LF).
5. **Environment Scrubbing:**
   - Only non-secret Nix/devenv/devbox path/config variables are in `EnvAllow`; `NeverAllowEnv` filtering in `ToSandboxOverrides()` still takes precedence.

---

## 6. Testing Strategy

1. **Capability unit & schema tests (`internal/capability/`):**
   - `builtin_test.go`: update `TestBuiltins_Count` (36 → 37); verify `nixCapability("darwin")` vs `nixCapability("linux")` (`~/Library/Caches/devbox/` Darwin-only), trailing `/` on writable/readable dirs, `EnableGuard: ["nix"]`, `DefaultVariants: ["nix"]`, and `IsHighAccess(nix, false) == true`; verify `TestBuiltins_SchemaCapabilityNameParity` passes with updated `schemas/*.schema.json`.
   - `detect_test.go` / `detect_variants_test.go`: verify OR detection across all 6 markers, `devenv` variant selection on `devenv.nix`, `devbox` variant selection on `devbox.json`, and fallback to `nix` default variant on `flake.nix`-only and `devenv.yaml`-only repos.
2. **Guard unit tests (`pkg/seatbelt/guards/`):**
   - `registry_test.go`: update counts (`14` → `15` guards, `1` → `2` opt-in guards).
   - `guard_nix_toolchain_test.go` & `toolchain_test.go`: assert `nix-toolchain` grants only read-only `~/.nix-profile`, emits `(deny network-outbound (remote unix-socket (path-literal "/nix/var/nix/daemon-socket/socket")))` when `AllowNixDaemon == false`, and omits that deny when `AllowNixDaemon == true`.
   - `guard_nix_test.go`:
     - Verify `Name() == "nix"`, `Type() == "opt-in"`.
     - Verify daemon socket allow rule + Linux `Writable` socket + Linux `Readable` `/etc/nix` and `/nix/var/nix/{db,profiles,gcroots,temproots}` (asserting `/nix/var/nix` itself is NOT in `Readable`).
     - Table-driven ancestor & XDG tests: deep path under `$HOME`, path outside `$HOME` (`/Volumes/Work/org/repo`), linked `MainWorktree`, symlinked `ProjectRoot`, symlinked `<cfgBase>/nixpkgs`, custom `XDG_CONFIG_HOME` (both inside and outside `$HOME`), and empty `ctx.HomeDir` (`TestGuardRobustness_EmptyHomeDir` parity) — assert exact `(literal ...)` entries, zero `(subpath ...)` on ancestors or `.config`, and deterministic ordering.
3. **Sandbox policy, contract & Linux tests (`internal/sandbox/`):**
   - `policy_contract_test.go`: update `TestContract_CrossGuardSafety_NixToolchain` (no longer expects `.cache/nix` in default profile); add contract test verifying `nix` capability activates `nix` guard and sets `AllowNixDaemon == true`, while default profile denies `daemon-socket`.
   - `capabilities_test.go` / `darwin_test.go`: verify first-run non-existent `~/.local/state/nix/` and `~/.local/share/devenv/` survive `validateAndFilterPaths` and emit `(subpath ...)` rules.
   - `linux_test.go`: verify `DeriveGrantedPathSet` / `buildLandlockFSRulesWithWarnings` emits `RODirs` for `/etc/nix` & `/nix/var/nix/{db,profiles,...}` and `RWFiles` for `/nix/var/nix/daemon-socket/socket`; verify `applyBwrap` mounts `/nix/var/nix/daemon-socket/socket` without any `--ro-bind-try /nix/var/nix` overmount; verify no `paths-missing` warning for `~/Library/Caches/devbox/` on Linux.
   - `cmd/aide/testdata/golden/doctor_capabilities.json`, `cmd/aide/testdata/golden/which_basic.json`, `cmd/aide/testdata/golden/which_capabilities.json`: update opt-in / available guard golden lists (`ssh` → `ssh, nix` / `["ssh", "nix"]`).
4. **TUI Protections tests (`internal/tui/dashboard/`):**
   - Add unit tests verifying `"nix"` row in `syncProtections` (`[x] protected (blocked)` when `nix` guard is inactive, `[ ] unprotected (Nix allowed)` when active, toggling flips `nix` guard) AND verifying a custom `opt-in` deny guard keeps normal (non-inverted) polarity.
5. **macOS Integration tests (`internal/sandbox/toolchain_integration_test.go`, `//go:build darwin && integration`):**
   - **Daemon deny test:** Under default `network: outbound` *without* `nix` capability, verify `connect()` to `/nix/var/nix/daemon-socket/socket` fails with `EPERM` (when socket exists).
   - **Sibling isolation tests:** With `nix` guard enabled on `<tmp>/parent/project`, verify `opendir(<tmp>/parent)` succeeds while reading `<tmp>/parent/sibling/secret.txt` and `<tempHome>/.config/gh/hosts.yml` fail with `Operation not permitted`.
   - **Toolchain smoke tests** (skipped if tool absent): `nix eval --impure --expr 'builtins.pathExists ./flake.nix'`, plus `devenv` / `devbox` when installed.

### Left to the Builder
- Internal helper decomposition inside `pkg/seatbelt/guards/guard_nix.go`.
- Exact wording of `docs/capabilities.md` and `docs/sandbox.md` sections.

---

## 7. Review Records

- **Review mode:** Full (EGM + Ponytail) — user selected
- **Scope:** Built-in `nix` capability + `devenv`/`devbox` variants, opt-in `nix` guard, read-only trim + default daemon deny in `nix-toolchain`, Linux Landlock/`bwrap` parity, TUI opt-in polarity fix, JSON schema & docs sync
- **Candidate & Evidence provenance:** `docs/superpowers/specs/2026-12-14-nix-capability-design.md` at `418093bf7092b8c0f48098c333c5c85c71114f5f` (direct source inspection + live `sandbox-exec` verification)
- **Round 1 Reviews (completed):**
  - `egm-comprehension` (isolated): 5 Major, 2 Nit — **all resolved** in Round 1 revision.
  - `egm-design`: 2 Blocker (`nix-daemon` default-deny under `network: outbound`; `bwrap` `/nix/var/nix` overmount), 5 Major (`nix-daemon` host-network/trusted-users threat model; TUI polarity; `~/.config/nix` PAT leak; XDG/symlink gaps; migration & single-user caveat), 3 Nit — **all resolved**.
  - `egm-codebase-details`: 2 Blocker (JSON schema parity; TUI polarity), 3 Major (`bwrap` overmount; missing test/golden updates; empty `HomeDir` robustness), 3 Nit — **all resolved**.
  - `egm-zoom-out`: 3 Major (duplicate `Readable` ownership; unify XDG + workspace ancestor collector; `guardPlainLabel` vs `guardPlainDesc`), 3 Nit — **all resolved**.
  - `ponytail-review` (proposed-design): 5 Must fix/Blocker (TUI polarity; trailing `/` for `validateAndFilterPaths`; XDG goal scope; `bwrap` overmount; empty `HomeDir` + external XDG ancestors), 3 Should fix/Major (JSON schema & test updates; missing tests; duplicate `Readable` paths) — **all resolved**.
- **Round 2 Re-review (completed):**
  - `egm-comprehension` (isolated): PASS (0 Blocker, 0 Major, 2 Nit — both Nits resolved: removed undefined `bivouac`/`ponytail` reference; defined `safeResolvedWidening` in §2).
  - `egm-design`: PASS (0 Blocker, 0 Major, 2 Nit — both Nits resolved: gated only `~/.nix-profile` on `ctx.HomeDir != ""` in `nix-toolchain`; added `/etc/static/nix` for NixOS `bwrap`).
  - `ponytail-review` (proposed-design): 1 Must fix/Blocker (inverting `g.Type() == "opt-in"` would flip custom opt-in *deny* guards — resolved via `isOptInAllowGuard(gName)` matching `"ssh"` and `"nix"` only + test), 1 Should fix/Major (added `which_basic.json` and `which_capabilities.json` goldens to §6 — resolved).
- **Review status:** Approved (all Blockers, Majors, and Nits resolved across Round 1 & Round 2)
- **Final user approval:** Approved on 2026-12-14
