# Rich Usage TUI and Daemonless Background Cache

* **Status:** Approved (2026-12-02)
* **Date:** 2026-12-02
* **Amends:** `docs/superpowers/specs/2026-11-09-aide-usage-command-design.md`, `docs/superpowers/specs/2026-11-16-usage-unscoped-agents-design.md`

---

## 1. Overview, Glossary & Problem

### Domain Terms (Self-Contained Context)
* **Harness (`internal/harness`):** An AI coding-agent CLI managed by `aide` (e.g., `claude`, `codex`, `opencode`, `pi`, `gemini`, `copilot`, `agy`). Harnesses with `SupportsProfiles() == true` can be isolated per profile via environment variables pointing at separate native config directories.
* **Profile (`config.Context`):** A named aide configuration scope (e.g., `default`, `work`, `firmus`) matched by repository remote or working directory (CWD). `ensureBuiltinDefault()` synthesizes `"default"` in `cfg.Contexts` unless `LegacyMonolithic` is true or no harness is configured/found on `PATH` (and `aidectx.Resolve` still resolves empty configs to `"default"`). Isolated profiles (`SelectsConfigDir() == true`) give profile-capable harnesses their own native config directories (`Context.NativeConfigDir`, e.g., `~/.claude-work`), while the `default` profile (`SelectsConfigDir() == false`) uses the harnesses' shared global directories (`~/.claude`, `~/.pi/agent`, etc.).
* **Backend (`internal/usage.Backend`):** `aide`'s data-driven adapter for external usage tools (currently `ccusage`). It defines:
  * `HarnessEnv`: maps each profile-capable harness (`claude`, `codex`, `copilot`, `pi`, `opencode`, `gemini`) to its backend env var and optional subdir suffix.
  * `ScrubEnv`: removes managed harness env vars from an inherited process environment.
  * `ProfileEnv`: maps profile-capable harnesses in `HarnessEnv` to a profile's `NativeConfigDir` (even if missing on disk) and points `UnscopedVars` — env vars for agents `aide` cannot isolate per profile (such as `ANTIGRAVITY_DATA_DIR`, `AMP_DATA_DIR`, `GOOSE_PATH_ROOT`, etc.) — to `/dev/null/aide-unscoped` for isolated named profiles so they never leak global data into a named profile.
  * `AllEnv`: merges existing profile directories across all configured profiles (comma-separated for list-capable vars, omitting `PI_AGENT_DIR` so `ccusage` reads its configured Pi named stores instead).
  * **Pi named stores (`pi.stores`, `aide usage --setup`, `IsolatePiStores`):** For `pi`-format session stores, `aide usage --setup` writes per-profile entries into `~/.claude/ccusage.json`'s `pi.stores` so `--all` reports label each profile. Because `ccusage` rejects named stores that overlap `PI_AGENT_DIR`, single-profile runs use `IsolatePiStores` to pass `ccusage` a temporary config file with `pi.stores` stripped while scoping via `PI_AGENT_DIR`.
* **`sessionhost` (`internal/sessionhost`):** `aide`'s foreground interactive PTY + shadow `libghostty-vt` terminal supervisor that stays alive for the lifetime of an interactive coding-agent session.
* **State directory (`sessionctl.DefaultStateDir`):** `$XDG_STATE_HOME/aide` (defaulting to `~/.local/state/aide`). Unlike `internal/statedir.Path` (which falls back to `~/.local/state/aide` for legacy files even when `XDG_STATE_HOME` is set), `sessionctl.DefaultStateDir` always honors `XDG_STATE_HOME` strictly so `sessionhost`, `dashboard`, `modal`, and `usage` never split state across two directories.
* **`aide-control` always-guard (`pkg/seatbelt/guards/guard_aide_control.go`):** A non-unguardable sandbox rule that denies read, write, and Unix-socket access to `$XDG_STATE_HOME/aide/` (and `~/.local/state/aide/`) on macOS Seatbelt, omits/denies it in Linux Landlock and `bwrap`, and blocks agent-requested path grants to it via `session.CheckControlPlanePath`.

### The Problem
`aide` exposes usage reporting in three places: bare `aide usage`, `aide config`'s Usage tab (`internal/tui/dashboard/area_usage.go`), and the mid-session `Ctrl+]` modal's Tab 3 (`internal/tui/modal/tab_usage.go`). Today this has two severe pain points:

1. **Slow, blocking, timeout-prone cold reads:** Every open of the Usage tab, every scope toggle (`p`), and every `Ctrl+]` Tab 3 open synchronously invokes `internal/usage.LoadReport`, which runs `ccusage daily --json` (5s timeout) followed sequentially by `ccusage session --json` (3s timeout) without `--sections`, `--by-agent`, or `--offline`. On real multi-week logs this takes 2.5–5s per call and frequently times out.
2. **Flat, table-only UX:** Bare `aide usage` execs `ccusage`'s CLI table directly, and `aide config`'s Usage tab duplicates report structs to render basic text tables (`Daily`, `Sessions`, `Models`). Structured JSON that `ccusage` already emits in one pass — `daily`, `weekly`, `monthly`, `session`, per-agent breakdowns (`--by-agent`), per-model input/output/cache splits (`modelBreakdowns`), and active 5-hour billing blocks with burn-rate projections (`ccusage blocks --json --recent`) — goes unused.

Because interactive `aide` sessions already run inside a long-lived `sessionhost`, `aide` can maintain a fast, daemonless on-disk usage cache under `$XDG_STATE_HOME/aide/usage/` and power a shared rich TUI across all usage surfaces.

---

## 2. Goals

1. **Rich Shared Usage TUI (`internal/tui/usageview`):**
   * Bare `aide usage` (plus `--all` or `--profile <name>`) when **both stdin and stdout are interactive TTYs** opens a full-screen BubbleTea + Lipgloss usage dashboard instead of blocking on raw `ccusage` CLI output.
   * One embeddable `usageview.Model` powers both standalone `aide usage` and `aide config`'s Usage tab (`internal/tui/dashboard/area_usage.go`), eliminating duplicated report structs and plain tables.
   * Four switchable views (keyboard + mouse clicks via `bubblezone` / `tui.RenderSectionPills`):
     * **Overview:** Responsive KPI cards (Today, Last 7d, Last 30d, All-Time spend, tokens, and cache-hit ratio), live-computed active 5-hour billing block bar (elapsed %, remaining time, burn rate, projection), 14–30d spend sparkline, and side-by-side Top Agents / Top Models horizontal bar charts.
     * **Trends:** Switchable Daily / Weekly / Monthly granularity and Cost ($) vs. Tokens metric, rendered with a vertical bar chart, a Daily calendar spend heatmap (7 weekday rows × up to 16 weeks), and a scrollable ledger.
     * **Breakdown:** Switchable By Agent, By Model (with stacked Input/Output/Cache composition bars), and By Profile (available in `--all` scope, comparing configured profiles via cached snapshots).
     * **Sessions:** Sortable (Cost, Tokens, Recent) and live-filterable (`/`) session list with expandable per-model detail (`Enter`).
   * Graceful degradation on `NO_COLOR`, `TERM=dumb`, and narrow (`<80` col) terminals with explicit ASCII fallback glyphs for every chart/icon and single-column stacking.
   * **Role of `libghostty-vt`:** `libghostty-vt` (`internal/sessionhost/vt.go`) remains the shadow terminal emulator that snapshots and restores the underlying agent screen during mid-session overlays (`Ctrl+]` modal and `Ctrl+O` config dashboard). All TUI rendering uses BubbleTea + Lipgloss truecolor/Unicode primitives so the UI works consistently in Ghostty, Rex, WezTerm, Kitty, and standard terminals.
2. **Instant Cached Reads & Daemonless Background Refresh:**
   * All three UI surfaces (`aide usage`, `aide config` Usage tab, and `Ctrl+]` modal Tab 3) read cached JSON snapshots from `$XDG_STATE_HOME/aide/usage/` immediately (`<5ms`) and show a freshness pill (`Updated @ HH:MM (Xm ago)`).
   * **Single-lock daemonless refresh across running `sessionhost` instances:** Active `sessionhost` instances wake on `usage.refresh_interval` (default `5m`, plus startup jitter), check snapshot freshness, and contend non-blockingly (`flock`) on a single `$XDG_STATE_HOME/aide/usage/refresh.lock`. Only the single winner executes `ccusage` to refresh stale scopes (`--all`, its own active profile, and any previously cached profiles), keeping background CPU bounded and eliminating leader/status lock races.
   * **Cold-start / no-session fallback:** When no `aide` session is running (or the viewed snapshot is missing/stale and `refresh_interval > 0`), the UI renders any valid cached snapshot immediately with `Updated @ <time> · refreshing…` (or `Refreshing usage data…` on cold cache) and spawns a detached one-shot `aide usage --refresh-cache` worker that refreshes the requested scope and exits cleanly. Open UIs auto-reload via lightweight `os.Stat` polling as soon as the snapshot updates on disk.
3. **Single-Pass `ccusage` Extraction:**
   * Replace sequential `daily` + `session` runs with a single `ccusage daily --json --by-agent --sections daily,weekly,monthly,session --offline` pass plus a best-effort `ccusage blocks --json --recent --offline` pass, with graceful fallback on older `ccusage` binaries.
4. **Preserve CLI Passthrough & Profile Isolation:**
   * Explicit `ccusage` arguments (`aide usage daily`, `aide usage blocks --active`, `aide usage -- --help`), non-TTY stdin/stdout (`aide usage | cat`, `aide usage < /dev/null`), and `aide usage --raw` preserve exact `ccusage` CLI passthrough.
   * `aide usage --setup [--force]` remains unchanged.
   * `aide usage --refresh` opens the TUI and forces an immediate refresh of the active scope (or runs synchronously when non-TTY).

---

## 3. Non-Goals & Anti-Goals

### Non-Goals
* **Persistent background daemon (`aided`):** `aide` does not install or run a persistent daemon. Refreshing is piggybacked on active foreground `sessionhost` processes or handled by a short-lived one-shot worker that exits immediately after updating the cache.
* **Replacing `ccusage` parsing or pricing:** `ccusage` remains the external data engine behind `internal/usage.Backend`.
* **Third-party Go charting libraries:** Charts (horizontal bars, sparkline, vertical bar chart, calendar heatmap) are pure Go using existing `lipgloss` styles — zero new dependencies in `go.mod`.
* **Server-side quota APIs:** Active 5h block bars reflect `ccusage blocks` local log projections, not remote provider quota APIs.

### Anti-Goals (Hard Invariants)
* **Wrong-profile data is never acceptable:** Every cached snapshot is keyed by scope (`all` vs. `profile:<name>`) AND a SHA-256 `ConfigFingerprint` over backend identity, scope, sorted resolved `scopeEnv` (pre-temp-config), and the SHA-256 **contents** of every applicable `ccusage.json`. Cached/background fetches run from a neutral working directory (`cacheDir`, never the caller's repo CWD or `homeDir` where `~/.ccusage/ccusage.json` might exist), skip CWD `.ccusage/ccusage.json`, always scrub `UnscopedVars` before applying `scopeEnv`, and apply `PrepareIsolatedPiConfig` identically across both `daily --sections` and `blocks`.
* **Zero sandbox exposure or cache poisoning:** Cache files and `refresh.lock` live strictly under `$XDG_STATE_HOME/aide/usage/` (`0700` dirs verified with `os.Lstat` against symlinks, `0600` files, `O_CLOEXEC | O_NOFOLLOW` on lock FDs), which is already read+write+socket denied to sandboxed agents by the `aide-control` always-guard (Seatbelt), omitted/denied in Linux Landlock and `bwrap`, and blocked by `session.CheckControlPlanePath`.
* **Never wipe good cached data on transient failure:** If a refresh fails when a fingerprint-matching snapshot with non-zero `UpdatedAt` already exists, the prior `report` and `updated_at` are preserved while recording `last_attempt_at` and `last_error` for a non-blocking warning badge.
* **Zero launch latency and zero terminal corruption:** `sessionhost` never blocks launch on `ccusage`, never writes background config warnings to `os.Stderr` over a raw-mode PTY, never leaks lock FDs into children (`O_CLOEXEC`), and always restores terminal state before waiting on non-PTY background task teardown (`<500ms`).

---

## 4. Architecture & Module Ownership

### Dependency Direction (Zero Cycles)

```text
cmd/aide (usage.go, config.go)
  ├──► internal/tui/usageview ──► internal/tui
  │                         └──► internal/usage ──► internal/config, internal/context, internal/harness, internal/fsutil
  ├──► internal/tui/dashboard ──► internal/tui/usageview, internal/tui, internal/usage
  └──► internal/launcher (launcher.go, modal_runner.go, dashboard_runner.go)
                       ├──► internal/sessionhost (injects BackgroundTask; sessionhost does NOT import usage/config)
                       ├──► internal/tui/modal ──► internal/tui, internal/tui/usageview (pure chart helpers), internal/usage
                       └──► internal/usage (background refresh loop wiring)
```

### Owning Modules & Seams
* **`internal/usage`:** Owns canonical `Scope`, `Report`, single-pass `FetchLiveReport`, cache storage (`cache.go`), `ConfigFingerprint`, single-file `flock` (`lock_unix.go` / `lock_other.go`), process-group helpers (`proc_unix.go` / `proc_other.go`), `LoadCachedOrRefresh`, `LoadProfileSummaries`, `RunBackgroundRefreshLoop`, and detached one-shot `SpawnBackgroundRefresh` (behind an injectable `BackgroundSpawner` seam for tests).
* **`internal/config` & `schemas/`:** Adds optional top-level `Usage *UsageConfig` to **both** `config.Config` (`schema.go`) and `CoreConfig` + `extractCoreConfig()` (`split.go`), registers `ValidateUsage()` in both `config.Load` (`config.go`) and `validateConfigStruct` (`writer.go`), adds a side-effect-free `config.LoadQuiet(configDir, projectDir)` (skips stderr gateway-config warnings and process-global `registerCustomGuards`), and updates `schemas/config.schema.json` + `jsonschema_drift_test.go`.
* **`internal/sessionhost` (`host.go`):** Adds a single optional `BackgroundTask func(ctx context.Context)` field to `sessionhost.Config`. `Host.Run` starts it in a dedicated `bgWG` (separate from PTY/signal `loopWG`) after `startControlServer()`. In `Host.Run`, `defer func() { bgCancel(); bgWG.Wait() }()` is registered **before** `defer h.restoreTerm()` so LIFO defer ordering guarantees terminal restoration happens before `bgWG.Wait()` on both normal returns and panics, and explicit exit teardown restores termios before waiting (`<500ms` via process-group `SIGKILL` + `WaitDelay: 300ms`). `sessionhost` does **not** import `internal/usage` or `internal/config`.
* **`internal/launcher` (`launcher.go`, `modal_runner.go`, `dashboard_runner.go`):**
  * `launcher.go` (`Launcher.Launch`, where `sessionhost.Config` is assembled) wires `BackgroundTask` to `usage.RunBackgroundRefreshLoop(...)` when `StateDir != ""`.
  * `modal_runner.go` passes `req.StateDir` into `modal.DefaultUsageLoader(configDir, cwd, home, stateDir)`.
  * `dashboard_runner.go`, `cmd/aide/config.go`, and `dashboard.normalizeConfig` pass/default `StateDir` via `sessionctl.DefaultStateDir(homeDir)`.
* **`internal/tui/usageview`:** New focused package owning `usageview.Model` (`ModeStandalone` and `ModeEmbedded`), pure-Go chart renderers (`RenderSparkline`, `RenderHBar`, `RenderVBarChart`, `RenderCalendarHeatmap`, `RenderActiveBlockBar`) reusing `internal/tui` chrome (`RenderSectionPills`, `ClickedSectionPill`, `RenderTitledBox`, `RenderDivider`, `RenderKeyHints`, `Banner`, `Truncate`, per-instance atomic `zonePrefix`), and `IsUsageMsg(tea.Msg) bool` for parent-shell routing.
* **`internal/tui/dashboard` (`types.go`, `runner.go`, `dashboard.go`, `area_usage.go`):** Adds `StateDir string` to `dashboard.Config`, replaces duplicated `UsageReport` structs in `area_usage.go` with `usageview.Model` (`ModeEmbedded`), initializes `m.usage.SetActive(initial == AreaUsage)` inside `dashboard.NewModel` (since BubbleTea `Init()` uses a value receiver), exposes `UsageModel.Invalidate()` (replacing direct `m.usage.loaded = false` mutation on `onboardAppliedMsg` — the message emitted after onboarding saves config — refreshing the profile list, `RefreshInterval`, and reloading immediately if `AreaUsage` is active), delegates `IsCapturingInput` and `HandleEsc` to `usageview`, updates `onAreaActivated()` to call `m.usage.SetActive(m.ActiveArea() == AreaUsage)`, preserves `s` Pi-store setup, and routes `usageview.IsUsageMsg` unconditionally to `m.usage` in `dashboard.Model.Update`.
* **`internal/tui/modal` (`types.go`, `modal.go`, `tab_usage.go`):** Imports `internal/tui/usageview` strictly for pure sparkline/5h-block renderers (zero cycle). Initializes `m.usage.SetActive(m.tabBar.ActiveIndex() == 2)` (tab ID `"usage"`) in `modal.NewModel`, drops eager `loading: deps.LoadUsage != nil` in `modal.NewUsageModel`, calls `m.usage.Init()` from `modal.Model.Init()` **only** when `m.ActiveTabIndex() == 2` (so `Ctrl+]` opening Tab 1 never triggers background spawns, while `Ctrl+B d` / `InitialTab: "usage"` loads immediately), updates `selectTab`/`nextTab`/`prevTab` (and `startCreateCapFromEPERM()` calling `selectTab(0)`) to return `tea.Cmd` and call `m.usage.SetActive(m.tabBar.ActiveIndex() == 2)`, routes `modal`'s own `usageLoadedMsg`/`usageTickMsg`/`diagnoseDoneMsg` unconditionally to `m.usage` in `modal.Model.Update`, supports `r` force-refresh, and renders a compact KPI + live 5h block + 14d sparkline above the existing Effective Policy & Env Inspector.
* **`cmd/aide/usage.go`:** Dispatches interactive TTY bare `aide usage` (plus `--all` / `--profile` / `--refresh`) to the standalone `usageview` runner, preserves passthrough on `--raw`, non-TTY stdin/stdout, or explicit `ccusage` args, and handles hidden `--refresh-cache`.

---

## 5. Detailed Design

### 5.1 Configuration (`config.yaml`)

Add an optional top-level `usage` section mirroring `statusline`:

```yaml
usage:
  refresh_interval: 5m   # Go duration >= 30s, or "0" / "off" to disable background refresh
```

```go
// internal/config/schema.go
type UsageConfig struct {
    RefreshInterval string `yaml:"refresh_interval,omitempty"`
}

// DefaultUsageRefreshInterval is 5 * time.Minute.
// UsageRefreshInterval() trims whitespace, lowercases "off", and returns (duration, enabled):
//   ""                     -> (5*time.Minute, true)
//   "0" | "off" | d == 0   -> (0, false)   // includes "0s", "0m", etc.; never returns (0, true)
//   d >= 30*time.Second    -> (d, true)
```

* **Validation (`ValidateUsage()`):** Called from both `config.Load` (`config.go`) and `validateConfigStruct` (`writer.go`). Trims whitespace; accepts `""`, `"off"` (case-insensitive), `"0"`, or any valid `time.ParseDuration` string where `d == 0 || d >= 30*time.Second`. Rejects negative durations, unparseable strings, and `0 < d < 30s`.
* **Split-config & JSON Schema parity:**
  * Add `Usage *UsageConfig` to `CoreConfig` and `extractCoreConfig()` in `internal/config/split.go` so `WriteConfigTo` preserves `usage:` across saves.
  * Add `usage` property to `schemas/config.schema.json` (`refresh_interval` accepting `anyOf: [{"type": "string"}, {"const": 0}]` so both quoted `"0"`/`"off"`/`"5m"` and unquoted YAML `0` validate cleanly — with `UsageConfig.RefreshInterval` decoding YAML scalar `0` as `"0"` via `yaml.v3`). Register `config/UsageConfig` in `TestJSONSchemaStructParity` and `TestJSONSchemaDocumentValidation` (`internal/config/jsonschema_drift_test.go`).
* **Side-effect-free loader (`config.LoadQuiet`):** Add `LoadQuiet(configDir, projectDir string) (*Config, error)` in `internal/config/config.go` sharing the core load path with `Load` while skipping stderr warnings (`warnStaleGatewayChoices`, `warnKeylessGateways` — diagnostic messages printed on stale or keyless LLM gateway definitions) and process-global `registerCustomGuards(cfg)`. Also add `if projectDir == "" { return nil }` at the top of `loadProjectConfig` (`internal/config/config.go`) so calling `LoadQuiet(configDir, "")` skips `DiscoverProject("")` completely (never reading `./.aide.yaml` or invoking `git` in the process CWD). Background loops and `--refresh-cache` always call `config.LoadQuiet(configDir, "")`.

### 5.2 Canonical Usage Data Model & Single-Pass Fetch (`internal/usage`)

`internal/usage` defines the single canonical `Scope` and `Report` types used by cache storage, `usageview`, `dashboard`, and `modal`:

```go
type ScopeKind string

const (
    ScopeProfile ScopeKind = "profile"
    ScopeAll     ScopeKind = "all"
)

type Scope struct {
    Kind    ScopeKind `json:"kind"`              // "profile" or "all"
    Profile string    `json:"profile,omitempty"` // profile name when Kind == ScopeProfile
}

type PeriodEntry struct {
    Period       string   `json:"period"` // "YYYY-MM-DD", "YYYY-Www", or "YYYY-MM"
    InputTokens  int64    `json:"input_tokens"`
    OutputTokens int64    `json:"output_tokens"`
    CacheCreate  int64    `json:"cache_creation_tokens"`
    CacheRead    int64    `json:"cache_read_tokens"`
    CacheTokens  int64    `json:"cache_tokens"` // CacheCreate + CacheRead
    TotalTokens  int64    `json:"total_tokens"`
    TotalCostUSD float64  `json:"total_cost_usd"`
    Models       []string `json:"models,omitempty"`
}

type ModelSlice struct {
    ModelName    string  `json:"model_name"`
    InputTokens  int64   `json:"input_tokens"`
    OutputTokens int64   `json:"output_tokens"`
    CacheCreate  int64   `json:"cache_creation_tokens"`
    CacheRead    int64   `json:"cache_read_tokens"`
    TotalTokens  int64   `json:"total_tokens"`
    TotalCostUSD float64 `json:"total_cost_usd"`
}

type AgentEntry struct {
    Agent        string   `json:"agent"`
    Days         int      `json:"days"` // distinct daily rows where this agent appears
    InputTokens  int64    `json:"input_tokens"`
    OutputTokens int64    `json:"output_tokens"`
    CacheTokens  int64    `json:"cache_tokens"`
    TotalTokens  int64    `json:"total_tokens"`
    TotalCostUSD float64  `json:"total_cost_usd"`
    Models       []string `json:"models,omitempty"`
}

type ModelEntry struct {
    Model        string  `json:"model"`
    Days         int     `json:"days"` // distinct daily rows where this model appears
    InputTokens  int64   `json:"input_tokens"`
    OutputTokens int64   `json:"output_tokens"`
    CacheCreate  int64   `json:"cache_creation_tokens"`
    CacheRead    int64   `json:"cache_read_tokens"`
    TotalTokens  int64   `json:"total_tokens"`
    TotalCostUSD float64 `json:"total_cost_usd"`
}

type Session struct {
    SessionID       string       `json:"session_id"`
    Agent           string       `json:"agent,omitempty"`
    Project         string       `json:"project,omitempty"`       // optional from metadata
    LastActivity    string       `json:"last_activity,omitempty"` // RFC3339 / ISO-8601 date-time or YYYY-MM-DD
    Models          []string     `json:"models,omitempty"`
    InputTokens     int64        `json:"input_tokens"`
    OutputTokens    int64        `json:"output_tokens"`
    CacheTokens     int64        `json:"cache_tokens"`
    TotalTokens     int64        `json:"total_tokens"`
    TotalCostUSD    float64      `json:"total_cost_usd"`
    ModelBreakdowns []ModelSlice `json:"model_breakdowns,omitempty"`
}

type BillingBlock struct {
    ID                    string    `json:"id"`
    StartTime             time.Time `json:"start_time"`
    EndTime               time.Time `json:"end_time"`
    IsActive              bool      `json:"is_active"`
    Models                []string  `json:"models,omitempty"`
    InputTokens           int64     `json:"input_tokens"`
    OutputTokens          int64     `json:"output_tokens"`
    CacheCreate           int64     `json:"cache_creation_tokens"`
    CacheRead             int64     `json:"cache_read_tokens"`
    TotalTokens           int64     `json:"total_tokens"`
    CostUSD               float64   `json:"cost_usd"`
    BurnRateTokensPerMin  float64   `json:"burn_rate_tokens_per_min,omitempty"`
    BurnRateCostPerHour   float64   `json:"burn_rate_cost_per_hour,omitempty"`
    ProjectedTotalTokens  int64     `json:"projected_total_tokens,omitempty"`
    ProjectedTotalCostUSD float64   `json:"projected_total_cost_usd,omitempty"`
    HasProjection         bool      `json:"has_projection,omitempty"`
}

type Report struct {
    Scope           Scope         `json:"scope"`
    TotalCostUSD    float64       `json:"total_cost_usd"`
    InputTokens     int64         `json:"input_tokens"`
    OutputTokens    int64         `json:"output_tokens"`
    CacheCreate     int64         `json:"cache_creation_tokens"`
    CacheRead       int64         `json:"cache_read_tokens"`
    CacheTokens     int64         `json:"cache_tokens"`
    TotalTokens     int64         `json:"total_tokens"`
    UnpricedModels  []string      `json:"unpriced_models,omitempty"`
    ByAgentIncluded bool          `json:"by_agent_included"`
    Days            []PeriodEntry `json:"days,omitempty"`
    Weeks           []PeriodEntry `json:"weeks,omitempty"`
    Months          []PeriodEntry `json:"months,omitempty"`
    Sessions        []Session     `json:"sessions,omitempty"`
    Agents          []AgentEntry  `json:"agents,omitempty"`
    Models          []ModelEntry  `json:"models,omitempty"`
    ActiveBlock     *BillingBlock `json:"active_block,omitempty"`
    Warnings        []string      `json:"warnings,omitempty"`
    Unavailable     string        `json:"unavailable,omitempty"` // permanent unavailability (e.g., ccusage missing on PATH)
}
```

**Exported API migration:**
* Keep package-level `usage.FormatCount(int64) string`.
* Migrate `internal/tui/dashboard` and `internal/tui/modal` to consume `usage.Report`, `usage.Scope`, and `usage.CacheResult` directly — removing duplicate report/scope types (`dashboard.{UsageReport,UsageDay,UsageSession,UsageModelEntry,UsageScope,UsageViewMode,ParseCCUsageDailyJSON,ParseCCUsageSessionJSON}` and `modal.{UsageReport,UsageDay,UsageScope,ParseCCUsageJSON}`) and updating callers/tests in lockstep.
* Unify the injectable usage loader callback across `usageview.Config`, `dashboard.Deps`, and `modal.UsageDeps`:
  ```go
  type LoadUsageFunc func(ctx context.Context, scope usage.Scope, forceRefresh bool) usage.CacheResult
  ```

**Single-Pass Fetch (`FetchLiveReport`):**
1. **Binary check:** If `exec.LookPath(b.Binary)` returns `exec.ErrNotFound`, return `Report{Scope: scope, Unavailable: b.InstallHint}` (never treated as a transient error or written via `WriteFailure`).
2. **Fast empty-profile short-circuit:** For an isolated named profile (`ctx.SelectsConfigDir() == true`), check the directories emitted by `ProfileEnv` for `b.HarnessEnv` (excluding `UnscopedVars`). If none exist on disk (`os.Stat` + `IsDir`), return `Report{Scope: scope, ByAgentIncluded: true}` immediately without spawning `ccusage`.
3. **Environment & neutral working directory:**
   * Start from `ScrubEnv(os.Environ(), b)` AND strip all `b.UnscopedVars` before appending `scopeEnv` (`ProfileEnv` or `AllEnv`), ensuring outer shell exports cannot leak into `--all` or `default` cached snapshots un-fingerprinted.
   * Run all cached/background `ccusage` commands with `cmd.Dir = cacheDir` when `cacheDir` exists and is writable, falling back to `os.TempDir()` (and `tempDir = ""` for `os.CreateTemp`) when `cacheDir` is empty/unwritable — avoiding both `chdir: ENOENT` and `<repo>/.ccusage/ccusage.json` / `~/.ccusage/ccusage.json` auto-discovery.
   * Refactor `IsolatePiStores` into `PrepareIsolatedPiConfig(scopeEnv []string, workDir string, skipCWD bool, tempDir string) (configPath string, cleanup func(), err error)`. It is a no-op (returns `"", noop, nil`) when `PI_AGENT_DIR` is not present in `scopeEnv` (e.g., `ScopeAll`). Cached/background fetches pass `skipCWD = true` and `tempDir = cacheDir`, and pass the same `--config <configPath>` to **both** Step 5 and Step 6. CLI passthrough (`cmd/aide/usage.go`) keeps existing `skipCWD = false` behavior.
4. **Process-group safe execution (`proc_unix.go` / `proc_other.go`):** On Unix (`//go:build unix`), every `ccusage` subprocess starts with `SysProcAttr{Setpgid: true}`, `cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }`, and `cmd.WaitDelay = 300 * time.Millisecond` so cancellation tears down Node/Bun wrapper descendants immediately without blocking on inherited pipes.
5. **Primary pass (30s timeout):**
   ```
   ccusage daily --json --by-agent --sections daily,weekly,monthly,session --offline [--config <tmp>]
   ```
   * **SQLite lock retry:** For **any** scope where `ANTIGRAVITY_DATA_DIR` is not already excluded (`--all` and non-isolated `default` profile), if stderr contains `"database is locked"`, retry once with `ANTIGRAVITY_DATA_DIR=/dev/null/aide-unscoped` appended to `effectiveEnv` and attach a warning. (Replaces legacy `/nonexistent` and the modal-only `!includeSessions` scrub; existing tests in `report_test.go`, `area_usage_test.go`, and `tab_usage_test.go` update in lockstep.)
   * **Older `ccusage` fallback:** If stderr indicates an unknown flag (`--sections`, `--by-agent`, or `--offline`), record `usedLegacyFlags = true` (stripping `--offline` if rejected), fall back once to `ccusage daily --json` plus best-effort `ccusage session --json`, set `ByAgentIncluded = false`, roll up `Weeks` (ISO week `YYYY-Www`) and `Months` (`YYYY-MM`) client-side from `Days`, and attach a non-blocking upgrade hint warning.
6. **Active billing blocks pass (5s timeout, best-effort):**
   ```
   ccusage blocks --json --recent [--offline] [--config <tmp>]
   ```
   * Runs only if Step 5 succeeded. Inherits `effectiveEnv` (including any Step 5 `ANTIGRAVITY_DATA_DIR` lock retry) and omits `--offline` if Step 5 detected `--offline` is unsupported. Parses `blocks[]`, extracts the entry with `isActive: true` into `ActiveBlock`, and parses `burnRate` (`tokensPerMinute`, `costPerHour`) and `projection` (`totalTokens`, `totalCost`) defensively when non-null (`HasProjection = projection != nil`). Failures here are non-fatal.
7. **Totals, metadata & deterministic ordering:**
   * Top-level totals and `UnpricedModels` come from `ccusage`'s `totals` object (`totals.unpricedModels`), falling back to summing `Days` if `totals` is absent.
   * `Days`, `Weeks`, and `Months` are sorted chronologically ascending by `Period`.
   * `Agents[]` and `Models[]` are aggregated from `daily` rows (`agents[]` and `modelBreakdowns[]`), counting distinct daily rows for `Days` and sorting by `TotalCostUSD` descending, then name ascending.
   * `Sessions[]` are default-sorted by `TotalCostUSD` descending, then `SessionID` ascending (`LastActivity` parsed as RFC3339 / `YYYY-MM-DD` when sorting by Recent in the UI, with unparseable/empty values sorting last).

### 5.3 Cache Storage, Fingerprinting & Single-Lock Coordination (`internal/usage/cache.go`, `lock_unix.go`, `lock_other.go`)

**Directory layout** under `cacheDir := filepath.Join(stateDir, "usage")` (where `stateDir` defaults to `sessionctl.DefaultStateDir(homeDir)` = `$XDG_STATE_HOME/aide`):

```text
~/.local/state/aide/usage/              # mode 0700 (verified via os.Lstat, never symlink)
├── refresh.lock                        # single kernel flock (O_CREAT|O_RDWR|O_CLOEXEC|O_NOFOLLOW, mode 0600)
└── snapshots/                          # mode 0700 (verified via os.Lstat, never symlink)
    ├── all.json                        # CachedSnapshot for ScopeAll (mode 0600)
    └── profile-<hex16>.json            # hex16 = first 16 lowercase hex chars (8 bytes) of sha256(profileName)
```

* **No `leader.lock` and no `status.json`:** A single kernel `flock` on `refresh.lock` provides atomic mutual exclusion across processes AND instant crash-safe in-flight detection.
  * `IsRefreshInFlight(cacheDir)` opens `refresh.lock` read-only with `O_RDONLY | O_CLOEXEC | O_NOFOLLOW` (no `O_CREAT`; returns `false` on `ENOENT`), attempts `unix.Flock(fd, LOCK_EX | LOCK_NB)`, returns `true` on `EWOULDBLOCK || EAGAIN`, and otherwise unlocks and closes immediately. Because the OS kernel releases `flock` immediately when the holding process exits or receives `SIGKILL`, there are zero stuck spinners, zero `status.json` writer races, and zero PID-reuse / zombie-PID hazards.
  * `lock_unix.go` (`//go:build unix`) uses `golang.org/x/sys/unix.Open(..., O_CREAT|O_RDWR|O_CLOEXEC|O_NOFOLLOW, 0o600)` + `unix.Flock`. `lock_other.go` (`//go:build !unix`) provides a safe in-process mutex stub for non-Unix cross-compilation.
* **Directory & write hardening:**
  * `ensureCacheDirs(cacheDir)` validates `usage/` and `usage/snapshots/` are not symlinks (`os.Lstat`), creates them with `0700`, and enforces `os.Chmod(..., 0o700)`.
  * Snapshot writes verify the target path is not a symlink (`os.Lstat`), then call `fsutil.AtomicWrite(path, data)` (2 arguments; `0o600` is built into `fsutil.AtomicWrite`).
* **Config Fingerprint (`ConfigFingerprint`):**
  * Computed as `SHA-256` over: `schemaVersion (1)`, `backend.Name`, `scope.Kind`, `scope.Profile`, sorted `scopeEnv` entries (computed **before** `PrepareIsolatedPiConfig`, so ephemeral temp paths are never hashed), AND the SHA-256 **file contents** (or `"absent"`) of every `<dir>/ccusage.json` collected by splitting `CLAUDE_CONFIG_DIR` in `scopeEnv` on `,`, trimming whitespace, adding `~/.claude` when `scope.Kind == ScopeAll` or the profile is non-isolated, then deduplicating and sorting the directory paths.
  * Any mismatch between stored `config_fingerprint` and expected fingerprint (or `schema_version != 1`) is treated as a cache miss.
* **CachedSnapshot schema:**
  ```go
  type CachedSnapshot struct {
      SchemaVersion     int       `json:"schema_version"`
      Scope             Scope     `json:"scope"`
      ConfigFingerprint string    `json:"config_fingerprint"`
      UpdatedAt         time.Time `json:"updated_at,omitempty"`      // last successful fetch (zero if never succeeded)
      LastAttemptAt     time.Time `json:"last_attempt_at,omitempty"` // latest attempt (success or failure)
      LastError         string    `json:"last_error,omitempty"`      // transient refresh error (empty on success)
      Report            Report    `json:"report"`
  }
  ```
* **Failure preservation (`WriteFailure`):** Strictly for transient fetch failures (never missing binary). If a fingerprint-matching snapshot with `!UpdatedAt.IsZero()` already exists on disk, `WriteFailure` preserves `UpdatedAt` and `Report` verbatim and updates only `LastAttemptAt` and `LastError`. Otherwise it writes `SchemaVersion`, `Scope`, `ConfigFingerprint`, zero `UpdatedAt`, `LastAttemptAt`, and `LastError`.
* **Orphan cleanup:** During periodic `sessionhost` sweeps (while holding `refresh.lock`), remove:
  * `usage/snapshots/profile-*.json` whose `<hex16>` does not match `"default"`, the host's active profile, or any profile key in `cfg.Contexts` (explicitly preserving `"default"` even when `ensureBuiltinDefault()` returns early under `LegacyMonolithic` or empty-`PATH` environments).
  * Stale `usage/snapshots/.fsutil-*` temp files (created by `fsutil.AtomicWrite`) and `usage/aide-ccusage-*.json` temp configs older than 10 minutes.

### 5.4 Shared Cache API, Periodic `sessionhost` Refresh & One-Shot Fallback (`internal/usage/refresh.go`)

**Shared UI Read/Trigger API:**
```go
type CacheState int

const (
    CacheFresh       CacheState = iota // valid snapshot (!UpdatedAt.IsZero()), age <= interval (or interval == 0)
    CacheStale                         // valid snapshot (!UpdatedAt.IsZero()), age > interval (when interval > 0)
    CacheMiss                          // missing, fingerprint mismatch, or failure-only snapshot (UpdatedAt.IsZero())
    CacheUnavailable                   // ccusage missing on PATH (checked live via LookPath)
)

type CacheResult struct {
    State           CacheState
    Snapshot        *CachedSnapshot // non-nil for CacheFresh, CacheStale, CacheMiss-with-last-error, and CacheUnavailable
    Refreshing      bool            // true if refresh.lock is held or spawn succeeded
    SnapshotModTime time.Time       // for cheap os.Stat change detection on UI ticks
    SnapshotSize    int64
}

type SpawnOptions struct {
    ConfigDir    string
    StateDir     string
    HomeDir      string
    Scope        Scope
    AllProfiles  bool // true for --all-profiles (Breakdown -> By Profile)
    ForceRefresh bool // true for --force-refresh (explicit r / --refresh)
}

type BackgroundSpawner func(opts SpawnOptions) error

type ProfileSummary struct {
    Profile      string
    State        CacheState // CacheFresh, CacheStale, or CacheMiss
    UpdatedAt    time.Time
    TotalCostUSD float64
    TotalTokens  int64
    LastError    string
}

type LoadOptions struct {
    StateDir        string
    ConfigDir       string
    HomeDir         string
    Scope           Scope
    ForceRefresh    bool
    RefreshInterval time.Duration     // 0 disables automatic staleness/cold spawns
    Spawner         BackgroundSpawner // injectable; nil uses default detached exec
}

// LoadCachedOrRefresh reads the snapshot for opts.Scope immediately (<5ms).
//
// Binary check: whenever a refresh would be triggered (State is CacheMiss,
// State is CacheStale with RefreshInterval > 0, or opts.ForceRefresh is true),
// check exec.LookPath(b.Binary). If missing on PATH:
//   - On CacheStale (with !ForceRefresh): keep serving the valid cached snapshot
//     and append a non-blocking warning (b.InstallHint), without spawning.
//   - On CacheMiss or ForceRefresh: return CacheUnavailable with
//     Snapshot.Report.Unavailable = b.InstallHint without modifying disk
//     (so installing ccusage later recovers immediately).
//
// Refresh trigger: when binary is present AND StateDir is writable, invoke
// opts.Spawner when:
//   (opts.ForceRefresh) ||
//   (opts.RefreshInterval > 0 && (State == CacheMiss || State == CacheStale) &&
//    (LastAttemptAt.IsZero() || time.Since(LastAttemptAt) >= 30*time.Second))
//
// If StateDir is empty or cacheDir is unwritable, fall back to in-process
// FetchLiveReport (honoring ctx, with UI tea.Cmd timeout >= 35s):
//   - Report.Unavailable != "" -> CacheUnavailable (Snapshot with Report)
//   - err != nil               -> CacheMiss (Snapshot with LastError)
//   - err == nil               -> CacheFresh (Snapshot with UpdatedAt = now, Report)
func LoadCachedOrRefresh(ctx context.Context, opts LoadOptions) CacheResult

// LoadProfileSummaries reads valid cached snapshots for every configured profile
// in cfg.Contexts (never globbing snapshots/ directly), returning sorted entries
// for Breakdown -> By Profile.
func LoadProfileSummaries(stateDir string, cfg *config.Config, homeDir string) []ProfileSummary
```

**Mode 1: Periodic Refresh in Running `sessionhost` (`RunBackgroundRefreshLoop`)**
* Wired in `internal/launcher/launcher.go` into `sessionhost.Config.BackgroundTask`.
* Startup delay: deterministic-per-PID jitter `1s + (pid % 2000)ms` so launching or restoring multiple panes never delays launch or causes simultaneous lock contention.
* Loop:
  1. Load config via `config.LoadQuiet(configDir, "")`. Read `interval, enabled := cfg.UsageRefreshInterval()`. If `!enabled` (`0`/`off`), sleep `5m` (selecting on `ctx.Done()`) before re-checking config, doing no refresh work.
  2. If `exec.LookPath(b.Binary)` fails (`ErrNotFound`), sleep `interval + jitter` without touching snapshots on disk.
  3. Determine target scopes for this host: `ScopeAll`, this host's active `ScopeProfile`, and any other configured profile in `cfg.Contexts` that already has a snapshot file in `snapshots/`.
  4. For each target scope sequentially (honoring `ctx.Done()` between scopes):
     * Cheaply check freshness (`ReadSnapshot` / `UpdatedAt`). If already fresh (`!UpdatedAt.IsZero() && age < interval`), skip — **zero lock acquisition, zero subprocesses**.
     * Otherwise try `tryLock(refresh.lock)` (`LOCK_EX | LOCK_NB`) **for this single scope** (releasing immediately after the scope finishes so a waiting UI worker only ever waits behind one scope, never an entire multi-profile sweep). If busy, skip the remaining sweep for this tick and sleep `interval + jitter`.
     * While holding `refresh.lock`, re-check freshness, run `FetchLiveReport` (if `Report.Unavailable != ""`, skip disk write and stop sweep), persist snapshot (or `WriteFailure` on transient error), and unlock.
  5. After the sweep loop, if any work ran and `tryLock(refresh.lock)` succeeds, run orphan cleanup and unlock.

**Mode 2: Detached One-Shot Worker (`aide usage --refresh-cache`)**
* Spawned by `DefaultBackgroundSpawner` when `LoadCachedOrRefresh` (or `Breakdown → By Profile`) decides a refresh is needed.
* Binary resolution: verify `os.Executable()` exists via `os.Stat` (avoiding Linux `(deleted)` after binary upgrade), falling back to `exec.LookPath("aide")`.
* Command invocation (explicit hidden flags consumed only after `--refresh-cache`; zero env-var hacks):
  * `aide usage --refresh-cache --config-dir <configDir> --state-dir <stateDir> --all [--force-refresh]`
  * `aide usage --refresh-cache --config-dir <configDir> --state-dir <stateDir> --profile <name> [--force-refresh]`
  * `aide usage --refresh-cache --config-dir <configDir> --state-dir <stateDir> --all-profiles [--force-refresh]` (used when opening `Breakdown → By Profile` with uncached profiles or pressing `r` on `By Profile`)
  * Process attributes: `SysProcAttr{Setsid: true}` (Unix), `Dir: cacheDir` (or `os.TempDir()`), `Stdin/Stdout/Stderr: nil`. After `cmd.Start()`, the spawning goroutine launches `go func() { _ = cmd.Wait() }()` to reap the child when it finishes (preventing zombies in long-lived `aide config` / `sessionhost` parents, while `Setsid: true` allows the worker to outlive a quickly closed `aide usage`).
* Worker behavior (`runRefreshCache`, bypassing the CLI's CWD/config helper `cmdEnv` and calling `config.LoadQuiet(configDir, "")` directly):
  1. Checks `exec.LookPath(b.Binary)` first; if missing, exits `0` without writing anything to disk.
  2. Records `reqStart := time.Now()`.
  3. **Waits up to `45s` to acquire `refresh.lock`** (polling `tryLock` every `150ms`), which exceeds the worst-case single-scope hold (`30s` primary + `5s` blocks) because `sessionhost` releases `refresh.lock` between scopes. Cross-scope refreshes (e.g., pressing `p` to switch to a cold profile while another scope is refreshing, opening `Breakdown → By Profile`, or pressing `r`) serialize cleanly instead of dropping. If the `45s` wait expires, returns a lock-timeout error (non-zero exit; silent when detached).
  4. **Double-checked freshness after acquiring the lock:**
     * If `--force-refresh`: skip a scope only if its snapshot has `!UpdatedAt.IsZero() && UpdatedAt >= reqStart`.
     * Otherwise (automatic cold/stale refresh): skip any scope whose snapshot is already valid and fresh (`!UpdatedAt.IsZero() && (interval == 0 || time.Since(UpdatedAt) < interval)`).
     * Duplicate same-scope spawns therefore execute zero redundant `ccusage` runs, while different-scope spawns execute right after the previous holder unlocks.
  5. Refreshes only the requested scope (or stale/all configured profiles for `--all-profiles`, never writing `Unavailable` to disk), writes snapshot (or `WriteFailure` on transient error), unlocks, and exits `0`.

### 5.5 CLI Surface (`cmd/aide/usage.go`)

| Invocation | Stdin & Stdout Both TTY? | Behavior |
|---|---|---|
| `aide usage` | Yes | Launch standalone Usage TUI scoped to CWD profile (or `default` profile if CWD matches none, via `ResolveCWDProfile`) |
| `aide usage --all` | Yes | Launch standalone Usage TUI in `All Profiles` scope |
| `aide usage --profile work` | Yes | Launch standalone Usage TUI in `work` profile scope |
| `aide usage --refresh [--all\|--profile X]` | Yes | Launch standalone Usage TUI and immediately trigger `--force-refresh` for active scope |
| `aide usage [--all\|--profile X]` | No | Classic `ccusage daily` passthrough (preserves pipes & scripts like `aide usage \| cat` and `aide usage < /dev/null`) |
| `aide usage --refresh [--all\|--profile X]` | No | Run synchronous single-scope cache refresh under `refresh.lock` (45s wait, same `RefreshScope` helper), printing `usage: refreshed <scope> ($X.XX, Y tokens)` on stdout (or writing `Unavailable`/error to stderr and exiting `1`) |
| `aide usage --raw [--all\|--profile X]` | Any | Classic `ccusage daily` passthrough on TTY or non-TTY |
| `aide usage <ccusage-args...>` (e.g., `daily --json`, `blocks --active`, `-- --help`) | Any | Exact existing passthrough to `ccusage` |
| `aide usage --setup [--force]` | Any | Unchanged: derive & write `~/.claude/ccusage.json` `pi.stores` |
| `aide usage --refresh-cache [--config-dir D] [--state-dir D] [--all\|--profile X\|--all-profiles] [--force-refresh]` | Any (hidden) | Non-interactive one-shot cache refresher; updates cache and exits |

Flag parsing rules in `parseUsageArgs`:
* Register `--raw` and `--refresh` on `cmd.Flags()` alongside `--all`, `--profile`, `--setup`, `--force`, `--help` (for `--help` and shell completion); keep `--refresh-cache`, `--config-dir`, `--state-dir`, `--all-profiles`, and `--force-refresh` hidden and consume `--config-dir`/`--state-dir`/`--all-profiles`/`--force-refresh` **only** after `--refresh-cache` has been seen (preventing collisions with `ccusage` passthrough flags).
* Reject invalid combinations with clear errors:
  * `--all`, `--profile`, and `--all-profiles` are mutually exclusive.
  * `--raw` + `--refresh`, `--raw` + positional `ccusage` args, `--refresh` + positional `ccusage` args.
  * `--refresh-cache` + `--raw`, `--refresh-cache` + `--refresh`, `--refresh-cache` + positional args.
  * `--setup` + any of `--raw`, `--refresh`, `--refresh-cache`, `--all`, `--profile`, positional args.

### 5.6 Rich Usage TUI (`internal/tui/usageview`, `dashboard`, `modal`)

#### Modes & Parent-Shell Integration
`usageview.Model` takes a `Mode` (`ModeStandalone` or `ModeEmbedded`):
* **`ModeStandalone`** (bare `aide usage`):
  * Initialized with `active = true` in `NewModel`.
  * Keys: `1`–`4`, `h`/`l`, `[`/`]`, `←`/`→`, or section pill clicks switch views; `p` cycles scope (`All` + configured profiles); `r` forces refresh; `s` runs Pi-store setup confirmation (when `OnSetupPi != nil`); `?` toggles help overlay; `q`/`Esc`/`Ctrl+C` exits (when not capturing input and no active filter/help/setup is open).
* **`ModeEmbedded`** (`aide config` Area 5):
  * Initialized with `active = (initialArea == AreaUsage)` in `dashboard.NewModel`.
  * Does **not** bind `1`–`4` or `q`, and does **not** bind `m` for top-level view switching — `dashboard.Model` keeps global `0`–`5` area switching and `q` quit intact (preserving `TestDashboardNavigationAndRapidDigitBurst`), while `m` remains bound exclusively inside Trends (`Monthly`) and Breakdown (`By Model`).
  * Top-level view switching uses `h`/`l`, `[`/`]`, `←`/`→`, and mouse clicks on `tui.RenderSectionPills`; `p` cycles scope; `r` forces refresh; `s` opens Pi-store setup confirmation; `?` toggles inline help.
  * `dashboard.UsageModel` delegates `IsCapturingInput()` and `HandleEsc()` directly to `usageview.Model` (true when `/` session filter, `?` help overlay, or `s` setup confirmation is open — preventing `q` or `1`–`5` from hijacking typed filter text), and exposes `Invalidate()` for `dashboard.go`'s `onboardAppliedMsg` (reloading profile list + `RefreshInterval` and refreshing immediately if `AreaUsage` is active).
* **Mutation-free `Init()`, unconditional message routing & active-only polling:**
  * `usageview.Model.Init()` is strictly mutation-free (value receiver safe): it captures the current `m.gen` and `ScopeKey` without mutating `m`, and records `refreshRequestedAt` / `refreshing` state in `Update` when messages arrive.
  * `usageview` exports `IsUsageMsg(msg tea.Msg) bool` matching its internal async load and tick messages, each tagged with `{Gen uint64, ScopeKey string}` (mismatched replies are discarded on rapid `p` cycling).
  * `dashboard.Model.Update` routes `usageview.IsUsageMsg(msg)` unconditionally to `m.usage` even when another area is active, and `dashboard.Model.onAreaActivated()` calls `m.usage.SetActive(m.ActiveArea() == AreaUsage)`.
  * `usageview.Model.SetActive(bool)`: when inactive, ticks do not reschedule; when re-activated, it immediately runs an `os.Stat` check on the snapshot and resumes polling if a refresh is in flight.

#### Four Views & Pure Chart Primitives
Built from **4 pure-Go renderers** in `internal/tui/usageview` reusing `internal/tui` (`RenderSectionPills`, `ClickedSectionPill`, `RenderTitledBox`, `RenderDivider`, `RenderKeyHints`, `Banner`, `Truncate`) with a per-instance atomic `zonePrefix`:

1. **Overview (`1`):**
   * **4 KPI cards** (`RenderTitledBox`, responsive 4-col → 2×2 → stacked): **Today** (local `YYYY-MM-DD`), **Last 7d** (inclusive local `[today-6d, today]`), **Last 30d** (inclusive local `[today-29d, today]`), **All Time** (`Report.TotalCostUSD` / `TotalTokens`).
   * Cache-hit ratio = `clamp(cacheRead / (input + cacheCreate + cacheRead) * 100, 0, 100)` — renders `—` when denominator is `0`.
   * **Active 5h Billing Block bar (`RenderActiveBlockBar`):** Displayed only when `ActiveBlock != nil && now.Before(ActiveBlock.EndTime)`. Elapsed fraction and remaining time (`Xh Ym left`) are computed **live from `now`** against `StartTime` and `EndTime` (never displaying stale countdowns after sleep). When `HasProjection` is true, appends burn rate (`$X.XX/hr`) and projected cost (`~$Y.YY`).
   * **Recent Spend Sparkline (`RenderSparkline`):** Zero-filled daily spend over the last 14–30 local calendar days (`▁▂▃▄▅▆▇█`, ASCII `._-=+*#`), annotated with peak day and daily average.
   * **Top Agents & Top Models horizontal bars (`RenderHBar`):** Side-by-side when `width >= 92`, stacked vertically otherwise.
2. **Trends (`2`):**
   * Sub-controls: `d` Daily / `w` Weekly / `m` Monthly; `$` toggle Cost vs. Tokens.
   * **Vertical Bar Chart (`RenderVBarChart`):** Zero-filled daily (or weekly/monthly) bars with Y-axis max/mid labels and X-axis date ticks.
   * **Calendar Spend Heatmap (`RenderCalendarHeatmap`):** In Daily granularity when `width >= 50`: 7 weekday rows (Mon–Sun) × up to 16 weeks shaded across 5 intensity levels (`·░▒▓█` in color, `.oO#@` in `NO_COLOR`/`TERM=dumb`), scaled by quartiles of non-zero daily values.
   * **Scrollable ledger** underneath (`j`/`k`/mouse wheel).
3. **Breakdown (`3`):**
   * Sub-controls: `a` By Agent | `m` By Model | `c` By Profile (active only in `All Profiles` scope; switching scope away from `All Profiles` while on `c` automatically switches back to `By Agent`; pressing `c` in single-profile scope is a no-op with a subtle inline hint).
   * **By Agent:** Proportional horizontal bars, cost, tokens, active days, models. Under older-`ccusage` fallback (`!ByAgentIncluded`), shows `"Per-agent breakdown requires a newer ccusage (--by-agent)"`.
   * **By Model:** Stacked Input / Output / Cache horizontal composition bars + cost, share %, and active days.
   * **By Profile:** Uses an injectable `LoadProfiles func(ctx context.Context, forceRefresh bool) ([]usage.ProfileSummary, bool)` callback on `usageview.Config` (backed in production by `usage.LoadProfileSummaries` + `BackgroundSpawner` for `--refresh-cache --all-profiles`, iterating configured profiles only and never globbing `snapshots/`). Shows comparative bars + cost/tokens per profile; uncached profiles show `(refreshing…)` when `refreshInterval > 0` or `(not cached — press r)` when `refreshInterval == 0`. While on `By Profile`, `1s` polling ticks and lock-release checks re-invoke `LoadProfiles` so rows populate as profile snapshots land, and pressing `r` triggers `--all-profiles --force-refresh` (plus `all`).
4. **Sessions (`4`):**
   * Sort toggle `o` (Cost ↓ → Tokens ↓ → Recent ↓) and live filter `/` (matches session ID, agent, project, or model; `Enter` confirms filter and returns focus to row list; `Esc` clears any active filter first — whether typing or confirmed — before `ModeStandalone` exits on a subsequent `Esc`).
   * Row navigation (`j`/`k`/click) + `Enter` (when not typing in filter) toggles an inline expanded drawer showing the session's `ModelBreakdowns` (input/output/cache tokens & cost).

#### Freshness Badges, ASCII Fallbacks & Auto-Reload
* **Freshness indicator (header right):**
  * Fresh (`CacheFresh`): `Updated @ 14:25 (2m ago)` (or `Updated @ 14:25 · refreshing…` only when explicit `ForceRefresh` is in flight for this scope).
  * Stale + refreshing: `Updated @ 14:10 · refreshing…`
  * Cold (`CacheMiss`) + refreshing: `Refreshing usage data…`
  * Cold (`CacheMiss`) + `LastError != ""` + not refreshing: `! refresh failed: <short> (r:retry)`
  * Cold (`CacheMiss`) + no error + not refreshing + `refreshInterval > 0`: `No cached usage data yet (press r to load)`
  * Cold (`CacheMiss`) + `refreshInterval == 0` (`off`): `No cached data (refresh disabled — press r to load)`
  * Failed with preserved cache: `Updated @ 14:10 · ! refresh failed: <short> (r:retry)`
  * Missing `ccusage` (`CacheUnavailable`): warning banner with `Report.Unavailable` install hint.
* **ASCII / `NO_COLOR` fallbacks:** Every glyph has an ASCII counterpart when `theme.NoColor` is true: sparklines `._-=+*#`, horizontal/vertical bars `=`/`#`/`-`, heatmap `.oO#@`, cache badge `cache` (instead of `⚡`), warning `!` (instead of `⚠`), arrow `->` (instead of `→`).
* **Auto-reload ticks:** While `refreshing` is true and view is active, a `1s` tick runs `os.Stat` (`ModTime` + `Size`) on the active scope's snapshot file (and re-runs `LoadProfiles` when on `Breakdown → By Profile`), re-reading JSON **only** when changed. Polling stops immediately as soon as `UpdatedAt` or `LastAttemptAt` advances past `refreshRequestedAt` (covering `<1s` fast completions with zero extra latency). Otherwise, to bridge the `150ms` lock-handoff window during cross-scope waits, polling stops only after **2 consecutive `IsRefreshInFlight == false` ticks** with no snapshot change (running one final `ReadSnapshot` / `LoadProfiles`), or when a `45s` safety cap expires. While idle and active, a `30s` tick refreshes relative age labels and picks up background-updated snapshots via `os.Stat`. UI `tea.Cmd` timeouts use `35s` so the unwritable-cache in-process `FetchLiveReport` fallback never prematurely cancels.

#### Mid-Session Modal Tab 3 (`internal/tui/modal/tab_usage.go`)
* Uses `usage.LoadCachedOrRefresh` with `req.StateDir` via `modal.UsageDeps.LoadUsage` (`usage.LoadUsageFunc`).
* **Lazy activation (zero spawns on Tab 1):** `modal.NewModel` sets `m.usage.SetActive(m.tabBar.ActiveIndex() == 2)` (tab ID `"usage"`) and `modal.NewUsageModel` drops eager `loading: deps.LoadUsage != nil`. `modal.Model.Init()` calls `m.usage.Init()` **only** when `m.ActiveTabIndex() == 2` (so `Ctrl+]` opening Tab 1 never triggers spawns, while `Ctrl+B d` / `InitialTab: "usage"` loads immediately). `selectTab`/`nextTab`/`prevTab` (and `startCreateCapFromEPERM()` calling `selectTab(0)`) return `tea.Cmd` and call `m.usage.SetActive(m.tabBar.ActiveIndex() == 2)`.
* `modal.Model.Update` routes `modal`'s own `usageLoadedMsg`, `usageTickMsg`, and `diagnoseDoneMsg` unconditionally to `m.usage` even after switching tabs.
* Renders a compact 4–6 line Usage section above the unchanged Effective Policy & Env Inspector, reusing `usageview.RenderSparkline` and `usageview.RenderActiveBlockBar`:
  * Header with `Updated @ HH:MM` (or `refreshing…`) + `p` scope toggle + `r` force-refresh.
  * 1-line KPI summary (`Today $X · 7d $Y · Total $Z · NN% cache`).
  * 1-line live Active 5h Block bar (only when active and `now < EndTime`).
  * 1-line 14-day spend sparkline + last 3–4 daily rows.

---

## 6. Risks & Mitigations

| Risk | Likelihood | Impact | Mitigation |
|---|---|---|---|
| `flock` FD inherited by sandboxed agent or `ccusage` child wedges locks | Low | High | Open `refresh.lock` with `O_CLOEXEC \| O_NOFOLLOW`; verify `FD_CLOEXEC` in unit tests. |
| Exiting `sessionhost` mid-refresh leaves terminal in raw mode | Medium | High | `Setpgid: true` + `Kill(-pid, SIGKILL)` + `WaitDelay: 300ms` on `ccusage`; LIFO defer ordering restores termios before `bgWG.Wait()` (`<500ms`). |
| `config.Load` inside `sessionhost` writes warnings to `os.Stderr` or races on global guards | Medium | High | Use side-effect-free `config.LoadQuiet(configDir, "")` for background refresh loops and `--refresh-cache`. |
| Saving config in `aide config` strips `usage:` block or breaks schema drift tests | High | High | Add `Usage *UsageConfig` to both `Config` and `CoreConfig`/`extractCoreConfig()`, wire `ValidateUsage` into `validateConfigStruct`, and update `schemas/config.schema.json` + `jsonschema_drift_test.go`. |
| Repo `.ccusage/ccusage.json`, `~/.ccusage/ccusage.json`, or outer `UnscopedVars` poisons cache | Medium | High | Run cached/background fetches with `Dir: cacheDir`, `skipCWD: true` in `PrepareIsolatedPiConfig`, scrub `UnscopedVars`, and SHA-256 content-hash every applicable `ccusage.json` in `ConfigFingerprint`. |
| Cross-scope contention on `refresh.lock` drops cold profile or `By Profile` refresh | Medium | Medium | `sessionhost` acquires/releases `refresh.lock` per scope; `runRefreshCache` waits up to `45s` and double-checks freshness after acquiring; UI debounces lock handoff across 2 consecutive unlocked ticks. |
| `dashboard` digit hotkeys (`1`–`5`), `m` collision, or tab switches break embedded `usageview` | High | Medium | `ModeEmbedded` disables `1`–`4`/`q` and top-level `m` view switching (keeping `m` for Trends Monthly / Breakdown By Model), delegates `IsCapturingInput`/`HandleEsc`, routes `usageview.IsUsageMsg` unconditionally, and pauses ticks when inactive. |
| Older `ccusage` lacks `--sections`, `--by-agent`, or `--offline` | Medium | Medium | Detect unknown-flag stderr and fall back once to `daily --json` (+ best-effort `session --json`) with client-side week/month rollups and stripped `--offline` carried into `blocks`. |
| `os.Executable()` during `go test` spawns test binary recursively | High | High | Inject `BackgroundSpawner` seam in `LoadOptions`; pass explicit `--config-dir`/`--state-dir` in production spawner. |
| Non-Unix cross-compilation (`//go:build !unix`) | Low | Low | Provide `lock_other.go` and `proc_other.go` stubs alongside `lock_unix.go` and `proc_unix.go`. |

---

## 7. Testing Strategy

* **`internal/usage` unit tests (hermetic temp dirs + fake `ccusage` script + injectable `BackgroundSpawner`):**
  * Single-pass `--sections daily,weekly,monthly,session --by-agent --offline` + `blocks --json --recent --offline` parsing, client-side weekly/monthly rollup on unknown-flag fallback (including `--offline` strip carried to `blocks`), `ActiveBlock` with null/missing `burnRate`/`projection`, and live `now >= EndTime` expiry hiding.
  * Empty-profile fast short-circuit (`ByAgentIncluded: true`, no `ccusage` spawn), `UnscopedVars` scrubbing, neutral `Dir: cacheDir` ignoring `<cwd>/.ccusage/ccusage.json` and `~/.ccusage/ccusage.json`, `PrepareIsolatedPiConfig` no-op on `ScopeAll` and shared by `daily` and `blocks`, and `"database is locked"` retry for both `--all` and `default` using `/dev/null/aide-unscoped`.
  * Cache `0700`/`0600` permissions, symlink rejection (`os.Lstat`), `ConfigFingerprint` invalidation on profile dir or `ccusage.json` content change, `WriteFailure` preserving prior `report` vs. failure-only snapshot classifying as `CacheMiss`, `CacheUnavailable` live `LookPath` recovery, orphan cleanup (`snapshots/profile-*.json`, `snapshots/.fsutil-*`, `usage/aide-ccusage-*.json`), `O_CLOEXEC` flag check on `refresh.lock`, `IsRefreshInFlight` read-only probe, cross-scope `--refresh-cache` serialization without drop, and `refresh_interval: 0`/`"0s"`/`"off"` never triggering automatic spawns or panicking.
* **`internal/config` & `schemas/` tests:**
  * `usage.refresh_interval` parsing/validation (`""`, `"0"`, `"0s"`, `"off"`, `"OFF"`, `"30s"`, `"29s"` rejected, invalid rejected), `WriteConfigTo` round-trip preserving `usage:`, `LoadQuiet(cfgDir, "")` ignoring a malformed `.aide.yaml` in CWD while producing zero stderr output and not mutating global custom guards, and `TestJSONSchemaStructParity` + `TestJSONSchemaDocumentValidation`.
* **`internal/tui/usageview` unit tests:**
  * Pure chart renderers (`RenderHBar`, `RenderSparkline`, `RenderVBarChart`, `RenderCalendarHeatmap`, `RenderActiveBlockBar`) across `120×36`, `64×20`, and `NO_COLOR` — width bounds, zero-filled date gaps, zero-denominator cache-hit (`—`), ASCII fallbacks, zero panics.
  * View navigation (`ModeStandalone` vs `ModeEmbedded`, zero `m` conflict), scope switching with `{Gen, ScopeKey}` stale-reply drop, Breakdown `By Profile` scope transitions, Sessions sort (`o`), filter (`/`, `IsCapturingInput`, `HandleEsc`), detail expand (`Enter`), all freshness states (including `CacheMiss && !refreshing`), and `os.Stat` auto-reload + final `ReadSnapshot` on lock release.
* **`internal/tui/dashboard` & `internal/tui/modal` tests:**
  * `dashboard.Model` routing `1`–`5` (preserving `TestDashboardNavigationAndRapidDigitBurst`), `/` filter capturing `q`/`1`–`5`, `usageview.IsUsageMsg` routing across tab switches, `onboardAppliedMsg` calling `m.usage.Invalidate()`, `s` Pi-store confirmation, and `StateDir` propagation.
  * `modal.Model` NOT loading Tab 3 on Tab 1 `Init()`, activating Tab 3 cleanly via `selectTab`/`nextTab`/`prevTab`, instant cache read, compact KPI + live 5h block + sparkline + Effective Policy Inspector, `r` force-refresh, and updated `tab_usage_test.go` assertions.
* **`internal/sessionhost` & `cmd/aide` tests:**
  * `Host.Run` starting `BackgroundTask`, cancelling a subprocess with grandchildren cleanly on exit, and restoring terminal state before `bgWG.Wait()` (`-race`).
  * `cmd/aide/usage_test.go`: both-TTY bare `aide usage` → TUI runner, non-TTY stdin or stdout / `--raw` / explicit args → `ccusage` passthrough, invalid flag combos rejected, `--refresh-cache --config-dir ... --state-dir ...` writing cache and exiting `0` (including cross-scope wait + `--force-refresh` contention test).
* **Documentation sync (`AGENTS.md`):**
  * Update `docs/cli-reference.md`, `docs/configuration.md`, and `README.md` in the implementation PRs.

---

## 8. Architecture Evidence

* **Analyzed Scope & Paths:**
  * `internal/usage/` (`usage.go`, `report.go`, `profile_config.go`, `setup.go`)
  * `cmd/aide/` (`usage.go`, `config.go`, `cmdenv.go`)
  * `internal/tui/` (`theme.go`, `components.go`), `internal/tui/dashboard/` (`area_usage.go`, `dashboard.go`, `types.go`, `runner.go`), `internal/tui/modal/` (`tab_usage.go`, `modal.go`, `types.go`)
  * `internal/sessionhost/` (`host.go`, `control.go`, `vt.go`), `internal/sessionctl/` (`paths.go`, `discover.go`), `internal/launcher/` (`launcher.go`, `sessionhost_prepare.go`, `modal_runner.go`, `dashboard_runner.go`)
  * `internal/config/` (`config.go`, `paths.go`, `schema.go`, `split.go`, `writer.go`, `jsonschema_drift_test.go`), `schemas/config.schema.json`, `internal/fsutil/atomicwrite.go`, `pkg/seatbelt/guards/guard_aide_control.go`, `internal/sandbox/` (`sandbox.go`, `linux.go`), `internal/session/changeset.go`
* **Code Revision:** `f0156f87066ac68671fbfe6c52a98ca95cb886ee` (clean working tree; codebase-memory-mcp index refreshed in `moderate` mode).
* **Observed External Tool Behavior:** Verified `ccusage 20.0.48` locally:
  * `ccusage daily --json --by-agent --sections daily,weekly,monthly,session --offline` succeeded in 2.54s returning `daily`, `weekly`, `monthly`, `session`, `totals` (with `unpricedModels`), per-row `agents[]` and `modelBreakdowns[]`.
  * `ccusage blocks --json --recent --offline` succeeded in 0.18s returning `blocks[]` with `isActive`, `startTime`, `endTime`, `costUSD`, `totalTokens`, `burnRate`, `projection`.
* **Coverage Gaps:**
  * Live active `blocks` nested JSON keys for `burnRate` and `projection` were `null` on inactive blocks; implementation parses them defensively (`HasProjection = projection != nil`) and should confirm exact field names against an active block or `ccusage` source during build.
  * `session[].metadata` keys vary by agent harness; parser treats optional metadata keys defensively.

---

## 9. Review Record

* **Review mode:** Full (`egm` + `ponytail`) — user selected `egm+ponytail` (2026-12-02)
* **Scope:** Cross-module design spanning `internal/usage`, `internal/config` + `schemas/config.schema.json`, `internal/sessionhost`, `internal/launcher`, `internal/tui/usageview`, `internal/tui/dashboard`, `internal/tui/modal`, and `cmd/aide/usage.go`.
* **Evidence provenance:** Codebase graph refreshed + direct source inspection at `f0156f8` (clean tree); `ccusage 20.0.48` JSON contracts verified locally.

### Round 1 Findings & Dispositions (2026-12-02)

| # | Source | Severity | Summary | Disposition |
|---|---|---|---|---|
| 1 | EGM-Design B3, EGM-Codebase #1, Ponytail #1 | Blocker | `Usage *UsageConfig` omitted from `CoreConfig`/`extractCoreConfig()` (`split.go`) and `validateConfigStruct` (`writer.go`) | **Fixed** (§4, §5.1, §7) |
| 2 | EGM-ZoomOut #1, EGM-Design B4, EGM-Codebase #2, Ponytail #3 | Blocker | `dashboard.go` intercepts `1`–`5`/`q`; unrouted async ticks; `/` filter missing `IsCapturingInput`/`HandleEsc` | **Fixed** (§4, §5.6) |
| 3 | EGM-Design B1, Ponytail #4 | Blocker | `flock` FD inheritance without `O_CLOEXEC`; `Host.Run` waited on `loopWG` before `restoreTerm()` while grandchild pipes hung | **Fixed** (§4, §5.2, §5.3) |
| 4 | EGM-Design B2, EGM-Codebase #4, EGM-Comprehension B2, Ponytail #5 | Blocker | `<cwd>/.ccusage/ccusage.json` & outer `UnscopedVars` cache poisoning; incomplete `ConfigFingerprint` | **Fixed** (§5.2, §5.3) |
| 5 | EGM-Comprehension B4, EGM-Design M5, Ponytail #2 | Blocker | `usage.refresh_interval: 0`/`off` triggered nonstop spawns (`time.Since > 0`) | **Fixed** (§5.1, §5.4) |
| 6 | EGM-ZoomOut #2, EGM-Design M2, EGM-Comprehension B1, Ponytail #6 | Blocker | 3-file coordination (`leader.lock`+`refresh.lock`+`status.json`) had multi-writer races & PID-reuse/zombie stuck spinners | **Fixed** (§5.3, §5.4: single `refresh.lock` + reaping) |
| 7 | EGM-Comprehension B3 | Blocker | Undefined data structs & `LoadCachedOrRefresh` contract | **Fixed** (§5.2, §5.4) |
| 8 | Ponytail #7, EGM-Design M3 | Blocker | Manual `r` dropped after 2s lock wait; `os.Executable()` fork-bomb in `go test` | **Fixed** (§5.4) |
| 9 | Ponytail #8 | Blocker | Cached `ActiveBlock` displayed expired countdowns after sleep/idle | **Fixed** (§5.6) |
| 10 | EGM-Design M1 | Major | `config.Load` in `sessionhost` writes stderr warnings over raw PTY & mutates global guards | **Fixed** (§5.1, §5.4: `config.LoadQuiet`) |
| 11 | EGM-Codebase #3, EGM-ZoomOut #9, Ponytail #9 | Major | Wrong wiring file (`launcher.go`); missing `StateDir`; `statedir.Path` vs `sessionctl.DefaultStateDir` | **Fixed** (§4, §5.3) |
| 12 | EGM-ZoomOut #3, Ponytail #13 | Major | Unbounded background fan-out & empty profiles spawning `ccusage` | **Fixed** (§5.2, §5.4) |
| 13 | EGM-ZoomOut #4 & #5, Ponytail #10 | Major | Duplicated `fsutil.AtomicWrite` & `internal/tui` chrome; speculative Braille rasterizer; cache-layout coupling | **Fixed** (§4, §5.3, §5.6) |
| 14 | EGM-ZoomOut #6, EGM-Comprehension M2, EGM-Design N1, EGM-Codebase #8, Ponytail #11 | Major | Flag bloat; incomplete non-TTY matrix; stdin+stdout TTY check | **Fixed** (§5.5) |
| 15 | EGM-Design M4, EGM-Comprehension M3 | Major | Globbing `profile-*.json` surfaced deleted profiles; `1s` JSON re-parse; missing symlink/perm checks | **Fixed** (§5.3, §5.4, §5.6) |
| 16 | EGM-Design M5/M6, EGM-Codebase #5/#7, EGM-Comprehension M1/M4/M5, Ponytail #12/#14 | Major | Missing glossary; metric/fallback semantics; `{Gen, ScopeKey}` race; API migration; missing tests | **Fixed** (§1, §5.2, §5.6, §7) |
| 17 | EGM-ZoomOut #7 | Major | Proposed dropping `usage.refresh_interval` config block (YAGNI) | **Accepted / Retained**: user explicitly selected `usage.refresh_interval` in Q3 |

### Round 2 Findings & Dispositions (2026-12-02)

| # | Source | Severity | Summary | Disposition |
|---|---|---|---|---|
| 18 | EGM-Codebase #1, EGM-Design #1, Ponytail #1 | Blocker | Non-existent `AIDE_CONFIG_DIR` env var & lossy `XDG_STATE_HOME` parent hack on `--refresh-cache` | **Fixed** (§5.4, §5.5: hidden `--config-dir`/`--state-dir` flags + direct `config.LoadQuiet(configDir, "")`) |
| 19 | EGM-Codebase #2, EGM-Design N4, Ponytail #5 | Blocker | Wrong `fsutil.AtomicWrite` 3-arg signature & `*.tmp` instead of `.fsutil-*` sweep | **Fixed** (§5.3: 2-arg `fsutil.AtomicWrite(path, data)` + `snapshots/.fsutil-*` sweep) |
| 20 | EGM-Comprehension #2 | Blocker | Under-specified `profile-<sha256[:16]>.json` hash input/units & `default` in orphan cleanup | **Fixed** (§1, §5.3: first 16 lowercase hex chars of `sha256(profileName)`; `default` always synthesized in `cfg.Contexts`) |
| 21 | EGM-Design #2, Ponytail #2 | Major | Cross-scope `refresh.lock` contention dropped cold `CacheMiss` / `--all-profiles` refreshes; missing `CacheMiss && !refreshing` UI state | **Fixed** (§5.4, §5.6: `runRefreshCache` always waits up to `30s` + double-checks freshness; fallback UI state + final `ReadSnapshot`) |
| 22 | EGM-Design #3, EGM-Codebase #3, Ponytail #3 | Major | `m` keybinding collision in `ModeEmbedded` vs Trends `Monthly` / Breakdown `By Model` | **Fixed** (§5.6: dropped `m` from `ModeEmbedded` view switching) |
| 23 | EGM-Codebase #4, Ponytail #4 | Major | `modal` dependency diagram vs `usageview` usage, eager Tab 1 init, `selectTab` `tea.Cmd`, and `LoadUsage` callback signatures | **Fixed** (§4, §5.2, §5.6: `modal` imports pure chart renderers from `usageview`; lazy Tab 3 activation; unified `LoadUsageFunc`) |
| 24 | EGM-Comprehension #3/#4/#5/#6 | Major | `CacheUnavailable`/`WriteFailure`/`CacheMiss` failure-only classification; `"0s"` duration vs `time.NewTicker(0)`; empty-profile `ByAgentIncluded`; `blocks` inheriting retry env & `--offline` strip; `CLAUDE_CONFIG_DIR` splitting; `LoadQuiet` `projectDir` | **Fixed** (§5.1, §5.2, §5.3, §5.4) |
| 25 | EGM-Design N5/N6/N7/N8, EGM-Codebase N5/N6, EGM-Comprehension N7/N8/N9 | Nit | `IsRefreshInFlight` `O_RDONLY`; `Host.Run` LIFO defer + `proc_unix`/`proc_other`; `cmd.Dir = cacheDir`; `dashboard` `Invalidate()`; `UnpricedModels`/ordering/glossary clarifiers | **Fixed** (§1, §4, §5.1–§5.6) |

### Round 3 Findings & Dispositions (2026-12-02)

| # | Source | Severity | Summary | Disposition |
|---|---|---|---|---|
| 26 | EGM-Codebase #1 | Blocker | `ensureBuiltinDefault()` can omit `"default"` (`LegacyMonolithic` or no harness on `PATH`); orphan cleanup must explicitly preserve `"default"` + active profile | **Fixed** (§1, §5.3) |
| 27 | EGM-Codebase #2, Ponytail #1 | Major (Ponytail Must fix) | `loadProjectConfig("")` still calls `DiscoverProject("")` reading `./.aide.yaml` in CWD | **Fixed** (§5.1, §7: `if projectDir == "" { return nil }` + malformed CWD `.aide.yaml` test) |
| 28 | EGM-Codebase #3, Ponytail #2 | Major (Ponytail Must fix) | Non-existent `TabUsage` constant (`ActiveIndex() == 2`); value-receiver `Init()` cannot set `active` on direct Usage opens (`aide config usage`, `Ctrl+B d`) | **Fixed** (§4, §5.6: set initial `active` in `NewModel`, mutation-free `Init()`, lazy `modal.Model.Init()` on `ActiveTabIndex() == 2`) |
| 29 | Ponytail #3, EGM-Comprehension #6 | Major (Ponytail Should fix) | 150ms lock-handoff gap could stop `1s` polling early during cross-scope wait; `<1s` completion clarity | **Fixed** (§5.6: immediate stop on `UpdatedAt`/`LastAttemptAt` advance; 2 consecutive `!IsRefreshInFlight` ticks otherwise) |
| 30 | EGM-Comprehension #1/#2/#3/#4 | Major | `m` wording contradiction in `ModeEmbedded`; `Report.Unavailable` handling on `CacheStale`/workers/unwritable fallback; undefined `SpawnOptions`/`ProfileSummary` & `By Profile` reload ticks; per-scope `refresh.lock` in `sessionhost` + `45s` wait + `interval == 0` guard + non-TTY `--refresh` lock contract | **Fixed** (§5.4, §5.5, §5.6, §6) |
| 31 | EGM-Codebase N4/N5, EGM-Comprehension N5/N6 | Nit | `os.TempDir()` fallback for unwritable `cacheDir`; `--refresh-cache` + `--raw`/`--refresh` conflict pairs; `CacheMiss` error badge & `CacheFresh` force-refresh badge; `Esc` filter clear order; `cmdEnv`/`onboardAppliedMsg` clarifiers | **Fixed** (§4, §5.2, §5.4, §5.5, §5.6) |

* **Final verification (2026-12-02):** `egm-comprehension` (lines 1–580, §1–§8 only): **PASS (0 Blockers, 0 Majors)** (2 minor doc nits noted as deferred: naming the second `bool` return of `LoadProfiles` as `refreshing` and anchoring `RefreshScope` in §5.4); `egm-codebase-details`: **PASS (0 Blockers, 0 Majors)**; Ponytail proposed-design review: **Ship (0 Must-fix, 0 Should-fix)**.
* **Review status:** Complete (Full: EGM + Ponytail — 0 remaining Blockers/Majors; 1 Zoom-Out YAGNI suggestion on `usage.refresh_interval` explicitly retained per user Q3 selection)
* **Final approval:** User approved 2026-12-02 (beads: epic `AIDE-2p0y`, stories `AIDE-2p0y.1`..`AIDE-2p0y.7`)
