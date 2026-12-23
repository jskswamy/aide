# Sessions

When you run `aide` in an interactive terminal, aide stays between your
terminal and the agent for the whole session. That lets you change what the
agent may do without quitting it, control the session from another pane, and
come back to it later.

The sandbox of a running agent never changes. Every change on this page is
staged first, confirmed by you, and applied by restarting the agent into a
fresh sandbox with the conversation resumed.

To run the agent directly, without the session host, pass
`--no-session-host`.

## The in-session Quick Menu

Press `Ctrl+B` then `m`, or `Ctrl+]`, while the agent is running. A Quick Menu
opens over the dimmed terminal on `3 Tools` (`Tools & Folders`, keeping quick
fix shortcuts like `Tab`, `P`, `C`, `Shift+O`, `H`, and `Enter` to confirm
staged changes active). Press `1` to `6` to browse tabs (`1 Ask`, `2 Switch`,
`3 Tools`, `4 Provider`, `5 Usage`, `6 Health`; `?` from `3 Tools`/`4 Provider`/`5 Usage`/`6 Health`
jumps to a focused `1 Ask` prompt while keeping helper spawning lazy until
`Enter`, and on `2 Switch` starts assistant conversation search; uppercase `H`
from any unfocused tab jumps to `4 Provider › Harnesses`) and `Esc` to close
it. You can also jump directly with `Ctrl+B` then `a` (`1 Ask`, prompt focused),
`Ctrl+B` then `h` (`4 Provider › Harnesses`), `Ctrl+B` then `i`
(`6 Health › Posture & Live`), or `Ctrl+B` then `d`
(`6 Health › Health & Doctor`). When `$TMUX` is set, the implicit `Ctrl+B`
leader is automatically left to tmux unless `preferences.prefix` is explicitly
configured; `Ctrl+]` always works.

- **`1 Ask`** (`Ask Agent`, also reachable via `Ctrl+B a`, `?` from Tabs 3–6, or `aide session open --tab ask`) hosts the streaming, profile-bound configuration chat bound to the active session's harness. The prompt wraps long inputs across multiple lines and starts focused when entered via `Ctrl+B a` or `?` (or by clicking the chat pane, pressing `Tab`, or pressing `Enter` when no grants are listed; when grants are listed, `Enter` stages checked grants). Helper startup stays lazy until you submit a prompt with `Enter`. Press `Tab` to switch between the conversation prompt and the grouped **Proposed Grants** checklist (with a selected-grant detail panel), `Ctrl+S` to cycle apply scope (`session`/`project`/`profile`), and `Ctrl+O` to toggle redacted query details in any mode (`Ctrl+D` also toggles details when not in idle prompt input, where it remains Readline forward-delete). Confirmed grants (including additive custom capabilities) stage into the Confirm Gate before restart.
- **`2 Switch`** (`Sessions`) has two sub-tabs (`[`/`]` to switch):
  - `Active`: lists the aide sessions running on this machine (press `r` to refresh).
  - `Switch`: embeds the Launchpad with Row 0 (`+ Start new conversation`), Row 1 (current active conversation, handoffable via `←`/`→` + `Enter`), and lazily scanned past conversations across eligible harnesses in the active profile (`/` local multi-token filter, `?` agent-assisted search). Selecting a live conversation in Rex, tmux, or Herdr focuses its pane (`Jump to <mux> pane`); selecting a same-directory conversation restarts in place resuming it; selecting a conversation from another directory re-anchors the session to that directory (or transfers context to a different target assistant via `←`/`→`). You can also open this standalone with `aide resume` or jump straight to it via `aide session open --section history` (`history` remains accepted as the CLI/protocol alias).
- **`3 Tools`** (`Tools & Folders`) has four sections (`←`/`→` to switch): capabilities (with red `[High Access]` risk badges on elevated built-in and custom tools), paths, guards and network. Press `s` (`s:scope`) directly on this tab (or on Confirm) to cycle where staged grants apply (`this session only`, `.aide.yaml`, or `profile`), or press `?` (`?:ask agent`) to jump to `1 Ask` (`Ask Agent`) for zero-LLM project/EPERM chips and agent-proposed sandbox grants validated against `aide`'s hard ceilings.
- **`4 Provider`** (`Agent & Provider`) has five sections (`←`/`→` or `[`/`]` to switch) and shares `s:scope` directly on the tab (and on Confirm):
  - `Overview`: `y:yolo` toggles auto-approve, `g:gw` jumps to Gateways, `H:harn` jumps to Harnesses, `t:trust` jumps to Trust, and `e:env` jumps to Env/SOPS.
  - `Gateways`: select a gateway with `space` (resumes conversation).
  - `Harnesses`: switch agent with `space` and toggle conversation mode with `t` (`t:transfer/fresh`).
  - `Trust`: approve and trust `.aide.yaml` with `space` or `t`.
  - `Env/SOPS`: manage session environment variables and SOPS references with `space:toggle SOPS`, `a:add env`, `k:SOPS ref`, and `x:unset`.
- **`5 Usage`** (`Usage`) shows spend for the profile (`All Profiles` toggle included) and the effective policy and environment (`D` toggles Diagnostics). Press `d` to write a redacted diagnostics report without restarting.
- **`6 Health`** (`Status & Health`) has three sections (`[`/`]` or click to switch):
  - `Posture & Live`: live snapshot of profile routing, sandbox tier/guards, tools, environment, and active sessions; press `/` to filter, `Enter` to open the owning `aide config` route, `d` to switch to `Health & Doctor`, and `w` to cycle Startup HUD mode (`always` / `warnings` / `off`; secret `r:resolve` is standalone `aide status`-only).
  - `Health & Doctor`: canonical doctor findings for the session; `Enter` opens `aide config` on the owning settings page (falling back to `Health & Sync`), `f` stages an individual session/project/profile fix (or opens `aide config` when the fix is disk-only), `F` batch-stages safe non-widening fixes with `s:scope`, and `A` applies & restarts (`$EDITOR` jumps apply in standalone `aide doctor` / `aide config`).
  - `Diagnostics`: runtime policy, guard overrides, inherited grants, redacted env/SOPS inventory, and non-restarting `d:diagnose` bundle capture.

Press uppercase `O` (when not typing in an input or confirming) to open the full Manual Settings dashboard (`aide config --manual`) directly from the Quick Menu. When returning from `O` after saving changes on disk, the Quick Menu surfaces a `"Config updated"` restart banner and `[ A: Restart ]` action so you can apply disk edits immediately even with zero session-staged changes.

Pressing `Ctrl+B` twice sends one `Ctrl+B` to the agent. All of these keys
can be changed or turned off; see
[Preferences](configuration.md#preferences).

## Change permissions and restart

1. Open the Quick Menu. When the agent has just been denied a path, aide has
   already found it in the terminal output and offers the matching
   capability or path grant. Press `Tab` to stage it.
2. Or select what you need on `3 Tools` (`Tools & Folders`) or `4 Provider` (`Agent & Provider`) (press
   `s` anytime on Tabs 3 & 4 to pick `this session only`, `.aide.yaml`, or
   `profile`, or press `A` to jump straight to confirmation).
3. Confirm. aide shows the scoped diff, any **Security Notice** banner for
   staged `[High Access]` capabilities, and the resume command. Press `y` or
   `Enter` to confirm, `s` to change the scope, `n` or `Esc` to go back. If a
   secret store requires a hardware YubiKey PIN or touch during validation, an
   inline prompt appears inside the modal without breaking the timeout.
4. aide checks the new policy and config, then restarts the agent in a fresh
   sandbox and resumes the conversation.

Switching to another agent on `Agent & Provider` starts a transferred or fresh conversation according to `preferences.harness_switch` (`transfer` by default, toggleable per switch with `t:transfer/fresh`).

What each capability grants is in [Capabilities](capabilities.md); guards and
network modes are in [Sandbox](sandbox.md).

## See what is running

```bash
aide session list
```

This lists every active session with its PID, agent, profile, project root,
terminal and panes. With none running it prints:

```
No active aide sessions.
```

`aide session inspect` prints one session's live policy, capabilities, guards
and staged changes. See [aide session](cli-reference.md#aide-session).

## Control a session from another pane

```bash
aide restart --with docker
```

Run from a second terminal in the same project, this adds the `docker`
capability to the running session, asks you to confirm with `[y/N]`, and
restarts the agent in place. Without `--with` it reloads the config from
disk and restarts.

Without a target flag, aide matches the session by the directory you run
the command in, and lists the candidates when several match. To name one,
pass `--pid`, `--rex-block`, `--pane` or `--cwd`; the order they apply in
(`--pid`, then `--rex-block`, `--pane`, `--cwd`) is under
[aide session](cli-reference.md#aide-session).

To prepare a change and review it before the restart:

```bash
aide session open --tab status --section health  # open in-pane modal on the running session
aide session stage --with docker --open-tui      # stage a change and open the modal
aide session apply                               # or confirm and restart from here
aide session discard                             # or drop the staged change
```

`aide session open` opens the in-session modal on a running session from
another pane or multiplexer keybinding (supporting `--tab` and `--section`).
`stage` takes the same kinds of change as the modal: capabilities, paths,
network, guards, gateway, agent and scope. The flags are listed under
[aide session open](cli-reference.md#aide-session-open) and
[aide session stage](cli-reference.md#aide-session-stage).

A restart always needs a person. `aide restart` and `aide session apply`
ask on a terminal other than the session's own. From a script, or from the
session's own terminal, they exit with code `78` unless a terminal
integration supplies the confirmation (see
[Terminal multiplexers](multiplexers.md)). The agent inside the sandbox
cannot reach the control socket at all. See
[aide restart](cli-reference.md#aide-restart) and
[aide session apply](cli-reference.md#aide-session-apply).

## Resume a session

```bash
aide resume            # open the Launchpad focused on recent conversations
aide resume -l         # directly resume the latest conversation in this folder
aide resume <id>       # resume a specific conversation ID
aide resume "auth fix" # open the Launchpad pre-filtered by query
```

Use `←`/`→` in the Launchpad (or `--agent <name>`) to hand off a conversation
to a different assistant. See [aide resume](cli-reference.md#aide-resume) for
all flags.

You can also resume directly via the root flag:

```bash
aide --resume          # resume the latest session for this directory
aide --resume <id>     # resume a specific session ID
```

`aide --resume` is aide's own flag (see [aide](cli-reference.md#aide)).
Arguments after `--` go to the agent unchanged, so `aide -- --resume` passes
the agent's own `--resume` flag instead.
