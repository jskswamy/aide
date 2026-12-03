package usage

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

func writeUsageTestStub(t *testing.T, body string) string {
	t.Helper()
	binDir := t.TempDir()
	stubPath := filepath.Join(binDir, "ccusage")
	if err := os.WriteFile(stubPath, []byte(body), 0o755); err != nil { // #nosec G306 -- test stub
		t.Fatal(err)
	}
	return binDir
}

func TestLoadCachedOrRefresh_StatesCooldownDisabledAndUnavailable(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	cfgDir := filepath.Join(home, "cfg")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	binDir := writeUsageTestStub(t, "#!/bin/sh\necho '{\"daily\":[],\"totals\":{}}'\n")
	t.Setenv("PATH", binDir+":/bin:/usr/bin")

	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	scope := Scope{Kind: ScopeAll}
	fp, err := ConfigFingerprint(DefaultBackend(), cfg, scope, home)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)

	var spawns atomic.Int32
	spawner := func(_ SpawnOptions) error {
		spawns.Add(1)
		return nil
	}

	// 1. Cold miss with refresh_interval=0 ("off") -> CacheMiss, ZERO spawns.
	resOff := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: 0, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resOff.State != CacheMiss || resOff.Refreshing || spawns.Load() != 0 {
		t.Fatalf("cold miss with interval=0: %+v spawns=%d", resOff, spawns.Load())
	}

	// 2. Failure-only snapshot (UpdatedAt zero) still classifies as CacheMiss even with interval=0.
	if err := WriteFailure(CacheDir(stateDir), scope, fp, "transient boom", now.Add(-10*time.Second)); err != nil {
		t.Fatal(err)
	}
	resFailOff := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: 0, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resFailOff.State != CacheMiss || resFailOff.Snapshot == nil || resFailOff.Snapshot.LastError != "transient boom" {
		t.Fatalf("failure-only snapshot with interval=0 = %+v", resFailOff)
	}

	// 3. Failure-only snapshot within 30s cooldown suppresses automatic spawn even when interval > 0.
	resCooldown := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: 5 * time.Minute, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resCooldown.State != CacheMiss || spawns.Load() != 0 {
		t.Fatalf("expected cooldown to suppress spawn: res=%+v spawns=%d", resCooldown, spawns.Load())
	}

	// 4. Explicit ForceRefresh bypasses cooldown and spawns.
	resForce := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, ForceRefresh: true, RefreshInterval: 0, Spawner: spawner, Now: func() time.Time { return now },
	})
	if !resForce.Refreshing || spawns.Load() != 1 {
		t.Fatalf("ForceRefresh should spawn: res=%+v spawns=%d", resForce, spawns.Load())
	}

	// 5. Write valid fresh snapshot -> CacheFresh, no spawn.
	if err := WriteSnapshot(CacheDir(stateDir), CachedSnapshot{
		Scope: scope, ConfigFingerprint: fp, UpdatedAt: now.Add(-2 * time.Minute), LastAttemptAt: now.Add(-2 * time.Minute),
		Report: Report{Scope: scope, TotalCostUSD: 5.0},
	}); err != nil {
		t.Fatal(err)
	}
	resFresh := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: 5 * time.Minute, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resFresh.State != CacheFresh || resFresh.Refreshing || spawns.Load() != 1 {
		t.Fatalf("CacheFresh = %+v spawns=%d", resFresh, spawns.Load())
	}

	// 6. Stale snapshot with missing ccusage binary keeps serving valid snapshot + warning, no spawn.
	t.Setenv("PATH", t.TempDir())
	resStaleNoBin := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: time.Minute, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resStaleNoBin.State != CacheStale || resStaleNoBin.Snapshot == nil || resStaleNoBin.Snapshot.Report.TotalCostUSD != 5.0 || len(resStaleNoBin.Snapshot.Report.Warnings) == 0 || spawns.Load() != 1 {
		t.Fatalf("CacheStale missing binary = %+v spawns=%d", resStaleNoBin, spawns.Load())
	}

	// 7. ForceRefresh with missing binary returns CacheUnavailable without touching valid snapshot on disk.
	resForceNoBin := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, ForceRefresh: true, RefreshInterval: time.Minute, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resForceNoBin.State != CacheUnavailable || resForceNoBin.Snapshot == nil || !strings.Contains(resForceNoBin.Snapshot.Report.Unavailable, "ccusage") {
		t.Fatalf("ForceRefresh missing binary = %+v", resForceNoBin)
	}
	stillGood, _, _ := ReadSnapshot(CacheDir(stateDir), scope, fp)
	if stillGood == nil || stillGood.Report.TotalCostUSD != 5.0 {
		t.Fatalf("expected valid snapshot preserved on disk, got %+v", stillGood)
	}

	// 8. Empty StateDir falls back to in-process FetchLiveReport.
	t.Setenv("PATH", binDir+":/bin:/usr/bin")
	resFallback := LoadCachedOrRefresh(context.Background(), LoadOptions{
		StateDir: "", ConfigDir: cfgDir, HomeDir: home, Config: cfg,
		Scope: scope, RefreshInterval: 5 * time.Minute, Spawner: spawner, Now: func() time.Time { return now },
	})
	if resFallback.State != CacheFresh || resFallback.Snapshot == nil || resFallback.Snapshot.UpdatedAt.IsZero() {
		t.Fatalf("in-process fallback = %+v", resFallback)
	}
}

func TestRefreshScope_CrossScopeWaitAndLoadProfileSummaries(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	cfgDir := filepath.Join(home, "cfg")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\nconfig_dir_name: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".claude-work"), 0o700); err != nil {
		t.Fatal(err)
	}

	binDir := writeUsageTestStub(t, `#!/bin/sh
if [ "$1" = "blocks" ]; then
  echo '{"blocks":[]}'
  exit 0
fi
if [ "${CLAUDE_CONFIG_DIR:-}" = "`+filepath.Join(home, ".claude-work")+`" ]; then
  echo '{"daily":[{"period":"2026-12-02","totalTokens":2000,"totalCost":4.0}],"totals":{"totalTokens":2000,"totalCost":4.0}}'
else
  echo '{"daily":[{"period":"2026-12-02","totalTokens":1000,"totalCost":1.5}],"totals":{"totalTokens":1000,"totalCost":1.5}}'
fi
`)
	t.Setenv("PATH", binDir+":/bin:/usr/bin")

	cacheDir := CacheDir(stateDir)
	if err := ensureCacheDirs(cacheDir); err != nil {
		t.Fatal(err)
	}

	// Hold refresh.lock until RefreshScope observes contention via onLockBusy,
	// then release immediately without time.Sleep.
	fl, acquired, err := tryLock(filepath.Join(cacheDir, lockFileName))
	if err != nil || !acquired {
		t.Fatalf("tryLock failed: %v %v", acquired, err)
	}
	contended := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-contended
		_ = fl.Unlock()
	}()

	repWork, err := RefreshScope(context.Background(), RefreshScopeOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home,
		Scope: Scope{Kind: ScopeProfile, Profile: "work"}, MaxLockWait: 5 * time.Second,
		onLockBusy: func() { close(contended) },
	})
	wg.Wait()
	if err != nil || repWork.TotalCostUSD != 4.0 {
		t.Fatalf("RefreshScope(work) after lock wait = (%+v, %v)", repWork, err)
	}

	if err := RefreshAllProfiles(context.Background(), RefreshScopeOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, MaxLockWait: 5 * time.Second,
	}); err != nil {
		t.Fatalf("RefreshAllProfiles: %v", err)
	}

	// Drop an orphan profile file on disk; LoadProfileSummaries must NOT return it.
	if err := WriteSnapshot(cacheDir, CachedSnapshot{
		Scope: Scope{Kind: ScopeProfile, Profile: "ghost"}, UpdatedAt: time.Now().UTC(),
		Report: Report{Scope: Scope{Kind: ScopeProfile, Profile: "ghost"}, TotalCostUSD: 999.0},
	}); err != nil {
		t.Fatal(err)
	}

	cfg, err := config.LoadQuiet(cfgDir, "")
	if err != nil {
		t.Fatal(err)
	}
	summaries := LoadProfileSummaries(stateDir, cfg, home)
	if len(summaries) != 2 || summaries[0].Profile != "work" || summaries[0].TotalCostUSD != 4.0 || summaries[1].Profile != "default" || summaries[1].TotalCostUSD != 1.5 {
		t.Fatalf("unexpected LoadProfileSummaries: %+v", summaries)
	}
}

func TestRunBackgroundRefreshLoop_WarmsAndRespectsOff(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	cfgDir := filepath.Join(home, "cfg")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(t.TempDir(), "ran")
	binDir := writeUsageTestStub(t, `#!/bin/sh
echo ran >> `+marker+`
if [ "$1" = "blocks" ]; then
  echo '{"blocks":[]}'
  exit 0
fi
echo '{"daily":[{"period":"2026-12-02","totalTokens":100,"totalCost":0.25}],"totals":{"totalTokens":100,"totalCost":0.25}}'
`)
	t.Setenv("PATH", binDir+":/bin:/usr/bin")

	// 1. Disabled via refresh_interval: off -> zero ccusage invocations.
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nusage:\n  refresh_interval: off\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	RunBackgroundRefreshLoop(context.Background(), BackgroundLoopOptions{
		StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, ActiveProfile: "default", SkipJitter: true,
		onCycle: func(didWork bool) bool {
			if didWork {
				t.Error("expected didWork=false when usage.refresh_interval is off")
			}
			return false
		},
	})
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("RunBackgroundRefreshLoop invoked ccusage when usage.refresh_interval is off")
	}

	// 2. Enabled -> warms all.json and default snapshot, exits cleanly via context cancel.
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\nusage:\n  refresh_interval: 5m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctxOn, cancelOn := context.WithCancel(context.Background())
	defer cancelOn()
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunBackgroundRefreshLoop(ctxOn, BackgroundLoopOptions{
			StateDir: stateDir, ConfigDir: cfgDir, HomeDir: home, ActiveProfile: "default", SkipJitter: true,
			onCycle: func(_ bool) bool {
				cancelOn()
				return true
			},
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunBackgroundRefreshLoop did not exit cleanly after cancel")
	}
	if _, _, okAll := StatSnapshot(CacheDir(stateDir), Scope{Kind: ScopeAll}); !okAll {
		t.Fatal("expected all.json to be warmed by RunBackgroundRefreshLoop")
	}
	if _, _, okDef := StatSnapshot(CacheDir(stateDir), Scope{Kind: ScopeProfile, Profile: "default"}); !okDef {
		t.Fatal("expected default profile snapshot to be warmed by RunBackgroundRefreshLoop")
	}
}
