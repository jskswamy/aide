package gateway

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCache_FailsClosedWhenStateDirUnavailable(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	if _, err := CachePath("", "work", "corp"); err == nil {
		t.Fatal("expected CachePath with empty HOME and unset XDG_STATE_HOME to error")
	}
	if _, err := ReadCache("", "work", "corp"); err == nil {
		t.Fatal("expected ReadCache with empty HOME and unset XDG_STATE_HOME to error")
	}
	if err := WriteCache("", &CachedCatalogue{
		SchemaVersion: CurrentCacheSchemaVersion,
		Profile:       "work",
		Gateway:       "corp",
	}); err == nil {
		t.Fatal("expected WriteCache with empty HOME and unset XDG_STATE_HOME to error")
	}
	if err := RemoveCache("", "work", "corp"); err == nil {
		t.Fatal("expected RemoveCache with empty HOME and unset XDG_STATE_HOME to error")
	}

	t.Setenv("XDG_STATE_HOME", "relative/state")
	if _, err := CachePath("", "work", "corp"); err == nil {
		t.Fatal("expected CachePath with relative XDG_STATE_HOME to error")
	}

	if _, err := os.Stat(filepath.Join(cwd, ".local")); !os.IsNotExist(err) {
		t.Fatalf("expected no .local directory created in CWD, stat err = %v", err)
	}
}
