package claude_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/provision"
	"github.com/jskswamy/aide/internal/provision/agents/claude"
)

func tempClaudeCtx(t *testing.T) (provision.Context, string) {
	t.Helper()
	dir := t.TempDir()
	return provision.Context{
		HomeDir: dir,
		Env:     map[string]string{"CLAUDE_CONFIG_DIR": dir},
	}, dir
}

func TestReadStatusLine_EmptyWhenNoSettings(t *testing.T) {
	ctx, _ := tempClaudeCtx(t)
	got, err := claude.ReadStatusLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Errorf("got %q, want empty", got)
	}
}

func TestWriteStatusLine_SetsCommand(t *testing.T) {
	ctx, dir := tempClaudeCtx(t)
	if err := claude.WriteStatusLine(ctx, "aide statusline claude"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	sl, _ := raw["statusLine"].(map[string]interface{})
	if sl["command"] != "aide statusline claude" {
		t.Errorf("command = %v", sl["command"])
	}
}

func TestWriteStatusLine_PreservesExistingKeys(t *testing.T) {
	ctx, dir := tempClaudeCtx(t)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"model":"claude-sonnet-4-6"}`), 0644); err != nil {
		t.Fatal(err)
	}
	if err := claude.WriteStatusLine(ctx, "aide statusline claude"); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if raw["model"] != "claude-sonnet-4-6" {
		t.Error("model key was lost")
	}
}

func TestReadStatusLine_RoundTrip(t *testing.T) {
	ctx, _ := tempClaudeCtx(t)
	if err := claude.WriteStatusLine(ctx, "aide statusline claude"); err != nil {
		t.Fatal(err)
	}
	got, err := claude.ReadStatusLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got != "aide statusline claude" {
		t.Errorf("ReadStatusLine = %q", got)
	}
}

func TestRemoveStatusLine_ReturnsPrevAndClearsKey(t *testing.T) {
	ctx, dir := tempClaudeCtx(t)
	if err := claude.WriteStatusLine(ctx, "aide statusline claude"); err != nil {
		t.Fatal(err)
	}
	prev, err := claude.RemoveStatusLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prev != "aide statusline claude" {
		t.Errorf("prev = %q", prev)
	}
	got, _ := claude.ReadStatusLine(ctx)
	if got != "" {
		t.Errorf("after remove, ReadStatusLine = %q, want empty", got)
	}
	// Verify key is gone from JSON
	data, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var raw map[string]interface{}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["statusLine"]; ok {
		t.Error("statusLine key still present after remove")
	}
}

func TestRemoveStatusLine_EmptyWhenNeverSet(t *testing.T) {
	ctx, dir := tempClaudeCtx(t)
	prev, err := claude.RemoveStatusLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if prev != "" {
		t.Errorf("prev = %q, want empty", prev)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "settings.json")); !os.IsNotExist(statErr) {
		t.Errorf("settings.json should not be created when statusLine was absent, stat err = %v", statErr)
	}
}

func TestWriteAgentWrapper_ContainsBothCommands(t *testing.T) {
	ctx, _ := tempClaudeCtx(t)
	path, err := claude.WriteAgentWrapper(ctx, "npx ccstatusline", "")
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	content := string(data)
	if !strings.Contains(content, "npx ccstatusline") {
		t.Errorf("wrapper missing existing command:\n%s", content)
	}
	if !strings.Contains(content, "aide statusline claude") {
		t.Errorf("wrapper missing aide command:\n%s", content)
	}
}

func TestWriteAgentWrapper_IsExecutable(t *testing.T) {
	ctx, _ := tempClaudeCtx(t)
	path, err := claude.WriteAgentWrapper(ctx, "npx ccstatusline", "")
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(path)
	if info.Mode()&0100 == 0 {
		t.Errorf("wrapper is not executable: mode %v", info.Mode())
	}
}

func TestWrapperScriptPath_IsUnderConfig(t *testing.T) {
	got := claude.WrapperScriptPath("/home/user")
	want := "/home/user/.config/aide/statusline-wrapper.sh"
	if got != want {
		t.Errorf("WrapperScriptPath = %q, want %q", got, want)
	}
}

func TestEnsureStatusLine_WrapsThirdPartyAndDisableRestoresPrior(t *testing.T) {
	home := t.TempDir()
	agentDir := filepath.Join(home, ".claude-work")
	ctx := provision.Context{
		HomeDir: home,
		Env:     map[string]string{"CLAUDE_CONFIG_DIR": agentDir},
	}

	// Pre-seed third-party statusLine.command.
	if err := claude.WriteStatusLine(ctx, "npx ccstatusline"); err != nil {
		t.Fatal(err)
	}

	if err := claude.EnsureStatusLine(ctx, home, "aide statusline claude"); err != nil {
		t.Fatalf("EnsureStatusLine: %v", err)
	}

	cmd, err := claude.ReadStatusLine(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantWrapper := claude.AgentWrapperScriptPath(ctx)
	if cmd != wantWrapper {
		t.Fatalf("statusLine.command = %q, want %q", cmd, wantWrapper)
	}
	backupRaw, err := os.ReadFile(claude.StatusLineBackupPath(ctx))
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if strings.TrimSpace(string(backupRaw)) != "npx ccstatusline" {
		t.Fatalf("backup = %q, want npx ccstatusline", string(backupRaw))
	}

	// Idempotent re-ensure does not overwrite backup or wrap wrapper.
	if err := claude.EnsureStatusLine(ctx, home, "aide statusline claude"); err != nil {
		t.Fatalf("second EnsureStatusLine: %v", err)
	}
	cmd2, _ := claude.ReadStatusLine(ctx)
	if cmd2 != wantWrapper {
		t.Fatalf("second EnsureStatusLine changed command to %q", cmd2)
	}

	// Disable restores prior third-party command and cleans backup + wrapper.
	restored, err := claude.DisableStatusLine(ctx, home)
	if err != nil {
		t.Fatalf("DisableStatusLine: %v", err)
	}
	if restored != "npx ccstatusline" {
		t.Fatalf("restored = %q, want npx ccstatusline", restored)
	}
	gotAfter, _ := claude.ReadStatusLine(ctx)
	if gotAfter != "npx ccstatusline" {
		t.Fatalf("after disable, ReadStatusLine = %q, want npx ccstatusline", gotAfter)
	}
	if _, err := os.Stat(claude.StatusLineBackupPath(ctx)); !os.IsNotExist(err) {
		t.Errorf("backup file still exists after disable")
	}
	if _, err := os.Stat(wantWrapper); !os.IsNotExist(err) {
		t.Errorf("wrapper script still exists after disable")
	}
}

func TestReconcileClaudeStatusline_MultiProfileIsolationAndRestore(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, ".claude-work")
	defaultDir := (config.Context{Agent: "claude"}).LaunchConfigDir("claude", home, nil)

	// Pre-seed third-party command in work profile only.
	workCtx := provision.Context{HomeDir: home, Env: map[string]string{"CLAUDE_CONFIG_DIR": workDir}}
	if err := claude.WriteStatusLine(workCtx, "my-custom-sl"); err != nil {
		t.Fatal(err)
	}

	enTrue := true
	enFalse := false
	cfg := &config.Config{
		Statusline: &config.StatuslineConfig{Enabled: &enTrue},
		Contexts: map[string]config.Context{
			"default": {Agent: "claude"},
			"work":    {Agent: "claude", Profile: "work"},
			"codex":   {Agent: "codex", Profile: "codex"},
		},
	}

	if err := claude.ReconcileClaudeStatusline(cfg, home); err != nil {
		t.Fatalf("ReconcileClaudeStatusline(true): %v", err)
	}

	defCmd, _ := claude.ReadStatusLine(provision.Context{HomeDir: home, Env: map[string]string{"CLAUDE_CONFIG_DIR": defaultDir}})
	if defCmd != "aide statusline claude" {
		t.Fatalf("default statusLine = %q, want aide statusline claude", defCmd)
	}
	workCmd, _ := claude.ReadStatusLine(workCtx)
	if workCmd != claude.AgentWrapperScriptPath(workCtx) {
		t.Fatalf("work statusLine = %q, want wrapper %q", workCmd, claude.AgentWrapperScriptPath(workCtx))
	}

	// Flip to false: removes aide-installed default, restores custom work command.
	cfg.Statusline.Enabled = &enFalse
	if err := claude.ReconcileClaudeStatusline(cfg, home); err != nil {
		t.Fatalf("ReconcileClaudeStatusline(false): %v", err)
	}
	defAfter, _ := claude.ReadStatusLine(provision.Context{HomeDir: home, Env: map[string]string{"CLAUDE_CONFIG_DIR": defaultDir}})
	if defAfter != "" {
		t.Fatalf("default after false = %q, want empty", defAfter)
	}
	workAfter, _ := claude.ReadStatusLine(workCtx)
	if workAfter != "my-custom-sl" {
		t.Fatalf("work after false = %q, want my-custom-sl", workAfter)
	}
}
