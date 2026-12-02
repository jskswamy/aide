package usage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseCCUsageDailyAndSessionJSONAndFormatCount(t *testing.T) {
	dailyRaw := []byte(`{
		"daily": [
			{
				"period": "2026-11-30",
				"agents": [
					{
						"agent": "claude",
						"inputTokens": 1000,
						"outputTokens": 500,
						"cacheCreationTokens": 200,
						"cacheReadTokens": 300,
						"totalTokens": 2000,
						"totalCost": 1.25,
						"modelsUsed": ["claude-opus-4-6", "claude-sonnet-4-6"]
					}
				],
				"modelBreakdowns": [
					{"modelName": "claude-opus-4-6", "inputTokens": 700, "outputTokens": 300, "cacheCreationTokens": 100, "cacheReadTokens": 200, "totalCost": 1.00, "totalTokens": 1500},
					{"modelName": "claude-sonnet-4-6", "inputTokens": 300, "outputTokens": 200, "cacheCreationTokens": 100, "cacheReadTokens": 100, "cost": 0.25, "tokens": 500}
				],
				"inputTokens": 1000,
				"outputTokens": 500,
				"cacheCreationTokens": 200,
				"cacheReadTokens": 300,
				"totalTokens": 2000,
				"totalCost": 1.25
			},
			{
				"date": "2026-11-29",
				"agents": [
					{
						"agent": "codex",
						"totalTokens": 1000,
						"totalCost": 0.50,
						"modelsUsed": ["gpt-5-codex"]
					}
				],
				"modelsUsed": ["claude-opus-4-6"],
				"totalTokens": 1000,
				"totalCost": 0.50
			}
		],
		"weekly": [
			{"period": "2026-W48", "totalTokens": 3000, "totalCost": 1.75}
		],
		"monthly": [
			{"period": "2026-11", "totalTokens": 3000, "totalCost": 1.75}
		],
		"session": [
			{
				"period": "sess-a",
				"agent": "claude",
				"totalTokens": 2000,
				"totalCost": 1.25,
				"modelsUsed": ["claude-opus-4-6"],
				"metadata": {"project": "/src/app", "lastActivity": "2026-11-30T10:00:00Z"},
				"modelBreakdowns": [
					{"modelName": "claude-opus-4-6", "inputTokens": 1000, "outputTokens": 500, "cost": 1.25}
				]
			}
		],
		"totals": {
			"inputTokens": 1000,
			"outputTokens": 500,
			"cacheCreationTokens": 200,
			"cacheReadTokens": 300,
			"totalTokens": 3000,
			"totalCost": 1.75,
			"unpricedModels": ["local-llama"]
		}
	}`)
	rep, err := ParseCCUsageDailyJSON(dailyRaw, false, "work")
	if err != nil {
		t.Fatalf("ParseCCUsageDailyJSON: %v", err)
	}
	if rep.Scope.Profile != "work" || rep.TotalTokens != 3000 || rep.CacheTokens != 500 || rep.CacheCreate != 200 || rep.CacheRead != 300 {
		t.Fatalf("unexpected totals: %+v", rep)
	}
	if !rep.ByAgentIncluded || len(rep.Days) != 2 || rep.Days[0].Period != "2026-11-29" || rep.Days[1].Period != "2026-11-30" {
		t.Fatalf("expected ascending Days with ByAgentIncluded: %+v", rep.Days)
	}
	if len(rep.Weeks) != 1 || len(rep.Months) != 1 || len(rep.Agents) != 2 || rep.Agents[0].Agent != "claude" {
		t.Fatalf("unexpected rollups/agents: weeks=%+v months=%+v agents=%+v", rep.Weeks, rep.Months, rep.Agents)
	}
	if len(rep.Models) != 2 || rep.Models[0].Model != "claude-opus-4-6" || rep.Models[0].CacheRead != 200 {
		t.Fatalf("unexpected models: %+v", rep.Models)
	}
	if len(rep.Sessions) != 1 || rep.Sessions[0].SessionID != "sess-a" || rep.Sessions[0].Project != "/src/app" || rep.Sessions[0].LastActivity != "2026-11-30T10:00:00Z" || len(rep.Sessions[0].ModelBreakdowns) != 1 {
		t.Fatalf("unexpected sessions: %+v", rep.Sessions)
	}
	if len(rep.UnpricedModels) != 1 || rep.UnpricedModels[0] != "local-llama" {
		t.Fatalf("unexpected unpriced models: %+v", rep.UnpricedModels)
	}
	if _, err := ParseCCUsageDailyJSON([]byte("{bad"), false, "work"); err == nil {
		t.Fatal("expected parse error for invalid daily JSON")
	}

	sessRaw := []byte(`{"sessions":[{"sessionId":"s1","lastActivity":"2026-11-30","models":["claude-opus-4-6"],"totalTokens":2000,"totalCost":1.25}]}`)
	sessions, err := ParseCCUsageSessionJSON(sessRaw)
	if err != nil || len(sessions) != 1 || sessions[0].SessionID != "s1" {
		t.Fatalf("ParseCCUsageSessionJSON: err=%v sessions=%+v", err, sessions)
	}
	if _, err := ParseCCUsageSessionJSON([]byte("{bad")); err == nil {
		t.Fatal("expected parse error for invalid session JSON")
	}

	if got := FormatCount(1234567); got != "1,234,567" {
		t.Fatalf("FormatCount(1234567) = %q, want 1,234,567", got)
	}
	if got := FormatCount(-42); got != "-42" {
		t.Fatalf("FormatCount(-42) = %q, want -42", got)
	}
}

func TestParseCCUsageBlocksJSON(t *testing.T) {
	t.Parallel()

	rawWithProj := []byte(`{"blocks":[
		{"id":"b1","startTime":"2026-12-01T00:00:00Z","endTime":"2026-12-01T05:00:00Z","isActive":false,"costUSD":2.0,"totalTokens":1000},
		{"id":"b2","startTime":"2026-12-02T05:00:00Z","endTime":"2026-12-02T10:00:00Z","isActive":true,"models":["claude-opus-4-6"],"costUSD":4.12,"totalTokens":12000,"tokenCounts":{"inputTokens":1000,"outputTokens":2000,"cacheCreationTokens":3000,"cacheReadTokens":6000},"burnRate":{"tokensPerMinute":400.5,"costPerHour":1.68},"projection":{"totalTokens":24000,"totalCost":8.40}}
	]}`)
	blk, err := ParseCCUsageBlocksJSON(rawWithProj)
	if err != nil || blk == nil {
		t.Fatalf("ParseCCUsageBlocksJSON(with proj) = (%+v, %v)", blk, err)
	}
	if blk.ID != "b2" || !blk.IsActive || !blk.HasProjection || blk.BurnRateCostPerHour != 1.68 || blk.ProjectedTotalCostUSD != 8.40 {
		t.Fatalf("unexpected active block: %+v", blk)
	}

	// Null burnRate/projection must parse cleanly with HasProjection == false.
	rawNullProj := []byte(`{"blocks":[{"id":"b3","startTime":"2026-12-02T05:00:00Z","endTime":"2026-12-02T10:00:00Z","isActive":true,"costUSD":1.0,"totalTokens":500,"burnRate":null,"projection":null}]}`)
	blkNull, err := ParseCCUsageBlocksJSON(rawNullProj)
	if err != nil || blkNull == nil || blkNull.HasProjection || blkNull.CostUSD != 1.0 {
		t.Fatalf("ParseCCUsageBlocksJSON(null proj) = (%+v, %v)", blkNull, err)
	}

	// Inactive blocks only -> nil.
	rawInactive := []byte(`{"blocks":[{"id":"b4","startTime":"2026-12-01T00:00:00Z","endTime":"2026-12-01T05:00:00Z","isActive":false}]}`)
	blkNone, err := ParseCCUsageBlocksJSON(rawInactive)
	if err != nil || blkNone != nil {
		t.Fatalf("ParseCCUsageBlocksJSON(inactive) = (%+v, %v), want nil", blkNone, err)
	}
}

func TestPrepareIsolatedPiConfig_SkipCWDAndNoOpWithoutPiEnv(t *testing.T) {
	// No PI_AGENT_DIR -> no-op even if CLAUDE_CONFIG_DIR has pi.stores.
	claudeDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(claudeDir, "ccusage.json"), []byte(`{"pi":{"stores":[{"name":"work","path":"/tmp/x"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	p, cleanup, err := PrepareIsolatedPiConfig([]string{"CLAUDE_CONFIG_DIR=" + claudeDir}, t.TempDir(), true, t.TempDir())
	defer cleanup()
	if err != nil || p != "" {
		t.Fatalf("expected no-op without PI_AGENT_DIR, got path=%q err=%v", p, err)
	}

	// With PI_AGENT_DIR and skipCWD=true: ignores <cwd>/.ccusage/ccusage.json, reads CLAUDE_CONFIG_DIR/ccusage.json into tempDir.
	cwd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(cwd, ".ccusage"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".ccusage", "ccusage.json"), []byte(`{"fromCWD":true,"pi":{"stores":[{"name":"cwd","path":"/tmp/cwd"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheTmp := t.TempDir()
	p2, cleanup2, err := PrepareIsolatedPiConfig([]string{"CLAUDE_CONFIG_DIR=" + claudeDir, "PI_AGENT_DIR=/tmp/pi"}, cwd, true, cacheTmp)
	if err != nil || p2 == "" {
		t.Fatalf("expected isolated config path, got path=%q err=%v", p2, err)
	}
	if filepath.Dir(p2) != cacheTmp {
		t.Errorf("temp config placed in %q, want %q", filepath.Dir(p2), cacheTmp)
	}
	raw, err := os.ReadFile(p2)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "fromCWD") || strings.Contains(string(raw), "stores") {
		t.Errorf("isolated config leaked CWD or pi.stores: %s", raw)
	}
	cleanup2()
	if _, err := os.Stat(p2); !os.IsNotExist(err) {
		t.Errorf("cleanup did not remove %q", p2)
	}
}

func TestFetchLiveReport_Scenarios(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	cacheDir := filepath.Join(home, ".local", "state", "aide", "usage")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "empty.yaml"), []byte("agent: claude\nconfig_dir_name: empty\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nconfig_dir_name: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create work's claude dir with pi.stores in ccusage.json so PrepareIsolatedPiConfig activates.
	workClaudeDir := filepath.Join(home, ".claude-work")
	if err := os.MkdirAll(workClaudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workClaudeDir, "ccusage.json"), []byte(`{"pi":{"stores":[{"name":"work","path":"/tmp/x"}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Missing binary -> Unavailable, nil error.
	t.Setenv("PATH", t.TempDir())
	repMissing, err := FetchLiveReport(context.Background(), FetchOptions{
		ConfigDir: cfgDir, HomeDir: home, CacheDir: cacheDir, Scope: Scope{Kind: ScopeAll},
	})
	if err != nil || !strings.Contains(repMissing.Unavailable, "ccusage") {
		t.Fatalf("missing binary = (%+v, %v)", repMissing, err)
	}

	// 2. Empty isolated profile short-circuits without spawning ccusage.
	binDir := t.TempDir()
	markerFile := filepath.Join(t.TempDir(), "invoked")
	stubPath := filepath.Join(binDir, "ccusage")
	if err := os.WriteFile(stubPath, []byte("#!/bin/sh\necho invoked > "+markerFile+"\nexit 1\n"), 0o755); err != nil { // #nosec G306 -- test stub
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/bin:/usr/bin")
	repEmpty, err := FetchLiveReport(context.Background(), FetchOptions{
		ConfigDir: cfgDir, HomeDir: home, CacheDir: cacheDir, Scope: Scope{Kind: ScopeProfile, Profile: "empty"},
	})
	if err != nil || repEmpty.Unavailable != "" || !repEmpty.ByAgentIncluded {
		t.Fatalf("empty profile short-circuit = (%+v, %v)", repEmpty, err)
	}
	if _, statErr := os.Stat(markerFile); !os.IsNotExist(statErr) {
		t.Fatal("empty isolated profile should not have spawned ccusage")
	}

	// 3. Full single-pass + blocks + shared --config + neutral Dir + UnscopedVars scrubbed + default SQLite lock retry.
	argsLog := filepath.Join(t.TempDir(), "args.log")
	stubScript := `#!/bin/sh
echo "PWD=$PWD ARGS=$* AGY=${ANTIGRAVITY_DATA_DIR:-UNSET} GOOSE=${GOOSE_PATH_ROOT:-UNSET}" >> ` + argsLog + `
if [ "$1" = "daily" ]; then
  if [ "${AIDE_TEST_LOCK:-}" = "1" ] && [ "${ANTIGRAVITY_DATA_DIR:-}" != "/dev/null/aide-unscoped" ]; then
    echo "SQLITE_BUSY: database is locked" >&2
    exit 1
  fi
  if [ "${AIDE_TEST_LEGACY:-}" = "1" ]; then
    for a in "$@"; do
      if [ "$a" = "--sections" ] || [ "$a" = "--offline" ]; then
        echo "error: unknown option '$a'" >&2
        exit 2
      fi
    done
    printf '{"daily":[{"date":"2026-11-30","models":["claude-opus-4-6"],"totalTokens":1000,"totalCost":1.50}],"totals":{"totalTokens":1000,"totalCost":1.50}}\n'
    exit 0
  fi
  printf '{"daily":[{"period":"2026-11-30","agents":[{"agent":"claude","totalTokens":1000,"totalCost":1.50,"modelsUsed":["claude-opus-4-6"]}],"modelBreakdowns":[{"modelName":"claude-opus-4-6","cost":1.50,"totalTokens":1000}],"totalTokens":1000,"totalCost":1.50}],"weekly":[{"period":"2026-W49","totalTokens":1000,"totalCost":1.50}],"monthly":[{"period":"2026-11","totalTokens":1000,"totalCost":1.50}],"session":[{"period":"s1","agent":"claude","totalTokens":1000,"totalCost":1.50}],"totals":{"totalTokens":1000,"totalCost":1.50}}\n'
  exit 0
fi
if [ "$1" = "session" ]; then
  printf '{"sessions":[{"sessionId":"legacy-s1","totalTokens":1000,"totalCost":1.50}]}\n'
  exit 0
fi
if [ "$1" = "blocks" ]; then
  if [ "${AIDE_TEST_LEGACY:-}" = "1" ]; then
    for a in "$@"; do
      if [ "$a" = "--offline" ]; then
        echo "error: unknown option '--offline'" >&2
        exit 2
      fi
    done
  fi
  printf '{"blocks":[{"id":"blk-1","startTime":"2026-12-02T05:00:00Z","endTime":"2026-12-02T10:00:00Z","isActive":true,"costUSD":3.25,"totalTokens":4000,"burnRate":{"tokensPerMinute":100,"costPerHour":1.2},"projection":{"totalTokens":8000,"totalCost":6.0}}]}\n'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(stubPath, []byte(stubScript), 0o755); err != nil { // #nosec G306 -- test stub
		t.Fatal(err)
	}

	// Leak an unscoped var in outer env; must be scrubbed on default profile.
	t.Setenv("GOOSE_PATH_ROOT", "/leaked/goose")
	t.Setenv("AIDE_TEST_LOCK", "1")
	repDef, err := FetchLiveReport(context.Background(), FetchOptions{
		ConfigDir: cfgDir, HomeDir: home, CacheDir: cacheDir, Scope: Scope{Kind: ScopeProfile, Profile: "default"},
	})
	if err != nil {
		t.Fatalf("FetchLiveReport(default lock retry) err: %v", err)
	}
	if repDef.TotalCostUSD != 1.50 || len(repDef.Warnings) == 0 || repDef.ActiveBlock == nil || repDef.ActiveBlock.ID != "blk-1" {
		t.Fatalf("unexpected default report: %+v", repDef)
	}
	logBytes, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	logStr := string(logBytes)
	if strings.Contains(logStr, "GOOSE=/leaked/goose") {
		t.Errorf("outer UnscopedVar leaked into default fetch:\n%s", logStr)
	}
	if !strings.Contains(logStr, "blocks --json --recent --offline") || !strings.Contains(logStr, "AGY=/dev/null/aide-unscoped") {
		t.Errorf("blocks did not inherit offline flag or lock-retry env:\n%s", logStr)
	}

	// 4. Named isolated profile shares --config across daily and blocks and runs in cacheDir.
	_ = os.Remove(argsLog)
	t.Setenv("AIDE_TEST_LOCK", "")
	repWork, err := FetchLiveReport(context.Background(), FetchOptions{
		ConfigDir: cfgDir, HomeDir: home, CacheDir: cacheDir, Scope: Scope{Kind: ScopeProfile, Profile: "work"},
	})
	if err != nil || repWork.ActiveBlock == nil {
		t.Fatalf("FetchLiveReport(work) = (%+v, %v)", repWork, err)
	}
	workLog, _ := os.ReadFile(argsLog)
	if strings.Count(string(workLog), "--config ") != 2 {
		t.Errorf("expected --config on both daily and blocks, got:\n%s", workLog)
	}
	resolvedCacheDir, _ := filepath.EvalSymlinks(cacheDir)
	if !strings.Contains(string(workLog), "PWD="+cacheDir) && !strings.Contains(string(workLog), "PWD="+resolvedCacheDir) {
		t.Errorf("expected neutral PWD=%s, got:\n%s", cacheDir, workLog)
	}

	// 5. Older ccusage fallback: strips --sections/--by-agent/--offline, rolls up weeks/months, sets ByAgentIncluded=false, carries stripped --offline to blocks.
	_ = os.Remove(argsLog)
	t.Setenv("AIDE_TEST_LEGACY", "1")
	repLegacy, err := FetchLiveReport(context.Background(), FetchOptions{
		ConfigDir: cfgDir, HomeDir: home, CacheDir: cacheDir, Scope: Scope{Kind: ScopeAll},
	})
	if err != nil {
		t.Fatalf("FetchLiveReport(legacy) err: %v", err)
	}
	if repLegacy.ByAgentIncluded {
		t.Error("expected ByAgentIncluded=false under legacy fallback")
	}
	if len(repLegacy.Weeks) != 1 || repLegacy.Weeks[0].Period != "2026-W49" || len(repLegacy.Months) != 1 || repLegacy.Months[0].Period != "2026-11" {
		t.Errorf("expected client-side week/month rollup, got weeks=%+v months=%+v", repLegacy.Weeks, repLegacy.Months)
	}
	if len(repLegacy.Sessions) != 1 || repLegacy.Sessions[0].SessionID != "legacy-s1" {
		t.Errorf("expected legacy sessions, got %+v", repLegacy.Sessions)
	}
	if repLegacy.ActiveBlock == nil || repLegacy.ActiveBlock.ID != "blk-1" {
		t.Errorf("expected blocks to succeed with stripped --offline, got %+v", repLegacy.ActiveBlock)
	}
}

func TestFetchLiveReport_ProcessGroupCancelDoesNotHangOnGrandchild(t *testing.T) {
	binDir := t.TempDir()
	stubPath := filepath.Join(binDir, "ccusage")
	// Spawn a background sleep grandchild holding stdout open.
	script := "#!/bin/sh\nsleep 30 &\nwait\n"
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil { // #nosec G306 -- test stub
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+":/bin:/usr/bin")

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := FetchLiveReport(ctx, FetchOptions{Scope: Scope{Kind: ScopeAll}, HomeDir: t.TempDir()})
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	if elapsed > 3*time.Second {
		t.Fatalf("FetchLiveReport hung on grandchild pipe (%v)", elapsed)
	}
}

func TestLoadReport_MissingBinaryAndStubbedScenarios(t *testing.T) {
	home := t.TempDir()
	cfgDir := filepath.Join(home, ".config", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatalf("mkdir cfgDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatalf("write config.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatalf("write default.yaml: %v", err)
	}

	// 1. Missing ccusage binary -> graceful InstallHint.
	t.Setenv("PATH", t.TempDir())
	rep, err := LoadReport(context.Background(), cfgDir, home, home, false, "default", false)
	if err != nil {
		t.Fatalf("LoadReport missing binary err: %v", err)
	}
	if !strings.Contains(rep.Unavailable, "ccusage") {
		t.Fatalf("expected install hint, got %+v", rep)
	}

	// 2. Stub ccusage binary supporting daily + session + SQLite lock retry on --all.
	binDir := t.TempDir()
	stubPath := filepath.Join(binDir, "ccusage")
	script := `#!/bin/sh
if [ "$1" = "session" ]; then
  printf '{"sessions":[{"sessionId":"sess-1","lastActivity":"2026-11-30","modelsUsed":["claude"],"totalTokens":500,"totalCost":0.5}]}'
  exit 0
fi
if [ "${AIDE_TEST_LOCK:-}" = "1" ] && [ "${ANTIGRAVITY_DATA_DIR:-}" != "/nonexistent" ]; then
  echo "SQLite error: database is locked" >&2
  exit 1
fi
printf '{"daily":[{"date":"2026-11-30","models":["claude"],"totalTokens":500,"totalCost":0.5}],"totals":{"totalTokens":500,"totalCost":0.5}}'
`
	if err := os.WriteFile(stubPath, []byte(script), 0o755); err != nil { // #nosec G306 -- executable test stub
		t.Fatalf("write stub ccusage: %v", err)
	}
	t.Setenv("PATH", binDir+":/bin:/usr/bin")

	// Profile scope without sessions.
	repProf, err := LoadReport(context.Background(), cfgDir, home, home, false, "", false)
	if err != nil || repProf.Unavailable != "" || repProf.TotalTokens != 500 || repProf.Scope.Profile != "default" {
		t.Fatalf("LoadReport profile scope = (%+v, %v)", repProf, err)
	}

	// All-profiles scope with SQLite lock retry + session enrichment.
	t.Setenv("AIDE_TEST_LOCK", "1")
	repAll, err := LoadReport(context.Background(), cfgDir, home, home, true, "", true)
	if err != nil || repAll.Unavailable != "" || repAll.TotalTokens != 500 || len(repAll.Sessions) != 1 || len(repAll.Warnings) == 0 {
		t.Fatalf("LoadReport all scope lock retry = (%+v, %v)", repAll, err)
	}

	// Helper checks.
	if hasEnvVar([]string{"FOO=1"}, "BAR") || !hasEnvVar([]string{"FOO=1"}, "FOO") {
		t.Fatal("hasEnvVar returned wrong result")
	}
	if got := scrubEnvVars([]string{"A=1", "B=2"}, []string{"A"}); len(got) != 1 || got[0] != "B=2" {
		t.Fatalf("scrubEnvVars = %v", got)
	}
}
