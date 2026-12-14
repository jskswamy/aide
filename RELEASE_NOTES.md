## v3.9.2 (2026-12-14)

### ✨ New

- **Built-in `nix` capability (with `nix`, `devenv`, and `devbox` variants)**: Added a high-access `nix` capability auto-detected from `flake.nix`, `shell.nix`, `default.nix`, `devenv.nix`, `devenv.yaml`, and `devbox.json`, backed by a new opt-in `nix` sandbox guard. Grants `/nix/var/nix/daemon-socket/socket` access, XDG-aware Nix/`nixpkgs` and `~/.nix-defexpr` config reads, non-overlapping Linux read-only system Nix paths (`/etc/nix`, `/etc/static/nix`, `/nix/var/nix/{db,profiles,gcroots,temproots}`) without `bwrap` overmounts, and `(literal ...)`-only macOS APFS ancestor directory traversal for any workspace, linked git worktree, or `XDG_CONFIG_HOME` without exposing sibling repositories or sibling config directories.
- **Tightened baseline `nix-toolchain` guard**: Narrowed the always-on `nix-toolchain` guard to read-only `~/.nix-profile` (so Nix-installed host binaries continue to run in every sandbox) and added an explicit deny on `/nix/var/nix/daemon-socket/socket` on macOS Seatbelt and Linux Landlock/`bwrap` unless the `nix` capability is enabled. Running `nix build`, `nix develop`, `devenv`, or `devbox` inside the sandbox now requires `--with nix` or `capabilities: [nix]`.

### 🐛 Bug Fixes

- Scoped dashboard TUI opt-in allow-guard checkbox polarity (`[x]` = protected/blocked) to built-in allow guards (`ssh` and `nix`) so user-defined custom `opt-in` deny guards keep normal polarity.
- Suppressed cooked-mode probe echoes in `sessionhost`.
