# aide CLI Reference

## aide

```
aide [flags] [-- agent-args...]
```

Resolves profile, decrypts secrets, and launches a coding agent. Without a
config file, auto-detects agents on PATH and passes arguments through. With a
config file, resolves the matching profile and applies environment, secrets, and
sandbox policy.

**Interactive Launchpad (bare `aide`):** On an interactive TTY without explicit
`--agent`, `--resume`, `--resolve`, `--no-session-host`, `--format json`, or
`-- <agent-args>`, bare `aide` opens the unified Launchpad (`convsearch`)
showing the `aide` wordmark, a top **`Assistant (←/→)`** bar (`To (←/→)` on
narrow terminals), a 1-line zero-SOPS posture bar (sandbox state, tool count,
alert count, and `i:status` toggle), a two-mode search bar (`/` local filter ·
`?` assistant-ranked search), and a single-column scrollable card feed with an
on-demand `i:status` launch preview drawer (merging the omnibox and toggles at
width `>= 88`):

- **Row 0 (`+ Start new conversation in <assistant>`)** is selected by default
  (press `i` anytime to open the `i:status` launch preview drawer showing
  `Matched`, `Provider`, `Sandbox`, `Tools`, fresh grants, and alerts). Press
  `Enter` to launch immediately (`Esc`, after unwinding filters/drawers, or
  `Ctrl+C` quits without launching), `←`/`→` + `Enter` to launch in another
  eligible assistant, `?` to turn this slot into a full-width auto-wrapping
  assistant search prompt and live progress view, or `Shift+O` to open
  Chat-first `aide config`.
- **Rows 1..N** list recent conversations for the active profile under
  `─ Recent conversations ─` with a directly attached filter strip (`/` local
  text filter; `Folder (f)` defaults to `[This folder]` and auto-widens to
  `[All]` if empty; `From (a)` filters by source assistant; `When (t)` cycles
  local calendar-day buckets `Any`/`Today`/`Yesterday`/`7d`/`30d`; `Live (s)`
  filters to active peer PIDs; `c` clears active narrowing filters). Pressing
  `Esc` on rows `1..N` or with an active filter/drawer unwinds back toward Row
  0; pressing `Esc` at Row 0 quits without launching. When an exact live session
  is running in Rex, tmux, or Herdr (verified via `PID + StartTime` and live mux
  pane lookup), the row displays `Jump to <mux> pane [Enter ↵]` — pressing
  `Enter` focuses that pane and exits Launchpad cleanly (falling back to normal
  resume with a brief notice if the pane closed or jumping is unsupported).
- **Inline YubiKey unlock (`?`):** Startup stays zero-SOPS; pressing `?` and
  submitting a query on a YubiKey-encrypted profile opens an inline unlock
  modal (`r:retry` / `Esc:cancel` if unplugged) and reuses the unlocked
  profile-scoped cache when launching a session in the same profile without a
  second touch (reset on `Shift+O` Settings reload or profile switch).
- **`preferences.launchpad_layout`:** Defaults to `centered` (compact framed
  card), and can be set to `inline` (non-alt-screen compact box preserving
  scrollback) or `fullscreen` via `config.yaml`, `.aide.yaml`, or `Shift+O`
  Settings.
- **`preferences.show_info` matrix:** `always` opens the Launchpad; `warnings`
  opens the Launchpad only when alerts/notices exist (clean launches start
  directly); `off` starts directly with no pre-launch UI.
- **Explicit bypasses:** Passing `--agent`, `--resume`, `--resolve`,
  `--no-session-host`, `--format json`, `-- <agent-args>`, or running non-TTY
  bypasses the Launchpad. Interactive `sessionhost` launches with explicit flags
  (`--agent`, `--resolve`, or interactive `-- <agent-args>`) show the inline
  pre-spawn Launch HUD; `--resume` and launches that just completed an
  interactive YubiKey unlock skip the 3-second Launch HUD and start immediately
  unless `--resolve` is passed; `--no-session-host`, `--format json`, and
  non-TTY runs print static startup info without `sessionhost` or inline Launch
  HUD.

**Persistent Flags** (available to all subcommands):

| Flag | Default | Description |
|------|---------|-------------|
| `--resolve` | false | Show detailed startup info (agent path, env sources, sandbox) |
| `--format` | human | Output format for read/query commands: `human` or `json`. Also settable via `$AIDE_FORMAT`. |

**Local Flags:**

| Flag | Default | Description |
|------|---------|-------------|
| `--agent <name>` | | Override which agent (harness) to launch, for this run only |
| `--profile <name>` | | Use this profile instead of the one matched for the directory |
| `--gateway <name\|none>` | | Use this gateway for this run (one value; `none` is the harness's own login); replaces the saved choice. A plain `credentials:` binding name selects that binding instead |
| `--with <caps>` | | Activate capabilities for this session (e.g., `--with k8s,docker`) |
| `--without <caps>` | | Disable profile capabilities for this session |
| `--auto-approve` | false | Run agent without permission checks (the sandbox still applies) |
| `--no-auto-approve` | false | Override config: require permission checks |
| `--clean-env` | false | Start agent with only essential environment variables |
| `--ignore-project-config` | false | Launch without applying .aide.yaml |
| `--no-session-host` | false | Disable the interactive PTY session host and run the agent directly |
| `--resume [<id>]` | `"latest"` when bare `--resume` | Resume a previous aide or harness session (pass a session UUID, harness ID, or `'latest'`) |
| `--unrestricted-network`, `-N` | false | Allow unrestricted network access, ignoring config port rules |
| `--diagnose` | false | Wrap the run and write a redacted post-mortem on exit |
| `--diagnose-trace` | false | Implies `--diagnose`; also capture macOS sandbox denials (Darwin only) |
| `--variant <cap=variant>` | | Pin variants for capabilities in `--with` (repeatable; must match a `--with` capability) |
| `--version`, `-v` | | Print aide version, commit, and build timestamp and exit |
| `--yes` | false | Auto-approve variant consent prompts (non-interactive workflows) |

```
aide -- --no-permissions
```

One-time flags never change saved preferences. Precedence:

- Profile: `--profile`, else match rules, else `default_profile`.
  `.aide.yaml` `profile:` never selects a profile; a mismatch prints a
  note suggesting `--profile`.
- Harness: `--agent`, else the repository preference saved with
  `aide project set`, else a trusted `.aide.yaml` `agent:`, else the
  profile's `agent:`.
- Gateway: `--gateway`, else the repository preference (`aide gateway
  use --repo`, `aide project set --gateway`), else the profile's
  `gateway_choice:`, else the harness's own login when no gateway is
  marked for it. `claude` and `codex` with gateways marked and no choice
  open a picker on a terminal and exit `78` otherwise. aide never picks a
  gateway on its own. See [Gateways](configuration.md#gateways).
- Credentials: plain `credentials:` bindings selected by
  `default_credentials:` are injected into the harnesses they serve,
  skipping bindings restricted to other agents; `--gateway <credential>`
  replaces that selection and `--gateway none` injects none. Bindings
  outside it are not injected.

**Exit codes:** `78` (`EX_CONFIG`) when a `claude` or `codex` gateway
choice is unset in a script (stderr names the gateways and the command
to choose one: `aide gateway use <name|none> --agent <a>` or
`--gateway <name|none>`), and when `aide session apply`, `aide restart`,
or `--restart` runs non-interactively or from the target session's own
TTY without `--ui-bridge-stdin`. Other failures exit `1`.

---

## aide resume

```
aide resume [id | latest | - | query...] [flags] [-- agent-args...]
```

Opens the unified Launchpad (`convsearch`) focused on recent conversations for
the active profile, or resumes/hands off directly when given an explicit target.
Selecting a different **`Assistant (←/→)`** than the conversation's
source assistant transfers context via `internal/handoff.Build` (cross-assistant
handoff).

| Flag | Default | Description |
|------|---------|-------------|
| `--profile <name>` | resolved from cwd | Profile to search |
| `--agent <name>` | profile default | Target assistant (harness) to open or hand off into |
| `--gateway <name\|none>` | saved choice | Gateway or plain `credentials:` binding to use for this run |
| `--last`, `-l` | false | Directly resume the most recent conversation in this folder |
| `--auto-approve` | false | Run agent without permission checks (sandbox still applies) |
| `--no-auto-approve` | false | Override config: require permission checks |
| `--with <caps>` | | Activate capabilities for this session (e.g., `--with k8s,docker`) |
| `--without <caps>` | | Disable profile capabilities for this session |

**Positional precedence:**

1. `--last` / `-l` / `latest` — headless direct launch of the most recent
   conversation in `$PWD` (falling back to the profile's most recent entry if
   none exist in `$PWD`).
2. `-` — headless direct launch of the previous (2nd-most-recent) conversation.
3. Exact match against a local transcript session ID or `aide` `session.Store`
   ID — headless direct launch.
4. Any other positional text (e.g., `aide resume auth-fix`) — opens the
   Launchpad pre-filtered in `/` local mode with `<query>`.
5. No arguments — opens the Launchpad on the most recent conversation (`Esc`
   unwinds filters/matches, then quits).

Cross-folder launches validate the destination workspace (fail-closed) and print
a stderr reminder after exit: `aide: session in <target> ended; your shell is still in <cwd>.`
In the interactive Launchpad (and `Ctrl+]` Tab `2 Switch`), exact live sessions
open in Rex, tmux, or Herdr show `Jump to <mux> pane [Enter ↵]` to focus the
running pane directly instead of re-attaching in place (falling back to resume
with a notice if the pane is gone or unsupported, and skipping auto-resume on
partial multi-step focus in tmux/Herdr). Submitting a `?` query on a
YubiKey-encrypted profile unlocks inline and shares the unlocked cache with the
subsequent session launch. Resumed launches and launches that just completed an
interactive YubiKey unlock skip the 3-second Launch HUD and start immediately
(use `aide --resume <id> --resolve` to display startup info).

---

## aide which

```
aide which [--verbose | -v] [--resolve] [--profile <name>] [--agent <name>] [--gateway <name|none>] [--format human|json]
```

Fast, non-interactive profile summary for the current directory. Prints a
concise 6–9 line card (`statusview.RenderCompact`) showing the matched profile and
match rule, agent binary and config directory, provider/gateway status, sandbox
summary, active/detected tools, and any high-salience posture alerts.

Pass `-v` / `--verbose` or `--resolve` to print the full static status breakdown
instead of the compact card. `--resolve` also decrypts and displays secret keys
and expanded env values.

```
aide which
aide which --verbose
aide which --resolve
```

Pass `--agent <name>` to report what `aide --agent <name>` would launch:
that agent, and the profile directory it gets when the profile sets
`config_dir_name:`.

```
aide which --agent pi
```

`--format json` continues to emit `ui.BannerData` (`context_name`, `agent_name`,
`profile_source`, `agent_source`, `credential_source`, `credential_selection`).

---

## aide status

```
aide status [--no-ui | -i/--ui] [--compact] [--resolve] [--profile <name>] [--agent <name>] [--gateway <name|none>] [--format human|json]
```

Shows the current profile, identity/match provenance, active capabilities,
environment provenance, sandbox tier and evaluated guards, project trust layers,
live sessions, and posture alerts for the working directory.

On an outer interactive TTY, `aide status` opens a responsive split-pane TUI
(`statusview`) unless `--no-ui`, `--compact`, `--format json`, `CI`, `TERM=dumb`,
or `AIDE_SANDBOX=on` is set (in which case it emits a TUI-styled static report
and returns immediately without blocking).

| Flag | Description |
|------|-------------|
| `--no-ui` | Print static status report without launching the interactive TUI |
| `-i`, `--ui` | Force the interactive status TUI (requires TTY stdin and stdout) |
| `--compact` | Render the compact single-card summary in static output |
| `--resolve` | Decrypt secrets and display redacted resolved env values in human static and initial TUI output (`--format json` ignores `--resolve` and emits `secret_key_count` only; use `aide which --format json --resolve` for `env_items` and `secret_keys`) |
| `--profile <name>` | Inspect this profile instead of the directory-matched profile |
| `--agent <name>` | Report as if launched with `--agent` (agent and profile directory) |
| `--gateway <name\|none>` | Preview with this gateway choice (or `none` for harness login) |

Inside the interactive `aide status` TUI:
- `j`/`k` navigate sections (`Posture Alerts`, `Routing & Identity`, `Project & Worktree`, `Isolation & Guards`, `Tools & Capabilities`, `Environment & Secrets`, `Live Sessions`, `Recent Crash`).
- `/` filters tools, paths, and env vars; `Enter` opens `aide config` directly on the owning route.
- `d` opens interactive `aide doctor`; `r` unlocks and redacts secret-backed env values inline via `yubikey.Modal` (zeroing byte slices on exit); `q`/`Esc` quits.

`aide which` and `aide status` also report selection provenance
(`profile_source`, `agent_source`, `credential_source`, and
`credential_selection` in `--format json`).

---

## aide usage

```
aide usage [--all | --profile NAME] [--refresh]
aide usage [--all | --profile NAME] --raw
aide usage [--all | --profile NAME] [--] [ccusage-args...]
aide usage --setup [--force]
aide usage --help
```

Inspect AI spend and token usage backed by the external `ccusage` binary and a
daemonless per-scope disk cache (`~/.local/state/aide/usage/`, `0700`/`0600`).
Install `ccusage` first for live reports: `brew install ccusage` or
`nixpkgs: pkgs.ccusage`. Help, setup, and reading previously cached snapshots
work even when `ccusage` is unavailable; a missing binary on a live/refresh path
prints an install hint.

On an interactive terminal (both stdin and stdout connected to a TTY), bare
`aide usage` (with optional `--all`, `--profile NAME`, and/or `--refresh`) opens
a full-screen 4-view BubbleTea TUI served immediately from cache with an
`Updated @ HH:MM` freshness badge:

- **`1` Overview**: 4 responsive KPI cards (`Today`, `Last 7d`, `Last 30d`, `All Time`) with cache-hit ratio, live Active 5h Billing Block burn bar (when active), 14–30 day spend sparkline, and Top Agents / Top Models bars.
- **`2` Trends**: Viewport-filling Daily (`d`), Weekly (`w`, or uppercase `W` inside `aide config` `Usage & Cost`), and Monthly (`m`) vertical bar charts (data-aware daily window up to 90 days), Cost/Tokens toggle (`$`), a data-aware viewport-filling calendar activity heatmap (up to 52 weeks in Daily view), and a scrollable ledger.
- **`3` Breakdown**: By Agent (`a`), By Model (`m` with Input/Output/Cache stacked token bars), and By Profile (`c` in `All Profiles` scope).
- **`4` Sessions**: Grouped by project folder with cost/token/count subtotals, displaying human-readable session titles (enriched from local Claude, Pi, and Codex session metadata, with a model + short-ID fallback), sort (`o`: Cost / Tokens / Recent), live filter (`/`), and expandable drawer (`Enter`) showing full folder path, raw session ID, and per-model breakdowns.
- **Global keys (standalone & Quick Menu)**: `1`–`4` (standalone) or `h`/`l`/`[`/`]`/`←`/`→` switch views, `p` cycles scope (`All Profiles` + configured profiles), `r` force-refreshes, `s` configures Pi named stores, `?` opens help, `q`/`Esc` quits.
- **Inside `aide config` -> `Usage & Cost`**: `P` (`P:scope`) toggles `All Profiles` vs the active profile, `[`/`]` switches views, and uppercase `W` selects Weekly trends so they do not collide with `aide config`'s global `p` (Profile Switcher), `h`/`l` (pane focus), and `w` (Review & Save) shortcuts. Standalone `aide usage` and the Quick Menu `Usage` tab keep `p`, `h`/`l`, and `w`.

Running `aide` sessions (`sessionhost`) periodically refresh cached snapshots in
the background (default every `5m`, configurable via `usage.refresh_interval`).
If the cache is cold or stale when you open the TUI (or `aide config usage`
inside `aide config` or the `Ctrl+]` Quick Menu `Usage` tab, which embeds the same 4-view
dashboard with a `D`-toggled `Diagnostics` sub-mode for Effective Policy, Env
Inspector, and zero-restart `d:diagnose`), aide serves any cached data
immediately and spawns a detached one-shot refresher under a single
`refresh.lock`, auto-reloading the view as soon as the fresh snapshot lands.

When stdout or stdin is **not** a TTY (piped/scripted), `--raw` is given, or
explicit `ccusage` arguments are passed, `aide usage` falls back directly to
classic `ccusage` passthrough (defaulting to `ccusage daily`), preserving scripts
such as `aide usage | cat` or `aide usage daily --json`. On a non-TTY,
`aide usage --refresh [--all | --profile NAME]` performs a synchronous cache
refresh under `refresh.lock` and prints a one-line summary.

| Flag | Description |
|------|-------------|
| `--all` | Merge existing profile data directories; mutually exclusive with `--profile` |
| `--profile NAME` | Report a named profile regardless of the current directory (shell completion lists configured names) |
| `--raw` | Bypass the interactive TUI and pass through directly to `ccusage daily` |
| `--refresh` | Force-refresh cached usage data for the selected scope (triggers refresh on TUI startup, or runs synchronously on non-TTY) |
| `--setup` | Write or refresh named pi stores in `~/.claude/ccusage.json`, then exit |
| `--force` | With `--setup`, write without a TTY confirmation prompt |
| `--help`, `-h` | Show aide usage help; `-- --help` shows ccusage help instead |

```bash
aide usage                           # interactive TUI for CWD-matched profile (or ccusage daily when piped)
aide usage --all                     # interactive TUI across all configured profiles
aide usage --profile work --refresh  # open TUI (or refresh synchronously if piped) with fresh work data
aide usage --raw                     # direct ccusage daily passthrough even on a TTY
aide usage blocks --active           # ccusage report flags pass through
aide usage --profile work daily      # work profile, from any directory
aide usage --all daily --json        # merged data, JSON report on stdout
aide usage --setup                   # preview config diff, confirm on a TTY
aide usage --setup --force           # non-interactive setup
aide usage -- --help                 # ccusage help, not aide help
aide usage -- --all                  # ccusage's --all, not aide's scope flag
```

Aide consumes its own flags only *before* the first report argument or `--`.
After that, arguments belong to ccusage: `aide usage daily --json` passes
`--json` through; use `--` to disambiguate colliding flags such as `--all`
and `--help`. `--setup` accepts no scope or report arguments; `--force` alone
is an error.

In profile scope, aide resolves the CWD match (or the explicit name), removes
inherited ccusage data-directory variables, and sets each source's computed
profile directory even if it does not exist. Missing data may give an empty
unified report or a visible source error, **not another profile's data**.
`--all` merges only existing directories. It combines Claude, Codex, OpenCode,
and Gemini roots where supported, but ccusage's `COPILOT_HOME` accepts a
single directory: aide takes the first in profile-name order and warns on
stderr naming skipped profiles. Warnings do not contaminate JSON stdout.

For pi, `--all` deliberately leaves `PI_AGENT_DIR` unset. Run `--setup` first
to add isolated profiles' named pi stores (and an existing omp sessions store)
to `~/.claude/ccusage.json`; otherwise the merged view may omit isolated pi
sessions. The default pi store is never added as a named store: ccusage rejects
paths overlapping its default store. A profile-scoped report instead sets its
own `PI_AGENT_DIR` and does not use the merged store labels. Setup validates
paths and existing JSON before writing, preserves unrelated settings, shows a
diff and requires TTY confirmation unless `--force` is given. Check the diff
before accepting; `--force` bypasses that protection.

Version 1 supports ccusage only. To add another reporting tool, add one
`Backend` entry with its environment mappings and optional `Setup` hook in
`internal/usage/usage.go`, with tests; there is no plugin or backend-selection
flag yet. ccusage estimates usage from local logs; server-side quota and
authoritative 5-hour/weekly percentages remain in the agent's own `/usage`.

---

## aide rtk

```
aide rtk gain [--profile NAME [rtk-gain-args...]]
```

Reports [rtk](https://github.com/rtk-ai/rtk) token savings per aide
profile. `gain` is its only subcommand; `rtk` itself takes no flags.

### aide rtk gain

```
aide rtk gain
aide rtk gain --profile NAME [--] [rtk-gain-args...]
```

Shows [rtk](https://github.com/rtk-ai/rtk)'s token savings. With no
arguments it prints one row per profile's rtk database
(`<rtk data dir>/profiles/<profile>`), a row for usage recorded outside
aide (rtk's shared `history.db`), and a total; the savings % of the total
is recomputed from the summed tokens. A database that cannot be read
shows as an `unreadable` row, with the reason below the table; the
other rows still count.

With `--profile`, it runs rtk's own `rtk gain` on that profile's
database and passes every following argument through, for example
`--graph`, `--history`, `--project` or `--format json`. Any other
argument without `--profile` is an error.

Run it outside an aide session: inside one, the sandbox only grants the
current profile's rtk dir. aide sets `RTK_DB_PATH`, `RTK_TEE_DIR` and
`RTK_RECALL_DB` for each session when the `rtk` capability is on (see
[capabilities](capabilities.md)).

## aide gateway

```
aide gateway add [<preset>|<name>] [flags]
aide gateway list [--all] [--models]
aide gateway use [<name|none>] --agent <a> [--repo] [--unset]
aide gateway edit [<name>] [flags]
aide gateway sync [<name>]
aide gateway remove <name> [--keep-secret]
```

Registers LLM gateways on a profile, stores their keys in the profile's
age secret store, and writes `aide-<name>` provider entries into each
marked agent's config. `--profile` (default: the profile matched for
the directory) applies to every subcommand.

A launch with an unset `claude` or `codex` choice and no terminal exits `78`.
Full behaviour, presets and validation: [Gateways](configuration.md#gateways).

### aide gateway add

```
aide gateway add [<preset>|<name>] [--url <url>] [--api <protocol>] [--no-auth] [--region <r>] [--project <p>] [--from-env[=VAR] | --key-stdin] [--key <name>] [--secret-store <name>] [--age-key <key>] [--generate-age-key] [--model <id>] [--refresh-ttl <dur>] [--agents <list>] [--default | --default-for <a>]... [--force] [--profile <name>]
```

Encrypts the key (creating a default age identity on a terminal, or with
`--generate-age-key`), saves `gateways:` and records `gateway_choice: none`
for any marked `claude` or `codex` whose choice was unset, unless
`--default` or `--default-for <a>` makes the new gateway the choice. It
fetches `/v1/models` and syncs the agent files. The key is read from a
hidden prompt, `--key-stdin` or `--from-env`, never from a flag value.

| Flag | Default | Description |
|------|---------|-------------|
| `--url <url>` | | Gateway base URL (`https://`, or `http://` for localhost only) |
| `--api <protocol>` | | Wire protocol for a custom gateway (`anthropic-messages`, `openai-chat`, or `openai-responses`) |
| `--no-auth` | false | Gateway takes no key (loopback URLs only) |
| `--region <r>` | | Cloud region for a provider switch (`bedrock`, `vertex`) |
| `--project <p>` | | Cloud project for a provider switch (`vertex`) |
| `--from-env[=VAR]` | | Read the key from `VAR` (bare `--from-env` reads the preset's usual variable) |
| `--key-stdin` | false | Read the key from stdin |
| `--key <name>` | `<name>_token` | Secret key name inside the secret store |
| `--secret-store <name>` | profile store or profile name | Secret store for the gateway key |
| `--age-key <key>` | discovered age identity | `age1...` recipient for a new secret store |
| `--generate-age-key` | false | Create an age identity when none exists, even without a terminal |
| `--model <id>` | none | Model the agents start on |
| `--refresh-ttl <dur>` | `"24h"` | Launch-time model refresh interval (e.g. `12h`, `24h`, `168h`) |
| `--agents <list>` | preset's, else `claude,pi,omp,opencode,codex` | Comma-separated agents to configure |
| `--default` | false | Make this gateway the choice for every agent it serves |
| `--default-for <agent>` | | Make this gateway the choice for these agents (repeatable) |
| `--force` | false | Replace a gateway of the same name with another URL, or overwrite an existing secret key |
| `--profile <name>` | matched profile | Target profile |

```
aide gateway add openrouter-anthropic --from-env --profile work
aide gateway add corp --url https://gateway.example.com --key-stdin
```

### aide gateway list

```
aide gateway list [--all] [--models] [--format json]
```

Shows each gateway's URL, store and key name, cache age, file status per
agent and the agents it is chosen for. Values are never printed.

| Flag | Description |
|------|-------------|
| `--all` | Show gateways across all profiles |
| `--models` | Include each gateway's cached models |

```
aide gateway list --models
```

### aide gateway use

```
aide gateway use [<name|none>] --agent <a> [--repo] [--unset] [--restart]
```

Sets the choice for one agent in the profile (or this repository with
`--repo`). `none` is the agent's own login and `--unset` removes the
choice. On a terminal without a name it shows the picker, with nothing
preselected.

| Flag | Description |
|------|-------------|
| `--agent <a>` | Agent the choice is for (`claude`, `codex`, `pi`, `omp` or `opencode`) |
| `--repo` | Save for this repository only, not in the profile |
| `--unset` | Remove the saved choice |
| `--restart` | Hot-restart the matching active aide session after saving |
| `--ui-bridge-stdin` | Read the `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <n>`, `--pane <id>`, `--rex-block <id>`, `--cwd <dir>` | Target the session to restart (see [aide session](#aide-session)) |

Confirmation proof runs before mutating config and rolls back on failure.

```
aide gateway use corp --agent claude
aide gateway use none --agent codex --repo
```

### aide gateway edit

```
aide gateway edit [<name>] [--name <new>] [--url <url>] [--refresh-ttl <dur>] [--agents <list>] [--rotate-token] [--key-stdin] [--from-env[=VAR]] [--secret-store <name>] [--key <name>] [--age-key <key>] [--force] [--profile <name>]
```

Updates a gateway in place. With no flags on a terminal, it walks
each field with its current value as the default. `--name <new>` renames
a gateway (there is no `rename`), migrating its key, cache, choices and
agent entries.

| Flag | Description |
|------|-------------|
| `--name <new>` | Rename the gateway |
| `--url <url>` | New base URL (`https://`, or `http://` for localhost only) |
| `--refresh-ttl <dur>` | New launch-time model refresh interval |
| `--agents <list>` | Comma-separated agents to configure, or `all` |
| `--rotate-token` | Prompt for a new bearer token and re-sync models |
| `--key-stdin` | Read a new bearer token from stdin |
| `--from-env[=VAR]` | Read a new bearer token from `VAR` (bare `--from-env` reads the preset's usual variable) |
| `--secret-store <name>` | Move the token to this secret store |
| `--key <name>` | Secret key name inside the store |
| `--age-key <key>` | `age1...` recipient for a new secret store |
| `--force` | Overwrite an existing unclaimed secret key in the target store |

```
aide gateway edit corp --rotate-token
aide gateway edit corp --name corp-prod
```

### aide gateway sync

```
aide gateway sync [<name>]
```

Fetches each gateway's `/v1/models` now, whatever its `refresh_ttl`,
updates the cached catalogue, and writes it into every provisioned agent
config. Takes no flags beyond `--profile`.

```
aide gateway sync corp
```

### aide gateway remove

```
aide gateway remove <name> [--keep-secret]
```

Deletes the gateway, its cache and its agent entries, and the key unless
`--keep-secret` is set or another user of the key remains. Choices that
named it become unset.

| Flag | Description |
|------|-------------|
| `--keep-secret` | Keep the token in the secret store |

```
aide gateway remove corp --keep-secret
```

---

## aide project

User-local preferences for the current repository, keyed by profile
and the normalized `origin` remote, stored in
`~/.local/state/aide/preferences.json`. Worktrees and clones of the
same repository share them under the same profile. They hold names
only, never secret values, and never touch `.aide.yaml` or
`config.yaml`. In a directory without an `origin` remote, `set` and
`clear` refuse; launches use the profile defaults.

```
aide project set [--profile <name>] [--agent <agent>] [--gateway <name|none>]
aide project clear [--profile <name>] [--agent [<agent>]] [--gateway]
aide project clear --reset
aide project show [--profile <name>] [--format json]
```

### aide project set

Changes only the fields it names and checks them the way a launch would
(agent known and supported by the profile's config dir, gateway
defined in the profile and marked for the agent, or `none`). `--gateway none`
saves the agent's own login; `--agent` says which agent the gateway applies to
(or uses the saved default agent).

| Flag | Description |
|------|-------------|
| `--agent <name>` | Default agent for this repository (or the agent `--gateway` applies to) |
| `--gateway <name\|none>` | Gateway to use by default, or `none` for the agent's own login |
| `--profile <name>` | Save under this profile instead of the one matched here |

```
aide project set --gateway corp --agent claude
```

### aide project show

Prints the preferences saved for this repository. `--format json` prints
`profile`, `repository`, `agent`, `gateway` and `file`.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Show preferences under this profile instead of the one matched here |

```
aide project show --format json
```

### aide project clear

With `--agent` or `--gateway` it clears that field (`--gateway --agent <a>`
clears one agent's choice); with neither, both. Cleared fields fall back
to `.aide.yaml` and the profile defaults. `--reset` moves the whole
preferences file aside to `<file>.corrupt-<timestamp>` (nothing is
deleted) and starts empty; use it when aide reports the file unreadable.

| Flag | Description |
|------|-------------|
| `--agent [<agent>]` | Clear only the saved agent (with `--gateway`, only this agent's choice) |
| `--gateway` | Clear only the saved gateway choices |
| `--profile <name>` | Clear under this profile instead of the one matched here |
| `--reset` | Move the whole preferences file aside |

```
aide project clear --gateway --agent claude
```

---

## aide prompt

```
aide prompt [--starship-config] [--compact] [--gateway]
```

Output a compact profile line for shell prompt integration.

**Flags:**
- `--starship-config`: Print a ready-to-use `starship.toml` snippet to stdout
- `--compact`: Remove spaces between prompt segments
- `--gateway`: Include the active harness's gateway choice segment (`⇄<gw>`, `⇄login`, or `⇄?`, omitted on harnesses without gateway support; also enabled by `preferences.prompt_gateway: true`)

**Output format:**
```
profile [profile-icon] [agent-icon] [⇄<gw>|⇄login|⇄?] [status]
```

Status indicators:
- `🛡`: sandbox is active
- `⚠`: `.aide.yaml` is present but untrusted (run `aide trust`)
- `🚫`: `.aide.yaml` has been denied

**Exits 1** with no output when no profile matches the current directory. Starship hides the module automatically on non-zero exit.

**Starship setup:**
```bash
aide prompt --starship-config >> ~/.config/starship.toml
```

---

## aide validate

```
aide validate
```

Checks config structure, verifies agent binaries exist on PATH, confirms secret
files exist on disk, and flags profile match rules that can never activate.
Exits non-zero if errors are found.

```
aide validate
```

---

## aide explain

```
aide explain [topic] [--format human|agent|json]
```

Explains how to configure `aide` using embedded recipes plus a redacted,
read-only snapshot of your current configuration. Secret values are never shown;
only `{{ .secrets.X }}` template references and store names appear. Passing an
optional `[topic]` prints that single recipe and exits.

| Flag | Default | Description |
|------|---------|-------------|
| `--format <fmt>` | `human` | Output format: `human`, `agent` (markdown for injection), or `json` |

```
aide explain
aide explain --format agent
aide explain --format json
```

---

## aide doctor

```
aide doctor [--profile <name>] [--agent <name>] [--gateway <name|none>] [--fix] [--no-ui | -i/--ui] [--format human|json]
```

Evaluates the unified diagnostic suite (`EvaluateDoctor`) for what launch would
use in the current directory (profile and why it matched, agent, secret store,
capabilities with their variants, sandbox guards and network, trust state of
each `.aide.yaml`, provisioning and skillshare drift, and capabilities whose
project markers are present), then reports every finding here and across the
rest of the config. Each finding has a severity (error, warning, or tip) and
either an `aide` fix command or written steps.

On an outer interactive TTY (when `--fix`, `--no-ui`, `--format json`, `CI`,
`TERM=dumb`, and `AIDE_SANDBOX=on` are not active), `aide doctor` opens the
interactive `doctorview` TUI with scope pills (`This Directory`, `Other Profiles`,
`All`), a recent crash banner (`~/.cache/aide/diagnose/*.md`, press `v` to
preview), `/` filtering, `f` single-finding fix confirmation, `F` safe batch
fix (excluding `[WIDENS ACCESS]` fixes), and `Enter` to jump to the owning
`aide config` route or `$VISUAL` / `$EDITOR` for YAML parse errors.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Use this profile instead of the one matched for this directory |
| `--agent <name>` | Report as if launched with `--agent` (agent and profile directory) |
| `--gateway <name\|none>` | Use this gateway (or `none` for the harness's own login) for this run; replaces the saved and default choice |
| `--fix` | Run each finding's fix command, asking before each one (static CLI mode) |
| `--no-ui` | Print static diagnostic report without launching the interactive TUI |
| `-i`, `--ui` | Force the interactive doctor TUI (requires TTY stdin and stdout; cannot combine with `--fix`) |

It changes nothing until you confirm a fix, and never decrypts secrets. It
exits non-zero (`exit 1`) whenever unfixed error findings remain at exit
(including when quitting the interactive TUI with unresolved errors), as
`aide validate` does. By default inside an aide session (`AIDE_SANDBOX=on`), `aide doctor`
skips the interactive TUI and emits a non-blocking static report (passing `-i`/`--ui`
on a TTY opens the read-only TUI with fixes disabled, and `--format json` emits JSON).
It also checks `$XDG_CONFIG_HOME/rex/aide.lua` for retired `v3` CLI flags
(`mux.rex.stale_flags`) and suggests `aide mux rex install` to refresh it.

`--fix` offers each finding's command one at a time, shows what it changes
and its side effects (and whether it widens what the agent can reach), and
runs it only after a yes. Without a terminal it runs nothing. After each fix
the checks run again; the first failing fix stops the run. `--fix` refuses to
run inside an aide session or when the config does not load. The report then
lists each fix as `ran`, `failed`, `skipped` or `not-run`.

`--format json` prints the report with a `schema_version` for scripts and the
Claude Code plugin. To explain a run that already failed, use
`aide --diagnose`.

---

## aide init

```
aide init [--force] [--ui]
```

Creates an initial config file. Detects agents on PATH and prompts for the
primary agent. Optionally sets up a secrets file. With `--force`, backs up all
existing split config YAML files (`config.yaml`, `sandbox.yaml`,
`provisioning.yaml`, `profiles/*.yaml`) to
`$XDG_STATE_HOME/aide/backups/<UTC-timestamp>/` (leaving `secrets/` untouched)
after prompts complete and before overwriting. With `--ui`, opens the interactive settings UI directly on the 3-step **First-Run Setup**
modal (requires a TTY on stdin and stdout).

| Flag | Description |
|------|-------------|
| `--force` | Overwrite existing config (creates full backup in state directory) |
| `--ui` | Open the interactive settings UI directly on the 3-step First-Run Setup modal |

```
aide init --force
aide init --ui
```

---

## aide cap

Manage capabilities -- reusable bundles of sandbox paths, environment
allowlists, and deny rules that can be composed and activated per session.

### aide cap list

```
aide cap list [flags]
```

Lists all capabilities (built-in and user-defined).

| Flag | Description |
|------|-------------|
| `--profile <name>` | Show enabled/disabled status for a specific profile instead of the current one |

```
aide cap list
```

### aide cap show

```
aide cap show <name>
```

Shows capability details with resolved inheritance.

```
aide cap show k8s
```

### aide cap create

```
aide cap create <name> [flags]
```

Creates a custom capability.

| Flag | Description |
|------|-------------|
| `--extends <cap>` | Inherit from an existing capability |
| `--combines <caps>` | Compose multiple capabilities together |
| `--readable <path>` | Add a readable path (repeatable) |
| `--writable <path>` | Add a writable path (repeatable) |
| `--deny <path>` | Add a denied path (repeatable) |
| `--env-allow <var>` | Allow an environment variable (repeatable) |
| `--description <text>` | Human-readable description |

```
aide cap create my-k8s --extends k8s --writable ~/.kube --description "K8s with local kubeconfig"
```

### aide cap edit

```
aide cap edit <name> [flags]
```

Modifies a user-defined capability. Cannot edit built-in capabilities.

| Flag | Description |
|------|-------------|
| `--add-readable <path>` | Add a readable path (repeatable) |
| `--add-writable <path>` | Add a writable path (repeatable) |
| `--add-deny <path>` | Add a denied path (repeatable) |
| `--remove-deny <path>` | Remove a denied path (repeatable) |
| `--add-env-allow <var>` | Allow an environment variable (repeatable) |
| `--remove-env-allow <var>` | Remove an environment variable allowance (repeatable) |
| `--description <text>` | Update description |

```
aide cap edit my-k8s --add-writable /tmp/helm-cache --description "K8s with Helm"
```

### aide cap enable

```
aide cap enable <capability>[,capability...] [flags]
```

Adds one or more capabilities to the project `.aide.yaml`, or to the matched profile with `--global`.

| Flag | Description |
|------|-------------|
| `--global` | Apply to user-level config instead of the project |
| `--profile <name>` | Target a specific profile name (requires `--global`) |
| `--main` | In a linked git worktree, edit the main checkout's `.aide.yaml` instead of the worktree's own |
| `--restart` | Hot-restart the matching active aide session after saving (confirmation proof runs before config mutation) |
| `--ui-bridge-stdin` | Read `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <pid>` | Target aide host PID (with `--restart`) |
| `--pane <id>` | Target multiplexer pane ID (with `--restart`) |
| `--rex-block <id>` | Target Rex block ID (with `--restart`) |
| `--cwd <dir>` | Target session working directory or project root (with `--restart`) |

```
aide cap enable docker
aide cap enable docker,k8s --restart
```

### aide cap disable

```
aide cap disable <capability>[,capability...] [flags]
```

Removes one or more capabilities from the project `.aide.yaml`, or from the matched profile with `--global`.

| Flag | Description |
|------|-------------|
| `--global` | Apply to user-level config instead of the project |
| `--profile <name>` | Target a specific profile name (requires `--global`) |
| `--main` | In a linked git worktree, edit the main checkout's `.aide.yaml` instead of the worktree's own |
| `--restart` | Hot-restart the matching active aide session after saving (confirmation proof runs before config mutation) |
| `--ui-bridge-stdin` | Read `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <pid>` | Target aide host PID (with `--restart`) |
| `--pane <id>` | Target multiplexer pane ID (with `--restart`) |
| `--rex-block <id>` | Target Rex block ID (with `--restart`) |
| `--cwd <dir>` | Target session working directory or project root (with `--restart`) |

```
aide cap disable docker
aide cap disable docker,k8s --restart
```

### aide cap never-allow

```
aide cap never-allow <path|pattern> [flags]
```

Adds a global deny path (or, with `--env`, an environment variable name or
`PREFIX_*` pattern) that applies across all capabilities and profiles.

| Flag | Description |
|------|-------------|
| `--env` | Treat argument as an environment variable pattern (`NAME` or `PREFIX_*`) instead of a path |
| `--list` | List current global deny entries |
| `--remove` | Remove the entry instead of adding it |

```
aide cap never-allow ~/.ssh/id_ed25519
aide cap never-allow --env AWS_SECRET_ACCESS_KEY
aide cap never-allow --list
aide cap never-allow --remove /tmp/scratch
```

### aide cap check

```
aide cap check <capability>[,capability...]
```

Previews the composed result of one or more capabilities without modifying
config. Shows the merged sandbox overrides (readable, writable, and denied
paths, env allowlists, unguard rules, and non-filesystem `allow` rules) along
with credential and composition warnings. Capabilities are comma-separated, not
space-separated.

```
aide cap check k8s,docker
```

### aide cap audit

```
aide cap audit [flags]
```

Shows the current profile's resolved capabilities -- the effective sandbox
overrides (paths, env allowlists, unguard rules, and non-filesystem `allow`
rules) plus credential and composition warnings after composing all enabled
capabilities.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Audit a specific profile instead of the current one |

```
aide cap audit
```

### aide cap suggest-for-path

```
aide cap suggest-for-path <path>
```

Maps a filesystem path to capability names that would grant access to it.

```
aide cap suggest-for-path /var/run/docker.sock
```

### aide cap variants

```
aide cap variants
```

Lists every `(capability/variant)` pair across all capabilities (`--format json`
supported).

```
aide cap variants
```

### aide cap consent

Manages detection consents (granted variant selections) recorded for a project.

#### `aide cap consent list`

```
aide cap consent list [--project <path>]
```

Lists granted consents for a project (default: current directory). Supports
`--format json`.

| Flag | Description |
|------|-------------|
| `--project <path>` | Project root (defaults to current directory) |

#### `aide cap consent revoke`

```
aide cap consent revoke <capability>
```

Revokes all granted consents for `<capability>` in the current project.

```
aide cap consent list
aide cap consent revoke python
```

---

## aide profile

Manages profiles. See [Profiles](profiles.md) for isolation rules and
[Upgrading from v1–v3 configurations](profiles.md#upgrading-from-v1v3-configurations).

### aide profile list

```
aide profile list
```

Lists all configured profiles with their agent, secret, match rules, and env var keys.

```
aide profile list
```

### aide profile bind

```
aide profile bind [name] [--scope <scope>]
```

Attach the current folder to an existing profile. On an interactive terminal inside a git repository, presents a numbered menu to select the match scope (exact repository, parent team/subgroup prefix, organization glob, or local folder path) and interactively resolves any cross-profile match rule conflicts before saving. In non-interactive mode without `--scope`, binds the exact repository remote when inside a git repo whose `origin` has a host, or the exact folder path otherwise. Credentials embedded in the remote URL are never saved.

| Flag | Description |
|------|-------------|
| `--scope <scope>` | Match scope without prompting: `repo`, `org`, `<org>/<subteam>` (or full `<host>/<prefix>/*`), or `path`. Supports shell tab-completion. |

```
aide profile bind work                     # interactive scope menu on TTY, else repo/path
aide profile bind work --scope repo        # bind exact git repository remote
aide profile bind work --scope org         # bind all repos in the git remote organization
aide profile bind work --scope acme/team   # bind all repos in a git remote team/subgroup
aide profile bind work --scope path        # bind exact folder path
aide profile bind                          # interactive picker over existing profiles
```

### aide profile create

```
aide profile create [name]
```

Create a new profile. In TTY mode, prompts for any missing fields. In
non-interactive use, supply `--agent` and either `--here` or `--no-here`.

| Flag | Description |
|------|-------------|
| `--agent <name>` | Set the agent without prompting. |
| `--secret-store <name>` | Bind a secret store at create time. |
| `--here` | Bind this folder as a match rule (auto-detect). |
| `--no-here` | Skip cwd binding entirely. |

```
aide profile create work --agent claude --secret-store personal --here
aide profile create work --agent claude --no-here
```

### aide profile set-secret

```
aide profile set-secret <secret-name> [--profile name]
```

Sets the secret on a profile.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Target profile (default: CWD-matched) |

```
aide profile set-secret personal --profile work
```

### aide profile remove-secret

```
aide profile remove-secret [--profile name]
```

Removes the secret from a profile. Warns if env vars reference secret templates.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Target profile (default: CWD-matched) |

```
aide profile remove-secret --profile work
```

### aide profile set-default

```
aide profile set-default [name] [--profile name]
```

Sets the fallback profile used when no match rules apply. Without an argument,
uses `--profile`, else the CWD-matched profile.

```
aide profile set-default personal
```

### aide profile rename

```
aide profile rename <old-name> <new-name>
```

Renames a profile, updating the default if needed.

```
aide profile rename myproject acme
```

### aide profile remove

```
aide profile remove <name>
```

Removes a profile. Warns if the profile's agent is then unreferenced.

```
aide profile remove old-project
```

---

## aide env

### aide env set

```
aide env set KEY [VALUE] [flags]
```

Sets an environment variable on a profile. Provide a literal value as the
second argument, or use `--secret-key`, `--secret-store`, or `--pick` to
generate a template referencing a key in the profile's bound secret store.
Without `--global` it writes the variable to the project's `.aide.yaml`.
`--global` is required when using any secret flag, and `--profile` takes
effect only together with `--global`. Provider API keys and endpoints such as
`ANTHROPIC_API_KEY` are refused: add a gateway with
[`aide gateway add`](#aide-gateway-add) instead.

| Flag | Description |
|------|-------------|
| `--secret-key <key>` | Reference a key inside the bound (or explicit) secret store |
| `--secret-store <name>` | Override which secret store to read from (without changing the profile binding) |
| `--pick` | Interactively pick a key from the resolved store |
| `--profile <name>` | Target profile (requires `--global`) |
| `--global` | Apply to user-level config instead of the project |
| `--main` | In a linked git worktree, edit the main checkout's `.aide.yaml` instead of the worktree's own |

```
aide env set GITHUB_TOKEN --secret-key github_token --profile work --global
```

### aide env list

```
aide env list [--profile name]
```

Lists env vars for a profile, annotating each with its source (literal value,
secret key, or template).

| Flag | Description |
|------|-------------|
| `--profile <name>` | Target profile (default: CWD-matched) |

```
aide env list --profile work
```

### aide env remove

```
aide env remove KEY [--profile name]
```

Removes an env var from the project's `.aide.yaml`, or from a profile with
`--global`.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Target profile (requires `--global`) |
| `--global` | Apply to user-level config instead of the project |
| `--main` | In a linked git worktree, edit the main checkout's `.aide.yaml` instead of the worktree's own |

```
aide env remove GITHUB_TOKEN
```

---

## aide secrets

### aide secrets create

```
aide secrets create <name> [--age-key <key>]
```

Creates a new encrypted secrets file at `~/.config/aide/secrets/<name>.enc.yaml`.

| Flag | Description |
|------|-------------|
| `--age-key <key>` | Age public key for encryption (optional; discovered automatically if omitted) |

```
aide secrets create personal
aide secrets create personal --age-key age1...
```

### aide secrets edit

```
aide secrets edit <name>
```

Opens the secrets file in your editor: decrypts
once into a private temporary file (keeping any hardware YubiKey PIN/touch prompts
inline in the terminal UI), exits alt-screen cleanly for `$EDITOR`,
and re-encrypts on exit if normalized values changed. Shows added and removed
keys after editing.

```
aide secrets edit personal
```

### aide secrets keys

```
aide secrets keys <name>
```

Lists key names in an encrypted secrets file without revealing values.

```
aide secrets keys personal
```

### aide secrets list

```
aide secrets list
```

Lists all secrets files with recipients and which profiles reference each file.

```
aide secrets list
```

### aide secrets rotate

```
aide secrets rotate <name> [--add-key key] [--remove-key key]
```

Rotates age recipients (supporting native `age1...` and plugin recipients such as
`age1yubikey1...`, routing hardware prompts into the in-TUI YubiKey modal on
interactive non-JSON TTY runs) for a secrets file. At least one of `--add-key` or
`--remove-key` is required.

| Flag | Description |
|------|-------------|
| `--add-key <key>` | Age public key to add as recipient (repeatable) |
| `--remove-key <key>` | Age public key to remove as recipient (repeatable) |

```
aide secrets rotate personal --add-key age1new... --remove-key age1old...
```

---

## aide trust

```
aide trust [path]
```

Trusts a `.aide.yaml` (default: the one in the current directory). The approval is keyed on the file's location (parent directories symlink-resolved; a symlinked `.aide.yaml` is approved as itself, never via its target) and its contents, so any modification resets trust. In a linked git worktree the main checkout's file is approved separately; pass its path.

```
aide trust
aide trust ~/src/project/.aide.yaml
```

---

## aide deny

```
aide deny [path]
```

Permanently blocks a `.aide.yaml` (default: the one in the current directory) from being applied, regardless of content changes. `aide trust` on the file lifts the block.

```
aide deny
```

---

## aide untrust

```
aide untrust [path]
```

Removes trust for a `.aide.yaml` (default: the one in the current directory) without blocking it. The next launch will show the untrusted warning.

```
aide untrust
```

---

## aide sandbox

### aide sandbox show

```
aide sandbox show [--profile name] [--with <caps>] [--without <caps>]
```

Shows the effective sandbox policy (isolation tier, backend, port filtering,
active guards, writable/readable/denied paths, effective merged `env_allow` and
`env_deny` patterns, and network mode) for the current or named profile.
Global `never_allow` entries are applied before rendering (matching launch
enforcement), and policy-build warnings (such as non-`/**` glob opt-outs) print
to stderr so stdout (including `--format json`) stays parseable. Use
`aide sandbox test` to inspect `WriteProtected` read-only opt-out denials
(`(deny file-write* ...)` on macOS, `## Write-denied paths` on Linux);
`aide sandbox show` does not include a separate `WriteDenied` section.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Show policy for a specific profile |
| `--with <caps>` | Additional capabilities to enable |
| `--without <caps>` | Capabilities to disable |

```
aide sandbox show --profile work
aide sandbox show --with k8s,docker
```

### aide sandbox test

```
aide sandbox test [--profile name] [--with <caps>] [--without <caps>]
```

Generates and prints the platform-specific sandbox profile without launching the
agent. Useful for auditing what the OS sandbox will enforce. Policy-build
warnings (such as non-`/**` glob opt-out warnings) are written to stderr so
stdout remains clean profile output (valid SBPL on macOS; `aide sandbox show --format json`
keeps valid JSON on stdout). Both `show` and `test` apply global `never_allow` entries.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Generate the sandbox profile for a specific profile |
| `--with <caps>` | Additional capabilities to enable |
| `--without <caps>` | Capabilities to disable |

```
aide sandbox test
aide sandbox test --with gpu
```

### aide sandbox list

```
aide sandbox list
```

Lists all named sandbox profiles defined in config, plus the built-in `default`
profile.

```
aide sandbox list
```

### aide sandbox create

```
aide sandbox create <name> [--from profile]
```

Creates a new named sandbox profile interactively (writable paths, denied paths,
network mode). Optionally inherits from an existing profile.

| Flag | Description |
|------|-------------|
| `--from <profile>` | Base profile to inherit from |

```
aide sandbox create strict --from default
```

### aide sandbox edit

```
aide sandbox edit <name> [flags]
```

Edits an existing named sandbox profile by adding or removing paths, environment
variable rules, and network mode. Cannot edit built-in profiles.

| Flag | Description |
|------|-------------|
| `--add-writable <path>` | Add a writable path (repeatable) |
| `--add-readable <path>` | Add a readable path (repeatable) |
| `--add-denied <path>` | Add a denied path (repeatable) |
| `--remove-writable <path>` | Remove a writable path (repeatable) |
| `--remove-readable <path>` | Remove a readable path (repeatable) |
| `--remove-denied <path>` | Remove a denied path (repeatable) |
| `--add-env-allow <pattern>` | Add an allowed environment variable pattern (`NAME` or `PREFIX_*`, repeatable) |
| `--remove-env-allow <pattern>` | Remove an allowed environment variable pattern (repeatable) |
| `--add-env-deny <pattern>` | Add a denied environment variable pattern (`NAME` or `PREFIX_*`, repeatable) |
| `--remove-env-deny <pattern>` | Remove a denied environment variable pattern (repeatable) |
| `--network <mode>` | Set network mode (outbound, none, unrestricted) |

```
aide sandbox edit strict --add-denied ~/Downloads --network none
aide sandbox edit strict --add-env-allow GEMINI_API_KEY --add-env-deny SECRET_*
```

### aide sandbox remove

```
aide sandbox remove <name>
```

Removes a named sandbox profile. Warns if any profiles reference it.

```
aide sandbox remove strict
```

### aide sandbox allow

```
aide sandbox allow <path|pattern> [--write | --env] [--remove] [--profile name] [flags]
```

Adds a path to `readable_extra` (default) or `writable_extra` (`--write`), or an
environment variable pattern (`NAME` or `PREFIX_*`) to `env_allow` (`--env`),
for a profile's inline sandbox policy (project-level by default; `--global`
applies to user config). Allowing cloud, multiplexer, or provider credential
variables (such as `GEMINI_API_KEY`) requires `--global` (or a user capability).
When adding a path and the profile's agent supports it (currently Claude), the
path is also granted in the agent's own permission store; pass `--no-agent-grant`
to skip this. Omitting `--write` keeps opted-out secret or template files
read-only (`WriteProtected`) on macOS Seatbelt and Linux bubblewrap; non-`/**`
globs emit a policy-build warning and do not opt out secret guards.

| Flag | Description |
|------|-------------|
| `--write` | Add to `writable_extra` instead of `readable_extra` (paths only) |
| `--env` | Allow an environment variable pattern (`NAME` or `PREFIX_*`) in `env_allow` instead of a path |
| `--remove` | Remove the exact entry from `readable_extra` (`writable_extra` with `--write`, `env_allow` with `--env`) instead of adding it. Changes config only; the agent's permission store keeps paths. A profile using a named sandbox is left alone: use `aide sandbox edit <name> --remove-readable\|--remove-writable\|--remove-env-allow` |
| `--global` | Apply to user-level config instead of project |
| `--profile <name>` | Target profile (requires `--global`) |
| `--no-agent-grant` | Skip granting/revoking this path in the agent's own permission store (e.g. Claude's additionalDirectories) |
| `--restart` | Hot-restart the matching active aide session after saving |
| `--ui-bridge-stdin` | Read `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <pid>` | Target aide host PID (with `--restart`) |
| `--pane <id>` | Target multiplexer pane ID (with `--restart`) |
| `--rex-block <id>` | Target Rex block ID (with `--restart`) |
| `--cwd <dir>` | Target session working directory or project root (with `--restart`) |

```
aide sandbox allow ~/shared-docs --write
aide sandbox allow ~/shared-docs --write --restart
aide sandbox allow --env GEMINI_API_KEY --global
aide sandbox allow --env --remove GEMINI_API_KEY --global
```

### aide sandbox deny

```
aide sandbox deny <path|pattern> [--env] [--remove] [--profile name] [flags]
```

Adds a path to `denied_extra` (default) or an environment variable pattern
(`NAME` or `PREFIX_*`) to `env_deny` (`--env`) for a profile's inline sandbox
policy. When denying a path and the profile's agent supports it (currently
Claude), the path is also revoked from the agent's own permission store; pass
`--no-agent-grant` to skip this.

| Flag | Description |
|------|-------------|
| `--env` | Deny an environment variable pattern (`NAME` or `PREFIX_*`) in `env_deny` instead of a path |
| `--remove` | Remove the exact entry from `denied_extra` (or `env_deny` with `--env`) instead of adding it |
| `--global` | Apply to user-level config instead of project |
| `--profile <name>` | Target profile (requires `--global`) |
| `--no-agent-grant` | Skip granting/revoking this path in the agent's own permission store (e.g. Claude's additionalDirectories) |
| `--restart` | Hot-restart the matching active aide session after saving |
| `--ui-bridge-stdin` | Read `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <pid>` | Target aide host PID (with `--restart`) |
| `--pane <id>` | Target multiplexer pane ID (with `--restart`) |
| `--rex-block <id>` | Target Rex block ID (with `--restart`) |
| `--cwd <dir>` | Target session working directory or project root (with `--restart`) |

```
aide sandbox deny ~/private
aide sandbox deny --env SECRET_* --global
aide sandbox deny --env --remove SECRET_* --global
```

### aide sandbox network

```
aide sandbox network <mode> [--profile name] [flags]
```

Sets the network mode for a profile's inline sandbox policy. Mode must be one of
`outbound`, `none`, or `unrestricted`.

| Flag | Description |
|------|-------------|
| `--global` | Apply to user-level config instead of project |
| `--profile <name>` | Target profile (requires `--global`) |
| `--restart` | Hot-restart the matching active aide session after saving |
| `--ui-bridge-stdin` | Read `ui-bridge.key` confirmation proof from stdin (with `--restart`) |
| `--pid <pid>` | Target aide host PID (with `--restart`) |
| `--pane <id>` | Target multiplexer pane ID (with `--restart`) |
| `--rex-block <id>` | Target Rex block ID (with `--restart`) |
| `--cwd <dir>` | Target session working directory or project root (with `--restart`) |

```
aide sandbox network none --profile restricted --global
```

### aide sandbox guards

```
aide sandbox guards [--profile name] [--with caps] [--without caps]
```

Lists all built-in and custom guards with type (`always`, `default`, `opt-in`),
status, and description. Supports `--format json`.

### aide sandbox guard

```
aide sandbox guard <name> [--global] [--profile name]
```

Enables an opt-in or disabled guard on a project (default) or profile (`--global`).

### aide sandbox unguard

```
aide sandbox unguard <name> [--global] [--profile name]
```

Disables a `default` or `opt-in` guard on a project (default) or profile (`--global`). Refuses `always` guards.

### aide sandbox types

```
aide sandbox types
```

Lists the built-in guard types (`always`, `default`, `opt-in`) with their default state and description.

### aide sandbox ports

```
aide sandbox ports <port>... [--global] [--profile name]
```

Sets the allowed outbound ports for a profile's inline sandbox policy (implies
network mode `outbound`, project-level by default).

| Flag | Description |
|------|-------------|
| `--global` | Apply to user-level config instead of project |
| `--profile <name>` | Target profile name (requires `--global`) |

```
aide sandbox ports 443 8080
```

### aide sandbox reset

```
aide sandbox reset [--global] [--profile name]
```

Resets a profile's sandbox configuration to defaults by removing its inline
sandbox ref (project-level by default).

| Flag | Description |
|------|-------------|
| `--global` | Apply to user-level config instead of project |
| `--profile <name>` | Target profile name (requires `--global`) |

```
aide sandbox reset
```

---

## aide agents

### aide agents list

```
aide agents list
```

Lists configured agents (with binary path and which profiles use them) and
agents detected on PATH that are not yet configured.

Supported launchable agents (12): Agy, Aider, Amp, Claude, Codex, Copilot,
Cursor (`cursor-agent`), Gemini, Goose, OMP, OpenCode, Pi. (`hermes` is also
recognized for hook provisioning.)

```
aide agents list
```

### aide agents add

```
aide agents add <name> [--binary path]
```

Registers a new agent in config. If `--binary` is omitted, the binary name
defaults to the agent name.

| Flag | Description |
|------|-------------|
| `--binary <path>` | Binary name or path (defaults to agent name) |

```
aide agents add my-agent --binary /usr/local/bin/my-agent
```

### aide agents edit

```
aide agents edit <name> --binary <path>
```

Updates an agent's binary path. `--binary` is required.

| Flag | Description |
|------|-------------|
| `--binary <path>` | New binary name or path (required) |

```
aide agents edit claude --binary /opt/homebrew/bin/claude
```

### aide agents remove

```
aide agents remove <name>
```

Removes an agent from config. Warns if any profiles still reference it.

```
aide agents remove old-agent
```

---

## aide sync

```
aide sync [--profile <name>] [--plan] [--yes] [--force-secrets]
```

Reconciles the declared `plugins:` and `mcp_servers:` sets for a
profile against what is installed in the agent. See
[Provisioning](provisioning.md) for the full model.

Flags:
- `--profile <name>`: operate on a specific profile (default: match by CWD).
- `--plan`: print the plan, exit without mutating state.
- `--yes`: non-interactive (skip confirmation).
- `--force-secrets`: force re-resolving secret-templated MCP env values
  even if neither `config.yaml` nor the encrypted secrets file changed.
  Sync normally skips decryption in that case, trusting the agent's
  already-installed values; use this to repair a manually-edited/corrupted
  installed value.

State is persisted to `~/.local/state/aide/managed.json` atomically and
only on full success. On any failure, the engine rolls back via an
in-memory inverse journal.

---

## aide skillshare

```
aide skillshare targets [--write]
```

Points [Skillshare](https://skillshare.runkids.cc) at the config dirs
aide launches profiles with. `targets` is its only subcommand;
`skillshare` itself takes no flags.

### aide skillshare targets

```
aide skillshare targets [--write]
```

Generates [Skillshare](https://skillshare.runkids.cc) account targets
(`agent:` + `config_dir:`), named `aide-<profile>-<harness>`, for every
profile and harness (`claude`, `codex`, `omp`, `pi`) that launches from a
config dir of its own. Without `--write` it prints the targets, what
would change, and what is not written and why; nothing is written.
With `--write` it merges them into Skillshare's config
(`$SKILLSHARE_CONFIG`, else `$XDG_CONFIG_HOME/skillshare/config.yaml`,
else `~/.config/skillshare/config.yaml`) atomically, keeping the
original as `config.yaml.bak`, then tells you to run `skillshare sync`.
Unrelated configuration and your own targets are kept; stale `aide-*`
targets are removed. No credential is written.

| Flag | Description |
|------|-------------|
| `--write` | Merge the targets into Skillshare's config (default: preview only) |

See [Skillshare](skillshare.md).

---

## aide adopt

```
aide adopt [--profile <name>] [--yes]
```

Walks agent-installed but undeclared plugins / MCP servers /
marketplaces and prompts to add them to your declarations (the `plugins:`
and `mcp_servers:` sections in `provisioning.yaml`), then records
them as managed in state. Use this to bring a hand-installed setup
under aide management.

Flags:
- `--profile <name>`: defaults to current-CWD match.
- `--yes`: accept everything without prompting.

---

## aide plugin

### aide plugin list

```
aide plugin list [--profile <name>]
```

Three-column view (declared / installed / managed) per profile. For
marketplace-class agents, includes a MARKETPLACES section first with
the agent's canonical marketplace name and any installed-but-unmanaged
entries flagged as `unmanaged`.

---

## aide mcp

### aide mcp list

```
aide mcp list [--profile <name>]
```

Three-column view (declared / installed / managed) for MCP servers.
Same shape as `aide plugin list`.

---

## aide hook

### aide hook list

```
aide hook list [--profile <name>]
```

Shows hooks declared in `provisioning.yaml` and `profiles/<name>.yaml` for the profile, with a MANAGED column
indicating whether the hook is currently written to the agent's config. The
list is sourced from the config files, not from the agent's live state, so it
reflects what aide knows about rather than what the agent actually runs.

Flags:
- `--profile <name>`: operate on a specific profile (default: match by CWD).

---

### aide hook add

```
aide hook add --event <event> --command <cmd> [--matcher <matcher>] [--profile <name>]
```

Appends a hook entry to the top-level `hooks:` declarations in
`provisioning.yaml`. Does not write anything to the agent: run `aide sync` to apply.

Flags:
- `--event <event>`: hook event (required): `pre_tool`, `post_tool`, `session_start`, `session_end`, `notification`, `stop`.
- `--command <cmd>`: shell command to run (required). Shell metacharacters (`;|&\`$(){}` etc.) are rejected to prevent injection.
- `--matcher <matcher>`: narrow the hook to a tool class (optional). `shell` targets the Bash/shell tool only (mapped to the agent's native name, e.g. `Bash` for Claude).
- `--profile <name>`: accepted but unused. Hooks are declared top-level for all profiles; per-profile support is planned for a future release.

---

### aide hook remove

```
aide hook remove --event <event> --command <cmd> [--matcher <matcher>] [--profile <name>]
```

Removes the matching entry from the top-level `hooks:` declarations. Does not touch
the agent until you run `aide sync`.

Flags mirror `hook add`. The hook is identified by the `(event, matcher,
command)` triple: all three must match the entry to remove.

### aide hook session-track

```
aide hook session-track
```

Records the active harness session ID from a hook event (`SessionStart`) read
from stdin (`{"session_id": "..."}`). Validates the ID, writes
`$AIDE_RUNTIME_DIR/session_id` atomically (`0600`), and updates
`$XDG_STATE_HOME/aide/sessions/$AIDE_SESSION_ID.json` when running inside an
aide session. Always exits `0` safely outside active sessions so hooks never
block agent startup.

---

## aide config

```
aide config [section] [--section <name>] [--tab <name>] [--area <name>] [--profile <name>] [--agent <name>] [--manual]
```

With no section argument and no `--manual`, `aide config` opens directly into
the full-width **Chat-first** configuration assistant (`RouteProfileChat`) with
no left sidebar and lazy helper startup (zero eager spawn on open). Press
`Shift+O` (`O`) from Chat to switch to the 9-route **Manual Settings**
dashboard (`Overview`, `General & Auto-Switch`, `Tools & Integrations`, `AI
Providers & Keys`, `Access & Isolation`, `Always Blocked`, `Isolation Presets`,
`Health & Sync`, `Usage & Cost`), and press `?` from Manual Settings to return
to Chat — both views share unsaved edits in `configStage`. Running `aide config`
with `--manual`, a manual `[section]`, or from `Ctrl+]` `Shift+O` opens Manual
Settings directly. Requires a real interactive TTY on both stdin and stdout;
exits `1` in non-TTY runs.

| Section / Flag | Description |
|----------------|-------------|
| `[section]` | Optional positional section: `chat` (`ask`/`assistant`, default), `overview` (`home`/`auto`), `setup` (`onboarding`/`onboard`/`init`/`1`), `general` (`profiles`/`profile`/`agents`/`2`), `tools` (`capabilities`/`cap`/`caps`/`3`), `providers` (`gateways`/`gateway`/`secrets`/`vault`), `access` (`sandbox`/`isolation`), `blocked` (`never-allow`), `presets` (`sandboxes`), `health` (`provision`/`provisioning`/`sync`/`doctor`/`keys`/`mux`/`preferences`/`4`), `usage` (`5`/`spend`/`cost`) |
| `--section <name>` | Initial section (equivalent to positional `[section]`) |
| `--tab <name>` | Alias for `--section` |
| `--area <name>` | Alias for `--section` |
| `--profile <name>` | Initial profile to focus |
| `--agent <name>` | Override agent/harness used by Chat-first configuration assistant |
| `--manual` | Open the 9-route Manual Settings dashboard directly (skip Chat-first landing; conflicts with `chat`/`ask`/`assistant`) |

```
aide config
aide config --manual
aide config chat
aide config general --profile work
aide config --tab usage
aide config tools
aide config access
aide config blocked
aide config presets
aide config providers
aide config health
aide config setup
```

Chat-first mode is also reachable from `aide config chat` / `aide config ask`
(forwarded to the default Chat-first route) and inside the in-session `Ctrl+]`
modal as Tab `1` (**1 Ask**; Tab `2` is **2 Switch** — see
[`aide session open`](#aide-session-open)). In Chat-first `aide config`, press
`Ctrl+S` (or `s` when not typing) to cycle apply scope (`This folder` /
profile; `This folder` is disabled in neutral directories such as `$HOME`, `/`,
and `/tmp`), `Space` to toggle proposed grants (high-access grants start
unchecked), `Enter` to send a prompt or save selected grants, `Tab` to switch
between prompt and grant checklist, `Ctrl+O` to toggle redacted query details
in any mode (`Ctrl+D` stays Readline forward-delete while typing), `Shift+O`
(`O`) for Manual Settings, and `Esc` to cancel/unwind/quit. Chat binds to the active profile's effective
harness (or `--agent` / active session harness), warms the helper lazily only
when the user focuses the prompt, unlocks YubiKey-encrypted gateway or
`Context.Secret` stores inline on prompt submission (`r:retry` / `Esc:cancel`
when unplugged, zeroed on profile switch or exit), blocks raw secret pastes via
`conversation.ScrubText`, and enforces Go-side hard ceilings (`never_allow`,
control-plane, `$HOME` root write).

### aide config show

```
aide config show
```

Prints the contents of all existing global config files (`config.yaml`, `sandbox.yaml`, `provisioning.yaml`, and `profiles/*.yaml`) with their paths as headers.

```
aide config show
```

### aide config edit

```
aide config edit
```

Opens `config.yaml` in `$VISUAL` (falls back to `$EDITOR`, then `vi`).
Refuses to launch inside an aide sandbox (`AIDE_SANDBOX=on`); run in a separate terminal.
Validates the config after saving.

```
aide config edit
```

### aide config schema

Inspect, export, or stamp embedded JSON Schemas (Draft 2020-12) for `aide`'s five YAML configuration file shapes (`config`, `profile`, `sandbox`, `provisioning`, `project`).

#### `aide config schema show`

```
aide config schema show <kind>
```

Prints the embedded JSON Schema for `<kind>` (`config`, `profile`, `sandbox`, `provisioning`, or `project`) to stdout.

#### `aide config schema export`

```
aide config schema export [--dir <path>]
```

Writes all five embedded `*.schema.json` files atomically to `<path>` (default: `~/.config/aide/schemas`). Supports `--format json`.

| Flag | Description |
|------|-------------|
| `--dir <path>` | Target directory (default: `~/.config/aide/schemas`) |

#### `aide config schema stamp`

```
aide config schema stamp [--local] [--dir <path>] [--project] [--force]
```

Prepends `# yaml-language-server: $schema=...` to existing global config files (`config.yaml`, `sandbox.yaml`, `provisioning.yaml`, `profiles/*.yaml`). Files that already have a `# yaml-language-server:` header are skipped unless `--force` is set. When `--project` is passed and `.aide.yaml` is already trusted, its trust entry is updated after stamping (untrusted files are never auto-trusted). Supports `--format json`.

| Flag | Description |
|------|-------------|
| `--local` | Export schemas locally and stamp `file://` URIs instead of hosted GitHub URLs |
| `--dir <path>` | Local export directory when used with `--local` (default: `~/.config/aide/schemas`) |
| `--project` | Also stamp the current project's `.aide.yaml` if present |
| `--force` | Replace existing `# yaml-language-server:` directives |

```
aide config schema show profile
aide config schema export
aide config schema stamp --project
aide config schema stamp --local --force
```

---

## aide statusline

### aide statusline [agent]

```
aide statusline [agent] [flags]
aide statusline claude [flags]
```

Renders the current aide session state as a compact statusline string for use
with coding agents, multiplexer bars (`rex`, `tmux`), or shell prompts. Reads
session state from `AIDE_*` environment variables injected by aide before exec.
Rendering works across all registered harnesses (`claude`, `opencode`, `pi`,
`codex`, etc.); `--install` and `--remove` currently target Claude Code
(`claude`).

When `statusline.enabled` resolves to `false` (either globally in `config.yaml`
or as a render-only override in a trusted `.aide.yaml`), `aide statusline`
emits an empty string (`""`). When no custom per-module `statusline:` overrides
or `--module` flags are supplied, it renders the refreshed TUI-grammar line:

```
aide <profile> │ <sandbox/net> │ <provider> │ <tools> │ ! <N> issues (<hotkey>)
```

The trailing issues segment is omitted when 0 doctor errors/warnings exist, and
`NO_COLOR` / `--format json` strip ANSI color escapes cleanly.

**Piped mode** (when stdin is a pipe: a coding agent's invocation path):

1. Reads all of stdin (JSON from the invoking agent).
2. Reads `AIDE_*` env vars for session state.
3. Loads merged config (`~/.config/aide/config.yaml` → `.aide.yaml`).
4. Renders the refreshed TUI-grammar line by default, or walks custom configured modules joined with ` | ` when custom `statusline:` module fields / `--module` flags are present.

**TTY mode** (when stdin is a terminal: a human previewing the statusline
directly): stdin is not read at all in this mode. Since there's no
aide-launched session to read real `AIDE_*` env vars from, TTY mode instead
*simulates* one: it resolves the CWD-matched aide profile and computes what
a real `aide` launch would set (sandbox, network, capabilities, trust,
auto-approve) without actually launching: no secret decryption, no
interactive capability-variant prompts. The agent is resolved via
`--agent`/positional argument, `AIDE_AGENT`, the aide profile matched to the
current working directory, or `claude` as the final default.

**`--profile <name>`** forces this same simulation for an explicitly named
profile, in *both* TTY and piped mode: useful for checking what the
statusline would look like under a profile other than the one CWD would
match. Errors if the name doesn't exist. Unlike the CWD-matched TTY case,
a named profile is looked up directly with no `.aide.yaml` project-override
merge (matching `aide cap list`/`aide cap audit`'s treatment of a named
profile). When `--agent` isn't also given, the agent comes from the named
profile's own configuration.

Bare `aide statusline` (no positional argument, no `--agent`, no
`--profile`) auto-detects the agent: `AIDE_AGENT` when set (an
aide-launched session), otherwise the shape of piped stdin JSON identifies
Claude Code, otherwise (TTY only) the CWD-matched aide profile's configured
agent, otherwise `claude`.

| Flag | Description |
|------|-------------|
| `--agent <name>` | Coding agent to render for (default: auto-detected) |
| `--module <name>` | Render only this module; repeatable (`--module sandbox --module issues`). Valid names: `sandbox`, `network`, `caps`, `trust`, `context` (the profile name), `gateway` (`⇄<gw>`, `⇄login`, `⇄?`), `auto_approve`, `issues` (`! <N> issues`). An unrecognized name is an error, not a silently blank widget. |
| `--install` | Patch the target profile's `settings.json` to set `statusLine.command` |
| `--remove` | Clear the `statusLine` key from the target profile's `settings.json` |
| `--profile <name>` | For `--install`/`--remove`: target a specific aide profile (default: matched by CWD), resolving the correct `CLAUDE_CONFIG_DIR` for profiles with their own config dir automatically. For render mode: preview that profile's simulated session instead of the CWD-matched one, in both TTY and piped mode. |

**Install behaviour:**

| Existing `statusLine.command` | Action |
|-------------------------------|--------|
| Not set | Set to `"aide statusline claude"` |
| `"aide statusline claude"` | No-op; prints confirmation |
| Anything else | Generate `<claude_config_dir>/aide-statusline-wrapper.sh` (e.g. `~/.claude/aide-statusline-wrapper.sh` or `$CLAUDE_CONFIG_DIR/aide-statusline-wrapper.sh`) that pipes stdin to both the existing command and aide, back up the prior command in `<claude_config_dir>/.aide-statusline-prev`, and update settings to point to the wrapper (`--remove` and `statusline.enabled: false` restore the backed-up command) |

**Sample output:**
```
aide work │ sandboxed · outbound │ bedrock │ k8s,docker │ ! 1 issues (Ctrl+])
aide personal │ unsandboxed · unrestricted │ login
```

```bash
aide statusline claude --install                    # one-time setup (CWD-matched profile)
aide statusline claude --install --profile work     # install for a specific profile
aide statusline claude --remove                     # undo
aide statusline claude --remove --profile work      # undo for a specific profile
```

### aide statusline claude

```
aide statusline claude [--install | --remove] [--module <name>]... [--profile <name>]
```

Renders, installs or removes the statusline for Claude Code. It is the
same as `aide statusline --agent claude` and takes `--install`,
`--remove`, `--module` and `--profile` as described under
[aide statusline [agent]](#aide-statusline-agent).

```bash
aide statusline claude --install
```

---

## aide completion

Generates shell completion scripts. Supported shells: bash, zsh, fish, powershell.

```
aide completion bash|zsh|fish|powershell
```

Outputs shell completion script for the specified shell. Source the output or
follow the instructions printed with the script.

```
aide completion fish | source
```

---

## aide session

Inspect and control running interactive `aide` PTY session hosts via their
daemonless per-instance Unix socket (`$XDG_STATE_HOME/aide/ctl/<pid>/api.sock`).

**Target resolution precedence** (shared across `inspect`, `open`, `stage`, `apply`,
`discard`, `aide restart`, and `--restart`):
`--pid` > `--rex-block` > `--pane` (`REX_BLOCK`, `HERDR_PANE_ID`,
`TMUX_PANE`, `WEZTERM_PANE`, `ZELLIJ_PANE_ID`, `KITTY_WINDOW_ID`) > `--cwd`
(matching `cwd` or `project_root`).

### aide session list

```
aide session list [--format json]
```

Lists active `aide` session hosts discovered from `ctl/*/meta.json` (pruning dead
PIDs and PID-reuse mismatches). Displays `PID`, `HARNESS`, `PROFILE`,
`PROJECT_ROOT`, `TTY`, and `PANES`.

### aide session inspect

```
aide session inspect [--pid <pid> | --rex-block <id> | --pane <id> | --cwd <dir>] [--format json]
```

Prints the live policy, active capabilities, guards, and any staged `ChangeSet`
for the target session (`schema_version: 1` in JSON).

### aide session stage

```
aide session stage [target-flags] [change-flags] [--open-tui]
```

Stages permission or runtime changes on the target session without restarting
the child agent, and emits `OSC 7501` `state=blocked` (rejected with `409
Conflict` while the session host is restarting or exiting). Pass `--open-tui` to
open the mid-session Quick Menu to review and confirm staged changes.

| Flag | Description |
|------|-------------|
| `--with <caps>` | Capabilities to enable (repeatable / comma-separated) |
| `--without <caps>` | Capabilities to disable |
| `--variant <cap=variant>` | Pin capability variants |
| `--allow-read <paths>` | Extra readable paths to allow |
| `--allow-write <paths>` | Extra writable paths to allow |
| `--allow-deny <paths>` | Extra paths to deny |
| `--env-allow <patterns>` | Environment variable names or patterns (`NAME`, `PREFIX_*`) to allow |
| `--unset-env-allow <patterns>` | Environment variable allow entries to remove |
| `--network <mode>` | Network mode (`outbound`, `none`, or `unrestricted`) |
| `--allow-port <ports>` | Allowed outbound TCP ports (alias `--port`) |
| `--unguard <guards>` | Default guards to disable |
| `--reguard <guards>` | Default guards to re-enable |
| `--gateway <name\|none>` | LLM gateway name (or `'none'`) |
| `--agent <name>` | Target agent/harness name |
| `--transfer <mode>` | Conversation handling on harness switch: `transfer` (carry scrubbed context) or `fresh` (start blank); requires `--agent`; defaults to `preferences.harness_switch` (`transfer`) |
| `--auto-approve` | Enable or disable agent auto-approve (`--auto-approve=true\|false`) |
| `--scope <scope>` | Where changes apply: `session`, `project`, or `profile` |
| `--open-tui` | Open the mid-session Quick Menu to review staged changes |

### aide session apply

```
aide session apply [target-flags] [change-flags] [--ui-bridge-stdin] [--quiet]
```

Confirms and applies staged or flag-supplied changes, hot-restarting the agent in
place. On a separate interactive TTY, prints the diff and resume summary and
prompts `[y/N]`. With `--ui-bridge-stdin`, reads `ui-bridge.key` from stdin to
compute the `HMAC-SHA256` confirmation proof. With `--quiet` (`-q`), suppresses
the in-pane restarting banner during hot restart. Non-TTY callers and same-TTY
callers without `--ui-bridge-stdin` exit with code `78` (`EX_CONFIG`). Requests
sent while a restart is already in flight or the session host is exiting are
rejected with `409 Conflict`.

### aide session discard

```
aide session discard [target-flags]
```

Clears any staged changes on the target session and emits `OSC 7501`
`state=clear`.

### aide session open

```
aide session open [target-flags] [--tab <tab>] [--section <section>] [--format human|json]
```

Opens the target session's in-pane 6-tab modal (`1 Ask · 2 Switch · 3 Tools ·
4 Provider · 5 Usage · 6 Health`, plus `[Shift+O] Manual Settings`) directly on
a specific tab and optional sub-section via `POST /v1/open-modal` on the
host-only `sessionctl` Unix socket (returns `opened: false` cleanly if the
modal is already open or restarting).

Tab `1 Ask` opens in non-capturing browse/quick-fix mode (zero eager helper
spawn) so `1–6`, `Shift+O`, `Tab` (EPERM quick-fix), and `Esc` (close modal)
work immediately; press `?`, `i`, or `Enter` on the prompt to focus typing.
Tab `2 Switch` embeds the shared Launchpad with `+ Start new conversation` (Row 0),
the current active conversation (Row 1, handoffable via `←`/`→` + `Enter`), and
past conversations.

| Flag | Description |
|------|-------------|
| `--tab <tab>` | Modal tab to open: `ask` (`chat`, `assistant`), `switch` (`sessions`, `session`, `history`), `permissions` (`tools`, `caps`, `sandbox`), `runtime` (`agent`, `provider`, `gateway`), `usage` (`cost`), `status` (`posture`), or `doctor` (`health`, which opens `status` on `health`) |
| `--section <section>` | Sub-section within the target tab (e.g. `capabilities`, `paths`, `guards`, `network`, `harness`, `active`, `history`, `posture`, `health`, `diagnostics`) |

Used by multiplexer integrations (`aide mux <name>`) and external scripts to
jump directly to `6:Health › Posture & Live`, `6:Health › Health & Doctor`, or
`2:Switch › Switch` (`--section history` remains the CLI/protocol alias) inside
an active `aide` pane.

### aide session history *(deprecated, hidden)*

> **Deprecated:** use [`aide resume`](#aide-resume). `aide session history`
> remains registered as a hidden compatibility alias.

```
aide session history [--profile <name>] [--agent <name>]
```

Opens the profile-scoped cross-harness conversation picker (`convsearch`) and
resumes or hands off the selected conversation in its validated workspace
directory.

| Flag | Description |
|------|-------------|
| `--profile <name>` | Profile to search (defaults to the resolved profile for the current directory) |
| `--agent <name>` | Target assistant (harness) to open or hand off into |

---

## aide restart

```
aide restart [--pid <pid> | --rex-block <id> | --pane <id> | --cwd <dir>] [--with <caps>] [--ui-bridge-stdin] [--quiet]
```

Confirms and hot-restarts an active `aide` session (reloading config from disk,
plus optional `--with` capabilities or any staged `ChangeSet`). Uses the same
separate-TTY `[y/N]` prompt or `--ui-bridge-stdin` proof as `aide session apply`
(exits `78` otherwise), and supports `--quiet` (`-q`) to suppress the in-pane
restarting banner.

---

## aide mux

```
aide mux <name> <install|remove|status> [--wire] [--force]
```

Manages native keybindings and UI bridges across supported terminal multiplexers:
`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`. Behavior is configurable per
multiplexer under top-level `mux.<name>` (`enabled`, `resume`, `actions`, `prefix`,
`keys`) in `config.yaml`.

- `install [--wire] [--force]`: Installs the multiplexer's native integration
  snippet/plugin.
  - For `rex`, initializes `ui-bridge.key`, writes `~/.config/rex/aide.lua`
    (`resume.trust.aide` plus Command Palette actions `aide_menu`
    (`Aide: Session Menu...`), `aide_status`
    (`Aide: Session Status & Health...`), `aide_capabilities`,
    `aide_sandbox`, `aide_gateway`, `aide_harness`, `aide_diagnostics`, and
    `aide_reload`, along with aliases `aide_permissions`, `aide_allow_path`,
    `aide_runtime`, and `aide_restart`), and with `--wire` adds a guarded
    `loadfile` loader for `aide.setup()` into `~/.config/rex/init.lua` (or
    `$REX_CONFIG`).
  - Zero keybindings are bound by default so `aide` never collides with existing
    multiplexer bindings. Configure `mux.<name>.prefix` / `mux.<name>.keys` in
    `config.yaml` to bind keys. Pre-flight conflict checks abort if a configured
    Rex binding collides with Rex built-ins or `init.lua` unless `--force` is
    passed; `--force` also overrides `mux.<name>.enabled: false`.
- `remove`: Removes managed integration files and wiring without clobbering
  unrelated user configuration.
- `status`: Shows installation status (`--format json` supported on all actions).

```
aide mux rex install --wire
aide mux herdr install
aide mux tmux install
aide mux wezterm install
aide mux zellij install
aide mux kitty install
aide mux tmux status
aide mux tmux remove
```
