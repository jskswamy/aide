# aide Configuration

## Config Location

aide splits its global configuration by concern under `~/.config/aide/` (or `$XDG_CONFIG_HOME/aide/` when `$XDG_CONFIG_HOME` is set):

```
~/.config/aide/
├── config.yaml         # Global settings: default_profile, agents, preferences, mux, statusline, usage
├── sandbox.yaml        # Security & isolation: capabilities, sandboxes, custom_guards, guard_types, never_allow, never_allow_env, scrub_env
├── provisioning.yaml   # Shared tooling: plugins, mcp_servers, hooks
├── profiles/           # One flat YAML file per profile (no outer profiles: wrapper)
│   ├── work.yaml
│   └── personal.yaml
└── secrets/            # Age-encrypted secret stores (<name>.enc.yaml)
```

Only `config.yaml` and the files for sections you actually use need to exist on disk. `config.yaml` is validated fail-closed at load time against the six allowed top-level keys (`default_profile`, `agents`, `preferences`, `mux`, `statusline`, `usage`); retired `v1`–`v3` keys (`contexts:`, `default_context:`, or inline sandbox/provisioning blocks) fail with an upgrade hint. See [Upgrading from v1–v3 configurations](profiles.md#upgrading-from-v1v3-configurations).

To override settings for a specific project, place a `.aide.yaml` file in the project root. aide walks up from the current directory and stops at the git root when searching for this file.

---

## Minimal Format

For a single profile setup, point `default_profile` at one profile file. Profile settings (`agent`, `gateways`, `gateway_choice`, `yolo`) live in `profiles/<name>.yaml`, not at the top level of `config.yaml`:

```yaml
# ~/.config/aide/config.yaml
default_profile: default
```

```yaml
# ~/.config/aide/profiles/default.yaml
agent: claude
gateways:
  anthropic: {preset: anthropic, store: personal, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
yolo: true          # optional: skip agent permission checks
```

aide registers the agent binary automatically using the name provided. Credentials belong on the profile, not on a separate agent definition.

---

## Full Format

For multiple projects with different agents, credentials, sandbox policies, or shared tooling, configure global settings in `config.yaml` and each profile in `~/.config/aide/profiles/<name>.yaml`:

```yaml
# ~/.config/aide/config.yaml
default_profile: personal

agents:
  claude:
    binary: claude
    icon: "🤖"
  aider:
    binary: aider

preferences:
  show_info: always
  info_style: compact    # legacy/deprecated compatibility field
  info_detail: normal
  prefix: "ctrl+b"
  bindings:
    menu: "m"
    ask: "a"
    capabilities: "c"
    sandbox: "s"
    gateway: "g"
    harness: "h"
    diagnostics: "d"
    info: "i"
    reload: "r"
    config: "u"
  tui_key: "ctrl+]"
  reload_key: "ctrl+\\"

mux:
  rex:
    enabled: true
    resume: true
    actions: true
    prefix: "ctrl+a>a"
    keys:
      reload: "r"
```

```yaml
# ~/.config/aide/profiles/work.yaml
match:
  - remote: "github.com/acme/*"
  - path: "~/work/*"
icon: "💼"
agent: claude
secret: work
gateways:
  anthropic: {preset: anthropic, store: work, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
sandbox:
  network: outbound
  writable:
    - "{{ .project_root }}"
```

```yaml
# ~/.config/aide/profiles/personal.yaml
match:
  - remote: "github.com/myuser/*"
icon: "🏠"
agent: claude
secret: personal
gateways:
  anthropic: {preset: anthropic, store: personal, key: anthropic_api_key}
gateway_choice: {claude: anthropic}
sandbox: false
```

```yaml
# ~/.config/aide/profiles/open-source.yaml
match:
  - path: "~/oss/*"
agent: aider
secret: oss
credentials:
  openai-key:
    backend: age
    store: oss
    key: openai_api_key
    env: [OPENAI_API_KEY]
    agents: [aider]
default_credentials: [openai-key]
sandbox: strict   # must match a sandboxes: entry (below); there is no built-in "strict"
```

```yaml
# ~/.config/aide/sandbox.yaml
sandboxes:
  strict:
    network: none
    writable:
      - "{{ .project_root }}"
```

```yaml
# ~/.config/aide/profiles/infra.yaml
match:
  - path: "~/infra/*"
agent: claude
secret: work
capabilities: [docker, k8s]
yolo: true
```

---

## Agent Definitions

The `agents:` block in `config.yaml` maps names to binaries. The agent name is the map key. `binary:` is the executable name or absolute path; if omitted, aide uses the agent name as the binary. Agents are binary definitions only. Credentials and environment variables belong on profiles.

Known agents that aide detects automatically on `PATH`: `agy`, `aider`, `amp`, `claude`, `codex`, `copilot`, `cursor-agent`, `gemini`, `goose`, `omp`, `opencode`, `pi`. (`hermes` is also recognized for hook provisioning.)

```yaml
# ~/.config/aide/config.yaml
agents:
  claude:
    binary: claude
    icon: "🤖"        # optional; shown in banner and prompt
  aider:
    binary: aider
```

The `icon` field (optional) sets a Unicode symbol displayed alongside the agent name in the banner and `aide prompt` output.

---

## Global Config Files and Fields

### `config.yaml` (Global Settings)

- `default_profile:` (string) - Fallback profile name when no profile match rules apply (defaults to `"default"`).
- `agents:` (map) - Agent binary definitions.
- `preferences:` (map) - Startup banner display, mid-session prefix/hotkey bindings, and launch preferences (see [Preferences](#preferences)).
- `usage:` (map) - Background usage cache refresh cadence for `aide usage`, `aide config`, and the mid-session Quick Menu (see [Usage Cache](#usage-cache-usage)).
- `mux:` (map) - Terminal multiplexer integration settings keyed by multiplexer name (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`) (see [Multiplexer Integrations](#multiplexer-integrations-mux)).
- `statusline:` (map) - Configures the `aide statusline` renderer across harnesses. Supports `enabled: true | false` (default `true`), module order, per-module icons, state strings, and disabled state. Field-by-field merge with the project override; `order` is replaced wholesale when set in the project. When no custom module fields (`order` or per-module overrides) are configured, `aide statusline` renders the TUI-grammar summary (`aide <profile> │ <sandbox/net> │ <provider> │ <tools> │ ! <N> issues (<hotkey>)`).
  - **Global vs. `.aide.yaml` scope:** Setting `statusline.enabled` in global `config.yaml` (or toggling `Statusline` in `aide config` `Health & Sync` → `Preferences & Mux`) reconciles Claude Code `statusLine.command` across all configured Claude profile directories (`~/.claude`, `~/.claude-<profile>`) on save and during `aide sync`, recording per-profile wrapper backup metadata so toggling `false` cleanly restores each profile's previous `statusLine.command`. Setting `statusline.enabled: false` in a trusted `.aide.yaml` is strictly a **render-time override** for that repository (emitting `""` without modifying `~/.claude*/settings.json` on disk).

```yaml
# ~/.config/aide/config.yaml
statusline:
  enabled: true
  order: [sandbox, network, caps, trust, context]
  sandbox:
    on: "🔒"
    off: "🔓"
    unmanaged: "💀"   # shown when AIDE_SANDBOX is absent entirely
  network:
    outbound: "🌐"
    unrestricted: "🌍"
    unmanaged: "🌫️"   # shown when AIDE_NETWORK_MODE is absent entirely
  caps:
    icon: "⚡"        # prefix; value is comma-joined capability list
  trust:
    untrusted: "⚠️"  # only shown when .aide.yaml is untrusted
  context:            # the matched profile's name
    icon: "📁"
  gateway:            # opt-in gateway choice (⇄<gw>, ⇄login, ⇄?); disabled by default
    disabled: true
    icon: "⇄"
  auto_approve:
    value: "🚨"       # always shown when active; disabled: true has no effect
```

Setting any state value to `""` hides that state silently (e.g. `sandbox.off: ""` hides the module when sandbox is disabled). Each module also accepts `disabled: true` to remove it from output. `aide statusline --module` supports `sandbox`, `network`, `caps`, `trust`, `context`, `gateway`, `auto_approve`, and `issues` (`issues` renders `! <N> issues` when active Doctor errors plus warnings > 0), whereas `statusline.order` orders `sandbox`, `network`, `caps`, `trust`, `context`, `gateway`, and `issues` (ignoring `auto_approve` because active auto-approve is always prepended first). The `gateway` module is disabled by default and is enabled when `statusline.gateway.disabled: false`, when `"gateway"` is listed in `statusline.order`, or when requested via `aide statusline --module gateway`. The `agent` key is accepted but ignored by the renderer (reserved for a future module).

The `sandbox`/`network` modules also accept an `unmanaged:` value, rendered
when the corresponding `AIDE_SANDBOX`/`AIDE_NETWORK_MODE` env var is absent
entirely rather than set to `off`/`unrestricted`; this distinguishes "aide
didn't launch this session at all" from "aide launched it with the sandbox
explicitly disabled." Defaults to `"💀"` for `sandbox` and `"🌫️"` for
`network`.

### `sandbox.yaml` (Security and Isolation)

- `capabilities:` (map) - User-defined capability definitions. Each key is a capability name mapping to a `CapabilityDef`. Example:

```yaml
# ~/.config/aide/sandbox.yaml
capabilities:
  k8s-dev:
    extends: k8s
    readable: ["~/.kube/dev-config"]
    deny: ["~/.kube/prod-config"]
    env_allow: [KUBECONFIG]
```

- `sandboxes:` (map) - Named sandbox profiles referenced from profiles (`sandbox: <name>`).
- `never_allow:` (list) - Paths (exact or trailing `/**` subtree patterns) that no capability can ever access. These are enforced globally regardless of which capabilities are active.
- `never_allow_env:` (list) - Environment variables (exact names or trailing `PREFIX_*` wildcards) always stripped from the agent process at Tier 1, even if a capability or profile `env:` sets them.
- `scrub_env:` (list) - Extra variable names added to the credential scrub registry (see [Credential-clean environment](#credential-clean-environment)). An entry ending in `*` matches a prefix (`CORP_LLM_*`).
- `custom_guards:` and `guard_types:` (advanced) - Deny the agent your own paths. Each custom guard lists `paths` (`~/` expands to home; globs such as `~/.ssh/prod_*` expand at launch), an optional `description`, `allowed` (paths exempted from `paths` — for example, exempting `~/.ssh/prod_bastion.pub` from `~/.ssh/prod_*`; does not carve out a file inside a directory listed directly in `paths`; trusted `readable`, `readable_extra`, `writable`, and `writable_extra` entries also opt out matching non-symlink `custom_guards` paths, keeping `readable`/`readable_extra` read-only via `WriteProtected` and warning on non-`/**` globs — see [Guard inventory](sandbox.md#guard-inventory)), and `env_override` (a variable whose value replaces a single path). Its `type` is `default` (on unless unguarded; the default when omitted), `opt-in` (on only when named in `guards:` or `guards_extra:`), or a name from `guard_types:`, whose `behavior` is `default` or `opt-in`. Names must not clash with built-in guards, and `always` is reserved for them. `aide sandbox guards` lists custom guards next to the built-in ones. On Linux (Landlock), a guarded path inside a read-only grant such as `~/.ssh` is blocked, but one inside a writable grant such as the project directory is not; see [never_allow](capabilities.md#never_allow-the-hard-ceiling).

  ```yaml
  guard_types:
    team-internal:
      behavior: opt-in
  custom_guards:
    audit-logs:
      paths: ["~/.config/audit"]
    prod-ssh:                         # with the ssh capability, everything in ~/.ssh but these
      paths: ["~/.ssh/prod_*"]
    team-vault:
      type: team-internal
      paths: ["~/.config/team-vault"]
      env_override: TEAM_VAULT_DIR
  ```

### `provisioning.yaml` (Shared Tooling)

- `plugins:` (map) - Declarative plugin set per agent. Value shape per entry decides the meaning: list = marketplace + plugin names, string = URL-direct install ref, null = declare-only marketplace. Reconciled by `aide sync`. See [Provisioning](provisioning.md).
- `mcp_servers:` (map) - Declarative MCP server set. Each entry is an inline table with `command`+`args` (stdio) or `url` (HTTP), plus optional `env`. Reconciled by `aide sync`.
- `hooks:` (map) - Declarative hook set. Keys are normalized event names (`pre_tool`, `post_tool`, `session_start`, `session_end`, `notification`, `stop`); values are lists of hook entries:

```yaml
# ~/.config/aide/provisioning.yaml
hooks:
  pre_tool:
    - command: "rtk hook {agent}"
      matcher: shell   # optional: "shell" → agent-native name (e.g. Bash)
      name: rtk        # optional: label for the entry
      timeout: 10      # optional: seconds; 0 or omitted uses the agent driver's default
```

The `{agent}` template variable is replaced with the resolved agent name for each profile, and `{agent_dir}` with the agent's config directory. Reconciled by `aide sync`. See [Hooks](#hooks) below.

---

## Credential-clean environment

A configured launch (any `config.yaml`) does not hand the agent the
credentials exported in your shell. Before the profile's `env:`
is applied, aide removes from the inherited environment, whether or
not `--clean-env` is set:

- provider API keys and tokens (`ANTHROPIC_API_KEY`,
  `ANTHROPIC_AUTH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`, `OPENAI_API_KEY`,
  `CODEX_API_KEY`, `CODEX_ACCESS_TOKEN`, `GEMINI_API_KEY`, ...) and
  provider selectors and endpoints (`OPENAI_BASE_URL`,
  `ANTHROPIC_BASE_URL`, `ANTHROPIC_BEDROCK_BASE_URL`,
  `CLAUDE_CODE_USE_BEDROCK`, `CLAUDE_CODE_USE_VERTEX`,
  `AWS_BEARER_TOKEN_BEDROCK`, Anthropic federation variables, ...);
- Claude Code's other authentication inputs: `CLAUDE_CODE_OAUTH_REFRESH_TOKEN`,
  `ANTHROPIC_PROFILE`, `ANTHROPIC_CONFIG_DIR`, `ANTHROPIC_IDENTITY_TOKEN[_FILE]`,
  the workload-identity federation IDs, `ANTHROPIC_CUSTOM_HEADERS`,
  the mTLS client certificate and key (`CLAUDE_CODE_CLIENT_*`), and every
  `CLAUDE_CODE_USE_*` / `CLAUDE_CODE_SKIP_*_AUTH` provider switch;
- Pi's provider keys and endpoints (every variable in Pi's provider
  docs): `ANTHROPIC_OAUTH_TOKEN`, `AZURE_OPENAI_API_KEY`,
  `GOOGLE_CLOUD_API_KEY`, `CLOUDFLARE_API_KEY`, `COPILOT_GITHUB_TOKEN`,
  `HF_TOKEN`, `AI_GATEWAY_API_KEY`, the `*_API_KEY` of DeepSeek,
  NVIDIA, Cerebras, ZAI, OpenCode, Radius, TypeSafe, Fireworks,
  Together, Baseten, Kimi, Meta, MiniMax, Moonshot, Qwen and Xiaomi
  (secret-bearing), and `AZURE_OPENAI_BASE_URL`,
  `AZURE_OPENAI_RESOURCE_NAME`, `AZURE_OPENAI_DEPLOYMENT_NAME_MAP`,
  `AZURE_OPENAI_API_VERSION`, `CLOUDFLARE_ACCOUNT_ID`,
  `CLOUDFLARE_GATEWAY_ID`, `GOOGLE_CLOUD_LOCATION` (selectors);
- ambient cloud credentials: `AWS_*`, `CLOUDSDK_*`,
  `GOOGLE_APPLICATION_CREDENTIALS`, `GOOGLE_CLOUD_PROJECT`,
  `GCLOUD_PROJECT`, and the Azure default-credential variables
  (`AZURE_CLIENT_ID`, `AZURE_TENANT_ID`, `AZURE_CLIENT_SECRET`,
  `AZURE_CLIENT_CERTIFICATE_PATH`, `AZURE_FEDERATED_TOKEN_FILE`, ...);
- aide's own secret material and terminal resume protocol token: `SOPS_AGE_KEY*` and `OSC7577_TOKEN` (`OSC7577_TOKEN` is pinned unconditionally and cannot be re-admitted by any capability, `env:`, or `clean_env: false`);
- parent terminal multiplexer control variables (`REX_*`, `HERDR_*`, `TMUX*`, `WEZTERM_*`, `ZELLIJ*`, `KITTY_*`), unless the corresponding opt-in multiplexer capability (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, or `kitty`) is active;
- names you list in `scrub_env:`;
- every agent config-dir redirect (`CLAUDE_CONFIG_DIR`, `CODEX_HOME`,
  `PI_CODING_AGENT_DIR`, `PI_CODING_AGENT_SESSION_DIR`, `PI_CONFIG_DIR`,
  `OMP_PROFILE`, `PI_PROFILE`, `PI_CONFIG_FILES`, `COPILOT_HOME`,
  `OPENCODE_CONFIG`, ...). Unisolated profiles (such as the built-in
  `default` profile) always use the agent's native default directory
  (`~/.claude`, `~/.codex`, etc.); custom profiles isolate into
  `~/.<agent>-<name>`.

The full list lives in `internal/envscrub`. What still reaches the
agent:

- the profile's `credentials:` bindings (see "Credential bindings"
  below) and its chosen gateways;
- values the profile sets in `env:`. A provider API key, endpoint or
  switch there is refused (add a [gateway](#gateways) instead); other
  provider selectors (`ANTHROPIC_VERTEX_PROJECT_ID`, ...) are ordinary
  configuration there. Other
  scrubbed names (cloud variables, `scrub_env:` names) are passed on
  with a warning naming the variable (never its value).
- cloud, multiplexer, and exact-named provider secret variables granted through
  user-level `sandbox.env_allow` or a capability's `env_allow` (e.g. `aws`, `gcp`,
  `azure`, or a custom capability listing `GEMINI_API_KEY`). Provider secrets
  require an **exact** variable name — wildcards like `AWS_*` or `GEMINI_*` never
  re-admit provider secrets (including `AWS_BEARER_TOKEN_BEDROCK`). Repository
  `.aide.yaml` files cannot re-admit cloud, multiplexer, or provider credentials.
  Pinned keys (secret material `SOPS_AGE_KEY*`, `OSC7577_TOKEN`, `AIDE_GW_*`,
  provider endpoints/selectors, harness config-dir redirects) and `scrub_env:`
  names are never re-admitted this way.

Limits: aide matches names. A credential exported under a name the
registry does not know passes through unless you add it to
`scrub_env:`, and files or keychains a scrubbed variable would have
pointed at (`~/.aws/credentials`, gcloud application-default
credentials, system keychains) are not removed; only the sandbox
controls whether the agent can read them. Provisioning subprocesses
(`aide sync`, plugin/MCP listing) drop the same names, including
`scrub_env:`.

Claude Code has two authentication sources no environment scrub
reaches:

- `apiKeyHelper` in Claude's settings is a command Claude runs for a
  key; that key outranks the profile's native login (only an injected
  `ANTHROPIC_API_KEY` or `ANTHROPIC_AUTH_TOKEN`, or a `CLAUDE_CODE_USE_*`
  provider, ranks above it). A profile launch reads the profile dir's
  `settings.json` and prints `aide: note: <dir>/settings.json sets
  apiKeyHelper ...` (naming the setting, never its command). aide does
  not remove it; delete it from that file if the profile should use its
  login. Managed settings and a project's `.claude/settings.json` can
  also set it and are not checked.
- A keyless Claude Console sign-in and `ant` CLI profiles are stored in
  `~/.config/anthropic`, outside `CLAUDE_CONFIG_DIR`, so every profile
  that can read it shares them. The sandbox does not grant that dir.
  To keep them per profile, set `ANTHROPIC_CONFIG_DIR` in the
  profile's `env:` to a dir inside its config dir.

Pi's Vertex provider without `GOOGLE_CLOUD_API_KEY` uses gcloud
application-default credentials
(`~/.config/gcloud/application_default_credentials.json`). That file
is one per user, not per profile: aide does not isolate it. The
sandbox grants `~/.config/gcloud` only with the `gcp` capability, so
every Pi profile with `gcp` (or launched without the sandbox) shares
the same Google login.

Codex reads a custom model provider's key from the variable its
`config.toml` names in `model_providers.<id>.env_key` (and header
values from `env_http_headers`), so those names are not in the
registry. aide treats them like credential binding names: every
configured launch (any agent) and every provisioning subprocess
scrubs, from the inherited environment, each such name declared in
any Codex home aide knows of: `~/.codex`, an exported `CODEX_HOME`,
and every profile's own Codex dir, each with its `config.toml` and
profile files (`<name>.config.toml`). Only the names are read, never
values or `experimental_bearer_token`; names of process essentials
(`PATH`, `HOME`, ...) and `AIDE_*` are ignored. A missing file
declares nothing. When the Codex home being launched has an
unreadable or invalid file, the launch prints
`aide: note: <dir>/config.toml is not valid TOML (line N): custom model
provider keys it names are not scrubbed from the shell` and continues. To
inject such a key, bind it with a custom `credentials:` entry
(`env: [CORP_LLM_KEY]`, `agents: [codex]`). Limits: a project's
`.codex/config.toml` and Codex homes outside these are not read; list
names you always want removed in `scrub_env:`. MCP server tokens
(`bearer_token_env_var`) are resource credentials and are left alone.

Every launch (including zero-config launches when `default` is synthesized from `PATH`) runs through the full credential scrub and sandbox policy.

Every env name a `credentials:` binding declares (in any profile) is
also scrubbed from the inherited environment, so a custom key exported
in your shell cannot reach an agent that did not select it.

---

## Credential bindings

LLM endpoints and keys (hosted providers, company gateways, cloud
switches) are [gateways](#gateways); `credentials:` is for plain
environment-variable secrets such as `GITHUB_TOKEN`, for env-only
harnesses (`gemini`, `aider`, `goose`, `amp`, `agy`, `copilot`, `cursor-agent`) and for the built-in
`gemini` key, which is also injected into `pi`, `omp` and `opencode`
(and skipped there while a gateway is chosen for that harness).
Retired built-in gateway bindings (`anthropic`, `openai`, `openrouter`,
`codex`) under `credentials:` are rejected at load time in `v4.0.0`;
configure them under `gateways:` instead.
`default_credentials:` names the bindings a launch injects when nothing
else selects (`--gateway <binding>` replaces it); a binding it leaves out is
never decrypted or injected. Each binding refers to one key in an
age-encrypted secret store (the same stores `secret:` names; see
`aide secrets`).

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
credentials:
  github:
    backend: age            # the only backend
    store: work             # secret store, named like secret:
    key: github_token       # key inside that store
    env: [GITHUB_TOKEN]
    agents: [claude]        # required for a custom name
  gemini:                   # built-in name: GEMINI_API_KEY
    backend: age
    store: work
    key: gemini_api_key
```

- The only built-in `credentials:` name is `gemini` (`GEMINI_API_KEY`);
  `env:` on it replaces its variable names. Retired built-in gateway
  names (`anthropic`, `openai`, `openrouter`, `codex`) under
  `credentials:` are rejected at load time in `v4.0.0` (use `gateways:`).
- Any other name is custom and must list `env:` and `agents:` (`harnesses:`
  is rejected in `v4.0.0`). `agents:` matches the agent an `agents:`
  entry runs (`my-claude` with `binary: claude` is `claude`).
- A binding cannot set `PATH`, `HOME` and other process essentials,
  `AIDE_*`, `SOPS_AGE_KEY*`, `OSC7577_TOKEN`, or an agent config-dir variable such as
  `CLAUDE_CONFIG_DIR`.
- A launch decrypts only the stores of the bindings it injects. Other
  profiles' bindings never are: a profile without a key does not
  borrow one from another profile.
- `--gateway <name>` for a name that is not a gateway replaces the whole
  selection with that credential, and stops the launch when it is not
  defined in the profile, its store or key is missing, or it is
  restricted to other agents. `--gateway none` injects no
  credential and uses the harness's own login. `aide which --format json`
  shows the selection under `credential_selection` and the injected
  bindings under `credentials`.
- Bindings are set after the profile's `env:`, so they win over a
  general `env:` value; `never_allow_env:` still removes them.
- The banner, `aide which` and `aide status` show binding names and
  variable names only (`--format json`: `credentials` with `name` and
  `env`, and `auth_mode`), never values.
- Loading fails with `invalid credentials` when `backend:` is not
  `age`, `store:` or `key:` is missing, a custom name lacks `env:` or
  `agents:`, an agent in `agents:` is unknown, or two bindings
  serving the same agent set the same variable.
- A provider endpoint (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, ...) or
  switch (`CLAUDE_CODE_USE_BEDROCK`, ...) set in `credentials:` or in a
  profile's `env:` is refused at load time with a pointer to `aide gateway add`.
  `env:` and `aide env set` also refuse *all* provider API-key variables
  (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, `DEEPSEEK_API_KEY`,
  and every other provider key recognized by `envscrub.IsProviderSecretName`).
  `credentials:` narrows key refusal to gateway-preset env vars when the
  binding targets a gateway-capable agent (`claude`, `codex`, `pi`, `omp`,
  `opencode`); `credentials:` remains supported for non-gateway credentials
  such as `GEMINI_API_KEY` for `gemini`, bindings targeting env-only agents
  (`gemini`, `aider`, `goose`, `amp`, `agy`, `copilot`, `cursor-agent`), and
  third-party tokens like `GITHUB_TOKEN`.
- `.aide.yaml` cannot declare `credentials:`, and a provider
  credential, selector or endpoint in its `env:` stops the launch.

### Routes: one binding, every agent

Pick an agent and the profile picks the variables: give a binding a
route per agent with `for:`. Each route says which variables carry
the key (`env:`) and which non-secret settings travel with it
(`set:`).

```yaml
# ~/.config/aide/profiles/work.yaml
agent: claude
credentials:
  cloud:                           # keyless: AWS login via the capability
    capabilities: [aws]
    for:
      claude: {set: {AWS_PROFILE: dev}}
      pi: {set: {AWS_REGION: us-east-1}}
```

- The `for:` keys are the agents the binding serves. `for:` replaces
  `env:` and `agents:` on that binding (those remain shorthand for
  the same `env:` on every listed agent).
- A binding without `backend:`, `store:` and `key:` is keyless: it
  injects only `set:` values and adds its `capabilities:` to the
  launch.
- `set:` takes plain values (no templates). It cannot set reserved
  variables, a provider endpoint or switch, and a provider key variable
  only to `""` (to blank it).
- The banner and `aide which` list each route's variable names,
  including `set:` names, never values.

---

## Gateways

A gateway is a named LLM endpoint a harness can use instead of its own
login: a hosted service (OpenRouter), a company proxy (LiteLLM), a
local model server, or a cloud switch (Bedrock, Vertex). It lives under
`gateways:` in the profile, lists the harnesses it serves, and keeps its
key in an age secret store. aide writes each marked harness's own
config with an `aide-<name>` provider entry that names a variable,
never the key, and a launch injects the key as `AIDE_GW_<NAME>_KEY`
(the name uppercased, `-` becoming `_`).

```bash
aide gateway add corp --url https://gateway.example.com --profile work
```

This prompts for the key (input hidden), then:

1. Creates a default age identity when none exists and you are on a
   terminal (anywhere else, pass `--generate-age-key`), and encrypts the
   key into `~/.config/aide/secrets/work.enc.yaml` under `corp_token`.
2. Saves the gateway and the choice on the profile
   (`~/.config/aide/profiles/work.yaml`):

   ```yaml
   gateways:
     corp:
       url: https://gateway.example.com
       api: anthropic-messages
       store: work
       key: corp_token
       agents: [claude, pi]      # which agents may use it
       model: claude-sonnet-4-5  # optional startup model
   gateway_choice:
     claude: none                # recorded by `add`; see below
   ```

3. Fetches `<url>/v1/models`, caches the result in
   `~/.local/state/aide/gateways/work/corp.json`, and writes it into the
   config of every harness whose profile dir exists. Harnesses without a
   dir yet show `pending` and get the file on first launch.

Read the key from a password manager with `--key-stdin` or from an
environment variable with `--from-env=VAR` (a bare `--from-env` on a
preset reads the first of the preset's usual variables that is set).
No flag takes the key itself, so it never lands in shell history.

### Choosing a gateway: no silent billing changes

aide never selects a gateway by itself, even when only one exists. Each
launch uses a gateway only when you chose it:

| Order | Source | Set with |
| :--- | :--- | :--- |
| 1 | `--gateway <name\|none>` for this run | the flag |
| 2 | Repository preference | `aide gateway use <name\|none> --agent <a> --repo`, or `aide project set --gateway <name\|none> --agent <a>` |
| 3 | The profile's `gateway_choice:` | `aide gateway use <name\|none> --agent <a>` |
| 4 | No gateway marked for the agent | the agent's own login |
| 5 | Gateways marked, choice unset | the picker on a terminal; exit `78` in a script |

`none` means the agent's own login. `claude` and `codex` take exactly
one endpoint, so they need a choice. `pi`, `omp` and `opencode` list
every marked `aide-<name>` entry in `/model`; a choice only decides
which one they start on. Unset gateways for them start on the
agent's default.

`aide gateway add` never changes how existing launches authenticate:
for each marked `claude` or `codex` whose choice was unset it records
`none`, unless you pass `--default-for <agent>` (repeatable) or
`--default` to make the new gateway the choice. On a terminal without
those flags, `add` asks per `claude`/`codex` whether to make it the
default, and records `none` on No or off a terminal. A stored choice that
names a gateway no longer marked for the agent is reported on stderr
and treated as unset. `aide gateway use --agent <a> --unset` clears one.

#### The picker

With an unset `claude` or `codex` choice on a terminal, the launch
lists the marked gateways (URL, store and key name, never a value) and
`none (use <agent>'s own login)`, with nothing preselected and no
secret decrypted. Then it asks whether to apply the choice "Just this
once", "Always in this repo" (when the repository has an `origin`), or
"Always in profile `<name>`". A read-only config directory falls back to
"Just this once" with a notice.

#### Exit code 78

When the choice is unset and stdin is not a terminal (or the picker is
aborted), aide stops
before starting the agent with exit code `78` (`EX_CONFIG`) and
prints the candidate gateways and the commands to resolve it, along
the lines of this example (not exact output):

```
claude has gateways marked in profile "work" (corp, openrouter) but none chosen;
choose one with: aide gateway use <name|none> --agent claude, or pass --gateway <name|none>
```

Scripts and CI can test for `78` and fix the configuration; the same
launch never falls back to metered billing. The choice is unset after
`aide gateway use --unset`, after `gateway remove` or unmarking the
chosen gateway, when a stored choice goes stale, after a hand edit, or
when a synced config arrives without `gateway_choice:`. `aide which`,
`aide status`, `aide prompt` and `aide statusline` never ask and never
exit `78`; `which` and `status` print `unset (would prompt on a
terminal, exit 78 in scripts)` for `claude` and `codex`.

### Kinds and presets

| Kind | Needs | Example |
| :--- | :--- | :--- |
| Static key | URL, wire protocol (`api`), stored key | `corp`, `openrouter-anthropic` |
| Keyless loopback | a `127.0.0.1`, `localhost` or `::1` URL, `no_auth: true` | `ollama` |
| Provider switch | `region` (and `project` for Vertex); no URL, no key | `bedrock`, `vertex` |

Built-in presets (`anthropic`, `openai`, `codex`, `openrouter`,
`openrouter-anthropic`, `opencode-go`, `zai`, `ollama`, `bedrock`,
`vertex`) supply URL, wire protocol and compatible harnesses, so
`aide gateway add openrouter-anthropic --from-env` needs only a key.
Codex accepts only gateways that serve the OpenAI Responses API
(`/v1/responses`); Codex 0.167 and later refuse `wire_api = "chat"`.

A provider switch (`bedrock`, `vertex`) serves `claude` only. Launching
with it sets `CLAUDE_CODE_USE_BEDROCK=1` and `AWS_REGION` (Vertex:
`CLAUDE_CODE_USE_VERTEX=1`, `CLOUD_ML_REGION`,
`ANTHROPIC_VERTEX_PROJECT_ID`) and opens the `aws` (or `gcp`)
capability for that launch only, which grants the full capability
(`~/.aws` and `AWS_*` variables, or the gcloud equivalent). Two regions
are two named gateways.

`aide gateway add` takes any preset and any `--api` (`anthropic-messages`,
`openai-chat`, `openai-responses`). A provider switch takes `--region`
(and `--project` for `vertex`) and no key.

When a custom `anthropic-messages` gateway (the default) serves `codex`,
aide writes Codex's provider entry with `wire_api = "responses"` and
`<url>/v1` automatically while keeping `<url>` and `anthropic-messages`
for the other agents on the same gateway entry. Its
`gateway_choice.codex` stays `none` unless you pass `--default` or
`--default-for codex`. Pass `--agents` without `codex` to exclude
Codex. An `openai-chat` or `openai-responses` gateway keeps its exact
url.

| Flag of `gateway add` | Default | Meaning |
| :--- | :--- | :--- |
| `<preset>\|<name>` | first DNS label of the URL's host (prompted on a terminal) | Preset or gateway name |
| `--url` | the preset's (prompted on a terminal) | Base URL; `https://`, or `http://` for loopback only |
| `--api` | the preset's | Wire protocol (`anthropic-messages`, `openai-chat`, `openai-responses`) |
| `--no-auth` | off | Keyless loopback gateway |
| `--key-stdin`, `--from-env[=VAR]` | hidden prompt | Where the key comes from |
| `--agents` | the preset's, else the defaults its `--api` can serve | Agents that may use it |
| `--model` | none | Model the agents start on |
| `--default`, `--default-for <a>` | off | Make it the choice for every agent it serves |
| `--refresh-ttl` | `24h` | Launch-time model refresh interval |
| `--secret-store` | the profile's `secret:` store, else the profile name | Store for the key |
| `--key` | `<name>_token` | Key inside the store |
| `--age-key`, `--generate-age-key` | the discovered identity | Recipient for a new store; create an identity without a terminal |
| `--force` | off | Replace a same-name gateway with another URL, or overwrite a store key no gateway owns |

Running `add` again with the same name and URL replaces the
key, which is how you rotate it.

### What each agent gets

Agent config files name the variable, never the key.

| Agent | Variable injected | File written |
| :--- | :--- | :--- |
| `claude` | `ANTHROPIC_BASE_URL` and the key as `ANTHROPIC_AUTH_TOKEN` (or `ANTHROPIC_API_KEY`); `--settings <dir>/cache/aide-gateway-corp.json` | `<dir>/cache/aide-gateway-corp.json` (`modelPicker` with `replaceBuiltInOptions: true`) |
| `pi` | `AIDE_GW_CORP_KEY` | `<dir>/models.json`, `providers.aide-corp` (with reasoning, image input, pricing, and Anthropic compat metadata) |
| `omp` | `AIDE_GW_CORP_KEY` | `<dir>/models.yml`, `providers.aide-corp` (with reasoning, image input, and pricing metadata) |
| `opencode` | `AIDE_GW_CORP_KEY` | `<dir>/opencode.jsonc`, `providers.aide-corp` (with reasoning capability and pricing metadata) |
| `codex` | `AIDE_GW_CORP_KEY` | `<dir>/config.toml`, `[model_providers.aide-corp]` (`env_key`, `wire_api = "responses"`) |

`<dir>` is the profile's config dir for that harness. aide edits only
`aide-<name>` entries; other providers, MCP servers and plugins stay.
It no longer writes OpenCode's top-level `model` or Codex's
`model_provider`: the choice reaches the launched process instead
(`-c model_provider=aide-<name>` for Codex; `--provider`/`--model` for
Pi; `--model aide-<name>/<model>` for omp; `OPENCODE_CONFIG_CONTENT` for OpenCode, which yields to a
value you set yourself unless `--gateway` is passed). Comments in
`opencode.jsonc` and `config.toml` are not preserved on rewrite.

### Fail-closed v4.0.0 schema validation

`v4.0.0` validates configuration and state files fail-closed at load time instead
of running in-memory `v1`–`v3` converters:

- **`config.yaml`:** Only `default_profile`, `agents`, `preferences`, `mux`,
  `statusline`, and `usage` are accepted. Retired `contexts:`,
  `default_context:`, `profiles:`, or monolithic inline `sandbox.yaml` /
  `provisioning.yaml` keys fail with an upgrade hint.
- **`profiles/<name>.yaml`:** Retired `base_url:`, `harnesses:`, `profile:`,
  `profile_dir:`, and `credentials.{anthropic,openai,openrouter,codex}` keys
  (plus `env:` provider endpoints/switches and gateway-harness preset keys) fail
  at load time. Use `url:`, `agents:`, `config_dir_name:`, `config_dir:`, and
  `gateways:`.
- **`~/.local/state/aide/preferences.json`:** Only `version: 2` (`"agent"` and
  `"gateway"` keys) is accepted; `version: 1` or legacy `"credentials"` /
  `"harness"` keys are rejected.

See [Upgrading from v1–v3 configurations](profiles.md#upgrading-from-v1v3-configurations)
for migration instructions.

### Refresh at launch

When the cached models are older than `refresh_ttl`, a launch fetches
them again before starting the agent and prints what it did. If the
gateway cannot be reached, the launch warns and uses the cached models;
with no cache at all it launches without a model list. When the cache
is fresh but the agent's file is missing or out of date, aide writes
it from the cache with no network call. `--gateway none` launches skip
all of this.

### Commands

- `aide gateway list [--all] [--models] [--format json]`: each gateway
  with URL, secret store and key name (never the key), cache age,
  per-agent file status (`synced`, `stale`, `pending`) and the
  agents it is chosen for.
- `aide gateway use [<name|none>] --agent <a> [--repo] [--unset]`:
  set the agent's choice in the profile, or in this repository's
  preferences with `--repo`. Without a name on a terminal it shows the
  picker. `none` is the agent's own login.
- `aide gateway edit [<name>] [--name <new>] [--url <url>] [--refresh-ttl <dur>]`:
  change a gateway in place (also accepts `--agents`, `--rotate-token`,
  `--key-stdin`, `--from-env[=VAR]`, `--secret-store`, and `--key`); a
  rename migrates its secret key, cache, choices, repository
  preferences and agent entries.
- `aide gateway sync [<name>]`: fetch now, whatever the TTL, and update
  every agent file that exists.
- `aide gateway remove <name> [--keep-secret]`: delete the gateway, its
  cache and its agent entries, and clear choices that named it (they
  become unset). The key is deleted too unless `--keep-secret` is
  passed or another gateway, credential or template uses it.
- `aide project set --gateway <name|none> [--agent <a>]`: save a
  repository's choice; see the [CLI reference](cli-reference.md#aide-project).

### Safety rules

- `url` must use `https://`; `http://` is allowed only for `localhost`,
  `127.0.0.1` and `::1`, and a keyless gateway must be on one of them.
  It cannot carry credentials, a query string or a fragment.
- Model discovery refuses redirects to another host or from `https` to
  `http`, reads at most 4 MiB, keeps at most 1000 models, and strips
  control characters from model names.
- A gateway cannot share its name with a built-in provider in a harness
  file, and `aide-<name>` entries never override a harness's own
  providers or saved logins.
- `AIDE_GW_*` variables are removed from the environment aide inherits,
  and so are the preset keys (`OPENROUTER_API_KEY`, ...): a key you
  exported in your shell never reaches a harness except through a
  gateway you chose.
- `.aide.yaml` cannot declare `gateways:` or `gateway_choice:`.

---

## Control Environment Variables

Alongside `AIDE_SANDBOX` and `AIDE_NETWORK_MODE` (runtime state aide exports to the agent), aide
also honors:

- `AIDE_INFO_STYLE` - Legacy/deprecated compatibility variable retained for backward compatibility with `preferences.info_style` (`compact`, `boxed`, `clean`). Interactive launches use the inline Launch HUD controlled by `preferences.show_info`, and static non-session output uses `statusview` controlled by `preferences.info_detail`.
- `AIDE_LAUNCH_HUD_TIMEOUT` - Positive Go duration string (for example `5s` or `1500ms`) overriding the default `3s` inline Launch HUD auto-launch countdown. Invalid or non-positive values fall back to `3s`.
- `AIDE_PROFILE` and `AIDE_CONTEXT` (set by aide; read only by
  `aide statusline`) - The name of
  the resolved profile, exported to the agent and its child processes.
  Both carry the same value; `AIDE_CONTEXT` remains for scripts written
  against earlier releases.
- `AIDE_FORMAT` - Sets the default output format (`human` or `json`) for
  read/query commands (`aide which`, `aide cap list`, `aide status`,
  etc.) when `--format` isn't passed explicitly. Precedence: explicit
  `--format` flag > `AIDE_FORMAT` > `human`.

---

## Profile Fields

- Each custom profile automatically defaults to `config_dir_name: <name>` (`~/.<agent>-<name>`), while the built-in `default` profile is always unisolated and uses the agent's native config directory (`~/.claude`, `~/.codex`, etc.). Config-dir overrides (`config_dir_name:`, `config_dir:`, `config_dirs:`, or `CLAUDE_CONFIG_DIR` in `env:`) on `default` are ignored with a startup notice.

Each file in `~/.config/aide/profiles/<name>.yaml` defines one profile (the filename stem is the profile name):

- `match:`: list of path or remote rules that activate the profile. Each rule sets one of `path:` (glob against CWD) or `remote:` (glob against the normalized git remote URL). `remote_name:` picks the remote a rule matches against and defaults to `origin`.
- `agent:`: agent name; must exist in `agents:`.
- `secret:`: secret file name resolved under `~/.config/aide/secrets/`.
- `env:`: environment variables passed to the agent; supports Go template syntax for secret injection.
- `credentials:`: plain environment-variable secret bindings, each injected into the harnesses it serves. See [Credential bindings](#credential-bindings).
- `default_credentials:` (list, optional): credential binding names from `credentials:` injected by default when no explicit `--gateway` selection overrides them.
- `gateways:` (map, optional): LLM gateways and the harnesses they serve. Manage them with `aide gateway`; see [Gateways](#gateways).
- `gateway_choice:` (map, optional): per harness, the gateway a launch uses, or `none` for the harness's own login. Set with `aide gateway use`; see [Choosing a gateway](#choosing-a-gateway-no-silent-billing-changes).
- `icon:` (string, optional): Unicode symbol displayed alongside the profile name in the banner and `aide prompt` output.
- `config_dir_name:` (string, optional): names the profile's native agent config dirs (validated against `[a-zA-Z0-9_-]{1,64}`, or empty to clear back to profile default). Driver derives the agent's config-dir env var (e.g. `CLAUDE_CONFIG_DIR=~/.claude-<name>`) and injects it at launch + sync + adopt + list. Avoids hand-rolling per-agent env vars. See [Provisioning § Profile interaction](provisioning.md#profile-interaction) and [Profiles](profiles.md).
- `config_dir:` (string, optional): override the derived `~/.<agent>-<name>` path with an explicit absolute or HOME-rooted path for every agent.
- `config_dirs:` (map, optional): per-agent config dir, e.g. `{claude: ~/.claude-work}`; needs `config_dir_name:` as well.
- `plugins:` / `mcp_servers:` (per-profile overrides, optional): mapping with `extra:` / `exclude:` / `only:` deltas applied on top of the global set in `provisioning.yaml`. See [Provisioning](provisioning.md).
- `hooks:` (per-profile override, optional): delta applied on top of the global `hooks:` map in `provisioning.yaml`.

```yaml
# ~/.config/aide/profiles/work.yaml
hooks:
  exclude: [session_start]   # drop a top-level event entirely
  extra:
    pre_tool:
      - command: "notify work-hook {agent}"
```
- `capabilities:` (list) - Capability names to activate for this profile (e.g. `[docker, k8s]`). See [Capabilities](capabilities.md) for details.
- `yolo:` (bool, optional): skip agent permission checks for this profile. The agent-specific flag is injected automatically (e.g. `--dangerously-skip-permissions` for Claude). The OS sandbox remains active.
- `sandbox:`: accepts `false` (disable), a string preset name (e.g. `strict`), or an inline policy mapping (`writable`/`readable`/`denied` and `_extra` equivalents supporting trailing `/**` subtree paths, `env_allow`/`env_deny` with `PREFIX_*` wildcards, `clean_env`, `network`, `allow_subprocess`, `guards`/`guards_extra`/`unguard`):

```yaml
sandbox:
  writable_extra:
    - "{{ .project_root }}"
    - "~/workspace/shared/**"
  env_allow:
    - CUSTOM_SDK_*
  env_deny:
    - PROD_DB_*
  network: outbound
  allow_subprocess: true
  clean_env: true
```

See [Sandbox](sandbox.md) for the three-tier precedence model, `PREFIX_*` env matching, `/**` subtree behavior across macOS and Linux, and `.aide.yaml` monotonic constraints.

---

## Preferences

The top-level `preferences:` block controls the startup display and mid-session keybindings.

- `show_info:` (`"always"` | `"warnings"` | `"off"`, default `"always"`; also accepts legacy YAML/JSON booleans `true` → `"always"`, `false` → `"off"`). Controls both the unified interactive Launchpad (`convsearch`) on bare `aide` and the inline pre-spawn Launch HUD (`launchhud`) when explicit flags (`--agent`, `--resolve`, `-- <args>`, etc.) bypass the Launchpad (`Ctrl+W` cycles modes live inside the HUD, and `w` cycles inside modal `6:Health`). `--resume` and launches immediately following an interactive YubiKey unlock skip the 3-second Launch HUD even under `show_info: always` / `warnings` unless `--resolve` is passed:
  - `"always"` (default): open the Launchpad on bare `aide`, or show the 3s auto-launch inline Launch HUD on explicit launches (auto-launches after `3s` unless paused with `↑`/`↓`/`Tab`, dismissed with `Enter`/`Esc`, or immediately forwarded on printable/paste type-ahead).
  - `"warnings"`: open the Launchpad / show the Launch HUD only when posture alerts, pre-launch notices, or fresh capability grants are active (clean launches start directly).
  - `"off"`: skip both the Launchpad and Launch HUD at startup and launch directly (recall anytime mid-session via `Ctrl+]` Tab `6:Health` or `bindings.info`).
- `launchpad_layout:` (`"centered"` | `"inline"` | `"fullscreen"`, default `"centered"`). Controls how the standalone `aide` Launchpad, `aide resume` picker, and Chat-first `aide config` render (`centered` frames a compact `≤132×30` centered card; `inline` renders a compact `≤132×22` bordered box inline without alt-screen to preserve scrollback in Launchpad/`aide resume`, while Chat-first `aide config` falls back to `centered` and still uses the alternate screen; `fullscreen` uses the full terminal viewport). Editable live in Manual Settings (`Shift+O` › `Health & Sync`).
- `info_style:` (`compact` | `boxed` | `clean`, default `compact`). Legacy/deprecated compatibility field retained for config backward compatibility; interactive launches use the inline Launch HUD controlled by `preferences.show_info`, and static non-session output uses `statusview` controlled by `preferences.info_detail`.
- `info_detail:` (`normal` | `detailed`, default `normal`). Static non-session `statusview` verbosity.
- `yolo:` (bool, optional). Global default for yolo mode. Profile-level and project-level `yolo:` override this.
- `prompt_gateway:` (bool, default `false`). Include the active harness's gateway choice (`⇄<gw>`, `⇄login`, or `⇄?` when unset; omitted on harnesses without gateway support) in `aide prompt`. Computed passively from config and repository preferences without decrypting secret stores or writing to disk.
- `prefix:` (string, default `"ctrl+b"`). Leader prefix key for mid-session actions during interactive `sessionhost` launches. Accepts `ctrl+<key>` (matching `^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])$`) or `"none"` / `""` to disable prefix mode. Pressing the prefix twice in a row passes a single literal prefix key through to the child agent (for example, `Ctrl+B Ctrl+B` forwards `Ctrl+B`). **tmux collision guard:** when `$TMUX` is set and `preferences.prefix` is not explicitly configured in `config.yaml` or `.aide.yaml`, `aide` automatically disables the implicit `ctrl+b` prefix (keeping `tui_key` `Ctrl+]` active) so `Ctrl+B d` never detaches `tmux` and single `Ctrl+B` readline navigation stays intact.
- `bindings:` (map). Maps mid-session actions to either a single printable ASCII key (combined with `prefix`) or a direct `ctrl+<key>` chord. Defaults:
  - `menu:` `"m"` - open the mid-session Quick Menu (`3:Tools` / `Tools & Folders`)
  - `ask:` `"a"` - open `1:Ask` directly with the prompt focused (helper startup stays lazy until `Enter`; existing custom bindings on `a` take priority)
  - `capabilities:` `"c"` - open `Tools & Folders` on capabilities
  - `sandbox:` `"s"` - open `Tools & Folders` on paths & `EPERM` repair
  - `gateway:` `"g"` - open `Agent & Provider` gateway switcher
  - `harness:` `"h"` - open the harness switcher directly (`Agent & Provider` -> Harness)
  - `diagnostics:` `"d"` - open `6:Health` (`Health & Doctor` section)
  - `info:` `"i"` - open `6:Health` (`Posture & Live` section; `bindings.info`)
  - `reload:` `"r"` - trigger a silent hot-reload from disk
  - `config:` `"u"` - open the interactive `aide config` settings UI directly (also reachable via uppercase `O` inside the Quick Menu)
- `tui_key:` (string, default `"ctrl+]"`). Direct single-key hotkey that opens the mid-session Quick Menu during interactive `sessionhost` launches. Must match `^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])$` with no surrounding whitespace (for example `"ctrl+]"`, `"ctrl+k"`, `"ctrl+a"`..`"ctrl+z"`, `"ctrl+["`, `"ctrl+\\"`, `"ctrl+^"`, `"ctrl+_"`), validated at config load/save.
- `reload_key:` (string, default `"ctrl+\\"`). Direct hotkey or 2-key chord that triggers a silent hot-reload of the active session (applying any staged changes or reloading config without opening the modal or printing the restarting banner). Must match `^[Cc][Tt][Rr][Ll]\+([A-Za-z\[\\\]\^_])(>([Cc][Tt][Rr][Ll]\+)?([A-Za-z\[\\\]\^_]))?$` with no surrounding whitespace, either a single control key (`"ctrl+\\"`, `"ctrl+r"`) or a 2-key combination (`"ctrl+]>r"`, `"ctrl+a>ctrl+r"`). Setting `tui_key` to `"ctrl+\\"` without setting `reload_key` disables the default `reload_key` instead of conflicting, whereas setting both in the same `preferences` block to the same single key is rejected by validation.
- `harness_switch:` (`transfer` | `fresh`, default `"transfer"`). Default conversation behavior when switching harnesses mid-session via the Quick Menu (`Ctrl+B h` opens `Agent & Provider` -> Harness directly; toggle with `t`) or `aide session stage|apply --agent <target>`. `"transfer"` extracts turns from the source harness's last native compaction boundary (or pre-kill terminal viewport fallback), omits raw tool-output blobs, scrubs credentials and in-memory runtime secrets, writes an ephemeral `$AIDE_RUNTIME_DIR/handoff-<rand>.md` (`0600`), and delivers it via verified target CLI flags (passive silent attachment on `claude`/`pi`/`omp`/`aider`, interactive passive catch-up prompt on `opencode`/`agy`/`gemini`/`codex`/`copilot`, or path notice on `goose`/`amp`/`cursor-agent`). `"fresh"` starts the target harness blank. Overridable per switch via `t` in the Quick Menu or `--transfer <transfer|fresh>` on the CLI.

Override any of these per-project in `.aide.yaml` under a `preferences:` key (including `preferences.prefix`, `preferences.bindings`, `preferences.tui_key`, `preferences.reload_key`, and `preferences.harness_switch`).

---

## Usage Cache (`usage:`)

The top-level `usage:` block in `config.yaml` configures background refresh behavior for the cached usage snapshots stored at `~/.local/state/aide/usage/` (`$XDG_STATE_HOME/aide/usage/`):

```yaml
# ~/.config/aide/config.yaml
usage:
  refresh_interval: 5m   # default: 5m; minimum: 30s; 0 / 0s / off disables automatic refresh
```

- `refresh_interval:` (string, default `"5m"`). Go duration controlling how frequently running `sessionhost` instances refresh cached `ccusage` snapshots and when UI views consider a cached snapshot stale.
  - Minimum enabled interval: `30s` (smaller non-zero durations fail config validation).
  - Set to `"0"`, `"0s"`, or `"off"` (case-insensitive) to disable automatic background refresh and cold/stale background spawns. Manual refresh (`r` in the TUI or `aide usage --refresh`) still works on demand.

---

## Multiplexer Integrations (`mux:`)

The top-level `mux:` block configures native integrations per multiplexer (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`):

```yaml
mux:
  rex:
    enabled: true
    resume: true
    actions: true
    prefix: "ctrl+a>a"
    keys:
      capabilities: "c"
      sandbox: "s"
      gateway: "g"
      diagnostics: "d"
      reload: "r"
```

- `enabled:` (bool, optional). When `false`, `aide mux <name> install` skips installation unless `--force` is passed.
- `resume:` (bool, optional, default `true`). Registers `OSC 7577` auto-resume trust rules for the multiplexer.
- `actions:` (bool, optional, default `true`). Registers Command Palette / menu actions for the multiplexer.
- `prefix:` (string, optional). Multiplexer prefix or 2-level sub-table sequence (for example `"ctrl+a>a"`, or `"none"` / `""` for no prefix). Joined with each non-empty `keys.*` entry as `<prefix>><key>` unless that key already contains `>` or an `alt+`/`cmd+`/`super+` modifier. When `prefix` is empty or `"none"`, `keys.*` entries must already be chords or use a modifier (`ctrl+`, `alt+`, etc.).
- `keys:` (map, optional). Binds `menu` (`aide_menu`), `info` (`aide_status`), `capabilities`, `sandbox`, `gateway`, `harness` (`rex` only; for other multiplexers use `preferences.bindings.harness`), `diagnostics`, `reload`, and/or `config` (`herdr`, `tmux`, `wezterm`, `zellij`, and `kitty` only; not `rex`) in the generated multiplexer config (`ask` is accepted/validated by the shared `KeyBindings` schema for `preferences.bindings.ask`, though not yet wired into mux installers). **Zero keybindings are bound by default** so `aide` never collides with existing multiplexer shortcuts; Command Palette actions (`aide_menu`, `aide_status`, etc.) and `OSC 7577` resume trust still work out of the box. For Rex, configured bindings are checked pre-flight against Rex's built-in `ctrl+a` bindings and `~/.config/rex/init.lua` `rex.bind(...)` calls (pass `--force` to override). For `tmux` and other popup/tab multiplexers, keybindings first invoke `aide session open` (`POST /v1/open-modal`) inside active `aide` panes and fall back to opening `aide config` when no `aide` session owns the pane.

---

## Per-Project Override

`.aide.yaml` supports: `profile`, `agent`, `env`, `sandbox`, `preferences`, `yolo`, `capabilities`, `disabled_capabilities`, `statusline`, `mcp_servers`, `capability_variants`. aide merges it on top of the matched global profile. It cannot set `secret:`; set the secret store in the profile.

- `env:` merges additively; project values win on key conflicts.
- `capabilities` add to the profile's list, and `disabled_capabilities` remove entries from the merged result.
- `preferences` merge per field: only the fields you set override the profile's.
- `sandbox` fields replace the profile value only when set; the `_extra` lists (`writable_extra`, `readable_extra`, `denied_extra`, `guards_extra`), `unguard`, `env_deny`, and sanitized `env_allow` add to it. `.aide.yaml` `sandbox.env_allow` cannot re-admit pinned, cloud, multiplexer, or provider credentials, and `sandbox.clean_env: true` cannot be downgraded to `false`.
- `agent`, `yolo`, `statusline`, `mcp_servers`, and `capability_variants` replace the profile value.
- In a linked git worktree, the main checkout's `.aide.yaml` applies
  first; see [Linked git worktrees](#linked-git-worktrees).

Relative sandbox paths (`writable`, `readable`, `denied` and their
`_extra` forms) are interpreted against the root of the checkout that
contains the declaring `.aide.yaml`, not the directory you launch from
(and not the file's own directory when the file sits in a
subdirectory of the checkout). The checkout is found from the file's
real location (symlinks in its directory resolved), the same location
trust is keyed on, so a repository that symlinks to another one's
directory cannot re-anchor its paths. Outside git, paths anchor at the
file's real directory; if git cannot be run there, a file with
relative paths is not applied and aide prints a warning.
Paths starting with `/`, `~`, `$` or `{{` are left as written.

### Trust gate

`.aide.yaml` files are not applied until trusted. On first encounter, aide shows the file's contents and skips it. Run `aide trust` to approve the file, or `aide deny` to block it permanently. See [Sandbox](sandbox.md#trust-gate) for details.

Trust is recorded per file, keyed on where the file is found (parent
directories symlink-resolved) and its contents: editing a file
withdraws its approval. A `.aide.yaml` that is a symlink is approved
at its own location, never through the file it points to; the trust
banner shows both. `aide trust`,
`aide deny` and `aide untrust` take an optional path for a file outside
the current directory.

### Linked git worktrees

A linked worktree (`git worktree add`) inherits the main checkout's
`.aide.yaml`, then applies its own on top. aide finds the main checkout
through git (`git rev-parse --git-common-dir` and `git worktree list`),
not by looking in parent directories, so the worktree can live anywhere.

| Launch from | Files applied |
|---|---|
| Main checkout (or a plain clone) | its own `.aide.yaml`, once |
| Linked worktree | main checkout's `.aide.yaml`, then the worktree's |
| Worktree of a bare repository | the worktree's own only; a bare repository has no main checkout file |
| Submodule | the submodule's own only; it never inherits the superproject's |

When both files apply, the worktree's file wins:

- Scalars (`agent`, `yolo`, `profile`, sandbox `network`,
  `writable`, `readable`, `denied`, `guards`, ...): the worktree's value
  replaces the inherited one.
- `capabilities`: a stable union, without duplicates. The worktree's
  `disabled_capabilities` may remove inherited capabilities, and a
  worktree capability re-enables one the main checkout disabled.
- `env`: merged key by key, the worktree's key wins. Provider
  credentials, selectors and endpoints stay forbidden in both files.
- Sandbox `_extra` lists, `unguard`, `env_deny`, and sanitized `env_allow`: combined (`sandbox.env_allow` cannot admit pinned, cloud, multiplexer, or provider credentials, and `sandbox.clean_env: true` cannot be downgraded to `false`).
- `capability_variants`: merged per capability, the worktree wins.

Each file is trusted separately. An untrusted or denied file contributes
nothing; the other file still applies if it is trusted. Changing the main
checkout's file withdraws its approval in every worktree. To approve the
inherited file from a worktree, run `aide trust <main checkout>/.aide.yaml`
(the banner prints the exact command).

The launch banner, `aide which` and `aide status` list each untrusted or
denied file separately, and list the security-sensitive grants that come
from the main checkout's file (capabilities, writable and readable paths,
replaced guard or deny lists, extra `allow` rules, network mode,
removed guards, `allow_subprocess`, `clean_env: false`, MCP servers, a
disabled sandbox, auto-approve) labeled
with that file. In `--format json` these are `trust_files` and
`inherited_grants` (`aide status`: `project_trust`, `inherited_grants`).

aide inherits only when the repository itself records the checkout as
one of its worktrees (the worktree's administrative directory lies in
the repository's `worktrees/`, points back at this checkout, and `git
worktree list` names it). A directory whose `.git` file merely claims
to belong to another repository inherits nothing, with a warning.

A missing main checkout `.aide.yaml` is normal. If the main checkout
itself is gone or unreadable (deleted or moved), aide stops with a
diagnostic naming the missing path rather than launching with partial
policy: restore it, run `git worktree repair` from the moved checkout or
`git worktree prune` after deleting it, or launch with
`--ignore-project-config`.

`aide cap enable|disable` and `aide env set|remove` in a linked worktree
edit the worktree's own `.aide.yaml` (created if absent); pass `--main`
to edit the main checkout's file instead. Edits keep the file as
written: inherited settings are never copied into it.

---

## Validation

`aide validate` checks:

- Agent names in profiles exist in `agents:`.
- Secret files exist on disk.
- Sandbox profile names are defined in `sandboxes:`.
- Template syntax in `env:` values is valid.
- `env:` values referencing `.secrets.*` have a `secret:` configured on that profile.

Warnings, such as an agent binary not found on `PATH` or a profile with no `match:` rules (it never activates), print separately from hard errors. The command exits non-zero on any error.

---

## Hooks

Hooks inject commands into agent lifecycle events. aide writes them to the
agent's config file during `aide sync`; the agent runs them, not aide.

### Supported events

| Event | Claude | Gemini | Cursor | Copilot | Hermes | OpenCode | OMP | Pi |
|-------|--------|--------|--------|---------|--------|----------|-----|----|
| `pre_tool` | `PreToolUse` | `BeforeTool` (script) | `preToolUse` | `PreToolUse` (file) | `pre_tool_call` (plugin) | `tool.execute.before` | `tool_call` | `tool_call` |
| `post_tool` | `PostToolUse` | - | - | - | - | `tool.execute.after` | `tool_result` | `tool_result` |
| `session_start` | `SessionStart` | - | - | - | - | `session.created` (event) | `session_start` | `session_start` |
| `session_end` | `SessionEnd` | - | - | - | - | `dispose` | `session_shutdown` | `session_shutdown` |
| `notification` | `Notification` | - | - | - | - | - | - | - |
| `stop` | `Stop` | - | - | - | - | - | - | - |

Events not supported by an agent are silently skipped during sync.

OpenCode's `session_start` hook skips subagent sessions, and its
`session_end` hook runs when OpenCode exits normally, not when it is
killed. OMP's and Pi's session hooks skip extension reloads. As with Claude, all three
also fire when you switch to a new or resumed session.

### Supported matchers

| Matcher | Claude | Cursor | OpenCode | OMP | Pi |
|---------|--------|--------|----------|-----|----|
| `shell` | `Bash` | `Shell` | `bash` | `bash` | `bash` |

Matchers not supported by an agent are ignored. Claude, OpenCode, OMP
and Pi pass any other matcher through as a native tool name. OpenCode,
OMP and Pi have no matcher field, so their generated hook scripts check
the tool name themselves and return early for other tools.

### Storage formats per agent

- **Claude** - merged into `~/.claude/settings.json` (or `$CLAUDE_CONFIG_DIR/settings.json`) under the `hooks` key. Ownership is tracked in `managed.json`; user-added entries are never touched.
- **Gemini** - individual `aide_<hash>.sh` scripts written to `~/.gemini/hooks/`. Only `pre_tool` is supported.
- **Cursor** - merged into `~/.cursor/hooks.json`. Ownership is tracked in `managed.json`; user-added entries are never touched.
- **Copilot** - individual `aide-<hash>.json` files written to `~/.config/copilot/hooks/`. Only `pre_tool` is supported.
- **Hermes** - Python plugin directories written to `~/.hermes/plugins/aide_<hash>/` (an `__init__.py` + `plugin.yaml` per hook). Only `pre_tool` is supported.
- **OpenCode** - individual `aide-<hash>.js` plugin files written to `~/.config/opencode/plugin/`.
- **OMP** - individual `aide-<hash>.ts` extension files written to `~/.omp/agent/extensions/` (or under `$PI_CODING_AGENT_DIR`).
- **Pi** - individual `aide-<hash>.ts` extension files written to `~/.pi/agent/extensions/` (or under `$PI_CODING_AGENT_DIR`).
- **Codex** - no hook support.

### Template variables

The command field supports `{agent}`, replaced with the profile's resolved
agent name at sync time, and `{agent_dir}`, replaced with the agent's config directory:

```yaml
hooks:
  pre_tool:
    - command: "rtk hook {agent}"
```

This lets a single top-level hook declaration work across all your profiles
without per-profile duplication.

### Management

```bash
aide hook list                                          # show declared hooks
aide hook add --event pre_tool --command "rtk hook {agent}"  # add a hook
aide hook remove --event pre_tool --command "rtk hook {agent}"  # remove a hook
aide sync                                               # write to agent config
```

---

## Viewing and Editing

```
aide config                           # open Chat-first interactive config UI
aide config --manual                  # open 9-route Manual Settings dashboard
aide config setup                     # open interactive settings UI on First-Run Setup
aide config show                      # print all global config files
aide config edit                      # open $VISUAL / $EDITOR on config.yaml, validate after save (refuses inside AIDE_SANDBOX=on)
aide config schema show <kind>        # print an embedded JSON Schema to stdout
aide config schema export [--dir]     # export all JSON Schemas locally
aide config schema stamp [flags]      # add yaml-language-server $schema headers to existing files
```

### Interactive Settings UI (`aide config`)

Standalone `aide config` lands by default on **Chat-first** mode (`RouteProfileChat`), framed according to `preferences.launchpad_layout` with zero eager helper spawn on open. Press `Shift+O` (`O`) from Chat-first mode to open the 9-route **Manual Settings** dashboard, or launch directly into it with `aide config --manual` (also opened by `aide config setup`, `aide init --ui`, or `Shift+O` inside the mid-session Quick Menu). Press `?` in Manual Settings to toggle back to Chat-first mode while preserving unsaved staged edits.

The Manual Settings dashboard is organized into three sidebar groups:

- **`PROFILE (<active>)`**: `Overview` (`profile/overview`), `General & Auto-Switch` (`profile/general`), `Tools & Integrations` (`profile/tools`, built-in/custom capabilities with `c` `+ New Custom`, `e` full-canvas capability drill-down editor / built-in overrides, and `R` reset), `AI Providers & Keys` (`profile/providers`, masked API token entry), and `Access & Isolation` (`profile/access`, mode selector `Standard | preset:<name> | Custom | Disabled` plus `[Folders] [Environment] [Protections]` sub-tabs).
- **`ALL PROFILES`**: `Always Blocked` (`shared/blocked`, managing `never_allow` folders and `never_allow_env` env keys/wildcards) and `Isolation Presets` (`shared/presets`, shared `sandboxes:` with `Used by:` counts).
- **`SYSTEM`**: `Health & Sync` (`system/health` with `[Health] [Sync] [Preferences & Mux]` sub-tabs, deterministic finding fix jumps, and `preferences:`/`mux:` editing) and `Usage & Cost` (`system/usage`, synced to the active profile; uses `P:scope` to toggle `All Profiles`, `[/]` to switch views, and uppercase `W` for Weekly trends to avoid colliding with `aide config`'s `p`/`h`/`l`/`w`, while standalone `aide usage` and Quick Menu `Usage` keep `p`, `h`/`l`, and `w`).

**Navigation, autocomplete, setup, and safe writes:**

- **Mux-safe single-key shortcuts:** `p` opens the Profile Switcher (with `n`/`+` to create, `s`/`*` to set default, and `D` safe profile deletion with a `default_profile` replacement picker), `:` opens the Command Palette, `w` opens Review & Save, `/` filters or jumps to the Command Palette, `Tab` / `h` / `l` moves focus between the sidebar and canvas, `j`/`k` navigates rows, `[`/`]` switches sub-tabs or tool categories, `c`/`e`/`R` creates (`+ New Custom`), opens the full-canvas capability drill-down editor / built-in overrides, or resets overrides in `Tools & Integrations`, `a`/`A`/`x`/`e`/`Space`/`d`/`u` allow RO/RW, block, inline-edit, toggle permission, remove, or undo rules and `C` toggles the clean-env default in `Access & Isolation` / `Isolation Presets` (while `Always Blocked` uses `a` to block a folder, `v` to block an env variable, `e` to inline-edit, `d` to remove, and `u` to undo), `Esc` unwinds active input/modals/filters back to the sidebar, and `ctrl+r` reloads (with a dirty guard). Below 88 columns, the sidebar collapses into a toggleable drawer (`b`).
- **Key-only env and bounded path autocomplete:** Folder rule prompts complete paths as you type (`Tab` to accept, `Esc` to dismiss), and environment rule prompts suggest only host environment variable *names* without ever reading or displaying values (blocking pinned keys and `never_allow_env` on Allow, and flagging names matching `TOKEN|KEY|SECRET|PASSWORD|PASS|CREDENTIAL` as `secret key` with Review & Save warnings).
- **3-step First-Run Setup modal:** Opens automatically when no config exists or with `aide init --ui` / `aide config setup`: Step 1 **Choose Your AI Agent**, Step 2 **Protect Your API Keys** (local age key generation, `age-plugin-yubikey` hardware key discovery, manual `age1...` entry, and optional AI provider/key), Step 3 **Review & Confirm** (enforcing the `--force` backup guard; `Esc`/`S` skips directly into the settings UI).
- **Staged Review & Save (`w`) & inline YubiKey prompts:** All edits accumulate in a staged session draft so nothing touches disk until you confirm. Pressing `w` opens Review & Save (highlighting privilege-widening and secret-key warnings, checking for external edits on disk, and writing atomically with automatic rollback on failure). Any hardware-key PIN, confirmation, or touch prompts appear inline inside the terminal UI.

---

## Editor Schema & Autocomplete

`aide` ships Draft 2020-12 JSON Schemas for all five YAML configuration file shapes. Adding a `yaml-language-server` modeline at the top of a file prevents SchemaStore false positives (such as `profiles/*.yaml` matching unrelated schemas) and enables autocomplete, hover docs, and validation in Neovim, VS Code, Helix, Zed, and other YAML LSP editors:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/jskswamy/aide/main/schemas/profile.schema.json
agent: claude
capabilities:
  - k8s
```

| File | Schema Kind | Hosted URL (`main`) |
|------|-------------|---------------------|
| `~/.config/aide/config.yaml` | `config` | `https://raw.githubusercontent.com/jskswamy/aide/main/schemas/config.schema.json` |
| `~/.config/aide/profiles/<name>.yaml` | `profile` | `https://raw.githubusercontent.com/jskswamy/aide/main/schemas/profile.schema.json` |
| `~/.config/aide/sandbox.yaml` | `sandbox` | `https://raw.githubusercontent.com/jskswamy/aide/main/schemas/sandbox.schema.json` |
| `~/.config/aide/provisioning.yaml` | `provisioning` | `https://raw.githubusercontent.com/jskswamy/aide/main/schemas/provisioning.schema.json` |
| `.aide.yaml` | `project` | `https://raw.githubusercontent.com/jskswamy/aide/main/schemas/project.schema.json` |

Version-pinned release assets are also published on each GitHub Release at `https://github.com/jskswamy/aide/releases/download/<tag>/<kind>.schema.json` (and `releases/latest/download/<kind>.schema.json`).

**Automatic headers & preservation:** Whenever `aide` writes a new or modified config file, it prepends the default `# yaml-language-server: $schema=...` header if none is present. Existing custom `# yaml-language-server:` headers are always preserved.

**Dotfiles / Nix & offline use:**
- For configs stored in dotfiles, Nix/Home Manager repos, or shared `.aide.yaml` files, the hosted URL is portable across machines and teammates.
- For offline editing, run `aide config schema export` (writes to `~/.config/aide/schemas/`) or `aide config schema stamp --local` to export and stamp percent-encoded `file://` URIs onto existing config files.
