<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="site/static/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="site/static/logo-light.svg">
    <img alt="aide logo" src="site/static/logo-dark.svg" width="96" height="96">
  </picture>
</p>

# aide

[![CI](https://github.com/jskswamy/aide/actions/workflows/checks.yml/badge.svg?branch=main)](https://github.com/jskswamy/aide/actions/workflows/checks.yml)
[![Security](https://github.com/jskswamy/aide/actions/workflows/security.yml/badge.svg?branch=main)](https://github.com/jskswamy/aide/actions/workflows/security.yml)
[![Release](https://img.shields.io/github/v/release/jskswamy/aide)](https://github.com/jskswamy/aide/releases/latest)

**One command. The right agent, credentials and sandbox for every project.**

- **Profiles** - Stop rewiring your shell every time you change directory.
- **Gateways** - Company proxy, hosted service, local model. One place to say which.
- **Sandbox** - Stop babysitting your agent.

Website and documentation: [getaide.dev](https://getaide.dev/)

---

Stop babysitting your agent.

One command. Any agent. Sandboxed, reproducible, macOS and Linux.

---

You planned the work. You know what needs to happen. But instead of letting your agent execute, you're stuck evaluating every file read, every shell command, every network call. That's not autonomy - that's babysitting with extra steps.

OS-native sandboxing fixes the catastrophic case - the agent physically can't touch your SSH keys or a production kubeconfig (your Kubernetes cluster credentials). But that's the floor, not the ceiling. Once a rogue write is off the table, you're still switching CLIs and env vars per agent, losing track of which sandbox mode is even active mid-session, leaking API keys into `.env` files, and reinstalling the same plugin set by hand on every new machine.

aide bundles the sandbox with five other things below, all behind one command. It enforces the sandbox natively on both macOS (Seatbelt, Apple's kernel-level sandboxing) and Linux (Landlock + seccomp, with a bubblewrap fallback on older kernels) - equally supported, not macOS-first with Linux bolted on.

aide covers six things:

- **Sandbox** - OS-native guardrails, zero config, macOS and Linux
- **Unified UX** - one command resolves the right agent, credentials, and capabilities per project
- **Session visibility** - live sandbox and capability state in your statusline, not just at launch
- **Reproducibility** - secrets encrypted at rest, config portable across machines and CI
- **Provisioning** - declare your plugin set once, sync it everywhere, per profile
- **Diagnostics** - `--diagnose` turns a cryptic agent failure into a redacted, shareable report

### Sandbox - stop choosing between scary and exhausting

Without aide, you either skip all permissions and hope for the best:

```bash
claude --dangerously-skip-permissions  # what could go wrong?
```

Or you click "allow" on every. single. action. File read? Allow. Shell command? Allow. Network call? Allow. Two hundred times a session.

With aide, the agent runs inside OS-native guardrails - no config, no prompts:

```bash
aide    # agent launches sandboxed automatically
```

```
🔧 aide · work (🤖 claude → /usr/local/bin/claude (dir: ~/.claude))
   📁 remote match: github.com/acme/*

   🛡 sandbox: primary (Seatbelt), network outbound only, code-only
```

On Linux the tier reads `primary (Landlock ABI N)`.

Code-only mode. Your agent can read your code, run tests, hit the network - but it physically cannot touch your SSH keys, cloud credentials, or browser data. 13 guards active out of the box (across 14 built-in guards: 9 always-on including `aide-control`, 4 default including `multiplexer`, plus 1 opt-in `ssh`) - zero configuration. See [docs/sandbox.md](docs/sandbox.md) for the full list.

**Ready to deploy?** Tell aide what you're doing:

```bash
aide --with docker          # build and push images
aide --with docker,k8s      # deploy to your cluster
aide --with docker,k8s,gcp  # debug cloud infra too
```

```
🔧 aide · work (🤖 claude → /usr/local/bin/claude (dir: ~/.claude))
   📁 remote match: github.com/acme/*

   📦 env: 🔧 CLOUDSDK_CONFIG                ← gcp
           🔧 DOCKER_CONFIG                  ← docker
           🔧 DOCKER_HOST                    ← docker
           🔧 GCLOUD_PROJECT                 ← gcp
           🔧 GOOGLE_APPLICATION_CREDENTIALS ← gcp  ⚠ credential
           🔧 GOOGLE_CLOUD_PROJECT           ← gcp
           🔧 KUBECONFIG                     ← k8s

   🛡 sandbox: primary (Seatbelt), network outbound only
     ✓ docker     ~/.docker  ← --with
     ✓ k8s        ~/.kube  ← --with
     ✓ gcp        ~/.config/gcloud  ← --with
```

Each capability unlocks only the access that tool needs. Docker gets registry creds. Kubernetes gets kubeconfig. GCP gets gcloud auth. Everything else stays locked. Some capabilities also have to expose a credential as an environment variable rather than a scoped file path - aide flags those explicitly (see the ⚠ above) so you know what the agent can see.

**Protect what matters:**

```bash
aide cap never-allow ~/.kube/prod-config
aide cap never-allow --env PRODUCTION_DB_PASSWORD
```

Now no capability - not even `k8s` - can ever read your production kubeconfig. `never-allow` paths are appended to the sandbox's own deny list, so this is enforced by the OS sandbox's deny-wins semantics, not just aide's own resolution logic - a capability that tries to grant broader access still can't override it. (On Linux, this holds under the bubblewrap backend; the Landlock backend can't deny a single file nested inside an already-granted directory - see [docs/capabilities.md](docs/capabilities.md#never_allow-the-hard-ceiling) for the platform-specific workaround.) The agent sees your dev and staging clusters but production is a hard wall:

```
🔧 aide · work (🤖 claude → /usr/local/bin/claude (dir: ~/.claude))
   📁 remote match: github.com/acme/*

   🛡 sandbox: primary (Seatbelt), network outbound only
     ✓ k8s        ~/.kube  ← --with
     ✗ denied    /Users/you/.kube/prod-config (never-allow)
```

**Make it permanent for a project:**

```yaml
# .aide.yaml in your repo root
capabilities: [docker, k8s, gcp]
```

No flags needed next time - `aide` picks up the capabilities from your config.

The first time aide encounters a `.aide.yaml`, it shows the contents and asks you to trust it:

```bash
aide trust    # approve the project config
aide deny     # block it permanently
```

**Create your own:**

```bash
aide cap create k8s-dev --extends k8s --deny ~/.kube/prod-config
aide --with k8s-dev,docker    # dev clusters only, production blocked
```

35 built-in capabilities (34 active plus retired `git-remote`): `aws`, `gcp`, `azure`, `docker`, `k8s`, `helm`, `terraform`, `vault`, `ssh`, `npm`, `go`, `rust`, `python`, `ruby`, `java`, `github`, `gpg`, `gpu`, `terminal-browser`, 6 opt-in multiplexer capabilities (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`), and more. Or define your own.

### Unified UX - one command, any agent

Without aide, every agent is its own world:

```bash
claude                                          # Anthropic API key
CLAUDE_CODE_USE_BEDROCK=1 AWS_PROFILE=work claude  # or Bedrock?
codex --provider anthropic                      # different CLI entirely
aider --model claude-3.5-sonnet                 # yet another interface
```

Different CLIs. Different config formats. Different env vars. Switch agents, rewire everything.

With aide, you configure once and forget:

```bash
cd ~/work/project && aide    # Claude with work Bedrock credentials
cd ~/oss/repo && aide        # Aider with personal Anthropic key
cd ~/scratch && aide         # auto-detects agent on PATH, zero config
```

Same command everywhere. aide resolves the right agent, credentials, and sandbox from your project directory.

### Session visibility - what's active, always visible

When aide hands off to the agent, the terminal switches to the agent's full-screen TUI. Any info aide printed before the handoff disappears. One command pins it back:

```bash
aide statusline claude --install
```

From that point, a compact status bar appears at the bottom of Claude Code on every update:

```
🔒 | 🌐 | ⚡ k8s,docker
```

Each indicator reflects live session state - sandbox mode, network mode, active capabilities, trust status, matched profile - injected via env vars before the handoff, inherited through the exec chain, no file-based IPC needed.

**What it shows by default:**

| Module | State |
|--------|-------|
| `🔒` / `🔓` | Sandbox on / off |
| `🌐` / `🌍` | Network outbound / unrestricted |
| `⚡ k8s,docker` | Active capabilities (hidden when none) |
| `⚠️` | Untrusted `.aide.yaml` (hidden when trusted) |
| `📁 work` | Matched profile name (hidden when none) |
| `🚨` | Auto-approve active (always shown when set) |

**If you already have a statusline configured**, `--install` wraps it instead of replacing it - your existing tool keeps running and aide's output appears alongside it.

**Configurable:** reorder modules, swap icons, or silence individual states in `~/.config/aide/config.yaml` or `.aide.yaml`. See [CLI Reference](docs/cli-reference.md#aide-statusline) and [Configuration](docs/configuration.md).

### Mid-session modal (`Ctrl+B` prefix / `Ctrl+]`) and `--resume`

Interactive TTY launches run `aide` as a pass-through PTY and shadow `libghostty-vt` terminal supervisor (`sessionhost`) with three states: `PassThrough`, `ModalOpen`, and `Restarting` (pass `--no-session-host` for direct exec):

- **Press `Ctrl+B m`** (configurable via `preferences.prefix` / `preferences.bindings`, or `Ctrl+]` via `preferences.tui_key`) to open a centered 4-tab modal over the dimmed terminal screen: Permissions & Sandbox, Runtime & Route, Usage & Diagnostics (with `[d]` redacted diagnostics without restarting), and Active Sessions. Double-pressing the prefix (`Ctrl+B Ctrl+B`) passes a literal `Ctrl+B` to the agent.
- **Smart `EPERM` quick-stage**: scans recent terminal output for denied paths and offers `Tab` to stage the matching capability or path grant.
- **Human-confirmed hot restart**: a running child's sandbox stays immutable (`DD-31`); applying staged changes validates policy and secrets first, asks for explicit human confirmation, closes prior generation `memfd`s, and restarts into a fresh sandboxed child via `aide --resume [<id>]` across all 12 launchable harnesses.
- **Terminal integration signals**: emits signed `OSC 7577` session metadata (with child `OSC7577_TOKEN` scrubbing and `clear=1` gated on normal user exit) and `OSC 7501` status updates (`state=blocked` / `state=clear`).

### Standalone dashboard (`aide config`, `aide init --ui`) and rich `aide usage`

Run `aide config` (or `aide init --ui`, or `aide setup` on an interactive TTY, or press `Ctrl+O` inside the mid-session modal) for a full-screen 5-area BubbleTea configuration dashboard covering onboarding, profiles and match rules, capabilities and sandbox, provisioning sync and `aide doctor`, and cross-profile `ccusage` spend reporting.

Run bare `aide usage` on an interactive TTY to open the cached 4-view Usage TUI (Overview KPIs + live 5h block burn bar + sparkline, Trends charts + 16-week calendar heatmap, Agent/Model/Profile Breakdown, and searchable Sessions), kept warm in the background by running `aide` sessions (or refreshed asynchronously on demand). Pass `--raw`, pipe output, or pass explicit `ccusage` arguments for classic passthrough.

### Multiplexer control and integrations (`aide session`, `aide restart`, `aide mux`)

Each interactive `sessionhost` exposes a daemonless per-instance control socket at `~/.local/state/aide/ctl/<pid>/{meta.json,api.sock}` (`0600`) protected by `aide-control`, kernel peer-PID ancestry rejection (`403` for the sandboxed agent and any descendant), and `ui-bridge.key` HMAC confirmation proof (non-TTY or same-TTY apply/restart without `--ui-bridge-stdin` exits `78`). Inspect, stage, apply, discard, or restart from another pane via `aide session` and `aide restart`, and install native keybindings and UI bridges with `aide mux <rex|herdr|tmux|wezterm|zellij|kitty> install`.

### Reproducibility - secrets that don't leak

Without aide:

```bash
# The classic footgun
echo 'ANTHROPIC_API_KEY=sk-ant-...' >> .env
git add -A && git commit -m "update config"  # oops
```

API keys in `.env` files. Wrapper scripts with hardcoded tokens. A new machine means an hour of setup.

With aide, secrets are encrypted at rest and never exist as plaintext on disk:

```bash
aide secrets create personal --age-key age1abc...   # encrypted with your key
```

Config and encrypted secrets live in git. Clone your config on a new machine and you're done. No shared secrets, no plaintext on disk.

## Quick Start

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sh
```

Other install methods, verifying the install, the first commands and upgrading are in [docs/install.md](docs/install.md).

### Passing args to your agent

Everything after `--` is forwarded directly to the agent:

```bash
# Add an MCP server through aide's sandbox
aide -- mcp add --transport http 1mcp "http://127.0.0.1:3050/mcp" --scope user

# Run a one-shot prompt
aide -- -p "fix the failing tests and commit"

# Start with a specific model
aide -- --model sonnet

# Resume the last conversation
aide -- --resume

# Combine with aide flags
aide --with docker -- -p "build and push the image"
```

This works with any agent - aide resolves profile and sandbox, then execs the agent with your args appended.

## How It Works

1. Run `aide` in any project directory.
2. aide matches the git remote URL and directory path against your config.
3. It resolves the profile: agent, credentials, capabilities, and sandbox policy.
4. Secrets decrypt in-process via [sops](https://github.com/getsops/sops) (Mozilla's secrets-encryption tool) using [age](https://github.com/FiloSottile/age) keys. Nothing hits disk.
5. Capabilities translate to sandbox rules - each `--with` flag unlocks specific tool access while keeping everything else locked.
6. aide applies the sandbox via the platform-native enforcer - macOS Seatbelt, or Linux Landlock + seccomp (kernel ≥ 5.13, with full network port enforcement on kernel ≥ 6.7) - and execs the agent inside it. When Landlock is unavailable, bubblewrap provides filesystem-only isolation. **If neither Landlock nor bubblewrap is available, aide logs a warning and launches the agent without OS-level isolation rather than refusing to run** - run `aide sandbox show` to confirm your active tier before trusting it. See [Supported Linux tier](docs/sandbox.md#supported-linux-tier-minimum-system-requirements) for details.

No config file? aide detects your agent on PATH and launches it directly.

## Capabilities

Capabilities are task-oriented permission bundles. Instead of configuring low-level sandbox rules, you declare what you're doing:

| Capability | What it unlocks |
|------------|----------------|
| `aws` | AWS CLI credentials (`~/.aws/`) |
| `gcp` | Google Cloud credentials (`~/.config/gcloud/`) |
| `azure` | Azure CLI credentials (`~/.azure/`) |
| `docker` | Docker registry credentials (`~/.docker/`) |
| `k8s` | Kubernetes cluster access (`~/.kube/`) |
| `helm` | Helm charts and releases |
| `terraform` | Terraform state and providers |
| `vault` | HashiCorp Vault access |
| `ssh` | SSH keys and agent |
| `npm` | npm/yarn registry credentials |
| `go` | Go toolchain (`~/go/`) |
| `rust` | Rust toolchain (`~/.cargo/`, `~/.rustup/`) |
| `python` | Python toolchain (`~/.pyenv/`) |
| `ruby` | Ruby toolchain (`~/.rbenv/`) |
| `java` | Java/JVM toolchain (`~/.sdkman/`, `~/.gradle/`, `~/.m2/`) |
| `github` | GitHub CLI credentials (`~/.config/gh/`) |
| `gpg` | GPG keys and signing (`~/.gnupg/`) |

**Session-scoped** (this launch only):

```bash
aide --with k8s,docker
```

**Profile-scoped** (always for this project):

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
capabilities: [docker, k8s, gcp]
secret: work
gateways:
  anthropic: {preset: anthropic, store: work, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
```

**Need something not in the list?** Create your own in one command:

```bash
# Grant access to your Bazel cache
aide cap create bazel --writable ~/.cache/bazel --env-allow BAZEL_HOME

# Extend a built-in with project-specific restrictions
aide cap create k8s-dev --extends k8s --deny ~/.kube/prod-config

# Bundle capabilities for a workflow
aide cap create my-deploy --combines docker,k8s,aws
```

Custom capabilities work the same as built-ins. Use them with `--with`, persist them in `.aide.yaml`, or share them across projects via your global config:

```yaml
# ~/.config/aide/sandbox.yaml
capabilities:
  bazel:
    writable: ["~/.cache/bazel"]
    env_allow: [BAZEL_HOME]

# .aide.yaml in a repo (shared with the team)
capabilities: [docker, k8s, bazel]
```

```bash
aide cap show bazel           # inspect what it grants
aide cap check bazel,docker   # preview composition before launching
```

**Global protection:**

```bash
aide cap never-allow ~/.kube/prod-config      # no capability can ever read this
aide cap never-allow --env VAULT_ROOT_TOKEN   # this env var is always stripped
```

## Configuration

All config lives under `~/.config/aide/` (or `$XDG_CONFIG_HOME/aide/`), split by concern into `config.yaml`, `sandbox.yaml`, `provisioning.yaml`, and one flat file per profile under `profiles/<name>.yaml`.

**Minimal config:**

```yaml
# ~/.config/aide/config.yaml
agent: claude
secret: personal
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
```

**Multi-profile config:**

```yaml
# ~/.config/aide/config.yaml
default_profile: personal
```

```yaml
# ~/.config/aide/profiles/work.yaml
match:
  - remote: "github.com/work-org/*"
  - path: "~/work/*"
agent: claude
capabilities: [docker, k8s, aws]
secret: work
env:
  AWS_PROFILE: "{{ .secrets.aws_profile }}"
```

```yaml
# ~/.config/aide/profiles/personal.yaml
match:
  - remote: "github.com/myuser/*"
agent: codex
secret: personal
gateways:
  openai: {preset: openai, store: personal, key: openai_api_key}
gateway_choice: {codex: openai}
```

```yaml
# ~/.config/aide/profiles/oss.yaml
match:
  - remote: "github.com/*"
agent: aider
secret: personal
credentials:
  anthropic-key: {store: personal, key: anthropic_api_key, env: [ANTHROPIC_API_KEY], agents: [aider]}
default_credentials: [anthropic-key]
```

Profiles match git remote URL patterns and directory path globs. The most specific match wins. `default_profile` is the fallback. See [docs/configuration.md](docs/configuration.md) for the full reference.

## Gateways

Point Claude, Pi, Oh My Pi, OpenCode or Codex at a hosted service, a company proxy or a local model server without hand-editing YAML:

```bash
aide gateway add corp --url https://llm.example.com --profile work
aide gateway use corp --agent claude --profile work  # choose it; aide never picks for you
aide --gateway none                        # this launch uses Claude's own login
```

The key is stored age-encrypted, each agent's config gets an `aide-<name>` entry that names a variable and never the key, and `gateway_choice:` records which gateway each agent uses. By default a custom gateway serves all five gateway agents (`claude`, `pi`, `omp`, `opencode`, `codex`); pass `--agents` to restrict it. Adding a gateway never changes how existing launches authenticate. When `claude` or `codex` has gateways marked and no choice, aide opens a picker on a terminal and exits with code `78` in a script. Upgrading migrates older gateway config automatically (with backups; preview with `aide config migrate`). See [Gateways in docs/configuration.md](docs/configuration.md#gateways).

## Secrets

Secrets are sops-encrypted YAML files using age keys. aide handles the full lifecycle without requiring the `sops` CLI at runtime.

```bash
aide secrets create personal --age-key age1abc...   # Create (opens $EDITOR)
aide secrets edit personal                           # Decrypt, edit, re-encrypt
```

Secrets decrypt in-process at launch and never exist as plaintext on disk. See [docs/secrets.md](docs/secrets.md).

## Provisioning - stop reinstalling your plugins on every machine

New machine means reinstalling every plugin by hand - miss one (say, `commit-tools`) and you won't notice until your commit messages look different from your other machine. Across a team it's the same drift, compounded: onboarding docs go stale, and six months later nobody's plugin set matches anyone else's.

Declare it once in `provisioning.yaml` and reconcile with one command:

```yaml
# ~/.config/aide/provisioning.yaml
plugins:
  jskswamy/claude-plugins: [commit-tools, craft, refactor]
```

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
config_dir_name: work  # → CLAUDE_CONFIG_DIR=~/.claude-work
```

```bash
aide sync --plan           # preview the diff
aide sync                  # apply (plugins land in ~/.claude-work/)
aide plugin list           # declared / installed / managed view
aide adopt                 # bring hand-installed items under management
```

The state file `managed.json` in aide's state directory
(`$XDG_STATE_HOME/aide`, default `~/.local/state/aide`) is per-profile,
so syncing your `work` profile never disturbs your `personal` plugin
set. `aide which` shows a drift banner whenever your config drifts
ahead of what's installed, so the gap doesn't go unnoticed.

### The other half: per-profile config dirs

The reason you can declare different plugin sets for different
projects is that each profile can carry a `config_dir_name:`.
Without it, every claude invocation reads from one shared
`~/.claude/` directory - your work plugins and your personal plugins
fight for the same slot, your client A's session history shows up
when you're working on client B's repo, and your "experimental"
MCP servers leak into the project where you're supposed to be on
your best behaviour.

`config_dir_name: work` tells aide's claude driver to set
`CLAUDE_CONFIG_DIR=~/.claude-work` everywhere: at launch, during
`aide sync`, during `aide adopt`, during plugin/MCP list. The
agent reads from and writes to that directory and that directory
only. Your personal claude state in `~/.claude/` stays untouched.
Switch profile and it's a different dir entirely.

The same idea works for gemini (`GEMINI_HOME`), codex
(`CODEX_HOME`), copilot (`COPILOT_HOME`) - different env-var name,
same shape from your point of view. You write `config_dir_name: <name>`,
aide handles the per-agent env quirks.

See [docs/provisioning.md](docs/provisioning.md) for the full
reference.

### Versioning your setup

**Personal setup** tracked in git:

```bash
cd ~/.config/aide
git init && git add -A && git commit -m "aide config"
```

Encrypted secrets are safe to commit. Only holders of the age private key can decrypt.

**Docker / CI:** bake the config into the image, but inject the age key at runtime, not build time - an `ENV` or `ARG` with the key becomes part of the image's layer history. Requires the agent binary (e.g. `claude`) to be installed and on PATH.

```dockerfile
COPY aide-config/ /root/.config/aide/
```

```bash
docker run -e SOPS_AGE_KEY="$(cat ~/.config/sops/age/keys.txt)" your-image \
  aide --agent claude -- -p "run tests"
```

Same idea in CI: store the key as a repository secret and pass it via env at job-run time. See [docs/deployment.md](docs/deployment.md) for the full GitHub Actions example.

## Diagnosing a failed run

When the agent exits with a cryptic message (or with no message at all), re-run aide with `--diagnose`:

```bash
aide --diagnose
```

aide will:

1. Run the agent normally with stdin/stdout passthrough.
2. Capture the agent's stderr (last 200 lines / 64 KB by default).
3. On exit, print a short summary and write a full markdown report to `~/.cache/aide/diagnose/<timestamp>-<id>.md` (or `$XDG_CACHE_HOME/aide/diagnose/...` if set).

The report is **redacted** - no secret values, no hostnames - and is suitable to paste into a GitHub issue.

For sandbox-related failures on macOS, add `--diagnose-trace` to additionally capture sandbox-deny events from `log show`:

```bash
aide --diagnose-trace
```

### Tweaking the stderr buffer

Two env vars override the defaults for one run:

```bash
AIDE_DIAGNOSE_STDERR_LINES=2000 AIDE_DIAGNOSE_STDERR_BYTES=524288 aide --diagnose
```

Whichever limit is reached first wins.

### Note

`--diagnose` switches the exec strategy from `syscall.Exec` (process replacement) to fork+exec so aide can stay alive to gather post-mortem data. Default runs are unaffected. `--diagnose-trace` is macOS-only in v1.

## Supported Agents

Launchable harnesses (12): Agy (Antigravity), Aider, Amp, Claude, Codex, Copilot, Cursor (`cursor-agent`), Gemini, Goose, OMP, OpenCode, Pi. (`hermes` is also supported for hook provisioning.) Any binary on PATH works as an agent target.

## Development

```bash
nix develop                 # Full dev environment (Go 1.26, Zig 0.17.1, pkg-config, linters)
make libghostty-vt          # Build static libghostty-vt with Zig 0.17.1
make build                  # Build ./bin/aide (CGO_ENABLED=1 against libghostty-vt)
make test/unit              # Run tests
make lint                   # Run golangci-lint
```

## Documentation

- [Getting Started](docs/getting-started.md)
- [Capabilities](docs/capabilities.md)
- [Profiles](docs/profiles.md)
- [Environment Variables](docs/environment.md)
- [Secrets](docs/secrets.md)
- [Sandbox](docs/sandbox.md)
- [Provisioning](docs/provisioning.md)
- [Configuration Reference](docs/configuration.md)
- [CLI Reference](docs/cli-reference.md)
- [Deployment](docs/deployment.md)
- [Statusline](docs/cli-reference.md#aide-statusline)

## Planned

### Network filtering

Allow or deny network access by domain, port, and MIME type. Today the sandbox controls network at the transport level (outbound yes/no, port filtering). Planned: domain-level rules so an agent can reach `github.com` but not arbitrary hosts, and MIME-type filtering to block binary downloads while allowing API calls.

### Command deny list

Block dangerous commands by name - `rm`, `sudo`, `chmod`, `kill`, etc. Instead of requiring users to know the binary path, aide resolves each command name through `$PATH` at sandbox build time and denies `process-exec` on the resolved binaries. One line in config:

```yaml
sandbox:
  deny_commands: [rm, sudo, chmod, kill, reboot]
```

## Contributors

Thanks to the people who've contributed to aide:

- Selvakumar Natesan ([@selvakn](https://github.com/selvakn)) - Linux Landlock/seccomp sandbox

See the full list on the [contributors graph](https://github.com/jskswamy/aide/graphs/contributors).

## License

[MIT](LICENSE)
