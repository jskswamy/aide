package agentquery

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/pkg/conversation"
)

// persistentWorker abstracts a long-lived, OS-sandboxed bidirectional stdio helper
// (currently implemented for ACP / `agy acp`) with a 1:1 MCP Unix socket server.
type persistentWorker interface {
	Prompt(ctx context.Context, promptText string, cfg SessionConfig, onProgress func(string), onText func(string)) (string, int, error)
	BeginTurn(cfg SessionConfig)
	CollectTurnState() (diagCalls []ToolCallDiag, proposal *session.SandboxProposal, validated *session.ValidatedProposal, outOfScope []string, matches []ConversationMatch)
	DiagMeta() (binaryPath string, argv []string, envKeys []string, stderrTail string)
	ExactSecrets() []string
	Turns() int
	PID() int
	Close()
}

type acpPersistentWorker struct {
	cmd          *exec.Cmd
	stdinPipe    io.WriteCloser
	stdoutPipe   io.ReadCloser
	sc           *bufio.Scanner
	waitDone     chan struct{}
	waitErr      error
	srv          *mcpSocketServer
	scratchDir   string
	cleanupPaths []string
	exactSecrets []string
	sessionID    string
	nextReqID    int
	turns        int
	stderrBuf    *tailBuffer
	binaryPath   string
	argv         []string
	envKeys      []string
	closeOnce    sync.Once
}

func (w *acpPersistentWorker) BeginTurn(cfg SessionConfig) {
	w.srv.state.BeginTurn(cfg)
}

func (w *acpPersistentWorker) CollectTurnState() (
	[]ToolCallDiag,
	*session.SandboxProposal,
	*session.ValidatedProposal,
	[]string,
	[]ConversationMatch,
) {
	w.srv.state.mu.Lock()
	defer w.srv.state.mu.Unlock()
	return slices.Clone(w.srv.state.diagCalls),
		w.srv.state.lastProposal,
		w.srv.state.lastValidated,
		slices.Clone(w.srv.state.outOfScopeNotes),
		slices.Clone(w.srv.state.matches)
}

func (w *acpPersistentWorker) DiagMeta() (string, []string, []string, string) {
	return w.binaryPath, w.argv, w.envKeys, w.stderrBuf.String()
}

func (w *acpPersistentWorker) ExactSecrets() []string {
	return w.exactSecrets
}

func (w *acpPersistentWorker) Turns() int {
	return w.turns
}

func (w *acpPersistentWorker) PID() int {
	if w.cmd != nil && w.cmd.Process != nil {
		return w.cmd.Process.Pid
	}
	return 0
}

func (w *acpPersistentWorker) sendJSON(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	_, err = w.stdinPipe.Write(b)
	return err
}

func (w *acpPersistentWorker) Prompt(
	ctx context.Context,
	promptText string,
	cfg SessionConfig,
	onProgress func(string),
	onText func(string),
) (string, int, error) {
	reqID := w.nextReqID
	w.nextReqID++
	reqIDBytes := []byte(strconv.Itoa(reqID))

	if err := w.sendJSON(map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  "session/prompt",
		"params": map[string]any{
			"sessionId": w.sessionID,
			"prompt":    []map[string]any{{"type": "text", "text": promptText}},
		},
	}); err != nil {
		return "", -1, err
	}

	// Unblock ReadBytes immediately if ctx is cancelled (e.g. Esc mid-stream).
	stopCancel := context.AfterFunc(ctx, func() {
		w.Close()
	})
	defer stopCancel()

	var chunks strings.Builder
	const maxChunkBytes = 512 * 1024
	for w.sc.Scan() {
		select {
		case <-ctx.Done():
			return chunks.String(), -1, ctx.Err()
		default:
		}
		trimmed := bytes.TrimSpace(w.sc.Bytes())
		if len(trimmed) > 0 {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
				Error  *rpcError       `json:"error"`
			}
			if json.Unmarshal(trimmed, &msg) == nil {
				if msg.Method != "" && len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null")) {
					handleACPCallback(w.sendJSON, msg.ID, msg.Method, msg.Params, cfg)
					continue
				}
				if msg.Method == "session/update" {
					if txt := extractACPUpdateText(msg.Params); txt != "" {
						if chunks.Len()+len(txt) <= maxChunkBytes {
							chunks.WriteString(txt)
						}
						if onText != nil {
							onText(txt)
						}
						if onProgress != nil && strings.TrimSpace(chunks.String()) != "" {
							onProgress("streaming response...")
						}
					}
					continue
				}
				if msg.Error != nil && len(msg.ID) > 0 {
					return chunks.String(), -1, fmt.Errorf("acp error %d: %s", msg.Error.Code, msg.Error.Message)
				}
				if bytes.Equal(msg.ID, reqIDBytes) {
					w.turns++
					return strings.TrimSpace(chunks.String()), 0, nil
				}
			}
		}
	}
	rerr := w.sc.Err()
	if rerr == nil {
		rerr = io.EOF
	}
	if ctx.Err() != nil {
		return chunks.String(), w.exitCode(), ctx.Err()
	}
	return strings.TrimSpace(chunks.String()), w.exitCode(), rerr
}

func (w *acpPersistentWorker) exitCode() int {
	select {
	case <-w.waitDone:
		return exitCodeFromErr(w.waitErr)
	default:
		return -1
	}
}

func (w *acpPersistentWorker) Close() {
	w.closeOnce.Do(func() {
		if w.stdinPipe != nil {
			_ = w.stdinPipe.Close()
		}
		if w.stdoutPipe != nil {
			_ = w.stdoutPipe.Close()
		}
		if w.cmd != nil && w.cmd.Process != nil {
			reapProcessGroup(w.cmd.Process.Pid, w.waitDone)
		}
		if w.srv != nil {
			w.srv.Close()
		}
		if w.scratchDir != "" {
			_ = os.RemoveAll(w.scratchDir)
		}
		for _, p := range w.cleanupPaths {
			_ = os.RemoveAll(p)
		}
	})
}

func startPersistentACPWorker(
	ctx context.Context,
	cfg SessionConfig,
	onProgress func(string),
	onToolEvent func(name, status string),
) (*acpPersistentWorker, *SpawnSpec, error) {
	scratchDir, err := createAskScratchDir(cfg.ScratchBaseDir)
	if err != nil {
		return nil, nil, err
	}
	cleanupAll := func(spec *SpawnSpec) {
		_ = os.RemoveAll(scratchDir)
		if spec != nil {
			_ = spec.ApplyRes.Close()
			for _, p := range spec.CleanupPaths {
				_ = os.RemoveAll(p)
			}
		}
	}

	sockPath := filepath.Join(scratchDir, "s")
	token, err := generateBridgeToken()
	if err != nil {
		cleanupAll(nil)
		return nil, nil, err
	}

	spec, err := cfg.Spawner.Prepare(ctx, SpawnRequest{
		Role:            cfg.Role,
		Harness:         cfg.Harness,
		ProfileName:     cfg.ProfileName,
		ProjectRoot:     cfg.ProjectRoot,
		ScratchDir:      scratchDir,
		SocketPath:      sockPath,
		BridgeToken:     token,
		AideBinary:      cfg.AideBinary,
		AirGapConsented: cfg.AirGapConsented,
	})
	if err != nil {
		cleanupAll(nil)
		return nil, nil, err
	}
	if spec.NeedsAirGapConsent {
		cleanupAll(spec)
		return nil, spec, nil
	}
	if !spec.UseACP || spec.Cmd == nil {
		cleanupAll(spec)
		return nil, spec, nil
	}

	exactSecrets := slices.Clone(cfg.ExactSecrets)
	exactSecrets = append(exactSecrets, spec.ExactSecrets...)
	exactSecrets = append(exactSecrets, token)

	srv, err := newMCPSocketServer(sockPath, token, cfg, exactSecrets)
	if err != nil {
		cleanupAll(spec)
		return nil, nil, err
	}
	srv.state.onProgress = onProgress
	srv.state.onToolEvent = onToolEvent

	cmd := spec.Cmd
	if len(spec.ApplyRes.ExtraFiles) > 0 {
		cmd.Args = sandbox.RemapArgvFDs(cmd.Args, spec.ApplyRes.ExtraFiles)
		cmd.ExtraFiles = append(cmd.ExtraFiles, spec.ApplyRes.ExtraFiles...)
	}
	configureProcessGroup(cmd)

	stderrBuf := &tailBuffer{limit: MaxDiagStderrBytes}
	cmd.Stderr = stderrBuf

	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		srv.Close()
		cleanupAll(spec)
		return nil, nil, err
	}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdinPipe.Close()
		srv.Close()
		cleanupAll(spec)
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = stdoutPipe.Close()
		srv.Close()
		cleanupAll(spec)
		return nil, nil, err
	}
	_ = spec.ApplyRes.Close()
	srv.Start(cmd.Process.Pid)

	waitDone := make(chan struct{})
	sc := bufio.NewScanner(stdoutPipe)
	sc.Buffer(make([]byte, 0, 64*1024), MaxMCPFrameBytes)
	w := &acpPersistentWorker{
		cmd:          cmd,
		stdinPipe:    stdinPipe,
		stdoutPipe:   stdoutPipe,
		sc:           sc,
		waitDone:     waitDone,
		srv:          srv,
		scratchDir:   scratchDir,
		cleanupPaths: slices.Clone(spec.CleanupPaths),
		exactSecrets: exactSecrets,
		nextReqID:    3,
		stderrBuf:    stderrBuf,
		binaryPath:   cmp.Or(spec.BinaryPath, cmd.Path),
		argv:         redactArgv(cmd.Args, exactSecrets),
		envKeys:      extractEnvKeys(cmd.Env),
	}
	go func() {
		w.waitErr = cmd.Wait()
		close(waitDone)
	}()

	// Complete ACP initialize (id=1) + session/new (id=2) handshake.
	stopCancel := context.AfterFunc(ctx, func() {
		w.Close()
	})
	defer stopCancel()

	if err := w.sendJSON(map[string]any{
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
		w.Close()
		return nil, nil, err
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
		acpCWD = scratchDir
	}

	stage := 1
	for stage < 3 {
		select {
		case <-ctx.Done():
			w.Close()
			return nil, nil, ctx.Err()
		default:
		}
		if !w.sc.Scan() {
			rerr := w.sc.Err()
			if rerr == nil {
				rerr = io.EOF
			}
			w.Close()
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			return nil, nil, rerr
		}
		trimmed := bytes.TrimSpace(w.sc.Bytes())
		if len(trimmed) > 0 {
			var msg struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
				Error  *rpcError       `json:"error"`
			}
			if json.Unmarshal(trimmed, &msg) == nil {
				if msg.Method != "" && len(msg.ID) > 0 && !bytes.Equal(msg.ID, []byte("null")) {
					handleACPCallback(w.sendJSON, msg.ID, msg.Method, msg.Params, cfg)
					continue
				}
				if msg.Error != nil && len(msg.ID) > 0 {
					w.Close()
					return nil, nil, fmt.Errorf("acp error %d: %s", msg.Error.Code, msg.Error.Message)
				}
				switch stage {
				case 1:
					if bytes.Equal(msg.ID, []byte("1")) {
						stage = 2
						if err := w.sendJSON(map[string]any{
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
										"env":     []map[string]string{{"name": BridgeTokenEnvKey, "value": token}},
									},
								},
							},
						}); err != nil {
							w.Close()
							return nil, nil, err
						}
					}
				case 2:
					if bytes.Equal(msg.ID, []byte("2")) {
						var nr struct {
							SessionID string `json:"sessionId"`
						}
						_ = json.Unmarshal(msg.Result, &nr)
						w.sessionID = nr.SessionID
						stage = 3
					}
				}
			}
		}
	}

	return w, spec, nil
}

// Warm pre-warms a persistent Tier 1 (ACP) helper worker in the background
// while the user types. For Tier 2 CLI harnesses, Warm is a fast no-op.
// Under network.mode: none without consent, Warm returns NeedsAirGapConsent
// without spawning any process.
func (s *Session) Warm(ctx context.Context) (WarmResult, error) {
	if s == nil {
		return WarmResult{State: WarmIdle}, nil
	}
	s.mu.Lock()
	if s.worker != nil || s.inFlight {
		state := WarmIdle
		if s.worker != nil {
			state = WarmReady
		}
		s.mu.Unlock()
		return WarmResult{State: state}, nil
	}
	if s.warming {
		ch := s.warmDone
		s.mu.Unlock()
		select {
		case <-ch:
			return WarmResult{State: s.WarmState()}, nil
		case <-ctx.Done():
			return WarmResult{State: s.WarmState()}, ctx.Err()
		}
	}
	cfg := s.cfg
	if cfg.Spawner == nil || cfg.Harness != "agy" {
		s.mu.Unlock()
		return WarmResult{State: WarmIdle}, nil
	}
	if d, ok := harness.Lookup(cfg.Harness); !ok || !d.EligibleForProfile(cfg.ProfileName) {
		s.mu.Unlock()
		return WarmResult{State: WarmIdle}, nil
	}
	warmCtx, cancel := context.WithTimeout(ctx, cfg.AskTimeout)
	doneCh := make(chan struct{})
	s.warming = true
	s.warmDone = doneCh
	s.warmCancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.warming = false
		s.warmCancel = nil
		if s.warmDone == doneCh {
			s.warmDone = nil
		}
		close(doneCh)
		s.mu.Unlock()
	}()

	w, spec, err := startPersistentACPWorker(warmCtx, cfg, s.setProgress, s.recordLiveTool)
	if err != nil {
		return WarmResult{State: WarmIdle}, err
	}
	if spec != nil && spec.NeedsAirGapConsent {
		return WarmResult{
			State:              WarmIdle,
			NeedsAirGapConsent: true,
			AirGapTarget:       spec.AirGapTarget,
		}, nil
	}
	if w == nil {
		return WarmResult{State: WarmIdle}, nil
	}

	s.mu.Lock()
	if warmCtx.Err() != nil {
		s.mu.Unlock()
		w.Close()
		return WarmResult{State: WarmIdle}, warmCtx.Err()
	}
	prev := s.worker
	s.worker = w
	s.resetIdleTimerLocked()
	s.mu.Unlock()
	if prev != nil {
		prev.Close()
	}
	return WarmResult{State: WarmReady}, nil
}

// Close deterministically cancels any in-flight Warm(), reaps any live
// persistent worker process group, closes its 1:1 MCP Unix socket, removes
// <scratch> and spec.CleanupPaths, and clears session-scoped air-gap consent.
func (s *Session) Close() {
	if s == nil {
		return
	}
	s.mu.Lock()
	cancel := s.warmCancel
	doneCh := s.warmDone
	w := s.worker
	s.worker = nil
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.cfg.AirGapConsented = false
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if doneCh != nil {
		<-doneCh
	}
	if w != nil {
		w.Close()
	}
	// Defensive second check in case Warm() stored a worker right before Close().
	s.mu.Lock()
	if s.worker != nil {
		late := s.worker
		s.worker = nil
		s.mu.Unlock()
		late.Close()
		return
	}
	s.mu.Unlock()
}

func (s *Session) resetIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleTimerGen++
	gen := s.idleTimerGen
	ttl := s.cfg.IdleTTL
	if ttl <= 0 {
		return
	}
	s.idleTimer = time.AfterFunc(ttl, func() {
		s.mu.Lock()
		if s.inFlight || s.worker == nil || s.idleTimerGen != gen {
			s.mu.Unlock()
			return
		}
		w := s.worker
		s.worker = nil
		s.idleTimer = nil
		s.mu.Unlock()
		w.Close()
	})
}

func (s *Session) askViaPersistentWorker(
	parentCtx context.Context,
	askCtx context.Context,
	w persistentWorker,
	cfg SessionConfig,
	historySnap []DialogueTurn,
	prompt string,
) (AskResult, bool, error) {
	w.BeginTurn(cfg)
	exactSecrets := w.ExactSecrets()
	promptText := prompt
	if w.Turns() == 0 {
		promptText = buildRankerPromptEnvelope(cfg, historySnap, prompt, exactSecrets)
	}
	start := time.Now()
	s.setProgress("waiting for " + cfg.Harness + "...")
	onText := func(chunk string) {
		s.appendLiveText(chunk, exactSecrets)
	}

	text, exitCode, runErr := w.Prompt(askCtx, promptText, cfg, s.setProgress, onText)
	diagCalls, proposal, validated, outOfScope, matches := w.CollectTurnState()
	binPath, argv, envKeys, stderrTail := w.DiagMeta()
	diag := &HelperDiag{
		Harness:    cfg.Harness,
		BinaryPath: binPath,
		Argv:       argv,
		EnvKeys:    envKeys,
		Duration:   time.Since(start),
		ToolCalls:  diagCalls,
		ExitCode:   exitCode,
		StderrTail: conversation.SanitizeControlChars(conversation.ScrubText(stderrTail, exactSecrets)),
	}

	if runErr != nil {
		// Unconditionally tear down worker on Esc cancel, crash, or timeout so
		// stale stdio chunks can never corrupt Turn N+1.
		liveTextSnap := strings.TrimSpace(s.Live().Text)
		s.mu.Lock()
		if s.worker == w {
			s.worker = nil
			if s.idleTimer != nil {
				s.idleTimer.Stop()
				s.idleTimer = nil
			}
		}
		s.mu.Unlock()
		w.Close()

		// If an in-flight MCP RPC completed while w.Close() drained socket handlers,
		// refresh turn state before deciding timeout recovery.
		if len(matches) == 0 && proposal == nil {
			lateCalls, lateProp, lateVal, lateNotes, lateMatches := w.CollectTurnState()
			if len(lateCalls) > len(diag.ToolCalls) {
				diag.ToolCalls = lateCalls
			}
			if len(lateMatches) > 0 || lateProp != nil {
				proposal = lateProp
				validated = lateVal
				outOfScope = lateNotes
				matches = lateMatches
			}
		}
		s.mu.Lock()
		s.lastDiag = diag
		s.mu.Unlock()

		timedOut := parentCtx.Err() == nil && errors.Is(askCtx.Err(), context.DeadlineExceeded)
		committed := (cfg.Role == RoleConversationRanker && len(matches) > 0) ||
			(cfg.Role == RolePermissionAdvisor && proposal != nil)
		if timedOut && committed {
			finalText := conversation.ScrubText(cmp.Or(strings.TrimSpace(text), liveTextSnap), exactSecrets)
			s.mu.Lock()
			s.appendHistoryLocked(DialogueTurn{
				User:      conversation.ScrubText(prompt, exactSecrets),
				Assistant: finalText,
			})
			s.mu.Unlock()
			return AskResult{
				Text:            finalText,
				Proposal:        proposal,
				Validated:       validated,
				OutOfScopeNotes: outOfScope,
				Matches:         matches,
				Diag:            diag,
			}, false, nil
		}

		if askCtx.Err() != nil {
			return AskResult{Diag: diag}, false, askCtx.Err()
		}
		// Signal caller to retry once via one-shot fallback.
		return AskResult{Diag: diag}, true, runErr
	}

	s.mu.Lock()
	s.lastDiag = diag
	s.appendHistoryLocked(DialogueTurn{
		User:      conversation.ScrubText(prompt, exactSecrets),
		Assistant: conversation.ScrubText(text, exactSecrets),
	})
	if w.Turns() >= MaxWorkerTurns {
		if s.worker == w {
			s.worker = nil
		}
		s.mu.Unlock()
		w.Close()
	} else {
		s.resetIdleTimerLocked()
		s.mu.Unlock()
	}

	return AskResult{
		Text:            conversation.ScrubText(text, exactSecrets),
		Proposal:        proposal,
		Validated:       validated,
		OutOfScopeNotes: outOfScope,
		Matches:         matches,
		Diag:            diag,
	}, false, nil
}

// WorkerPID returns the OS PID of the currently warm persistent worker (0 if none).
// Useful for diagnostics and multi-turn reuse verification.
func (s *Session) WorkerPID() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.worker == nil {
		return 0
	}
	return s.worker.PID()
}
