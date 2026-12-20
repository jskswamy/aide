package agentquery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/pkg/conversation"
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
		Sessions: []conversation.Session{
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
	//    select_conversations, forbidden Role A tool, and budget cap (> MaxRankerReadCalls calls).
	t.Setenv(BridgeTokenEnvKey, tok)
	reqs := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[{"harness":"claude","session_id":"sess-1","reason":"matched oauth"},{"harness":"claude","session_id":"unknown","reason":"ignore"}]}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{}}}`,
	}
	for i := range MaxRankerReadCalls {
		reqs = append(reqs, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"oauth"}}}`, 10+i))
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
		t.Errorf("expected >%d tool calls to hit budget cap:\n%s", MaxRankerReadCalls, body)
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
	hasPair := func(args []string, k, v string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == k && args[i+1] == v {
				return true
			}
		}
		return false
	}
	hasFlag := func(args []string, flag string) bool {
		for _, a := range args {
			if a == flag {
				return true
			}
		}
		return false
	}

	for _, h := range []string{"claude", "codex", "omp", "opencode", "pi", "agy"} {
		argsA := BuildCLIArgs(RolePermissionAdvisor, h, "/tmp/s", "hello", false)
		argsB := BuildCLIArgs(RoleConversationRanker, h, "/tmp/s", "hello", true)
		if len(argsA) == 0 || len(argsB) == 0 {
			t.Errorf("BuildCLIArgs(%q) returned empty slice", h)
		}
		switch h {
		case "claude":
			if !hasPair(argsA, "--effort", "low") || !hasPair(argsB, "--effort", "low") {
				t.Errorf("claude must emit --effort low for both roles: A=%v B=%v", argsA, argsB)
			}
			if hasFlag(argsA, "--model") || hasFlag(argsB, "--model") {
				t.Errorf("claude must not emit --model: A=%v B=%v", argsA, argsB)
			}
		case "codex":
			if !hasFlag(argsA, "--skip-git-repo-check") {
				t.Errorf("codex must include --skip-git-repo-check: %v", argsA)
			}
			if !hasPair(argsA, "-c", `model_reasoning_effort="low"`) || !hasPair(argsB, "-c", `model_reasoning_effort="low"`) {
				t.Errorf("codex must emit -c model_reasoning_effort=\"low\" for both roles: A=%v B=%v", argsA, argsB)
			}
		case "pi":
			if hasFlag(argsA, "--no-extensions") {
				t.Errorf("pi must omit --no-extensions so built-in MCP client stays enabled: %v", argsA)
			}
			if !hasPair(argsA, "--thinking", "low") {
				t.Errorf("pi RolePermissionAdvisor must emit --thinking low: %v", argsA)
			}
			if !hasPair(argsB, "--thinking", "minimal") {
				t.Errorf("pi RoleConversationRanker must emit --thinking minimal: %v", argsB)
			}
		case "omp":
			if !hasFlag(argsA, "--thinking=low") {
				t.Errorf("omp RolePermissionAdvisor must emit --thinking=low: %v", argsA)
			}
			if !hasFlag(argsB, "--thinking=minimal") {
				t.Errorf("omp RoleConversationRanker must emit --thinking=minimal: %v", argsB)
			}
		case "opencode":
			if !hasFlag(argsA, "--auto") {
				t.Errorf("opencode must include --auto: %v", argsA)
			}
			for _, forbidden := range []string{"--effort", "--thinking", "--model"} {
				if hasFlag(argsA, forbidden) || hasFlag(argsB, forbidden) {
					t.Errorf("opencode must remain unchanged (no %s): A=%v B=%v", forbidden, argsA, argsB)
				}
			}
		case "agy":
			if argsA[0] != "acp" || argsB[0] != "acp" {
				t.Errorf("agy must invoke acp subcommand: A=%v B=%v", argsA, argsB)
			}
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
	if strings.Contains(res.Text, secret) || !strings.Contains(res.Text, conversation.RedactedPlaceholder) {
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
		Stores:        map[string]conversation.Store{"claude": {Roots: []string{filepath.Join(home, ".claude")}}},
		Sessions:      []conversation.Session{{Harness: "claude", SessionID: "c-turn-1", Workspace: "/tmp/repo"}},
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
	sess.SetSessions([]conversation.Session{{Harness: "claude", SessionID: "s1", Workspace: "/tmp/p"}})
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

func TestMCPServer_MultiWordTokenizedSearchRanking(t *testing.T) {
	t.Parallel()
	now := time.Now()
	st := &mcpServerState{
		cfg: SessionConfig{
			Role:        RoleConversationRanker,
			ProfileName: "default",
			Sessions: []conversation.Session{
				{
					Harness:          "claude",
					SessionID:        "noise-snip",
					Workspace:        "/Users/alice/source/webapp",
					Title:            "Bump frontend dependencies",
					FirstUserSnippet: "upgrade eslint config",
					UpdatedAt:        now,
				},
				{
					Harness:          "claude",
					SessionID:        "noise-title",
					Workspace:        "/Users/alice/source/api-server",
					Title:            "Upgrade Go toolchain",
					FirstUserSnippet: "bump go.mod",
					UpdatedAt:        now.Add(-time.Hour),
				},
				{
					Harness:          "claude",
					SessionID:        "nix-target",
					Workspace:        "/Users/alice/source/nix-modules",
					Title:            "Update lock file",
					FirstUserSnippet: "Update lock file for darwin hosts",
					LastTurnSnippet:  "Ran nix update on flake.lock",
					UpdatedAt:        now.Add(-2 * time.Hour),
				},
				{
					Harness:          "codex",
					SessionID:        "unrelated",
					Workspace:        "/Users/alice/source/billing",
					Title:            "Fix webhook retry",
					FirstUserSnippet: "check stripe signature",
					UpdatedAt:        now.Add(-3 * time.Hour),
				},
			},
		},
	}

	resp := st.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"nix upgrade"}}}`))
	if resp == nil || resp.Error != nil {
		t.Fatalf("search_conversations RPC failed: %+v", resp)
	}
	resMap, _ := resp.Result.(map[string]any)
	content, _ := resMap["content"].([]map[string]any)
	if len(content) != 1 {
		t.Fatalf("unexpected MCP content blocks: %+v", resp.Result)
	}
	rawJSON, _ := content[0]["text"].(string)
	var parsed conversationSearchResponse
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatalf("unmarshal search payload %q: %v", rawJSON, err)
	}
	if parsed.RemainingSearchCalls != MaxRankerReadCalls-1 {
		t.Errorf("remaining_search_calls = %d, want %d", parsed.RemainingSearchCalls, MaxRankerReadCalls-1)
	}
	if parsed.Note != "" {
		t.Errorf("expected empty note when remaining_search_calls=%d, got %q", parsed.RemainingSearchCalls, parsed.Note)
	}
	if len(parsed.Matches) != 3 {
		t.Fatalf("matches len = %d, want 3 (excluding unrelated): %+v", len(parsed.Matches), parsed.Matches)
	}
	if parsed.Matches[0].SessionID != "nix-target" {
		t.Errorf("top match = %q, want nix-target ranked above 1-token partial noise (%+v)", parsed.Matches[0].SessionID, parsed.Matches)
	}
	if parsed.Matches[1].SessionID != "noise-title" || parsed.Matches[2].SessionID != "noise-snip" {
		t.Errorf("unexpected partial noise order: %+v", parsed.Matches)
	}

	// Verify full all-token + contiguous match ranks #1 above single-token multi-field match.
	st.cfg.Sessions = append(st.cfg.Sessions, conversation.Session{
		Harness:          "agy",
		SessionID:        "both-tokens",
		Workspace:        "/Users/alice/source/nix-modules",
		Title:            "Flake maintenance",
		FirstUserSnippet: "upgrade home-manager inputs",
	})
	resp2 := st.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"nix upgrade"}}}`))
	if resp2 == nil || resp2.Error != nil {
		t.Fatalf("search_conversations RPC 2 failed: %+v", resp2)
	}
	resMap2, _ := resp2.Result.(map[string]any)
	content2, _ := resMap2["content"].([]map[string]any)
	if len(content2) != 1 {
		t.Fatalf("unexpected MCP content blocks 2: %+v", resp2.Result)
	}
	rawJSON2, _ := content2[0]["text"].(string)
	var parsed2 conversationSearchResponse
	if err := json.Unmarshal([]byte(rawJSON2), &parsed2); err != nil {
		t.Fatalf("unmarshal search payload 2: %v", err)
	}
	if len(parsed2.Matches) < 2 || parsed2.Matches[0].SessionID != "both-tokens" || parsed2.Matches[1].SessionID != "nix-target" {
		t.Fatalf("expected all-token match first then nix-target, got %+v", parsed2.Matches)
	}
}

func TestMCPServer_CommitToolsGraceAfterSearchBudgetExhausted(t *testing.T) {
	t.Parallel()

	// Role B: exhaust all MaxRankerReadCalls (5) search calls, verify Note appears when
	// remaining_search_calls <= 1, verify extra search fails, and verify select_conversations
	// still succeeds up to MaxCommitCallsGrace (2) times and is capped after.
	if MaxRankerReadCalls != 5 || MaxCommitCallsGrace != 2 || DefaultAskTimeout != 120*time.Second {
		t.Fatalf("unexpected ranker budget/timeout constants: read=%d grace=%d timeout=%s",
			MaxRankerReadCalls, MaxCommitCallsGrace, DefaultAskTimeout)
	}
	stB := &mcpServerState{
		cfg: SessionConfig{
			Role:        RoleConversationRanker,
			ProfileName: "default",
			Sessions: []conversation.Session{
				{Harness: "claude", SessionID: "s-1", Workspace: "/repo", Title: "Nix flake"},
				{Harness: "claude", SessionID: "s-2", Workspace: "/repo", Title: "Nix darwin"},
			},
		},
	}
	for i := range MaxRankerReadCalls {
		r := stB.handleRPC(context.Background(), []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"nix"}}}`, i+1)))
		if r == nil || r.Error != nil {
			t.Fatalf("search call %d failed prematurely: %+v", i+1, r)
		}
		resMap, _ := r.Result.(map[string]any)
		content, _ := resMap["content"].([]map[string]any)
		rawJSON, _ := content[0]["text"].(string)
		var parsed conversationSearchResponse
		if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
			t.Fatalf("unmarshal search call %d: %v", i+1, err)
		}
		wantRem := MaxRankerReadCalls - (i + 1)
		if parsed.RemainingSearchCalls != wantRem {
			t.Fatalf("call %d remaining_search_calls = %d, want %d", i+1, parsed.RemainingSearchCalls, wantRem)
		}
		if wantRem <= 1 {
			if !strings.Contains(parsed.Note, "select_conversations") {
				t.Errorf("call %d (remaining=%d) expected commit nudge Note, got %q", i+1, wantRem, parsed.Note)
			}
		} else if parsed.Note != "" {
			t.Errorf("call %d (remaining=%d) expected empty Note, got %q", i+1, wantRem, parsed.Note)
		}
	}

	// Next search_conversations call must be rejected with budget exceeded.
	overSearch := stB.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":100,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"nix"}}}`))
	if overSearch == nil || overSearch.Error == nil || !strings.Contains(overSearch.Error.Message, "tool call budget exceeded") {
		t.Fatalf("expected search call %d to hit budget cap, got %+v", MaxRankerReadCalls+1, overSearch)
	}

	// Commit call #1 (select_conversations) MUST still succeed during grace window!
	commit1 := stB.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":101,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[{"harness":"claude","session_id":"s-1","reason":"first"}]}}}`))
	if commit1 == nil || commit1.Error != nil {
		t.Fatalf("expected 1st grace select_conversations to succeed, got %+v", commit1)
	}
	// Commit call #2 (select_conversations) MUST also succeed (MaxCommitCallsGrace == 2).
	commit2 := stB.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":102,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[{"harness":"claude","session_id":"s-2","reason":"refined"}]}}}`))
	if commit2 == nil || commit2.Error != nil {
		t.Fatalf("expected 2nd grace select_conversations to succeed, got %+v", commit2)
	}
	if len(stB.matches) != 1 || stB.matches[0].SessionID != "s-2" {
		t.Fatalf("expected refined match s-2 recorded, got %+v", stB.matches)
	}

	// Commit call #3 (after MaxRankerReadCalls + MaxCommitCallsGrace) MUST be capped.
	commit3 := stB.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":103,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[]}}}`))
	if commit3 == nil || commit3.Error == nil || !strings.Contains(commit3.Error.Message, "tool call budget exceeded") {
		t.Fatalf("expected select_conversations beyond MaxRankerReadCalls+MaxCommitCallsGrace to be capped, got %+v", commit3)
	}

	// Role A: propose_sandbox_permissions also gets MaxCommitCallsGrace after MaxToolCallsPerTurn get_aide_posture calls.
	stA := &mcpServerState{
		cfg: SessionConfig{
			Role:        RolePermissionAdvisor,
			ProfileName: "default",
			Scope:       session.ScopeSession,
			Config:      &config.Config{},
		},
	}
	for i := range MaxToolCallsPerTurn {
		r := stA.handleRPC(context.Background(), []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"get_aide_posture","arguments":{}}}`, i+1)))
		if r == nil || r.Error != nil {
			t.Fatalf("get_aide_posture %d failed: %+v", i+1, r)
		}
	}
	prop1 := stA.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":201,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{"summary":"Allow github","capabilities":["github"]}}}`))
	if prop1 == nil || prop1.Error != nil {
		t.Fatalf("expected grace propose_sandbox_permissions to succeed, got %+v", prop1)
	}
	prop2 := stA.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":202,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{"summary":"Allow github","capabilities":["github"]}}}`))
	if prop2 == nil || prop2.Error != nil {
		t.Fatalf("expected 2nd grace propose_sandbox_permissions to succeed, got %+v", prop2)
	}
	prop3 := stA.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":203,"method":"tools/call","params":{"name":"propose_sandbox_permissions","arguments":{"summary":"Allow github","capabilities":["github"]}}}`))
	if prop3 == nil || prop3.Error == nil || !strings.Contains(prop3.Error.Message, "tool call budget exceeded") {
		t.Fatalf("expected propose_sandbox_permissions beyond grace cap to fail, got %+v", prop3)
	}
}

func TestSessionAsk_TimeoutRecoversCommittedMatchesWhileEscStillCancels(t *testing.T) {
	base := shortTempDir(t)
	entries := []conversation.Session{
		{Harness: "claude", SessionID: "sess-1", Workspace: "/repo", Title: "OAuth token rotation"},
	}

	// 1. Persistent ACP worker: calls search_conversations, emits non-text thought update
	//    (must NOT clobber tool stage), commits select_conversations, streams partial text,
	//    then hangs past AskTimeout -> recovers committed Matches + Text + Diag with err == nil!
	acpCommitThenHang := `import os, sys, json, socket, time
sock_path = os.environ["AIDE_TEST_SOCK"]
token = os.environ["AIDE_MCP_BRIDGE_TOKEN"]
marker_file = os.environ.get("AIDE_TEST_COMMITTED_FILE", "")

def mcp_call(cid, name, args):
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.connect(sock_path)
    f = s.makefile("rwb", buffering=0)
    f.write(f"AUTH {token}\n".encode())
    assert s.recv(16).startswith(b"OK")
    req = json.dumps({"jsonrpc":"2.0","id":cid,"method":"tools/call","params":{"name":name,"arguments":args}}) + "\n"
    f.write(req.encode())
    line = b""
    while not line.endswith(b"\n"):
        ch = s.recv(4096)
        if not ch:
            break
        line += ch
    s.close()

for line in sys.stdin:
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-timeout"}}), flush=True)
    elif m == "session/prompt":
        mcp_call(1, "search_conversations", {"query":"oauth"})
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"thinking..."}}}}), flush=True)
        if marker_file:
            with open(marker_file + ".thought", "w") as mf:
                mf.write("1")
            time.sleep(0.06)
        mcp_call(2, "select_conversations", {"matches":[{"harness":"claude","session_id":"sess-1","reason":"OAuth token rotation"}]})
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"Found OAuth session"}}}}), flush=True)
        if marker_file:
            with open(marker_file, "w") as mf:
                mf.write("1")
        time.sleep(30)
`
	markerACP := filepath.Join(base, "acp-committed")
	sessACP := NewSession(SessionConfig{
		Role:           RoleConversationRanker,
		Harness:        "agy",
		ProfileName:    "default",
		Sessions:       entries,
		ScratchBaseDir: base,
		AskTimeout:     1500 * time.Millisecond,
		Spawner: fakeSpawner{prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			cmd := exec.Command("python3", "-u", "-c", acpCommitThenHang)
			cmd.Env = append(os.Environ(),
				"AIDE_TEST_SOCK="+req.SocketPath,
				BridgeTokenEnvKey+"="+req.BridgeToken,
				"AIDE_TEST_COMMITTED_FILE="+markerACP,
			)
			return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
		}},
	})
	defer sessACP.Close()

	// Observe live stage after agent_thought_chunk to verify tool stage isn't overwritten.
	stageObserved := make(chan string, 1)
	go func() {
		deadline := time.Now().Add(1200 * time.Millisecond)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(markerACP + ".thought"); err == nil {
				stageObserved <- sessACP.Live().Stage
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		stageObserved <- ""
	}()

	resACP, err := sessACP.Ask(context.Background(), "find oauth")
	if err != nil {
		t.Fatalf("expected ACP timeout after select_conversations to recover matches without error, got: %v", err)
	}
	if gotStage := <-stageObserved; gotStage != "calling search_conversations..." {
		t.Errorf("expected agent_thought_chunk NOT to clobber tool stage, got %q", gotStage)
	}
	if len(resACP.Matches) != 1 || resACP.Matches[0].SessionID != "sess-1" {
		t.Fatalf("expected recovered match sess-1, got %+v", resACP.Matches)
	}
	if resACP.Text != "Found OAuth session" {
		t.Errorf("expected recovered streamed text, got %q", resACP.Text)
	}
	if resACP.Diag == nil || len(resACP.Diag.ToolCalls) != 2 || sessACP.LastDiag() == nil {
		t.Errorf("expected populated Diag with 2 tool calls, got res.Diag=%+v lastDiag=%+v", resACP.Diag, sessACP.LastDiag())
	}
	if sessACP.WarmState() != WarmIdle || sessACP.WorkerPID() != 0 {
		t.Errorf("expected timed-out persistent worker torn down, state=%s pid=%d", sessACP.WarmState(), sessACP.WorkerPID())
	}

	// 2. Explicit parent cancellation (Esc) AFTER select_conversations MUST still return context.Canceled!
	markerEsc := filepath.Join(base, "acp-esc-committed")
	sessEsc := NewSession(SessionConfig{
		Role:           RoleConversationRanker,
		Harness:        "agy",
		ProfileName:    "default",
		Sessions:       entries,
		ScratchBaseDir: base,
		AskTimeout:     5 * time.Second,
		Spawner: fakeSpawner{prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			cmd := exec.Command("python3", "-u", "-c", acpCommitThenHang)
			cmd.Env = append(os.Environ(),
				"AIDE_TEST_SOCK="+req.SocketPath,
				BridgeTokenEnvKey+"="+req.BridgeToken,
				"AIDE_TEST_COMMITTED_FILE="+markerEsc,
			)
			return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
		}},
	})
	defer sessEsc.Close()

	escCtx, escCancel := context.WithCancel(context.Background())
	go func() {
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(markerEsc); err == nil {
				escCancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		escCancel()
	}()
	resEsc, err := sessEsc.Ask(escCtx, "find oauth then esc")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected parent Esc cancel to return context.Canceled even after commit, got res=%+v err=%v", resEsc, err)
	}
	if resEsc.Diag == nil || sessEsc.LastDiag() == nil {
		t.Errorf("expected Diag attached even on Esc cancel, got res.Diag=%+v lastDiag=%+v", resEsc.Diag, sessEsc.LastDiag())
	}

	// 3. One-shot CLI path: timeout AFTER select_conversations recovers Matches + live Text + Diag;
	//    timeout WITHOUT select_conversations returns DeadlineExceeded with Diag attached.
	cliCommitThenHang := `import os, json, socket, time, sys
sock_path = os.environ["AIDE_TEST_SOCK"]
token = os.environ["AIDE_MCP_BRIDGE_TOKEN"]
if os.environ.get("AIDE_DO_COMMIT") == "1":
    s = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    s.connect(sock_path)
    s.sendall(f"AUTH {token}\n".encode())
    assert s.recv(16).startswith(b"OK")
    req = json.dumps({"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"select_conversations","arguments":{"matches":[{"harness":"claude","session_id":"sess-1","reason":"CLI commit"}]}}}) + "\n"
    s.sendall(req.encode())
    s.recv(4096)
    s.close()
    print(json.dumps({"type":"text","delta":"CLI summary note"}), flush=True)
time.sleep(30)
`
	doCommit := "1"
	sessCLI := NewSession(SessionConfig{
		Role:           RoleConversationRanker,
		Harness:        "claude",
		ProfileName:    "default",
		Sessions:       entries,
		ScratchBaseDir: base,
		AskTimeout:     250 * time.Millisecond,
		Spawner: fakeSpawner{prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			cmd := exec.Command("python3", "-u", "-c", cliCommitThenHang)
			cmd.Env = append(os.Environ(),
				"AIDE_TEST_SOCK="+req.SocketPath,
				BridgeTokenEnvKey+"="+req.BridgeToken,
				"AIDE_DO_COMMIT="+doCommit,
			)
			return &SpawnSpec{Harness: "claude", BinaryPath: "python3", Cmd: cmd}, nil
		}},
	})
	resCLI, err := sessCLI.Ask(context.Background(), "find oauth cli")
	if err != nil || len(resCLI.Matches) != 1 || resCLI.Matches[0].SessionID != "sess-1" || resCLI.Text != "CLI summary note" {
		t.Fatalf("expected one-shot CLI timeout recovery, got res=%+v err=%v", resCLI, err)
	}

	doCommit = "0"
	resCLINoCommit, err := sessCLI.Ask(context.Background(), "hang without commit")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded when no matches committed, got err=%v", err)
	}
	if resCLINoCommit.Diag == nil {
		t.Fatalf("expected Diag attached on unrecovered timeout, got %+v", resCLINoCommit)
	}
}

func TestRankerPromptPreInjection_AndSharedMCPScorerExcerpt(t *testing.T) {
	t.Parallel()
	cfgSecret := "CFG_SECRET_TOKEN_11223344"
	specSecret := "SPEC_SECRET_TOKEN_55667788"
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	sessions := make([]conversation.Session, 0, 72)
	// Session matching only via middle-turn SearchBody + 1-edit typo ("openode" -> "opencode").
	sessions = append(sessions, conversation.Session{
		Harness:          "claude",
		SessionID:        "mid-opencode",
		Workspace:        "/repo/gateway",
		Title:            "Gateway investigation " + cfgSecret,
		FirstUserSnippet: "Check startup logs",
		LastTurnSnippet:  "Restarted service " + specSecret,
		SearchBody:       "Updated opencode standalone socket bridge with " + cfgSecret + " and " + specSecret,
		UpdatedAt:        now,
	})
	// 12 title/workspace keyword-matching sessions + 7 body-only sessions (20 total matches so top-15 cap is exercised while mid-opencode ranks in top 15).
	for i := range 12 {
		sessions = append(sessions, conversation.Session{
			Harness:          "codex",
			SessionID:        fmt.Sprintf("kw-%02d", i),
			Workspace:        "/repo/opencode",
			Title:            fmt.Sprintf("Opencode task %02d", i),
			FirstUserSnippet: "Run opencode tests",
			UpdatedAt:        now.Add(-time.Duration(i+1) * time.Minute),
		})
	}
	for i := range 7 {
		sessions = append(sessions, conversation.Session{
			Harness:    "codex",
			SessionID:  fmt.Sprintf("body-%02d", i),
			Workspace:  "/repo/other",
			Title:      fmt.Sprintf("Follow-up task %02d", i),
			SearchBody: "Checked opencode flags in middle turn",
			UpdatedAt:  now.Add(-time.Duration(i+20) * time.Minute),
		})
	}
	// Semantic-only session with zero keyword overlap for "login loop" + 52 catalog entries to test 50-item cap.
	sessions = append(sessions, conversation.Session{
		Harness:          "pi",
		SessionID:        "semantic-cookie",
		Workspace:        "/repo/auth",
		Title:            "Fix 401 expired cookie " + cfgSecret,
		FirstUserSnippet: "Browser redirects endlessly",
		UpdatedAt:        now.Add(-30 * time.Minute),
	})
	for i := range 52 {
		sessions = append(sessions, conversation.Session{
			Harness:   "claude",
			SessionID: fmt.Sprintf("cat-%02d", i),
			Workspace: "/repo/misc",
			Title:     fmt.Sprintf("Catalog item %02d", i),
			UpdatedAt: now.Add(-time.Duration(i+40) * time.Minute),
		})
	}

	cfg := SessionConfig{
		Role:         RoleConversationRanker,
		Harness:      "claude",
		ProfileName:  "default",
		Sessions:     sessions,
		ExactSecrets: []string{cfgSecret},
	}

	// 1. Typo query ("openode") pre-injects top 15 candidates (including match_excerpt) + 50 compact catalog entries.
	env := buildRankerPromptEnvelope(cfg, nil, "openode", []string{cfgSecret, specSecret})
	const wantInstruction = "Pre-filtered candidate conversations from the active profile are included below. If the answer is clear from these candidates, call select_conversations IMMEDIATELY on Turn 1 without calling search_conversations! Only call search_conversations or get_conversation_turns if you need deeper turns."
	if !strings.Contains(env, wantInstruction) {
		t.Errorf("ranker prompt missing Turn-1 select_conversations instruction:\n%s", env)
	}
	if strings.Contains(env, cfgSecret) || strings.Contains(env, specSecret) {
		t.Fatalf("live secret leaked into ranker prompt envelope:\n%s", env)
	}
	if !strings.Contains(env, `"session_id":"mid-opencode"`) || !strings.Contains(env, `"match_excerpt":`) {
		t.Errorf("expected mid-opencode with match_excerpt in top candidates:\n%s", env)
	}
	topLines := 0
	catalogLines := 0
	for _, line := range strings.Split(env, "\n") {
		if strings.HasPrefix(line, `{"harness":`) {
			topLines++
		} else if strings.HasPrefix(line, "- [") {
			catalogLines++
		}
	}
	if topLines != 15 {
		t.Errorf("top scored candidates count = %d, want 15", topLines)
	}
	if catalogLines != 50 {
		t.Errorf("compact catalog count = %d, want 50", catalogLines)
	}

	// 2. Zero-keyword-overlap semantic query ("login loop") still surfaces "Fix 401 expired cookie" in compact catalog.
	semEnv := buildRankerPromptEnvelope(cfg, nil, "login loop", []string{cfgSecret, specSecret})
	if !strings.Contains(semEnv, "- [pi | semantic-cookie | /repo/auth | 2026-12-19] Fix 401 expired cookie [REDACTED]") {
		t.Errorf("expected semantic-cookie in compact 1-line catalog:\n%s", semEnv)
	}

	// 3. MCP handleSearchConversations uses shared ScoreSessions (1-edit typo + match_excerpt + secret scrubbing).
	st := &mcpServerState{cfg: cfg, exactSecrets: []string{cfgSecret, specSecret}}
	resp := st.handleRPC(context.Background(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"search_conversations","arguments":{"query":"openode","harness":"claude"}}}`))
	if resp == nil || resp.Error != nil {
		t.Fatalf("search_conversations failed: %+v", resp)
	}
	resMap, _ := resp.Result.(map[string]any)
	content, _ := resMap["content"].([]map[string]any)
	rawJSON, _ := content[0]["text"].(string)
	if strings.Contains(rawJSON, cfgSecret) || strings.Contains(rawJSON, specSecret) {
		t.Fatalf("secret leaked in search_conversations payload: %s", rawJSON)
	}
	var parsed conversationSearchResponse
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatalf("unmarshal search payload: %v", err)
	}
	if len(parsed.Matches) != 1 || parsed.Matches[0].SessionID != "mid-opencode" || !strings.Contains(parsed.Matches[0].MatchExcerpt, "opencode") {
		t.Fatalf("expected mid-opencode with match_excerpt via MCP search_conversations, got %+v", parsed.Matches)
	}

	// 4. One-shot Session.Ask scrubs spec.ExactSecrets from cmd.Args prompt before child execution.
	base := shortTempDir(t)
	argOutFile := filepath.Join(base, "child-arg.txt")
	askSess := NewSession(SessionConfig{
		Role:           RoleConversationRanker,
		Harness:        "claude",
		ProfileName:    "default",
		Sessions:       sessions[:1],
		ExactSecrets:   []string{cfgSecret},
		ScratchBaseDir: base,
		Spawner: fakeSpawner{prepare: func(_ context.Context, req SpawnRequest) (*SpawnSpec, error) {
			cmd := exec.Command("sh", "-c", `printf '%s' "$1" > "$2"; printf '{"result":"ok"}'`, "sh", req.Prompt, argOutFile)
			return &SpawnSpec{
				Harness:      "claude",
				BinaryPath:   "/bin/sh",
				Cmd:          cmd,
				ExactSecrets: []string{specSecret},
			}, nil
		}},
	})
	res, err := askSess.Ask(context.Background(), "openode")
	if err != nil || res.Text != "ok" {
		t.Fatalf("Ask() = (%+v, %v), want ok", res, err)
	}
	rawChildArg, rerr := os.ReadFile(argOutFile)
	if rerr != nil {
		t.Fatalf("ReadFile(argOutFile): %v", rerr)
	}
	if strings.Contains(string(rawChildArg), cfgSecret) || strings.Contains(string(rawChildArg), specSecret) {
		t.Errorf("secret leaked into child cmd.Args: %q", string(rawChildArg))
	}
	if !strings.Contains(string(rawChildArg), conversation.RedactedPlaceholder) {
		t.Errorf("expected redacted placeholder in child cmd.Args, got %q", string(rawChildArg))
	}
}

func TestSelectACPLowModel(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name      string
		raw       string
		wantModel string
		wantOK    bool
	}{
		{
			name: "high downshifts to verified low sibling",
			raw: `{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-high","availableModels":[` +
				`{"modelId":"gemini-4-neon-high","name":"Gemini Neon (High)"},` +
				`{"modelId":"gemini-4-neon-xhigh","name":"Gemini Neon (XHigh)"},` +
				`{"modelId":"gemini-4-neon-low","name":"Gemini Neon (Low)"}]}}`,
			wantModel: "gemini-4-neon-low",
			wantOK:    true,
		},
		{
			name: "xhigh downshifts to verified low sibling",
			raw: `{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-xhigh","availableModels":[` +
				`{"modelId":"gemini-4-neon-xhigh","name":"Gemini Neon (XHigh)"},` +
				`{"modelId":"gemini-4-neon-low","name":"Gemini Neon (Low)"}]}}`,
			wantModel: "gemini-4-neon-low",
			wantOK:    true,
		},
		{
			name: "medium downshifts to verified low sibling",
			raw: `{"sessionId":"s1","models":{"currentModelId":"claude-4-sonnet-medium","availableModels":[` +
				`{"modelId":"claude-4-sonnet-medium","name":"Sonnet (Medium)"},` +
				`{"modelId":"claude-4-sonnet-low","name":"Sonnet (Low)"}]}}`,
			wantModel: "claude-4-sonnet-low",
			wantOK:    true,
		},
		{
			name: "high without low sibling in availableModels skips downshift",
			raw: `{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-high","availableModels":[` +
				`{"modelId":"gemini-4-neon-high","name":"Gemini Neon (High)"},` +
				`{"modelId":"gemini-4-neon-xhigh","name":"Gemini Neon (XHigh)"}]}}`,
			wantModel: "",
			wantOK:    false,
		},
		{
			name: "model without effort suffix skips downshift",
			raw: `{"sessionId":"s1","models":{"currentModelId":"gemini-pro-orchestrator-neon","availableModels":[` +
				`{"modelId":"gemini-pro-orchestrator-neon","name":"Orchestrator"},` +
				`{"modelId":"gemini-4-neon-low","name":"Gemini Neon (Low)"}]}}`,
			wantModel: "",
			wantOK:    false,
		},
		{
			name: "already low skips downshift",
			raw: `{"sessionId":"s1","models":{"currentModelId":"gemini-4-neon-low","availableModels":[` +
				`{"modelId":"gemini-4-neon-low","name":"Gemini Neon (Low)"}]}}`,
			wantModel: "",
			wantOK:    false,
		},
		{
			name:      "empty prefix suffix skips downshift",
			raw:       `{"sessionId":"s1","models":{"currentModelId":"-high","availableModels":[{"modelId":"-low"}]}}`,
			wantModel: "",
			wantOK:    false,
		},
		{
			name:      "missing models field",
			raw:       `{"sessionId":"s1"}`,
			wantModel: "",
			wantOK:    false,
		},
		{
			name:      "invalid json",
			raw:       `{not json`,
			wantModel: "",
			wantOK:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := selectACPLowModel(json.RawMessage(tc.raw))
			if got != tc.wantModel || ok != tc.wantOK {
				t.Errorf("selectACPLowModel() = (%q, %v), want (%q, %v)", got, ok, tc.wantModel, tc.wantOK)
			}
		})
	}
}

func TestACPHandshake_PersistentAndSingleTurn(t *testing.T) {
	base := shortTempDir(t)

	// Shared mock ACP server controlled via AIDE_ACP_MODE:
	//   - "downshift": session/new returns gemini-4-neon-high + -low sibling; expects session/set_model(id=3) then session/prompt(id=4)
	//   - "no_sibling": session/new returns gemini-pro-orchestrator-neon; expects NO session/set_model, session/prompt(id=3)
	//   - "set_model_err": session/set_model(id=3) returns JSON-RPC error; expects non-fatal continuation to session/prompt(id=4)
	//   - "eof_set_model": exits immediately after receiving session/set_model(id=3) without responding
	//   - "eof_prompt": streams text on session/prompt(id=4) then exits without final response
	acpScript := `import os, sys, json
mode = os.environ["AIDE_ACP_MODE"]
seen = []
for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    m, mid = msg.get("method"), msg.get("id")
    seen.append((m, mid))
    if m == "initialize":
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"protocolVersion":1}}), flush=True)
    elif m == "session/new":
        if mode == "no_sibling":
            models = {
                "currentModelId": "gemini-pro-orchestrator-neon",
                "availableModels": [{"modelId": "gemini-pro-orchestrator-neon", "name": "Orchestrator"}],
            }
        else:
            models = {
                "currentModelId": "gemini-4-neon-high",
                "availableModels": [
                    {"modelId": "gemini-4-neon-high", "name": "Gemini Neon (High)"},
                    {"modelId": "gemini-4-neon-xhigh", "name": "Gemini Neon (XHigh)"},
                    {"modelId": "gemini-4-neon-low", "name": "Gemini Neon (Low)"},
                ],
            }
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"sessionId":"s-acp","models":models}}), flush=True)
    elif m == "session/set_model":
        if mode == "eof_set_model":
            sys.exit(0)
        if mode == "set_model_err":
            print(json.dumps({"jsonrpc":"2.0","id":mid,"error":{"code":-32602,"message":"model unavailable"}}), flush=True)
        else:
            assert msg["params"]["sessionId"] == "s-acp", msg
            assert msg["params"]["modelId"] == "gemini-4-neon-low", msg
            print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{}}), flush=True)
    elif m == "session/prompt":
        reply = f"mode={mode} prompt_id={mid} seen={seen}"
        print(json.dumps({"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":reply}}}}), flush=True)
        if mode == "eof_prompt":
            sys.exit(0)
        print(json.dumps({"jsonrpc":"2.0","id":mid,"result":{"stopReason":"end_turn"}}), flush=True)
`

	runSingleTurn := func(t *testing.T, mode string) (string, string, error) {
		t.Helper()
		sock := filepath.Join(base, "single-"+mode+".sock")
		tok, err := generateBridgeToken()
		if err != nil {
			t.Fatal(err)
		}
		cfg := SessionConfig{
			Role:        RoleConversationRanker,
			Harness:     "agy",
			ProfileName: "default",
		}
		srv, err := newMCPSocketServer(sock, tok, cfg, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer srv.Close()
		cmd := exec.Command("python3", "-u", "-c", acpScript)
		cmd.Env = append(os.Environ(), "AIDE_ACP_MODE="+mode)
		configureProcessGroup(cmd)
		var stderrBuf tailBuffer
		stderrBuf.limit = MaxDiagStderrBytes
		cmd.Stderr = &stderrBuf
		text, _, rerr := runSingleTurnACP(context.Background(), cmd, &sandbox.ApplyResult{}, srv, cfg, sock, tok, "hello", &stderrBuf, nil, nil)
		return text, stderrBuf.String(), rerr
	}

	t.Run("persistent_downshift_sets_model_id3_and_prompt_id4", func(t *testing.T) {
		sess := NewSession(SessionConfig{
			Role:           RoleConversationRanker,
			Harness:        "agy",
			ProfileName:    "default",
			ScratchBaseDir: base,
			Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
				cmd := exec.Command("python3", "-u", "-c", acpScript)
				cmd.Env = append(os.Environ(), "AIDE_ACP_MODE=downshift")
				return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
			}},
		})
		defer sess.Close()
		if wr, err := sess.Warm(context.Background()); err != nil || wr.State != WarmReady {
			t.Fatalf("Warm() = (%+v, %v), want WarmReady", wr, err)
		}
		res1, err := sess.Ask(context.Background(), "turn 1")
		if err != nil {
			t.Fatalf("Ask(turn 1): %v", err)
		}
		if !strings.Contains(res1.Text, "prompt_id=4") || !strings.Contains(res1.Text, "('session/set_model', 3)") {
			t.Errorf("Turn 1 reply = %q, want session/set_model(3) + prompt_id=4", res1.Text)
		}
		res2, err := sess.Ask(context.Background(), "turn 2")
		if err != nil {
			t.Fatalf("Ask(turn 2): %v", err)
		}
		if !strings.Contains(res2.Text, "prompt_id=5") {
			t.Errorf("Turn 2 reply = %q, want prompt_id=5", res2.Text)
		}
	})

	t.Run("persistent_no_sibling_skips_set_model_and_prompt_id3", func(t *testing.T) {
		sess := NewSession(SessionConfig{
			Role:           RoleConversationRanker,
			Harness:        "agy",
			ProfileName:    "default",
			ScratchBaseDir: base,
			Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
				cmd := exec.Command("python3", "-u", "-c", acpScript)
				cmd.Env = append(os.Environ(), "AIDE_ACP_MODE=no_sibling")
				return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
			}},
		})
		defer sess.Close()
		res, err := sess.Ask(context.Background(), "turn 1")
		if err != nil {
			t.Fatalf("Ask: %v", err)
		}
		if !strings.Contains(res.Text, "prompt_id=3") || strings.Contains(res.Text, "session/set_model") {
			t.Errorf("reply = %q, want prompt_id=3 without session/set_model", res.Text)
		}
	})

	t.Run("persistent_set_model_error_is_non_fatal_and_logged_in_diag", func(t *testing.T) {
		sess := NewSession(SessionConfig{
			Role:           RolePermissionAdvisor,
			Harness:        "agy",
			ProfileName:    "default",
			ScratchBaseDir: base,
			Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
				cmd := exec.Command("python3", "-u", "-c", acpScript)
				cmd.Env = append(os.Environ(), "AIDE_ACP_MODE=set_model_err")
				return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
			}},
		})
		defer sess.Close()
		res, err := sess.Ask(context.Background(), "check permissions")
		if err != nil {
			t.Fatalf("expected non-fatal continuation after session/set_model error, got: %v", err)
		}
		if !strings.Contains(res.Text, "prompt_id=4") {
			t.Errorf("reply = %q, want prompt_id=4", res.Text)
		}
		if res.Diag == nil || !strings.Contains(res.Diag.StderrTail, "model unavailable") {
			t.Errorf("expected session/set_model error recorded in Diag.StderrTail, got %+v", res.Diag)
		}
	})

	t.Run("persistent_eof_during_set_model_fails_warm", func(t *testing.T) {
		sess := NewSession(SessionConfig{
			Role:           RoleConversationRanker,
			Harness:        "agy",
			ProfileName:    "default",
			ScratchBaseDir: base,
			Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
				cmd := exec.Command("python3", "-u", "-c", acpScript)
				cmd.Env = append(os.Environ(), "AIDE_ACP_MODE=eof_set_model")
				return &SpawnSpec{Harness: "agy", BinaryPath: "python3", Cmd: cmd, UseACP: true}, nil
			}},
		})
		defer sess.Close()
		if _, err := sess.Warm(context.Background()); err == nil {
			t.Fatal("expected Warm() to fail on EOF during stageSetModel")
		}
	})

	t.Run("single_turn_downshift_no_sibling_set_model_err_and_eof_stages", func(t *testing.T) {
		text, _, err := runSingleTurn(t, "downshift")
		if err != nil || !strings.Contains(text, "prompt_id=4") || !strings.Contains(text, "('session/set_model', 3)") {
			t.Fatalf("downshift = (%q, %v), want set_model(3) + prompt_id=4", text, err)
		}

		text, _, err = runSingleTurn(t, "no_sibling")
		if err != nil || !strings.Contains(text, "prompt_id=3") || strings.Contains(text, "session/set_model") {
			t.Fatalf("no_sibling = (%q, %v), want prompt_id=3 without set_model", text, err)
		}

		text, diagTail, err := runSingleTurn(t, "set_model_err")
		if err != nil || !strings.Contains(text, "prompt_id=4") {
			t.Fatalf("set_model_err = (%q, %v), want non-fatal prompt_id=4", text, err)
		}
		if !strings.Contains(diagTail, "model unavailable") {
			t.Errorf("expected set_model error diagnostic in stderrBuf, got %q", diagTail)
		}

		if text, _, err := runSingleTurn(t, "eof_set_model"); err == nil {
			t.Fatalf("eof_set_model returned nil error (text=%q); EOF during stageSetModel must fail", text)
		}

		text, _, err = runSingleTurn(t, "eof_prompt")
		if err != nil || !strings.Contains(text, "prompt_id=4") {
			t.Fatalf("eof_prompt = (%q, %v), want EOF-as-success in stagePrompt with streamed text", text, err)
		}
	})
}

func TestSessionAsk_ColdAgyPrepareErrorDoesNotRetryOneShot(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("store locked")
	var prepareCalls atomic.Int32
	sess := NewSession(SessionConfig{
		Role:           RoleConversationRanker,
		Harness:        "agy",
		ProfileName:    "default",
		ScratchBaseDir: t.TempDir(),
		AskTimeout:     2 * time.Second,
		Spawner: fakeSpawner{prepare: func(_ context.Context, _ SpawnRequest) (*SpawnSpec, error) {
			prepareCalls.Add(1)
			return nil, sentinel
		}},
	})
	defer sess.Close()

	_, err := sess.Ask(context.Background(), "find oauth")
	if !errors.Is(err, sentinel) {
		t.Fatalf("Ask() error = %v, want %v", err, sentinel)
	}
	if got := prepareCalls.Load(); got != 1 {
		t.Fatalf("Spawner.Prepare called %d times, want 1", got)
	}
}
