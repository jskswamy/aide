package handoff

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestValidateSessionID(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "-flag", "a/b", `a\b`, "bad\nid", strings.Repeat("a", 257)} {
		if ValidateSessionID(bad) {
			t.Errorf("ValidateSessionID(%q) = true, want false", bad)
		}
	}
	for _, good := range []string{"550e8400-e29b-41d4-a716-446655440000", "ses_12345"} {
		if !ValidateSessionID(good) {
			t.Errorf("ValidateSessionID(%q) = false, want true", good)
		}
	}
}

func TestExtractClaude_CompactionBoundaryAndMultiMBLine(t *testing.T) {
	cfgDir := t.TempDir()
	projDir := filepath.Join(cfgDir, "projects", "-Users-dev-repo")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "claude-sess-1"
	// Include a >1 MiB line (larger than bufio.Scanner default 64 KiB), a compaction
	// boundary with summary, a tool_use, and a tool_result (which must be omitted).
	bigPayload := strings.Repeat("X", 200*1024)
	lines := []string{
		`{"type":"user","message":{"role":"user","content":"old pre-compaction question"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"` + bigPayload + `"}]}}`,
		`{"type":"system","subtype":"compact_boundary","summary":"Compacted: auth module refactored"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Now fix login timeout"},{"type":"tool_result","content":"SECRET_TOOL_OUTPUT_SHOULD_NOT_APPEAR"}]}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","text":"private thoughts"},{"type":"text","text":"Updating timeout in auth.go"},{"type":"tool_use","name":"Edit"}]}}`,
	}
	if err := os.WriteFile(filepath.Join(projDir, sid+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	turns, err := extractTurns(context.Background(), Request{
		SourceHarness:   "claude",
		SourceSessionID: sid,
		SourceEnv:       map[string]string{"CLAUDE_CONFIG_DIR": cfgDir},
	})
	if err != nil {
		t.Fatalf("extractTurns error: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns (%+v), want 3 (summary + user + assistant)", len(turns), turns)
	}
	if turns[0].Role != "summary" || !strings.Contains(turns[0].Text, "Compacted: auth module refactored") {
		t.Errorf("turn[0] = %+v, want compaction summary", turns[0])
	}
	if strings.Contains(turns[1].Text, "SECRET_TOOL_OUTPUT") || !strings.Contains(turns[1].Text, "Now fix login timeout") {
		t.Errorf("turn[1] = %+v", turns[1])
	}
	if turns[2].Role != "assistant" || strings.Contains(turns[2].Text, "private thoughts") || len(turns[2].ToolNames) != 1 || turns[2].ToolNames[0] != "Edit" {
		t.Errorf("turn[2] = %+v", turns[2])
	}
}

func TestExtractPiCodexAgyGeminiAider(t *testing.T) {
	t.Run("pi compaction boundary", func(t *testing.T) {
		piDir := t.TempDir()
		sessDir := filepath.Join(piDir, "sessions", "--repo--")
		_ = os.MkdirAll(sessDir, 0o700)
		sid := "pi-123"
		lines := []string{
			`{"type":"session","id":"` + sid + `"}`,
			`{"type":"message","message":{"role":"user","content":"old"}}`,
			`{"type":"compaction","summary":"Pi summary"}`,
			`{"type":"message","message":{"role":"user","content":[{"type":"text","text":"continue please"}]}}`,
			`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"on it"},{"type":"toolCall","name":"bash"}]}}`,
			`{"type":"message","message":{"role":"toolResult","content":"raw stdout secret"}}`,
		}
		_ = os.WriteFile(filepath.Join(sessDir, "2026-12-01_"+sid+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "pi",
			SourceSessionID: sid,
			SourceEnv:       map[string]string{"PI_CODING_AGENT_DIR": piDir},
		})
		if err != nil || len(turns) != 3 {
			t.Fatalf("pi turns = (%d, %v), want 3", len(turns), err)
		}
		if turns[0].Text != "Pi summary" || turns[2].ToolNames[0] != "bash" {
			t.Fatalf("unexpected pi turns: %+v", turns)
		}
	})

	t.Run("codex rollout", func(t *testing.T) {
		codexHome := t.TempDir()
		sessDir := filepath.Join(codexHome, "sessions", "2026", "12")
		_ = os.MkdirAll(sessDir, 0o700)
		sid := "codex-abc"
		lines := []string{
			`{"type":"session_meta","payload":{"id":"` + sid + `"}}`,
			`{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"fix parser"}]}}`,
			`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"checking parser"}]}}`,
			`{"type":"response_item","payload":{"type":"function_call","name":"apply_patch"}}`,
			`{"type":"response_item","payload":{"type":"function_call_output","output":"should omit"}}`,
		}
		_ = os.WriteFile(filepath.Join(sessDir, "rollout-2026-"+sid+".jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "codex",
			SourceSessionID: sid,
			SourceEnv:       map[string]string{"CODEX_HOME": codexHome},
		})
		if err != nil || len(turns) != 2 || turns[1].ToolNames[0] != "apply_patch" {
			t.Fatalf("codex turns = (%+v, %v)", turns, err)
		}
	})

	t.Run("agy transcript", func(t *testing.T) {
		home := t.TempDir()
		sid := "11111111-2222-3333-4444-555555555555"
		logDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", sid, ".system_generated", "logs")
		_ = os.MkdirAll(logDir, 0o700)
		lines := []string{
			`{"type":"USER_INPUT","content":"hello agy"}`,
			`{"type":"PLANNER_RESPONSE","content":"working on it","tool_calls":[{"name":"read_file"}]}`,
		}
		_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "agy",
			SourceSessionID: sid,
			SourceEnv:       map[string]string{"HOME": home},
		})
		if err != nil || len(turns) != 2 || turns[1].ToolNames[0] != "read_file" {
			t.Fatalf("agy turns = (%+v, %v)", turns, err)
		}
	})

	t.Run("gemini json", func(t *testing.T) {
		gemHome := t.TempDir()
		chatDir := filepath.Join(gemHome, "tmp", "hash123", "chats")
		_ = os.MkdirAll(chatDir, 0o700)
		sid := "gem-sess-1"
		doc := map[string]any{
			"sessionId": sid,
			"messages": []map[string]any{
				{"type": "user", "content": "explain cache"},
				{"type": "gemini", "content": "here is how cache works", "toolCalls": []map[string]any{{"name": "grep"}}},
			},
		}
		b, _ := json.Marshal(doc)
		_ = os.WriteFile(filepath.Join(chatDir, "session-2026-abc.json"), b, 0o600)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "gemini",
			SourceSessionID: sid,
			SourceEnv:       map[string]string{"GEMINI_HOME": gemHome},
		})
		if err != nil || len(turns) != 2 || turns[1].ToolNames[0] != "grep" {
			t.Fatalf("gemini turns = (%+v, %v)", turns, err)
		}
	})

	t.Run("aider timestamp sliced", func(t *testing.T) {
		proj := t.TempDir()
		hist := strings.Join([]string{
			"# aider chat started at 2026-11-01 10:00:00",
			"#### old session prompt",
			"# aider chat started at 2026-12-01 12:00:00",
			"#### current session prompt",
		}, "\n")
		_ = os.WriteFile(filepath.Join(proj, ".aider.chat.history.md"), []byte(hist), 0o600)
		started, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-01 12:00:00", time.Local)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness: "aider",
			ProjectRoot:   proj,
			PrevStarted:   started,
		})
		if err != nil || len(turns) != 1 {
			t.Fatalf("aider turns = (%+v, %v)", turns, err)
		}
		if strings.Contains(turns[0].Text, "old session prompt") || !strings.Contains(turns[0].Text, "current session prompt") {
			t.Fatalf("aider slice wrong: %q", turns[0].Text)
		}
	})
}

func TestExtractOpencode_AllowlistEnvIsolation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary")
	}
	dir := t.TempDir()
	envDump := filepath.Join(dir, "env.txt")
	fakeBin := filepath.Join(dir, "opencode")
	script := `#!/bin/sh
env > "` + envDump + `"
printf '%s\n' '{"messages":[{"info":{"role":"user"},"parts":[{"type":"text","text":"build feature"}]},{"info":{"role":"assistant"},"parts":[{"type":"text","text":"done"},{"type":"tool","tool":"edit"}]}]}'
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	turns, err := extractTurns(context.Background(), Request{
		SourceHarness:   "opencode",
		SourceSessionID: "ses_abc",
		OpencodeBinary:  fakeBin,
		SourceEnv: map[string]string{
			"PATH":                os.Getenv("PATH"),
			"HOME":                dir,
			"OPENCODE_CONFIG_DIR": filepath.Join(dir, "oc-cfg"),
			"OPENCODE_DB":         filepath.Join(dir, "oc-cfg", "opencode.db"),
			"ANTHROPIC_API_KEY":   "sk-ant-should-never-leak",
			"SOPS_AGE_KEY":        "AGE-SECRET-KEY-SHOULD-NOT-LEAK",
		},
	})
	if err != nil {
		t.Fatalf("extractOpencode error: %v", err)
	}
	if len(turns) != 2 || turns[1].ToolNames[0] != "edit" {
		t.Fatalf("opencode turns = %+v", turns)
	}
	dumped, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatal(err)
	}
	envStr := string(dumped)
	if !strings.Contains(envStr, "OPENCODE_DB="+filepath.Join(dir, "oc-cfg", "opencode.db")) {
		t.Errorf("OPENCODE_DB missing from allowlist env: %s", envStr)
	}
	if strings.Contains(envStr, "ANTHROPIC_API_KEY") || strings.Contains(envStr, "SOPS_AGE_KEY") {
		t.Errorf("secret leaked into opencode export env: %s", envStr)
	}
}

func TestOpenSafeRegular_RejectsSymlinkEscapeAndFIFO(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlink/fifo test")
	}
	outside := t.TempDir()
	secretFile := filepath.Join(outside, "ui-bridge.key")
	_ = os.WriteFile(secretFile, []byte("top-secret-bridge-key"), 0o600)

	rootDir := t.TempDir()
	// 1. Symlink escape outside root must fail.
	symPath := filepath.Join(rootDir, "evil.jsonl")
	if err := os.Symlink(secretFile, symPath); err != nil {
		t.Fatal(err)
	}
	if f, _, err := openSafeRegular(rootDir, "evil.jsonl"); err == nil {
		_ = f.Close()
		t.Fatal("openSafeRegular allowed symlink escape")
	}

	// 2. FIFO must fail immediately without blocking.
	fifoPath := filepath.Join(rootDir, "hang.jsonl")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		f, _, err := openSafeRegular(rootDir, "hang.jsonl")
		if f != nil {
			_ = f.Close()
		}
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("openSafeRegular accepted FIFO")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("openSafeRegular blocked on FIFO")
	}
}

type countingReader struct {
	r     *strings.Reader
	reads int
}

func (c *countingReader) Read(p []byte) (int, error) {
	c.reads++
	return c.r.Read(p)
}

func TestJSONLHeaderHasSessionID_StopsAfterFourRecordsAndHonorsCtx(t *testing.T) {
	// 500 lines of 2 KiB each (~1 MiB); header check must stop after 4 records
	// instead of reading the whole file.
	var sb strings.Builder
	for i := 0; i < 500; i++ {
		sb.WriteString(`{"id":"other-session","pad":"` + strings.Repeat("x", 2000) + `"}` + "\n")
	}
	cr := &countingReader{r: strings.NewReader(sb.String())}
	if jsonlHeaderHasSessionID(context.Background(), cr, "target-sid") {
		t.Fatal("unexpected match")
	}
	if cr.reads > 2 {
		t.Fatalf("jsonlHeaderHasSessionID read %d buffers (expected <= 2, stopping after 4 records)", cr.reads)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := findJSONLBySessionID(ctx, t.TempDir(), "target-sid"); err == nil {
		t.Fatal("findJSONLBySessionID did not return context error")
	}
}

func TestExtractTurns_OversizedJSONLUsesTailWindow(t *testing.T) {
	cfgDir := t.TempDir()
	projDir := filepath.Join(cfgDir, "projects", "-Users-dev-huge")
	if err := os.MkdirAll(projDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sid := "claude-huge-1"
	p := filepath.Join(projDir, sid+".jsonl")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	head := `{"type":"user","message":{"role":"user","content":"EARLY_TURN_BEFORE_WINDOW"}}` + "\n"
	if _, err := f.WriteString(head); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	// Seek past MaxInputBytes (32 MiB) so the file is sparse and >32 MiB without allocating slowly.
	const tailOffset = MaxInputBytes + 1024*1024
	if _, err := f.Seek(tailOffset, 0); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	tail := "\n" +
		`{"type":"user","message":{"role":"user","content":"TAIL_WINDOW_USER_TURN"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"TAIL_WINDOW_ASSISTANT_TURN"}]}}` + "\n"
	if _, err := f.WriteString(tail); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(p)
	if err != nil || info.Size() <= MaxInputBytes {
		t.Fatalf("expected file > %d bytes, got size=%v err=%v", MaxInputBytes, info.Size(), err)
	}

	turns, err := extractTurns(context.Background(), Request{
		SourceHarness:   "claude",
		SourceSessionID: sid,
		SourceEnv:       map[string]string{"CLAUDE_CONFIG_DIR": cfgDir},
	})
	if err != nil {
		t.Fatalf("extractTurns on >32 MiB JSONL failed instead of tail-windowing: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("got %d turns (%+v), want 2 tail turns", len(turns), turns)
	}
	if !strings.Contains(turns[0].Text, "TAIL_WINDOW_USER_TURN") || !strings.Contains(turns[1].Text, "TAIL_WINDOW_ASSISTANT_TURN") {
		t.Fatalf("unexpected tail turns: %+v", turns)
	}
}
