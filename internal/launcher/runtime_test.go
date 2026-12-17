package launcher

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/session"
)

func TestNewRuntimeDir_Creates(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}
	defer rd.Cleanup() //nolint:errcheck // cleanup is best-effort in tests

	info, err := os.Stat(rd.Path())
	if err != nil {
		t.Fatalf("stat runtime dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("runtime dir is not a directory")
	}
	perm := info.Mode().Perm()
	if perm != 0700 {
		t.Errorf("expected mode 0700, got %04o", perm)
	}
}

func TestNewRuntimeDir_UsesXDGRuntimeDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}
	defer rd.Cleanup() //nolint:errcheck // cleanup is best-effort in tests

	expected := filepath.Join(base, fmt.Sprintf("aide-%d", os.Getpid()))
	if rd.Path() != expected {
		t.Errorf("expected path %s, got %s", expected, rd.Path())
	}
}

func TestNewRuntimeDir_FallsBackToTempDir(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}
	defer rd.Cleanup() //nolint:errcheck // cleanup is best-effort in tests

	// Should be under os.TempDir()
	tmpDir := os.TempDir()
	if !strings.HasPrefix(rd.Path(), tmpDir) {
		t.Errorf("expected path under %s, got %s", tmpDir, rd.Path())
	}
}

func TestRuntimeDir_PathContainsPID(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}
	defer rd.Cleanup() //nolint:errcheck // cleanup is best-effort in tests

	pidStr := fmt.Sprintf("aide-%d", os.Getpid())
	if !contains(rd.Path(), pidStr) {
		t.Errorf("path %s does not contain PID segment %s", rd.Path(), pidStr)
	}
}

func TestRuntimeDir_Cleanup(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}

	// Write a file into the runtime dir
	testFile := filepath.Join(rd.Path(), "test.txt")
	if err := os.WriteFile(testFile, []byte("hello"), 0600); err != nil {
		t.Fatalf("write test file: %v", err)
	}

	if err := rd.Cleanup(); err != nil {
		t.Fatalf("Cleanup() error: %v", err)
	}

	if _, err := os.Stat(rd.Path()); !os.IsNotExist(err) {
		t.Errorf("expected directory to be removed, but it still exists")
	}
}

func TestRuntimeDir_CleanupIdempotent(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}

	if err := rd.Cleanup(); err != nil {
		t.Fatalf("first Cleanup() error: %v", err)
	}

	// Second call should not error
	if err := rd.Cleanup(); err != nil {
		t.Fatalf("second Cleanup() error: %v", err)
	}
}

func TestCleanStale_RemovesOrphanedDirs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	// Create a directory for a PID that almost certainly doesn't exist
	staleDir := filepath.Join(base, "aide-99999999")
	if err := os.MkdirAll(staleDir, 0700); err != nil {
		t.Fatalf("create stale dir: %v", err)
	}

	if err := CleanStale(); err != nil {
		t.Fatalf("CleanStale() error: %v", err)
	}

	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("expected stale dir to be removed, but it still exists")
	}
}

func TestCleanStale_PreservesLiveDirs(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	// Create a directory for the current process (which is alive)
	liveDir := filepath.Join(base, fmt.Sprintf("aide-%d", os.Getpid()))
	if err := os.MkdirAll(liveDir, 0700); err != nil {
		t.Fatalf("create live dir: %v", err)
	}

	if err := CleanStale(); err != nil {
		t.Fatalf("CleanStale() error: %v", err)
	}

	if _, err := os.Stat(liveDir); os.IsNotExist(err) {
		t.Errorf("expected live dir to be preserved, but it was removed")
	}
}

func TestCleanStale_PrunesExpiredSessions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	store := session.NewStore(session.DefaultSessionsDir(home))
	oldTime := time.Now().UTC().Add(-35 * 24 * time.Hour)
	expired, err := session.NewState(oldTime)
	if err != nil {
		t.Fatal(err)
	}
	expired.CWD = "/repo"
	expired.ProjectRoot = "/repo"
	expired.Harness = "claude"
	if err := store.Save(expired); err != nil {
		t.Fatal(err)
	}

	fresh, err := session.NewState(time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	fresh.CWD = "/repo"
	fresh.ProjectRoot = "/repo"
	fresh.Harness = "claude"
	if err := store.Save(fresh); err != nil {
		t.Fatal(err)
	}

	if err := CleanStale(); err != nil {
		t.Fatalf("CleanStale() error: %v", err)
	}

	if _, err := store.Load(expired.AideSessionID); !os.IsNotExist(err) {
		t.Errorf("expired session still exists: %v", err)
	}
	if _, err := store.Load(fresh.AideSessionID); err != nil {
		t.Errorf("fresh session missing: %v", err)
	}
}

func TestNewRuntimeDir_ReplacesExisting(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)

	// Pre-create the directory with a file
	existingDir := filepath.Join(base, fmt.Sprintf("aide-%d", os.Getpid()))
	if err := os.MkdirAll(existingDir, 0700); err != nil {
		t.Fatalf("create existing dir: %v", err)
	}
	oldFile := filepath.Join(existingDir, "old.txt")
	if err := os.WriteFile(oldFile, []byte("stale"), 0600); err != nil {
		t.Fatalf("write old file: %v", err)
	}

	rd, err := NewRuntimeDir()
	if err != nil {
		t.Fatalf("NewRuntimeDir() error: %v", err)
	}
	defer rd.Cleanup() //nolint:errcheck // cleanup is best-effort in tests

	// Old file should be gone
	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Errorf("expected old file to be removed after NewRuntimeDir replaced existing dir")
	}

	// New dir should exist
	info, err := os.Stat(rd.Path())
	if err != nil {
		t.Fatalf("stat new dir: %v", err)
	}
	if !info.IsDir() {
		t.Fatal("new dir is not a directory")
	}
}

func TestSandboxProfileDir_CreateCleanStaleAndEnsure(t *testing.T) {
	home := t.TempDir()
	stateHome := filepath.Join(home, "state")
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	sbDir, err := NewSandboxProfileDir(home)
	if err != nil {
		t.Fatalf("NewSandboxProfileDir() error: %v", err)
	}
	defer sbDir.Cleanup() //nolint:errcheck // best-effort test cleanup

	wantBase := filepath.Join(stateHome, "aide", "runtime")
	if !strings.HasPrefix(sbDir.Path(), wantBase) {
		t.Fatalf("sbDir.Path() = %q, want prefix %q", sbDir.Path(), wantBase)
	}

	// Create an orphaned dead-PID dir alongside live sbDir and verify CleanStale reaps only the dead one.
	deadDir := filepath.Join(wantBase, "aide-999999")
	if err := os.MkdirAll(deadDir, 0o700); err != nil {
		t.Fatalf("mkdir deadDir: %v", err)
	}
	if err := CleanStale(); err != nil {
		t.Fatalf("CleanStale() error: %v", err)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Fatalf("expected dead sandbox profile dir to be removed, stat err = %v", err)
	}
	if _, err := os.Stat(sbDir.Path()); err != nil {
		t.Fatalf("expected live sandbox profile dir to remain, stat err = %v", err)
	}

	// Delete sbDir externally and verify Ensure() recreates it with mode 0700.
	if err := os.RemoveAll(sbDir.Path()); err != nil {
		t.Fatalf("remove sbDir: %v", err)
	}
	if err := sbDir.Ensure(); err != nil {
		t.Fatalf("Ensure() after external deletion failed: %v", err)
	}
	info, err := os.Stat(sbDir.Path())
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Fatalf("recreated sbDir info=%v err=%v", info, err)
	}

	// Plant a symlink at a target path and verify EnsureRuntimeDir refuses it.
	target := t.TempDir()
	linkPath := filepath.Join(t.TempDir(), "aide-link")
	if err := os.Symlink(target, linkPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if err := EnsureRuntimeDir(linkPath); err == nil {
		t.Fatal("expected EnsureRuntimeDir to refuse symlink path")
	}
}

func TestSandboxProfileBaseDir_FallsBackToTempDirWithoutHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	if got, want := SandboxProfileBaseDir(""), os.TempDir(); got != want {
		t.Fatalf("SandboxProfileBaseDir(\"\") = %q, want %q", got, want)
	}
	t.Setenv("XDG_STATE_HOME", "relative/state")
	if got, want := SandboxProfileBaseDir(""), os.TempDir(); got != want {
		t.Fatalf("SandboxProfileBaseDir(\"\") with relative XDG = %q, want %q", got, want)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && searchString(s, substr)
}

func searchString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
