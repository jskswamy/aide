# Pure-Go Conversation Library (`pkg/conversation`) Design

- **Status:** Approved (Full Review Complete — 2026-12-19)
- **Target Branch:** `feat/front-running-resume-and-chat-config` (`HEAD: 356ed69`)

---

## 1. Context, Glossary & Problem Statement

### Domain Glossary
- **`aide`**: A sandboxed CLI launcher and PTY session host for 12 AI coding assistants (`agy`, `aider`, `amp`, `claude`, `codex`, `copilot`, `cursor-agent`, `gemini`, `goose`, `omp`, `opencode`, `pi`; see [DESIGN.md](../../../DESIGN.md) `DD-35`). Eight of these 12 harnesses (`agy`, `aider`, `claude`, `codex`, `gemini`, `omp`, `opencode`, `pi`) persist local transcript stores handled by `pkg/conversation`.
- **Harness / Assistant**: A coding-agent CLI tool managed by `aide` ("harness" in Go internals; "assistant" in user-facing UI chrome).
- **Profile & `SelectsConfigDir()`**: A named isolation scope (e.g., `default`, `work`; see [docs/profiles.md](../../../docs/profiles.md)) with its own credentials, harness configuration directories, gateways, and OS sandbox rules. Repositories map to a profile via `path` or git `remote` match rules (`internal/context/`). `profileCtx.SelectsConfigDir()` is true when a profile isolates its own per-profile config directory (such as `~/.claude-work`), and false when it uses the harness's shared global state (note: on Linux, sandboxed shared-profile Claude launches redirect state to `~/.config/aide/claude`, so shared profiles check both `~/.config/aide/claude` and `~/.claude`).
- **`EligibleForProfile`**: Profile eligibility rule (`internal/harness/harness.go`): `claude`, `codex`, `omp`, `opencode`, and `pi` support isolated per-profile directories on every profile, whereas Antigravity (`agy`) uses a global `~/.gemini/antigravity-cli` store and is eligible only on the `default` profile. `gemini` and `aider` participate in single-session `ReadTurns` handoff rather than profile-wide multi-folder listing.
- **Store (`conversation.Store`)**: The explicit directory roots (`Roots`), SQLite database file paths (`DBPaths`), and optional relative history filename (`HistoryFile`) where one harness persists session transcripts for a single profile.
- **Provider / ListProvider / MetaProvider**: Per-harness interfaces in `pkg/conversation`. All 8 adapters implement `Provider` (`Name` and `ReadTurns`); the 6 listable adapters (`claude`, `agy`, `opencode`, `pi`, `omp`, `codex`) implement `ListProvider` (`List`); and the 3 `aide usage`-enriched adapters (`claude`, `pi`, `codex`) implement `MetaProvider` (`LookupMeta`).
- **Catalog (`conversation.Catalog`)**: An immutable registry of `Provider` adapters that fans out `List` concurrently across listable providers, deduplicates and sorts results deterministically, and dispatches `ReadTurns`, `LookupMeta`, `Score`, and `Filter`.
- **Turn (`conversation.Turn`)**: One chronological conversational item extracted by `ReadTurns`, carrying `Role` (`"user"`, `"assistant"`, `"summary"`, or `"transcript"`), unwrapped markdown `Text`, and optional `ToolNames`.
- **Sidechain / Subagent**: An internal child conversation spawned by a parent session (Claude `subagents/agent-*.jsonl` or `isSidechain: true`, Antigravity `parent_conversation_id != ""` or `agent_name != ""`, OpenCode `parent_id IS NOT NULL`, Pi `<session>/<run>/run-0/session.jsonl`, Codex `attached_thread_parent_id IS NOT NULL`). Subagents are excluded from user-resumable conversation lists.
- **Compaction Boundary**: A marker written when a harness summarizes older context (`compact_boundary`/`isCompactSummary` in Claude, `compaction`/`branch_summary` in Pi/OMP, `compaction` in OpenCode, `compacted` in Codex, `CHECKPOINT` in Antigravity). `ReadTurns` returns only the latest compaction summary (`Role: "summary"`) plus subsequent turns.
- **Ghost Session & Trivial Ping**: A **ghost session** is an empty transcript file or DB row with zero user turns and zero assistant prose turns. A **trivial ping** is a 1–2 turn throwaway session containing only lifecycle commands or one-word probes (`hi`, `exit`, `/clear`, `:q!`, `/mcp`) with no substantive user request.
- **`sessionhost` & `VTFallback`**: `internal/sessionhost` supervises the active child assistant inside a pass-through PTY with a shadow virtual terminal ([DESIGN.md](../../../DESIGN.md) `DD-34`, `DD-41`). When a mid-session cross-harness handoff finds zero on-disk turns for the active session, `handoff.Build` falls back to `VTFallback` (the live virtual-terminal screen buffer).
- **UI & CLI Surfaces**: **Launchpad** (`internal/tui/convsearch`, opened by bare `aide`, `aide resume`, and legacy deprecated `aide session history` in `cmd/aide/session.go`), **`Ctrl+]` `2 Switch`** (`internal/tui/modal`, in-session overlay tab embedding `convsearch`), and **`permchat`** (`internal/tui/permchat`, chat UI for permission and configuration assistance; [DESIGN.md](../../../DESIGN.md) `DD-45`–`DD-49`).
- **Capabilities, Guards, `aide-control` & `never_allow`**: **Capabilities** ([docs/capabilities.md](../../../docs/capabilities.md)) bundle declarative sandbox grants and denies (`deny`, `unguard`, `enable_guard`). **Guards** ([docs/sandbox.md](../../../docs/sandbox.md)) enforce OS sandbox protections (`always`, `default`, or `opt-in`, plus user-defined `custom_guards`), reporting read/write-protected directories in `GuardResult.Protected` and literal carve-outs in `GuardResult.Allowed`. **`aide-control`** (protecting `~/.config/aide`, `~/.local/state/aide`, `~/.local/run/aide`, `.aide.yaml`) and **`never_allow`** are non-overridable ceilings.
- **Continuation Workspace**: The canonical directory (`Session.Workspace`) where `aide` anchors a resumed or handed-off session, validated by `launcher.ValidateContinuationWorkspace`. `$HOME` itself is rejected as a continuation workspace unless a profile explicitly matches `$HOME` via a `match:` rule ("matched `$HOME`").
- **`ExactSecrets`**: Decrypted secret values held solely in host memory for literal redaction (`[REDACTED]`, minimum length `MinExactSecretLen = 8` bytes) before any snippet or turn is truncated, rendered, written to a handoff file, or returned over MCP.

### Problem Statement & Differential Audit Findings
A blind differential audit comparing `aide`'s legacy transcript parsers against an independent full-file/full-SQLite validator across **2,686 local records** (`219` real top-level user conversations across three local profile stores) found six defect categories causing **`aide` to drop 97 of 219 real conversations (44.3%) and admit 59 noise or probe sessions**:

1. **Antigravity (`agy`) — 81/81 (100%) real conversations dropped and 1,289 subagents unscoped:**
   - `internal/transcript/search.go:429` parsed snake_case `"conversation_id"` instead of camelCase `"conversationId"` in `history.jsonl`.
   - Zero `brain/<uuid>/.system_generated/logs/transcript.jsonl` files carry a `"workspace"` or `"cwd"` JSON key, and `history.jsonl` covers only 69 of 87 top-level sessions, whereas `~/.gemini/antigravity-cli/conversation_summaries.db` indexes 100% of sessions with `workspace_uris`, AI `title`, and `parent_conversation_id`.
   - `("source": "MODEL", "type": "GENERIC")` tool output was mistaken for assistant prose (only `type == "PLANNER_RESPONSE"` carries assistant prose), and 74 active transcripts truncate `content` in `transcript.jsonl` (`truncated_fields: ["content"]`), requiring `transcript_full.jsonl` lookup by `(step_index, type)`.
2. **OpenCode (`opencode`) — 16/16 (100%) real conversations dropped and 39 subagents unscoped:**
   - `ListOpenCodeSessions` (`internal/transcript/transcript.go:819`) spawned `opencode session list --standalone --format json` with `cmd.Dir = /tmp/aide-oc-host-*`. OpenCode v2 scopes `session list` strictly to `cmd.Dir` and has no `--all-projects` flag, returning `[]` (exit 0) for every profile.
   - `opencode.db` uses `v2` tables (`session_v2`, `session_message`, `session_part`, `project`), storing prose inline in `session_message.data` on older rows (43 `session_v2` rows) and in `session_part` (`type = "text"`) on newer rows (17 `session_v2` rows).
3. **Explicit titles ignored on 88 sessions (82 Claude + 6 OMP):**
   - Claude v2.1+ no longer writes `sessions-index.json`; it appends `"type": "custom-title"` (`customTitle`) and `"type": "ai-title"` (`aiTitle`) events, and after `/rename` emits a stale `ai-title` on the next line, so the latest `custom-title` across the file must outrank `ai-title`.
   - Claude writes fake `message.role == "user"` payloads inside `"type": "api-request-blob"` records and 925 nested `<uuid>/subagents/agent-*.jsonl` files whose internal `sessionId` matches the parent UUID.
   - OMP stores space-padded line-0 `{"type":"title"}`, mid-file `{"type":"title_change"}`, and fallback titles in `<root>/history.db` (`session_titles`, which also contains orphan IDs without `.jsonl` files).
4. **Fixed byte-window & line-cap truncation (41 real sessions corrupted or dropped):**
   - Fixed `256 KiB` head / `64 KiB` tail slices and a `1 MiB` line cap fail on transcripts containing multi-megabyte lines (up to `8.59 MiB` in Pi and `4.14 MiB` in Claude), leading compaction/blob preambles up to `603 KiB` (`isCompactSummary: true` leaked continuation boilerplate as user prompts), and trailing telemetry up to `471 KiB` after the final prose turn (corrupting `LastTurnRole` / `LastTurnSnippet` on 26 Claude sessions).
5. **Pi aborted `<skill>` bumps (5 sessions) & nested subagent runs (98 files):**
   - A user turn containing only `<skill name="...">...</skill>` followed immediately by an assistant message with `stopReason == "aborted"` and empty prose corrupted last-turn previews and admitted 0-turn ghost sessions.
6. **Env-bag store collision, unsandboxed Aider path scope & missing sandbox-deny workspace filtering:**
   - `ProfileTranscriptEnv` (`internal/launcher/dashboard_runner.go:389-394`) placed `PI_CODING_AGENT_DIR` and `OMP_CONFIG_DIR` in one map while `ompSessionsDir` read `PI_CODING_AGENT_DIR`, routing OMP turn extraction into Pi's directory.
   - Legacy `extractAider` opened `--chat-history-file` outside `ProjectRoot` without header verification.
   - Continuation workspace checks ran only in `convsearch` (allowing empty workspaces and leaving deleted `/private/tmp` scratchpads in CLI/MCP listings) and omitted active-profile `sandbox.denied` and read-denying guard checks.

### Root Architectural Cause
Conversation parsing became fragmented across **five duplicate implementations** (`internal/harness/resume.go`, `internal/transcript/search.go`, `internal/transcript/transcript.go`, `internal/usage/session_meta.go`, and 6 protocol-wrapper plus 9 markdown/title-cleanup regexes in `internal/tui/convsearch/render.go`), driven by a monolithic `switch harness` loop coupled to `internal/config`, `internal/context`, and `internal/harness`, plus an asynchronous `LoadOpenCode` subprocess callback plumbed across four packages (`cmd/aide`, `internal/launcher`, `internal/tui/modal`, `internal/tui/convsearch`).

---

## 2. Intent, Goals, Non-Goals & Anti-Goals

### Intent & Why
Consolidate all conversation discovery, SQLite/JSONL reading, turn extraction, usage metadata enrichment, protocol-wrapper stripping, secret redaction, and lexical scoring into a **standalone Go library package `pkg/conversation`** with zero intra-repository dependencies (intra-module Martin's Instability $I = 0.00$, $C_e = 0$ `github.com/jskswamy/aide/*` imports), per-harness `Provider` implementations, and `aide` acting purely as a consumer injecting explicit `Store` paths and a goroutine-safe `WorkspaceFilter`.

### Goals
1. **Isolated `pkg/conversation` Library Boundary (Intra-Module $I = 0.00$):** Enforce zero `github.com/jskswamy/aide/*` imports outside `pkg/conversation` via `TestNoInternalImports` in `pkg/conversation/module_test.go`.
2. **Per-Harness `Provider` Hierarchy + Pure-Go SQLite:** Implement 8 self-contained `Provider` adapters (`claude`, `agy`, `opencode`, `pi`, `omp`, `codex`, `gemini`, `aider`)—with `ListProvider` on the 6 listable harnesses and `MetaProvider` on `claude`, `pi`, and `codex`—backed by shared streaming JSONL scanners and read-only `modernc.org/sqlite`.
3. **Full Transcript Fidelity & `< 50 ms` Warm / `< 150 ms` Cold Target Latency:** Eliminate all 6 audit defect categories across JSONL and SQLite stores with zero external CLI subprocess spawns, targeting `< 50 ms` warm-cache and `< 150 ms` cold-cache `Catalog.List` latency across the 6 listable providers (verified via `BenchmarkCatalogList` and sanitized regression fixtures).
4. **Retire Fragmented Parsers & Consumer Plumbing:** Delete `internal/transcript/` (`3,122` lines) and `~635` lines of duplicate consumer plumbing (`LoadOpenCode`, duplicate `internal/usage` metadata walkers, legacy transcript-env builders, TUI wrapper/markdown cleanup regexes, and redundant `probeWorkspaces` loops).
5. **Single Launch-Identical Continuation Workspace Filter:** Enforce directory existence, profile ownership, `aide-control`, `never_allow`, and active-profile sandbox/guard forward containment (`aidectx.ResolveSelected` + `launcher.ResolveSandbox` + per-config custom-guard evaluation) in `launcher.ValidateContinuationWorkspace`, shared by CLI resume, Launchpad, `Ctrl+]` `2 Switch`, and MCP search.

### Non-Goals
- **No semantic vector DB or external indexing daemon:** Lexical + 1-edit typo scoring (`conversation.Score`) plus headless MCP ranking (`internal/agentquery`) remain the two search gears.
- **No write operations to any harness transcript or SQLite DB:** `pkg/conversation` opens files and databases strictly read-only.
- **No migration of `sessionhost` live PID/PTY capture (`internal/harness/resume.go`):** Live child-process tracking (`trackAgyProcessSessionID`, `ResumeSpec` CLI flag generation, and seeded hook capture) stays in `internal/harness`; `ompSessionsDir` adds `OMP_CONFIG_DIR` fallback in place, and `harness.IsValidSessionToken` delegates to `conversation.IsValidSessionID`.
- **No speculative OpenCode v1 SQLite schema support:** `aide` targets OpenCode v2 (`session_v2`, `session_message`, `session_part`, `project`); databases lacking `session_v2` return empty results with a non-fatal warning.

### Anti-Goals (Failure Conditions Even If Tests Pass)
- Importing any `github.com/jskswamy/aide/*` package or reading ambient `$HOME`/profile environment variables inside `pkg/conversation`.
- Introducing a Go package import cycle (`launcher -> handoff -> launcher` or `launcher -> agentquery -> launcher`).
- Spawning `opencode`, `sqlite3`, or any subprocess during `Catalog.List`, `Catalog.ReadTurns`, or `Catalog.LookupMeta`.
- Reading Aider `--chat-history-file` paths outside `Store.Roots[0]`, reading `.env*` files, or emitting headerless non-Aider files into handoff prompts.
- Mutating the process-global `guards` registry from `ValidateContinuationWorkspace` or `config.LoadQuiet` paths, or honors ambient `OPENCODE_DB` on shared profiles.
- Truncating snippets or stripping markdown backticks/`**` *before* `ScrubText` redacts secrets.
- Capping raw candidates at `400` *before* `WorkspaceFilter` and ghost/ping filtering, or rescuing auto/AI-titled 1-turn pings via `ExplicitTitle`.
- Blocking a project workspace in `ValidateContinuationWorkspace` when a sub-path *inside* the project (e.g., `{{ .project_root }}/.secrets`) is denied.
- Following symlinks or blocking on named pipes (FIFOs) when opening store roots, `.jsonl`, `.json`, `.md`, or `.db`/`-wal`/`-shm`/`-journal` files.

---

## 3. Approaches Considered

### Approach A: Shell Out to Host `sqlite3` CLI + Patch `internal/transcript` In Place
- **Description:** Keep `internal/transcript` coupled to `internal/config` and `internal/harness`, patch JSONL byte windows, and invoke `/usr/bin/sqlite3 -readonly -json` for `agy` and `opencode`.
- **Trade-offs:** Adds zero Go module dependencies, but spawns 2–4 subprocesses on every Launchpad open, fails in minimal containers or Nix shells without `sqlite3` on `PATH`, leaves `internal/transcript` coupled to internal packages ($I = 0.31$), and retains monolithic `switch harness` branching.
- **Decision:** Rejected.

### Approach B: Pure `pkg/conversation` Library + Per-Harness `Provider`s + Pure-Go `modernc.org/sqlite`
- **Description:** Create a standalone `pkg/conversation` package (intra-module $I = 0.00$) with per-harness `Provider` / `ListProvider` / `MetaProvider` interfaces, shared JSONL streaming scanners, and pure-Go `modernc.org/sqlite` (`database/sql`) for read-only access to Antigravity `conversation_summaries.db`, OpenCode `opencode.db`, OMP `history.db`, and Codex `state_*.sqlite`. Delete `internal/transcript` and `LoadOpenCode`.
- **Trade-offs:** Adds `modernc.org/sqlite` to [go.mod](../../../go.mod) and requires updating [flake.nix](../../../flake.nix) `vendorHash`, in exchange for zero subprocess spawns, hermetic cross-compilation (macOS + musl Linux), concurrent in-process listing across all 6 listable providers, compiler-enforced library isolation, and retiring `internal/transcript` (`3,122` lines) plus `~635` duplicate consumer lines.
- **Decision:** Selected.

### Approach C: CGo `mattn/go-sqlite3`
- **Description:** Same `pkg/conversation` architecture backed by C-compiled `libsqlite3` via CGo.
- **Trade-offs:** Complicates `.goreleaser.yml` (`zig cc` musl matrix) and [flake.nix](../../../flake.nix) builds and widens the native C parser surface on untrusted local DB files without material benefit for bounded local metadata queries.
- **Decision:** Rejected.

---

## 4. Architecture, Grounded Seams & Public Contracts

### Grounded Seam Transformation (`/codebase:seams` on `356ed69`)

| Package / Seam | Current State (`356ed69`) | Target State |
|---|---|---|
| `internal/transcript` | $C_a = 9$ pkgs (67 crossings), $C_e = 4$ internal pkgs (`config`, `context`, `fsutil`, `harness`), package $I = 0.31$ (symbol $I = 0.36$) | **Deleted** (replaced by `pkg/conversation`, `internal/launcher/conversation_bridge.go`, and `internal/launcher/opencode_host_seed.go`) |
| `pkg/conversation` | Does not exist | $C_a = 9$ pkgs (`cmd/aide`, `agentquery`, `handoff`, `harness`, `launcher`, `tui/convsearch`, `tui/modal`, `tui/permchat`, `usage`), **$C_e = 0$ intra-repo pkgs (intra-module $I = 0.00$)** |
| `convsearch` / `modal` OpenCode path | Dual callbacks (`LoadLocal` + `LoadOpenCode` + `openCodePending` + `filterAllowedWorkspaces` + 256-path `probeWorkspaces`) | **Single callback** (`LoadSessions func(context.Context) conversation.ListResult`); `Catalog.List` queries OpenCode & Agy directly and surfaces `ListResult.Warnings` |
| `internal/usage/session_meta.go` | Duplicate 300-line `sessions-index.json` + `64 KiB` head walker calling `Parse*JSONLMeta` | Delegates to `Catalog.LookupMeta` for `claude`, `pi`, and `codex` (retaining 1-turn, ghost, and index-only billed sessions within the shared `2s` / `2000`-file budget) |
| `internal/handoff` & `internal/agentquery` | Pass `SourceEnv` / `TranscriptEnv` string maps into `transcript.ExtractTurns` | Receive explicit `conversation.Store` / `map[string]conversation.Store` from `internal/launcher` (zero import cycles, zero env-var collisions) |
| `internal/harness/resume.go` | Owns standalone `IsValidSessionToken` character/segment check | Delegates `IsValidSessionToken` to `conversation.IsValidSessionID`; adds `OMP_CONFIG_DIR` fallback in `ompSessionsDir` |
| `internal/launcher/readonly_spawner.go` | Calls `transcript.{PrepareIsolatedOpenCodeHostDir,BuildIsolatedOpenCodeHostEnv,RunInProcessGroup}` for `opencode auth export/import` | Calls private `internal/launcher/opencode_host_seed.go` helpers directly (its sole consumer) |

### Target Dependency Graph

```mermaid
flowchart TD
    CLI["cmd/aide (resume, session)"] --> LN["internal/launcher (conversation_bridge.go)"]
    CLI -->|"ListResult, Session"| CAT["pkg/conversation (Catalog + 8 Providers)"]
    LN -->|"Stores + WorkspaceFilter"| CAT
    LN -->|"SourceStore"| HO["internal/handoff (Cross-harness transfer)"]
    LN -->|"Stores"| AQ["internal/agentquery (MCP search & turns)"]
    MODAL["internal/tui/modal"] --> CS["internal/tui/convsearch"]
    MODAL -->|"ListResult"| CAT
    CS -->|"Session, Filter, CleanSnippet"| CAT
    AQ -->|"Score, ReadTurns, ScrubText"| CAT
    HO -->|"ReadTurns, ScrubText"| CAT
    US["internal/usage (Metadata enrichment)"] -->|"LookupMeta, Sanitize*"| CAT
    PC["internal/tui/permchat"] -->|"ScrubText"| CAT
    HR["internal/harness (IsValidSessionToken)"] -->|"IsValidSessionID"| CAT
```

### Package Layout (`pkg/conversation/`)
Flat single package `package conversation`:
- `conversation.go` — Exported domain types, option/result structs, and `Provider` / `ListProvider` / `MetaProvider` interfaces.
- `catalog.go` — `Catalog` registry, `DefaultCatalog()`, concurrent `List` fan-out, deduplication, deterministic sorting, `ReadTurns`, and `LookupMeta`.
- `jsonl.go` — Unexported non-symlink store-root opener (`openStoreRoot`), non-blocking regular-file opener, depth-1 pre-decode record-type whitelisting, and forward/backward JSONL scanners.
- `sqlite.go` — Unexported root-confined read-only SQLite opener (`modernc.org/sqlite`).
- `clean.go` — Protocol-wrapper unwrapping (`cleanTurnText`), exported snippet/title/path/control-char sanitizers, `IsValidSessionID`, and ghost/trivial-ping classifiers.
- `scrub.go` — `ScrubText` credential regex and literal `ExactSecrets` redactor.
- `score.go` — `Score`, `ScoredSession`, and ranked `Filter`.
- `provider_claude.go`, `provider_agy.go`, `provider_opencode.go`, `provider_pi.go`, `provider_omp.go`, `provider_codex.go`, `provider_gemini.go`, `provider_aider.go` — Per-harness provider implementations.
- `module_test.go` — `TestNoInternalImports`, unit/adversarial/race suites, and `BenchmarkCatalogList`.

### Exact Go API Surface (`pkg/conversation/`)

```go
package conversation

import (
	"context"
	"time"
)

const (
	DefaultMaxSessions      = 400      // Post-filter accepted session cap
	DefaultMaxRawCandidates = 5000     // Per-provider raw file/row safety ceiling before filtering
	DefaultMaxInputBytes    = 32 << 20 // 32 MiB retained post-compaction prose budget for ReadTurns
	MaxJSONLLineBytes       = 16 << 20 // 16 MiB single-line ceiling (covers 8.59 MiB max observed)
	MaxTitleRunes           = 160
	MaxSnippetRunes         = 360
	MaxSearchBodyRunes      = 1200
	MaxMatchExcerptRunes    = 120
	MinExactSecretLen       = 8 // Minimum byte length for literal ExactSecrets redaction
	RedactedPlaceholder     = "[REDACTED]"

	RoleUser       = "user"
	RoleAssistant  = "assistant"
	RoleSummary    = "summary"    // Compaction summary boundary for handoff
	RoleTranscript = "transcript" // Raw markdown section for aider handoff
)

// Store describes the on-disk directory roots and/or SQLite databases for one
// harness within a single resolved profile scope. Zero ambient env vars are read.
type Store struct {
	// Roots are directory roots owned by this harness for the target profile
	// (e.g. ["~/.claude"], ["~/.pi/agent"], ["~/.omp/agent"], ["~/.codex"],
	// ["~/.gemini/antigravity-cli"], ["~/.gemini"], or [projectRoot] for aider).
	Roots []string
	// DBPaths are explicit SQLite file paths located outside Roots
	// (e.g. ["~/.local/share/opencode/opencode.db"] or ["~/.opencode-firmus/opencode.db"]).
	DBPaths []string
	// HistoryFile is an optional relative history file path inside Roots[0] (used by aider;
	// defaults to ".aider.chat.history.md" when empty).
	HistoryFile string
}

// WorkspaceFilter reports whether a discovered conversation workspace belongs
// to the caller's profile and satisfies continuation safety policies.
// Implementations MUST be safe for concurrent invocation across goroutines.
// Nil accepts any non-empty clean absolute path.
type WorkspaceFilter func(workspace string) bool

// Session is one top-level, user-resumable conversation.
type Session struct {
	Harness          string    `json:"harness"`
	SessionID        string    `json:"session_id"`
	Workspace        string    `json:"workspace"`
	Title            string    `json:"title"`
	ExplicitTitle    bool      `json:"explicit_title,omitempty"` // True strictly for user-authored renames
	FirstUserSnippet string    `json:"first_user_snippet,omitempty"`
	LastTurnRole     string    `json:"last_turn_role,omitempty"` // "user" | "assistant"
	LastTurnSnippet  string    `json:"last_turn_snippet,omitempty"`
	SearchBody       string    `json:"-"` // In-memory middle-turn excerpt for Score() only
	UpdatedAt        time.Time `json:"updated_at"`
}

// SessionMeta holds workspace and title metadata for usage enrichment,
// including non-resumable 1-turn pings, helper queries, or index-only records.
type SessionMeta struct {
	Workspace string
	Title     string
}

// Turn is one chronological exchange or compaction summary extracted by ReadTurns.
type Turn struct {
	Role      string   `json:"role"` // RoleUser | RoleAssistant | RoleSummary | RoleTranscript
	Text      string   `json:"text"`
	ToolNames []string `json:"tool_names,omitempty"`
}

// ProviderListOptions configures a single ListProvider.List invocation.
type ProviderListOptions struct {
	MaxSessions      int // Post-filter accepted session limit (default DefaultMaxSessions)
	MaxRawCandidates int // Raw file/row scan safety cap (default DefaultMaxRawCandidates)
	ExactSecrets     []string
	WorkspaceFilter  WorkspaceFilter
}

// ProviderListResult carries accepted sessions and scan diagnostics from one ListProvider.
type ProviderListResult struct {
	Sessions       []Session
	ScannedRecords int
	Truncated      bool
	Warnings       []string
}

// ReadOptions configures a single Provider.ReadTurns invocation.
type ReadOptions struct {
	MaxInputBytes   int64     // Defaults to DefaultMaxInputBytes when <= 0
	RejectOversized bool      // Rejects files > MaxInputBytes when true; gemini always enforces MaxInputBytes on whole JSON files
	Since           time.Time // Optional session start cutoff (slices append-only aider history with 2s clock tolerance)
	ExactSecrets    []string
}

// MetaOptions configures a bounded LookupMeta enrichment pass (used by aide usage).
type MetaOptions struct {
	MaxFilesScanned int // Remaining file-scan budget (defaults to 2000 when <= 0)
	ExactSecrets    []string
}

// Provider is implemented by all 8 harness adapters.
type Provider interface {
	Name() string
	ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error)
}

// ListProvider is implemented by the 6 listable harness adapters
// (claude, agy, opencode, pi, omp, codex).
type ListProvider interface {
	Provider
	List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error)
}

// MetaProvider is implemented by the 3 usage-enriched harness adapters
// (claude, pi, codex) for ID-targeted metadata lookup without ghost/ping filtering.
type MetaProvider interface {
	Provider
	LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (resolved map[string]SessionMeta, filesScanned int, err error)
}

// ListRequest configures a multi-provider Catalog.List fan-out.
type ListRequest struct {
	Stores           map[string]Store
	Skipped          map[string]string
	MaxSessions      int
	MaxRawCandidates int
	ExactSecrets     []string
	WorkspaceFilter  WorkspaceFilter
}

// ListResult is the deterministic output of Catalog.List.
type ListResult struct {
	Sessions         []Session         `json:"sessions"`
	ScannedProviders int               `json:"scanned_providers"`
	ScannedRecords   int               `json:"scanned_records"`
	Truncated        bool              `json:"truncated,omitempty"`
	SkippedProviders map[string]string `json:"skipped_providers,omitempty"`
	Warnings         map[string]string `json:"warnings,omitempty"`
}

// ScoredSession pairs a matched Session with its relevance score and match excerpt.
type ScoredSession struct {
	Session      Session
	Score        int
	MatchExcerpt string
}

// Catalog holds an immutable set of registered Provider adapters.
type Catalog struct { /* unexported provider map */ }

func NewCatalog(providers ...Provider) *Catalog
func DefaultCatalog() *Catalog
func (c *Catalog) List(ctx context.Context, req ListRequest) ListResult
func (c *Catalog) ReadTurns(ctx context.Context, harness string, store Store, id string, opts ReadOptions) ([]Turn, error)
func (c *Catalog) LookupMeta(ctx context.Context, harness string, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error)

// Pure scoring, scrubbing, and sanitization helpers.
func Score(sessions []Session, query string) []ScoredSession
func Filter(sessions []Session, query string) []Session // Ranked projection over Score()
func ScrubText(raw string, exactSecrets []string) string
func CleanSnippet(scrubbed string, maxRunes int) string
func SanitizeTitle(scrubbed string) string
func SanitizePath(raw string) string
func SanitizeControlChars(raw string) string
func IsValidSessionID(id string) bool
```

---

## 5. Per-Provider Schemas, Streaming & Data-Integrity Rules

### Mandatory Secret-Scrubbing & Sanitization Pipeline (`clean.go` + `scrub.go`)
Every provider (`List`, `ReadTurns`, and `LookupMeta`) executes text processing in three strict stages so secrets straddling truncation boundaries or markdown delimiters are never split before redaction:

1. **Unwrap protocol wrappers (`cleanTurnText`, unexported):** Extracts `<USER_REQUEST>` content, normalizes `<command-name>` / `<command-args>` slash commands, and strips harness/IDE wrapper blocks (`<local-command-*>`, `<system-reminder>`, `<ADDITIONAL_METADATA>`, `<SYSTEM_MESSAGE>`, `<skill>`, `<environment_context>`, `<user_instructions>`, `<permissions instructions>`, `<collaboration_mode>`, `<task-notification>`, `<ide_*>`, and Antigravity's system-message preamble) **without** truncating length or removing markdown backticks/`**`.
2. **Scrub credentials (`ScrubText`):** Redacts full untruncated tokens matching credential regexes (`sk-*`, `gh[pousr]_*`, `AIza*`, AWS keys, PEM blocks, Bearer/JWT tokens, URL basic-auth) and literal `exactSecrets` entries of length `>= MinExactSecretLen` (`8` bytes, sorted longest-first so shorter substrings never split longer secrets) to `"[REDACTED]"`.
3. **Shape target fields & validate tokens:**
   - `Session.Title`: `SanitizeTitle(scrubbed)` runs `cleanTurnText` idempotently, strips ANSI/control runes, flattens markdown, collapses whitespace, and truncates to `MaxTitleRunes` (`160` runes).
   - `FirstUserSnippet` / `LastTurnSnippet`: `CleanSnippet(scrubbed, MaxSnippetRunes)` (`360` runes; also runs `cleanTurnText` idempotently before markdown flattening so direct TUI callers need no extra wrapper regexes). Across **all** providers (JSONL and SQLite), `FirstUserSnippet` skips leading trivial setup/lifecycle commands (such as `/mcp` or `/effort`) whenever a later substantive user turn exists, falling back to the first user turn only if no substantive turn follows.
   - `Session.SearchBody`: `CleanSnippet(scrubbedMiddleProse, MaxSearchBodyRunes)` (`1,200` runes, `json:"-"`, reserving up to 75% for early post-turn-1 prose and 25% for recent pre-tail prose). `Score(sessions, query)` weights exact/prefix/typo-tolerant matches across `Title` > `Workspace` basename > `FirstUserSnippet` / `LastTurnSnippet` > `SearchBody`, and `Filter(sessions, query)` returns `Score`'s matched sessions in ranked order (returning `sessions` unchanged when `query` is blank).
   - `Turn.Text` in `ReadTurns`: strips terminal control/ANSI characters while preserving `\n`, `\t`, markdown headings, lists, and code blocks.
   - `SanitizeControlChars(raw)`: strips all ANSI escape sequences and non-printable C0/C1 control runes (including `\r`, `\n`, `\t`, `ESC`, `BEL`, `NUL`). `SanitizePath(raw)`: strips ANSI/control runes while preserving spaces, returning `filepath.Clean` (or `""` if empty).
   - `IsValidSessionID(id)`: returns true strictly for single-segment ASCII tokens of 1–128 bytes matching `[a-zA-Z0-9._-]+`, rejecting `.`, `..`, and leading `-` (preventing path traversal and CLI flag injection across `List`, `ReadTurns`, and `LookupMeta`).

### Shared Filesystem, Streaming & SQLite Invariants
1. **Root-Relative Symlink & FIFO Confinement (`jsonl.go` & `sqlite.go`):**
   - All directory-backed providers and `sqlite.go` share `openStoreRoot(rootDir)`: it verifies `rootDir` is a clean absolute path and checks `os.Lstat(rootDir)` (`Mode().IsDir()` and `Mode()&os.ModeSymlink == 0`) before calling `os.OpenRoot(rootDir)`, ensuring symlinked top-level store directories are rejected rather than followed. Missing uninitialized store roots or databases (`os.ErrNotExist`) return empty results with no warning.
   - Files inside an opened `*os.Root` are opened with `O_RDONLY | O_NONBLOCK | O_NOFOLLOW` (Unix) and `f.Stat()` verifying `Mode().IsRegular()`.
   - `openReadOnlySQLite(ctx, rootDir, relPath)` (for `Store.DBPaths`, callers pass `filepath.Dir(dbPath)` and `filepath.Base(dbPath)`):
     - Opens `root` via `openStoreRoot(rootDir)` and checks `root.Lstat` across every path segment of `relPath` plus `<relPath>-wal`, `<relPath>-shm`, and `<relPath>-journal` (when present) to reject intermediate or leaf symlinks and FIFOs.
     - Normalizes OS ancestor symlinks above `rootDir` (such as macOS `/var -> /private/var`) via `filepath.EvalSymlinks(rootDir)`, formats an RFC-3986 `file:` URI (`url.URL` with `mode=ro&_pragma=busy_timeout(1500)&_pragma=query_only(ON)`), sets `MaxOpenConns(1)`, and always closes the DB via `defer`.
     - If the initial query fails with `SQLITE_CANTOPEN` or `SQLITE_READONLY` on a read-only parent directory with no non-empty `-wal`, retries once with `immutable=1`. Corrupt, locked, or schema-mismatched databases record a non-fatal entry in `Warnings`.
2. **Post-Filter `MaxSessions`, Deduplication & Deterministic Sorting (`catalog.go`):**
   - Each `ListProvider` sorts raw candidates newest-first (capped at `MaxRawCandidates = 5000`), applies effective workspace, subagent, and ghost/ping filters, and stops once `MaxSessions` (`400`) accepted sessions are collected, returning `ProviderListResult{Sessions, ScannedRecords, Truncated, Warnings}`.
   - `Catalog.List` copies `ListRequest.Skipped` into `ListResult.SkippedProviders`, skips providers absent from `ListRequest.Stores` or not implementing `ListProvider`, sums `ScannedRecords`, and deduplicates sessions by `Harness + "\x00" + SessionID` (keeping the entry with the newer `UpdatedAt`, breaking ties by richer `ExplicitTitle` / non-empty snippets).
   - Merged sessions are sorted deterministically by `UpdatedAt` descending, then `Harness` ascending, then `SessionID` ascending, and capped at `MaxSessions` (`Truncated` is true if any provider truncated or the merged slice exceeded `MaxSessions`).
3. **Unified JSONL Scanning for `List` and `ReadTurns` (`jsonl.go`):**
   - **Depth-1 pre-decode type whitelist (`peekRecordKind`):** Scans only depth-1 JSON object keys (tracking string quotes/escapes and `{`/`[` nesting with zero heap allocations so nested `"type"` fields inside `api-request-blob` payloads never match) and whitelists conversational/title/compaction record types per provider. Each provider loop reuses one local line buffer up to `MaxJSONLLineBytes` (`16 MiB`), draining oversized lines or seek-aligned partial lines in bounded `64 KiB` slices.
   - **`List` scanning (one forward pass + one unified backward pass):** The forward head pass reads from byte 0 (up to `8 MiB`), capturing `SessionID`, `first_cwd`, `FirstUserSnippet`, early title records, and up to `900` runes of `SearchBody`. A single `\n`-aligned backward line scanner from `EOF` scans up to `32 MiB` (`>= MaxJSONLLineBytes + 16 MiB`) to capture `LastTurnRole`, `LastTurnSnippet`, up to `300` runes of trailing `SearchBody`, and latest `cwd`, then continues across any remaining `[headEnd, tailPos)` gap checking rename keywords and depth-1 JSON `type`—terminating early **only** on user-authored rename records (`custom-title`, `title_change`, `session_info`) while keeping the newest `ai-title` as fallback.
   - **`ReadTurns` scanning (forward compaction-reset with deferred scrubbing):** When `opts.RejectOversized` is true and `info.Size() > maxBytes`, returns an error. Otherwise, if `info.Size() > 256 MiB`, tail-seeks to `info.Size() - 256 MiB` and drains the leading partial line in `64 KiB` slices so recent turns near `EOF` are never cut off; then streams forward to `EOF` skipping non-conversational records via `peekRecordKind`, resets retained raw records at each compaction boundary, runs `cleanTurnText -> ScrubText` **only** on retained post-compaction records, and trims oldest post-compaction turns if retained prose exceeds `maxBytes`.
4. **Ghost, Trivial-Ping, Helper & `ExplicitTitle` Rules (`clean.go` — `List` only, bypassed in `LookupMeta`):**
   - **`ExplicitTitle` classification:** `Session.ExplicitTitle` is `true` **strictly** for user-authored rename records (Claude `custom-title` and `sessions-index.json` `customTitle`, Pi `session_info.name`, OMP `title` / `title_change` / `history.db` `session_titles`, Codex `threads.name`). Auto-generated or AI titles (Claude `ai-title`/`summary`, Antigravity `conversation_summaries.title`/`conversations_fts.title`, OpenCode `session_v2.title`, Codex `threads.title`) populate `Session.Title` with `ExplicitTitle = false`.
   - **Exclusion rules:**
     - Rejects sessions whose unwrapped first user turn begins with `aide`'s internal helper prompts (`"You are the aide sandbox configuration advisor."` or `"You are the aide conversation search assistant."`).
     - Rejects 0-turn ghost sessions (`userTurnCount == 0 && assistantTurnCount == 0`) unconditionally, even when an explicit title exists.
     - For 1–2 turn trivial-only sessions (`userTurnCount <= 2 && !hasSubstantiveUser`, covering one-word greetings, exit/help/status/plugin/MCP slash commands, vim quit tokens, bare shell paths, and interrupt markers): always rejects when `assistantTurnCount == 0` (dropping `/clear`-only forks that inherited `customTitle`); when `assistantTurnCount > 0`, rejects unless `ExplicitTitle` is `true` and non-UUID/non-trivial.

### Per-Provider Verified Schemas & Rules

#### 1. `claude` (`provider_claude.go` — `Provider`, `ListProvider`, `MetaProvider`)
- **Storage & Subagent Exclusion:** Scans depth-2 `<root>/projects/<project-slug>/<id>.jsonl` regular files (ignoring `<uuid>/subagents/agent-*.jsonl`), with `<project-slug>/sessions-index.json` as lowest-priority fallback. In `LookupMeta`, resolves `sessions-index.json` first and then opens only `<id>.jsonl` files matching remaining `ids`. Whitelists `{"user", "assistant", "custom-title", "ai-title", "summary", "system"}` out of 31 on-disk record types, skipping `api-request-blob`, `isMeta`, `isSidechain`, and (in `List`) `isCompactSummary`.
- **Workspace, Titles & Attachments:** Uses latest existing non-sidechain `cwd` (fallback `first_cwd`). Title precedence: latest `custom-title` (`ExplicitTitle: true`) > latest `ai-title` / `summary` (`ExplicitTitle: false`) > `sessions-index.json` > `FirstUserSnippet`. Image-only user turns with an assistant reply use `"[Attachment]"` as `FirstUserSnippet`.
- **`ReadTurns` & Compaction:** Resets on `type == "system" && subtype == "compact_boundary"` or `isCompactSummary == true` (`RoleSummary`), extracting `text` blocks and `tool_use.name`.

#### 2. `agy` (`provider_agy.go` — `Provider`, `ListProvider`)
- **Storage & Subagent Exclusion:** Reads `<root>/conversation_summaries.db` (`conversation_summaries` where `parent_conversation_id = '' AND agent_name = '' AND nesting_depth = 0`, with `conversations_fts.title` fallback; `ExplicitTitle: false`) paired with `brain/<id>/.system_generated/logs/transcript.jsonl` (dropping DB-only rows whose transcript is missing or has 0 prose turns). When the DB is unreadable or missing while `brain/`/`history.jsonl` transcripts exist, falls back to `history.jsonl` (`conversationId` / `conversation_id`) + `brain/` with a `Warnings` entry (if neither DB nor `brain/` exists, returns empty with no warning).
- **Workspace & Timestamps:** Decodes `workspace_uris` (`file://` JSON array, preferring the first existing directory, else first URI), falling back to `history.jsonl` `workspace` and `Active Workspaces:` / `Command Working Directory:` in `transcript.jsonl`. Parses SQLite space-separated (`2006-01-02 15:04:05.999999999-07:00`) and RFC3339 `last_modified_time`, falling back to `transcript.jsonl` `ModTime()` when unset (`Year <= 1`).
- **`ReadTurns`, Compaction & `transcript_full.jsonl`:** Matches strictly on `type` (`USER_INPUT` [whose live `source` is `"USER_EXPLICIT"`] -> `RoleUser`; `PLANNER_RESPONSE` -> `RoleAssistant` `content` + accumulated `tool_calls[].name`, skipping `GENERIC` tool outputs; `CHECKPOINT` -> `RoleSummary` `content`). Parses `transcript.jsonl` first to collect post-`CHECKPOINT` (or snippet-needed) `(step_index, type)` keys listing `"content"` in `"truncated_fields"`, then streams `transcript_full.jsonl` (bounded by the `256 MiB` tail-seek raw safety ceiling) skipping `GENERIC` pre-JSON until those keys resolve.

#### 3. `opencode` (`provider_opencode.go` — `Provider`, `ListProvider`)
- **Storage & Subagent Exclusion:** Opens each `dbPath` in `Store.DBPaths` via `openReadOnlySQLite(ctx, filepath.Dir(dbPath), filepath.Base(dbPath))` (`opencode.db` `v2`: `session_v2` left-joined with `project.worktree` where `(parent_id IS NULL OR parent_id = '') AND time_archived IS NULL`, Unix-ms timestamps, `ExplicitTitle: false`), fetching `session_message` (`user`, `assistant`, `location-switched`) and text-only `session_part` rows in ID batches so multi-megabyte binary/diff parts are skipped in SQL. Also excludes sessions whose first prompt starts with `"You are a subagent spawned by another session."`.
- **Workspace & Exclusive Prose Precedence:** Applies `location-switched` (`data.location.directory`) before `WorkspaceFilter`. For each message, prefers non-empty `session_part` (`type == 'text'`) prose over inline `session_message.data` (`text` / `content[]`) so dual-populated messages never duplicate text, ignoring `idle`, `synthetic`, `system`, `model-switched`, and `reasoning` records.
- **`ReadTurns` & Compaction:** Queries `session_message` (`user`, `assistant`, `compaction`) and `session_part` (`text`, `tool`) ordered by `(seq, ordinal)`, resetting at the latest `compaction` (`RoleSummary` from `data.summary`), deduplicating `ToolNames` across inline and `tool` parts (`data.name`), and enforcing `opts.MaxInputBytes` on retained prose.

#### 4. `pi` (`provider_pi.go` — `Provider`, `ListProvider`, `MetaProvider`)
- **Storage & Subagent Exclusion:** Scans depth-2 `<root>/sessions/<project-slug>/*.jsonl` regular files (ignoring `<session>/<run>/run-0/session.jsonl` and `subagent-artifacts/*.jsonl`). In `LookupMeta`, matches requested `ids` directly against `.jsonl` filename stems and `_`/`-`-delimited suffixes before opening files (counting only opened files toward `filesScanned`).
- **Workspace, Titles & Aborted `<skill>` Rule:** Reads `session` (`id`, `cwd`), `session_info` (`name`, `ExplicitTitle: true`), and `message` (`user`/`assistant`, ignoring `toolResult`/`system`). Discards any `user` turn containing only a `<skill>` block when immediately followed by an `assistant` message with `stopReason == "aborted"` and empty prose.
- **`ReadTurns` & Compaction:** Resets on `type == "compaction"` (`RoleSummary` from `summary`), extracting `text` blocks and `toolCall.name`.

#### 5. `omp` (`provider_omp.go` — `Provider`, `ListProvider`)
- **Storage & Subagent Exclusion:** Scans depth-2 `<root>/sessions/<project-slug>/*.jsonl` regular files using shared Pi/OMP turn decoding (`user`/`assistant`, ignoring `toolResult`/`fileMention`/`custom`).
- **Workspace & Explicit Titles:** Resolves explicit titles (`ExplicitTitle: true`) from mid-file `title_change` > line-0 space-padded `title` > `<root>/history.db` (`session_titles`, matched strictly against discovered `.jsonl` IDs so orphan DB rows are ignored).
- **`ReadTurns` & Compaction:** Resets on `type == "compaction"` or `"branch_summary"` (`RoleSummary` from `summary`), extracting `text` blocks and `toolCall.name`.

#### 6. `codex` (`provider_codex.go` — `Provider`, `ListProvider`, `MetaProvider`)
- **Storage & Subagent Exclusion:** Walks strictly `<root>/sessions/YYYY/MM/DD/*.jsonl` via `openStoreRoot` + `OpenRoot("sessions")` (never `archived_sessions/` or `<root>/plugins/**` fixtures) and merges optional `<root>/state_5.sqlite` (or newest regular `state_*.sqlite`) `threads` rows (`archived = 0` and empty `attached_thread_parent_id`). In `LookupMeta`, queries `threads` for requested `ids` first and opens only filename-matched `.jsonl` files for any still-unresolved `ids`.
- **Workspace & Titles:** Tracks `session_meta` / `turn_context` `cwd` (merged with `threads.cwd`). Prefers `threads.name` (`ExplicitTitle: true`) > `threads.title` (`ExplicitTitle: false`) > `FirstUserSnippet`.
- **`ReadTurns` & Compaction:** Resets on `type == "compacted"` (`RoleSummary`), extracting `response_item` (`input_text`/`output_text`/`text`) and function/tool call names.

#### 7. `gemini` (`provider_gemini.go` — `Provider` only)
- **Storage & `ReadTurns`:** Opens `<root>` via `openStoreRoot`, locates `tmp/<proj>/chats/*.json` matching `id`, **always** rejects/skips whole JSON files exceeding `maxBytes` (`opts.MaxInputBytes`, default `32 MiB`) regardless of `opts.RejectOversized` so malformed/huge JSON documents cannot exhaust memory, and extracts `user` / `gemini` (`RoleAssistant`) messages plus `toolCalls[].name`.

#### 8. `aider` (`provider_aider.go` — `Provider` only)
- **Confined Storage & `ReadTurns`:** Requires `len(store.Roots) > 0`; opens `store.Roots[0]` via `openStoreRoot`, resolves `rel := store.HistoryFile` (defaulting to `".aider.chat.history.md"`), rejects basenames matching `.env`, `.env.*`, or `.envrc`, and opens `rel` inside `*os.Root` (enforcing `opts.RejectOversized` or tailing `maxBytes`). Requires at least one `# aider chat started at ` header (returning `nil, nil` on headerless files), slices to headers `>= opts.Since.Add(-2 * time.Second)` when `opts.Since` is non-zero (accounting for Aider's second-level header precision while returning `nil, nil` when none match so `sessionhost` `VTFallback` triggers), and emits `Turn{Role: RoleTranscript, Text: scrubbed}`.

---

## 6. Consumer Wiring, Continuation Workspace Policy & Dead-Code Cleanup

### Store Resolution, `ExactSecrets` Sourcing & OpenCode DB Path Unification
- Add `ResolveOpenCodeDBPath(profileCtx config.Context, homeDir string, xdgDataHome string) string` in `internal/launcher/opencode_db.go`, shared by `seedOpenCodeScratchAuth` and `ProfileConversationStores`: when `profileCtx.SelectsConfigDir()` is true, return `<LaunchConfigDir("opencode")>/opencode.db` (matching `openCodeProfileDB`); when false, return `filepath.Join(fsutil.XDG(xdgDataHome, homeDir, ".local/share"), "opencode", "opencode.db")` verified under `homeDir` (`fsutil.IsUnderDir`) — never consulting ambient `OPENCODE_DB` in the unsandboxed host process (per [.gate.md](../../../.gate.md) `host-helper-no-untrusted-exec-or-raw-db`).
- In `internal/launcher/conversation_bridge.go`:
  - `ProfileConversationStores(cfg, profileName, profileCtx, homeDir)` builds `map[string]conversation.Store` and `skipped` across `Descriptor.EligibleForProfile(profileName)` harnesses (`claude`, `codex`, `pi`, `omp`, `opencode`, and `default`-only `agy`), verifying resolved store directories sit under `homeDir` (`fsutil.IsUnderDir`) and preserving the Linux dual-root Claude rule (`[LaunchConfigDir("claude"), ~/.claude]` deduped via `fsutil.SameDir` when `!profileCtx.SelectsConfigDir() && profileCtx.Env["CLAUDE_CONFIG_DIR"] == ""`).
  - `ListProfileConversations(ctx, opts)` combines `ProfileConversationStores`, `NewProfileWorkspaceFilter`, and `conversation.DefaultCatalog().List` as the single profile-scoped listing entry point used by `cmd/aide/{resume,session}.go` and `internal/launcher/modal_runner.go`.
  - `ProfileStoreForHarness(cfg, configDir, profileName, profileCtx, harnessName, projectRoot, homeDir, sourceArgs, envLookup)` resolves a single provider `Store` (including `gemini` and `aider`, honoring `envLookup` overrides from `req.PrevSpec.Env` during active-session switches in `internal/launcher/handoff_wire.go` and profile defaults in `internal/launcher/launcher.go` `buildStandaloneHandoff`). For `aider`, any `--chat-history-file` in `sourceArgs` is resolved relative to `projectRoot`, verified inside `projectRoot`, and checked against `ControlPlaneChecker`, `never_allow`, and active-profile sandbox/guard denies before setting relative `Store.HistoryFile` (degrading to empty `Store{}` if blocked).
  - **Zero-decrypt `ExactSecrets` flow:** Read-only listing (`ListProfileConversations`) and usage enrichment (`aide usage`) never trigger SOPS/YubiKey decryption prompts; they pass any already-unlocked in-memory `ExactSecrets` from `RankerPool` or the active `sessionhost` generation (`modal_runner`), while `handoff.Build` passes the concatenated `SecretValues` of the source and target generations and `agentquery` passes `SpawnSpec.ExactSecrets`.

### Launch-Identical Continuation Workspace Validation & Per-Config Custom Guards
- Export `config.CustomGuardDefs(c *Config) (map[string]guards.CustomGuardConfig, error)` in `internal/config/custom_guards.go` (shared by `registerCustomGuards`) and add non-global custom-guard variants `sandbox.PolicyFromConfigWithCustomGuards` / `sandbox.EvaluateGuardsWithCustomGuards` in `internal/sandbox/` so callers using `config.LoadQuiet` (`aide resume`, bare `aide` Launchpad, `aide session history`, `Ctrl+]` `2 Switch`, and in-memory unit-test `Config` structs) evaluate `c.CustomGuards` and `c.GuardTypes` accurately without mutating process-global `guards.SetCustomGuards`.
- Export `session.MatchesPathContainedWithVars(target string, denied []string, vars PathVars) bool` in `internal/session/changeset.go`: expands templates/`~` and single-segment globs (`seatbelt.ExpandGlobs`) and checks **forward containment only** (wrapping `matchesAnyProtectedPath` so `target` inside a denied path blocks, whereas a denied subpath inside `target` does not).
- Enhance `ValidateContinuationWorkspace(cfg, configDir, profileName, targetCWD, homeDir)` in `internal/launcher/dashboard_runner.go`:
  1. Run existing `os.Stat` + `IsDir()`, `EvalSymlinks`, neutral-root rejection (`/`, home ancestors, unmatched `$HOME`), `ControlPlaneChecker` (`aide-control`), `never_allow`, and `aidectx.Resolve` profile-ownership checks.
  2. When `cfg != nil`, resolve `targetRC` for `profileName` via `aidectx.ResolveSelected(&cleanCfg, resolvedCWD, remotes, profileName)` (where `cleanCfg` is a shallow copy of `*cfg` with `ProjectOverride = nil`, ensuring matchless or non-default profiles evaluate `profileName`'s own sandbox rather than `DefaultContext`).
  3. Compute `projRoot := aidectx.ProjectRoot(resolvedCWD)` and call `launcher.ResolveSandbox` with `PreviewGetenv` (which expands non-template `profileCtx.Env` values over `os.Getenv` without decrypting SOPS secrets).
  4. When `!sbRes.Disabled && sbRes.Config != nil`, clone `sbRes.Config` appending `"project-secrets"` to `Unguard`, build `customDefs` via `config.CustomGuardDefs(&cleanCfg)`, evaluate `sandbox.PolicyFromConfigWithCustomGuards` (passing `projRoot` and a non-empty placeholder `RuntimeDir` so `{{ .project_root }}` and `{{ .runtime_dir }}` templates expand cleanly) and `sandbox.EvaluateGuardsWithCustomGuards`, and fail closed on any error.
  5. Reject `resolvedCWD` if forward-contained in `policy.ExtraDenied` (`MatchesPathContainedWithVars`) or in any `GuardResult.Protected` directory not matching an `EvalSymlinks`-canonicalized `GuardResult.Allowed` carve-out.
- `NewProfileWorkspaceFilter(cfg, configDir, profileName, homeDir) conversation.WorkspaceFilter` memoizes `ValidateContinuationWorkspace` results by cleaned workspace path in a `sync.RWMutex`-guarded map (`ws == ""` returns `false` immediately).

### Zero-Cycle Consumer Migration & Dead-Code Deletion (`~635` Consumer Lines + `internal/transcript`)
- **`internal/handoff` (`extract.go`, `types.go`, `scrub.go`) + `internal/launcher` (`handoff_wire.go`, `launcher.go`):** Replace `Request.{SourceEnv, SourceArgs, OpencodeBinary}` with `SourceStore conversation.Store`; re-export `MinExactSecretLen = conversation.MinExactSecretLen`; delete `openSafeRegular`, `findJSONLBySessionID`, `jsonlHeaderHasSessionID`, `sourceTranscriptEnvForHandoff`, `ProfileTranscriptEnv`, `ProfileTranscriptEnvForHarness`, and `ProfileOpenCodeListOptions`.
- **`internal/agentquery` (`types.go`, `mcp_server.go`, `adapters.go`, `worker.go`):** Replace `SessionConfig.{TranscriptEnv, TranscriptEnvForHarness, OpencodeBinary}` with `Stores map[string]conversation.Store`; route ranking, turn inspection, and redaction to `conversation.{Score, DefaultCatalog().ReadTurns, ScrubText, Sanitize*}`.
- **`internal/usage/session_meta.go`:** Normalize `<pi-root>/sessions` to `<pi-root>` when constructing `Store.Roots`, replace the 300-line `enrichClaudeSessions` / `enrichPiSessions` / `enrichCodexSessions` walkers with `conversation.DefaultCatalog().LookupMeta` across `claude`, `pi`, and `codex`, decrementing one shared `2000`-file counter (`stopping once remaining == 0`) under the `2s` deadline.
- **`internal/tui/convsearch`, `internal/tui/modal`, `internal/tui/permchat`, `cmd/aide/{resume,session}.go`:** Collapse `LoadLocal` + `LoadOpenCode` + `openCodePending` + `openCodeLoadedMsg` + `filterAllowedWorkspaces` into `LoadSessions func(context.Context) conversation.ListResult` backed by `launcher.ListProfileConversations`; delete the wrapper and markdown snippet-cleanup regexes in `convsearch/render.go` in favor of `conversation.CleanSnippet` / `SanitizeTitle` (retaining only TUI UUID-suffix display trimming if needed); remove the 256-entry `probeWorkspaces` `os.Stat` loop over already-validated `res.Sessions` (keeping only a 1-stat check on `CurrentSession.Workspace`); surface sanitized `ListResult.Warnings` in `convsearch`; and wire `permchat` secret-paste detection to `conversation.ScrubText`.
- **`internal/harness/resume.go` & `internal/launcher/opencode_host_seed.go`:** Delegate `harness.IsValidSessionToken` to `conversation.IsValidSessionID`, add `OMP_CONFIG_DIR` fallback in `ompSessionsDir`, relocate `prepareIsolatedOpenCodeHostDir` / `buildIsolatedOpenCodeHostEnv` / `runInProcessGroup` into `internal/launcher/opencode_host_seed.go` next to `seedOpenCodeScratchAuth`, and delete `internal/transcript/`.

### Documentation, Coverage & Nix Sync ([AGENTS.md](../../../AGENTS.md) Compliance)
- Update [DESIGN.md](../../../DESIGN.md): replace `internal/transcript/` with `pkg/conversation/` in the Architecture tree, add `modernc.org/sqlite` under Dependencies, add cross-reference notes on `DD-45`, `DD-47`, and `DD-48`, and record `DD-50` (`pkg/conversation` boundary & per-harness `Provider` architecture).
- Update [.gate.md](../../../.gate.md): migrate `internal/transcript/**` path globs and `transcript.ScrubText` references (`async-result-filter-parity`, `resolved-secret-exact-scrub`, `host-helper-no-untrusted-exec-or-raw-db`, `tui-async-init-no-sync-fs`) to `pkg/conversation/**` and `conversation.ScrubText`.
- Update [.testcoverage.yml](../../../.testcoverage.yml): replace `^internal/transcript$` with `^pkg/conversation$` at `threshold: 80`.
- Update [flake.nix](../../../flake.nix): refresh `vendorHash` after `go mod tidy` adds `modernc.org/sqlite`.

---

## 7. Security, Performance & Edge-Case Risks

### Risk & Mitigation Matrix

| Risk | Impact | Mitigation |
|---|---|---|
| Aider `--chat-history-file` points outside repo or to `.env` / `~/.ssh/config` during unsandboxed host handoff | Host file contents copied into `<runtimeDir>/handoff-*.md` | `Store.HistoryFile` is opened strictly via `openStoreRoot(store.Roots[0])`, `.env*`/`.envrc` basenames and headerless files are rejected, and `ProfileStoreForHarness` validates against `ControlPlaneChecker`, `never_allow`, and sandbox denies. |
| Secret token straddles rune 360/160 or is wrapped in markdown delimiters | Prefix of live credential leaks into snippet or handoff | Mandatory `cleanTurnText -> ScrubText (>= MinExactSecretLen, longest-first) -> CleanSnippet / SanitizeTitle` pipeline scrubs full untruncated prose before markdown flattening or rune slicing. |
| Symlinked store root, intermediate subpath, `.db`/`-wal`/`-shm`/`-journal`, or FIFO | Reader blocks on FIFO or escapes store root | `openStoreRoot` verifies `os.Lstat(rootDir)` non-symlink dir before `os.OpenRoot`; files use `O_NONBLOCK\|O_NOFOLLOW` + `IsRegular()`; `sqlite.go` checks per-segment `root.Lstat` on `relPath` and SQLite journal siblings + RFC-3986 `url.URL` `file:` URI + `defer db.Close()` + `immutable=1` fallback. |
| 450 `/tmp` probes, foreign-profile sessions on shared stores, or auto-titled 1-turn pings | Active profile's real chats are omitted or polluted by `"hi"` pings | `MaxSessions` applies post-filter (backed by `MaxRawCandidates = 5000`), OpenCode `location-switched` runs before `WorkspaceFilter`, and `ExplicitTitle` is `true` strictly for user-authored renames. |
| Concurrent `Catalog.List` goroutines invoke `WorkspaceFilter` on 30–70 MiB stores | Data race under `-race` or cold-start stall | `NewProfileWorkspaceFilter` memoizes `ValidateContinuationWorkspace` behind `sync.RWMutex`; depth-1 `peekRecordKind` skips non-prose blobs pre-JSON; unified backward scanner sweeps `[headEnd, tailPos)` stopping early on user renames; `ReadTurns` tail-seeks at `256 MiB` and scrubs only post-compaction records. |
| `config.LoadQuiet` skips global `registerCustomGuards`, or sub-project deny rule / single-segment glob is configured | Custom guards fail open or fail-closed with `unknown guard`, or valid project blocked | `ValidateContinuationWorkspace` uses `aidectx.ResolveSelected` + per-config `config.CustomGuardDefs` (`PolicyFromConfigWithCustomGuards` / `EvaluateGuardsWithCustomGuards`, Zero global mutation), unguards `project-secrets`, expands globs in forward-only `MatchesPathContainedWithVars`, and canonicalizes `GuardResult.Allowed`. |

### Operational Timeouts & Budgets
- **SQLite query bounds:** Each `openReadOnlySQLite` invocation applies a `1500 ms` SQLite busy timeout and a `2 s` Go `context.WithTimeout` query deadline (`MaxOpenConns(1)`), degrading non-fatally into `ListResult.Warnings` on lock contention or corruption while treating `os.ErrNotExist` as empty with no warning.
- **Usage metadata enrichment bound:** `aide usage` (`internal/usage/session_meta.go`) enforces a single `2 s` context timeout and a single `2000`-file counter decremented across `claude`, `pi`, and `codex` `LookupMeta` calls. (Static byte/rune/session caps are defined in Section 4's `const` block.)

---

## 8. Verification & Testing Strategy

### Architectural Purity & Performance Benchmarks (`pkg/conversation/module_test.go`)
- **`TestNoInternalImports`:** Parses every non-test `.go` file in `pkg/conversation` via `go/parser` and fails if any import path starts with `github.com/jskswamy/aide/` outside `pkg/conversation`.
- **`BenchmarkCatalogList`:** Benchmarks concurrent `Catalog.List` across seeded multi-provider stores (including multi-megabyte JSONL blobs and WAL SQLite databases) to verify the `< 50 ms` warm / `< 150 ms` cold target budgets and zero per-line blob unmarshaling allocations.

### Committed Unit, Race & Adversarial Security Suite (`>= 80%` Coverage in [.testcoverage.yml](../../../.testcoverage.yml))
- **Per-provider fixture table tests:**
  - **Claude:** `custom-title` followed by stale `ai-title`, early `custom-title` ahead of `20 MiB` middle gap + trailing `ai-title`, depth-1 `api-request-blob` fake nested user messages, `<uuid>/subagents/agent-*.jsonl` exclusion, `471 KiB` trailing telemetry, `603 KiB` leading compaction preamble (`isCompactSummary`), turn-1 `/mcp` & `/effort` replacement, image-only `[Attachment]` fallback, `/clear` fork inheriting `customTitle`, mid-session `cwd` switch, and `LookupMeta` `sessions-index.json`-only & 1-turn ping enrichment.
  - **Antigravity (`agy`):** `conversation_summaries.db` (space-separated and `'0001-01-01'` `last_modified_time`, `parent_conversation_id`/`agent_name`/`nesting_depth` subagent exclusion, multi-URI `workspace_uris` percent-decoding, DB-only 0-turn ghost drop, `conversations_fts` title fallback, `ExplicitTitle: false` on auto-titled pings), `history.jsonl` `"conversationId"` fallback with warning (and zero warning when uninitialized), `USER_INPUT` (`source: "USER_EXPLICIT"`) / `PLANNER_RESPONSE` (`tool_calls[].name`) vs `GENERIC`, and post-`CHECKPOINT` `transcript_full.jsonl` `(step_index, type)` recovery.
  - **OpenCode:** Batched `v2` (`session_v2`, `project.worktree`, `parent_id IS NULL`, `time_archived IS NULL`, exclusive `session_part` `type='text'` precedence over inline `session_message.data`, post-`location-switched` `WorkspaceFilter`, `ExplicitTitle: false` on auto-titled pings, `compaction.summary` `RoleSummary`, deduplicated `ToolNames`, `MaxInputBytes` trimming), plus missing-`session_v2` warning degradation and zero warning on missing DB.
  - **Pi & OMP:** `8.59 MiB` single JSONL line followed by trailing blob (`32 MiB` tail lookback), `> 256 MiB` `ReadTurns` tail-seek alignment, bounded partial-line seek drain, aborted `<skill>` bump (`stopReason: "aborted"`), `<session>/<run>/run-0/session.jsonl` exclusion, OMP line-0 padded `title` + `title_change` + `history.db` `session_titles` (ignoring orphan DB IDs), disjoint `pi` vs `omp` stores, and `<pi-root>/sessions` normalization + shared `2000`-file budget decrement in `internal/usage`.
  - **Codex, Gemini & Aider:** Codex `<root>/sessions` confinement (ignoring `<root>/plugins/**` fixtures) + `state_5.sqlite` `threads` (`threads.name` `ExplicitTitle: true` vs `threads.title` `ExplicitTitle: false`) + `compacted` `RoleSummary` + `LookupMeta`; Gemini unconditional `MaxInputBytes` whole-file JSON guard even when `RejectOversized == false`; Aider `openStoreRoot(store.Roots[0])` confinement (rejecting `../`, absolute outside paths, `.env*`, and headerless files) + `ReadOptions.Since` (`-2s` tolerance) slicing preserving `VTFallback`.
- **Cross-cutting security, starvation & `-race` tests:**
  - Secret tokens (`sk-...` and `ExactSecrets` `>= MinExactSecretLen` containing backticks/`**` and overlapping prefixes) straddling rune 160 and rune 360 redact completely to `[REDACTED]`.
  - Symlinked `Store.Roots[i]` across JSONL/Gemini/Aider/SQLite providers; SQLite paths containing spaces, `?`, `#`, and `%`; intermediate `relPath` symlink, symlinked `.db`/`-wal`/`-shm`/`-journal`, and FIFO rejection; read-only directory `immutable=1` fallback; zero leaked FDs after `Close`.
  - 450 newer foreign-profile/ghost records ahead of 10 valid sessions return all 10 valid sessions (`ProviderListResult.{ScannedRecords, Truncated}`).
  - Concurrent `Catalog.List` across all 6 listable providers calling `NewProfileWorkspaceFilter` under `go test -race`.
  - `ValidateContinuationWorkspace` tests (`internal/launcher/dashboard_runner_test.go`): `config.LoadQuiet` / in-memory `cfg.CustomGuards` (`type: default`, `guard_types`, and `opt-in` via `guards_extra`/`enable_guard`) without `config.Load`; matchless non-default profile (`ResolveSelected`); parent tree or single-segment glob (`~/clients/*/restricted`) in `sandbox.denied`; `{{ .project_root }}/.secret` and `.git/hooks` inside a repo (including from a repo subdirectory) not blocking; capability `unguard`, symlinked `GuardResult.Allowed` carve-out, and `sandbox: false` not blocking; shared-profile `ResolveOpenCodeDBPath` ignoring ambient `OPENCODE_DB`; Linux dual-root Claude store resolution.

### Repository Quality Gates (Portable CI & Pre-Merge)
- `make all`, `make test/coverage`, `make lint`, `make security/gosec`, `make security/vuln`, and `nix build` ([flake.nix](../../../flake.nix) `vendorHash` verification).

### Optional Author-Workstation Differential Parity Check
- When the author's local untracked 2,686-record audit corpus is present outside the repository (non-blocking and skipped in CI and on other machines, where the committed fixture suite above serves as the portable gate), invoke `launcher.ListProfileConversations` and `Catalog.ReadTurns` via a local dump check against the independent baseline to confirm 219/219 real conversations match with 0 subagent leaks and 0 title/role/snippet regressions.

---

## 9. Evidence & Review Provenance

### Grounded Architecture Evidence
- **Code revision:** `356ed696cb3099d258d3fad842a6a469d5527ac6` (branch `feat/front-running-resume-and-chat-config`, clean working tree, 972 indexed files / 17,958 nodes / 105,755 edges).
- **Analyzed seams & repository source references:**
  - Legacy transcript & harness seams: `internal/transcript/{search,transcript,scrub,open_unix,open_other}.go` (46 outbound, 67 inbound edges), `internal/harness/{harness,resume}.go` (53 inbound edges), `internal/config/{config,custom_guards,profile_dirs,schema}.go`.
  - Reference `pkg/*` isolation & sandbox/guard seams: `pkg/seatbelt/{module,module_test}.go`, `pkg/seatbelt/guards/{registry,guard_custom,guard_filesystem,guard_project_secrets,guard_dev_credentials,guard_multiplexer}.go`, `internal/sandbox/{policy,sandbox}.go`, `internal/launcher/sandbox_resolve.go`, `internal/session/changeset.go`, `internal/context/{resolver,git}.go`.
  - Consumer packages: `cmd/aide/{resume,session}.go`, `internal/launcher/{dashboard_runner,handoff_wire,launcher,modal_runner,opencode_db,ranker_pool,readonly_spawner}.go`, `internal/agentquery/{adapters,mcp_server,types,worker}.go`, `internal/handoff/{handoff,extract,scrub,types}.go`, `internal/usage/session_meta.go`, `internal/tui/convsearch/{model,render}.go`, `internal/tui/modal/types.go`, `internal/tui/permchat/model.go`.
  - Build, coverage & architecture docs: [go.mod](../../../go.mod), [Makefile](../../../Makefile), [flake.nix](../../../flake.nix), [.testcoverage.yml](../../../.testcoverage.yml), [.gate.md](../../../.gate.md), [DESIGN.md](../../../DESIGN.md).
- **Direct binary-free wire & SQLite DDL evidence:** Verified live `sqlite_master` DDLs, `PRAGMA journal_mode=wal` state, record-type enumerations, and timestamp formats directly from local `conversation_summaries.db`, `opencode.db`, `history.db`, `state_5.sqlite`, and JSONL stores without invoking any harness binary, alongside a 2,686-record blind differential audit.
- **Coverage gaps:** Local `codex` `state_5.sqlite` currently has 0 rows; its `threads` DDL was verified directly from `sqlite_master` and is covered by seeded SQLite unit fixtures in Section 8.

### Review Records
- **Review mode:** Full (default) — user selected `/egm:egm-review` (Uninterrupted Stages 5–8) + `ponytail-review` | **Scope:** Public `pkg/conversation` boundary, `modernc.org/sqlite` dependency, retirement of `internal/transcript`, confined Aider `HistoryFile`, and per-config custom-guard-aware memoized `ValidateContinuationWorkspace`.
- **Completed reviews & dispositions:**
  - `superpowers:builder-check` (`56ea7bb8`): 4 schema/contract clarifications — **all resolved**.
  - `ponytail:ponytail-review` (`85adfa5b`, Passes 1–5): All findings resolved; Pass 5 final verification returned **`Verdict: Ship.`** (`0` findings).
  - `/egm:egm-review` Uninterrupted Stages 5–8 + Delta Waves (`egm-zoom-out` `88c24b8d`/`839a7312`/`98e6341f`, `egm-inventive-catalyst` `49c6f64b`, `egm-comprehension` `137a9b68`/`1196b16d`, `egm-design` `41572ed8`/`fcbc7ff2`, `egm-structural` `0d81c39d`/`82d67235`, `egm-style` `e23c5f68`/`45d44138`): All 13 consolidated items (`B1–B3`, `M1–M7`, `N1–N3`) plus delta fixes (`config.CustomGuardDefs` under `LoadQuiet` + `aidectx.ResolveSelected`, `openStoreRoot` non-symlink check across all providers, depth-1 `peekRecordKind`, Gemini whole-file cap & `256 MiB` JSONL tail-seek, `MinExactSecretLen = 8`, `.gate.md`-compliant `ResolveOpenCodeDBPath`, and glossary/calibration clarifications) resolved — **final delta verification returned `0 Blockers, 0 Majors, 0 Nits`**.
- **Review status:** Approved by user on 2026-12-19.
