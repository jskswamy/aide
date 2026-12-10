package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/output"
	"github.com/jskswamy/aide/internal/trust"
	"github.com/jskswamy/aide/internal/tui"
)

func boolPtrST(b bool) *bool { return &b }

// runStatuslineInstall executes `aide statusline claude --install [args...]`
// and returns stdout and any error.
func runStatuslineInstall(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := statuslineAgentCmd("claude")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(append([]string{"--install"}, args...))
	err := cmd.Execute()
	return buf.String(), err
}

// runStatuslineRemove executes `aide statusline claude --remove [args...]`.
func runStatuslineRemove(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := statuslineAgentCmd("claude")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(append([]string{"--remove"}, args...))
	err := cmd.Execute()
	return buf.String(), err
}

// writeStatuslineConfig writes a config.yaml with a context that has a given
// agent. Pass profile="" for a context without a profile.
func writeStatuslineConfig(t *testing.T, dir, contextName, agent, profile string) {
	t.Helper()
	var b strings.Builder
	b.WriteString("contexts:\n  ")
	b.WriteString(contextName)
	b.WriteString(":\n    agent: ")
	b.WriteString(agent)
	b.WriteString("\n    match:\n      - path: /never/matches\n")
	if profile != "" {
		b.WriteString("    profile: ")
		b.WriteString(profile)
		b.WriteString("\n")
	}
	path := filepath.Join(dir, "xdg", "aide", "config.yaml")
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readSettingsJSON reads settings.json at path and returns the parsed map.
func readSettingsJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	return m
}

func TestStatuslineInstall_DefaultContext_WritesToSandboxedClaudeDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "")

	out, err := runStatuslineInstall(t, "--profile", "work")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Installed") {
		t.Errorf("expected Installed in output, got: %s", out)
	}

	settings := readSettingsJSON(t, filepath.Join(dir, ".claude-work", "settings.json"))
	sl, _ := settings["statusLine"].(map[string]any)
	if sl["command"] != "aide statusline claude" {
		t.Errorf("statusLine.command = %v, want aide statusline claude", sl["command"])
	}
}

func TestStatuslineInstall_UnsandboxedContext_WritesToDefaultClaudeDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	cfg := "contexts:\n  work:\n    agent: claude\n    sandbox: false\n    match:\n      - path: /never/matches\n"
	if err := os.WriteFile(filepath.Join(dir, "xdg", "aide", "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := runStatuslineInstall(t, "--profile", "work"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}

	settings := readSettingsJSON(t, filepath.Join(dir, ".claude-work", "settings.json"))
	if _, ok := settings["statusLine"]; !ok {
		t.Errorf("statusLine not written to ~/.claude-work for an unsandboxed context")
	}
}

func TestStatuslineInstall_ExportedConfigDir_WritesThere(t *testing.T) {
	dir := isolatedConfigDir(t)
	exported := filepath.Join(dir, "claude-elsewhere")
	cfg := fmt.Sprintf("contexts:\n  work:\n    agent: claude\n    env:\n      CLAUDE_CONFIG_DIR: %s\n    match:\n      - path: /never/matches\n", exported)
	if err := os.WriteFile(filepath.Join(dir, "xdg", "aide", "config.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}

	if out, err := runStatuslineInstall(t, "--profile", "work"); err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}

	settings := readSettingsJSON(t, filepath.Join(exported, "settings.json"))
	if _, ok := settings["statusLine"]; !ok {
		t.Errorf("statusLine not written to CLAUDE_CONFIG_DIR")
	}
}

func TestStatuslineInstall_ProfileContext_WritesToProfileDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "work")

	out, err := runStatuslineInstall(t, "--profile", "work")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Installed") {
		t.Errorf("expected Installed in output, got: %s", out)
	}

	// Profile "work" → CLAUDE_CONFIG_DIR = ~/.claude-work
	profileSettings := filepath.Join(dir, ".claude-work", "settings.json")
	settings := readSettingsJSON(t, profileSettings)
	sl, _ := settings["statusLine"].(map[string]any)
	if sl["command"] != "aide statusline claude" {
		t.Errorf("statusLine.command = %v, want aide statusline claude", sl["command"])
	}

	// Must NOT touch the default ~/.claude/settings.json
	if _, err := os.Stat(filepath.Join(dir, ".claude", "settings.json")); err == nil {
		t.Error("default ~/.claude/settings.json was written but should not have been")
	}
}

func TestStatuslineInstall_UnknownContext_ReturnsError(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "")

	_, err := runStatuslineInstall(t, "--profile", "nonexistent")
	if err == nil {
		t.Error("expected error for unknown context, got nil")
	}
}

func TestStatuslineRemove_ProfileContext_RemovesFromProfileDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "work")

	// Install first.
	if _, err := runStatuslineInstall(t, "--profile", "work"); err != nil {
		t.Fatalf("install: %v", err)
	}

	out, err := runStatuslineRemove(t, "--profile", "work")
	if err != nil {
		t.Fatalf("remove: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Removed") {
		t.Errorf("expected Removed in output, got: %s", out)
	}

	// Key should be gone.
	settings := readSettingsJSON(t, filepath.Join(dir, ".claude-work", "settings.json"))
	if _, ok := settings["statusLine"]; ok {
		t.Error("statusLine key still present after remove")
	}
}

func TestStatuslineInstall_AlreadyInstalled_ReportsNoOp(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "")

	if _, err := runStatuslineInstall(t, "--profile", "work"); err != nil {
		t.Fatalf("first install: %v", err)
	}
	out, err := runStatuslineInstall(t, "--profile", "work")
	if err != nil {
		t.Fatalf("second install: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Already installed") {
		t.Errorf("expected Already installed, got: %s", out)
	}
}

func TestRenderStatusline_AllModulesDefault(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "k8s,docker",
		"AIDE_TRUST":        "trusted",
		"AIDE_CONTEXT":      "my-project",
	}
	got := renderStatusline(cfg, env)
	want := "🔒 | 🌐 | ⚡ k8s,docker | 📁 my-project"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_ContextModulePrefersProfile(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"profile and context", map[string]string{"AIDE_PROFILE": "work", "AIDE_CONTEXT": "work"}, "📁 work"},
		{"profile only", map[string]string{"AIDE_PROFILE": "work"}, "📁 work"},
		{"context only (older aide)", map[string]string{"AIDE_CONTEXT": "legacy"}, "📁 legacy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderModule("context", cfg, tc.env); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func TestEnvForRender_IncludesProfile(t *testing.T) {
	t.Setenv("AIDE_PROFILE", "work")
	if got := envForRender()["AIDE_PROFILE"]; got != "work" {
		t.Errorf("envForRender AIDE_PROFILE = %q, want work", got)
	}
}

func TestRenderStatusline_UntrustedShowsTrust(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "untrusted",
	}
	got := renderStatusline(cfg, env)
	want := "🔒 | 🌐 | ⚠️"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_AutoApprovePrepended(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
		"AIDE_AUTO_APPROVE": "1",
	}
	got := renderStatusline(cfg, env)
	want := "🚨 | 🔒 | 🌐"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_DisabledModuleSkipped(t *testing.T) {
	project := &config.StatuslineConfig{
		Network: &config.ModuleConfig{Disabled: boolPtrST(true)},
	}
	cfg := config.ResolveStatusline(nil, project)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "🔒"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_SandboxOff(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "off",
		"AIDE_NETWORK_MODE": "unrestricted",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "🔓 | 🌍"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_EmptyCapHidesModule(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "🔒 | 🌐"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_CustomOrderRespected(t *testing.T) {
	project := &config.StatuslineConfig{
		Order: []string{"network", "sandbox"},
	}
	cfg := config.ResolveStatusline(nil, project)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "🌐 | 🔒"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func TestRenderStatusline_EmptyResultWhenAllHidden(t *testing.T) {
	project := &config.StatuslineConfig{
		Order: []string{},
	}
	cfg := config.ResolveStatusline(nil, project)
	got := renderStatusline(cfg, map[string]string{})
	if got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestRenderStatusline_SandboxUnmanagedWhenEnvAbsent(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "💀 | 🌐"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderStatusline_NetworkUnmanagedWhenEnvAbsent(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX": "on",
		"AIDE_CAPS":    "",
		"AIDE_TRUST":   "trusted",
	}
	got := renderStatusline(cfg, env)
	want := "🔒 | 🌫️"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderStatusline_BothUnmanagedWhenNoAideEnvAtAll(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	got := renderStatusline(cfg, map[string]string{})
	want := "💀 | 🌫️"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestEnvForRender_AbsentVarOmittedFromMap(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "on")
	if orig, ok := os.LookupEnv("AIDE_NETWORK_MODE"); ok {
		_ = os.Unsetenv("AIDE_NETWORK_MODE")
		t.Cleanup(func() { _ = os.Setenv("AIDE_NETWORK_MODE", orig) })
	}
	env := envForRender()
	if _, ok := env["AIDE_SANDBOX"]; !ok {
		t.Error("AIDE_SANDBOX should be present in map when set")
	}
	if _, ok := env["AIDE_NETWORK_MODE"]; ok {
		t.Error("AIDE_NETWORK_MODE should be absent from map when unset")
	}
}

func TestRenderStatuslineModules_SingleModuleBareOutput(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "k8s,docker",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatuslineModules(cfg, env, []string{"caps"})
	want := "⚡ k8s,docker"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderStatuslineModules_MultipleModulesPreserveConfiguredOrder(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "",
		"AIDE_TRUST":        "trusted",
	}
	// Requested as network,sandbox but cfg.Order is sandbox,network,...
	got := renderStatuslineModules(cfg, env, []string{"network", "sandbox"})
	want := "🔒 | 🌐"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderStatuslineModules_EmptyModulesIsFullCombinedOutput(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_CAPS":         "k8s",
		"AIDE_TRUST":        "trusted",
	}
	got := renderStatuslineModules(cfg, env, nil)
	want := renderStatusline(cfg, env)
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRenderStatuslineModules_AutoApproveOnlyWhenRequested(t *testing.T) {
	cfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_AUTO_APPROVE": "1",
	}
	got := renderStatuslineModules(cfg, env, []string{"auto_approve"})
	want := "🚨"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}

	gotSandboxOnly := renderStatuslineModules(cfg, env, []string{"sandbox"})
	wantSandboxOnly := "🔒"
	if gotSandboxOnly != wantSandboxOnly {
		t.Errorf("got %q, want %q (auto_approve must not leak in when not requested)", gotSandboxOnly, wantSandboxOnly)
	}
}

// withPipedStdin replaces os.Stdin with a pipe pre-loaded with data,
// restoring the original on test cleanup. Simulates Claude Code piping
// statusline JSON to aide statusline's render mode.
func withPipedStdin(t *testing.T, data string) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdin
	os.Stdin = r
	done := make(chan struct{})
	t.Cleanup(func() {
		os.Stdin = orig
		_ = r.Close()
		<-done
	})
	go func() {
		defer close(done)
		_, _ = w.WriteString(data)
		_ = w.Close()
	}()
}

func TestRunStatusline_BareCommandAutoDetectsAndRenders(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_PROFILE", "")
	t.Setenv("AIDE_GATEWAY", "")
	t.Setenv("AIDE_AGENT", "claude")
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	got := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(got, "aide │ sandboxed · outbound") {
		t.Errorf("got %q, want prefix %q", got, "aide │ sandboxed · outbound")
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("NO_COLOR=1 emitted ANSI escape: %q", got)
	}
}

func TestRunStatusline_ModuleFlagRepeatable(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	// Same AIDE_AGENT pin as above — no --agent flag here either.
	t.Setenv("AIDE_AGENT", "claude")
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--module", "sandbox", "--module", "network"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	got := strings.TrimSpace(buf.String())
	want := "🔒 | 🌐"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRunStatusline_JSONFormat(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_PROFILE", "")
	t.Setenv("AIDE_GATEWAY", "")
	t.Setenv("AIDE_AGENT", "claude")
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}

	var got statuslineResult
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v\noutput: %s", err, buf.String())
	}
	if !strings.HasPrefix(got.Line, "aide │ sandboxed · outbound") {
		t.Errorf("Line = %q, want prefix %q", got.Line, "aide │ sandboxed · outbound")
	}
	if strings.Contains(got.Line, "\x1b") {
		t.Errorf("JSON Line emitted ANSI escape: %q", got.Line)
	}
}

func TestRunStatusline_KnownHarnessesRenderAndUnknownAgentErrors(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_PROFILE", "")
	t.Setenv("AIDE_GATEWAY", "")

	for _, harnessName := range []string{"gemini", "codex", "opencode"} {
		withPipedStdin(t, `{}`)
		cmd := statuslineCmd()
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		cmd.SetArgs([]string{"--agent", harnessName})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("expected %s render to succeed, got err: %v", harnessName, err)
		}
		if !strings.Contains(buf.String(), "aide │ sandboxed · outbound") {
			t.Errorf("%s render output = %q", harnessName, buf.String())
		}
	}

	withPipedStdin(t, `{}`)
	cmdBad := statuslineCmd()
	var bufBad bytes.Buffer
	cmdBad.SetOut(&bufBad)
	cmdBad.SetErr(&bufBad)
	cmdBad.SetArgs([]string{"--agent", "unknown-agent"})
	err := cmdBad.Execute()
	if err == nil {
		t.Fatal("expected error for unknown-agent")
	}
	if !strings.Contains(err.Error(), "unknown-agent") {
		t.Errorf("error should mention unknown-agent, got: %v", err)
	}
}

func TestRunStatusline_ClaudeSubcommandStillWorksUnmodified(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "off")
	t.Setenv("AIDE_NETWORK_MODE", "unrestricted")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_PROFILE", "")
	t.Setenv("AIDE_GATEWAY", "")
	withPipedStdin(t, `{}`)

	cmd := statuslineAgentCmd("claude")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	got := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(got, "aide │ unsandboxed · unrestricted") {
		t.Errorf("got %q, want prefix %q", got, "aide │ unsandboxed · unrestricted")
	}
}

func TestRunStatusline_TTYRendersPreviewInsteadOfHelpText(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_PROFILE", "")
	t.Setenv("AIDE_GATEWAY", "")
	t.Setenv("AIDE_AGENT", "claude")

	var buf bytes.Buffer
	cmd := statuslineAgentCmd("claude")
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	err := runStatuslineRenderWithStdin(cmd, "claude", nil, true, strings.NewReader(""), "")
	if err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	got := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(got, "aide default │ sandboxed · outbound") {
		t.Errorf("got %q, want prefix %q", got, "aide default │ sandboxed · outbound")
	}
	if strings.Contains(buf.String(), "Render aide session state as a statusline") {
		t.Error("old help text should no longer be printed")
	}
}

func TestRunStatusline_Help_PrintsFlagUsage(t *testing.T) {
	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	out := buf.String()
	if !strings.Contains(out, "--module") || !strings.Contains(out, "--install") {
		t.Errorf("expected cobra flag usage in --help output, got: %s", out)
	}
}

func TestRunStatusline_PositionalHarnessRendersAndUnknownErrors(t *testing.T) {
	isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")

	withPipedStdin(t, `{"session_id":"abc"}`)
	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"gemini"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected positional gemini render to succeed, got: %v", err)
	}

	withPipedStdin(t, `{"session_id":"abc"}`)
	cmdErr := statuslineCmd()
	var bufErr bytes.Buffer
	cmdErr.SetOut(&bufErr)
	cmdErr.SetErr(&bufErr)
	cmdErr.SetArgs([]string{"bogus-agent"})
	err := cmdErr.Execute()
	if err == nil {
		t.Fatalf("expected error for unknown positional agent, got output: %s", bufErr.String())
	}
	if !strings.Contains(err.Error(), "bogus-agent") {
		t.Errorf("error should mention bogus-agent, got: %v", err)
	}
}

func TestRunStatusline_UnknownPositionalAgent_InstallHonorsPositional(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "")

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"gemini", "--install", "--profile", "work"})
	err := cmd.Execute()
	if err != nil {
		t.Fatalf("expected positional agent to be honored for --install, got error: %v\n%s", err, buf.String())
	}
	settings := readSettingsJSON(t, filepath.Join(dir, ".claude-work", "settings.json"))
	sl, _ := settings["statusLine"].(map[string]any)
	if sl["command"] != "aide statusline gemini" {
		t.Errorf("statusLine.command = %v, want %q", sl["command"], "aide statusline gemini")
	}
}

func TestRunStatusline_UnknownModule_Errors(t *testing.T) {
	withPipedStdin(t, `{"session_id":"abc"}`)
	cmd := statuslineAgentCmd("claude")
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--module", "bogus"})
	err := cmd.Execute()
	if err == nil {
		t.Fatalf("expected error for unknown module, got success with output: %s", buf.String())
	}
	if !strings.Contains(err.Error(), "bogus") {
		t.Errorf("error should mention bogus, got: %v", err)
	}
	for _, name := range validStatuslineModules {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error should list valid module %q, got: %v", name, err)
		}
	}
}

func TestRunStatusline_ExplicitContext_PreviewsSimulatedSession(t *testing.T) {
	dir := isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	writeStatuslineConfig(t, dir, "work", "claude", "")

	// Real ambient AIDE_* env is deliberately hostile/absent — an
	// explicit --context request must simulate the named context's
	// session instead of reading (or falling back to) real env vars.
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--profile", "work"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v\n%s", err, buf.String())
	}
	got := strings.TrimSpace(buf.String())
	if !strings.HasPrefix(got, "aide work │ sandboxed · outbound") {
		t.Errorf("got %q, want prefix %q", got, "aide work │ sandboxed · outbound")
	}
}

func TestRunStatusline_ExplicitContext_UnknownNameErrors(t *testing.T) {
	dir := isolatedConfigDir(t)
	writeStatuslineConfig(t, dir, "work", "claude", "")
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--profile", "nonexistent"})
	err := cmd.Execute()
	if err == nil {
		t.Fatalf("expected error for unknown context, got success with output: %s", buf.String())
	}
	if !strings.Contains(err.Error(), "nonexistent") {
		t.Errorf("error should mention nonexistent, got: %v", err)
	}
}

func TestRunStatusline_ExplicitContext_AgentFromContextWhenNoAgentFlag(t *testing.T) {
	dir := isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	writeStatuslineConfig(t, dir, "work", "gemini", "")
	withPipedStdin(t, `{"session_id":"abc"}`)

	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{"--profile", "work"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("expected gemini profile statusline render to succeed, got: %v", err)
	}
	if !strings.Contains(buf.String(), "aide work │ sandboxed · outbound") {
		t.Errorf("got %q", buf.String())
	}
}

func TestRenderStatusline_GatewayModuleStatesAndEnablement(t *testing.T) {
	// 1. Default config has gateway disabled.
	defaultCfg := config.ResolveStatusline(nil, nil)
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound",
		"AIDE_GATEWAY":      "corp",
	}
	if got := renderStatusline(defaultCfg, env); got != "🔒 | 🌐" {
		t.Errorf("default (gateway disabled) = %q, want %q", got, "🔒 | 🌐")
	}

	// 2. Enabled via gateway.disabled: false -> renders ⇄corp, ⇄login, ⇄?, or omits when empty.
	enabledCfg := config.ResolveStatusline(&config.StatuslineConfig{
		Gateway: &config.ModuleConfig{Disabled: boolPtrST(false)},
	}, nil)
	for _, tc := range []struct {
		gw   string
		want string
	}{
		{gw: "corp", want: "🔒 | 🌐 | ⇄corp"},
		{gw: "login", want: "🔒 | 🌐 | ⇄login"},
		{gw: "none", want: "🔒 | 🌐 | ⇄login"},
		{gw: "?", want: "🔒 | 🌐 | ⇄?"},
		{gw: "unset", want: "🔒 | 🌐 | ⇄?"},
		{gw: "", want: "🔒 | 🌐"},
	} {
		t.Run("val_"+tc.gw, func(t *testing.T) {
			e := map[string]string{
				"AIDE_SANDBOX":      "on",
				"AIDE_NETWORK_MODE": "outbound",
				"AIDE_GATEWAY":      tc.gw,
			}
			if got := renderStatusline(enabledCfg, e); got != tc.want {
				t.Errorf("renderStatusline(AIDE_GATEWAY=%q) = %q, want %q", tc.gw, got, tc.want)
			}
		})
	}

	// 3. Enabled via statusline.order containing "gateway".
	orderCfg := config.ResolveStatusline(&config.StatuslineConfig{
		Order: []string{"sandbox", "gateway"},
	}, nil)
	if got := renderStatusline(orderCfg, env); got != "🔒 | ⇄corp" {
		t.Errorf("order-enabled gateway = %q, want %q", got, "🔒 | ⇄corp")
	}

	// 4. Requested via --module gateway even when default config has gateway disabled.
	if got := renderStatuslineModules(defaultCfg, env, []string{"gateway"}); got != "⇄corp" {
		t.Errorf("--module gateway on defaultCfg = %q, want %q", got, "⇄corp")
	}
}

func TestRunStatusline_PipedGatewayEnvAndPassiveFallback(t *testing.T) {
	dir := isolatedConfigDir(t)
	cfgYAML := `
statusline:
  gateway:
    disabled: false
default_context: default
contexts:
  default:
    agent: claude
    gateways:
      corp:
        url: https://gw.example.com/v1
        api: anthropic-messages
        store: work
        key: k
  work:
    agent: claude
    gateways:
      corp:
        url: https://gw.example.com/v1
        api: anthropic-messages
        store: work
        key: k
    gateway_choice:
      claude: corp
`
	cfgPath := filepath.Join(dir, "xdg", "aide", "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_AGENT", "claude")

	// Case A: AIDE_GATEWAY is absent from env, AIDE_PROFILE=work -> passive fallback resolves ⇄corp.
	if orig, ok := os.LookupEnv("AIDE_GATEWAY"); ok {
		_ = os.Unsetenv("AIDE_GATEWAY")
		t.Cleanup(func() { _ = os.Setenv("AIDE_GATEWAY", orig) })
	}
	t.Setenv("AIDE_PROFILE", "work")
	withPipedStdin(t, `{"session_id":"abc"}`)
	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute fallback work: %v\n%s", err, buf.String())
	}
	if got, want := strings.TrimSpace(buf.String()), "🔒 | 🌐 | 📁 work | ⇄corp"; got != want {
		t.Errorf("fallback work = %q, want %q", got, want)
	}

	// Case B: AIDE_GATEWAY is absent from env, AIDE_PROFILE=default (unset slot) -> passive fallback resolves ⇄? with zero writes.
	t.Setenv("AIDE_PROFILE", "default")
	withPipedStdin(t, `{"session_id":"abc"}`)
	cmd2 := statuslineCmd()
	buf.Reset()
	cmd2.SetOut(&buf)
	cmd2.SetErr(&buf)
	cmd2.SetArgs([]string{})
	if err := cmd2.Execute(); err != nil {
		t.Fatalf("execute fallback unset: %v\n%s", err, buf.String())
	}
	if got, want := strings.TrimSpace(buf.String()), "🔒 | 🌐 | 📁 default | ⇄?"; got != want {
		t.Errorf("fallback unset = %q, want %q", got, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "xdg", "aide", "preferences.json")); !os.IsNotExist(err) {
		t.Errorf("expected no preferences.json written by passive statusline fallback, stat err = %v", err)
	}
}

func TestRunStatusline_EnabledFalseAndProjectRenderOnly(t *testing.T) {
	dir := isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_AGENT", "claude")

	// 1. Global statusline.enabled: false renders empty ("" / {"line":""}).
	cfgPath := filepath.Join(dir, "xdg", "aide", "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("statusline:\n  enabled: false\ncontexts:\n  default:\n    agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withPipedStdin(t, `{}`)
	cmd := statuslineCmd()
	output.RegisterFlag(cmd)
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute global enabled=false: %v", err)
	}
	var res statuslineResult
	if err := json.Unmarshal(buf.Bytes(), &res); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if res.Line != "" {
		t.Fatalf("global enabled=false Line = %q, want empty", res.Line)
	}

	// 2. Global enabled=true + trusted .aide.yaml enabled=false: mutes render WITHOUT touching ~/.claude/settings.json.
	if err := os.WriteFile(cfgPath, []byte("statusline:\n  enabled: true\ncontexts:\n  default:\n    agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeSettings := filepath.Join(dir, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudeSettings), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeSettings, []byte(`{"statusLine":{"type":"command","command":"aide statusline claude"}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	projFile := filepath.Join(repoDir, ".aide.yaml")
	if err := os.WriteFile(projFile, []byte("statusline:\n  enabled: false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoDir)

	// Approve .aide.yaml in trust store.
	store := trust.DefaultStore()
	fc, err := store.CheckFile(projFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Trust(fc.Path, fc.Contents); err != nil {
		t.Fatalf("trust store.Trust: %v", err)
	}

	withPipedStdin(t, `{}`)
	cmdProj := statuslineCmd()
	var bufProj bytes.Buffer
	cmdProj.SetOut(&bufProj)
	cmdProj.SetArgs([]string{})
	if err := cmdProj.Execute(); err != nil {
		t.Fatalf("execute trusted project enabled=false: %v", err)
	}
	if strings.TrimSpace(bufProj.String()) != "" {
		t.Fatalf("trusted .aide.yaml enabled=false output = %q, want empty", bufProj.String())
	}
	afterSettings, _ := os.ReadFile(claudeSettings)
	if !strings.Contains(string(afterSettings), "aide statusline claude") {
		t.Fatalf("trusted .aide.yaml unexpectedly modified ~/.claude/settings.json: %s", string(afterSettings))
	}
}

func TestRunStatusline_IssuesModuleAndTUIGrammarWithCustomFallback(t *testing.T) {
	dir := isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_CAPS", "go,git")
	t.Setenv("AIDE_GATEWAY", "corp")
	t.Setenv("AIDE_PROFILE", "work")
	t.Setenv("AIDE_CONTEXT", "")
	t.Setenv("AIDE_TRUST", "")
	t.Setenv("AIDE_AUTO_APPROVE", "")
	t.Setenv("AIDE_AGENT", "claude")

	// Untrusted .aide.yaml in repo triggers a doctor warning so issueCount > 0.
	repoDir := filepath.Join(dir, "repo-issues")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".aide.yaml"), []byte("capabilities: [docker]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(repoDir)

	cfgPath := filepath.Join(dir, "xdg", "aide", "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("contexts:\n  work:\n    agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default TUI grammar includes profile, sandbox/net, provider, caps, and ! <N> issues (Ctrl+]).
	withPipedStdin(t, `{}`)
	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute default TUI grammar: %v", err)
	}
	got := strings.TrimSpace(buf.String())
	for _, want := range []string{"aide work", "sandboxed · outbound", "corp", "go,git", "issues (Ctrl+])"} {
		if !strings.Contains(got, want) {
			t.Errorf("default TUI grammar %q missing %q", got, want)
		}
	}

	// --module issues renders "! <N> issues" cleanly.
	withPipedStdin(t, `{}`)
	cmdMod := statuslineCmd()
	var bufMod bytes.Buffer
	cmdMod.SetOut(&bufMod)
	cmdMod.SetArgs([]string{"--module", "issues"})
	if err := cmdMod.Execute(); err != nil {
		t.Fatalf("execute --module issues: %v", err)
	}
	if !strings.Contains(bufMod.String(), "issues") || !strings.HasPrefix(strings.TrimSpace(bufMod.String()), "! ") {
		t.Errorf("--module issues output = %q, want '! <N> issues'", bufMod.String())
	}

	// Custom statusline.order falls back to legacy module composer.
	if err := os.WriteFile(cfgPath, []byte("statusline:\n  order: [sandbox, network]\ncontexts:\n  work:\n    agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	withPipedStdin(t, `{}`)
	cmdLegacy := statuslineCmd()
	var bufLegacy bytes.Buffer
	cmdLegacy.SetOut(&bufLegacy)
	cmdLegacy.SetArgs([]string{})
	if err := cmdLegacy.Execute(); err != nil {
		t.Fatalf("execute legacy custom order: %v", err)
	}
	if gotLegacy, wantLegacy := strings.TrimSpace(bufLegacy.String()), "🔒 | 🌐"; gotLegacy != wantLegacy {
		t.Errorf("legacy custom order = %q, want %q", gotLegacy, wantLegacy)
	}
}

func TestRunStatusline_PipedCWDEvaluatesIssuesForJSONDir(t *testing.T) {
	dir := isolatedConfigDir(t)
	t.Setenv("NO_COLOR", "1")
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("AIDE_NETWORK_MODE", "outbound")
	t.Setenv("AIDE_PROFILE", "work")

	cleanDir := filepath.Join(dir, "clean")
	repoDir := filepath.Join(dir, "repo-untrusted")
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".aide.yaml"), []byte("capabilities: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(dir, "xdg", "aide", "config.yaml")
	if err := os.WriteFile(cfgPath, []byte("agents:\n  claude:\n    binary: sh\ncontexts:\n  work:\n    agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(cleanDir)
	withPipedStdin(t, `{"cwd":"`+repoDir+`"}`)
	cmd := statuslineCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetArgs([]string{"--module", "issues"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute --module issues with piped cwd: %v", err)
	}
	if got := strings.TrimSpace(buf.String()); !strings.Contains(got, "issues") {
		t.Errorf("expected piped JSON cwd %q to trigger issues module, got %q", repoDir, got)
	}
}

func TestStatusline_SanitizesEnvControlSequences(t *testing.T) {
	osc := "\x1b]0;pwned\x07"
	sgr := "\x1b[31m"
	env := map[string]string{
		"AIDE_SANDBOX":      "on",
		"AIDE_NETWORK_MODE": "outbound" + osc,
		"AIDE_PROFILE":      "work" + osc,
		"AIDE_GATEWAY":      "corp" + sgr,
		"AIDE_CAPS":         "go,docker" + osc,
	}

	theme := tui.NewTheme(tui.ThemeOptions{NoColor: boolPtrST(true)})
	gotDefault := renderDefaultStatusline(env, 2, "Ctrl+]"+osc, theme)
	if strings.ContainsAny(gotDefault, "\x1b\x07\r") {
		t.Fatalf("renderDefaultStatusline output contains raw control bytes: %q", gotDefault)
	}
	for _, want := range []string{"aide work]0;pwned", "sandboxed · outbound]0;pwned", "corp[31m", "go,docker]0;pwned", "! 2 issues (Ctrl+]]0;pwned)"} {
		if !strings.Contains(gotDefault, want) {
			t.Errorf("renderDefaultStatusline output missing %q: %q", want, gotDefault)
		}
	}

	cfg := config.ResolveStatusline(&config.StatuslineConfig{
		Gateway: &config.ModuleConfig{Disabled: boolPtrST(false)},
	}, nil)
	for _, mod := range []string{"caps", "context", "gateway"} {
		gotMod := renderModuleWithIssues(mod, cfg, env, 0)
		if strings.ContainsAny(gotMod, "\x1b\x07\r") {
			t.Fatalf("renderModuleWithIssues(%q) contains raw control bytes: %q", mod, gotMod)
		}
	}
}
