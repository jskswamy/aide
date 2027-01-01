# Capabilities

You're debugging a failing deployment. You need kubectl, Docker, and AWS access.
Without capabilities, you'd configure sandbox guards individually - figure out
which guards to unguard, which paths to make readable, which env vars to pass
through. With capabilities:

```
aide --with k8s,docker,aws
```

Three words. The sandbox opens exactly the right paths, passes exactly the right
environment variables, and denies everything else.

## What Are Capabilities

Capabilities are task-oriented permission bundles that map what you're doing to
what the agent can access. Instead of configuring which security rules to
disable, you declare what tools you need.

Each capability bundles:

- **Paths** to make readable or writable (e.g., `~/.kube/`)
- **Environment variables** to pass through the sandbox boundary (e.g., `KUBECONFIG`)
- **Denies** to block specific paths within the capability's scope

The sandbox remains deny-default. Capabilities punch precise holes in it.

## Built-in Capabilities

aide ships with 38 built-in capabilities (37 active plus the retired `git-remote`) covering cloud providers, containers,
orchestration, infrastructure tools, language runtimes, developer tools,
terminal multiplexers, and network access.

### Cloud Providers

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `aws` | AWS CLI credentials | `~/.aws/` | `AWS_PROFILE`, `AWS_REGION`, `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN` |
| `gcp` | Google Cloud CLI | `~/.config/gcloud/` | `CLOUDSDK_CONFIG`, `GOOGLE_APPLICATION_CREDENTIALS` |
| `azure` | Azure CLI | `~/.azure/` | `AZURE_CONFIG_DIR` |
| `digitalocean` | DigitalOcean CLI | `~/.config/doctl/` | `DIGITALOCEAN_ACCESS_TOKEN` |
| `oci` | Oracle Cloud CLI | `~/.oci/` | `OCI_CLI_CONFIG_FILE` |

The `bedrock` and `vertex` [gateways](configuration.md#gateways) open `aws`
and `gcp` for the launch that selects them, and only that launch. Adding
one warns that this grants the whole capability.

### Containers and Orchestration

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `docker` | Docker registry and daemon | `~/.docker/` | `DOCKER_CONFIG`, `DOCKER_HOST` |
| `k8s` | Kubernetes cluster access | `~/.kube/` | `KUBECONFIG` |
| `helm` | Helm charts and releases | `~/.kube/`, `~/.config/helm/`, `~/.cache/helm/` | `HELM_HOME`, `KUBECONFIG` |

### Infrastructure and Access

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `terraform` | Terraform state and providers | `~/.terraform.d/` | `TF_CLI_CONFIG_FILE` |
| `vault` | HashiCorp Vault secrets | `~/.vault-token` | `VAULT_ADDR`, `VAULT_TOKEN` |
| `ssh` | SSH keys and agent forwarding | `~/.ssh/` | `SSH_AUTH_SOCK` |
| `npm` | npm and yarn registries | `~/.npmrc`, `~/.yarnrc` | `NPM_TOKEN`, `NODE_AUTH_TOKEN` |

### Language Runtimes

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `go` | Go toolchain | `~/go/` | `GOPATH`, `GOROOT`, `GOBIN` |
| `rust` | Rust toolchain | `~/.cargo/`, `~/.rustup/` | `CARGO_HOME`, `RUSTUP_HOME` |
| `python` | Python toolchain, with [variants](#variants-and-consent): `uv`, `pyenv`, `conda`, `poetry`, `venv` (default) | Per variant: `~/.local/share/uv`, `~/.cache/uv`, `~/.pyenv`, `~/.conda`, `~/miniconda3`, `~/anaconda3`, `~/.cache/pypoetry`, `~/Library/Caches/pypoetry` | Per variant: `VIRTUAL_ENV`, `UV_CACHE_DIR`, `UV_PYTHON_INSTALL_DIR`, `PYENV_ROOT`, `CONDA_PREFIX`, `CONDA_DEFAULT_ENV`, `POETRY_HOME` |
| `ruby` | Ruby toolchain | `~/.rbenv/` | `RBENV_ROOT`, `GEM_HOME` |
| `java` | Java/JVM toolchain | `~/.sdkman/`, `~/.gradle/`, `~/.m2/` | `JAVA_HOME`, `SDKMAN_DIR` |
| `nix` | Nix, devenv, and devbox environments (talks to `nix-daemon`), with [variants](#variants-and-consent): `nix` (default), `devenv`, `devbox`; see [Nix](#nix-devenv-and-devbox) | Base: `~/.cache/nix/`, `~/.local/state/nix/` + `nix` guard (`nix-daemon` socket, XDG Nix/`nixpkgs` config, APFS ancestor literals). `devenv`: `~/.config/devenv/` (ro), `~/.cache/devenv/`, `~/.local/share/devenv/`. `devbox`: `~/.cache/devbox/`, `~/.local/share/devbox/` (+ `~/Library/Caches/devbox/` on macOS) | Base: `NIX_PATH`, `NIX_PROFILES`, `NIX_SSL_CERT_FILE`, `NIX_CONF_DIR`, `NIX_USER_CONF_FILES`. `devenv`: `DEVENV_ROOT`, `DEVENV_STATE`, `DEVENV_DOTFILE`. `devbox`: `DEVBOX_PROJECT_ROOT` |

### Developer Tools

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `github` | GitHub CLI and credentials | `~/.config/gh/` | `GITHUB_TOKEN`, `GH_TOKEN` |
| `tangled` | Tangled CLI and credentials | `~/.config/tangled/` (ro), `~/.local/state/tangled/`, `~/.cache/tangled/` (+ custom `XDG_*_HOME` / `TANGLED_*_DIR` / `TANGLED_CONFIG`) | `TANGLED_REPO`, `TANGLED_USER`, `TANGLED_APPVIEW`, `TANGLED_WEB`, `TANGLED_HOSTS`, `TANGLED_CONFIG`, `TANGLED_CONFIG_DIR`, `TANGLED_STATE_DIR`, `TANGLED_CACHE_DIR`, `TANGLED_INTERACTIVE`, `TANGLED_PAGER`, `TANGLED_DIFF_PAGER`, `TANGLED_TEMPLATE`, `TANGLED_QUIET`, `TANGLED_LOG`, `TANGLED_PASSWORD`, `XDG_STATE_HOME`, `XDG_CACHE_HOME` |
| `git-remote` | Retired: grants nothing. Git remotes follow the sandbox's network rules (outbound by default; with `aide sandbox ports`, include 443 for HTTPS). Kept so configs that list it still load; remove it with `aide cap disable git-remote` | - | - |
| `gpg` | GPG keys and signing | `~/.gnupg/` | `GNUPGHOME` |
| `clipboard` | Read/write access to the system clipboard (macOS only) | - | - |
| `gpu` | GPU compute and offscreen rendering (Metal, OpenGL, CUDA, ROCm, Vulkan); see [GPU](#gpu) | Linux only: GPU sysfs, driver registries, `/opt/rocm*` | Linux only: `CUDA_VISIBLE_DEVICES`, `NVIDIA_VISIBLE_DEVICES`, `HIP_VISIBLE_DEVICES`, `ROCR_VISIBLE_DEVICES` |
| `local-services` | SysV/POSIX shared memory, semaphores, and temp Unix-socket bind (`/private/tmp`, `/private/var/folders`) for local services such as PostgreSQL, devbox, or Redis (macOS only; explicit opt-in) | - | - |
| `ccstatusline` | Read access to ccstatusline's settings, for `aide statusline` invoked from a ccstatusline Custom Command widget | `~/.config/ccstatusline/settings.json` | - |
| `bivouac` | Read-only access to bivouac config and read/write access to bivouac/herdr state (`ssh` stays behind `--with ssh`) | `~/.config/bivouac` (read), `~/.local/state/bivouac`, `~/.local/state/.bivouac-state.json.lock`, `~/.local/state/herdr/client` | - |
| `ponytail` | Read/write access to ponytail's band task ledger | `~/.config/ponytail/band` | - |
| `rtk` | Read/write access to rtk's per-profile tracking dir, so its command-rewrite hook records savings under the sandbox; rtk's shared data and config dirs stay out of reach | `<rtk data dir>/profiles/<profile>` (created at launch) | - |
| `skillshare` | Read-only access to the skills, agents and plugins [Skillshare](skillshare.md) links into agent config dirs | `skills/` and `agents/` in `$XDG_CONFIG_HOME/skillshare` (else `~/.config/skillshare`), `$XDG_STATE_HOME/skillshare/plugins` (else `~/.local/state/skillshare/plugins`), and the safe `sources:` paths of Skillshare's config | - |
| `terminal-browser` | `terminal-browser` CLI data, state/runtime Unix sockets, read-only config, and interop dirs | Existing `terminal-browser-(dev-)?<8-hex>` dirs under XDG data/state/runtime, `~/.local/{state,share}/terminal-browser-interop` (or `$TERMINAL_BROWSER_INTEROP_DIR`), and `$XDG_CONFIG_HOME/terminal-browser` (or `$TERMINAL_BROWSER_CONFIG_DIR`, read-only) | `TERMINAL_BROWSER_CONFIG_DIR`, `TERMINAL_BROWSER_INTEROP_DIR`, `TERMINAL_BROWSER_INTEROP_TARGET`, `XDG_DATA_HOME`, `XDG_STATE_HOME` |

Five built-ins auto-enable themselves when their tool is set up:
`ccstatusline` when `~/.config/ccstatusline/settings.json` exists, `bivouac`
when `~/.config/bivouac` exists, `ponytail` when `~/.config/ponytail` or a
Skillshare ponytail plugin exists, `rtk` when its data dir (`~/Library/Application
Support/rtk` on macOS, `~/.local/share/rtk` on Linux) exists, and `skillshare` when Skillshare's config
dir (`$XDG_CONFIG_HOME/skillshare`, else `~/.config/skillshare`) exists. They
are added to the effective capability set (and shown as enabled by `aide cap
list`) without `--with` or a `capabilities:` entry. Opt out like any other
capability: `--without skillshare` for a session, or `disabled_capabilities:
[skillshare]` in `.aide.yaml`. Every other built-in requires explicit opt-in.

On a new machine, run `rtk gain` once outside aide so rtk's data dir exists.

`terminal-browser` is **explicit opt-in** (`aide --with terminal-browser` or
`capabilities: [terminal-browser]`): on macOS it grants `signal (target others)`
(so `kill(pid, 0)` liveness checks detect host instances without deleting their
live sockets) and `network-outbound (remote tcp "localhost:*")` (so
`agent-browser` can reach Chromium's ephemeral local DevTools CDP port even
under `network: none` or `allow_ports`). Because macOS Seatbelt cannot scope
`signal` to a single PID or `localhost:*` to a single ephemeral port, `aide`
never enables it automatically. It resolves concrete existing
`terminal-browser-(dev-)?<8-hex>` directories in Go so grants work identically
on macOS Seatbelt and Linux Landlock, keeps its config directory read-only,
validates env-derived overrides against sensitive, `never_allow`,
`custom_guards`, glob, and system directories (requiring writable overrides
to stay strictly inside `$HOME`, `/run/user/<uid>`, or the user's temp
directory, and read-only config overrides to reside under `$HOME`,
`/run/user/<uid>`, the user's temp directory, or `/nix/store`), and emits
scoped macOS
`network-outbound` and `network-bind` Unix-socket rules for hashed state,
runtime, and interop directories. On Linux `bwrap` with `network: none`
(`--unshare-net`), filesystem-backed Unix sockets work via bind mounts, whereas
abstract Unix sockets cannot cross the network namespace.

`local-services` is **explicit opt-in** (`aide --with local-services` or
`capabilities: [local-services]`): on macOS it grants SysV and POSIX shared
memory and semaphores (`ipc-sysv-shm`, `ipc-sysv-sem`, `ipc-posix-shm*`,
`ipc-posix-sem*`) plus Unix-socket `network-bind` under `/private/tmp` and
`/private/var/folders` (multiplexer and `aide-control` socket denies still take
precedence). Because SysV/POSIX shared memory is UID-scoped on macOS, `aide`
never enables it automatically; projects with `postgresql` in `devbox.json`
surface a `+ local-services` suggestion in `aide status` / `aide which -v` (and
`suggested: local-services` on the compact `Tools` line). If a local service
also needs to listen on a TCP port (such as `localhost:5432`), combine it with
`--with network`. On Linux, Landlock does not restrict SysV/POSIX IPC or temp
Unix-socket binds, so these rules are inert.

`skillshare` grants read access only, to the symlink-resolved paths (and
the literal path when it differs), and skips dirs that do not exist. It
never grants Skillshare's `config.yaml`, its `hooks/`, `mcp/` or `logs/`
state, its backups (`~/.local/share/skillshare`) or its cache. A `sources:`
path is refused when it is relative, `$HOME`, `/`, outside `$HOME`, or
overlaps a sensitive dir (`~/.ssh`, `~/.aws`, ...), a harness's default
config dir, any profile's config dir, or aide's config dir.

`tangled` is **explicit opt-in** (`aide --with tangled` or
`capabilities: [tangled]`): projects with `.tangled/workflows/` or a
`.git/config` referencing `tangled.org` or `tangled.sh` surface a
`tangled` suggestion in `aide cap list`, `aide status`, `aide which -v`,
and startup hints. It keeps `~/.config/tangled` read-only while granting
read/write access to `~/.local/state/tangled` and `~/.cache/tangled`,
and dynamically resolves existing custom `XDG_CONFIG_HOME` /
`XDG_STATE_HOME` / `XDG_CACHE_HOME` and `TANGLED_CONFIG` /
`TANGLED_CONFIG_DIR` / `TANGLED_STATE_DIR` / `TANGLED_CACHE_DIR`
overrides through `pathguard` validation (custom env-derived overrides
must already exist on disk; writable state/cache overrides stay strictly
inside `$HOME`, `/run/user/<uid>`, or the user's temp directory;
`$TANGLED_CONFIG` and read-only config overrides must reside under
`$HOME`, `/run/user/<uid>`, the user's temp directory, or `/nix/store`,
with `$TANGLED_CONFIG` restricted to regular non-`.env*` files; and
protected, `never_allow`, `custom_guards`, glob, and system paths are
rejected). By default, the `dev-credentials` guard denies
`~/.local/state/tangled` when `tangled` is not active; SSH operations
remain behind `--with ssh`. On Linux (Landlock and bubblewrap), grants apply
only to directories that already exist on disk, so run `tangled auth login`
on the host before first sandboxed use (matching `github` and `gitlab`).

### Nix (`devenv` and `devbox`)

`nix` is a **high-access** built-in capability (`--with nix` or `capabilities: [nix]`), auto-detected when any of `flake.nix`, `shell.nix`, `default.nix`, `devenv.nix`, `devenv.yaml`, or `devbox.json` is present.

- **Variants:**
  - `nix` (default): core Nix evaluation/flakes + `nix-daemon` socket + `~/.cache/nix/` and `~/.local/state/nix/`.
  - `devenv` (detected on `devenv.nix`): adds `~/.config/devenv/` (read-only), `~/.cache/devenv/`, `~/.local/share/devenv/`, and `DEVENV_*` env vars.
  - `devbox` (detected on `devbox.json`): adds `~/.cache/devbox/`, `~/.local/share/devbox/` (plus `~/Library/Caches/devbox/` on macOS), and `DEVBOX_PROJECT_ROOT`.
- **Security & threat model:**
  - Talking to `/nix/var/nix/daemon-socket/socket` communicates with the host `nix-daemon` outside Seatbelt, Landlock, and `bwrap --unshare-net`. Daemon-side substituter fetches (`cache.nixos.org`, `devenv.cachix.org`) and Fixed-Output Derivations (FODs) execute in the **host** network namespace, bypassing `network: none` and `allow_ports`. Client-side flake input fetches (e.g. `github.com`) still follow the sandbox's network policy.
  - When your host user is in Nix's `trusted-users` (the default `@admin` on Determinate Nix / nix-darwin), access to `nix-daemon` can request `--option sandbox false` or build hooks. Enable `nix` only for workspaces where you trust Nix evaluations.
  - On macOS, the `nix` guard emits `(literal "<ancestor>")` rules (never `(subpath ...)`) on ancestor directories of your workspace, linked git worktree, and `$XDG_CONFIG_HOME` / `~/.config` so APFS case-canonicalization succeeds without exposing sibling repositories or sibling config directories (such as `~/.config/gh`).
- **Composing with `local-services`:** For `devenv up` (`process-compose`) or `devbox services` (e.g., PostgreSQL/Redis) on macOS, combine `nix` with `local-services` (`--with nix,local-services`).
- **Migration note:** Running Nix-installed host binaries (`go`, `git`, `claude`) from `/nix/store` and `~/.nix-profile` continues to work in every sandbox via the always-on `nix-toolchain` guard. Running `nix build`, `nix develop`, `devenv`, or `devbox` now requires enabling the `nix` capability.
- **Determinate Nix stderr note:** Determinate Nix 3.x may log a non-fatal `org.chromium.crashpad.child_port_handshake.*: Permission denied (1100)` line under macOS Seatbelt; commands still succeed with exit code `0`.

### GPU

`gpu` lets the agent use the GPU for compute (PyTorch, JAX, llama.cpp) and
offscreen rendering (ManimGL, headless OpenGL or Vulkan). It is never
enabled automatically, even when a project imports `torch` or `moderngl`:
use `aide --with gpu` or `capabilities: [gpu]`. One capability covers
every GPU vendor.

```bash
aide --with gpu            # this session only
aide cap show gpu          # what it grants on this OS
aide sandbox test --with gpu
```

```yaml
# In your profile or .aide.yaml
capabilities: [gpu]
```

To define your own capability on top of it:

```yaml
# ~/.config/aide/sandbox.yaml
capabilities:
  my-ml: { extends: gpu, env_allow: [HF_HOME] }
```

**macOS (Apple Silicon).** Adds two sandbox rules: opening the Apple GPU
driver and IOSurface (`AGXDeviceUserClient`, `IOSurfaceRootUserClient`),
and looking up the Metal shader compiler (`com.apple.MTLCompilerService`).
Tested with Metal compute and an offscreen OpenGL context. Intel Macs and
on-screen windows are not covered. If a framework still fails, check that
both rules appear in `aide sandbox test --with gpu` and report the error.

**Linux (Landlock).** Untested on real GPU hardware: the paths come from
vendor, Mesa and Flatpak documentation. Landlock already lets every agent
open `/dev`, so `gpu` adds only read-only paths that GPU libraries use to
find the GPU and its driver:

| Path | Used by |
|------|---------|
| `/sys/class/drm`, `/sys/dev/char`, `/sys/bus/pci/devices`, `/sys/devices/pci*` | Mesa and libdrm finding render nodes and PCI IDs |
| `/sys/class/kfd`, `/sys/devices/virtual/kfd` | AMD ROCm GPU topology |
| `/etc/OpenCL/vendors`, `/etc/vulkan/icd.d`, `/etc/glvnd/egl_vendor.d` | Picking the OpenCL, Vulkan and EGL driver |
| `/opt/rocm*` | ROCm install |

Paths that do not exist on your machine are skipped. Globs skip silently;
plain paths print `skipped: <path> (not found)`, so an NVIDIA host shows a
few warnings for the AMD paths. These are harmless.

Limits on Linux:

- **Host permissions still apply.** Intel and AMD render nodes
  (`/dev/dri/renderD*`, `/dev/kfd`) need your user in the `render` (or
  `video`) group.
- **NVIDIA device files created on first use** (`/dev/nvidia-uvm`,
  `/dev/nvidia-caps/*`) cannot be created inside the sandbox, because
  `nvidia-modprobe` is setuid and Landlock blocks privilege gain. Create
  them on the host before launching: run `nvidia-modprobe -u -c=0`, enable
  `nvidia-persistenced`, or add udev rules.
- **bubblewrap fallback gets no GPU.** When aide falls back to bwrap (see
  `aide sandbox show`, line "Backend"), the sandbox has a fresh `/dev`
  without GPU nodes, so programs fall back to the CPU.
- **PCI GPUs only.** GPUs under `/sys/devices/platform` (ARM boards) or
  virtio GPUs in VMs are not covered.
- **Capability reads (`readable_extra:`) still append even when `readable:` is
  set**, though explicit `readable:` replaces the default read list. Use
  `readable_extra:` when you only want to add paths to the defaults.
- The PCI paths also show read-only information about other PCI devices.

When the GPU does not work under `aide --with gpu`, please open an issue
with: the output of `aide sandbox show` and `aide sandbox test --with gpu`,
the failing command and its error, and `ls -l /dev/dri /dev/nvidia* /dev/kfd`.

### Network

| Capability | What it unlocks | Paths | Key env vars |
|------------|----------------|-------|-------------|
| `network` | Unrestricted network access (inbound and outbound), overriding the default outbound-only sandbox network mode | - | - |

### Terminal Multiplexers

All six terminal multiplexer capabilities are **explicit opt-in only** (never
auto-detected). By default, the `multiplexer` guard blocks multiplexer Unix
control sockets and state directories and `envscrub` strips multiplexer control
variables. Activating a multiplexer capability (`--with <mux>` or
`capabilities: [<mux>]`) exempts only that multiplexer in `multiplexer` and
`envscrub` and resolves its validated socket/state paths at launch:

| Capability | What it unlocks | Paths / sockets | Key env vars |
|------------|----------------|-----------------|-------------|
| `rex` | Rex multiplexer socket and control env | `~/Library/Application Support/rex`, `~/.local/state/rex`, `$REX_SERVER` | `REX_SERVER`, `REX_BLOCK`, `REX_BIN_DIR`, `REX_PANE`, `REX_SESSION`, `REX_TAB` |
| `herdr` | Herdr multiplexer socket, state dir, and control env | `~/.local/state/herdr`, `$HERDR_SOCKET_PATH` | `HERDR_ENV`, `HERDR_PANE`, `HERDR_PANE_ID`, `HERDR_SOCKET_PATH`, `HERDR_CONFIG_PATH`, `HERDR_WORKSPACE_ID`, `HERDR_TAB_ID` |
| `tmux` | tmux multiplexer socket and control env | `/tmp/tmux-<uid>`, `$TMUX_TMPDIR/tmux-<uid>`, `$TMUX` socket | `TMUX`, `TMUX_PANE`, `TMUX_TMPDIR` |
| `wezterm` | WezTerm multiplexer socket and control env | `~/.local/share/wezterm`, `$WEZTERM_UNIX_SOCKET` | `WEZTERM_UNIX_SOCKET`, `WEZTERM_PANE`, `WEZTERM_EXECUTABLE`, `WEZTERM_CONFIG_FILE`, `WEZTERM_CONFIG_DIR` |
| `zellij` | Zellij multiplexer socket and control env | `/tmp/zellij-<uid>`, `$ZELLIJ_SOCKET_DIR` | `ZELLIJ`, `ZELLIJ_SESSION_NAME`, `ZELLIJ_PANE_ID`, `ZELLIJ_SOCKET_DIR` |
| `kitty` | Kitty remote-control socket and control env | `/tmp/kitty*`, `$KITTY_LISTEN_ON` (`unix:/...`) | `KITTY_LISTEN_ON`, `KITTY_WINDOW_ID`, `KITTY_PUBLIC_KEY`, `KITTY_PID` |

Each active multiplexer capability emits a composition warning at launch and in
`aide cap audit` because multiplexer socket access allows sandboxed processes to
inject keystrokes or execute commands outside the sandbox. Note also that
`bivouac` grants `~/.local/state/herdr/client` (saved-machine metadata) while
`herdr` multiplexer control stays blocked by the `multiplexer` guard unless
`--with herdr` is active; `aide cap audit` and launch warnings note this
interaction whenever `bivouac` is active.

Run `aide cap list` to see all available capabilities including any custom ones
you've defined. Run `aide cap show <name>` to inspect a specific capability's
full permissions.

## Activation

Capabilities can be activated for a single session or persisted in your profile
config.

### Session-scoped: --with

```bash
aide --with k8s,docker         # enable for this session
aide --with my-deploy          # works with custom capabilities too
```

`--with` does not modify your config. When the session ends, the capabilities
are gone.

### Profile-scoped: config

```yaml
# ~/.config/aide/profiles/work.yaml
capabilities: [k8s-dev, docker]
```

Every time you run `aide` in a directory matching the `work` profile, these
capabilities activate automatically.

### Excluding: --without

```bash
aide --without docker          # disable docker for this session
```

If your profile config includes `docker` but you don't need it right now,
`--without` removes it for this session only. Config is never modified.

### How they combine

CLI `--with` appends to profile capabilities. CLI `--without` removes from
profile capabilities. The result is resolved once per process generation and
baked into an immutable sandbox policy; the running agent can never
self-escalate permissions mid-session. To change capabilities for an active
interactive session, use the human-confirmed hot restart flow (`Ctrl+]` modal,
`aide session apply`, or `aide cap enable --restart`), which validates the new
policy, confirms with the human, and restarts into a fresh sandboxed child via
`aide --resume`.

## Custom Capabilities

Built-in capabilities cover common tools. For your specific workflows, define
custom capabilities that extend, restrict, or combine them.

### Extending a built-in

Create a `k8s-dev` capability that inherits everything from `k8s` but adds
specific config paths and blocks production:

```bash
aide cap create k8s-dev \
  --extends k8s \
  --readable "~/.kube/dev-config" \
  --readable "~/.kube/staging-config" \
  --deny "~/.kube/prod-config"
```

This produces a config entry in `~/.config/aide/sandbox.yaml`:

```yaml
# ~/.config/aide/sandbox.yaml
capabilities:
  k8s-dev:
    extends: k8s
    readable: ["~/.kube/dev-config", "~/.kube/staging-config"]
    deny: ["~/.kube/prod-config"]
```

The child inherits all of the parent's grants (paths, env vars, guard changes)
and adds its own on top.

### Combining multiple capabilities

Bundle several capabilities into one name for a common workflow:

```yaml
# ~/.config/aide/sandbox.yaml
capabilities:
  my-deploy:
    combines: [aws, k8s, docker]
    deny: ["~/.kube/prod-config"]
```

Now `aide --with my-deploy` activates all three plus the production deny.

### Rules

- `extends` and `combines` are mutually exclusive on the same capability
- Maximum inheritance depth is 10 (catches accidental deep chains)
- Circular references are detected and rejected
- All referenced names must exist (built-in or user-defined)

### Management commands

```bash
aide cap create k8s-dev \      # name is required
  --extends k8s \
  --readable "~/.kube/dev-config" \
  --description "Dev cluster access"

aide cap show k8s-dev          # inspect grants, denies, inheritance chain

aide cap edit k8s-dev \        # modify an existing capability
  --add-readable "~/.kube/staging-config" \
  --add-deny "~/.kube/prod-config" \
  --remove-deny "~/.kube/old-config" \
  --add-env-allow KUBECONFIG_EXTRA

aide cap enable k8s-dev        # add to the project's .aide.yaml
aide cap disable k8s-dev       # remove from the project's .aide.yaml

# Target a profile instead of the project
aide cap enable k8s-dev --global --profile work
```

`aide cap enable` and `aide cap disable` write to the project's `.aide.yaml` by
default. Pass `--global` to edit user-level config; add `--profile <name>` to
pick the profile (it requires `--global`).

## Variants and Consent

Some capabilities have variants: tool-specific flavours with their own paths and
env vars. Built-in variant capabilities are `python` (`uv`, `pyenv`, `conda`,
`poetry`, `venv` default) and `nix` (`devenv`, `devbox`, `nix` default). List
every pair with:

```bash
aide cap variants              # python/conda, python/poetry, python/pyenv, ...
```

aide picks variants in this order:

1. `--variant <capability>=<variant>` on the command line. Repeat the flag for
   more variants. It must match a capability in `--with`.
2. A pin in `.aide.yaml` (`capability_variants`, project scope):

   ```yaml
   capability_variants:
     python: [uv]
   ```

3. Detection. aide looks for marker files in the project (for example
   `uv.lock`, `.python-version`, `poetry.lock`, `environment.yml`). With no
   markers, the default variant applies. With markers and no earlier consent,
   an interactive launch asks you to confirm the detected variants. A
   non-interactive launch falls back to the default.

```bash
aide --with python --variant python=uv
aide --with python --yes       # approve variant prompts without asking
```

aide records each confirmed choice for the project and reuses it silently while
the detected evidence stays the same. Manage the records with:

```bash
aide cap consent list                   # consents for the current project
aide cap consent list --project <dir>
aide cap consent revoke python          # forget python consents here
```

The status output shows chosen variants after the capability name (`python [uv]`
in detailed status, or `python (uv)` in compact output). A capability that aide
detects in the project but you have not enabled appears as a
`+ <name> (detected: uv.lock — aide --with <name>)` row in detailed status (and
`· suggested: <name>` on the compact `Tools` line).

## Protection

### never_allow: the hard ceiling

Some paths should never be accessible, regardless of which capabilities are
active. `never_allow` is a field in `~/.config/aide/sandbox.yaml` that overrides everything.

```yaml
# ~/.config/aide/sandbox.yaml
never_allow:
  - "~/.kube/prod-config"
  - "~/.aws/accounts/production"
  - "~/Documents/personal"
```

Implementation detail: `never_allow` paths are appended to the deny list after
all capability resolution. All paths are symlink-resolved before being added
to the profile.

**Platform note:** on macOS, Seatbelt's deny-wins semantics enforce this
unconditionally, even for a path nested inside an already-granted directory.
On Linux, bubblewrap does the same. Landlock, the primary Linux backend, has
no deny rule, so aide blocks reading files inside a **read-only** grant by
granting that directory's entries one by one (while keeping directory listing
`LANDLOCK_ACCESS_FS_READ_DIR` on the split directory so tools such as `ssh`
`Include` globs can still discover allowed siblings) and leaving the denied
ones out. Three consequences:

- Directory listing (`readdir`) remains permitted under a split read-only
  directory (including denied subdirectories beneath it), while reading any
  denied file's contents (`LANDLOCK_ACCESS_FS_READ_FILE`) is blocked.
- A file or directory created inside a split directory after launch is not
  readable until the next launch.
- A `never_allow`, `denied`, `aide-control`, or `aide-secrets` path inside a
  **writable** grant cannot be enforced by Landlock without breaking writes, so
  aide fails closed and refuses to launch until you narrow the writable grant
  or use bubblewrap. Project-local `project-secrets` (`.env`, `.git/hooks`),
  `WriteDenied` (`.aide.yaml`), and `WriteProtected` read-only opt-outs inside
  writable ancestors (such as `ProjectRoot` or a writable `~/.config`) remain
  unenforced under Landlock and are marked `# not enforced` by
  `aide sandbox test`.

**Example: protecting production kubeconfig**

You use `k8s` regularly for development. Your `~/.kube/` directory contains both
dev and production configs. Without protection, `aide --with k8s` would make the
entire directory readable - including production credentials.

```yaml
# ~/.config/aide/sandbox.yaml
never_allow:
  - "~/.kube/prod-config"

capabilities:
  k8s-dev:
    extends: k8s
    readable: ["~/.kube/dev-config", "~/.kube/staging-config"]
```

Even if someone later creates a broader capability that tries to read
`~/.kube/prod-config`, the `never_allow` rule blocks it on macOS and under
bubblewrap. Because the built-in `k8s` capability makes `~/.kube` writable,
Landlock cannot enforce a file-level deny inside it and aide fails closed at
launch while `k8s` is active. That is why `k8s-dev` above grants only the
specific dev/staging files: a narrow grant avoids overlapping `never_allow`.

### never_allow_env: blocking sensitive variables

```yaml
# ~/.config/aide/sandbox.yaml
never_allow_env:
  - VAULT_ROOT_TOKEN
  - PRODUCTION_DB_PASSWORD
  - PROD_SECRET_*
```

Entries accept exact variable names or single-trailing `PREFIX_*` wildcards (`envscrub.MatchEnvPattern`; a bare `*` is rejected). These variables are stripped at **Tier 1** (the hard ceiling), even if a capability lists them in `env_allow` or the profile sets them explicitly. If the `vault` capability includes `VAULT_TOKEN` in its `env_allow` list but you add `VAULT_TOKEN` to `never_allow_env`, the variable does not pass through.

### CLI management

```bash
aide cap never-allow "~/.kube/prod-config"         # add a path
aide cap never-allow --env VAULT_ROOT_TOKEN         # add an env var
aide cap never-allow --list                         # show all never-allow rules
aide cap never-allow --remove "~/.kube/prod-config" # remove a path
```

## Credential Warnings

Some capabilities expose environment variables that contain credentials -
`AWS_SECRET_ACCESS_KEY`, `VAULT_TOKEN`, `DIGITALOCEAN_ACCESS_TOKEN`, or a
custom capability that explicitly names a provider API key such as
`GEMINI_API_KEY` (`aide cap create gemini --env-allow GEMINI_API_KEY`). Exact
variable names in a user capability's `env_allow` re-admit scrubbed provider
secrets (wildcards such as `GEMINI_*` or `AWS_*` never do, and `scrub_env:` /
`never_allow_env:` always win). aide cannot block these variables without
breaking the capability (the tool is useless without its credentials). Instead,
aide marks them wherever it lists them. In `aide status --no-ui` and
`aide which -v` (`Environment & Secrets`), each known credential variable
carries a `⚠ credential` marker:

```
▎ Environment & Secrets ────────────────────────────────────────────────────
  • AWS_SECRET_ACCESS_KEY ← aws ⚠ credential
  • AWS_SESSION_TOKEN ← aws ⚠ credential
```

`aide cap check` lists the same variables under `Warnings:`:

```
[credential] AWS_SECRET_ACCESS_KEY is a known credential-bearing env var
```

The known set is `AWS_SECRET_ACCESS_KEY`, `AWS_SESSION_TOKEN`, `VAULT_TOKEN`,
`DIGITALOCEAN_ACCESS_TOKEN`, `NPM_TOKEN`, `NODE_AUTH_TOKEN`,
`GOOGLE_APPLICATION_CREDENTIALS`, and `TANGLED_PASSWORD`. To strip one, add
it to `never_allow_env`.

Multiplexer capabilities (`rex`, `herdr`, `tmux`, `wezterm`, `zellij`, `kitty`)
emit out-of-sandbox execution warnings, `local-services` emits a macOS same-UID
host IPC warning (elevated when combined with `network`), and `bivouac` emits a
reconciliation notice explaining whether `herdr` multiplexer control is blocked
or active. These composition warnings appear in the banner as `⚠` lines, in
`aide cap audit`, in `aide cap check` and in `aide doctor`.

## CLI Reference

All capability management lives under `aide cap`.

### Viewing

| Command | Purpose |
|---------|---------|
| `aide cap list` | All available capabilities (built-in + custom) |
| `aide cap show <name>` | Details: grants, denies, env_allow, resolved inheritance chain |

### Creating and editing

| Command | Purpose |
|---------|---------|
| `aide cap create <name> [flags]` | Create with `--extends`, `--combines`, `--readable`, `--writable`, `--deny`, `--env-allow`, `--description` |
| `aide cap edit <name> [flags]` | Modify with `--add-readable`, `--add-writable`, `--add-deny`, `--remove-deny`, `--add-env-allow`, `--remove-env-allow`, `--description` |

### Enabling and disabling

| Command | Purpose |
|---------|---------|
| `aide cap enable <name>` | Persist capability in the project's `.aide.yaml` (`--global --profile <name>` for a profile) |
| `aide cap disable <name>` | Remove capability from the project's `.aide.yaml` (`--global --profile <name>` for a profile) |

### Protection

| Command | Purpose |
|---------|---------|
| `aide cap never-allow <path>` | Add a path to the global deny list |
| `aide cap never-allow --env <var>` | Add an env var to the global deny list |
| `aide cap never-allow --list` | Show all never-allow rules |
| `aide cap never-allow --remove <path>` | Remove a never-allow rule |

### Auditing and inspection

| Command | Purpose |
|---------|---------|
| `aide cap check <cap1>[,cap2...]` | Preview composition - shows merged permissions before launching |
| `aide cap audit` | All active capabilities with full resolved permissions |
| `aide cap suggest-for-path <path>` | Map a path to the capability that would grant access (used by sandbox error interception) |
| `aide cap variants` | List every capability/variant pair |
| `aide cap consent list` / `revoke <capability>` | Show or forget recorded variant consents for a project |

### Interactive Settings UI (`aide config`) & Quick Menu Risk Badges

In `aide config`, profile-scoped tool/isolation editors and global security ceilings live in separate sidebar groups, using an inline rapid-add rule composer, non-blocking existence/presence badges, and single-step `u` undo across mutations:

- **`Tools & Integrations`** (under `PROFILE (<active>)`): Search and toggle built-in or custom capabilities for the active profile, switch categories with `[` / `]`, press `c` (`+ New Custom`) to open the Full-Canvas Capability Drill-Down Editor (with `[Folders]`, `[Env Vars]`, and `[Advanced]` tabs), or press `e` to edit custom capabilities in place (including `m` inline identity/description editing and cross-profile renames) or layer custom folder/env/SSH-port overrides onto any built-in capability (`R` resets and prunes empty built-in override stubs). Inside `[Folders]`, `a` (`+ Allow`), `A` (`+ Allow RW`), `x` (`+ Block`), `e` (edit), and `Space` (cycle folder permissions) manage path rules, while `[Env Vars]` uses `a` (`+ Allow Var`) and `e` (edit) (both support the inline rapid-add composer — `Enter` adds & stays open, `Esc` or blank `Enter` closes — plus `d` remove and `u` undo).
- **`Access & Isolation`** (under `PROFILE (<active>)`): Configure profile isolation mode (`m`) and manage per-profile `[Folders]`, `[Environment]`, and `[Protections]` rules. Editable folder rows show non-blocking disk badges (`[READ-ONLY · ✓ exists]`, `[READ & WRITE · ! not found]`, `[BLOCKED · ✓ exists]`) and allowed env rows show key-only shell presence badges (`[✓ set]`, `[unset in shell]`, `[pattern]`) without reading variable values; `a` (`+ Allow`), `A` (`+ Allow RW`), `x` (`+ Block`), and `e` drive the inline rapid-add composer, `Space` flips `RO ↔ RW`, `d` removes, and `u` undoes.
- **`Always Blocked`** (under `ALL PROFILES`): Manage global `never_allow` folder rules (`a`, with `[Folder · blocked · ✓ exists]` / `[! not found]` status badges) and `never_allow_env` variable/prefix rules (`v`) enforced across every profile, edit inline with `e`, remove with `d`, and undo with `u`.
- **`Isolation Presets`** (under `ALL PROFILES`): Create (`n`), rename (`e`/`r`), delete (`D`), and edit reusable named `sandboxes:` shared across profiles using the same inline rapid-add rule composer (`a` `+ Allow`, `A` `+ Allow RW`, `x` `+ Block`, `e` inline edit, `Space` `RO ↔ RW`, `d` remove, `u` undo, and `C` to toggle strict `clean_env`).

All edits accumulate in a staged session draft and commit together via `w` (Review & Save modal with pinned privilege-widening warnings).

Mid-session in the Quick Menu (`Ctrl+]` or `Ctrl+B m`, tab **`Tools & Folders`**), elevated-risk tools carry a red `[High Access]` badge (triggered for built-in high-risk tools `aws`, `gcp`, `azure`, `docker`, `k8s`, `ssh`, `vault`, `gpg`, `network`, `local-services`, and `nix`, `network: unrestricted`, or custom capabilities extending/combining them or declaring `writable` paths outside project and cache directories). Staging a high-access tool pins a **Security Notice** banner on confirmation before restarting.

## Banner

When capabilities are active, the Launch HUD (`aide`) and static status output (`aide status --no-ui` or `aide which -v`) show what the agent can access. The status view is capability-centric: it shows what is granted, what is overridden, and what is blocked.

### Symbols

| Symbol | Meaning |
|--------|---------|
| `✓` (green) | Active capability or active guard |
| `○` (dim) | Capability disabled this session via `--without`, or skipped guard |
| `+` (info) | Capability detected in the project but not enabled (hint: `aide --with <name>`) |
| `⚠` (yellow) | Posture alert, composition warning, or credential env var (`⚠ credential`) |
| `⊘` (red) | Environment variable blocked by `never_allow_env` |
| `✗` (red) | Error posture alert |

### Example status output

Compact Launch HUD (`aide` or `aide which`):

```
aide · infra (claude → /usr/local/bin/claude · ~/.claude-infra)
────────────────────────────────────────────────────────────────────────────
Matched   remote match: github.com/acme/infra
Sandbox   primary (Seatbelt), network outbound only
Tools     k8s-dev, aws, docker
```

Detailed report with mixed sources (`aide which -v --with vault --without docker --auto-approve`, or `aide status --no-ui` inside the session):

```
Status › infra
────────────────────────────────────────────────────────────────────────────
▎ Posture Alerts
  ⚠ AUTO-APPROVE (--auto-approve) is enabled - agent executes without confirmation
    → Pass --no-auto-approve or set yolo: false

▎ Routing & Identity
  Profile        infra [match]
  Match          remote match: github.com/acme/infra
  Agent          claude → /usr/local/bin/claude
  Harness        claude (~/.claude-infra)
  Auto-Approve   ON (--auto-approve)

▎ Isolation & Guards
  Tier           primary (Seatbelt)
  Network        outbound only
  Extra RW       ~/scratch
  Never Allow    ~/.kube/prod-config

▎ Tools & Capabilities
  ✓ k8s-dev
      ro: ~/.kube/dev-config, ~/.kube/staging-config
  ✓ aws
      ro: ~/.aws/
      env: AWS_PROFILE
  ✓ vault ← --with
      ro: ~/.vault-token
      env: VAULT_ADDR
  ○ docker (disabled via --without)
```

The `← --with` and `(disabled via --without)` annotations appear only for session-scoped overrides, so you can tell at a glance what came from config versus CLI flags.
