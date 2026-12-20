# Install

aide is a single binary for macOS and Linux, on amd64 and arm64. Release
binaries embed libghostty-vt, so they need no Zig. Linux binaries are fully
static; macOS binaries link only against system libraries.

## Install the latest release

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sh
```

The installer detects your OS and architecture, downloads the matching
archive from the latest GitHub release, checks it against the release's
`sha256sums.txt`, and copies `aide` into `./bin` under the directory you ran
it from. If that directory is not on your `PATH`, the installer says so.

### Choose the install directory

Set `INSTALL_DIR` to install somewhere else. A system directory needs `sudo`:

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | sudo INSTALL_DIR=/usr/local/bin sh
```

### Install a specific version

Set `VERSION` to a release tag:

```bash
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=v3.9.3 sh
```

## Install the beta (v4)

> Upgrading from `v1`–`v3`? See [Upgrade](#upgrade) first for breaking config changes.

Try the `v4` pre-release channel. Running the beta installer with the same `INSTALL_DIR` replaces any stable `aide` executable in that directory. To keep both side by side, install the beta into a separate directory (for example `INSTALL_DIR=./bin-beta`) and run `./bin-beta/aide`:

```bash
# Latest beta via install script (replaces ./bin/aide if present)
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta sh

# Or keep stable alongside beta in a separate directory
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=beta INSTALL_DIR=./bin-beta sh

# Or pin a specific beta tag
curl -sSfL https://raw.githubusercontent.com/jskswamy/aide/main/install.sh | VERSION=v4.0.0-beta.1 sh
```

### Homebrew (beta)

```bash
brew install jskswamy/tap/aide-beta
```

`aide-beta` tracks `v4` pre-releases separately from the stable `aide` cask
(`brew upgrade jskswamy/tap/aide-beta`). Because both install the `aide`
binary, uninstall the stable cask first (`brew uninstall jskswamy/tap/aide`) if
you already have it installed.

### Nix (beta)

```bash
nix profile install github:jskswamy/aide/v4.0.0-beta.1
```

### What to try in the v4 beta

The `v4` beta centers on two new interactive workflows:

- **Chat-based conversation selector (Launchpad & `aide resume`):** Run bare
  `aide` (or `aide resume`) in any repo to browse past conversations across
  your active profile's harnesses. Press `/` for instant local filtering or `?`
  for AI-assisted conversation search across transcripts (with inline YubiKey
  unlock if a secret store is locked). Use `←`/`→` + `Enter` to hand off a
  conversation to another assistant, or press `Enter` on a live session to jump
  straight to its active Rex, tmux, or Herdr pane. Direct shortcuts:
  `aide resume -l` (latest), `aide resume <id>`, and `aide resume <query>`.
- **Chat-first configuration (`aide config` & `Ctrl+B m` → `1 Ask`):** Run
  `aide config` to describe profile, tool, folder, or provider changes in plain
  English. Review the grouped **Proposed Grants** checklist and Confirm Gate
  diff before anything is written, press `Ctrl+O` for redacted query details,
  or switch to Manual Settings (`Shift+O` or `aide config --manual`) anytime. The same
  assistant is available mid-session on `Ctrl+B m` → `1 Ask`.

## Install with Homebrew

```bash
brew install jskswamy/tap/aide
```

The cask comes from the [jskswamy/homebrew-tap](https://github.com/jskswamy/homebrew-tap)
repository and is updated on every release. Upgrade with
`brew upgrade jskswamy/tap/aide`.

## Install with Nix

The repository flake builds aide as its default package:

```bash
nix profile install github:jskswamy/aide   # Install into your profile
nix run github:jskswamy/aide               # Run once without installing
```

Pin a release by adding its tag: `github:jskswamy/aide/v3.9.3`.

## Download a release binary

Each [GitHub release](https://github.com/jskswamy/aide/releases) has an
archive per platform, named `aide_<version>_<os>_<arch>.tar.gz`, and a
`sha256sums.txt`. Download the archive for your platform, check it, and put
`aide` on your `PATH`:

```bash
shasum -a 256 -c sha256sums.txt --ignore-missing
tar -xzf aide_3.9.3_darwin_arm64.tar.gz
sudo install aide /usr/local/bin/aide
```

## Install from source

The build needs Zig 0.17.1 and `CGO_ENABLED=1` for libghostty-vt, so a
plain `go install` does not work. `nix develop` in the repository provides
both.

```bash
git clone https://github.com/jskswamy/aide.git
cd aide && make build   # Builds static libghostty-vt via Zig and compiles ./bin/aide
```

## Verify the install

```bash
aide --version
```

This prints the version, the commit and the build time. Then, in a project
directory, ask aide what a launch would use there:

```bash
aide doctor
```

`aide doctor` reports the profile, sandbox and trust state for the directory
and lists any problem with a fix. It changes nothing until you confirm a fix and never decrypts
secrets. See [aide doctor](cli-reference.md#aide-doctor).

## First commands

No config file is required. If one agent is on `PATH`, `aide` launches it
sandboxed using the agent's own login (shell provider API keys are scrubbed by
`envscrub` by default; configure API keys via `aide gateway` or `aide config`).

```bash
aide                        # Open Launchpad to start or resume a conversation
aide --auto-approve         # Skip agent permission prompts while keeping the OS sandbox
aide resume -l              # Resume the latest session for this directory
aide config                 # Open chat-first interactive settings (--manual for forms)
aide --with k8s,docker      # Enable capabilities for this session
aide cap list               # See all available capabilities
```

[Getting started](getting-started.md) walks through the first launch and the
first profile.

## Upgrade

Run the installer again with the same `INSTALL_DIR`. It replaces the binary
with the latest release. To move to a chosen release, or back to an older
one, set `VERSION` as above. Homebrew users run `brew upgrade
jskswamy/tap/aide`; Nix users run `nix profile upgrade`. A source build is
upgraded by pulling and running `make build` again.

If you are upgrading from an unmigrated `v1`–`v3` configuration (using
`contexts:`, a monolithic `config.yaml`, `base_url:`, `harnesses:`, or
gateway-capable providers under `credentials:`), run
`aide config migrate --write` with an `aide v3.x` binary before
upgrading, or update your YAML files per
[Upgrading from v1–v3 configurations](profiles.md#upgrading-from-v1v3-configurations).
Rex users should also run `aide doctor --fix` (or `aide mux rex install`)
after upgrading to refresh `$XDG_CONFIG_HOME/rex/aide.lua`.
