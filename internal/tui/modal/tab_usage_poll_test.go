package modal

import (
	"context"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
)

func TestUsageModelReopenRefreshesExpiredSnapshot(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 2, 15, 0, 0, 0, time.UTC)
	updatedAt := now.Add(-time.Minute)
	snapMT := updatedAt
	snapSize := int64(120)
	loads := 0

	draft := NewDraftState(session.State{
		Harness: "claude",
		Profile: "work",
	}, nil, nil, "/Users/tester")

	m := NewUsageModel(draft, UsageDeps{
		StateDir:        t.TempDir(),
		RefreshInterval: 5 * time.Minute,
		Now:             func() time.Time { return now },
		IsInFlight:      func(string) bool { return false },
		StatSnapshot: func(string, usage.Scope) (time.Time, int64, bool) {
			return snapMT, snapSize, true
		},
		LoadUsage: func(_ context.Context, scope usage.Scope, _ bool) usage.CacheResult {
			loads++
			return usage.CacheResult{
				State:           usage.CacheFresh,
				SnapshotModTime: snapMT,
				SnapshotSize:    snapSize,
				Snapshot: &usage.CachedSnapshot{
					SchemaVersion: usage.CacheSchemaVersion,
					Scope:         scope,
					UpdatedAt:     updatedAt,
					LastAttemptAt: updatedAt,
					Report: usage.Report{
						Scope:        scope,
						TotalCostUSD: float64(loads) * 10.0,
						TotalTokens:  1000,
					},
				},
			}
		},
	}, tui.NewTheme())

	// Initial activation triggers one load.
	cmd := m.SetActive(true)
	if cmd == nil {
		t.Fatal("expected initial load cmd on SetActive(true)")
	}
	m, _ = m.Update(cmd())
	if loads != 1 {
		t.Fatalf("expected 1 load, got %d", loads)
	}

	// Deactivate, advance clock past refresh interval, and re-activate -> triggers reload.
	if offCmd := m.SetActive(false); offCmd != nil {
		t.Fatal("expected nil cmd on SetActive(false)")
	}
	now = updatedAt.Add(6 * time.Minute)
	updatedAt = now
	snapMT = now
	reopenCmd := m.SetActive(true)
	if reopenCmd == nil {
		t.Fatal("expected reload cmd when re-activating after refresh interval elapsed")
	}
	m, _ = m.Update(reopenCmd())
	if loads != 2 {
		t.Fatalf("expected reopen reload to increment loads to 2, got %d", loads)
	}
}
