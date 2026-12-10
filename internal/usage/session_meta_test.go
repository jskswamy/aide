package usage

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
)

func TestEnrichSessions_ClaudePiCodexAndSecurityGuards(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	claudeDir := filepath.Join(tmp, "claude")
	piDir := filepath.Join(tmp, "pi", "sessions")
	codexDir := filepath.Join(tmp, "codex")

	// 1. Claude: sessions-index.json + JSONL fallback + symlink rejected.
	claudeProj := filepath.Join(claudeDir, "projects", "-Users-dev-aide")
	if err := os.MkdirAll(claudeProj, 0o700); err != nil {
		t.Fatal(err)
	}
	indexJSON := `{"entries":[{"sessionId":"claude-idx-1","projectPath":"/Users/dev/aide","customTitle":"  \u001b[31mFix\u001b[0m\n  sandbox\tguard  "}]}`
	if err := os.WriteFile(filepath.Join(claudeProj, "sessions-index.json"), []byte(indexJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeJSONL := strings.Join([]string{
		`{"type":"mode","cwd":"/Users/dev/nixos-config"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Update flake inputs for macOS"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(claudeProj, "claude-jsonl-2.jsonl"), []byte(claudeJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink file must be ignored.
	outsideFile := filepath.Join(tmp, "outside.jsonl")
	if err := os.WriteFile(outsideFile, []byte(`{"type":"mode","cwd":"/etc/secret","customTitle":"LEAK"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(claudeProj, "claude-sym-3.jsonl")); err != nil {
		t.Fatal(err)
	}

	// 2. Pi: session header + session_info name, and second session falling back to user message.
	piProj := filepath.Join(piDir, "--Users-dev-aide--")
	if err := os.MkdirAll(piProj, 0o700); err != nil {
		t.Fatal(err)
	}
	piNamed := strings.Join([]string{
		`{"type":"session","cwd":"/Users/dev/aide"}`,
		`{"type":"session_info","name":"Audit usage cache"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(piProj, "2026-12-03T10-00-00_pi-named-1.jsonl"), []byte(piNamed), 0o600); err != nil {
		t.Fatal(err)
	}
	piFallback := strings.Join([]string{
		`{"type":"session","cwd":"/Users/dev/skills"}`,
		`{"type":"message","message":{"role":"user","content":"Refactor commit validator"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(piProj, "2026-12-03T11-00-00_pi-msg-2.jsonl"), []byte(piFallback), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Codex: YYYY/MM/DD/rollout-...-<id>.jsonl.
	codexDay := filepath.Join(codexDir, "sessions", "2026", "12", "03")
	if err := os.MkdirAll(codexDay, 0o700); err != nil {
		t.Fatal(err)
	}
	codexJSONL := strings.Join([]string{
		`{"type":"session_meta","payload":{"cwd":"/Users/dev/vanguard"}}`,
		`{"type":"event_msg","payload":{"type":"user_message","message":"Add telemetry metrics"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(codexDay, "rollout-2026-12-03-codex-1.jsonl"), []byte(codexJSONL), 0o600); err != nil {
		t.Fatal(err)
	}

	sessions := []Session{
		{SessionID: "claude-idx-1", Agent: "claude"},
		{SessionID: "claude-jsonl-2", Agent: "claude"},
		{SessionID: "claude-sym-3", Agent: "claude"},
		{SessionID: "../escape", Agent: "claude"},
		{SessionID: "pi-named-1", Agent: "pi"},
		{SessionID: "pi-msg-2", Agent: "pi"},
		{SessionID: "codex-1", Agent: "codex"},
		{SessionID: "agy-1", Agent: "antigravity"},
	}

	enrichSessions(context.Background(), sessions, sessionMetaDirs{
		claudeDirs:     []string{claudeDir},
		piSessionsDirs: []string{piDir},
		codexDirs:      []string{codexDir},
	})

	if sessions[0].Project != "/Users/dev/aide" || sessions[0].Title != "Fix sandbox guard" {
		t.Errorf("claude-idx-1 = (%q, %q), want (/Users/dev/aide, Fix sandbox guard)", sessions[0].Project, sessions[0].Title)
	}
	if sessions[1].Project != "/Users/dev/nixos-config" || sessions[1].Title != "Update flake inputs for macOS" {
		t.Errorf("claude-jsonl-2 = (%q, %q)", sessions[1].Project, sessions[1].Title)
	}
	if sessions[2].Project != "" || sessions[2].Title != "" {
		t.Errorf("symlink session must not be enriched, got (%q, %q)", sessions[2].Project, sessions[2].Title)
	}
	if sessions[3].Project != "" || sessions[3].Title != "" {
		t.Errorf("invalid session ID must not be enriched, got (%q, %q)", sessions[3].Project, sessions[3].Title)
	}
	if sessions[4].Project != "/Users/dev/aide" || sessions[4].Title != "Audit usage cache" {
		t.Errorf("pi-named-1 = (%q, %q)", sessions[4].Project, sessions[4].Title)
	}
	if sessions[5].Project != "/Users/dev/skills" || sessions[5].Title != "Refactor commit validator" {
		t.Errorf("pi-msg-2 = (%q, %q)", sessions[5].Project, sessions[5].Title)
	}
	if sessions[6].Project != "/Users/dev/vanguard" || sessions[6].Title != "Add telemetry metrics" {
		t.Errorf("codex-1 = (%q, %q)", sessions[6].Project, sessions[6].Title)
	}
	if sessions[7].Project != "" || sessions[7].Title != "" {
		t.Errorf("antigravity session should remain empty for fallback, got (%q, %q)", sessions[7].Project, sessions[7].Title)
	}
}

func TestResolveSessionMetaDirs_ProfileIsolationVsScopeAll(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	for _, rel := range []string{".claude", ".codex", ".pi/agent/sessions", "work-claude"} {
		if err := os.MkdirAll(filepath.Join(home, rel), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// ScopeProfile must read strictly from scopeEnv (never fall back to global ~/.codex or ~/.pi).
	profDirs := resolveSessionMetaDirs(nil, Scope{Kind: ScopeProfile, Profile: "work"}, []string{
		"CLAUDE_CONFIG_DIR=" + filepath.Join(home, "work-claude"),
		"CODEX_HOME=/dev/null/aide-unscoped",
	}, home)
	if len(profDirs.claudeDirs) != 1 || profDirs.claudeDirs[0] != filepath.Join(home, "work-claude") {
		t.Errorf("ScopeProfile claudeDirs = %v", profDirs.claudeDirs)
	}
	if len(profDirs.codexDirs) != 0 || len(profDirs.piSessionsDirs) != 0 {
		t.Errorf("ScopeProfile leaked global dirs: codex=%v pi=%v", profDirs.codexDirs, profDirs.piSessionsDirs)
	}

	// ScopeAll with cfg == nil falls back to default home dirs for Claude, Codex, and Pi.
	allDirs := resolveSessionMetaDirs(nil, Scope{Kind: ScopeAll}, nil, home)
	if len(allDirs.claudeDirs) != 1 || len(allDirs.codexDirs) != 1 || len(allDirs.piSessionsDirs) != 1 {
		t.Errorf("ScopeAll default-home fallback incomplete: %+v", allDirs)
	}

	// ScopeAll with configured profiles collects Pi session dirs from cfg.Contexts.
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"default": {},
		},
	}
	cfgAll := resolveSessionMetaDirs(cfg, Scope{Kind: ScopeAll}, nil, home)
	if len(cfgAll.piSessionsDirs) != 1 || cfgAll.piSessionsDirs[0] != filepath.Join(home, ".pi", "agent", "sessions") {
		t.Errorf("ScopeAll cfg Pi dirs = %v", cfgAll.piSessionsDirs)
	}
}

func TestCacheSchemaV2_InvalidatesV1SnapshotAndParsesMetadataTitle(t *testing.T) {
	t.Parallel()

	if CacheSchemaVersion != 2 {
		t.Fatalf("CacheSchemaVersion = %d, want 2", CacheSchemaVersion)
	}

	cacheDir := t.TempDir()
	scope := Scope{Kind: ScopeAll}
	fp := "sha256:test"
	v1 := CachedSnapshot{
		SchemaVersion:     1,
		Scope:             scope,
		ConfigFingerprint: fp,
		UpdatedAt:         time.Now().UTC(),
	}
	raw, err := json.Marshal(v1)
	if err != nil {
		t.Fatal(err)
	}
	snapPath := SnapshotPath(cacheDir, scope)
	if err := os.MkdirAll(filepath.Dir(snapPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(snapPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	got, _, err := ReadSnapshot(cacheDir, scope, fp)
	if err != nil {
		t.Fatalf("ReadSnapshot error: %v", err)
	}
	if got != nil {
		t.Fatalf("expected v1 snapshot to be invalidated under schema v2, got %+v", got)
	}

	// ParseCCUsageUnifiedJSON extracts optional metadata title and sanitizes project ANSI/newlines.
	unified := `{"daily":[{"period":"2026-12-01\u001b[2J","agent":"claude\u001b]52;c;cHdu\u0007","modelsUsed":["claude-opus\u001b[2J"],"totalCost":1.5,"totalTokens":1000,"modelBreakdowns":[{"modelName":"claude-opus\u001b]52;c;cHdu\u0007","inputTokens":100,"outputTokens":50,"totalCost":1.5}]}],"session":[{"sessionId":"s1\u001b[2J","period":"s1","agent":"claude\u001b[2J","lastActivity":"2026-12-01T10:00:00Z\u001b]52;c;cHdu\u0007","modelsUsed":["claude-opus\u001b[2J"],"totalCost":1.5,"totalTokens":1000,"modelBreakdowns":[{"modelName":"claude-opus\u001b]52;c;cHdu\u0007","inputTokens":100,"outputTokens":50,"totalCost":1.5}],"metadata":{"project":"/repo/\u001b]52;c;cHduZWQ=\u0007app\nline2","title":"  Fix\nauth  "}}]}`
	rep, err := ParseCCUsageUnifiedJSON([]byte(unified), scope)
	if err != nil {
		t.Fatalf("ParseCCUsageUnifiedJSON: %v", err)
	}
	if len(rep.Sessions) != 1 || rep.Sessions[0].Title != "Fix auth" || rep.Sessions[0].Project != "/repo/appline2" {
		t.Fatalf("unexpected parsed session: %+v", rep.Sessions)
	}
	if rep.Days[0].Period != "2026-12-01" || rep.Days[0].Models[0] != "claude-opus" || rep.Agents[0].Agent != "claude" || rep.Models[0].Model != "claude-opus" {
		t.Fatalf("expected ingest sanitization on Days/Agents/Models, got days=%+v agents=%+v models=%+v", rep.Days, rep.Agents, rep.Models)
	}
	if rep.Sessions[0].SessionID != "s1" || rep.Sessions[0].Agent != "claude" || rep.Sessions[0].LastActivity != "2026-12-01T10:00:00Z" || rep.Sessions[0].ModelBreakdowns[0].ModelName != "claude-opus" {
		t.Fatalf("expected ingest sanitization on Session fields, got %+v", rep.Sessions[0])
	}
}

func TestEnrichSessions_RejectsSymlinkSubrootAndSanitizesProject(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	outsideProjects := filepath.Join(tmp, "outside-projects", "-Users-other")
	if err := os.MkdirAll(outsideProjects, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideProjects, "escaped-1.jsonl"), []byte(`{"type":"mode","cwd":"/secret/other","customTitle":"LEAK"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Symlinked <claudeDir>/projects must be rejected by baseRoot.OpenRoot("projects").
	symClaude := filepath.Join(tmp, "sym-claude")
	if err := os.MkdirAll(symClaude, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(tmp, "outside-projects"), filepath.Join(symClaude, "projects")); err != nil {
		t.Fatal(err)
	}

	// 2. Valid file with ANSI/OSC 52 + newline in cwd must be sanitized.
	cleanClaude := filepath.Join(tmp, "clean-claude")
	cleanProj := filepath.Join(cleanClaude, "projects", "-Users-dev")
	if err := os.MkdirAll(cleanProj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cleanProj, "ansi-1.jsonl"), []byte(`{"type":"mode","cwd":"/Users/dev/\u001b]52;c;cHduZWQ=\u0007my repo\nspoof","customTitle":"Clean title"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	sessions := []Session{
		{SessionID: "escaped-1", Agent: "claude"},
		{SessionID: "ansi-1", Agent: "claude"},
	}
	enrichSessions(context.Background(), sessions, sessionMetaDirs{
		claudeDirs: []string{symClaude, cleanClaude},
	})

	if sessions[0].Project != "" || sessions[0].Title != "" {
		t.Errorf("symlinked projects root must not enrich: got (%q, %q)", sessions[0].Project, sessions[0].Title)
	}
	if sessions[1].Project != "/Users/dev/my repospoof" || strings.ContainsAny(sessions[1].Project, "\x1b\n\r\x07") {
		t.Errorf("expected sanitized Project preserving space without ANSI/newlines, got %q", sessions[1].Project)
	}

	// 3. Cancelled context returns immediately without enriching.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	cancelledSess := []Session{{SessionID: "ansi-1", Agent: "claude"}}
	enrichSessions(cancelledCtx, cancelledSess, sessionMetaDirs{claudeDirs: []string{cleanClaude}})
	if cancelledSess[0].Project != "" || cancelledSess[0].Title != "" {
		t.Errorf("cancelled context must skip enrichment: got (%q, %q)", cancelledSess[0].Project, cancelledSess[0].Title)
	}
}
