# Environment Variables

## Env Vars Live on Profiles

Agent definitions are binary-only. All env vars, secrets, and settings belong on
the profile. The same `claude` binary uses different API keys in different profiles:

```yaml
# ~/.config/aide/config.yaml
agents:
  claude:
    binary: claude
```

```yaml
# ~/.config/aide/profiles/personal.yaml
agent: claude
env:
  GITHUB_TOKEN: "{{ .secrets.personal_key }}"
```

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
env:
  GITHUB_TOKEN: "{{ .secrets.work_key }}"
```

## Literal Values

Pass a plain string and aide forwards it unchanged. No secrets file required:

```yaml
env:
  AWS_PROFILE: "work"
  AWS_REGION: "us-east-1"
```

## Template Syntax

Three variables are available inside `{{ }}` expressions:

- `{{ .secrets.key_name }}` resolves to the value of `key_name` from the encrypted secrets file.
- `{{ .project_root }}` resolves to the git repository root, or cwd if not in a repo.
- `{{ .runtime_dir }}` resolves to an ephemeral temp directory recreated on each launch.

Example using all three:

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
secret: work
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
  PROJECT_ROOT: "{{ .project_root }}"
  AGENT_TMPDIR: "{{ .runtime_dir }}"
```

## Setting Env Vars

`aide env set KEY VALUE` writes a literal value to the project's `.aide.yaml`. Add `--global` to write to the CWD-matched profile instead, and `--profile <name>` (which requires `--global`) to target a different profile:

```sh
aide env set AWS_PROFILE work                          # project .aide.yaml
aide env set AWS_REGION us-east-1 --global             # matched profile
aide env set CONTEXT_VAR value --profile work --global # profile "work"
```

## Referencing Secrets in Env Vars

Use `--secret-key` to write a template expression that references a key in the
profile's secret store, rather than a raw value. `--global` is required because
secrets are profile-scoped:

```sh
aide env set GITHUB_TOKEN --secret-key github_token --global
aide env set GITHUB_TOKEN --secret-key github_token --profile work --global
aide env set GITHUB_TOKEN --pick --global
```

The profile must already have a secret store bound (via
`aide profile set-secret <name>`) before using `--secret-key` or `--pick`. To
read from a different store without changing the profile binding, pass
`--secret-store <name>` explicitly alongside `--secret-key` or `--pick`.

Pass `--pick` instead of `--secret-key` to open an interactive picker. aide
decrypts the secrets file and presents available keys to choose from.

## Listing Env Vars

`aide env list` shows all env vars for the CWD-matched profile with source annotations:

```
Profile: work
  GITHUB_TOKEN   ← secrets.github_token
  AWS_REGION          = us-east-1
  PROJECT_ROOT        ← project_root
  AGENT_TMPDIR        ← runtime_dir
```

Use `--profile` to target a specific profile:

```sh
aide env list --profile work
```

## Removing Env Vars

`aide env remove KEY` deletes an env var from the project's `.aide.yaml`. Add `--global` to delete from the CWD-matched profile, and `--profile <name>` (with `--global`) to target another profile:

```sh
aide env remove AWS_PROFILE
aide env remove GITHUB_TOKEN --global
aide env remove AWS_REGION --profile work --global
```

## Gateway Keys, Protocol Tokens, and Multiplexer Vars

aide removes provider keys (`ANTHROPIC_API_KEY`, `OPENROUTER_API_KEY`,
and every key a gateway preset knows) and any inherited `AIDE_GW_*`
variable from the environment the agent inherits. A key exported in your
shell therefore reaches a harness only through a gateway you chose, which
injects it as `AIDE_GW_<NAME>_KEY`. Provider endpoints and cloud
switches (`ANTHROPIC_BASE_URL`, `CLAUDE_CODE_USE_BEDROCK`) belong in a
[gateway](configuration.md#gateways), not in `env:`.

In addition, every launch scrubs:

- `OSC7577_TOKEN`: pinned unconditionally as an internal terminal-resume
  protocol token. It cannot be re-admitted by any capability, `env:`,
  `credentials:`, or `clean_env: false`. When `sessionhost` runs, the child
  receives a fresh per-run `innerToken` instead of the outer multiplexer token.
- Multiplexer control variables (`REX_*`, `HERDR_*`, `TMUX*`, `WEZTERM_*`,
  `ZELLIJ*`, `KITTY_*`): scrubbed by default so sandboxed agents cannot reach
  parent terminal multiplexer sockets. Re-admitted only when the matching
  opt-in capability (`--with rex`, `herdr`, `tmux`, `wezterm`, `zellij`,
  or `kitty`) is active.

## Clean Env Mode

Enable with `--clean-env` at launch or `clean_env: true` in the sandbox config.
The agent starts with only aide-injected vars. aide preserves standard vars (`PATH`, `HOME`,
`USER`, `SHELL`, `TERM`, `LANG`, `TMPDIR`, `XDG_RUNTIME_DIR`, `XDG_CONFIG_HOME`) and strips
all other inherited shell environment.

To allow or strip specific inherited host variables, configure `sandbox.env_allow`
and `sandbox.env_deny` using exact names (`NAME`) or trailing prefix wildcards
(`PREFIX_*`):

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
sandbox:
  clean_env: true
  env_allow: ["MY_TOOL_*", "GOPATH"]
  env_deny: ["MY_TOOL_SECRET", "AWS_*"]
```

- `sandbox.env_allow` permits matching host variables when `clean_env: true` is active
  (it cannot admit `never_allow_env`, `scrub_env`, or pinned provider/protocol keys).
- `sandbox.env_deny` strips matching inherited host variables even when `clean_env` is
  `false`, and overrides `env_allow`. Explicit profile `env:`, `credentials:`, and
  `gateways:` bindings remain exempt unless blocked by `never_allow_env`.

See [Policy and guard configuration fields](sandbox.md#policy-and-guard-configuration-fields)
for the full three-tier precedence and `.aide.yaml` constraints.

Clean env mode prevents credential leakage from the parent shell and makes the
agent's environment predictable and controlled within a given configuration.
