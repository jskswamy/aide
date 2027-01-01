# Sandbox

## The Short Version

```sh
aide status
```

This shows what capabilities are active, which sandbox guards are enforcing them, and whether the sandbox is enabled. For most users, that is all you need.

## Capabilities and Sandbox

aide separates **what** the agent can access from **how** that access is enforced:

- **Capabilities** handle WHAT the agent can access - network, filesystem paths, cloud credentials, toolchains, and more. You configure capabilities in your profile config and aide translates them into the right set of guards. See [docs/capabilities.md](capabilities.md) for the full capability reference.

- **The sandbox** handles HOW it is enforced - on macOS, aide generates a Seatbelt profile at launch that locks the agent process to exactly the permissions its capabilities describe.

A practical example:

```yaml
# ~/.config/aide/profiles/work.yaml
capabilities:
  - docker
  - k8s
  - aws
```

aide reads those capabilities and produces a sandbox profile that grants Docker config access, kubeconfig reads, and AWS credential reads - nothing more.

## On by Default

If no `sandbox:` block appears in your config, aide applies a default policy automatically. With 13 guards active out of the box (9 always-on and 4 default across 15 built-in guards; see [Guard inventory](#guard-inventory) below), the sandbox covers filesystem, network, credentials, cloud providers, toolchains, aide control state, terminal multiplexers, and common development tools.

Run `aide status` to see what is active for the current profile.

The table below covers the two settings you can tune directly at the top level; everything else (filesystem, credentials, cloud provider, toolchain access) is controlled by which guards and capabilities are active.

| Category     | Default                  |
|--------------|--------------------------|
| Network      | Outbound allowed         |
| Subprocesses | Allowed                  |

## Agent Config Directories

aide auto-detects known agent config directories and adds them to the writable list so agents can store state, cache, and settings.

| Agent        | Env Override        | Default Path                          |
|--------------|---------------------|---------------------------------------|
| Aider        | (none)              | `~/.aider`                            |
| Amp          | `AMP_HOME`          | `~/.amp`, `~/.config/amp`             |
| Claude       | `CLAUDE_CONFIG_DIR` | **Linux**: `~/.config/aide/claude` (aide-managed redirect; this is the only path in the Landlock writable allow-list). **macOS**: `~/.claude`, `~/.config/claude`, `~/Library/Application Support/Claude`. Setting `CLAUDE_CONFIG_DIR` to a path outside the managed directory on Linux requires adding it to `writable_extra`. |
| Codex        | `CODEX_HOME`        | `~/.codex`                            |
| Copilot      | `COPILOT_HOME`      | `~/.copilot` |
| Cursor       | `CURSOR_CONFIG_DIR` | `~/.cursor`, plus `$XDG_CONFIG_HOME/cursor` (default `~/.config/cursor`). `CURSOR_CONFIG_DIR` adds a directory only when it is under `$HOME` |
| Gemini       | `GEMINI_HOME`       | `~/.gemini`, `~/.config/gemini`       |
| Antigravity  | (none)              | `~/.gemini`, `~/.config/gemini`       |
| Goose        | `GOOSE_PATH_ROOT`   | `~/.config/goose`, `~/.local/share/goose`, `~/.local/state/goose` |
| OpenCode     | `OPENCODE_CONFIG_DIR` | `~/.config/opencode`; data, state and cache stay writable in `~/.local/share/opencode`, `~/.local/state/opencode`, `~/.cache/opencode` |
| OMP          | `PI_CODING_AGENT_DIR` | `~/.omp` (`~/.omp/natives`, `~/.omp/logs`, `~/.omp/run` stay writable on profile launches; on Linux, aide creates the granted directories before Landlock or bubblewrap applies) |
| Pi           | `PI_CODING_AGENT_DIR` | `~/.pi`                             |

To preserve per-session sandbox, env, and `--log-file` PID-tracking isolation, root `agy` launches prepend `--no-server` unless you explicitly pass `--no-server` or `--server` before `--`, invoke a subcommand, or pass `--help`/`--version` as the first argument. To preserve per-session sandbox and env isolation for `opencode`, `aide` adds `--standalone` (prepended for root launches, and inserted after supported leaf subcommands: `run`, `mini`, `api`, `models`, `stats`, `reload`, `auth {list,login,logout,export,import,switch}`, and `session {list,delete,export,import}`) unless you explicitly pass `--standalone` or `--server` before `--`.

With the env override set (every profile launch sets it to the
profile's own dir), only that dir is granted, on macOS and Linux: not
the default dir, Pi's `~/.pi` parent, or another profile's dir. A Pi
profile's `auth.json` (logins and saved keys) and a Codex profile's
`auth.json` are therefore reachable only from that profile.

Codex also reads personal skills from `~/.agents/skills`, a path
shared by every Codex profile (and by other harnesses that read it).
It holds no login state, so it is resource and policy sharing rather
than an authentication leak. The sandbox does not grant it on either
platform; if you grant it (`readable_extra`, or a symlink from a
profile's skills dir), or run without the sandbox, every profile sees
the same skills. Keep per-profile skills in `$CODEX_HOME/skills`.

### Claude Code's files outside the config dir

When `CLAUDE_CONFIG_DIR` is set (every profile launch sets it to the
profile's own dir), Claude Code keeps `.claude.json` (account and
project state), `settings.json` and `.credentials.json` inside that
dir, and keys its macOS Keychain entry to it. The sandbox then grants:

- the profile's config dir, and on macOS its sibling lock
  (`~/.claude-<profile>.lock`) used while refreshing a login;
- shared install and cache paths that hold no login state:
  `~/.local/bin/claude`, `~/.local/share/claude`,
  `~/.local/state/claude`, `~/.cache/claude` (also inside the general
  `~/.cache` grant) and `~/.mcp.json`;
- read-only managed settings under `/Library/Application Support/ClaudeCode`.

It does **not** grant the global `~/.claude.json`, `~/.claude.lock`,
`~/.claude` or another profile's dir; Claude does not read them while
`CLAUDE_CONFIG_DIR` is set. Without `CLAUDE_CONFIG_DIR` (no profile),
macOS keeps granting `~/.claude.json` and `~/.claude.lock`.

Neither platform grants `~/.config/anthropic`, where Claude Code
stores a keyless Claude Console sign-in and `ant` CLI profiles. Those
sign-ins live outside the config dir, so they are shared by every
profile that can read them. To keep one per profile, set
`ANTHROPIC_CONFIG_DIR` in the profile's `env:` to a path inside its
config dir (for example `~/.claude-work/anthropic`). See
[profiles-verification.md](profiles-verification.md) for what is still
being verified.

## Customizing Per-Profile

The preferred way to customize is through capabilities in your profile config. For fine-grained control, you can also work with guards directly:

```yaml
# ~/.config/aide/profiles/work.yaml
sandbox:
  denied_extra: ["~/sensitive-data"]  # deny additional paths
  unguard: [dev-credentials]          # disable default guards
```

### Policy and guard configuration fields

| Field | Purpose |
|-------|---------|
| `writable`, `writable_extra` | Read+write directories/files (supports trailing `/**` subtree rules) |
| `readable`, `readable_extra` | Read-only directories/files (supports trailing `/**` subtree rules) |
| `denied`, `denied_extra` | Explicit path denies (overrides allow rules within Tier 2; supports `/**`) |
| `env_allow` | Permit matching host environment variables (`NAME` or `PREFIX_*`; cannot override pinned secret/protocol/internal host-tracking keys or `never_allow_env`) |
| `env_deny` | Strip matching inherited host environment variables (`NAME` or `PREFIX_*`) |
| `clean_env` | Inherit only minimal base env plus aide-injected, explicit `env:`, credential bindings, and permitted `env_allow` keys |
| `network` | `outbound` (default), `none`, or `unrestricted`, with optional `allow_ports` / `deny_ports` |
| `allow_subprocess` | Permit spawning child processes (enabled by default; sets Seatbelt `process-exec` / Linux seccomp rules) |
| `guards` | Override: use ONLY these guards (plus always guards) |
| `guards_extra` | Extend: add guards to the default set |
| `unguard` | Disable: remove guards from the active set (`default` and `opt-in` only) |

**Three-tier precedence and `.aide.yaml` constraints**

When resolving filesystem and environment policies across launches and hot restarts:

1. **Tier 1 (hard ceilings):** `never_allow`, `never_allow_env` (`NAME` / `PREFIX_*`), non-unguardable `aide-control`, `envscrub` pinned keys (`SOPS_AGE_KEY*`, `OSC7577_TOKEN`, `AIDE_GW_*`, internal host-tracking keys `AIDE_AGY_LOG_FILE` and `AIDE_CHILD_PID`, provider endpoints/selectors, harness config-dir redirects), and top-level `scrub_env:` always block.
2. **Tier 2 (profile / preset / project policy):** Profile or named-preset `denied`/`denied_extra`, `env_deny` (`NAME` / `PREFIX_*`), `clean_env`, explicit `network`, and active guards override lower-tier grants. Within a tier, Deny beats Allow. In user-level `env_allow`, exact variable names may also re-admit scrubbed provider secrets (e.g. `GEMINI_API_KEY`; wildcards never re-admit provider secrets). In trusted `.aide.yaml` files, `env_deny` merges additively (union), `clean_env: true` cannot be downgraded back to `false`, and `sandbox.env_allow` cannot admit pinned, cloud, multiplexer, or provider credentials.
3. **Tier 3 (capabilities):** Active capabilities add path grants and `env_allow` entries subject to Tier 1 and Tier 2 denials. Explicit profile `env:` and `credentials:`/`gateways:` bindings remain exempt from `env_deny` and `clean_env`, while Tier 1 (`never_allow_env`) still strips them.

**Trailing `/**` subtree paths (`PREFIX_*` vs `/**`)**

Folder rules accept exact paths, single-segment globs, and trailing `/**` recursive subtrees (mid-path `**` is rejected by validation). Non-`/**` glob patterns (other than existing literal paths containing `[` or `{`) emit a policy-build warning when printed by `aide sandbox show` / `aide sandbox test` or launcher startup and do not opt out secret guards; see [Guard inventory](#guard-inventory). On macOS, Seatbelt expands directory rules with `seatbelt.ResolveNearest` so uncreated target subtrees still enforce on creation. On Linux, Landlock only attaches inode rules to existing targets and emits non-fatal startup warnings when skipping uncreated paths (`sandbox.paths-missing`) or when a deny sits beneath a writable grant (`aide sandbox test` marks those entries `# not enforced`).

**Template variables**

| Variable             | Resolves to                                       |
|----------------------|---------------------------------------------------|
| `{{ .home }}`         | User's home directory                             |
| `{{ .config_dir }}`   | `$XDG_CONFIG_HOME/aide` (default `~/.config/aide`) |
| `{{ .project_root }}` | Absolute path of the project directory            |
| `{{ .runtime_dir }}`  | Agent runtime/state directory                     |

**Network configuration**

Network can be set as a simple string or a structured block with port filtering:

```yaml
sandbox:
  network: outbound

# or with port filtering:
sandbox:
  network:
    mode: outbound
    allow_ports: [443, 80]
    deny_ports: [22]
```

## Named Profiles

Named sandbox profiles let you define a sandbox policy once and reference it by name across multiple aide profiles.

**Manage profiles**

```sh
aide sandbox create <name>
aide sandbox edit <name> \
  --add-denied ~/.gnupg \
  --network outbound
aide sandbox remove <name>
aide sandbox list
```

**Reference a profile in config**

```yaml
# ~/.config/aide/profiles/secure.yaml
sandbox: strict
```

aide loads the `strict` sandbox profile (defined under `sandboxes:` in `~/.config/aide/sandbox.yaml`) and applies it to the `secure` aide profile.

In `aide config`, shared named isolation presets live globally under **`Isolation Presets`** (`ALL PROFILES`), global blocks live under **`Always Blocked`** (`never_allow` + `never_allow_env`), and per-profile posture (`Standard | preset:<name> | Custom | Disabled`) plus `[Folders] [Environment] [Protections]` rules live under **`Access & Isolation`** (`PROFILE`). Editing rules on a `Standard` or preset-backed profile automatically detaches and forks a `Custom` copy in the staged draft with an info banner (reviewable in `w` before saving), `Access & Isolation` uses key-only env (`HostEnvKeySource`) and bounded path autocomplete, and all edits commit via `w` (Review & Save modal with pinned privilege-widening and secret-key warnings). Mid-session in the Quick Menu (`Tools & Folders`), elevated tools carry `[High Access]` risk badges and pin a **Security Notice** warning before restarting.

## Yolo Mode and Sandbox

`yolo: true` in config or `--auto-approve` on the CLI disables the agent's own permission checks (e.g. Claude's `--dangerously-skip-permissions`). The OS sandbox remains fully active. Yolo mode does not weaken the sandbox; it only removes the agent's interactive approval prompts.

Use `--no-auto-approve` to override config-based yolo and restore agent permission checks.

## Disabling Sandbox

Set `sandbox: false` in your profile config or `.aide.yaml` to disable sandboxing entirely for that profile or project. The agent runs with full filesystem and network access, subject only to OS-level user permissions. Placing `sandbox: false` in `.aide.yaml` triggers the [Trust Gate](#trust-gate) and displays `sandbox off` in the trust prompt and Quick Menu `Agent & Provider` -> `Trust` section before taking effect.

```yaml
# ~/.config/aide/profiles/local-dev.yaml (or .aide.yaml)
sandbox: false
```

## Trust Gate

When a `.aide.yaml` file exists in a project, aide checks its trust status before applying it. This prevents untrusted project configs from modifying your sandbox policy.

| Status | Behavior |
|--------|----------|
| Trusted | Config applies normally |
| Untrusted | Config is not applied. Interactive launches prompt `[y] Trust`, `[s] Skip for this launch` (default) or `[d] Deny permanently`; other launches show the config and print a warning |
| Denied | Config is silently skipped |

Manage trust with:

```sh
aide trust      # trust the .aide.yaml in the current directory
aide deny       # permanently block it
aide untrust    # remove trust without blocking
```

To launch without applying `.aide.yaml` regardless of trust status:

```sh
aide --ignore-project-config
```

When aide itself modifies `.aide.yaml` (via `aide cap enable`, `aide sandbox allow`, etc.), it auto-re-trusts the file if the previous version was trusted.

Trust is keyed on the file's canonical parent directory path and contents (a symlinked `.aide.yaml` is keyed on its own location, never via its target). When `.aide.yaml` is absent at launch, bubblewrap does not create a placeholder file on the host (keeping `git status` clean); any newly created or modified `.aide.yaml` is caught by `internal/trust` SHA-256 verification before launch or hot restart. When a symlinked `.aide.yaml` sits inside a writable ancestor such as `projectRoot`, bubblewrap binds the resolved target read-only and emits a warning on stderr because bubblewrap cannot prevent unlinking the symlink itself (`internal/trust` still catches replacement).

## Under the Hood

Capabilities are the user-facing concept, but under the hood aide translates them into **guards** - small, composable policy modules that each protect a specific resource. Guards are the low-level mechanism that generates the actual sandbox profile.

### Guard inventory

aide ships with 15 built-in guards across three tiers (13 active out of the box):

**Always guards** (9) - cannot be disabled, form the baseline policy:

`base`, `system-runtime`, `network`, `aide-control`, `filesystem`, `git-integration`, `keychain`, `node-toolchain`, `nix-toolchain`

- `aide-control` protects aide's own control, trust, and config state against tampering from inside the sandbox: full read+write deny on `$XDG_STATE_HOME/aide` (`~/.local/state/aide`, holding `ctl/<pid>/`, `runtime/`, `ui-bridge.key`, `sessions/`, `preferences.json`) and `$XDG_CONFIG_HOME/aide/secrets`; write-only deny on `$XDG_DATA_HOME/aide` (`~/.local/share/aide`), `$XDG_CONFIG_HOME/aide`, `<projectRoot>/.aide.yaml`, and `<mainWorktree>/.aide.yaml`. (`filesystem` no longer grants write access to `~/.local/share/aide`.)
- `nix-toolchain` grants read-only access to `~/.nix-profile` (when `/nix/store` exists) so Nix-installed host tools run in any sandbox, and explicitly denies connections to `/nix/var/nix/daemon-socket/socket` on macOS unless the opt-in `nix` guard is active.

**Default guards** (4) - active out of the box, can be disabled with `unguard`:

`project-secrets`, `dev-credentials`, `aide-secrets`, `multiplexer`

- `project-secrets` blocks `.env`, `.envrc`, and `.env.*` (case-insensitively) plus writes to `.git/hooks`. Exact lowercase regular single-link template files (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`) are exempt and recorded under `Skipped` (`(env template)`) so they inherit `ProjectRoot`'s access mode without counting as explicit `Allowed` grants; symlinks and hardlinks (`Nlink > 1` on Unix) under those names stay blocked along with their resolved targets.
- `dev-credentials` blocks developer CLI credential files and directories by default: `~/.config/gh`, `~/.config/hub`, `~/.config/glab-cli`, `~/.local/state/tangled` (Tangled CLI `secrets.json`, `accounts.json`, and lock/pending state), `~/.pypirc`, `~/.git-credentials`, `~/.cargo/credentials.toml`, `~/.gem/credentials`, `~/.m2/settings.xml`, and `~/.gradle/gradle.properties`. Enabling a matching opt-in capability (`--with github`, `--with tangled`, etc.) opts out only that tool's paths — for example, `--with tangled` grants `~/.local/state/tangled/` and `~/.cache/tangled/` writable plus `~/.config/tangled/` read-only, along with `pathguard`-validated custom `XDG_*_HOME`, `TANGLED_*_DIR`, and `TANGLED_CONFIG` overrides.
- Explicit opt-outs in `readable`, `readable_extra`, `writable`, and `writable_extra` use parent-only canonicalization (`ResolveNearest` on the parent directory, preserving the basename) across `project-secrets`, `dev-credentials`, `custom_guards`, and `multiplexer`: symlinked parent paths (such as `/tmp` vs `/private/tmp`) match symmetrically, trailing `/` and `/**` match exact directory targets (such as `~/.config/gh/`), leaf symlinks do not opt out their resolved targets (and remain denied across all four guards), and parent directory grants do not opt out nested secret files. Glob patterns (excluding trailing `/` and `/**` subtree syntax, or existing literal paths containing `[` or `{`) emit a policy-build warning (printed by `aide sandbox show`, `aide sandbox test`, and initial launcher startup) and do not opt out secret guards.
- Entries listed only in `readable`/`readable_extra` emit `file-write*` denies (`WriteProtected`) so read grants stay read-only on macOS Seatbelt and Linux bubblewrap (including when a template such as `.env.example` is explicitly listed in `readable_extra`, and keeping `herdr/client` read-only with unix-socket denies in `multiplexer` when granted only in `readable`/`readable_extra`); use `writable`/`writable_extra` when edits are needed. On Linux Landlock, per-file/dir write denies inside a writable ancestor (such as `ProjectRoot` or a writable `~/.config`) are flagged `# not enforced`. `WriteProtected` entries populate `GrantedPathSet.WriteDenied` (shown under `## Write-denied paths` by `aide sandbox test` on Linux and emitted as `(deny file-write* ...)` rules on macOS; `aide sandbox show` does not emit a separate `WriteDenied` section).
- `multiplexer` isolates parent terminal multiplexers by blocking Unix control sockets, `$XDG_RUNTIME_DIR` globs, state directories, and control environment variables across **Rex** (`rex`), **Herdr** (`herdr`), **tmux** (`tmux`), **WezTerm** (`wezterm`), **Zellij** (`zellij`), and **Kitty** (`kitty`). Enable the corresponding opt-in capability (`--with rex`, etc.) only when you explicitly want out-of-sandbox multiplexer access. When `bivouac` is active without `--with herdr`, `multiplexer` keeps `~/.local/state/herdr/client` (saved-machine metadata, granted writable by `bivouac`) writable while blocking `herdr` multiplexer control sockets and state.

**Opt-in guards** (2) - not active by default; enabled automatically when a capability that needs them is active (`ssh` and `nix` capabilities):

`ssh`, `nix`

- `nix` unlocks `/nix/var/nix/daemon-socket/socket`, non-overlapping Linux read-only system Nix paths (`/etc/nix`, `/etc/static/nix`, `/nix/var/nix/{db,profiles,gcroots,temproots}`), XDG-aware Nix/`nixpkgs` user config and `~/.nix-defexpr` reads, and `(literal ...)`-only macOS APFS ancestor directory traversal for `ProjectRoot`, `MainWorktree`, and active config bases without exposing sibling directories or files.

The `git-remote` guard is retired: it only re-allowed outbound HTTPS, which the network rules already decide, so it never restricted git remotes. A config that still lists it loads and gets nothing; remove it with `aide sandbox unguard git-remote`. Git Credential Manager's config is now read by `git-integration`.

**Headless Query Sandbox (`ReadOnlyQuery`)**: When `aide` spawns a short-lived headless agent query (Permission Assistant `?:ask agent` or Conversation Search `?`), `aide-control` denies `~/.local/run/aide` across normal sessions and grants only the query's isolated per-turn `<scratch>` directory and authenticated Unix MCP socket (`<scratch>/s`). The workspace is mounted read-only (or omitted for conversation ranking), caches/toolchains/keychain/git signing are downgraded to read-only, and `network.mode: none` requires explicit one-shot `[y/N]` consent before any outbound query.

### Guard commands

These commands are available for power users who want to inspect or adjust guards directly:

```bash
aide sandbox guards                    # List all guards with status
aide sandbox guard dev-credentials     # Enable a guard
aide sandbox unguard dev-credentials   # Disable a guard
aide sandbox types                     # List guard types
aide sandbox test                      # Preview generated sandbox profile
```

`guards`, `show` and `test` accept `--profile <name>` to inspect a specific profile. `guard` and `unguard` change the project's `.aide.yaml` by default; add `--global` to edit user-level config, and `--profile <name>` (which requires `--global`) to pick the profile. `types` takes no `--profile`.

Define your own guards with `custom_guards:` and `guard_types:` in `sandbox.yaml`; see [Configuration](configuration.md#sandboxyaml-security-and-isolation).

### Quick CLI adjustments

These commands write to the project's `.aide.yaml` by default. Add `--global` to edit user-level config; `--profile <name>` then picks the profile (it requires `--global`).

```sh
# Add a path to the deny list
aide sandbox deny <path>

# Restrict outbound to specific ports
aide sandbox ports 443 8080

# Set network mode
aide sandbox network outbound
aide sandbox network none
aide sandbox network unrestricted

# Revert sandbox config for the profile to defaults
aide sandbox reset

# Save a change and hot-restart a matching active session (with confirmation)
aide sandbox allow ~/shared-docs --write --restart
aide sandbox network outbound --restart
```

`aide sandbox allow`, `aide sandbox deny`, and `aide sandbox network` (as well as `aide cap enable|disable` and `aide gateway use`) accept `--restart`, `--ui-bridge-stdin`, and target flags (`--pid`, `--pane`, `--rex-block`, `--cwd`) to hot-restart an active session after saving. Confirmation proof runs before mutating config, and a failed apply rolls back config and trust snapshots.

## Platform Details

| Platform | Mechanism | Isolation tier | Notes |
|----------|-----------|---------------|-------|
| macOS | `sandbox-exec` (Seatbelt) | primary | Generates a `.sb` profile dynamically at run time |
| Linux (kernel ≥ 6.7) | Landlock (ABI ≥ 4) | primary | Full filesystem + TCP port enforcement |
| Linux (kernel 5.13–6.6) | Landlock (ABI 1–3) | primary / degraded | Filesystem isolation; TCP port filtering unavailable (degraded if port rules configured) |
| Linux (no Landlock) | bubblewrap (`bwrap`) | degraded | Filesystem namespace isolation; no per-port TCP control |
| Linux (no Landlock, no bwrap) | - | unavailable | Agent launches with a warning; no OS-level isolation |

### Supported Linux tier (minimum system requirements)

For **primary** isolation on Linux:

- Kernel ≥ 6.7 (ships Landlock ABI 4 with TCP port enforcement)
- Landlock enabled in the kernel LSM list (`/sys/kernel/security/lsm` contains `landlock`)

For **degraded** isolation (filesystem only, no port filtering):

- Kernel ≥ 5.13 (Landlock ABI 1) - or - `bwrap` on PATH

When neither is available, aide logs `aide: warning: OS-level sandboxing unavailable` to stderr and launches the agent without restriction. Run `aide sandbox show` to confirm the active tier.

### Linux vs macOS differences

- **Filesystem**: macOS Seatbelt enforces per-subpath rules including glob patterns. Landlock enforces directory- and file-level allow rules without native deny rules: aide enforces a deny nested inside a **read-only** grant by splitting that directory grant into per-entry file-read grants at launch while keeping directory listing (`LANDLOCK_ACCESS_FS_READ_DIR`) on the split tree (denied file contents are unreadable, though directory entry names under the split tree remain listable, and entries created inside a split directory after launch are not readable until the next launch). When a `never_allow`, `denied`, `aide-control`, or `aide-secrets` path overlaps a **writable** grant under Landlock, aide fails closed and refuses to launch (narrow the writable grant or use bubblewrap); project-local `project-secrets` (`.env`, `.git/hooks`), `WriteDenied` (`.aide.yaml`), and `WriteProtected` read-only opt-outs inside writable ancestors (such as `ProjectRoot` or a writable `~/.config`) remain unenforced with warnings (`# not enforced` in `aide sandbox test`). Bubblewrap enforces both. See the `never_allow` platform note in [docs/capabilities.md](capabilities.md#never_allow-the-hard-ceiling).
- **`/run` narrowing and `WriteDenied` separation**: On Linux, `linuxSystemWritable` includes only `/dev`, `/dev/pts`, and `/dev/shm` and excludes blanket `/run` (explicitly mounting `/run/systemd/resolve` read-only for DNS) so `/run/user/<uid>/` multiplexer and session sockets are never exposed by default. For `WriteDenied` paths (`.aide.yaml`, `~/.config/aide`, `~/.local/share/aide`), `bwrap` mounts existing write-denied files and covered directories read-only (`--ro-bind-try`) and re-binds strict agent-vouched writable descendants (such as `~/.config/aide/claude`) afterward, whereas Landlock marks write-denied paths inside a writable ancestor `# not enforced` in `aide sandbox test`.
- **Network and Unix sockets**: Both enforce mode (outbound / none / unrestricted). Port allow/deny lists require Landlock ABI ≥ 4 on Linux; all ports apply on earlier kernels. Abstract Unix sockets (`unix:@...`, such as `KITTY_LISTEN_ON=unix:@...`) live in the kernel network namespace rather than the filesystem and require `network: none` (`--unshare-net` under `bwrap`) to block. For filesystem pathname Unix sockets (`multiplexer` guard), macOS Seatbelt and Linux `bwrap` block `connect(AF_UNIX)` at the kernel/namespace layer; Linux Landlock (ABI ≤ 5) blocks `open`/`readdir` on multiplexer socket and state directories (paired with `envscrub` stripping multiplexer env vars), while `aide`'s own `api.sock` enforces `SO_PEERCRED` peer-PID ancestry rejection unconditionally.
- **Per-generation `memfd` and Seatbelt profile lifecycle**: On Linux, policy and seccomp `memfd`s (`ApplyResult.ExtraFiles`) are tracked per generation and closed immediately after child launch (`ApplyResult.Close()`), avoiding fd leaks across `sessionhost` hot restarts. On macOS, generated Seatbelt profiles (`sandbox-*.sb`, secret-free) are written atomically to `$XDG_STATE_HOME/aide/runtime/aide-<pid>/` (`0700` dir, `0600` file, shielded from OS temp-dir reaping and denied to agents by `aide-control`), recreated/verified before each hot-restart generation, and removed on exit, signals, or next-launch stale cleanup.
- **Subprocess containment**: macOS Seatbelt denies `process-exec` directly in the profile. Linux additionally layers seccomp BPF plus a PID namespace to block subprocess spawning (`clone`/`fork`/`vfork`/`clone3`) when a profile doesn't allow subprocesses.
- **GPU**: device nodes are reachable under Landlock but not under the bwrap fallback, which mounts a fresh `/dev`. The `gpu` capability adds the sysfs and driver-registry reads GPU libraries need on Linux, and two Metal/IOSurface rules on macOS. See [GPU](capabilities.md#gpu).
- **Diagnostics**: `aide sandbox test` on Linux prints a human-readable profile; on macOS it prints the raw `.sb` file.

## Control API and Restart Security

Interactive `sessionhost` runs expose a daemonless per-instance control endpoint at `$XDG_STATE_HOME/aide/ctl/<pid>/{meta.json,api.sock}` (`0600` files in a `0700` directory) protected by four independent layers:

1. **`aide-control` guard**: always-on, non-unguardable read+write deny on `$XDG_STATE_HOME/aide` (covering `ctl/<pid>/`, `runtime/`, `ui-bridge.key`, `sessions/`, `preferences.json`) and write-deny on aide config/trust/`.aide.yaml` paths.
2. **Kernel peer-PID ancestry rejection**: every `api.sock` connection verifies `peerUID == os.Getuid()` and walks the OS parent-PID chain via `LOCAL_PEERPID`/`LOCAL_PEERCRED` (macOS) or `SO_PEERCRED` + `/proc/<pid>/stat` (Linux), returning `403 Forbidden` if `peerPID == aidePID`, `aidePID` is an ancestor, or PID lookup fails (enforced even with `sandbox: false`).
3. **`ui-bridge.key` HMAC confirmation proof**: `POST /v1/apply` requires `HMAC-SHA256(ui-bridge.key, "<aidePID>:<changeSetHash>")` supplied via `--ui-bridge-stdin` or an interactive `[y/N]` prompt on a separate TTY. Non-TTY or same-TTY callers without `--ui-bridge-stdin` exit with code `78` (`EX_CONFIG`).
4. **Cross-harness conversation handoff isolation (`DD-10` / `DD-41`)**: Mid-session harness switches open source transcripts via `os.OpenRoot` + `O_NONBLOCK` + `fstat` regular-file verification (preventing symlink escapes and FIFO deadlocks), omit raw tool-output blobs by default, scrub both credential patterns and in-memory runtime secret values (`GenerationSpec.SecretValues`), fence transferred prose in `<prior_conversation>` with passive no-tool instructions, and write exclusively via `os.CreateTemp($AIDE_RUNTIME_DIR, "handoff-*.md")` (`0600`) after canonicalizing symlinked `XDG_RUNTIME_DIR` parents. Multi-hop prior context is retained strictly in host memory (never read back from agent-writable `$AIDE_RUNTIME_DIR`), stale `handoff-*.md` files are unlinked via non-following `os.Remove` on every switch and non-switching restart, and handoff degrades cleanly to a fresh launch if `never_allow` / `ExtraDenied` blocks `$AIDE_RUNTIME_DIR`.

## Debugging

Inspect the effective policy or validate the generated platform sandbox profile for an aide profile.

```sh
# Print the effective sandbox policy as aide resolves it
aide sandbox show
aide sandbox show --profile myproject

# Generate and display the platform-specific sandbox profile
aide sandbox test
aide sandbox test --profile myproject
```

`aide sandbox show` prints the merged policy including the **Isolation tier** and **Backend** lines on Linux, so you can confirm whether you are running primary (Landlock), degraded (bwrap), or unavailable.

`aide sandbox test` outputs the platform-specific profile - the raw Seatbelt `.sb` file on macOS, or the Landlock/bwrap path summary on Linux.

### Linux troubleshooting

If `aide sandbox show` reports an unexpected tier, check the following:

```sh
# Confirm Landlock appears in the active LSM list
cat /sys/kernel/security/lsm

# Check the Landlock ABI version the kernel exposes
aide sandbox test   # look for "# Tier:" and "# Backend:" in output

# Check kernel messages for Landlock-related entries
dmesg | grep -i landlock

# Verify bwrap is available as a fallback
which bwrap && bwrap --version
```

If `dmesg | grep -i landlock` shows nothing but `/sys/kernel/security/lsm` lists `landlock`, the LSM is compiled in and active - the ABI version determines which features are available. Kernels before 6.7 support filesystem isolation (ABI 1–3) but not TCP port rules (ABI 4 required).

### Cursor agent troubleshooting

| Symptom | Cause | Fix |
|---------|-------|-----|
| `cursor-agent: permission denied` on `~/.cursor/` writes | Config dir not in writable set | Confirm `CURSOR_CONFIG_DIR` is unset or points to the correct dir; run `aide sandbox show` (add `--profile <name>` if you have multiple profiles) to inspect granted paths. |
| `agent update` fails inside aide | Auto-update writes to `~/.local/share/cursor-agent/versions/` which is not writable inside the sandbox | Run `cursor-agent update` outside of aide (this is by design). |
| `aide` does not detect cursor-agent | `cursor-agent` not on PATH | Confirm `which cursor-agent` resolves; the shorter `agent` symlink is not registered - use `cursor-agent` explicitly. |

## Using the Seatbelt Library

The macOS sandbox implementation lives in `pkg/seatbelt`, a standalone Go library. You can import it into your own projects to build Seatbelt profiles without using aide's CLI.

```go
import (
    "github.com/jskswamy/aide/pkg/seatbelt"
    "github.com/jskswamy/aide/pkg/seatbelt/guards"
)

// Get all default guards
activeGuards := guards.ResolveActiveGuards(guards.DefaultGuardNames())

p := seatbelt.New(homeDir).
    WithContext(func(c *seatbelt.Context) {
        c.ProjectRoot = projectRoot
        c.GOOS = runtime.GOOS
        c.Network = "outbound"
    })

for _, g := range activeGuards {
    p.Use(g)
}

profile, err := p.Render()
```

Available guard constructors: `guards.AllGuards()` returns all registered guards. Individual constructors follow the pattern `guards.BaseGuard()`, `guards.DevCredentialsGuard()`, `guards.ProjectSecretsGuard()`, etc.

## Attribution

The Seatbelt rules in `pkg/seatbelt` port the shell scripts from [agent-safehouse](https://github.com/eugene1g/agent-safehouse) as a Go library by Eugene Goldin. agent-safehouse provides composable Seatbelt policy profiles for AI coding agents and has validated profiles for 14 agents. The Go port makes these rules available as a library for Go applications that embed sandbox enforcement.
