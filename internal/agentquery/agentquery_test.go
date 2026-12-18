package agentquery

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/transcript"
)

func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "aq-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestMCPServer_RoleSeparationBudgetScrubAndBridgeFraming(t *testing.T) {
	base := shortTempDir(t)
	sock := filepath.Join(base, "s")
	tok, err := generateBridgeToken()
	if err != nil {
		t.Fatal(err)
	}

	// Role B server with 1 known session containing a live secret.
	liveSecret := "LIVE_SOPS_SECRET_VALUE_98765"
	cfg := SessionConfig{
		Role:        RoleConversationRanker,
		ProfileName: "work",
		Sessions: []transcript.SessionEntry{
			{
				Harness:          "claude",
				SessionID:        "sess-1",
				Workspace:        "/tmp/work-repo",
				Title:            "Debug oauth " + liveSecret,
				FirstUserSnippet: "Check oauth token",
				UpdatedAt:        time.Now(),
			},
		},
	}
	srv, err := newMCPSocketServer(sock, tok, cfg, []string{liveSecret})
	if err != nil {
		t.Fatalf("newMCPSocketServer: %v", err)
	}
	srv.skipPeerPID = true
	srv.Start(os.Getpid())
	defer srv.Close()

	// 1. Bad token must be rejected.
	t.Setenv(BridgeTokenEnvKey, "wrong-token")
	if err := RunStdioBridge(context.Background(), sock, strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Fatal("expected bad token rejection")
	}

	// 2. Valid token + newline framing: initialize, tools/list, search_conversations,
	//    select_conversations, forbidden Role A tool, and budget cap (> 6 calls).
	t.Setenv(BridgeTokenEnvKey, tok)
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[{"harness":"claude","session_id":"sess-1","reason":"matched oauth"},{"harness":"claude","session_id":"unknown","reason":"ignore"}]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
	}
	var out bytes.Buffer
	if err := RunStdioBridge(context.Background(), sock, strings.NewReader(strings.Join(reqs, "\n")+"\n"), &out); err != nil {
		t.Fatalf("RunStdioBridge(newline): %v", err)
	}
	body := out.String()
	if strings.Contains(body, liveSecret) {
		t.Errorf("live secret leaked in MCP output:\n%s", body)
	}
	if !strings.Contains(body, `"readOnlyHint":true`) {
		t.Errorf("expected readOnlyHint annotation in tools/list:\n%s", body)
	}
	if !strings.Contains(body, `"tool not available for role"`) {
		t.Errorf("expected Role B refusal of propose_sandbox_permissions:\n%s", body)
	}
	if !strings.Contains(body, `"tool call budget exceeded"`) {
		t.Errorf("expected >6 tool calls to hit budget cap:\n%s", body)
	}
	if len(srv.state.matches) != 1 || srv.state.matches[0].SessionID != "sess-1" {
		t.Errorf("expected 1 known match recorded, got %+v", srv.state.matches)
	}

	// 3. Content-Length framing round-trip.
	clReq := `{"jsonrpc":"2.0","id":10,"method":"ping"}`
	clIn := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(clReq), clReq)
	var clOut bytes.Buffer
	if err := RunStdioBridge(context.Background(), sock, strings.NewReader(clIn), &clOut); err != nil {
		t.Fatalf("RunStdioBridge(Content-Length): %v", err)
	}
	if !strings.HasPrefix(clOut.String(), "Content-Length:") {
		t.Errorf("expected Content-Length framed response, got %q", clOut.String())
	}
}

func TestBuildCLIArgs_AllSixHarnesses(t *testing.T) {
	for _, h := range []string{"claude", "codex", "omp", "opencode", "pi", "agy"} {
		argsA := BuildCLIArgs(RolePermissionAdvisor, h, "/tmp/s", "hello", false)
		argsB := BuildCLIArgs(RoleConversationRanker, h, "/tmp/s", "hello", true)
		if len(argsA) == 0 || len(argsB) == 0 {
			t.Errorf("BuildCLIArgs(%q) returned empty slice", h)
		}
		if h == "pi" && strings.Contains(strings.Join(argsA, " "), "--no-extensions") {
			t.Errorf("pi must omit --no-extensions so built-in MCP client stays enabled: %v", argsA)
		}
		if h == "codex" && !strings.Contains(strings.Join(argsA, " "), "--skip-git-repo-check") {
			t.Errorf("codex must include --skip-git-repo-check: %v", argsA)
		}
		if h == "opencode" && !strings.Contains(strings.Join(argsA, " "), "--auto") {
			t.Errorf("opencode must include --auto: %v", argsA)
		}
	}
}

type fakeSpawner struct {
	prepare func(ctx context.Context, req SpawnRequest) (*SpawnSpec, error)
}

func (f fakeSpawner) Prepare(ctx context.Context, req SpawnRequest) (*SpawnSpec, error) {
	return f.prepare(ctx, req)
}

func TestSessionAsk_RoleAProposalAirGapAndGrandchildReap(t *testing.T) {
	base := shortTempDir(t)
	proj := t.TempDir()

	// 1. Air-gap consent gate returns without spawning.
	sAirGap := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "claude",
		ProfileName:    "default",
		ProjectRoot:    proj,
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			return &SpawnSpec{NeedsAirGapConsent: true, AirGapTarget: "api.anthropic.com:443"}, nil
		}},
	})
	res, err := sAirGap.Ask(context.Background(), "need docker")
	if err != nil || !res.NeedsAirGapConsent || res.AirGapTarget != "api.anthropic.com:443" {
		t.Fatalf("air-gap Ask = (%+v, %v), want NeedsAirGapConsent", res, err)
	}

	// 2. Successful one-shot CLI turn + multi-turn history + LastDiag redaction.
	secret := "MY_SECRET_TOKEN_XYZ123"
	s := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "claude",
		ProfileName:    "default",
		ProjectRoot:    proj,
		Scope:          session.ScopeSession,
		Config:         &config.Config{},
		ExactSecrets:   []string{secret},
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			cmd := exec.Command("sh", "-c", `echo '{"result":"Use github capability with `+secret+`"}'; echo "stderr `+secret+`" >&2`)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SECRET_KEY=" + secret}
			return &SpawnSpec{Harness: "claude", BinaryPath: "/bin/sh", Cmd: cmd}, nil
		}},
	})
	res, err = s.Ask(context.Background(), "what permissions do I need?")
	if err != nil {
		t.Fatalf("Ask error: %v", err)
	}
	if strings.Contains(res.Text, secret) || !strings.Contains(res.Text, transcript.RedactedPlaceholder) {
		t.Errorf("expected scrubbed response text, got %q", res.Text)
	}
	diag := s.LastDiag()
	if diag == nil || strings.Contains(diag.StderrTail, secret) {
		t.Errorf("expected redacted LastDiag, got %+v", diag)
	}
	if len(s.History()) != 1 {
		t.Errorf("expected 1 dialogue turn in history, got %d", len(s.History()))
	}

	// 3. Cancellation reaps grandchild holding stdout open and deletes scratch dir.
	var createdScratch string
	sCancel := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "claude",
		ProfileName:    "default",
		ProjectRoot:    proj,
		ScratchBaseDir: base,
		AskTimeout:     5 * time.Second,
		Spawner: fakeSpawner{prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			createdScratch = req.ScratchDir
			// Spawn a background grandchild inheriting stdout, then sleep.
			cmd := exec.Command("sh", "-c", "sleep 30 & sleep 30")
			return &SpawnSpec{Harness: "claude", BinaryPath: "/bin/sh", Cmd: cmd}, nil
		}},
	})
	cctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = sCancel.Ask(cctx, "hang")
	if err == nil {
		t.Fatal("expected context deadline error")
	}
	if time.Since(start) > 3*time.Second {
		t.Errorf("reap took too long (%v); grandchild likely leaked", time.Since(start))
	}
	if createdScratch != "" {
		if _, statErr := os.Stat(createdScratch); !os.IsNotExist(statErr) {
			t.Errorf("scratch dir %q was not removed after cancel", createdScratch)
		}
	}
}

func TestSessionAsk_SingleTurnACPAndCallbackLockdown(t *testing.T) {
	base := shortTempDir(t)
	proj := t.TempDir()
	okFile := filepath.Join(proj, "go.mod")
	if err := os.WriteFile(okFile, []byte("module example\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Hermetic mock ACP script: reads initialize, sends fs/write_text_file + terminal/create
	// + out-of-workspace fs/read_text_file + in-workspace fs/read_text_file + session/request_permission,
	// then completes session/new and session/prompt with streaming text.
	mockACP := filepath.Join(base, "mock-acp.sh")
	script := `#!/bin/sh
read line1
echo '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
read line2
echo '{"jsonrpc":"2.0","id":2,"result":{"sessionId":"acp-1"}}'
read line3
echo '{"jsonrpc":"2.0","id":10,"method":"fs/write_text_file","params":{"path":"` + okFile + `","content":"pwn"}}'
read resp10
echo '{"jsonrpc":"2.0","id":11,"method":"terminal/create","params":{"command":"id"}}'
read resp11
echo '{"jsonrpc":"2.0","id":12,"method":"fs/read_text_file","params":{"path":"/etc/hosts"}}'
read resp12
echo '{"jsonrpc":"2.0","id":13,"method":"fs/read_text_file","params":{"path":"` + okFile + `"}}'
read resp13
echo '{"jsonrpc":"2.0","id":14,"method":"session/request_permission","params":{"toolCall":{"title":"aide:get_aide_posture","kind":"mcp"},"options":[{"optionId":"opt-allow","kind":"allow_once"}]}}'
read resp14
echo '{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"ACP reply ok"}}}}'
echo '{"jsonrpc":"2.0","id":3,"result":{"stopReason":"end_turn"}}'
`
	if err := os.WriteFile(mockACP, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	s := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ProjectRoot:    proj,
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			return &SpawnSpec{
				Harness:    "agy",
				BinaryPath: mockACP,
				Cmd:        exec.Command(mockACP),
				UseACP:     true,
			}, nil
		}},
	})
	res, err := s.Ask(context.Background(), "check permissions")
	if err != nil {
		t.Fatalf("ACP Ask error: %v", err)
	}
	if res.Text != "ACP reply ok" {
		t.Errorf("ACP response text = %q, want %q", res.Text, "ACP reply ok")
	}
	// Verify go.mod was NOT overwritten.
	data, _ := os.ReadFile(okFile)
	if string(data) != "module example\n" {
		t.Errorf("go.mod was mutated: %q", string(data))
	}
}

func TestMCPServer_RoleAPostureProposalAndRoleBTurns(t *testing.T) {
	base := shortTempDir(t)
	sockA := filepath.Join(base, "a.sock")
	tokA, err := generateBridgeToken()
	if err != nil {
		t.Fatal(err)
	}
	cfgA := SessionConfig{
		Role:        RolePermissionAdvisor,
		ProfileName: "default",
		Scope:       session.ScopeSession,
		Config:      &config.Config{},
		Posture:     PostureSnapshot{Profile: "default", Harness: "claude", NetworkMode: "outbound"},
	}
	srvA, err := newMCPSocketServer(sockA, tokA, cfgA, nil)
	if err != nil {
		t.Fatal(err)
	}
	srvA.skipPeerPID = true
	srvA.Start(os.Getpid())
	defer srvA.Close()

	t.Setenv(BridgeTokenEnvKey, tokA)
	reqsA := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_aide_posture","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{"summary":"Allow github","capabilities":["github","unknown-cap"]}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"search_conversations","arguments":{}}}`,
	}, "\n") + "\n"
	var outA bytes.Buffer
	if err := RunStdioBridge(context.Background(), sockA, strings.NewReader(reqsA), &outA); err != nil {
		t.Fatalf("Role A bridge error: %v", err)
	}
	if !strings.Contains(outA.String(), "selectable_checked") || !strings.Contains(outA.String(), "unknown capability") {
		t.Errorf("expected validated proposal statuses in Role A output:\n%s", outA.String())
	}
	if srvA.state.lastValidated == nil || len(srvA.state.lastValidated.Items) != 2 {
		t.Errorf("expected 2 validated items recorded on Role A server, got %+v", srvA.state.lastValidated)
	}

	// Role B get_conversation_turns against a real local Claude JSONL file.
	home := t.TempDir()
	projDir := filepath.Join(home, ".claude", "projects", "-repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	secret := "TURN_SECRET_999888777"
	jsonl := `{"type":"user","cwd":"/tmp/repo","message":{"role":"user","content":"Hello ` + secret + `"}}` + "\n" +
		`{"type":"assistant","message":{"role":"assistant","content":"World"}}` + "\n"
	if err := os.WriteFile(filepath.Join(projDir, "c-turn-1.jsonl"), []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}
	sockB := filepath.Join(base, "b.sock")
	tokB, _ := generateBridgeToken()
	cfgB := SessionConfig{
		Role:          RoleConversationRanker,
		ProfileName:   "default",
		TranscriptEnv: map[string]string{"HOME": home},
		Sessions:      []transcript.SessionEntry{{Harness: "claude", SessionID: "c-turn-1", Workspace: "/tmp/repo"}},
	}
	srvB, err := newMCPSocketServer(sockB, tokB, cfgB, []string{secret})
	if err != nil {
		t.Fatal(err)
	}
	srvB.skipPeerPID = true
	srvB.Start(os.Getpid())
	defer srvB.Close()

	t.Setenv(BridgeTokenEnvKey, tokB)
	reqsB := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_conversation_turns","arguments":{"harness":"claude","session_id":"c-turn-1","max_turns":5}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_conversation_turns","arguments":{"harness":"claude","session_id":"not-in-profile"}}}`,
	}, "\n") + "\n"
	var outB bytes.Buffer
	if err := RunStdioBridge(context.Background(), sockB, strings.NewReader(reqsB), &outB); err != nil {
		t.Fatalf("Role B bridge error: %v", err)
	}
	if strings.Contains(outB.String(), secret) || !strings.Contains(outB.String(), "World") {
		t.Errorf("unexpected Role B turns output:\n%s", outB.String())
	}
	if !strings.Contains(outB.String(), "conversation not found in active profile") {
		t.Errorf("expected unknown conversation rejected:\n%s", outB.String())
	}

	// Verify SetScope, SetSessions, SetAirGapConsented, JSONL output parsing, and 6-turn history cap.
	sess := NewSession(cfgA)
	sess.SetScope(session.ScopeProfile)
	sess.SetSessions([]transcript.SessionEntry{{Harness: "claude", SessionID: "s1", Workspace: "/tmp/p"}})
	sess.SetAirGapConsented(true)
	for i := range 8 {
		sess.appendHistoryLocked(DialogueTurn{User: fmt.Sprintf("u%d", i), Assistant: fmt.Sprintf("a%d", i)})
	}
	if len(sess.History()) != MaxDialogueTurns {
		t.Errorf("history len = %d, want %d", len(sess.History()), MaxDialogueTurns)
	}
	if got := parseAssistantOutput([]byte("{\"type\":\"msg\",\"text\":\"first\"}\n{\"type\":\"msg\",\"text\":\"final\"}\n")); got != "final" {
		t.Errorf("parseAssistantOutput JSONL = %q, want final", got)
	}

	// Error paths: empty prompt, nil spawner, ineligible harness on named profile, bad socket path.
	if _, err := sess.Ask(context.Background(), "   "); err == nil {
		t.Error("expected error on empty prompt")
	}
	if _, err := sess.Ask(context.Background(), "hello"); err == nil {
		t.Error("expected error on nil Spawner")
	}
	badProf := NewSession(SessionConfig{
		Role:        RolePermissionAdvisor,
		Harness:     "agy",
		ProfileName: "work",
		Spawner:     fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) { return nil, nil }},
	})
	if _, err := badProf.Ask(context.Background(), "hello"); err == nil {
		t.Error("expected error for agy on named profile work")
	}
	if err := RunStdioBridge(context.Background(), "", strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Error("expected error for empty socket path")
	}
	if err := RunStdioBridge(context.Background(), filepath.Join(base, "not-a-socket"), strings.NewReader(""), &bytes.Buffer{}); err == nil {
		t.Error("expected error for missing socket path")
	}

	// Direct RPC error/notification paths and tailBuffer truncation.
	if resp := srvA.state.handleRPC(context.Background(), []byte("{bad json")); resp == nil || resp.Error == nil || resp.Error.Code != -32700 {
		t.Errorf("expected parse error -32700, got %+v", resp)
	}
	if resp := srvA.state.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)); resp != nil {
		t.Errorf("expected nil response for notification, got %+v", resp)
	}
	if resp := srvA.state.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":9,"method":"unknown/method"}`)); resp == nil || resp.Error == nil || resp.Error.Code != -32601 {
		t.Errorf("expected method not found -32601, got %+v", resp)
	}
	var tb tailBuffer
	tb.limit = 8
	_, _ = tb.Write([]byte("0123456789abcdef"))
	if tb.String() != "89abcdef" {
		t.Errorf("tailBuffer = %q, want 89abcdef", tb.String())
	}
	var lb bytes.Buffer
	lw := &limitedBufWriter{buf: &lb, remaining: 4}
	_, _ = lw.Write([]byte("abcdefgh"))
	_, _ = lw.Write([]byte("ijkl"))
	if lb.String() != "abcd" {
		t.Errorf("limitedBufWriter = %q, want abcd", lb.String())
	}
	var gotACP any
	handleACPCallback(func(v any) error { gotACP = v; return nil }, []byte("99"), "unknown/cb", nil, SessionConfig{Role: RoleConversationRanker})
	if gotACP == nil {
		t.Error("expected ACP error response for unknown callback")
	}
}

func TestSessionLiveStreamAndJSONLWriter(t *testing.T) {
	sess := NewSession(SessionConfig{
		Role:        RolePermissionAdvisor,
		Harness:     "claude",
		ProfileName: "default",
	})
	sess.setProgress("streaming response")
	sess.recordLiveTool("get_aide_posture", "running")
	sess.recordLiveTool("get_aide_posture", "ok")
	sess.recordLiveTool("propose_sandbox_permissions", "running")

	var raw bytes.Buffer
	w := &liveJSONLWriter{
		dst: &raw,
		onText: func(chunk string) {
			sess.appendLiveText(chunk, []string{"SUPER_SECRET"})
		},
	}
	_, _ = w.Write([]byte("{\"type\":\"text\",\"delta\":\"Checking \"}\n{\"type\":\"message_end\",\"message\":{\"role\":\"assistant\",\"content\":[{\"type\":\"text\",\"text\":\"posture SUPER_SECRET...\"}]}}\n"))
	_, _ = w.Write([]byte("plain line without json\n"))

	snap := sess.Live()
	if snap.Stage != "streaming response" {
		t.Errorf("Live().Stage = %q, want streaming response", snap.Stage)
	}
	if len(snap.Tools) != 2 || snap.Tools[0].Status != "ok" || snap.Tools[1].Status != "running" {
		t.Errorf("unexpected Live().Tools: %+v", snap.Tools)
	}
	if !strings.Contains(snap.Text, "Checking posture") {
		t.Errorf("expected streamed assistant text, got %q", snap.Text)
	}
	if strings.Contains(snap.Text, "SUPER_SECRET") {
		t.Errorf("expected secret to be scrubbed from live text, got %q", snap.Text)
	}
	// Secrets split across multiple streamed chunks must also be scrubbed in Live().
	splitSess := NewSession(SessionConfig{Role: RolePermissionAdvisor, Harness: "claude"})
	splitSess.appendLiveText("token=sk-proj-", []string{"sk-proj-SPLITSECRET123"})
	splitSess.appendLiveText("SPLITSECRET123 done", []string{"sk-proj-SPLITSECRET123"})
	if live := splitSess.Live().Text; strings.Contains(live, "SPLITSECRET123") || strings.Contains(live, "sk-proj-SPLIT") {
		t.Errorf("split secret leaked in Live().Text: %q", live)
	}
	if !strings.Contains(raw.String(), "plain line without json") {
		t.Errorf("expected liveJSONLWriter to pass through all bytes to dst")
	}

	// Nil receiver guards and error JSONL parsing.
	var nilSess *Session
	if nilSess.Progress() != "" || nilSess.Live().Stage != "" {
		t.Error("expected empty Progress/Live on nil Session")
	}
	nilSess.setProgress("ignored")
	nilSess.appendLiveText("ignored", nil)
	nilSess.recordLiveTool("ignored", "ok")
	if _, err := parseAssistantOutputWithErr([]byte(`{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"token expired"}}`)); err == nil || !strings.Contains(err.Error(), "token expired") {
		t.Errorf("expected token expired error, got %v", err)
	}
}

func TestPersistentACPWorker_WarmMultiTurnReuseAndTeardown(t *testing.T) {
	base := shortTempDir(t)
	sbCleanupDir := filepath.Join(base, "hq-sb-fake")
	if err := os.MkdirAll(sbCleanupDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Fake persistent ACP helper written in sh/python3 that handles initialize(1),
	// session/new(2), and multiple session/prompt(3, 4, ...) calls on one process.
	helperScript := `import sys, json
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid = msg.get("id")
    m = msg.get("method")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-persist"}}), flush=True)
    elif m == "session/prompt":
        txt = msg["params"]["prompt"][0]["text"]
        reply = f"id={mid} len={len(txt)} has_envelope={'sandbox configuration advisor' in txt}"
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":reply}}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}}), flush=True)
`
	spawns := 0
	var lastScratch string
	spawner := fakeSpawner{
		prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			spawns++
			lastScratch = req.ScratchDir
			return &SpawnSpec{
				Harness:      "agy",
				BinaryPath:   "python3",
				Cmd:          exec.Command("python3", "-u", "-c", helperScript),
				UseACP:       true,
				CleanupPaths: []string{sbCleanupDir},
			}, nil
		},
	}

	sess := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		IdleTTL:        5 * time.Minute,
		Spawner:        spawner,
	})
	defer sess.Close()

	// 1. Warm() completes initialize + session/new while user types.
	wr, err := sess.Warm(context.Background())
	if err != nil || wr.State != WarmReady {
		t.Fatalf("Warm() = (%+v, %v), want WarmReady", wr, err)
	}
	pid1 := sess.WorkerPID()
	if pid1 <= 0 || spawns != 1 {
		t.Fatalf("expected 1 spawned worker with PID > 0, got pid=%d spawns=%d", pid1, spawns)
	}

	// 2. Turn 1 reuses warmed worker (id=3, includes full system envelope).
	r1, err := sess.Ask(context.Background(), "turn one")
	if err != nil {
		t.Fatalf("Ask(turn 1): %v", err)
	}
	if !strings.Contains(r1.Text, "id=3") || !strings.Contains(r1.Text, "has_envelope=True") {
		t.Errorf("Turn 1 reply = %q, want id=3 and has_envelope=True", r1.Text)
	}

	// 3. Turn 2 reuses the SAME PID (id=4, delta prompt only — no duplicate envelope).
	sess.UpdateLiveContext(nil, session.ScopeProject, PostureSnapshot{Profile: "default", Harness: "agy"}, session.ValidateOptions{})
	r2, err := sess.Ask(context.Background(), "turn two")
	if err != nil {
		t.Fatalf("Ask(turn 2): %v", err)
	}
	if sess.WorkerPID() != pid1 || spawns != 1 {
		t.Fatalf("expected Turn 2 to reuse PID %d (spawns=1), got pid=%d spawns=%d", pid1, sess.WorkerPID(), spawns)
	}
	if !strings.Contains(r2.Text, "id=4") || !strings.Contains(r2.Text, "has_envelope=False") {
		t.Errorf("Turn 2 reply = %q, want id=4 and has_envelope=False", r2.Text)
	}

	// 4. Close() tears down worker and removes BOTH scratchDir and spec.CleanupPaths (.sb dir).
	sess.Close()
	if sess.WarmState() != WarmIdle || sess.WorkerPID() != 0 {
		t.Fatalf("expected WarmIdle and PID 0 after Close(), got state=%s pid=%d", sess.WarmState(), sess.WorkerPID())
	}
	if _, err := os.Stat(lastScratch); !os.IsNotExist(err) {
		t.Errorf("expected scratchDir %s removed on Close()", lastScratch)
	}
	if _, err := os.Stat(sbCleanupDir); !os.IsNotExist(err) {
		t.Errorf("expected spec.CleanupPaths %s removed on Close()", sbCleanupDir)
	}
}

func TestPersistentACPWorker_AirGapGateIdleTTLAndPostureTrim(t *testing.T) {
	base := shortTempDir(t)
	// 1. Air-gap gate: Warm() returns NeedsAirGapConsent without spawning.
	airGapSess := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		Spawner: fakeSpawner{
			prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
				return &SpawnSpec{NeedsAirGapConsent: true, AirGapTarget: "api.example:443"}, nil
			},
		},
	})
	wr, err := airGapSess.Warm(context.Background())
	if err != nil || !wr.NeedsAirGapConsent || wr.AirGapTarget != "api.example:443" {
		t.Fatalf("Warm(airgap) = (%+v, %v), want NeedsAirGapConsent", wr, err)
	}

	// 2. PostureSnapshot.Trimmed bounds large slices cleanly.
	big := PostureSnapshot{Profile: "default", Harness: "agy"}
	for i := range 60 {
		big.Readable = append(big.Readable, fmt.Sprintf("/path/%d/%s", i, strings.Repeat("a", 300)))
		big.AllowPorts = append(big.AllowPorts, 8000+i)
	}
	trimmed := big.Trimmed()
	if len(trimmed.Readable) != 40 || len(trimmed.Readable[0]) != 256 || len(trimmed.AllowPorts) != 40 {
		t.Errorf("Trimmed bounds mismatch: readable=%d len0=%d ports=%d", len(trimmed.Readable), len(trimmed.Readable[0]), len(trimmed.AllowPorts))
	}

	// 3. Nil receiver guards + non-ACP Warm no-op.
	var nilSess *Session
	if nilSess.WarmState() != WarmIdle || nilSess.WorkerPID() != 0 {
		t.Error("expected idle/0 on nil Session")
	}
	nilSess.UpdateLiveContext(nil, session.ScopeSession, PostureSnapshot{}, session.ValidateOptions{})
	nilSess.Close()
	if r, err := nilSess.Warm(context.Background()); err != nil || r.State != WarmIdle {
		t.Errorf("nil Warm() = (%+v, %v)", r, err)
	}
	cliSess := NewSession(SessionConfig{Role: RolePermissionAdvisor, Harness: "claude", ProfileName: "default", Spawner: fakeSpawner{}})
	if r, err := cliSess.Warm(context.Background()); err != nil || r.State != WarmIdle {
		t.Errorf("CLI Warm() = (%+v, %v), want WarmIdle no-op", r, err)
	}
}

func TestPersistentACPWorker_IdleTTL_CancelAndCrashRetry(t *testing.T) {
	base := shortTempDir(t)

	// 1. IdleTTL tears down idle worker automatically.
	idleScript := `import sys, json
for line in sys.stdin:
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-idle"}}), flush=True)
    elif m == "session/prompt":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}}), flush=True)
`
	idleSess := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		IdleTTL:        40 * time.Millisecond,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: exec.Command("python3", "-u", "-c", idleScript), UseACP: true}, nil
		}},
	})
	defer idleSess.Close()
	if _, err := idleSess.Warm(context.Background()); err != nil {
		t.Fatalf("Warm(idle): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && idleSess.WarmState() != WarmIdle {
		time.Sleep(15 * time.Millisecond)
	}
	if idleSess.WarmState() != WarmIdle {
		t.Fatalf("expected IdleTTL to tear down worker, state=%s", idleSess.WarmState())
	}

	// 2. Mid-stream Esc cancel unconditionally tears down worker.
	hangScript := `import sys, json, time
for line in sys.stdin:
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-hang"}}), flush=True)
    elif m == "session/prompt":
        time.sleep(30)
`
	cancelSess := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: exec.Command("python3", "-u", "-c", hangScript), UseACP: true}, nil
		}},
	})
	defer cancelSess.Close()
	if _, err := cancelSess.Warm(context.Background()); err != nil {
		t.Fatalf("Warm(hang): %v", err)
	}
	cctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if _, err := cancelSess.Ask(cctx, "hang"); err == nil {
		t.Fatal("expected context cancel error")
	}
	if cancelSess.WarmState() != WarmIdle || cancelSess.WorkerPID() != 0 {
		t.Fatalf("expected worker torn down after Esc cancel, state=%s pid=%d", cancelSess.WarmState(), cancelSess.WorkerPID())
	}

	// 3. Mid-turn worker crash retries once via one-shot ACP and succeeds.
	crashOnceScript := `import sys, json
for line in sys.stdin:
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-crash"}}), flush=True)
    elif m == "session/prompt":
        sys.exit(2)
`
	okScript := `import sys, json
for line in sys.stdin:
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-ok"}}), flush=True)
    elif m == "session/prompt":
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"recovered"}}}}), flush=True)
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}}), flush=True)
`
	attempt := 0
	retrySess := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			attempt++
			sc := okScript
			if attempt == 1 {
				sc = crashOnceScript
			}
			return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: exec.Command("python3", "-u", "-c", sc), UseACP: true}, nil
		}},
	})
	defer retrySess.Close()
	if _, err := retrySess.Warm(context.Background()); err != nil {
		t.Fatalf("Warm(crash): %v", err)
	}
	res, err := retrySess.Ask(context.Background(), "recover me")
	if err != nil || res.Text != "recovered" {
		t.Fatalf("Ask(crash retry) = (%q, %v), want recovered", res.Text, err)
	}

	// 4. mcpServerState BeginTurn resets per-turn state.
	st := &mcpServerState{exactSecrets: []string{"TOP_SECRET"}}
	st.toolCalls = 5
	st.diagCalls = []ToolCallDiag{{Name: "x", Status: "ok"}}
	st.BeginTurn(SessionConfig{Role: RolePermissionAdvisor, Scope: session.ScopeProject})
	if st.toolCalls != 0 || len(st.diagCalls) != 0 {
		t.Errorf("BeginTurn did not reset turn state: calls=%d diag=%d", st.toolCalls, len(st.diagCalls))
	}
	if _, sec := st.snapshotCfg(); len(sec) != 1 || sec[0] != "TOP_SECRET" {
		t.Errorf("BeginTurn lost exactSecrets: %+v", sec)
	}

	// 5. Session.Harness() and cancelled cold ACP Ask() fail fast without falling through to one-shot Prepare.
	if (*Session)(nil).Harness() != "" {
		t.Error("expected empty harness on nil Session")
	}
	if retrySess.Harness() != "agy" {
		t.Errorf("retrySess.Harness() = %q, want agy", retrySess.Harness())
	}
	var prepareCalls int
	cancelSess2 := NewSession(SessionConfig{
		Role:           RolePermissionAdvisor,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			prepareCalls++
			return nil, context.Canceled
		}},
	})
	defer cancelSess2.Close()
	cctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if _, err := cancelSess2.Ask(cctx2, "should cancel"); err == nil {
		t.Fatal("expected cancelled Ask to return error")
	}
	if prepareCalls > 1 {
		t.Errorf("cancelled cold ACP Ask fell through to one-shot Prepare (calls=%d)", prepareCalls)
	}
}
