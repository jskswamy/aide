package transcript

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

func TestExtractTurns_AllFileHarnessesAndLargeJSONL(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home}

	// 1. Claude with compaction boundary + >32 MiB trailing window test.
	claudeProj := filepath.Join(home, ".claude", "projects", "-tmp-repo")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeFile := filepath.Join(claudeProj, "claude-sess-1.jsonl")
	{
		f, err := os.Create(claudeFile)
		if err != nil {
			t.Fatal(err)
		}
		// Write >32 MiB of older filler turns so the file exceeds DefaultMaxInputBytes.
		filler := `{"type":"user","cwd":"/tmp/repo","message":{"role":"user","content":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
		for range 8500 {
			if _, err := f.WriteString(filler); err != nil {
				t.Fatal(err)
			}
		}
		// Append compaction boundary + recent turns near EOF.
		tail := strings.Join([]string{
			`{"type":"system","subtype":"compact_boundary","summary":"Compacted earlier work"}`,
			`{"type":"user","message":{"role":"user","content":"Fix the auth bug"}}`,
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Patched auth handler"},{"type":"tool_use","name":"edit_file"}]}}`,
		}, "\n") + "\n"
		if _, err := f.WriteString(tail); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	turns, err := ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "claude",
		SessionID: "claude-sess-1",
		Env:       env,
	})
	if err != nil {
		t.Fatalf("ExtractTurns(claude >32MiB) error: %v", err)
	}
	if len(turns) != 3 {
		t.Fatalf("claude turns = %d (%+v), want 3", len(turns), turns)
	}
	if turns[0].Role != "summary" || turns[1].Text != "Fix the auth bug" || len(turns[2].ToolNames) != 1 || turns[2].ToolNames[0] != "edit_file" {
		t.Errorf("unexpected claude turns: %+v", turns)
	}

	// 2. Codex date-sharded JSONL.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "17")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexData := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"codex-sess-1","cwd":"/tmp/codex-repo"}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"Check codex tests"}}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"All green"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "rollout-codex-sess-1.jsonl"), []byte(codexData), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "codex",
		SessionID: "codex-sess-1",
		Env:       env,
	})
	if err != nil || len(turns) != 2 {
		t.Fatalf("codex turns = %d err=%v, want 2", len(turns), err)
	}

	// 3. Pi JSONL.
	piDir := filepath.Join(home, ".pi", "agent", "sessions", "--tmp-pi--")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piData := strings.Join([]string{
		`{"type":"session","id":"pi-sess-1","cwd":"/tmp/pi"}`,
		`{"type":"session_info","name":"Pi refactor"}`,
		`{"type":"message","message":{"role":"user","content":"Refactor parser"}}`,
		`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Done"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(piDir, "2026-12-17_pi-sess-1.jsonl"), []byte(piData), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "pi",
		SessionID: "pi-sess-1",
		Env:       env,
	})
	if err != nil || len(turns) != 2 {
		t.Fatalf("pi turns = %d err=%v, want 2", len(turns), err)
	}

	// 4. Agy transcript.jsonl.
	agyLogDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "agy-sess-1", ".system_generated", "logs")
	if err := os.MkdirAll(agyLogDir, 0o755); err != nil {
		t.Fatal(err)
	}
	agyData := strings.Join([]string{
		`{"type":"USER_INPUT","content":"Explain sandbox policy"}`,
		`{"type":"PLANNER_RESPONSE","content":"Here is how it works","tool_calls":[{"name":"read_file"}]}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(agyLogDir, "transcript.jsonl"), []byte(agyData), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "agy",
		SessionID: "agy-sess-1",
		Env:       env,
	})
	if err != nil || len(turns) != 2 {
		t.Fatalf("agy turns = %d err=%v, want 2", len(turns), err)
	}

	// 5. Gemini JSON & Aider markdown (handoff compatibility).
	gemDir := filepath.Join(home, ".gemini", "tmp", "proj")
	if err := os.MkdirAll(gemDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gemDoc := `{"sessionId":"gem-1","messages":[{"type":"user","content":"Hi"},{"type":"gemini","content":"Hello"}]}`
	if err := os.WriteFile(filepath.Join(gemDir, "chat.json"), []byte(gemDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "gemini",
		SessionID: "gem-1",
		Env:       env,
	})
	if err != nil || len(turns) != 2 {
		t.Fatalf("gemini turns = %d err=%v, want 2", len(turns), err)
	}

	aiderRepo := t.TempDir()
	aiderHist := "# aider chat started at 2026-12-17 10:00:00\n\n#### fix bug\nDone.\n"
	if err := os.WriteFile(filepath.Join(aiderRepo, ".aider.chat.history.md"), []byte(aiderHist), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:     "aider",
		ProjectRoot: aiderRepo,
	})
	if err != nil || len(turns) != 1 || turns[0].Role != "transcript" {
		t.Fatalf("aider turns = %+v err=%v", turns, err)
	}
}

func TestListProfileSessions_DefaultWorkspaceFilteringAndDedup(t *testing.T) {
	home := t.TempDir()
	workRepo := filepath.Join(home, "work-svc")
	personalRepo := filepath.Join(home, "personal-app")
	deletedRepo := filepath.Join(home, "deleted-repo")

	// Create workRepo with a remote matching the named "work" profile.
	if err := os.MkdirAll(filepath.Join(workRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workRepo, ".git", "config"), []byte("[remote \"origin\"]\n\turl = git@github.com:corp/work-svc.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Create personalRepo with no matching named profile rule.
	if err := os.MkdirAll(filepath.Join(personalRepo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(personalRepo, ".git", "config"), []byte("[remote \"origin\"]\n\turl = git@github.com:alice/personal-app.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Write Claude sessions under ~/.claude/projects:
	// - work-sess (workspace = workRepo -> must be excluded on default via SourceMatch)
	// - personal-sess (workspace = personalRepo -> must be kept on default even if default_profile=work)
	// - deleted-sess (workspace = deletedRepo -> must be excluded fail-closed because work has match.remote)
	// - empty-ws-sess (workspace = "" -> must be excluded on default)
	claudeProj := filepath.Join(home, ".claude", "projects", "-repo")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	writeClaude := func(dir, id, cwd, prompt string) {
		t.Helper()
		rec, _ := json.Marshal(map[string]any{
			"type": "user",
			"cwd":  cwd,
			"message": map[string]any{
				"role":    "user",
				"content": prompt,
			},
		})
		if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), append(rec, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeClaude(claudeProj, "work-sess", workRepo, "Deploy corp service")
	writeClaude(claudeProj, "personal-sess", personalRepo, "Build hobby app with secret-token-12345678")
	writeClaude(claudeProj, "deleted-sess", deletedRepo, "Old deleted repo")
	writeClaude(claudeProj, "empty-ws-sess", "", "No workspace")

	cfg := &config.Config{
		DefaultContext: "work", // SourceDefault fallback must NOT hide unbound default workspaces!
		Contexts: map[string]config.Context{
			"default": {Name: "default"},
			"work": {
				Name:    "work",
				Profile: "work",
				Match: []config.MatchRule{
					{Remote: "github.com/corp/*"},
				},
			},
		},
	}

	res := ListProfileSessions(context.Background(), ListOptions{
		Config:       cfg,
		ProfileName:  config.DefaultProfileName,
		Context:      cfg.Contexts["default"],
		HomeDir:      home,
		ExactSecrets: []string{"secret-token-12345678"},
	})
	if len(res.Sessions) != 1 {
		t.Fatalf("default profile sessions = %d (%+v), want 1 (personal-sess)", len(res.Sessions), res.Sessions)
	}
	got := res.Sessions[0]
	if got.SessionID != "personal-sess" {
		t.Errorf("SessionID = %q, want personal-sess", got.SessionID)
	}
	if strings.Contains(got.Title, "secret-token-12345678") || strings.Contains(got.FirstUserSnippet, "secret-token-12345678") {
		t.Errorf("live secret leaked into session metadata: %+v", got)
	}

	// Named profile must skip agy and record the reason.
	namedRes := ListProfileSessions(context.Background(), ListOptions{
		Config:      cfg,
		ProfileName: "work",
		Context:     cfg.Contexts["work"],
		HomeDir:     home,
	})
	if namedRes.SkippedHarnesses["agy"] == "" {
		t.Errorf("expected agy to be recorded in SkippedHarnesses for named profile, got %+v", namedRes.SkippedHarnesses)
	}
}

func TestListProfileSessions_GitIncludeAndGlobalInsteadOfParity(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	home := t.TempDir()
	// Global ~/.gitconfig rewrites "corp:" -> "git@github.com:corp/".
	globalGitCfg := "[url \"git@github.com:corp/\"]\n\tinsteadOf = corp:\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(globalGitCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	initRepo := func(name, gitConfig string, extraFiles map[string]string) string {
		t.Helper()
		dir := filepath.Join(home, name)
		cmd := exec.Command("git", "init", dir)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init %s: %v\n%s", name, err, out)
		}
		for rel, body := range extraFiles {
			if err := os.WriteFile(filepath.Join(dir, ".git", rel), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, ".git", "config"), []byte(gitConfig), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	rewrittenWorkRepo := initRepo(
		"rewritten-work",
		"[core]\n\trepositoryformatversion = 0\n[remote \"origin\"]\n\turl = corp:payments.git\n",
		nil,
	)
	includedWorkRepo := initRepo(
		"included-work",
		"[core]\n\trepositoryformatversion = 0\n[include]\n\tpath = remote.inc\n",
		map[string]string{"remote.inc": "[remote \"origin\"]\n\turl = git@github.com:corp/billing.git\n"},
	)
	includedPersonalRepo := initRepo(
		"included-personal",
		"[core]\n\trepositoryformatversion = 0\n[include]\n\tpath = aliases.inc\n[remote \"origin\"]\n\turl = git@github.com:alice/notes.git\n",
		map[string]string{"aliases.inc": "[alias]\n\tst = status\n"},
	)

	claudeProj := filepath.Join(home, ".claude", "projects", "-parity")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	writeClaude := func(id, cwd, prompt string) {
		t.Helper()
		rec, _ := json.Marshal(map[string]any{
			"type":    "user",
			"cwd":     cwd,
			"message": map[string]any{"role": "user", "content": prompt},
		})
		if err := os.WriteFile(filepath.Join(claudeProj, id+".jsonl"), append(rec, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeClaude("sess-rewritten-work", rewrittenWorkRepo, "Payments task")
	writeClaude("sess-included-work", includedWorkRepo, "Billing task")
	writeClaude("sess-included-personal", includedPersonalRepo, "Personal notes")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"default": {Name: "default"},
			"work": {
				Name:    "work",
				Profile: "work",
				Match:   []config.MatchRule{{Remote: "github.com/corp/*"}},
			},
		},
	}

	res := ListProfileSessions(context.Background(), ListOptions{
		Config:      cfg,
		ProfileName: config.DefaultProfileName,
		Context:     cfg.Contexts["default"],
		HomeDir:     home,
	})
	var gotIDs []string
	for _, s := range res.Sessions {
		gotIDs = append(gotIDs, s.SessionID)
	}
	if len(gotIDs) != 1 || gotIDs[0] != "sess-included-personal" {
		t.Fatalf("default profile sessions = %v, want [sess-included-personal] (rewritten/included work repos must be excluded, personal included repo kept)", gotIDs)
	}
}

func TestFilterSessions_WeightedMultiTokenRanking(t *testing.T) {
	now := time.Now()
	sessions := []SessionEntry{
		{Harness: "pi", SessionID: "s1", Workspace: "/repo/alpha", Title: "Misc work", FirstUserSnippet: "fix oauth login", UpdatedAt: now},
		{Harness: "claude", SessionID: "s2", Workspace: "/repo/oauth-service", Title: "Refactor handler", FirstUserSnippet: "login flow", UpdatedAt: now.Add(-time.Hour)},
		{Harness: "codex", SessionID: "s3", Workspace: "/repo/app", Title: "Fix OAuth login", FirstUserSnippet: "details", UpdatedAt: now.Add(-2 * time.Hour)},
	}
	got := FilterSessions(sessions, "oauth login")
	if len(got) != 3 {
		t.Fatalf("FilterSessions len = %d, want 3", len(got))
	}
	// s3 matches both tokens in Title (3+3=6) > s2 (2+1=3) > s1 (1+1=2).
	if got[0].SessionID != "s3" || got[1].SessionID != "s2" || got[2].SessionID != "s1" {
		t.Errorf("unexpected ranking order: %q, %q, %q; want s3, s2, s1", got[0].SessionID, got[1].SessionID, got[2].SessionID)
	}
}

func TestListProfileSessions_FileCapTruncation(t *testing.T) {
	home := t.TempDir()
	claudeProj := filepath.Join(home, ".claude", "projects", "-repo")
	ws := filepath.Join(home, "repo")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2", "s3"} {
		rec, _ := json.Marshal(map[string]any{"type": "user", "cwd": ws, "message": map[string]any{"role": "user", "content": id}})
		if err := os.WriteFile(filepath.Join(claudeProj, id+".jsonl"), append(rec, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	res := ListProfileSessions(context.Background(), ListOptions{
		ProfileName: config.DefaultProfileName,
		Context:     config.Context{Name: config.DefaultProfileName},
		HomeDir:     home,
		MaxFiles:    2,
	})
	if !res.Truncated || len(res.Sessions) != 2 {
		t.Errorf("expected Truncated=true and 2 sessions, got Truncated=%v len=%d", res.Truncated, len(res.Sessions))
	}
}

func TestListProfileSessions_MultiHarnessAndHeadTail(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "workspace")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	// Claude sessions-index.json + >128 KiB JSONL (exercises ReadHeadTail head+tail split).
	claudeProj := filepath.Join(home, ".claude", "projects", "-ws")
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	idxJSON := `{"entries":[{"sessionId":"c-big","projectPath":` + mustJSON(t, ws) + `,"customTitle":"Big Claude Session","firstPrompt":"Start work"}]}`
	if err := os.WriteFile(filepath.Join(claudeProj, "sessions-index.json"), []byte(idxJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	var big strings.Builder
	big.WriteString(`{"type":"user","cwd":` + mustJSON(t, ws) + `,"message":{"role":"user","content":"Start work"}}` + "\n")
	pad := `{"type":"assistant","message":{"role":"assistant","content":"` + strings.Repeat("a", 2000) + `"}}` + "\n"
	for range 80 {
		big.WriteString(pad)
	}
	big.WriteString(`{"type":"assistant","message":{"role":"assistant","content":"Final tail answer"}}` + "\n")
	if err := os.WriteFile(filepath.Join(claudeProj, "c-big.jsonl"), []byte(big.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	// Codex session.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "17")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexBody := `{"type":"session_meta","payload":{"id":"cx-1","cwd":` + mustJSON(t, ws) + `}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"user_message","message":"Codex prompt"}}` + "\n" +
		`{"type":"event_msg","payload":{"type":"agent_message","message":"Codex reply"}}` + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "rollout-cx-1.jsonl"), []byte(codexBody), 0o600); err != nil {
		t.Fatal(err)
	}

	// Pi and OMP sessions.
	for _, pair := range [][2]string{{".pi", "pi-1"}, {".omp", "omp-1"}} {
		dir := filepath.Join(home, pair[0], "agent", "sessions", "--ws--")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		body := `{"type":"session","id":"` + pair[1] + `","cwd":` + mustJSON(t, ws) + `}` + "\n" +
			`{"type":"session_info","name":"` + pair[1] + ` title"}` + "\n" +
			`{"type":"message","message":{"role":"user","content":"Hello ` + pair[1] + `"}}` + "\n" +
			`{"type":"message","message":{"role":"assistant","content":"Reply ` + pair[1] + `"}}` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "2026-12-17_"+pair[1]+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Agy history.jsonl + brain transcript.jsonl.
	agyData := filepath.Join(home, ".gemini", "antigravity-cli")
	agyLog := filepath.Join(agyData, "brain", "agy-1", ".system_generated", "logs")
	if err := os.MkdirAll(agyLog, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyData, "history.jsonl"), []byte(`{"conversation_id":"agy-1","title":"Agy chat","workspace":`+mustJSON(t, ws)+`}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agyLog, "transcript.jsonl"), []byte("{\"type\":\"USER_INPUT\",\"content\":\"Ask agy\"}\n{\"type\":\"PLANNER_RESPONSE\",\"content\":\"Agy answer\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res := ListProfileSessions(context.Background(), ListOptions{
		ProfileName: config.DefaultProfileName,
		Context:     config.Context{Name: config.DefaultProfileName},
		HomeDir:     home,
	})
	if len(res.Sessions) != 5 {
		t.Fatalf("expected 5 sessions across claude/codex/pi/omp/agy, got %d: %+v", len(res.Sessions), res.Sessions)
	}
	byID := map[string]SessionEntry{}
	for _, s := range res.Sessions {
		byID[s.SessionID] = s
	}
	if byID["c-big"].LastTurnSnippet != "Final tail answer" || byID["c-big"].Title != "Big Claude Session" {
		t.Errorf("unexpected c-big metadata: %+v", byID["c-big"])
	}
	if byID["agy-1"].Title != "Agy chat" || byID["agy-1"].LastTurnSnippet != "Agy answer" {
		t.Errorf("unexpected agy-1 metadata: %+v", byID["agy-1"])
	}
}

func TestOpenCodeListAndExport(t *testing.T) {
	dir := t.TempDir()
	fakeBin := filepath.Join(dir, "opencode")
	script := `#!/bin/sh
if [ ! -f "$OPENCODE_CONFIG_DIR/opencode.jsonc" ] || [ "$XDG_CONFIG_HOME" != "$OPENCODE_CONFIG_DIR" ] || [ "$(pwd)" != "$(cd "$OPENCODE_CONFIG_DIR" && pwd)" ]; then
  echo "unisolated host opencode config dir: cfg=$OPENCODE_CONFIG_DIR xdg=$XDG_CONFIG_HOME pwd=$(pwd)" >&2
  exit 2
fi
if [ "$2" = "list" ]; then
  if [ -n "$OPENCODE_DB" ]; then
    echo '[{"id":"ses_named1","title":"Named DB sk-1234567890abcdefghijkl","directory":"/tmp/work","updated":1700000000000}]'
  else
    echo '[{"id":"ses_def1","title":"Default DB","cwd":"/tmp/def","updated_at":"2026-12-17T10:00:00Z"}]'
  fi
  exit 0
fi
if [ "$2" = "export" ]; then
  echo '{"messages":[{"info":{"role":"user"},"parts":[{"type":"text","text":"Exported question"}]},{"role":"assistant","parts":[{"type":"text","text":"Exported answer"},{"type":"tool","tool":"bash"}]}]}'
  exit 0
fi
exit 1
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"PATH":                os.Getenv("PATH"),
		"HOME":                dir,
		"OPENCODE_CONFIG_DIR": "/agent/writable/poison-dir",
		"XDG_CONFIG_HOME":     "/agent/writable/poison-xdg",
		"OPENCODE_DB":         "/tmp/custom.db",
	}
	// SelectsConfigDir=false must omit OPENCODE_DB.
	defList, err := ListOpenCodeSessions(context.Background(), OpenCodeListOptions{
		Binary:           fakeBin,
		Env:              env,
		SelectsConfigDir: false,
	})
	if err != nil || len(defList) != 1 || defList[0].SessionID != "ses_def1" {
		t.Fatalf("ListOpenCodeSessions(default) = %+v err=%v", defList, err)
	}

	// SelectsConfigDir=true must pass OPENCODE_DB and scrub secrets.
	namedList, err := ListOpenCodeSessions(context.Background(), OpenCodeListOptions{
		Binary:           fakeBin,
		Env:              env,
		SelectsConfigDir: true,
	})
	if err != nil || len(namedList) != 1 || namedList[0].SessionID != "ses_named1" {
		t.Fatalf("ListOpenCodeSessions(named) = %+v err=%v", namedList, err)
	}
	if strings.Contains(namedList[0].Title, "sk-1234567890") {
		t.Errorf("OpenCode title not scrubbed: %q", namedList[0].Title)
	}

	// ExtractTurns for opencode.
	turns, err := ExtractTurns(context.Background(), ExtractRequest{
		Harness:        "opencode",
		SessionID:      "ses_named1",
		Env:            env,
		OpencodeBinary: fakeBin,
	})
	if err != nil || len(turns) != 2 || len(turns[1].ToolNames) != 1 || turns[1].ToolNames[0] != "bash" {
		t.Fatalf("ExtractTurns(opencode) = %+v err=%v", turns, err)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestExtractTurns_CompactionAndEdgeCases(t *testing.T) {
	home := t.TempDir()
	env := map[string]string{"HOME": home}

	// OMP with compaction + header-only ID lookup (filename does not contain session ID).
	ompDir := filepath.Join(home, ".omp", "agent", "sessions", "--proj--")
	if err := os.MkdirAll(ompDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ompData := strings.Join([]string{
		`{"type":"session","id":"omp-hdr-99","cwd":"/tmp/proj"}`,
		`{"type":"message","message":{"role":"user","content":"Old turn"}}`,
		`{"type":"compaction","summary":"Compacted OMP summary"}`,
		`{"type":"message","message":{"role":"user","content":"New turn"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(ompDir, "random-name.jsonl"), []byte(ompData), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err := ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "omp",
		SessionID: "omp-hdr-99",
		Env:       env,
	})
	if err != nil || len(turns) != 2 || turns[0].Role != "summary" || turns[1].Text != "New turn" {
		t.Fatalf("omp compaction turns = %+v err=%v", turns, err)
	}

	// Codex with compaction + function_call tool attribution.
	codexDir := filepath.Join(home, ".codex", "sessions", "2026", "12", "17")
	if err := os.MkdirAll(codexDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexData := strings.Join([]string{
		`{"type":"session_meta","payload":{"id":"cx-cmp","cwd":"/tmp/proj"}}`,
		`{"type":"compacted","summary":"Codex compacted"}`,
		`{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Working"}]}}`,
		`{"type":"response_item","payload":{"type":"function_call","name":"shell"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDir, "rollout-cx-cmp.jsonl"), []byte(codexData), 0o600); err != nil {
		t.Fatal(err)
	}
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:   "codex",
		SessionID: "cx-cmp",
		Env:       env,
	})
	if err != nil || len(turns) != 2 || len(turns[1].ToolNames) != 1 || turns[1].ToolNames[0] != "shell" {
		t.Fatalf("codex compaction turns = %+v err=%v", turns, err)
	}

	// Aider with --chat-history-file and PrevStarted slicing.
	aiderDir := t.TempDir()
	customHist := filepath.Join(aiderDir, "custom.md")
	histContent := "# aider chat started at 2026-12-17 09:00:00\nold\n# aider chat started at 2026-12-17 11:00:00\nnew\n"
	if err := os.WriteFile(customHist, []byte(histContent), 0o600); err != nil {
		t.Fatal(err)
	}
	started, _ := time.ParseInLocation("2006-01-02 15:04:05", "2026-12-17 10:30:00", time.Local)
	turns, err = ExtractTurns(context.Background(), ExtractRequest{
		Harness:     "aider",
		ProjectRoot: aiderDir,
		SourceArgs:  []string{"--chat-history-file", "custom.md"},
		PrevStarted: started,
	})
	if err != nil || len(turns) != 1 || strings.Contains(turns[0].Text, "old") || !strings.Contains(turns[0].Text, "new") {
		t.Fatalf("aider sliced turns = %+v err=%v", turns, err)
	}

	// Invalid session token rejected.
	if _, err := ExtractTurns(context.Background(), ExtractRequest{Harness: "claude", SessionID: "../bad"}); err == nil {
		t.Error("expected error for invalid session ID")
	}

	// FilterSessions empty query and harness-name query.
	entries := []SessionEntry{{Harness: "codex", SessionID: "1", Title: "Alpha"}}
	if got := FilterSessions(entries, ""); len(got) != 1 {
		t.Errorf("empty query len = %d, want 1", len(got))
	}
	if got := FilterSessions(entries, "codex"); len(got) != 1 {
		t.Errorf("harness query len = %d, want 1", len(got))
	}
	if got := FilterSessions(entries, "nomatch"); len(got) != 0 {
		t.Errorf("nomatch query len = %d, want 0", len(got))
	}
}

func TestScrubBeforeTruncation_PEMAndBoundarySecrets(t *testing.T) {
	pemHeader := "-----BEGIN " + "PRIVATE KEY-----"
	pemFooter := "-----END " + "PRIVATE KEY-----"
	pem := pemHeader + "\n" + strings.Repeat("MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQ", 6) + "\n" + pemFooter
	boundarySecret := "SUPER_SECRET_BOUNDARY_TOKEN_987654321"
	prompt := strings.Repeat("a", 105) + " " + boundarySecret + " " + pem
	line, _ := json.Marshal(map[string]any{
		"type": "user",
		"cwd":  "/tmp/repo",
		"message": map[string]any{
			"role":    "user",
			"content": prompt,
		},
	})
	entry := ParseClaudeJSONLMeta(append(line, '\n'), nil, []string{boundarySecret})
	for _, field := range []string{entry.Title, entry.FirstUserSnippet, entry.LastTurnSnippet} {
		if strings.Contains(field, "SUPER_SECRET") || strings.Contains(field, "MIIEvQIBADAN") || strings.Contains(field, pemHeader) {
			t.Errorf("secret leaked past truncation boundary: %q", field)
		}
		if !strings.Contains(field, RedactedPlaceholder) {
			t.Errorf("expected %s placeholder in scrubbed field, got %q", RedactedPlaceholder, field)
		}
	}
}

func TestListProfileSessions_DefaultWithoutExplicitDefaultContext(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "unbound-repo")
	claudeProj := filepath.Join(home, ".claude", "projects", "-unbound")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(claudeProj, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{
		"type":    "user",
		"cwd":     ws,
		"message": map[string]any{"role": "user", "content": "hello"},
	})
	if err := os.WriteFile(filepath.Join(claudeProj, "u1.jsonl"), append(rec, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Name: "work", Profile: "work", Match: []config.MatchRule{{Remote: "github.com/corp/*"}}},
		},
	}
	res := ListProfileSessions(context.Background(), ListOptions{
		Config:      cfg,
		ProfileName: config.DefaultProfileName,
		Context:     config.Context{Name: config.DefaultProfileName},
		HomeDir:     home,
	})
	if len(res.Sessions) != 1 || res.Sessions[0].SessionID != "u1" {
		t.Fatalf("expected unbound session u1 to be kept, got %+v", res.Sessions)
	}
}

func TestListProfileSessions_SkipsClaudeIndexesOutsideMaxFiles(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	newProj := filepath.Join(home, ".claude", "projects", "-z-new")
	oldProj := filepath.Join(home, ".claude", "projects", "-a-old")
	for _, d := range []string{ws, newProj, oldProj} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	writeTranscript := func(dir, id, prompt string, mtime time.Time) {
		t.Helper()
		rec, _ := json.Marshal(map[string]any{
			"type":    "user",
			"cwd":     ws,
			"message": map[string]any{"role": "user", "content": prompt},
		})
		p := filepath.Join(dir, id+".jsonl")
		if err := os.WriteFile(p, append(rec, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now()
	writeTranscript(newProj, "sess-1", "Fresh session prompt", now)
	writeTranscript(oldProj, "sess-old", "Old capped-out prompt", now.Add(-2*time.Hour))

	// Place a sessions-index.json in oldProj (which is excluded by MaxFiles: 1).
	// Lazy index loading must NOT read oldProj/sessions-index.json at all.
	poisonIdx := `{"entries":[{"sessionId":"sess-1","projectPath":"` + ws + `","customTitle":"EAGER_READ_OF_CAPPED_OUT_PROJECT"}]}`
	if err := os.WriteFile(filepath.Join(oldProj, "sessions-index.json"), []byte(poisonIdx), 0o600); err != nil {
		t.Fatal(err)
	}

	res := ListProfileSessions(context.Background(), ListOptions{
		ProfileName: "work",
		Context:     config.Context{Name: "work", Profile: "work", ConfigDirs: map[string]string{"claude": filepath.Join(home, ".claude")}},
		HomeDir:     home,
		MaxFiles:    1,
	})
	if len(res.Sessions) != 1 {
		t.Fatalf("sessions = %d, want 1", len(res.Sessions))
	}
	if res.Sessions[0].Title == "EAGER_READ_OF_CAPPED_OUT_PROJECT" {
		t.Fatalf("ListProfileSessions eagerly read sessions-index.json from capped-out project directory before applying MaxFiles")
	}
}

func TestRunInProcessGroup_ReapsCancelledDescendant(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", "sleep 30 & wait")
	err := RunInProcessGroup(cmd)
	if err == nil {
		t.Fatal("expected cancelled command to return an error")
	}
	if ctx.Err() == nil {
		t.Fatalf("expected timeout context cancellation, got err=%v", err)
	}
	// Verify post-exit descendant reaping path when direct parent exits immediately.
	shortCmd := exec.CommandContext(context.Background(), "sh", "-c", "sleep 30 & exit 0")
	if err := RunInProcessGroup(shortCmd); err != nil {
		t.Fatalf("expected short parent exiting 0 to succeed after reaping descendant: %v", err)
	}
}

func TestFilterProfileSessions_DefaultAndNamedProfiles(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "work", "api")
	personalDir := filepath.Join(home, "personal", "notes")
	for _, d := range []string{workDir, personalDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Name:  "work",
				Match: []config.MatchRule{{Path: filepath.Join(home, "work") + "/**"}},
			},
		},
	}
	entries := []SessionEntry{
		{Harness: "opencode", SessionID: "s1", Workspace: workDir},
		{Harness: "opencode", SessionID: "s2", Workspace: personalDir},
		{Harness: "opencode", SessionID: "s3", Workspace: ""},
	}
	// Named profile returns entries unfiltered.
	if got := FilterProfileSessions(cfg, "work", home, entries); len(got) != 3 {
		t.Fatalf("named profile filter len = %d, want 3", len(got))
	}
	// Default profile drops work-owned and empty-workspace entries.
	got := FilterProfileSessions(cfg, config.DefaultProfileName, home, entries)
	if len(got) != 1 || got[0].SessionID != "s2" {
		t.Fatalf("default profile filter = %+v, want [s2]", got)
	}
	// Empty slice short-circuits cleanly.
	if empty := FilterProfileSessions(cfg, config.DefaultProfileName, home, nil); len(empty) != 0 {
		t.Fatalf("expected nil/empty slice, got %+v", empty)
	}
}

func TestOpenRegularInRootAndOpenTranscriptFile_RejectsInvalidAndOversized(t *testing.T) {
	dir := t.TempDir()
	regular := filepath.Join(dir, "ok.jsonl")
	if err := os.WriteFile(regular, []byte("{\"ok\":true}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(regular, sym); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(dir, "subdir")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	if _, _, err := OpenRegularInRoot(nil, "ok.jsonl"); err == nil {
		t.Error("expected error for nil root")
	}
	if _, _, err := OpenRegularInRoot(root, ""); err == nil {
		t.Error("expected error for empty rel path")
	}
	if _, _, err := OpenRegularInRoot(root, "link.jsonl"); err == nil {
		t.Error("expected symlink refusal")
	}
	if _, _, err := OpenRegularInRoot(root, "subdir"); err == nil {
		t.Error("expected directory refusal")
	}
	if _, _, err := openTranscriptFile("", "ok.jsonl", 100, false); err == nil {
		t.Error("expected empty rootDir error")
	}
	if _, _, err := openTranscriptFile(dir, "ok.jsonl", 5, true); err == nil {
		t.Error("expected rejectOversized error")
	}
	if f, info, err := openTranscriptFile(dir, "ok.jsonl", 5, false); err != nil || info == nil {
		t.Errorf("expected non-strict open to succeed: %v", err)
	} else {
		_ = f.Close()
	}
	if head, tail, err := ReadHeadTail(nil, 0); err != nil || head != nil || tail != nil {
		t.Errorf("ReadHeadTail(0) = (%v, %v, %v), want nil", head, tail, err)
	}
}

func TestReadJSONLLinesUntil_SkipsOversizedAndHonorsEarlyStopAndCancel(t *testing.T) {
	// Cancelled context stops immediately.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := ReadJSONLLinesUntil(ctx, strings.NewReader("{\"a\":1}\n"), 1024, func([]byte) bool { return true }); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Oversized line (> 1 MiB) is skipped without dropping following valid line.
	huge := strings.Repeat("x", maxJSONLLineBytes+10)
	input := huge + "\n{\"kept\":1}\n{\"stopped\":2}\n"
	var seen []string
	if err := ReadJSONLLinesUntil(context.Background(), strings.NewReader(input), 0, func(line []byte) bool {
		seen = append(seen, string(line))
		return false // early stop on first kept line
	}); err != nil {
		t.Fatalf("ReadJSONLLinesUntil: %v", err)
	}
	if len(seen) != 1 || seen[0] != `{"kept":1}` {
		t.Fatalf("seen = %v, want [{\"kept\":1}]", seen)
	}
}

func TestParseClaudeJSONL_CompactSummaryAndEdgeCases(t *testing.T) {
	raw := strings.Join([]string{
		`not json`,
		`{"type":"user","message":{"role":"user","content":"old message"}}`,
		`{"type":"system","subtype":"compact_boundary","summary":"boundary summary"}`,
		`{"type":"user","message":{"role":"user","content":"after boundary"}}`,
		`{"type":"user","isCompactSummary":true,"message":{"role":"user","content":[{"type":"text","text":"compact text"}]}}`,
		`{"type":"progress","message":{"role":"assistant","content":"ignored"}}`,
		`{"type":"assistant","message":{"role":"system","content":"ignored role"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":""}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"final answer"},{"type":"tool_use","name":"bash"},{"type":"tool_use","name":"bash"}]}}`,
	}, "\n")
	turns, err := parseClaudeJSONL(context.Background(), strings.NewReader(raw), 1<<20)
	if err != nil {
		t.Fatalf("parseClaudeJSONL: %v", err)
	}
	if len(turns) != 2 || turns[0].Role != "summary" || turns[0].Text != "compact text" || turns[1].Text != "final answer" || len(turns[1].ToolNames) != 1 {
		t.Fatalf("unexpected turns: %+v", turns)
	}
}

func TestParseCodexJSONLMeta_EventsAndResponseItems(t *testing.T) {
	head := strings.Join([]string{
		`bad json`,
		`{"type":"session_meta","payload":{"id":"codex-1","cwd":"/work/repo"}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"first question"}}`,
		`{"type":"event_msg","payload":{"type":"agent_message","message":"head answer"}}`,
	}, "\n")
	tail := strings.Join([]string{
		`{"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"follow up"}]}}`,
		`{"type":"response_item","payload":{"role":"assistant","content":[{"type":"output_text","text":"final reply"}]}}`,
	}, "\n")
	meta := ParseCodexJSONLMeta([]byte(head), []byte(tail), nil)
	if meta.SessionID != "codex-1" || meta.Workspace != "/work/repo" || meta.FirstUserSnippet != "first question" || meta.LastTurnSnippet != "final reply" {
		t.Fatalf("unexpected codex meta: %+v", meta)
	}
}

func TestExtractAider_AndFindJSONLBySessionID_EdgeCases(t *testing.T) {
	// Missing project root / args returns nil cleanly.
	if turns, err := extractAider(ExtractRequest{}, 1<<20); err != nil || len(turns) != 0 {
		t.Fatalf("extractAider(empty) = (%+v, %v)", turns, err)
	}
	// Missing history file returns nil cleanly.
	proj := t.TempDir()
	if turns, err := extractAider(ExtractRequest{ProjectRoot: proj}, 1<<20); err != nil || len(turns) != 0 {
		t.Fatalf("extractAider(missing) = (%+v, %v)", turns, err)
	}
	// Explicit relative --chat-history-file with blank content returns nil.
	customHist := filepath.Join(proj, "empty.md")
	if err := os.WriteFile(customHist, []byte("   \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if turns, err := extractAider(ExtractRequest{ProjectRoot: proj, SourceArgs: []string{"--chat-history-file", "empty.md"}}, 1<<20); err != nil || len(turns) != 0 {
		t.Fatalf("extractAider(blank) = (%+v, %v)", turns, err)
	}

	// FindJSONLBySessionID handles missing dir, cancelled ctx, and header match.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FindJSONLBySessionID(ctx, proj, "abc"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if rel, err := FindJSONLBySessionID(context.Background(), filepath.Join(proj, "nope"), "abc"); err != nil || rel != "" {
		t.Fatalf("expected empty result for missing dir, got (%q, %v)", rel, err)
	}
	cand := filepath.Join(proj, "generic.jsonl")
	if err := os.WriteFile(cand, []byte("{\"sessionId\":\"target-42\"}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rel, err := FindJSONLBySessionID(context.Background(), proj, "target-42"); err != nil || rel != "generic.jsonl" {
		t.Fatalf("FindJSONLBySessionID(header) = (%q, %v), want generic.jsonl", rel, err)
	}
}

func TestTranscriptHelpers_LimitedWriterUniqueToolsAndContentBlocks(t *testing.T) {
	var buf bytes.Buffer
	lw := &limitedWriter{w: &buf, remaining: 5}
	if n, err := lw.Write([]byte("abc")); err != nil || n != 3 {
		t.Fatalf("write 1 = (%d, %v)", n, err)
	}
	if n, err := lw.Write([]byte("defgh")); err != nil || n != 5 {
		t.Fatalf("write 2 = (%d, %v)", n, err)
	}
	if n, err := lw.Write([]byte("ijk")); err != nil || n != 3 {
		t.Fatalf("write 3 = (%d, %v)", n, err)
	}
	if buf.String() != "abcde" {
		t.Fatalf("limitedWriter buffer = %q, want abcde", buf.String())
	}

	var turns []Turn
	appendToolToLastAssistant(&turns, "read")
	appendToolToLastAssistant(&turns, "read")
	appendToolToLastAssistant(&turns, "bash")
	if len(turns) != 1 || len(turns[0].ToolNames) != 2 {
		t.Fatalf("appendToolToLastAssistant = %+v", turns)
	}

	if text, tools := parseContentBlocks(json.RawMessage(`null`)); text != "" || tools != nil {
		t.Fatalf("parseContentBlocks(null) = (%q, %v)", text, tools)
	}
	if text, tools := parseContentBlocks(json.RawMessage(`{"obj":true}`)); text != "" || tools != nil {
		t.Fatalf("parseContentBlocks(obj) = (%q, %v)", text, tools)
	}
	if text, tools := parseContentBlocks(json.RawMessage(`[bad`)); text != "" || tools != nil {
		t.Fatalf("parseContentBlocks(bad) = (%q, %v)", text, tools)
	}
	if title := firstNonEmptyTitle("  ", "\x00\x01"); title != "" {
		t.Fatalf("firstNonEmptyTitle(empty) = %q", title)
	}
}
