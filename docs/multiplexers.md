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
requested from Rex. `--wire` also adds a guarded `loadfile` loader block to
`~/.config/rex/init.lua` (or `$REX_CONFIG`), so Rex still starts cleanly on
machines where `aide.lua` is absent without mutating `package.path`. Without
`--wire`, the command prints the block for you to add.

Rex then has these Command Palette actions, each acting on the session in
the current pane:

- **Aide: Session Menu...** (`aide_menu`) opens the in-session Quick Menu modal
  (`1:Tools & Folders`) inside the active session pane via `aide session open`.
- **Aide: Session Status & Health...** (`aide_status`) opens the in-session
  modal directly on `5:Status & Health` (`Posture & Live`) inside the active
  session pane via `aide session open`.
- **Aide: Manage Capabilities...** turns capabilities on and off.
- **Aide: Sandbox & Allow Directory...** grants read or write access to a
  path.
- **Aide: Switch Gateway / Network / Auto-Approve...** changes the gateway,
  the network mode or auto-approve.
- **Aide: Switch Harness...** switches the active agent harness (transfer or
  fresh conversation).
- **Aide: Session Diagnostics...** shows the agent, profile, gateway,
  capabilities, network mode and recent denials via Rex's Command Palette
  picker.
- **Aide: Reload Config & Restart** reloads the config and restarts the
  agent immediately.

Capability, sandbox, and gateway changes ask for a scope (this session, the
project, or global config) and then restart the agent in place; Switch Harness
asks for the transfer mode; Reload restarts immediately. To require an extra
confirmation dialog for capability, sandbox, gateway, and harness changes,
change `pcall(aide.setup)` inside the loader block to
`pcall(aide.setup, { confirm = true })`. Reload always restarts without this
dialog.

Rex gets these actions with no keys bound; see [Keys](#keys) to bind
some. The install stops if a binding
collides with a Rex built-in or with a binding in your `init.lua`; pass
`--force` to install anyway. The fields are under
[Multiplexer Integrations](configuration.md#multiplexer-integrations-mux).

The install also registers aide as a trusted resume source in Rex. If an older
`$XDG_CONFIG_HOME/rex/aide.lua` still contains retired `v3` CLI flags
(`--context`, `--auth`, `--yolo`, `--no-yolo`), `aide doctor` reports
`mux.rex.stale_flags`; run `aide doctor --fix` or `aide mux rex install` to
refresh it.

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

`menu` opens the in-session Quick Menu modal on `1:Tools & Folders`, and `info`
opens `5:Status & Health › Posture & Live`. On `herdr`, `tmux`, `wezterm`,
`zellij`, and `kitty`, bindings for `menu`, `info`, `diagnostics`
(`5:Status & Health › Health & Doctor`), `capabilities`, `sandbox`, and
`gateway` try `aide session open` first to open the in-pane modal at the
matching tab/section, falling back to `aide config` (or `aide status` for
`info`) in a popup/tab when no active aide session owns the pane. `config`
always opens `aide config`, `reload` triggers `aide restart`, and `harness` is
available for `rex` (`aide_harness`; for other multiplexers, use in-session
`preferences.bindings.harness`). On Rex, Command Palette actions (`aide_menu`,
`aide_status`, `aide_capabilities`, `aide_sandbox`, `aide_gateway`,
`aide_harness`, `aide_diagnostics`, `aide_reload`) are registered even when no
keys are bound. With `prefix: "none"` each key must carry
its own modifier, such as `alt+a`. Zellij takes single keys only, so it needs
`prefix: "none"`. The fields are under
[Multiplexer Integrations](configuration.md#multiplexer-integrations-mux).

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
- **WezTerm:** writes `~/.config/wezterm/aide.lua` (or
  `$WEZTERM_CONFIG_DIR/aide.lua`). Add the fenced `loadfile` loader below to
  your WezTerm config (`~/.config/wezterm/wezterm.lua` or `~/.wezterm.lua`)
  before `return config` so WezTerm starts cleanly when `aide.lua` is absent
  and `aide mux wezterm remove` can strip the block:

  ```lua
  -- BEGIN aide-mux-integration
  do
    local dir = os.getenv("WEZTERM_CONFIG_DIR")
    if type(dir) ~= "string" or dir:sub(1, 1) ~= "/" then
      local cfg_home = os.getenv("XDG_CONFIG_HOME")
      if type(cfg_home) ~= "string" or cfg_home:sub(1, 1) ~= "/" then
        local home = os.getenv("HOME")
        if type(home) == "string" and home:sub(1, 1) == "/" then
          cfg_home = home .. "/.config"
        else
          cfg_home = nil
        end
      end
      dir = cfg_home and (cfg_home .. "/wezterm") or nil
    end
    if dir then
      local chunk = loadfile(dir .. "/aide.lua")
      if type(chunk) == "function" then
        local ok, aide = pcall(chunk)
        if ok and type(aide) == "table" and type(aide.apply_to_config) == "function" then
          pcall(aide.apply_to_config, config)
        end
      end
    end
  end
  -- END aide-mux-integration
  ```

  A configured key opens a new tab.
- **Zellij:** adds a marked block to `~/.config/zellij/config.kdl` (or
  `$ZELLIJ_CONFIG_DIR/config.kdl`). A configured key opens a floating pane.
- **kitty:** writes `~/.config/kitty/aide.conf` (or
  `$KITTY_CONFIG_DIRECTORY/aide.conf`) and includes it from `kitty.conf`. A
  configured key opens an overlay.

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
