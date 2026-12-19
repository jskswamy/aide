package handoff

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/jskswamy/aide/pkg/conversation"
)

func TestValidateSessionID(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "-flag", "a/b", `a\b`, "bad\nid", strings.Repeat("a", 129)} {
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
		SourceStore:     conversation.Store{Roots: []string{cfgDir}},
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

func TestExtractPiCodexAgyGeminiAiderOpencode(t *testing.T) {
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
			SourceStore:     conversation.Store{Roots: []string{piDir}},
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
			SourceStore:     conversation.Store{Roots: []string{codexHome}},
		})
		if err != nil || len(turns) != 2 || turns[1].ToolNames[0] != "apply_patch" {
			t.Fatalf("codex turns = (%+v, %v)", turns, err)
		}
	})

	t.Run("agy transcript", func(t *testing.T) {
		home := t.TempDir()
		agyRoot := filepath.Join(home, ".gemini", "antigravity-cli")
		sid := "11111111-2222-3333-4444-555555555555"
		logDir := filepath.Join(agyRoot, "brain", sid, ".system_generated", "logs")
		_ = os.MkdirAll(logDir, 0o700)
		lines := []string{
			`{"type":"USER_INPUT","content":"hello agy"}`,
			`{"type":"PLANNER_RESPONSE","content":"working on it","tool_calls":[{"name":"read_file"}]}`,
		}
		_ = os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o600)
		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "agy",
			SourceSessionID: sid,
			SourceStore:     conversation.Store{Roots: []string{agyRoot}},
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
			SourceStore:     conversation.Store{Roots: []string{gemHome}},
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
			SourceSessionID: "aider-1",
			ProjectRoot:   proj,
			SourceStore:   conversation.Store{Roots: []string{proj}},
			PrevStarted:   started,
		})
		if err != nil || len(turns) != 1 {
			t.Fatalf("aider turns = (%+v, %v)", turns, err)
		}
		if strings.Contains(turns[0].Text, "old session prompt") || !strings.Contains(turns[0].Text, "current session prompt") {
			t.Fatalf("aider slice wrong: %q", turns[0].Text)
		}
	})

	t.Run("opencode sqlite v2", func(t *testing.T) {
		dir := t.TempDir()
		dbPath := filepath.Join(dir, "opencode.db")
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatal(err)
		}
		stmts := []string{
			`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, title TEXT, time_created INTEGER, time_updated INTEGER, time_archived INTEGER);`,
			`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, seq INTEGER, type TEXT, data TEXT);`,
			`CREATE TABLE session_part (id TEXT PRIMARY KEY, message_id TEXT, session_id TEXT, ordinal INTEGER, type TEXT, data TEXT);`,
			`INSERT INTO session_v2 VALUES ('ses_abc', 'p1', NULL, 'Test', 1, 2, NULL);`,
			`INSERT INTO session_message VALUES ('m1', 'ses_abc', 1, 'user', '{"text":"build feature"}');`,
			`INSERT INTO session_message VALUES ('m2', 'ses_abc', 2, 'assistant', '{}');`,
			`INSERT INTO session_part VALUES ('p1', 'm2', 'ses_abc', 1, 'text', '{"text":"done"}');`,
			`INSERT INTO session_part VALUES ('p2', 'm2', 'ses_abc', 2, 'tool', '{"name":"edit"}');`,
		}
		for _, s := range stmts {
			if _, err := db.Exec(s); err != nil {
				_ = db.Close()
				t.Fatal(err)
			}
		}
		_ = db.Close()

		turns, err := extractTurns(context.Background(), Request{
			SourceHarness:   "opencode",
			SourceSessionID: "ses_abc",
			SourceStore:     conversation.Store{DBPaths: []string{dbPath}},
		})
		if err != nil {
			t.Fatalf("extractTurns(opencode) error: %v", err)
		}
		if len(turns) != 2 || len(turns[1].ToolNames) != 1 || turns[1].ToolNames[0] != "edit" {
			t.Fatalf("opencode turns = %+v", turns)
		}
	})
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
	const tailOffset = 256*1024*1024 + 1024*1024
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

	turns, err := extractTurns(context.Background(), Request{
		SourceHarness:   "claude",
		SourceSessionID: sid,
		SourceStore:     conversation.Store{Roots: []string{cfgDir}},
	})
	if err != nil {
		t.Fatalf("extractTurns on >256 MiB JSONL failed instead of tail-windowing: %v", err)
	}
	if len(turns) != 2 {
		t.Fatalf("got %d turns (%+v), want 2 tail turns", len(turns), turns)
	}
	if !strings.Contains(turns[0].Text, "TAIL_WINDOW_USER_TURN") || !strings.Contains(turns[1].Text, "TAIL_WINDOW_ASSISTANT_TURN") {
		t.Fatalf("unexpected tail turns: %+v", turns)
	}
}
