package trust

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestApprovalStore_AddHasRead_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := NewApprovalStore(dir)

	key := "deadbeef"
	body := []byte("hello approval store")

	if s.Has(key) {
		t.Fatalf("Has(%q) = true before Add; want false", key)
	}
	if err := s.Add(key, body); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if !s.Has(key) {
		t.Fatalf("Has(%q) = false after Add; want true", key)
	}
	rec, err := s.Read(key)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if rec.Key != key {
		t.Errorf("Read.Key = %q, want %q", rec.Key, key)
	}
	if string(rec.Body) != string(body) {
		t.Errorf("Read.Body = %q, want %q", rec.Body, body)
	}
	if rec.ModTime.IsZero() {
		t.Errorf("Read.ModTime is zero")
	}
}

func TestApprovalStore_Remove_IdempotentAndMissing(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	if err := s.Remove("does-not-exist"); err != nil {
		t.Fatalf("Remove missing: %v", err)
	}
	_ = s.Add("k", []byte("v"))
	if err := s.Remove("k"); err != nil {
		t.Fatalf("Remove existing: %v", err)
	}
	if s.Has("k") {
		t.Errorf("Has after Remove = true; want false")
	}
	if err := s.Remove("k"); err != nil {
		t.Fatalf("Remove again: %v", err)
	}
}

func TestApprovalStore_List_EmptyAndSorted(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	recs, err := s.List()
	if err != nil {
		t.Fatalf("List on empty: %v", err)
	}
	if recs == nil {
		t.Errorf("List returned nil on empty store; want non-nil slice")
	}
	if len(recs) != 0 {
		t.Errorf("len(List) = %d on empty; want 0", len(recs))
	}

	for _, k := range []string{"c", "a", "b"} {
		if err := s.Add(k, []byte(k)); err != nil {
			t.Fatalf("Add %q: %v", k, err)
		}
	}
	recs, err = s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	got := []string{recs[0].Key, recs[1].Key, recs[2].Key}
	want := []string{"a", "b", "c"}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("List[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestApprovalStore_Add_Idempotent(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	if err := s.Add("k", []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := s.Add("k", []byte("second")); err != nil {
		t.Fatal(err)
	}
	rec, err := s.Read("k")
	if err != nil {
		t.Fatal(err)
	}
	if string(rec.Body) != "second" {
		t.Errorf("Body after re-Add = %q, want %q", rec.Body, "second")
	}
}

func TestApprovalStore_Add_EmptyKey(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	if err := s.Add("", []byte("x")); err == nil {
		t.Errorf("Add with empty key returned nil error; want error")
	}
}

func TestApprovalStore_Read_MissingKey(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	if _, err := s.Read("nope"); err == nil {
		t.Errorf("Read missing returned nil error")
	}
}

func TestApprovalStore_Permissions(t *testing.T) {
	dir := t.TempDir()
	s := NewApprovalStore(filepath.Join(dir, "nested"))
	if err := s.Add("k", []byte("v")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "nested"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != fs.FileMode(0o700) {
		t.Errorf("dir perm = %v, want 0700", info.Mode().Perm())
	}
	fi, err := os.Stat(filepath.Join(dir, "nested", "k"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != fs.FileMode(0o600) {
		t.Errorf("file perm = %v, want 0600", fi.Mode().Perm())
	}
}

func TestApprovalStore_Concurrent_DifferentKeys(t *testing.T) {
	s := NewApprovalStore(t.TempDir())
	var wg sync.WaitGroup
	const n = 50
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := []byte{byte('a' + i%26), byte('0' + i/26)}
			_ = s.Add(string(key), []byte("x"))
		}(i)
	}
	wg.Wait()
	recs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) == 0 {
		t.Errorf("concurrent Add produced no records")
	}
}

func TestApprovalStore_SubNests(t *testing.T) {
	root := t.TempDir()
	parent := NewApprovalStore(root)
	child := parent.Sub("trust")
	if child == nil {
		t.Fatal("Sub returned nil")
	}
	if err := child.Add("abc", []byte("body")); err != nil {
		t.Fatalf("child.Add: %v", err)
	}
	want := filepath.Join(root, "trust", "abc")
	if _, err := os.ReadFile(want); err != nil {
		t.Errorf("expected %s: %v", want, err)
	}
}

func TestDefaultRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for value, want := range map[string]string{
		"/xdg/data":     "/xdg/data/aide",
		"":              filepath.Join(home, ".local", "share", "aide"),
		"relative/data": filepath.Join(home, ".local", "share", "aide"),
	} {
		t.Setenv("XDG_DATA_HOME", value)
		if got := DefaultRoot(); got != want {
			t.Errorf("XDG_DATA_HOME=%q: DefaultRoot() = %q, want %q", value, got, want)
		}
	}
}

func TestDefaultRootFrom_FailClosedAndPrecedence(t *testing.T) {
	errNoHome := errors.New("no home")
	errFn := func() (string, error) { return "", errNoHome }
	relFn := func() (string, error) { return "relative/home", nil }

	t.Run("absolute XDG_DATA_HOME wins even with unset HOME", func(t *testing.T) {
		got := defaultRootFrom("  /xdg/data/  ", "", errFn, errFn)
		if got != "/xdg/data/aide" {
			t.Errorf("defaultRootFrom() = %q, want /xdg/data/aide", got)
		}
	})

	t.Run("relative XDG_DATA_HOME falls back to homeFn", func(t *testing.T) {
		home := t.TempDir()
		got := defaultRootFrom("relative/data", "", func() (string, error) { return " " + home + " ", nil }, errFn)
		want := filepath.Join(home, ".local", "share", "aide")
		if got != want {
			t.Errorf("defaultRootFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to envHome when homeFn fails", func(t *testing.T) {
		home := t.TempDir()
		got := defaultRootFrom("", " "+home+" ", errFn, errFn)
		want := filepath.Join(home, ".local", "share", "aide")
		if got != want {
			t.Errorf("defaultRootFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to passwdHomeFn when homeFn and envHome fail", func(t *testing.T) {
		home := t.TempDir()
		got := defaultRootFrom("", "", errFn, func() (string, error) { return " " + home + " ", nil })
		want := filepath.Join(home, ".local", "share", "aide")
		if got != want {
			t.Errorf("defaultRootFrom() = %q, want %q", got, want)
		}
	})

	t.Run("returns empty when all resolvers fail or are relative", func(t *testing.T) {
		if got := defaultRootFrom("", "", errFn, errFn); got != "" {
			t.Errorf("defaultRootFrom(all error) = %q, want empty", got)
		}
		if got := defaultRootFrom("relative/xdg", "relative/env", relFn, relFn); got != "" {
			t.Errorf("defaultRootFrom(all relative) = %q, want empty", got)
		}
	})
}

func TestApprovalStore_FailClosedOnNonAbsoluteBaseDir(t *testing.T) {
	cases := []struct {
		name  string
		store *ApprovalStore
	}{
		{name: "nil store", store: nil},
		{name: "empty baseDir", store: NewApprovalStore("")},
		{name: "relative baseDir", store: NewApprovalStore("rel-store")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)

			// Seed a key in CWD to ensure Has/Read/Remove/List never touch CWD.
			if err := os.WriteFile(filepath.Join(cwd, "k"), []byte("cwd-file"), 0o600); err != nil {
				t.Fatal(err)
			}

			sub := tc.store.Sub("trust")
			if sub == nil || sub.baseDir != "" {
				t.Fatalf("Sub() = %+v, want empty baseDir", sub)
			}

			for _, s := range []*ApprovalStore{tc.store, sub} {
				if s.Has("k") {
					t.Errorf("Has(k) = true, want false")
				}
				if err := s.Add("newk", []byte("v")); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
					t.Errorf("Add error = %v, want explicit non-abs baseDir error", err)
				}
				if err := s.Remove("k"); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
					t.Errorf("Remove error = %v, want explicit non-abs baseDir error", err)
				}
				if _, err := s.Read("k"); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
					t.Errorf("Read error = %v, want explicit non-abs baseDir error", err)
				}
				if _, err := s.List(); err == nil || !strings.Contains(err.Error(), "must be an absolute path") {
					t.Errorf("List error = %v, want explicit non-abs baseDir error", err)
				}
			}

			entries, err := os.ReadDir(cwd)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != "k" {
				t.Errorf("CWD modified by fail-closed store: entries = %v", entries)
			}
			got, err := os.ReadFile(filepath.Join(cwd, "k"))
			if err != nil || string(got) != "cwd-file" {
				t.Errorf("CWD file k altered: %q, %v", got, err)
			}
		})
	}
}
