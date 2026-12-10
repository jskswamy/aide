package statedir

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathDefaultsToLocalState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "")
	home := t.TempDir()
	got := Path(home, "managed.json")
	want := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

func TestPathHonorsXDGStateHome(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", xdg)
	got := Path(home, "preferences.json")
	want := filepath.Join(xdg, "aide", "preferences.json")
	if got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

func TestPathIgnoresRelativeXDGStateHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", "relative/state")
	got := Path(home, "managed.json")
	want := filepath.Join(home, ".local", "state", "aide", "managed.json")
	if got != want {
		t.Fatalf("Path = %q, want %q (relative XDG_STATE_HOME must be ignored)", got, want)
	}
}

// A state file already at the old default stays in use when
// XDG_STATE_HOME points elsewhere and holds no file yet, so setting
// the variable never orphans ownership or preferences.
func TestPathFallsBackToExistingLegacyFile(t *testing.T) {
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
	if got := Path(home, "managed.json"); got != legacy {
		t.Fatalf("Path = %q, want legacy %q", got, legacy)
	}

	// Once the XDG location holds the file, it wins.
	moved := filepath.Join(xdg, "aide", "managed.json")
	if err := os.MkdirAll(filepath.Dir(moved), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(moved, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Path(home, "managed.json"); got != moved {
		t.Fatalf("Path = %q, want %q", got, moved)
	}
}

func TestDirHonorsXDGStateHomeWithoutLegacyFallback(t *testing.T) {
	home := t.TempDir()
	// Even when a legacy ~/.local/state/aide exists, Dir honors XDG_STATE_HOME.
	legacyDir := filepath.Join(home, ".local", "state", "aide")
	if err := os.MkdirAll(legacyDir, 0o750); err != nil {
		t.Fatal(err)
	}
	xdg := filepath.Join(t.TempDir(), "state")
	t.Setenv("XDG_STATE_HOME", xdg)

	got := Dir(home)
	want := filepath.Join(xdg, "aide")
	if got != want {
		t.Fatalf("Dir = %q, want %q", got, want)
	}

	t.Setenv("XDG_STATE_HOME", "")
	if got := Dir(home); got != legacyDir {
		t.Fatalf("Dir (unset XDG) = %q, want %q", got, legacyDir)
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
