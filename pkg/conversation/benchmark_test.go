package conversation

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func BenchmarkCatalogList(b *testing.B) {
	root := b.TempDir()
	ws := filepath.Join(root, "repo")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		b.Fatal(err)
	}

	now := time.Now().UTC()

	// Seed Claude sessions including a large api-request-blob line.
	claudeRoot := filepath.Join(root, "claude")
	claudeProj := filepath.Join(claudeRoot, "projects", "-repo")
	if err := os.MkdirAll(claudeProj, 0o700); err != nil {
		b.Fatal(err)
	}
	bigBlob := strings.Repeat("x", 1<<20)
	for i := range 20 {
		id := fmt.Sprintf("claude-%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		content := fmt.Sprintf(
			"{\"type\":\"user\",\"sessionId\":%q,\"cwd\":%q,\"timestamp\":%q,\"message\":{\"role\":\"user\",\"content\":\"Investigate cache invalidation %d\"}}\n"+
				"{\"type\":\"api-request-blob\",\"payload\":{\"type\":\"user\",\"content\":%q}}\n"+
				"{\"type\":\"assistant\",\"sessionId\":%q,\"cwd\":%q,\"timestamp\":%q,\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"Fixed cache key prefix for %d\"}]}}\n",
			id, ws, ts, i, bigBlob, id, ws, ts, i,
		)
		if err := os.WriteFile(filepath.Join(claudeProj, id+".jsonl"), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}

	// Seed Pi sessions.
	piRoot := filepath.Join(root, "pi")
	piProj := filepath.Join(piRoot, "sessions", "repo")
	if err := os.MkdirAll(piProj, 0o700); err != nil {
		b.Fatal(err)
	}
	for i := range 20 {
		id := fmt.Sprintf("pi-%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		content := fmt.Sprintf(
			"{\"type\":\"session\",\"id\":%q,\"cwd\":%q,\"timestamp\":%q}\n"+
				"{\"type\":\"message\",\"timestamp\":%q,\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"Refactor parser loop %d\"}]}}\n"+
				"{\"type\":\"message\",\"timestamp\":%q,\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"Updated streaming reader %d\"}]}}\n",
			id, ws, ts, ts, i, ts, i,
		)
		if err := os.WriteFile(filepath.Join(piProj, id+".jsonl"), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}

	// Seed OMP sessions.
	ompRoot := filepath.Join(root, "omp")
	ompProj := filepath.Join(ompRoot, "sessions", "repo")
	if err := os.MkdirAll(ompProj, 0o700); err != nil {
		b.Fatal(err)
	}
	for i := range 10 {
		id := fmt.Sprintf("omp-%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		content := fmt.Sprintf(
			"{\"type\":\"title\",\"title\":\"OMP task %d\"}\n"+
				"{\"type\":\"session\",\"id\":%q,\"cwd\":%q,\"timestamp\":%q}\n"+
				"{\"type\":\"message\",\"timestamp\":%q,\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"Check omp provider %d\"}]}}\n"+
				"{\"type\":\"message\",\"timestamp\":%q,\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"Verified omp title %d\"}]}}\n",
			i, id, ws, ts, ts, i, ts, i,
		)
		if err := os.WriteFile(filepath.Join(ompProj, id+".jsonl"), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}

	// Seed Codex sessions.
	codexRoot := filepath.Join(root, "codex")
	codexDay := filepath.Join(codexRoot, "sessions", "2026", "12", "19")
	if err := os.MkdirAll(codexDay, 0o700); err != nil {
		b.Fatal(err)
	}
	for i := range 10 {
		id := fmt.Sprintf("codex-%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		content := fmt.Sprintf(
			"{\"type\":\"session_meta\",\"timestamp\":%q,\"payload\":{\"id\":%q,\"cwd\":%q}}\n"+
				"{\"type\":\"response_item\",\"timestamp\":%q,\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"Benchmark codex session %d\"}]}}\n"+
				"{\"type\":\"response_item\",\"timestamp\":%q,\"payload\":{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Done codex %d\"}]}}\n",
			ts, id, ws, ts, i, ts, i,
		)
		if err := os.WriteFile(filepath.Join(codexDay, "rollout-"+id+".jsonl"), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}

	// Seed OpenCode WAL SQLite database.
	ocDB := filepath.Join(root, "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(ocDB), 0o700); err != nil {
		b.Fatal(err)
	}
	seedBenchOpenCodeDB(b, ocDB, ws, now, 20)

	// Seed Antigravity WAL SQLite database + transcripts.
	agyRoot := filepath.Join(root, "agy")
	if err := os.MkdirAll(agyRoot, 0o700); err != nil {
		b.Fatal(err)
	}
	seedBenchAgyStore(b, agyRoot, ws, now, 10)

	cat := DefaultCatalog()
	req := ListRequest{
		Stores: map[string]Store{
			"claude":   {Roots: []string{claudeRoot}},
			"pi":       {Roots: []string{piRoot}},
			"omp":      {Roots: []string{ompRoot}},
			"codex":    {Roots: []string{codexRoot}},
			"opencode": {DBPaths: []string{ocDB}},
			"agy":      {Roots: []string{agyRoot}},
		},
		MaxSessions: DefaultMaxSessions,
		WorkspaceFilter: func(candidate string) bool {
			return candidate == ws
		},
	}

	// Warm pass.
	warm := cat.List(context.Background(), req)
	if len(warm.Sessions) == 0 {
		b.Fatalf("expected seeded sessions, got 0 (warnings=%v)", warm.Warnings)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := cat.List(context.Background(), req)
		if len(res.Sessions) != len(warm.Sessions) {
			b.Fatalf("session count changed: got %d, want %d", len(res.Sessions), len(warm.Sessions))
		}
	}
}

func seedBenchOpenCodeDB(b *testing.B, dbPath, ws string, now time.Time, count int) {
	b.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`CREATE TABLE project (id TEXT PRIMARY KEY, worktree TEXT);`,
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, title TEXT, time_created INTEGER, time_updated INTEGER, time_archived INTEGER);`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, seq INTEGER, type TEXT, data TEXT);`,
		`CREATE TABLE session_part (id TEXT PRIMARY KEY, message_id TEXT, session_id TEXT, ordinal INTEGER, type TEXT, data TEXT);`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO project(id, worktree) VALUES ('p1', ?)`, ws); err != nil {
		b.Fatal(err)
	}
	for i := range count {
		sid := fmt.Sprintf("ses_%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).UnixMilli()
		if _, err := db.Exec(
			`INSERT INTO session_v2(id, project_id, parent_id, title, time_created, time_updated, time_archived) VALUES (?, 'p1', NULL, ?, ?, ?, NULL)`,
			sid, fmt.Sprintf("OpenCode bench %d", i), ts, ts,
		); err != nil {
			b.Fatal(err)
		}
		if _, err := db.Exec(
			`INSERT INTO session_message(id, session_id, seq, type, data) VALUES (?, ?, 1, 'user', '{"text":"Check query batching"}')`,
			sid+"_m1", sid,
		); err != nil {
			b.Fatal(err)
		}
		if _, err := db.Exec(
			`INSERT INTO session_message(id, session_id, seq, type, data) VALUES (?, ?, 2, 'assistant', '{}')`,
			sid+"_m2", sid,
		); err != nil {
			b.Fatal(err)
		}
		if _, err := db.Exec(
			`INSERT INTO session_part(id, message_id, session_id, ordinal, type, data) VALUES (?, ?, ?, 1, 'text', '{"text":"Batched SQLite reads cleanly"}')`,
			sid+"_p1", sid+"_m2", sid,
		); err != nil {
			b.Fatal(err)
		}
	}
}

func seedBenchAgyStore(b *testing.B, agyRoot, ws string, now time.Time, count int) {
	b.Helper()
	dbPath := filepath.Join(agyRoot, "conversation_summaries.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		b.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT, agent_name TEXT, nesting_depth INTEGER);`,
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			b.Fatal(err)
		}
	}
	uris := fmt.Sprintf(`["file://%s"]`, ws)
	for i := range count {
		id := fmt.Sprintf("agy-%03d", i)
		ts := now.Add(-time.Duration(i) * time.Minute).Format(time.RFC3339)
		if _, err := db.Exec(
			`INSERT INTO conversation_summaries(conversation_id, title, workspace_uris, last_modified_time, parent_conversation_id, agent_name, nesting_depth) VALUES (?, ?, ?, ?, '', '', 0)`,
			id, fmt.Sprintf("Agy bench %d", i), uris, ts,
		); err != nil {
			b.Fatal(err)
		}
		logDir := filepath.Join(agyRoot, "brain", id, ".system_generated", "logs")
		if err := os.MkdirAll(logDir, 0o700); err != nil {
			b.Fatal(err)
		}
		content := fmt.Sprintf(
			"{\"step_index\":1,\"source\":\"USER_EXPLICIT\",\"type\":\"USER_INPUT\",\"content\":\"Inspect agy transcript %d\"}\n"+
				"{\"step_index\":2,\"source\":\"MODEL\",\"type\":\"PLANNER_RESPONSE\",\"content\":\"Looks healthy %d\"}\n",
			i, i,
		)
		if err := os.WriteFile(filepath.Join(logDir, "transcript.jsonl"), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}
}
