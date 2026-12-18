package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/session"
)

func TestHookListEmpty(t *testing.T) {
	fakeProvReset(t)
	dir := isolatedConfigDir(t)
	cwd, _ := os.Getwd()
	body := "profiles:\n" +
		"  work:\n" +
		"    agent: fakeagent\n" +
		"    match:\n" +
		"      - path: " + cwd + "\n"
	writeSplitTestConfig(t, filepath.Join(dir, "xdg", "aide"), body)

	var buf bytes.Buffer
	cmd := hookListCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--profile", "work"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "(no hooks declared)") {
		t.Errorf("missing '(no hooks declared)' in output:\n%s", out)
	}
	if !strings.Contains(out, "Profile: work") {
		t.Errorf("missing 'Profile: work' in output:\n%s", out)
	}
}

func TestHookList_JSONFormat(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("HOME", xdg)
	cfgDir := filepath.Join(xdg, "aide")
	cfgYAML := `
profiles:
  work:
    agent: claude
hooks:
  pre_tool:
    - command: "echo hi"
`
	writeSplitTestConfig(t, cfgDir, cfgYAML)

	cmd := hookListCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--profile", "work", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, buf.String())
	}

	var got hookListResult
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if got.Context != "work" || got.Agent != "claude" {
		t.Errorf("got context=%q agent=%q", got.Context, got.Agent)
	}
	if len(got.Hooks) != 1 || got.Hooks[0].Command != "echo hi" {
		t.Errorf("Hooks = %+v", got.Hooks)
	}
}

func TestIsValidEvent(t *testing.T) {
	valid := []string{"pre_tool", "post_tool", "session_start", "session_end", "notification", "stop"}
	for _, e := range valid {
		if !isValidEvent(e) {
			t.Errorf("isValidEvent(%q) = false, want true", e)
		}
	}
	if isValidEvent("invalid") {
		t.Error("isValidEvent(\"invalid\") = true, want false")
	}
}

func TestHookKey(t *testing.T) {
	k1 := provision.HookKey("pre_tool", "shell", "rtk hook agent")
	k2 := provision.HookKey("pre_tool", "shell", "rtk hook agent")
	k3 := provision.HookKey("pre_tool", "", "rtk hook agent")
	if k1 != k2 {
		t.Error("same inputs should produce same key")
	}
	if k1 == k3 {
		t.Error("different matcher should produce different key")
	}
	// Verify pipe in event doesn't collide with separator.
	k4 := provision.HookKey("pre_tool|shell", "", "cmd")
	k5 := provision.HookKey("pre_tool", "shell", "cmd")
	if k4 == k5 {
		t.Error("pipe in event should not collide with separator")
	}
}

func TestRenderHookTableEmpty(t *testing.T) {
	out := &bytes.Buffer{}
	renderHookTable(out, nil)
	if !strings.Contains(out.String(), "(no hooks declared)") {
		t.Errorf("expected '(no hooks declared)', got: %s", out.String())
	}
}

func TestHookAddRejectsMetacharacters(t *testing.T) {
	fakeProvReset(t)
	dir := isolatedConfigDir(t)
	cwd, _ := os.Getwd()
	body := "profiles:\n  work:\n    agent: fakeagent\n    match:\n      - path: " + cwd + "\n"
	writeSplitTestConfig(t, filepath.Join(dir, "xdg", "aide"), body)

	cmd := hookAddCmd()
	cmd.SetArgs([]string{"--event", "pre_tool", "--command", "rtk hook; rm -rf ~"})
	err := cmd.Execute()
	if err == nil {
		t.Error("expected error for command with shell metacharacters")
	}
}

func TestHookAddRejectsDuplicate(t *testing.T) {
	fakeProvReset(t)
	dir := isolatedConfigDir(t)
	cwd, _ := os.Getwd()
	profDir := filepath.Join(dir, "xdg", "aide", "profiles")
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := "agent: fakeagent\nmatch:\n  - path: " + cwd + "\n"
	if err := os.WriteFile(filepath.Join(profDir, "work.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	cmd1 := hookAddCmd()
	cmd1.SetArgs([]string{"--profile", "work", "--event", "pre_tool", "--command", "rtk hook fakeagent"})
	if err := cmd1.Execute(); err != nil {
		t.Fatalf("first add failed: %v", err)
	}

	cmd2 := hookAddCmd()
	cmd2.SetArgs([]string{"--profile", "work", "--event", "pre_tool", "--command", "rtk hook fakeagent"})
	if err := cmd2.Execute(); err == nil {
		t.Error("expected error on duplicate hook add, got nil")
	}
}

func TestRenderHookTableWithHooks(t *testing.T) {
	out := &bytes.Buffer{}
	hooks := []provision.Hook{
		{Event: "pre_tool", Matcher: "shell", Command: "rtk hook claude"},
		{Event: "session_start", Matcher: "", Command: "bd prime"},
	}
	managed := []provision.ManagedHook{
		{Event: "pre_tool", Matcher: "shell", Command: "rtk hook claude"},
	}
	renderHookTable(out, buildHookEntries(hooks, managed))
	s := out.String()
	if !strings.Contains(s, "pre_tool") {
		t.Errorf("expected pre_tool in output: %s", s)
	}
	if !strings.Contains(s, "✓") {
		t.Errorf("expected managed ✓ in output: %s", s)
	}
}

func TestHookSessionTrack_WritesRuntimeSessionID(t *testing.T) {
	rtDir := t.TempDir()
	t.Setenv("AIDE_RUNTIME_DIR", rtDir)
	t.Setenv("AIDE_SESSION_ID", "")

	for _, event := range []string{
		`{"session_id":"claude-abc-123","source":"startup","hook_event_name":"SessionStart"}`,
		`{"session_id":"claude-clear-456","source":"clear","cwd":"/repo"}`,
		`{"session_id":"claude-fork-789","source":"fork"}`,
	} {
		cmd := hookSessionTrackCmd()
		cmd.SetIn(strings.NewReader(event))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
	}

	p := filepath.Join(rtDir, "session_id")
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("reading session_id: %v", err)
	}
	if strings.TrimSpace(string(data)) != "claude-fork-789" {
		t.Errorf("session_id = %q, want claude-fork-789", string(data))
	}
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("session_id mode = %04o, want 0600", perm)
	}
}

func TestHookSessionTrack_UpdatesExistingSessionFileBestEffort(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, "state"))
	rtDir := t.TempDir()
	t.Setenv("AIDE_RUNTIME_DIR", rtDir)

	store, err := session.DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	st, err := session.NewState(time.Date(2026, 11, 28, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = "/repo"
	st.ProjectRoot = "/repo"
	st.Harness = "claude"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIDE_SESSION_ID", st.AideSessionID)

	cmd := hookSessionTrackCmd()
	cmd.SetIn(strings.NewReader(`{"session_id":"new-claude-sid"}`))
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	reloaded, err := store.Load(st.AideSessionID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.HarnessSessionID != "new-claude-sid" {
		t.Errorf("HarnessSessionID = %q, want new-claude-sid", reloaded.HarnessSessionID)
	}
}

func TestHookSessionTrack_NoOpsSafely(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	// Use a bogus XDG_CONFIG_HOME to prove config.yaml is never loaded.
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(t.TempDir(), "nonexistent-cfg"))
	t.Setenv("AIDE_SESSION_ID", "")

	cases := []struct {
		name  string
		rtDir string
		stdin string
	}{
		{"unset runtime dir", "", `{"session_id":"abc"}`},
		{"missing runtime dir", missingDir, `{"session_id":"abc"}`},
		{"empty stdin", t.TempDir(), ""},
		{"invalid json", t.TempDir(), "{not-json"},
		{"missing session_id", t.TempDir(), `{"source":"startup"}`},
		{"path traversal", t.TempDir(), `{"session_id":"../evil"}`},
		{"backslash traversal", t.TempDir(), `{"session_id":"a\\b"}`},
		{"leading dash", t.TempDir(), `{"session_id":"--help"}`},
		{"control char", t.TempDir(), "{\"session_id\":\"a\nb\"}"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AIDE_RUNTIME_DIR", tc.rtDir)
			cmd := hookSessionTrackCmd()
			cmd.SetIn(strings.NewReader(tc.stdin))
			if err := cmd.Execute(); err != nil {
				t.Fatalf("expected nil error, got %v", err)
			}
			if tc.rtDir != "" && tc.rtDir != missingDir {
				if _, err := os.Stat(filepath.Join(tc.rtDir, "session_id")); !os.IsNotExist(err) {
					t.Errorf("unexpected session_id file written for %s", tc.name)
				}
			}
			if _, err := os.Stat(missingDir); !os.IsNotExist(err) {
				t.Errorf("missingDir should not have been created")
			}
		})
	}
}

func TestHook_HeadlessQueryShortCircuit(t *testing.T) {
	rtDir := t.TempDir()
	t.Setenv("AIDE_RUNTIME_DIR", rtDir)
	t.Setenv("AIDE_HEADLESS_QUERY", "1")

	if err := runHookSessionTrack(strings.NewReader(`{"session_id":"should-not-write"}`)); err != nil {
		t.Fatalf("runHookSessionTrack returned error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rtDir, "session_id")); !os.IsNotExist(err) {
		t.Errorf("expected no session_id written when AIDE_HEADLESS_QUERY=1")
	}
}
