package provision_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/internal/provision"
)

func TestLoadStateMissingFileReturnsEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "managed.json")
	st, err := provision.LoadState(path)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if st == nil {
		t.Fatal("expected non-nil state")
		return
	}
	if st.Contexts == nil {
		t.Error("expected non-nil Contexts map")
	}
}

func TestSaveStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "managed.json")
	st := &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"work": {
				ConfigHash: "sha256:abc",
				Plugins:    map[string]provision.ManagedItem{"linear": {Version: "1.2"}},
				MCPServers: map[string]provision.ManagedItem{"postgres": {}},
			},
		},
	}
	if err := provision.SaveState(path, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := provision.LoadState(path)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.Contexts["work"].ConfigHash != "sha256:abc" {
		t.Errorf("ConfigHash = %q", got.Contexts["work"].ConfigHash)
	}
	if got.Contexts["work"].Plugins["linear"].Version != "1.2" {
		t.Errorf("plugin version not preserved: %+v", got.Contexts["work"])
	}
}

func TestSaveStatePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "managed.json")
	if err := provision.SaveState(path, &provision.ManagedState{Version: 1}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perm = %o, want 0o600", perm)
	}
}

func TestStateRoundTripWithHooks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "managed.json")
	st := &provision.ManagedState{
		Contexts: map[string]*provision.ContextState{
			"work": {
				Hooks: []provision.ManagedHook{
					{Event: "pre_tool", Matcher: "shell", Command: "rtk hook claude"},
					{Event: "session_start", Command: "bd prime"},
				},
			},
		},
	}
	if err := provision.SaveState(path, st); err != nil {
		t.Fatal(err)
	}
	got, err := provision.LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	hooks := got.Contexts["work"].Hooks
	if len(hooks) != 2 {
		t.Fatalf("Hooks = %v, want 2 entries", hooks)
	}
	if hooks[0].Event != "pre_tool" || hooks[0].Matcher != "shell" || hooks[0].Command != "rtk hook claude" {
		t.Errorf("hooks[0] = %+v", hooks[0])
	}
}

func TestSaveStateRoundTripWithSecretsHash(t *testing.T) {
	path := filepath.Join(t.TempDir(), "managed.json")
	st := &provision.ManagedState{
		Version: 1,
		Contexts: map[string]*provision.ContextState{
			"work": {
				ConfigHash:  "sha256:abc",
				SecretsHash: "sha256:def",
			},
		},
	}
	if err := provision.SaveState(path, st); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	got, err := provision.LoadState(path)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	if got.Contexts["work"].SecretsHash != "sha256:def" {
		t.Errorf("SecretsHash = %q, want %q", got.Contexts["work"].SecretsHash, "sha256:def")
	}
}

func TestLoadSaveRehash_EmptyPathFailsClosed(t *testing.T) {
	for _, p := range []string{"", "   "} {
		cwd := t.TempDir()
		t.Chdir(cwd)

		if _, err := provision.LoadState(p); err == nil {
			t.Errorf("LoadState(%q) succeeded, want error", p)
		}
		if err := provision.SaveState(p, &provision.ManagedState{}); err == nil {
			t.Errorf("SaveState(%q) succeeded, want error", p)
		}
		if _, err := provision.RehashConfig(p, "old", "new"); err == nil {
			t.Errorf("RehashConfig(%q) succeeded, want error", p)
		}

		entries, err := os.ReadDir(cwd)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("expected no files written to CWD for path %q, got %d entries", p, len(entries))
		}
	}
}
