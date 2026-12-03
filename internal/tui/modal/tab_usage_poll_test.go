package modal

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
)

func TestUsageModelIdleTickAndReopenRefreshExpiredSnapshot(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nusage:\n  refresh_interval: 5m\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 2, 14, 30, 0, 0, time.UTC)
	updatedAt := now.Add(-time.Minute)
	lastAttemptAt := updatedAt
	cost := 5.50
	loadCalls := 0

	st := session.State{
		AideSessionID: "550e8400-e29b-41d4-a716-446655440000",
		Profile:       "default",
		Harness:       "claude",
		CWD:           "/tmp/proj",
	}
	insp := NewInspectFromSessionState(st)
	draft := NewDraftState(st, &insp, nil, "/tmp")

	m := NewUsageModel(draft, UsageDeps{
		StateDir:  t.TempDir(),
		ConfigDir: cfgDir,
		Now:       func() time.Time { return now },
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			loadCalls++
			return usage.CacheResult{
				State: usage.CacheFresh,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     updatedAt,
					LastAttemptAt: lastAttemptAt,
					Report: usage.Report{
						Scope:        scope,
						TotalCostUSD: cost,
						TotalTokens:  500,
					},
				},
			}
		},
	}, tui.NewTheme())

	if cmd := m.SetActive(true); cmd != nil {
		m, _ = m.Update(cmd())
	}
	if loadCalls != 1 {
		t.Fatalf("loadCalls = %d, want 1", loadCalls)
	}

	// Idle tick while fresh (age 2m <= 5m) does not reload.
	now = now.Add(time.Minute)
	m, _ = m.Update(usageTickMsg{gen: m.gen, fast: false})
	if loadCalls != 1 {
		t.Fatalf("unexpected reload before TTL expiry: loadCalls=%d", loadCalls)
	}

	// Advance past 5m interval without disk mtime change -> idle tick reloads.
	now = updatedAt.Add(6 * time.Minute)
	cost = 18.75
	updatedAt = now
	lastAttemptAt = now
	var cmd = m.SetActive(true) // already active -> nil
	if cmd != nil {
		t.Fatal("expected SetActive(true) while already active to no-op")
	}
	m, cmd = m.Update(usageTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected idle tick to reload expired modal usage snapshot")
	}
	m, _ = m.Update(cmd())
	if loadCalls != 2 {
		t.Fatalf("loadCalls = %d, want 2 after idle-tick TTL expiry", loadCalls)
	}
	if out := m.View(80, 24); !strings.Contains(out, "$18.75") {
		t.Fatalf("expected updated $18.75 in modal Tab 3:\n%s", out)
	}

	// Cooldown suppresses retry within 30s of failed attempt, then allows retry after 30s.
	m.result.Snapshot.UpdatedAt = now.Add(-10 * time.Minute)
	m.result.Snapshot.LastAttemptAt = now.Add(-10 * time.Second)
	m, _ = m.Update(usageTickMsg{gen: m.gen, fast: false})
	if loadCalls != 2 {
		t.Fatalf("expected 30s cooldown to suppress modal reload, got loadCalls=%d", loadCalls)
	}
	now = m.result.Snapshot.LastAttemptAt.Add(usage.AutoRetryCooldown + time.Second)
	updatedAt = now
	lastAttemptAt = now
	m, cmd = m.Update(usageTickMsg{gen: m.gen, fast: false})
	if cmd == nil {
		t.Fatal("expected modal reload cmd after cooldown")
	}
	m, _ = m.Update(cmd())
	if loadCalls != 3 {
		t.Fatalf("loadCalls = %d, want 3 after cooldown", loadCalls)
	}

	// Deactivate Tab 3, advance past 5m, reactivate -> reloads immediately.
	_ = m.SetActive(false)
	now = updatedAt.Add(6 * time.Minute)
	reopenCmd := m.SetActive(true)
	if reopenCmd == nil {
		t.Fatal("expected SetActive(true) to reload expired snapshot")
	}
	m, _ = m.Update(reopenCmd())
	if loadCalls != 4 {
		t.Fatalf("loadCalls = %d, want 4 on reopen after TTL expiry", loadCalls)
	}
}
