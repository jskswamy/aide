# Terminal multiplexers

aide can add itself to the terminal multiplexer you already use, so that the
session in a pane can be inspected and changed without leaving the
multiplexer. One command installs each integration:

```bash
aide mux <name> install
```

`<name>` is one of `rex`, `herdr`, `tmux`, `wezterm`, `zellij` or
`kitty`. Each install prints the files it wrote. What the integration acts
on is the session running in the pane; see [Sessions](sessions.md).

## Rex

```bash
aide mux rex install --wire
```

The command writes
`~/.config/rex/aide.lua` and creates the key aide uses to confirm a restart
requested from Rex. `--wire` also adds a guarded `pcall` loader block to
`~/.config/rex/init.lua` (or `$REX_CONFIG`), so Rex still starts cleanly on
machines where `aide.lua` is absent. Without `--wire`, the command prints the
block for you to add.

Rex then has these Command Palette actions, each acting on the session in
the current pane:

- **Aide: Manage Capabilities...** turns capabilities on and off.
- **Aide: Sandbox & Allow Directory...** grants read or write access to a
  path.
- **Aide: Switch Gateway / Network / Auto-Approve...** changes the gateway,
  the network mode or auto-approve.
- **Aide: Session Diagnostics...** shows the agent, profile, gateway,
  capabilities, network mode and recent denials.
- **Aide: Reload Config & Restart** reloads the config and restarts the
  agent.

A change asks for a scope (this session, the project, or global config) and
a confirmation, then restarts the agent in place.

Rex gets these actions with no keys bound; see [Keys](#keys) to bind
some. The install stops if a binding
collides with a Rex built-in or with a binding in your `init.lua`; pass
`--force` to install anyway. The fields are under
[Multiplexer Integrations](configuration.md#multiplexer-integrations-mux).

The install also registers aide as a trusted resume source in Rex.

## Keys

No keys are bound by default on any multiplexer, so an install never
collides with your shortcuts. An install with no keys configured writes the
integration files and binds nothing.

To bind a key, set `mux.<name>.prefix` and `mux.<name>.keys` in
`~/.config/aide/config.yaml`, then run the install again:

```yaml
mux:
  tmux:
    prefix: "none"
    keys:
      menu: "alt+a"
```

`menu` shows the aide session of the current pane, or opens `aide config`
when the pane has no session. The other actions are `capabilities`,
`sandbox`, `gateway`, `diagnostics`, `reload` and `config`. With
`prefix: "none"` each key must carry its own modifier, such as `alt+a`.
Zellij takes single keys only, so it needs `prefix: "none"`. The fields are
under [Multiplexer Integrations](configuration.md#multiplexer-integrations-mux).

## herdr

```bash
aide mux herdr install
```

This adds a marked block to `~/.config/herdr/config.toml` (or the file named
by `HERDR_CONFIG_PATH`). Each configured key opens a popup.

## tmux, WezTerm, Zellij and kitty

```bash
aide mux tmux install
aide mux wezterm install
aide mux zellij install
aide mux kitty install
```

- **tmux:** writes `~/.config/tmux/aide.conf` and sources it from your
  `tmux.conf`. A configured key opens a popup. Reload tmux's config to pick
  it up.
- **WezTerm:** writes `~/.config/wezterm/aide.lua`. Add a guarded loader to
  your WezTerm config before `return config` so WezTerm still starts cleanly
  when `aide.lua` is absent:

  ```lua
  do
    local ok, aide = pcall(require, "aide")
    if ok and type(aide) == "table" and type(aide.apply_to_config) == "function" then
      pcall(aide.apply_to_config, config)
    end
  end
  ```

  If your config lives at `~/.wezterm.lua` instead of
  `~/.config/wezterm/wezterm.lua`, prepend `(os.getenv("XDG_CONFIG_HOME") or (os.getenv("HOME") .. "/.config")) .. "/wezterm/?.lua;"`
  to `package.path` inside the `do ... end` block. A configured key opens a new
  tab.
- **Zellij:** adds a marked block to `~/.config/zellij/config.kdl`. A
  configured key opens a floating pane.
- **kitty:** writes `~/.config/kitty/aide.conf` and includes it from
  `kitty.conf`. A configured key opens an overlay.

## Check or remove an integration

```bash
aide mux tmux status
aide mux tmux remove
```

`status` says whether the integration is installed and lists its files.
`remove` deletes the files aide wrote and takes its marked block out of your
config, leaving the rest of the file as it was. Both work for every
multiplexer. See [aide mux](cli-reference.md#aide-mux).

Set `mux.<name>.enabled: false` in `config.yaml` to make `install` skip a
multiplexer unless `--force` is passed.

## The agent and the multiplexer

These integrations run outside the sandbox, as you. The agent inside the
sandbox cannot talk to the multiplexer: a default guard blocks the
multiplexer's control sockets and variables. To let an agent drive panes on
purpose, start it with the matching capability, for example
`aide --with tmux`. See [Sandbox](sandbox.md) and
[Capabilities](capabilities.md).
