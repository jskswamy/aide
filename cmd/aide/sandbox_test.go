package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

func runSandboxCmd(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var buf bytes.Buffer
	cmd := sandboxCmd()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func runSandboxCmdFormat(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := sandboxCmd()
	output.RegisterFlag(cmd)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	if err != nil {
		return stdout.String() + stderr.String(), err
	}
	return stdout.String(), nil
}

func TestSandboxList_JSONFormat(t *testing.T) {
	_ = isolatedConfigDir(t)
	out, err := runSandboxCmdFormat(t, "list", "--format", "json")
	if err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out)
	}
	var got []sandboxProfileEntry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out)
	}
	found := false
	for _, e := range got {
		if e.Name == "default" {
			found = true
		}
	}
	if !found {
		t.Errorf("default profile missing: %s", out)
	}
}

func TestSandboxTypes_JSONFormat(t *testing.T) {
	out, err := runSandboxCmdFormat(t, "types", "--format", "json")
	if err != nil {
		t.Fatalf("execute: %v\noutput: %s", err, out)
	}
	var got []sandboxTypeEntry
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, out)
	}
	if len(got) != 3 {
		t.Fatalf("got %d entries, want 3: %+v", len(got), got)
	}
	if got[0].Type != "always" || !got[0].DefaultOn {
		t.Errorf("entries[0] = %+v", got[0])
	}
}

// writeClaudeAgentConfig writes a minimal global config declaring
// one context ("work", the default) using the given agent name.
func writeClaudeAgentConfig(t *testing.T, dir, agent string) {
	t.Helper()
	cfgDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: "+agent+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readAdditionalDirs(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	perms, _ := raw["permissions"].(map[string]interface{})
	rawDirs, _ := perms["additionalDirectories"].([]interface{})
	out := make([]string, 0, len(rawDirs))
	for _, d := range rawDirs {
		if s, ok := d.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestSandboxAllow_GrantsClaudeProjectDirectory(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	out, err := runSandboxCmd(t, "allow", "/repo/extra")
	if err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Added /repo/extra to claude's additionalDirectories") {
		t.Errorf("missing agent-grant confirmation; got:\n%s", out)
	}

	got := readAdditionalDirs(t, filepath.Join(dir, ".claude", "settings.local.json"))
	if len(got) != 1 || got[0] != "/repo/extra" {
		t.Fatalf("additionalDirectories = %v, want [/repo/extra]", got)
	}
}

func TestSandboxAllow_GlobalScope_WritesUserSettingsNotProject(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	out, err := runSandboxCmd(t, "allow", "/repo/extra", "--global")
	if err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}

	got := readAdditionalDirs(t, filepath.Join(dir, ".claude-work", "settings.json"))
	if len(got) != 1 || got[0] != "/repo/extra" {
		t.Fatalf("additionalDirectories = %v, want [/repo/extra]", got)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".claude", "settings.local.json")); statErr == nil {
		t.Errorf("global grant should not touch project settings.local.json")
	}
}

func TestSandboxAllow_NoAgentGrantFlagSkipsClaudeWrite(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	out, err := runSandboxCmd(t, "allow", "/repo/extra", "--no-agent-grant")
	if err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}
	if strings.Contains(out, "additionalDirectories") {
		t.Errorf("expected no agent-grant output with --no-agent-grant; got:\n%s", out)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".claude", "settings.local.json")); statErr == nil {
		t.Errorf("--no-agent-grant should not create Claude's settings.local.json")
	}
}

func TestSandboxAllow_UnsupportedAgentSkipsSilently(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "codex")

	out, err := runSandboxCmd(t, "allow", "/repo/extra")
	if err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}
	if strings.Contains(out, "additionalDirectories") {
		t.Errorf("codex has no DirectoryGranter; expected no agent-grant output, got:\n%s", out)
	}
}

// writeClaudeAgentConfigWithContext writes a global config declaring
// two contexts: the default "work" (plain claude), and a second named
// context using the given agent and a custom CLAUDE_CONFIG_DIR env value
// (tilde-prefixed, to exercise homepath expansion via resolveContextEnv).
func writeClaudeAgentConfigWithContext(t *testing.T, dir, contextName, agent, configDirEnv string) {
	t.Helper()
	cfgDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: "+agent+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	named := "agent: " + agent + "\nenv:\n  CLAUDE_CONFIG_DIR: " + configDirEnv + "\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", contextName+".yaml"), []byte(named), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSandboxAllow_ContextFlag_GrantsIntoNamedContextProfile(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfigWithContext(t, dir, "personal", "claude", "~/profile-personal")

	out, err := runSandboxCmd(t, "allow", "/repo/extra", "--global", "--profile", "personal")
	if err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Added /repo/extra to claude's additionalDirectories") {
		t.Errorf("missing agent-grant confirmation; got:\n%s", out)
	}

	// Grant must land in "personal"'s CLAUDE_CONFIG_DIR, not the default
	// ~/.claude used by the "work" context that cwd would otherwise
	// resolve to.
	got := readAdditionalDirs(t, filepath.Join(dir, "profile-personal", "settings.json"))
	if len(got) != 1 || got[0] != "/repo/extra" {
		t.Fatalf("additionalDirectories = %v, want [/repo/extra] under profile-personal", got)
	}
	if _, statErr := os.Stat(filepath.Join(dir, ".claude", "settings.json")); statErr == nil {
		t.Errorf("--profile personal should not write to the default ~/.claude/settings.json")
	}
}

func TestSandboxDeny_RevokesClaudeProjectDirectory(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	if out, err := runSandboxCmd(t, "allow", "/repo/extra/sub"); err != nil {
		t.Fatalf("sandbox allow: %v\n%s", err, out)
	}

	out, err := runSandboxCmd(t, "deny", "/repo/extra")
	if err != nil {
		t.Fatalf("sandbox deny: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Removed /repo/extra from claude's additionalDirectories") {
		t.Errorf("missing agent-revoke confirmation; got:\n%s", out)
	}

	got := readAdditionalDirs(t, filepath.Join(dir, ".claude", "settings.local.json"))
	if len(got) != 0 {
		t.Fatalf("additionalDirectories = %v, want empty (nested grant should be revoked)", got)
	}
}

// aide sandbox test must print what a profile launch applies: the
// profile's own Claude config dir, not the profile-less default.
func TestSandboxTest_ProfileUsesItsOwnClaudeConfigDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	yaml := "profiles:\n" +
		"  verify-a:\n    agent: claude\n    config_dir_name: verify-a\n" +
		"  verify-b:\n    agent: claude\n    config_dir_name: verify-b\n" +
		"default_profile: verify-a\n"
	writeSplitTestConfig(t, filepath.Join(dir, "xdg", "aide"), yaml)

	out, err := runSandboxCmd(t, "test", "--profile", "verify-b")
	if err != nil {
		t.Fatalf("sandbox test: %v\n%s", err, out)
	}
	if !strings.Contains(out, filepath.Join(dir, ".claude-verify-b")) {
		t.Errorf("profile's config dir missing from sandbox profile:\n%s", out)
	}
	for _, other := range []string{".claude-verify-a", filepath.Join(".config", "aide", "claude")} {
		if strings.Contains(out, other) {
			t.Errorf("sandbox profile for verify-b grants %s:\n%s", other, out)
		}
	}
}

// An agents: alias of claude gets claude's sandbox module, so the
// profile's own config dir is granted as for claude itself.
func TestSandboxTest_AgentAliasGetsHarnessModule(t *testing.T) {
	dir := isolatedConfigDir(t)
	yaml := "agents:\n  work-claude:\n    binary: claude\n" +
		"profiles:\n" +
		"  verify-b:\n    agent: work-claude\n    config_dir_name: verify-b\n" +
		"default_profile: verify-b\n"
	writeSplitTestConfig(t, filepath.Join(dir, "xdg", "aide"), yaml)

	out, err := runSandboxCmd(t, "test", "--profile", "verify-b")
	if err != nil {
		t.Fatalf("sandbox test: %v\n%s", err, out)
	}
	if !strings.Contains(out, filepath.Join(dir, ".claude-verify-b")) {
		t.Errorf("alias profile's claude config dir missing from sandbox profile:\n%s", out)
	}
}

func TestSandboxTestAndShow_ProtectBothXDGAndDefaultHomeAideDirs(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	xdgConfig := filepath.Join(dir, "xdg")
	xdgState := filepath.Join(dir, "xdg-state")
	xdgData := filepath.Join(dir, "xdg-data")
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_STATE_HOME", xdgState)
	t.Setenv("XDG_DATA_HOME", xdgData)

	out, err := runSandboxCmd(t, "test")
	if err != nil {
		t.Fatalf("sandbox test: %v\n%s", err, out)
	}
	wantAll := []string{
		filepath.Join(xdgState, "aide"),
		filepath.Join(dir, ".local", "state", "aide"),
		filepath.Join(xdgConfig, "aide", "secrets"),
		filepath.Join(dir, ".config", "aide", "secrets"),
		filepath.Join(xdgData, "aide"),
		filepath.Join(dir, ".local", "share", "aide"),
		filepath.Join(xdgConfig, "aide"),
		filepath.Join(dir, ".config", "aide"),
	}
	for _, want := range wantAll {
		if !strings.Contains(out, want) {
			t.Errorf("sandbox test missing protected path %q in:\n%s", want, out)
		}
	}

	showOut, err := runSandboxCmdFormat(t, "show", "--format", "json")
	if err != nil {
		t.Fatalf("sandbox show: %v\n%s", err, showOut)
	}
	var got sandboxShowResult
	if err := json.Unmarshal([]byte(showOut), &got); err != nil {
		t.Fatalf("unmarshal sandbox show: %v\n%s", err, showOut)
	}
	deniedSet := make(map[string]bool, len(got.Denied))
	for _, e := range got.Denied {
		deniedSet[e.Path] = true
	}
	for _, want := range []string{
		filepath.Join(xdgState, "aide"),
		filepath.Join(dir, ".local", "state", "aide"),
		filepath.Join(xdgConfig, "aide", "secrets"),
		filepath.Join(dir, ".config", "aide", "secrets"),
	} {
		if !deniedSet[want] {
			t.Errorf("sandbox show denied missing %q; got %+v", want, got.Denied)
		}
	}
}

func TestSandboxTestAndShow_ApplyNeverAllow(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	secretPath := filepath.Join(dir, "never-secret.txt")
	if err := os.WriteFile(secretPath, []byte("SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	aideDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(aideDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sandboxYAML := "never_allow:\n  - " + secretPath + "\n"
	if err := os.WriteFile(filepath.Join(aideDir, "sandbox.yaml"), []byte(sandboxYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runSandboxCmd(t, "test")
	if err != nil {
		t.Fatalf("sandbox test: %v\n%s", err, out)
	}
	resolvedSecret := seatbelt.ResolveOrSelf(secretPath)
	switch runtime.GOOS {
	case "darwin":
		if !strings.Contains(out, "(deny file-read-data (literal \""+secretPath+"\"))") &&
			!strings.Contains(out, "(deny file-read-data (literal \""+resolvedSecret+"\"))") {
			t.Errorf("sandbox test missing never_allow read deny for %q:\n%s", secretPath, out)
		}
		if !strings.Contains(out, "(deny file-write* (literal \""+secretPath+"\"))") &&
			!strings.Contains(out, "(deny file-write* (literal \""+resolvedSecret+"\"))") {
			t.Errorf("sandbox test missing never_allow write deny for %q:\n%s", secretPath, out)
		}
	case "linux":
		_, deniedSection, ok := strings.Cut(out, "## Denied paths")
		if !ok {
			t.Fatalf("sandbox test missing Denied paths section:\n%s", out)
		}
		if next, _, found := strings.Cut(deniedSection, "\n## "); found {
			deniedSection = next
		}
		if !strings.Contains(deniedSection, secretPath) && !strings.Contains(deniedSection, resolvedSecret) {
			t.Errorf("sandbox test Denied paths missing never_allow entry %q:\n%s", secretPath, deniedSection)
		}
	}

	showOut, err := runSandboxCmdFormat(t, "show", "--format", "json")
	if err != nil {
		t.Fatalf("sandbox show: %v\n%s", err, showOut)
	}
	var got sandboxShowResult
	if err := json.Unmarshal([]byte(showOut), &got); err != nil {
		t.Fatalf("unmarshal sandbox show: %v\n%s", err, showOut)
	}
	found := false
	for _, e := range got.Denied {
		if e.Path == secretPath || e.Path == resolvedSecret {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("sandbox show denied missing never_allow path %q; got %+v", secretPath, got.Denied)
	}
}

func TestSandboxAllowAndDenyEnv_CLI(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeClaudeAgentConfig(t, dir, "claude")

	// 1. Global allow --env works for exact provider secret (GEMINI_API_KEY).
	out, err := runSandboxCmd(t, "allow", "--env", "--global", "GEMINI_API_KEY")
	if err != nil {
		t.Fatalf("sandbox allow --env --global GEMINI_API_KEY: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Added GEMINI_API_KEY to env_allow") {
		t.Errorf("unexpected output: %s", out)
	}

	// Verify sandbox show displays EnvAllow.
	showOut, err := runSandboxCmd(t, "show")
	if err != nil {
		t.Fatalf("sandbox show: %v\n%s", err, showOut)
	}
	if !strings.Contains(showOut, "EnvAllow:") || !strings.Contains(showOut, "GEMINI_API_KEY") {
		t.Errorf("sandbox show missing EnvAllow GEMINI_API_KEY:\n%s", showOut)
	}

	// 2. Project-level allow --env rejects provider/cloud credentials with --global hint.
	if _, err := runSandboxCmd(t, "allow", "--env", "GEMINI_API_KEY"); err == nil || !strings.Contains(err.Error(), "--global") {
		t.Errorf("expected project-level allow --env GEMINI_API_KEY to fail with --global hint, got: %v", err)
	}

	// 3. Project-level allow --env accepts non-credential variables and supports --remove.
	if out, err := runSandboxCmd(t, "allow", "--env", "APP_ENV"); err != nil {
		t.Fatalf("sandbox allow --env APP_ENV: %v\n%s", err, out)
	}
	if out, err := runSandboxCmd(t, "allow", "--env", "--remove", "APP_ENV"); err != nil {
		t.Fatalf("sandbox allow --env --remove APP_ENV: %v\n%s", err, out)
	}
	if _, err := runSandboxCmd(t, "allow", "--env", "--remove", "APP_ENV"); err == nil {
		t.Errorf("expected removing absent project env_allow APP_ENV to fail")
	}
	if out, err := runSandboxCmd(t, "deny", "--env", "PROJ_SECRET_*"); err != nil {
		t.Fatalf("sandbox deny --env PROJ_SECRET_*: %v\n%s", err, out)
	}
	if out, err := runSandboxCmd(t, "deny", "--env", "--remove", "PROJ_SECRET_*"); err != nil {
		t.Fatalf("sandbox deny --env --remove PROJ_SECRET_*: %v\n%s", err, out)
	}

	// 4. Pinned variables are rejected even with --global.
	if _, err := runSandboxCmd(t, "allow", "--env", "--global", "SOPS_AGE_KEY"); err == nil || !strings.Contains(err.Error(), "pinned") {
		t.Errorf("expected SOPS_AGE_KEY to be rejected as pinned, got: %v", err)
	}

	// 5. --env and --write cannot be combined.
	if _, err := runSandboxCmd(t, "allow", "--env", "--write", "--global", "FOO"); err == nil {
		t.Errorf("expected --env --write to fail")
	}

	// 6. Remove from env_allow works.
	if out, err := runSandboxCmd(t, "allow", "--env", "--remove", "--global", "GEMINI_API_KEY"); err != nil {
		t.Fatalf("sandbox allow --env --remove --global GEMINI_API_KEY: %v\n%s", err, out)
	}

	// 7. Deny --env adds and removes env_deny.
	if out, err := runSandboxCmd(t, "deny", "--env", "--global", "SECRET_*"); err != nil {
		t.Fatalf("sandbox deny --env --global SECRET_*: %v\n%s", err, out)
	}
	showOut, err = runSandboxCmd(t, "show")
	if err != nil {
		t.Fatalf("sandbox show: %v\n%s", err, showOut)
	}
	if !strings.Contains(showOut, "EnvDeny:") || !strings.Contains(showOut, "SECRET_*") {
		t.Errorf("sandbox show missing EnvDeny SECRET_*:\n%s", showOut)
	}
	if out, err := runSandboxCmd(t, "deny", "--env", "--remove", "--global", "SECRET_*"); err != nil {
		t.Fatalf("sandbox deny --env --remove --global SECRET_*: %v\n%s", err, out)
	}
}

func TestSandboxEdit_EnvFlags(t *testing.T) {
	dir := isolatedConfigDir(t)
	aideDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(filepath.Join(aideDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "config.yaml"), []byte("agents:\n  claude:\n    binary: claude\ndefault_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "sandbox.yaml"), []byte("sandboxes:\n  custom:\n    network:\n      mode: outbound\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: custom\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := runSandboxCmd(t, "edit", "custom", "--add-env-allow", "GEMINI_API_KEY", "--add-env-deny", "LEAK_*"); err != nil {
		t.Fatalf("sandbox edit add env: %v\n%s", err, out)
	}
	showOut, err := runSandboxCmdFormat(t, "show", "--format", "json")
	if err != nil {
		t.Fatalf("sandbox show json: %v\n%s", err, showOut)
	}
	var got sandboxShowResult
	if err := json.Unmarshal([]byte(showOut), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.EnvAllow) != 1 || got.EnvAllow[0] != "GEMINI_API_KEY" {
		t.Errorf("EnvAllow = %v, want [GEMINI_API_KEY]", got.EnvAllow)
	}
	if len(got.EnvDeny) != 1 || got.EnvDeny[0] != "LEAK_*" {
		t.Errorf("EnvDeny = %v, want [LEAK_*]", got.EnvDeny)
	}

	if _, err := runSandboxCmd(t, "edit", "custom", "--add-env-allow", "OSC7577_TOKEN"); err == nil {
		t.Errorf("expected pinned OSC7577_TOKEN to be rejected by sandbox edit")
	}

	if out, err := runSandboxCmd(t, "edit", "custom", "--remove-env-allow", "GEMINI_API_KEY", "--remove-env-deny", "LEAK_*"); err != nil {
		t.Fatalf("sandbox edit remove env: %v\n%s", err, out)
	}

	// Global sandbox allow/deny must reject profiles using a named sandbox instead of wiping it.
	if _, err := runSandboxCmd(t, "allow", "--env", "--global", "GEMINI_API_KEY"); err == nil || !strings.Contains(err.Error(), "aide sandbox edit custom --add-env-allow") {
		t.Errorf("expected named sandbox error for allow --global --env, got: %v", err)
	}
	if _, err := runSandboxCmd(t, "deny", "--env", "--global", "LEAK_*"); err == nil || !strings.Contains(err.Error(), "aide sandbox edit custom --add-env-deny") {
		t.Errorf("expected named sandbox error for deny --global --env, got: %v", err)
	}
}

func TestSandboxShow_FiltersEnvAllowByDenyAndNeverAllow(t *testing.T) {
	dir := isolatedConfigDir(t)
	aideDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(filepath.Join(aideDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "config.yaml"), []byte("agents:\n  claude:\n    binary: claude\ndefault_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "sandbox.yaml"), []byte("never_allow_env:\n  - BLOCKED_GLOBAL\nscrub_env:\n  - SCRUBBED_VAR\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profileYAML := `agent: claude
capabilities: [aws]
sandbox:
  env_allow: [KEEP_ME, BLOCKED_GLOBAL, DENIED_VAR, SCRUBBED_VAR, OSC7577_TOKEN]
  env_deny: [DENIED_VAR, AWS_SECRET_ACCESS_KEY]
`
	if err := os.WriteFile(filepath.Join(aideDir, "profiles", "default.yaml"), []byte(profileYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	showOut, err := runSandboxCmdFormat(t, "show", "--format", "json")
	if err != nil {
		t.Fatalf("sandbox show json: %v\n%s", err, showOut)
	}
	var got sandboxShowResult
	if err := json.Unmarshal([]byte(showOut), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, want := range []string{"KEEP_ME", "AWS_PROFILE"} {
		if !slices.Contains(got.EnvAllow, want) {
			t.Errorf("EnvAllow missing %q: %v", want, got.EnvAllow)
		}
	}
	for _, drop := range []string{"BLOCKED_GLOBAL", "DENIED_VAR", "AWS_SECRET_ACCESS_KEY", "SCRUBBED_VAR", "OSC7577_TOKEN"} {
		if slices.Contains(got.EnvAllow, drop) {
			t.Errorf("EnvAllow should filter out blocked/denied/scrubbed/pinned %q: %v", drop, got.EnvAllow)
		}
	}
}

func TestSandboxAllow_GlobalOnBuiltinDefaultRefPromotesToInline(t *testing.T) {
	dir := isolatedConfigDir(t)
	aideDir := filepath.Join(dir, "xdg", "aide")
	if err := os.MkdirAll(filepath.Join(aideDir, "profiles"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "config.yaml"), []byte("agents:\n  claude:\n    binary: claude\ndefault_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(aideDir, "profiles", "default.yaml"), []byte("agent: claude\nsandbox: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if out, err := runSandboxCmd(t, "allow", "--env", "--global", "GEMINI_API_KEY"); err != nil {
		t.Fatalf("allow --env --global on sandbox: default should promote cleanly, got: %v\n%s", err, out)
	}
}
