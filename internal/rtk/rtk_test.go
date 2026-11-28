package rtk

import (
	"reflect"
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
