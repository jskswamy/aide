# Profiles

## What is a Profile

A profile binds an agent, credentials, and sandbox policy to a set of directories or git remotes. When you run `aide`, it resolves which profile applies to your current working directory and launches the correct agent with the right environment.

Each profile lives in its own flat YAML file under `~/.config/aide/profiles/<name>.yaml`, with global defaults in `~/.config/aide/config.yaml`:

```yaml
# ~/.config/aide/config.yaml
default_profile: work
agents:
  claude:
    binary: claude
```

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
secret: work
match:
  - path: ~/work/*
  - remote: "github.com/acme/*"
config_dir_name: work      # claude runs from ~/.claude-work
gateways:
  anthropic: {preset: anthropic, store: work, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
```

A profile file accepts these keys: `agent`, `icon`, `secret`, `env`, `match`, `sandbox`, `capabilities`, `yolo`, `config_dir_name`, `config_dir`, `config_dirs`, `gateways`, `gateway_choice`, `credentials`, `default_credentials`, `mcp_servers`, `plugins`, and `hooks`. Unknown keys fail validation. See [Configuration](configuration.md) and [Gateways](configuration.md#gateways) for `credentials` (plain environment-variable secrets) and gateway settings.

## Match Rules

Two rule types select a profile based on the current working directory or git remote.

**Path rules** match the working directory. Tilde expands to the home directory.

```yaml
match:
  - path: ~/work/*        # any subdirectory of ~/work
  - path: ~/work/acme     # exact path; also matches its subdirectories, at a higher score than a glob
  - path: ~/clients/**    # recursive glob
```

**Remote rules** match the git remote URL. Each rule is checked against the `origin` remote unless `remote_name` selects another one; a rule with `remote_name: upstream` matches only the `upstream` remote.

```yaml
match:
  - remote: "github.com/acme/*"
  - remote: "github.com/acme/api"      # exact match
  - remote: "*.internal.corp/*"
    remote_name: upstream
```

Remote URLs and non-glob rules are normalized to `host[:port]/org/repo` before comparison, so SSH (`git@host:org/repo.git`), `ssh://` and `https://` forms all match the same rule. The host is lowercased, a trailing `.git` or `/` is dropped, a port is kept unless it is the scheme's default (`ssh://git@git.example.com:2222/org/repo.git` becomes `git.example.com:2222/org/repo`, while `ssh://git@github.com:22/org/repo.git` becomes `github.com/org/repo`), and user names, passwords or tokens embedded in the URL are discarded. Match reasons shown by `aide which`, `aide status` and the launch banner never include those credentials either. `aide profile bind` saves remote rules in this normalized form.

Both `path:` and `remote:` patterns are validated interactively in `aide config` (`General & Auto-Switch` -> `Match Rules`): patterns cannot be empty after trimming whitespace, and glob patterns (containing `*`, `?`, `[`, or `{`) must parse as valid globs. Remote patterns are canonicalized before glob validation.

## Resolution Order

aide scores every match rule and picks the highest-scoring profile:

| Match type   | Base score | Tiebreaker |
|--------------|-----------|------------|
| Exact path   | 300 | + pattern length |
| Exact remote | 250 | + pattern length |
| Glob path    | 200 | + pattern length |
| Glob remote  | 100 | + pattern length |

An exact remote match (`remote: "github.com/acme/api"`) deliberately outranks a glob path match - it's more specific even though it's not a path rule. Longer patterns beat shorter patterns within the same tier. When two profiles still score equally, the one whose name sorts first wins. If no rule matches, `default_profile` is the fallback.

`.aide.yaml` does not add a fifth scoring tier - it's a field-by-field override merged on top of whichever profile wins the scoring above (some fields, like `env`, merge additively; others replace only if set). See [Per-Project Override](#per-project-override) below.

## Per-Project Override

Place `.aide.yaml` at the project root to override fields in the resolved profile for that project. aide merges it on top of the matched profile.

```yaml
# .aide.yaml
agent: claude
env:
  NODE_ENV: development
sandbox:
  writable_extra:
    - /tmp/build
```

Env variables merge additively; the project override wins on key conflicts. Sandbox `_extra` lists, `unguard`, `env_deny`, and sanitized `env_allow` also merge additively (`.aide.yaml` `sandbox.env_allow` cannot admit pinned, cloud, multiplexer, or provider credentials, and `sandbox.clean_env: true` cannot be downgraded to `false`). All other fields (including `yolo`) replace the matched value when set. `.aide.yaml` cannot set `secret:`: the secret store belongs to the profile.

## Capabilities

The `capabilities` field activates named capabilities for a profile. Capabilities grant the sandbox additional permissions (filesystem paths, environment variables, network access) for specific tools.

```yaml
# ~/.config/aide/profiles/infra.yaml
agent: claude
match:
  - path: ~/infra/*
capabilities: [docker, k8s, aws]
secret: work
```

See [Capabilities](capabilities.md) for details on built-in and custom capabilities.

## Managing Profiles

```
aide profile list                         # list all profiles
aide profile create                       # create a new profile interactively
aide profile create work --agent claude --here  # scripted: create and bind CWD
aide profile bind work                    # attach this folder (interactive scope menu on TTY)
aide profile bind work --scope org        # bind all repos in the current git remote org
aide profile bind work --scope path       # force exact folder path match
aide profile set-secret personal          # set secret (auto-detects CWD)
aide profile set-secret work --profile work
aide profile remove-secret                # clear secret (auto-detects CWD)
aide profile set-default work             # change the default fallback
aide profile rename work work-acme        # rename (updates default_profile too)
aide profile remove personal              # delete a profile
```

`aide profile list` marks the default profile:

```
personal
  Agent:  claude
  Match:  ~/personal/*

work (default)
  Agent:  claude
  Secret: work
  Match:  ~/work/*
```

For interactive editing, run `aide config` and open the Switch Profile modal anytime with `p` (supporting `n`/`+` to create, `s`/`*` to set default, and `D` safe profile deletion with a `default_profile` replacement picker when deleting the current default). Profile-scoped routes split across six sidebar views under `PROFILE (<active>)`:

- **`Overview`**: Plain-English summary sheet, `[? Ask Agent]` quick launch, and route jumps (`:`).
- **`Ask Agent`**: Full-canvas, profile-bound configuration chat (`aide config chat [--agent <name>]`, or global `?` / top-bar `[? Ask Agent]`) for staging capabilities, custom tools, paths, env vars, guards, match rules, and default agent changes.
- **`General & Auto-Switch`**: Default agent, native settings folder (`config_dir_name`), approval mode, default fallback toggle, and `Auto-Switch Match Rules` (with directory path autocomplete).
- **`Tools & Integrations`**: Enable/disable built-in or custom capabilities (`+ New Custom`) on the active profile, or press `?` (`?:ask agent`) to open the profile-scoped Permission Assistant.
- **`AI Providers & Keys`**: Configure providers/gateways, endpoints, and masked API key entry (routing hardware-key encryption through an in-TUI YubiKey PIN/touch modal).
- **`Access & Isolation`**: Switch isolation posture (`Standard`, a shared preset under `Isolation Presets`, `Custom`, or `Disabled`), press `?` (`?:ask agent`) for profile-scoped permission proposals, and manage `[Folders | Environment | Protections]`; editing rules on a `Standard` or preset-backed profile automatically detaches and forks a `Custom` copy in the staged draft with an info banner (reviewable in `w` before saving).

Profile-scoped headless queries (`?:ask agent`) and cross-harness conversation search (`aide session history`, `Ctrl+]` `4:Sessions › History`) strictly respect profile isolation: `claude`, `codex`, `pi`, `omp`, and `opencode` are eligible on every profile, while `agy` is eligible on the built-in `default` profile only.

Changes accumulate in the session draft until confirmed in the `w` Review & Save diff modal (which pins privilege-widening and secret-key warnings before saving).

## Creating and Binding in One Step

`aide profile create <name> --here` creates a profile and binds the current folder in one step. When the config has no `default_profile`, creating a profile sets it to `default`; it never changes an existing `default_profile`.

```
aide profile create work --agent claude --here                       # create and bind CWD
aide profile create work --agent claude --secret-store work --here   # also attach a secret
aide profile create work --agent claude --no-here                    # create without binding
aide profile bind work                                               # bind CWD to an existing profile
```

For a glob such as `~/work/*`, edit `match:` in the profile file.

## Codex identities and native settings

Use separate native homes for personal, work, or client identities:

```yaml
# ~/.config/aide/config.yaml
default_profile: personal
```

```yaml
# ~/.config/aide/profiles/personal.yaml
agent: codex
config_dir_name: personal
```

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
config_dir_name: work
```

`aide --profile work --agent codex` launches Codex with
`CODEX_HOME=~/.codex-work`, even though work normally launches Claude.
The personal profile uses `~/.codex-personal`. Applicable credential routes
provide the selected keys and endpoint settings. When none of the default
or saved routes applies to Codex, aide still launches it in the work home
and notes that it uses its own login. Use the agent's native login flow
there; aide does not borrow the personal or global login.

An explicitly incompatible `--gateway` selection or a failure to load
a selected credential remains an error. A missing applicable default is
different from a broken selected credential.

Codex settings remain native. For example:

```sh
aide --profile work --agent codex -- --profile deep-review
```

aide selects the work identity and passes `--profile deep-review` unchanged
to Codex. Codex loads the named settings according to its installed version
from the selected home; aide does not create or remember those settings.
Provider and model compatibility also belongs to the agent: supplying a
key or endpoint does not make an unsupported provider compatible.

Codex's real-account isolation admission is still
[pending verification](profiles-verification.md#codex). Automated launcher
checks establish environment and argument handling, not native login,
keyring, refresh, or concurrent-account behavior.

## Multi-Account Setups

A common need is keeping a personal and a work Claude account side by
side - different API keys or logins, different MCP servers, separate
conversation history, no cross-contamination. aide composes two
primitives to make this clean:

You can also create, edit, delete, and test profile settings and match rules interactively in `aide config` (`General & Auto-Switch` and `p` Profile Switcher).

1. **One native config dir per profile.** `config_dir_name: work` (validated as `[a-zA-Z0-9_-]{1,64}` or empty to clear back to default)
   makes aide set the agent's config-dir variable
   (`CLAUDE_CONFIG_DIR=~/.claude-work`, `CODEX_HOME=~/.codex-work`,
   ...) at launch, sync, adopt and list, so each profile keeps its own
   login, settings, MCP servers and history.
2. **One secret store per account** when you use API keys, chosen
   with a [gateway](configuration.md#gateways) (`gateway_choice:`). Without one, the agent uses the
   native login stored in that profile's config dir.

**Walkthrough - personal + work.**

Create one encrypted secret per account (see [Secrets - Quick
Start](secrets.md#quick-start-llm-api-keys-and-profile-secrets) for the
editor flow):

```sh
aide secrets create personal --age-key age1abc...
aide secrets create work     --age-key age1xyz...
```

Then declare the two profiles:

```yaml
# ~/.config/aide/config.yaml
default_profile: personal
```

```yaml
# ~/.config/aide/profiles/personal.yaml
agent: claude
match: [{path: ~/personal/*}]
secret: personal
config_dir_name: personal
gateways:
  anthropic: {preset: anthropic, store: personal, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
```

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
match: [{path: ~/work/*}]
config_dir_name: work      # native login only, no API key
```

The first launch in each tree signs Claude Code in (or uses the key)
inside the matching config dir; from then on aide picks the right
state directory automatically based on CWD.

```sh
cd ~/personal/some-project && aide   # uses ~/.claude-personal
cd ~/work/some-project    && aide    # uses ~/.claude-work
aide --profile work                  # this launch only, from anywhere
```

Resulting layout:

```
~/.config/aide/secrets/personal.enc.yaml
~/.claude-personal/   ← Claude Code state for personal account
~/.claude-work/       ← Claude Code state for work account
```

The same pattern extends to N accounts (client-x, oss, ...) - just
add more profile blocks. Two profiles that would resolve to the same
config dir stop with `profiles share a native config dir`.

Per-profile login isolation for each agent is being verified by hand
on macOS and Linux; the steps and their status are in
[profiles-verification.md](profiles-verification.md).

To install skills and other Skillshare resources into each profile's
own config dirs, see [Skillshare](skillshare.md).

## Upgrading from v1–v3 configurations

In `v4.0.0`, aide enforces the modular file layout (`config.yaml`,
`sandbox.yaml`, `provisioning.yaml`, and `profiles/<name>.yaml`) and
rejects retired `v1`–`v3` YAML keys (`contexts:`, `default_context:`,
monolithic inline sections in `config.yaml`, and `profile:`,
`profile_dir:`, `base_url:`, `harnesses:`, or legacy gateway provider
entries under `credentials:` in profile files) at load time.

If you have an unmigrated `v1`–`v3` configuration, run
`aide config migrate --write` with an `aide v3.x` binary before
upgrading, or update your YAML files manually per the `v4.0.0` release
notes (moving `contexts:` entries into flat `profiles/<name>.yaml` files,
renaming `profile:`/`profile_dir:`/`base_url:`/`harnesses:` to
`config_dir_name:`/`config_dir:`/`url:`/`agents:`, and moving
gateway-capable providers from `credentials:` into `gateways:`).

## Default Profile

The default profile is the fallback when no match rule applies. Change it at any time:

```
aide profile set-default personal
```

`aide profile list` shows it with a `(default)` marker.

## Inspecting

`aide which` prints the compact status card without starting the agent. It shows the matched profile, the reason for the match, the agent, the provider summary, the sandbox tier, and active tools:

```
$ aide which
aide · work (claude → /usr/local/bin/claude · ~/.claude-work)
────────────────────────────────────────────────────────────────────────────
Matched   path glob match: ~/work/*
Provider  none configured
Sandbox   primary (Seatbelt), network outbound only, 13 active guards
Tools     none
```

`aide which -v` (`--verbose`) or `aide which --resolve` prints the full static status report (`Status › work`), including gateway choices per harness, active/skipped guards, capabilities, and (with `--resolve`) resolved secret keys and redacted environment variable values.
