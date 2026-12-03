package usage

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

// CacheState describes the freshness of a cached usage snapshot.
type CacheState int

const (
	// CacheFresh indicates a valid snapshot (!UpdatedAt.IsZero()) within TTL (or interval == 0).
	CacheFresh CacheState = iota
	// CacheStale indicates a valid snapshot (!UpdatedAt.IsZero()) older than RefreshInterval.
	CacheStale
	// CacheMiss indicates no valid snapshot exists (missing, fingerprint mismatch, or failure-only).
	CacheMiss
	// CacheUnavailable indicates ccusage is missing on PATH.
	CacheUnavailable
)

const (
	// AutoRetryCooldown is the minimum wait before automatically retrying a
	// failed background refresh without an explicit user force-refresh.
	AutoRetryCooldown  = 30 * time.Second
	autoRetryCooldown  = AutoRetryCooldown
	disabledLoopSleep  = 5 * time.Minute
	maxStartupJitterMS = 2000
	baseStartupJitter  = time.Second
)

// CacheResult is returned by LoadCachedOrRefresh and consumed by all UI surfaces.
type CacheResult struct {
	State           CacheState
	Snapshot        *CachedSnapshot
	Refreshing      bool
	SnapshotModTime time.Time
	SnapshotSize    int64
}

// SpawnOptions configures a detached one-shot `aide usage --refresh-cache` worker.
type SpawnOptions struct {
	ConfigDir    string
	StateDir     string
	HomeDir      string
	Scope        Scope
	AllProfiles  bool
	ForceRefresh bool
}

// BackgroundSpawner launches a detached one-shot refresh worker.
type BackgroundSpawner func(opts SpawnOptions) error

// LoadUsageFunc is the shared callback signature for usageview, dashboard, and modal.
type LoadUsageFunc func(ctx context.Context, scope Scope, forceRefresh bool) CacheResult

// ProfileSummary holds one configured profile's cached spend summary for Breakdown -> By Profile.
type ProfileSummary struct {
	Profile       string
	State         CacheState
	UpdatedAt     time.Time
	LastAttemptAt time.Time
	TotalCostUSD  float64
	TotalTokens   int64
	LastError     string
}

// LoadOptions configures LoadCachedOrRefresh.
type LoadOptions struct {
	StateDir        string
	ConfigDir       string
	HomeDir         string
	Config          *config.Config
	Scope           Scope
	ForceRefresh    bool
	RefreshInterval time.Duration
	Spawner         BackgroundSpawner
	Now             func() time.Time
	Backend         *Backend
}

// LoadCachedOrRefresh reads the cached snapshot for opts.Scope immediately
// (<5ms) and optionally triggers opts.Spawner when stale, missing, or forced.
// When StateDir is empty or unwritable, falls back to an in-process
// FetchLiveReport.
func LoadCachedOrRefresh(ctx context.Context, opts LoadOptions) CacheResult {
	if ctx == nil {
		ctx = context.Background()
	}
	b := DefaultBackend()
	if opts.Backend != nil {
		b = *opts.Backend
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()
	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	scope := normalizeScope(opts.Scope)

	cfg := opts.Config
	if cfg == nil && opts.ConfigDir != "" {
		cfg, _ = config.LoadQuiet(opts.ConfigDir, "")
	}

	cacheDir := CacheDir(opts.StateDir)
	cacheWritable := cacheDir != "" && ensureCacheDirs(cacheDir) == nil

	if !cacheWritable {
		return loadInProcessFallback(ctx, b, cfg, opts.ConfigDir, homeDir, scope, now)
	}

	fp, fpErr := ConfigFingerprint(b, cfg, scope, homeDir)
	var (
		snap *CachedSnapshot
		info os.FileInfo
	)
	if fpErr == nil {
		snap, info, _ = ReadSnapshot(cacheDir, scope, fp)
	}

	var state CacheState
	switch {
	case snap == nil || snap.UpdatedAt.IsZero():
		state = CacheMiss
	case opts.RefreshInterval > 0 && now.Sub(snap.UpdatedAt) > opts.RefreshInterval:
		state = CacheStale
	default:
		state = CacheFresh
	}

	res := CacheResult{
		State:    state,
		Snapshot: snap,
	}
	if info != nil {
		res.SnapshotModTime = info.ModTime()
		res.SnapshotSize = info.Size()
	}

	wantsRefresh := opts.ForceRefresh ||
		(opts.RefreshInterval > 0 && (state == CacheMiss || state == CacheStale))

	if wantsRefresh {
		if _, lookErr := exec.LookPath(b.Binary); lookErr != nil && errors.Is(lookErr, exec.ErrNotFound) {
			if state == CacheStale && !opts.ForceRefresh && snap != nil {
				cp := *snap
				cp.Report.Warnings = append(slices.Clone(cp.Report.Warnings), b.InstallHint)
				res.Snapshot = &cp
				return res
			}
			return CacheResult{
				State: CacheUnavailable,
				Snapshot: &CachedSnapshot{
					SchemaVersion: CacheSchemaVersion,
					Scope:         scope,
					Report:        Report{Scope: scope, Unavailable: b.InstallHint},
				},
			}
		}
	}

	inFlight := IsRefreshInFlight(cacheDir)
	cooldownOK := snap == nil || snap.LastAttemptAt.IsZero() || now.Sub(snap.LastAttemptAt) >= autoRetryCooldown
	shouldSpawn := opts.ForceRefresh || (opts.RefreshInterval > 0 && (state == CacheMiss || state == CacheStale) && cooldownOK)

	if shouldSpawn {
		spawner := opts.Spawner
		if spawner == nil {
			spawner = DefaultBackgroundSpawner
		}
		if err := spawner(SpawnOptions{
			ConfigDir:    opts.ConfigDir,
			StateDir:     opts.StateDir,
			HomeDir:      homeDir,
			Scope:        scope,
			ForceRefresh: opts.ForceRefresh,
		}); err == nil {
			res.Refreshing = true
			return res
		}
	}

	if inFlight && (state != CacheFresh || opts.ForceRefresh) {
		res.Refreshing = true
	}
	return res
}

func loadInProcessFallback(ctx context.Context, b Backend, cfg *config.Config, configDir, homeDir string, scope Scope, now time.Time) CacheResult {
	rep, err := FetchLiveReport(ctx, FetchOptions{
		ConfigDir: configDir,
		HomeDir:   homeDir,
		Config:    cfg,
		Scope:     scope,
		Backend:   &b,
	})
	if rep.Unavailable != "" {
		return CacheResult{
			State: CacheUnavailable,
			Snapshot: &CachedSnapshot{
				SchemaVersion: CacheSchemaVersion,
				Scope:         scope,
				Report:        rep,
			},
		}
	}
	if err != nil {
		return CacheResult{
			State: CacheMiss,
			Snapshot: &CachedSnapshot{
				SchemaVersion: CacheSchemaVersion,
				Scope:         scope,
				LastAttemptAt: now,
				LastError:     err.Error(),
				Report:        Report{Scope: scope},
			},
		}
	}
	return CacheResult{
		State: CacheFresh,
		Snapshot: &CachedSnapshot{
			SchemaVersion: CacheSchemaVersion,
			Scope:         scope,
			UpdatedAt:     now,
			LastAttemptAt: now,
			Report:        rep,
		},
	}
}

// LoadProfileSummaries reads valid cached snapshots for every configured profile
// in cfg.Contexts (never globbing snapshots/ directly), sorted by TotalCostUSD
// descending then profile name ascending.
func LoadProfileSummaries(stateDir string, cfg *config.Config, homeDir string) []ProfileSummary {
	return LoadProfileSummariesAt(stateDir, cfg, homeDir, time.Now())
}

// LoadProfileSummariesAt is LoadProfileSummaries evaluated at a caller-supplied timestamp.
func LoadProfileSummariesAt(stateDir string, cfg *config.Config, homeDir string, now time.Time) []ProfileSummary {
	if cfg == nil {
		return nil
	}
	names := slices.Sorted(maps.Keys(cfg.Contexts))
	if len(names) == 0 && len(cfg.Agents) == 0 {
		names = []string{config.DefaultProfileName}
	}
	if len(names) == 0 {
		return nil
	}
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	b := DefaultBackend()
	cacheDir := CacheDir(stateDir)
	interval, enabled := cfg.UsageRefreshInterval()

	out := make([]ProfileSummary, 0, len(names))
	for _, name := range names {
		scope := Scope{Kind: ScopeProfile, Profile: name}
		ps := ProfileSummary{Profile: name, State: CacheMiss}
		if cacheDir != "" {
			if fp, err := ConfigFingerprint(b, cfg, scope, homeDir); err == nil {
				if snap, _, _ := ReadSnapshot(cacheDir, scope, fp); snap != nil {
					ps.LastError = snap.LastError
					ps.LastAttemptAt = snap.LastAttemptAt
					if !snap.UpdatedAt.IsZero() {
						ps.UpdatedAt = snap.UpdatedAt
						ps.TotalCostUSD = snap.Report.TotalCostUSD
						ps.TotalTokens = snap.Report.TotalTokens
						if enabled && interval > 0 && now.Sub(snap.UpdatedAt) > interval {
							ps.State = CacheStale
						} else {
							ps.State = CacheFresh
						}
					}
				}
			}
		}
		out = append(out, ps)
	}
	slices.SortFunc(out, func(a, b ProfileSummary) int {
		if a.TotalCostUSD != b.TotalCostUSD {
			if a.TotalCostUSD > b.TotalCostUSD {
				return -1
			}
			return 1
		}
		if a.Profile < b.Profile {
			return -1
		}
		if a.Profile > b.Profile {
			return 1
		}
		return 0
	})
	return out
}

// RefreshScopeOptions configures RefreshScope and RefreshAllProfiles.
type RefreshScopeOptions struct {
	StateDir     string
	ConfigDir    string
	HomeDir      string
	Config       *config.Config
	Scope        Scope
	ForceRefresh bool
	MaxLockWait  time.Duration
	Now          func() time.Time
	Backend      *Backend
	onLockBusy   func()
}

// RefreshScope acquires refresh.lock (waiting up to 45s by default),
// double-checks target scope freshness, fetches live usage data if needed,
// persists the snapshot (or WriteFailure on transient error), and unlocks.
// Used by both `aide usage --refresh-cache` and non-TTY `aide usage --refresh`.
func RefreshScope(ctx context.Context, opts RefreshScopeOptions) (Report, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	b := DefaultBackend()
	if opts.Backend != nil {
		b = *opts.Backend
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	scope := normalizeScope(opts.Scope)

	if _, err := exec.LookPath(b.Binary); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return Report{Scope: scope, Unavailable: b.InstallHint}, nil
		}
		return Report{Scope: scope}, fmt.Errorf("looking up %s: %w", b.Binary, err)
	}

	cfg := opts.Config
	if cfg == nil && opts.ConfigDir != "" {
		var err error
		cfg, err = config.LoadQuiet(opts.ConfigDir, "")
		if err != nil {
			return Report{Scope: scope}, err
		}
	}
	interval, enabled := cfg.UsageRefreshInterval()
	if !enabled {
		interval = 0
	}

	cacheDir := CacheDir(opts.StateDir)
	if err := ensureCacheDirs(cacheDir); err != nil {
		return Report{Scope: scope}, err
	}

	fp, err := ConfigFingerprint(b, cfg, scope, homeDir)
	if err != nil {
		return Report{Scope: scope}, err
	}

	reqStart := nowFn().UTC()
	fl, err := acquireLockWithWait(ctx, filepath.Join(cacheDir, lockFileName), opts.MaxLockWait, opts.onLockBusy)
	if err != nil {
		return Report{Scope: scope}, err
	}
	defer func() { _ = fl.Unlock() }()

	// Double-checked freshness after acquiring lock.
	if existing, _, _ := ReadSnapshot(cacheDir, scope, fp); existing != nil && !existing.UpdatedAt.IsZero() {
		now := nowFn().UTC()
		if opts.ForceRefresh {
			if !existing.UpdatedAt.Before(reqStart) {
				return existing.Report, nil
			}
		} else if interval == 0 || now.Sub(existing.UpdatedAt) < interval {
			return existing.Report, nil
		}
	}

	rep, fetchErr := FetchLiveReport(ctx, FetchOptions{
		ConfigDir: opts.ConfigDir,
		HomeDir:   homeDir,
		CacheDir:  cacheDir,
		Config:    cfg,
		Scope:     scope,
		Backend:   &b,
	})
	now := nowFn().UTC()
	if rep.Unavailable != "" {
		// Never overwrite valid snapshots with missing-binary Unavailable.
		return rep, nil
	}
	if fetchErr != nil {
		_ = WriteFailure(cacheDir, scope, fp, fetchErr.Error(), now)
		return rep, fetchErr
	}

	if wErr := WriteSnapshot(cacheDir, CachedSnapshot{
		SchemaVersion:     CacheSchemaVersion,
		Scope:             scope,
		ConfigFingerprint: fp,
		UpdatedAt:         now,
		LastAttemptAt:     now,
		Report:            rep,
	}); wErr != nil {
		return rep, wErr
	}
	return rep, nil
}

// RefreshAllProfiles refreshes every configured profile (and optionally
// ScopeAll if opts.ForceRefresh is set) sequentially, acquiring/releasing
// refresh.lock per scope.
func RefreshAllProfiles(ctx context.Context, opts RefreshScopeOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := opts.Config
	if cfg == nil && opts.ConfigDir != "" {
		var err error
		cfg, err = config.LoadQuiet(opts.ConfigDir, "")
		if err != nil {
			return err
		}
	}
	if cfg == nil {
		return nil
	}
	names := slices.Sorted(maps.Keys(cfg.Contexts))
	if len(names) == 0 && len(cfg.Agents) == 0 {
		names = []string{config.DefaultProfileName}
	}
	var firstErr error
	for _, name := range names {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		sub := opts
		sub.Config = cfg
		sub.Scope = Scope{Kind: ScopeProfile, Profile: name}
		if _, err := RefreshScope(ctx, sub); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// BackgroundLoopOptions configures RunBackgroundRefreshLoop inside sessionhost.
type BackgroundLoopOptions struct {
	StateDir      string
	ConfigDir     string
	HomeDir       string
	ActiveProfile string
	PID           int
	SkipJitter    bool
	Now           func() time.Time
	Backend       *Backend
	onCycle       func(didWork bool) bool
}

// RunBackgroundRefreshLoop runs inside a foreground sessionhost to keep the
// usage cache warm without a persistent daemon. It acquires and releases
// refresh.lock per scope (non-blocking) so UI workers never wait behind a
// multi-profile sweep.
func RunBackgroundRefreshLoop(ctx context.Context, opts BackgroundLoopOptions) {
	if ctx == nil || opts.StateDir == "" {
		return
	}
	b := DefaultBackend()
	if opts.Backend != nil {
		b = *opts.Backend
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	homeDir := opts.HomeDir
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	pid := opts.PID
	if pid <= 0 {
		pid = os.Getpid()
	}

	if !opts.SkipJitter {
		jitter := baseStartupJitter + time.Duration(pid%maxStartupJitterMS)*time.Millisecond
		if !sleepCtx(ctx, jitter) {
			return
		}
	}

	cacheDir := CacheDir(opts.StateDir)
	for {
		if ctx.Err() != nil {
			return
		}
		cfg, cfgErr := config.LoadQuiet(opts.ConfigDir, "")
		if cfgErr != nil {
			if !sleepCtx(ctx, config.DefaultUsageRefreshInterval) {
				return
			}
			continue
		}
		interval, enabled := cfg.UsageRefreshInterval()
		if !enabled || interval <= 0 {
			if opts.onCycle != nil && !opts.onCycle(false) {
				return
			}
			if !sleepCtx(ctx, disabledLoopSleep) {
				return
			}
			continue
		}
		tickSleep := interval + time.Duration(pid%maxStartupJitterMS)*time.Millisecond

		if _, lookErr := exec.LookPath(b.Binary); lookErr != nil {
			if !sleepCtx(ctx, tickSleep) {
				return
			}
			continue
		}
		if err := ensureCacheDirs(cacheDir); err != nil {
			if !sleepCtx(ctx, tickSleep) {
				return
			}
			continue
		}

		scopes := targetLoopScopes(cacheDir, cfg, opts.ActiveProfile)
		didWork := false
		for _, scope := range scopes {
			if ctx.Err() != nil {
				return
			}
			fp, fpErr := ConfigFingerprint(b, cfg, scope, homeDir)
			if fpErr != nil {
				continue
			}
			if snap, _, _ := ReadSnapshot(cacheDir, scope, fp); snap != nil && !snap.UpdatedAt.IsZero() && nowFn().UTC().Sub(snap.UpdatedAt) < interval {
				continue
			}

			fl, acquired, lockErr := tryLock(filepath.Join(cacheDir, lockFileName))
			if lockErr != nil || !acquired {
				// Another host or one-shot worker is actively refreshing; yield this tick.
				break
			}
			// Re-check freshness under lock.
			var stopSweep bool
			if snap, _, _ := ReadSnapshot(cacheDir, scope, fp); snap == nil || snap.UpdatedAt.IsZero() || nowFn().UTC().Sub(snap.UpdatedAt) >= interval {
				rep, fetchErr := FetchLiveReport(ctx, FetchOptions{
					ConfigDir: opts.ConfigDir,
					HomeDir:   homeDir,
					CacheDir:  cacheDir,
					Config:    cfg,
					Scope:     scope,
					Backend:   &b,
				})
				now := nowFn().UTC()
				switch {
				case rep.Unavailable != "":
					stopSweep = true
				case fetchErr != nil:
					_ = WriteFailure(cacheDir, scope, fp, fetchErr.Error(), now)
					didWork = true
				default:
					_ = WriteSnapshot(cacheDir, CachedSnapshot{
						SchemaVersion:     CacheSchemaVersion,
						Scope:             scope,
						ConfigFingerprint: fp,
						UpdatedAt:         now,
						LastAttemptAt:     now,
						Report:            rep,
					})
					didWork = true
				}
			}
			_ = fl.Unlock()
			if stopSweep {
				break
			}
		}

		if didWork && ctx.Err() == nil {
			if fl, acquired, err := tryLock(filepath.Join(cacheDir, lockFileName)); err == nil && acquired {
				PruneOrphans(cacheDir, cfg, opts.ActiveProfile, nowFn())
				_ = fl.Unlock()
			}
		}

		if opts.onCycle != nil && !opts.onCycle(didWork) {
			return
		}

		if !sleepCtx(ctx, tickSleep) {
			return
		}
	}
}

func targetLoopScopes(cacheDir string, cfg *config.Config, activeProfile string) []Scope {
	seen := map[string]bool{}
	var out []Scope
	add := func(s Scope) {
		s = normalizeScope(s)
		k := s.Key()
		if !seen[k] {
			seen[k] = true
			out = append(out, s)
		}
	}
	add(Scope{Kind: ScopeAll})
	if activeProfile != "" {
		add(Scope{Kind: ScopeProfile, Profile: activeProfile})
	} else {
		add(Scope{Kind: ScopeProfile, Profile: config.DefaultProfileName})
	}
	if cfg != nil {
		for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
			s := Scope{Kind: ScopeProfile, Profile: name}
			if _, err := os.Stat(SnapshotPath(cacheDir, s)); err == nil {
				add(s)
			}
		}
	}
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// DefaultBackgroundSpawner launches a detached one-shot `aide usage --refresh-cache`
// worker and reaps it asynchronously in the parent to prevent zombie processes.
func DefaultBackgroundSpawner(opts SpawnOptions) error {
	bin, err := resolveAideBinary()
	if err != nil {
		return err
	}
	args := []string{"usage", "--refresh-cache"}
	if opts.ConfigDir != "" {
		args = append(args, "--config-dir", opts.ConfigDir)
	}
	if opts.StateDir != "" {
		args = append(args, "--state-dir", opts.StateDir)
	}
	switch {
	case opts.AllProfiles:
		args = append(args, "--all-profiles")
	case opts.Scope.Kind == ScopeAll:
		args = append(args, "--all")
	default:
		prof := opts.Scope.Profile
		if prof == "" {
			prof = config.DefaultProfileName
		}
		args = append(args, "--profile", prof)
	}
	if opts.ForceRefresh {
		args = append(args, "--force-refresh")
	}

	cmdDir, _ := resolveNeutralDirs(CacheDir(opts.StateDir))
	cmd := exec.Command(bin, args...) // #nosec G204 -- self-invoking resolved aide binary
	cmd.Dir = cmdDir
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	configureDetached(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func resolveAideBinary() (string, error) {
	if exe, err := os.Executable(); err == nil && exe != "" {
		if info, statErr := os.Stat(exe); statErr == nil && !info.IsDir() {
			return exe, nil
		}
	}
	return exec.LookPath("aide")
}
