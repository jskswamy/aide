# Profile-Scoped Harness Query, Permission Assistant, and Cross-Harness Conversation Search

*   **Author:** Krishnaswamy Subramanian
*   **Status:** Approved
*   **Date:** 2026-12-17

--------------------------------------------------------------------------------

## Overview

`aide` launches and supervises coding-agent binaries inside per-profile environments and OS sandboxes (macOS Seatbelt and Linux Landlock/seccomp/bwrap), but its terminal user interfaces—the mid-session `Ctrl+]` Quick Menu, standalone `aide config`, and `aide session` commands—currently treat every configured agent strictly as an opaque interactive terminal subprocess. Users must manually assemble sandbox rules across multiple TUI screens and have no unified way inside `aide` to recall which harness or project folder within the active profile held an earlier conversation.

This design introduces a profile-scoped harness query and conversation-discovery architecture for the five coding-agent harnesses with verified per-profile local storage isolation—Claude Code (`claude`), OpenAI Codex CLI (`codex`), Oh My Pi (`omp`), OpenCode (`opencode`), and Pi Coding Agent (`pi`)—plus **Google Antigravity CLI (`agy`) exclusively on the built-in `default` profile** (`DD-7`, which operates against native global home directories). Whenever a user asks for permission recommendations or natural-language conversation recall, `aide` runs a self-contained, OS-sandboxed read-only headless helper invocation (`ReadOnlyQuery`) for the active agent and connects it exclusively to an in-process **host-backed `aide` Model Context Protocol (MCP) server** over a private Unix domain socket relay (`aide __mcp-bridge`).

Two user-facing capabilities build on this foundation:

1.  **Conversational Sandbox Permission Assistant (`?:ask agent`):** Available in `Ctrl+]` (`1:Tools & Folders`) and `aide config` (`Tools & Integrations` and `Access & Isolation`). Users can immediately toggle deterministic zero-LLM `DetectProject` and `ObservedEPERMs` grant chips or describe their workflow in natural language. Calling `aide`'s internal MCP posture and proposal tools, the headless helper submits a typed sandbox proposal (`capabilities`, `readable`/`writable`/`deny` folder paths, `network` mode/ports, `env_allow`, and `unguard`). `aide` validates every item dynamically against policy ceilings for the chosen scope (`this session only`, `.aide.yaml` project, or `profile`), renders an interactive checklist with high-risk grants unchecked `[ ]` by default and blocked items explained inline, and routes confirmed selections into `aide`'s existing diff confirmation and save/restart pipelines.
2.  **Profile-Scoped Cross-Harness Conversation Search & Continuation (`4:Sessions` -> `History` and `aide session history`):** Users browse and filter recent conversations across all eligible harnesses and all project directories belonging to the active profile in `<50ms` offline for local file stores (with non-blocking async OpenCode SQLite hydration) via a pure-Go transcript reader (`Gear 0`), or trigger natural-language recall where the headless helper queries secret-scrubbed excerpts through `aide`'s internal MCP tools (`Gear 1`). Selecting a conversation in the current directory hot-restarts `sessionhost` into the owning harness and native session ID; selecting a conversation in another directory under the same profile exits the current `sessionhost` cleanly (preserving the original repository's `session.State`) and relaunches `Launcher.Launch` iteratively in the target directory with canonical `.aide.yaml` Trust Gate enforcement.

## Terms

*   **Profile:** A named `aide` configuration (`~/.config/aide/profiles/<name>.yaml`) binding an agent harness, encrypted SOPS/age secret store, LLM gateways, environment variables, capabilities, and sandbox policy to directory or git-remote `match:` rules.
*   **Profile-isolated vs. `default`-only harnesses:** Five harnesses isolate authentication, settings, and local conversation transcripts per named `aide` profile (`Context.SelectsConfigDir() == true`): `CLAUDE_CONFIG_DIR` (`claude`), `CODEX_HOME` (`codex`), `PI_CODING_AGENT_DIR` + `$HOME`-relative `PI_CONFIG_DIR` (`omp`), `OPENCODE_CONFIG_DIR` + `OPENCODE_DB` + `--standalone` (`opencode`), and `PI_CODING_AGENT_DIR` (`pi`). Antigravity CLI (`agy`) supports `agy acp` and local `~/.gemini/antigravity-cli` transcripts with workspace paths, but uses a single global login/directory (`ProfileEnvKey == ""`), so `agy` is enabled **only** on the built-in `default` profile and disabled on named profiles (`work`, `personal`, etc.). `aider`, `amp`, `cursor-agent`, `goose`, unmigrated `gemini` (`GEMINI_HOME` vs. `GEMINI_CLI_HOME`), and cloud-opaque `copilot` are excluded from headless query and conversation search in v1.
*   **Built-in `default` profile (`DD-7`):** `aide`'s reserved built-in profile (`profiles/default.yaml`), where `SelectsConfigDir() == false` and harnesses use native default directories (`~/.claude`—plus `~/.config/aide/claude` on Linux sandboxed `default` runs via `Context.LaunchConfigDir`—`~/.codex`, `~/.omp/agent`, `$XDG_DATA_HOME/opencode/opencode.db`, `~/.pi/agent`, and `~/.gemini/antigravity-cli`). To keep named-profile repositories out of `default` discovery, `default`-profile conversation listing resolves each workspace's git remotes in pure Go (`aidectx.FileGitRemotes`, walking ancestors and worktree `<gitdir>/commondir`) and excludes any workspace that matches a named profile's `match:` rule (`rc.Source == aidectx.SourceMatch && !config.IsDefaultProfile(rc.Name)`). (Advisory `.aide.yaml` `profile:` fields never select a profile in `aide` and are not treated as identity pins.)
*   **Helper harness selection rule:** Inside `Ctrl+]`, headless `Ask()` queries use the live supervised session's harness (`session.State.Harness`); in standalone `aide config`, pre-launch Launch HUD config (`c`), and `aide session history`, `Ask()` uses the active profile's configured agent (`Context.Agent`, resolved via `cfg.HarnessOf`). If that harness is ineligible for the active profile (e.g., `agent: agy` on `work`, or `agent: aider`), `Ask()` is disabled with an inline explanation banner while `Gear 0` conversation search and toggleable zero-LLM `DetectProject` / `ObservedEPERMs` grant chips remain active.
*   **Capabilities, `DetectProject`, guards, & custom named `sandbox: <preset>` presets:** **Capabilities** are named permission bundles (`docker`, `k8s`, `go`, `ssh`, etc.); `capability.DetectProject` scans repository markers (`go.mod`, `Dockerfile`, etc.) to suggest baseline capabilities offline, and elevated capabilities carry a `[High Access]` badge (`capability.IsHighAccess`). **Guards** (`pkg/seatbelt/guards`, queried via `guards.AllGuards()` / `guards.GuardByName()`) are modular sandbox rule sets: 9 non-disableable `always` guards (including `aide-control`, which denies agent read+write+socket access to `$XDG_STATE_HOME/aide`, `$XDG_CONFIG_HOME/aide/secrets`, and `~/.local/run/aide`, and denies agent writes to `$XDG_CONFIG_HOME/aide`, `$XDG_DATA_HOME/aide`, and `<repo>/.aide.yaml`), 4 active-by-default `default` guards (`project-secrets`, `dev-credentials`, `aide-secrets`, `multiplexer`) disableable via `unguard`, and 2 `opt-in` guards (`ssh`, `nix`). `session.CheckGuardPathWarning` warns when a proposed folder grant remains shadowed by an active guard unless unguarded. A **custom named `sandbox: <preset>`** is a shared definition in `sandbox.yaml` referenced by name on `Context.Sandbox` (`ProfileName != "" && ProfileName != "default" && ProfileName != "none" && Inline == nil && !Disabled`); mutating `sandbox.*` fields at `ScopeProfile` requires detaching/inlining that preset onto the profile (`capabilities` live directly on `Context` and do not require preset forking).
*   **Configuration scopes & 9-route `aide config` dashboard:** Permission changes target one of three scopes: `this session only` (`ScopeSession`, persisted in `~/.local/state/aide/sessions/<uuid>.json`), `.aide.yaml` (`ScopeProject`, repository-root `ProjectOverride` gated by byte-hashed `aide trust` approval under `DD-32`), or `profile` (`ScopeProfile`, written to `~/.config/aide/profiles/<name>.yaml`). `aide config` (`internal/tui/dashboard`, a 9-route `ScopeProfile` editor opened standalone, from the pre-launch HUD via `c` / `launchhud.OutcomeOpenConfig`, or embedded inside `Ctrl+]` via `O` / `modal.OutcomeOpenDashboard` -> `sessionhost.ModalOutcomeOpenDashboard`) edits `ScopeProfile` exclusively via `configStage` -> `w` Review & Save.
*   **Policy & lifecycle decisions (`DD-10`, `DD-30`, `DD-31`, `DD-32`, `DD-37`, `DD-42`, `DD-43`, `DD-44`):**
    *   `DD-10`: Decrypted secret values never touch persistent disk in plaintext; transcripts and diagnostics run pattern + exact-value redaction (`transcript.ScrubText`).
    *   `DD-30`: User-defined `never_allow` paths and `never_allow_env` variable patterns override all capability and sandbox grants.
    *   `DD-31`: Agents cannot self-escalate mid-session; sandbox policy is immutable per child generation and changes only via human-confirmed restart.
    *   `DD-32`: `.aide.yaml` overrides require explicit byte-hashed `aide trust` approval before taking effect.
    *   `DD-37`: `aide-control` always-guard and `multiplexer` default-guard isolation protecting `aide` control state, sockets, and terminal multiplexers from sandboxed children.
    *   `DD-42` / `DD-44`: Pre-launch and inspection surfaces (`status`, `doctor`, `Gear 0` listing) are offline, zero-token, and zero-decrypt by default; credentialed queries run lazily only on explicit user request, reusing `sessionSecretCache` mid-session (`0` extra YubiKey touches).
    *   `DD-43`: Tiered environment scrubbing (`sandbox.clean_env` / `envscrub`): `.aide.yaml` (`ScopeProject`) `sandbox.env_allow` cannot re-admit pinned config-dir keys, cloud credentials, multiplexer sockets, or LLM provider keys, whereas `ScopeProfile` and `ScopeSession` may re-admit cloud keys, exact-named provider keys, and non-pinned `PREFIX_*` wildcards (`envscrub.Permit` never allows wildcards to re-admit `providerSecretNames`, and pinned keys remain blocked everywhere).
*   **`sessionhost`, `sessionctl`, `CaptureDirScan`, `handoffMemory`, `OSC7577_TOKEN`, & `ValidateTimeout`:** `sessionhost` (`internal/sessionhost`) supervises the foreground interactive agent PTY, mirrors output into `shadowVT`, records `ObservedEPERMs`, discovers newly created native session files via pre/post directory snapshots (`CaptureDirScan`), retains scrubbed cross-harness context transfers in `handoffMemory` (`handoff.Build`, falling back to `shadowVT` via `VTFallback` when no transcript file exists), and hosts the 5-tab `Ctrl+]` Quick Menu. `sessionctl` (`internal/sessionctl`) provides daemonless per-PID discovery and Unix-socket control (`$XDG_STATE_HOME/aide/ctl/<pid>/{meta.json,api.sock}`). `OSC7577_TOKEN` authenticates in-band statusline escapes from the foreground child. `ValidateTimeout` is the modal's idle/validation deadline timer, paused during active prompt input, `Ask()` queries, or YubiKey unlock.
*   **`provision.DirectoryGranter` & `aide sync`:** `DirectoryGranter` (`internal/provision`, wired via `modal.Deps.ApplyDirectoryGrants` after human confirmation) registers extra folder grants in harness settings when required; `aide sync` materializes configured user MCP servers, skills, plugins, and hooks into harness config directories (all suppressed inside headless `ReadOnlyQuery` helpers).
*   **`ACP` & `MCP`:** **Agent Client Protocol (`ACP`)** is a JSON-RPC 2.0 stdio protocol used here solely for `default`-profile `agy acp` single-turn queries. **Model Context Protocol (`MCP`)** is a JSON-RPC 2.0 tool protocol supported across `claude`, `codex`, `omp`, `opencode`, `pi`, and `agy acp` (`session/new` `mcpServers`).
*   **`ReadOnlyQuery` sandbox & `<scratch>` (`hq-<pid>-<8hex>`):** A kernel-enforced OS sandbox profile (`Policy.ReadOnlyWorkspace = true`, omitting the harness's writable config/state `Descriptor.Sandbox()` module: `Policy.AgentModule = nil` for `claude`, `codex`, `omp`, `agy`, and non-managed `pi`, and a zero-write bootstrap `seatbelt.Module` for `opencode` ancestor literal probes and managed-`pi` `BootstrapPaths`). `ReadOnlyQuery` mounts `ProjectRoot` read-only (Role A) or omits it (Role B), preserves `cfg.NeverAllow` (`DD-30`), `Denied`/`DeniedExtra`, and `CustomGuards`, downgrades cache, Node-toolchain, Keychain, and git-signing guards to read-only, grants read-only access to the resolved agent binary and `aideBin` file paths, writes Darwin Seatbelt `.sb` files under `SandboxProfileBaseDir` (outside `<scratch>`), and restricts child writes solely to a private `0700` `~/.local/run/aide/hq-<pid>-<8hex>` (`<scratch>`) directory created and destroyed within a single `Ask()` call.
*   **Two-Gear search (`Gear 0` / `Gear 1`):** `Gear 0` is pure-Go local session header enumeration (`<50ms` for file-based stores, async `<= 1.5s` for OpenCode SQLite) and weighted multi-token substring filtering (`0` tokens, `0` secret decryptions). `Gear 1` is explicit user-triggered natural-language recall where a headless `Ask()` helper queries `aide`'s host-backed MCP conversation tools.

## The Problem

1.  **High cognitive overhead in permission configuration:** Today, `aide` offers static top-level marker detection (`go.mod`, `Dockerfile` in `internal/capability/detect.go`) and post-failure `EPERM` terminal scraping (`internal/tui/modal/eperm.go`). When setting up a monorepo, custom build script, container test suite, or cloud workflow before hitting errors, developers must manually translate their workflow into combinations of capabilities, `readable`/`writable`/`deny` paths, `network` modes/ports, `env_allow` keys, and `unguard` toggles across separate TUI screens (`Tools & Integrations` vs. `Access & Isolation` in `aide config`, or multi-column sub-tabs in `Ctrl+]`).
2.  **No cross-harness conversation recall within a profile:** Developers alternate among `claude`, `codex`, `omp`, `opencode`, and `pi` within the same profile (and `agy` on `default`). However, `Ctrl+]` Tab 4 (`4:Sessions` in `internal/tui/modal/tab_sessions.go`) lists only *currently running* `aide` peer processes, persisted `aide` session files (`~/.local/state/aide/sessions/`) cap at 20 entries per project without titles or search, and transcript parsers are duplicated across `internal/harness/resume.go`, `internal/handoff/extract.go`, and `internal/usage/session_meta.go`. Recalling which harness and repository held an earlier debugging thread requires hunting across native directories and SQLite databases outside `aide`.
3.  **Foreground PTY injection or unisolated helper spawning breaks safety and session state:** `aide` cannot inject hidden prompts into the foreground interactive PTY without corrupting terminal state and polluting the coding transcript. Conversely, spawning a helper directly against live writable profile directories writes stray session files that break `CaptureDirScan`, contends on OpenCode's `opencode.db` lock, executes unsandboxed user MCP servers/hooks, and exposes live transcripts or sibling-harness `auth.json` credentials to prompt injection.

## Goals

*   **Strict single-profile isolation (5 harnesses on named profiles, +`agy` on `default`):** Support `claude`, `codex`, `omp`, `opencode`, and `pi` across all profiles, plus `agy` exclusively when `config.IsDefaultProfile(activeProfile)`. Guarantee zero cross-profile conversation indexing, credential access, or LLM leakage—resolving `default`-profile workspace ownership via 3-argument `aidectx.Resolve` with pure-Go `aidectx.FileGitRemotes` (ancestor + linked-worktree `commondir` aware) so repositories matched by named profiles never appear under `default`, and disabling `agy` on named profiles.
*   **One canonical pure-Go transcript & discovery package (`internal/transcript`):** Consolidate per-harness session path resolution, `os.Root` + `O_NONBLOCK` regular-file checks, `64 KiB` head/tail header scanning (plus trailing `32 MiB` window turn extraction so `>32 MiB` transcripts remain searchable and summarize recent turns), weighted multi-token `Gear 0` substring search, compaction-aware prose turn extraction, and `ScrubText` redaction into `internal/transcript`, migrating `internal/handoff` and `internal/usage` onto it with zero CGo database dependencies and zero persistent on-disk snippet cache files.
*   **Self-contained per-`Ask()` headless queries via host-backed `aide` MCP socket:** Spawn a process-group-isolated (`-pgid`), `ReadOnlyQuery`-sandboxed helper only inside `Ask(ctx, prompt)` using a private `0700` `~/.local/run/aide/hq-<pid>-<8hex>` scratch directory (protected by `aide-control`, reusing `gateway.MaterializeHarness` + `internal/provision/mcp` for scratch configs and supporting OS-keyring OAuth logins without live transcript access), attaching `aide`'s in-process MCP server over `<scratch>/s` (`aide __mcp-bridge`) and tearing down `-pgid`, socket, and `<scratch>` before `Ask()` returns.
*   **Scope-validated conversational permission proposals (`EnvAllow` parity):** Allow Role A (`PermissionAdvisor`) helpers to inspect posture, `DetectProject` markers, `ObservedEPERMs`, and read-only workspace files and submit typed sandbox proposals (`capabilities`, folder paths, `network` mode/ports, `env_allow`, and `unguard`), alongside zero-LLM toggleable `DetectProject` + `ObservedEPERMs` grant chips. Dynamically validate every item per scope (`session`, `.aide.yaml`, `profile`) in `internal/session`, bring full `EnvAllow` (`extra_env_allow,omitempty`) parity to `ChangeSet`/`State`/launcher/doctor/CLI, keep high-risk grants unchecked `[ ]` by default, and preserve `aide config`'s 9-route `ScopeProfile` model.
*   **`<50ms` local `Gear 0` search + `Gear 1` MCP recall with clean continuation:** Render local file-backed profile conversations lazily on `History` open in `<50ms` (hydrating OpenCode sessions asynchronously in `<= 1.5s`), escalate natural-language recall queries to Role B (`ConversationRanker`) over MCP (`Gear 1`), hot-restart same-directory selections (including same-harness and OpenCode `ses_*` IDs) via `ChangeSet.ResumeTarget`, and switch cross-directory selections via `ModalOutcomeRelaunchTarget` -> `Launcher.Launch` iterative relaunch (preserving `Repo A`'s `session.State`, reusing same-profile `secretCache`, and matching `Repo B`'s existing `session.State`) or directly from `aide session history`.

## Non-Goals

*   **No `agy` on named profiles, and no `aider`, `amp`, `cursor-agent`, `goose`, `gemini`, or `copilot` in v1:** `agy` is disabled on named profiles (`work`, `personal`, etc.) because interactive `agy` uses one shared `~/.gemini/antigravity-cli` login and transcript store; the remaining harnesses lack verified per-profile isolation or local transcript readers in `aide` (`gemini` and `aider` retain their existing `handoff` turn extractors only).
*   **No non-sandbox configuration proposals in v1:** The permission assistant cannot propose or mutate `gateways`, `secrets`, `mcp_servers`, `plugins`, `hooks`, or profile `match:` rules.
*   **No cross-profile search or persistent full-text/snippet cache:** Searching across multiple profiles or writing conversation snippet caches to `$XDG_STATE_HOME` is out of scope.
*   **No embedded DuckDB, SQLite FTS, warm idle helper daemons, or foreground PTY injection:** `aide` remains a daemonless single binary compatible with static musl Linux builds (`.goreleaser.yml`) and never injects prompts into the active coding PTY or applies permissions without human confirmation (`DD-31`).
*   **No `sessionctl` RPC or `diag.Report` wire-schema expansion in v1:** Secret-redacted per-turn helper telemetry (`lastDiag *HelperDiag`) stays in `internal/agentquery` and renders in the TUI `d:details` error drawer without widening external control-socket or diagnostic report schemas.

## Open Questions

*   None. All scope, harness-matrix, pure-Go storage, MCP-bridge, air-gap consent, and continuation-routing decisions are resolved.

## Critical User Journeys (CUJs)

### CUJ 1: Ask the agent for sandbox permissions mid-session (`Ctrl+]`) and hot-restart

*   **Given**: An active supervised `aide` session running `claude` under the `work` profile in `~/work/billing-api`, where a test run just hit an `EPERM` socket denial on Docker and the repo uses local Postgres on port `5432`.
*   **When**: The user presses `Ctrl+]`, presses `?` (`?:ask agent`) inside `1:Tools & Folders`, sees prefilled toggleable chips for `go` (`go.mod`) and `docker` (`ObservedEPERM`), enters *"I need to run Go integration tests with Docker containers and local Postgres on 5432"*, reviews the returned checklist, checks `[x]` on `docker` and port `5432`, cycles scope (`s`) to `.aide.yaml`, and confirms save & restart.
*   **Then**: Inside `Ask()`, `aide` creates `~/.local/run/aide/hq-<pid>-<8hex>`, materializes `<scratch>/mcp.json` via `mcp.NewJSONFlat()` and active gateway credentials from `sessionSecretCache` (`0` extra YubiKey touches), binds `<scratch>/s`, and runs one-shot `claude -p --restricted --disable-slash-commands --no-session-persistence --strict-mcp-config` inside a `ReadOnlyQuery` sandbox (`ProjectRoot` read-only). `claude` calls `get_aide_posture` and `propose_sandbox_permissions`. `Ask()` reaps `-pgid` and deletes `<scratch>` before returning. The TUI renders `go` (`[x]`) and `docker` + port `5432` (`[ ]` `[High Access]` until toggled by the user). On confirmation, `aide` writes `.aide.yaml` (recording trust for the user-authored write), applies post-confirmation `DirectoryGrantIntent`s if any, hot-restarts `claude` in a fresh sandbox, and resumes the active `claude` coding session ID untouched.

### CUJ 2: Stage profile permissions via the assistant in standalone `aide config`

*   **Given**: The user runs `aide config` outside any active coding session; the selected `work` profile uses `opencode` backed by a YubiKey-protected age secret store and defines `never_allow: ["~/.aws/credentials"]`.
*   **When**: On `Tools & Integrations` (or `Access & Isolation`), the user presses `?` (`?:ask agent`), asks *"What permissions do I need for Terraform and AWS staging deploys?"*, unlocks the YubiKey via `yubikey.Modal`, toggles desired non-blocked items (`ScopeProfile`), and saves via the `w` Review & Save modal.
*   **Then**: `aide` materializes `<scratch>/opencode/opencode.jsonc` (`providers.aide-<gw>` via `gateway.MaterializeHarness`, `mcp.aide` with `environment.AIDE_MCP_BRIDGE_TOKEN` via `mcp.NewOpenCodeJSON()`, and disabled `bash`/`write`/`edit`/`patch`/`webfetch` tools) and runs one-shot `opencode run --standalone --format json` against `<scratch>/opencode.db` and `<scratch>/xdg-{data,state,cache}` inside `ReadOnlyQuery`. `~/.aws/credentials` renders non-selectable (`blocked by never_allow`), `[High Access]` items start unchecked `[ ]`, and confirmed selections stage into `dashboard.configStage` (prompting to fork/inline if `work` referenced a custom named `sandbox: <preset>`) and save through `reviewModal` into `~/.config/aide/profiles/work.yaml` while preserving `aide config`'s 9-route layout across standalone, Launch HUD (`c`), and embedded (`O`) entrypoints.

### CUJ 3: Find and resume a conversation across or within harnesses in the current repository

*   **Given**: An active `aide` session running `pi` under the `work` profile in `~/work/checkout`; three days ago the user debugged an idempotency race in `~/work/checkout` using `omp` (or an earlier `pi` session).
*   **When**: The user presses `Ctrl+]` -> `4:Sessions`, switches from `[Active]` to `[History]` via `]`, sees local file-backed `work`-profile conversations loaded lazily in `<50ms` (`Gear 0`, with `opencode` rows streaming in asynchronously), submits `?` *"where did we debug the idempotency key race?"* (`Gear 1`), selects the top-ranked `omp` match in `~/work/checkout`, and confirms.
*   **Then**: During `Gear 1`, one-shot `pi -p --mode json --no-session --tools "mcp__aide__*"` runs in Role B (`ProjectRoot == ""`, zero built-in file tools) and calls `search_conversations`, `get_conversation_turns`, and `select_conversations` over `<scratch>/s` (receiving only `transcript.ScrubText`-redacted prose excerpts). On confirming the same-directory conversation, `ChangeSet.ResumeTarget{Harness: "omp", HarnessSessionID: "<id>"}` validates `<id>` via `harness.IsValidSessionToken`, sets `next.Agent = "omp"`, `next.Harness = "omp"`, and `next.HarnessSessionID = "<id>"`, unlinks `$AIDE_RUNTIME_DIR/session_id`, clears `handoffMemory`, stops `pi` cleanly so it remains resumable later, and hot-restarts `sessionhost` into `omp --resume=<id>` in `~/work/checkout`.

### CUJ 4: Continue a conversation from another repository in the same profile via iterative relaunch

*   **Given**: An active `aide` session running `claude` under `work` in `~/work/frontend` (with `this session only` grants saved in `~/work/frontend`'s `session.State`), while a past `codex` conversation in `~/work/auth-service` (also matched to `work`, with an unapproved `.aide.yaml` and a previously saved `~/work/auth-service` `session.State`) holds the token-refresh investigation.
*   **When**: From `Ctrl+]` -> `4:Sessions` -> `History` (or standalone `aide session history --profile work`), the user selects the `codex` conversation in `~/work/auth-service`, confirms the directory-switch modal (`~/work/frontend` -> `~/work/auth-service`), and responds to `~/work/auth-service`'s `.aide.yaml` Trust Gate prompt.
*   **Then**: Pre-flight verifies `~/work/auth-service` exists on disk, resolves to `work`, and has no live `sessionctl` collision on `<target-id>`. `sessionhost` stops the `claude` child cleanly—leaving `~/work/frontend`'s `session.State` untouched on disk so `aide --resume` in `~/work/frontend` still works—and returns `*sessionhost.RelaunchTargetError` to `Launcher.Launch`. `Launcher.Launch`'s iterative relaunch loop cleans up `~/work/frontend`'s runtime handles, preserves the already-unlocked `work` `secretCache` (`0` extra YubiKey touches), clears `~/work/frontend` CLI overrides, `os.Chdir`s to `~/work/auth-service`, runs canonical `applyTrustGate` (`DD-32`), matches `~/work/auth-service`'s existing `session.State` via `ResolveResumeForHarness`, builds a fresh `~/work/auth-service` sandbox, and launches `codex resume <target-id>` (displaying a notice that exiting `aide` returns the parent shell to `~/work/frontend`).

### CUJ 5: Air-gapped (`network.mode: none`), offline, or named-profile `agy` fallback without TUI lockout

*   **Given**: Either (a) a named profile (`work`) configures `agent: agy`, or (b) the effective sandbox policy sets `network.mode: none` (air-gapped repo).
*   **When**: The user opens `Ctrl+]` -> `4:Sessions` -> `History` or `1:Tools & Folders` (`?:ask agent`).
*   **Then**: Under `work` with `agent: agy`, `Gear 0` conversation search across `work`'s 5 isolated harnesses and directly toggleable `DetectProject` + `ObservedEPERMs` grant chips render in `<50ms` (allowing zero-LLM permission staging), while `Ask()` shows an inline disabled banner (`agy uses a global store and is supported on the default profile only`). Under `network.mode: none` with an eligible harness, macOS Seatbelt permits loopback gateways via a `localhost:<gatewayPort>` rule with kernel-enforced `0` external egress, whereas remote gateways (and Linux `network.mode: none` queries) prompt for explicit one-key user consent (`Allow one-shot outbound query to <host>:<port>? [y/N]`) before any network socket opens; declining keeps offline `Gear 0` and toggleable deterministic chips responsive.

--------------------------------------------------------------------------------

## Technical Plan (Architecture)

### 1. Grounded Codebase Evidence & 4-Package Layering

*   **Analyzed Repository & Revision:** `github.com/jskswamy/aide` (`main` @ `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47`; `codebase-memory-mcp` index refreshed at `98f1e087cd6a208ab2edce5669370a1d902aab33` + direct source verification at `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47`).
*   **Existing Seams Reused:**
    *   `internal/harness` (`harness.go`, `resume.go`) & `internal/config/profile_dirs.go`: descriptor registry, `Descriptor.ApplyChoice`, `IsValidSessionToken`, `Context.SelectsConfigDir()`, `Context.LaunchConfigDir(h, homeDir, nil)`, per-harness session directories, and `ResumeIDArgs`.
    *   `internal/gateway` (`writers.go`) & `internal/provision/mcp` (`jsonflat.go`, `codextoml.go`, `opencodejson.go`): format-exact gateway provider writers (`gateway.MaterializeHarness`) and MCP server writers (`NewJSONFlat`, `NewCodexTOML`, `NewOpenCodeJSON`).
    *   `internal/handoff` (`extract.go`, `scrub.go`) & `internal/usage` (`session_meta.go`, `proc_unix.go`): `os.OpenRoot` + `O_NONBLOCK` regular-file readers, compaction-aware prose parsers, ANSI/control sanitizers, and `ScrubText` credential redaction.
    *   `internal/context` (`Resolve`, `git.go`) & `github.com/go-git/go-git/v5/plumbing/format/config`: 3-argument profile resolution (`Resolve(cfg, cwd, remotes)`) extended with pure-Go `FileGitRemotes` (`0` `git` subprocesses).
    *   `internal/session`, `internal/sessionctl`, `internal/sessionhost`, `internal/launcher`: `ChangeSet` validation/hashing (`changeset-v1`), `NewControlPlaneChecker`, `CheckGuardPathWarning`, `guards.AllGuards()` / `guards.GuardByName()`, `ValidateSocketPath`, `PeerCredFromConn`, `IsDescendantOrSelf`, `Discover`, `ObservedEPERMs`, `sessionSecretCache`, `applyTrustGate`, `launchhud.OutcomeOpenConfig`, and `modal.Deps.ApplyDirectoryGrants`.
    *   `internal/tui`, `internal/tui/modal`, `internal/tui/dashboard`: Option B zero-background palette, `FilterList`, `Banner`, `MiddleEllipsizePath`, `RenderSectionPills`, `yubikey.Modal`, `modal.DraftState` + `BuildChangeDiff` (`resume_preview.go`), and `dashboard.configStage` + `reviewModal`.

To keep package boundaries shallow and avoid circular imports, new code adds **4 focused packages** (`internal/transcript`, `internal/agentquery`, `internal/tui/permchat`, `internal/tui/convsearch`) while extending `internal/context` and `internal/session`:

```mermaid
flowchart TD
    CMD["cmd/aide (mcp_bridge.go, config.go, session.go, session_confirm.go, hook.go)"] --> LAUNCHER["internal/launcher (ReadOnlySpawner, RelaunchTarget, Runners)"]
    CMD --> AGENTQUERY["internal/agentquery (Per-Ask Broker & Host MCP Server)"]
    CMD --> CONVSEARCH["internal/tui/convsearch"]
    LAUNCHER --> TUI_HOSTS["internal/tui/modal & internal/tui/dashboard"]
    TUI_HOSTS --> PERMCHAT["internal/tui/permchat"]
    TUI_HOSTS --> CONVSEARCH
    PERMCHAT --> AGENTQUERY
    CONVSEARCH --> AGENTQUERY
    PERMCHAT --> SESSION["internal/session (ChangeSet, State, Resume, Proposal Validator)"]
    CONVSEARCH --> TRANSCRIPT["internal/transcript (Safe Readers, ScrubText, Profile Gear 0 Search)"]
    AGENTQUERY --> SESSION
    AGENTQUERY --> TRANSCRIPT
    TRANSCRIPT --> HARNESS["internal/harness, internal/config, internal/context (FileGitRemotes)"]
```

| Package | Responsibility & Dependency Rule |
| :--- | :--- |
| `internal/transcript` *(new)* | Consolidates safe `os.Root` + `O_NONBLOCK` regular-file readers (`open_unix.go` / `open_other.go`), ANSI/control sanitization, `ScrubText` pattern + exact secret redaction, bounded `64 KiB` head/tail session header scanning (without `32 MiB` whole-file rejection), trailing `32 MiB` window compaction-aware prose extraction (`claude`, `codex`, `omp`, `opencode`, `pi`, `agy`, plus `gemini`/`aider` compatibility for `handoff`), async OpenCode session listing, `default`-profile `aidectx.Resolve` + `aidectx.FileGitRemotes` workspace filtering, and `<50ms` weighted multi-token `Gear 0` substring search. `internal/handoff` and `internal/usage` delegate to `internal/transcript` (deleting duplicate `internal/handoff/open_{unix,other}.go`). |
| `internal/session` *(extended: `proposal.go`, `resume.go`)* | Pure domain validation alongside `ChangeSet` and `State`. Defines `SandboxProposal` and `ValidateProposal(proposal, scope, cfg, profileName, pathVars, opts)` against `guards.AllGuards()` / `guards.GuardByName()`, `NewControlPlaneChecker`, `CheckGuardPathWarning`, `DD-30`, `DD-43` (`envscrub.ValidateEnvAllowPattern`), custom named `sandbox: <preset>` fork handling (`opts.AllowPresetFork`), and `capability.IsHighAccess`, plus `ResolveResumeForHarness`. |
| `internal/agentquery` *(new)* | Owns `Session` (6-turn `<= 32 KiB` in-memory dialogue history + redacted `lastDiag *HelperDiag`) and self-contained `Ask(ctx, prompt)`: creates `0700` `~/.local/run/aide/hq-<pid>-<8hex>`, opens `<scratch>/s` MCP listener, invokes injected `ReadOnlySpawner`, runs one-shot CLI or single-turn `agy acp`, enforces `<= 6` tool calls and `30s` deadline, and `defer`s `-pgid` `SIGTERM`->`500ms`->`SIGKILL` + `<scratch>` deletion inside `Ask()`. |
| `internal/tui/permchat` & `internal/tui/convsearch` *(new)* | Shared BubbleTea sub-models built on `tui.FilterList`, `tui.Banner`, and `tui.MiddleEllipsizePath`, tested across `40×12`, `80×24`, `120×34`, `180×45`, and `NO_COLOR=1`. `permchat` embeds in `modal` (`1:Tools & Folders`) and `dashboard` (`Tools & Integrations`, `Access & Isolation`); `convsearch` embeds lazily in `modal` (`4:Sessions` -> `History`) and standalone `aide session history`. |

### 2. Per-Harness Eligibility, Storage, `<scratch>` Materialization, and Per-`Ask()` Transport Matrix

A harness `d` is eligible when `d.EligibleForProfile(profileName)` holds (`claude`, `codex`, `omp`, `opencode`, `pi` on all profiles; `agy` only when `config.IsDefaultProfile(profileName)`). Store paths resolve via `ctx.LaunchConfigDir(h, homeDir, nil)` (refusing unisolated fallback whenever `ctx.SelectsConfigDir()` is `true`; on Linux `default`, scanning both `~/.config/aide/claude` and `~/.claude` deduplicated by session ID). `NewReadOnlySpawner` reuses `gateway.MaterializeHarness` (passing a synthetic scratch `config.Context` with `Name: ""`, `Profile: "hq"`, `ConfigDirs: map[string]string{harnessName: scratchHarnessDir}`, and `OPENCODE_CONFIG` omitted so `ApplyDefaultProfileDir` never strips overrides on `"default"`) + `Descriptor.ApplyChoice` for active gateway providers and `internal/provision/mcp` (`NewJSONFlat`, `NewCodexTOML`, `NewOpenCodeJSON`) for `aide`'s MCP server entry (`AIDE_MCP_BRIDGE_TOKEN` in `env`).

| Harness | Profile Scope | Local Store & Metadata/Turn Reader (`internal/transcript`) | `<scratch>` Auth / Gateway / MCP Setup & Per-`Ask()` CLI Invocation (`internal/agentquery`) | Native Resume Args (`ResumeIDArgs`) |
| :--- | :--- | :--- | :--- | :--- |
| `claude` | All profiles | `<LaunchConfigDir>/projects/`: `sessions-index.json` fast pass + `<id>.jsonl` `64 KiB` head/tail header & trailing `32 MiB` prose reader | `<scratch>/mcp.json` via `mcp.NewJSONFlat()`. Gateway/env-key active or `.credentials.json` on disk: `CLAUDE_CONFIG_DIR=<scratch>/claude` (`gateway.MaterializeHarness` or `0600`-copied `.credentials.json`); macOS Keychain OAuth login (no `.credentials.json`, empirically verified with `0` Keychain popups and `0` writes outside `<scratch>`): keep `CLAUDE_CONFIG_DIR` (`<LaunchConfigDir>` on named profiles, unset on macOS `default`) read-only with `projects/`, `skills/`, `plugins/` in `ExtraDenied`. Runs **`claude -p --restricted --disable-slash-commands --no-session-persistence --strict-mcp-config --mcp-config <scratch>/mcp.json --tools <role-tools> --allowedTools <role-allow> --output-format json`** (`Role A`: `--tools "Read,Glob,Grep"`, `--allowedTools "Read,Glob,Grep,mcp__aide__get_aide_posture,mcp__aide__propose_sandbox_permissions"`; `Role B`: `--tools ""`, `--allowedTools "mcp__aide__search_conversations,mcp__aide__get_conversation_turns,mcp__aide__select_conversations"`) | `--resume <id>` |
| `codex` | All profiles | `<CODEX_HOME>/sessions/`: date-sharded `.jsonl` `64 KiB` head/tail header & trailing `32 MiB` prose reader | Gateway active or `auth.json` on disk: `CODEX_HOME=<scratch>/codex` (`gateway.MaterializeHarness` + `mcp.NewCodexTOML()` + `ApplyChoice`, `0600`-copied `auth.json`); OS keyring login (`gateway_choice == "none"`, no `auth.json`, empirically verified with `0` Keychain popups): keep `CODEX_HOME=<LaunchConfigDir>` read-only (`sessions/`, `archived_sessions/` in `ExtraDenied`) with `CODEX_SQLITE_HOME=<scratch>/codex-sqlite` and `-c 'mcp_servers={aide={...}}'` + `-c cli_auth_credentials_store="auto"`. Runs **`codex exec --ephemeral --skip-git-repo-check --ignore-user-config --ignore-rules --json -c approval_policy="never"`** with closed `stdin` (omitting `--sandbox` inside `aide`'s outer OS sandbox; adding `--sandbox read-only` only under `--no-sandbox`; adding `-c features.shell_tool=false` in `Role B`) | `resume <id>` |
| `omp` | All profiles | `<OMP_AGENT_DIR>/sessions/--<encoded-cwd>--/*.jsonl` | `PI_CODING_AGENT_DIR=<scratch>/omp/agent` + `$HOME`-relative `PI_CONFIG_DIR=.local/run/aide/hq-<pid>-<8hex>/omp` (`ompProfileConfigRoot`), `~/.omp/natives` in `ExtraReadable`. Gateway written to `<scratch>/omp/agent/models.yml` (`gateway.MaterializeHarness` + `ApplyChoice`); MCP written to `<scratch>/omp/agent/mcp.json` (`mcp.NewJSONFlat()`); native login (`gateway_choice == "none"`) `0600`-copies `agent.db` (and optional `.env`/`auth-broker.token`). Runs **`omp -p --mode=json --auto-approve --no-session --no-extensions --no-skills --no-rules --no-context-files --no-lsp --only-mcp=aide --tools=<role-tools>`** (`Role A`: `--tools=read,grep,glob`; `Role B`: `--tools=""`) | `--resume=<id>` |
| `opencode` | All profiles | Named profiles: `OPENCODE_DB=<LaunchConfigDir>/opencode.db`; `default`: `OPENCODE_DB` unset (`$XDG_DATA_HOME/opencode/opencode.db`). Async `opencode session list --standalone --format json` (`<= 1.5s`); turns via `opencode session export --standalone --sanitize <id>` | `OPENCODE_CONFIG_DIR=<scratch>/opencode` + `OPENCODE_DB=<scratch>/opencode.db` + `XDG_{DATA,STATE,CACHE}_HOME=<scratch>/xdg-{data,state,cache}` (symlinking read-only `~/.cache/opencode/{node_modules,package.json,bun.lock*}` into `<scratch>/xdg-cache/opencode/` to avoid cold npm installs, `~/.cache/opencode` in `ExtraReadable`, `Policy.AgentModule = modules.OpenCodeProbedOnlyModule(scratchDir)`), `cmd.Dir = scratchDir` (passing `ProjectRoot` explicitly in Role A context so untrusted repo `opencode.jsonc`/`.opencode` plugins never auto-load). `<scratch>/opencode/opencode.jsonc` writes v2 plural `providers.aide-<gw>` (`gateway.MaterializeHarness` + `OPENCODE_CONFIG_CONTENT` via `ApplyChoice`), `mcp.aide` (`mcp.NewOpenCodeJSON()`), and `tools` (`Role A` disables `bash`/`write`/`edit`/`patch`/`webfetch`; `Role B` also disables `read`/`glob`/`grep`/`list`). Native login (`gateway_choice == "none"`) seeds `<scratch>/xdg-data/opencode/auth.json` (`0600`) via `opencode auth export --standalone` (or `0600`-copied `auth.json`). Runs **`opencode run --standalone --auto --format json`** | `--standalone --session <id>` |
| `pi` | All profiles | `<PI_AGENT_DIR>/sessions/--<encoded-cwd>--/*.jsonl` | `PI_CODING_AGENT_DIR=<scratch>/pi-agent` (`gateway.MaterializeHarness` -> `models.json` + `ApplyChoice`, `mcp.NewJSONFlat()` -> `mcp.json` with **`"exposure": "direct"`** on `mcpServers.aide` because Pi defaults MCP servers to `codemode`, hook/extension-stripped `settings.json`, `0600`-copied `auth.json` when `gateway_choice == "none"`), plus a zero-write managed-Pi bootstrap `seatbelt.Module` when `piinstall.Discover` is non-nil (providing `installation.Root` + `installation.Readable` read-only grants, ancestor `file-read-metadata` literals, and `BootstrapPaths()` for `bwrap`). Runs **`pi -p --mode json --no-session --no-skills --no-prompt-templates --tools <role-tools>`** (omitting `--no-extensions` because it disables Pi's built-in MCP client while `<scratch>/pi-agent` already has zero user extensions; `Role A`: `--tools "read,grep,find,ls"`; `Role B`: `--tools "mcp__aide__*"`) | `--session <id>` |
| `agy` | `default` only | `~/.gemini/antigravity-cli/history.jsonl` + `brain/<uuid>/.system_generated/logs/transcript.jsonl` | Keeps real `HOME` intact (native macOS Keychain with `0` symlinks) and passes **`--gemini-dir <scratch>/gemini`** (`0600`-copying only `agy` auth state files `jetski_state.pbtxt`, `installation_id`, `oauth_creds.json`, `google_accounts.json` into `<scratch>/gemini/antigravity-cli/`, while denying `~/.gemini/antigravity-cli/brain` and `history.jsonl` in `ExtraDenied` so all `brain/` and DB writes vanish on `Ask()` cleanup). Runs single-turn **`agy acp --gemini-dir <scratch>/gemini --dangerously-skip-permissions --include-default-customizations=false --cli_log_file <scratch>/acp.log`** passing `aide __mcp-bridge` (with `env` `AIDE_MCP_BRIDGE_TOKEN`) in ACP `session/new` `mcpServers` | `--conversation <id>` |

**Self-Contained Multi-Turn Continuity:** `agentquery.Session` holds a bounded in-memory turn slice (max `6` user/assistant exchanges, `<= 32 KiB`). Because every `Ask(ctx, prompt)` spawns and reaps a fresh one-shot process (including single-turn `agy acp`), turns `2..N` prepend prior user/assistant exchanges from host memory into the prompt envelope. Zero helper processes stay alive between prompts, and zero helper session files persist on disk.

**`agy acp` Client Callback Lockdown:** For `default`-only `agy acp`, `aide`'s ACP client advertises `fs.writeTextFile: false` and `terminal: false`, rejects `fs/write_text_file` and `terminal/*` requests with JSON-RPC `-32601 Method not found`, rejects `fs/read_text_file` outside `ProjectRoot` (and unconditionally in Role B), and approves `session/request_permission` strictly for `aide` MCP tools and read-only workspace reads.

### 3. Host-Backed Ephemeral `aide` MCP Server & `<scratch>/s` Socket Relay

```mermaid
sequenceDiagram
    participant User as "Developer (TUI)"
    participant Host as "Host aide Process (In-Process MCP Server)"
    participant Helper as "Headless Helper Child (ReadOnlyQuery Sandbox)"
    participant Bridge as "aide __mcp-bridge (stdio child of Helper)"

    User->>Host: Submit prompt ("What permissions..." or "Where did we debug...")
    Host->>Host: Create 0700 ~/.local/run/aide/hq-{pid}-{8hex}, materialize scratch config, bind {scratch}/s + mint token
    Host->>Helper: Spawn headless harness (-pgid, ReadOnlyQuery sandbox, RemapArgvFDs)
    Helper->>Bridge: Spawn stdio MCP server ("aide __mcp-bridge --socket {scratch}/s")
    Bridge->>Host: Connect {scratch}/s + send AIDE_MCP_BRIDGE_TOKEN (verified with PeerCredFromConn UID + IsDescendantOrSelf)
    Helper->>Bridge: MCP tool call (JSON-RPC 2.0 over stdio)
    Bridge->>Host: Forward JSON-RPC over {scratch}/s
    Host->>Host: Run Go handler (transcript FilterSessions/ExtractTurns or session.ValidateProposal)
    Host-->>Bridge: Scrubbed / validated JSON-RPC result (<= 32 KiB)
    Bridge-->>Helper: MCP tool result
    Helper-->>Host: Final turn response (+ recorded proposal or selected conversation IDs)
    Host->>Host: defer inside Ask(): SIGTERM -> 500ms -> SIGKILL (-pgid), close {scratch}/s, remove {scratch}
    Host-->>User: Render interactive checklist or ranked conversation matches
```

1.  **Private `<scratch>` Location, `aide-control` Protection, & Socket Authentication:**
    *   `guard_system_runtime.go` grants all same-UID sandboxed agents read+write access to `/tmp` and `/var/folders`, while `aide-control` denies sockets under `$XDG_STATE_HOME/aide`. Therefore `<scratch>` is created at **`~/.local/run/aide/hq-<pid>-<8hex>`** (`0700`, parent canonicalized via `filepath.EvalSymlinks` and verified non-symlink owner-only; stale `hq-<dead-pid>-*` directories reaped by `launcher.CleanStale`).
    *   `~/.local/run/aide` is added unconditionally to `session.NewControlPlaneChecker` (`rwProtected`) and `AideControlGuard` (`guard_aide_control.go`), blocking read, write, and Unix-socket access by all normal coding sessions across every profile. During a `ReadOnlyQuery` spawn (`ctx.ScratchDir != ""`), `AideControlGuard` exempts only that helper's own `ctx.ScratchDir` plus `(literal "<runDir>")` `file-read-data` directory visibility (keeping `file-write*`, sockets, and all sibling `hq-*` subpaths denied across Seatbelt and Linux, so OpenCode's ancestor probe on `cmd.Dir = scratchDir` cannot list or read sibling `hq-*` directories).
    *   The Unix socket binds at **`<scratch>/s`** (~52 bytes for typical `$HOME`, validated upfront via `sessionctl.ValidateSocketPath` against Darwin's 103-byte / Linux's 107-byte `sun_path` limit; if validation fails, `<scratch>` is removed immediately). The listener is bound before `cmd.Start()` and begins accepting connections immediately after `cmd.Start()` records `helperPID > 0`.
    *   `aide __mcp-bridge --socket <scratch>/s` verifies `<scratch>/s` via `os.Lstat` (`ModeSocket`) and presents `AIDE_MCP_BRIDGE_TOKEN`; the host listener verifies `sessionctl.PeerCredFromConn` same-UID, fail-closed allow-polarity `sessionctl.IsDescendantOrSelf(peerCred.PID, helperPID, sessionctl.ParentPID)` (returning `false` whenever `peerCred.PID <= 0`, `helperPID <= 0`, `ParentPID` errors, cycles, or depth overflows; evaluated when `peerCred.PID > 0`, i.e., Linux `SO_PEERCRED` and Darwin `LOCAL_PEERPID`), and constant-time 256-bit token equality.
2.  **Hard Role Separation (Two Disjoint MCP Toolsets):**
    *   **Role A (`PermissionAdvisor` — `ProjectRoot` mounted read-only; built-in read/grep/glob tools + 2 MCP tools enabled):**
        *   `get_aide_posture() -> PostureSnapshot`: Returns active profile name, harness, `ProjectRoot`, effective capabilities, unguardable active `default`/`opt-in` guards, network mode/ports, `DetectProject` matched markers, current-session `ObservedEPERMs`, and the catalog of non-retired capabilities and unguardable guards (`never_allow` and `never_allow_env` raw patterns are **omitted** so private local paths are never transmitted to external LLM APIs).
        *   `propose_sandbox_permissions(proposal) -> ProposalValidationResult`: Accepts `{summary, capabilities, readable, writable, deny, network_mode, allow_ports, env_allow, unguard, out_of_scope_notes}`, runs `session.ValidateProposal` across eligible scopes in Go, stores the validated struct in host memory, and returns per-item `ProposalItemStatus` (`"selectable_checked"`, `"selectable_unchecked"`, `"blocked"`) plus `block_reason` (`"unknown_capability"`, `"unknown_guard"`, `"always_guard"`, `"never_allow"`, `"aide_control"`, `"dd43_scope"`, `"preset_fork_required"`) so the model can self-correct unknown capability or guard names within its turn (any uncorrected items remain `"blocked"` and non-selectable in the TUI).
    *   **Role B (`ConversationRanker` — `ProjectRoot == ""`; zero built-in filesystem tools; 3 MCP tools enabled):**
        *   `search_conversations(query, harness?, project_filter?, limit?) -> []ConversationHit`: Filters the active profile's in-memory `[]transcript.SessionEntry` via `transcript.FilterSessions` (`limit <= 25`, payload `<= 32 KiB`), dynamically scrubbing titles, workspace paths, and matched snippets with `transcript.ScrubText(..., liveSecrets)`.
        *   `get_conversation_turns(harness, session_id, max_turns?) -> []ScrubbedTurn`: Extracts up to `max_turns` (default `12`, max `30`, payload `<= 32 KiB`) compaction-aware user/assistant prose turns from the trailing `32 MiB` window via `transcript.ExtractTurns` (omitting `tool_result`, thinking blocks, and images, and dynamically redacting against credential regexes and live `sessionSecretCache` values).
        *   `select_conversations(matches: [{harness, session_id, reason}]) -> Ack`: Records the agent's ranked conversation IDs and 1-line reasons in host memory for deterministic TUI highlighting.

### 4. `ReadOnlyQuery` Sandbox Policy, Air-Gap Consent, and Credential Lifecycle

*   **Clean Kernel-Enforced `ReadOnlyQuery` Policy (`pkg/seatbelt`, `internal/sandbox`, `internal/launcher`):**
    *   Starts from a clean `guards.DefaultGuardNames()` baseline (`Policy.CustomGuards = guards.CustomGuardConfigs()`, preserving effective `Denied`/`DeniedExtra` and `applyNeverAllowToPolicy(&policy, cfg.NeverAllow, homeDir, projectRoot, "")` per `DD-30`, while ignoring active session capabilities, `unguard` exceptions, `AllowedMultiplexers`, and capability `ExtraAllow`/`ExtraWritable`): `Policy.ReadOnlyWorkspace = true`, `Policy.ScratchDir = scratchDir`, `Policy.RuntimeDir = ""`, `Policy.TempDir = filepath.Join(scratchDir, "tmp")`, `Policy.ExtraWritable = []string{scratchDir}`, and `Policy.AllowUnixSockets = []string{sockPath}` (expanded with symlink-safe `pathVariants`). `Policy.AgentModule` is `nil` by default (never mounting writable `Descriptor.Sandbox()` modules), except for `modules.OpenCodeProbedOnlyModule(scratchDir)` on `opencode` and a zero-write managed-Pi bootstrap `seatbelt.Module` when `piinstall.Discover` is non-nil. On macOS, `Sandbox.Apply` writes its ephemeral `sandbox-*.sb` profile under an `aide-control`-protected `SandboxProfileBaseDir(homeDir)` subdir (`$XDG_STATE_HOME/aide/runtime/hq-sb-<pid>-<8hex>`, removed on `Ask()` exit)—never inside `<scratch>`—so the helper cannot read `never_allow` literals from `.sb` files.
    *   **Binary & Runtime Read-Only Grants & Linux `RemapArgvFDs`:** `NewReadOnlySpawner` adds only the resolved executable files and their `EvalSymlinks` file targets (`[agentBin, resolvedAgentBin, aideBin, resolvedAideBin]`, never broad parent directories like `filepath.Dir(bin)`) to `Policy.ExtraReadable` (covering macOS Seatbelt `file-read*`, Linux `bwrap` `--ro-bind-try`, and Linux Landlock `RunSandboxApply` `execPaths` even when `AllowSubprocess == true`), plus harness-specific read-only runtime trees (`~/.local/share/claude`, `~/.omp/natives`, `~/.cache/opencode`, and the zero-write managed-Pi bootstrap `seatbelt.Module`). Before `cmd.Start()`, the spawner calls `cmd.Args = sandbox.RemapArgvFDs(cmd.Args, applyRes.ExtraFiles)` and closes `applyRes.Close()` immediately after `cmd.Start()` (and on pre-start error, matching `sessionhost/host.go`) so Linux Landlock `--policy-fd` memfds never fail with `EBADF` or leak in the host TUI.
    *   **Read-Only Guard Downgrades (`ctx.ReadOnlyWorkspace == true`):**
        *   `FilesystemGuard` emits `(allow file-read* ...)` for non-empty `ctx.ProjectRoot` (and `ctx.MainWorktree`) instead of `writable`, and downgrades `~/.cache` and `~/Library/Caches` to `(allow file-read* ...)`.
        *   `NodeToolchainGuard` downgrades `~/.nvm`, `~/.fnm`, npm/pnpm/yarn/corepack/cache trees to `(allow file-read* ...)` and `result.Readable` (instead of `file-write*` / `result.Writable`) and omits `~/.npmrc`, `~/.yarnrc`, and `~/.yarnrc.yml`.
        *   `KeychainGuard` omits `(allow file-write* (subpath ".../Library/Keychains"))` while preserving Keychain read and Security Mach lookups.
        *   `GitIntegrationGuard` omits `~/.gnupg` and `~/.ssh/known_hosts` write grants.
        *   `NetworkGuard` emits `(allow network-outbound (remote unix-socket (path-literal "<sockPath>")))` for `ctx.AllowUnixSockets` across `"none"` and `"outbound"` (even when `AllowPorts` is non-empty).
    *   **Workload Ports, Linux Landlock ABI 1–3 Compatibility, & Air-Gap (`network.mode: none`) Policy:**
        *   `ReadOnlyQuery` clears workload `AllowPorts`/`DenyPorts` so service allowlists (e.g., `[5432]`) do not block LLM traffic.
        *   Under `network.mode: outbound` or `unrestricted` (or after user consent under `network.mode: none`), `NewReadOnlySpawner` sets `Policy.Network = NetworkOutbound` and populates `Policy.AllowPorts = []int{gatewayPort, 53}` (defaulting `gatewayPort` to `443`) **only** when cross-platform `sandbox.PlatformIsolationTier(sandbox.Policy{Network: sandbox.NetworkOutbound, AllowPorts: []int{gatewayPort, 53}}).PortFiltering == sandbox.PortFilteringStrict` holds (`true` on Darwin and Linux Landlock ABI `>= 4`); on Linux Landlock ABI 1–3 (`< 6.7`) or `bwrap`, `Policy.AllowPorts` stays `nil` under `NetworkOutbound` so `LinuxSandbox.Apply` never aborts `Ask()` with `TierDegraded`.
        *   When effective `sandbox.network.mode == "none"`:
            1.  On **macOS Seatbelt** with a loopback gateway (`127.0.0.1`, `::1`, or `localhost` on `gatewayPort`), `NewReadOnlySpawner` keeps `Policy.Network = NetworkNone` (`AllowPorts: nil`) and appends `fmt.Sprintf("network-outbound (remote tcp \"localhost:%d\")", gatewayPort)` to `Policy.ExtraAllow` (validated by `IsValidExtraAllowOp` in `guard_filesystem.go`), enforcing true kernel `0` external egress without prompting.
            2.  For **remote gateways/providers** on macOS/Linux—and for **all `network.mode: none` queries on Linux** (where Landlock `ConnectTCP` filters port only, not loopback IP, and `bwrap --unshare-net` isolates host `127.0.0.1`)—`permchat` / `convsearch` requires explicit one-key inline user consent (*"Network mode is `none`. Allow one-shot outbound query to `<host>:<port>`? `[y/N]`"*) before `Ask()` spawns the helper; declining performs zero network I/O.
    *   **Environment & `CleanEnv` (`ExplicitEnv`) Preservation:** Reuses `launcher.assembleLaunchEnv` for the active profile while scrubbing `AIDE_RUNTIME_DIR`, `AIDE_SESSION_ID`, `OSC7577_TOKEN`, and multiplexer socket vars, setting `TMPDIR=<scratch>/tmp` and `AIDE_HEADLESS_QUERY=1` (`cmd/aide/hook.go` exits `0` immediately), and registering every `<scratch>` redirect variable (`CLAUDE_CONFIG_DIR`, `CODEX_HOME`, `PI_CODING_AGENT_DIR`, `PI_CONFIG_DIR`, `OPENCODE_CONFIG_DIR`, `OPENCODE_CONFIG_CONTENT`, `OPENCODE_DB`, `XDG_DATA_HOME`, `XDG_STATE_HOME`, `XDG_CACHE_HOME`, `HOME`, `TMPDIR`, `AIDE_HEADLESS_QUERY`) in `Policy.ExplicitEnv` so `Sandbox.Apply` -> `FilterEnv` preserves them under `clean_env: true`.
*   **Credential & YubiKey Lifecycle:**
    *   In `Ctrl+]` (and embedded `O` dashboard), `ReadOnlySpawner` reuses `sessionhost`'s in-memory `sessionSecretCache` (`0` extra YubiKey touches).
    *   In standalone `aide config`, pre-launch Launch HUD (`c`), and `aide session history`, `ReadOnlySpawner` decrypts lazily on the first `Ask()` submit via `yubikey.Modal` (caching decrypted secrets in memory for follow-up turns during that TUI invocation).

### 5. `EnvAllow` Parity & Dynamic Scope-Aware Proposal Validation (`internal/session`)

1.  **Complete `EnvAllow` Parity Across Session, Launcher, Modal, Doctor, & CLI:**
    *   Add `EnvAllow []string` (`json:"env_allow,omitempty"`) and `UnsetEnvAllow []string` (`json:"unset_env_allow,omitempty"`) to `session.ChangeSet` (`internal/session/changeset.go`), and `ExtraEnvAllow []string` (`json:"extra_env_allow,omitempty"`) to `session.State` (`internal/session/state.go`, keeping `CurrentVersion = 1`).
    *   Wire through:
        *   `ChangeSet.IsEmpty`, `ChangeSet.Apply`, `ChangeSet.Hash` (`"changeset-v1"`), and `ChangeSet.ValidateWithConfigVars` (enforcing `cfg.NeverAllowEnv`, `envscrub.ValidateEnvAllowPattern(pat, cs.Scope == ScopeProject)`, and `d.Launchable() && d.EligibleForProfile(profileName)` on `cs.ResumeTarget.Harness`).
        *   `State.Clone` and config-free `State.Validate` (`envscrub.ValidateEnvAllowPattern(pat, false)`; `cfg.NeverAllowEnv` dynamically filters `st.ExtraEnvAllow` in `applySessionSandboxOverridesWithEnv` so adding a `never_allow_env` rule later never bricks `Store.Load` / `--resume`).
        *   `hasSandboxMutations`, `applyChangeSetToSandboxPolicy`, and `makeBuildInspect` (`Effective.CredWarnings` including `sandboxCfg.EnvAllow`) in `internal/launcher/sessionhost_prepare.go`.
        *   `applySessionSandboxOverrides` / `applySessionSandboxOverridesWithEnv` (`internal/launcher/launcher.go`), `BuildStatusSnapshot` (`internal/launcher/status_snapshot.go`), and `buildLaunchSnapshot` (`internal/launcher/launch_hud.go`).
        *   `evaluateDoctorDirectory`, `hasCapOrSandboxChange`, `evaluateStagedFindings` (`stagedState`), `stagedCredWarnings`, and `evaluateStateOverrides` (`capability.CredentialWarnings` over effective `sb.Config.EnvAllow` + `st.ExtraEnvAllow` + `cs.EnvAllow` even when `Caps == nil` or `len(cs.WithCaps) == 0`) in `internal/launcher/doctor_eval.go`.
        *   `modal.DraftState` (`ChangeCount()`, `ChangeSetPtr()`, `cloneChangeSet()` in `internal/tui/modal/draft.go`, plus `Model.navTabCounts()` in `internal/tui/modal/modal.go`), `modal.BuildChangeDiff` (`internal/tui/modal/resume_preview.go`), and `changeSetFlags` (`--env-allow` / `--unset-env-allow`) + `formatChangeSetSummary` (`cmd/aide/session_confirm.go`).
2.  **Dynamic Per-Scope Proposal Classification (`internal/session/proposal.go`):**
    On proposal arrival and whenever the user presses `s` in `Ctrl+]` to cycle scope (`this session only` -> `.aide.yaml` -> `profile`; locked to `profile` in `aide config`), `session.ValidateProposal(proposal, scope, cfg, profileName, pathVars, ValidateOptions{AllowPresetFork})` classifies each item (and prefilled zero-LLM `DetectProject` / `ObservedEPERMs` grant chips):
    *   **`SelectableChecked` (`[x]` default):** Non-elevated known capabilities (`!capability.IsHighAccess`), `readable` paths not hitting ceilings, `writable` paths inside `ProjectRoot` or user cache dirs, and `deny` paths.
    *   **`SelectableUnchecked` (`[ ]` default — explicit user toggle required):** `capability.IsHighAccess` capabilities (`docker`, `ssh`, `aws`, etc.), multiplexer capabilities, `unguard` entries (`default` / `opt-in` guards), `network_mode: unrestricted`, `allow_ports`, `writable` paths outside `ProjectRoot`, and valid `env_allow` patterns (including non-pinned `PREFIX_*` wildcards at `ScopeSession` / `ScopeProfile`).
    *   **`Blocked` (non-selectable row with inline `BlockReason` citation):**
        *   Unknown capability or guard names (`"unknown_capability"`, `"unknown_guard"`).
        *   Paths matching `cfg.NeverAllow` (`DD-30`, `"never_allow"`), `NewControlPlaneChecker` (`aide-control`, `"aide_control"`), `$HOME` root literals, or mid-path `**`.
        *   `unguard` targeting any of the 9 `always` guards (`g, ok := guards.GuardByName(name)` with `ok && g.Type() == "always"`, `"always_guard"`) or retired `git-remote`.
        *   `env_allow` matching `cfg.NeverAllowEnv` (`DD-30`), `cfg.ScrubEnv`, effective `sandbox.env_deny`, `envscrub.MatchesPinnedPattern` (every scope), or `envscrub.ValidateEnvAllowPattern(pat, scope == ScopeProject)` (`"dd43_scope"`: cloud, multiplexer, and provider-key patterns are `Blocked` at `.aide.yaml` scope and reclassify to `SelectableUnchecked` when scope switches to `this session only` or `profile`; `sandbox.clean_env: true` does **not** block `env_allow`).
        *   `sandbox.*` items (`readable`, `writable`, `deny`, `network_mode`, `allow_ports`, `env_allow`, `unguard`) at `ScopeProfile` when the profile uses a custom named `sandbox: <preset>` (`ctx.Sandbox != nil && !ctx.Sandbox.Disabled && ctx.Sandbox.Inline == nil && ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" && ctx.Sandbox.ProfileName != "none"`): when `opts.AllowPresetFork == false` (`Ctrl+]`), items are `Blocked` (`"preset_fork_required"`, hinting `session`/`.aide.yaml` scope or `O` `aide config`); when `opts.AllowPresetFork == true` (`aide config`), items stay `SelectableChecked` / `SelectableUnchecked` with `RequiresPresetFork = true` so `dashboard/stage.go` detaches/inlines the preset into `configStage` on user confirmation (`capabilities` remain unaffected in both hosts).
    *   Surfaces `CheckGuardPathWarning` advisories and non-executable `out_of_scope_notes`. In `Ctrl+]`, confirmed extra folder grants stage `DirectoryGrantIntent` entries onto `DraftState.DirectoryGrants` so `modal.Deps.ApplyDirectoryGrants` executes strictly *after* human diff confirmation (`Scope != ScopeSession`).

### 6. Pure-Go `Gear 0` Discovery (`internal/transcript`) & Clean Continuation Split

1.  **Zero-Cache-File `<50ms` Local Header Scan + Trailing `32 MiB` Turn Reader + Async OpenCode Hydration:**
    *   `transcript.ListProfileSessions` runs lazily when `History` is opened (never inside `modal.Model.Init()` when `Ctrl+]` opens on Tab 1), scanning eligible file-based stores in memory (`<= 2,000` newest files by `mtime`, reading at most `64 KiB` head via `io.LimitReader` + `64 KiB` tail via `io.NewSectionReader` opened through `os.Root.Lstat` + `O_RDONLY|O_NONBLOCK` regular-file verification, **without** `32 MiB` whole-file size rejection). For `ExtractTurns`, files `> 32 MiB` read the trailing `32 MiB` window via `io.NewSectionReader` (skipping any partial first line) so recent compaction summaries and turns near EOF are returned.
    *   When `opencode` is installed and eligible, `convsearch` fires a non-blocking `tea.Cmd` running `opencode session list --standalone --format json` (`1.5s` context timeout, 7-key allowlisted env, `OPENCODE_DB` omitted on `default`) and merges the returned sessions into the live list on arrival.
    *   `Gear 0` `/` filtering (`transcript.FilterSessions`) scores tokens case-insensitively across `Title` (`3×`), `Workspace` basename/path (`2×`), and `FirstUserSnippet`/`LastTurnSnippet` (`1×`), breaking ties by `UpdatedAt` descending.
2.  **`default`-Profile Workspace Filter (`3-arg aidectx.Resolve` + Pure-Go `aidectx.FileGitRemotes`):**
    *   `aidectx.FileGitRemotes(dir string)` (`internal/context/git.go`) walks ancestors from `dir` to locate `.git` (handling monorepo subdirectories), resolves `.git` worktree files (`gitdir: ...`) by verifying `<gitdir>/gitdir` points back to `<CheckoutRoot>/.git` when under `worktrees/` and following `<gitdir>/commondir` to `<commonDir>/config`, opens `config` via `os.OpenRoot` + `O_NONBLOCK`, and parses `[remote "..."]` URLs via `github.com/go-git/go-git/v5/plumbing/format/config` (`0` `git` subprocesses).
    *   On `default`, `internal/transcript` memoizes workspace ownership per canonical directory path using a `ProjectOverride`-cleared `cleanCfg`:
        1.  Excludes entries with empty `Workspace`.
        2.  If `<Workspace>` does not exist on disk (or has an invalid worktree back-pointer) and any named profile in `cleanCfg` defines `match.remote` rules, excludes the entry (fail-closed).
        3.  Calls `rc := aidectx.Resolve(cleanCfg, workspace, remotes)` and excludes the conversation whenever `rc.Source == aidectx.SourceMatch && !config.IsDefaultProfile(rc.Name)` (ensuring `default_profile: work` fallback via `SourceDefault` does not hide unbound `default` workspaces).
3.  **Same-Directory `ChangeSet.ResumeTarget` vs. Cross-Directory `Launcher.Launch` Iterative Relaunch:**
    *   **Same-directory (`fsutil.SameDir(targetCWD, currentCWD)` inside `Ctrl+]`):**
        *   `ChangeSet.ResumeTarget *ResumeTarget` (`{Harness, HarnessSessionID string}`, `json:"resume_target,omitempty"`) is mutually exclusive with other `ChangeSet` fields (`Validate()` enforces exclusivity and `harness.IsValidSessionToken(rt.HarnessSessionID)`, supporting UUIDs, OpenCode `ses_*`, and timestamped Pi/OMP tokens).
        *   Modal checks `sessionctl.Discover(stateDir)` and warns if another live `aide` process already owns `(Harness, HarnessSessionID)`.
        *   `ChangeSet.Apply` sets `next.Agent = rt.Harness`, `next.Harness = rt.Harness`, `next.HarnessSessionID = rt.HarnessSessionID`, and clears `next.UserArgs = nil` and `next.Gateway = ""`.
        *   For **both** cross-harness and same-harness `ResumeTarget`, `Host.requestRestart` (`internal/sessionhost/host.go`) unlinks `$AIDE_RUNTIME_DIR/session_id`, resets `latestTrackedSessionID` to `rt.HarnessSessionID`, skips `!switchingHarness` `trackedID` overwrites and `PrepareSwitch` handoff builds, while `makePrepareGenerationWithCache` and `prepareGenerationWithOpts` (`internal/launcher/sessionhost_prepare.go`) call `handoffMem.clear()`, select `rt.Harness` in `agentForGen`, and emit `targetDesc.Resume.ResumeIDArgs(rt.HarnessSessionID)` (previewed accurately in `BuildResumePreviewWithDefault` in `internal/tui/modal/resume_preview.go`).
    *   **Cross-directory (`!fsutil.SameDir(targetCWD, currentCWD)` inside `Ctrl+]`):**
        *   Pre-flight verifies `os.Stat(targetCWD)` is a directory, verifies `targetCWD` resolves to the active profile, and checks `sessionctl.Discover` for live peer collisions.
        *   Modal exits with `ModalOutcomeRelaunchTarget` (`RelaunchTarget{TargetCWD, Profile, Harness, HarnessSessionID}`).
        *   `sessionhost` exits modal alt-screen, records `h.relaunchErr` under `stateMu`, and triggers `runCancel()` so `waitLoop` stops the current child cleanly *before* `syncTrackedSessionIDOnExit` (**leaving `Repo A`'s `session.State` untouched on disk**), restores terminal state, and returns `*sessionhost.RelaunchTargetError` to `Launcher.Launch`.
        *   `Launcher.Launch` handles `*sessionhost.RelaunchTargetError` in an **iterative relaunch loop** (avoiding stacked recursive frames): normalizes non-empty `l.ConfigDir` and `l.PrefsPath` via `filepath.Abs`, closes `Repo A`'s `applyRes`/runtime dirs while **retaining `secretCache` across iterations when `rel.Profile == rc.Name`** (closing `secretCache` only on profile change or final exit), clears `Repo A` one-shot CLI overrides (`extraArgs`, `withCaps`, `withoutCaps`, `VariantOverrides`, and harness-specific `Credentials`/`CredentialsSet`), calls `os.Chdir(rel.TargetCWD)`, sets **`agentOverride = rel.Harness`** (`origAgentOverride = rel.Harness`), `l.Profile = rel.Profile`, `l.Resume = rel.HarnessSessionID`, `l.ResumeSet = true`, `l.skipLaunchHUD = true` (restored on final return), prints the shell-return notice, and runs the next iteration in `TargetCWD`—executing canonical `applyTrustGate` on `<TargetCWD>/.aide.yaml` and matching `Repo B`'s existing `session.State` via `session.ResolveResumeForHarness(store, l.Resume, cwd, cfg.HarnessOf(agentOverride))` (which calls `ResolveResume` first and scans `store.List()` only on `ResumeModeHarnessID` when `value != ""`, preserving custom wrapper aliases when `resumedState.Agent` matches) before falling back to `ResumeModeHarnessID`.
    *   **Standalone `aide session history [--profile <name>]`:** Opens `convsearch.Model` outside a running session, normalizes `ConfigDir`/`PrefsPath`, `os.Chdir`s to `TargetCWD`, and calls `Launcher.Launch(targetCWD, selected.Harness, nil, ...)` directly with `agentOverride = selected.Harness`.

### 7. TUI Integration (`docs/tui-design-system.md`) & Local Observability

*   **Collision-Free Keybindings (`?` & `[`/`]`) & 4-Tier Responsive Layout (`40×12`, `80×24`, `120×34`, `180×45`, `NO_COLOR=1`):**
    *   `Ctrl+]` `1:Tools & Folders`: binds **`?:ask agent`** (verified unused across `modal`, `dashboard`, `tui.FilterList`, and `wrappedList`, preserving `g`/`G` top/bottom list navigation), opening `permchat.Model` with directly toggleable zero-LLM `DetectProject` + `ObservedEPERMs` grant chips above the prompt input; confirming stages into `modal.DraftState` -> `BuildChangeDiff`.
    *   `Ctrl+]` `4:Sessions`: renders `[Active]  History` via `tui.RenderSectionPills` switched with **`[` / `]`** (preserving `←` / `→`), initializes `convsearch.Model` lazily when `History` becomes active, delegates `Enter` (`activeTabCanConsumeEnter` `case 3:`) and `Esc` (`clearActiveTabFilter` `case 3:`) in `modal.go`, and extends `sessionctl.NormalizeModalTarget` (including `normTab == ""` `"history" -> "sessions"` inference) so `aide session open --tab sessions --section history` and `aide session open --section history` deep-link directly into `History`.
    *   `aide config` Dashboard (9 routes preserved): binds **`?:ask agent`** on `Tools & Integrations` and `Access & Isolation` (wired across standalone `cmd/aide/config.go`, Launch HUD `internal/launcher/launch_hud.go`, and embedded `internal/launcher/dashboard_runner.go`), locked to `ScopeProfile` (`AllowPresetFork: true`), staging into `dashboard.configStage` -> `w` `reviewModal`.
    *   **Input Capture & `Esc` Unwind:** Both sub-models implement `IsCapturingInput() bool` (blocking global single-key shortcuts while typing), pause modal `ValidateTimeout` during active input/queries/YubiKey unlock, and unwind on `Esc`: blur input -> cancel in-flight `Ask()` context -> exit checklist/preview/drawer -> return to parent view.
*   **Redacted Per-Turn Helper Diagnostics (`internal/agentquery` + TUI `d:details` Drawer):**
    *   `agentquery.Session` records `lastDiag *HelperDiag` for the most recent `Ask()` turn (harness, binary path, redacted argv, injected env *key names only*, turn latency, MCP tool call counts/statuses, exit code/signal, and a `4 KiB` `transcript.ScrubText`-redacted `stderr` tail) surfaced via an inline `d:details` error drawer inside `permchat` and `convsearch`.
    *   `convsearch`'s footer displays provenance: `scanned <N> harnesses (<M> conversations)` plus skipped-harness (`agy: default profile only`), pending-OpenCode, or `2,000`-file scan-cap badges.

## Alternatives Considered

### Alternative A: Embed DuckDB (`duckdb-go`) or SQLite FTS, or Persist a `$XDG_STATE_HOME/aide/convindex/` Cache

*   **Pros**: SQL/FTS queries across `.jsonl` logs or cached startup snapshots.
*   **Cons**: `duckdb-go` links precompiled glibc C++17 archives (~50+ MB) that break `.goreleaser.yml`'s static musl Linux builds (`zig cc ... -linux-musl -extldflags=-static`) and still cannot unify polymorphic vendor `.jsonl` schemas or OpenCode's SQLite DB without Go adapters. Writing a persistent `$XDG_STATE_HOME/aide/convindex/*.json` snippet cache before SOPS unlock cannot perform exact secret-value redaction (`DD-10`, `DD-44`), whereas reading `64 KiB` head/tail headers in pure Go takes `<50ms` directly from SSD.
*   **Reason for Rejection**: Rejected by author: in-memory pure-Go `internal/transcript` header scanning + async OpenCode listing hits `<50ms` local first-paint with zero CGo conflicts and zero on-disk snippet cache files, while `Gear 1` MCP tools delegate semantic recall to the profile's agent with dynamic live-secret scrubbing.

### Alternative B: Enable `agy` on Named Profiles, or Include `gemini` and `copilot` in v1

*   **Pros**: Broader harness coverage on named profiles (`work`, `personal`).
*   **Cons**: Interactive `agy` uses one shared `~/.gemini/antigravity-cli` login and session store (`ProfileEnvKey == ""`), breaking named-profile credential and transcript isolation. Upstream Gemini CLI reads `GEMINI_CLI_HOME` rather than `aide`'s legacy `GEMINI_HOME`, and `copilot` has no verified local transcript store in `aide`.
*   **Reason for Rejection**: Rejected by author: `agy` is enabled strictly on the built-in `default` profile (filtered via 3-arg `aidectx.Resolve` + `aidectx.FileGitRemotes`), and `gemini`/`copilot` are deferred until profile-isolated storage is verified.

### Alternative C: Mutate `sessionhost` `cwd` In-Place Across Repositories, or Host Conversation Search as a 10th `aide config` Route

*   **Pros**: Avoids exiting `sessionhost` on cross-directory continuation; puts a conversation list inside `aide config`.
*   **Cons**: Mutating `cwd` in-place inside `sessionhost` overwrites `Repo A`'s `session.State` (breaking `aide --resume` in `Repo A`) and leaves 6 `Launcher` closures (`makePersistScope`, `makeBuildInspect`, `makeValidateChangeSet`, `makePrepareGenerationWithCache`, `makePrepareSwitchWithCache`, `launcherModalRunner`) bound to `Repo A`. Hosting conversation launching inside `internal/tui/dashboard` fails when `dashboard` runs embedded (`O`) inside `sessionhost` and breaks `aide config`'s 9-route `ScopeProfile` contract.
*   **Reason for Rejection**: Rejected during review: cross-directory switches exit `sessionhost` cleanly (preserving `Repo A`'s `session.State`) and relaunch iteratively in `Launcher.Launch` (preserving same-profile `secretCache` and matching `Repo B`'s `session.State`, analogous to `launchhud.OutcomeOpenConfig`), while standalone search lives in `aide session history`.

### Alternative D: Keep Warm Background ACP/RPC Daemons Alive Across TUI Tabs, or Inject Prompts into the Foreground PTY

*   **Pros**: Saves subprocess spawn latency on turns `2..N` within a single TUI open.
*   **Cons**: Foreground PTY injection corrupts terminal state and pollutes the coding chat. Keeping idle warm ACP/RPC daemons alive across TUI navigation risks orphan process groups, terminal leaks on `O` dashboard handoff or restart transitions, and OpenCode v2 incompatibilities (`opencode acp` rejects `--standalone`).
*   **Reason for Rejection**: Rejected by author and simplified during review: self-contained per-`Ask()` one-shot invocations (with `defer` `-pgid` reap + `<scratch>` deletion and 6-turn host-memory dialogue replay) eliminate background lifecycle races.

### Alternative E: Cross-Profile Global Search, Broader Non-Sandbox Proposals, or Raw `--json-schema` Prompts Without MCP

*   **Pros**: Global search across all profiles; conversational editing for gateways/MCP/hooks; no `aide __mcp-bridge` subcommand.
*   **Cons**: Cross-profile search leaks work metadata into personal LLM accounts; allowing untrusted repo files to propose `hooks` or stdio `mcp_servers` creates a command-injection vector; and `--json-schema` flags fail on custom gateways and cannot safely query multi-harness transcripts without exposing sibling `auth.json` directories.
*   **Reason for Rejection**: Rejected by author: single-profile isolation, sandbox-only v1 proposals, and the host-backed `<scratch>/s` MCP bridge are mandatory security invariants.

## Risks & Mitigations

| Risk | Impact | Mitigation |
| :--- | :--- | :--- |
| **Upstream CLI flag drift across 6 external agent binaries** (`claude`, `codex`, `omp`, `opencode`, `pi`, `agy`) | A harness release renames or drops a headless flag (`--restricted`, `--strict-mcp-config`, `--ignore-user-config`, `--only-mcp`, `opencode run --standalone`, `agy acp`), failing `Ask()`. | `Gear 0` local search and toggleable `DetectProject` + `ObservedEPERMs` grant chips have zero agent-CLI dependency; `Ask()` failures surface non-fatally in the `d:details` drawer with redacted argv/exit status, and each adapter's exact argv contract is isolated in `internal/agentquery/adapters.go`. |
| **Prompt injection from untrusted repository files (Role A) or historical transcripts (Role B)** | Malicious instructions attempt to widen sandbox access, persist hooks/shims in `~/.nvm`/`~/.npmrc`, or exfiltrate sibling credentials or `never_allow` paths. | Clean `guards.DefaultGuardNames()` `ReadOnlyQuery` sandbox (writable `Descriptor.Sandbox()` modules omitted, `cfg.NeverAllow`/`Denied`/`CustomGuards` enforced, `NodeToolchainGuard`/`KeychainGuard`/`FilesystemGuard`/`GitIntegrationGuard` downgraded to read-only, `~/.local/run/aide` guarded by `aide-control`, `IsDescendantOrSelf` + token on `<scratch>/s`, Seatbelt `.sb` files outside `<scratch>`), disjoint Role A / Role B MCP sockets, `never_allow` omitted from posture payloads, high-risk grants unchecked `[ ]` by default, `DD-30`/`DD-37`/`DD-43` ceilings enforced in Go, and explicit human diff confirmation (`DD-31`). |
| **Runaway LLM tool loops or large transcript token spend** | High token latency or cost during `Gear 1` recall or multi-turn permission chat. | Hard host-enforced budgets per `Ask()`: max `1` concurrent helper, `<= 6` MCP tool calls, `<= 32 KiB` per MCP response (prose-only, stripping `tool_result`/thinking/images), `<= 6` buffered dialogue turns (`<= 32 KiB`), and `30s` deadline (`Esc` cancels immediately). |
| **Large session stores (`>2,000` files or `>32 MiB` `.jsonl` logs) & OpenCode SQLite lock contention** | Slow TUI open, stale week-1 turns on large logs, or SQLite lock conflicts. | Lazy `History` scan reads only `64 KiB` head + `64 KiB` tail per `.jsonl` (and trailing `32 MiB` window in `ExtractTurns`), caps scans at newest `2,000` files with a visible truncation badge, runs `opencode session list` asynchronously (`1.5s` timeout), and seeds headless OpenCode via `<scratch>/xdg-data/opencode/auth.json` into `<scratch>/opencode.db`. |
| **Resuming a session ID already open in another terminal pane** | Two interactive agent processes write concurrently to the same native transcript file. | Pre-flight checks `sessionctl.Discover(stateDir)` for any live peer matching `(Harness, HarnessSessionID)` and warns the user (offering pane focus guidance or explicit override) before restarting/relaunching. |

--------------------------------------------------------------------------------

## Non-Functional Requirements

*   **Security & Privacy (`DD-10`, `DD-30`, `DD-31`, `DD-32`, `DD-37`, `DD-43`, `DD-44`):**
    *   **Zero cross-profile & zero sibling-credential exposure:** Named profiles scan only `ctx.LaunchConfigDir` stores (`SelectsConfigDir() == true`) and reject cross-directory switches to other profiles; `default` filters all 6 stores via 3-arg `aidectx.Resolve` + `aidectx.FileGitRemotes` (`SourceMatch` exclusion + fail-closed deleted-dir/invalid-worktree check when `match.remote` rules exist). Helpers run in private `0700` `~/.local/run/aide/hq-<pid>-<8hex>` scratch dirs protected by `aide-control` and `NewControlPlaneChecker`.
    *   **Dynamic secret scrubbing & air-gap consent:** Zero conversation snippets persist to `$XDG_STATE_HOME`; every MCP response passes through `transcript.ScrubText` (regex + live in-memory secret values). When effective `sandbox.network.mode == "none"`, macOS loopback gateways use kernel `localhost:<port>` rules (`0` external egress), while remote gateways and Linux `network.mode: none` queries require explicit inline user consent before helper spawn.
*   **Performance, Latency, & Resource Budgets:**
    *   `Gear 0` local file-store first-paint on `History` open (`.jsonl` / `sessions-index.json`, `<= 2,000` files, `64 KiB` head + `64 KiB` tail): `< 50ms` (`0` tokens, `0` subprocesses, `0` YubiKey touches); async `opencode session list --standalone` hydration timeout: `<= 1.5s`.
    *   Per-`Ask()` helper budgets: max `1` concurrent helper per TUI, `<= 6` MCP tool calls, `<= 32 KiB` per MCP payload, `30s` turn deadline, and `500ms` `SIGTERM` -> `SIGKILL` `-pgid` reap inside `Ask()`.
*   **Rollout & Rollback Compatibility:**
    *   `session.State` stays at `CurrentVersion = 1` with `extra_env_allow,omitempty`:
        1.  Sessions where `ExtraEnvAllow` is empty omit the JSON key and remain 100% readable by older `aide` binaries (`DisallowUnknownFields()`).
        2.  Sessions that persist non-empty `ScopeSession` `ExtraEnvAllow` entries write `"extra_env_allow":[...]`; downgrading to an older `aide` binary rejects `--resume` on that specific session file until cleared or started fresh (`aide` without `--resume`).

--------------------------------------------------------------------------------

## Additional Resources

*   [DESIGN.md](../../DESIGN.md) (`DD-5`, `DD-7`, `DD-10`, `DD-30`, `DD-31`, `DD-32`, `DD-37`, `DD-40`, `DD-41`, `DD-42`, `DD-43`, `DD-44`)
*   [Built-In `default` Profile Design](builtin-default-profile.md)
*   [OpenCode Profile Database Isolation](opencode-profile-database-isolation.md)
*   [Gateways for Every Harness](gateway-redesign.md)
*   [Cross-Harness Conversation Transfer Spec](../superpowers/specs/2026-12-01-cross-harness-conversation-transfer-design.md)
*   [TUI Design System](../tui-design-system.md)
*   [Sessions Documentation](../sessions.md)
*   [Profiles Documentation](../profiles.md)
*   [Configuration Documentation](../configuration.md)
*   [Sandbox Documentation](../sandbox.md)
*   [Provisioning Documentation](../provisioning.md)

## Future Improvements

*   **`gemini` (`GEMINI_CLI_HOME`) & `agy` custom-profile support:** Once `aide` migrates `gemini` from `GEMINI_HOME` to `GEMINI_CLI_HOME` (or `agy` adds an isolated root data-dir flag for interactive sessions), enable them on named profiles via `Descriptor.EligibleForProfile`.
*   **Custom `agents:` protocol declaration in `config.yaml`:** Allow custom wrapper entries under `agents.<name>` to declare `harness: pi | omp | opencode | claude | codex` so custom-named binaries participate in headless queries and conversation discovery.

--------------------------------------------------------------------------------

## Detailed Implementation Plan

> [!NOTE]
> Per `craft:shape` workflow rules, granular per-story TDD execution steps are authored during `craft:build`; this section defines the buildable phases, exact repository-relative file allowlist (`Create | Modify | Delete`), function/type contracts, documentation-sync targets, and verification suite so zero design decisions remain open.

### Incremental Phasing & Checkpoints

1.  **Phase 1 — Unified Pure-Go Transcript Reader, `FileGitRemotes`, & Profile-Scoped `Gear 0` Discovery (`internal/harness`, `internal/context`, `internal/transcript`, `internal/handoff`, `internal/usage`):** Export `EligibleForProfile`, `IsValidSessionToken`, and root-parameterized session dir helpers in `internal/harness`; add pure-Go `aidectx.FileGitRemotes` (ancestor + linked-worktree `commondir` aware) in `internal/context`; build `internal/transcript` (`os.Root` + `O_NONBLOCK` openers, `ScrubText`, `64 KiB` head/tail metadata reader, trailing `32 MiB` `ExtractTurns` across all 6 harnesses + `gemini`/`aider` `handoff` compatibility, async OpenCode listing, 3-arg `aidectx.Resolve` `default` filter, and weighted multi-token `FilterSessions`); and migrate `internal/handoff`, `internal/usage`, and `cmd/aide/hook.go` token validation onto them. **Checkpoint:** `make build && make vet && go test -race ./internal/harness/... ./internal/context/... ./internal/transcript/... ./internal/handoff/... ./internal/usage/...` passes cleanly.
2.  **Phase 2 — `ReadOnlyQuery` Kernel Sandbox, `EnvAllow` Parity, Proposal Validator, & Continuation Routing (`pkg/seatbelt`, `internal/sandbox`, `internal/session`, `internal/sessionctl`, `internal/sessionhost`, `internal/launcher`, `cmd/aide`):** Wire `ReadOnlyWorkspace`, `ScratchDir` (`aide-control` `~/.local/run/aide` protection), `AllowUnixSockets`, `OpenCodeProbedOnlyModule`, read-only `FilesystemGuard`/`NodeToolchainGuard`/`KeychainGuard`/`GitIntegrationGuard` downgrades, Linux `aideBin` Landlock exec, `IsDescendantOrSelf`, and `hq-<dead-pid>-*` `CleanStale`; add full `EnvAllow`/`ExtraEnvAllow` parity (`ChangeSet`, `State`, `sessionhost_prepare`, `launcher`, `doctor_eval`, `status_snapshot`, `launch_hud` snapshot, `session_confirm`); implement `internal/session/proposal.go` and `ResolveResumeForHarness`; short-circuit `AIDE_HEADLESS_QUERY=1` in `cmd/aide/hook.go`; and wire same-directory `ChangeSet.ResumeTarget` (including same-harness session switches) plus cross-directory `sessionhost.ModalOutcomeRelaunchTarget` -> `*sessionhost.RelaunchTargetError` -> `Launcher.Launch` iterative relaunch (`modal_runner`/`dashboard_runner`/`launch_hud` TUI query wiring lands in Phase 4). **Checkpoint:** `make build && make vet && go test -race ./pkg/seatbelt/... ./internal/sandbox/... ./internal/session/... ./internal/sessionctl/... ./internal/sessionhost/... ./internal/launcher/... ./cmd/aide/...` passes cleanly.
3.  **Phase 3 — Host-Backed MCP Server, `aide __mcp-bridge`, & Self-Contained 6-Harness Broker (`internal/agentquery`, `internal/launcher`, `cmd/aide`):** Implement `internal/agentquery` (`<scratch>/s` MCP JSON-RPC server with `PeerCredFromConn` + `IsDescendantOrSelf` + token auth, disjoint Role A / Role B handlers, `RunStdioBridge`, one-shot CLI drivers + `default`-only single-turn `agy acp` driver with `sandbox.RemapArgvFDs`, `-pgid` reap + `<scratch>` cleanup inside `Ask()`, and `lastDiag *HelperDiag`), `NewReadOnlySpawner` (synthetic `scratchCtx` `gateway.MaterializeHarness` + `internal/provision/mcp`, host Keychain/keyring extraction into `<scratch>`, `Policy.ExplicitEnv`, `cfg.NeverAllow`/`Denied`/`CustomGuards`, `SandboxProfileBaseDir` `.sb` dir, `PlatformIsolationTier` port handling, and air-gap consent / macOS `localhost:<port>` rules), and hidden `aide __mcp-bridge`. **Checkpoint:** `make build && make vet && go test -race ./internal/agentquery/... ./internal/launcher/... ./cmd/aide/...` passes cleanly.
4.  **Phase 4 — Shared TUI Sub-Models, `aide session history`, & Documentation Sync (`internal/tui/*`, `cmd/aide/config.go`, `cmd/aide/session.go`, `.testcoverage.yml`, `DESIGN.md`, `AGENTS.md`, `docs/*`):** Ship `internal/tui/permchat` (`?:ask agent` + toggleable zero-LLM chips in `Ctrl+]` `1:Tools & Folders` and 9-route `aide config` across standalone, Launch HUD, and embedded `O` entrypoints) and `internal/tui/convsearch` (lazy `Ctrl+]` `4:Sessions` `[Active]  History` via `[`/`]` and standalone `aide session history`), enforce 4-width + `NO_COLOR=1` visual invariants and `.testcoverage.yml` `80%` thresholds on `internal/transcript`, `internal/session`, and `internal/agentquery`, and synchronize docs. **Checkpoint:** `make all && make lint && make test/coverage && make security/gosec && make security/vuln` passes with zero warnings.

### Target Files to Create/Modify

#### 1. `internal/harness/harness.go` (Modify)

*   **Type / Scope**: Go Harness Registry (`internal/harness`)
*   **Proposed Changes**: Add `(d Descriptor) EligibleForProfile(profileName string) bool` returning `true` for `claude`, `codex`, `omp`, `opencode`, and `pi` on all profiles and `true` for `agy` only when `profileName == "" || profileName == "default"`.

#### 2. `internal/harness/harness_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/harness`)
*   **Proposed Changes**: Assert `EligibleForProfile` across `"default"` vs. named profiles (`"work"`, `"personal"`) for all registered harnesses, confirming `agy` is `default`-only and `aider`, `amp`, `copilot`, `cursor-agent`, `gemini`, and `goose` return `false`, plus `IsValidSessionToken` coverage for UUIDs, OpenCode `ses_*`, and rejected path-traversal/flag tokens.

#### 3. `internal/harness/resume.go` (Modify)

*   **Type / Scope**: Go Session Path & Token Helpers (`internal/harness`)
*   **Proposed Changes**: Export `IsValidSessionToken(id string) bool` (retaining a 1-line `isValidSessionToken` wrapper for `resume_test.go` while letting `session`, `transcript`, `handoff`, `usage`, and `cmd/aide` share one path-safe native session-token validator) and export root-parameterized session path helpers (`ClaudeProjectsDirForRoot`, `CodexSessionsDirForRoot`, `PiSessionsDirForRoot`, `AgyDataDir`) alongside existing `CodexSessionsDir(env)`.

#### 4. `internal/context/git.go` (Modify)

*   **Type / Scope**: Pure-Go Git Remote & Worktree Resolver (`internal/context`)
*   **Proposed Changes**: Add `FileGitRemotes(dir string) (RemoteLookup, bool, error)` walking ancestors from `dir` to `.git`, resolving linked-worktree `.git` `gitdir:` files by verifying `<gitdir>/gitdir` back-pointers under `worktrees/` and following `<gitdir>/commondir` to `<commonDir>/config`, opening `config` via `os.OpenRoot` + `O_NONBLOCK`, and parsing `[remote "..."]` URLs via `github.com/go-git/go-git/v5/plumbing/format/config` (`0` `git` subprocesses).

#### 5. `internal/context/git_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/context`)
*   **Proposed Changes**: Test `FileGitRemotes` on repo roots, monorepo subdirectories, valid linked git worktrees (`<gitdir>/commondir`), and malformed/spoofed worktree `.git` files.

#### 6. `internal/transcript/open_unix.go` (Create)

*   **Type / Scope**: Unix Safe Regular-File Opener (`internal/transcript`, `//go:build unix`)
*   **Proposed Changes**: Provide `OpenReadNonBlockFlags = os.O_RDONLY | syscall.O_NONBLOCK` and `OpenRegularInRoot(root *os.Root, rel string) (*os.File, os.FileInfo, error)` verifying `root.Lstat` + `f.Stat().Mode().IsRegular()` without rejecting `>32 MiB` files on open.

#### 7. `internal/transcript/open_other.go` (Create)

*   **Type / Scope**: Non-Unix Fallback Opener (`internal/transcript`, `//go:build !unix`)
*   **Proposed Changes**: Provide `OpenReadNonBlockFlags = os.O_RDONLY` and matching `OpenRegularInRoot` signature for non-Unix compilation targets.

#### 8. `internal/transcript/scrub.go` (Create)

*   **Type / Scope**: Secret Redaction & Text Sanitization (`internal/transcript`)
*   **Proposed Changes**: Centralize `MinExactSecretLen = 8`, credential regex + exact secret-value redaction (`ScrubText(s string, exactSecrets []string) string`), and ANSI/control-character sanitizers (`SanitizeControlChars`, `SanitizeTitle`, `SanitizePath`, `SanitizeSnippet`).

#### 9. `internal/transcript/scrub_test.go` (Create)

*   **Type / Scope**: Unit Test (`internal/transcript`)
*   **Proposed Changes**: Cover bearer/API-key regex redaction, exact live-secret substring replacement, `MinExactSecretLen` threshold, and OSC/CSI escape stripping.

#### 10. `internal/transcript/transcript.go` (Create)

*   **Type / Scope**: Unified Session Header & Prose Turn Reader (`internal/transcript`)
*   **Proposed Changes**: Implement `Turn`, `SessionEntry` (`Harness`, `SessionID`, `Workspace`, `Title`, `FirstUserSnippet`, `LastTurnSnippet`, `UpdatedAt`), bounded `64 KiB` head + `64 KiB` tail metadata readers (`claude` `sessions-index.json` + `.jsonl`, `codex` date-sharded `.jsonl`, `pi` and `omp` `--<encoded-cwd>--/*.jsonl`, `default`-only `agy` `history.jsonl` + `brain/<uuid>/.system_generated/logs/transcript.jsonl`), `ListOpenCodeSessions` (`opencode session list --standalone --format json` with `1.5s` timeout, omitting `OPENCODE_DB` when `!selectsConfigDir`), and compaction-aware `ExtractTurns` (using a trailing `32 MiB` `io.NewSectionReader` window on `>32 MiB` `.jsonl` files across `claude`, `codex`, `omp`, `opencode session export --standalone --sanitize`, `pi`, `agy`, plus `gemini` JSON and `aider` markdown extractors for `handoff` compatibility).

#### 11. `internal/transcript/search.go` (Create)

*   **Type / Scope**: Profile-Scoped `Gear 0` Discovery & `default`-Profile Workspace Filter (`internal/transcript`)
*   **Proposed Changes**: Implement `ListProfileSessions` (`<= 2,000` newest files, Linux `default` dual-dir `~/.config/aide/claude` + `~/.claude` dedup, provenance/truncation counts), memoized `default`-profile workspace filtering via `aidectx.FileGitRemotes` + 3-arg `aidectx.Resolve(cleanCfg, workspace, remotes)` (excluding `rc.Source == aidectx.SourceMatch && !config.IsDefaultProfile(rc.Name)`, empty workspaces, and deleted/invalid-worktree directories when `match.remote` rules exist), and `FilterSessions` weighted multi-token substring ranking (`Title 3×`, `Workspace 2×`, `Snippets 1×`, `UpdatedAt` tie-break).

#### 12. `internal/transcript/transcript_test.go` (Create)

*   **Type / Scope**: Unit & Security Test (`internal/transcript`)
*   **Proposed Changes**: Test all harness formats (including `gemini`/`aider` turn extraction), `>32 MiB` `.jsonl` header and trailing-`32 MiB` recent-turn extraction, symlink/FIFO refusal via `os.Root`, `2,000`-file cap badge, Linux `default` Claude dual-dir dedup, `default`-profile `match.remote` (root, subdirectory, linked worktree `commondir`, deleted-dir fail-closed, and `default_profile: work` `SourceDefault` retention), and weighted multi-token search ordering.

#### 13. `internal/handoff/open_unix.go` (Delete)

*   **Type / Scope**: Duplicate Platform Constant Cleanup (`internal/handoff`)
*   **Proposed Changes**: Delete file after migrating `internal/handoff` onto `transcript.OpenRegularInRoot` / `transcript.OpenReadNonBlockFlags`.

#### 14. `internal/handoff/open_other.go` (Delete)

*   **Type / Scope**: Duplicate Platform Constant Cleanup (`internal/handoff`)
*   **Proposed Changes**: Delete file after migrating `internal/handoff` onto `internal/transcript`.

#### 15. `internal/handoff/extract.go` (Modify)

*   **Type / Scope**: Cross-Harness Handoff Extractor (`internal/handoff`)
*   **Proposed Changes**: Delegate per-harness turn extraction to `transcript.ExtractTurns` and `ValidateSessionID` to `harness.IsValidSessionToken`, retaining unexported package-local wrappers (`openSafeRegular` with `MaxInputBytes`, `jsonlHeaderHasSessionID`, `findJSONLBySessionID`) so `internal/handoff/extract_test.go` passes unchanged.

#### 16. `internal/handoff/scrub.go` (Modify)

*   **Type / Scope**: Handoff Redaction Wrapper (`internal/handoff`)
*   **Proposed Changes**: Delegate `ScrubText` to `transcript.ScrubText` (leaving `MinExactSecretLen` in `internal/handoff/types.go` untouched).

#### 17. `internal/usage/proc_unix.go` (Modify)

*   **Type / Scope**: Usage Process Helper (`internal/usage`)
*   **Proposed Changes**: Remove duplicate `openReadNonBlockFlags` declaration in favor of `transcript.OpenReadNonBlockFlags` (keeping `configureProcessGroup` and `configureDetached`).

#### 18. `internal/usage/proc_other.go` (Modify)

*   **Type / Scope**: Usage Process Helper (`internal/usage`)
*   **Proposed Changes**: Remove duplicate `openReadNonBlockFlags` declaration in favor of `transcript.OpenReadNonBlockFlags`.

#### 19. `internal/usage/session_meta.go` (Modify)

*   **Type / Scope**: Usage Metadata Enricher (`internal/usage`)
*   **Proposed Changes**: Delegate `claude`, `codex`, and `pi` session header reading to `internal/transcript` and `validateSessionID` to `harness.IsValidSessionToken`, retaining unexported sanitizer wrappers (`sanitizeControlChars`, `sanitizeSessionTitle`, `sanitizeStringSlice`, `sanitizeSessionPath`) called by `internal/usage/report.go`.

#### 20. `pkg/seatbelt/module.go` (Modify)

*   **Type / Scope**: Seatbelt Context Contract (`pkg/seatbelt`)
*   **Proposed Changes**: Add `ReadOnlyWorkspace bool`, `ScratchDir string`, and `AllowUnixSockets []string` to `seatbelt.Context`.

#### 21. `pkg/seatbelt/guards/guard_aide_control.go` (Modify)

*   **Type / Scope**: Control-Plane Always-Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Deny read+write+unix-socket access to `~/.local/run/aide` for all normal sessions; when `ctx.ScratchDir != ""` (`ReadOnlyQuery`), exempt `ctx.ScratchDir` plus `(literal "<runDir>")` `file-read-data` directory visibility while keeping `file-write*`, sockets, and all sibling `hq-*` subpaths denied across Seatbelt and Linux.

#### 22. `pkg/seatbelt/guards/guard_aide_control_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Verify `~/.local/run/aide` is read+write+socket denied in normal sessions and sibling `hq-*` dirs remain denied when `ctx.ScratchDir` is set.

#### 23. `pkg/seatbelt/guards/guard_filesystem.go` (Modify)

*   **Type / Scope**: Seatbelt Filesystem Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: When `ctx.ReadOnlyWorkspace` is `true`, omit `ctx.ProjectRoot` from `writable`, emit `(allow file-read* ...)` for non-empty `ctx.ProjectRoot` (and `ctx.MainWorktree`), and downgrade `~/.cache` and `~/Library/Caches` to `(allow file-read* ...)`.

#### 24. `pkg/seatbelt/guards/filesystem_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Verify `ReadOnlyWorkspace: true` omits `file-write*` on `ProjectRoot`, `~/.cache`, and `~/Library/Caches` while preserving `ExtraWritable` (`<scratch>`).

#### 25. `pkg/seatbelt/guards/guard_node_toolchain.go` (Modify)

*   **Type / Scope**: Seatbelt & Landlock Node Toolchain Always-Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: When `ctx.ReadOnlyWorkspace` is `true`, emit `(allow file-read* ...)` and populate `result.Readable` (instead of `file-write*` and `result.Writable`) across `~/.nvm`, `~/.fnm`, and npm/pnpm/yarn/cache trees, and omit `.npmrc`, `.yarnrc`, and `.yarnrc.yml`.

#### 26. `pkg/seatbelt/guards/guard_node_toolchain_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Assert `ReadOnlyWorkspace: true` produces zero `file-write*` rules, empty `result.Writable`, and omits `.npmrc` / `.yarnrc*`.

#### 27. `pkg/seatbelt/guards/guard_keychain.go` (Modify)

*   **Type / Scope**: macOS Keychain Always-Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: When `ctx.ReadOnlyWorkspace` is `true`, omit the `(allow file-write* (subpath ".../Library/Keychains"))` rule while keeping Keychain read and Security Mach lookup rules.

#### 28. `pkg/seatbelt/guards/system_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Assert `KeychainGuard` omits `file-write*` when `ctx.ReadOnlyWorkspace` is `true` and retains it when `false`.

#### 29. `pkg/seatbelt/guards/guard_git_integration.go` (Modify)

*   **Type / Scope**: Seatbelt Git Integration Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: When `ctx.ReadOnlyWorkspace` is `true`, omit `~/.gnupg` and `~/.ssh/known_hosts` `file-write*` and `result.Writable` grants.

#### 30. `pkg/seatbelt/guards/guard_git_integration_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Assert `ReadOnlyWorkspace: true` suppresses GPG and SSH `known_hosts` write grants when commit signing is configured.

#### 31. `pkg/seatbelt/guards/guard_network.go` (Modify)

*   **Type / Scope**: Seatbelt Network Guard (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Emit `(allow network-outbound (remote unix-socket (path-literal "<sock>")))` for each path variant in `ctx.AllowUnixSockets` across `"none"` and `"outbound"` (including when `AllowPorts` is non-empty).

#### 32. `pkg/seatbelt/guards/network_test.go` (Modify)

*   **Type / Scope**: Unit Test (`pkg/seatbelt/guards`)
*   **Proposed Changes**: Verify `AllowUnixSockets` emits outbound `unix-socket` `path-literal` allow rules under `network: none` and under `network: outbound` with restrictive `allow_ports` (`[5432]`).

#### 33. `pkg/seatbelt/modules/opencode.go` (Modify)

*   **Type / Scope**: OpenCode Read-Only Probed-Literal Module (`pkg/seatbelt/modules`)
*   **Proposed Changes**: Export `OpenCodeProbedOnlyModule(extraRoots ...string) seatbelt.Module` whose `Rules(ctx)` emits **only** `seatbelt.AllowLiteral(p, "file-read-data")` across `openCodeProbedPaths` for `ctx.HomeDir`, `ctx.ProjectRoot`, and `extraRoots` (`scratchDir`), with `Writable: nil, Readable: nil`.

#### 34. `internal/sandbox/sandbox.go` (Modify)

*   **Type / Scope**: Cross-Platform Sandbox Policy & Path Derivation (`internal/sandbox`)
*   **Proposed Changes**: Add `ReadOnlyWorkspace bool`, `ScratchDir string`, and `AllowUnixSockets []string` to `Policy`; propagate them in `ToSeatbeltContext`; update `DeriveGrantedPathSet` and `checkWritableNeverAllowOverlap` so `ProjectRoot` and `~/.cache` move from `Writable` to `Readable` when `ReadOnlyWorkspace` is `true`.

#### 35. `internal/sandbox/policy_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/sandbox`)
*   **Proposed Changes**: Test `ToSeatbeltContext`, `DeriveGrantedPathSet`, and `FilterEnv` (`ExplicitEnv`) with `ReadOnlyWorkspace: true`, `AgentModule: nil`, `ScratchDir`, and `AllowUnixSockets`.

#### 36. `internal/sandbox/linux.go` (Modify)

*   **Type / Scope**: Linux Landlock & bwrap Backend (`internal/sandbox`)
*   **Proposed Changes**: Propagate `ReadOnlyWorkspace` and `ScratchDir` in `landlockPolicyJSON` (`DeriveGrantedPathSet` automatically feeds `applyBwrap`'s `--ro-bind-try` / `--bind-try`), and in `RunSandboxApply` unconditionally append `collectAgentExecPaths(filepath.Clean(aideBin))` to `execPaths` so `aide __mcp-bridge` executes under Landlock even when `policy.AllowSubprocess == true`.

#### 37. `internal/sandbox/linux_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/sandbox`)
*   **Proposed Changes**: Assert `landlockPolicyJSON` round-trips `ReadOnlyWorkspace` and `ScratchDir`, `applyBwrap` mounts `ProjectRoot` via `--ro-bind-try`, and `RunSandboxApply` `execPaths` includes non-`/usr` `aideBin` when `AllowSubprocess == true`.

#### 38. `internal/session/state.go` (Modify)

*   **Type / Scope**: Persisted Session State (`internal/session`)
*   **Proposed Changes**: Add `ExtraEnvAllow []string` (`json:"extra_env_allow,omitempty"`) at `CurrentVersion = 1`; update `State.Clone` and config-free `State.Validate` (`envscrub.ValidateEnvAllowPattern(pat, false)`).

#### 39. `internal/session/state_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/session`)
*   **Proposed Changes**: Test `State` JSON round-trip confirming empty `ExtraEnvAllow` omits `"extra_env_allow"` under `DisallowUnknownFields()`, non-empty `ExtraEnvAllow` persists and clones cleanly, and invalid patterns fail `Validate()`.

#### 40. `internal/session/resume.go` (Modify)

*   **Type / Scope**: Session Resume Resolver (`internal/session`)
*   **Proposed Changes**: Add `ResolveResumeForHarness(store *Store, value, cwd, harnessName string) (ResumeResolution, error)`: call `ResolveResume(store, value, cwd)` first, and only when `value != ""` and `ResolveResume` returns `ResumeModeHarnessID`, scan `store.List()` for the newest persisted `State` matching `fsutil.SameDir(st.CWD, cwd) && st.HarnessSessionID == value && (harnessName == "" || st.Harness == harnessName)` (`ResumeModeSession`) so plain CLI `aide --resume` never regresses.

#### 41. `internal/session/resume_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/session`)
*   **Proposed Changes**: Verify `ResolveResumeForHarness` recovers an existing `Repo B` `session.State` (and its `ScopeSession` grants) by native `HarnessSessionID` (including OpenCode `ses_*`), supports `harnessName == ""`, and preserves plain `aide --resume` (`value == ""`) behavior.

#### 42. `internal/session/changeset.go` (Modify)

*   **Type / Scope**: Session ChangeSet, Control-Plane Checker, & ResumeTarget (`internal/session`)
*   **Proposed Changes**: Add `~/.local/run/aide` to `NewControlPlaneChecker` (`rwProtected`); add `EnvAllow []string`, `UnsetEnvAllow []string`, and `ResumeTarget *ResumeTarget` (`{Harness, HarnessSessionID string}`) to `ChangeSet`; update `IsEmpty`, `Validate` / `ValidateWithConfigVars` (`cfg.NeverAllowEnv` + `envscrub.ValidateEnvAllowPattern(pat, cs.Scope == ScopeProject)`, `ResumeTarget` exclusivity + `harness.IsValidSessionToken(rt.HarnessSessionID)` + `d.Launchable() && d.EligibleForProfile(profileName)`), `Apply` (setting `next.Agent = rt.Harness`, `next.Harness = rt.Harness`, `next.HarnessSessionID = rt.HarnessSessionID`, clearing `UserArgs` and `Gateway`), and `Hash` (`"changeset-v1"`).

#### 43. `internal/session/changeset_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/session`)
*   **Proposed Changes**: Test `~/.local/run/aide` `NewControlPlaneChecker` rejection, `EnvAllow`/`UnsetEnvAllow` hashing and `DD-43` scope validation, and `ResumeTarget` exclusivity + `EligibleForProfile` check + `harness.IsValidSessionToken` (`ses_*` and UUID) + `next.Agent`/`next.HarnessSessionID` preservation.

#### 44. `internal/session/proposal.go` (Create)

*   **Type / Scope**: Sandbox Proposal Schema & Scope-Aware Ceiling Validator (`internal/session`)
*   **Proposed Changes**: Define `SandboxProposal`, `ProposalItemStatus` (`SelectableChecked`, `SelectableUnchecked`, `Blocked` marshaling to `"selectable_checked"`, `"selectable_unchecked"`, `"blocked"`), `ValidateOptions` (`AllowPresetFork bool`), `ValidatedProposal`, and `ValidateProposal(proposal, scope, cfg, profileName, pathVars, opts)` enforcing `DD-30` (`NeverAllow`, `NeverAllowEnv`), `NewControlPlaneChecker`, `guards.GuardByName` `always`-guard blocks, `DD-43` (`ScrubEnv`, `env_deny`, `MatchesPinnedPattern`, `ValidateEnvAllowPattern`), custom named `sandbox: <preset>` handling (`Blocked` `"preset_fork_required"` when `!opts.AllowPresetFork`, `RequiresPresetFork = true` when `opts.AllowPresetFork`), `capability.IsHighAccess` unchecked defaults, and `CheckGuardPathWarning`.

#### 45. `internal/session/proposal_test.go` (Create)

*   **Type / Scope**: Unit & Adversarial Policy Test (`internal/session`)
*   **Proposed Changes**: Test unknown capability/guard `BlockReason`s, `never_allow`, `aide-control` (including `~/.local/run/aide`), `$HOME`, `always` guards, retired `git-remote`, pinned env keys, `clean_env: true` + `PREFIX_*` wildcards, `.aide.yaml` -> `profile` dynamic `DD-43` reclassification, custom named `sandbox: <preset>` (`AllowPresetFork: false` vs `true`, `sandbox.*` vs `capabilities`), and `[High Access]` unchecked defaults.

#### 46. `internal/sessionctl/ancestry.go` (Modify)

*   **Type / Scope**: Fail-Closed Allow-Polarity Peer-PID Ancestry Check (`internal/sessionctl`)
*   **Proposed Changes**: Add `IsDescendantOrSelf(peerPID, rootPID int, parentLookup func(int) (int, error)) bool` returning `false` whenever `peerPID <= 0 || rootPID <= 0` or on any `parentLookup` error, PID cycle, or 64-hop depth overflow (leaving existing deny-polarity `IsSelfOrDescendant` unchanged for `api.sock`).

#### 47. `internal/sessionctl/types.go` (Modify)

*   **Type / Scope**: Modal Section Normalization (`internal/sessionctl`)
*   **Proposed Changes**: Extend `NormalizeModalTarget` so `normTab == ""` infers `"sessions"` for `"history"`, and `normTab == "sessions"` accepts `"active"` and `"history"`.

#### 48. `internal/sessionctl/sessionctl_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/sessionctl`)
*   **Proposed Changes**: Verify `IsDescendantOrSelf` fails closed (`false`) on `<= 0` PIDs, `parentLookup` errors, cycles, and depth overflow while returning `true` for verified descendants, and test `NormalizeModalTarget` for `("sessions", "history")`, `("sessions", "active")`, and `("", "history")`.

#### 49. `internal/sessionhost/modal_default.go` (Modify)

*   **Type / Scope**: Sessionhost Modal Outcome Contract (`internal/sessionhost`)
*   **Proposed Changes**: Add `ModalOutcomeRelaunchTarget` and `RelaunchTarget *RelaunchTarget` (`{TargetCWD, Profile, Harness, HarnessSessionID string}`) on `ModalResult`.

#### 50. `internal/sessionhost/host.go` (Modify)

*   **Type / Scope**: Sessionhost Supervisor Loop & Restart Handler (`internal/sessionhost`)
*   **Proposed Changes**: (1) In `Host.requestRestart`, when `cs != nil && cs.ResumeTarget != nil`, unlink `$AIDE_RUNTIME_DIR/session_id`, reset `latestTrackedSessionID` to `cs.ResumeTarget.HarnessSessionID`, and skip `!switchingHarness` `trackedID` overwrites and `PrepareSwitch` handoff extraction so same-harness `ResumeTarget` switches conversations cleanly; (2) define `RelaunchTargetError` (`Target RelaunchTarget`), store `runCancel` and `relaunchErr *RelaunchTargetError` under `stateMu`, and on `ModalOutcomeRelaunchTarget`, exit modal alt-screen, record `h.relaunchErr`, and call `runCancel()` so `waitLoop` stops the active child cleanly and `Host.Run` returns `*RelaunchTargetError` *before* `syncTrackedSessionIDOnExit` or `OnExit` mutates the origin repository's `session.State`.

#### 51. `internal/sessionhost/host_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/sessionhost`)
*   **Proposed Changes**: Test same-harness `ResumeTarget` (`claude` chat A -> chat B, verifying `$AIDE_RUNTIME_DIR/session_id` unlink and zero overwrite back to A) and `ModalOutcomeRelaunchTarget` (verifying origin `session.State` preservation and `*RelaunchTargetError` return).

#### 52. `internal/agentquery/types.go` (Create)

*   **Type / Scope**: Broker Contracts & Redacted Turn Diagnostics (`internal/agentquery`)
*   **Proposed Changes**: Define `Role` (`RolePermissionAdvisor`, `RoleConversationRanker`), `SpawnSpec`, `ReadOnlySpawner`, `HelperDiag`, `Session` (6-turn `<= 32 KiB` dialogue slice + `lastDiag *HelperDiag`), `PostureSnapshot`, and `ConversationMatch`.

#### 53. `internal/agentquery/mcp_server.go` (Create)

*   **Type / Scope**: In-Process Unix-Socket MCP Server & Bridge Relay (`internal/agentquery`)
*   **Proposed Changes**: Bind `<scratch>/s` (`0600`, validated via `sessionctl.ValidateSocketPath` with immediate `<scratch>` cleanup on error), begin accepting connections after `cmd.Start()` records `helperPID > 0`, verify `sessionctl.PeerCredFromConn` UID + `sessionctl.IsDescendantOrSelf` + 256-bit `AIDE_MCP_BRIDGE_TOKEN`, serve Role A (`get_aide_posture`, `propose_sandbox_permissions`) or Role B (`search_conversations`, `get_conversation_turns`, `select_conversations`) JSON-RPC 2.0 tools (echoing negotiated `protocolVersion`, annotating tools with `readOnlyHint: true`, enforcing `<= 6` tool calls, `<= 32 KiB` response cap, `transcript.ScrubText` with live secrets), and expose `RunStdioBridge(ctx, socketPath)` supporting newline-delimited (and `Content-Length` fallback) stdio JSON-RPC framing.

#### 54. `internal/agentquery/adapters.go` (Create)

*   **Type / Scope**: Per-`Ask()` 6-Harness Runners & `agy acp` Client (`internal/agentquery`)
*   **Proposed Changes**: Implement self-contained `Session.Ask(ctx, prompt)` (`30s` deadline, empirically verified Role A / Role B argv for `claude -p --restricted`, `codex exec --ephemeral --skip-git-repo-check --ignore-user-config --ignore-rules --json -c approval_policy="never"` with closed `stdin`, `omp -p`, `opencode run --standalone --auto --format json`, `pi -p` without `--no-extensions`, and single-turn `default`-only `agy acp --gemini-dir <scratch>/gemini --dangerously-skip-permissions` refusing `fs/write_text_file`, `terminal/*`, and out-of-workspace `fs/read_text_file`, invoking `sandbox.RemapArgvFDs` before `cmd.Start()` and closing `applyRes.Close()` immediately after `cmd.Start()`, with `defer` `-pgid` `SIGTERM`->`500ms`->`SIGKILL`, socket close, and `<scratch>` + `.sb` dir removal).

#### 55. `internal/agentquery/agentquery_test.go` (Create)

*   **Type / Scope**: Hermetic Protocol, Sandbox-Boundary, & Process-Group Test (`internal/agentquery`)
*   **Proposed Changes**: Use `/tmp`-rooted short temp dirs on Darwin (`<= 103`-byte `sun_path`); test overlong `homeDir` `ValidateSocketPath` error + immediate `<scratch>` deletion, all 6 harness adapters against hermetic mock binaries/ACP servers, `RemapArgvFDs` + `applyRes.Close()` FD cleanup, `PeerCredFromConn` + fail-closed `IsDescendantOrSelf` + bad-token rejection, Role B refusal of `propose_sandbox_permissions`, `agy acp` callback refusal, `<= 6` tool-call cap, live-secret redaction, and `-pgid` grandchild reap + `<scratch>` deletion on `Esc` cancellation when a grandchild holds `stdout` open.

#### 56. `internal/launcher/runtime.go` (Modify)

*   **Type / Scope**: Ephemeral Scratch Directory & Stale Reaper (`internal/launcher`)
*   **Proposed Changes**: Add `HeadlessQueryBaseDir(homeDir)` (`~/.local/run/aide`, canonicalized and verified `0700` non-symlink) and `NewHeadlessScratchDir(homeDir)` (`hq-<pid>-<8hex>`), and extend `CleanStale` / `CleanStaleIn` to reap stale `hq-<dead-pid>-*` and `hq-sb-<dead-pid>-*` directories when `<pid>` is no longer alive.

#### 57. `internal/launcher/runtime_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/launcher`)
*   **Proposed Changes**: Verify `NewHeadlessScratchDir` creates `0700` non-symlink directories under `~/.local/run/aide` and `CleanStale` removes dead-PID `hq-<pid>-*` / `hq-sb-<pid>-*` directories while sparing live-PID ones.

#### 58. `internal/launcher/readonly_spawner.go` (Create)

*   **Type / Scope**: `ReadOnlyQuery` Sandbox & `<scratch>` Materializer (`internal/launcher`)
*   **Proposed Changes**: Implement `NewReadOnlySpawner` & `DashboardQueryDeps`: select helper harness (`State.Harness` vs `Context.Agent`); delegate gateway configs to `gateway.MaterializeHarness` (using synthetic `scratchCtx{Name: "", Profile: "hq", ConfigDirs: ...}` so `default` never writes live home configs) + `Descriptor.ApplyChoice` and MCP configs to `internal/provision/mcp` (`NewJSONFlat` with `"exposure": "direct"` on `pi`, `NewCodexTOML`, `NewOpenCodeJSON`); preserve native macOS Keychain logins silently (`claude` read-only config dir with `projects/`/`skills/`/`plugins/` denied; `codex` read-only `CODEX_HOME` with `sessions/` denied + `CODEX_SQLITE_HOME=<scratch>/codex-sqlite`; `agy --gemini-dir <scratch>/gemini` keeping real `HOME`); wire `$HOME`-relative `PI_CONFIG_DIR` (`ompProfileConfigRoot`), OpenCode `XDG_{DATA,STATE,CACHE}_HOME` (read-only cache symlinks) + `modules.OpenCodeProbedOnlyModule(scratchDir)` + `cmd.Dir = scratchDir`, and zero-write managed-Pi bootstrap `seatbelt.Module` (`BootstrapPaths()`); add `[agentBin, resolvedAgentBin, aideBin, resolvedAideBin]` (files only) to `ExtraReadable`; populate `Policy.ExplicitEnv` (including `CODEX_SQLITE_HOME`); preserve `CustomGuards: guards.CustomGuardConfigs()`, effective `Denied`/`DeniedExtra`, and `applyNeverAllowToPolicy` (`DD-30`); use `SandboxProfileBaseDir(homeDir)` `hq-sb-<pid>-<8hex>` as Darwin `.sb` `runtimeDir`; gate `AllowPorts` on `sandbox.PlatformIsolationTier(probe).PortFiltering == sandbox.PortFilteringStrict`; and enforce macOS `localhost:<port>` `ExtraAllow` / air-gap consent.

#### 59. `internal/launcher/readonly_spawner_test.go` (Create)

*   **Type / Scope**: Unit & Policy Contract Test (`internal/launcher`)
*   **Proposed Changes**: Using `/tmp`-rooted short temp dirs on Darwin, test `NewReadOnlySpawner` across all 6 harnesses (verifying synthetic `scratchCtx` on `"default"` never writes live `$HOME` configs, host Keychain/keyring extraction into `<scratch>`, OpenCode `OpenCodeProbedOnlyModule(scratchDir)` & v2 `providers.aide-<gw>`, managed-Pi bootstrap `BootstrapPaths()`, OMP `$HOME`-relative `PI_CONFIG_DIR` & `models.yml`/`mcp.json`, `Policy.ExplicitEnv` under `clean_env: true`, file-only binary `ExtraReadable`, `cfg.NeverAllow`/`Denied`/`CustomGuards` preservation, `.sb` `runtimeDir` outside `<scratch>`, `PlatformIsolationTier` `PortFilteringStrict` gating, macOS `network.mode: none` `localhost:<port>` `0`-egress rule, and air-gap consent gating).

#### 60. `internal/launcher/handoff_wire.go` (Modify)

*   **Type / Scope**: Mid-Session Handoff Wiring (`internal/launcher`)
*   **Proposed Changes**: Guard `PrepareSwitch` so `req.ChangeSet != nil && req.ChangeSet.ResumeTarget != nil` skips `handoff.Build` and calls `handoffMem.clear()`.

#### 61. `internal/launcher/handoff_wire_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/launcher`)
*   **Proposed Changes**: Verify cross-harness `ResumeTarget` clears `handoffMemory` and emits zero handoff prompt files.

#### 62. `internal/launcher/sessionhost_prepare.go` (Modify)

*   **Type / Scope**: Generation Preparation, Inspect Warnings, & Scope Persistence (`internal/launcher`)
*   **Proposed Changes**: Include `len(cs.EnvAllow) > 0 || len(cs.UnsetEnvAllow) > 0` in `hasSandboxMutations`; apply `EnvAllow`/`UnsetEnvAllow` in `applyChangeSetToSandboxPolicy`; include `sandboxCfg.EnvAllow` in `makeBuildInspect` `Effective.CredWarnings`; clear `handoffMem` inside `makePrepareGenerationWithCache` when `cs != nil && cs.ResumeTarget != nil`; honor `cs.ResumeTarget.Harness` in `agentForGen`; and emit `ResumeIDArgs(cs.ResumeTarget.HarnessSessionID)` on `ResumeTarget` restarts.

#### 63. `internal/launcher/doctor_eval.go` (Modify)

*   **Type / Scope**: Disk, Live, & Staged Doctor Evaluation (`internal/launcher`)
*   **Proposed Changes**: Wire effective `EnvAllow` (`sb.Config.EnvAllow` + `st.ExtraEnvAllow` + `cs.EnvAllow`) through `evaluateDoctorDirectory`, `hasCapOrSandboxChange`, `evaluateStagedFindings` (`stagedState`), `stagedCredWarnings` (even when `len(cs.WithCaps) == 0`), and `evaluateStateOverrides` (`hasOverrides` + `CredentialWarnings` even when `ovRes.Caps == nil`).

#### 64. `internal/launcher/status_snapshot.go` (Modify)

*   **Type / Scope**: Status & Posture Snapshot Builder (`internal/launcher`)
*   **Proposed Changes**: Include effective `resolvedSandbox.EnvAllow` (which incorporates `st.ExtraEnvAllow`) in `BuildStatusSnapshot` `CredentialWarnings` even when zero capabilities are active, so `aide status` and `Ctrl+]` Tab 5 Posture reflect `env_allow` credential warnings.

#### 65. `internal/launcher/status_snapshot_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/launcher`)
*   **Proposed Changes**: Assert `BuildStatusSnapshot` reports `CredentialWarnings` for profile/project `sandbox.env_allow` and live `State.ExtraEnvAllow` entries when `Capabilities` is empty.

#### 66. `internal/launcher/launcher.go` (Modify)

*   **Type / Scope**: Top-Level Launch & Iterative Cross-Directory Relaunch (`internal/launcher`)
*   **Proposed Changes**: Add `applySessionSandboxOverridesWithEnv` (filtering `st.ExtraEnvAllow` against `NeverAllowEnv` while keeping the 5-arg `applySessionSandboxOverrides` wrapper); call `session.ResolveResumeForHarness(store, l.Resume, cwd, cfg.HarnessOf(agentOverride))` when `l.ResumeSet` is true; and handle `*sessionhost.RelaunchTargetError` in an iterative relaunch loop normalizing `l.ConfigDir`/`l.PrefsPath`, cleaning up `Repo A` handles, preserving same-profile `secretCache`, clearing `Repo A` CLI overrides (`extraArgs`, `withCaps`, `withoutCaps`, `VariantOverrides`, incompatible `Credentials`), setting `agentOverride = rel.Harness` (`origAgentOverride = rel.Harness`), `os.Chdir`ing to `rel.TargetCWD`, printing the shell-return notice, and launching `Repo B` with canonical `applyTrustGate`.

#### 67. `internal/launcher/resume_test.go` (Modify)

*   **Type / Scope**: Integration Unit Test (`internal/launcher`)
*   **Proposed Changes**: Test cross-directory `RelaunchTargetError` iterative relaunch (both with an existing `Repo B` `session.State` and after `Repo B` `session.State` pruning, verifying `agentOverride = rel.Harness` launches `codex` rather than `Repo B`'s default `claude` agent), confirming `Repo A`'s `session.State` stays intact, same-profile `secretCache` is reused (`0` extra decrypt calls), `Repo B`'s `.aide.yaml` `applyTrustGate` runs, and a subsequent `.aide.yaml` save in `Repo B` writes to `Repo B/.aide.yaml`.

#### 68. `internal/launcher/modal_runner.go` (Modify)

*   **Type / Scope**: Mid-Session Modal Runner Wiring (`internal/launcher`)
*   **Proposed Changes**: Add `newModalRunnerWithCache` (preserving the 3-arg `newModalRunner` wrapper) injecting `ReadOnlySpawner` (reusing `sessionSecretCache`), `transcript` profile session loader, and `ModalOutcomeRelaunchTarget` translation into `modal.Deps` (reusing existing `Deps.ApplyDirectoryGrants`).

#### 69. `internal/launcher/dashboard_runner.go` (Modify)

*   **Type / Scope**: Embedded (`O`) Dashboard Runner Wiring (`internal/launcher`)
*   **Proposed Changes**: Attach `DashboardQueryDeps` (`ReadOnlySpawner` reusing `sessionSecretCache` + profile posture builder) when opening `dashboard` embedded inside `sessionhost`.

#### 70. `internal/launcher/launch_hud.go` (Modify)

*   **Type / Scope**: Pre-Launch HUD Snapshot & (`c`) Dashboard Wiring (`internal/launcher`)
*   **Proposed Changes**: Include `sandboxCfg.EnvAllow` in `buildLaunchSnapshot` `CredentialWarnings`, and attach `DashboardQueryDeps` (with lazy `yubikey.Modal` SOPS unlock) in `buildPreLaunchDashboardConfig`.

#### 71. `internal/tui/permchat/model.go` (Create)

*   **Type / Scope**: Shared BubbleTea Permission Assistant Sub-Model (`internal/tui/permchat`)
*   **Proposed Changes**: Built on `tui.FilterList`, `tui.Banner`, and `tui.MiddleEllipsizePath`: render directly toggleable zero-LLM `DetectProject` + `ObservedEPERMs` grant chips, prompt input (`IsCapturingInput()`), air-gap consent prompt when required, spinner/`Esc` cancel, `SelectableChecked` (`[x]`) / `SelectableUnchecked` (`[ ]` `[High Access]`) / `Blocked` checklist, `s:scope` dynamic re-validation (hidden when locked to `ScopeProfile` in `aide config`), and `d:details` redacted error drawer.

#### 72. `internal/tui/permchat/model_test.go` (Create)

*   **Type / Scope**: 4-Width Visual & Interaction Test (`internal/tui/permchat`)
*   **Proposed Changes**: Assert 4-tier responsive rendering (`40×12`, `80×24`, `120×34`, `180×45`) + `NO_COLOR=1`, zero-LLM chip staging when `Ask()` is disabled, `[High Access]` unchecked defaults, `Blocked` non-selectability, `s:scope` dynamic `DD-43` transitions, air-gap consent cancel/accept, and `IsCapturingInput()` shortcut suppression.

#### 73. `internal/tui/convsearch/model.go` (Create)

*   **Type / Scope**: Shared BubbleTea Conversation Search Sub-Model (`internal/tui/convsearch`)
*   **Proposed Changes**: Built on `tui.FilterList`, `tui.Banner`, and `tui.MiddleEllipsizePath`: render `<50ms` `Gear 0` conversation list, async OpenCode hydration `tea.Cmd`, `/` multi-token filter, `?` `Gear 1` natural-language MCP search (with air-gap consent check and `d:details` error drawer), live `sessionctl.Discover` collision warning, same-directory vs. cross-directory continuation confirmation preview, and provenance/truncation footer.

#### 74. `internal/tui/convsearch/model_test.go` (Create)

*   **Type / Scope**: 4-Width Visual & Interaction Test (`internal/tui/convsearch`)
*   **Proposed Changes**: Assert 4-tier responsive rendering (`40×12`, `80×24`, `120×34`, `180×45`) + `NO_COLOR=1`, `<50ms` `Gear 0` filtering, async OpenCode merge, `Gear 1` ranking highlight, live-peer collision warning, cross-profile rejection, and `Esc` unwind order.

#### 75. `internal/tui/modal/types.go` (Modify)

*   **Type / Scope**: Modal Dependency Contracts (`internal/tui/modal`)
*   **Proposed Changes**: Add `RelaunchTarget` struct and `AgentQuery` / `SessionSearch` hooks on `modal.Deps`.

#### 76. `internal/tui/modal/draft.go` (Modify)

*   **Type / Scope**: Modal Draft Staging (`internal/tui/modal`)
*   **Proposed Changes**: Add staging mutators on `DraftState` (which embeds `ChangeSet session.ChangeSet`) and include `EnvAllow`, `UnsetEnvAllow`, and `ResumeTarget` in `ChangeCount()`, `ChangeSetPtr()`, and `cloneChangeSet()` so standalone `EnvAllow` and `ResumeTarget` selections satisfy `HasPendingChanges()`.

#### 77. `internal/tui/modal/resume_preview.go` (Modify)

*   **Type / Scope**: Modal Diff & Resume Command Preview (`internal/tui/modal`)
*   **Proposed Changes**: Render `EnvAllow`, `UnsetEnvAllow`, and `ResumeTarget` in `BuildChangeDiff`, and update `BuildResumePreviewWithDefault` so `cs.ResumeTarget != nil` previews `targetDesc.Resume.ResumeIDArgs(cs.ResumeTarget.HarnessSessionID)`.

#### 78. `internal/tui/modal/resume_preview_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/tui/modal`)
*   **Proposed Changes**: Assert `BuildChangeDiff` and `BuildResumePreviewWithDefault` output for `EnvAllow`/`UnsetEnvAllow` and same-harness / cross-harness / OpenCode `ses_*` `ResumeTarget` changesets.

#### 79. `internal/tui/modal/tab_permissions.go` (Modify)

*   **Type / Scope**: `Ctrl+]` `1:Tools & Folders` Tab (`internal/tui/modal`)
*   **Proposed Changes**: Bind `?:ask agent` (preserving `g`/`G` jump navigation) opening `permchat.Model` (`AllowPresetFork: false`), stage confirmed proposals and `DirectoryGrantIntent`s into `DraftState.DirectoryGrants` (for post-confirmation `Deps.ApplyDirectoryGrants`), and transition to diff confirmation.

#### 80. `internal/tui/modal/tab_sessions.go` (Modify)

*   **Type / Scope**: `Ctrl+]` `4:Sessions` Tab (`internal/tui/modal`)
*   **Proposed Changes**: Render `[Active]  History` via `tui.RenderSectionPills` switched via `[` / `]`, keeping `sessionctl` peer inspection on `Active` and lazily initializing `convsearch.Model` when `History` becomes active.

#### 81. `internal/tui/modal/modal.go` (Modify)

*   **Type / Scope**: Root Modal Controller (`internal/tui/modal`)
*   **Proposed Changes**: Add `OutcomeRelaunchTarget` and `Result.RelaunchTarget`; include `EnvAllow`/`UnsetEnvAllow` (Tab 0) and `ResumeTarget` (Tab 3) in `navTabCounts()`; add `case 3:` (`m.sessions`) and Tab 0 `permchat` delegation in `activeTabCanConsumeEnter()` and `clearActiveTabFilter()` (`Esc`); honor `IsCapturingInput()`, pause `ValidateTimeout` during active prompts/queries, cancel active `Ask()` contexts before `OutcomeOpenDashboard` (`O`) or close, and activate `History` lazily when `InitialSection == "history"`.

#### 82. `internal/tui/modal/modal_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/tui/modal`)
*   **Proposed Changes**: Test `?:ask agent` staging (including `EnvAllow`-only proposal `ChangeCount() > 0`) -> `BuildChangeDiff` (verifying `g`/`G` list jump still works), `[`/`]` switching and lazy `History` load in `4:Sessions`, `Enter`/`Esc` routing on `History`, same-directory `ResumeTarget` `OutcomeRestart`, and cross-directory `OutcomeRelaunchTarget`.

#### 83. `internal/tui/dashboard/types.go` (Modify)

*   **Type / Scope**: Dashboard Config & Dependency Contracts (`internal/tui/dashboard`)
*   **Proposed Changes**: Add `AgentQuery` / `PostureBuilder` hooks onto `dashboard.Deps`.

#### 84. `internal/tui/dashboard/stage.go` (Modify)

*   **Type / Scope**: Dashboard Staged Profile Edits (`internal/tui/dashboard`)
*   **Proposed Changes**: Add helper staging a confirmed `ScopeProfile` `ValidatedProposal` (`capabilities`, `readable_extra`, `writable_extra`, `denied_extra`, `network`, `env_allow`, `unguard`) into `configStage` (including custom named `sandbox: <preset>` inline-fork detachment when `RequiresPresetFork` is confirmed).

#### 85. `internal/tui/dashboard/view_tools.go` (Modify)

*   **Type / Scope**: `aide config` `Tools & Integrations` View (`internal/tui/dashboard`)
*   **Proposed Changes**: Bind `?:ask agent` opening `permchat.Model` (`ScopeProfile`, `AllowPresetFork: true`), staging confirmed items into `configStage` and opening `w` `reviewModal`.

#### 86. `internal/tui/dashboard/view_access.go` (Modify)

*   **Type / Scope**: `aide config` `Access & Isolation` View (`internal/tui/dashboard`)
*   **Proposed Changes**: Bind `?:ask agent` opening the same `ScopeProfile` `permchat.Model` overlay.

#### 87. `internal/tui/dashboard/dashboard.go` (Modify)

*   **Type / Scope**: `aide config` Root Shell (`internal/tui/dashboard`)
*   **Proposed Changes**: Route messages and `IsCapturingInput()` for the `permchat` overlay, connect lazy SOPS unlock to `yubikey.Modal`, and keep the existing 9-route navigation model unchanged.

#### 88. `internal/tui/dashboard/spa_profile_views_test.go` (Modify)

*   **Type / Scope**: Unit Test (`internal/tui/dashboard`)
*   **Proposed Changes**: Test `?:ask agent` on `Tools & Integrations` and `Access & Isolation` staging into `configStage` -> `reviewModal` (including preset-fork staging and `g`/`G` list jump preservation) while confirming `spa_shell_test.go`'s 9-route invariant stays intact.

#### 89. `cmd/aide/config.go` (Modify)

*   **Type / Scope**: Standalone `aide config` Entrypoint (`cmd/aide`)
*   **Proposed Changes**: Wire `launcher.DashboardQueryDeps` (with lazy `yubikey.Modal` SOPS unlock) into `runStandaloneDashboard` / `cmdDashboardDeps` so `?:ask agent` works in standalone `aide config`.

#### 90. `cmd/aide/config_test.go` (Modify)

*   **Type / Scope**: Unit Test (`cmd/aide`)
*   **Proposed Changes**: Assert standalone `aide config` wires non-nil `AgentQuery` / `PostureBuilder` hooks into `dashboard.Deps`.

#### 91. `cmd/aide/hook.go` (Modify)

*   **Type / Scope**: Hook CLI Entrypoint (`cmd/aide`)
*   **Proposed Changes**: Return `nil` (exit `0`) immediately at the top of `aide hook` subcommands when `os.Getenv("AIDE_HEADLESS_QUERY") == "1"`, and replace local duplicate `isValidHookSessionID` with `harness.IsValidSessionToken`.

#### 92. `cmd/aide/hook_test.go` (Modify)

*   **Type / Scope**: Unit Test (`cmd/aide`)
*   **Proposed Changes**: Assert `AIDE_HEADLESS_QUERY=1` short-circuits hook execution with zero state/socket side effects.

#### 93. `cmd/aide/mcp_bridge.go` (Create)

*   **Type / Scope**: Hidden Internal MCP Stdio-to-Socket Relay Command (`cmd/aide`)
*   **Proposed Changes**: Define `mcpBridgeCmd()` registering hidden `aide __mcp-bridge --socket <path>` (`Hidden: true`, `SilenceUsage: true`) delegating to `agentquery.RunStdioBridge`.

#### 94. `cmd/aide/commands.go` (Modify)

*   **Type / Scope**: Root CLI Command Wiring (`cmd/aide`)
*   **Proposed Changes**: Attach `mcpBridgeCmd()` to the root `aide` command.

#### 95. `cmd/aide/session.go` (Modify)

*   **Type / Scope**: `aide session` CLI (`cmd/aide`)
*   **Proposed Changes**: Add `aide session history [--profile <name>]` opening standalone `convsearch.Model` for the resolved/selected profile and, on selection, normalizing `ConfigDir`/`PrefsPath`, `os.Chdir`ing to `TargetCWD`, and invoking `Launcher.Launch(targetCWD, selected.Harness, nil, ...)` with `agentOverride = selected.Harness`, `Profile`, `Resume`, and `ResumeSet: true` (while `aide session open --tab sessions --section history` and `aide session open --section history` work via `NormalizeModalTarget`).

#### 96. `cmd/aide/session_confirm.go` (Modify)

*   **Type / Scope**: ChangeSet CLI Flags & Summary Formatter (`cmd/aide`)
*   **Proposed Changes**: Add `--env-allow` / `--unset-env-allow` to `changeSetFlags` (`aide session stage` / `aide session apply`) and render `EnvAllow`, `UnsetEnvAllow`, and `ResumeTarget` in `formatChangeSetSummary`.

#### 97. `cmd/aide/session_test.go` (Modify)

*   **Type / Scope**: Unit Test (`cmd/aide`)
*   **Proposed Changes**: Test `--env-allow`/`--unset-env-allow` staging, `formatChangeSetSummary` for `EnvAllow` and `ResumeTarget`, `aide session open --section history` target normalization, and `aide session history` flag and `agentOverride` wiring.

#### 98. `.testcoverage.yml` (Modify)

*   **Type / Scope**: Coverage Gate Configuration
*   **Proposed Changes**: Add `threshold: 80` overrides for `internal/transcript`, `internal/session`, and `internal/agentquery` alongside existing `80%` security-critical overrides (`pkg/seatbelt`, `internal/sandbox`, `internal/secrets`, `internal/config`).

#### 99. `DESIGN.md` (Modify)

*   **Type / Scope**: Architecture & Design Decisions Document
*   **Proposed Changes**: Record `DD-45` covering the host-backed `ReadOnlyQuery` `<scratch>/s` MCP bridge (`~/.local/run/aide/hq-*` under `aide-control`), `ExtraEnvAllow` session parity, and `ResumeTarget` / `RelaunchTargetError` continuation split.

#### 100. `AGENTS.md` (Modify)

*   **Type / Scope**: Repository Agent Workflow Rules
*   **Proposed Changes**: Update the `DESIGN.md` doc-sync range reference to `DD-1..DD-45`.

#### 101. `docs/cli-reference.md` (Modify)

*   **Type / Scope**: CLI Reference Documentation
*   **Proposed Changes**: Document `aide session history [--profile <name>]`, `aide session open --section history`, and `--env-allow` / `--unset-env-allow` on `aide session stage`/`apply`.

#### 102. `docs/sessions.md` (Modify)

*   **Type / Scope**: Session Management Documentation
*   **Proposed Changes**: Document `Ctrl+]` `4:Sessions` (`[Active]  History`), Two-Gear (`Gear 0` / `Gear 1`) profile-scoped search, `default`-only `agy` support, and same-directory vs. cross-directory continuation behavior.

#### 103. `docs/profiles.md` (Modify)

*   **Type / Scope**: Profiles Documentation
*   **Proposed Changes**: Document per-profile harness eligibility for headless query and conversation search (5 isolated harnesses on named profiles, +`agy` on `default` with `SourceMatch` workspace filtering).

#### 104. `docs/configuration.md` (Modify)

*   **Type / Scope**: Configuration Documentation
*   **Proposed Changes**: Document `?:ask agent` Permission Assistant in `aide config` (`ScopeProfile`) and `Ctrl+]` (`session` / `.aide.yaml` / `profile`), toggleable zero-LLM chips, and `extra_env_allow` session parity.

#### 105. `docs/sandbox.md` (Modify)

*   **Type / Scope**: Sandbox Documentation
*   **Proposed Changes**: Document the `ReadOnlyQuery` sandbox posture (`~/.local/run/aide` `aide-control` guard, read-only toolchain/cache downgrades), air-gap (`network.mode: none`) macOS `localhost:<port>` / consent behavior, and scope-aware proposal ceiling badges.

#### 106. `docs/provisioning.md` (Modify)

*   **Type / Scope**: Provisioning Documentation
*   **Proposed Changes**: Note reuse of `internal/provision/mcp` for ephemeral `<scratch>` MCP configs, suppression of user MCP servers/skills/plugins and `aide hook` (`AIDE_HEADLESS_QUERY=1`) inside `ReadOnlyQuery` helpers, and post-confirmation `ApplyDirectoryGrants` execution on folder proposals.

#### 107. `docs/designs/SITEMAP.md` (Modify)

*   **Type / Scope**: Design Index
*   **Proposed Changes**: Register `harness-query-and-conversation-search.md` with the finalized component list and summary.

### Verification Plan

*   **Compilation & Static Vet**: `make build && make vet`
*   **Unit & Hermetic Protocol/Threat-Model Suite (`-race`)**: `make test/unit-only` covering:
    1.  Hermetic mock binaries and mock `agy acp` server across all 6 harnesses (`claude`, `codex`, `omp`, `opencode`, `pi`, `agy`) using `/tmp`-rooted short temp dirs on Darwin (`<= 103`-byte `sun_path`), plus an overlong-`homeDir` `ValidateSocketPath` failure test verifying immediate `<scratch>` deletion; verify zero writes to live profile directories, Linux `sandbox.RemapArgvFDs` + `applyRes.Close()` FD cleanup, zero mutation of `$AIDE_RUNTIME_DIR/session_id`, fail-closed `IsDescendantOrSelf` + token checks on `<scratch>/s`, refusal of `agy acp` `fs/write_text_file` and `terminal/create` callbacks, and `-pgid` grandchild reap + `<scratch>` deletion on `Esc` cancellation when a grandchild holds `stdout` open.
    2.  Seatbelt & Landlock `ReadOnlyQuery` tests verifying `~/.local/run/aide` `aide-control` protection (sibling `hq-*` isolation + `(literal "<runDir>")` `file-read-data`-only ancestor probe visibility), `cfg.NeverAllow`/`Denied`/`CustomGuards` enforcement, Darwin `.sb` `runtimeDir` outside `<scratch>`, `<scratch>/s` connectivity under `allow_ports: [5432]` and `network.mode: none`, read-only downgrades across `FilesystemGuard`, `NodeToolchainGuard` (`~/.nvm`, `~/.fnm`, `.npmrc` omitted), `KeychainGuard`, and `GitIntegrationGuard`, `Policy.ExplicitEnv` preservation under `clean_env: true`, file-only binary `ExtraReadable` grants + `OpenCodeProbedOnlyModule` + managed-Pi bootstrap `BootstrapPaths()`, `PlatformIsolationTier` `PortFilteringStrict` gating, macOS `network.mode: none` `localhost:<gatewayPort>` `0`-egress rule, and air-gap consent before remote/Linux egress.
    3.  Gateway & auth `<scratch>` materialization tests verifying synthetic `scratchCtx` `gateway.MaterializeHarness` (never touching live `$HOME` configs on `"default"`) + `internal/provision/mcp` output and host Keychain/keyring extraction into writable `<scratch>` across `opencode` (v2 plural `providers.aide-<gw>`, `XDG_*`), `omp` (`$HOME`-relative `PI_CONFIG_DIR`, `models.yml`, `mcp.json`), `codex` (`config.toml` + `auth.json` keyring/file modes), `pi` (`models.json`, `mcp.json`), `claude` (`--restricted` Keychain/file/gateway modes), and `agy` (`mcpServers` `AIDE_MCP_BRIDGE_TOKEN`).
    4.  Adversarial `propose_sandbox_permissions` tests covering unknown capability/guard `BlockReason`s, `never_allow` / `never_allow_env`, `aide-control` (`~/.local/run/aide`), `always` guards, pinned env keys, `clean_env: true` + `PREFIX_*` wildcards, custom named `sandbox: <preset>` (`AllowPresetFork: false` vs `true`, `sandbox.*` vs `capabilities`), `.aide.yaml` -> `profile` dynamic `DD-43` reclassification, and `CredentialWarnings` parity across `doctor_eval.go`, `status_snapshot.go`, `launch_hud.go`, and `makeBuildInspect`.
    5.  Profile isolation & `default`-profile workspace filter tests verifying `agy` is excluded on named profiles, `default` excludes workspaces matching a named profile's `match.path` or `match.remote` (via `aidectx.FileGitRemotes` across repo roots, subdirectories, and linked worktrees' `<gitdir>/commondir`, plus fail-closed deleted-dir/invalid-worktree handling) while keeping unbound `SourceDefault` workspaces even when `default_profile: work` is set, Role B cannot call `propose_sandbox_permissions`, `>32 MiB` `.jsonl` files return recent trailing-window turns, and `transcript.ScrubText` strips live `sessionSecretCache` values from every MCP response.
    6.  Continuation & `ExtraEnvAllow` round-trip tests verifying untouched `session.State` v1 files omit `extra_env_allow` under `DisallowUnknownFields()`, same-directory `ResumeTarget` works for **both** cross-harness and same-harness switches and OpenCode `ses_*` IDs (`ChangeCount() > 0`, clearing `handoffMemory` and `$AIDE_RUNTIME_DIR/session_id`), and cross-directory `RelaunchTargetError` / `aide session history` passes `agentOverride = target.Harness`, preserves `Repo A`'s `session.State`, reuses same-profile `secretCache`, recovers `Repo B`'s existing `session.State` via `ResolveResumeForHarness` (without regressing plain `aide --resume`), runs `Repo B`'s `.aide.yaml` `applyTrustGate`, and writes subsequent `.aide.yaml` edits to `Repo B/.aide.yaml`.
    7.  4-width TUI visual invariant tests (`40×12`, `80×24`, `120×34`, `180×45`) + `NO_COLOR=1` for `permchat` (`?:ask agent`, zero-LLM chips, `g`/`G` jump preserved) and `convsearch` (lazy `History` load, `[`/`]` pills), plus `aide config` 9-route `spa_shell_test.go` regression check.
*   **Static Analysis & Security Scanners**: `make lint && make security/gosec && make security/vuln` (zero warnings).
*   **Test Coverage Gate**: `make test/coverage` (enforcing `.testcoverage.yml` thresholds, including `80%+` on `pkg/seatbelt`, `internal/sandbox`, `internal/config`, `internal/secrets`, `internal/transcript`, `internal/session`, and `internal/agentquery`).
*   **End-to-End Integration**: `make test/e2e` and `/gate:check` (5-Boundary Sandbox Threat-Model Sweep, Ponytail review, refactoring scan, and doc-sync audit).

### Evidence & Review Record

*   **Analyzed Scope & Code Revision:** `github.com/jskswamy/aide` (`main` @ `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47`; `codebase-memory-mcp` `moderate` index @ `98f1e087cd6a208ab2edce5669370a1d902aab33` + direct source verification @ `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47` across `internal/harness`, `internal/handoff`, `internal/usage`, `internal/context`, `internal/gateway`, `internal/provision/mcp`, `internal/session`, `internal/sessionctl`, `internal/sessionhost`, `internal/launcher`, `internal/sandbox`, `pkg/seatbelt`, `internal/config`, `internal/tui`, `Makefile`, and `cmd/aide`). Uncommitted working-tree edits are limited to this design document and `docs/designs/SITEMAP.md`.
*   **Coverage Gaps:** None blocking design; upstream `gemini` (`GEMINI_CLI_HOME`) and `copilot` local session schemas are out of scope for v1.
*   **Review Mode & Authorization:** `Full` (default — uninterrupted EGM Stages 5–9 + Ponytail proposed-design review), explicitly selected by user; user reviewed Pass-1 consolidated findings (`B1`–`B7`, `M1`–`M5`, `N1`–`N2`) and authorized applying all fixes and re-reviewing.
*   **Completed Review Outcomes & Finding Dispositions:**
    *   Pass-1 `B1`–`B7`, `M1`–`M5`, `N1`–`N2`: **Fixed** (4-package consolidation, self-contained per-`Ask()` lifecycle, zero persistent snippet cache, `opencode run --standalone`, `<scratch>` under `~/.local/run/aide`, `EnvAllow`/`ExtraEnvAllow` parity, `aide config` 9-route preservation + `aide session history`, and cross-directory `Launcher.Launch` continuation).
    *   Pass-2 & Pass-3 sandbox, auth, & platform contracts (host Keychain/keyring extraction into writable `<scratch>/claude` & `<scratch>/codex`, synthetic `scratchCtx` `gateway.MaterializeHarness` + `internal/provision/mcp` reuse, `OpenCodeProbedOnlyModule` + zero-write managed-Pi `BootstrapPaths()` `seatbelt.Module`, Linux `sandbox.RemapArgvFDs` + `applyRes.Close()`, file-only binary `ExtraReadable` grants, `Policy.ExplicitEnv` under `clean_env`, `cfg.NeverAllow`/`Denied`/`CustomGuards` + `SandboxProfileBaseDir` `.sb` isolation, `aide-control` `~/.local/run/aide` guard + fail-closed allow-polarity `IsDescendantOrSelf`, `NodeToolchainGuard`/`KeychainGuard` read-only downgrades, `PlatformIsolationTier` `PortFilteringStrict` gating, and macOS `network.mode: none` `localhost:<port>` `0`-egress rule): **Fixed**.
    *   Pass-2 & Pass-3 continuation, codebase symbol, & TUI contracts (`harness.IsValidSessionToken` for OpenCode `ses_*`, same-harness `ResumeTarget` `$AIDE_RUNTIME_DIR/session_id` unlink & `trackedID` preservation in `sessionhost`, `agentOverride = target.Harness` forwarding + iterative `Launcher.Launch` relaunch preserving `secretCache` + `ResolveResumeForHarness` calling `ResolveResume` first, pure-Go `aidectx.FileGitRemotes` with ancestor + worktree `commondir` resolution, `CredentialWarnings` `EnvAllow` parity across `doctor_eval`/`status_snapshot`/`launch_hud`/`makeBuildInspect`, `DraftState` `ChangeCount()`/`cloneChangeSet()`, `?:ask agent` preserving `g`/`G` list jump, toggleable zero-LLM chips, `AllowPresetFork` `Ctrl+]` vs `aide config`, complete 107-file allowlist, `aide session open`, trailing-`32 MiB` `ExtractTurns`, lazy `History` load, and Darwin `/tmp` `sun_path` test helpers): **Fixed**.
    *   EGM Stage 6 (`egm-comprehension`), Stage 7/9 (`egm-structural`, `egm-style`), and Stage 5/8 (`egm-zoom-out`) verified **`0` Blockers, `0` Majors** in Pass-3; Pass-4 final verification confirms **`0` Blockers, `0` Majors** across `egm-inventive-catalyst`, `egm-design`, `egm-implementation-readiness`, `egm-codebase-details`, and `ponytail-review`.
*   **Live Empirical Spike Proof (2026-12-17, macOS `sandbox-exec`):** Verified end-to-end unattended `get_aide_posture` + `propose_sandbox_permissions` MCP tool round-trips over `<scratch>/s` (`56` bytes) with `0` session-store leaks and `0` macOS Keychain ACL popups across all 6 installed binaries: `claude` `2.1.348` (`4.55s`, `1691->1691`), `codex` `0.178.0` (`12.81s`, `0->0`), `omp` `19.7.0` (`11.95s`, `49->49`), `opencode` `2.5.1` (`4.57s`, `7->7`), `pi` `1.10.0` (`8.64s`, `115->115`), and `agy` `1.5.31` (`21.21s`, `1252->1252`, ACP `protocolVersion: 1` + `--gemini-dir`). All 6 spoke newline-delimited JSON-RPC 2.0 (`2025-11-25` / `2025-06-18`).
*   **Review Status:** Approved — all 9 required `Full`-mode reviewers (`egm-zoom-out`, `egm-inventive-catalyst`, `egm-comprehension`, `egm-design`, `egm-structural`, `egm-style`, `egm-implementation-readiness`, `egm-codebase-details`, and `ponytail-review`) passed verification re-review with `0` open Blockers and `0` open Majors; live 6-harness spike passed 6/6; final user approval recorded on 2026-12-17 (`HEAD` `69e98afa5d9b81eb1d142f970d3ec8af15fc4d47`).

--------------------------------------------------------------------------------

<!-- Provenance: Indicates initial structural drafting via EGM. -->

*Drafted with EGM*
