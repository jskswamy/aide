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

**Launchpad, chat-first config, and OS-native sandbox for coding agents on macOS and Linux.**

- **Launchpad & Resume** - Run bare `aide` or `aide resume` to search past conversations across harnesses (`/` filter, `?` AI search), hand off between agents, or jump straight to a live Rex, tmux, or Herdr pane.
- **Chat-first Config & Quick Menu** - Run `aide config` or `Ctrl+B m` → `1 Ask` to grant tools, folders, or providers in plain English with Confirm Gate diffs and inline YubiKey unlock (or press `Shift+O` for Manual Settings).
- **Sandbox & Capabilities** - Kernel-enforced filesystem and network boundaries with zero config; grant scoped tool access (`docker`, `aws`, `k8s`, `ssh`, and 30+ more) only when needed.
- **Profiles & Gateways** - Isolate work and personal agent accounts, history, plugins, MCP servers, and corporate/OpenRouter/Bedrock/Vertex/Ollama gateways per repository.

Website and documentation: [getaide.dev](https://getaide.dev/) · [Features](https://getaide.dev/features/) · [v4 beta Install](docs/install.md#install-the-beta-v4) · [Capabilities](docs/capabilities.md) · [Quick Start](#quick-start)

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh   # v4 beta
brew install jskswamy/tap/aide-beta                                                         # v4 beta (Homebrew)
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sh                # v3 stable
brew install jskswamy/tap/aide                                                              # v3 stable (Homebrew)
```

---

## Why sandbox and isolate your coding agent?

Coding agents run shell commands, read files, and invoke external tools using your user account's full privileges. Running them without OS sandboxing and profile isolation creates four common risks:

- **Accidental credential exposure** - Debugging a build or deployment can cause an agent to read `~/.aws/credentials`, `~/.kube/config`, `~/.ssh`, or `.env` and send those secrets to the model context and provider logs.
- **Prompt injection and repo tampering** - Untrusted code, READMEs, dependencies, or MCP (Model Context Protocol) tool responses can steer an agent to exfiltrate files outside the repository or modify `.git/hooks` to execute code on your next commit.
- **Approval fatigue** - Reviewing hundreds of per-command permission prompts leads developers to stop reading them or pass `--dangerously-skip-permissions`, exposing the entire home directory.
- **Cross-account leakage** - Sharing one agent home directory (such as `~/.claude/`) across jobs and personal repos exposes work MCP servers, session history, and API keys inside personal projects, and vice versa.

`aide` enforces a deny-by-default sandbox natively on macOS (Seatbelt) and Linux (Landlock + seccomp, with a bubblewrap fallback on older kernels), paired with profile isolation, encrypted secrets, gateways, provisioning, and diagnostics behind one command. Your existing agent config stays untouched, and you can still run `claude`, `codex`, or any other agent directly whenever you want.

### Sandbox - OS-enforced boundaries by default

With `aide`, your agent starts inside OS-enforced boundaries with no config required (using your default agent setup until you configure profiles; example below shows a configured `work` profile):

```bash
aide --agent claude    # explicit launch shows the inline Launch HUD (bare aide opens the Launchpad)
```

```
▄▀█ █ █▀▄ █▀▀  aide · work (claude)
█▀█ █ █▄▀ ██▄  /Users/you/work/payments-service
────────────────────────────────────────────────────────────────────────────
Matched   remote match: github.com/acme/*
Provider  native login (no API keys)
Sandbox   primary (Seatbelt), network outbound only, 13 active guards
Tools     none
────────────────────────────────────────────────────────────────────────────
Launching in 3s…  Startup HUD: always · Enter/Esc launch · Ctrl+] config · Ctrl+W HUD · type to send
```

On Linux the tier reads `primary (Landlock ABI N)`.

In default code-only mode, your agent can read and edit your project, run tests, and make outbound network requests, while 13 default guards (out of 15 built-in) enforce the policy and block access to SSH keys, cloud credentials, browser data, `.env` files, `.git/hooks` writes, other terminal panes, and `aide`'s own config. (On Linux, project-local exclusions such as `.env` and `.git/hooks` inside writable directories require bubblewrap rather than Landlock; see [Platform details](docs/sandbox.md#platform-details) for the full guard list and kernel matrix.)

**Need cloud or container tools for a task?** Enable named [capabilities](docs/capabilities.md):

```bash
aide --with docker          # build and push images
aide --with docker,k8s      # deploy to your cluster
aide --with docker,k8s,gcp  # debug cloud infra too
```

Inspect the resolved posture with `aide which -v --with docker,k8s,gcp` (or `aide status --no-ui` inside the session):

```
Status › work
────────────────────────────────────────────────────────────────────────────
▎ Routing & Identity
  Profile        work [match]
  Match          remote match: github.com/acme/*
  Agent          claude → /usr/local/bin/claude
  Harness        claude (~/.claude-work)

▎ Isolation & Guards
  Tier           primary (Seatbelt)
  Network        outbound only

▎ Tools & Capabilities
  ✓ docker ← --with
      rw: ~/.docker
      env: DOCKER_CONFIG, DOCKER_HOST
  ✓ k8s ← --with
      ro: ~/.kube
      env: KUBECONFIG
  ✓ gcp ← --with
      ro: ~/.config/gcloud
      env: CLOUDSDK_CONFIG, GCLOUD_PROJECT, GOOGLE_APPLICATION_CREDENTIALS,
           GOOGLE_CLOUD_PROJECT

▎ Environment & Secrets
  • CLOUDSDK_CONFIG ← gcp
  • DOCKER_CONFIG ← docker
  • DOCKER_HOST ← docker
  • GCLOUD_PROJECT ← gcp
  • GOOGLE_APPLICATION_CREDENTIALS ← gcp ⚠ credential
  • GOOGLE_CLOUD_PROJECT ← gcp
  • KUBECONFIG ← k8s
```

Each capability grants only the paths and environment variables that tool needs (for example, Docker registry credentials, Kubernetes kubeconfig, or gcloud auth), while everything else stays blocked. Some capabilities also have to expose a credential as an environment variable rather than a scoped file path - aide flags those explicitly (see the ⚠ above) so you know what the agent can see.

**Protect what matters:**

```bash
aide cap never-allow ~/.kube/prod-config
aide cap never-allow --env PRODUCTION_DB_PASSWORD
```

Now no capability (not even `k8s`) can read your production kubeconfig. Because `never-allow` paths are added to the OS sandbox deny list, broader capabilities cannot override them. (On Linux, this holds under bubblewrap; Landlock cannot block a single file inside an already-writable directory - see [docs/capabilities.md](docs/capabilities.md#never_allow-the-hard-ceiling) for the platform-specific workaround.) The agent can access dev and staging clusters while production remains blocked:

```
Status › work
────────────────────────────────────────────────────────────────────────────
▎ Isolation & Guards
  Tier           primary (Seatbelt)
  Network        outbound only
  Never Allow    /Users/you/.kube/prod-config

▎ Tools & Capabilities
  ✓ k8s ← --with
      ro: ~/.kube
      env: KUBECONFIG

▎ Environment & Secrets
  • KUBECONFIG ← k8s
  ⊘ PRODUCTION_DB_PASSWORD (never-allow)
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

37 built-in capabilities (36 active): `aws`, `gcp`, `azure`, `docker`, `k8s`, `helm`, `terraform`, `vault`, `ssh`, `npm`, `go`, `rust`, `python`, `ruby`, `java`, `nix`, `github`, `gpg`, `gpu`, `local-services`, `terminal-browser`, 6 opt-in multiplexer capabilities (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`), and more. Or define your own.

### Unified launcher - one command, any agent

Without aide, each agent requires its own CLI flags, config format, and environment variables:

```bash
claude                                          # Anthropic API key
CLAUDE_CODE_USE_BEDROCK=1 AWS_PROFILE=work claude  # or Bedrock?
codex --provider anthropic                      # different CLI entirely
aider --model claude-3.5-sonnet                 # yet another interface
```

With aide, you configure each profile once:

```bash
cd ~/work/project && aide    # Claude with work Bedrock credentials
cd ~/oss/repo && aide        # Aider with personal Anthropic key
cd ~/scratch && aide         # auto-detects agent on PATH, zero config
```

Same command everywhere. aide resolves the right agent, credentials, and sandbox from your project directory.

### Session visibility - Launchpad, `aide status` / `aide which` / `aide doctor`, and `aide statusline`

- **Interactive Launchpad (bare `aide`) & `aide resume`:** Run bare `aide` in any repo to open the Launchpad—search past conversations (`/` filter, `?` AI search), start a new session from Row 0, hand off across harnesses (`←`/`→`), or jump straight to a live Rex, tmux, or Herdr pane. See [docs/sessions.md](docs/sessions.md) for Launchpad shortcuts, `aide resume [id|latest|-|query]`, and inline Launch HUD controls.
- **Unified inspection & diagnostics:** Run `aide status` for the interactive split-pane status TUI (`--no-ui` or `--compact` for static output), `aide which` (`-v/--verbose` for full detail) for a fast compact profile summary, and `aide doctor` for the interactive diagnostic fixer (`--no-ui` or `--fix` for scripts; under `AIDE_SANDBOX=on`, defaults to non-blocking static output unless `-i`/`--ui` or `--format json` is passed).
- **Live terminal statusline (`aide statusline`):** Renders across all supported harnesses (with first-class `statusline.enabled` toggle in Preferences & `.aide.yaml`, plus `--module issues` for active doctor issue counts):

```bash
aide statusline claude --install    # wire into Claude Code (or toggle in aide config)
```

Default TUI-grammar output:

```
aide work │ sandboxed · outbound │ bedrock │ k8s,docker │ ! 1 issues (Ctrl+])
```

**If you already have a statusline configured**, `--install` (or toggling `statusline.enabled: true` globally) wraps it instead of replacing it - your existing tool keeps running and aide's output appears alongside it. Setting `statusline.enabled: false` in a trusted `.aide.yaml` mutes output for that repo only without touching `~/.claude*/settings.json`.

**Configurable:** reorder modules, swap icons, or silence individual states in `~/.config/aide/config.yaml` or `.aide.yaml`. See [CLI Reference](docs/cli-reference.md#aide-statusline) and [Configuration](docs/configuration.md).

### Mid-session permission controls (`Ctrl+]` / `Ctrl+B m`) and `--resume`

On interactive terminals, `aide` runs a lightweight supervisor around the agent (pass `--no-session-host` to disable):

- **Press `Ctrl+]`** (or `Ctrl+B m` outside `$TMUX`; `Ctrl+B i` opens `6:Health` directly) to open the responsive 6-tab Quick Menu (`1 Ask`, `2 Switch`, `3 Tools`, `4 Provider`, `5 Usage`, `6 Health`) with browse-first `1 Ask` (zero eager helper spawn), unified `2 Switch` (`Active` and `Switch` sub-tabs with `+ Start new conversation`, current active session handoff, and past conversations), `[High Access]` risk badges, explicit per-grant scope labels, embedded `Posture & Live` / `Health & Doctor` / `Diagnostics` sections, and `Shift+O` handoff to Manual Settings. Inside `$TMUX`, `aide` automatically disables its implicit `Ctrl+B` prefix unless explicitly configured so `Ctrl+B d` never detaches tmux.
- **Quick-stage denied paths**: `aide` tracks permission denials across the entire generation and lets you press `Tab` to stage the matching capability or path grant.
- **Human-confirmed restart**: Running sandboxes are never weakened in place. Applying staged changes validates the policy (routing any YubiKey PIN/touch prompt inline inside the modal), asks for keyboard confirmation, and restarts the agent into a fresh sandbox via `aide --resume` across all 12 supported agents (`libghostty-vt` terminal shadow restores child output cleanly).

### Interactive settings (`aide config`, `aide init --ui`) and `aide usage`

Run `aide config` to open directly into the full-width Chat-first configuration assistant (lazy helper startup, `Shift+O` to switch to Manual Settings, `?` to return to Chat). Run `aide config --manual` (or `aide config <section>`, `aide config setup`, `aide init --ui`, or press `Shift+O` inside the Quick Menu) to open the 9-route Manual Settings dashboard and guided 3-step First-Run Setup covering profiles, match rules, tools, AI providers, folder/env/protection isolation, Always Blocked rules, isolation presets, health/sync/mux preferences (including `show_info` and `statusline.enabled`), and cross-profile usage reporting.

Run bare `aide usage` on an interactive terminal to open the 4-view usage dashboard (overview KPIs, trend charts and calendar heatmap, agent/model/profile breakdown, and searchable sessions). Pass `--raw`, pipe output, or pass explicit subcommands like `aide usage daily` for plain-text output.

### Multiplexer control and integrations (`aide session`, `aide restart`, `aide mux`)

Inspect, stage, apply, open tabs (`aide session open --tab status --section health`), or restart a running session from another pane with `aide session` and `aide restart`. Install native keybindings for Rex, Herdr, tmux, WezTerm, Zellij, or kitty with `aide mux <tool> install`. Control sockets are isolated from the sandboxed agent and its subprocesses, and applying permission changes always requires human confirmation. See [docs/multiplexers.md](docs/multiplexers.md) and [DESIGN.md](DESIGN.md) for protocol and security details.

### Reproducibility - secrets that don't leak

Without aide:

```bash
# Accidental secret leak
echo 'ANTHROPIC_API_KEY=sk-ant-...' >> .env
git add -A && git commit -m "update config"  # oops
```

Storing plaintext API keys in `.env` files or wrapper scripts risks accidental commits and requires manual setup on every new machine.

With aide, secrets are encrypted at rest with the `age` encryption tool (via SOPS) and never exist as plaintext on disk:

```bash
aide secrets create personal --age-key age1abc...   # encrypted with your key
```

Config and encrypted secrets live in git. Clone your config on a new machine and you're done. No shared secrets, no plaintext on disk.

## Quick Start

Install the **v4 beta** (Launchpad, chat-based conversation search, chat-first `aide config`, inline YubiKey unlock, live multiplexer pane jump):

```bash
# Install script (latest beta)
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh

# Or Homebrew (separate beta cask)
brew install jskswamy/tap/aide-beta
```

Or install the **stable (v3)** release:

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sh
# or: brew install jskswamy/tap/aide
```

Then run `aide` in any repository to open the Launchpad, or `aide config` to configure policies by asking:

```bash
cd your-project && aide          # Launchpad: start new, search (?), resume, hand off, or jump live
aide resume -l                   # Jump straight to your latest conversation
aide config                      # Chat-first settings (Shift+O or --manual for forms)
```

Other install methods (Homebrew, Nix, release binaries, source), verifying the install, first commands, and upgrading are in [docs/install.md](docs/install.md).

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
4. Secrets decrypt in-process via [sops](https://github.com/getsops/sops) (Mozilla's secrets-encryption tool) using [age](https://github.com/FiloSottile/age) keys. Secrets are never written to disk.
5. Capabilities translate to sandbox rules - each `--with` flag unlocks specific tool access while keeping everything else locked.
6. aide applies the sandbox via the platform-native enforcer - macOS Seatbelt, or Linux Landlock + seccomp (kernel ≥ 5.13, with full network port enforcement on kernel ≥ 6.7) - and execs the agent inside it. When Landlock is unavailable, bubblewrap provides filesystem isolation, `network: none` enforcement, and project-local `.env`/`.git/hooks` blocks. **If neither Landlock nor bubblewrap is available, aide logs a warning and launches the agent without OS-level isolation rather than refusing to run** - run `aide sandbox show` to confirm your active tier before trusting it. See [Supported Linux tier](docs/sandbox.md#supported-linux-tier-minimum-system-requirements) for details.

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
| `python` | Python toolchain, with variants `uv`, `pyenv`, `conda`, `poetry`, `venv` (default) |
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
default_profile: personal
```

```yaml
# ~/.config/aide/profiles/personal.yaml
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
  anthropic-key: {backend: age, store: personal, key: anthropic_api_key, env: [ANTHROPIC_API_KEY], agents: [aider]}
default_credentials: [anthropic-key]
```

Profiles match git remote URL patterns and directory path globs. The most specific match wins. `default_profile` is the fallback. See [docs/configuration.md](docs/configuration.md) for the full reference.

## Gateways

Point Claude, Pi, Oh My Pi, OpenCode, or Codex at a hosted service, a company proxy, or a local model server without hand-editing YAML:

```bash
aide gateway add corp --url https://llm.example.com --profile work
aide gateway use corp --agent claude --profile work  # choose it; aide never picks for you
aide --gateway none                        # this launch uses Claude's own login
```

The key is stored age-encrypted, each agent's config gets an `aide-<name>` entry that names a variable and never the key, and `gateway_choice:` records which gateway each agent uses. By default a custom gateway serves all five gateway agents (`claude`, `pi`, `omp`, `opencode`, `codex`); pass `--agents` to restrict it. Adding a gateway never changes how existing launches authenticate. When `claude` or `codex` has gateways marked and no choice, aide opens a picker on a terminal and exits with code `78` in a script. See [Gateways in docs/configuration.md](docs/configuration.md#gateways).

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
Without it, every `claude` invocation reads from one shared `~/.claude/` directory: work and personal plugins collide, client A's session history appears in client B's repository, and experimental MCP servers load in production projects.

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

**Docker / CI:** copy the config into the image, but inject the age key at runtime, not build time - an `ENV` or `ARG` with the key becomes part of the image's layer history. Requires the agent binary (e.g. `claude`) to be installed and on PATH.

```dockerfile
COPY aide-config/ /root/.config/aide/
```

```bash
docker run -v "$HOME/.config/sops/age/keys.txt:/run/secrets/age-keys.txt:ro" \
  -e SOPS_AGE_KEY_FILE=/run/secrets/age-keys.txt your-image \
  aide --agent claude -- -p "run tests"
```

Mount the key file rather than passing the key with `-e SOPS_AGE_KEY=...`, which shows it in `ps` and `docker inspect`.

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

`--diagnose` switches the exec strategy from `syscall.Exec` (process replacement) to fork+exec so aide can stay alive to gather post-mortem data. Default runs are unaffected. `--diagnose-trace` is macOS-only.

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
