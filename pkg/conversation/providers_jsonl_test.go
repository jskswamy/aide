package conversation

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeFileMkdir(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestClaudeProvider_ListTitlesExclusionsAndMeta(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(root, "projects", "slug-a")

	// 1. Real session with custom-title followed by stale ai-title, api-request-blob fake user,
	// turn-1 /mcp replacement, isCompactSummary preamble, and trailing telemetry.
	realLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"isCompactSummary":true,"message":{"role":"user","content":"continuation boilerplate"}}`, ws),
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"<command-name>mcp</command-name>"}}`, ws),
		`{"type":"api-request-blob","payload":{"type":"user","message":{"role":"user","content":"FAKE NESTED"}}}`,
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Fix login timeout bug"}}`, ws),
		fmt.Sprintf(`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":[{"type":"text","text":"Increased timeout to 30s."},{"type":"tool_use","name":"Edit"}]}}`, ws),
		`{"type":"custom-title","customTitle":"Renamed Auth Fix"}`,
		`{"type":"ai-title","aiTitle":"Stale AI Title"}`,
		`{"type":"progress","data":"` + strings.Repeat("p", 4096) + `"}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(proj, "sess-real.jsonl"), []byte(realLines))

	// 2. Subagent file must be excluded.
	writeFileMkdir(t, filepath.Join(proj, "sess-real", "subagents", "agent-1.jsonl"), []byte(realLines))

	// 3. /clear fork inheriting customTitle with 0 assistant replies must be dropped.
	clearLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"/clear"}}`, ws),
		`{"type":"custom-title","customTitle":"Inherited Title"}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(proj, "sess-clear.jsonl"), []byte(clearLines))

	// 4. Image-only user prompt with assistant reply -> "[Attachment]".
	imgLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":[{"type":"image","source":{"type":"base64"}}]}}`, ws),
		fmt.Sprintf(`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"That screenshot shows a 404 error."}}`, ws),
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(proj, "sess-img.jsonl"), []byte(imgLines))

	// 5. Index-only record for LookupMeta + fallback.
	idxJSON := fmt.Sprintf(`{"entries":[{"sessionId":"sess-idx","projectPath":%q,"customTitle":"Index Custom","firstPrompt":"hello"}]}`, ws)
	writeFileMkdir(t, filepath.Join(proj, "sessions-index.json"), []byte(idxJSON))

	// 6. Auto-titled 1-turn ping dropped in List, resolved in LookupMeta.
	pingLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"hi"}}`, ws),
		fmt.Sprintf(`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"hello"}}`, ws),
		`{"type":"ai-title","aiTitle":"Greeting"}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(proj, "sess-ping.jsonl"), []byte(pingLines))

	// 7. Early custom-title ahead of >8 MiB middle gap + trailing ai-title.
	gapLines := make([]string, 0, 12)
	gapLines = append(gapLines, fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Start gap test"}}`, ws))
	gapLines = append(gapLines, `{"type":"custom-title","customTitle":"Early Custom Wins"}`)
	// Add >8.5 MiB of non-whitelisted progress telemetry so headEnd < tailPos.
	blob := `{"type":"progress","data":"` + strings.Repeat("x", 1024*1024) + `"}`
	for range 9 {
		gapLines = append(gapLines, blob)
	}
	gapLines = append(gapLines, fmt.Sprintf(`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"Done with gap."}}`, ws))
	gapLines = append(gapLines, `{"type":"ai-title","aiTitle":"Trailing AI Loses"}`)
	writeFileMkdir(t, filepath.Join(proj, "sess-gap.jsonl"), []byte(strings.Join(gapLines, "\n")+"\n"))

	p := claudeProvider{}
	store := Store{Roots: []string{root}}
	res, err := p.List(context.Background(), store, ProviderListOptions{
		WorkspaceFilter: func(w string) bool { return w == ws },
	})
	if err != nil {
		t.Fatalf("claude List: %v", err)
	}
	byID := make(map[string]Session, len(res.Sessions))
	for _, s := range res.Sessions {
		byID[s.SessionID] = s
	}
	if len(byID) != 3 {
		t.Fatalf("expected 3 accepted sessions (real, img, gap), got %d: %+v", len(byID), res.Sessions)
	}
	realSess := byID["sess-real"]
	if realSess.Title != "Renamed Auth Fix" || !realSess.ExplicitTitle {
		t.Errorf("real title = (%q, explicit=%v), want (Renamed Auth Fix, true)", realSess.Title, realSess.ExplicitTitle)
	}
	if realSess.FirstUserSnippet != "Fix login timeout bug" {
		t.Errorf("real FirstUserSnippet = %q", realSess.FirstUserSnippet)
	}
	if realSess.LastTurnRole != RoleAssistant || realSess.LastTurnSnippet != "Increased timeout to 30s." {
		t.Errorf("real last turn = (%q, %q)", realSess.LastTurnRole, realSess.LastTurnSnippet)
	}
	if byID["sess-img"].FirstUserSnippet != "[Attachment]" {
		t.Errorf("img FirstUserSnippet = %q, want [Attachment]", byID["sess-img"].FirstUserSnippet)
	}
	if byID["sess-gap"].Title != "Early Custom Wins" || !byID["sess-gap"].ExplicitTitle {
		t.Errorf("gap title = (%q, explicit=%v), want (Early Custom Wins, true)", byID["sess-gap"].Title, byID["sess-gap"].ExplicitTitle)
	}

	// ReadTurns respects compaction boundary.
	compactLines := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"old question"}}`,
		`{"type":"system","subtype":"compact_boundary","summary":"Compacted summary text"}`,
		`{"type":"user","message":{"role":"user","content":"follow-up with sk-ant-api03-1234567890abcdef"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Replied."},{"type":"tool_use","name":"Read"}]}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(proj, "sess-compact.jsonl"), []byte(compactLines))
	turns, err := p.ReadTurns(context.Background(), store, "sess-compact", ReadOptions{})
	if err != nil {
		t.Fatalf("claude ReadTurns: %v", err)
	}
	if len(turns) != 3 || turns[0].Role != RoleSummary || turns[0].Text != "Compacted summary text" {
		t.Fatalf("unexpected compacted turns: %+v", turns)
	}
	if strings.Contains(turns[1].Text, "sk-ant-") || !strings.Contains(turns[1].Text, RedactedPlaceholder) {
		t.Errorf("expected secret scrubbed in turn: %q", turns[1].Text)
	}
	if len(turns[2].ToolNames) != 1 || turns[2].ToolNames[0] != "Read" {
		t.Errorf("expected tool name Read: %+v", turns[2])
	}

	// LookupMeta resolves index-only session without opening its JSONL, plus 1-turn ping.
	meta, scanned, err := p.LookupMeta(context.Background(), store, map[string]struct{}{
		"sess-idx":  {},
		"sess-ping": {},
	}, MetaOptions{})
	if err != nil {
		t.Fatalf("claude LookupMeta: %v", err)
	}
	if scanned != 2 {
		t.Errorf("expected 2 files opened (1 sessions-index.json + 1 JSONL for sess-ping), scanned=%d", scanned)
	}
	if meta["sess-idx"].Title != "Index Custom" || meta["sess-ping"].Title != "Greeting" {
		t.Errorf("unexpected meta: %+v", meta)
	}
}

func TestClaudeLookupMeta_MergesIncompleteIndexEntries(t *testing.T) {
	root := t.TempDir()
	wsIndex := filepath.Join(t.TempDir(), "ws-index")
	wsJSONL := filepath.Join(t.TempDir(), "ws-jsonl")
	if err := os.MkdirAll(wsIndex, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsJSONL, 0o700); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(root, "projects", "slug-incomplete")

	idxJSON := fmt.Sprintf(`{"entries":[
		{"sessionId":"sess-no-ws","projectPath":"","customTitle":"Index Title Wins"},
		{"sessionId":"sess-no-title","projectPath":%q,"customTitle":"","summary":"","firstPrompt":""},
		{"sessionId":"sess-complete","projectPath":%q,"customTitle":"Complete Index Title"}
	]}`, wsIndex, wsIndex)
	writeFileMkdir(t, filepath.Join(proj, "sessions-index.json"), []byte(idxJSON))

	// sess-no-ws JSONL supplies missing workspace; index title must NOT be overwritten.
	writeFileMkdir(t, filepath.Join(proj, "sess-no-ws.jsonl"), []byte(strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"User prompt"}}`, wsJSONL),
		`{"type":"custom-title","customTitle":"JSONL Title Should Lose"}`,
	}, "\n")+"\n"))

	// sess-no-title JSONL supplies missing title; index workspace must NOT be overwritten.
	writeFileMkdir(t, filepath.Join(proj, "sess-no-title.jsonl"), []byte(strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"User prompt"}}`, wsJSONL),
		`{"type":"custom-title","customTitle":"JSONL Title Fills Gap"}`,
	}, "\n")+"\n"))

	// sess-complete JSONL must not be opened because its index entry is already complete.
	writeFileMkdir(t, filepath.Join(proj, "sess-complete.jsonl"), []byte(strings.Join([]string{
		fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Should not be read"}}`, wsJSONL),
		`{"type":"custom-title","customTitle":"JSONL Ignored"}`,
	}, "\n")+"\n"))

	meta, scanned, err := (claudeProvider{}).LookupMeta(context.Background(), Store{Roots: []string{root}}, map[string]struct{}{
		"sess-no-ws":    {},
		"sess-no-title": {},
		"sess-complete": {},
	}, MetaOptions{})
	if err != nil {
		t.Fatalf("claude LookupMeta: %v", err)
	}
	if scanned != 3 {
		t.Errorf("expected 3 files opened (1 sessions-index.json + 2 incomplete JSONLs), scanned=%d", scanned)
	}
	if got := meta["sess-no-ws"]; got.Title != "Index Title Wins" || got.Workspace != wsJSONL {
		t.Errorf("sess-no-ws = %+v, want title=%q workspace=%q", got, "Index Title Wins", wsJSONL)
	}
	if got := meta["sess-no-title"]; got.Title != "JSONL Title Fills Gap" || got.Workspace != wsIndex {
		t.Errorf("sess-no-title = %+v, want title=%q workspace=%q", got, "JSONL Title Fills Gap", wsIndex)
	}
	if got := meta["sess-complete"]; got.Title != "Complete Index Title" || got.Workspace != wsIndex {
		t.Errorf("sess-complete = %+v, want title=%q workspace=%q", got, "Complete Index Title", wsIndex)
	}
}

func TestPiAndOMPProviders_AbortedSkillLargeLineAndHistoryDB(t *testing.T) {
	piRoot := t.TempDir()
	ompRoot := t.TempDir()
	ws := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}

	// Pi session with aborted <skill> bump at end and 8.59 MiB single line.
	bigLine := `{"type":"toolResult","data":"` + strings.Repeat("b", 8*1024*1024+600*1024) + `"}`
	piLines := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"pi-main","cwd":%q}`, ws),
		`{"type":"session_info","name":"Pi Custom"}`,
		`{"type":"message","message":{"role":"user","content":"Analyze perf profile"}}`,
		bigLine,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Found hotspot in parser."},{"type":"toolCall","name":"Bash"}]}}`,
		`{"type":"message","message":{"role":"user","content":"<skill name=\"lint\">body</skill>"}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":[]}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(piRoot, "sessions", "proj", "2026-12-01_pi-main.jsonl"), []byte(piLines))

	// Pi nested subagent run & subagent-artifacts excluded.
	writeFileMkdir(t, filepath.Join(piRoot, "sessions", "proj", "pi-main", "r1", "run-0", "session.jsonl"), []byte(piLines))
	writeFileMkdir(t, filepath.Join(piRoot, "sessions", "subagent-artifacts", "sub.jsonl"), []byte(piLines))

	// Ghost Pi session containing only aborted <skill> bump.
	ghostPi := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"pi-ghost","cwd":%q}`, ws),
		`{"type":"message","message":{"role":"user","content":"<skill name=\"x\">body</skill>"}}`,
		`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":""}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(piRoot, "sessions", "proj", "pi-ghost.jsonl"), []byte(ghostPi))

	pi := piProvider{}
	piRes, err := pi.List(context.Background(), Store{Roots: []string{piRoot}}, ProviderListOptions{
		WorkspaceFilter: func(w string) bool { return w == ws },
	})
	if err != nil {
		t.Fatalf("pi List: %v", err)
	}
	if len(piRes.Sessions) != 1 || piRes.Sessions[0].SessionID != "pi-main" {
		t.Fatalf("unexpected pi sessions: %+v", piRes.Sessions)
	}
	if piRes.Sessions[0].Title != "Pi Custom" || !piRes.Sessions[0].ExplicitTitle {
		t.Errorf("pi title = (%q, %v)", piRes.Sessions[0].Title, piRes.Sessions[0].ExplicitTitle)
	}
	if piRes.Sessions[0].LastTurnSnippet != "Found hotspot in parser." {
		t.Errorf("aborted skill bump leaked into LastTurnSnippet: %q", piRes.Sessions[0].LastTurnSnippet)
	}

	piTurns, err := pi.ReadTurns(context.Background(), Store{Roots: []string{piRoot}}, "pi-main", ReadOptions{})
	if err != nil {
		t.Fatalf("pi ReadTurns: %v", err)
	}
	if len(piTurns) != 2 || piTurns[1].ToolNames[0] != "Bash" {
		t.Errorf("unexpected pi turns (aborted skill should be dropped): %+v", piTurns)
	}

	meta, scanned, err := pi.LookupMeta(context.Background(), Store{Roots: []string{piRoot}}, map[string]struct{}{
		"pi-main": {},
		"missing": {},
	}, MetaOptions{})
	if err != nil || scanned != 1 || meta["pi-main"].Title != "Pi Custom" {
		t.Errorf("pi LookupMeta = (%+v, %d, %v)", meta, scanned, err)
	}

	// OMP sessions: line-0 padded title, title_change, and history.db fallback (ignoring orphan ID).
	omp1 := strings.Join([]string{
		`{"type":"title","title":"Line0 Title"}   `,
		fmt.Sprintf(`{"type":"session","id":"omp-1","cwd":%q}`, ws),
		`{"type":"message","message":{"role":"user","content":"Hello work"}}`,
		`{"type":"message","message":{"role":"assistant","content":"Hi there"}}`,
		`{"type":"title_change","title":"Updated OMP Title"}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(ompRoot, "sessions", "proj", "omp-1.jsonl"), []byte(omp1))

	omp2 := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"omp-2","cwd":%q}`, ws),
		`{"type":"message","message":{"role":"user","content":"Investigate memory leak"}}`,
		`{"type":"message","message":{"role":"assistant","content":"Checking heap profile"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(ompRoot, "sessions", "proj", "omp-2.jsonl"), []byte(omp2))

	ompCompact := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"omp-c","cwd":%q}`, ws),
		`{"type":"message","message":{"role":"user","content":"before"}}`,
		`{"type":"branch_summary","summary":"Branch recap"}`,
		`{"type":"message","message":{"role":"user","content":"after"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(ompRoot, "sessions", "proj", "omp-c.jsonl"), []byte(ompCompact))

	histPath := filepath.Join(ompRoot, "history.db")
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(histPath)}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE session_titles (session_id TEXT PRIMARY KEY, title TEXT);
		INSERT INTO session_titles VALUES ('omp-2', 'DB Fallback Title'), ('orphan-id', 'Should Be Ignored');`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	omp := ompProvider{}
	ompRes, err := omp.List(context.Background(), Store{Roots: []string{ompRoot}}, ProviderListOptions{
		WorkspaceFilter: func(w string) bool { return w == ws },
	})
	if err != nil {
		t.Fatalf("omp List: %v", err)
	}
	ompByID := make(map[string]Session, len(ompRes.Sessions))
	for _, s := range ompRes.Sessions {
		ompByID[s.SessionID] = s
	}
	if _, hasOrphan := ompByID["orphan-id"]; hasOrphan {
		t.Error("orphan history.db row leaked into OMP list")
	}
	if ompByID["omp-1"].Title != "Updated OMP Title" || !ompByID["omp-1"].ExplicitTitle {
		t.Errorf("omp-1 title = (%q, %v)", ompByID["omp-1"].Title, ompByID["omp-1"].ExplicitTitle)
	}
	if ompByID["omp-2"].Title != "DB Fallback Title" || !ompByID["omp-2"].ExplicitTitle {
		t.Errorf("omp-2 title = (%q, %v)", ompByID["omp-2"].Title, ompByID["omp-2"].ExplicitTitle)
	}

	ompTurns, err := omp.ReadTurns(context.Background(), Store{Roots: []string{ompRoot}}, "omp-c", ReadOptions{})
	if err != nil || len(ompTurns) != 2 || ompTurns[0].Role != RoleSummary || ompTurns[0].Text != "Branch recap" {
		t.Errorf("unexpected omp compacted turns: %+v err=%v", ompTurns, err)
	}
}

func TestGeminiProvider_UnconditionalMaxInputBytes(t *testing.T) {
	root := t.TempDir()
	chatJSON := `{
		"sessionId": "gem-1",
		"messages": [
			{"type": "user", "content": "Help me debug"},
			{"type": "gemini", "content": "Checking files.", "toolCalls": [{"name": "read_file"}]}
		]
	}`
	writeFileMkdir(t, filepath.Join(root, "tmp", "myproj", "chats", "chat1.json"), []byte(chatJSON))

	g := geminiProvider{}
	// Even with RejectOversized=false, files > MaxInputBytes are skipped unconditionally.
	turns, err := g.ReadTurns(context.Background(), Store{Roots: []string{root}}, "gem-1", ReadOptions{
		MaxInputBytes:   32,
		RejectOversized: false,
	})
	if err != nil || len(turns) != 0 {
		t.Fatalf("expected oversized gemini JSON skipped unconditionally, got turns=%+v err=%v", turns, err)
	}

	turns, err = g.ReadTurns(context.Background(), Store{Roots: []string{root}}, "gem-1", ReadOptions{})
	if err != nil || len(turns) != 2 || turns[1].Role != RoleAssistant || turns[1].ToolNames[0] != "read_file" {
		t.Fatalf("unexpected gemini turns: turns=%+v err=%v", turns, err)
	}
}

func TestAiderProvider_ConfinementEnvHeaderlessAndSince(t *testing.T) {
	root := t.TempDir()
	a := aiderProvider{}

	// Reject traversal and .env* files.
	for _, bad := range []string{"../escape.md", "/etc/passwd", ".env", ".env.local", ".envrc"} {
		if _, err := a.ReadTurns(context.Background(), Store{Roots: []string{root}, HistoryFile: bad}, "id", ReadOptions{}); err == nil {
			t.Errorf("expected error for forbidden aider HistoryFile %q", bad)
		}
	}

	// Headerless file returns nil, nil.
	writeFileMkdir(t, filepath.Join(root, "noheader.md"), []byte("just notes without aider header\n"))
	turns, err := a.ReadTurns(context.Background(), Store{Roots: []string{root}, HistoryFile: "noheader.md"}, "id", ReadOptions{})
	if err != nil || len(turns) != 0 {
		t.Fatalf("expected nil,nil for headerless file, got turns=%+v err=%v", turns, err)
	}

	// Multi-section history with -2s Since tolerance and secret scrubbing.
	hist := strings.Join([]string{
		"# aider chat started at 2026-12-19 10:00:00",
		"#### old prompt",
		"# aider chat started at 2026-12-19 10:05:00",
		"#### new prompt with ghp_1234567890abcdefghijkl",
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(root, ".aider.chat.history.md"), []byte(hist))

	since, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-19 10:05:01", time.Local)
	turns, err = a.ReadTurns(context.Background(), Store{Roots: []string{root}}, "id", ReadOptions{Since: since})
	if err != nil || len(turns) != 1 || turns[0].Role != RoleTranscript {
		t.Fatalf("expected 1 transcript turn with -2s tolerance, got turns=%+v err=%v", turns, err)
	}
	if strings.Contains(turns[0].Text, "old prompt") || strings.Contains(turns[0].Text, "ghp_") || !strings.Contains(turns[0].Text, RedactedPlaceholder) {
		t.Errorf("unexpected aider text: %q", turns[0].Text)
	}

	// Since after all headers returns nil, nil (preserves VTFallback).
	future := since.Add(time.Hour)
	turns, err = a.ReadTurns(context.Background(), Store{Roots: []string{root}}, "id", ReadOptions{Since: future})
	if err != nil || len(turns) != 0 {
		t.Fatalf("expected nil,nil when Since after all headers, got turns=%+v err=%v", turns, err)
	}

	// Zero Since returns latest header section; RejectOversized returns error; missing returns nil, nil.
	turns, err = a.ReadTurns(context.Background(), Store{Roots: []string{root}}, "id", ReadOptions{})
	if err != nil || len(turns) != 1 || strings.Contains(turns[0].Text, "old prompt") {
		t.Fatalf("expected latest aider section, got turns=%+v err=%v", turns, err)
	}
	if _, err := a.ReadTurns(context.Background(), Store{Roots: []string{root}}, "id", ReadOptions{MaxInputBytes: 8, RejectOversized: true}); err == nil {
		t.Error("expected error when RejectOversized=true")
	}
	if turns, err := a.ReadTurns(context.Background(), Store{Roots: []string{root}, HistoryFile: "missing.md"}, "id", ReadOptions{}); err != nil || len(turns) != 0 {
		t.Errorf("expected nil,nil for missing aider history, got %+v %v", turns, err)
	}
}

func TestJSONLProviders_StarvationCompactionAndWarnings(t *testing.T) {
	// Claude: 25 newer foreign-profile sessions ahead of 2 valid sessions return both valid sessions.
	cRoot := t.TempDir()
	wsOK := filepath.Join(t.TempDir(), "ok")
	wsOther := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(wsOK, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsOther, 0o700); err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(cRoot, "projects", "p")
	baseTime := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for i := range 2 {
		p := filepath.Join(proj, fmt.Sprintf("valid-%d.jsonl", i))
		data := fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Valid task %d"}}`+"\n"+
			`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"Done %d"}}`+"\n", wsOK, i, wsOK, i)
		writeFileMkdir(t, p, []byte(data))
		_ = os.Chtimes(p, baseTime, baseTime)
	}
	for i := range 25 {
		p := filepath.Join(proj, fmt.Sprintf("foreign-%d.jsonl", i))
		data := fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Foreign task %d"}}`+"\n"+
			`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"Done"}}`+"\n", wsOther, i, wsOther)
		writeFileMkdir(t, p, []byte(data))
		ts := baseTime.Add(time.Duration(i+1) * time.Minute)
		_ = os.Chtimes(p, ts, ts)
	}
	cp := claudeProvider{}
	res, err := cp.List(context.Background(), Store{Roots: []string{cRoot}}, ProviderListOptions{
		MaxSessions:     5,
		WorkspaceFilter: func(w string) bool { return w == wsOK },
	})
	if err != nil || len(res.Sessions) != 2 || res.ScannedRecords != 27 {
		t.Fatalf("starvation test failed: len=%d scanned=%d err=%v", len(res.Sessions), res.ScannedRecords, err)
	}

	// Claude ReadTurns: isCompactSummary resets retained turns, RejectOversized errors.
	csPath := filepath.Join(proj, "iscompact.jsonl")
	csData := strings.Join([]string{
		`{"type":"user","message":{"role":"user","content":"before"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":"Summary from compact"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":"after"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, csPath, []byte(csData))
	turns, err := cp.ReadTurns(context.Background(), Store{Roots: []string{cRoot}}, "iscompact", ReadOptions{})
	if err != nil || len(turns) != 2 || turns[0].Role != RoleSummary || turns[0].Text != "Summary from compact" {
		t.Errorf("isCompactSummary turns mismatch: %+v err=%v", turns, err)
	}
	if _, err := cp.ReadTurns(context.Background(), Store{Roots: []string{cRoot}}, "iscompact", ReadOptions{MaxInputBytes: 10, RejectOversized: true}); err == nil {
		t.Error("expected error for oversized Claude transcript")
	}

	// Pi: header-ID fallback lookup and compaction reset in ReadTurns.
	piRoot := t.TempDir()
	piData := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"hdr-only-id","cwd":%q}`, wsOK),
		`{"type":"message","message":{"role":"user","content":"old"}}`,
		`{"type":"compaction","summary":"Pi summary"}`,
		`{"type":"message","message":{"role":"user","content":"new"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(piRoot, "sessions", "p", "other-name.jsonl"), []byte(piData))
	pi := piProvider{}
	pturns, err := pi.ReadTurns(context.Background(), Store{Roots: []string{piRoot}}, "hdr-only-id", ReadOptions{})
	if err != nil || len(pturns) != 2 || pturns[0].Role != RoleSummary || pturns[0].Text != "Pi summary" {
		t.Errorf("pi header/compaction turns mismatch: %+v err=%v", pturns, err)
	}

	// OMP: corrupt history.db emits non-fatal warning rather than failing List.
	ompRoot := t.TempDir()
	ompData := strings.Join([]string{
		fmt.Sprintf(`{"type":"session","id":"omp-w","cwd":%q}`, wsOK),
		`{"type":"message","message":{"role":"user","content":"Need help with build"}}`,
		`{"type":"message","message":{"role":"assistant","content":"Sure thing"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(ompRoot, "sessions", "p", "omp-w.jsonl"), []byte(ompData))
	writeFileMkdir(t, filepath.Join(ompRoot, "history.db"), []byte("not a sqlite database"))
	omp := ompProvider{}
	ompRes, err := omp.List(context.Background(), Store{Roots: []string{ompRoot}}, ProviderListOptions{
		WorkspaceFilter: func(w string) bool { return w == wsOK },
	})
	if err != nil || len(ompRes.Sessions) != 1 || len(ompRes.Warnings) == 0 {
		t.Errorf("expected OMP warning on corrupt history.db, got sessions=%d warnings=%v err=%v", len(ompRes.Sessions), ompRes.Warnings, err)
	}
}

func TestJSONLProviders_SymlinkedStoreRootAndOMPHeaderFallback(t *testing.T) {
	base := t.TempDir()
	realRoot := filepath.Join(base, "real")
	symRoot := filepath.Join(base, "sym")
	ws := filepath.Join(base, "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}

	claudeLine := fmt.Sprintf(`{"type":"user","cwd":%q,"message":{"role":"user","content":"Hello world"}}`+"\n"+
		`{"type":"assistant","cwd":%q,"message":{"role":"assistant","content":"Hi"}}`+"\n", ws, ws)
	writeFileMkdir(t, filepath.Join(realRoot, "projects", "p", "c1.jsonl"), []byte(claudeLine))

	piOMPLine := strings.Join([]string{
		`{"type":"title","title":"Padded Title"}   `,
		fmt.Sprintf(`{"type":"session","id":"omp-hdr-id","cwd":%q}`, ws),
		`{"type":"message","message":{"role":"user","content":"Need review"}}`,
		`{"type":"message","message":{"role":"assistant","content":"Looking"}}`,
	}, "\n") + "\n"
	writeFileMkdir(t, filepath.Join(realRoot, "sessions", "p", "unmatched-name.jsonl"), []byte(piOMPLine))

	geminiJSON := `{"sessionId":"g1","messages":[{"type":"user","content":"hi"}]}`
	writeFileMkdir(t, filepath.Join(realRoot, "tmp", "p", "chats", "chat.json"), []byte(geminiJSON))

	aiderMD := "# aider chat started at 2026-12-19 10:00:00\n#### hello\n"
	writeFileMkdir(t, filepath.Join(realRoot, ".aider.chat.history.md"), []byte(aiderMD))

	if err := os.Symlink(realRoot, symRoot); err != nil {
		t.Fatal(err)
	}

	symStore := Store{Roots: []string{symRoot}}
	filter := func(w string) bool { return w == ws }

	// List must reject symlinked Store.Roots[0] (return zero sessions).
	if res, _ := (claudeProvider{}).List(context.Background(), symStore, ProviderListOptions{WorkspaceFilter: filter}); len(res.Sessions) != 0 {
		t.Errorf("claude List followed symlinked Store.Roots[0]: %+v", res.Sessions)
	}
	if res, _ := (piProvider{}).List(context.Background(), symStore, ProviderListOptions{WorkspaceFilter: filter}); len(res.Sessions) != 0 {
		t.Errorf("pi List followed symlinked Store.Roots[0]: %+v", res.Sessions)
	}
	if res, _ := (ompProvider{}).List(context.Background(), symStore, ProviderListOptions{WorkspaceFilter: filter}); len(res.Sessions) != 0 {
		t.Errorf("omp List followed symlinked Store.Roots[0]: %+v", res.Sessions)
	}
	// ReadTurns must error on symlinked Store.Roots[0].
	if _, err := (claudeProvider{}).ReadTurns(context.Background(), symStore, "c1", ReadOptions{}); err == nil {
		t.Error("claude ReadTurns followed symlinked Store.Roots[0]")
	}
	if _, err := (geminiProvider{}).ReadTurns(context.Background(), symStore, "g1", ReadOptions{}); err == nil {
		t.Error("gemini ReadTurns followed symlinked Store.Roots[0]")
	}
	if _, err := (aiderProvider{}).ReadTurns(context.Background(), symStore, "a1", ReadOptions{}); err == nil {
		t.Error("aider ReadTurns followed symlinked Store.Roots[0]")
	}

	// OMP ReadTurns finds session ID on line 1 after leading line-0 title record.
	turns, err := (ompProvider{}).ReadTurns(context.Background(), Store{Roots: []string{realRoot}}, "omp-hdr-id", ReadOptions{})
	if err != nil || len(turns) != 2 || turns[0].Text != "Need review" {
		t.Errorf("OMP header fallback after line-0 title failed: turns=%+v err=%v", turns, err)
	}
}

// syntheticJSONLReader serves a fixed head, a repeating filler line across a
// virtual middle gap, and a fixed tail without allocating the full file in RAM.
type syntheticJSONLReader struct {
	head      []byte
	filler    []byte
	gapEnd    int64
	tail      []byte
	totalSize int64
	pos       int64
	bytesRead int64
	reads     int
	onRead    func(reads int, pos int64)
}

func newSyntheticJSONLReader(head, filler, tail []byte, gapBytes int64) *syntheticJSONLReader {
	gapEnd := int64(len(head)) + gapBytes
	return &syntheticJSONLReader{
		head:      head,
		filler:    filler,
		gapEnd:    gapEnd,
		tail:      tail,
		totalSize: gapEnd + int64(len(tail)),
	}
}

func (s *syntheticJSONLReader) Read(p []byte) (int, error) {
	if s.pos >= s.totalSize {
		return 0, io.EOF
	}
	s.reads++
	if s.onRead != nil {
		s.onRead(s.reads, s.pos)
	}
	written := 0
	for written < len(p) && s.pos < s.totalSize {
		switch {
		case s.pos < int64(len(s.head)):
			n := copy(p[written:], s.head[s.pos:])
			written += n
			s.pos += int64(n)
		case s.pos < s.gapEnd:
			avail := min(int64(len(p)-written), s.gapEnd-s.pos)
			off := (s.pos - int64(len(s.head))) % int64(len(s.filler))
			n := copy(p[written:written+int(avail)], s.filler[off:])
			written += n
			s.pos += int64(n)
		default:
			n := copy(p[written:], s.tail[s.pos-s.gapEnd:])
			written += n
			s.pos += int64(n)
		}
	}
	s.bytesRead += int64(written)
	return written, nil
}

func (s *syntheticJSONLReader) Seek(offset int64, whence int) (int64, error) {
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = s.pos + offset
	case io.SeekEnd:
		next = s.totalSize + offset
	default:
		return 0, errors.New("invalid whence")
	}
	if next < 0 {
		return 0, errors.New("negative seek")
	}
	s.pos = next
	return next, nil
}

func TestScanJSONLCtx_StopsOnCancel(t *testing.T) {
	data := bytes.Repeat([]byte(`{"type":"progress","data":"0123456789abcdef"}`+"\n"), 5000)

	t.Run("forward pre-cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		sr := newSyntheticJSONLReader(data, []byte("\n"), nil, 0)
		_, err := scanJSONLForwardCtx(ctx, sr, 0, func([]byte) bool {
			t.Fatal("callback invoked with cancelled context")
			return true
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if sr.bytesRead != 0 {
			t.Fatalf("bytesRead = %d, want 0", sr.bytesRead)
		}
	})

	t.Run("backward cancels mid-scan", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		sr := newSyntheticJSONLReader(data, []byte("\n"), nil, 0)
		called := 0
		_, err := scanJSONLBackwardCtx(ctx, sr, sr.totalSize, 0, 0, func([]byte) bool {
			called++
			if called == 3 {
				cancel()
			}
			return true
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if called != 3 {
			t.Fatalf("called = %d, want 3", called)
		}
		if sr.bytesRead > int64(jsonlChunkBytes) {
			t.Fatalf("read too many bytes after cancel: %d", sr.bytesRead)
		}
	})
}

func TestTitleGapScan_BoundsAndCancellation(t *testing.T) {
	// Virtual 100 MiB gap between head and tail, exceeding head (8 MiB) + tail (32 MiB) + gap (32 MiB).
	const gapBytes int64 = 100 << 20
	const maxExpectedRead = int64(jsonlHeadScanBytes + jsonlTailScanBytes + jsonlTitleGapScanBytes + 2*jsonlChunkBytes)

	cases := []struct {
		name   string
		head   string
		filler string
		tail   string
		run    func(ctx context.Context, sr *syntheticJSONLReader) bool
	}{
		{
			name:   "claude",
			head:   `{"type":"user","cwd":"/ws","message":{"role":"user","content":"start"}}` + "\n",
			filler: `{"type":"progress","data":"` + strings.Repeat("x", 200) + `"}` + "\n",
			tail:   `{"type":"assistant","cwd":"/ws","message":{"role":"assistant","content":"end"}}` + "\n",
			run: func(ctx context.Context, sr *syntheticJSONLReader) bool {
				_, ok := parseClaudeMetaStream(ctx, sr, sr.totalSize, "sess-gap", claudeIndexRecord{}, nil, false)
				return ok
			},
		},
		{
			name:   "pi",
			head:   `{"type":"session","id":"pi-gap","cwd":"/ws"}` + "\n" + `{"type":"message","message":{"role":"user","content":"start"}}` + "\n",
			filler: `{"type":"custom","data":"` + strings.Repeat("y", 200) + `"}` + "\n",
			tail:   `{"type":"message","message":{"role":"assistant","content":"end"}}` + "\n",
			run: func(ctx context.Context, sr *syntheticJSONLReader) bool {
				_, _, ok := parsePiOMPMetaStream(ctx, sr, sr.totalSize, "pi", "pi-gap", false, nil, false)
				return ok
			},
		},
		{
			name:   "omp",
			head:   `{"type":"session","id":"omp-gap","cwd":"/ws"}` + "\n" + `{"type":"message","message":{"role":"user","content":"start"}}` + "\n",
			filler: `{"type":"custom","data":"` + strings.Repeat("z", 200) + `"}` + "\n",
			tail:   `{"type":"message","message":{"role":"assistant","content":"end"}}` + "\n",
			run: func(ctx context.Context, sr *syntheticJSONLReader) bool {
				_, _, ok := parsePiOMPMetaStream(ctx, sr, sr.totalSize, "omp", "omp-gap", true, nil, false)
				return ok
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/byte_budget", func(t *testing.T) {
			sr := newSyntheticJSONLReader([]byte(tc.head), []byte(tc.filler), []byte(tc.tail), gapBytes)
			if !tc.run(context.Background(), sr) {
				t.Fatalf("%s: expected ok=true for active context", tc.name)
			}
			if sr.bytesRead > maxExpectedRead {
				t.Fatalf("%s: bytesRead = %d exceeds bounded budget %d (totalSize=%d)",
					tc.name, sr.bytesRead, maxExpectedRead, sr.totalSize)
			}
		})

		t.Run(tc.name+"/cancel_during_gap", func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sr := newSyntheticJSONLReader([]byte(tc.head), []byte(tc.filler), []byte(tc.tail), gapBytes)
			gapThreshold := sr.totalSize - jsonlTailScanBytes
			sr.onRead = func(_ int, pos int64) {
				if pos > int64(jsonlHeadScanBytes) && pos < gapThreshold {
					cancel()
				}
			}
			if tc.run(ctx, sr) {
				t.Fatalf("%s: expected ok=false when cancelled during gap scan", tc.name)
			}
			if ctx.Err() == nil {
				t.Fatalf("%s: expected context to be cancelled during gap scan", tc.name)
			}
			earlyLimit := int64(jsonlHeadScanBytes + jsonlTailScanBytes + 4*jsonlChunkBytes)
			if sr.bytesRead > earlyLimit {
				t.Fatalf("%s: gap scan did not stop promptly on cancel: bytesRead=%d > %d",
					tc.name, sr.bytesRead, earlyLimit)
			}
		})
	}
}

func TestJSONLTrimOldestTurns_KeepsNewestSingleTurn(t *testing.T) {
	turns := []Turn{
		{Role: RoleUser, Text: "older turn"},
		{Role: RoleAssistant, Text: "newest turn exceeding budget"},
	}
	got := jsonlTrimOldestTurns(turns, 5)
	if len(got) != 1 || got[0].Text != "newest turn exceeding budget" {
		t.Fatalf("expected newest turn preserved, got %+v", got)
	}
}

func TestClaudeLookupMeta_Phase1RespectsMaxFilesScanned(t *testing.T) {
	root := t.TempDir()
	ws := filepath.Join(t.TempDir(), "ws")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		proj := filepath.Join(root, "projects", fmt.Sprintf("slug-%d", i))
		idxJSON := fmt.Sprintf(`{"entries":[{"sessionId":"sess-%d","projectPath":%q,"customTitle":"Title %d"}]}`, i, ws, i)
		writeFileMkdir(t, filepath.Join(proj, "sessions-index.json"), []byte(idxJSON))
	}
	_, scanned, err := (claudeProvider{}).LookupMeta(context.Background(), Store{Roots: []string{root}}, map[string]struct{}{
		"sess-nonexistent": {},
	}, MetaOptions{MaxFilesScanned: 2})
	if err != nil {
		t.Fatalf("LookupMeta: %v", err)
	}
	if scanned != 2 {
		t.Fatalf("expected Phase 1 to stop at MaxFilesScanned=2, got scanned=%d", scanned)
	}
}

func TestClaudeAndPiReadTurns_HiddenAndAbortedSkillDoNotEvictEarlierTurns(t *testing.T) {
	// Claude: a tail full of hidden wrapper tags that clean to empty must not evict useful earlier turns.
	claudeRoot := t.TempDir()
	claudeFile := filepath.Join(claudeRoot, "projects", "slug", "claude-hidden.jsonl")
	hiddenTail := "<system-reminder>" + strings.Repeat("hidden-wrapper-payload-", 40) + "</system-reminder>"
	writeFileMkdir(t, claudeFile, []byte(
		`{"type":"user","message":{"role":"user","content":"Keep this earlier question"}}`+"\n"+
			`{"type":"assistant","message":{"role":"assistant","content":"Keep this earlier answer"}}`+"\n"+
			fmt.Sprintf(`{"type":"user","message":{"role":"user","content":%q}}`, hiddenTail)+"\n",
	))
	claudeTurns, err := (claudeProvider{}).ReadTurns(context.Background(), Store{Roots: []string{claudeRoot}}, "claude-hidden", ReadOptions{MaxInputBytes: 80})
	if err != nil {
		t.Fatalf("claude ReadTurns: %v", err)
	}
	if len(claudeTurns) != 2 || claudeTurns[0].Text != "Keep this earlier question" || claudeTurns[1].Text != "Keep this earlier answer" {
		t.Fatalf("hidden tail evicted earlier Claude turns: %+v", claudeTurns)
	}

	// Pi: a large skill-only user turn followed by an aborted empty assistant reply must not evict earlier turns.
	piRoot := t.TempDir()
	piFile := filepath.Join(piRoot, "sessions", "proj", "2026-12-20_pi-aborted.jsonl")
	bigSkill := `<skill name="demo">` + strings.Repeat("skill-body-", 30) + `</skill>`
	writeFileMkdir(t, piFile, []byte(
		`{"type":"session","id":"pi-aborted","cwd":"/tmp/ws"}`+"\n"+
			`{"type":"message","message":{"role":"user","content":"Earlier user question"}}`+"\n"+
			`{"type":"message","message":{"role":"assistant","content":"Earlier assistant answer"}}`+"\n"+
			fmt.Sprintf(`{"type":"message","message":{"role":"user","content":%q}}`, bigSkill)+"\n"+
			`{"type":"message","message":{"role":"assistant","stopReason":"aborted","content":""}}`+"\n",
	))
	piTurns, err := (piProvider{}).ReadTurns(context.Background(), Store{Roots: []string{piRoot}}, "pi-aborted", ReadOptions{MaxInputBytes: 80})
	if err != nil {
		t.Fatalf("pi ReadTurns: %v", err)
	}
	if len(piTurns) != 2 || piTurns[0].Text != "Earlier user question" || piTurns[1].Text != "Earlier assistant answer" {
		t.Fatalf("aborted skill turn evicted earlier Pi turns: %+v", piTurns)
	}
}
