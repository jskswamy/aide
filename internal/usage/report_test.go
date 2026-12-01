package usage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseCCUsageDailyAndSessionJSONAndFormatCount(t *testing.T) {
	dailyRaw := []byte(`{
		"daily": [
			{
				"period": "2026-11-30",
				"modelBreakdowns": [
					{"modelName": "claude-opus-4-6", "totalCost": 1.00, "totalTokens": 1500},
					{"modelName": "claude-sonnet-4-6", "cost": 0.25, "tokens": 500}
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
				"modelsUsed": ["claude-opus-4-6"],
				"totalTokens": 1000,
				"totalCost": 0.50
			}
		],
		"totals": {
			"inputTokens": 1000,
			"outputTokens": 500,
			"cacheCreationTokens": 200,
			"cacheReadTokens": 300,
			"totalTokens": 3000,
			"totalCost": 1.75
		}
	}`)
	rep, err := ParseCCUsageDailyJSON(dailyRaw, false, "work")
	if err != nil {
		t.Fatalf("ParseCCUsageDailyJSON: %v", err)
	}
	if rep.ProfileName != "work" || rep.TotalTokens != 3000 || rep.CacheTokens != 500 || len(rep.Days) != 2 || len(rep.Models) != 2 {
		t.Fatalf("unexpected report: %+v", rep)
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
	if err != nil || repProf.Unavailable != "" || repProf.TotalTokens != 500 || repProf.ProfileName != "default" {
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
