package prefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_MissingFileIsEmpty(t *testing.T) {
	f, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if _, ok := f.Get(Key{Profile: "work", Remote: "github.com/o/r"}); ok {
		t.Error("empty file reported a preference")
	}
}

func TestSaveLoad_RoundTripSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "preferences.json")
	key := Key{Profile: "work", Remote: "github.com/o/r"}
	f, _ := Load(path)
	f.Set(key, Preference{Harness: "pi", Gateway: map[string]string{"pi": "openrouter"}})
	if err := Save(path, f); err != nil {
		t.Fatalf("Save() error = %v", err)
	}

	again, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	got, ok := again.Get(key)
	if !ok || got.Harness != "pi" || got.Gateway["pi"] != "openrouter" {
		t.Errorf("Get() = %+v, %v; want harness pi, gateway pi=openrouter", got, ok)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestSet_ZeroPreferenceRemovesEntry(t *testing.T) {
	key := Key{Profile: "work", Remote: "github.com/o/r"}
	f := &File{}
	f.Set(key, Preference{Harness: "pi"})
	f.Set(key, Preference{})
	if _, ok := f.Get(key); ok {
		t.Error("cleared preference still present")
	}
	if len(f.Profiles) != 0 {
		t.Errorf("empty profile map left behind: %v", f.Profiles)
	}
}

func TestGet_ScopedByProfileAndRemote(t *testing.T) {
	f := &File{}
	f.Set(Key{Profile: "work", Remote: "github.com/o/r"}, Preference{Harness: "pi"})
	if _, ok := f.Get(Key{Profile: "personal", Remote: "github.com/o/r"}); ok {
		t.Error("preference crossed profiles")
	}
	if _, ok := f.Get(Key{Profile: "work", Remote: "github.com/o/other"}); ok {
		t.Error("preference crossed remotes")
	}
}

func TestLoad_FutureVersionFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.WriteFile(path, []byte(`{"version": 99, "profiles": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	if !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("Load() error = %v, want ErrUnsupportedVersion", err)
	}
}

func TestLoad_CorruptFileFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := os.WriteFile(path, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("Load() of a corrupt file should fail")
	}
}

func TestUpdate_RefusesToOverwriteFutureVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	future := []byte(`{"version": 99, "profiles": {}}`)
	if err := os.WriteFile(path, future, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Update(path, func(f *File) error {
		f.Set(Key{Profile: "work", Remote: "github.com/o/r"}, Preference{Harness: "pi"})
		return nil
	})
	if !errors.Is(err, ErrUnsupportedVersion) {
		t.Fatalf("Update() error = %v, want ErrUnsupportedVersion", err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(future) {
		t.Error("Update() overwrote a newer file")
	}
}

func TestUpdate_WritesVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := Update(path, func(f *File) error {
		f.Set(Key{Profile: "work", Remote: "github.com/o/r"}, Preference{Harness: "pi"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), `"version": 2`) {
		t.Errorf("file lacks version:\n%s", data)
	}
}

func TestDefaultPath_UnderStateDir(t *testing.T) {
	if got := DefaultPath("/home/u"); got != "/home/u/.local/state/aide/preferences.json" {
		t.Errorf("DefaultPath() = %q", got)
	}
}

func TestKey_RequiresBothParts(t *testing.T) {
	if err := (Key{Profile: "work"}).Validate(); !errors.Is(err, ErrNoRepositoryIdentity) {
		t.Errorf("Validate() without remote = %v, want ErrNoRepositoryIdentity", err)
	}
	if err := (Key{Remote: "github.com/o/r"}).Validate(); err == nil {
		t.Error("Validate() without profile should fail")
	}
}

func TestLoad_CorruptFileNamesFileAndRemedy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	for _, body := range []string{`{not json`, `{}`, `[1,2]`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("Load(%s) error = %v, want ErrCorrupt", body, err)
		}
		if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "aide project clear --reset") {
			t.Errorf("error should name the file and the remedy: %v", err)
		}
	}
}

func TestReset_MovesFileAside(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "preferences.json")
	if err := os.WriteFile(path, []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	moved, err := Reset(path)
	if err != nil {
		t.Fatalf("Reset() error = %v", err)
	}
	if !strings.HasPrefix(moved, path+".corrupt-") {
		t.Errorf("moved to %q", moved)
	}
	if got, _ := os.ReadFile(moved); string(got) != `{not json` {
		t.Error("moved file lost its content")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("original file still present")
	}
	if f, err := Load(path); err != nil || len(f.Profiles) != 0 {
		t.Errorf("after Reset, Load() = %v, %v; want empty", f, err)
	}
	if moved, err := Reset(path); err != nil || moved != "" {
		t.Errorf("Reset() with no file = %q, %v; want nothing moved", moved, err)
	}
}

func TestUpdate_UnchangedWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "preferences.json")
	if err := Update(path, func(*File) error { return ErrUnchanged }); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("Update() wrote the file although nothing changed")
	}
}

func TestLoad_RejectsRetiredVersion1AndLegacyKeys(t *testing.T) {
	t.Run("version 1 rejected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "preferences.json")
		v1 := `{"version": 1, "profiles": {"work": {"github.com/o/r": {"agent": "pi"}}}}`
		if err := os.WriteFile(path, []byte(v1), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if !errors.Is(err, ErrUnsupportedVersion) {
			t.Fatalf("Load(v1) error = %v, want ErrUnsupportedVersion", err)
		}
		if !strings.Contains(err.Error(), "retired in v4.0.0") || !strings.Contains(err.Error(), "aide project clear --reset") {
			t.Errorf("error missing v4.0.0 hint or reset remedy: %v", err)
		}
		if uerr := Update(path, func(f *File) error {
			f.Set(Key{Profile: "work", Remote: "github.com/o/r"}, Preference{Harness: "claude"})
			return nil
		}); !errors.Is(uerr, ErrUnsupportedVersion) {
			t.Fatalf("Update(v1) error = %v, want ErrUnsupportedVersion", uerr)
		}
		if got, _ := os.ReadFile(path); string(got) != v1 {
			t.Error("Update(v1) overwrote the version 1 file")
		}
	})

	for name, body := range map[string]struct {
		json string
		want string
	}{
		"legacy credentials key": {
			json: `{"version": 2, "profiles": {"work": {"github.com/o/r": {"credentials": ["corp"]}}}}`,
			want: `"credentials"`,
		},
		"legacy harness key": {
			json: `{"version": 2, "profiles": {"work": {"github.com/o/r": {"harness": "pi"}}}}`,
			want: `"harness"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "preferences.json")
			if err := os.WriteFile(path, []byte(body.json), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Load() error = %v, want ErrCorrupt", err)
			}
			if !strings.Contains(err.Error(), body.want) || !strings.Contains(err.Error(), "v4.0.0") {
				t.Errorf("error %q missing %s or v4.0.0 hint", err, body.want)
			}
		})
	}
}

func TestPreference_GatewayChoiceIsNotZero(t *testing.T) {
	if (Preference{Gateway: map[string]string{"claude": "none"}}).IsZero() {
		t.Error("a preference with a gateway choice must not be zero")
	}
}

func TestLoadSave_EmptyPathFailsClosed(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	if got := DefaultPath(""); got != "" {
		t.Fatalf("DefaultPath(\"\") with empty HOME/XDG = %q, want \"\"", got)
	}
	for _, p := range []string{"", "   "} {
		if _, err := Load(p); err == nil {
			t.Fatalf("Load(%q) succeeded, want explicit error", p)
		}
		if err := Save(p, &File{}); err == nil {
			t.Fatalf("Save(%q) succeeded, want explicit error", p)
		}
		if err := Update(p, func(_ *File) error { return nil }); err == nil {
			t.Fatalf("Update(%q) succeeded, want explicit error", p)
		}
		if _, err := Reset(p); err == nil {
			t.Fatalf("Reset(%q) succeeded, want explicit error", p)
		}
	}
	if _, err := os.Stat(filepath.Join(cwd, ".local")); !os.IsNotExist(err) {
		t.Fatalf("expected no .local directory created in CWD, stat err = %v", err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no files created in CWD, got %d entries", len(entries))
	}
}
