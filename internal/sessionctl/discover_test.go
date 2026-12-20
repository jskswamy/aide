package sessionctl

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestDiscover_FailsClosedOnEmptyOrRelativeStateDir(t *testing.T) {
	for _, stateDir := range []string{"", "   ", "rel/state", "."} {
		t.Run("stateDir="+stateDir, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)

			// Seed ./ctl/999999/meta.json in CWD; Discover must never read or prune it.
			staleDir := filepath.Join(cwd, CtlDirName, "999999")
			if err := os.MkdirAll(staleDir, 0o700); err != nil {
				t.Fatal(err)
			}
			metaPath := filepath.Join(staleDir, MetaFileName)
			if err := os.WriteFile(metaPath, []byte(`{"schema_version":1,"pid":999999,"start_time":1}`), 0o600); err != nil {
				t.Fatal(err)
			}

			metas, err := Discover(stateDir)
			if err == nil {
				t.Fatalf("Discover(%q) succeeded with %+v, want error", stateDir, metas)
			}
			if _, statErr := os.Stat(metaPath); statErr != nil {
				t.Errorf("Discover(%q) touched/deleted CWD ctl entry: %v", stateDir, statErr)
			}
		})
	}
}

func TestSessionctlEntrypoints_FailClosedOnEmptyOrRelativeStateDir(t *testing.T) {
	for _, stateDir := range []string{"", "   ", "rel/state", "."} {
		t.Run("stateDir="+stateDir, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)

			// Seed a valid-looking ui-bridge.key in CWD so ReadUIBridgeKey would succeed if it touched CWD.
			cwdKey := filepath.Join(cwd, UIBridgeKeyFileName)
			if err := os.WriteFile(cwdKey, []byte("0123456789abcdef0123456789abcdef"), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := os.Chmod(cwd, 0o755); err != nil {
				t.Fatal(err)
			}

			if _, err := EnsureUIBridgeKey(stateDir); err == nil {
				t.Fatalf("EnsureUIBridgeKey(%q) succeeded, want error", stateDir)
			}
			if _, err := ReadUIBridgeKey(stateDir); err == nil {
				t.Fatalf("ReadUIBridgeKey(%q) succeeded, want error", stateDir)
			}
			if _, err := NewServer(ServerConfig{
				StateDir:   stateDir,
				PID:        1,
				Controller: &mockController{},
			}); err == nil {
				t.Fatalf("NewServer(StateDir=%q) succeeded, want error", stateDir)
			}

			// Verify CWD was neither written to nor chmodded.
			info, err := os.Stat(cwd)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o755 {
				t.Fatalf("CWD mode changed from 0755 to %#o", info.Mode().Perm())
			}
			entries, err := os.ReadDir(cwd)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != UIBridgeKeyFileName {
				t.Fatalf("unexpected files created in CWD %q: %v", cwd, entries)
			}
		})
	}
}

func TestVerifyLiveWithOptions(t *testing.T) {
	t.Parallel()

	errLookup := errors.New("start time lookup failed")
	tests := []struct {
		name string
		meta Meta
		opts DiscoverOptions
		want bool
	}{
		{
			name: "live match",
			meta: Meta{PID: 4242, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 1700000000, nil },
			},
			want: true,
		},
		{
			name: "zero PID fails closed",
			meta: Meta{PID: 0, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 1700000000, nil },
			},
			want: false,
		},
		{
			name: "negative PID fails closed",
			meta: Meta{PID: -1, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 1700000000, nil },
			},
			want: false,
		},
		{
			name: "zero StartTime fails closed",
			meta: Meta{PID: 4242, StartTime: 0},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 0, nil },
			},
			want: false,
		},
		{
			name: "dead PID returns false",
			meta: Meta{PID: 4242, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive: func(int) bool { return false },
				StartTime: func(int) (int64, error) {
					t.Fatal("StartTime must not be called for dead PID")
					return 0, nil
				},
			},
			want: false,
		},
		{
			name: "PID reuse mismatched StartTime returns false",
			meta: Meta{PID: 4242, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 1700000999, nil },
			},
			want: false,
		},
		{
			name: "ProcessStartTime error fails closed",
			meta: Meta{PID: 4242, StartTime: 1700000000},
			opts: DiscoverOptions{
				IsAlive:   func(int) bool { return true },
				StartTime: func(int) (int64, error) { return 1700000000, errLookup },
			},
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := VerifyLiveWithOptions(tc.meta, tc.opts); got != tc.want {
				t.Fatalf("VerifyLiveWithOptions(%+v) = %v, want %v", tc.meta, got, tc.want)
			}
		})
	}
}

func TestVerifyLive_CurrentProcess(t *testing.T) {
	t.Parallel()

	pid := os.Getpid()
	start, err := ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime(%d): %v", pid, err)
	}
	if !VerifyLive(Meta{PID: pid, StartTime: start}) {
		t.Fatalf("VerifyLive(self pid=%d start=%d) = false, want true", pid, start)
	}
	if VerifyLive(Meta{PID: pid, StartTime: start + 1}) {
		t.Fatalf("VerifyLive(self with wrong StartTime) = true, want false")
	}
}
