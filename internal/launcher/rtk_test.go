package launcher

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/launcher/mocks"
	"github.com/jskswamy/aide/internal/rtk"
	"go.uber.org/mock/gomock"
)

func rtkCaps(cs ...capability.ResolvedCapability) *capability.Set {
	return &capability.Set{Capabilities: cs}
}

func TestRtkSessionEnv_Active(t *testing.T) {
	dir, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", nil, nil, "/h", "linux")
	if dir != "/h/.local/share/rtk/profiles/work" {
		t.Errorf("dir = %q", dir)
	}
	if !reflect.DeepEqual(env, rtk.SessionEnv(dir)) {
		t.Errorf("env = %v, want %v", env, rtk.SessionEnv(dir))
	}
}

func TestRtkSessionEnv_ExtendedCapability(t *testing.T) {
	caps := rtkCaps(capability.ResolvedCapability{Name: "my-rtk", Sources: []string{"my-rtk", "rtk"}})
	if dir, _, _ := rtkSessionEnv(caps, "work", nil, nil, "/h", "linux"); dir == "" {
		t.Error("a capability extending rtk should activate it")
	}
}

func TestRtkSessionEnv_NotActive(t *testing.T) {
	if dir, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "go"}), "work", nil, nil, "/h", "linux"); dir != "" || env != nil {
		t.Errorf("got (%q, %v), want nothing", dir, env)
	}
	if dir, env, _ := rtkSessionEnv(nil, "work", nil, nil, "/h", "linux"); dir != "" || env != nil {
		t.Errorf("nil caps: got (%q, %v), want nothing", dir, env)
	}
}

func TestRtkSessionEnv_EmptyProfile(t *testing.T) {
	if dir, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "", nil, nil, "/h", "linux"); dir != "" || env != nil {
		t.Errorf("got (%q, %v), want nothing", dir, env)
	}
}

func TestRtkSessionEnv_ProfileEnvWins(t *testing.T) {
	_, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", map[string]string{"RTK_DB_PATH": "/x"}, nil, "/h", "linux")
	if _, ok := env["RTK_DB_PATH"]; ok || env["RTK_TEE_DIR"] == "" || env["RTK_RECALL_DB"] == "" {
		t.Errorf("env = %v, want RTK_DB_PATH left to the profile and the other two set", env)
	}
}

func TestRtkSessionEnv_NeverAllow(t *testing.T) {
	_, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", nil, []string{"RTK_TEE_DIR"}, "/h", "linux")
	if _, ok := env["RTK_TEE_DIR"]; ok {
		t.Errorf("env = %v, want RTK_TEE_DIR blocked", env)
	}
}

func TestRtkSessionEnv_ReplacesShell(t *testing.T) {
	_, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", nil, nil, "/h", "linux")
	got := mergeEnv([]string{"RTK_DB_PATH=/shell"}, env)
	if !slices.Contains(got, "RTK_DB_PATH=/h/.local/share/rtk/profiles/work/history.db") || slices.Contains(got, "RTK_DB_PATH=/shell") {
		t.Errorf("merged env = %v", got)
	}
}

func TestRtkSessionEnv_NothingToSet(t *testing.T) {
	all := map[string]string{"RTK_DB_PATH": "/x", "RTK_TEE_DIR": "/y", "RTK_RECALL_DB": "/z"}
	if dir, env, _ := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", all, nil, "/h", "linux"); dir != "" || env != nil {
		t.Errorf("got (%q, %v), want no dir when the profile sets every variable", dir, env)
	}
}

func TestRtkSessionEnv_SymlinkedProfileDir(t *testing.T) {
	home := t.TempDir()
	dir := rtk.ProfileDir(home, "linux", "work")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	got, env, err := rtkSessionEnv(rtkCaps(capability.ResolvedCapability{Name: "rtk"}), "work", nil, nil, home, "linux")
	if got != "" || env != nil || err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("got (%q, %v, %v), want nothing and the symlink error", got, env, err)
	}
}

func TestLaunch_WarnsWhenRtkProfileDirIsRefused(t *testing.T) {
	home, err := os.UserHomeDir() // TestMain's temp HOME
	if err != nil {
		t.Fatal(err)
	}
	dir := rtk.ProfileDir(home, runtime.GOOS, "default")
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(rtk.DataDir(home, runtime.GOOS)) })

	configDir := t.TempDir()
	writeMinimalConfig(t, configDir, "agents:\n  my-agent:\n    binary: /usr/local/bin/my-agent\ncontexts:\n  default:\n    agent: my-agent\ndefault_context: default\npreferences:\n  show_info: false\n")
	var stderr bytes.Buffer
	var env []string
	mockExec := mocks.NewMockExecer(gomock.NewController(t))
	mockExec.EXPECT().Exec(gomock.Any(), gomock.Any(), gomock.Any()).DoAndReturn(func(_ string, _ []string, e []string) error {
		env = e
		return nil
	})
	l := &Launcher{Execer: mockExec, ConfigDir: configDir, Stderr: &stderr}
	if err := l.Launch(t.TempDir(), "", nil, false, false, nil, nil); err != nil {
		t.Fatalf("Launch must not fail over rtk: %v", err)
	}
	if !strings.Contains(stderr.String(), "aide: warning: rtk tracking is off for this session:") || !strings.Contains(stderr.String(), "symlink") {
		t.Errorf("stderr = %q, want the rtk warning naming the symlink", stderr.String())
	}
	for _, kv := range env {
		if strings.HasPrefix(kv, "RTK_DB_PATH="+dir) {
			t.Errorf("agent env has %s, want no rtk env for a refused dir", kv)
		}
	}
}
