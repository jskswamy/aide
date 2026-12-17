// cmd/aide/env_list_test.go
package main

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/internal/output"
)

func TestEnvList_JSONFormat(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	cfgDir := filepath.Join(xdg, "aide")
	cfgYAML := `
profiles:
  work:
    agent: claude
    env:
      FOO: bar
`
	writeSplitTestConfig(t, cfgDir, cfgYAML)

	cmd := envCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"list", "--profile", "work", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got envListResult
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if got.Context != "work" {
		t.Errorf("Context = %q", got.Context)
	}
	if len(got.Vars) != 1 || got.Vars[0].Key != "FOO" {
		t.Errorf("Vars = %+v", got.Vars)
	}
}
