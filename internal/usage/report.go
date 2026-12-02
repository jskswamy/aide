package usage

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

// ScopeKind selects whether usage reporting covers one profile or all profiles.
type ScopeKind string

const (
	// ScopeProfile scopes usage reporting to a single aide profile.
	ScopeProfile ScopeKind = "profile"
	// ScopeAll aggregates usage across all configured profiles.
	ScopeAll ScopeKind = "all"
)

// Scope identifies the target slice of usage data.
type Scope struct {
	Kind    ScopeKind `json:"kind"`
	Profile string    `json:"profile,omitempty"`
}

// Key returns a stable canonical key ("all" or "profile:<name>") for Scope.
func (s Scope) Key() string {
	if s.Kind == ScopeAll {
		return "all"
	}
	name := s.Profile
	if name == "" {
		name = config.DefaultProfileName
	}
	return "profile:" + name
}

// PeriodEntry holds usage metrics for one day ("YYYY-MM-DD"), ISO week
// ("YYYY-Www"), or month ("YYYY-MM").
type PeriodEntry struct {
	Period       string   `json:"period"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CacheCreate  int64    `json:"cache_creation_tokens"`
	CacheRead    int64    `json:"cache_read_tokens"`
	CacheTokens  int64    `json:"cache_tokens"`
	TotalTokens  int64    `json:"total_tokens"`
	TotalCostUSD float64  `json:"total_cost_usd"`
	Models       []string `json:"models,omitempty"`
}

// ModelSlice holds per-model token and cost breakdown inside a session.
type ModelSlice struct {
	ModelName    string  `json:"model_name"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheCreate  int64   `json:"cache_creation_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	TotalTokens  int64   `json:"total_tokens"`
	TotalCostUSD float64 `json:"total_cost_usd"`
}

// AgentEntry holds aggregated usage metrics for one coding agent.
type AgentEntry struct {
	Agent        string   `json:"agent"`
	Days         int      `json:"days"`
	InputTokens  int64    `json:"input_tokens"`
	OutputTokens int64    `json:"output_tokens"`
	CacheTokens  int64    `json:"cache_tokens"`
	TotalTokens  int64    `json:"total_tokens"`
	TotalCostUSD float64  `json:"total_cost_usd"`
	Models       []string `json:"models,omitempty"`
}

// ModelEntry holds aggregated usage metrics for one model.
type ModelEntry struct {
	Model        string  `json:"model"`
	Days         int     `json:"days"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CacheCreate  int64   `json:"cache_creation_tokens"`
	CacheRead    int64   `json:"cache_read_tokens"`
	TotalTokens  int64   `json:"total_tokens"`
	TotalCostUSD float64 `json:"total_cost_usd"`
}

// Session holds usage metrics for one recorded agent session.
type Session struct {
	SessionID       string       `json:"session_id"`
	Agent           string       `json:"agent,omitempty"`
	Project         string       `json:"project,omitempty"`
	LastActivity    string       `json:"last_activity,omitempty"`
	Models          []string     `json:"models,omitempty"`
	InputTokens     int64        `json:"input_tokens"`
	OutputTokens    int64        `json:"output_tokens"`
	CacheTokens     int64        `json:"cache_tokens"`
	TotalTokens     int64        `json:"total_tokens"`
	TotalCostUSD    float64      `json:"total_cost_usd"`
	ModelBreakdowns []ModelSlice `json:"model_breakdowns,omitempty"`
}

// BillingBlock holds active 5-hour billing window metrics and optional projections.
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

// Report holds the canonical parsed ccusage report or an unavailable notice.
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
	Unavailable     string        `json:"unavailable,omitempty"`
}

// FetchOptions configures FetchLiveReport.
type FetchOptions struct {
	ConfigDir string
	HomeDir   string
	CacheDir  string
	Config    *config.Config
	Scope     Scope
	Backend   *Backend
}

type ccusageModelBreakdownJSON struct {
	ModelName           string  `json:"modelName"`
	InputTokens         int64   `json:"inputTokens"`
	OutputTokens        int64   `json:"outputTokens"`
	CacheCreationTokens int64   `json:"cacheCreationTokens"`
	CacheReadTokens     int64   `json:"cacheReadTokens"`
	Cost                float64 `json:"cost"`
	TotalCost           float64 `json:"totalCost"`
	Tokens              int64   `json:"tokens"`
	TotalTokens         int64   `json:"totalTokens"`
}

type ccusageAgentRowJSON struct {
	Agent               string                      `json:"agent"`
	Models              []string                    `json:"models"`
	ModelsUsed          []string                    `json:"modelsUsed"`
	InputTokens         int64                       `json:"inputTokens"`
	OutputTokens        int64                       `json:"outputTokens"`
	CacheCreationTokens int64                       `json:"cacheCreationTokens"`
	CacheReadTokens     int64                       `json:"cacheReadTokens"`
	TotalTokens         int64                       `json:"totalTokens"`
	TotalCost           float64                     `json:"totalCost"`
	ModelBreakdowns     []ccusageModelBreakdownJSON `json:"modelBreakdowns"`
}

type ccusagePeriodRowJSON struct {
	Date                string                      `json:"date"`
	Period              string                      `json:"period"`
	Agent               string                      `json:"agent"`
	Agents              []ccusageAgentRowJSON       `json:"agents"`
	Models              []string                    `json:"models"`
	ModelsUsed          []string                    `json:"modelsUsed"`
	InputTokens         int64                       `json:"inputTokens"`
	OutputTokens        int64                       `json:"outputTokens"`
	CacheCreationTokens int64                       `json:"cacheCreationTokens"`
	CacheReadTokens     int64                       `json:"cacheReadTokens"`
	TotalTokens         int64                       `json:"totalTokens"`
	TotalCost           float64                     `json:"totalCost"`
	ModelBreakdowns     []ccusageModelBreakdownJSON `json:"modelBreakdowns"`
	Metadata            map[string]any              `json:"metadata"`
}

type ccusageSessionRowJSON struct {
	SessionID           string                      `json:"sessionId"`
	Period              string                      `json:"period"`
	Agent               string                      `json:"agent"`
	LastActivity        string                      `json:"lastActivity"`
	Models              []string                    `json:"models"`
	ModelsUsed          []string                    `json:"modelsUsed"`
	InputTokens         int64                       `json:"inputTokens"`
	OutputTokens        int64                       `json:"outputTokens"`
	CacheCreationTokens int64                       `json:"cacheCreationTokens"`
	CacheReadTokens     int64                       `json:"cacheReadTokens"`
	TotalTokens         int64                       `json:"totalTokens"`
	TotalCost           float64                     `json:"totalCost"`
	ModelBreakdowns     []ccusageModelBreakdownJSON `json:"modelBreakdowns"`
	Metadata            map[string]any              `json:"metadata"`
}

type ccusageTotalsJSON struct {
	InputTokens         int64    `json:"inputTokens"`
	OutputTokens        int64    `json:"outputTokens"`
	CacheCreationTokens int64    `json:"cacheCreationTokens"`
	CacheReadTokens     int64    `json:"cacheReadTokens"`
	TotalTokens         int64    `json:"totalTokens"`
	TotalCost           float64  `json:"totalCost"`
	UnpricedModels      []string `json:"unpricedModels"`
}

type ccusageUnifiedJSON struct {
	Daily    []ccusagePeriodRowJSON  `json:"daily"`
	Weekly   []ccusagePeriodRowJSON  `json:"weekly"`
	Monthly  []ccusagePeriodRowJSON  `json:"monthly"`
	Session  []ccusageSessionRowJSON `json:"session"`
	Sessions []ccusageSessionRowJSON `json:"sessions"`
	Totals   *ccusageTotalsJSON      `json:"totals"`
}

type ccusageBlocksJSON struct {
	Blocks []struct {
		ID          string   `json:"id"`
		StartTime   string   `json:"startTime"`
		EndTime     string   `json:"endTime"`
		IsActive    bool     `json:"isActive"`
		IsGap       bool     `json:"isGap"`
		Models      []string `json:"models"`
		TotalTokens int64    `json:"totalTokens"`
		CostUSD     float64  `json:"costUSD"`
		TokenCounts struct {
			InputTokens         int64 `json:"inputTokens"`
			OutputTokens        int64 `json:"outputTokens"`
			CacheCreationTokens int64 `json:"cacheCreationTokens"`
			CacheReadTokens     int64 `json:"cacheReadTokens"`
		} `json:"tokenCounts"`
		BurnRate *struct {
			TokensPerMinute float64 `json:"tokensPerMinute"`
			CostPerHour     float64 `json:"costPerHour"`
		} `json:"burnRate"`
		Projection *struct {
			TotalTokens int64   `json:"totalTokens"`
			TotalCost   float64 `json:"totalCost"`
		} `json:"projection"`
	} `json:"blocks"`
}

const (
	primaryFetchTimeout = 30 * time.Second
	blocksFetchTimeout  = 5 * time.Second
	legacySessTimeout   = 10 * time.Second
	unscopedSentinelDir = "/dev/null/aide-unscoped"
)

// FetchLiveReport executes a single-pass ccusage unified JSON fetch plus a
// best-effort recent billing-blocks fetch for opts.Scope.
//
// Missing ccusage binary returns (Report{Scope, Unavailable}, nil). Transient
// subprocess or parse failures return (Report{Scope}, err).
func FetchLiveReport(ctx context.Context, opts FetchOptions) (Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b := DefaultBackend()
	if opts.Backend != nil {
		b = *opts.Backend
	}
	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	scope := normalizeScope(opts.Scope)
	rep := Report{Scope: scope}

	if _, err := exec.LookPath(b.Binary); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			rep.Unavailable = b.InstallHint
			return rep, nil
		}
		return rep, fmt.Errorf("looking up %s: %w", b.Binary, err)
	}

	cfg := opts.Config
	if cfg == nil && opts.ConfigDir != "" {
		var cfgErr error
		cfg, cfgErr = config.LoadQuiet(opts.ConfigDir, "")
		if cfgErr != nil {
			return rep, fmt.Errorf("loading config: %w", cfgErr)
		}
	}

	scopeEnv, warnings, emptyProfile, err := resolveScopeEnv(b, cfg, scope, homeDir)
	if err != nil {
		return rep, err
	}
	if emptyProfile {
		rep.ByAgentIncluded = true
		rep.Warnings = warnings
		return rep, nil
	}

	cmdDir, tempDir := resolveNeutralDirs(opts.CacheDir)

	cfgPath, cleanup, isoErr := PrepareIsolatedPiConfig(scopeEnv, "", true, tempDir)
	if isoErr != nil {
		warnings = append(warnings, fmt.Sprintf("pi store isolation warning: %v", isoErr))
		cfgPath = ""
		cleanup = func() {}
	}
	defer cleanup()

	baseEnv := scrubEnvVars(ScrubEnv(os.Environ(), b), b.UnscopedVars)
	effectiveEnv := slices.Concat(baseEnv, scopeEnv)

	runCmd := func(timeout time.Duration, args, env []string) ([]byte, string, error) {
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(runCtx, b.Binary, args...) // #nosec G204 -- hardcoded backend binary
		cmd.Dir = cmdDir
		cmd.Env = env
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		configureProcessGroup(cmd)
		runErr := cmd.Run()
		return stdout.Bytes(), strings.TrimSpace(stderr.String()), runErr
	}

	appendConfig := func(args []string) []string {
		if cfgPath != "" {
			return append(args, "--config", cfgPath)
		}
		return args
	}

	canRetryLock := !hasEnvVar(scopeEnv, "ANTIGRAVITY_DATA_DIR")
	retryLocked := func(args []string, errText string) ([]byte, string, error, bool) {
		if !canRetryLock || !strings.Contains(strings.ToLower(errText), "database is locked") {
			return nil, errText, nil, false
		}
		retryEnv := append(slices.Clone(effectiveEnv), "ANTIGRAVITY_DATA_DIR="+unscopedSentinelDir)
		out, rErrText, rErr := runCmd(primaryFetchTimeout, args, retryEnv)
		if rErr == nil {
			effectiveEnv = retryEnv
			canRetryLock = false
			warnings = append(warnings, "Antigravity SQLite DB locked; excluded ANTIGRAVITY_DATA_DIR from usage scan")
		}
		return out, rErrText, rErr, true
	}

	primaryArgs := appendConfig([]string{"daily", "--json", "--by-agent", "--sections", "daily,weekly,monthly,session", "--offline"})
	rawOut, errText, runErr := runCmd(primaryFetchTimeout, primaryArgs, effectiveEnv)
	if runErr != nil {
		if rOut, rErrText, rErr, tried := retryLocked(primaryArgs, errText); tried {
			rawOut, errText, runErr = rOut, rErrText, rErr
		}
	}

	usedLegacy := false
	stripOffline := false
	if runErr != nil && isUnknownFlagError(errText) {
		usedLegacy = true
		stripOffline = strings.Contains(strings.ToLower(errText), "--offline")
		runLegacyDaily := func() ([]byte, string, error) {
			legacyArgs := []string{"daily", "--json"}
			if !stripOffline {
				legacyArgs = append(legacyArgs, "--offline")
			}
			legacyArgs = appendConfig(legacyArgs)
			out, eText, err := runCmd(primaryFetchTimeout, legacyArgs, effectiveEnv)
			if err != nil {
				if rOut, rErrText, rErr, tried := retryLocked(legacyArgs, eText); tried {
					return rOut, rErrText, rErr
				}
			}
			return out, eText, err
		}
		rawOut, errText, runErr = runLegacyDaily()
		if runErr != nil && !stripOffline && isUnknownFlagError(errText) && strings.Contains(strings.ToLower(errText), "--offline") {
			stripOffline = true
			rawOut, errText, runErr = runLegacyDaily()
		}
	}

	if runErr != nil {
		if errText == "" {
			errText = runErr.Error()
		}
		return rep, fmt.Errorf("ccusage failed: %s", errText)
	}

	parsed, parseErr := ParseCCUsageUnifiedJSON(rawOut, scope)
	if parseErr != nil {
		return rep, fmt.Errorf("ccusage parse error: %w", parseErr)
	}

	if usedLegacy {
		parsed.ByAgentIncluded = false
		if len(parsed.Weeks) == 0 {
			parsed.Weeks = rollupPeriods(parsed.Days, isoWeekPeriod)
		}
		if len(parsed.Months) == 0 {
			parsed.Months = rollupPeriods(parsed.Days, monthPeriod)
		}
		warnings = append(warnings, "ccusage does not support --sections/--by-agent; upgrade ccusage for richer breakdowns")

		sessArgs := []string{"session", "--json"}
		if !stripOffline {
			sessArgs = append(sessArgs, "--offline")
		}
		sessArgs = appendConfig(sessArgs)
		if sessOut, _, sErr := runCmd(legacySessTimeout, sessArgs, effectiveEnv); sErr == nil {
			if sessions, pErr := ParseCCUsageSessionJSON(sessOut); pErr == nil {
				parsed.Sessions = sessions
			}
		}
	}

	// Step 6: best-effort recent billing blocks.
	blocksArgs := []string{"blocks", "--json", "--recent"}
	if !stripOffline {
		blocksArgs = append(blocksArgs, "--offline")
	}
	blocksArgs = appendConfig(blocksArgs)
	if blkOut, _, bErr := runCmd(blocksFetchTimeout, blocksArgs, effectiveEnv); bErr == nil {
		if active, pErr := ParseCCUsageBlocksJSON(blkOut); pErr == nil && active != nil {
			parsed.ActiveBlock = active
		}
	}

	parsed.Warnings = append(warnings, parsed.Warnings...)
	return parsed, nil
}

func normalizeScope(s Scope) Scope {
	if s.Kind == ScopeAll {
		return Scope{Kind: ScopeAll}
	}
	name := s.Profile
	if name == "" {
		name = config.DefaultProfileName
	}
	return Scope{Kind: ScopeProfile, Profile: name}
}

func resolveScopeEnv(b Backend, cfg *config.Config, scope Scope, homeDir string) (env []string, warnings []string, emptyProfile bool, err error) {
	if scope.Kind == ScopeAll {
		if cfg == nil {
			return nil, nil, false, nil
		}
		var warnBuf bytes.Buffer
		scopeEnv := AllEnv(b, cfg, homeDir, &warnBuf)
		if w := strings.TrimSpace(warnBuf.String()); w != "" {
			warnings = append(warnings, w)
		}
		return scopeEnv, warnings, false, nil
	}

	var ctxCfg config.Context
	if cfg != nil {
		if c, rerr := ResolveProfile(cfg, scope.Profile); rerr == nil {
			ctxCfg = c
		} else if scope.Profile != config.DefaultProfileName {
			return nil, nil, false, rerr
		}
	}
	scopeEnv := ProfileEnv(b, ctxCfg, homeDir)
	if ctxCfg.SelectsConfigDir() && !anyMappedHarnessDirExists(b, scopeEnv) {
		return scopeEnv, nil, true, nil
	}
	return scopeEnv, nil, false, nil
}

func anyMappedHarnessDirExists(b Backend, scopeEnv []string) bool {
	mapped := make(map[string]bool, len(b.HarnessEnv))
	for _, m := range b.HarnessEnv {
		mapped[m.Var] = true
	}
	for _, entry := range scopeEnv {
		k, val, _ := strings.Cut(entry, "=")
		if !mapped[k] {
			continue
		}
		for _, dir := range strings.Split(val, ",") {
			dir = strings.TrimSpace(dir)
			if dir == "" {
				continue
			}
			if info, err := os.Stat(dir); err == nil && info.IsDir() {
				return true
			}
		}
	}
	return false
}

func resolveNeutralDirs(cacheDir string) (cmdDir, tempDir string) {
	if cacheDir != "" {
		if info, err := os.Stat(cacheDir); err == nil && info.IsDir() {
			return cacheDir, cacheDir
		}
	}
	return os.TempDir(), ""
}

func isUnknownFlagError(stderr string) bool {
	lower := strings.ToLower(stderr)
	flagMentioned := strings.Contains(lower, "--sections") ||
		strings.Contains(lower, "--by-agent") ||
		strings.Contains(lower, "--offline")
	if !flagMentioned {
		return false
	}
	return strings.Contains(lower, "unknown") ||
		strings.Contains(lower, "unexpected") ||
		strings.Contains(lower, "unrecognized") ||
		strings.Contains(lower, "invalid option") ||
		strings.Contains(lower, "invalid flag")
}

// ParseCCUsageUnifiedJSON parses `ccusage daily --json [--by-agent] [--sections ...]`
// output into the canonical Report.
func ParseCCUsageUnifiedJSON(raw []byte, scope Scope) (Report, error) {
	var doc ccusageUnifiedJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Report{}, err
	}
	rep := Report{
		Scope: normalizeScope(scope),
	}

	modelAcc := map[string]*ModelEntry{}
	agentAcc := map[string]*AgentEntry{}
	agentModelSets := map[string]map[string]bool{}
	hasAnyAgentData := false

	for _, d := range doc.Daily {
		period := d.Period
		if period == "" {
			period = d.Date
		}
		models := extractRowModels(d.Models, d.ModelsUsed, d.ModelBreakdowns)
		rep.Days = append(rep.Days, PeriodEntry{
			Period:       period,
			InputTokens:  d.InputTokens,
			OutputTokens: d.OutputTokens,
			CacheCreate:  d.CacheCreationTokens,
			CacheRead:    d.CacheReadTokens,
			CacheTokens:  d.CacheCreationTokens + d.CacheReadTokens,
			TotalTokens:  d.TotalTokens,
			TotalCostUSD: d.TotalCost,
			Models:       models,
		})

		accumulateModels(modelAcc, d.ModelBreakdowns, models, d.TotalCost, d.TotalTokens, d.InputTokens, d.OutputTokens, d.CacheCreationTokens, d.CacheReadTokens)

		if len(d.Agents) > 0 {
			hasAnyAgentData = true
			for _, ag := range d.Agents {
				if ag.Agent == "" {
					continue
				}
				entry := agentAcc[ag.Agent]
				if entry == nil {
					entry = &AgentEntry{Agent: ag.Agent}
					agentAcc[ag.Agent] = entry
					agentModelSets[ag.Agent] = map[string]bool{}
				}
				entry.Days++
				entry.InputTokens += ag.InputTokens
				entry.OutputTokens += ag.OutputTokens
				entry.CacheTokens += ag.CacheCreationTokens + ag.CacheReadTokens
				entry.TotalTokens += ag.TotalTokens
				entry.TotalCostUSD += ag.TotalCost
				for _, mName := range extractRowModels(ag.Models, ag.ModelsUsed, ag.ModelBreakdowns) {
					agentModelSets[ag.Agent][mName] = true
				}
			}
		} else if d.Agent != "" && d.Agent != "all" {
			hasAnyAgentData = true
			entry := agentAcc[d.Agent]
			if entry == nil {
				entry = &AgentEntry{Agent: d.Agent}
				agentAcc[d.Agent] = entry
				agentModelSets[d.Agent] = map[string]bool{}
			}
			entry.Days++
			entry.InputTokens += d.InputTokens
			entry.OutputTokens += d.OutputTokens
			entry.CacheTokens += d.CacheCreationTokens + d.CacheReadTokens
			entry.TotalTokens += d.TotalTokens
			entry.TotalCostUSD += d.TotalCost
			for _, mName := range models {
				agentModelSets[d.Agent][mName] = true
			}
		}
	}
	rep.ByAgentIncluded = hasAnyAgentData || len(doc.Daily) == 0

	for _, w := range doc.Weekly {
		period := w.Period
		if period == "" {
			period = w.Date
		}
		rep.Weeks = append(rep.Weeks, PeriodEntry{
			Period:       period,
			InputTokens:  w.InputTokens,
			OutputTokens: w.OutputTokens,
			CacheCreate:  w.CacheCreationTokens,
			CacheRead:    w.CacheReadTokens,
			CacheTokens:  w.CacheCreationTokens + w.CacheReadTokens,
			TotalTokens:  w.TotalTokens,
			TotalCostUSD: w.TotalCost,
			Models:       extractRowModels(w.Models, w.ModelsUsed, w.ModelBreakdowns),
		})
	}
	for _, mo := range doc.Monthly {
		period := mo.Period
		if period == "" {
			period = mo.Date
		}
		rep.Months = append(rep.Months, PeriodEntry{
			Period:       period,
			InputTokens:  mo.InputTokens,
			OutputTokens: mo.OutputTokens,
			CacheCreate:  mo.CacheCreationTokens,
			CacheRead:    mo.CacheReadTokens,
			CacheTokens:  mo.CacheCreationTokens + mo.CacheReadTokens,
			TotalTokens:  mo.TotalTokens,
			TotalCostUSD: mo.TotalCost,
			Models:       extractRowModels(mo.Models, mo.ModelsUsed, mo.ModelBreakdowns),
		})
	}

	rawSessions := doc.Session
	if len(rawSessions) == 0 {
		rawSessions = doc.Sessions
	}
	rep.Sessions = parseSessionRows(rawSessions)

	if doc.Totals != nil {
		rep.TotalCostUSD = doc.Totals.TotalCost
		rep.InputTokens = doc.Totals.InputTokens
		rep.OutputTokens = doc.Totals.OutputTokens
		rep.CacheCreate = doc.Totals.CacheCreationTokens
		rep.CacheRead = doc.Totals.CacheReadTokens
		rep.CacheTokens = doc.Totals.CacheCreationTokens + doc.Totals.CacheReadTokens
		rep.TotalTokens = doc.Totals.TotalTokens
		rep.UnpricedModels = slices.Clone(doc.Totals.UnpricedModels)
	} else {
		for _, d := range rep.Days {
			rep.TotalCostUSD += d.TotalCostUSD
			rep.InputTokens += d.InputTokens
			rep.OutputTokens += d.OutputTokens
			rep.CacheCreate += d.CacheCreate
			rep.CacheRead += d.CacheRead
			rep.CacheTokens += d.CacheTokens
			rep.TotalTokens += d.TotalTokens
		}
	}

	for name, entry := range agentAcc {
		models := make([]string, 0, len(agentModelSets[name]))
		for m := range agentModelSets[name] {
			models = append(models, m)
		}
		sort.Strings(models)
		entry.Models = models
		rep.Agents = append(rep.Agents, *entry)
	}
	for _, entry := range modelAcc {
		rep.Models = append(rep.Models, *entry)
	}

	sortPeriodsAsc(rep.Days)
	sortPeriodsAsc(rep.Weeks)
	sortPeriodsAsc(rep.Months)
	slices.SortFunc(rep.Agents, func(a, b AgentEntry) int {
		if c := cmp.Compare(b.TotalCostUSD, a.TotalCostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.Agent, b.Agent)
	})
	slices.SortFunc(rep.Models, func(a, b ModelEntry) int {
		if c := cmp.Compare(b.TotalCostUSD, a.TotalCostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.Model, b.Model)
	})
	return rep, nil
}

// ParseCCUsageBlocksJSON parses `ccusage blocks --json --recent` output and
// returns the active billing block (if any).
func ParseCCUsageBlocksJSON(raw []byte) (*BillingBlock, error) {
	var doc ccusageBlocksJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	for _, blk := range doc.Blocks {
		if !blk.IsActive || blk.IsGap {
			continue
		}
		start, err := time.Parse(time.RFC3339, blk.StartTime)
		if err != nil {
			continue
		}
		end, err := time.Parse(time.RFC3339, blk.EndTime)
		if err != nil {
			continue
		}
		out := &BillingBlock{
			ID:          blk.ID,
			StartTime:   start,
			EndTime:     end,
			IsActive:    true,
			Models:      slices.Clone(blk.Models),
			InputTokens: blk.TokenCounts.InputTokens,
			OutputTokens: blk.TokenCounts.OutputTokens,
			CacheCreate: blk.TokenCounts.CacheCreationTokens,
			CacheRead:   blk.TokenCounts.CacheReadTokens,
			TotalTokens: blk.TotalTokens,
			CostUSD:     blk.CostUSD,
		}
		if blk.BurnRate != nil {
			out.BurnRateTokensPerMin = blk.BurnRate.TokensPerMinute
			out.BurnRateCostPerHour = blk.BurnRate.CostPerHour
		}
		if blk.Projection != nil {
			out.ProjectedTotalTokens = blk.Projection.TotalTokens
			out.ProjectedTotalCostUSD = blk.Projection.TotalCost
			out.HasProjection = true
		}
		return out, nil
	}
	return nil, nil
}

func extractRowModels(models, modelsUsed []string, breakdowns []ccusageModelBreakdownJSON) []string {
	if len(models) > 0 {
		return slices.Clone(models)
	}
	if len(modelsUsed) > 0 {
		return slices.Clone(modelsUsed)
	}
	if len(breakdowns) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(breakdowns))
	var out []string
	for _, mb := range breakdowns {
		if mb.ModelName != "" && !seen[mb.ModelName] {
			seen[mb.ModelName] = true
			out = append(out, mb.ModelName)
		}
	}
	return out
}

func accumulateModels(acc map[string]*ModelEntry, breakdowns []ccusageModelBreakdownJSON, models []string, rowCost float64, rowTotal, rowIn, rowOut, rowCacheCreate, rowCacheRead int64) {
	if len(breakdowns) > 0 {
		for _, mb := range breakdowns {
			if mb.ModelName == "" {
				continue
			}
			entry := acc[mb.ModelName]
			if entry == nil {
				entry = &ModelEntry{Model: mb.ModelName}
				acc[mb.ModelName] = entry
			}
			cost := mb.Cost
			if cost == 0 {
				cost = mb.TotalCost
			}
			toks := mb.TotalTokens
			if toks == 0 {
				toks = mb.Tokens
			}
			if toks == 0 {
				toks = mb.InputTokens + mb.OutputTokens + mb.CacheCreationTokens + mb.CacheReadTokens
			}
			entry.Days++
			entry.InputTokens += mb.InputTokens
			entry.OutputTokens += mb.OutputTokens
			entry.CacheCreate += mb.CacheCreationTokens
			entry.CacheRead += mb.CacheReadTokens
			entry.TotalCostUSD += cost
			entry.TotalTokens += toks
		}
		return
	}
	for _, mName := range models {
		if mName == "" {
			continue
		}
		entry := acc[mName]
		if entry == nil {
			entry = &ModelEntry{Model: mName}
			acc[mName] = entry
		}
		entry.Days++
		if len(models) == 1 {
			entry.InputTokens += rowIn
			entry.OutputTokens += rowOut
			entry.CacheCreate += rowCacheCreate
			entry.CacheRead += rowCacheRead
			entry.TotalCostUSD += rowCost
			entry.TotalTokens += rowTotal
		}
	}
}

func parseSessionRows(rows []ccusageSessionRowJSON) []Session {
	if len(rows) == 0 {
		return nil
	}
	out := make([]Session, 0, len(rows))
	for _, s := range rows {
		id := s.SessionID
		if id == "" {
			id = s.Period
		}
		models := extractRowModels(s.Models, s.ModelsUsed, s.ModelBreakdowns)
		lastAct := s.LastActivity
		var project string
		if s.Metadata != nil {
			if lastAct == "" {
				if v, ok := s.Metadata["lastActivity"].(string); ok {
					lastAct = v
				} else if v, ok := s.Metadata["last_activity"].(string); ok {
					lastAct = v
				}
			}
			if v, ok := s.Metadata["project"].(string); ok {
				project = v
			} else if v, ok := s.Metadata["projectPath"].(string); ok {
				project = v
			}
		}
		var mbOut []ModelSlice
		for _, mb := range s.ModelBreakdowns {
			if mb.ModelName == "" {
				continue
			}
			cost := mb.Cost
			if cost == 0 {
				cost = mb.TotalCost
			}
			toks := mb.TotalTokens
			if toks == 0 {
				toks = mb.Tokens
			}
			if toks == 0 {
				toks = mb.InputTokens + mb.OutputTokens + mb.CacheCreationTokens + mb.CacheReadTokens
			}
			mbOut = append(mbOut, ModelSlice{
				ModelName:    mb.ModelName,
				InputTokens:  mb.InputTokens,
				OutputTokens: mb.OutputTokens,
				CacheCreate:  mb.CacheCreationTokens,
				CacheRead:    mb.CacheReadTokens,
				TotalTokens:  toks,
				TotalCostUSD: cost,
			})
		}
		out = append(out, Session{
			SessionID:       id,
			Agent:           s.Agent,
			Project:         project,
			LastActivity:    lastAct,
			Models:          models,
			InputTokens:     s.InputTokens,
			OutputTokens:    s.OutputTokens,
			CacheTokens:     s.CacheCreationTokens + s.CacheReadTokens,
			TotalTokens:     s.TotalTokens,
			TotalCostUSD:    s.TotalCost,
			ModelBreakdowns: mbOut,
		})
	}
	slices.SortFunc(out, func(a, b Session) int {
		if c := cmp.Compare(b.TotalCostUSD, a.TotalCostUSD); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	return out
}

func sortPeriodsAsc(entries []PeriodEntry) {
	slices.SortFunc(entries, func(a, b PeriodEntry) int {
		return cmp.Compare(a.Period, b.Period)
	})
}

func isoWeekPeriod(day string) string {
	t, err := time.Parse("2006-01-02", day)
	if err != nil {
		return ""
	}
	year, week := t.ISOWeek()
	return fmt.Sprintf("%04d-W%02d", year, week)
}

func monthPeriod(day string) string {
	if len(day) < 7 {
		return ""
	}
	if _, err := time.Parse("2006-01", day[:7]); err != nil {
		return ""
	}
	return day[:7]
}

func rollupPeriods(days []PeriodEntry, keyFn func(string) string) []PeriodEntry {
	if len(days) == 0 {
		return nil
	}
	acc := map[string]*PeriodEntry{}
	modSets := map[string]map[string]bool{}
	for _, d := range days {
		k := keyFn(d.Period)
		if k == "" {
			continue
		}
		e := acc[k]
		if e == nil {
			e = &PeriodEntry{Period: k}
			acc[k] = e
			modSets[k] = map[string]bool{}
		}
		e.InputTokens += d.InputTokens
		e.OutputTokens += d.OutputTokens
		e.CacheCreate += d.CacheCreate
		e.CacheRead += d.CacheRead
		e.CacheTokens += d.CacheTokens
		e.TotalTokens += d.TotalTokens
		e.TotalCostUSD += d.TotalCostUSD
		for _, m := range d.Models {
			modSets[k][m] = true
		}
	}
	out := make([]PeriodEntry, 0, len(acc))
	for k, e := range acc {
		models := make([]string, 0, len(modSets[k]))
		for m := range modSets[k] {
			models = append(models, m)
		}
		sort.Strings(models)
		e.Models = models
		out = append(out, *e)
	}
	sortPeriodsAsc(out)
	return out
}

// ParseCCUsageDailyJSON is a compatibility helper wrapping ParseCCUsageUnifiedJSON.
func ParseCCUsageDailyJSON(raw []byte, allProfiles bool, profile string) (Report, error) {
	scope := Scope{Kind: ScopeProfile, Profile: profile}
	if allProfiles {
		scope = Scope{Kind: ScopeAll}
	}
	return ParseCCUsageUnifiedJSON(raw, scope)
}

// ParseCCUsageSessionJSON parses `ccusage session --json` output.
func ParseCCUsageSessionJSON(raw []byte) ([]Session, error) {
	var doc ccusageUnifiedJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	rows := doc.Sessions
	if len(rows) == 0 {
		rows = doc.Session
	}
	return parseSessionRows(rows), nil
}

// LoadReport is a compatibility shim retained until dashboard and modal migrate
// to LoadCachedOrRefresh.
func LoadReport(ctx context.Context, configDir, cwd, homeDir string, allProfiles bool, profile string, includeSessions bool) (Report, error) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	b := DefaultBackend()
	scope := Scope{Kind: ScopeProfile, Profile: profile}
	if allProfiles {
		scope = Scope{Kind: ScopeAll}
	}
	rep := Report{Scope: scope}

	if _, err := exec.LookPath(b.Binary); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			rep.Unavailable = b.InstallHint
			return rep, nil
		}
		rep.Unavailable = fmt.Sprintf("ccusage lookup failed: %v", err)
		return rep, nil
	}

	cfg, cfgErr := config.Load(configDir, cwd)
	var scopeEnv []string
	if cfgErr == nil && cfg != nil {
		if allProfiles {
			var warnBuf bytes.Buffer
			scopeEnv = AllEnv(b, cfg, homeDir, &warnBuf)
			if w := strings.TrimSpace(warnBuf.String()); w != "" {
				rep.Warnings = append(rep.Warnings, w)
			}
		} else {
			var ctxCfg config.Context
			var rerr error
			if profile != "" {
				ctxCfg, rerr = ResolveProfile(cfg, profile)
			} else {
				var resolvedName string
				resolvedName, ctxCfg, rerr = ResolveCWDProfile(cfg, cwd)
				if rerr == nil && rep.Scope.Profile == "" {
					rep.Scope.Profile = resolvedName
				}
			}
			if rerr == nil {
				scopeEnv = ProfileEnv(b, ctxCfg, homeDir)
			}
		}
	}

	dailyArgs := []string{"daily", "--json"}
	cleanup := func() {}
	if !allProfiles && b.ProfileConfig != nil {
		var isoErr error
		dailyArgs, cleanup, isoErr = b.ProfileConfig(dailyArgs, scopeEnv)
		if isoErr != nil {
			rep.Warnings = append(rep.Warnings, fmt.Sprintf("pi store isolation warning: %v", isoErr))
			dailyArgs = []string{"daily", "--json"}
			cleanup = func() {}
		}
	}
	defer cleanup()

	baseEnv := ScrubEnv(os.Environ(), b)
	if !includeSessions {
		baseEnv = scrubEnvVars(baseEnv, b.UnscopedVars)
	}
	childEnv := slices.Concat(baseEnv, scopeEnv)
	if !includeSessions && !hasEnvVar(scopeEnv, "ANTIGRAVITY_DATA_DIR") {
		childEnv = append(childEnv, "ANTIGRAVITY_DATA_DIR=/nonexistent")
	}

	runDaily := func(env []string) ([]byte, string, error) {
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var stdout, stderr bytes.Buffer
		cmd := exec.CommandContext(runCtx, b.Binary, dailyArgs...) // #nosec G204 -- hardcoded backend binary
		cmd.Env = env
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		err := cmd.Run()
		return stdout.Bytes(), strings.TrimSpace(stderr.String()), err
	}

	dailyOut, errText, err := runDaily(childEnv)
	if err != nil {
		if errText == "" {
			errText = err.Error()
		}
		if allProfiles && strings.Contains(strings.ToLower(errText), "database is locked") {
			retryEnv := append(slices.Clone(childEnv), "ANTIGRAVITY_DATA_DIR=/nonexistent")
			if retryOut, retryErrText, retryErr := runDaily(retryEnv); retryErr == nil {
				dailyOut = retryOut
				childEnv = retryEnv
				err = nil
				rep.Warnings = append(rep.Warnings, "Antigravity SQLite DB locked; excluded ANTIGRAVITY_DATA_DIR from usage scan")
			} else {
				err = retryErr
				if retryErrText != "" {
					errText = retryErrText
				} else {
					errText = retryErr.Error()
				}
			}
		}
	}
	if err != nil {
		rep.Unavailable = fmt.Sprintf("ccusage unavailable: %s", errText)
		return rep, nil
	}

	parsed, err := ParseCCUsageUnifiedJSON(dailyOut, rep.Scope)
	if err != nil {
		rep.Unavailable = fmt.Sprintf("ccusage parse error: %v", err)
		return rep, nil
	}
	parsed.Warnings = append(rep.Warnings, parsed.Warnings...)

	if includeSessions {
		sessCtx, sessCancel := context.WithTimeout(ctx, 3*time.Second)
		defer sessCancel()
		var sessOut bytes.Buffer
		sessCmd := exec.CommandContext(sessCtx, b.Binary, "session", "--json") // #nosec G204 -- hardcoded binary
		sessCmd.Env = childEnv
		sessCmd.Stdout = &sessOut
		if sessCmd.Run() == nil {
			if sessions, serr := ParseCCUsageSessionJSON(sessOut.Bytes()); serr == nil {
				parsed.Sessions = sessions
			}
		}
	}
	return parsed, nil
}

// FormatCount formats an integer token count with thousands separators.
func FormatCount(n int64) string {
	if n < 0 {
		return "-" + FormatCount(-n)
	}
	s := fmt.Sprintf("%d", n)
	if len(s) <= 3 {
		return s
	}
	var out []byte
	rem := len(s) % 3
	if rem > 0 {
		out = append(out, s[:rem]...)
	}
	for i := rem; i < len(s); i += 3 {
		if len(out) > 0 {
			out = append(out, ',')
		}
		out = append(out, s[i:i+3]...)
	}
	return string(out)
}

func scrubEnvVars(env, vars []string) []string {
	if len(vars) == 0 {
		return env
	}
	drop := make(map[string]bool, len(vars))
	for _, v := range vars {
		drop[v] = true
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		k, _, _ := strings.Cut(entry, "=")
		if !drop[k] {
			out = append(out, entry)
		}
	}
	return out
}

func hasEnvVar(env []string, name string) bool {
	prefix := name + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return true
		}
	}
	return false
}
