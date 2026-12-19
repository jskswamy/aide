package conversation

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func createTestSQLiteDB(t *testing.T, dbPath string, stmts ...string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dbPath, err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite %s: %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			t.Fatalf("exec sqlite %s: %v\nSQL: %s", dbPath, err, s)
		}
	}
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal json line: %v", err)
	}
	return string(b) + "\n"
}

func TestAgyProviderListAndReadTurns(t *testing.T) {
	root := t.TempDir()
	wsExist := filepath.Join(t.TempDir(), "my repo")
	if err := os.MkdirAll(wsExist, 0o755); err != nil {
		t.Fatal(err)
	}
	wsMissing := filepath.Join(t.TempDir(), "missing-dir")
	wsURIArray, _ := json.Marshal([]string{
		(&url.URL{Scheme: "file", Path: wsMissing}).String(),
		(&url.URL{Scheme: "file", Path: wsExist}).String(),
	})

	dbPath := filepath.Join(root, "conversation_summaries.db")
	createTestSQLiteDB(t, dbPath,
		`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			last_modified_time TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE conversations_fts (conversation_id TEXT, title TEXT)`,
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-main', 'Auto DB Title', '2026-12-19 15:00:34.646344+00:00', '%s', '', '', 0)`, string(wsURIArray)),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-fts', '', '0001-01-01 00:00:00+00:00', '%s', '', '', 0)`, string(wsURIArray)),
		`INSERT INTO conversations_fts VALUES ('sess-fts', 'FTS Fallback Title')`,
		// Subagents must be excluded:
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-sub-parent', 'Sub1', '2026-12-19 15:00:34+00:00', '%s', '', 'sess-main', 0)`, string(wsURIArray)),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-sub-agent', 'Sub2', '2026-12-19 15:00:34+00:00', '%s', 'helper', '', 0)`, string(wsURIArray)),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-sub-depth', 'Sub3', '2026-12-19 15:00:34+00:00', '%s', '', '', 1)`, string(wsURIArray)),
		// DB-only ghost with no transcript:
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-ghost-missing', 'Ghost Missing', '2026-12-19 15:00:34+00:00', '%s', '', '', 0)`, string(wsURIArray)),
		// DB-only ghost with 0 prose turns:
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-ghost-empty', 'Ghost Empty', '2026-12-19 15:00:34+00:00', '%s', '', '', 0)`, string(wsURIArray)),
		// Auto-titled 1-turn ping must still be rejected (ExplicitTitle == false):
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('sess-ping', 'Nice Greeting Title', '2026-12-19 15:00:34+00:00', '%s', '', '', 0)`, string(wsURIArray)),
	)

	secret := "SUPER_SECRET_AGY_TOKEN_123456"
	// sess-main: leading /mcp replaced by real prompt, GENERIC skipped, secret scrubbed before truncation
	mainTranscript := "" +
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "/mcp"}) +
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "INTERNAL_BOT", "step_index": 1, "content": "ignore non-explicit"}) +
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 2, "content": "<USER_REQUEST>Refactor the auth middleware using " + strings.Repeat("a", 345) + " " + secret + "</USER_REQUEST>"}) +
		jsonLine(t, map[string]any{"type": "GENERIC", "source": "MODEL", "step_index": 3, "content": "fake tool output prose"}) +
		jsonLine(t, map[string]any{"type": "CHECKPOINT", "source": "SYSTEM", "step_index": 4, "content": "stub summary", "truncated_fields": []string{"content"}}) +
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 5, "content": "Continue after checkpoint"}) +
		jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 6, "content": "truncated...", "truncated_fields": []string{"content"}, "tool_calls": []map[string]string{{"name": "read_file"}, {"name": "edit_file"}, {"name": "read_file"}}})
	writeTestFile(t, filepath.Join(root, "brain", "sess-main", ".system_generated", "logs", "transcript.jsonl"), mainTranscript)

	mainFull := "" +
		jsonLine(t, map[string]any{"type": "GENERIC", "source": "MODEL", "step_index": 3, "content": "huge generic ignored"}) +
		jsonLine(t, map[string]any{"type": "CHECKPOINT", "source": "SYSTEM", "step_index": 4, "content": "Full checkpoint summary for handoff"}) +
		jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 6, "content": "Full recovered reply after checkpoint with " + secret})
	writeTestFile(t, filepath.Join(root, "brain", "sess-main", ".system_generated", "logs", "transcript_full.jsonl"), mainFull)

	// sess-fts: falls back to transcript ModTime because DB last_modified_time is 0001-01-01
	ftsPath := filepath.Join(root, "brain", "sess-fts", ".system_generated", "logs", "transcript.jsonl")
	writeTestFile(t, ftsPath,
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "Investigate SQLite locking issue"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Checking busy_timeout setting"}),
	)
	expectedMod := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(ftsPath, expectedMod, expectedMod); err != nil {
		t.Fatal(err)
	}

	// sess-ghost-empty: only GENERIC records -> 0 prose turns
	writeTestFile(t, filepath.Join(root, "brain", "sess-ghost-empty", ".system_generated", "logs", "transcript.jsonl"),
		jsonLine(t, map[string]any{"type": "GENERIC", "source": "MODEL", "step_index": 0, "content": "tool output only"}),
	)

	// sess-ping: 1 trivial ping with assistant reply and auto DB title -> still excluded
	writeTestFile(t, filepath.Join(root, "brain", "sess-ping", ".system_generated", "logs", "transcript.jsonl"),
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "hi"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Hello!"}),
	)

	// Subagent transcript exists on disk to verify DB exclusion still drops it
	for _, id := range []string{"sess-sub-parent", "sess-sub-agent", "sess-sub-depth"} {
		writeTestFile(t, filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl"),
			jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "Substantive subagent prompt"})+
				jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Done"}),
		)
	}

	p := agyProvider{}
	res, err := p.List(context.Background(), Store{Roots: []string{root}}, ProviderListOptions{
		ExactSecrets: []string{secret},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}
	if len(res.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2: %+v", len(res.Sessions), res.Sessions)
	}

	gotMain := res.Sessions[0]
	if gotMain.SessionID != "sess-main" || gotMain.Workspace != wsExist || gotMain.Title != "Auto DB Title" || gotMain.ExplicitTitle {
		t.Fatalf("unexpected sess-main: %+v", gotMain)
	}
	if strings.Contains(gotMain.FirstUserSnippet, "/mcp") || !strings.Contains(gotMain.FirstUserSnippet, "Refactor the auth middleware") {
		t.Fatalf("expected leading /mcp replaced, got FirstUserSnippet=%q", gotMain.FirstUserSnippet)
	}
	if strings.Contains(gotMain.LastTurnSnippet, secret) || !strings.Contains(gotMain.LastTurnSnippet, RedactedPlaceholder) {
		t.Fatalf("expected secret redacted in LastTurnSnippet, got %q", gotMain.LastTurnSnippet)
	}
	if gotMain.LastTurnRole != RoleAssistant {
		t.Fatalf("got LastTurnRole=%q, want %q", gotMain.LastTurnRole, RoleAssistant)
	}

	gotFTS := res.Sessions[1]
	if gotFTS.SessionID != "sess-fts" || gotFTS.Title != "FTS Fallback Title" || gotFTS.ExplicitTitle {
		t.Fatalf("unexpected sess-fts: %+v", gotFTS)
	}
	if !gotFTS.UpdatedAt.Equal(expectedMod) {
		t.Fatalf("expected ModTime fallback %v, got %v", expectedMod, gotFTS.UpdatedAt)
	}

	// Verify ReadTurns post-CHECKPOINT reset + transcript_full.jsonl recovery + secret redaction + tool dedup.
	turns, err := p.ReadTurns(context.Background(), Store{Roots: []string{root}}, "sess-main", ReadOptions{
		ExactSecrets: []string{secret},
	})
	if err != nil {
		t.Fatalf("ReadTurns: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns, want 3: %+v", len(turns), turns)
	}
	if turns[0].Role != RoleSummary || turns[0].Text != "Full checkpoint summary for handoff" {
		t.Fatalf("unexpected summary turn: %+v", turns[0])
	}
	if turns[1].Role != RoleUser || turns[1].Text != "Continue after checkpoint" {
		t.Fatalf("unexpected user turn: %+v", turns[1])
	}
	if turns[2].Role != RoleAssistant || !strings.Contains(turns[2].Text, "Full recovered reply") || strings.Contains(turns[2].Text, secret) || !strings.Contains(turns[2].Text, RedactedPlaceholder) {
		t.Fatalf("unexpected assistant turn: %+v", turns[2])
	}
	if len(turns[2].ToolNames) != 2 || turns[2].ToolNames[0] != "read_file" || turns[2].ToolNames[1] != "edit_file" {
		t.Fatalf("expected deduped tools [read_file edit_file], got %v", turns[2].ToolNames)
	}
}

func TestAgyFallbackAndUninitialized(t *testing.T) {
	// Uninitialized store -> empty, zero warnings.
	empty := t.TempDir()
	p := agyProvider{}
	res, err := p.List(context.Background(), Store{Roots: []string{empty}}, ProviderListOptions{})
	if err != nil {
		t.Fatalf("List empty: %v", err)
	}
	if len(res.Sessions) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("expected empty + zero warnings for uninitialized store, got %+v", res)
	}

	// Fallback when DB missing while history.jsonl (camelCase conversationId) + brain/ exist.
	fbRoot := t.TempDir()
	ws := t.TempDir()
	writeTestFile(t, filepath.Join(fbRoot, "history.jsonl"),
		jsonLine(t, map[string]any{"conversationId": "sess-hist", "workspace": ws, "title": "History Title"}),
	)
	writeTestFile(t, filepath.Join(fbRoot, "brain", "sess-hist", ".system_generated", "logs", "transcript.jsonl"),
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "Help debug fallback"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Looking at it"}),
	)
	res, err = p.List(context.Background(), Store{Roots: []string{fbRoot}}, ProviderListOptions{})
	if err != nil {
		t.Fatalf("List fallback: %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatalf("expected warning when falling back without DB")
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "sess-hist" || res.Sessions[0].Workspace != ws || res.Sessions[0].Title != "History Title" || res.Sessions[0].ExplicitTitle {
		t.Fatalf("unexpected fallback session: %+v", res.Sessions)
	}

	// Workspace hint fallback from Command Working Directory in SYSTEM_MESSAGE.
	hintRoot := t.TempDir()
	hintWS := filepath.Join(t.TempDir(), "hinted-repo")
	writeTestFile(t, filepath.Join(hintRoot, "brain", "sess-hint", ".system_generated", "logs", "transcript.jsonl"),
		jsonLine(t, map[string]any{"type": "SYSTEM_MESSAGE", "step_index": 0, "content": "Command Working Directory: " + hintWS})+
			jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 1, "content": "Build workspace parser"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 2, "content": "Implementing"}),
	)
	res, err = p.List(context.Background(), Store{Roots: []string{hintRoot}}, ProviderListOptions{})
	if err != nil {
		t.Fatalf("List hint: %v", err)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].Workspace != hintWS {
		t.Fatalf("expected hinted workspace %q, got %+v", hintWS, res.Sessions)
	}
}

func TestOpenCodeProviderV2(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	origWS := filepath.Join(t.TempDir(), "orig")
	switchedWS := filepath.Join(t.TempDir(), "switched")
	blockedWS := filepath.Join(t.TempDir(), "blocked")
	secret := "sk-opencode-test-secret-0123456789"

	createTestSQLiteDB(t, dbPath,
		`CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL)`,
		`CREATE TABLE session_v2 (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			parent_id TEXT,
			directory TEXT NOT NULL,
			title TEXT,
			time_updated INTEGER NOT NULL,
			time_archived INTEGER
		)`,
		`CREATE TABLE session_message (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			type TEXT NOT NULL,
			seq INTEGER NOT NULL,
			data TEXT NOT NULL
		)`,
		`CREATE TABLE session_part (
			message_id TEXT NOT NULL,
			session_id TEXT NOT NULL,
			ordinal INTEGER NOT NULL,
			type TEXT NOT NULL,
			data TEXT NOT NULL,
			PRIMARY KEY (message_id, ordinal)
		)`,
		fmt.Sprintf(`INSERT INTO project VALUES ('p1', '%s')`, origWS),
		// Main session: starts in origWS, switches to switchedWS (accepted)
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-main', 'p1', NULL, '%s', 'Auto OC Title', 1734620000000, NULL)`, origWS),
		// Session starts in allowed origWS, switches to blockedWS (must be rejected by WorkspaceFilter!)
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-switched-out', 'p1', NULL, '%s', 'Switched Out', 1734620001000, NULL)`, origWS),
		// Subagent via parent_id
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-child', 'p1', 'oc-main', '%s', 'Child', 1734620002000, NULL)`, origWS),
		// Subagent via prompt preamble
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-sub-prompt', 'p1', NULL, '%s', 'Sub Prompt', 1734620003000, NULL)`, origWS),
		// Archived session
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-archived', 'p1', NULL, '%s', 'Archived', 1734620004000, 1734620005000)`, origWS),
		// Auto-titled 1-turn ping
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-ping', 'p1', NULL, '%s', 'Greeting Auto Title', 1734620006000, NULL)`, origWS),

		// oc-main messages: compaction, pre-compaction, post-compaction dual-populated + tool dedup + ignored types
		`INSERT INTO session_message VALUES ('m1', 'oc-main', 'user', 1, '{"text":"Old question before compaction"}')`,
		`INSERT INTO session_message VALUES ('m2', 'oc-main', 'compaction', 2, '{"summary":"Compacted summary text"}')`,
		fmt.Sprintf(`INSERT INTO session_message VALUES ('m3', 'oc-main', 'location-switched', 3, '{"location":{"directory":"%s"}}')`, switchedWS),
		`INSERT INTO session_message VALUES ('m4', 'oc-main', 'idle', 4, '{"text":"ignore idle"}')`,
		`INSERT INTO session_message VALUES ('m5', 'oc-main', 'system', 5, '{"text":"ignore system"}')`,
		`INSERT INTO session_message VALUES ('m6', 'oc-main', 'synthetic', 6, '{"text":"ignore synthetic"}')`,
		`INSERT INTO session_message VALUES ('m7', 'oc-main', 'model-switched', 7, '{"text":"ignore model switch"}')`,
		`INSERT INTO session_message VALUES ('m8', 'oc-main', 'user', 8, '{"text":"INLINE_SHOULD_NOT_DUPLICATE"}')`,
		`INSERT INTO session_part VALUES ('m8', 'oc-main', 0, 'text', '{"type":"text","text":"Part text wins exclusively"}')`,
		`INSERT INTO session_part VALUES ('m8', 'oc-main', 1, 'binary', '{"type":"binary","blob":"HUGE_SKIPPED"}')`,
		fmt.Sprintf(`INSERT INTO session_message VALUES ('m9', 'oc-main', 'assistant', 9, '{"content":[{"type":"reasoning","text":"hidden"},{"type":"text","text":"Inline assistant fallback with %s"},{"type":"tool","name":"bash"},{"type":"tool","name":"read"}]}')`, secret),
		// Empty whitespace text part must allow inline fallback
		`INSERT INTO session_part VALUES ('m9', 'oc-main', 0, 'text', '{"type":"text","text":"   "}')`,
		`INSERT INTO session_part VALUES ('m9', 'oc-main', 1, 'tool', '{"type":"tool","name":"read"}')`,
		`INSERT INTO session_part VALUES ('m9', 'oc-main', 2, 'tool', '{"type":"tool","name":"grep"}')`,

		// oc-switched-out
		fmt.Sprintf(`INSERT INTO session_message VALUES ('s1', 'oc-switched-out', 'location-switched', 1, '{"location":{"directory":"%s"}}')`, blockedWS),
		`INSERT INTO session_message VALUES ('s2', 'oc-switched-out', 'user', 2, '{"text":"Should be filtered out"}')`,
		`INSERT INTO session_message VALUES ('s3', 'oc-switched-out', 'assistant', 3, '{"content":[{"type":"text","text":"reply"}]}')`,

		// oc-child
		`INSERT INTO session_message VALUES ('c1', 'oc-child', 'user', 1, '{"text":"Child substantive prompt"}')`,
		`INSERT INTO session_message VALUES ('c2', 'oc-child', 'assistant', 2, '{"content":[{"type":"text","text":"child reply"}]}')`,

		// oc-sub-prompt
		`INSERT INTO session_message VALUES ('sp1', 'oc-sub-prompt', 'user', 1, '{"text":"You are a subagent spawned by another session. Do work."}')`,
		`INSERT INTO session_message VALUES ('sp2', 'oc-sub-prompt', 'assistant', 2, '{"content":[{"type":"text","text":"sub reply"}]}')`,

		// oc-archived
		`INSERT INTO session_message VALUES ('a1', 'oc-archived', 'user', 1, '{"text":"Archived substantive prompt"}')`,
		`INSERT INTO session_message VALUES ('a2', 'oc-archived', 'assistant', 2, '{"content":[{"type":"text","text":"archived reply"}]}')`,

		// oc-ping
		`INSERT INTO session_message VALUES ('p1', 'oc-ping', 'user', 1, '{"text":"hi"}')`,
		`INSERT INTO session_message VALUES ('p2', 'oc-ping', 'assistant', 2, '{"content":[{"type":"text","text":"hello"}]}')`,
	)

	p := opencodeProvider{}
	res, err := p.List(context.Background(), Store{DBPaths: []string{dbPath}}, ProviderListOptions{
		ExactSecrets: []string{secret},
		WorkspaceFilter: func(ws string) bool {
			return ws != blockedWS && ws != ""
		},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}
	if len(res.Sessions) != 1 {
		t.Fatalf("got %d sessions, want 1: %+v", len(res.Sessions), res.Sessions)
	}
	s := res.Sessions[0]
	if s.SessionID != "oc-main" || s.Workspace != switchedWS || s.Title != "Auto OC Title" || s.ExplicitTitle {
		t.Fatalf("unexpected oc-main session: %+v", s)
	}
	if strings.Contains(s.LastTurnSnippet, secret) || !strings.Contains(s.LastTurnSnippet, RedactedPlaceholder) {
		t.Fatalf("expected secret scrubbed in LastTurnSnippet, got %q", s.LastTurnSnippet)
	}

	turns, err := p.ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-main", ReadOptions{
		ExactSecrets: []string{secret},
	})
	if err != nil {
		t.Fatalf("ReadTurns: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns, want 3: %+v", len(turns), turns)
	}
	if turns[0].Role != RoleSummary || turns[0].Text != "Compacted summary text" {
		t.Fatalf("unexpected summary: %+v", turns[0])
	}
	if turns[1].Role != RoleUser || turns[1].Text != "Part text wins exclusively" || strings.Contains(turns[1].Text, "INLINE_SHOULD_NOT_DUPLICATE") {
		t.Fatalf("expected exclusive session_part text precedence, got %+v", turns[1])
	}
	if turns[2].Role != RoleAssistant || strings.Contains(turns[2].Text, secret) || !strings.Contains(turns[2].Text, RedactedPlaceholder) {
		t.Fatalf("unexpected assistant turn: %+v", turns[2])
	}
	wantTools := []string{"read", "grep", "bash"}
	if strings.Join(turns[2].ToolNames, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("got tools %v, want %v", turns[2].ToolNames, wantTools)
	}

	// Missing DB -> empty, zero warnings.
	missingRes, err := p.List(context.Background(), Store{DBPaths: []string{filepath.Join(dir, "nonexistent.db")}}, ProviderListOptions{})
	if err != nil || len(missingRes.Sessions) != 0 || len(missingRes.Warnings) != 0 {
		t.Fatalf("expected empty + no warnings for missing DB, got %+v err=%v", missingRes, err)
	}

	// DB missing session_v2 -> empty + non-fatal warning.
	v1DB := filepath.Join(dir, "v1.db")
	createTestSQLiteDB(t, v1DB, `CREATE TABLE legacy_sessions (id TEXT PRIMARY KEY)`)
	v1Res, err := p.List(context.Background(), Store{DBPaths: []string{v1DB}}, ProviderListOptions{})
	if err != nil || len(v1Res.Sessions) != 0 || len(v1Res.Warnings) == 0 {
		t.Fatalf("expected warning for missing session_v2, got %+v err=%v", v1Res, err)
	}
}

func TestOpenCodeStarvationAfterForeignRows(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	allowedWS := filepath.Join(t.TempDir(), "allowed")
	foreignWS := filepath.Join(t.TempDir(), "foreign")

	stmts := []string{
		`CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL)`,
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal))`,
		fmt.Sprintf(`INSERT INTO project VALUES ('p1', '%s')`, allowedWS),
	}
	// 450 newer foreign sessions ahead of 5 valid sessions (tests post-filter MaxSessions).
	for i := range 450 {
		id := fmt.Sprintf("f-%03d", i)
		stmts = append(stmts,
			fmt.Sprintf(`INSERT INTO session_v2 VALUES ('%s', 'p1', NULL, '%s', 'Foreign', %d, NULL)`, id, foreignWS, 2000000+i),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-u', '%s', 'user', 1, '{"text":"Foreign prompt"}')`, id, id),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-a', '%s', 'assistant', 2, '{"content":[{"type":"text","text":"ok"}]}')`, id, id),
		)
	}
	for i := range 5 {
		id := fmt.Sprintf("v-%03d", i)
		stmts = append(stmts,
			fmt.Sprintf(`INSERT INTO session_v2 VALUES ('%s', 'p1', NULL, '%s', 'Valid %d', %d, NULL)`, id, allowedWS, i, 1000+i),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-u', '%s', 'user', 1, '{"text":"Valid prompt %d"}')`, id, id, i),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-a', '%s', 'assistant', 2, '{"content":[{"type":"text","text":"reply"}]}')`, id, id),
		)
	}
	createTestSQLiteDB(t, dbPath, stmts...)

	res, err := (opencodeProvider{}).List(context.Background(), Store{DBPaths: []string{dbPath}}, ProviderListOptions{
		MaxSessions: 400,
		WorkspaceFilter: func(ws string) bool {
			return ws == allowedWS
		},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Sessions) != 5 {
		t.Fatalf("got %d valid sessions, want 5 (ScannedRecords=%d)", len(res.Sessions), res.ScannedRecords)
	}
	if res.ScannedRecords != 455 {
		t.Fatalf("got ScannedRecords=%d, want 455", res.ScannedRecords)
	}
}

func TestOpenCodeListStopsEarlyAndBoundsHistory(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	allowedWS := filepath.Join(t.TempDir(), "allowed")
	switchedWS := filepath.Join(t.TempDir(), "switched")
	foreignWS := filepath.Join(t.TempDir(), "foreign")

	stmts := []string{
		`CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL)`,
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal))`,
		fmt.Sprintf(`INSERT INTO project VALUES ('p1', '%s')`, allowedWS),
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-big', 'p1', NULL, '%s', 'Big Session', 3000000, NULL)`, allowedWS),
		// Empty-directory session resolved via location-switched.
		`INSERT INTO session_v2 VALUES ('oc-empty-dir', 'p1', NULL, '', 'Empty Dir Switch', 2999000, NULL)`,
		fmt.Sprintf(`INSERT INTO session_message VALUES ('ed-loc', 'oc-empty-dir', 'location-switched', 1, '{"location":{"directory":"%s"}}')`, allowedWS),
		`INSERT INTO session_message VALUES ('ed-u', 'oc-empty-dir', 'user', 2, '{"text":"Resolved from location switch"}')`,
		`INSERT INTO session_message VALUES ('ed-a', 'oc-empty-dir', 'assistant', 3, '{"content":[{"type":"text","text":"Reply"}]}')`,
	}

	// Build 60 messages on oc-big: huge head message, middle location-switched, 30 text parts on m1, and tail assistant reply.
	hugeText := strings.Repeat("H", 32<<10)
	stmts = append(stmts,
		fmt.Sprintf(`INSERT INTO session_message VALUES ('big-m001', 'oc-big', 'user', 1, '{"text":"First prompt %s"}')`, hugeText),
		fmt.Sprintf(`INSERT INTO session_part VALUES ('big-m001', 'oc-big', 0, 'text', '{"type":"text","text":"Part0 %s"}')`, hugeText),
	)
	for ord := 1; ord < 25; ord++ {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO session_part VALUES ('big-m001', 'oc-big', %d, 'text', '{"type":"text","text":"Extra part %d"}')`, ord, ord))
	}
	for seq := 2; seq <= 59; seq++ {
		if seq == 30 {
			stmts = append(stmts, fmt.Sprintf(`INSERT INTO session_message VALUES ('big-loc', 'oc-big', 'location-switched', %d, '{"location":{"directory":"%s"}}')`, seq, switchedWS))
			continue
		}
		role := "assistant"
		if seq%2 == 1 {
			role = "user"
		}
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO session_message VALUES ('big-m%03d', 'oc-big', '%s', %d, '{"text":"Middle turn %d"}')`, seq, role, seq, seq))
	}
	stmts = append(stmts, `INSERT INTO session_message VALUES ('big-m060', 'oc-big', 'assistant', 60, '{"content":[{"type":"text","text":"Final tail answer"}]}')`)

	// Add 150 older foreign sessions (beyond opencodeListBatchSize) that must not be scanned once MaxSessions=2 is reached.
	for i := range 150 {
		id := fmt.Sprintf("old-f-%03d", i)
		stmts = append(stmts,
			fmt.Sprintf(`INSERT INTO session_v2 VALUES ('%s', 'p1', NULL, '%s', 'Old Foreign', %d, NULL)`, id, foreignWS, 2000000-i),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-u', '%s', 'user', 1, '{"text":"Foreign prompt"}')`, id, id),
			fmt.Sprintf(`INSERT INTO session_message VALUES ('%s-a', '%s', 'assistant', 2, '{"content":[{"type":"text","text":"Foreign reply"}]}')`, id, id),
		)
	}
	createTestSQLiteDB(t, dbPath, stmts...)

	// Direct query bound check.
	err := withReadOnlySQLite(context.Background(), dir, "opencode.db", func(qctx context.Context, db *sql.DB) error {
		msgs, qerr := opencodeQueryListMessages(qctx, db, []string{"oc-big"}, nil)
		if qerr != nil {
			return qerr
		}
		if got := len(msgs["oc-big"]); got > 2*opencodeListHeadTailMsgs+1 {
			t.Fatalf("opencodeQueryListMessages returned %d rows, want <= %d", got, 2*opencodeListHeadTailMsgs+1)
		}
		parts, qerr := opencodeQueryListTextParts(qctx, db, []string{"big-m001"}, nil)
		if qerr != nil {
			return qerr
		}
		if got := len(parts["oc-big"]); got > opencodeListMaxPartsPerMsg {
			t.Fatalf("opencodeQueryListTextParts returned %d parts, want <= %d", got, opencodeListMaxPartsPerMsg)
		}
		if got := len(parts["oc-big"][0].data); got > opencodeListMaxDataBytes+64 {
			t.Fatalf("first part data not compacted: len=%d", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("direct query check: %v", err)
	}

	p := opencodeProvider{}
	res, err := p.List(context.Background(), Store{DBPaths: []string{dbPath}}, ProviderListOptions{
		MaxSessions: 2,
		WorkspaceFilter: func(ws string) bool {
			return ws == allowedWS || ws == switchedWS
		},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !res.Truncated {
		t.Fatalf("expected Truncated=true when stopping early at MaxSessions=2")
	}
	if len(res.Sessions) != 2 {
		t.Fatalf("got %d sessions, want 2: %+v", len(res.Sessions), res.Sessions)
	}
	if res.ScannedRecords >= opencodeListBatchSize {
		t.Fatalf("expected early stop before scanning full batch, ScannedRecords=%d", res.ScannedRecords)
	}
	if res.Sessions[0].SessionID != "oc-big" || res.Sessions[0].Workspace != switchedWS || res.Sessions[0].LastTurnSnippet != "Final tail answer" {
		t.Fatalf("unexpected oc-big session: %+v", res.Sessions[0])
	}
	if res.Sessions[1].SessionID != "oc-empty-dir" || res.Sessions[1].Workspace != allowedWS {
		t.Fatalf("expected empty-dir session resolved via location-switched, got %+v", res.Sessions[1])
	}

	// ReadTurns must still return the full untruncated payload.
	turns, err := p.ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-big", ReadOptions{})
	if err != nil {
		t.Fatalf("ReadTurns: %v", err)
	}
	if len(turns) != 59 {
		t.Fatalf("expected all 59 user/assistant turns from ReadTurns, got %d", len(turns))
	}
	if !strings.Contains(turns[0].Text, hugeText) {
		t.Fatalf("ReadTurns truncated full part text unexpectedly (len=%d)", len(turns[0].Text))
	}
}

func TestCodexProviderListReadTurnsAndLookupMeta(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(t.TempDir(), "codex-repo")
	wsSwitched := filepath.Join(t.TempDir(), "codex-switched")
	secret := "sk-codex-secret-token-abcdef123456"

	createTestSQLiteDB(t, filepath.Join(root, "state_5.sqlite"),
		`CREATE TABLE threads (
			id TEXT PRIMARY KEY,
			cwd TEXT NOT NULL DEFAULT '',
			name TEXT,
			title TEXT NOT NULL DEFAULT '',
			first_user_message TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0,
			updated_at_ms INTEGER,
			archived INTEGER NOT NULL DEFAULT 0,
			attached_thread_parent_id TEXT
		)`,
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-named', '%s', 'User Renamed Codex', 'Auto Title', 'First msg', 1734620000, 1734620000500, 0, NULL)`, ws),
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-auto', '%s', NULL, 'Auto Codex Title', 'First msg', 1734620010, NULL, 0, NULL)`, ws),
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-archived', '%s', 'Archived Thread', 'Arch', 'hi', 1734620020, NULL, 1, NULL)`, ws),
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-child', '%s', 'Sub Thread', 'Sub', 'sub task', 1734620030, NULL, 0, 'cx-named')`, ws),
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-db-only', '%s', 'DB Only Meta', 'Auto', 'ping', 1734620040, NULL, 0, NULL)`, ws),
	)

	// Valid named session under sessions/YYYY/MM/DD/
	writeTestFile(t, filepath.Join(root, "sessions", "2026", "12", "19", "rollout-2026-cx-named.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-named", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": "Old prompt before compact"}}}})+
			jsonLine(t, map[string]any{"type": "compacted", "summary": "Codex compacted summary"})+
			jsonLine(t, map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": wsSwitched}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": []map[string]string{{"type": "input_text", "text": "Implement codex provider"}}}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []map[string]string{{"type": "output_text", "text": "Done with " + secret}}}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "shell"}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "custom_tool_call", "name": "apply_patch"}})+
			jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "function_call", "name": "shell"}}),
	)

	// Auto-titled session (ExplicitTitle must be false)
	writeTestFile(t, filepath.Join(root, "sessions", "2026", "12", "19", "cx-auto.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-auto", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Explain Go roots"}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": "os.Root confines opens"}}),
	)

	// Archived + child sessions exist on disk (must be excluded by threads metadata)
	writeTestFile(t, filepath.Join(root, "sessions", "2026", "12", "19", "cx-archived.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-archived", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Archived question"}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": "Answer"}}),
	)
	writeTestFile(t, filepath.Join(root, "sessions", "2026", "12", "19", "cx-child.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-child", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Subtask"}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": "Done"}}),
	)

	// Fixtures outside sessions/ MUST be ignored (plugins/**, archived_sessions/)
	writeTestFile(t, filepath.Join(root, "plugins", "demo", "cx-plugin.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-plugin", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Plugin fixture"}}),
	)
	writeTestFile(t, filepath.Join(root, "archived_sessions", "2026", "12", "19", "cx-old.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-old", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Archived fixture"}}),
	)

	// File-only session for LookupMeta fallback
	writeTestFile(t, filepath.Join(root, "sessions", "2026", "12", "19", "rollout-cx-file-only.jsonl"),
		jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-file-only", "cwd": ws}})+
			jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "File-only meta prompt"}}),
	)

	p := codexProvider{}
	res, err := p.List(context.Background(), Store{Roots: []string{root}}, ProviderListOptions{
		ExactSecrets: []string{secret},
	})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}
	byID := map[string]Session{}
	for _, s := range res.Sessions {
		byID[s.SessionID] = s
	}
	if len(byID) != 3 {
		t.Fatalf("got %d sessions, want 3 (cx-named, cx-auto, cx-file-only): %+v", len(byID), res.Sessions)
	}
	named := byID["cx-named"]
	if named.Title != "User Renamed Codex" || !named.ExplicitTitle || named.Workspace != wsSwitched {
		t.Fatalf("unexpected cx-named: %+v", named)
	}
	if strings.Contains(named.LastTurnSnippet, secret) || !strings.Contains(named.LastTurnSnippet, RedactedPlaceholder) {
		t.Fatalf("expected secret scrubbed in cx-named snippet, got %q", named.LastTurnSnippet)
	}
	auto := byID["cx-auto"]
	if auto.Title != "Auto Codex Title" || auto.ExplicitTitle {
		t.Fatalf("unexpected cx-auto: %+v", auto)
	}

	turns, err := p.ReadTurns(context.Background(), Store{Roots: []string{root}}, "cx-named", ReadOptions{
		ExactSecrets: []string{secret},
	})
	if err != nil {
		t.Fatalf("ReadTurns: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns, want 3: %+v", len(turns), turns)
	}
	if turns[0].Role != RoleSummary || turns[0].Text != "Codex compacted summary" {
		t.Fatalf("unexpected summary turn: %+v", turns[0])
	}
	if strings.Join(turns[2].ToolNames, ",") != "shell,apply_patch" {
		t.Fatalf("expected deduped tools [shell apply_patch], got %v", turns[2].ToolNames)
	}
	if strings.Contains(turns[2].Text, secret) {
		t.Fatalf("secret leaked in ReadTurns: %q", turns[2].Text)
	}

	// LookupMeta resolves DB-only (including archived/ping) + filename-matched JSONL without opening unrelated files.
	meta, scanned, err := p.LookupMeta(context.Background(), Store{Roots: []string{root}}, map[string]struct{}{
		"cx-db-only":   {},
		"cx-archived":  {},
		"cx-file-only": {},
	}, MetaOptions{MaxFilesScanned: 10})
	if err != nil {
		t.Fatalf("LookupMeta: %v", err)
	}
	if scanned != 1 {
		t.Fatalf("expected exactly 1 JSONL opened (cx-file-only), got %d", scanned)
	}
	if meta["cx-db-only"].Title != "DB Only Meta" || meta["cx-db-only"].Workspace != ws {
		t.Fatalf("unexpected cx-db-only meta: %+v", meta["cx-db-only"])
	}
	if meta["cx-archived"].Title != "Archived Thread" {
		t.Fatalf("expected archived session resolved in LookupMeta, got %+v", meta["cx-archived"])
	}
	if meta["cx-file-only"].Title != "File-only meta prompt" || meta["cx-file-only"].Workspace != ws {
		t.Fatalf("unexpected cx-file-only meta: %+v", meta["cx-file-only"])
	}
}

func TestSQLiteProvidersRejectSymlinksAndRunConcurrently(t *testing.T) {
	realRoot := t.TempDir()
	linkRoot := filepath.Join(t.TempDir(), "symlink-root")
	if err := os.Symlink(realRoot, linkRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	// Agy symlink root -> warning, no sessions
	agyRes, _ := (agyProvider{}).List(context.Background(), Store{Roots: []string{linkRoot}}, ProviderListOptions{})
	if len(agyRes.Sessions) != 0 || len(agyRes.Warnings) == 0 {
		t.Fatalf("expected agy to reject symlinked root with warning, got %+v", agyRes)
	}

	// Codex symlink root -> warning, no sessions
	codexRes, _ := (codexProvider{}).List(context.Background(), Store{Roots: []string{linkRoot}}, ProviderListOptions{})
	if len(codexRes.Sessions) != 0 || len(codexRes.Warnings) == 0 {
		t.Fatalf("expected codex to reject symlinked root with warning, got %+v", codexRes)
	}

	// OpenCode symlink DB -> warning, no sessions
	realDB := filepath.Join(realRoot, "opencode.db")
	createTestSQLiteDB(t, realDB, `CREATE TABLE session_v2 (id TEXT PRIMARY KEY)`)
	linkDB := filepath.Join(realRoot, "opencode-link.db")
	if err := os.Symlink(realDB, linkDB); err != nil {
		t.Fatalf("symlink db: %v", err)
	}
	ocRes, _ := (opencodeProvider{}).List(context.Background(), Store{DBPaths: []string{linkDB}}, ProviderListOptions{})
	if len(ocRes.Sessions) != 0 || len(ocRes.Warnings) == 0 {
		t.Fatalf("expected opencode to reject symlinked DB with warning, got %+v", ocRes)
	}

	// Concurrent Catalog.List across all 3 SQLite providers under -race
	cat := NewCatalog(agyProvider{}, opencodeProvider{}, codexProvider{})
	res := cat.List(context.Background(), ListRequest{
		Stores: map[string]Store{
			"agy":      {Roots: []string{t.TempDir()}},
			"opencode": {DBPaths: []string{filepath.Join(t.TempDir(), "missing.db")}},
			"codex":    {Roots: []string{t.TempDir()}},
		},
		WorkspaceFilter: func(ws string) bool { return ws != "" },
	})
	if res.ScannedProviders != 3 {
		t.Fatalf("expected 3 scanned providers, got %d", res.ScannedProviders)
	}
}

func TestSQLiteProvidersLargeTailBudgetAndEdgeCases(t *testing.T) {
	// 1. Agy: > 8 MiB transcript triggers backward tail scan + truncated snippet recovery + Active Workspaces hint + ReadTurns budget trim & RejectOversized.
	agyRoot := t.TempDir()
	ws := filepath.Join(t.TempDir(), "big-agy-repo")
	bigFiller := strings.Repeat("x", 1<<20) // 1 MiB per GENERIC line -> 9 lines > 8 MiB head cap
	var agyBuf strings.Builder
	agyBuf.WriteString(jsonLine(t, map[string]any{"type": "SYSTEM_MESSAGE", "step_index": 0, "content": "Active Workspaces:\n- " + ws + "\n"}))
	agyBuf.WriteString(jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 1, "content": "stub", "truncated_fields": []string{"content"}}))
	for i := range 9 {
		agyBuf.WriteString(jsonLine(t, map[string]any{"type": "GENERIC", "source": "MODEL", "step_index": 2 + i, "content": bigFiller}))
	}
	agyBuf.WriteString(jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 20, "content": "Follow up question near EOF"}))
	agyBuf.WriteString(jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 21, "content": "tail stub", "truncated_fields": []string{"content"}}))
	writeTestFile(t, filepath.Join(agyRoot, "brain", "big-agy", ".system_generated", "logs", "transcript.jsonl"), agyBuf.String())
	writeTestFile(t, filepath.Join(agyRoot, "brain", "big-agy", ".system_generated", "logs", "transcript_full.jsonl"),
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 1, "content": "Recovered initial user prompt"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 21, "content": "Recovered final tail assistant reply"}),
	)
	agyP := agyProvider{}
	agyRes, err := agyP.List(context.Background(), Store{Roots: []string{agyRoot}}, ProviderListOptions{})
	if err != nil {
		t.Fatalf("agy List large: %v", err)
	}
	if len(agyRes.Sessions) != 1 {
		t.Fatalf("got %d agy sessions, want 1", len(agyRes.Sessions))
	}
	gotAgy := agyRes.Sessions[0]
	if gotAgy.Workspace != ws {
		t.Fatalf("expected Active Workspaces hint %q, got %q", ws, gotAgy.Workspace)
	}
	if gotAgy.FirstUserSnippet != "Recovered initial user prompt" {
		t.Fatalf("expected recovered first prompt, got %q", gotAgy.FirstUserSnippet)
	}
	if gotAgy.LastTurnSnippet != "Recovered final tail assistant reply" || gotAgy.LastTurnRole != RoleAssistant {
		t.Fatalf("expected recovered tail reply, got role=%q snippet=%q", gotAgy.LastTurnRole, gotAgy.LastTurnSnippet)
	}

	// RejectOversized & MaxInputBytes trimming in agy ReadTurns.
	if _, err := agyP.ReadTurns(context.Background(), Store{Roots: []string{agyRoot}}, "big-agy", ReadOptions{MaxInputBytes: 10, RejectOversized: true}); err == nil {
		t.Fatal("expected error for oversized agy transcript when RejectOversized=true")
	}
	agyTrimmed, err := agyP.ReadTurns(context.Background(), Store{Roots: []string{agyRoot}}, "big-agy", ReadOptions{MaxInputBytes: 40})
	if err != nil || len(agyTrimmed) != 1 || agyTrimmed[0].Role != RoleAssistant {
		t.Fatalf("expected trimmed to final assistant turn, got %+v err=%v", agyTrimmed, err)
	}

	// Corrupt agy DB falls back to brain/ + history.jsonl with warning.
	corruptRoot := t.TempDir()
	corruptWS := t.TempDir()
	writeTestFile(t, filepath.Join(corruptRoot, "conversation_summaries.db"), "not a sqlite db")
	writeTestFile(t, filepath.Join(corruptRoot, "history.jsonl"),
		jsonLine(t, map[string]any{"conversationId": "fb-corrupt", "workspace": corruptWS}),
	)
	writeTestFile(t, filepath.Join(corruptRoot, "brain", "fb-corrupt", ".system_generated", "logs", "transcript.jsonl"),
		jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "Help after corrupt DB"})+
			jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Sure"}),
	)
	corruptRes, err := agyP.List(context.Background(), Store{Roots: []string{corruptRoot}}, ProviderListOptions{})
	if err != nil || len(corruptRes.Warnings) == 0 || len(corruptRes.Sessions) != 1 {
		t.Fatalf("expected corrupt DB fallback with warning and 1 session, got %+v err=%v", corruptRes, err)
	}

	// Symlinked brain/ subdir and symlinked codex sessions/ subdir are rejected.
	symBrainRoot := t.TempDir()
	realBrain := t.TempDir()
	if err := os.Symlink(realBrain, filepath.Join(symBrainRoot, "brain")); err != nil {
		t.Fatal(err)
	}
	if sr, err := agyP.List(context.Background(), Store{Roots: []string{symBrainRoot}}, ProviderListOptions{}); err != nil || len(sr.Sessions) != 0 {
		t.Fatalf("expected symlinked brain/ rejected, got %+v err=%v", sr, err)
	}
	symSessRoot := t.TempDir()
	realSess := t.TempDir()
	if err := os.Symlink(realSess, filepath.Join(symSessRoot, "sessions")); err != nil {
		t.Fatal(err)
	}
	if sr, err := (codexProvider{}).List(context.Background(), Store{Roots: []string{symSessRoot}}, ProviderListOptions{}); err != nil || len(sr.Sessions) != 0 {
		t.Fatalf("expected symlinked sessions/ rejected, got %+v err=%v", sr, err)
	}

	// 2. OpenCode ReadTurns MaxInputBytes trimming & invalid/missing cases.
	ocDir := t.TempDir()
	ocDB := filepath.Join(ocDir, "opencode.db")
	ocWS := t.TempDir()
	createTestSQLiteDB(t, ocDB,
		`CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL)`,
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal))`,
		fmt.Sprintf(`INSERT INTO project VALUES ('p1', '%s')`, ocWS),
		fmt.Sprintf(`INSERT INTO session_v2 VALUES ('oc-trim', 'p1', NULL, '%s', 'Trim', 1734620000000, NULL)`, ocWS),
		`INSERT INTO session_message VALUES ('t1', 'oc-trim', 'user', 1, '{"text":"This is a longer first user message for budget testing"}')`,
		`INSERT INTO session_message VALUES ('t2', 'oc-trim', 'assistant', 2, '{"content":[{"type":"text","text":"Final short reply"}]}')`,
	)
	ocP := opencodeProvider{}
	ocTurns, err := ocP.ReadTurns(context.Background(), Store{DBPaths: []string{ocDB}}, "oc-trim", ReadOptions{MaxInputBytes: 25})
	if err != nil || len(ocTurns) != 1 || ocTurns[0].Text != "Final short reply" {
		t.Fatalf("expected opencode turns trimmed to final reply, got %+v err=%v", ocTurns, err)
	}
	if _, err := ocP.ReadTurns(context.Background(), Store{DBPaths: []string{ocDB}}, "../bad", ReadOptions{}); err == nil {
		t.Fatal("expected invalid session id error")
	}
	if turns, err := ocP.ReadTurns(context.Background(), Store{DBPaths: []string{ocDB}}, "oc-nonexistent", ReadOptions{}); err != nil || len(turns) != 0 {
		t.Fatalf("expected empty turns for missing opencode session, got %+v err=%v", turns, err)
	}

	// 3. Codex: state_7.sqlite fallback (no state_5.sqlite), > 8 MiB backward tail scan with turn_context cwd switch,
	// header-matched ReadTurns when filename lacks id, string content blocks, RejectOversized & MaxInputBytes trimming.
	cxRoot := t.TempDir()
	cxWS := filepath.Join(t.TempDir(), "cx-orig")
	cxTailWS := filepath.Join(t.TempDir(), "cx-tail")
	createTestSQLiteDB(t, filepath.Join(cxRoot, "state_7.sqlite"),
		`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, updated_at INTEGER, archived INTEGER)`,
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-hdr-id', '%s', 'State 7 Renamed', 'Auto', 1734620050, 0)`, cxWS),
	)
	var cxBuf strings.Builder
	cxBuf.WriteString(jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": "cx-hdr-id", "cwd": cxWS}}))
	cxBuf.WriteString(jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "user", "content": "String content first prompt"}}))
	for range 9 {
		cxBuf.WriteString(jsonLine(t, map[string]any{"type": "reasoning_blob", "payload": map[string]any{"data": bigFiller}}))
	}
	cxBuf.WriteString(jsonLine(t, map[string]any{"type": "turn_context", "payload": map[string]any{"cwd": cxTailWS}}))
	cxBuf.WriteString(jsonLine(t, map[string]any{"type": "response_item", "payload": map[string]any{"type": "message", "role": "assistant", "content": []map[string]string{{"type": "output_text", "text": "Tail codex answer"}, {"type": "tool_use", "name": "grep"}}}}))
	writeTestFile(t, filepath.Join(cxRoot, "sessions", "2026", "12", "19", "opaque-filename.jsonl"), cxBuf.String())

	cxP := codexProvider{}
	cxRes, err := cxP.List(context.Background(), Store{Roots: []string{cxRoot}}, ProviderListOptions{})
	if err != nil {
		t.Fatalf("codex List large: %v", err)
	}
	if len(cxRes.Sessions) != 1 {
		t.Fatalf("got %d codex sessions, want 1", len(cxRes.Sessions))
	}
	gotCX := cxRes.Sessions[0]
	if gotCX.SessionID != "cx-hdr-id" || gotCX.Title != "State 7 Renamed" || !gotCX.ExplicitTitle {
		t.Fatalf("unexpected codex large session: %+v", gotCX)
	}
	if gotCX.Workspace != cxTailWS {
		t.Fatalf("expected tail turn_context cwd %q, got %q", cxTailWS, gotCX.Workspace)
	}
	if gotCX.LastTurnSnippet != "Tail codex answer" || gotCX.LastTurnRole != RoleAssistant {
		t.Fatalf("unexpected tail snippet: %+v", gotCX)
	}

	// ReadTurns via header fallback (filename is opaque-filename.jsonl) + budget trim + RejectOversized.
	if _, err := cxP.ReadTurns(context.Background(), Store{Roots: []string{cxRoot}}, "cx-hdr-id", ReadOptions{MaxInputBytes: 10, RejectOversized: true}); err == nil {
		t.Fatal("expected RejectOversized error on codex")
	}
	cxTurns, err := cxP.ReadTurns(context.Background(), Store{Roots: []string{cxRoot}}, "cx-hdr-id", ReadOptions{MaxInputBytes: 25})
	if err != nil || len(cxTurns) != 1 || cxTurns[0].Text != "Tail codex answer" || strings.Join(cxTurns[0].ToolNames, ",") != "grep" {
		t.Fatalf("expected trimmed codex turn with tool grep, got %+v err=%v", cxTurns, err)
	}
}

func TestOpenCodeList_MovedSessionIntoAllowedWorkspace(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
		CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL);
		CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL);
		CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal));
		INSERT INTO project VALUES ('p1', '/disallowed/old');
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	// Session started in /disallowed/old, then moved via location-switched into /allowed/new.
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES ('oc-moved', 'p1', NULL, '/disallowed/old', 'Moved Chat', 2000000, NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('m1', 'oc-moved', 'user', 1, '{"text":"hello moved"}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('m2', 'oc-moved', 'location-switched', 2, '{"location":{"directory":"/allowed/new"}}')`); err != nil {
		t.Fatal(err)
	}
	// Session that stayed in /disallowed/old must remain filtered out.
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES ('oc-stayed', 'p1', NULL, '/disallowed/old', 'Stayed Chat', 1900000, NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('m3', 'oc-stayed', 'user', 1, '{"text":"stayed"}')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	p := opencodeProvider{}
	res, err := p.List(context.Background(), Store{DBPaths: []string{dbPath}}, ProviderListOptions{
		WorkspaceFilter: func(ws string) bool { return ws == "/allowed/new" },
	})
	if err != nil {
		t.Fatalf("opencode List: %v", err)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "oc-moved" || res.Sessions[0].Workspace != "/allowed/new" {
		t.Fatalf("expected moved session oc-moved in /allowed/new, got %+v", res.Sessions)
	}
}

func TestOpenCodeReadTurns_BoundedPagingAndRejectOversized(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
		CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL);
		CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL);
		CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal));
		INSERT INTO project VALUES ('p1', '/ws');
		INSERT INTO session_v2 VALUES ('oc-paged', 'p1', NULL, '/ws', 'Paged', 2000000, NULL);
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	// Seed 150 messages spanning multiple pages, with a compaction at seq=140.
	for i := 1; i <= 150; i++ {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		if i == 140 {
			if _, err := db.Exec(`INSERT INTO session_message VALUES ('m140', 'oc-paged', 'compaction', 140, '{"summary":"Compacted summary"}')`); err != nil {
				t.Fatal(err)
			}
			continue
		}
		msgID := fmt.Sprintf("m%03d", i)
		payload := fmt.Sprintf(`{"text":"turn-%03d-body"}`, i)
		if _, err := db.Exec(`INSERT INTO session_message VALUES (?, 'oc-paged', ?, ?, ?)`, msgID, role, i, payload); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	p := opencodeProvider{}
	// 1. Compaction stops paging early and preserves chronological order from summary onward.
	turns, err := p.ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-paged", ReadOptions{MaxInputBytes: 4096})
	if err != nil {
		t.Fatalf("ReadTurns compaction: %v", err)
	}
	if len(turns) != 11 || turns[0].Role != RoleSummary || turns[0].Text != "Compacted summary" || turns[len(turns)-1].Text != "turn-150-body" {
		t.Fatalf("unexpected compaction turns (len=%d): %+v", len(turns), turns)
	}

	// 2. Small MaxInputBytes trims to only the newest turns that fit.
	smallTurns, err := p.ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-paged", ReadOptions{MaxInputBytes: 30})
	if err != nil {
		t.Fatalf("ReadTurns small budget: %v", err)
	}
	if len(smallTurns) != 2 || smallTurns[0].Text != "turn-149-body" || smallTurns[1].Text != "turn-150-body" {
		t.Fatalf("expected last 2 turns within 30 bytes, got %+v", smallTurns)
	}

	// 3. RejectOversized returns an error as soon as MaxInputBytes is exceeded.
	if _, err := p.ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-paged", ReadOptions{MaxInputBytes: 30, RejectOversized: true}); err == nil {
		t.Fatal("expected RejectOversized error when session exceeds MaxInputBytes")
	}
}

func TestAgyQuerySummaries_LimitsAndTruncates(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, agySummariesDBName)
	createTestSQLiteDB(t, dbPath,
		`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			last_modified_time TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		)`,
		`INSERT INTO conversation_summaries VALUES ('s1', 'Oldest', '2026-12-01 00:00:00+00:00', '[]', '', '', 0)`,
		`INSERT INTO conversation_summaries VALUES ('s2', 'Middle', '2026-12-02 00:00:00+00:00', '[]', '', '', 0)`,
		`INSERT INTO conversation_summaries VALUES ('s3', 'Newest', '2026-12-03 00:00:00+00:00', '[]', '', '', 0)`,
	)
	rows, truncated, err := agyQuerySummaries(context.Background(), root, 2)
	if err != nil {
		t.Fatalf("agyQuerySummaries: %v", err)
	}
	if !truncated {
		t.Fatal("expected truncated=true when table has more rows than maxRaw")
	}
	if len(rows) != 2 || rows[0].id != "s3" || rows[1].id != "s2" {
		t.Fatalf("expected newest 2 rows [s3 s2], got %+v", rows)
	}
}

func TestAgyList_PreservesUndatedFallbackWhenDBExceedsMaxRaw(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(t.TempDir(), "agy-undated-ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, agySummariesDBName)
	createTestSQLiteDB(t, dbPath,
		`CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			last_modified_time TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '',
			agent_name TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		)`,
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('dated-1', 'Dated 1', '2026-12-01 00:00:00+00:00', '["file://%s"]', '', '', 0)`, ws),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('dated-2', 'Dated 2', '2026-12-02 00:00:00+00:00', '["file://%s"]', '', '', 0)`, ws),
		fmt.Sprintf(`INSERT INTO conversation_summaries VALUES ('undated-recent', 'Undated Recent', '0001-01-01 00:00:00+00:00', '["file://%s"]', '', '', 0)`, ws),
	)
	for _, id := range []string{"dated-1", "dated-2", "undated-recent"} {
		writeTestFile(t, filepath.Join(root, "brain", id, ".system_generated", "logs", "transcript.jsonl"),
			jsonLine(t, map[string]any{"type": "USER_INPUT", "source": "USER_EXPLICIT", "step_index": 0, "content": "Prompt " + id})+
				jsonLine(t, map[string]any{"type": "PLANNER_RESPONSE", "source": "MODEL", "step_index": 1, "content": "Reply " + id}),
		)
	}
	// Set undated-recent transcript mtime to be newer than dated-2.
	future := time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(root, "brain", "undated-recent", ".system_generated", "logs", "transcript.jsonl"), future, future); err != nil {
		t.Fatal(err)
	}

	res, err := (agyProvider{}).List(context.Background(), Store{Roots: []string{root}}, ProviderListOptions{
		MaxRawCandidates: 2,
		MaxSessions:      1,
	})
	if err != nil {
		t.Fatalf("agy List: %v", err)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "undated-recent" {
		t.Fatalf("expected undated-recent preserved via file-time fallback, got %+v", res.Sessions)
	}
}

func TestCodexList_StopsScanningOnceMaxSessionsReached(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(t.TempDir(), "codex-ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range 25 {
		id := fmt.Sprintf("cx-batch-%02d", i)
		p := filepath.Join(root, "sessions", "2026", "12", "19", id+".jsonl")
		writeTestFile(t, p,
			jsonLine(t, map[string]any{"type": "session_meta", "payload": map[string]any{"id": id, "cwd": ws}})+
				jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "user_message", "message": "Prompt " + id}})+
				jsonLine(t, map[string]any{"type": "event_msg", "payload": map[string]any{"type": "agent_message", "message": "Reply " + id}}),
		)
		mt := base.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}

	res, err := (codexProvider{}).List(context.Background(), Store{Roots: []string{root}}, ProviderListOptions{
		MaxSessions:      1,
		MaxRawCandidates: 1000,
	})
	if err != nil {
		t.Fatalf("codex List: %v", err)
	}
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "cx-batch-24" {
		t.Fatalf("expected newest session cx-batch-24, got %+v", res.Sessions)
	}
	if !res.Truncated {
		t.Fatal("expected Truncated=true")
	}
	if res.ScannedRecords > 8 {
		t.Fatalf("expected batched early stop (ScannedRecords <= 8), got %d", res.ScannedRecords)
	}

	// If an older-mtime transcript has a newer threads.updated_at in SQLite,
	// MaxSessions=1 must still return it as the latest session.
	createTestSQLiteDB(t, filepath.Join(root, "state_5.sqlite"),
		`CREATE TABLE threads (id TEXT PRIMARY KEY, cwd TEXT, name TEXT, title TEXT, updated_at INTEGER, archived INTEGER)`,
		fmt.Sprintf(`INSERT INTO threads VALUES ('cx-batch-00', '%s', 'Renamed Old File', 'Auto', %d, 0)`, ws, base.Add(24*time.Hour).Unix()),
	)
	resUpdated, err := (codexProvider{}).List(context.Background(), Store{Roots: []string{root}}, ProviderListOptions{
		MaxSessions:      1,
		MaxRawCandidates: 1000,
	})
	if err != nil {
		t.Fatalf("codex List with threads.updated_at: %v", err)
	}
	if len(resUpdated.Sessions) != 1 || resUpdated.Sessions[0].SessionID != "cx-batch-00" {
		t.Fatalf("expected threads.updated_at winner cx-batch-00, got %+v", resUpdated.Sessions)
	}
}

func TestOpenCodeReadTurns_PreservesFinalTextAfterManyToolParts(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	schema := `
		CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT NOT NULL);
		CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT NOT NULL, parent_id TEXT, directory TEXT NOT NULL, title TEXT, time_updated INTEGER NOT NULL, time_archived INTEGER);
		CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL, seq INTEGER NOT NULL, data TEXT NOT NULL);
		CREATE TABLE session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL, type TEXT NOT NULL, data TEXT NOT NULL, PRIMARY KEY (message_id, ordinal));
		INSERT INTO project VALUES ('p1', '/ws');
		INSERT INTO session_v2 VALUES ('oc-many-parts', 'p1', NULL, '/ws', 'Many Parts', 2000000, NULL);
		INSERT INTO session_message VALUES ('m1', 'oc-many-parts', 'assistant', 1, '{}');
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 270; i++ {
		if _, err := db.Exec(`INSERT INTO session_part VALUES ('m1', 'oc-many-parts', ?, 'tool', '{"tool":"bash"}')`, i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO session_part VALUES ('m1', 'oc-many-parts', 271, 'text', '{"text":"Final answer after 270 tool calls"}')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	turns, err := (opencodeProvider{}).ReadTurns(context.Background(), Store{DBPaths: []string{dbPath}}, "oc-many-parts", ReadOptions{MaxInputBytes: 4096})
	if err != nil {
		t.Fatalf("ReadTurns many parts: %v", err)
	}
	if len(turns) != 1 || turns[0].Text != "Final answer after 270 tool calls" {
		t.Fatalf("expected final text preserved after 270 tool parts, got %+v", turns)
	}
}
