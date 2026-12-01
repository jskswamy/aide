package usage

import (
	"bytes"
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

// Day holds one daily ccusage entry.
type Day struct {
	Date         string
	Models       []string
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalTokens  int64
	TotalCostUSD float64
}

// Session holds one ccusage session entry when available.
type Session struct {
	SessionID    string
	LastActivity string
	Models       []string
	TotalTokens  int64
	TotalCostUSD float64
}

// ModelEntry holds aggregated usage metrics for a model.
type ModelEntry struct {
	Model        string
	Days         int
	TotalTokens  int64
	TotalCostUSD float64
}

// Report holds the parsed ccusage summary or an unavailable notice.
type Report struct {
	AllProfiles  bool
	ProfileName  string
	TotalCostUSD float64
	InputTokens  int64
	OutputTokens int64
	CacheTokens  int64
	TotalTokens  int64
	Days         []Day
	Sessions     []Session
	Models       []ModelEntry
	Warnings     []string
	Unavailable  string
}

type ccusageDailyJSON struct {
	Daily []struct {
		Date                string   `json:"date"`
		Period              string   `json:"period"`
		Models              []string `json:"models"`
		ModelsUsed          []string `json:"modelsUsed"`
		InputTokens         int64    `json:"inputTokens"`
		OutputTokens        int64    `json:"outputTokens"`
		CacheCreationTokens int64    `json:"cacheCreationTokens"`
		CacheReadTokens     int64    `json:"cacheReadTokens"`
		TotalTokens         int64    `json:"totalTokens"`
		TotalCost           float64  `json:"totalCost"`
		ModelBreakdowns     []struct {
			ModelName   string  `json:"modelName"`
			Cost        float64 `json:"cost"`
			TotalCost   float64 `json:"totalCost"`
			Tokens      int64   `json:"tokens"`
			TotalTokens int64   `json:"totalTokens"`
		} `json:"modelBreakdowns"`
	} `json:"daily"`
	Totals struct {
		InputTokens         int64   `json:"inputTokens"`
		OutputTokens        int64   `json:"outputTokens"`
		CacheCreationTokens int64   `json:"cacheCreationTokens"`
		CacheReadTokens     int64   `json:"cacheReadTokens"`
		TotalTokens         int64   `json:"totalTokens"`
		TotalCost           float64 `json:"totalCost"`
	} `json:"totals"`
}

type ccusageSessionJSON struct {
	Sessions []struct {
		SessionID    string   `json:"sessionId"`
		LastActivity string   `json:"lastActivity"`
		Models       []string `json:"models"`
		ModelsUsed   []string `json:"modelsUsed"`
		TotalTokens  int64    `json:"totalTokens"`
		TotalCost    float64  `json:"totalCost"`
	} `json:"sessions"`
}

// LoadReport executes `ccusage daily --json` (and optionally `ccusage session --json`)
// scoped to an aide profile or across all profiles (`allProfiles == true`).
func LoadReport(ctx context.Context, configDir, cwd, homeDir string, allProfiles bool, profile string, includeSessions bool) (Report, error) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	b := DefaultBackend()
	rep := Report{
		AllProfiles: allProfiles,
		ProfileName: profile,
	}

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
				if rerr == nil && rep.ProfileName == "" {
					rep.ProfileName = resolvedName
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
		cmd := exec.CommandContext(runCtx, b.Binary, dailyArgs...) // #nosec G204 -- binary is hardcoded DefaultBackend().Binary ("ccusage")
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

	parsed, err := ParseCCUsageDailyJSON(dailyOut, allProfiles, rep.ProfileName)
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

// ParseCCUsageDailyJSON parses `ccusage daily --json` output into a Report.
func ParseCCUsageDailyJSON(raw []byte, allProfiles bool, profile string) (Report, error) {
	var doc ccusageDailyJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Report{}, err
	}
	rep := Report{
		AllProfiles:  allProfiles,
		ProfileName:  profile,
		TotalCostUSD: doc.Totals.TotalCost,
		InputTokens:  doc.Totals.InputTokens,
		OutputTokens: doc.Totals.OutputTokens,
		CacheTokens:  doc.Totals.CacheCreationTokens + doc.Totals.CacheReadTokens,
		TotalTokens:  doc.Totals.TotalTokens,
	}
	modelAcc := map[string]*ModelEntry{}
	for _, d := range doc.Daily {
		date := d.Date
		if date == "" {
			date = d.Period
		}
		models := slices.Clone(d.Models)
		if len(models) == 0 {
			models = slices.Clone(d.ModelsUsed)
		}
		if len(models) == 0 && len(d.ModelBreakdowns) > 0 {
			seen := map[string]bool{}
			for _, mb := range d.ModelBreakdowns {
				if mb.ModelName != "" && !seen[mb.ModelName] {
					seen[mb.ModelName] = true
					models = append(models, mb.ModelName)
				}
			}
		}
		rep.Days = append(rep.Days, Day{
			Date:         date,
			Models:       models,
			InputTokens:  d.InputTokens,
			OutputTokens: d.OutputTokens,
			CacheTokens:  d.CacheCreationTokens + d.CacheReadTokens,
			TotalTokens:  d.TotalTokens,
			TotalCostUSD: d.TotalCost,
		})
		if len(d.ModelBreakdowns) > 0 {
			for _, mb := range d.ModelBreakdowns {
				if mb.ModelName == "" {
					continue
				}
				entry := modelAcc[mb.ModelName]
				if entry == nil {
					entry = &ModelEntry{Model: mb.ModelName}
					modelAcc[mb.ModelName] = entry
				}
				cost := mb.Cost
				if cost == 0 {
					cost = mb.TotalCost
				}
				toks := mb.TotalTokens
				if toks == 0 {
					toks = mb.Tokens
				}
				entry.Days++
				entry.TotalCostUSD += cost
				entry.TotalTokens += toks
			}
		} else {
			for _, mName := range models {
				if mName == "" {
					continue
				}
				entry := modelAcc[mName]
				if entry == nil {
					entry = &ModelEntry{Model: mName}
					modelAcc[mName] = entry
				}
				entry.Days++
				if len(models) == 1 {
					entry.TotalCostUSD += d.TotalCost
					entry.TotalTokens += d.TotalTokens
				}
			}
		}
	}
	for _, entry := range modelAcc {
		rep.Models = append(rep.Models, *entry)
	}
	sort.Slice(rep.Models, func(i, j int) bool {
		if rep.Models[i].TotalCostUSD != rep.Models[j].TotalCostUSD {
			return rep.Models[i].TotalCostUSD > rep.Models[j].TotalCostUSD
		}
		return rep.Models[i].Model < rep.Models[j].Model
	})
	return rep, nil
}

// ParseCCUsageSessionJSON parses `ccusage session --json` output.
func ParseCCUsageSessionJSON(raw []byte) ([]Session, error) {
	var doc ccusageSessionJSON
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	out := make([]Session, 0, len(doc.Sessions))
	for _, s := range doc.Sessions {
		models := s.ModelsUsed
		if len(models) == 0 {
			models = s.Models
		}
		out = append(out, Session{
			SessionID:    s.SessionID,
			LastActivity: s.LastActivity,
			Models:       models,
			TotalTokens:  s.TotalTokens,
			TotalCostUSD: s.TotalCost,
		})
	}
	return out, nil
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
