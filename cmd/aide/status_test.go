package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/testutil"
	"github.com/spf13/cobra"
)

func TestStatusCmd_JSONFormat(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	proj := t.TempDir()
	t.Chdir(proj)

	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `
default_context: work
contexts:
  work:
    agent: claude
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--format", "json"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out.String())
	}

	var got statusResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out.String())
	}
	if got.Context != "work" {
		t.Errorf("Context = %q, want %q", got.Context, "work")
	}
	if got.Agent != "claude" {
		t.Errorf("Agent = %q, want %q", got.Agent, "claude")
	}
}

// `aide status --agent pi` must validate the profile against pi, the
// agent that would run, not the context's claude.
func TestStatusCmd_AgentOverrideValidatesProfileAgainstFinalAgent(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", t.TempDir())
	proj := t.TempDir()
	t.Chdir(proj)

	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgYAML := `
default_context: work
contexts:
  work:
    agent: claude
    profile: work
    env:
      PI_CODING_AGENT_DIR: /elsewhere
`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--format", "json", "--agent", "pi"})

	err := cmd.Execute()
	if !errors.Is(err, provision.ErrProfileConflict) {
		t.Fatalf("execute error = %v, want ErrProfileConflict\noutput: %s", err, out.String())
	}
}

// `aide status` shows the auto-included skillshare capability with the
// paths it grants read access to.
func TestStatusCmd_ShowsSkillshareReadPaths(t *testing.T) {
	xdg := testutil.CanonicalTempDir(t)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("SKILLSHARE_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	skills := filepath.Join(xdg, "skillshare", "skills")
	if err := os.MkdirAll(skills, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(xdg, "aide"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(xdg, "aide", "config.yaml"), []byte("default_context: work\ncontexts:\n  work:\n    agent: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out.String())
	}
	var got statusResult
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out.String())
	}
	for _, c := range got.Capabilities {
		if c.Name == "skillshare" {
			if len(c.Readable) != 1 || c.Readable[0] != skills {
				t.Errorf("skillshare readable = %v, want [%s]", c.Readable, skills)
			}
			return
		}
	}
	t.Errorf("status capabilities %v lack skillshare", got.Capabilities)
}

func TestShouldRunInteractiveTUI(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm-256color")

	newCmd := func() *cobra.Command {
		c := &cobra.Command{Use: "aide status"}
		c.SetIn(strings.NewReader(""))
		c.SetOut(&bytes.Buffer{})
		return c
	}

	// Non-TTY buffers return false without error.
	if run, err := shouldRunInteractiveTUI(newCmd(), false, false, output.Human); err != nil || run {
		t.Fatalf("non-TTY = (%v, %v), want (false, nil)", run, err)
	}
	// --ui on non-TTY errors.
	if _, err := shouldRunInteractiveTUI(newCmd(), true, false, output.Human); err == nil || !strings.Contains(err.Error(), "requires an interactive terminal (TTY)") {
		t.Fatalf("--ui non-TTY err = %v, want TTY error", err)
	}
	// --ui + --no-ui errors.
	if _, err := shouldRunInteractiveTUI(newCmd(), true, true, output.Human); err == nil || !strings.Contains(err.Error(), "mutually exclusive") {
		t.Fatalf("--ui --no-ui err = %v, want mutually exclusive", err)
	}
	// --ui + --format json errors.
	if _, err := shouldRunInteractiveTUI(newCmd(), true, false, output.JSON); err == nil || !strings.Contains(err.Error(), "cannot be combined with --format json") {
		t.Fatalf("--ui --format json err = %v, want format conflict", err)
	}
	// --format json without --ui returns false, nil.
	if run, err := shouldRunInteractiveTUI(newCmd(), false, false, output.JSON); err != nil || run {
		t.Fatalf("--format json = (%v, %v), want (false, nil)", run, err)
	}

	// Simulate real TTY reader and writer.
	origR, origW := isReaderFileTTY, isWriterFileTTY
	t.Cleanup(func() {
		isReaderFileTTY = origR
		isWriterFileTTY = origW
	})
	isReaderFileTTY = func(io.Reader) bool { return true }
	isWriterFileTTY = func(io.Writer) bool { return true }

	if run, err := shouldRunInteractiveTUI(newCmd(), false, false, output.Human); err != nil || !run {
		t.Fatalf("clean TTY = (%v, %v), want (true, nil)", run, err)
	}
	if run, err := shouldRunInteractiveTUI(newCmd(), false, true, output.Human); err != nil || run {
		t.Fatalf("--no-ui TTY = (%v, %v), want (false, nil)", run, err)
	}

	for _, envCase := range []struct {
		k, v string
	}{
		{"AIDE_SANDBOX", "on"},
		{"CI", "true"},
		{"TERM", "dumb"},
	} {
		t.Run(envCase.k+"="+envCase.v, func(t *testing.T) {
			t.Setenv(envCase.k, envCase.v)
			if run, err := shouldRunInteractiveTUI(newCmd(), false, false, output.Human); err != nil || run {
				t.Fatalf("%s=%s = (%v, %v), want (false, nil)", envCase.k, envCase.v, run, err)
			}
			// Explicit --ui overrides environment suppressors when TTY is available.
			if run, err := shouldRunInteractiveTUI(newCmd(), true, false, output.Human); err != nil || !run {
				t.Fatalf("%s=%s with --ui = (%v, %v), want (true, nil)", envCase.k, envCase.v, run, err)
			}
		})
	}
}

func TestStatusCmd_NoUIAndCompactNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	selectionEnv(t, "agents:\n  claude: {binary: claude}\nprofiles:\n  work: {agent: claude}\ndefault_profile: work\n")

	for _, args := range [][]string{{"--no-ui"}, {"--no-ui", "--compact"}} {
		cmd := statusCmd()
		output.RegisterFlag(cmd)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("status %v: %v\n%s", args, err, out.String())
		}
		text := out.String()
		if strings.Contains(text, "\x1b[") {
			t.Fatalf("status %v with NO_COLOR=1 emitted ANSI escape:\n%q", args, text)
		}
		if !strings.Contains(text, "work") {
			t.Fatalf("status %v missing profile name:\n%s", args, text)
		}
	}
}

func TestStatusCmd_MockedTUIRunner(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	t.Setenv("CI", "")
	t.Setenv("TERM", "xterm-256color")
	selectionEnv(t, "agents:\n  claude: {binary: claude}\nprofiles:\n  work: {agent: claude}\ndefault_profile: work\n")

	origR, origW, origRun := isReaderFileTTY, isWriterFileTTY, runStatusTUI
	t.Cleanup(func() {
		isReaderFileTTY = origR
		isWriterFileTTY = origW
		runStatusTUI = origRun
	})
	isReaderFileTTY = func(io.Reader) bool { return true }
	isWriterFileTTY = func(io.Writer) bool { return true }

	var called bool
	var gotProfile string
	runStatusTUI = func(_ *cobra.Command, _ *selectionFlags, snap *status.Snapshot, _ bool) error {
		called = true
		gotProfile = snap.Profile
		return nil
	}

	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("status TTY: %v", err)
	}
	if !called || gotProfile != "work" {
		t.Fatalf("runStatusTUI called=%v profile=%q, want true, work", called, gotProfile)
	}

	// --compact on an interactive TTY must suppress TUI launch and render compact static output.
	t.Setenv("NO_COLOR", "1")
	called = false
	runStatusTUI = func(_ *cobra.Command, _ *selectionFlags, _ *status.Snapshot, _ bool) error {
		called = true
		return errors.New("runStatusTUI should not be called with --compact")
	}
	cCmd := statusCmd()
	output.RegisterFlag(cCmd)
	var compactOut bytes.Buffer
	cCmd.SetOut(&compactOut)
	cCmd.SetErr(&compactOut)
	cCmd.SetArgs([]string{"--compact"})
	if err := cCmd.Execute(); err != nil {
		t.Fatalf("status --compact on TTY: %v\n%s", err, compactOut.String())
	}
	if called {
		t.Fatal("status --compact on TTY invoked runStatusTUI, want compact static output")
	}
	if !strings.Contains(compactOut.String(), "aide · work") {
		t.Fatalf("status --compact missing compact header:\n%s", compactOut.String())
	}

	// --ui --compact must return a clear flag conflict error.
	uCmd := statusCmd()
	output.RegisterFlag(uCmd)
	uCmd.SetOut(&bytes.Buffer{})
	uCmd.SetErr(&bytes.Buffer{})
	uCmd.SetArgs([]string{"--ui", "--compact"})
	if err := uCmd.Execute(); err == nil || !strings.Contains(err.Error(), "--ui cannot be combined with --compact") {
		t.Fatalf("status --ui --compact err = %v, want conflict error", err)
	}
}

func TestStatusCmd_JSONPreferencesYoloAndAgentBinary(t *testing.T) {
	selectionEnv(t, `
preferences:
  yolo: true
agents:
  claude:
    binary: custom-claude-bin
profiles:
  work:
    agent: claude
default_profile: work
`)
	home, _ := os.UserHomeDir()
	fakeAgentBin(t, home, "custom-claude-bin")

	cmd := statusCmd()
	output.RegisterFlag(cmd)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--format", "json"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out.String())
	}

	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out.String())
	}
	if got, _ := raw["auto_approve"].(bool); !got {
		t.Errorf("auto_approve = %v, want true from preferences.yolo", raw["auto_approve"])
	}
	wantPath := filepath.Join(home, "bin", "custom-claude-bin")
	if got, _ := raw["agent_path"].(string); got != wantPath {
		t.Errorf("agent_path = %q, want %q", got, wantPath)
	}
}
