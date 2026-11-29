package launcher

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/rtk"
)

func TestPreviewSessionEnv_MinimalConfig_ResolvesSyntheticDefaultContext(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
agent: /usr/local/bin/my-agent
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	env, err := PreviewSessionEnv(cfg, cwd, "", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if env["AIDE_CONTEXT"] != "default" {
		t.Errorf("AIDE_CONTEXT = %q, want default", env["AIDE_CONTEXT"])
	}
	if env["AIDE_PROFILE"] != "default" {
		t.Errorf("AIDE_PROFILE = %q, want default", env["AIDE_PROFILE"])
	}
	if env["AIDE_SANDBOX"] != "on" {
		t.Errorf("AIDE_SANDBOX = %q, want on (default policy)", env["AIDE_SANDBOX"])
	}
	if env["AIDE_NETWORK_MODE"] != "outbound" {
		t.Errorf("AIDE_NETWORK_MODE = %q, want outbound (default policy)", env["AIDE_NETWORK_MODE"])
	}
}

func TestPreviewSessionEnv_NamedContext_UsesThatProfile(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
contexts:
  work:
    agent: gemini
    match:
      - path: /never/matches
  home:
    agent: claude
    match:
      - path: /never/matches
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	env, err := PreviewSessionEnv(cfg, cwd, "work", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if env["AIDE_AGENT"] != "gemini" {
		t.Errorf("AIDE_AGENT = %q, want gemini", env["AIDE_AGENT"])
	}
	if env["AIDE_CONTEXT"] != "work" {
		t.Errorf("AIDE_CONTEXT = %q, want work", env["AIDE_CONTEXT"])
	}
	if env["AIDE_PROFILE"] != "work" {
		t.Errorf("AIDE_PROFILE = %q, want work", env["AIDE_PROFILE"])
	}
}

func TestPreviewSessionEnv_UnknownContextName_ReturnsError(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
contexts:
  work:
    agent: claude
    match:
      - path: /never/matches
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	_, err = PreviewSessionEnv(cfg, cwd, "nonexistent", homeDir, "")
	if err == nil {
		t.Fatal("expected error for unknown context name, got nil")
	}
}

func TestPreviewSessionEnv_SandboxDisabled(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
agent: /usr/local/bin/my-agent
sandbox: false
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	env, err := PreviewSessionEnv(cfg, cwd, "", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if env["AIDE_SANDBOX"] != "off" {
		t.Errorf("AIDE_SANDBOX = %q, want off", env["AIDE_SANDBOX"])
	}
}

func TestPreviewSessionEnv_CapsIncludeAutoIncludedCcstatusline(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	ccDir := filepath.Join(homeDir, ".config", "ccstatusline")
	if err := os.MkdirAll(ccDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ccDir, "settings.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeMinimalConfig(t, configDir, `
contexts:
  work:
    agent: claude
    capabilities:
      - k8s
    match:
      - path: /never/matches
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	env, err := PreviewSessionEnv(cfg, cwd, "work", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	want := "k8s,ccstatusline"
	if env["AIDE_CAPS"] != want {
		t.Errorf("AIDE_CAPS = %q, want %q", env["AIDE_CAPS"], want)
	}
}

func TestPreviewSessionEnv_AgentOverride(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()

	writeMinimalConfig(t, configDir, `
contexts:
  work:
    agent: claude
    match:
      - path: /never/matches
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	env, err := PreviewSessionEnv(cfg, cwd, "work", homeDir, "pi")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if env["AIDE_AGENT"] != "pi" {
		t.Errorf("AIDE_AGENT = %q, want pi", env["AIDE_AGENT"])
	}
}

func TestPreviewSessionEnv_IncludesRTKEnv(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir()
	if err := os.MkdirAll(rtk.DataDir(homeDir, runtime.GOOS), 0o755); err != nil {
		t.Fatal(err)
	}
	writeMinimalConfig(t, configDir, `
contexts:
  work:
    agent: claude
    match:
      - path: `+cwd+`
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	// The profile is matched from cwd, not named with --profile.
	env, err := PreviewSessionEnv(cfg, cwd, "", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if want := filepath.Join(rtk.ProfileDir(homeDir, runtime.GOOS, "work"), "history.db"); env["RTK_DB_PATH"] != want {
		t.Errorf("RTK_DB_PATH = %q, want %q", env["RTK_DB_PATH"], want)
	}
	if _, err := os.Stat(rtk.ProfileDir(homeDir, runtime.GOOS, "work")); !os.IsNotExist(err) {
		t.Errorf("preview must not create the profile dir (stat err %v)", err)
	}
}

func TestPreviewSessionEnv_RTKFromExtendingCapability(t *testing.T) {
	configDir := t.TempDir()
	cwd := t.TempDir()
	homeDir := t.TempDir() // no rtk data dir: rtk itself is not auto-included
	writeMinimalConfig(t, configDir, `
capabilities:
  my-rtk:
    extends: rtk
contexts:
  work:
    agent: claude
    capabilities: [my-rtk]
    match:
      - path: `+cwd+`
`)
	cfg, err := config.Load(configDir, cwd)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	env, err := PreviewSessionEnv(cfg, cwd, "", homeDir, "")
	if err != nil {
		t.Fatalf("PreviewSessionEnv: %v", err)
	}
	if want := filepath.Join(rtk.ProfileDir(homeDir, runtime.GOOS, "work"), "history.db"); env["RTK_DB_PATH"] != want {
		t.Errorf("RTK_DB_PATH = %q, want %q (launch activates rtk through extends)", env["RTK_DB_PATH"], want)
	}
}
