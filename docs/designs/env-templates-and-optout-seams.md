# `.env` Template Exemptions and `optOut` Path Canonicalization

*   **Author:** Krishnaswamy Subramanian
*   **Status:** Draft
*   **Date:** 2026-12-23

--------------------------------------------------------------------------------

## Overview

`aide` protects project secrets and developer tool credentials by default using sandbox guards (`project-secrets`, `dev-credentials`, and user-defined `custom_guards`). At the same time, when a user explicitly grants access to a specific file or directory in a trusted `.aide.yaml` or profile configuration, `aide` should honor that choice instead of silently leaving the path blocked or forcing the user to disable an entire guard.

Today, two separate defects break that contract:

1.  **Placeholder template false positives:** `project-secrets` denies every file starting with `.env.`, blocking non-secret template files (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`) alongside real `.env` credentials.
2.  **Inconsistent opt-out handling across guards:** `project-secrets`, `dev-credentials`, `custom_guards`, `multiplexer`, and `filesystem` each normalize `ExtraReadable`/`ExtraWritable` paths differently. As a result, explicit trusted overrides fail silently for symlinked parent paths (such as `/tmp/...` vs `/private/tmp/...` on macOS), trailing-slash or `/**` subtree syntax (`~/.config/gh/`), glob patterns (`.env.*`), and paths blocked by `custom_guards`.

This design establishes a clear, consistent policy: hard ceilings stay blocked unconditionally, exact regular placeholder templates are allowed by default, and explicit trusted opt-outs work reliably across guards without introducing implicit or ambiguous widening.

## The Problem

Live reproduction in Rex (`env-example-repro`, `/tmp/aide-env-repro`) and a boundary audit across `internal/sandbox` and `pkg/seatbelt/guards` identified the following concrete user-facing failures:

*   **Templates blocked out of the box:** Repositories routinely commit `.env.example`, `.env.sample`, `.env.template`, or `.env.dist` so developers and agents know which environment variables exist. Blocking them by default creates friction that pushes users toward `unguard: [project-secrets]`, which disables protection for real `.env` and `.git/hooks` files too.
*   **Explicit symlinked overrides silently fail:** A trusted `.aide.yaml` or profile entry like `readable_extra: ["/tmp/repo/.env.example"]` fails to match `/private/tmp/repo/.env.example` in `project-secrets` and `dev-credentials`, because both perform raw-string map lookups (`optOut[p]`). Users receive no error or warning explaining why their explicit override had no effect.
*   **Trailing-slash and subtree syntax diverges across layers:** `readable_extra: ["~/.config/gh/"]` or `["~/.config/gh/**"]` passes config validation and `DeriveGrantedPathSet`, yet `dev-credentials` checks the non-slashed path `~/.config/gh` and keeps denying it.
*   **Glob overrides pass validation but fail enforcement:** `readable_extra: [".env.*"]` passes `validateAndFilterPaths` silently and expands inside `DeriveGrantedPathSet`, while Seatbelt `allowPathExpr`, `project-secrets`, and `dev-credentials` inspect the literal glob string and leave matched files denied.
*   **Custom guards ignore explicit overrides:** `custom_guards` only honor their own `cfg.Allowed` list and ignore `ExtraReadable`/`ExtraWritable` from trusted `.aide.yaml` or profile configs.
*   **Read vs read-write ambiguity:** Adding a project file (such as `.env`) to `readable_extra` currently removes both read and write denies, giving the agent write access inside a writable `ProjectRoot` even when the user only requested read access.
*   **Pre-existing APFS case gap:** `isEnvFile` uses case-sensitive matching, leaving `.ENV`, `.Env.local`, and `.ENVRC` unprotected on case-insensitive macOS filesystems (unlike `isAiderForbiddenEnvFile`, which lowercases the basename).

### Enforcement Model

| Layer | Examples | Default Behavior | Explicit Trusted Opt-Out |
| --- | --- | --- | --- |
| Hard ceilings | `aide-control`, `aide-secrets`, `never_allow` | Blocked | Never overridable |
| Placeholder templates | Exact regular files `.env.example`, `.env.sample`, `.env.template`, `.env.dist` | Allowed (inherits `ProjectRoot` mode) | N/A (can still be listed in `denied` / `never_allow`) |
| Sensitive files | Non-template `.env`, `.env.*`, `.envrc`, `dev-credentials`, `custom_guards` | Blocked | Honored when named explicitly in trusted `.aide.yaml` or profile |
| Ambiguous / implicit grants | Parent dir grants, leaf symlinks, unexpanded globs | Do not opt out secret guards | Warn on globs; never widen silently |

## Goals

*   Allow agents to access exact regular files named `.env.example`, `.env.sample`, `.env.template`, and `.env.dist` by default under `project-secrets`, inheriting `ProjectRoot`'s access mode (read-write normally, read-only under `ReadOnlyWorkspace`).
*   Keep symlinks named after template files (such as `.env.example -> .env`) denied so filename exemptions cannot expose protected targets.
*   Honor explicit trusted per-file and exact-directory overrides (`readable`, `readable_extra`, `writable`, `writable_extra`) consistently across `project-secrets`, `dev-credentials`, `custom_guards`, and `multiplexer` — including symlinked parent directories (such as `/tmp` vs `/private/tmp`), uncleaned paths, and trailing-slash/`/**` directory spellings.
*   Prevent leaf symlinks in `optOut` entries from widening access to their resolved targets in `dev-credentials`, `project-secrets`, or `multiplexer`.
*   Keep hard ceilings (`aide-control`, `aide-secrets`, `never_allow`) and parent-directory grants fail-closed.
*   Stop silently ignoring glob patterns in `readable_extra`/`writable_extra` by surfacing a validation warning instead of silently dropping them or silently exposing real secrets.
*   Keep exempted templates auditable in guard diagnostics without misclassifying them as explicit user read grants (`GuardResult.Allowed`).
*   Close the pre-existing case-sensitivity gap in `isEnvFile` on APFS/macOS while keeping template matching strictly lowercase exact-match.
*   Keep `docs/sandbox.md` synchronized with the finalized behavior.

## Non-Goals

*   Auto-exempting all git-tracked `.env`, `.env.*`, or `.envrc` files.
*   Matching suffix or prefix globs for templates (such as `.env.example.*`, `.env.local.example`, or `*.example`).
*   Bypassing the `.aide.yaml` trust gate for project-level `readable_extra`/`writable_extra` overrides.
*   Allowing broad parent directory grants (such as `<project_root>/` or `~/.config/`) to implicitly opt out `.env*` or credential files inside them.
*   Supporting sub-file carve-outs inside denied `dev-credentials` directories (for example, allowing `~/.config/gh/hosts.yml` while keeping the rest of `~/.config/gh` denied).
*   Resolving symlink targets inside `DenyFile` for non-exempted `.env*` symlinks (separate hardening task).

## Open Questions

All questions from the initial draft were resolved and folded into the **Technical Plan (Architecture)** below.

*   *Resolved:* `readable_extra` inside a writable `ProjectRoot` emits `deny file-write*` (`WriteProtected`) so read means read-only; `writable_extra` is required for edits.
*   *Resolved:* `custom_guards` honor `ExtraReadable`/`ExtraWritable` through the shared `optOutMatcher` helper.
*   *Resolved:* Template exemptions reject regular files with `Nlink > 1` on Unix via a platform-scoped helper.
*   *Resolved:* The stale comment in `internal/sandbox/policy.go:349-352` will be updated in the same change.

## Critical User Journeys (CUJs)

### CUJ 1: Agent reads and updates `.env.example` without config overrides

*   **Given**: A project repository contains a regular `.env.example` file and a real `.env` file, with default `project-secrets` active and no `.aide.yaml` override.
*   **When**: The user launches `aide` in that repository and the agent reads or updates `.env.example` and tries to read `.env`.
*   **Then**: `.env.example` inherits `ProjectRoot`'s access mode (read-write normally, read-only in `ReadOnlyWorkspace`), guard diagnostics list `.env.example` under skipped entries with an `(env template)` reason (not `Allowed`), and `.env` remains denied for both read and write.

### CUJ 2: Symlinked `.env.example` does not expose secrets

*   **Given**: A project repository contains a symlink `.env.example -> .env` (or pointing outside `ProjectRoot` to a secret file).
*   **When**: `aide` builds the sandbox profile with default guards.
*   **Then**: `project-secrets` does not treat `.env.example` as an exempt template and emits deny rules protecting `.env.example`.

### CUJ 3: Explicit trusted opt-out works through symlinked parents and trailing slashes

*   **Given**: A trusted `.aide.yaml` or profile sets `readable_extra: ["/tmp/repo/.env.local"]` (where `/tmp` symlinks to `/private/tmp`) or `readable_extra: ["~/.config/gh/"]`.
*   **When**: `aide` evaluates `project-secrets` and `dev-credentials`.
*   **Then**: Both guards canonicalize the parent directory and normalize the trailing slash on exact directory targets, honoring the explicit opt-out instead of silently leaving the path denied.

### CUJ 4: Ambiguous grants stay fail-closed and globs warn

*   **Given**: A trusted `.aide.yaml` or profile grants a parent directory (`readable_extra: ["/private/tmp/repo"]`), contains a leaf symlink inside an opted-out path pointing to a protected credential target, or passes a glob (`readable_extra: [".env.*"]`).
*   **When**: `aide` evaluates sandbox policy and guards.
*   **Then**: The parent directory grant does not opt out `.env`, the leaf symlink does not opt out its resolved target in `dev-credentials` or `project-secrets`, and the glob emits a clear warning explaining that globs do not opt out secret guards.

### CUJ 5: Hard ceilings remain blocked

*   **Given**: A trusted `.aide.yaml` or profile lists a path covered by `aide-control`, `aide-secrets`, or `never_allow` in `readable_extra` or `writable_extra`.
*   **When**: `aide` builds the sandbox profile.
*   **Then**: Those hard-ceiling denies remain enforced and are not opted out.

--------------------------------------------------------------------------------

## Technical Plan (Architecture)

### Data Flow

```text
.aide.yaml (trusted) / profile sandbox config / session ChangeSet
        │
        ▼
internal/sandbox/policy.go: policyFromConfig
  - ResolvePaths (templates + ~)
  - validateAndFilterPaths (os.Lstat; warn on globs in ExtraReadable/ExtraWritable)
  - Update stale comment (policy.go:349-352)
        │
        ▼
Policy.ToSeatbeltContext() ──► seatbelt.Context{ExtraReadable, ExtraWritable, ...}
        │
        ▼
pkg/seatbelt/guards/helpers.go: optOutMatcher (single enabling point)
  - canonicalizeOptOutPath: filepath.Clean + ResolveNearest(Dir) + Base (parent-only)
  - Separate read-only (ExtraReadable) vs read-write (ExtraWritable) maps
  - Exact directory normalization (SplitSubtreePath) only when target is a dir
        │
        ├──► project-secrets   (envTemplateNames + isRegularSingleLink + optOutMatcher)
        ├──► dev-credentials   (optOutMatcher with isDir=true support for .config/gh, .config/glab-cli)
        ├──► custom_guards     (cfg.Allowed + optOutMatcher)
        └──► multiplexer       (hasGrantInContext uses parent-only optOutMatcher)
        │
        ▼
GuardResult{Rules, Protected, WriteProtected, Allowed, Skipped}
        │
        ├──► macOS Seatbelt: Rules rendered directly (SBPL)
        ├──► Linux bubblewrap: Derived from GrantedPathSet (--ro-bind-try / --bind-try / /dev/null / 0555 tmpfs)
        └──► Linux Landlock: Derived from GrantedPathSet (flags WriteProtected inside RW ProjectRoot "# not enforced")
```

### Shared Helper (`pkg/seatbelt/guards/helpers.go`)

Introduce one unexported helper pair used by all four guards that honor user opt-outs:

*   **`canonicalizeOptOutPath(p string) string`**
    *   Runs `clean := filepath.Clean(p)`.
    *   If `clean` is empty, `.`, or the filesystem root, returns `clean`.
    *   Otherwise returns `filepath.Join(seatbelt.ResolveNearest(filepath.Dir(clean)), filepath.Base(clean))`.
    *   *Why parent-only:* Resolves symlinked ancestors symmetrically (so `/tmp/repo/.env.example` and `/private/tmp/repo/.env.example` match in both directions) without following leaf symlinks (so a malicious `.env.example -> ~/.config/gh/hosts.yml` in `optOut` never opts out the resolved target).
*   **`optOutMatcher` (constructed by `newOptOutMatcher(ctx *seatbelt.Context)`)**
    *   Tracks canonicalized sets:
        *   `writableFiles`: entries from `ctx.ExtraWritable` canonicalized via `canonicalizeOptOutPath`.
        *   `readableFiles`: entries from `ctx.ExtraReadable` canonicalized via `canonicalizeOptOutPath`.
        *   `writableDirs` / `readableDirs`: same entries after stripping trailing `/` or `/**` via `seatbelt.SplitSubtreePath` (for exact directory targets only; never used for prefix matching).
    *   Exposes `match(path string, isDir bool) optOutLevel` returning `optOutNone`, `optOutReadOnly`, or `optOutReadWrite`.
        *   If `writable` matches, returns `optOutReadWrite` (even if also listed in `readable`).
        *   Else if `readable` matches, returns `optOutReadOnly`.
        *   Else returns `optOutNone`.
    *   Never matches a parent directory grant against a child file or subdirectory.

### Component Changes

#### 1. `project-secrets` (`pkg/seatbelt/guards/guard_project_secrets.go`)

*   **Case-folded detection:** `isEnvFile(name string)` lowercases `name` (`strings.ToLower`) before checking `.envrc`, `.env`, and `.env.` prefix — closing the pre-existing APFS case bypass (`.ENV`, `.Env.local`, `.ENVRC`) and matching `isAiderForbiddenEnvFile` in `pkg/conversation/provider_aider.go:93-96`.
*   **Strict template allowlist:** Separate `isEnvTemplateFile(name string)` checks exact lowercase equality against `.env.example`, `.env.sample`, `.env.template`, and `.env.dist`. Prefix/suffix variants (`.env.example.local`, `.env.local.example`, `.env.dist.bak`) and uppercase variants (`.ENV.EXAMPLE`) are excluded and stay denied.
*   **Regular single-link check:** In `scanEnvFiles`, when `isEnvTemplateFile(d.Name())` is true, check `isRegularSingleLink(path, d)`:
    *   Requires `d.Type().IsRegular()` (falling back to `os.Lstat(path)` when `d.Type()` is unknown or irregular). Directories already take the `d.IsDir()` branch.
    *   Unix build file (`pkg/seatbelt/guards/hardlink_unix.go`): calls `os.Lstat(path)` and asserts `stat_t.Nlink == 1`. Fails closed (returns `false`) on stat error or unexpected `Sys()` type.
    *   Non-Unix fallback (`pkg/seatbelt/guards/hardlink_other.go`): returns `d.Type().IsRegular()` (with `os.Lstat` fallback).
*   **Evaluation order per discovered env file `f`:**
    1. If `isEnvTemplateFile(base) && isRegularSingleLink(f, d)`: append `fmt.Sprintf("%s (env template)", f)` to `result.Skipped` and `continue` (no deny rule emitted; inherits `ProjectRoot` mode). Do **not** append to `result.Allowed`, because `DeriveGrantedPathSet` treats `Allowed` as an explicit user `<guard>:readable` grant.
    2. Else check `optOut.match(f, false)`:
        *   `optOutReadWrite`: append `f` to `result.Allowed` and `continue` (no read or write deny).
        *   `optOutReadOnly`: append `f` to `result.Allowed` and `result.WriteProtected`, emit `seatbelt.DenyLiteral(f, "file-write*")` (skipping read deny so read works and writes stay blocked on Seatbelt/bwrap). Note: if `f` contains control chars, `result.WriteProtected` still carries `f` so `validateSeatbeltDenyTargets` fails closed.
        *   `optOutNone`: append `f` to `result.Protected` and emit `DenyFile(f)`.
*   `.git/hooks` write-deny remains unchanged.

#### 2. `dev-credentials` (`pkg/seatbelt/guards/guard_dev_credentials.go`)

*   Replace the raw `optOut` map with `newOptOutMatcher(ctx)` and call `optOut.match(fullPath, cred.isDir)`.
*   `optOutReadWrite`: append `fullPath` to `result.Allowed` and `continue`.
*   `optOutReadOnly`: if path/dir is missing, append to `result.Skipped` as today; otherwise append `fullPath` to `result.Allowed` and `result.WriteProtected`, and emit `seatbelt.DenySubpath(fullPath, "file-write*")` (if `cred.isDir`) or `seatbelt.DenyLiteral(fullPath, "file-write*")` (if file).
*   `optOutNone`: unchanged (`DenyDir`/`DenyFile` + `result.Protected`).

#### 3. `custom_guards` (`pkg/seatbelt/guards/guard_custom.go`)

*   Keep `g.cfg.Allowed` working as configured (existing contract for guard definitions).
*   Build `optOut := newOptOutMatcher(ctx)` and check `optOut.match(p, dirExists(p))` for each target path `p` (matching `p` itself via parent-only canonicalization, never following leaf symlinks in `optOut` to opt out a different resolved target).
*   `optOutReadWrite`: skip deny on `p`, append `p` to `result.Allowed` (keep resolved symlink target denied unless separately named).
*   `optOutReadOnly`: skip read deny on `p`, emit write deny (`DenySubpath` for dir, `DenyLiteral` for file), append `p` to `result.Allowed` and `result.WriteProtected`.
*   `optOutNone`: unchanged (`DenyDir` + `result.Protected`).

#### 4. `multiplexer` (`pkg/seatbelt/guards/guard_multiplexer.go`)

*   Update `hasGrantInContext(ctx, target)` to call `newOptOutMatcher(ctx).match(target, true) != optOutNone` (parent-only canonicalization with exact directory matching for `herdr/client`), removing the leaf-symlink `pathVariants` widening inside `hasGrantInContext`.

#### 5. Glob Warning & Comment Cleanup (`internal/sandbox/policy.go`)

*   In `policyFromConfig`, after building `policy.ExtraWritable` and `policy.ExtraReadable`, check entries with `isGlobPattern(p)` and append a warning (once per offending entry):
    *   `"sandbox: glob pattern %q in readable_extra/writable_extra does not opt out secret guards (project-secrets, dev-credentials, custom_guards); list explicit paths instead"`
*   Update the stale comment above `ValidateSandboxConfigDetailed` (`policy.go:349-352`) to accurately state that `writable`/`readable`/`writable_extra`/`readable_extra` are consumed by `filesystem`, `project-secrets`, `dev-credentials`, `custom_guards`, and `multiplexer`.

### Cross-Platform Enforcement Parity

| Case | macOS Seatbelt | Linux bubblewrap | Linux Landlock |
| --- | --- | --- | --- |
| Regular `.env.example` (no deny emitted) | Inherits `ProjectRoot` (RW / RO) | Inherits `ProjectRoot` (RW / RO) | Inherits `ProjectRoot` (RW / RO) |
| Symlink or hardlink `.env.example` | Denied (read + write) | Denied (`/dev/null` overlay) | `# not enforced` inside RW `ProjectRoot` (pre-existing) |
| `readable_extra: [".env"]` in RW `ProjectRoot` | RO (`deny file-write*`) | RO (`--ro-bind-try`) | `# not enforced` inside RW `ProjectRoot` (flagged by `landlockUnenforcedDenies`) |
| `writable_extra: [".env"]` | RW | RW | RW |
| `readable_extra: ["~/.config/gh/"]` | RO (`deny file-write*`) | RO (`--ro-bind-try`) | RO |
| `aide-control` / `aide-secrets` / `never_allow` | Always denied | Always denied | Always denied (overlap rejected) |

## Alternatives Considered

### Alternative A: Exempt all git-tracked `.env`, `.env.*`, and `.envrc` files with a warning

*   **Pros**: Avoids blocking any checked-in environment file, including checked-in `.envrc` files.
*   **Cons**: Repositories regularly end up with real credentials committed by mistake. Warning after granting read access still exposes those secrets on launch. Also requires running `git ls-files` with untrusted-repo hardening flags (`-c core.fsmonitor=false -c core.hooksPath=/dev/null --no-optional-locks`) and fail-closed error handling.
*   **Reason for Rejection**: Rejected by author: narrowing default exemptions to exact placeholder template files (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`) prevents exposing accidentally committed real secrets while letting users opt out specific non-template files explicitly.

### Alternative B: Canonicalize `optOut` entries with full `seatbelt.ResolveOrSelf`

*   **Pros**: Reuses `ResolveOrSelf` directly and matches both symlinked parent directories and leaf-symlink targets.
*   **Cons**: Following leaf symlinks lets a symlink such as `.env.example -> ~/.config/gh/hosts.yml` in `optOut` add the resolved target to the opt-out set and silently neutralize `dev-credentials` or `project-secrets` on that target.
*   **Reason for Rejection**: Rejected during the 7-lens design critique: parent-only canonicalization (`ResolveNearest` on `filepath.Dir`, preserving `filepath.Base`) fixes `/tmp` vs `/private/tmp` symmetrically without leaf-symlink widening.

### Alternative C: Add auto-exempted templates to `GuardResult.Allowed`

*   **Pros**: Makes exempted templates appear under the existing `Allowed` slice in guard diagnostics.
*   **Cons**: `DeriveGrantedPathSet` treats `GuardResult.Allowed` as explicit user `<guard>:readable` grants, which misclassifies implicit template exemptions as user overrides and alters `OriginGuard`.
*   **Reason for Rejection**: Rejected by codebase analysis: recording exempted templates in `GuardResult.Skipped` (`"<path> (env template)"`) keeps them auditable without polluting `Allowed` or `OriginGuard`.

### Alternative D: Match suffix or prefix globs (such as `*.example` or `.env.example.*`)

*   **Pros**: Covers non-standard template names such as `.env.example.dist` automatically.
*   **Cons**: Developers frequently copy templates into `.env.example.local`, `.env.local.example`, or `.env.dist.bak` containing real credentials.
*   **Reason for Rejection**: Rejected to keep default exemptions strict and predictable; non-standard template filenames remain opt-in via `readable_extra`.

### Alternative E: Preserve full-skip (read-write) when a project file is listed only in `readable_extra`

*   **Pros**: Avoids changing `TestContract_ReadableExtraOptOutsDeny` and keeps behavior identical across macOS Seatbelt, Linux bubblewrap, and Linux Landlock without `# not enforced` drift.
*   **Cons**: A user who writes `readable_extra: [".env"]` expecting read-only access silently grants write access inside a writable `ProjectRoot`.
*   **Reason for Rejection**: Rejected by author: `readable_extra` should enforce read-only (`WriteProtected` / `deny file-write*`), with `writable_extra` required for edits.

### Alternative F: Keep `custom_guards` controlled only by `cfg.Allowed`

*   **Pros**: Prevents trusted `.aide.yaml` or profile configs from overriding team-defined `custom_guards`.
*   **Cons**: Produces the same dead-config surprise when users list a custom-guarded path in `readable_extra` or `writable_extra`, pushing them toward disabling the entire custom guard via `unguard`.
*   **Reason for Rejection**: Rejected by author: `custom_guards` should honor `ExtraReadable` and `ExtraWritable` through the shared `optOutMatcher` helper alongside `cfg.Allowed`.

### Alternative G: Skip the Unix `Nlink > 1` hardlink check on templates

*   **Pros**: Avoids a Unix-specific `syscall.Stat_t` helper file and build tag.
*   **Cons**: A hardlink (`ln .env .env.example`) passes `IsRegular()` and silently exposes `.env`'s bytes under an exempt template name.
*   **Reason for Rejection**: Rejected by author: rejecting `Nlink > 1` on Unix closes the hardlink bypass with minimal platform-scoped code.

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Security & Privacy:** Parent-only canonicalization prevents leaf symlinks from opting out unrelated targets. `IsRegular()` + Unix `Nlink == 1` prevent symlink and hardlink masquerading of `.env` secrets as templates. Case-folding `isEnvFile` closes the pre-existing APFS case bypass. Hard ceilings (`aide-control`, `aide-secrets`, `never_allow`) never consult `optOutMatcher`.
*   **Performance:** Checking `d.Type().IsRegular()` avoids extra syscalls on non-template entries; `os.Lstat` runs only on files matching the 4 exact template names. `optOutMatcher` builds small hash maps once per guard evaluation.
*   **Backward Compatibility & Rollback:** `TestContract_ReadableExtraOptOutsDeny` intentionally changes behavior (`readable_extra: [".env"]` now emits `deny file-write*`). Any user relying on `readable_extra` to edit `.env` must move that path to `writable_extra` (documented in `docs/sandbox.md` and release notes). Rollback is a clean revert of the single `pkg/seatbelt/guards` + `internal/sandbox/policy.go` change with no config schema migration.

### Future Improvements

*   **Sub-file carve-outs inside `dev-credentials` directories:** Allowing `readable_extra: ["~/.config/gh/hosts.yml"]` while keeping the rest of `~/.config/gh` denied would require `(require-not ...)` on Seatbelt plus directory splitting on Linux.
*   **Symlink-target hardening in `DenyFile`:** Resolving symlink targets when emitting deny rules for non-exempted `.env*` symlinks closes the pre-existing Seatbelt gap where a symlink pointing to a non-`.env` secret file leaves the target readable.
*   **Guard-level glob opt-out UX:** If users frequently request safe template globs across monorepos, consider an explicit `project-secrets` configuration knob rather than expanding arbitrary globs in `readable_extra`.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

### Target Files to Create/Modify

#### 1. `pkg/seatbelt/guards/helpers.go` (Modify)

*   **Type / Scope**: Go library (shared guard helper)
*   **Proposed Changes**:
    *   Add unexported `optOutLevel` enum (`optOutNone`, `optOutReadOnly`, `optOutReadWrite`).
    *   Add unexported `canonicalizeOptOutPath(p string) string`: clean with `filepath.Clean`, return unchanged for empty/`.`/root, otherwise return `filepath.Join(seatbelt.ResolveNearest(filepath.Dir(clean)), filepath.Base(clean))` (parent-only canonicalization; never follows leaf symlinks).
    *   Add unexported `optOutMatcher` struct with `writableFiles`, `readableFiles`, `writableDirs`, and `readableDirs` maps, constructed by `newOptOutMatcher(ctx *seatbelt.Context)`.
    *   For `writableDirs`/`readableDirs`, strip trailing `/` or `/**` using `seatbelt.SplitSubtreePath` before calling `canonicalizeOptOutPath`. Never perform prefix matching against child paths.
    *   Expose `(m optOutMatcher) match(path string, isDir bool) optOutLevel`, checking `writable` before `readable` and checking dir maps only when `isDir` is true.
    *   Add helper `applyWriteOnlyDeny(path string, isDir bool)` returning the appropriate `seatbelt.DenySubpath`/`seatbelt.DenyLiteral` rule for `file-write*` (returning nil when `seatbelt.QuoteSBPL` rejects control characters, while callers still append `path` to `result.WriteProtected` so `validateSeatbeltDenyTargets` fails closed).

#### 2. `pkg/seatbelt/guards/hardlink_unix.go` (Create)

*   **Type / Scope**: Go library (`//go:build unix`)
*   **Proposed Changes**:
    *   Implement `isRegularSingleLink(path string, d os.DirEntry) bool`.
    *   Check `d.Type().IsRegular()` first (fast-path reject for symlinks, directories, FIFOs, and sockets without an extra syscall); if mode is unknown or irregular, fall back to `os.Lstat`.
    *   Perform `os.Lstat(path)`, verify `info.Mode().IsRegular()`, assert `stat, ok := info.Sys().(*syscall.Stat_t)`, and return `ok && stat.Nlink == 1`. Fail closed (`false`) on any stat error or type mismatch.

#### 3. `pkg/seatbelt/guards/hardlink_other.go` (Create)

*   **Type / Scope**: Go library (`//go:build !unix`)
*   **Proposed Changes**:
    *   Implement `isRegularSingleLink(path string, d os.DirEntry) bool` returning `true` only when `d.Type().IsRegular()` (with `os.Lstat` fallback when mode bits are unknown).

#### 4. `pkg/seatbelt/guards/guard_project_secrets.go` (Modify)

*   **Type / Scope**: Go library (`project-secrets` guard)
*   **Proposed Changes**:
    *   Lowercase the filename in `isEnvFile(name string)` before matching `.envrc`, `.env`, and `.env.` prefix (closes APFS case bypass; matches `pkg/conversation/provider_aider.go:93-96`).
    *   Add `envTemplateNames` map and `isEnvTemplateFile(name string) bool` with strict lowercase exact-match entries: `.env.example`, `.env.sample`, `.env.template`, `.env.dist`.
    *   Update `scanEnvFiles` to return a small struct `{path string, entry os.DirEntry}` (or evaluate `isRegularSingleLink` during the walk) so template checks have `os.DirEntry` without re-reading directory metadata unnecessarily.
    *   Replace the raw `optOut` map with `optOut := newOptOutMatcher(ctx)`.
    *   For each discovered env file `f`:
        *   If `isEnvTemplateFile(filepath.Base(f)) && isRegularSingleLink(f, entry)`: append `fmt.Sprintf("%s (env template)", f)` to `result.Skipped` and `continue` (no deny rule emitted; do not append to `result.Allowed`).
        *   Else switch on `optOut.match(f, false)`:
            *   `optOutReadWrite`: append `f` to `result.Allowed` and `continue`.
            *   `optOutReadOnly`: append `f` to `result.Allowed` and `result.WriteProtected`, append `applyWriteOnlyDeny(f, false)` if non-nil, and `continue`.
            *   `optOutNone`: append `f` to `result.Protected` and emit `DenyFile(f)`.
    *   Leave `.git/hooks` write-deny unchanged.

#### 5. `pkg/seatbelt/guards/guard_dev_credentials.go` (Modify)

*   **Type / Scope**: Go library (`dev-credentials` guard)
*   **Proposed Changes**:
    *   Replace the raw `optOut` map with `optOut := newOptOutMatcher(ctx)`.
    *   Switch on `optOut.match(fullPath, cred.isDir)`:
        *   `optOutReadWrite`: append `fullPath` to `result.Allowed` and `continue`.
        *   `optOutReadOnly`: preserve existing missing-path/dir skip check (`result.Skipped`); otherwise append `fullPath` to `result.Allowed` and `result.WriteProtected`, and emit `applyWriteOnlyDeny(fullPath, cred.isDir)`.
        *   `optOutNone`: preserve existing `DenyDir`/`DenyFile` and `result.Protected` logic.

#### 6. `pkg/seatbelt/guards/guard_custom.go` (Modify)

*   **Type / Scope**: Go library (`custom_guards` engine)
*   **Proposed Changes**:
    *   Build `optOut := newOptOutMatcher(ctx)` alongside the existing `g.cfg.Allowed` set (leaving `cfg.Allowed` behavior intact).
    *   In the per-path loop, evaluate `optOut.match(p, dirExists(p))` on the declared path `p` itself (never following leaf symlinks in `optOut` to opt out a different resolved target):
        *   `optOutReadWrite`: append `p` to `result.Allowed` and skip denying `p` (if `resolved != p`, continue protecting `resolved` unless separately opted out).
        *   `optOutReadOnly`: if `pathExists(p)`, append `p` to `result.Allowed` and `result.WriteProtected` and emit `applyWriteOnlyDeny(p, dirExists(p))` (protect `resolved` as full deny if `resolved != p` and not separately allowed); otherwise append to `result.Skipped`.
        *   `optOutNone`: preserve existing `protect(p)` / `protect(resolved)` behavior.

#### 7. `pkg/seatbelt/guards/guard_multiplexer.go` (Modify)

*   **Type / Scope**: Go library (`multiplexer` guard)
*   **Proposed Changes**:
    *   Replace the `pathVariants`-based leaf-symlink loop in `hasGrantInContext(ctx, target)` with `newOptOutMatcher(ctx).match(target, true) != optOutNone` so `herdr/client` checks use parent-only canonicalization and exact directory matching consistently with the other guards.

#### 8. `internal/sandbox/policy.go` (Modify)

*   **Type / Scope**: Go library (sandbox policy resolution)
*   **Proposed Changes**:
    *   In `policyFromConfig`, after populating `policy.ExtraWritable` and `policy.ExtraReadable`, iterate over both slices and emit a warning for any entry matching `isGlobPattern(p)`:
        *   `"sandbox: glob pattern %q in %s does not opt out secret guards (project-secrets, dev-credentials, custom_guards); list explicit paths instead"`
    *   Fix the stale comment above `ValidateSandboxConfigDetailed` (lines 349–352) to accurately describe consumption of `writable`, `readable`, `writable_extra`, and `readable_extra` by `filesystem`, `project-secrets`, `dev-credentials`, `custom_guards`, and `multiplexer`.

#### 9. `pkg/seatbelt/guards/guard_project_secrets_test.go` (Modify)

*   **Type / Scope**: Unit tests
*   **Proposed Changes**:
    *   Verify regular `.env.example`, `.env.sample`, `.env.template`, and `.env.dist` are omitted from `Protected` and `Rules`, absent from `Allowed`, and recorded in `Skipped` with `(env template)`.
    *   Verify symlinks (`.env.example -> .env` and `.env.example -> outside secret`) and hardlinks (`ln .env .env.example` on Unix) stay in `Protected` and emit deny rules.
    *   Verify `.env`, `.env.local`, `.env.example.local`, `.env.local.example`, `.env.dist.bak`, `.envrc`, `.ENV`, `.Env.local`, `.ENVRC`, and `.ENV.EXAMPLE` stay denied.
    *   Verify `optOut` parent canonicalization works in both directions (`link/repo/.env.local` vs `real/repo/.env.local`).
    *   Verify `ExtraReadable` on `.env` emits `deny file-write*` (no `deny file-read-data`) and populates `WriteProtected` + `Allowed`, while `ExtraWritable` emits no deny rule at all.
    *   Verify a leaf symlink in `ExtraReadable`/`ExtraWritable` does not opt out its resolved target.
    *   Verify a directory opt-out does not opt out `.env` inside that directory.
    *   Verify control-character paths (including templates in `sub\rdir` or `sub\ndir` when opted in RO) remain in `Protected`/`WriteProtected` so `validateSeatbeltDenyTargets` fails closed.

#### 10. `pkg/seatbelt/guards/guard_dev_credentials_test.go` (Modify)

*   **Type / Scope**: Unit tests
*   **Proposed Changes**:
    *   Add symmetric symlinked-parent `optOut` test for both file and directory credentials.
    *   Add trailing-slash and `/**` opt-out tests for `.config/gh/` and `.config/gh/**`.
    *   Add negative test ensuring a leaf symlink in `optOut` pointing to `.config/gh` does not opt out `.config/gh`.
    *   Verify `ExtraReadable` emits write-only deny (`WriteProtected` + `Allowed`) while `ExtraWritable` skips all denies.
    *   Verify directory parent grant (`~/`, `~/.config/`) does not opt out `.config/gh`.

#### 11. `pkg/seatbelt/guards/guard_custom_test.go` (Modify)

*   **Type / Scope**: Unit tests
*   **Proposed Changes**:
    *   Verify `ExtraReadable` emits write-only deny (`WriteProtected` + `Allowed`) and `ExtraWritable` skips deny on a custom-guarded path.
    *   Verify symlinked parent matching works and a leaf symlink in `ExtraReadable`/`ExtraWritable` does not opt out a custom-guarded target.
    *   Verify `cfg.Allowed` behavior remains intact.

#### 12. `pkg/seatbelt/guards/guard_multiplexer_test.go` (Modify)

*   **Type / Scope**: Unit tests
*   **Proposed Changes**:
    *   Verify `hasGrantInContext` matches symlinked parent paths and trailing-slash/`/**` `herdr/client/` grants while rejecting a leaf symlink pointing at `herdr/client`.

#### 13. `internal/sandbox/policy_contract_test.go` (Modify)

*   **Type / Scope**: Contract test
*   **Proposed Changes**:
    *   Update `TestContract_ReadableExtraOptOutsDeny` to assert that `readable_extra: [".env"]` emits **no** `deny file-read-data` rule and **does** emit `deny file-write*` (read-only), and add a companion assertion that `writable_extra: [".env"]` emits no `deny` line for `.env`.

#### 14. `internal/sandbox/policy_test.go` (Modify)

*   **Type / Scope**: Unit tests
*   **Proposed Changes**:
    *   Verify `PolicyFromConfig` emits a warning when `readable_extra` or `writable_extra` contains a glob pattern (for example, `.env.*`).

#### 15. `docs/sandbox.md` (Modify)

*   **Type / Scope**: Documentation (required by `AGENTS.md` doc-sync rules)
*   **Proposed Changes**:
    *   Document the exact 4 regular single-link template exemptions (`.env.example`, `.env.sample`, `.env.template`, `.env.dist`), the `GuardResult.Skipped` diagnostic, parent-only `optOut` canonicalization, trailing-slash/`/**` support for exact directory targets, `readable_extra` (read-only via `WriteProtected`) vs `writable_extra` (read-write), `custom_guards` opt-out support, and the glob warning near lines 256 and 337.
    *   Document the Landlock `# not enforced` note for `readable_extra` write-denies inside a writable `ProjectRoot`.

#### 16. `internal/tui/dashboard/view_access.go` (Modify — optional, verify 3-width invariants)

*   **Type / Scope**: TUI label (optional)
*   **Proposed Changes**:
    *   If `guardPlainDesc` for `project-secrets` is updated to mention template exemptions (around line 62), re-run the dashboard 3-width visual invariant tests. Leave unchanged if copy already fits cleanly.

### Verification Plan

*   **Compilation/Build**: `make build` (with `PKG_CONFIG=$PWD/scripts/pkg-config-libghostty.sh` if required in the local shell)
*   **Unit Tests**: `make test/unit-only` (focus: `go test -race ./pkg/seatbelt/guards/... ./internal/sandbox/...`), including existing `internal/sandbox/darwin_test.go` control-char fail-closed tests and `internal/sandbox/linux_test.go` Landlock tests
*   **Static Analysis & Linting**: `make lint` (zero warnings policy) and `make security/gosec`
*   **Test Coverage Requirement**: `make test/coverage` (enforces `.testcoverage.yml` thresholds)
*   **E2E/Integration**: `make test/e2e` (or targeted sandbox E2E subset) plus manual `bin/aide sandbox test` check against `/tmp/aide-env-repro` verifying `.env.example`, `.env` symlink, `/tmp/aide-env-repro/.env.local`, and `readable_extra` RO vs `writable_extra` RW output.

--------------------------------------------------------------------------------

<!-- Provenance: Indicates initial structural drafting via EGM. -->

*Drafted with EGM*
