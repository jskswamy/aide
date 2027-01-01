# aide - Universal Coding Agent Context Manager

A Go CLI tool that automatically resolves and launches the right coding
agent (Claude, Gemini, Codex, etc.) with the correct context based on
project configuration. No manual switching - just run `aide` in any
project directory.

## Product Pitch

One command to launch the right AI coding agent with the right credentials,
everywhere.

Working across personal, work, and open-source projects with different AI
agents and API keys? aide figures out which agent, credentials, and MCP
servers to use based on where you are - automatically.

- **Zero config to start** - just run `aide`, it finds your agent and launches it
- **Automatic context switching** - different projects get different credentials,
  MCP servers, and settings without you thinking about it
- **Secrets stay encrypted** - API keys protected with age/YubiKey, never
  plaintext on disk
- **Git-track your setup** - one `git clone` reproduces your entire config on
  any machine, Docker, or CI
- **Any agent** - Claude, Gemini, Codex, or whatever comes next
- **Sandboxed by default** - agents run in a filesystem/network sandbox so you
  can let them work autonomously without approval fatigue

## Competitive Landscape

No existing tool combines automatic context resolution + encrypted secrets +
MCP management. The landscape as of March 2026:

| Tool | What It Does | Gap vs aide |
|------|-------------|-------------|
| [CC-Switch](https://github.com/farion1231/cc-switch) | GUI for switching AI agent providers | Manual switching, no git-based context resolution, no encrypted secrets |
| [CCS](https://github.com/kaitranntt/ccs) | Claude Code Switcher (work/personal isolation) | API proxy approach, no sops/age, no per-project config, no MCP |
| [Agent Config Adapter](https://github.com/PrashamTrivedi/agent-config-adapter) | Convert configs between agent formats | Config portability only, not runtime context switching |
| [Claude Squad](https://github.com/smtg-ai/claude-squad) | Parallel agent sessions with tmux + worktrees | Parallelism, not credential/context resolution |
| [Agent Deck](https://github.com/asheshgoplani/agent-deck) | Terminal session manager with MCP socket pooling | Session management, not per-project context switching |
| [add-mcp](https://github.com/neondatabase/add-mcp) (Neon) | Install MCP server across agents with one command | One-shot installer, not a runtime context manager |
| direnv | Per-directory env vars | Plaintext secrets in `.envrc`, no agent/MCP awareness |
| [agent-safehouse](https://github.com/eugene1g/agent-safehouse) | macOS sandbox-exec profiles for AI agents | Sandboxing only, no context resolution, no secrets, shell scripts not a reusable library |
| [Anthropic sandbox-runtime](https://github.com/anthropic-experimental/sandbox-runtime) | sandbox-exec (macOS) + bwrap (Linux) + network proxy | TypeScript/Node, internal tooling, not a standalone CLI for end users |
| [OpenShell](https://github.com/NVIDIA/OpenShell) (NVIDIA) | K3s-in-Docker sandbox with Landlock + Seccomp + OPA L7 proxy + credential placeholder injection | Infrastructure-heavy (requires Docker + K3s), Linux only, no automatic context resolution, no git-trackable config, no encrypted secrets management, no macOS support |

**aide's unique combination:**
1. Automatic context resolution from git remote + directory patterns
2. Encrypted secrets with sops/age (YubiKey support)
3. Unified context = agent + credentials + MCP servers + env
4. Transparent wrapper (replaces typing `claude` or `gemini`)
5. Config-as-code - git-trackable, reproducible across machines/Docker/CI
6. Sandboxed agent execution - pre-defined security boundary eliminates approval fatigue

OpenShell is server-side sandbox infrastructure for teams running agents
in controlled environments. aide is a client-side launcher for developers
on their laptops. OpenShell provides L7 network inspection and a
credential-never-touch-agent model. aide provides zero-overhead OS-native
sandboxing, automatic context switching, and portable git-trackable
config with encrypted secrets.

## Problem

When using multiple coding agents across personal and work projects,
you end up managing:

- Different API keys / credentials (personal Anthropic key vs work Bedrock)
- Different MCP server configurations per project
- Different system prompts and permissions
- Risk of using the wrong license or credentials for a project
- Different aggregator setups (1mcp, etc.) per environment

Currently this requires manual switching or remembering which agent
and credentials to use for each project. Even with a single agent,
switching between personal and work credentials is error-prone.

## Solution

`aide` resolves context automatically based on git remote URL and
directory path patterns. Three pillars:

**Pillar 1: Sandbox** - Define the security boundary upfront; the agent
runs freely within it. OS-native sandboxing is on by default. No
per-action permission prompts. Launch and walk away.

**Pillar 2: Secrets & Portability** - API keys encrypted with age/YubiKey,
decrypted in-process, never plaintext on disk. One config directory,
git-trackable. One `git clone` reproduces your setup on any machine.

**Pillar 3: Context Resolution & Any Agent** - Automatic switching between
work, personal, and open-source contexts based on git remote and directory.
Works with Claude, Gemini, Codex, or whatever comes next.

Design principles:

- **Agents are just binaries.** All env vars, secrets, and MCP selection
  live on the context, not the agent definition.
- **Zero-config by default.** If one known agent binary is on PATH with
  its API key already in the environment, aide just exec's it.
- **Secrets never touch disk in plaintext.** Decrypted in-process using
  sops as a Go library, passed as env vars, ephemeral runtime files
  cleaned on exit.
- **One directory to track.** Everything lives under `$XDG_CONFIG_HOME/aide/`
  so you can `git init` the whole thing.

**LLM gateways.** A profile's `gateways:` names the LLM endpoints
(hosted services, company proxies, local servers, Bedrock and Vertex
switches) each harness may use, and `gateway_choice:` records the one it
does use, or `none` for the harness's own login. aide never selects a
gateway on its own; an unset choice opens a picker on a terminal and
exits `78` in a script. Keys stay in the age store. See
[docs/configuration.md](docs/configuration.md#gateways).

## Pillar 1: Sandbox

The sandbox exists to enable full agent autonomy, not to restrict
agents. The question is not "what should we block?" but "what does
the agent need to run unsupervised?" Anthropic's research found
sandboxing reduced permission prompts by 84%. aide uses OS-native
sandboxing -- on by default, users opt out not in.

### Capabilities

Capabilities are task-oriented permission bundles. Users declare
what they are doing, not which security rules to adjust.

```bash
aide --with k8s,docker,aws
```

Three words. The sandbox opens exactly the right paths, passes
exactly the right environment variables, and denies everything
else. See [docs/capabilities.md](docs/capabilities.md) for the
full reference.

aide ships with 38 built-in capabilities (37 active plus retired `git-remote`):

| Category | Capabilities |
|----------|-------------|
| Cloud providers | `aws`, `gcp`, `azure`, `digitalocean`, `oci` |
| Containers & orchestration | `docker`, `k8s`, `helm` |
| Infrastructure & access | `terraform`, `vault`, `ssh`, `npm` |
| Language runtimes | `go`, `rust`, `python`, `ruby`, `java`, `nix` |
| Developer & CLI tools | `github`, `tangled`, `gpg`, `clipboard`, `gpu`, `local-services`, `ccstatusline`, `bivouac`, `ponytail`, `rtk`, `skillshare`, `terminal-browser`, `git-remote` (retired) |
| Terminal multiplexers (opt-in) | `rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty` |
| Network | `network` |

Each capability bundles readable/writable paths, environment
variables to pass through the sandbox boundary, and per-capability
denies.

**Custom capabilities.** Define your own with `extends` (single
parent inheritance) or `combines` (merge multiple capabilities).
`extends` and `combines` are mutually exclusive. Maximum
inheritance depth is 10; circular references are rejected.

**Activation scopes.** Session-scoped (`--with`/`--without`) for
one-off overrides. Context-scoped (config `capabilities:` list)
for persistent defaults. CLI appends to or removes from context
capabilities; the result is resolved once at session start.

**Hard ceilings.** `never_allow` blocks paths regardless of which
capabilities are active. `never_allow_env` strips environment
variables even if a capability lists them. Both override everything
because Seatbelt uses deny-wins semantics.

**No mid-session self-escalation.** Permissions are baked into an
immutable OS sandbox policy per child process generation (`DD-31`). The
agent cannot escalate mid-session. Interactive sessions can only change
permissions via a validated, human-confirmed hot restart (`sessionhost`
`Restarting` state + `sessionctl` `ui-bridge.key` HMAC proof), which
validates policy and secrets first, closes prior generation `memfd`s,
stops the child, and spawns a fresh sandboxed child via `aide --resume`.

**Project detection.** aide scans for tool markers (`go.mod`,
`Dockerfile`, `*.tf`) and suggests capabilities. It never
auto-enables them.

**Resolution order.** Base defaults + capability effects + explicit
sandbox config + `never_allow`. Three layers of security:
capability grants, per-capability denies, global `never_allow`.

### Guards

Guards are modular seatbelt components that produce the complete
set of rules -- both deny and allow -- for the resources they
manage.

**Guard interface.** Each guard implements the Module interface
(`Name()`, `Rules()`) plus Guard metadata (`Type()`,
`Description()`).

**Guard types:**

| Type | Default state | Meaning |
|------|--------------|---------|
| always | active | Agent needs this to function. Cannot be disabled. |
| default | active | Protects important data. On by default, can be disabled. |
| opt-in | inactive | Extra restriction. Off by default, user enables. |

**Built-in guards.** aide ships with 15 built-in guards across three
tiers (13 active out of the box):

- **Always guards (9):** `base`, `system-runtime`, `network`,
  `aide-control`, `filesystem`, `git-integration`, `keychain`,
  `node-toolchain`, `nix-toolchain`. These form the baseline policy and
  cannot be disabled. (`aide-control` protects `$XDG_STATE_HOME/aide`,
  `$XDG_CONFIG_HOME/aide/secrets`, `$XDG_DATA_HOME/aide`,
  `$XDG_CONFIG_HOME/aide`, and `.aide.yaml`; `filesystem` no longer
  grants write access to `~/.local/share/aide`.)

- **Default guards (4):** `project-secrets`, `dev-credentials`,
  `aide-secrets`, `multiplexer`. Active out of the box, can be disabled
  with `unguard`. (`multiplexer` isolates sockets, `$XDG_RUNTIME_DIR`
  globs, and state dirs for Rex, Herdr, tmux, WezTerm, Zellij, and
  Kitty unless the matching opt-in multiplexer capability is active.)

- **Opt-in guards (2):** `ssh`, `nix`. Inactive by default, enabled
  automatically when the `ssh` or `nix` capability is active. (`git-remote` is
  retired: it only re-allowed outbound HTTPS, which the network rules
  decide, so it never restricted git remotes.)

**Guard resolution:**

- No guard config: always + default guards activate.
- `guards:` set explicitly: always + listed guards only.
- `guards_extra:` extends the default set with additional guards.
- `unguard:` removes guards from the active set. Cannot unguard
  always guards.

**Agent modules are not guards.** Agent-specific modules (e.g.,
writable paths for Claude's config directory) are selected by the
launcher based on which agent runs. They are not part of the guard
system.

See [docs/sandbox.md](docs/sandbox.md) for the full guard
inventory and CLI commands.

### Seatbelt Library (`pkg/seatbelt/`)

A composable Go library that generates working macOS Seatbelt
profiles. Ported from
[agent-safehouse](https://github.com/eugene1g/agent-safehouse).

```go
p := seatbelt.New(homeDir).
    WithContext(func(c *seatbelt.Context) {
        c.ProjectRoot = projectRoot
        c.GOOS = runtime.GOOS
        c.Network = "outbound"
    })

for _, g := range guards.ResolveActiveGuards(guardNames) {
    p.Use(g)
}

profile, err := p.Render()
```

Key design decisions:

- **(deny default) baseline.** The profile starts with
  `(deny default)` and adds ~120 granular allow rules for system
  runtime. This is the only approach that works reliably --
  `(allow default)` with targeted denies hangs in practice.

- **Module interface.** Each module contributes rules to the
  profile. Guards, agent modules, and capability modules all
  implement the same interface.

- **Context struct.** Carries runtime information (project root,
  home directory, OS, network mode) to all modules during
  rendering.

- **Deferred deny rule ordering.** Filesystem deny rules render
  after all other modules so they can override any allow rule
  from any source.

- **Public library.** `pkg/seatbelt` is importable by other Go
  projects. No dependency on aide's CLI or config system.

### Platform Support

| Platform | Mechanism | Status |
|----------|-----------|--------|
| macOS | `sandbox-exec` (Seatbelt profiles) | Implemented |
| Linux | Landlock (kernel 5.13+, TCP ports ABI 4+) + seccomp + PID namespace | Implemented |
| Linux fallback | bubblewrap (`bwrap`) | Implemented |

### Known Constraints

1. **Deny-wins-over-allow.** macOS Seatbelt: a deny rule always
   wins over an allow rule at the same specificity. Cannot use
   deny-broad + allow-narrow. Must use allow-broad + deny-narrow.
   All guard design follows this.

2. **`(allow default)` paradox.** Despite theoretical appeal,
   `(allow default)` with targeted denies hangs Claude Code's
   `-p` flag and TUI mode. `(deny default)` with ~120 granular
   allow rules works reliably.

3. **MCP sandbox escape.** MCP servers (e.g., desktop-commander)
   run as separate OS processes outside the sandbox. Commands
   spawned through them bypass all Seatbelt restrictions. Needs
   architectural fix.

4. **sandbox-exec deprecation.** Apple deprecated `sandbox-exec`
   but it remains functional. Used by Anthropic's sandbox-runtime
   and agent-safehouse.

5. **Discovery phase** (planned). Some guards need filesystem
   scanning before rule generation (e.g., SSH keys with
   non-standard filenames).

## Pillar 2: Secrets & Portability

API keys encrypted with age/YubiKey, decrypted in-process, never
plaintext on disk. Ephemeral runtime files cleaned on exit. One config
directory, git-trackable - one git clone reproduces your setup on any
machine.

### Encrypted Secrets

Secrets are stored as sops-encrypted YAML files in `$XDG_CONFIG_HOME/aide/secrets/`,
decrypted in-process at launch time using the sops Go library.

#### Secrets File Format

```yaml
# $XDG_CONFIG_HOME/aide/secrets/personal.enc.yaml (before encryption)
anthropic_api_key: sk-ant-...
openai_api_key: sk-...
context7_token: ctx7-...
```

The `secret` field in context config is a filename resolved relative
to `$XDG_CONFIG_HOME/aide/secrets/`. Absolute paths are also supported.

#### Secrets Lifecycle

aide manages the full secrets lifecycle - no need to use `sops` CLI directly:

```bash
aide secrets create personal          # Create new encrypted secrets file
aide secrets edit work                # Decrypt -> $EDITOR -> re-encrypt
aide secrets list                     # List available secrets files
aide secrets rotate work --add-key $(age-keygen -y key.txt)   # Add recipient
aide secrets rotate work --remove-key <age-pubkey>            # Remove recipient
```

**Create flow:**
1. Detect age public key (from YubiKey, env var, or key file)
2. Open `$EDITOR` with a YAML template
3. Encrypt with sops and write to `$XDG_CONFIG_HOME/aide/secrets/<name>.enc.yaml`
4. Plaintext never written to persistent disk (uses tmpfs temp file)

**Edit flow:**
1. Decrypt in-process to a secure temp file (in `$XDG_RUNTIME_DIR`)
2. Open `$EDITOR`
3. Re-encrypt on save, remove temp file
4. Equivalent to `sops edit` but with aide's path resolution

**Rotate flow:**
Uses sops library to update the recipient list (age public keys) on an
existing encrypted file without exposing plaintext.

### Ephemeral Runtime

ALL decrypted material must die with the process. Nothing persists.

**What lives where:**

| Material | Location | Lifetime |
|---|---|---|
| Decrypted secrets | Process memory only | Dies with process |
| Env vars for child | Passed to exec'd agent | Dies with agent process |
| Generated MCP/aggregator configs | `$XDG_RUNTIME_DIR/aide-<pid>/` (tmpfs, mode 0700) | Cleaned on exit |
| macOS Seatbelt profiles (`sandbox-*.sb`, secret-free) | `$XDG_STATE_HOME/aide/runtime/aide-<pid>/` (mode 0700, file 0600, protected by `aide-control`) | Cleaned on exit |
| Config, encrypted secrets | `$XDG_CONFIG_HOME/aide/` | Persistent, safe on disk |

**Cleanup guarantees:**

- Signal handlers registered for SIGTERM, SIGINT, SIGQUIT, SIGHUP - all trigger
  cleanup of both the ephemeral runtime directory and the per-PID Seatbelt
  profile directory before exit.
- `defer` cleanup in the main launch path for normal exit.
- SIGKILL edge case: tmpfs (`$XDG_RUNTIME_DIR`) cleans on reboot. Next aide
  launch runs `CleanStale()` across both `$XDG_RUNTIME_DIR`/`$TMPDIR` and
  `$XDG_STATE_HOME/aide/runtime/` to remove stale `aide-*` dirs from dead PIDs.
- Decrypted secrets are NEVER written to `$XDG_CONFIG_HOME` or `$XDG_STATE_HOME`.

#### Launch Flow

1. Read `config.yaml` (no secrets in this file, safe on disk)
2. Resolve context (git remote + path matching)
3. Decrypt secrets in memory (sops library call returns Go map)
4. Create `$XDG_RUNTIME_DIR/aide-<pid>/` (tmpfs, mode 0700)
5. Generate MCP/aggregator config with resolved secrets into temp dir
6. Build env vars (resolve templates against secrets map) - in memory only
7. Apply sandbox policy (generate platform-specific policy from context config)
8. Exec agent inside sandbox with env vars + MCP config path pointing to temp dir
9. On exit (normal or signal): `rm -rf` temp dir

### Age Key Discovery

Tried in order:

1. **YubiKey** (via `age-plugin-yubikey`) - hardware-bound, key never on disk
2. **`$SOPS_AGE_KEY` env var** - for CI/Docker (key in memory, not on disk)
3. **`$SOPS_AGE_KEY_FILE`** - custom key file location
4. **`$XDG_CONFIG_HOME/sops/age/keys.txt`** - default age key location

### Access Control

Access is determined by age key possession:

- Only holders of a listed age private key (or YubiKey) can decrypt
- Multiple recipients per secrets file (e.g., laptop + desktop + CI)
- Rotation adds/removes recipients without re-entering secrets

### Reproducibility

#### Pattern 1: Personal Git-Tracked Config

Track your entire aide setup in version control:

```bash
cd ~/.config/aide && git init && git add -A && git commit -m "aide config"
```

Encrypted secrets are safe to commit - only age key holders can decrypt.

#### Pattern 2: Team Shared Config

Share config across a team, with per-person age keys:

```bash
git clone git@github.com:team/aide-config.git ~/.config/aide
aide secrets rotate work --add-key $(age-keygen -y key.txt)
```

#### Pattern 3: Docker / CI

```dockerfile
COPY aide-config/ /root/.config/aide/
ENV SOPS_AGE_KEY=AGE-SECRET-KEY-1...
```

The `SOPS_AGE_KEY` env var provides the decryption key in memory without
writing a key file to the image.

## Pillar 3: Context Resolution & Any Agent

aide works with any coding agent - Claude, Gemini, Codex, or whatever
comes next. Agents are just binaries. aide resolves which agent,
credentials, and sandbox policy to use based on where you are.

### Built-in Default Profile

When no profile match rules apply and `default_profile` is unset, aide falls back to the built-in `default` profile:

1. If `profiles/default.yaml` is missing, aide synthesizes `default` in memory from the supported agent binaries on `PATH` (preferring `claude`, then alphabetical) and materializes `config.yaml` and `profiles/default.yaml` on launch or when `default` is mutated.
2. Every launch runs through the full launcher pipeline (OS-native sandbox, credential scrubbing, and `.aide.yaml` trust gate).
3. The `default` profile is always unisolated and uses the agent's native config directory (`~/.claude`, `~/.codex`, etc.), while custom profiles isolate into `~/.<agent>-<name>`.

### Profile Matching

1. Check for `.aide.yaml` in current directory (walk up to git root; linked git worktrees layer the main checkout's `.aide.yaml` before the worktree's own)
2. Detect git remote URL: `git remote get-url origin`
3. Match against `match:` rules in `profiles/*.yaml` (most specific wins)
4. Fall back to `default_profile` (or synthesized built-in `default` profile)
5. Merge: global defaults < profile config < project override

### Match Specificity

- Exact path match (300) > exact remote match (250) > glob path match (200) > glob remote match (100), plus pattern length (lexically earliest profile name breaks ties)
- Project `.aide.yaml` overrides the winning profile (except `secret:`, `credentials:`, `gateways:`, and `gateway_choice:`)

### Edge Cases

- **No git remote:** Gracefully fall back to path matching only. Not an error.
- **Multiple matches:** Most specific wins per the rules above.
- **Multiple git remotes:** Check `origin` by default. Configurable via
  `match[].remote_name` if needed.
- **`aide which`:** Shows the resolved profile, match reasoning, sandbox and
  capability posture, and available harnesses and gateways, so users can verify
  profile resolution without guessing.

## Config Layout

Everything lives under `$XDG_CONFIG_HOME/aide/` (defaults to `~/.config/aide/`).
No XDG_DATA_HOME split - this keeps config and secrets together so the entire
aide setup can be git-tracked as a single repository. Global settings and per-profile
configs split cleanly by concern:

```
$XDG_CONFIG_HOME/aide/
  config.yaml                  # Global settings (default_profile, agents, preferences, mux, statusline, usage)
  sandbox.yaml                 # Security & isolation (capabilities, sandboxes, custom_guards, guard_types, never_allow, never_allow_env, scrub_env)
  provisioning.yaml            # Shared tooling (plugins, mcp_servers, hooks)
  profiles/                    # One flat YAML file per profile (no outer profiles: wrapper)
    personal.yaml
    work.yaml
  secrets/                     # Age-encrypted secret stores
    personal.enc.yaml
    work.enc.yaml
```

Per-project overrides are optional:

```
.aide.yaml                     # In project root, overrides profile settings
```

This enables full reproducibility:

```bash
cd ~/.config/aide && git init && git add -A && git commit -m "initial aide config"
```

## Config Format

### Minimal Config (Single Profile)

Single-profile setups place global defaults in `config.yaml` and the `default` profile in `profiles/default.yaml` (what `aide init` generates):

```yaml
# $XDG_CONFIG_HOME/aide/config.yaml
default_profile: default
```

```yaml
# $XDG_CONFIG_HOME/aide/profiles/default.yaml
agent: claude
secret: personal
gateways:
  anthropic: {preset: anthropic, store: personal, key: anthropic_token}
gateway_choice:
  claude: anthropic
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
```

### Full Config (Multi-Profile)

```yaml
# $XDG_CONFIG_HOME/aide/config.yaml
default_profile: personal

# Agent definitions - just binary mappings. No env or secrets here.
agents:
  claude:
    binary: claude
  gemini:
    binary: gemini
  codex:
    binary: codex
```

```yaml
# $XDG_CONFIG_HOME/aide/provisioning.yaml
# Shared MCP servers, plugins, and hooks across profiles
mcp_servers:
  git:
    command: git-mcp
  context7:
    command: context7-mcp
    env:
      CONTEXT7_TOKEN: "{{ .secrets.context7_token }}"
  serena:
    command: serena-mcp
    args: ["--project", "{{ .project_root }}"]
    env:
      SERENA_LICENSE: "{{ .secrets.serena_license }}"
  things:
    command: things-mcp
```

```yaml
# $XDG_CONFIG_HOME/aide/sandbox.yaml
never_allow:
  - "~/.kube/prod-config"

capabilities:
  k8s-dev:
    extends: k8s
    readable: ["~/.kube/dev-config"]
    deny: ["~/.kube/prod-config"]
```

```yaml
# $XDG_CONFIG_HOME/aide/profiles/work.yaml
match:
  - remote: "github.com/work-org/*"
  - path: "~/work/*"
agent: claude
secret: work
gateways:
  bedrock:
    preset: bedrock
    region: us-east-1
gateway_choice:
  claude: bedrock
env:
  AWS_PROFILE: "{{ .secrets.aws_profile }}"
mcp_servers:
  only: [git, context7, serena]
  extra:
    serena:
      command: serena-mcp
      args: ["--project", "{{ .project_root }}", "--mode", "strict"]
capabilities: [k8s-dev, docker]
sandbox:
  guards_extra: [company-tokens]
  denied_extra: ["~/sensitive"]
  network:
    mode: outbound
```

```yaml
# $XDG_CONFIG_HOME/aide/profiles/personal.yaml
match:
  - remote: "github.com/jskswamy/*"
  - path: "~/source/github.com/jskswamy/*"
agent: claude
secret: personal
gateways:
  anthropic:
    preset: anthropic
    store: personal
    key: anthropic_token
gateway_choice:
  claude: anthropic
mcp_servers: [git, context7, serena, things]
```

```yaml
# $XDG_CONFIG_HOME/aide/profiles/oss.yaml
match:
  - remote: "github.com/*"     # catch-all for other GitHub repos
agent: aider
secret: personal
credentials:
  anthropic-key:
    backend: age
    store: personal
    key: anthropic_api_key
    env: [ANTHROPIC_API_KEY]
    agents: [aider]
default_credentials: [anthropic-key]
```

### Why Env, Gateways, and Credentials Live on Profiles, Not Agents

Agents are just binary definitions (name to binary path). All `env:`,
`secret:`, `gateways:`, `gateway_choice:`, `credentials:`, and tooling overrides
live on the profile. This avoids confusion where agent-level config would be
misleading - for example, a work profile uses Bedrock via `gateways:` while a
personal profile uses Anthropic, even though both launch the same `claude`
binary.

### Optional Secrets & Credential Scrubbing

`secret` is optional. Profiles without API keys launch using the harness's own
native login (isolated per `config_dir_name:`), a keyless loopback gateway such
as `ollama`, or keyless `credentials:` bindings. Non-provider `env:` values
without `{{ }}` template syntax pass through as literals.

Shell provider API keys, endpoints, and switches (`ANTHROPIC_API_KEY`,
`OPENAI_API_KEY`, `GEMINI_API_KEY`, `CLAUDE_CODE_USE_BEDROCK`, and so on) are
scrubbed from the inherited environment by `internal/envscrub` by default, and
setting them in `env:` is refused. Provider endpoints and switches remain
pinned; exact-named provider secrets may be explicitly re-admitted from the
shell only via user-level `sandbox.env_allow` or a user capability's
`env_allow` (wildcards never re-admit provider secrets, and `.aide.yaml`
`sandbox.env_allow` cannot re-admit cloud, multiplexer, or provider
credentials). Configure LLM endpoints and keys via `gateways:` (`aide gateway
add`), and use `credentials:` for encrypted secret-store bindings or env-only
harnesses (`aider`, `goose`, `amp`, `gemini`).

```yaml
# No secret needed - AWS_REGION is a non-provider literal
# ~/.config/aide/profiles/work.yaml
agent: claude
gateways:
  bedrock: {preset: bedrock, region: us-east-1}
gateway_choice:
  claude: bedrock
env:
  AWS_REGION: "us-east-1"
```

### Per-Project Override (`.aide.yaml`)

```yaml
# .aide.yaml (in project root)
agent: gemini
mcp_servers:
  - git
  - custom-server
env:
  CUSTOM_VAR: "value"
```

## Provisioning & MCP System

Shared plugins, MCP servers, and hooks are declared in
`~/.config/aide/provisioning.yaml` under top-level `plugins:`, `mcp_servers:`,
and `hooks:`, and reconciled into each profile's isolated config directory via
`aide sync`.

### Server Definitions

Servers in `provisioning.yaml` support secrets via template syntax, just like
profile `env:` vars:

```yaml
# ~/.config/aide/provisioning.yaml
mcp_servers:
  git:
    command: git-mcp
  context7:
    command: context7-mcp
    env:
      CONTEXT7_TOKEN: "{{ .secrets.context7_token }}"
  serena:
    command: serena-mcp
    args: ["--project", "{{ .project_root }}"]
    env:
      SERENA_LICENSE: "{{ .secrets.serena_license }}"
  things:
    command: things-mcp
```

### Native Driver Installation

aide installs servers through each agent's own `mcp` subcommand where supported
(`claude mcp add-json --scope user`, `gemini mcp add --scope user`,
`codex mcp add`, and so on). The CLI route keeps aide insulated from each
agent's on-disk format (Claude's `type: http` discriminator, Gemini's
`~/.gemini/settings.json` schema, Codex's TOML layout) - schema drift in any
one agent doesn't break aide. Drivers expose this via the `MCPInstaller`
interface; agents without a non-interactive `mcp` CLI fall back to the
file-based `MCPHandler` path.

### Profile-Level MCP Overrides

By default a profile inherits all `mcp_servers:` from `provisioning.yaml`. A
profile can also pick a list of server names or apply `{ only, exclude, extra }`
deltas:

```yaml
# ~/.config/aide/profiles/personal.yaml
mcp_servers: [git, context7, serena, things]

# ~/.config/aide/profiles/work.yaml
mcp_servers:
  exclude: [things]
  extra:
    serena:
      command: serena-mcp
      args: ["--project", "{{ .project_root }}", "--mode", "strict"]
```

## Trust Gate

`.aide.yaml` project overrides are untrusted by default. aide uses
content-addressed hashing (identical to direnv) to gate project config.

### Trust Check on Launch

1. Compute `SHA-256(absolute_path + "\n" + file_contents)` → fileHash
2. Compute `SHA-256(absolute_path + "\n")` → pathHash
3. If deny file exists for pathHash → silently skip `.aide.yaml`
4. If trust file exists for fileHash → apply `.aide.yaml`
5. Otherwise → show contents, do not apply, suggest `aide trust`

### Three States

| State | Behavior |
|-------|----------|
| Trusted | Config applies normally |
| Untrusted | Config shown but not applied; warning printed |
| Denied | Config silently skipped |

### Key Design Choices

- **Deny is path-based, not content-based.** Prevents cycling `.aide.yaml`
  contents to escape a deny.
- **Auto-re-trust** when aide itself modifies `.aide.yaml` (via
  `aide cap enable`, etc.), guarded by pre-modification hash check.
- **Trust prefix** (`aide trust --path ~/source`) for bulk approval of
  repos you control.
- **Storage:** `$XDG_DATA_HOME/aide/trust/` and
  `$XDG_DATA_HOME/aide/deny/`

### CLI

```bash
aide trust                    # trust .aide.yaml in current directory
aide deny                     # permanently block it
aide untrust                  # remove trust without blocking
aide --ignore-project-config  # launch without applying .aide.yaml
```

## Error Messages

aide provides detailed, actionable error messages:

- **Decryption failure:**
  `"Failed to decrypt secrets/work.enc.yaml: age identity not found. Is your YubiKey plugged in? Check aide config for key configuration."`

- **Template resolution failure:**
  `"Template error in profiles.work.env.AWS_PROFILE: key 'aws_profile' not found in secrets/work.enc.yaml. Available keys: github_token, aws_region"`

- **Profile resolution conflict:**
  `"Multiple profiles matched: work (via remote github.com/work-org/repo), personal (via path ~/work/repo). Most specific wins: work. Use --profile to override."`

- **No agent found:**
  `"No known agent binaries found on PATH. Install one of: claude, gemini, codex. Or set agents.<name>.binary in config."`

## CLI Interface

```bash
aide                    # Auto-resolve profile and launch agent
aide --agent claude     # Override agent selection
aide --profile work     # Override profile
aide --resolve          # Verbose: show resolution steps before launching
aide -v                 # Print version, commit, and build timestamp and exit
aide --clean-env        # Launch agent with clean environment (only aide-injected vars)
aide which              # Show resolved profile, match reasoning, sandbox/capability posture, and available harnesses/gateways
aide validate           # Validate config without launching
aide init               # Create ~/.config/aide/config.yaml (add --ui for wizard)
aide config             # Open Chat-first config assistant (--manual for 9-route SPA, or <section>/setup)
aide resume             # Resume or hand off recent conversations (-l / - / ID / query)
aide profile list       # List all configured profiles
aide agents list        # List all configured and detected agents
aide completion bash    # Generate shell completions

# Secrets management
aide secrets create <name>             # Create new encrypted secrets file
aide secrets edit <name>               # Edit existing secrets file
aide secrets list                      # List available secrets files
aide secrets rotate <name> [flags]     # Add/remove age key recipients

# Args forwarded to agent after '--'
aide --profile work -- --model opus -p "fix the bug"
# -> resolves work profile, launches: claude --model opus -p "fix the bug"

# Capabilities
aide cap list                    # All available capabilities
aide cap show <name>             # Inspect a capability
aide cap create <name> [flags]   # Create custom capability
aide cap enable <name>           # Persist in current project/profile
aide cap disable <name>          # Remove from current project/profile
aide cap check <caps>            # Preview composition (comma-separated)
aide cap audit                   # Full resolved permissions
aide cap never-allow <path>      # Add global deny

# Sandbox
aide sandbox guards              # List all guards with status
aide sandbox guard <name>        # Enable a guard
aide sandbox unguard <name>      # Disable a guard
aide sandbox types               # List guard types
aide sandbox test                # Preview generated profile
aide sandbox show                # Print effective policy
aide sandbox deny <path>         # Add path deny
aide sandbox network <mode>      # Set network mode
aide sandbox reset               # Revert to defaults

# Trust
aide trust                       # Trust .aide.yaml
aide deny                        # Block .aide.yaml
aide untrust                     # Remove trust

# Status
aide status                      # Current profile + capabilities + sandbox
aide --with k8s,docker           # Session-scoped capabilities
aide --without docker            # Exclude capability for session
aide --auto-approve              # Auto-approve agent actions
```

### First-Run Setup (`internal/tui/dashboard`)

`aide init --ui` (or `aide config --manual`, or `aide config setup`) opens
the 9-route SPA Configuration Dashboard (`internal/tui/dashboard`, decoupled from
the default Chat-first `RouteProfileChat` landing) with a
3-step **First-Run Setup** modal for initial onboarding:

1. **Choose Your AI Agent:** Auto-detects launchable harnesses on `PATH`
2. **Protect Your API Keys:** Discovers existing age identities (`age-plugin-yubikey` hardware tokens, env vars, or key files), generates a local vault key or accepts manual `age1...` recipients, and optionally saves an initial AI provider & API key (Skip allowed via `Esc`/`S`)
3. **Review & Confirm:** Previews pending writes, enforces the existing-config backup guard (requiring `--force` before overwriting), and routes age/YubiKey prompts through the in-TUI `yubikey.Modal`

## Runtime Session Control, `libghostty-vt` TUI & Multiplexer Architecture

Interactive TTY launches (excluding management commands, `-p`/`--print`,
`--help`/`--version`, and `--no-session-host`) route from
`internal/launcher` into `internal/sessionhost` instead of direct
`syscall.Exec`. `sessionhost` runs a pass-through PTY (`creack/pty`) +
shadow `libghostty-vt` (`go.mitchellh.com/libghostty`) terminal
supervisor with three states (`PassThrough`, `ModalOpen`, `Restarting`):

- **VT concurrency invariant:** `libghostty.Terminal` C state is not
  thread-safe; `shadowVT` serializes all `Terminal` and `Formatter`
  calls (`Write`, `Resize`, `NewFormatter`, `Close`) behind a leaf
  `sync.Mutex` (`stateMu -> ptmxMu -> modalMu -> stdoutMu -> vt.mu`).
- **Mid-session Quick Menu (`ModalOpen`):** Triggered by `preferences.prefix`
  + `preferences.bindings.menu` (default `Ctrl+B m`; double-press prefix
  passes a literal prefix key through to the child) or `preferences.tui_key`
  (default `Ctrl+]`). Switches to alternate screen (`\x1b[?1049h`),
  keeps draining child PTY output into `vt`, scans recent output for
  `EPERM` denials (`Tab` quick-stage), displays 6 tabs (`1 Ask`, `2 Switch`,
  `3 Tools`, `4 Provider`, `5 Usage`, `6 Health`) dispatched by semantic tab ID
  with canonical
  `capability.IsHighAccess(c, isCustom)` `[High Access]` risk badges,
  confirmation `Security Notice` warnings, explicit per-grant scope labels
  (`this session only`, `.aide.yaml`, `profile`), and an embedded
  `yubikey.Modal` (whose PIN/touch wait pauses the `ValidateTimeout`
  deadline), supports single-key `Shift+O` (`O`) handoff to the Manual Settings
  dashboard (surfacing a `"Config updated"` restart banner and `A: Restart` action
  when on-disk config or secret stores changed while settings were open), and
  restores child terminal state losslessly on `Esc` via `FormatterFormatVT`.
  While open, `openModal` pushes Kitty keyboard disambiguation (`\x1b[>1u`)
  and pops it once (`\x1b[<u`) before `FormatterFormatVT` (`FormatterExtrasAll`
  preserves child Kitty stack depth), `modalOutputWriter` strips sub-program
  Kitty/query sequences, and `pasteFilter` preserves split CSI/SS3 sequences
  while upgrading cross-chunk aborted or timed-out bare `0x1b` to `\x1b[27u`
  for `PipeInputBridge`.
- **Validated hot restart (`Restarting`):** Runs policy and SOPS secret
  validation before signaling the child (`-pgid` `SIGTERM`, 5s grace,
  `SIGKILL`), preserves and closes prior-generation Linux `memfd`s via
  `ApplyResult.Close()` + `sandbox.RemapArgvFDs`, and restarts the
  selected harness via `ResumeSpec`.
- **`internal/osc`:** Strips all child `OSC 7577` sequences, validates
  child session reports using a fresh 32-byte base64url `innerToken`,
  and emits signed outer `OSC 7577` reports (emitting `clear=1` only on
  normal user exit, never on `SIGTERM`/`SIGHUP`/PTY EOF/hot restart) plus
  `OSC 7501` status updates (`state=blocked` on stage, `state=clear` on
  apply/discard). `OSC7577_TOKEN` is pinned in `internal/envscrub` and
  forbidden in `credentials:` bindings.
- **`internal/harness` & `internal/session`:** Provides `ResumeSpec`
  (`LaunchSeedArgs`, `ResumeIDArgs`, `ContinueArgs`,
  `StripConflictingArgs`, and ID capture) across all 12 launchable
  harnesses (`agy`, `aider`, `amp`, `claude`, `codex`, `copilot`,
  `cursor-agent`, `gemini`, `goose`, `omp`, `opencode`, `pi`), `aide hook
  session-track`, `aide --resume [<id>]`, and `0600` secretless
  `sessions/<uuid>.json` state (bounded to 20 per project, 30-day TTL).
- **`internal/sessionctl`:** Exposes daemonless per-instance control at
  `$XDG_STATE_HOME/aide/ctl/<pid>/{meta.json,api.sock}` (`0600` in
  `0700` dir, strict `sun_path` bounds with no `/tmp` fallback). Kernel
  peer-PID ancestry checks (`LOCAL_PEERPID`/`LOCAL_PEERCRED` + `sysctl`
  on Darwin; `SO_PEERCRED` + `/proc/<pid>/stat` + `btime` on Linux)
  return `403 Forbidden` for UID mismatches, `aidePID`, or descendants
  even with `sandbox: false`. `POST /v1/apply` requires `HMAC-SHA256`
  proof from `ui-bridge.key` (`--ui-bridge-stdin` or separate-TTY
  `[y/N]`; non-TTY / same-TTY without `--ui-bridge-stdin` exits `78`).
- **`internal/mux`:** Unified pane discovery and targeting (`--pid >
  --rex-block > --pane > --cwd`) plus native integration installers
  (`aide mux <name> <install|remove|status>`) across Rex,
  Herdr, tmux, WezTerm, Zellij, and Kitty, configured via top-level
  `mux.<name>` (`enabled`, `resume`, `actions`, `prefix`, `keys`) with
  zero keybindings bound by default and `<prefix>><key>` sub-table joining.
- **`internal/tui`:** Shared BubbleTea, Bubbles, and Lipgloss primitives
  (including flat `tui.PropertySheet` editing, `tui.DirInput` with bounded
  `ReadDir(256)` `SuggestionSource`, and extracted `internal/tui/yubikey`
  PIN/touch modals) powering `internal/tui/modal`, `internal/tui/dashboard`
  (`aide config`, `aide config setup`, `aide init --ui`, `O` modal handoff), and
  the shared 4-view Usage dashboard (`internal/tui/usageview` embedded by
  interactive TTY `aide usage`, `aide config` `Usage & Cost`, and `modal`
  `Usage`) with `NO_COLOR`, `colorprofile.Env`, and standard ANSI palette
  (`lipgloss.ANSIColor`) theming (without terminal OSC stdin queries).
  `internal/tui/dashboard` implements the default full-width Chat-first route
  (`RouteProfileChat`) decoupled from the 9-route Manual Settings SPA (`Overview`,
  `General & Auto-Switch`, `Tools & Integrations`, `AI Providers & Keys`, `Access &
  Isolation` with `[Folders | Environment | Protections]`, `Always Blocked`,
  `Isolation Presets`, `Health & Sync` with `[Health | Sync | Preferences &
  Mux]`, `Usage & Cost`) with mux-safe single-key shortcuts (`?`, `p`, `:`, `w`,
  `/`, `Tab`/`h`/`l`, `j`/`k`, `[`/`]`, `c`/`e` full-canvas capability
  drill-down editing in `Tools & Integrations`, `a`/`A` allow RO/RW, `x`
  block, `e` inline edit, `Space` permission toggle, `d` remove, `u` undo,
  and `C` clean-env default in `Access & Isolation` & `Isolation Presets`,
  and `a` block folder, `v` block variable, `e` inline edit, `d` remove, and
  `u` undo in `Always Blocked`, `Esc`) and a `<88`-col
  drawer (`b`). All SPA mutations accumulate in `configStage`, reviewable via
  `w` (with pinned privilege-widening warnings, secret-key notices, external-edit
  conflict checks, and two-phase rollback-safe writes), while
  `secrets.PrepareKeysWithUI`, `DecryptSecretsWithUI`, `LoadSecretsMapWithUI`,
  `RotateKeysWithUI`, and single-pass `EditSession` (`PrepareEditWithUI` /
  `CommitWithUI`) route age-plugin prompts through `internal/tui/yubikey`
  (`filippo.io/age/plugin.ClientUI` + SOPS `KeyServiceServer`) on interactive
  non-JSON TTY runs and fail fast with `NonTTYClientUI` headlessly.
- **`internal/usage` & daemonless background cache:** Owns canonical
  `ccusage` report fetching (`report.go`), `0700`/`0600` per-scope
  snapshots at `$XDG_STATE_HOME/aide/usage/snapshots/{all.json,profile-<sha256[:16]>.json}`
  keyed by SHA-256 `ConfigFingerprint` (`cache.go`), and single-lock
  refresh coordination (`refresh.lock` opened with `O_CLOEXEC|O_NOFOLLOW`
  in `refresh.go`). Active `sessionhost` instances run
  `RunBackgroundRefreshLoop` via `sessionhost.Config.BackgroundTask`
  (acquiring/releasing `refresh.lock` per scope, with LIFO `restoreTerm()`
  executed before `bgWG.Wait()` on exit), while cold/stale/forced UI loads
  spawn detached one-shot `aide usage --refresh-cache` workers (`Setsid` +
  parent `Wait` reaping) that wait up to `45s` on `refresh.lock` and
  double-check freshness before invoking `ccusage`.

## Architecture

```
cmd/
  aide/
    main.go               # Entry point, cobra root command (bare Launchpad, --resume, --no-session-host)
    resume.go             # aide resume (unified Launchpad & direct resume/handoff)
    session.go            # aide session {list|inspect|stage|apply|discard|open} (history hidden/deprecated)
    restart.go            # aide restart + --restart confirmation helpers
    mux.go                # aide mux native multiplexer integrations
    config.go             # aide config (Chat-first default, --manual 9-route SPA + show/edit/setup/schema)
    mcp_bridge.go         # Hidden aide __mcp-bridge stdio-to-Unix-socket MCP relay
    status.go             # aide status & aide which (canonical status.Snapshot output)
    doctor.go             # aide doctor (canonical EvaluateDoctor CLI/TUI & --fix)
    statusline.go         # aide statusline (per-agent statusline renderer & --install/--remove)
    usage.go              # aide usage (standalone 4-view TUI, --refresh-cache worker, ccusage passthrough)
internal/
  agentquery/             # Host-backed MCP Unix-socket server, 6-harness adapters, persistent ACP worker
  capability/
    capability.go         # Capability types, resolution, inheritance
    builtin.go            # 38 built-in capability definitions (37 active + retired git-remote)
    detect.go             # Project marker detection
    config.go             # Capability config management
    audit.go              # Composition & bivouac/mux warnings
  config/
    config.go             # Config loading, merging, normalization
    split.go              # Split-layout keys (validCoreConfigKeys) & fail-closed checkAllowedKeys
    schema.go             # Config types and validation (incl. preferences.prefix/bindings/tui_key/reload_key, mux)
    paths.go              # XDG path resolution (fail-closed stdlib)
    gateway_preset.go     # Built-in gateway presets, wire protocols, and switch specs
    template.go           # text/template resolution for env vars
  context/
    resolver.go           # Context matching engine
    git.go                # Git remote detection + project root
  diag/                   # Redacted --diagnose reports & sessionhost telemetry
  doctor/
    finding.go            # Typed findings: ID, severity, fix command or steps
    configchecks.go       # Config-wide checks shared with aide validate
    report.go             # Report ordering, text and JSON (schema_version)
    redundant.go          # Redundant sandbox allow rules
    fix.go, run.go        # Fix suggestions and the --fix loop
  envscrub/               # Provider, OSC7577_TOKEN, and 6-mux env scrubbing
  fsutil/                 # Atomic writes, path/symlink safety, home expansion, XDG state/runtime dirs, slice helpers
  handoff/                # Cross-harness conversation extraction, scrubbing, and transfer
  harness/                # 12-harness registry, ResumeSpec, arg stripping, ID capture
  launcher/
    launcher.go           # Full launch flow (sessionhost vs direct exec, sandbox, scrub)
    sandbox_resolve.go    # Capability + sandbox step shared by launch, which, status and doctor
    status_snapshot.go    # Secret-free status.Snapshot builder (status, which, Launch HUD, modal)
    doctor_eval.go        # Canonical EvaluateDoctor engine (doctor, config Health & Sync, modal)
    launch_hud.go         # Inline pre-spawn Launch HUD runner before Generation 1
    launch_preview.go     # Zero-SOPS read-only BuildLaunchPreview snapshot builder
    sessionhost_prepare.go # Per-generation policy/env/ExtraFiles preparation for restarts
    dashboard_runner.go   # Bridges modal Shift+O / HotkeyConfig to Manual Settings dashboard & query deps
    readonly_spawner.go   # Profile-faithful ReadOnlyQuery sandboxed spawner for headless queries
    modal_runner.go       # Quick Menu request wiring, disk config snapshot diffing, trust rollback
    secret_cache.go       # In-memory session secret cache across sessionhost hot restarts
    rtk.go                # rtk session env and the profile dir created at launch
    runtime.go            # Ephemeral runtime dir management
  mux/                    # 6-multiplexer pane discovery, targeting, native integrations
  osc/                    # OSC 7577 / OSC 7501 parser, formatter, HMAC signer, streaming tap
  provision/              # Declarative plugins, MCP servers, hooks, DirectoryGranter
  rtk/
    rtk.go                # rtk's data dir, per-profile dir (<data>/profiles/<profile>), symlink check, session env
    report.go             # aide rtk gain: sums rtk gain --format json per profile DB; never reads rtk's SQLite
  sandbox/
    sandbox.go            # Sandbox interface, ApplyResult.Close(), RemapArgvFDs, WriteDenied
    darwin.go             # macOS Seatbelt profile generation
    linux.go              # Linux Landlock + seccomp + bwrap (/run narrowing, memfds)
    policy.go             # Policy resolution from config
  secrets/
    clientui.go           # ClientUI SOPS keyservice encryption/decryption (DD-4)
    sops.go               # Flat secrets YAML parsing & path resolution
    manager.go            # Secrets lifecycle (create, edit, set/delete keys)
    rotate.go             # Age recipient rotation (RotateKeysWithUI)
    age.go                # Age key discovery
  session/                # SessionState (sessions/<uuid>.json), GC, --resume, ChangeSet
  sessionctl/             # ctl/<pid>/{meta.json,api.sock}, peer-PID ancestry, ui-bridge.key HMAC
  sessionhost/            # Pass-through PTY + shadow libghostty-vt supervisor
  status/                 # Secret-free status.Snapshot types shared across CLI, HUD, and modal
  transcript/             # Unified symlink-safe transcript reader, secret scrubber, local Gear 0 search
  trust/
    trust.go              # Content-addressed trust store (canonical parent path)
    approvalstore.go      # Content-addressed file-backed approval store (trust, deny, and consent persistence)
    hash.go               # Version-tagged, length-prefixed SHA-256 HashBuilder (trust, consent, changeset)
  tui/                    # Shared BubbleTea v2 primitives, DirInput SuggestionSource, Theme
    modal/                # Mid-session 6-tab Quick Menu (Ctrl+] / Ctrl+B m, 1 Ask · 2 Switch · 3..6, Shift+O settings)
    dashboard/            # Chat-first config assistant (RouteProfileChat) + 9-route Manual Settings SPA
    permchat/             # Browse-first split-pane Ask / Config Assistant chat & grant review TUI
    convsearch/           # Unified Launchpad & Switch TUI (bare aide, aide resume, Ctrl+] 2 Switch)
    statusview/           # Shared status summary & Posture & Live view renderer
    doctorview/           # Shared Health & Doctor findings list & fix view
    launchhud/            # Inline (AltScreen = false) pre-spawn Launch HUD model
    usageview/            # Shared 4-view usage dashboard & pure-Go chart renderers
    yubikey/              # Shared in-TUI YubiKey / age-plugin PIN & touch modal/runner
  ui/
    banner.go             # Credential summary, icon sanitization & provenance tags
    gateway_view.go       # Per-harness gateway summary & source labels
    types.go              # Shared BannerData & JSON output structs
  usage/
    usage.go              # Backend env/profile scoping and passthrough runner (ccusage)
    report.go             # Canonical Report parser & single-pass ccusage --sections + blocks fetcher
    cache.go              # 0700/0600 snapshot store, SHA-256 ConfigFingerprint, orphan pruning
    session_meta.go       # Bounded, symlink/FIFO-safe local Claude/Pi/Codex folder & title enrichment
    refresh.go            # refresh.lock coordination, LoadCachedOrRefresh, sessionhost loop, worker spawner
pkg/conversation/
    conversation.go       # Domain types, Store, WorkspaceFilter, Provider/ListProvider/MetaProvider interfaces
    catalog.go            # Immutable Catalog, DefaultCatalog(), concurrent List fan-out, ReadTurns, LookupMeta
    jsonl.go              # openStoreRoot non-symlink root opener, O_NONBLOCK|O_NOFOLLOW files, depth-1 peekRecordKind, fwd/bwd scanners
    sqlite.go             # Root-confined RFC-3986 read-only modernc.org/sqlite opener (immutable=1 fallback)
    clean.go              # cleanTurnText wrapper unwrapping, CleanSnippet/Sanitize*, IsValidSessionID, ghost/ping rules
    scrub.go              # ScrubText credential regex and longest-first ExactSecrets redactor
    score.go              # Score and Filter lexical + 1-edit typo ranker
    provider_*.go         # Self-contained adapters (claude, agy, opencode, pi, omp, codex, gemini, aider)
pkg/seatbelt/
    profile.go            # Profile builder (composable modules)
    module.go             # Module/Guard interfaces
    context.go            # Runtime context for modules
    rule.go               # Seatbelt rule types
  guards/
    registry.go           # 15 built-in guards registry
    guard_base.go         # (deny default), (version 1)
    guard_system_runtime.go  # ~120 OS rules
    guard_network.go      # Network modes + port filtering
    guard_aide_control.go # Non-unguardable protection for aide state/config/.aide.yaml
    guard_filesystem.go   # Project rw, home ro, user denies
    guard_keychain.go     # macOS Keychain access
    guard_node_toolchain.go  # npm/yarn/pnpm paths
    guard_nix_toolchain.go   # Nix store paths
    guard_git_integration.go # Git config, SSH config
    guard_project_secrets.go # .env, .git/hooks protection
    guard_dev_credentials.go # Dev credential files
    guard_aide_secrets.go    # aide secrets directory
    guard_multiplexer.go  # Isolates Rex, Herdr, tmux, WezTerm, Zellij, Kitty
    guard_ssh.go          # Opt-in SSH guard
    guard_nix.go          # Opt-in Nix guard (daemon socket, XDG config, APFS ancestors)
  agents/                 # Per-agent config path modules
scripts/
  build-libghostty-vt.sh  # Zig 0.17.1 static libghostty-vt cross-build script
flake.nix                 # Offline-reproducible libghostty-vt derivation & devShell
.goreleaser.yml           # CGO_ENABLED=1 + Zig musl/macOS release matrix (macos-15)
```

## Dependencies

- `filippo.io/age` for age encryption/decryption primitives
- `charm.land/bubbletea/v2`, `charm.land/bubbles/v2`, `charm.land/lipgloss/v2`, `github.com/charmbracelet/colorprofile`, `github.com/lrstanley/bubblezone/v2` for the modal and standalone TUI (`tui.PropertySheet` replaces `huh`)
- `github.com/creack/pty` for pass-through PTY supervision in `sessionhost`
- `github.com/getsops/sops/v3` for in-process secret decryption
- `github.com/gobwas/glob` for glob matching
- `github.com/landlock-lsm/go-landlock` for Linux Landlock sandboxing
- `github.com/spf13/cobra` for CLI framework
- `go.mitchellh.com/libghostty` linked statically against `libghostty-vt.a` (`CGO_ENABLED=1`, built via Zig `0.17.1` and `scripts/build-libghostty-vt.sh`; `flake.nix` provides an offline derivation; `.goreleaser.yml` builds on `macos-15` using Xcode SDK for macOS and `zig cc` musl for Linux)
- `gopkg.in/yaml.v3` for YAML parsing
- `modernc.org/sqlite` for pure-Go read-only SQLite access inside `pkg/conversation` (`conversation_summaries.db`, `opencode.db`, `history.db`, `state_*.sqlite`)
- Shells out to `sandbox-exec` on macOS for Seatbelt sandboxing
- Shells out to `bwrap` on Linux as Landlock fallback (optional)

## Design Decisions

Decisions made during UX study (March 2026), with rationale preserved for
future reference.

### Sandbox Decisions

### DD-14: Sandboxing - OS-Native, On by Default
**Decision:** Sandbox agents using OS-native mechanisms (sandbox-exec on macOS,
Landlock on Linux, bwrap as fallback). Sandboxing is ON by default with sensible
defaults. Users customize or opt out, not opt in.
**Why:** Approval fatigue is the #1 barrier to agentic development. Users pressing
"yes" repeatedly will eventually approve something dangerous. Pre-defining the
security boundary in config eliminates per-action prompts entirely. Anthropic's
research showed 84% reduction in permission prompts with sandboxing.
**Alternatives considered:** Docker (too heavy, requires daemon), seccomp-only
(syscall-level, too low for our needs), no sandboxing (defeats the purpose of
autonomous agents).
**Platform strategy:** Landlock is preferred on Linux (native Go library, no
external binary, self-sandboxing). sandbox-exec on macOS (deprecated but
functional, used by Anthropic and agent-safehouse). bwrap as Linux fallback
for older kernels without Landlock support.

### DD-15: Default Sandbox Policy - Guards-Based
**Decision:** Default policy activates 9 always guards (`base`, `system-runtime`,
`network`, `aide-control`, `filesystem`, `git-integration`, `keychain`,
`node-toolchain`, `nix-toolchain`) plus 4 default guards (`project-secrets`,
`dev-credentials`, `aide-secrets`, `multiplexer`), with 2 opt-in guards (`ssh`, `nix`)
for a total of 15 built-in guards. Network defaults to outbound.
Subprocesses allowed.
**Why:** The original DD-15 described path-based defaults (writable/readable/denied
lists). The guard system replaced this with composable modules that each own
their resource's security. Guards are easier to reason about, test independently,
and extend.
**Replaces:** Original DD-15 which listed explicit path defaults.

### DD-22: Agent Config Dir Resolver
**Decision:** Each agent has a config dir resolver - a function that reads agent-specific env vars (`CLAUDE_CONFIG_DIR`, `CODEX_HOME`, etc.) and adds the appropriate directories to the sandbox writable list. New agents only need a resolver function and a registry entry.
**Why:** Hardcoding agent config paths in the sandbox policy doesn't scale as new agents are added and breaks when users customize agent config locations via env vars. The resolver makes the sandbox self-configuring based on the actual runtime environment.

### DD-23: Path Validation at Launch
**Decision:** User-specified sandbox paths (`writable_extra`, `denied_extra`, etc.) are validated at launch time. Non-existent literal paths are skipped with a warning shown in the startup banner. Glob patterns pass through without validation.
**Why:** Silently including non-existent paths wastes sandbox policy space and confuses users debugging sandbox issues. Skipping with a warning is better than a hard failure - the rest of the config is still valid and the agent can still launch.

### DD-26: Deny-Wins Semantics
**Decision:** All guard design uses allow-broad + deny-narrow pattern.
**Why:** macOS Seatbelt: deny always wins over allow at the same specificity
level. A `(deny file-read-data (subpath ~/.ssh))` cannot be overridden by
`(allow file-read* (literal ~/.ssh/known_hosts))`. Discovered empirically on
macOS 26.4 (2026-03-24). This forces the allow-broad + deny-narrow pattern
throughout all guard implementations.
**Alternatives considered:** deny-broad + allow-narrow (broken by Seatbelt
semantics), separate deny/allow evaluation phases (not supported by Seatbelt).

### DD-27: (allow default) Paradox
**Decision:** Use `(deny default)` + ~120 granular allow rules as the
Seatbelt baseline, not `(allow default)` with targeted denies.
**Why:** `(allow default)` with targeted denies hangs Claude Code's `-p` flag
and TUI mode, despite working for `--version`. Root cause is sandbox-exec
infrastructure, not Seatbelt rule logic. The `(deny default)` approach from
agent-safehouse works reliably across all agent modes.
**Alternatives considered:** `(allow default)` (hangs agents), no sandbox
(defeats purpose).

### DD-28: Everything Is a Guard
**Decision:** Guards are the single system for all sandbox access decisions.
Each guard produces the complete set of rules - both deny and allow - for
the resources it manages. Three types (always/default/opt-in) determine
configurability.
**Why:** Replaced a split system where some rules came from seatbelt modules
and others from policy fields. Unifying into guards makes the system easier
to reason about, test, and extend. Each guard owns its resource completely.
**Alternatives considered:** Separate module + policy systems (harder to
reason about, rules from two sources could conflict).

### DD-29: Capabilities as Abstraction Layer
**Decision:** Capabilities resolve to the same sandbox fields (writable,
readable, denied, env_allow) that existed before. They are an abstraction
on top of guards, not a replacement.
**Why:** Users should not need to understand guards, seatbelt rules, or
sandbox internals. Capabilities translate task intent into security policy.
All new config fields use `omitempty` - existing configs parse identically,
no migration needed.
**Alternatives considered:** Replacing guards entirely (breaks power users
who need fine-grained control), capability-only system (insufficient
granularity for complex policies).

### DD-30: Never-Allow Hard Ceiling
**Decision:** `never_allow` paths are appended to the deny list after all
capability and sandbox resolution. No capability can override them.
**Why:** Some paths should never be accessible regardless of configuration.
Since Seatbelt uses deny-wins semantics, appending these paths last
guarantees they are always blocked. All paths are symlink-resolved before
profile generation. Contract tested.
**Alternatives considered:** Per-capability deny-only (no global override),
validation-time blocking (doesn't prevent runtime composition from
accidentally granting access).

### DD-31: No Mid-Session Self-Escalation (Human-Confirmed Hot Restart Only)
**Decision:** Capabilities and sandbox rules are resolved per child process
generation and baked into an immutable OS sandbox profile. The running
agent can never request or apply additional permissions mid-session.
Interactive `sessionhost` runs support changing permissions only via a
human-confirmed hot restart (`Ctrl+]` modal or `aide session apply` /
`--restart` with `ui-bridge.key` HMAC proof), which validates policy and
secrets first, tears down the running child, closes prior `memfd`s, and
spawns a fresh sandboxed child via `aide --resume`.
**Why:** Prevents prompt injection attacks from escalating sandbox
permissions while removing the friction of losing session context on a
denied path. Kernel peer-PID ancestry rejection (`403`) plus separate-TTY
or `ui-bridge.key` HMAC confirmation ensures the agent and its descendants
cannot trigger restarts autonomously.
**Alternatives considered:** Dynamic in-place permission grants (impossible
under Seatbelt/Landlock static profiles), agent-requested capability
prompts (social engineering attack surface).

### Secrets & Portability Decisions

### DD-4: Sops as Go Library, Not CLI
**Decision:** Use `github.com/getsops/sops/v3` (`stores/yaml` + a custom
`keyservice.KeyServiceServer` embedding `keyservice.Server` in
`internal/secrets/clientui.go`) for multi-backend KMS/Vault/PGP/age/YubiKey
decryption without `sops/v3/decrypt` or process-wide `os.Setenv`.
**Why:** Removes `sops` binary as a runtime dependency while routing age-plugin
prompts through `filippo.io/age/plugin.ClientUI` instead of `/dev/tty` or
global environment mutation, preserving full SOPS KMS/Vault/PGP/age support.
`sops` CLI is still useful for encrypting secrets but not needed at runtime.
**Alternatives considered:** Shelling out to `sops exec-env` (adds runtime dep),
or `sops/v3/decrypt` with `SOPS_AGE_KEY` env mutation (racy, blocks `/dev/tty`).

### DD-6: Single XDG Directory (No Config/Data Split)
**Decision:** Keep everything under `$XDG_CONFIG_HOME/aide/` - config.yaml AND
secrets/*.enc.yaml in the same directory.
**Why:** Splitting config and secrets across XDG_CONFIG_HOME and XDG_DATA_HOME
breaks reproducibility. Users need to manage two directories to git-track their
setup. With a single directory: `cd ~/.config/aide && git init` gives full
version control. Encrypted secrets are safe to commit.
**Trade-off:** Technically XDG spec says data goes in XDG_DATA_HOME. We prioritize
practical reproducibility over spec pedantry.

### DD-10: Ephemeral Runtime Security
**Decision:** All decrypted material dies with the process. Generated configs
with secrets go to `$XDG_RUNTIME_DIR/aide-<pid>/` (tmpfs, mode 0700) with
signal handler cleanup. Secret-free macOS Seatbelt profiles (`sandbox-*.sb`)
go to `$XDG_STATE_HOME/aide/runtime/aide-<pid>/` (mode 0700, file 0600) so
macOS temp-dir reaping cannot delete them during long-lived `sessionhost`
runs, while `aide-control` blocks sandboxed agents from reading or tampering
with them.
**Why:** sops-style security model. API keys and MCP server tokens in generated
config files must not persist on disk. tmpfs ensures cleanup even on crash.
Signal handlers cover normal termination; `EnsureRuntimeDir` verifies
non-symlink `0700` ownership and refreshes mtime before every hot-restart
generation, and dual-root `CleanStale()` on next launch covers the SIGKILL
edge case across both roots.

### DD-11: Optional Secrets (Gradual Adoption)
**Decision:** `secret` is optional. Env values without `{{ }}` syntax
pass through as literals.
**Why:** Not everyone needs sops. Users with API keys already in their shell
env (direnv, .envrc, exports) should be able to use aide without setting up
age keys. This supports zero-config and gradual adoption - start with passthrough,
add encryption later.

### DD-13: Age Key - Support Both YubiKey and Key File
**Decision:** Try YubiKey first, then env var, then key file.
**Why:** Planning to open-source. YubiKey is most secure (hardware-bound) but
not everyone has one. Key files work for CI/Docker. `SOPS_AGE_KEY` env var
works for ephemeral environments. Supporting all three maximizes adoption.

### DD-17: Environment Inheritance - Inherit All + Clean Env Flag
**Decision:** Default: agent inherits ALL current shell env vars, aide adds/overrides
specific vars. `--clean-env` flag or `sandbox.clean_env: true` in config starts
the agent with only aide-injected env vars.
**Why:** Inherit-all is most compatible (PATH, SHELL, TERM, etc. all work).
Clean env is available for high-security contexts where env var leakage is a concern.
Config sets per-context default, flag overrides at runtime.

### Context & Agent Decisions

### DD-5: Env/Secrets on Context, Not Agent
**Decision:** Agents are just binary definitions. All env vars, secrets, and
MCP selection live on the context.
**Why:** Same `claude` binary can be used with personal API key OR work Bedrock
credentials. Agent-level env templates were misleading - they looked like they
hardcoded one key but actually varied by context's secret. Moving env to
context makes the data flow explicit.
**UX issue surfaced:** Work context uses `CLAUDE_CODE_USE_BEDROCK`, not
`ANTHROPIC_API_KEY`. Agent-level env would force defining keys not all contexts need.

### DD-7: Built-in Default Profile (Supersedes Zero-Config Passthrough)
**Decision:** Synthesize the built-in `default` profile when `profiles/default.yaml` is absent and run every launch through the full launcher pipeline (sandbox, credential scrub, trust gate). `default` is always unisolated (`~/.claude`, `~/.codex`, etc.).
**Why:** Zero-config launches now get the same OS-native sandboxing and credential scrubbing as configured launches while still working out of the box with existing native agent logins.

### DD-12: Split Modular Config Format & Fail-Closed v4 Validation (Supersedes Flat Root Config)
**Decision:** `v4.0.0` sunsets legacy flat root `config.yaml` (`agent:`, `secret:`, `env:`) and monolithic `contexts:`/`default_context:` schemas behind fail-closed `checkAllowedKeys` validation (`validCoreConfigKeys`: `default_profile`, `agents`, `preferences`, `mux`, `statusline`, `usage`). Each profile under `profiles/<name>.yaml` uses a flat schema (`agent:`, `env:`, `secret:`, etc. without an outer `profiles:` wrapper), and zero-config launches use the synthesized built-in `default` profile (`DD-7`).
**Why:** Removing multi-era `v1`–`v3` converters eliminates ~8,000 LOC of migration shims while preventing unmigrated configs from silently unmarshaling into an empty config and launching an unsandboxed `default` profile.

### DD-16: Forward All Remaining CLI Args to Agent
**Decision:** Everything after aide's own flags is forwarded to the agent binary.
e.g., `aide --profile work -- --model opus -p "fix bug"` becomes `claude --model opus -p "fix bug"`.
**Why:** aide is a transparent wrapper. Users should interact with agents normally
and aide just ensures the right env/profile. No `--` separator required before agent flags in simple invocations — aide consumes its known flags and passes the rest (or `--` explicitly ends aide flag parsing).

### DD-18: Project Root = Git Root
**Decision:** Walk up from cwd to find `.git/`. That directory is the project root.
Falls back to cwd if not a git repo.
**Why:** Most projects are git repos. This determines `.aide.yaml` lookup path,
sandbox writable paths, and `{{ .project_root }}` template variable.
**Behavior:** `git rev-parse --show-toplevel` or manual walk-up.

### DD-24: Default Profile Fallback
**Decision:** `default_profile` defaults to `"default"` when unset. Creating custom profiles via `aide profile create` or `aide profile bind` leaves `default` as the fallback unless changed with `aide profile set-default`.
**Why:** Preserves the unisolated `default` profile as the global fallback when no match rules apply, rather than hijacking unmatched directories into a newly created custom profile.

### DD-32: Trust Gate for .aide.yaml
**Decision:** `.aide.yaml` project overrides are untrusted by default.
Trust uses content-addressed SHA-256 hashing (direnv model). Deny is
path-based (not content-based).
**Why:** A cloned repo can add capabilities, unguard guards, add writable
paths, and set MCP servers. Without trust gating, any repo can modify your
sandbox policy. Path-based deny prevents cycling file contents to escape a
deny. Auto-re-trust on aide-initiated changes is guarded by
pre-modification hash check to prevent silent re-trust after external
tampering.
**Alternatives considered:** Always trust (insecure), always prompt
(annoying), git-signature-based trust (too complex, not all repos are
signed).

### DD-33: Linux Sandbox Architecture - Landlock + seccomp + bwrap fallback
**Decision:** The Linux backend layers three kernel-side mechanisms,
selected per launch by `internal/sandbox/tier_linux.go::ComputeIsolationTier`:
- **Landlock LSM** (ABI v5+) as primary filesystem access control -
  deny-default, inode-tree, per-subtree writable/readable rules with
  `FS_REFER` for safe cross-directory renames (cargo, npm pack, atomic-
  write-via-rename).
- **seccomp BPF + PID namespace** for subprocess containment when
  `AllowSubprocess=false`. Filter denies `clone`/`fork`/`vfork` and
  returns `ENOSYS` for `clone3` so glibc fallback paths cannot sneak
  through.
- **bwrap path-mount namespaces** as fallback for kernels without
  Landlock ABI v5. Banner reports `sandbox: degraded` so the user
  knows; aide does not launch without isolation just because the
  kernel is old.
- **memfd-inherited policy** via `memfd_create` + fd inheritance:
  policy bytes (including decrypted SOPS-secret env values) never
  reach the filesystem, so a SIGKILL before cleanup cannot strand
  plaintext on disk. `Sandbox.Apply` returns closeable per-generation
  `ApplyResult.ExtraFiles` handles (`ApplyResult.Close()`) instead of a
  package-level slice, so `sessionhost` hot restarts close prior
  generation `memfd`s immediately after child start.
- **Narrowed `/run` and `WriteDenied` separation:** `linuxSystemWritable`
  excludes blanket `/run` (allowing `/dev`, `/dev/pts`, `/dev/shm`
  writable and `/run/systemd/resolve` read-only) so `/run/user/<uid>/`
  multiplexer and session sockets are not exposed by default.
  `WriteDenied` paths (`.aide.yaml`, `~/.config/aide`,
  `~/.local/share/aide`) are mounted `--ro-bind-try` under `bwrap` with
  strict agent-vouched writable descendants (e.g. `~/.config/aide/claude`)
  re-bound afterward, and absent `.aide.yaml` files never create
  placeholder files on the host (new `.aide.yaml` files are caught by
  `internal/trust` SHA-256 verification before launch or restart).
**Why:** Reaches parity with DD-14 / DD-28's macOS Seatbelt + guards
model without requiring root or a custom kernel module. The discovery
→ serialise → re-exec → apply pipeline mirrors the macOS pattern (guards
discover, Seatbelt emits); on Linux, guards discover, Landlock or bwrap
emits.
**Alternatives considered:** bwrap-only (no inode-tree granularity);
seccomp-only (syscall-level only, no FS allow-list); file-based policy
passing (rejected - leaks SOPS secret bytes on SIGKILL); fail-open when
Landlock unavailable (rejected - silently runs unsandboxed).
**Threat model:** `docs/superpowers/specs/2026-06-07-linux-sandbox-threat-model.md`
**Implements:** `docs/superpowers/specs/2026-03-24-linux-sandbox-parity-epic.md`

### UX & CLI Decisions

### DD-1: CLI Framework - Cobra
**Decision:** Use `github.com/spf13/cobra` for CLI.
**Why:** Subcommands (`which`, `init`, `config`, `secrets`, `profile`, `agents`) map naturally.
Built-in help generation. Most popular Go CLI framework.
**Alternatives considered:** urfave/cli (lighter but less ecosystem), stdlib flag
(too manual for this many subcommands).

### DD-2: Template Engine - Go text/template
**Decision:** Use Go's `text/template` for `{{ .secrets.xxx }}` resolution.
**Why:** Native to Go, zero dependency. Config values are template strings
resolved against a secrets map at launch time.
**Alternatives considered:** Simple string replace (less flexible), envsubst-style
`$VAR` syntax (different from established config patterns).

### DD-3: XDG Resolution - Fail-Closed Stdlib XDG/Home Resolution
**Decision:** Resolve `$XDG_CONFIG_HOME` and `~/.config` directly with the Go
standard library (`os`, `os/user`, `path/filepath`), failing closed when no
absolute base directory can be determined, rather than using `github.com/adrg/xdg`.
**Why:** `adrg/xdg` defaults to `~/Library/Application Support` on macOS, whereas
CLI tools conventionally use `~/.config` on all platforms, so `aide` already
bypassed it. Replacing it with fail-closed stdlib lookup (`$XDG_CONFIG_HOME` if
absolute -> `os.UserHomeDir()` -> absolute `$HOME` -> `user.Current().HomeDir`
-> `""` / explicit error) removes an unnecessary direct dependency and prevents
relative-path fallbacks into CWD.
**Alternatives considered:** Retaining `github.com/adrg/xdg` as a fallback when
`os.UserHomeDir()` fails; rejected because `adrg/xdg` caches process-start env
and falls back to non-`~/.config` OS directories.

### DD-8: MCP Aggregator Support (Superseded / Retired)
**Status:** Superseded and retired. The dead `config.MCPAggregator` type has
been removed; MCP servers are provisioned directly via per-harness native
configs and `skillshare`.
**Original Decision:** Support MCP aggregators (like 1mcp) as a first-class concept,
generating aggregator config or falling back to native per-agent MCP config.

### DD-9: MCP Servers Need Secrets
**Decision:** MCP server definitions support env vars with template syntax,
resolved against the context's secrets.
**Why:** Many MCP servers need credentials (context7 tokens, serena licenses).
Without this, users would need to set these separately, defeating the purpose
of unified context management.

### DD-19: Verbose Flag for Debug Output
**Decision:** `-v/--verbose` flag shows context resolution steps, matched rules,
secrets file path (not contents), sandbox policy, env var names (redacted values).
**Why:** Users need to debug "why did aide pick work context?" without guessing.
`aide which` shows the result; `-v` shows the process.

### DD-20: Strict Config Validation + aide validate Command
**Decision:** Fail on structural errors (missing agent binary, bad YAML, broken
references). Add `aide validate` command to check config without launching. Validation
also runs on every launch. Errors must be easy to understand with fix suggestions.
**Why:** Typos in context names or agent references should fail loudly, not silently
do nothing. `aide validate` catches issues before you're in the middle of work.

### DD-21: Shell Completions via Cobra
**Decision:** Use cobra's built-in completion generation for bash, zsh, fish.
Complete context names, agent names, secrets file names.
**Why:** Minimal effort (cobra generates them), big UX improvement for daily use.

### DD-25: Preferences System
**Decision:** Global display and behavior settings live in a `preferences:` block at config top level. Controls: `show_info` (`"always" | "warnings" | "off"`, default `"always"`, backward-compatible with legacy YAML/JSON booleans `true`/`false`), `launchpad_layout` (`"centered" | "inline" | "fullscreen"`, default `"centered"`), `info_style` (compact|boxed|clean), `info_detail` (normal|detailed), `yolo` (bool), `prompt_gateway` (bool), `prefix` (string, default `"ctrl+b"`, double-press passthrough, automatically disabled under `$TMUX` unless explicitly configured), `bindings` (`menu: "m"`, `capabilities: "c"`, `sandbox: "s"`, `gateway: "g"`, `harness: "h"`, `diagnostics: "d"`, `info: "i"`, `reload: "r"`, `config: "u"`), `tui_key` (string, default `"ctrl+]"`), `reload_key` (string, default `"ctrl+\\"`), and `harness_switch` (`transfer` | `fresh`, default `"transfer"`). Project-level `.aide.yaml` can override field-by-field.
**Why:** Startup HUD triggers, prompt gateway indicators, and mid-session leader/hotkey bindings are user preferences that shouldn't be buried in context config or require CLI flags. Keeping them in `preferences:` separates personal UX from profile/agent config and supports per-project overrides.

### DD-34: Pass-Through PTY + Shadow `libghostty-vt` Supervisor (`sessionhost`)
**Decision:** Interactive TTY launches run `aide` as a lightweight pass-through PTY (`creack/pty`) + shadow `libghostty-vt` (`go.mitchellh.com/libghostty`) supervisor (`internal/sessionhost`) statically linked via `CGO_ENABLED=1` and Zig `0.17.1`, while non-interactive, management, and `--no-session-host` runs stay on direct `syscall.Exec`.
**Why:** Gives aide a true terminal screen buffer to dim and restore losslessly (`FormatterFormatVT`) across modal open/close and clean hot restarts without building a terminal multiplexer inside `aide`. Serializing all `libghostty.Terminal` calls behind a single leaf mutex avoids C-state data races.

### DD-35: Universal 12-Harness Resume & Secretless Session State
**Decision:** Store session metadata and mutable overrides in `$XDG_STATE_HOME/aide/sessions/<uuid>.json` (`0600` in `0700` dir, bounded 20/project, 30d TTL) with zero plaintext secrets (`session_secret_refs` only), paired with per-harness `ResumeSpec` across all 12 launchable harnesses, `aide hook session-track`, and `aide --resume [<id>]`.
**Why:** Enables both human-initiated resume and clean mid-session hot restarts across every supported harness without persisting decrypted credentials on disk.

### DD-36: `OSC 7577` / `OSC 7501` Signaling & `OSC7577_TOKEN` Pinning
**Decision:** Capture outer `OSC7577_TOKEN`, strip it unconditionally from children (`envscrub` pinned protocol secret, forbidden in `credentials:`), inject a fresh 32-byte `innerToken` per run, filter/verify child `OSC 7577` bytes via a streaming tap, emit outer `OSC 7577` (`clear=1` only on normal user exit), and emit `OSC 7501` (`state=blocked`/`clear`) for staged changes.
**Why:** Lets host terminal multiplexers track live aide session state and blocked-permission notifications without trusting the sandboxed child to forge outer multiplexer tokens.

### DD-37: `aide-control` Always-Guard, `multiplexer` Default Guard & 6 Mux Capabilities
**Decision:** Enforce non-unguardable `aide-control` over aide state/config/trust/`.aide.yaml`, enforce default `multiplexer` + `envscrub` isolation across Rex, Herdr, tmux, WezTerm, Zellij, and Kitty, and provide 6 explicit opt-in mux capabilities (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`) with `bivouac` reconciliation (`~/.local/state/herdr/client`) and out-of-sandbox warnings.
**Why:** Prevents a sandboxed agent from mutating `aide` control files, reading `ui-bridge.key`, or injecting keystrokes into parent multiplexer panes unless the user explicitly opts in.

### DD-38: Daemonless Per-Instance Control API & Confirmation Proof (`sessionctl`)
**Decision:** Expose per-instance `$XDG_STATE_HOME/aide/ctl/<pid>/{meta.json,api.sock}` (`0600`) with OS peer-PID ancestry rejection (`LOCAL_PEERPID`/`SO_PEERCRED` returning `403` for `aidePID` and descendants even with `sandbox: false`) and `HMAC-SHA256(ui-bridge.key, "<aidePID>:<changeSetHash>")` confirmation on `POST /v1/apply` (non-TTY / same-TTY without `--ui-bridge-stdin` exits `78`).
**Why:** Eliminates background daemons and socket-spoofing / self-restart attacks while allowing external panes, scripts, and multiplexer keybindings to inspect, stage, and human-confirm restarts.

### DD-39: 6-Multiplexer Pane Discovery & Native Integrations (`internal/mux`)
**Decision:** Record all 6 multiplexer pane IDs in `meta.json`, resolve targets with precedence `--pid > --rex-block > --pane > --cwd`, and provide `aide mux <name> <install|remove|status>` across Rex, Herdr, tmux, WezTerm, Zellij, and Kitty, configured via top-level `mux.<name>` (`enabled`, `resume`, `actions`, `prefix`, `keys`) with zero keybindings bound by default and `<prefix>><key>` sub-table joining.
**Why:** Gives users consistent pane targeting and conflict-free one-command keybinding/bridge installation regardless of which terminal multiplexer they run.

### DD-40: Shared BubbleTea TUI (`modal/` + `dashboard/` + `statusview/` + `doctorview/` + `launchhud/` + `usageview/` + `yubikey/`)
**Decision:** Share BubbleTea/Bubbles/Lipgloss v2 primitives (`internal/tui`, including `tui.PropertySheet` and `tui.DirInput` backed by bounded `SuggestionSource` implementations `HostEnvKeySource` for key-only host env suggestions and `PathSegmentSource` for filesystem segments) across the 5-tab Mid-Session Quick Menu (`internal/tui/modal`), the 9-route SPA Config & Setup Dashboard (`internal/tui/dashboard` via `aide config`, `aide config setup`, `aide init --ui`, and modal `O`), the shared Status & Doctor views (`internal/tui/statusview` and `internal/tui/doctorview`), the inline Pre-Spawn Launch HUD (`internal/tui/launchhud`), the Shared 4-View Usage Dashboard (`internal/tui/usageview` embedded by TTY `aide usage`, SPA `Usage & Cost`, and Quick Menu `Usage`), and the universal hardware-key layer (`internal/tui/yubikey`), honoring `NO_COLOR`, `colorprofile.Env`, and standard terminal-palette `lipgloss.ANSIColor` indices without sending terminal OSC 11 stdin queries. Inside `dashboard/`, 9 sidebar routes split cleanly into `PROFILE (<active>)` (`Overview`, `General & Auto-Switch`, `Tools & Integrations`, `AI Providers & Keys`, `Access & Isolation`), `ALL PROFILES` (`Always Blocked`, `Isolation Presets`), and `SYSTEM` (`Health & Sync`, `Usage & Cost`), driven with mux-safe single-key shortcuts (`p` switcher, `:` palette, `w` Review & Save, `/` filter, `Tab`/`h`/`l` focus, `j`/`k` move, `[`/`]` sub-tabs/categories, `c`/`e`/`R` full-canvas capability drill-down editing and reset in `Tools & Integrations`, `a`/`A` allow RO/RW, `x` block, `e` inline edit, `Space` permission toggle, `d` remove, `u` undo, and `C` clean-env default in `Access & Isolation` & `Isolation Presets`, `a` block folder, `v` block variable, `e` inline edit, `d` remove, and `u` undo in `Always Blocked`, `Esc` strict unwind, and `b` collapsible drawer under 88 columns) plus a 3-step `First-Run Setup` modal and `SandboxPolicy.EnvAllow`/`EnvDeny` (`PREFIX_*` wildcards, trailing `/**` subtree rules). All SPA edits stage in `configStage` and commit atomically on `w` (pinned privilege-widening and secret-key warnings, external-edit conflict checks, two-phase rollback-safe write), while the aligned 5-tab Quick Menu (`1:Tools & Folders`, `2:Agent & Provider`, `3:Usage`, `4:Sessions`, `5:Status` (`Status & Health`), superseded by the 6-tab semantic-ID order in DD-49) adapts across `40×12`, `80×24`, `120×34`, and `180×45` breakpoints with `SIGWINCH` reflow, uses `capability.IsHighAccess` `[High Access]` risk badges, confirmation `Security Notice` banners, explicit per-grant scope labels (`this session only`, `.aide.yaml`, `profile`), and expanded `ConfigChanged` disk-snapshot detection on return from `O`. All interactive secret decryption, loading, recipient rotation, and editing (`secrets.PrepareKeysWithUI`, `DecryptSecretsWithUI`, `LoadSecretsMapWithUI`, `RotateKeysWithUI`, single-pass `EditSession`) route plugin PIN/touch prompts into `internal/tui/yubikey` (with an embedded `yubikey.Modal` inside the Quick Menu that pauses `ValidateTimeout`, fail-fast `NonTTYClientUI` on headless paths, and `secret_cache.go` across restarts).
**Why:** Avoids multiplexer `Ctrl+*` prefix collisions, `huh` form-lifecycle quirks, terminal OSC query interference inside `sessionhost`, secret-value exposure in env pickers, and `/dev/tty`-blocking external pinentry prompts across CLI, dashboard, and mid-session restarts.

### DD-41: Built-In Cross-Harness Conversation Transfer (`internal/handoff`)
**Decision:** Carry active conversations across mid-session harness switches via a minimal leaf package (`internal/handoff`, importing only `internal/harness` + stdlib) invoked post-exit through `sessionhost.Config.PrepareSwitch`. Extract turns from each source harness's last native compaction boundary (or pre-kill `shadowVT` viewport fallback) via `os.OpenRoot` + `O_NONBLOCK` + `fstat` regular-file checks, omit raw tool-output blobs, scrub regex credential patterns and memory-only `GenerationSpec.SecretValues`, fence prose in `<prior_conversation>`, cap at 160 KiB, write exclusively via `os.CreateTemp($AIDE_RUNTIME_DIR, "handoff-*.md")` (`0600`), keep multi-hop prior context strictly in host memory, and deliver via verified transient `harness.Descriptor.HandoffArgs` (degrading non-fatally to the pre-validated fresh `NextSpec` on any error or `ExtraDenied` block).
**Why:** Avoids custom compaction heuristics and fragile in-tree native session writers while working across all 12 launchable harnesses with zero external dependencies, uniform `DD-10` secret scrubbing, and tamper-proof symlink/FIFO isolation.

### DD-42: Daemonless Usage Snapshot Cache & Single-Lock Refresh Coordination (`internal/usage`)
**Decision:** Persist per-scope `ccusage` reports under `$XDG_STATE_HOME/aide/usage/snapshots/{all.json,profile-<sha256[:16]>.json}` (`0700`/`0600`, `fsutil.AtomicWrite`, symlink-rejected via `os.Lstat`, protected from sandboxed agents by `aide-control`) keyed by a SHA-256 `ConfigFingerprint` over resolved backend env and `ccusage.json` contents. Coordinate all writers through a single `O_CLOEXEC|O_NOFOLLOW` `flock` (`refresh.lock`): foreground `sessionhost` instances warm stale scopes via `sessionhost.Config.BackgroundTask` (configured by `usage.refresh_interval`, default `5m`, `0`/`off` disables; LIFO `restoreTerm()` runs before `bgWG.Wait()`), while UI misses/expirations spawn detached one-shot `aide usage --refresh-cache` workers (`Setsid: true`, side-effect-free `config.LoadQuiet(configDir, "")`) that wait up to `45s` on `refresh.lock` and double-check freshness before running `ccusage` in neutral `Dir: cacheDir`.
**Why:** Delivers `<5ms` Usage TUI startup across `aide usage`, `aide config`, and `Ctrl+]` Tab 3 without introducing a persistent background daemon, leaking lock FDs into child processes, or holding raw terminal mode open on session exit.

### DD-43: Three-Tier Sandbox Env Precedence, `env_allow`/`env_deny`, and `/**` Subtrees
**Decision:** Extend `SandboxPolicy` with `env_allow` and `env_deny` (`PREFIX_*` wildcard matching via `envscrub.MatchEnvPattern`) and trailing `/**` directory subtree syntax (`seatbelt.ResolveNearest` on macOS, non-fatal `sandbox.paths-missing` / `landlockUnenforcedDenies` startup warnings on Linux Landlock), enforced across three precedence tiers: Tier 1 ceilings (`never_allow`, `never_allow_env`, `aide-control`, `envscrub` pinned secret material/protocol tokens/internal host-tracking keys (`AIDE_AGY_LOG_FILE`, `AIDE_CHILD_PID`)/gateway keys/provider endpoints & selectors/config-dir redirects/`scrub_env`) > Tier 2 profile/preset policy (`denied`, `env_deny`, explicit `network`, `guards`, with monotonic `env_deny` union, `clean_env: true` lock, and `.aide.yaml` `env_allow` prohibition on pinned/cloud/multiplexer/provider credentials) > Tier 3 capabilities (Deny beats Allow within a tier; user-level `sandbox.env_allow` and capability `env_allow` may re-admit scrubbed provider secrets by exact variable name only, never via wildcards).
**Why:** Lets users manage per-profile and shared env/folder exceptions directly in `Access & Isolation` (`[Folders | Environment | Protections]`) without relaxing `aide`'s credential-scrubbing invariants or cross-project security boundaries.

### DD-44: Unified `status.Snapshot` + `EvaluateDoctor`, Inline Pre-Spawn Launch HUD, `open-modal` RPC, & `$TMUX` Prefix Guard
**Decision:** Consolidate `aide status`, `aide which`, the Pre-Spawn Launch HUD, and `sessionhost` live inspection onto one secret-free `status.Snapshot` builder (`BuildStatusSnapshot`, `DD-10` zero-decrypt on read-only paths and `sessionctl`) and one canonical `EvaluateDoctor` engine shared across `aide doctor`, `aide config` `Health & Sync`, and mid-session `5:Status › Health & Doctor` (now `6:Health › Health & Doctor` per DD-49) (separating safe batch `F` fixes from `WidensAccess` individual `f` confirmations, adding `$EDITOR` recovery for broken YAML, and degrading gracefully to non-blocking static output whenever `AIDE_SANDBOX=on`). Replace the vanishing `stderr` launch banner with an inline (`AltScreen = false`) Pre-Spawn `launchhud` running before Generation 1 spawns so `sessionhost` starts in `StatePassThrough` with zero trapped startup queries (`OSC 10/11`, `DSR`, `DA1`, Kitty) and forwards printable/paste type-ahead via `GenerationSpec.InitialInput`. Retain full-generation `EPERM` denials on `epermWatcher`, add host-only `POST /v1/open-modal` (`aide session open`) wired into `mux` Command Palette/keybindings (`aide_menu`, `aide_status`), disable implicit `ctrl+b` prefix under `$TMUX` unless `preferences.prefix` is explicitly set, and add `statusline.enabled` (global Claude `settings.json` reconciliation vs `.aide.yaml` render-only override) with TUI-grammar default rendering and `--module issues`.
**Why:** Eliminates UI and diagnostic drift across CLI, dashboard, and mid-session modal, guarantees fast startup type-ahead and `tmux` compatibility, and keeps `statusline` consistent across all harnesses without mutating user-level settings from repository files.

### DD-45: Profile-Scoped Headless Agent Queries, Permission Assistant (`permchat`), & Cross-Harness Conversation Search (`convsearch`)
**Decision:** Consolidate pure-Go transcript reading, secret redaction, and compaction-aware turn extraction into `internal/transcript` (deduplicating `internal/handoff` and `internal/usage`), add `ReadOnlyQuery` OS sandbox isolation (`ReadOnlyWorkspace`, `ScratchDir`, `AllowUnixSockets`, `~/.local/run/aide` `aide-control` guard with per-query `<scratch>` carve-out, and `OpenCodeProbedOnlyModule`), and run headless queries via `internal/agentquery` over an authenticated host-backed Unix-socket MCP server (`<scratch>/s` `0600` + `PeerCredFromConn` + `IsDescendantOrSelf` + 256-bit `AIDE_MCP_BRIDGE_TOKEN` relayed by hidden `aide __mcp-bridge`) with disjoint `RolePermissionAdvisor` and `RoleConversationRanker` toolsets and warm-while-typing persistent `agy acp` workers (5-minute idle TTL). Expose `permchat` (with markdown rendering, path wrapping, selected-grant detail panel, unchecked `HighAccess` grants, and `Ctrl+S`/`Ctrl+O` shortcuts; `Ctrl+O` supersedes `Ctrl+D` while typing in idle prompt input per DD-48) via `RouteProfileChat` (`aide config`, `aide config chat [--agent <name>]`) and as Tab `1 Ask` (`Ctrl+]` modal, global `?`, `aide session open --tab ask`), with Go-side `session.ValidateProposal` ceiling enforcement (`SelectableChecked`, `SelectableUnchecked` `[High Access]`, `Blocked`) and inline one-shot air-gap consent under `network.mode: none`. Expose profile-scoped cross-harness conversation search (`internal/tui/convsearch`) via bare `aide`, `aide resume`, and `Ctrl+]` `2 Switch` (lazy Gear 0 local scan + async OpenCode hydration + Gear 1 MCP ranking on the selected target assistant). Superseded tab numbering and entry points are refined by DD-46–DD-49. *(Note: `internal/transcript` and the separate async OpenCode callback are superseded by `pkg/conversation` and single-callback `LoadSessions` in DD-50. Helper effort downshift is applied unconditionally without hardcoded model IDs inside `internal/agentquery`: `BuildCLIArgs` emits `--effort low` for `claude`, `-c model_reasoning_effort="low"` for `codex`, `--thinking minimal`/`low` for `pi`, and `--thinking=minimal`/`low` for `omp` while leaving `opencode` unchanged; `agy` uses a single shared ACP handshake in `acp_handshake.go` across `worker.go` and `adapters.go` that inspects live `session/new` `result.models` (`currentModelId` + `availableModels[].modelId`) and sends non-fatal `session/set_model` (`id=3`, shifting `session/prompt` to `id=4`) only when a verified `-low` sibling of `-high`/`-xhigh`/`-medium` exists.)*
**Why:** Lets users discover required sandbox permissions and resume past conversations across harnesses (`claude`, `codex`, `pi`, `omp`, `opencode`, and `default`-profile-only `agy`) without weakening profile isolation, sandbox boundaries, or human-in-the-loop approval gates.

### DD-46: Front-Running Launchpad (`convsearch`) & Zero-SOPS `BuildLaunchPreview`
**Decision:** Evolve `internal/tui/convsearch` in place into the unified Launchpad & Switch TUI shared by bare `aide` (`ShowNewRow: true`, `InitialCursor: 0`, `AllowEscLaunch: false`), top-level `aide resume [id|latest|-|query]` (`ShowNewRow: false`, `AllowEscLaunch: false`, hiding deprecated `aide session history`), and `Ctrl+]` Tab `2 Switch` (`Embedded: true`, Row 0 `+ New conversation`, Row 1 current active conversation). Populate the 1-line Launch Banner strip and Row 0 Launch Summary via `Launcher.BuildLaunchPreview(cwd, targetHarness)` without invoking SOPS decryption or spawning helpers. Enforce the `preferences.show_info` matrix on bare interactive TTY launches (`always` opens Launchpad, `warnings` opens only when alerts/notices exist, `off` launches directly), while all bypass flags (`--agent`, `--resume`, `--resolve`, `--no-session-host`, `--format json`, `-- <args>`) and non-TTY runs skip the Launchpad: interactive `sessionhost` launches with explicit flags (`--agent`, `--resolve`, or interactive `-- <args>`) show inline `launchhud`, `--resume` and launches following an interactive YubiKey unlock skip the 3s HUD unless `--resolve` is passed, and `--no-session-host`, `--format json`, and non-TTY runs print static startup info without `sessionhost` or inline `launchhud`.
**Why:** Surfaces recent conversations, live per-assistant provider previews, and cross-assistant switching immediately on bare `aide` without adding SOPS/YubiKey prompts, eager helper spawns, or breaking non-interactive and explicit-flag workflows.

### DD-47: Three-Mode `session.ResumeTarget`, JSONL Tail-Window Handoff, & Neutral-Dir Guard
**Decision:** Extend `session.ResumeTarget` with `Mode` (`ResumeModeNative`, `ResumeModeFresh`, `ResumeModeCrossHarnessHandoff`) and `SourceHarness`, included across `ChangeSet.Validate`, `ChangeSet.Hash`, and `ChangeSet.Apply` (preserving eligible `Gateway`, never copying a foreign session ID into `next.HarnessSessionID`, and keeping `origNoYolo` across `RelaunchTargetError`). Route `ResumeModeCrossHarnessHandoff` through `sessionhost` `PrepareSwitch` even when `TargetHarness == prevState.Harness`, re-snapshot `preLaunchIDs` on both `Fresh` and `CrossHarnessHandoff`, and support standalone `Launcher.HandoffSource` with `ProfileTranscriptEnvForHarness` `SourceEnv` and `runtimeDirDenied`. Set `RejectOversized: false` for JSONL harnesses in `internal/handoff/extract.go` so transcripts exceeding 32 MiB stream their trailing window via `openJSONLWindow`. Enforce `IsNeutralDir` (canonicalized `/`, `$HOME`, parent of `$HOME`, `os.TempDir()`, and `/tmp`→`/private/tmp`) inside `ReadOnlySpawner.Prepare` (clearing `ProjectRoot`) and in `dashboard` (disabling `This folder` scope so `~/.aide.yaml` is never created). *(Note: `SourceEnv`/`ProfileTranscriptEnvForHarness` and `openJSONLWindow` are superseded by explicit `conversation.Store` injection and `pkg/conversation` `seekJSONLTail` in DD-50.)*
**Why:** Fixes cross-assistant out-of-tokens recovery (including large JSONL logs and mid-session switches), prevents silent `DraftState.Discard()` or foreign session ID corruption, and guarantees read-only helpers never receive `$HOME` or `/tmp` as a readable project root.

### DD-48: Chat-First `aide config` & Decoupled 9-Route Manual Settings
**Decision:** Remove `RouteProfileChat` from the manual settings sidebar and default standalone `aide config` (when `InitialRoute == "" && !Embedded && !Manual`) to full-width `RouteProfileChat` with zero eager `WarmCmd()` on open. Bind `Shift+O` (`O`) in Chat-first mode to open the 9-route Manual Settings dashboard and `?` in Manual Settings to return to Chat, sharing unsaved edits in `configStage`. Preserve Manual Settings directly for `aide config --manual`, explicit manual `[section]` args, `aide init --ui`, and `Ctrl+]` `Shift+O` (`Embedded: true`). Harden `permchat` with `StartUnfocused`, unchecked `HighAccess` grants, removal of the `'a'` approve alias, `Esc` prompt restore, Readline `Ctrl+D`, and `conversation.ScrubText` secret-paste rejection. *(Note: updated from `transcript.ScrubText` to `conversation.ScrubText` in DD-50.)*
**Why:** Makes conversational setup the primary `aide config` entry point without hiding manual controls, preventing accidental privilege grants or secret leakage into chat history, and avoiding unnecessary helper spawns on open.

### DD-49: Semantic-ID `Ctrl+]` Modal Reorder & Browse-First `1 Ask`
**Decision:** Refactor `internal/tui/modal` tab dispatch from positional numeric indices to semantic tab IDs (`"ask"`, `"switch"`, `"permissions"`, `"runtime"`, `"usage"`, `"status"`) in order `1 Ask · 2 Switch · 3 Tools · 4 Provider · 5 Usage · 6 Health` + `[Shift+O] Manual Settings`, updating `sessionctl.NormalizeModalTarget` (`"switch"` plus legacy `"sessions"`/`"session"`/`"history"` aliases) and forwarding `left`/`right` on `"switch"` to `convsearch`. Boot `1 Ask` with `StartUnfocused: true` (`IsCapturingInput() == false`, zero eager `WarmCmd()`) so `1–6`, `Shift+O`, `Tab` (EPERM quick-fix), and `Esc` (close modal, eliminating the `selectTab(0)` loop) work immediately; `?`, `i`, or `Enter` focuses typing. Prevent `DraftState.SetResumeTarget` from silently calling `d.Discard()` by confirming pending changes before switching, and `os.Stat` + `IsDir()` check continuation workspaces before terminating `sessionhost`.
**Why:** Puts conversational help and cross-assistant switching one keystroke away inside running sessions while guaranteeing order-independent dispatch, safe tab switching, zero accidental draft loss, and zero eager helper overhead.

### DD-50: Pure-Go `pkg/conversation` Library Boundary & Launch-Identical Continuation Workspace Filtering
**Decision:** Delete `internal/transcript/` and replace fragmented transcript parsing with standalone `pkg/conversation` (zero `github.com/jskswamy/aide/*` imports outside `pkg/conversation`, enforced by `TestNoInternalImports`, intra-module $I = 0.00$). Register 8 self-contained `Provider` adapters in `DefaultCatalog()` (`claude`, `agy`, `opencode`, `pi`, `omp`, `codex`, `gemini`, `aider`; `ListProvider` on the 6 listable harnesses; `MetaProvider` on `claude`, `pi`, and `codex`), backed by non-symlink `openStoreRoot`/`openStoreSubRoot` (`O_NONBLOCK|O_NOFOLLOW`), zero-alloc depth-1 `peekRecordKind`, unified forward/backward JSONL scanners (`8 MiB` head / `32 MiB` tail / `256 MiB` `ReadTurns` tail-seek), root-confined RFC-3986 read-only `modernc.org/sqlite` (`immutable=1` fallback, zero subprocess spawns), and strict `cleanTurnText -> ScrubText (>= MinExactSecretLen, longest-first) -> CleanSnippet/SanitizeTitle` redaction ordering. Inject explicit `conversation.Store` paths via `internal/launcher/conversation_bridge.go` and `.gate.md`-compliant `ResolveOpenCodeDBPath` (never reading ambient `OPENCODE_DB` on shared profiles), collapse `convsearch`/`modal` onto one `LoadSessions` callback (retiring `LoadOpenCode` and `probeWorkspaces`), delegate `harness.IsValidSessionToken` to `conversation.IsValidSessionID`, relocate host OpenCode seeding helpers into `internal/launcher/opencode_host_seed*.go`, and enforce launch-identical forward-only sandbox/guard containment (`config.CustomGuardDefs`, `sandbox.PolicyFromConfigWithCustomGuards`, `sandbox.EvaluateGuardsWithCustomGuards`, `session.MatchesPathContainedWithVars`, `aidectx.ResolveSelected`, zero global registry mutation) in `launcher.ValidateContinuationWorkspace`.
**Why:** Eliminates all six differential audit defect classes (dropped `agy`/`opencode` sessions, ignored explicit titles, byte-window truncation, aborted Pi `<skill>` bumps, env-bag store collisions, and unsandboxed Aider/workspace leaks), removes external CLI subprocess dependencies, keeps `pkg/conversation` reusable with compiler-enforced isolation, and guarantees continuation workspace filtering matches launch-time sandbox enforcement.

### DD-51: Inline YubiKey Chat Unlock, Profile-Scoped `SecretCache` Handoff, & `internal/mux.PaneSwitcher`
**Decision:** Unify secret resolution for helper queries inside `ReadOnlySpawner.Prepare` (both gateway stores and `Context.Secret` / `Context.Env`, appending decrypted values to `exactSecrets` / `OnExactSecrets`), removing duplicate pre-resolution from `buildStandaloneRankerSession` and keeping background `RankerPool.Warm` strictly `NonTTYClientUI`. Export profile-scoped `launcher.SecretCache` with `ResetForProfile(profile)` (zeroing cached byte buffers, incrementing a monotonic `generation` counter so stale in-flight decrypts are discarded and zeroed, keeping `closed == false`) distinct from terminal `Close()`, and hoist ownership into `cmd/aide/resume.go` (bare Launchpad + `aide resume`, detached from `RankerPool.Close()`, unconditionally reset after `Shift+O` Settings reload, adopted by `Launcher.Launch` on matching profile or closed and reallocated on mismatch) and `cmd/aide/config.go` (`DashboardQueryDeps`, reset on profile switch). Extend `internal/tui/yubikey.Modal` with post-`DoneMsg` retryable-error state (`SetRetryError`, `HasRetryError`, `RetryError`, `UpdateWithRetry` with `r:retry  esc:cancel`) reused inline by `convsearch` and `permchat` on recoverable `StoreLockedError` (per-submission max-1-attempt-per-store guard, full parent key capture + `Ctrl+C` cancel/drain via `HasActiveYubiKeyModal`, unmatched `yubikey.*` routing in `dashboard.Model` and `modal.Model`, and `yubikey.*` in `IsAsyncMsg`). Add fail-closed `sessionctl.VerifyLive` (`PID > 0`, `StartTime > 0`, `IsProcessAlive`, and matching `ProcessStartTime` with `err == nil`) and 4-method `internal/mux.PaneSwitcher` (`Name`, `PaneID`, `ListLive`, `Focus`) with `DetectSwitcher` precedence `REX_BLOCK` > `TMUX` > `HERDR_PANE_ID`/`HERDR_PANE`, zero shell invocation (`exec.CommandContext`, `1s`/`2s` timeouts, `WaitDelay`, ANSI-sanitized stderr), strict allowlists rejecting leading `-` and control chars on `PaneID`/`Session`/`Tab`, `rex` `--autostart=false` (`block inspect` → `block focus` → `do session.select` for cross-session GUI switching, exit 3 → `ErrPaneNotFound`), `tmux` canonical `/dev/...` `CanonicalTTY`/`MatchesTTY` + cross-session-only `switch-client` + `ErrPartialFocus`, and `herdr` JSON `result.panes[]` + `ErrPartialFocus`. Split `convsearch.findLivePeerCollision` into `findExactLivePeer` (strict `HarnessSessionID` + `VerifyLive` + live `PaneLocation` + `tmux` TTY match) and `findWorkspacePeerCollision` (non-jump `modeConfirm` only); badge `"Jump to <mux> pane [Enter ↵]"` asynchronously without timers, refresh `Discover` + `ListLive` on `Ctrl+] → 2 Switch` re-entry, re-verify `VerifyLive` before `Focus` while mounted (evicting dead/stale peers with concise fallback notices, never auto-resuming on `ErrPartialFocus`), and emit `JumpDoneMsg` to exit Launchpad (code 0) or close `Ctrl+]` atomically.
**Why:** Eliminates dead-end `ErrNoTTYPrompt` errors and Launchpad-to-session double YubiKey touches while preserving zero-SOPS fast startup and strict secret zeroing, and prevents stale-PID errors or misidentified historical conversations when jumping to live sessions across Rex, tmux, and Herdr.
