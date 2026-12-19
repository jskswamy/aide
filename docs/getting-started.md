# Getting Started with aide

aide picks the right AI coding agent and credentials for each project directory.
Run `aide` in any project and it resolves which agent to launch and which secrets to use.

## Zero Config

If one agent is on PATH, bare `aide` opens the interactive **Launchpad** (with
`+ New conversation` on Row 0 and recent conversations below; press `Enter` to
launch sandboxed, or `Esc`/`Ctrl+C` to quit) using the agent's own login (shell
provider API keys are scrubbed by `envscrub` by default; use `aide gateway` or
`aide config` to store and inject API keys). Explicit launch flags such as
`--agent` skip the Launchpad and show the inline pre-spawn Launch HUD:

```
$ aide --agent claude
▄▀█ █ █▀▄ █▀▀  aide · default (claude)
█▀█ █ █▄▀ ██▄  /Users/you/projects/my-app
────────────────────────────────────────────────────────────────────────────
Matched   default
Provider  native login (no API keys)
Sandbox   primary (Seatbelt), network outbound only, 13 active guards
Tools     none
────────────────────────────────────────────────────────────────────────────
Launching in 3s…  Startup HUD: always · Enter/Esc launch · Ctrl+] config · Ctrl+W HUD · type to send
```

The launch uses the built-in `default` profile, which aide creates on first
run. On Linux the sandbox line reads `primary (Landlock ABI N)`.

If several agents are on PATH, an interactive terminal lists them and asks
which one the `default` profile should use. In a script aide picks one
without asking. To choose for a single launch, use `--agent`:

```
$ aide --agent codex
```

To skip the agent's built-in permission prompts while keeping the OS sandbox active, add `--auto-approve`:

```
$ aide --auto-approve
```

This injects the agent-specific approval flag (for example,
`--dangerously-skip-permissions` for Claude or `--approve-for-me` for
Codex). To enable it for a profile, set `yolo: true` in the profile file.
Use `--no-auto-approve` to override a config-level setting.

aide's `sandbox:` policy is enforced by its OS sandbox and is not translated
into Codex's separate `--sandbox` option. Pass native Codex options after
`--` when you want Codex to apply them as well.

## First-Time Setup

Run `aide config` to open the **Chat-first** configuration UI (press `Shift+O` to switch to the 9-route Manual Settings dashboard, and `?` to toggle back), or run `aide config --manual` (or `aide config setup`, or `aide init --ui`) to open Manual Settings / the guided 3-step First-Run Setup directly. It handles agent selection, age/YubiKey setup and initial API key encryption, profile match rules, tools & integrations (`c`/`e`/`R` for drill-down capability editing), folder/environment isolation rules, global Always Blocked ceilings and isolation presets, health & sync checks, and `ccusage` spend reporting using mux-safe single-key shortcuts (`p`, `:`, `w`, `Tab`/`h`/`l`, `j`/`k`, `[`/`]`, `a`/`A`/`x`/`e`/`d`/`u` for inline rule add/edit/remove/undo, `C` for clean-env defaults, `a`/`v` for `Always Blocked` folder/env blocks, `Esc`, and `b` for the narrow `<88`-column drawer).

During an interactive agent session, press `Ctrl+B m` (configurable via `preferences.prefix` / `preferences.bindings`) or `Ctrl+]` (`preferences.tui_key`) to open the Mid-Session Quick Menu (or press `Shift+O` inside it to open Manual Settings), or use `aide resume` / `aide --resume` to resume a previous session.

```
$ cd ~/work/myproject
$ aide config            # Chat-first config UI (Shift+O for Manual Settings)
$ aide config --manual   # 9-route Manual Settings dashboard
$ aide init --ui         # open directly on the 3-step First-Run Setup modal
```

## Using Capabilities

Capabilities grant the sandbox additional permissions (filesystem paths, environment variables, network access) for specific tools like Docker, Kubernetes, or AWS.

For session-scoped capabilities, use `--with`:

```
$ aide --with k8s,docker
```

For persistent capabilities, add them to a profile in config:

```yaml
# ~/.config/aide/profiles/infra.yaml
agent: claude
capabilities: [docker, k8s, aws]
```

See [Capabilities](capabilities.md) for details on built-in and custom capabilities.

## Creating Config Manually

`aide init` creates a minimal modular config without the full wizard:

```
$ aide init
Welcome to aide! Let's set up your configuration.

Detected agents on PATH: claude
Primary agent (default: claude):
Set up secrets? (y/N): n

Created /home/user/.config/aide/config.yaml and /home/user/.config/aide/profiles/default.yaml

Next steps:
  aide                     Launch claude
  aide profile bind <name> Attach this folder to an existing profile
  aide secrets create      Set up encrypted secrets
  aide agents add <name>   Register another agent
```

`aide init` writes two files. `config.yaml` holds the default profile and the agents found on PATH:

```yaml
default_profile: default
agents:
  claude:
    binary: claude
```

`profiles/default.yaml` holds the `default` profile:

```yaml
# ~/.config/aide/profiles/default.yaml
agent: claude
```

If a config already exists, `aide init` stops with an error. Pass `--force` to overwrite it; aide backs up the old files first.
Add secrets, environment variables, gateways, and match rules by editing the profile file directly.

## Folders with No Matching Profile

When no profile's `match:` rules cover the current folder, aide uses the
built-in `default` profile. It always exists and it uses each agent's own
config directory (`~/.claude`, `~/.codex` and so on). Bare `aide` opens the
Launchpad with `Matched   default`; passing `--agent claude` launches directly
with the inline Launch HUD:

```
$ aide --agent claude
▄▀█ █ █▀▄ █▀▀  aide · default (claude)
█▀█ █ █▄▀ ██▄  /Users/you/projects/my-app
────────────────────────────────────────────────────────────────────────────
Matched   default
Provider  native login (no API keys)
Sandbox   primary (Seatbelt), network outbound only, 13 active guards
Tools     none
────────────────────────────────────────────────────────────────────────────
Launching in 3s…  Startup HUD: always · Enter/Esc launch · Ctrl+] config · Ctrl+W HUD · type to send
```

To make this folder resolve to a profile you already have (say `work`), bind it:

```
aide profile bind work
```

By default `bind` matches by git remote URL when the folder is a git repo with
an `origin` remote - so the same profile resolves correctly for any worktree
or fresh checkout of the same repo.

Other ways to change what an unmatched folder gets:

```
aide profile create [name]              # create a new profile for this folder
aide --profile <name> -- <agent-args>   # launch once without persisting
aide profile set-default <name>         # use another profile for unmatched folders
```

## Using a Gateway

To run an agent against a hosted service or company gateway instead of
its own login, register it and choose it:

```
$ aide gateway add corp --url https://llm.example.com
$ aide gateway use corp --agent claude
```

By default, a custom gateway serves all five gateway agents (`claude`,
`pi`, `omp`, `opencode`, `codex`), translating the wire protocol and `/v1`
path per agent internally; pass `--agents` to restrict it. aide never selects a gateway for you. When `claude` or `codex` has gateways
marked and no choice, aide shows a picker on a terminal and exits with code
`78` in a script. See [Gateways](configuration.md#gateways).

## Creating a Profile

`aide profile create` creates a new profile with an interactive wizard (TTY) or
fully scripted flags (non-TTY):

```
# Interactive wizard
$ aide profile create

# Non-interactive - name, agent, and cwd binding all specified
$ aide profile create work --agent claude --here

# Non-interactive - skip binding the current folder
$ aide profile create work --agent claude --no-here
```

When the config has no `default_profile`, creating a profile sets it to `default`. Creating a profile never changes an existing `default_profile`; use `aide profile set-default <name>` for that.

## Binding a Directory to an Existing Profile

`aide profile bind` attaches the current folder to a profile that already exists. On an interactive terminal inside a git repository, it lets you choose whether to bind just this repository, a parent team/subgroup, the entire organization, or the folder path:

```
$ cd ~/work/myproject
$ aide profile bind work
Select match scope:
  [1] This repository only (github.com/acme/myproject) (default)
  [2] All repositories in github.com/acme/*
  [3] This folder path only (/home/user/work/myproject)
Choose [1]: 2
Bound this folder to profile "work" (matched by remote github.com/acme/*)
```

Use `--scope` (`repo`, `org`, `<org>/<team>`, or `path`) to select a scope directly without prompting:

```
$ aide profile bind work --scope org
Bound this folder to profile "work" (matched by remote github.com/acme/*)

$ aide profile bind work --scope path
Bound this folder to profile "work" (matched by path /home/user/work/myproject)
```

## Binding a Directory with a New Profile

To create a profile and bind the current folder in one step, pass `--here` to `aide profile create`:

```
$ cd ~/work/myproject
$ aide profile create myproject --agent claude --here
Created profile "myproject" (agent: claude).
Bound this folder (matched by path /home/user/work/myproject).
```

Useful flags:

```
--secret-store work    Attach a named secrets file
--no-here              Create the profile without binding this folder
```

To match a glob such as `~/work/*`, edit `match:` in the profile file (see [Profiles](profiles.md#match-rules)).

## Your First Multi-Profile Setup

Two profiles: work uses AWS Bedrock, personal uses a direct API key.

```
# Work profile: claude with Bedrock credentials
$ aide secrets create work --age-key age1abc...
Created secrets/work.enc.yaml

$ aide profile create work --agent claude --secret-store work --no-here

# Personal profile: claude with Anthropic API key
$ aide secrets create personal --age-key age1abc...
Created secrets/personal.enc.yaml

$ aide profile create oss --agent claude --secret-store personal --no-here

# Set default for unmatched directories
$ aide profile set-default oss
```

Edit the profile files under `~/.config/aide/profiles/` to add match rules and env var templates that pull values from secrets:

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
secret: work
match:
  - path: ~/work/*
env:
  AWS_PROFILE: "{{ .secrets.aws_profile }}"
```

```yaml
# ~/.config/aide/profiles/oss.yaml
agent: claude
secret: personal
match:
  - path: ~/oss/*
env:
  GITHUB_TOKEN: "{{ .secrets.github_token }}"
```

Select Bedrock for the work profile with a gateway; Bedrock is never set through `env:`:

```
$ aide gateway add bedrock --region us-east-1 --profile work
$ aide gateway use bedrock --agent claude --profile work
```

## Verifying

`aide which` prints a compact status card without starting the agent (pass `-v` / `--verbose` or `--resolve` for the full breakdown including gateways and guards). It shows which profile matched and why:

```
$ cd ~/work/myproject
$ aide which
aide · work (claude → /usr/local/bin/claude · ~/.claude-work)
────────────────────────────────────────────────────────────────────────────
Matched   path glob match: ~/work/*
Provider  none configured
Sandbox   primary (Seatbelt), network outbound only, 13 active guards
Tools     none
```

On an interactive terminal, `aide doctor` opens the interactive diagnostic TUI (`--no-ui` prints the static report shown below). It reports what launch would use here and every problem it finds, each with a fix command or steps (`aide doctor --fix` applies them, asking first):

```
$ aide doctor --no-ui
Doctor › /Users/you/work/myproject
────────────────────────────────────────────────────────────────────────────
0 errors, 1 warning, 2 tips

▎ Directory ────────────────────────────────────────────────────────────────
  Profile   work (path glob match: ~/work/*)
  Agent     claude
  Sandbox   13 guards, network outbound

▎ This directory ───────────────────────────────────────────────────────────
  ⚠ ...
```

`aide validate` checks only the config file for errors:

```
$ aide validate
OK (2 profiles, 1 agents, 2 secrets)
```

Validation reports specific failures:

```
Errors:
  - profile "work" references secret "work" which does not exist

1 errors, 0 warnings
```
