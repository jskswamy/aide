package conversation

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type stubProvider struct {
	name      string
	readFn    func(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error)
}

func (s *stubProvider) Name() string { return s.name }
func (s *stubProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	if s.readFn != nil {
		return s.readFn(ctx, store, id, opts)
	}
	return []Turn{{Role: RoleUser, Text: "hi"}}, nil
}

type stubListProvider struct {
	stubProvider
	listFn func(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error)
}

func (s *stubListProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
	return s.listFn(ctx, store, opts)
}

type stubMetaProvider struct {
	stubProvider
	metaFn func(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error)
}

func (s *stubMetaProvider) LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
	return s.metaFn(ctx, store, ids, opts)
}

func TestDefaultCatalog_EmptyIsSafe(t *testing.T) {
	c := DefaultCatalog()
	if len(c.providers) != 8 {
		t.Fatalf("DefaultCatalog() registered %d providers, want 8", len(c.providers))
	}
	res := c.List(context.Background(), ListRequest{
		Stores:  map[string]Store{"claude": {Roots: []string{filepath.Join(t.TempDir(), "missing")}}},
		Skipped: map[string]string{"agy": "default profile only"},
	})
	if res.ScannedProviders != 1 || len(res.Sessions) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.SkippedProviders["agy"] != "default profile only" {
		t.Fatalf("missing skipped provider: %+v", res.SkippedProviders)
	}
}

func TestCatalogList_ConcurrentDedupSortAndTruncate(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	t2 := t1.Add(time.Minute)

	var concurrentCalls atomic.Int32
	p1 := &stubListProvider{
		stubProvider: stubProvider{name: "alpha"},
		listFn: func(_ context.Context, _ Store, opts ProviderListOptions) (ProviderListResult, error) {
			concurrentCalls.Add(1)
			if !opts.WorkspaceFilter("/work/proj") || opts.WorkspaceFilter("relative/path") {
				t.Errorf("default workspace filter mismatch")
			}
			return ProviderListResult{
				Sessions: []Session{
					{SessionID: "s1", Workspace: "/work/proj", Title: "auto", UpdatedAt: t1},
					{SessionID: "s1", Workspace: "/work/proj", Title: "renamed", ExplicitTitle: true, FirstUserSnippet: "hello", UpdatedAt: t1},
					{SessionID: "bad/id", Workspace: "/work/proj", UpdatedAt: t2},
					{SessionID: "s2", Workspace: "/work/proj", UpdatedAt: t0},
				},
				ScannedRecords: 10,
				Warnings:       []string{"warn\x1b[31m1\x1b[0m"},
			}, nil
		},
	}
	p2 := &stubListProvider{
		stubProvider: stubProvider{name: "beta"},
		listFn: func(_ context.Context, _ Store, opts ProviderListOptions) (ProviderListResult, error) {
			concurrentCalls.Add(1)
			if opts.MaxSessions != 2 || opts.MaxRawCandidates != DefaultMaxRawCandidates {
				t.Errorf("unexpected opts: %+v", opts)
			}
			return ProviderListResult{
				Sessions: []Session{
					{Harness: "beta", SessionID: "b1", Workspace: "/work/proj", Title: "newest", UpdatedAt: t2},
					{Harness: "beta", SessionID: "b2", Workspace: "/work/proj", UpdatedAt: t1},
				},
				ScannedRecords: 5,
				Truncated:      true,
			}, errors.New("partial failure")
		},
	}
	readOnly := &stubProvider{name: "gemini"}

	c := NewCatalog(nil, &stubProvider{name: "  "}, p1, p2, readOnly)
	res := c.List(context.Background(), ListRequest{
		Stores: map[string]Store{
			"alpha":  {Roots: []string{"/a"}},
			"beta":   {Roots: []string{"/b"}},
			"gemini": {Roots: []string{"/g"}},
		},
		MaxSessions: 2,
	})

	if concurrentCalls.Load() != 2 || res.ScannedProviders != 2 {
		t.Fatalf("expected 2 list providers scanned, got calls=%d scanned=%d", concurrentCalls.Load(), res.ScannedProviders)
	}
	if res.ScannedRecords != 15 {
		t.Fatalf("ScannedRecords = %d, want 15", res.ScannedRecords)
	}
	if !res.Truncated {
		t.Fatal("expected Truncated=true")
	}
	if len(res.Sessions) != 2 {
		t.Fatalf("len(Sessions) = %d, want 2", len(res.Sessions))
	}
	if res.Sessions[0].Harness != "beta" || res.Sessions[0].SessionID != "b1" {
		t.Errorf("unexpected first session: %+v", res.Sessions[0])
	}
	if res.Sessions[1].Harness != "alpha" || res.Sessions[1].SessionID != "s1" || !res.Sessions[1].ExplicitTitle || res.Sessions[1].Title != "renamed" {
		t.Errorf("unexpected second session (tie-break dedup): %+v", res.Sessions[1])
	}
	if res.Warnings["alpha"] != "warn1" {
		t.Errorf("alpha warning = %q, want %q", res.Warnings["alpha"], "warn1")
	}
	if res.Warnings["beta"] != "partial failure" {
		t.Errorf("beta warning = %q, want %q", res.Warnings["beta"], "partial failure")
	}
}

func TestCatalogList_DedupPrefersRichnessAndNewer(t *testing.T) {
	ts := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	older := Session{Harness: "pi", SessionID: "id1", Title: "old", UpdatedAt: ts}
	newer := Session{Harness: "pi", SessionID: "id1", Title: "new", UpdatedAt: ts.Add(time.Second)}
	if !preferSession(newer, older) || preferSession(older, newer) {
		t.Error("expected newer session to win")
	}
	rich := Session{Harness: "pi", SessionID: "id1", Title: "t", Workspace: "/w", FirstUserSnippet: "u", UpdatedAt: ts}
	if !preferSession(rich, older) || preferSession(older, rich) {
		t.Error("expected richer session to win on tie")
	}
}

func TestCatalogList_CancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	called := false
	c := NewCatalog(&stubListProvider{
		stubProvider: stubProvider{name: "alpha"},
		listFn: func(_ context.Context, _ Store, _ ProviderListOptions) (ProviderListResult, error) {
			called = true
			return ProviderListResult{}, nil
		},
	})
	res := c.List(ctx, ListRequest{Stores: map[string]Store{"alpha": {}}})
	if called || len(res.Sessions) != 0 {
		t.Fatalf("expected cancelled list to return immediately: called=%v res=%+v", called, res)
	}
}

func TestCatalog_ReadTurns(t *testing.T) {
	var gotMax int64
	c := NewCatalog(&stubProvider{
		name: "claude",
		readFn: func(_ context.Context, _ Store, id string, opts ReadOptions) ([]Turn, error) {
			gotMax = opts.MaxInputBytes
			return []Turn{{Role: RoleUser, Text: id}}, nil
		},
	})

	turns, err := c.ReadTurns(context.Background(), "claude", Store{}, "abc-123", ReadOptions{})
	if err != nil || len(turns) != 1 || turns[0].Text != "abc-123" || gotMax != DefaultMaxInputBytes {
		t.Fatalf("unexpected ReadTurns result: turns=%+v gotMax=%d err=%v", turns, gotMax, err)
	}
	if _, err := c.ReadTurns(context.Background(), "claude", Store{}, "../escape", ReadOptions{}); err == nil {
		t.Error("expected error for invalid session id")
	}
	if _, err := c.ReadTurns(context.Background(), "missing", Store{}, "abc-123", ReadOptions{}); err == nil {
		t.Error("expected error for unknown provider")
	}
	var nilCat *Catalog
	if _, err := nilCat.ReadTurns(context.Background(), "claude", Store{}, "abc", ReadOptions{}); err == nil {
		t.Error("expected error for nil catalog")
	}
}

func TestCatalog_LookupMeta(t *testing.T) {
	var seenIDs map[string]struct{}
	var seenBudget int
	c := NewCatalog(
		&stubProvider{name: "gemini"},
		&stubMetaProvider{
			stubProvider: stubProvider{name: "claude"},
			metaFn: func(_ context.Context, _ Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
				seenIDs = ids
				seenBudget = opts.MaxFilesScanned
				return map[string]SessionMeta{"ok-1": {Workspace: "/w", Title: "t"}}, 1, nil
			},
		},
	)

	res, n, err := c.LookupMeta(context.Background(), "claude", Store{}, map[string]struct{}{
		"ok-1":      {},
		"../bad":    {},
		"-flag":     {},
	}, MetaOptions{})
	if err != nil || n != 1 || res["ok-1"].Title != "t" {
		t.Fatalf("unexpected LookupMeta result: res=%+v n=%d err=%v", res, n, err)
	}
	if len(seenIDs) != 1 || seenBudget != 2000 {
		t.Fatalf("expected filtered IDs and default 2000 budget, got ids=%v budget=%d", seenIDs, seenBudget)
	}

	empty, n, err := c.LookupMeta(context.Background(), "claude", Store{}, nil, MetaOptions{})
	if err != nil || n != 0 || len(empty) != 0 {
		t.Fatalf("expected empty LookupMeta: %v %d %v", empty, n, err)
	}
	onlyBad, n, err := c.LookupMeta(context.Background(), "claude", Store{}, map[string]struct{}{"../x": {}}, MetaOptions{})
	if err != nil || n != 0 || len(onlyBad) != 0 {
		t.Fatalf("expected empty LookupMeta for all-invalid IDs: %v %d %v", onlyBad, n, err)
	}
	if _, _, err := c.LookupMeta(context.Background(), "gemini", Store{}, map[string]struct{}{"ok": {}}, MetaOptions{}); err == nil {
		t.Error("expected error for non-MetaProvider")
	}
	if _, _, err := c.LookupMeta(context.Background(), "unknown", Store{}, map[string]struct{}{"ok": {}}, MetaOptions{}); err == nil {
		t.Error("expected error for unknown provider")
	}
	var nilCat *Catalog
	if _, _, err := nilCat.LookupMeta(context.Background(), "claude", Store{}, map[string]struct{}{"ok": {}}, MetaOptions{}); err == nil {
		t.Error("expected error for nil catalog")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := c.LookupMeta(ctx, "claude", Store{}, map[string]struct{}{"ok": {}}, MetaOptions{}); err == nil {
		t.Error("expected error for cancelled ctx")
	}
	// Ensure warning join branch is exercised.
	pJoin := &stubListProvider{
		stubProvider: stubProvider{name: "j"},
		listFn: func(_ context.Context, _ Store, _ ProviderListOptions) (ProviderListResult, error) {
			return ProviderListResult{Warnings: []string{"w1", "w2"}}, nil
		},
	}
	jr := NewCatalog(pJoin).List(context.Background(), ListRequest{Stores: map[string]Store{"j": {}}})
	if jr.Warnings["j"] != "w1; w2" {
		t.Errorf("joined warning = %q, want %q", jr.Warnings["j"], "w1; w2")
	}
}
