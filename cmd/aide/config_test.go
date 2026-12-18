package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/output"
)

func TestConfigShow_JSONFormat(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_context: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := configCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"show", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got configShowResult
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if !got.Exists {
		t.Error("expected Exists=true")
	}
	if got.Raw != "default_context: work\n" {
		t.Errorf("Raw = %q", got.Raw)
	}
}

func TestConfigShow_JSONFormat_NotExist(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cmd := configCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"show", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got configShowResult
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if got.Exists {
		t.Error("expected Exists=false")
	}
}

func TestConfigShow_SplitLayout(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "sandbox.yaml"), []byte("never_allow:\n  - ~/.kube/prod\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := configCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"show"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}
	out := buf.String()
	for _, want := range []string{"# === config.yaml ===", "# === sandbox.yaml ===", "# === profiles/work.yaml ===", "agent: claude"} {
		if !bytes.Contains(buf.Bytes(), []byte(want)) {
			t.Errorf("show output missing %q:\n%s", want, out)
		}
	}
}

func TestConfigEdit_RefusesInsideSandbox(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("VISUAL", "true")
	t.Setenv("EDITOR", "true")

	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := configCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"edit"})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected config edit to fail inside AIDE_SANDBOX=on")
	}
	if !strings.Contains(err.Error(), "AIDE_SANDBOX=on") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestCmdDashboardDeps_WiresQueryHooks(t *testing.T) {
	deps := cmdDashboardDeps("default")
	if deps.AgentQuery == nil {
		t.Fatal("expected cmdDashboardDeps to wire non-nil AgentQuery")
	}
	if deps.PostureBuilder == nil {
		t.Fatal("expected cmdDashboardDeps to wire non-nil PostureBuilder")
	}
}
