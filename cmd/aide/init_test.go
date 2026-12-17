package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestInitCmd_WritesModularSplitConfig(t *testing.T) {
	dir := isolatedConfigDir(t)
	cfgDir := filepath.Join(dir, "xdg", "aide")

	// Place a fake "claude" binary on PATH so ScanAgents detects it deterministically.
	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	cmd := initCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	// Accept default agent ("") and decline secrets ("n").
	cmd.SetIn(strings.NewReader("\nn\n"))

	if err := cmd.Execute(); err != nil {
		t.Fatalf("initCmd: %v\n%s", err, out.String())
	}

	// Verify split files were created: config.yaml + profiles/default.yaml
	rootBytes, err := os.ReadFile(filepath.Join(cfgDir, "config.yaml"))
	if err != nil {
		t.Fatalf("read config.yaml: %v", err)
	}
	if !strings.Contains(string(rootBytes), "default_profile: default") {
		t.Errorf("config.yaml missing default_profile: default:\n%s", rootBytes)
	}
	if strings.Contains(string(rootBytes), "\nagent:") || strings.HasPrefix(string(rootBytes), "agent:") {
		t.Errorf("config.yaml should not be flat minimal config:\n%s", rootBytes)
	}

	profBytes, err := os.ReadFile(filepath.Join(cfgDir, "profiles", "default.yaml"))
	if err != nil {
		t.Fatalf("read profiles/default.yaml: %v", err)
	}
	if !strings.Contains(string(profBytes), "agent: claude") {
		t.Errorf("profiles/default.yaml missing agent: claude:\n%s", profBytes)
	}

	// Loading the initialized config must succeed and allow immediate WriteConfigTo.
	cfg, err := config.Load(cfgDir, dir)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := config.ValidateForWrite(cfg, dir); err != nil {
		t.Errorf("ValidateForWrite after aide init = %v, want nil", err)
	}
	if got := cfg.Contexts["default"].Profile; got != "" {
		t.Errorf("default profile config_dir_name = %q, want empty (unisolated)", got)
	}
}

func TestInitCmd_BlocksPartialSplitDirWithoutForce(t *testing.T) {
	dir := isolatedConfigDir(t)
	cfgDir := filepath.Join(dir, "xdg", "aide")
	profDir := filepath.Join(cfgDir, "profiles")
	if err := os.MkdirAll(profDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Split profile exists WITHOUT config.yaml.
	if err := os.WriteFile(filepath.Join(profDir, "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := initCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader("\nn\n"))

	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected initCmd without --force to fail when profiles/work.yaml exists")
	}
	if !strings.Contains(err.Error(), "config already exists") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestInitCmd_ForceDefersFullBackupUntilAfterPrompts(t *testing.T) {
	dir := isolatedConfigDir(t)
	cfgDir := filepath.Join(dir, "xdg", "aide")
	stateHome := filepath.Join(dir, "state")
	t.Setenv("XDG_STATE_HOME", stateHome)

	binDir := filepath.Join(dir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir)

	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "sandbox.yaml"), []byte("never_allow: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Aborted prompts (EOF) must NOT create a backup directory.
	aborted := initCmd()
	var abortOut bytes.Buffer
	aborted.SetOut(&abortOut)
	aborted.SetErr(&abortOut)
	aborted.SetArgs([]string{"--force"})
	aborted.SetIn(strings.NewReader(""))
	if err := aborted.Execute(); err == nil {
		t.Fatal("expected EOF error on aborted prompts")
	}
	if _, err := os.Stat(filepath.Join(stateHome, "aide", "backups")); !os.IsNotExist(err) {
		t.Fatalf("backup must not be created when stdin prompts abort")
	}

	// 2. Completing prompts with --force backs up all split files to state dir.
	cmd := initCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--force"})
	cmd.SetIn(strings.NewReader("\nn\n"))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("initCmd --force: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "To restore (preserves secrets/ and *.bak files): rm -f") || !strings.Contains(out.String(), "default.yaml") || strings.Contains(out.String(), "rm -rf") || !strings.Contains(out.String(), "cp -R") {
		t.Errorf("expected safe conflict-free restore command in output, got:\n%s", out.String())
	}
	if _, err := os.Stat(filepath.Join(cfgDir, "config.yaml.bak")); !os.IsNotExist(err) {
		t.Errorf("must not write config.yaml.bak inside configDir")
	}
	backups, err := os.ReadDir(filepath.Join(stateHome, "aide", "backups"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 backup dir, got err=%v len=%d", err, len(backups))
	}
	bdir := filepath.Join(stateHome, "aide", "backups", backups[0].Name())
	for _, rel := range []string{"config.yaml", "sandbox.yaml", "profiles/work.yaml"} {
		if _, err := os.Stat(filepath.Join(bdir, filepath.FromSlash(rel))); err != nil {
			t.Errorf("expected %s in full backup: %v", rel, err)
		}
	}
}

func TestInitCmd_EmptyStateDirFailsClosedWithoutRelativeBackups(t *testing.T) {
	dir := isolatedConfigDir(t)
	cwd := filepath.Join(dir, "work")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)

	cfgDir := filepath.Join(dir, "xdg", "aide")
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	// Without --force: error must not suggest relative "backups" path.
	cmd := initCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected initCmd without --force to fail when config exists")
	}
	if strings.Contains(err.Error(), "in backups") {
		t.Errorf("error must not print relative backups path, got: %v", err)
	}

	// With --force: fails closed mentioning HOME or XDG_STATE_HOME, creates no ./backups.
	forceCmd := initCmd()
	forceCmd.SetOut(&out)
	forceCmd.SetErr(&out)
	forceCmd.SetArgs([]string{"--force"})
	forceCmd.SetIn(strings.NewReader("\nn\n"))
	err = forceCmd.Execute()
	if err == nil {
		t.Fatal("expected initCmd --force to fail when stateDir is unset")
	}
	if !strings.Contains(err.Error(), "HOME") && !strings.Contains(err.Error(), "XDG_STATE_HOME") {
		t.Errorf("expected error mentioning HOME or XDG_STATE_HOME, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(cwd, "backups")); !os.IsNotExist(statErr) {
		t.Errorf("expected no ./backups directory created in CWD, statErr=%v", statErr)
	}
}
