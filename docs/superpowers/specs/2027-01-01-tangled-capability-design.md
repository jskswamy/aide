# Built-in `tangled` capability

Status: implemented

## Intent

Support the official [Tangled](https://tangled.org/) CLI (`tangled`, source in
`tangled.org/tangled.org/core/tree/master/cli`, docs at
[cli.tangled.org](https://cli.tangled.org/)) as a built-in `aide` capability
modeled on `github`:

- Explicit opt-in (`--with tangled` or `capabilities: [tangled]`), categorized
  under Dev tools (non-high-access).
- Auto-suggested by project detection (`aide cap list`, `aide status`,
  `aide which -v`, and launch hints) for Tangled repositories.
- Works out of the box with both default XDG directories and custom
  `XDG_*_HOME` / `TANGLED_*_DIR` / `TANGLED_CONFIG` overrides without hand-edited
  `sandbox.yaml` rules.

## Goals, Non-goals, and Anti-goals

**Goals:**
- Grant the exact filesystem and environment access `tangled` needs across macOS
  and Linux (`tangled-config` uses `etcetera::choose_base_strategy()`, which
  selects XDG paths on both platforms):
  - Config (read-only): `~/.config/tangled` (`config.toml`), plus dynamic
    `$TANGLED_CONFIG_DIR` / `$XDG_CONFIG_HOME/tangled` and `$TANGLED_CONFIG`.
  - State (read-write): `~/.local/state/tangled` (`secrets.json` `0600`,
    `accounts.json`, `pending.json`, `skill/SKILL.md`, and `*.lock` files opened
    for writing/locking on every authenticated command and OAuth token refresh),
    plus dynamic `$TANGLED_STATE_DIR` / `$XDG_STATE_HOME/tangled`.
  - Cache (read-write): `~/.cache/tangled` (`resolved.json` handle→DID cache and
    `avatars/`), plus dynamic `$TANGLED_CACHE_DIR` / `$XDG_CACHE_HOME/tangled`.
- Auto-suggest `tangled` when `.tangled/workflows/` exists (Spindle CI) or
  `.git/config` references `tangled.org` or `tangled.sh`.
- Protect `~/.local/state/tangled` (`secrets.json`) by default in the
  `dev-credentials` guard and `SensitiveHomeDirs()`, mirroring `~/.config/gh`,
  and mark `TANGLED_PASSWORD` in `credentialEnvVars`.
- Keep schemas (`schemas/profile.schema.json`, `schemas/project.schema.json`)
  and docs (`docs/capabilities.md`, `DESIGN.md`) synchronized.

**Non-goals:**
- Granting SSH keys/agent (stays behind `--with ssh`, same as `github`).
- Granting `127.0.0.1` inbound bind for interactive browser OAuth
  (`tangled auth login` is run on the host outside the sandbox, same as
  `gh auth login`; HTTPS pushes via `tangled auth setup-git` work under default
  outbound network).
- Auto-detecting custom self-hosted knot domains in `.git/config` without
  `.tangled/workflows/`, or linked worktrees where `.git` is a file without
  `.tangled/workflows/`.
- Auto-including `tangled` silently (`AutoInclude` is never used for credential
  bundles).

**Anti-goals:**
- Allowing `TANGLED_*_DIR`, `TANGLED_CONFIG`, or `XDG_*_HOME` overrides to
  grant access to sensitive directories (`~/.ssh`, `~/.aws`, `~/.config/gh`,
  `~/.local/state/tangled`, harness config dirs, `aide` config, system roots) or
  inject Seatbelt S-expressions.
- Making `~/.config/tangled` writable (read-only suffices; `tangled` does not
  write `config.toml`).

## Approaches

1. **Approach A — Static XDG capability only:** Declare `~/.config/tangled`,
   `~/.local/state/tangled`, and `~/.cache/tangled` statically in `builtin.go`
   (matching `github` / `bivouac`). Simplest, but users with custom `XDG_*_HOME`
   or `TANGLED_*_DIR` must add manual grants in `sandbox.yaml`.
2. **Approach B — Static XDG defaults + dynamic `TANGLED_*_DIR` / `XDG_*_HOME`
   resolver (Selected):** Keep the standard XDG defaults statically on the
   built-in capability (so `aide cap show tangled`, `aide cap suggest-for-path`,
   `dev-credentials` opt-out, and first-run default directory creation all work),
   and layer a `pathguard.Checker`-validated dynamic resolver in
   `sandbox.AddDynamicPathsWithEnv` for custom `TANGLED_*_DIR`, `TANGLED_CONFIG`,
   and `XDG_*_HOME` overrides. Selected so custom XDG/Tangled paths work
   automatically without editing `sandbox.yaml`.

## Design

### 1. Built-in capability (`internal/capability/builtin.go`)

```go
"tangled": {
	Name:        "tangled",
	Description: "Tangled CLI and credentials",
	Markers: []Marker{
		{DirExists: ".tangled/workflows"},
		{Contains: ContainsSpec{File: ".git/config", Pattern: "tangled.org"}},
		{Contains: ContainsSpec{File: ".git/config", Pattern: "tangled.sh"}},
	},
	Readable: []string{"~/.config/tangled/"},
	Writable: []string{"~/.local/state/tangled/", "~/.cache/tangled/"},
	EnvAllow: []string{
		"TANGLED_REPO",
		"TANGLED_USER",
		"TANGLED_APPVIEW",
		"TANGLED_WEB",
		"TANGLED_HOSTS",
		"TANGLED_CONFIG",
		"TANGLED_CONFIG_DIR",
		"TANGLED_STATE_DIR",
		"TANGLED_CACHE_DIR",
		"TANGLED_INTERACTIVE",
		"TANGLED_PAGER",
		"TANGLED_DIFF_PAGER",
		"TANGLED_TEMPLATE",
		"TANGLED_QUIET",
		"TANGLED_LOG",
		"TANGLED_PASSWORD",
		"XDG_STATE_HOME",
		"XDG_CACHE_HOME",
	},
},
```

- `XDG_CONFIG_HOME` is already in `FilterEnv`'s essential baseline; adding
  `XDG_STATE_HOME` and `XDG_CACHE_HOME` ensures custom XDG dirs survive
  `clean_env: true` (matching `terminal-browser`).
- `TANGLED_PASSWORD` is added to `credentialEnvVars` in
  `internal/capability/audit.go` so `aide cap check`, `aide status --no-ui`, and
  `aide which -v` display `⚠ credential`.
- Not in `highAccessBuiltins`; falls into the `Dev` category in `aide config`.

### 2. Dynamic path resolver (`internal/sandbox/tangled.go`)

Wired into `AddDynamicPathsWithEnv` whenever `slices.Contains(rc.Sources, "tangled")`
(covers `tangled` and custom capabilities extending/combining it):

- Resolves effective directories with the same precedence as `tangled-config`:
  - **Config dir (RO):** `$TANGLED_CONFIG_DIR` (if absolute) else
    `filepath.Join(fsutil.XDG(getenv("XDG_CONFIG_HOME"), home, ".config"), "tangled")`.
    If different from `~/.config/tangled`, validate with
    `checker.GrantDir(dir, false)` + `pathguard.SafeSeatbeltPath` (on darwin)
    and append to `Readable`.
  - **Config file (RO):** `$TANGLED_CONFIG` (if non-empty and absolute).
    Validate via `checker.GrantFile(path)` (existing regular non-`.env*` file
    strictly inside `$HOME`, `/run/user/<uid>`, user's temp dir, or
    `/nix/store`, with no glob metacharacters and outside protected,
    `dev-credentials`, capability-credential, `aide-control`, `never_allow`,
    and `custom_guards` directories) + `SafeSeatbeltPath` (on darwin), and
    append to `Readable`.
  - **State dir (RW):** `$TANGLED_STATE_DIR` (if absolute) else
    `filepath.Join(fsutil.XDG(getenv("XDG_STATE_HOME"), home, ".local/state"), "tangled")`.
    If different from `~/.local/state/tangled`, validate with
    `checker.GrantDir(dir, true)` (must exist inside `$HOME`,
    `/run/user/<uid>`, or user's temp dir; rejects protected/sensitive dirs and
    system roots) + `SafeSeatbeltPath` (on darwin) and append to `Writable`.
  - **Cache dir (RW):** `$TANGLED_CACHE_DIR` (if absolute) else
    `filepath.Join(fsutil.XDG(getenv("XDG_CACHE_HOME"), home, ".cache"), "tangled")`.
    If different from `~/.cache/tangled`, validate with
    `checker.GrantDir(dir, true)` + `SafeSeatbeltPath` (on darwin) and append to
    `Writable`.
- Skipping the default paths in the dynamic resolver avoids duplicating the
  static grants and avoids tripping `SensitiveHomeDirs` for the default
  `~/.local/state/tangled` (which is granted statically and opted out via
  `dev-credentials`'s `optOutMatcher`).
- Note: custom env-derived override directories must already exist on disk to
  pass symlink resolution (`pathguard.Checker`); default XDG paths remain
  creatable on first run via the static grants.

### 3. Credential guards and sensitive paths

- `pkg/seatbelt/guards/guard_dev_credentials.go`: add
  `{".local/state/tangled", true}` to `credentialPaths`.
- `pkg/seatbelt/modules/helpers.go`: add `".local/state/tangled"` to
  `sensitiveHomeDirs`.

### 4. Schemas, docs, and verification

- Add `"tangled"` to `$defs.CapabilityName.enum` in `schemas/profile.schema.json`
  and `schemas/project.schema.json`.
- Update `docs/capabilities.md` (38 built-ins, Developer Tools table, dynamic
  XDG/`TANGLED_*` notes, `TANGLED_PASSWORD` credential warning) and `DESIGN.md`.
- Update golden files affected by the new `dev-credentials` path
  (`cmd/aide/testdata/golden/which_basic.json`, `which_capabilities.json`).
- Add unit tests covering built-in definition, project detection markers
  (`.tangled/workflows/`, `.git/config` `tangled.org` / `tangled.sh`),
  `TANGLED_PASSWORD` credential warning, dynamic resolver overrides + safety
  rejections + inheritance, `dev-credentials` deny/opt-out, and
  `SensitiveHomeDirs`.
