package fsutil

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStatePathDefaultsToLocalState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	home := t.TempDir()
	got := StatePath(home, "managed.json")
	want := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if got != want {
		t.Fatalf("StatePath = %q, want %q", got, want)
	}
}

func TestStatePathHonorsXDGStateHome(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", xdg)
	got := StatePath(home, "preferences.json")
	want := filepath.Join(xdg, "aide", "preferences.json")
	if got != want {
		t.Fatalf("StatePath = %q, want %q", got, want)
	}
}

func TestStatePathIgnoresRelativeXDGStateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "relative/state")
	got := StatePath(home, "managed.json")
	want := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if got != want {
		t.Fatalf("StatePath = %q, want %q (relative XDG_STATE_HOME must be ignored)", got, want)
	}
}

// A state file already at the old default stays in use when
// XDG_STATE_HOME points elsewhere and holds no file yet, so setting
// the variable never orphans ownership or preferences.
func TestStatePathFallsBackToExistingLegacyFile(t *testing.T) {
	home := t.TempDir()
	legacy := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if err := os.MkdirAll(filepath.Dir(legacy), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	xdg := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", xdg)
	if got := StatePath(home, "managed.json"); got != legacy {
		t.Fatalf("StatePath = %q, want legacy %q", got, legacy)
	}

	// Once the XDG location holds the file, it wins.
	moved := filepath.Join(xdg, "aide", "managed.json")
	if err := os.MkdirAll(filepath.Dir(moved), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := StatePath(home, "managed.json"); got != moved {
		t.Fatalf("StatePath = %q, want %q", got, moved)
	}
}

func TestStateDirHonorsXDGStateHomeWithoutLegacyFallback(t *testing.T) {
	home := t.TempDir()
	// Even when a legacy ~/.local/state/aide exists, StateDir honors XDG_STATE_HOME.
	legacyDir := filepath.Join(home, ".local", "state", "aide")
	if err := os.MkdirAll(legacyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	xdg := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", xdg)

	got := StateDir(home)
	want := filepath.Join(xdg, "aide")
	if got != want {
		t.Fatalf("StateDir = %q, want %q", got, want)
	}

	t.Setenv("XDG_STATE_HOME", "")
	if got := StateDir(home); got != legacyDir {
		t.Fatalf("StateDir (unset XDG) = %q, want %q", got, legacyDir)
	}
}

func TestCacheRootAndDiagnoseDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", "")
	if got, want := CacheRoot(home), filepath.Join(home, ".cache"); got != want {
		t.Fatalf("CacheRoot = %q, want %q", got, want)
	}
	if got, want := DiagnoseDir(home), filepath.Join(home, ".cache", "aide", "diagnose"); got != want {
		t.Fatalf("DiagnoseDir = %q, want %q", got, want)
	}

	t.Setenv("XDG_CACHE_HOME", "relative/cache")
	if got, want := CacheRoot(home), filepath.Join(home, ".cache"); got != want {
		t.Fatalf("CacheRoot (relative XDG) = %q, want %q", got, want)
	}

	xdg := filepath.Join(t.TempDir(), "cache")
	t.Setenv("XDG_CACHE_HOME", xdg)
	if got := CacheRoot(home); got != xdg {
		t.Fatalf("CacheRoot (XDG) = %q, want %q", got, xdg)
	}
	if got, want := DiagnoseDir(home), filepath.Join(xdg, "aide", "diagnose"); got != want {
		t.Fatalf("DiagnoseDir (XDG) = %q, want %q", got, want)
	}
}

func TestStateDirAndPathFailClosedWithoutAbsoluteHome(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	// Plant a legacy state file under CWD to ensure it is never picked up.
	cwdLegacy := filepath.Join(cwd, ".local", "state", "aide", "managed.json")
	if err := os.MkdirAll(filepath.Dir(cwdLegacy), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cwdLegacy, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")

	if got := StateDir(""); got != "" {
		t.Fatalf("StateDir(\"\") with empty HOME/XDG = %q, want \"\"", got)
	}
	if got := StatePath("", "managed.json"); got != "" {
		t.Fatalf("StatePath(\"\", \"managed.json\") with empty HOME/XDG = %q, want \"\"", got)
	}
	if got := CacheRoot(""); got != "" {
		t.Fatalf("CacheRoot(\"\") with empty HOME/XDG = %q, want \"\"", got)
	}
	if got := DiagnoseDir(""); got != "" {
		t.Fatalf("DiagnoseDir(\"\") with empty HOME/XDG = %q, want \"\"", got)
	}

	// Relative HOME/XDG_STATE_HOME/XDG_CACHE_HOME must also fail closed.
	t.Setenv("XDG_STATE_HOME", "relative/state")
	t.Setenv("XDG_CACHE_HOME", "relative/cache")
	if got := StateDir(""); got != "" {
		t.Fatalf("StateDir(\"\") with relative XDG_STATE_HOME = %q, want \"\"", got)
	}
	if got := StatePath("", "managed.json"); got != "" {
		t.Fatalf("StatePath(\"\", \"managed.json\") with relative XDG_STATE_HOME = %q, want \"\"", got)
	}
	if got := StateDir("relative/home"); got != "" {
		t.Fatalf("StateDir(relative) = %q, want \"\"", got)
	}
	if got := CacheRoot("relative/home"); got != "" {
		t.Fatalf("CacheRoot(relative) = %q, want \"\"", got)
	}

	// Absolute XDG_STATE_HOME with empty HOME must succeed without falling back to CWD legacy.
	xdg := filepath.Join(t.TempDir(), "xdg-state")
	t.Setenv("XDG_STATE_HOME", xdg)
	want := filepath.Join(xdg, "aide", "managed.json")
	if got := StatePath("", "managed.json"); got != want {
		t.Fatalf("StatePath(\"\", \"managed.json\") with abs XDG_STATE_HOME = %q, want %q", got, want)
	}
}

func TestStateDirAndCacheRootTrimWhitespaceXDG(t *testing.T) {
	home := t.TempDir()
	xdgState := filepath.Join(t.TempDir(), "state")
	xdgCache := filepath.Join(t.TempDir(), "cache")

	t.Setenv("XDG_STATE_HOME", "  "+xdgState+"/  ")
	t.Setenv("XDG_CACHE_HOME", "  "+xdgCache+"/  ")

	if got, want := StateDir(home), filepath.Join(xdgState, "aide"); got != want {
		t.Fatalf("StateDir() = %q, want %q", got, want)
	}
	if got := CacheRoot(home); got != xdgCache {
		t.Fatalf("CacheRoot() = %q, want %q", got, xdgCache)
	}
}
