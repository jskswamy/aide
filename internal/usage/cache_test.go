package usage

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"golang.org/x/sys/unix"
)

func TestCache_WriteReadPermissionsFingerprintAndFailurePreservation(t *testing.T) {
	home := t.TempDir()
	stateDir := filepath.Join(home, "state")
	cacheDir := CacheDir(stateDir)

	cfg := &config.Config{
		ProfileSchema: true,
		Contexts: map[string]config.Context{
			"default": {Agent: "claude"},
			"work":    {Agent: "claude", Profile: "work"},
		},
	}
	b := DefaultBackend()
	scope := Scope{Kind: ScopeProfile, Profile: "work"}

	// SnapshotPath uses 16 lowercase hex chars for profile scopes.
	p := SnapshotPath(cacheDir, scope)
	base := filepath.Base(p)
	if !strings.HasPrefix(base, "profile-") || !strings.HasSuffix(base, ".json") || len(strings.TrimSuffix(strings.TrimPrefix(base, "profile-"), ".json")) != 16 {
		t.Fatalf("unexpected profile snapshot filename: %q", base)
	}
	if filepath.Base(SnapshotPath(cacheDir, Scope{Kind: ScopeAll})) != "all.json" {
		t.Fatalf("expected all.json for ScopeAll")
	}

	fp1, err := ConfigFingerprint(b, cfg, scope, home)
	if err != nil || !strings.HasPrefix(fp1, "sha256:") {
		t.Fatalf("ConfigFingerprint = (%q, %v)", fp1, err)
	}

	t1 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if err := WriteSnapshot(cacheDir, CachedSnapshot{
		Scope:             scope,
		ConfigFingerprint: fp1,
		UpdatedAt:         t1,
		LastAttemptAt:     t1,
		Report:            Report{Scope: scope, TotalCostUSD: 12.34, TotalTokens: 9000},
	}); err != nil {
		t.Fatalf("WriteSnapshot: %v", err)
	}

	// Verify 0700 dirs and 0600 snapshot file.
	for _, d := range []string{cacheDir, SnapshotsDir(cacheDir)} {
		info, err := os.Stat(d)
		if err != nil {
			t.Fatalf("Stat(%s): %v", d, err)
		}
		if perm := info.Mode().Perm(); perm != 0o700 {
			t.Errorf("dir %s perm = %04o, want 0700", d, perm)
		}
	}
	snapInfo, err := os.Stat(p)
	if err != nil {
		t.Fatalf("Stat(%s): %v", p, err)
	}
	if perm := snapInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("snapshot perm = %04o, want 0600", perm)
	}

	// ReadSnapshot succeeds on matching fingerprint.
	got, _, err := ReadSnapshot(cacheDir, scope, fp1)
	if err != nil || got == nil || got.Report.TotalCostUSD != 12.34 {
		t.Fatalf("ReadSnapshot = (%+v, %v)", got, err)
	}

	// WriteFailure preserves prior UpdatedAt and Report while updating LastAttemptAt & LastError.
	t2 := t1.Add(5 * time.Minute)
	if err := WriteFailure(cacheDir, scope, fp1, "timeout", t2); err != nil {
		t.Fatalf("WriteFailure: %v", err)
	}
	gotAfterFail, _, err := ReadSnapshot(cacheDir, scope, fp1)
	if err != nil || gotAfterFail == nil {
		t.Fatalf("ReadSnapshot after failure = (%+v, %v)", gotAfterFail, err)
	}
	if !gotAfterFail.UpdatedAt.Equal(t1) || gotAfterFail.Report.TotalCostUSD != 12.34 || gotAfterFail.LastError != "timeout" || !gotAfterFail.LastAttemptAt.Equal(t2) {
		t.Fatalf("WriteFailure did not preserve good snapshot: %+v", gotAfterFail)
	}

	// Changing work's ccusage.json content changes ConfigFingerprint and invalidates cached entry.
	workClaudeDir := filepath.Join(home, ".claude-work")
	if err := os.MkdirAll(workClaudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workClaudeDir, "ccusage.json"), []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	fp2, err := ConfigFingerprint(b, cfg, scope, home)
	if err != nil || fp2 == fp1 {
		t.Fatalf("expected fingerprint change when ccusage.json added: fp1=%q fp2=%q err=%v", fp1, fp2, err)
	}
	if miss, _, err := ReadSnapshot(cacheDir, scope, fp2); err != nil || miss != nil {
		t.Fatalf("expected fingerprint mismatch to return nil, got (%+v, %v)", miss, err)
	}
}

func TestCache_RejectsSymlinksAndPrunesOrphans(t *testing.T) {
	base := t.TempDir()
	realDir := t.TempDir()
	symCache := filepath.Join(base, "usage")
	if err := os.Symlink(realDir, symCache); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := WriteSnapshot(symCache, CachedSnapshot{Scope: Scope{Kind: ScopeAll}}); err == nil {
		t.Fatal("expected WriteSnapshot to reject symlink cache directory")
	}

	// PruneOrphans preserves default (even when absent from cfg.Contexts), activeProfile, and configured profiles,
	// while deleting deleted profile snapshots and stale .fsutil-* / aide-ccusage-*.json temp files.
	cacheDir := CacheDir(t.TempDir())
	if err := ensureCacheDirs(cacheDir); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Scope{
		{Kind: ScopeProfile, Profile: "default"},
		{Kind: ScopeProfile, Profile: "active-prof"},
		{Kind: ScopeProfile, Profile: "kept"},
		{Kind: ScopeProfile, Profile: "deleted"},
	} {
		if err := WriteSnapshot(cacheDir, CachedSnapshot{Scope: s, UpdatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	oldTime := time.Now().Add(-30 * time.Minute)
	staleFsutil := filepath.Join(SnapshotsDir(cacheDir), ".fsutil-stale")
	freshFsutil := filepath.Join(SnapshotsDir(cacheDir), ".fsutil-fresh")
	stalePi := filepath.Join(cacheDir, "aide-ccusage-stale.json")
	for _, p := range []string{staleFsutil, freshFsutil, stalePi} {
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.Chtimes(staleFsutil, oldTime, oldTime)
	_ = os.Chtimes(stalePi, oldTime, oldTime)

	// LegacyMonolithic-like config with NO "default" key in Contexts.
	cfg := &config.Config{Contexts: map[string]config.Context{"kept": {Agent: "claude"}}}
	PruneOrphans(cacheDir, cfg, "active-prof", time.Now())

	for _, mustExist := range []string{
		SnapshotPath(cacheDir, Scope{Kind: ScopeProfile, Profile: "default"}),
		SnapshotPath(cacheDir, Scope{Kind: ScopeProfile, Profile: "active-prof"}),
		SnapshotPath(cacheDir, Scope{Kind: ScopeProfile, Profile: "kept"}),
		freshFsutil,
	} {
		if _, err := os.Stat(mustExist); err != nil {
			t.Errorf("expected %q to be preserved, err=%v", mustExist, err)
		}
	}
	for _, mustRemove := range []string{
		SnapshotPath(cacheDir, Scope{Kind: ScopeProfile, Profile: "deleted"}),
		staleFsutil,
		stalePi,
	} {
		if _, err := os.Stat(mustRemove); !os.IsNotExist(err) {
			t.Errorf("expected %q to be pruned, stat err=%v", mustRemove, err)
		}
	}
}

func TestLock_OCloexecAndReadOnlyInFlightProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix flock test")
	}
	cacheDir := CacheDir(t.TempDir())
	// Read-only probe on absent dir returns false and does NOT create cacheDir.
	if IsRefreshInFlight(cacheDir) {
		t.Fatal("expected IsRefreshInFlight=false on nonexistent cacheDir")
	}
	if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
		t.Fatal("IsRefreshInFlight must not create cacheDir")
	}

	if err := ensureCacheDirs(cacheDir); err != nil {
		t.Fatal(err)
	}
	lockPath := filepath.Join(cacheDir, lockFileName)
	fl, acquired, err := tryLock(lockPath)
	if err != nil || !acquired {
		t.Fatalf("tryLock = (%v, %v, %v)", fl, acquired, err)
	}
	// Verify FD_CLOEXEC is set on the lock descriptor.
	flags, err := unix.FcntlInt(uintptr(fl.fd), unix.F_GETFD, 0)
	if err != nil {
		t.Fatalf("FcntlInt(F_GETFD): %v", err)
	}
	if flags&unix.FD_CLOEXEC == 0 {
		t.Errorf("refresh.lock FD missing FD_CLOEXEC (flags=%#x)", flags)
	}
	// Second non-blocking tryLock fails and IsRefreshInFlight reports true.
	if fl2, ok2, err2 := tryLock(lockPath); err2 != nil || ok2 || fl2 != nil {
		t.Fatalf("expected second tryLock to contend, got (%v, %v, %v)", fl2, ok2, err2)
	}
	if !IsRefreshInFlight(cacheDir) {
		t.Fatal("expected IsRefreshInFlight=true while lock is held")
	}
	if err := fl.Unlock(); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if IsRefreshInFlight(cacheDir) {
		t.Fatal("expected IsRefreshInFlight=false after Unlock")
	}
}
