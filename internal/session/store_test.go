package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultSessionsDir_NoLegacyFallback(t *testing.T) {
	home := t.TempDir()
	// Create legacy ~/.local/state/aide/sessions to verify XDG_STATE_HOME still wins.
	legacy := filepath.Join(home, ".local", "state", "aide", "sessions")
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	customXDG := t.TempDir()
	t.Setenv("XDG_STATE_HOME", customXDG)

	got := DefaultSessionsDir(home)
	want := filepath.Join(customXDG, "aide", "sessions")
	if got != want {
		t.Errorf("DefaultSessionsDir = %q, want %q", got, want)
	}

	t.Setenv("XDG_STATE_HOME", "")
	gotDefault := DefaultSessionsDir(home)
	if gotDefault != legacy {
		t.Errorf("DefaultSessionsDir(empty XDG) = %q, want %q", gotDefault, legacy)
	}
}

func TestDefaultSessionsDirAndStore_FailClosedWithoutHome(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	if got := DefaultSessionsDir(""); got != "" {
		t.Fatalf("DefaultSessionsDir(\"\") = %q, want \"\"", got)
	}
	if _, err := DefaultStore(); err == nil {
		t.Fatal("DefaultStore() with empty HOME and unset XDG_STATE_HOME succeeded, want error")
	}

	t.Setenv("XDG_STATE_HOME", "relative/state")
	if got := DefaultSessionsDir(""); got != "" {
		t.Fatalf("DefaultSessionsDir(\"\") with relative XDG = %q, want \"\"", got)
	}
	if _, err := DefaultStore(); err == nil {
		t.Fatal("DefaultStore() with relative XDG_STATE_HOME succeeded, want error")
	}
	if _, err := os.Stat(filepath.Join(cwd, ".local")); !os.IsNotExist(err) {
		t.Fatalf("expected no .local directory created in CWD, stat err = %v", err)
	}
}

func TestStoreSaveLoadPermissionsAndValidation(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	// Pre-create with overly permissive 0755 to verify Save tightens to 0700.
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := NewStore(dir)
	st := validTestState(t)

	p, err := store.Path(st.AideSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := store.Save(st); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("dir perm = %04o, want 0700", perm)
	}
	fileInfo, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("file perm = %04o, want 0600", perm)
	}

	loaded, err := store.Load(st.AideSessionID)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if loaded.AideSessionID != st.AideSessionID || loaded.Harness != "claude" {
		t.Errorf("loaded = %+v", loaded)
	}

	if err := store.Delete(st.AideSessionID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if _, err := store.Load(st.AideSessionID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Load after Delete = %v, want os.ErrNotExist", err)
	}
}

func TestValidateSessionID_RejectsUnsafeInputs(t *testing.T) {
	bad := []string{
		"",
		"../evil",
		"a/b",
		"550E8400-E29B-41D4-A716-446655440000", // uppercase
		"urn:uuid:550e8400-e29b-41d4-a716-446655440000",
		"{550e8400-e29b-41d4-a716-446655440000}",
		"550e8400e29b41d4a716446655440000",
		"latest",
	}
	store := NewStore(t.TempDir())
	for _, id := range bad {
		if err := ValidateSessionID(id); !errors.Is(err, ErrInvalidSessionID) {
			t.Errorf("ValidateSessionID(%q) = %v, want ErrInvalidSessionID", id, err)
		}
		if _, err := store.Load(id); !errors.Is(err, ErrInvalidSessionID) {
			t.Errorf("Load(%q) = %v, want ErrInvalidSessionID", id, err)
		}
		if err := store.Delete(id); !errors.Is(err, ErrInvalidSessionID) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidSessionID", id, err)
		}
	}
}

func TestStoreListAndPrune(t *testing.T) {
	store := NewStore(t.TempDir())
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	// 1. Old (>30d) session is pruned, unless in keepIDs.
	expired := State{
		Version:       CurrentVersion,
		AideSessionID: "00000000-0000-4000-8000-000000000001",
		CreatedAt:     now.Add(-31 * 24 * time.Hour),
		UpdatedAt:     now.Add(-31 * 24 * time.Hour),
		CWD:           "/proj/a",
		ProjectRoot:   "/proj/a",
		Harness:       "claude",
	}
	keptExpired := State{
		Version:       CurrentVersion,
		AideSessionID: "00000000-0000-4000-8000-000000000002",
		CreatedAt:     now.Add(-40 * 24 * time.Hour),
		UpdatedAt:     now.Add(-40 * 24 * time.Hour),
		CWD:           "/proj/a",
		ProjectRoot:   "/proj/a",
		Harness:       "claude",
	}
	if err := store.Save(expired); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(keptExpired); err != nil {
		t.Fatal(err)
	}

	// 2. 22 recent sessions in /proj/b -> 2 oldest must be pruned (keep 20).
	for i := 1; i <= 22; i++ {
		st := State{
			Version:       CurrentVersion,
			AideSessionID: fmt.Sprintf("10000000-0000-4000-8000-%012d", i),
			CreatedAt:     now.Add(time.Duration(i) * time.Minute),
			UpdatedAt:     now.Add(time.Duration(i) * time.Minute),
			CWD:           "/proj/b",
			ProjectRoot:   "/proj/b",
			Harness:       "pi",
		}
		if err := store.Save(st); err != nil {
			t.Fatal(err)
		}
	}

	// 3. 1 recent session in /proj/c -> untouched.
	projC := State{
		Version:       CurrentVersion,
		AideSessionID: "20000000-0000-4000-8000-000000000001",
		CreatedAt:     now,
		UpdatedAt:     now,
		CWD:           "/proj/c",
		ProjectRoot:   "/proj/c",
		Harness:       "codex",
	}
	if err := store.Save(projC); err != nil {
		t.Fatal(err)
	}

	deleted, err := store.Prune(now, keptExpired.AideSessionID)
	if err != nil {
		t.Fatalf("Prune() error = %v", err)
	}
	if deleted != 3 { // 1 expired in proj/a + 2 oldest in proj/b
		t.Errorf("deleted = %d, want 3", deleted)
	}

	// Verify keptExpired survived, expired deleted, oldest 2 of proj/b deleted, newest 20 survived.
	if _, err := store.Load(expired.AideSessionID); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expired session still exists: %v", err)
	}
	if _, err := store.Load(keptExpired.AideSessionID); err != nil {
		t.Errorf("keptExpired missing: %v", err)
	}
	for i := 1; i <= 2; i++ {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		if _, err := store.Load(id); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("excess session %s still exists", id)
		}
	}
	for i := 3; i <= 22; i++ {
		id := fmt.Sprintf("10000000-0000-4000-8000-%012d", i)
		if _, err := store.Load(id); err != nil {
			t.Errorf("retained session %s missing: %v", id, err)
		}
	}

	list, err := store.List()
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(list) != 22 { // 1 keptExpired + 20 proj/b + 1 proj/c
		t.Errorf("List len = %d, want 22", len(list))
	}
	if list[0].AideSessionID != "10000000-0000-4000-8000-000000000022" {
		t.Errorf("List[0] = %s, want newest", list[0].AideSessionID)
	}
}

func TestNewStore_EmptyDirFailsClosed(t *testing.T) {
	for _, dir := range []string{"", "   "} {
		cwd := t.TempDir()
		if err := os.Chmod(cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)

		store := NewStore(dir)
		if store.Dir() != "" {
			t.Fatalf("NewStore(%q).Dir() = %q, want \"\"", dir, store.Dir())
		}

		st := validTestState(t)
		if p, err := store.Path(st.AideSessionID); err == nil {
			t.Errorf("Path() with empty store dir succeeded (%q), want error", p)
		}
		if err := store.Save(st); err == nil {
			t.Error("Save() with empty store dir succeeded, want error")
		}
		if _, err := store.Load(st.AideSessionID); err == nil {
			t.Error("Load() with empty store dir succeeded, want error")
		}
		if err := store.Delete(st.AideSessionID); err == nil {
			t.Error("Delete() with empty store dir succeeded, want error")
		}
		if _, err := store.List(); err == nil {
			t.Error("List() with empty store dir succeeded, want error")
		}
		if _, err := store.Prune(time.Now().UTC()); err == nil {
			t.Error("Prune() with empty store dir succeeded, want error")
		}

		info, err := os.Stat(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0o755 {
			t.Errorf("CWD permissions mutated: got %#o, want 0755", perm)
		}
		entries, err := os.ReadDir(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("expected no files written to CWD, got %d entries", len(entries))
		}
	}
}
