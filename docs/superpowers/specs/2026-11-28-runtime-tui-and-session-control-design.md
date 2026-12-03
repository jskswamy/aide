# Runtime Session Control, `libghostty-vt` TUI, and Multiplexer API

*   **Status:** Proposed *(Note: Charm v1 / `bubblezone` v1 module paths below were subsequently migrated to `charm.land/{bubbletea,bubbles,lipgloss,huh}/v2`, `github.com/charmbracelet/colorprofile`, and `github.com/lrstanley/bubblezone/v2`.)*
*   **Date:** 2026-11-28

--------------------------------------------------------------------------------

## Overview

`aide` enforces OS-native sandboxes (macOS Seatbelt, Linux Landlock/seccomp/bwrap) whose policies are immutable once applied at process start (`DD-31`). Granting a missing capability (`k8s`), allowing an extra directory (`~/acme-proto`), flipping network mode or auto-approve, or swapping an LLM gateway after a 429 rate limit requires restarting the coding agent into its resumed conversation.

Today, `aide` replaces itself via `syscall.Exec` (`internal/launcher/launcher.go`), leaving no host process to orchestrate a hot restart, stripping `aide` out of terminal server-restart protocols (Rex rejects `sandbox-exec` children under OSC 7577 with `untrusted_reason = "wrapped"`), and leaking `OSC7577_TOKEN` into the restricted sandbox.

This design evolves `aide` into a **daemonless, per-pane PTY + `libghostty-vt` session host** with four interlocking capabilities:

1.  **Pass-through PTY + Shadow `libghostty-vt` Host (`internal/sessionhost`):** Interactive sessions run inside a child PTY whose output streams directly to `os.Stdout` (zero frame latency, native scrollback, full OSC 52/8 passthrough) while teeing into an in-memory `go.mitchellh.com/libghostty` (`libghostty-vt`) terminal state machine.
2.  **Two Distinct BubbleTea TUIs (`internal/tui`):**
    *   **Mid-Session Quick Modal (`Ctrl+]`):** Centered modal composited over dimmed `libghostty-vt` cells for fast in-flight actions (capabilities, sandbox paths/guards/network, smart screen `EPERM` path suggestions, auto-approve, gateway route switch, `.aide.yaml` trust approval, session env/secret refs, live usage & policy inspection, on-demand `--diagnose`), restoring the underlying screen via `libghostty.FormatterFormatVT` on `Esc`.
    *   **Standalone Config & Onboarding Dashboard (`aide ui`, `aide setup`, `aide init --ui`):** Spacious full-screen TUI for onboarding (age/YubiKey, first profile, gateway presets), profile/match-rule editing, custom capability authoring, plugin/MCP/hook sync (`internal/provision`), `aide doctor`, and cross-profile `ccusage` reporting.
3.  **Universal 12-Harness Resume + OSC 7577 / OSC 7501:** A unified `ResumeSpec` on every launchable `harness.Descriptor` (`agy`, `aider`, `amp`, `claude`, `codex`, `copilot`, `cursor-agent`, `gemini`, `goose`, `omp`, `opencode`, `pi`) paired with an `aide`-minted session UUID state file (`~/.local/state/aide/sessions/<uuid>.json`, mode `0600`, no plaintext secrets) so both in-place hot restarts and OSC 7577 terminal/server restarts (Rex, Herdr) work across every harness.
4.  **Daemonless Per-Instance Multiplexer API (`aide session` + `api.sock`):** Each foreground `aide` instance exposes a host-only Unix socket (`~/.local/state/aide/ctl/<pid>/api.sock`, `0600`) and `meta.json` keyed by PID and multiplexer pane env vars (`$REX_BLOCK`, `$HERDR_PANE`, `$TMUX_PANE`, `$WEZTERM_PANE`). Multiplexers such as Rex can drive their own native UI (`rex.ui.pick` / `rex.ui.input` via `aide rex install`) and apply human-confirmed changes directly to that exact `aide` instance **without opening `aide`'s TUI**.

All surfaces enforce one hard invariant: **neither the sandboxed agent nor any descendant/MCP process can ever mutate `aide` state, spoof keystrokes via multiplexer sockets, or trigger a restart; every restart requires explicit human confirmation.**

## Goals

*   Move `aide`'s build and release pipeline to **CGo + Zig** (`CGO_ENABLED=1` with `zig cc`, static `musl` on Linux and Xcode SDK on Darwin, plus offline Nix flake support) to statically link `libghostty-vt` via `go.mitchellh.com/libghostty`.
*   Keep `aide` alive as a lightweight foreground PTY supervisor on interactive TTY sessions while keeping non-interactive/management runs (`-p`, `--print`, `claude mcp`, `opencode auth`, piped stdio) on direct execution with zero PTY/VT overhead.
*   Support in-place hot restart with conversation preservation across **all 12 launchable harnesses** in `internal/harness/harness.go`.
*   Deliver a focused **Mid-Session Centered Modal** (`Ctrl+]`, configurable via `preferences.tui_key`) and a full-screen **Standalone Config & Onboarding TUI** (`aide ui`).
*   Implement **OSC 7577** (Program Resume Protocol — stripping `OSC7577_TOKEN` from restricted children, sniffing child OSC 7577 reports via an internal token, and reporting `aide --resume <uuid>` to the outer terminal) and **OSC 7501** (Program Status Protocol — signaling `state=blocked:kind=permission:app=aide` when unconfirmed staged changes await human review).
*   Block multiplexer control sockets (Rex, tmux, Herdr, WezTerm, Kitty) by default via a `multiplexer` default guard — preventing `send-key` TUI spoofing and `rex run` / `tmux run-shell` sandbox escapes — and provide built-in `rex` and `tmux` capabilities (`--with rex`, `--with tmux`) for sessions where users intentionally grant pane-driving access.
*   Provide a **daemonless per-instance API** (`aide session {list|inspect|stage|apply|discard} --format json`) and `aide rex install` (`~/.config/rex/aide.lua`) so Rex, Herdr, and tmux can inspect sessions, build native UIs (`rex.ui.pick` / `rex.ui.input`), and apply human-confirmed changes without opening `aide`'s TUI.

## Non-Goals

*   **Terminal multiplexing:** `aide` will not implement session detach/reattach, background pane persistence, splits, tabs, or remote server hosting. Rex, Herdr, and tmux own multiplexing.
*   **A persistent background daemon (`aided`):** Every running `aide` pane is already a foreground process with its own ephemeral control directory; cross-pane discovery scans `~/.local/state/aide/ctl/*/meta.json` in <1 ms without daemon lifecycle or upgrade-skew bugs.
*   **Deprecating CLI commands:** Existing non-interactive CLI commands (`aide cap`, `aide sandbox`, `aide profile`, `aide gateway`, `aide usage`, `aide sync`) remain first-class and share the same underlying mutation packages as the TUI.

## Anti-Goals (Hard Security Invariants)

*   **Zero agent self-escalation or self-restart:** The sandboxed agent, its subagents, shell tools, and session-spawned MCP servers MUST NEVER be able to read/write `~/.local/state/aide/`, write `~/.local/share/aide/` (`approvalstore`), modify `$XDG_CONFIG_HOME/aide/`, forge `OSC 7577` records, drive multiplexer `send-key` / `run` sockets (unless explicitly granted `--with rex` / `--with tmux`), or trigger a harness restart.
*   **No silent or unconfirmed restarts:** Without explicit human judgment reviewing what will change and confirming (either on `aide`'s outer TTY or in an authenticated external multiplexer UI flow), the harness process MUST NEVER restart.
*   **No plaintext secrets on disk (`DD-10`):** Session state files (`~/.local/state/aide/sessions/<uuid>.json`) and `meta.json` store only profile names, capability names, path rules, gateway names, and SOPS key *references* (`store` + `key`), never decrypted secret values. Secrets are re-decrypted in memory on every restart/resume.

## Constraints

*   **Linux static portability & Darwin frameworks:** With `CGO_ENABLED=1` for `libghostty-vt`, Linux release binaries (`linux/amd64`, `linux/arm64`) MUST link against `musl` (`zig cc -target x86_64-linux-musl` / `aarch64-linux-musl`) with `-DGHOSTTY_STATIC` so release tarballs remain zero-dependency static binaries across Ubuntu, Debian, Fedora, Alpine, and NixOS. Because `CGO_ENABLED=1` on `GOOS=darwin` pulls in `Security.framework` and `CoreFoundation.framework` (via `crypto/x509`), `.github/workflows/release.yml` runs GoReleaser on `macos-15` (native Xcode SDK for Darwin + `zig cc` cross-compile for Linux) rather than `ubuntu-26.04`, and `flake.nix` `packages.default` builds `libghostty-vt` via a pinned offline Nix derivation *(Builder call)*.
*   **Linux Landlock path placement (`DD-33`):** Landlock has no negative/point-deny rules inside a granted directory (`internal/sandbox/linux.go`), and currently grants `/tmp` and `/run` while omitting `~/.local/state` and `~/.local/share`. Therefore:
    1.  Host control sockets, `ui-bridge.key`, and session state files live under **`$XDG_STATE_HOME/aide/` (`~/.local/state/aide/`)** — never under `/tmp` or `/run` — so Landlock omits them completely and Seatbelt/bwrap explicitly `DenyDir` them *(Builder call)*.
    2.  `approvalstore` (`$XDG_DATA_HOME/aide/`, `~/.local/share/aide/`) is omitted in Landlock and write-denied in Seatbelt/bwrap. Even though Landlock cannot point-deny `<projectRoot>/.aide.yaml` inside writable `projectRoot`, any agent edit to `.aide.yaml` invalidates its content-addressed SHA-256 trust hash (`DD-32`) and cannot self-approve *(Builder call)*.
    3.  `linuxSystemWritable` in `internal/sandbox/linux.go` narrows blanket `/run` to only required system resolver paths (e.g. `/run/systemd/resolve` read-only) so `/run/user/<uid>/` multiplexer sockets are not blanket-exposed on Linux unless `--with rex` / `--with tmux` is active *(Builder call)*.
*   **Linux sandbox re-exec compatibility (`DD-33`):** On Linux, `sandbox.Apply` passes policy/seccomp `memfd` descriptors in `cmd.ExtraFiles`. Starting the child on a PTY MUST preserve `cmd.ExtraFiles` (fd 3+) across `fork/exec`, and restarting a child MUST close the prior generation's pinned `memfd`s so repeated restarts cannot leak descriptors.
*   **Documentation sync (`AGENTS.md`):** Implementation PRs touching `cmd/aide/`, `internal/config/`, `internal/capability/`, `internal/sandbox/`, `internal/provision/`, and architecture decisions (`DD-31`) MUST update `README.md`, `DESIGN.md`, `docs/cli-reference.md`, `docs/configuration.md`, `docs/sandbox.md`, and `docs/capabilities.md` in the same PR.

## Approaches Considered

*   **Approach 1 — Pass-Through PTY + Shadow `libghostty-vt` + Per-Pane `api.sock` (Picked):** Stream child PTY output directly to `os.Stdout` while teeing into `libghostty-vt`; intercept `Ctrl+]` on outer `os.Stdin` to composite the Centered Modal over dimmed `libghostty-vt` cells and restore via `FormatterFormatVT` on `Esc`; expose per-pane `meta.json` + `api.sock` (`0600`) under `~/.local/state/aide/ctl/<pid>/` with no background daemon. Preserves zero-latency rendering, native multiplexer scrollback, and passthrough sequences while giving Rex/Herdr both OSC 7577/7501 and direct per-instance JSON API control.
*   **Approach 2 — Full-Time `libghostty-vt` Compositor (Rejected):** Keep the outer terminal in permanent alternate-screen mode and render every frame from `libghostty-vt` cell diffs. Rejected because it duplicates multiplexer responsibilities, breaks native scrollback in Rex/Ghostty, swallows passthrough escape sequences (OSC 52 clipboard, hyperlinks), and adds frame-diffing latency to normal agent typing.
*   **Approach 3 — Background Single `aide server` Aggregator Daemon (Rejected):** Add an auto-spawned per-user background daemon that panes register with. Rejected under YAGNI: `ctl/*/meta.json` discovery + OSC 7501 terminal status events give Rex/Herdr everything they need without daemon autostart races or binary-upgrade version skew.

--------------------------------------------------------------------------------

## Design

### 1. Build & Release Pipeline (`CGo + Zig + libghostty-vt`)

*   **Dependencies:** Add `go.mitchellh.com/libghostty` (statically linking `libghostty-vt`), `github.com/creack/pty`, and Charm TUI packages (`github.com/charmbracelet/bubbletea`, `github.com/charmbracelet/bubbles`, `github.com/charmbracelet/lipgloss`).
*   **Zig static library build:**
    *   Add `scripts/build-libghostty-vt.sh` (invoked by `make libghostty-vt`, `.devcontainer/Dockerfile`, and GitHub Actions CI) that builds `libghostty-vt` from a pinned Ghostty tag/commit via `zig build -Demit-lib-vt -Doptimize=ReleaseFast -Dtarget=<zig-target> --prefix .cache/libghostty-vt/<goos>-<goarch>`:
        *   `darwin/arm64` → `aarch64-macos`
        *   `darwin/amd64` → `x86_64-macos`
        *   `linux/amd64` → `x86_64-linux-musl`
        *   `linux/arm64` → `aarch64-linux-musl`
*   **`.goreleaser.yml`, `.github/workflows/release.yml`, & `flake.nix` *(Builder call)*:**
    *   `.github/workflows/release.yml` runs the `goreleaser` job on `macos-15` with Zig installed: Darwin targets compile with native Xcode `cc` + static `libghostty-vt.a`, and Linux targets cross-compile with `zig cc -target {x86_64,aarch64}-linux-musl` + `-DGHOSTTY_STATIC`.
    *   `flake.nix` adds a pinned `libghostty-vt` derivation (fixed-output source + Zig build) wired into both `packages.default` (`CGO_ENABLED=1` via `pkg-config`) and `devShells.default` so `nix build .#default` remains 100% offline-reproducible.
    *   `README.md` and `CONTRIBUTING.md` document `zig` (or `nix develop`) for building from source; `install.sh` and GitHub Releases remain zero-dependency single binaries.

### 2. PTY + Shadow `libghostty-vt` Session Host (`internal/sessionhost`)

#### When Supervisor Mode Activates

`Launcher.Launch` enters `sessionhost.Run` when **all** of the following hold:
1.  `os.Stdin` and `os.Stdout` are both character-device TTYs (`term.IsTerminal`).
2.  The invocation is not a management subcommand (`harness.Descriptor.ManagementArgs`, e.g. `claude mcp`, `opencode auth`) and does not carry a non-interactive print flag (`-p`, `--print`, `--version`, `--help`).
3.  `--no-session-host` is not passed (escape hatch for scripts or debugging).

All other invocations keep direct `syscall.Exec` (or `runDiagnose` when `--diagnose` without TTY). When `--diagnose` is combined with an interactive TTY session, `sessionhost` records per-generation exit/stderr/trace telemetry into the `diag` pipeline on final exit.

#### Terminal State Machine (`PassThrough` ↔ `ModalOpen` ↔ `Restarting`)

```
                    Ctrl+] (or modal requested)
   ┌─────────────┐ ─────────────────────────────► ┌─────────────┐
   │ PassThrough │                                │  ModalOpen  │
   │ (Agent TUI) │ ◄───────────────────────────── │ (Aide TUI)  │
   └──────┬──────┘   Esc (FormatterFormatVT)      └──────┬──────┘
          │                                              │
          │ Verified Apply (api.sock, no TUI)            │ Human Enter (Confirm Restart)
          ▼                                              ▼
   ┌────────────────────────────────────────────────────────────┐
   │                         Restarting                         │
   │  validate & build new policy → graceful stop child         │
   │  → close old memfds → spawn resumed child on same PTY size │
   └────────────────────────────────────────────────────────────┘
```

1.  **`PassThrough` state:**
    *   Outer terminal is placed into raw mode (`term.MakeRaw(int(os.Stdin.Fd()))`); original `term.State` is saved and restored on `aide` exit or `SIGTSTP`.
    *   Child runs attached to a slave PTY sized to the outer terminal's winsize (`pty.InheritSize`), preserving `cmd.ExtraFiles` for Linux Landlock/seccomp `memfd`s. `SIGWINCH` updates both the child PTY (`TIOCSWINSZ`) and `vt.Resize(cols, rows)`.
    *   **Output pump:** Reads chunks from child PTY master → scans through an in-band OSC stream tap (intercepting any child `OSC 7577` sequence signed with `aide`'s internal child token and stripping it from outward bytes) → writes simultaneously to `os.Stdout` and `libghostty.Terminal`.
    *   **Input pump:** Reads outer `os.Stdin`, tracking bracketed-paste boundaries (`\x1b[200~` … `\x1b[201~`). Outside bracketed paste, detecting the configured hotkey byte (`Ctrl+]` = `0x1D` by default, configurable via `preferences.tui_key`) transitions to `ModalOpen` instead of forwarding `0x1D`.
2.  **`ModalOpen` state:**
    *   Output pump stops writing to `os.Stdout` **but keeps draining child PTY output into `libghostty.Terminal`** so the child process never blocks on a full PTY buffer if it finishes a turn while the modal is open.
    *   `aide` snapshots `libghostty.Terminal` plain text (`FormatterFormatPlain`) to render a dimmed backdrop on the alternate screen (`\x1b[?1049h`) and run smart `EPERM` path detection, then runs the Centered Modal BubbleTea program over it.
    *   Pressing the hotkey again inside `ModalOpen` (`Ctrl+]`) exits the modal and writes a literal `0x1D` to the child PTY.
    *   Pressing `Esc` leaves the alternate screen (`\x1b[?1049l`), replays `libghostty.NewFormatter(vt, WithFormatterFormat(FormatterFormatVT))` to reconstruct screen contents, cursor position, and terminal modes (catching up with any output emitted while the modal was open), nudges `TIOCSWINSZ`, and resumes `PassThrough`.
3.  **`Restarting` state:**
    *   **Validate before kill:** Re-loads `config.yaml`, profile YAML, and `.aide.yaml` (applying trust gate), re-decrypts SOPS secrets in memory, merges session-scoped overrides (`SessionState`), and builds the new Seatbelt/Landlock policy **before** signaling the running child. If validation or policy generation fails, the live child keeps running untouched and the error is returned to the modal or `api.sock` caller.
    *   Prints a 1-line transient status banner (`↻ Restarting <harness> with updated permissions…`), sends `SIGTERM` to the child process group (waiting up to 5s before `SIGKILL`), closes prior Linux `memfd`s, and spawns the resumed child on a fresh PTY inheriting the current window size.

### 3. Universal 12-Harness Session Resume (`internal/harness` + `~/.local/state/aide/sessions/`)

#### `aide` Session State File & Top-Level `--resume` Flag

Every interactive `aide` launch mints a v4 UUID (`aideSessionID`) and maintains `$XDG_STATE_HOME/aide/sessions/<aideSessionID>.json` (`~/.local/state/aide/sessions/<aideSessionID>.json`, mode `0600` inside `0700` dir):

```json
{
  "version": 1,
  "aide_session_id": "550e8400-e29b-41d4-a716-446655440000",
  "created_at": "2026-11-28T08:00:00Z",
  "updated_at": "2026-11-28T08:15:00Z",
  "cwd": "/Users/you/source/acme/api",
  "project_root": "/Users/you/source/acme/api",
  "profile": "work",
  "harness": "claude",
  "harness_session_id": "8f2c1d4a-9b1e-4d3a-8c2f-0192837465ab",
  "with_caps": ["k8s"],
  "without_caps": [],
  "variants": {"python": ["uv"]},
  "extra_readable": [],
  "extra_writable": [],
  "unrestricted_network": false,
  "allow_ports": [5432],
  "unguard": [],
  "auto_approve": null,
  "gateway": "corp-bedrock",
  "session_env": {"RUST_BACKTRACE": "1"},
  "session_secret_refs": {"STAGING_TOKEN": {"store": "work", "key": "staging_token"}},
  "user_args": ["--model", "opus"]
}
```

*   **Top-level CLI flag:** `aide --resume [<id>]` (optional value; `--resume=latest` or bare `--resume` picks the most recently updated `aide` session matching `cwd`, falling back to the harness's `ContinueArgs` when none exists):
    *   If `<id>` matches `~/.local/state/aide/sessions/<id>.json`, `aide` restores that session's saved runtime overrides (capabilities, variants, session paths, gateway, session secret refs, user flags) and launches the harness with its resume args.
    *   Otherwise, `<id>` is treated as a raw harness session ID and forwarded via the resolved harness's `ResumeIDArgs(<id>)`.
*   **Retention & GC *(Builder call)*:**
    *   On normal user exit, `aide` emits `OSC 7577 clear=1` (so Rex/Herdr do **not** resurrect an intentionally quit session on server restart) **while keeping `<aideSessionID>.json` on disk** so manual `aide --resume` the next day still restores `--with` capabilities, gateway, and session secret refs.
    *   Session files are bounded to the 20 most recent per `project_root` and pruned after 30 days of inactivity alongside `CleanStale()`.

#### Two-Tier `ResumeSpec` Across All 12 Harnesses

`harness.Descriptor` gains `Resume ResumeSpec`:

| Harness | Launch Seed Args | Exact-ID Resume (`ResumeIDArgs`) | CWD-Latest Fallback (`ContinueArgs`) | How `harness_session_id` Is Captured |
|---|---|---|---|---|
| `claude` | `--session-id <uuid>` | `--resume <id>` | `--continue` | Seeded at launch + updated on `/clear` or `/fork` via `aide hook session-track` (`$AIDE_RUNTIME_DIR/session_id`) |
| `pi` | `--session-id <uuid>` | `--session <id>` | `--continue` | Seeded at launch + child OSC 7577 tap + `session_start` extension hook |
| `omp` | — | `--resume=<id>` | `--continue` | `session_start` extension hook + mtime scan in `<agentDir>/sessions` |
| `opencode` | — | `--session <id>` | `--continue` | `session.created` plugin hook (`event.properties.info.id`) |
| `codex` | — | `resume <id>` (subcommand) | `resume --last` | Post-launch mtime scan under `$CODEX_HOME/sessions/` (`rollout-*-<uuid>.jsonl`) |
| `gemini` | — | `--resume <id>` | `--resume latest` | Post-launch scan under `$GEMINI_HOME/tmp/` |
| `copilot` | — | `--resume <id>` | `--continue` | Child OSC 7577 tap (if emitted) else fallback |
| `agy` | — | `--conversation <id>` | `--continue` | Post-launch dir scan under `~/.gemini/antigravity-cli/brain/<uuid>` |
| `cursor-agent` | — | `--resume <id>` | `--continue` | Fallback unless passed on CLI |
| `amp` | — | `threads continue <id>` | `threads continue --last` | Fallback unless passed on CLI |
| `goose` | — | `session --resume --name <id>` | `session --resume` | Fallback unless passed on CLI |
| `aider` | — | — | `--restore-chat-history` | Always uses `--restore-chat-history` |

*   **Flag stripping on resume:** `ResumeSpec` strips one-shot/conflicting startup flags (initial positional prompt, `--continue`, `-c`, `--session-id`, `--resume`, `--fork`) while keeping session-shaping flags (`--model`, `--effort`, `--standalone`, yolo flags).
*   **Harness switch mid-session *(Builder call)*:** Switching *gateways* for the same harness resumes the live conversation (`--resume`). Switching to a *different harness* starts a fresh conversation in that harness (explicitly flagged in the confirmation diff).

### 4. Terminal Protocols: OSC 7577 & OSC 7501 (`internal/osc`)

1.  **Token & Pane Metadata Capture + Scrubbing:**
    *   At startup, `Launcher` captures `OSC7577_TOKEN` and multiplexer pane identifiers (`REX_BLOCK`, `HERDR_PANE`, `TMUX_PANE`, `WEZTERM_PANE`) into host memory.
    *   `OSC7577_TOKEN` is always stripped from child env (`envscrub`). Multiplexer socket variables (`TMUX`, `WEZTERM_UNIX_SOCKET`, `KITTY_LISTEN_ON`, `REX_SERVER`, etc.) are also scrubbed unless their matching capability (`rex`, `tmux`) is active.
    *   `sessionhost` generates a fresh 32-byte base64url `innerToken` per child run (`OSC7577_TOKEN=<innerToken>`). Valid child `OSC 7577` reports signed with `innerToken` update `harness_session_id` and are stripped from `os.Stdout`.
2.  **Outer OSC 7577 Emission:**
    *   Whenever `outerToken != ""`, `sessionhost` writes a signed report directly to `os.Stdout`:
        *   `pid=<aide_pid>:time=<unix_sec>:argv=<base64("aide","--resume",aideSessionID,...keptAideFlags)>:cwd=<base64(cwd)>:mac=<sha256>`
    *   Re-emits whenever `SessionState` changes or `SIGCONT` resumes `aide`.
    *   Emits `clear=1` **only** on normal user exit — **never** on `SIGHUP`, `SIGTERM`, or PTY EOF.
3.  **OSC 7501 Status Emission:**
    *   When an unconfirmed staged change arrives via `aide session stage`, `sessionhost` emits `ESC ] 7501 ; state=blocked:kind=permission:id=aide-stage:app=aide:msg=<base64("Permission change staged — press Ctrl+] to review")> ESC \` and clears it (`state=clear:id=aide-stage`) once confirmed or discarded.

### 5. Security Model: Guards, Multiplexer Isolation & Confirmation Proof

#### Layer 1: `aide-control` Always-Guard + `multiplexer` Default Guard

1.  **`aide-control` (`always` guard — cannot be unguarded) *(Builder call)*:**
    *   **Full Read + Write Deny (Seatbelt/bwrap `DenyDir`, omitted in Landlock):** `$XDG_STATE_HOME/aide` (`~/.local/state/aide`, containing `ctl/<pid>/api.sock`, `ui-bridge.key`, `sessions/`, and `preferences.json`) and `$XDG_CONFIG_HOME/aide/secrets` (making secret-store protection non-unguardable).
    *   **Write Deny (Seatbelt/bwrap write-deny, omitted in Landlock):** `$XDG_DATA_HOME/aide` (`~/.local/share/aide`, locking `approvalstore` `.aide.yaml` trust and variant consent) and `$XDG_CONFIG_HOME/aide` (profiles and `config.yaml`). Seatbelt and bwrap also write-deny `<projectRoot>/.aide.yaml` and `<mainWorktree>/.aide.yaml` (using a read-only placeholder bind in bwrap when absent).
2.  **`multiplexer` (`default` guard — on by default, unlocked by `rex` / `tmux` capabilities):**
    *   Blocks Unix domain sockets and state directories of terminal multiplexers inside the sandbox:
        *   **Rex:** `~/Library/Application Support/rex`, `$XDG_STATE_HOME/rex`, `$XDG_RUNTIME_DIR/rex*`
        *   **tmux:** `/tmp/tmux-<uid>`, `/private/tmp/tmux-<uid>`, `$TMUX_TMPDIR`
        *   **Herdr / WezTerm / Kitty:** `$XDG_RUNTIME_DIR/herdr*`, `$XDG_RUNTIME_DIR/wezterm*`, `/tmp/kitty*`
    *   Built-in **`rex`** and **`tmux`** capabilities (`--with rex`, `--with tmux`) unlock only their respective multiplexer socket paths and pass through their env vars (`REX_BLOCK`, `TMUX`, `TMUX_PANE`), emitting a composition warning in the startup banner noting that multiplexer socket access permits out-of-sandbox command execution (paralleling `docker`).

#### Layer 2: Kernel Peer-PID Verification on `api.sock`

`api.sock` (`~/.local/state/aide/ctl/<pid>/api.sock`, mode `0600`) inspects every connection's kernel-verified credentials (`LOCAL_PEERPID` on macOS, `SO_PEERCRED` on Linux):
1.  Verify peer UID == `os.Getuid()`.
2.  Walk the OS parent-PID chain from `peerPID` up to PID 1: **if `peerPID == aidePID` or `aidePID` appears anywhere in `peerPID`'s ancestor chain, reject with `403 Forbidden`.** This blocks the child agent, subagents, bash tools, and any child-spawned MCP server even under `--no-sandbox`.

#### Layer 3: Explicit Human Confirmation Proof (`stage` vs `apply`) *(Builder call)*

*   `POST /v1/stage`: Stores pending `ChangeSet` without restarting, emits OSC 7501 `state=blocked:kind=permission`, and optionally opens `aide`'s Centered Modal (`open_modal: true`).
*   `POST /v1/apply`: Validates, applies `ChangeSet`, and hot-restarts the child **without opening `aide`'s TUI** — **ONLY** when accompanied by `HMAC-SHA256(uiBridgeKey, aidePID + ":" + changeSetHash)` computed from `~/.local/state/aide/ui-bridge.key` (`0600`, inside `aide-control` read+write deny):
    1.  **Rex / Multiplexer Native UI (`--ui-bridge-stdin`):** `aide.lua` runs inside Rex's unsandboxed server Lua VM. After the user selects changes **and** clicks the explicit confirmation row in `rex.ui.pick` (a Rex GUI client prompt that terminal output cannot answer), `aide.lua` reads `~/.local/state/aide/ui-bridge.key` directly via Lua `io.open` and pipes the key into `aide session apply --ui-bridge-stdin` via `rex.exec(..., { stdin = key })`. `aide session apply` **never** reads `ui-bridge.key` automatically for non-interactive callers — preventing any stray unsandboxed process (such as a shared `1mcp` daemon that wasn't given the key or didn't prompt) from spoofing `--ui-confirmed` via flags alone.
    2.  **Interactive CLI from another terminal (`aide cap enable k8s --restart`, `aide restart`):** Verifies `os.Stdin` and `os.Stdout` are real TTYs (`term.IsTerminal`) whose controlling TTY device differs from the target session's slave PTY, prints the exact diff + resume command, prompts `Apply and restart <harness> in <cwd>? [y/N]` on `/dev/tty`, and only after reading `y` reads `ui-bridge.key` to sign `POST /v1/apply`. Non-TTY callers without `--ui-bridge-stdin` exit `78` with a hint to use `aide session stage`.

### 6. Per-Instance API & Native Multiplexer Integration (`cmd/aide/session.go`, `cmd/aide/rex.go`)

#### Instance Discovery (`~/.local/state/aide/ctl/<pid>/meta.json`)

Each running `sessionhost` writes `meta.json` (`0600`):

```json
{
  "schema_version": 1,
  "pid": 41820,
  "start_time": 1795834000,
  "aide_session_id": "550e8400-e29b-41d4-a716-446655440000",
  "socket": "/Users/you/.local/state/aide/ctl/41820/api.sock",
  "cwd": "/Users/you/source/acme/api",
  "project_root": "/Users/you/source/acme/api",
  "profile": "work",
  "harness": "claude",
  "harness_session_id": "8f2c1d4a-9b1e-4d3a-8c2f-0192837465ab",
  "tty": "/dev/ttys004",
  "panes": {
    "rex_block": "block:01a10dd6-ce31-760a-a9e5-c273c73fdd7e",
    "herdr_pane": "",
    "tmux_pane": "%3",
    "wezterm_pane": ""
  }
}
```

#### CLI Surface

```sh
# List all active aide sessions (prunes dead PIDs automatically)
aide session list [--format json]

# Inspect full live state, available capabilities, active paths, gateways & staged diff
aide session inspect [--pid N | --rex-block ID | --pane ID | --cwd DIR] [--format json]

# Stage changes (never restarts; badges tab via OSC 7501 or opens modal with --open-tui)
aide session stage [target-flags] [--with cap...] [--without cap...] \
  [--allow-read path...] [--allow-write path...] [--network mode] \
  [--gateway name] [--auto-approve=true|false] [--scope session|project|profile] \
  [--open-tui] [--format json]

# Apply changes & hot-restart without opening aide's TUI
# (Interactive TTY prompts [y/N]; multiplexer Custom UI pipes ui-bridge.key via --ui-bridge-stdin)
aide session apply [target-flags] [change-flags...] [--ui-bridge-stdin] [--format json]

# Discard staged changes
aide session discard [target-flags]

# Convenience shorthand + --restart on existing commands
aide restart [target-flags] [--with cap...]
aide cap enable <caps> [--restart]
aide cap disable <caps> [--restart]
aide sandbox allow <path> [--write] [--restart]
aide sandbox deny <path> [--restart]
aide sandbox network <mode> [--restart]
aide gateway use <name> [--restart]
```

Target resolution when no explicit `--pid` or `--rex-block`/`--pane` is given: match `project_root` of caller's `cwd`; error clearly when 0 or >1 sessions match (listing pane IDs and PIDs on ambiguity).

#### Native Rex Integration (`aide rex install` / `aide rex remove`)

`aide rex install` ensures `~/.local/state/aide/ui-bridge.key` (`0600`) exists, writes `~/.config/rex/aide.lua`, and prints (or optionally wires) `require("aide").setup()` for `~/.config/rex/init.lua`:

1.  **OSC 7577 Server-Restart Trust Rule:**
    ```lua
    rex.set("resume.trust.aide", {
      command = { "aide", "--resume", rex.match.uuid },
      flags = {
        ["--with"] = { "keep", values = 1 },
        ["--without"] = { "keep", values = 1 },
        ["--variant"] = { "keep", values = 1 },
        ["--profile"] = { "keep", values = 1 },
        ["--context"] = { "keep", values = 1 },
        ["--agent"] = { "keep", values = 1 },
        ["--credential"] = { "keep", values = 1 },
        ["--auth"] = { "keep", values = 1 },
        ["--auto-approve"] = "keep",
        ["--no-auto-approve"] = "keep",
        ["--yolo"] = "keep",
        ["--no-yolo"] = "keep",
        ["--clean-env"] = "keep",
        ["--unrestricted-network"] = "keep",
        ["-N"] = "keep",
        ["--ignore-project-config"] = "keep",
      },
    })
    ```
2.  **Native Rex Custom UI Actions (No `aide` TUI opened):**
    *   `aide_permissions` (*"Aide: Manage Capabilities…"*): Calls `rex.exec({ "aide", "session", "inspect", "--rex-block", ctx.block_id, "--format", "json" })` (falling back to `--pid` from `rex.block.call("com.superlogical.terminal", "process", { block_id = ctx.block_id })`), opens multi-select `rex.ui.pick` over capabilities (highlighting screen-detected/suggested ones), asks scope (`Session only` / `Save to .aide.yaml` / `Save to profile`), presents a `rex.ui.pick` confirmation step showing the exact diff (`"Confirm & Restart <harness> (+k8s)"`), and pipes `ui-bridge.key` via `rex.exec(..., { stdin = bridge_key })` to `aide session apply --rex-block <id> --ui-bridge-stdin ...`. `aide` hot-restarts the child directly in the pane.
    *   `aide_allow_path` (*"Aide: Allow Directory…"*): `rex.ui.input` for path → `rex.ui.pick` for `Read-only` / `Read-write` + scope + Confirm → `aide session apply --ui-bridge-stdin`.
    *   `aide_runtime` (*"Aide: Switch Gateway / Network / Auto-Approve…"*): `rex.ui.pick` over gateways, network modes, and auto-approve → Confirm → `aide session apply --ui-bridge-stdin`.
    *   `aide_restart` (*"Aide: Reload Config & Restart"*): Shows on-disk config diff via `aide session inspect` → Confirm in `rex.ui.pick` → `aide session apply --ui-bridge-stdin`.

### 7. TUI Design (`internal/tui`)

Shared BubbleTea models power two entrypoints with distinct layouts:

#### A. Mid-Session Centered Modal (`Ctrl+]` inside `sessionhost`)

*   **Smart Screen Error Banner:** On open, scans the last ~60 visible lines from `libghostty-vt` plain text for denied path patterns (`EPERM`, `EACCES`, `operation not permitted`, `Permission denied`) and runs `capability.SuggestForPath` — surfacing a 1-key (`Tab`) quick-stage banner when a capability or path matches.
*   **4 Compact Tabs:**
    1.  **Permissions & Sandbox:** Toggle capabilities + variants, cycle save scope (`Session` / `.aide.yaml` / `Profile`), add/remove `readable`/`writable`/`denied` paths (syncing `DirectoryGranter` on persistent saves), toggle default guards (e.g. `project-secrets`, `multiplexer`), switch network mode (`outbound` / `unrestricted` / `none`), edit allowed ports.
    2.  **Runtime & Route:** Toggle Auto-Approve (`--yolo`), switch LLM Gateway (`internal/gateway`), review & approve untrusted `.aide.yaml` diff (`internal/trust`), add session env vars or SOPS `store:key` secret bindings.
    3.  **Usage & Diagnostics (Zero-Restart):** Per-profile / `--all` cost & token summary (`ccusage --json` via `internal/usage`), live effective sandbox policy & scrubbed/exposed env inspector, and `d` to write a redacted `--diagnose` report on demand.
    4.  **Active Sessions:** Read-only list of running `aide` instances from `ctl/*/meta.json` showing pane IDs, harnesses, and any staged changes.
*   **Human Restart Gate Footer:** Displays staged change count; pressing `Enter` shows the exact diff + resume command and executes the validated hot restart on confirmation. `Ctrl+O` opens the full Standalone Config Dashboard if deeper editing is needed.

#### B. Standalone Config & Onboarding Dashboard (`aide ui`, `aide setup`, `aide init --ui`)

*   Full-screen multi-pane TUI launched directly from the shell (no PTY host):
    *   **Onboarding / Init Wizard** (auto-selected when no `config.yaml` exists or via `aide init --ui`): age key / YubiKey detection & creation, default harness picker, gateway preset setup + encrypted key entry, `.aide.yaml` project initialization.
    *   **Profiles & Match Rules:** Create/edit/clone profiles, match rules (`remote` / `path`), harness & isolation settings, gateway choices.
    *   **Capabilities & Sandbox:** Browse/search built-ins, author/edit custom capabilities (`extends` / `combines`), manage `never_allow` / `never_allow_env`.
    *   **Provisioning & Doctor:** Visual `aide sync` plan/apply for plugins, MCP servers, and hooks + interactive `aide doctor` findings & `--fix` actions.
    *   **Usage & Spend:** Full `ccusage` daily/session/model breakdown across profiles.

### 8. Phased Delivery Order

Implementation splits into four sequential, independently shippable epics/PRs:

1.  **Phase 1 — Build Pipeline, PTY + `libghostty-vt` Host, 12-Harness Resume, Guards & OSC 7577/7501:** Zig/`libghostty-vt` CGo + Nix + `macos-15` GoReleaser build, `sessionhost` pass-through + shadow VT, `aide --resume`, `~/.local/state/aide/sessions/<uuid>.json`, `OSC7577_TOKEN` scrubbing + child tap + outer emission, `aide-control` always-guard, and `multiplexer` default guard + `rex`/`tmux` capabilities.
2.  **Phase 2 — Per-Instance Control API & Multiplexer Integration:** `~/.local/state/aide/ctl/<pid>/{meta.json,api.sock}` with peer-PID ancestry verification + `ui-bridge.key` stdin proof, `aide session {list|inspect|stage|apply|discard}`, `--restart` flags on `cap`/`sandbox`/`gateway`, and `aide rex install` (`aide.lua` Custom UI + `resume.trust.aide`).
3.  **Phase 3 — Mid-Session Centered Modal (`Ctrl+]`):** `ModalOpen` state over dimmed `libghostty-vt` cells + `FormatterFormatVT` restore on `Esc`, smart `EPERM` banner, 4 modal tabs, and the TTY Human Restart Gate.
4.  **Phase 4 — Standalone Config & Onboarding TUI (`aide ui`):** Full-screen onboarding, profile/gateway/secret editor, custom capability builder, provisioning sync, doctor view, and usage dashboard reusing Phase 3's BubbleTea components.

### 9. What's Left to the Builder

*   Exact HTTP route shapes and JSON field names on `api.sock` (as long as `aide session --format json` and `aide.lua` carry `schema_version: 1`).
*   Exact keybindings inside individual TUI sub-widgets (`j/k`, `/` filter, form focus order) and Lipgloss color tokens (respecting `NO_COLOR` and light/dark terminal palettes).
*   Exact `SIGWINCH` debounce interval and child PTY read buffer sizing in `sessionhost`.
*   Exact Ghostty commit/tag pinned in `scripts/build-libghostty-vt.sh` and `flake.nix` (`libghostty-vt` 1.0+ ABI compatible with `go.mitchellh.com/libghostty`).
