package agentquery

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/pkg/conversation"
)

// ErrQueryInFlight reports that another Ask() turn is already running on this Session.
var ErrQueryInFlight = errors.New("agentquery: a query is already in flight")

// Ask executes a single self-contained, OS-sandboxed headless query turn
// against the configured harness over an ephemeral <scratch>/s MCP socket.
// Process groups, sockets, and scratch directories are always torn down before
// Ask returns.
func (s *Session) Ask(ctx context.Context, prompt string) (AskResult, error) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return AskResult{}, errors.New("agentquery: empty prompt")
	}

	s.mu.Lock()
	if s.inFlight {
		s.mu.Unlock()
		return AskResult{}, ErrQueryInFlight
	}
	s.inFlight = true
	s.progress = "preparing sandbox..."
	s.liveText = ""
	s.liveTools = nil
	warmCh := s.warmDone
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.inFlight = false
		s.progress = ""
		s.liveText = ""
		s.liveTools = nil
		s.mu.Unlock()
	}()

	// If Warm() is currently in flight, wait for it rather than spawning a duplicate process.
	if warmCh != nil {
		s.setProgress("warming " + s.cfg.Harness + "...")
		select {
		case <-warmCh:
		case <-ctx.Done():
			return AskResult{}, ctx.Err()
		}
	}

	s.mu.Lock()
	cfg := s.cfg
	historySnap := slices.Clone(s.history)
	liveW := s.worker
	s.mu.Unlock()

	if cfg.Spawner == nil {
		return AskResult{}, errors.New("agentquery: no ReadOnlySpawner configured")
	}
	if d, ok := harness.Lookup(cfg.Harness); !ok || !d.EligibleForProfile(cfg.ProfileName) {
		return AskResult{}, fmt.Errorf("agentquery: harness %q is not eligible for profile %q", cfg.Harness, cfg.ProfileName)
	}

	parentCtx := ctx
	askCtx, cancel := context.WithTimeout(parentCtx, cfg.AskTimeout)
	defer cancel()

	// Tier 1: reuse an already-warm persistent worker if present.
	if liveW != nil {
		res, retryOneShot, err := s.askViaPersistentWorker(parentCtx, askCtx, liveW, cfg, historySnap, prompt)
		if err == nil || !retryOneShot {
			return res, err
		}
		// Mid-turn crash on persistent worker: fall through to single one-shot retry.
		s.setProgress("retrying " + cfg.Harness + "...")
	} else if cfg.Harness == "agy" {
		// Cold Tier 1 ACP turn: start a persistent worker so Turn 2+ is warm.
		s.setProgress("initializing ACP...")
		w, spec, werr := startPersistentACPWorker(askCtx, cfg, s.setProgress, s.recordLiveTool)
		if werr != nil && askCtx.Err() != nil {
			return AskResult{}, askCtx.Err()
		}
		if werr == nil && spec != nil && spec.NeedsAirGapConsent {
			return AskResult{
				NeedsAirGapConsent: true,
				AirGapTarget:       spec.AirGapTarget,
			}, nil
		}
		if werr == nil && w != nil {
			s.mu.Lock()
			prev := s.worker
			s.worker = w
			s.mu.Unlock()
			if prev != nil {
				prev.Close()
			}
			res, retryOneShot, err := s.askViaPersistentWorker(parentCtx, askCtx, w, cfg, historySnap, prompt)
			if err == nil || !retryOneShot {
				return res, err
			}
			s.setProgress("retrying " + cfg.Harness + "...")
		}
	}

	scratchDir, err := createAskScratchDir(cfg.ScratchBaseDir)
	if err != nil {
		return AskResult{}, err
	}
	defer func() { _ = os.RemoveAll(scratchDir) }()

	sockPath := filepath.Join(scratchDir, "s")
	token, err := generateBridgeToken()
	if err != nil {
		return AskResult{}, err
	}

	preSecrets := append(slices.Clone(cfg.ExactSecrets), token)
	fullPrompt := buildRankerPromptEnvelope(cfg, historySnap, prompt, preSecrets)
	spec, err := cfg.Spawner.Prepare(askCtx, SpawnRequest{
		Role:            cfg.Role,
		Harness:         cfg.Harness,
		ProfileName:     cfg.ProfileName,
		ProjectRoot:     cfg.ProjectRoot,
		ScratchDir:      scratchDir,
		SocketPath:      sockPath,
		BridgeToken:     token,
		AideBinary:      cfg.AideBinary,
		Prompt:          fullPrompt,
		AirGapConsented: cfg.AirGapConsented,
	})
	if err != nil {
		return AskResult{}, err
	}
	defer func() {
		for _, p := range spec.CleanupPaths {
			_ = os.RemoveAll(p)
		}
	}()
	if spec.NeedsAirGapConsent {
		_ = spec.ApplyRes.Close()
		return AskResult{
			NeedsAirGapConsent: true,
			AirGapTarget:       spec.AirGapTarget,
		}, nil
	}
	if spec.Cmd == nil {
		_ = spec.ApplyRes.Close()
		return AskResult{}, errors.New("agentquery: spawner returned nil Cmd")
	}

	exactSecrets := slices.Clone(cfg.ExactSecrets)
	exactSecrets = append(exactSecrets, spec.ExactSecrets...)
	exactSecrets = append(exactSecrets, token)
	if len(spec.ExactSecrets) > 0 {
		scrubbedPrompt := conversation.ScrubText(fullPrompt, exactSecrets)
		if scrubbedPrompt != fullPrompt {
			for i := range spec.Cmd.Args {
				if spec.Cmd.Args[i] == fullPrompt {
					spec.Cmd.Args[i] = scrubbedPrompt
				}
			}
			fullPrompt = scrubbedPrompt
		}
	}

	srv, err := newMCPSocketServer(sockPath, token, cfg, exactSecrets)
	if err != nil {
		_ = spec.ApplyRes.Close()
		return AskResult{}, err
	}
	srv.state.onProgress = s.setProgress
	srv.state.onToolEvent = s.recordLiveTool
	defer srv.Close()

	start := time.Now()
	cmd := spec.Cmd
	if len(spec.ApplyRes.ExtraFiles) > 0 {
		cmd.Args = sandbox.RemapArgvFDs(cmd.Args, spec.ApplyRes.ExtraFiles)
		cmd.ExtraFiles = append(cmd.ExtraFiles, spec.ApplyRes.ExtraFiles...)
	}
	configureProcessGroup(cmd)

	var stderrBuf tailBuffer
	stderrBuf.limit = MaxDiagStderrBytes
	cmd.Stderr = &stderrBuf

	var text string
	var exitCode int
	var runErr error

	onText := func(chunk string) {
		s.appendLiveText(chunk, exactSecrets)
	}
	if spec.UseACP {
		s.setProgress("initializing ACP...")
		text, exitCode, runErr = runSingleTurnACP(askCtx, cmd, &spec.ApplyRes, srv, cfg, sockPath, token, fullPrompt, s.setProgress, onText)
	} else {
		s.setProgress("running " + cfg.Harness + "...")
		text, exitCode, runErr = runOneShotCLI(askCtx, cmd, &spec.ApplyRes, srv, onText)
	}

	srv.state.mu.Lock()
	diagCalls := slices.Clone(srv.state.diagCalls)
	proposal := srv.state.lastProposal
	validated := srv.state.lastValidated
	outOfScope := slices.Clone(srv.state.outOfScopeNotes)
	matches := slices.Clone(srv.state.matches)
	srv.state.mu.Unlock()

	diag := &HelperDiag{
		Harness:    cfg.Harness,
		BinaryPath: cmp.Or(spec.BinaryPath, cmd.Path),
		Argv:       redactArgv(cmd.Args, exactSecrets),
		EnvKeys:    extractEnvKeys(cmd.Env),
		Duration:   time.Since(start),
		ToolCalls:  diagCalls,
		ExitCode:   exitCode,
		StderrTail: conversation.SanitizeControlChars(conversation.ScrubText(stderrBuf.String(), exactSecrets)),
	}

	timedOut := parentCtx.Err() == nil && errors.Is(askCtx.Err(), context.DeadlineExceeded)
	committed := (cfg.Role == RoleConversationRanker && len(matches) > 0) ||
		(cfg.Role == RolePermissionAdvisor && proposal != nil)
	finalText := conversation.ScrubText(text, exactSecrets)
	if runErr != nil && timedOut && committed {
		finalText = conversation.ScrubText(cmp.Or(strings.TrimSpace(text), strings.TrimSpace(s.Live().Text)), exactSecrets)
		runErr = nil
	}

	s.mu.Lock()
	s.lastDiag = diag
	if runErr == nil {
		s.appendHistoryLocked(DialogueTurn{
			User:      conversation.ScrubText(prompt, exactSecrets),
			Assistant: finalText,
		})
	}
	s.mu.Unlock()

	if runErr != nil {
		return AskResult{Diag: diag}, runErr
	}
	return AskResult{
		Text:            finalText,
		Proposal:        proposal,
		Validated:       validated,
		OutOfScopeNotes: outOfScope,
		Matches:         matches,
		Diag:            diag,
	}, nil
}

func runOneShotCLI(ctx context.Context, cmd *exec.Cmd, applyRes *sandbox.ApplyResult, srv *mcpSocketServer, onText func(string)) (string, int, error) {
	cmd.Stdin = nil
	var stdout bytes.Buffer
	bufW := &limitedBufWriter{buf: &stdout, remaining: 512 * 1024}
	if onText != nil {
		cmd.Stdout = &liveJSONLWriter{dst: bufW, onText: onText}
	} else {
		cmd.Stdout = bufW
	}

	if err := cmd.Start(); err != nil {
		_ = applyRes.Close()
		return "", -1, err
	}
	_ = applyRes.Close()
	srv.Start(cmd.Process.Pid)

	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(waitDone)
	}()

	select {
	case <-waitDone:
	case <-ctx.Done():
		reapProcessGroup(cmd.Process.Pid, waitDone)
		return "", exitCodeFromErr(waitErr), ctx.Err()
	}

	// Ensure any lingering grandchildren in the process group are reaped.
	reapProcessGroup(cmd.Process.Pid, waitDone)

	text, jsonlErr := parseAssistantOutputWithErr(stdout.Bytes())
	if waitErr != nil {
		return text, exitCodeFromErr(waitErr), waitErr
	}
	if jsonlErr != nil && text == "" {
		return "", 0, jsonlErr
	}
	return text, 0, nil
}

// runSingleTurnACP runs a locked-down single-turn ACP JSON-RPC session for
// default-profile `agy acp`. It refuses fs/write_text_file, terminal/*, and
// out-of-workspace fs/read_text_file, and approves session/request_permission
// strictly for aide MCP tools and in-workspace read-only calls.
func runSingleTurnACP(
	ctx context.Context,
	cmd *exec.Cmd,
	applyRes *sandbox.ApplyResult,
	srv *mcpSocketServer,
	cfg SessionConfig,
	sockPath, bridgeToken, prompt string,
	onProgress func(string),
	onText func(string),
) (string, int, error) {
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		_ = applyRes.Close()
		return "", -1, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		_ = applyRes.Close()
		return "", -1, err
	}

	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		_ = applyRes.Close()
		return "", -1, err
	}
	_ = applyRes.Close()
	srv.Start(cmd.Process.Pid)

	waitDone := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(waitDone)
	}()
	reapDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = stdoutPipe.Close()
			reapProcessGroup(cmd.Process.Pid, waitDone)
		case <-reapDone:
		}
	}()
	defer func() {
		close(reapDone)
		_ = stdinPipe.Close()
		reapProcessGroup(cmd.Process.Pid, waitDone)
	}()

	br := bufio.NewReaderSize(stdoutPipe, 64*1024)
	sendJSON := func(v any) error {
		b, merr := json.Marshal(v)
		if merr != nil {
			return merr
		}
		b = append(b, '\n')
		_, werr := stdinPipe.Write(b)
		return werr
	}

	// 1. initialize (disable client-side fs and terminal so agy reads workspace
	// files strictly through its own OS-sandboxed process).
	if err := sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": 1,
			"clientCapabilities": map[string]any{
				"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
				"terminal": false,
			},
			"clientInfo": map[string]any{"name": "aide", "version": "1.0.0"},
		},
	}); err != nil {
		return "", -1, err
	}

	aideBin := cfg.AideBinary
	if aideBin == "" {
		aideBin, _ = os.Executable()
	}
	if aideBin == "" {
		aideBin = "aide"
	}
	acpCWD := cfg.ProjectRoot
	if cfg.Role == RoleConversationRanker || acpCWD == "" {
		acpCWD = filepath.Dir(sockPath)
	}

	var sessionID string
	var chunks strings.Builder
	stage := 1 // 1=wait init, 2=wait session/new, 3=wait session/prompt

	for {
		select {
		case <-ctx.Done():
			return chunks.String(), -1, ctx.Err()
		default:
		}
		line, rerr := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
				Error  *rpcError       `json:"error"`
			}
			if json.Unmarshal(trimmed, &msg) == nil {
				// Handle server -> client callback requests with strict lockdown.
				if msg.Method != "" && len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null")) {
					handleACPCallback(sendJSON, msg.ID, msg.Method, msg.Params, cfg)
					continue
				}
				// Capture streaming text updates.
				if msg.Method == "session/update" {
					if txt := extractACPUpdateText(msg.Params); txt != "" {
						chunks.WriteString(txt)
						if onText != nil {
							onText(txt)
						}
						if onProgress != nil && stage == 3 && strings.TrimSpace(chunks.String()) != "" {
							onProgress("streaming response...")
						}
					}
					continue
				}
				// Handle responses to our 3 sequential requests (id=1, 2, 3).
				if msg.Error != nil && len(msg.ID) > 0 {
					return chunks.String(), -1, fmt.Errorf("acp error %d: %s", msg.Error.Code, msg.Error.Message)
				}
				switch stage {
				case 1:
					if bytes.Equal(msg.ID, []byte("1")) {
						stage = 2
						if err := sendJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      2,
							"method":  "session/new",
							"params": map[string]any{
								"cwd": acpCWD,
								"mcpServers": []map[string]any{
									{
										"name":    "aide",
										"command": aideBin,
										"args":    []string{"__mcp-bridge", "--socket", sockPath},
										"env":     []map[string]string{{"name": BridgeTokenEnvKey, "value": bridgeToken}},
									},
								},
							},
						}); err != nil {
							return chunks.String(), -1, err
						}
					}
				case 2:
					if bytes.Equal(msg.ID, []byte("2")) {
						var nr struct {
							SessionID string `json:"sessionId"`
						}
						_ = json.Unmarshal(msg.Result, &nr)
						sessionID = nr.SessionID
						stage = 3
						if err := sendJSON(map[string]any{
							"jsonrpc": "2.0",
							"id":      3,
							"method":  "session/prompt",
							"params": map[string]any{
								"sessionId": sessionID,
								"prompt":    []map[string]any{{"type": "text", "text": prompt}},
							},
						}); err != nil {
							return chunks.String(), -1, err
						}
					}
				case 3:
					if bytes.Equal(msg.ID, []byte("3")) {
						return strings.TrimSpace(chunks.String()), 0, nil
					}
				}
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) && stage == 3 {
				return strings.TrimSpace(chunks.String()), 0, nil
			}
			_ = stdinPipe.Close()
			reapProcessGroup(cmd.Process.Pid, waitDone)
			if ctx.Err() != nil {
				return strings.TrimSpace(chunks.String()), exitCodeFromErr(waitErr), ctx.Err()
			}
			return strings.TrimSpace(chunks.String()), exitCodeFromErr(waitErr), rerr
		}
	}
}

func handleACPCallback(send func(any) error, id json.RawMessage, method string, params json.RawMessage, cfg SessionConfig) {
	switch method {
	case "fs/read_text_file", "fs/write_text_file", "terminal/create", "terminal/output", "terminal/release", "terminal/wait_for_exit", "terminal/kill":
		_ = send(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32601, Message: "method not allowed in read-only query"},
		})
	case "session/request_permission":
		var p struct {
			ToolCall struct {
				Title string `json:"title"`
				Kind  string `json:"kind"`
			} `json:"toolCall"`
			Options []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
			} `json:"options"`
		}
		_ = json.Unmarshal(params, &p)
		allow := isAllowedACPPermission(cfg.Role, p.ToolCall.Title, p.ToolCall.Kind)
		chosen := ""
		for _, opt := range p.Options {
			if allow && strings.HasPrefix(opt.Kind, "allow") {
				chosen = opt.OptionID
				break
			}
			if !allow && strings.HasPrefix(opt.Kind, "reject") {
				chosen = opt.OptionID
				break
			}
		}
		if chosen == "" {
			_ = send(rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}})
			return
		}
		_ = send(rpcResponse{JSONRPC: "2.0", ID: id, Result: map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": chosen}}})
	default:
		_ = send(rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32601, Message: "method not found"},
		})
	}
}

func isAllowedACPPermission(role Role, title, kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	switch k {
	case "edit", "delete", "move", "execute", "fetch":
		return false
	}
	if role == RolePermissionAdvisor && k == "read" {
		return true
	}
	t := strings.ToLower(strings.TrimSpace(title))
	var allowedTools []string
	switch role {
	case RolePermissionAdvisor:
		allowedTools = []string{"get_aide_posture", "propose_sandbox_permissions"}
	case RoleConversationRanker:
		allowedTools = []string{"search_conversations", "get_conversation_turns", "select_conversations"}
	}
	for _, name := range allowedTools {
		if t == name || t == "aide:"+name || t == "mcp__aide__"+name {
			return true
		}
	}
	return false
}

func extractACPUpdateText(params json.RawMessage) string {
	var p struct {
		Update struct {
			SessionUpdate string `json:"sessionUpdate"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	if p.Update.SessionUpdate == "agent_message_chunk" && p.Update.Content.Type == "text" {
		return p.Update.Content.Text
	}
	return ""
}

// BuildCLIArgs returns the empirically verified per-Ask() headless CLI arguments
// for each eligible harness and role.
func BuildCLIArgs(role Role, harnessName, scratchDir, prompt string, noSandbox bool) []string {
	switch harnessName {
	case "claude":
		tools := ""
		allowed := "mcp__aide__search_conversations,mcp__aide__get_conversation_turns,mcp__aide__select_conversations"
		if role == RolePermissionAdvisor {
			tools = "Read,Glob,Grep"
			allowed = "Read,Glob,Grep,mcp__aide__get_aide_posture,mcp__aide__propose_sandbox_permissions"
		}
		return []string{
			"-p",
			"--restricted",
			"--disable-slash-commands",
			"--no-session-persistence",
			"--strict-mcp-config",
			"--mcp-config", filepath.Join(scratchDir, "mcp.json"),
			"--tools", tools,
			"--allowedTools", allowed,
			"--output-format", "json",
			prompt,
		}
	case "codex":
		args := []string{
			"exec",
			"--ephemeral",
			"--skip-git-repo-check",
			"--ignore-rules",
			"--json",
			"-c", `approval_policy="never"`,
		}
		if noSandbox {
			args = append(args, "--sandbox", "read-only")
		}
		if role == RoleConversationRanker {
			args = append(args, "-c", "features.shell_tool=false")
		}
		return append(args, prompt)
	case "omp":
		tools := ""
		if role == RolePermissionAdvisor {
			tools = "read,grep,glob"
		}
		return []string{
			"-p",
			"--mode=json",
			"--auto-approve",
			"--no-session",
			"--no-extensions",
			"--no-skills",
			"--no-rules",
			"--no-context-files",
			"--no-lsp",
			"--only-mcp=aide",
			"--tools=" + tools,
			prompt,
		}
	case "opencode":
		return []string{
			"run",
			"--standalone",
			"--auto",
			"--format", "json",
			prompt,
		}
	case "pi":
		tools := "mcp__aide__*"
		if role == RolePermissionAdvisor {
			tools = "read,grep,find,ls"
		}
		// Omit --no-extensions: Pi 1.10+ disables its built-in MCP client under
		// --no-extensions, while <scratch>/pi-agent has zero user extensions.
		return []string{
			"-p",
			"--mode", "json",
			"--no-session",
			"--no-skills",
			"--no-prompt-templates",
			"--tools", tools,
			prompt,
		}
	case "agy":
		return []string{
			"acp",
			"--gemini-dir", filepath.Join(scratchDir, "gemini"),
			"--dangerously-skip-permissions",
			"--include-default-customizations=false",
			"--cli_log_file", filepath.Join(scratchDir, "acp.log"),
		}
	default:
		return []string{prompt}
	}
}

func (s *Session) appendHistoryLocked(turn DialogueTurn) {
	s.history = append(s.history, turn)
	for len(s.history) > MaxDialogueTurns {
		s.history = s.history[1:]
	}
	for totalDialogueBytes(s.history) > MaxDialogueBytes && len(s.history) > 1 {
		s.history = s.history[1:]
	}
}

func totalDialogueBytes(turns []DialogueTurn) int {
	n := 0
	for _, t := range turns {
		n += len(t.User) + len(t.Assistant)
	}
	return n
}

const (
	rankerPreInjectTopCandidates = 15
	rankerPreInjectCatalogCap    = 50
	maxRankerCandidatesBytes     = 48 * 1024
)

func buildPromptEnvelope(role Role, history []DialogueTurn, prompt string) string {
	var b strings.Builder
	switch role {
	case RolePermissionAdvisor:
		b.WriteString("You are the aide sandbox configuration advisor. Call get_aide_posture first, inspect read-only workspace files if needed, and call propose_sandbox_permissions with minimal grants.\n" +
			"- Propose specific readable/writable/deny paths, allow_ports, env_allow, network_mode, or unguard whenever no built-in capability fits.\n" +
			"- When the user wants a reusable tool/CLI definition, propose both new_capabilities (unused name, paths/env_allow) and attach it in capabilities.\n" +
			"- In aide config, you may also propose active-profile match_rules or default_agent when asked.\n" +
			"- Ask a brief clarifying question instead of guessing when path scope is ambiguous.\n")
	case RoleConversationRanker:
		b.WriteString("You are the aide conversation search assistant. Be fast and concise:\n" +
			"- Pre-filtered candidate conversations from the active profile are included below. If the answer is clear from these candidates, call select_conversations IMMEDIATELY on Turn 1 without calling search_conversations! Only call search_conversations or get_conversation_turns if you need deeper turns.\n" +
			"- Call get_conversation_turns ONLY when snippets are genuinely ambiguous (at most 1-2 sessions).\n" +
			"- Call select_conversations as soon as you identify the matches (each reason <= 12 words), then reply in 1-2 short sentences.\n")
	}
	if len(history) > 0 {
		b.WriteString("\nPrior conversation:\n")
		for _, t := range history {
			b.WriteString("User: ")
			b.WriteString(t.User)
			b.WriteString("\nAssistant: ")
			b.WriteString(t.Assistant)
			b.WriteString("\n")
		}
	}
	b.WriteString("\nUser request:\n")
	b.WriteString(prompt)
	return b.String()
}

func buildRankerPromptEnvelope(cfg SessionConfig, history []DialogueTurn, prompt string, exactSecrets []string) string {
	if cfg.Role != RoleConversationRanker {
		return buildPromptEnvelope(cfg.Role, history, prompt)
	}
	var b strings.Builder
	b.WriteString("You are the aide conversation search assistant. Be fast and concise:\n" +
		"- Pre-filtered candidate conversations from the active profile are included below. If the answer is clear from these candidates, call select_conversations IMMEDIATELY on Turn 1 without calling search_conversations! Only call search_conversations or get_conversation_turns if you need deeper turns.\n" +
		"- Call get_conversation_turns ONLY when snippets are genuinely ambiguous (at most 1-2 sessions).\n" +
		"- Call select_conversations as soon as you identify the matches (each reason <= 12 words), then reply in 1-2 short sentences.\n")

	if len(cfg.Sessions) > 0 {
		scored := conversation.Score(cfg.Sessions, prompt)
		topCount := min(rankerPreInjectTopCandidates, len(scored))
		seen := make(map[string]bool, topCount)
		var candBuf strings.Builder

		if topCount > 0 {
			candBuf.WriteString("\nPre-filtered top candidate conversations:\n")
			for i := range topCount {
				sc := scored[i]
				key := sc.Session.Harness + "\x00" + sc.Session.SessionID
				seen[key] = true
				hit := formatSearchHit(sc, exactSecrets)
				raw, err := json.Marshal(hit)
				if err != nil {
					continue
				}
				if candBuf.Len()+len(raw)+2 > maxRankerCandidatesBytes {
					break
				}
				candBuf.Write(raw)
				candBuf.WriteByte('\n')
			}
		}

		catalogCount := 0
		wroteCatalogHeader := false
		for _, s := range cfg.Sessions {
			if catalogCount >= rankerPreInjectCatalogCap {
				break
			}
			key := s.Harness + "\x00" + s.SessionID
			if seen[key] {
				continue
			}
			date := "unknown"
			if !s.UpdatedAt.IsZero() {
				date = s.UpdatedAt.UTC().Format("2006-01-02")
			}
			line := fmt.Sprintf("- [%s | %s | %s | %s] %s\n",
				conversation.SanitizeControlChars(conversation.ScrubText(s.Harness, exactSecrets)),
				conversation.SanitizeControlChars(conversation.ScrubText(s.SessionID, exactSecrets)),
				conversation.SanitizeControlChars(conversation.ScrubText(s.Workspace, exactSecrets)),
				date,
				conversation.SanitizeTitle(conversation.ScrubText(s.Title, exactSecrets)),
			)
			if candBuf.Len()+len(line)+64 > maxRankerCandidatesBytes {
				break
			}
			if !wroteCatalogHeader {
				candBuf.WriteString("\nOther active-profile conversations:\n")
				wroteCatalogHeader = true
			}
			candBuf.WriteString(line)
			catalogCount++
		}

		b.WriteString(candBuf.String())
	}

	if len(history) > 0 {
		b.WriteString("\nPrior conversation:\n")
		for _, t := range history {
			b.WriteString("User: ")
			b.WriteString(conversation.ScrubText(t.User, exactSecrets))
			b.WriteString("\nAssistant: ")
			b.WriteString(conversation.ScrubText(t.Assistant, exactSecrets))
			b.WriteString("\n")
		}
	}
	b.WriteString("\nUser request:\n")
	b.WriteString(prompt)
	return b.String()
}

func parseAssistantOutput(raw []byte) string {
	text, _ := parseAssistantOutputWithErr(raw)
	return text
}

func parseAssistantOutputWithErr(raw []byte) (string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "", nil
	}
	// Single JSON object (e.g. claude --output-format json).
	var single struct {
		Result  string `json:"result"`
		Content string `json:"content"`
	}
	if json.Unmarshal(trimmed, &single) == nil {
		if s := strings.TrimSpace(cmp.Or(single.Result, single.Content)); s != "" {
			return s, nil
		}
	}
	// JSONL stream (codex/pi/omp/opencode).
	var lastText string
	var lastErrMsg string
	sc := bufio.NewScanner(bytes.NewReader(trimmed))
	sc.Buffer(make([]byte, 0, 8*1024), 512*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var ev struct {
			Type    string `json:"type"`
			Result  string `json:"result"`
			Text    string `json:"text"`
			Part    struct{ Text string `json:"text"` } `json:"part"`
			Item    struct{ Text string `json:"text"` } `json:"item"`
			Message struct {
				Role         string          `json:"role"`
				Content      json.RawMessage `json:"content"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
			} `json:"message"`
			Messages []struct {
				Role         string          `json:"role"`
				Content      json.RawMessage `json:"content"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
			} `json:"messages"`
		}
		if json.Unmarshal(line, &ev) == nil {
			var msgText string
			if ev.Message.Role == "" || ev.Message.Role == "assistant" {
				msgText = extractMessageContentText(ev.Message.Content)
			}
			if s := strings.TrimSpace(cmp.Or(ev.Result, ev.Text, ev.Part.Text, ev.Item.Text, msgText)); s != "" {
				lastText = s
			}
			if ev.Message.StopReason == "error" && strings.TrimSpace(ev.Message.ErrorMessage) != "" {
				lastErrMsg = strings.TrimSpace(ev.Message.ErrorMessage)
			}
			for _, m := range ev.Messages {
				if m.Role == "assistant" {
					if mt := extractMessageContentText(m.Content); mt != "" {
						lastText = mt
					}
					if m.StopReason == "error" && strings.TrimSpace(m.ErrorMessage) != "" {
						lastErrMsg = strings.TrimSpace(m.ErrorMessage)
					}
				}
			}
		}
	}
	if lastText != "" {
		return lastText, nil
	}
	if lastErrMsg != "" {
		return "", errors.New(lastErrMsg)
	}
	return string(trimmed), nil
}

func extractMessageContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	var asStr string
	if json.Unmarshal(trimmed, &asStr) == nil {
		return strings.TrimSpace(asStr)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(trimmed, &blocks) == nil {
		var parts []string
		for _, b := range blocks {
			if (b.Type == "" || b.Type == "text") && strings.TrimSpace(b.Text) != "" {
				parts = append(parts, strings.TrimSpace(b.Text))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func createAskScratchDir(baseDir string) (string, error) {
	if baseDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		baseDir = filepath.Join(home, ".local", "run", "aide")
	}
	if err := os.MkdirAll(baseDir, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(baseDir)
	if err != nil {
		return "", err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("agentquery: refusing symlink or non-directory scratch base %s", baseDir)
	}
	if err := os.Chmod(baseDir, 0o700); err != nil { // #nosec G302 -- directory requires 0o700 execute bit for traversal
		return "", err
	}
	var rnd [4]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return "", err
	}
	name := fmt.Sprintf("hq-%d-%s", os.Getpid(), hex.EncodeToString(rnd[:]))
	dir := filepath.Join(baseDir, name)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func redactArgv(args []string, exactSecrets []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		out[i] = conversation.ScrubText(a, exactSecrets)
	}
	return out
}

func extractEnvKeys(env []string) []string {
	keys := make([]string, 0, len(env))
	for _, kv := range env {
		if k, _, ok := strings.Cut(kv, "="); ok && k != "" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	return keys
}

func exitCodeFromErr(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return -1
}

type limitedBufWriter struct {
	buf       *bytes.Buffer
	remaining int
}

func (w *limitedBufWriter) Write(p []byte) (int, error) {
	if w.remaining <= 0 {
		return len(p), nil
	}
	if len(p) > w.remaining {
		_, _ = w.buf.Write(p[:w.remaining])
		w.remaining = 0
		return len(p), nil
	}
	n, err := w.buf.Write(p)
	w.remaining -= n
	return n, err
}

type tailBuffer struct {
	mu    sync.Mutex
	limit int
	buf   []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.limit {
		t.buf = t.buf[len(t.buf)-t.limit:]
	}
	t.mu.Unlock()
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	s := string(t.buf)
	t.mu.Unlock()
	return s
}

type liveJSONLWriter struct {
	dst    io.Writer
	onText func(string)
	line   bytes.Buffer
}

func (w *liveJSONLWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if w.onText == nil || len(p) == 0 {
		return n, err
	}
	for _, b := range p {
		if b == '\n' {
			w.flushLine()
			continue
		}
		if w.line.Len() < 128*1024 {
			w.line.WriteByte(b)
		}
	}
	return n, err
}

func (w *liveJSONLWriter) flushLine() {
	raw := bytes.TrimSpace(w.line.Bytes())
	w.line.Reset()
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Delta   string `json:"delta"`
		Text    string `json:"text"`
		Result  string `json:"result"`
		Part    struct{ Text string `json:"text"` } `json:"part"`
		Item    struct{ Text string `json:"text"` } `json:"item"`
		Message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	var msgText string
	if ev.Message.Role == "assistant" {
		msgText = extractMessageContentText(ev.Message.Content)
	}
	if chunk := cmp.Or(ev.Delta, ev.Part.Text, ev.Item.Text, ev.Text, ev.Result, msgText); chunk != "" {
		w.onText(chunk)
	}
}
