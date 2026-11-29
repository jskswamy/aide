package rtk

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDataDir(t *testing.T) {
	if got := DataDir("/h", "darwin"); got != "/h/Library/Application Support/rtk" {
		t.Errorf("darwin: got %q", got)
	}
	if got := DataDir("/h", "linux"); got != "/h/.local/share/rtk" {
		t.Errorf("linux: got %q", got)
	}
}

func TestProfileDir(t *testing.T) {
	for profile, want := range map[string]string{
		"work":   "/h/.local/share/rtk/profiles/work",
		"a/../b": "/h/.local/share/rtk/profiles/a----b",
		"":       "",
	} {
		if got := ProfileDir("/h", "linux", profile); got != want {
			t.Errorf("ProfileDir(%q) = %q, want %q", profile, got, want)
		}
	}
}

func TestSessionEnv(t *testing.T) {
	want := map[string]string{
		"RTK_DB_PATH":   "/d/history.db",
		"RTK_TEE_DIR":   "/d/tee",
		"RTK_RECALL_DB": "/d/recall.db",
	}
	if got := SessionEnv("/d"); !reflect.DeepEqual(got, want) {
		t.Errorf("SessionEnv(/d) = %v, want %v", got, want)
	}
	if got := SessionEnv(""); got != nil {
		t.Errorf("SessionEnv(\"\") = %v, want nil", got)
	}
}

func TestCheckProfileDir(t *testing.T) {
	home := t.TempDir()
	dir := ProfileDir(home, "linux", "work")
	// Nothing exists yet: aide will create a real dir.
	if err := CheckProfileDir(home, "linux", dir); err != nil {
		t.Errorf("missing dir: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tee"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CheckProfileDir(home, "linux", dir); err != nil {
		t.Errorf("real dir: %v", err)
	}
	// An agent can replace its own dir, or tee/, with a link to anywhere.
	for _, link := range []string{dir, filepath.Join(dir, "tee"), filepath.Dir(dir)} {
		t.Run(filepath.Base(link), func(t *testing.T) {
			h := t.TempDir()
			d := ProfileDir(h, "linux", "work")
			if err := os.MkdirAll(filepath.Dir(d), 0o755); err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(dir, link)
			target := filepath.Clean(filepath.Join(d, rel))
			if link != dir && link != filepath.Join(dir, "tee") {
				target = filepath.Dir(d)
				if err := os.RemoveAll(target); err != nil {
					t.Fatal(err)
				}
			} else if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), target); err != nil {
				t.Fatal(err)
			}
			err := CheckProfileDir(h, "linux", d)
			if err == nil || !strings.Contains(err.Error(), "symlink") {
				t.Errorf("link at %s: err = %v, want a symlink refusal", target, err)
			}
		})
	}
}
