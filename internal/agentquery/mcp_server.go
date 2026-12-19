package agentquery

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/transcript"
)

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type mcpServerState struct {
	cfg          SessionConfig
	exactSecrets []string
	token        string
	onProgress   func(string)
	onToolEvent  func(name, status string)

	mu              sync.Mutex
	toolCalls       int
	diagCalls       []ToolCallDiag
	lastProposal    *session.SandboxProposal
	lastValidated   *session.ValidatedProposal
	outOfScopeNotes []string
	matches         []ConversationMatch
}

func (st *mcpServerState) BeginTurn(cfg SessionConfig) {
	st.mu.Lock()
	st.cfg = cfg
	st.toolCalls = 0
	st.diagCalls = nil
	st.lastProposal = nil
	st.lastValidated = nil
	st.outOfScopeNotes = nil
	st.matches = nil
	st.mu.Unlock()
}

func (st *mcpServerState) snapshotCfg() (SessionConfig, []string) {
	st.mu.Lock()
	cfg := st.cfg
	secrets := append([]string(nil), st.exactSecrets...)
	st.mu.Unlock()
	return cfg, secrets
}

type mcpSocketServer struct {
	socketPath   string
	listener     net.Listener
	state        *mcpServerState
	parentLookup func(int) (int, error)
	skipPeerPID  bool // test-only hook when testing without a separate child process

	wg     sync.WaitGroup
	ctx    context.Context
	cancel context.CancelFunc
}

func generateBridgeToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func newMCPSocketServer(socketPath, token string, cfg SessionConfig, exactSecrets []string) (*mcpSocketServer, error) {
	if err := sessionctl.ValidateSocketPath(socketPath); err != nil {
		return nil, err
	}
	_ = os.Remove(socketPath)
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("agentquery: listen %s: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = ln.Close()
		_ = os.Remove(socketPath)
		return nil, fmt.Errorf("agentquery: chmod %s: %w", socketPath, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &mcpSocketServer{
		socketPath:   socketPath,
		listener:     ln,
		parentLookup: sessionctl.ParentPID,
		state: &mcpServerState{
			cfg:          cfg,
			exactSecrets: exactSecrets,
			token:        token,
		},
		ctx:    ctx,
		cancel: cancel,
	}, nil
}

// Start begins accepting connections from the spawned helper process tree.
func (s *mcpSocketServer) Start(helperPID int) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := s.listener.Accept()
			if err != nil {
				return
			}
			s.wg.Add(1)
			go func(c net.Conn) {
				defer s.wg.Done()
				defer func() { _ = c.Close() }()
				s.handleConn(c, helperPID)
			}(conn)
		}
	}()
}

func (s *mcpSocketServer) Close() {
	s.cancel()
	_ = s.listener.Close()
	s.wg.Wait()
	_ = os.Remove(s.socketPath)
}

func (s *mcpSocketServer) handleConn(c net.Conn, helperPID int) {
	uc, ok := c.(*net.UnixConn)
	if !ok {
		return
	}
	cred, err := sessionctl.PeerCredFromConn(uc)
	if err != nil || cred.UID != os.Getuid() {
		return
	}
	if !s.skipPeerPID {
		if helperPID <= 0 || cred.PID <= 0 {
			return
		}
		if !sessionctl.IsDescendantOrSelf(cred.PID, helperPID, s.parentLookup) {
			return
		}
	}

	stopClose := context.AfterFunc(s.ctx, func() { _ = c.Close() })
	defer stopClose()

	// Bound each JSON-RPC frame to MaxMCPFrameBytes (4 MiB) so long-lived
	// persistent connections do not hit a connection-wide EOF while a
	// misbehaving helper cannot OOM the host with an unbounded line.
	sc := bufio.NewScanner(c)
	sc.Buffer(make([]byte, 0, 64*1024), MaxMCPFrameBytes)
	if !sc.Scan() {
		return
	}
	authLine := sc.Text()
	gotToken, ok := strings.CutPrefix(strings.TrimRight(authLine, "\r\n"), "AUTH ")
	if !ok || subtle.ConstantTimeCompare([]byte(gotToken), []byte(s.state.token)) != 1 {
		_, _ = io.WriteString(c, "ERR\n")
		return
	}
	if _, err := io.WriteString(c, "OK\n"); err != nil {
		return
	}

	for sc.Scan() {
		select {
		case <-s.ctx.Done():
			return
		default:
		}
		trimmed := bytes.TrimSpace(sc.Bytes())
		if len(trimmed) == 0 {
			continue
		}
		if resp := s.state.handleRPC(s.ctx, trimmed); resp != nil {
			raw, merr := json.Marshal(resp)
			if merr == nil {
				raw = append(raw, '\n')
				if _, werr := c.Write(raw); werr != nil {
					return
				}
			}
		}
	}
}

func (st *mcpServerState) handleRPC(ctx context.Context, raw []byte) *rpcResponse {
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return &rpcResponse{
			JSONRPC: "2.0",
			Error:   &rpcError{Code: -32700, Message: "parse error"},
		}
	}
	// Notifications carry no ID and expect no response.
	if len(bytes.TrimSpace(req.ID)) == 0 || bytes.Equal(bytes.TrimSpace(req.ID), []byte("null")) {
		return nil
	}

	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		ver := cmp.Or(strings.TrimSpace(p.ProtocolVersion), "2025-11-25")
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": ver,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "aide", "version": "1.0.0"},
			},
		}
	case "ping":
		return &rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}
	case "tools/list":
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  map[string]any{"tools": st.toolsForRole()},
		}
	case "tools/call":
		var call struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &call); err != nil {
			return &rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: -32602, Message: "invalid tools/call params"},
			}
		}
		return st.dispatchToolCall(ctx, req.ID, call.Name, call.Arguments)
	default:
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: -32601, Message: "method not found"},
		}
	}
}

func (st *mcpServerState) toolsForRole() []map[string]any {
	cfg, _ := st.snapshotCfg()
	roHint := map[string]any{"readOnlyHint": true}
	switch cfg.Role {
	case RolePermissionAdvisor:
		return []map[string]any{
			{
				"name":        "get_aide_posture",
				"description": "Return the active profile sandbox posture, existing paths/env, match rules, detected project markers, observed EPERMs, and available capabilities/guards/agents.",
				"annotations": roHint,
				"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
			},
			{
				"name":        "propose_sandbox_permissions",
				"description": "Validate and stage a structured sandbox permission, new custom capability, or active-profile config proposal for user review.",
				"annotations": roHint,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"summary": map[string]any{"type": "string"},
						"new_capabilities": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"name":        map[string]any{"type": "string"},
									"description": map[string]any{"type": "string"},
									"readable":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
									"writable":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
									"deny":        map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
									"env_allow":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
								},
								"required": []string{"name"},
							},
						},
						"capabilities": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"readable":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"writable":     map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"deny":         map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"network_mode": map[string]any{"type": "string"},
						"allow_ports":  map[string]any{"type": "array", "items": map[string]any{"type": "integer"}},
						"env_allow":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"unguard":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"match_rules": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"path":        map[string]any{"type": "string"},
									"remote":      map[string]any{"type": "string"},
									"remote_name": map[string]any{"type": "string"},
									"remove":      map[string]any{"type": "boolean"},
								},
							},
						},
						"default_agent":      map[string]any{"type": "string"},
						"out_of_scope_notes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
					},
				},
			},
		}
	case RoleConversationRanker:
		return []map[string]any{
			{
				"name":        "search_conversations",
				"description": "Search the active profile's local conversations by keywords, optional harness, and optional project filter.",
				"annotations": roHint,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"query":          map[string]any{"type": "string"},
						"harness":        map[string]any{"type": "string"},
						"project_filter": map[string]any{"type": "string"},
						"limit":          map[string]any{"type": "integer"},
					},
				},
			},
			{
				"name":        "get_conversation_turns",
				"description": "Read scrubbed prose turns from a specific conversation in the active profile.",
				"annotations": roHint,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"harness":    map[string]any{"type": "string"},
						"session_id": map[string]any{"type": "string"},
						"max_turns":  map[string]any{"type": "integer"},
					},
					"required": []string{"harness", "session_id"},
				},
			},
			{
				"name":        "select_conversations",
				"description": "Record the ranked conversation matches for TUI highlighting.",
				"annotations": roHint,
				"inputSchema": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"matches": map[string]any{
							"type": "array",
							"items": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"harness":    map[string]any{"type": "string"},
									"session_id": map[string]any{"type": "string"},
									"reason":     map[string]any{"type": "string"},
								},
								"required": []string{"harness", "session_id"},
							},
						},
					},
					"required": []string{"matches"},
				},
			},
		}
	default:
		return nil
	}
}

func isCommitToolForRole(role Role, name string) bool {
	switch role {
	case RolePermissionAdvisor:
		return name == "propose_sandbox_permissions"
	case RoleConversationRanker:
		return name == "select_conversations"
	default:
		return false
	}
}

func (st *mcpServerState) dispatchToolCall(ctx context.Context, id json.RawMessage, name string, rawArgs json.RawMessage) *rpcResponse {
	st.mu.Lock()
	readCap := maxReadCallsForRole(st.cfg.Role)
	callLimit := readCap
	if isCommitToolForRole(st.cfg.Role, name) {
		callLimit += MaxCommitCallsGrace
	}
	if st.toolCalls >= callLimit {
		st.diagCalls = append(st.diagCalls, ToolCallDiag{Name: name, Status: "budget_exceeded"})
		st.mu.Unlock()
		return &rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32000, Message: "tool call budget exceeded"},
		}
	}
	st.toolCalls++
	onProgress := st.onProgress
	onToolEvent := st.onToolEvent
	st.mu.Unlock()
	if onProgress != nil {
		onProgress("calling " + name + "...")
	}
	if onToolEvent != nil {
		onToolEvent(name, "running")
	}

	recordStatus := func(status string) {
		st.mu.Lock()
		st.diagCalls = append(st.diagCalls, ToolCallDiag{Name: name, Status: status})
		st.mu.Unlock()
		if onToolEvent != nil {
			if status == "ok" {
				onToolEvent(name, "ok")
			} else {
				onToolEvent(name, "error")
			}
		}
	}

	cfg, exactSecrets := st.snapshotCfg()

	var payload any
	switch cfg.Role {
	case RolePermissionAdvisor:
		switch name {
		case "get_aide_posture":
			payload = cfg.Posture.Trimmed()
		case "propose_sandbox_permissions":
			var req struct {
				session.SandboxProposal
				OutOfScopeNotes []string `json:"out_of_scope_notes,omitempty"`
			}
			if err := json.Unmarshal(rawArgs, &req); err != nil {
				recordStatus("invalid_args")
				return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid proposal arguments"}}
			}
			vp := session.ValidateProposal(req.SandboxProposal, cfg.Scope, cfg.Config, cfg.ProfileName, cfg.PathVars, cfg.ValidateOpts)
			mergedNotes := append([]string(nil), vp.OutOfScopeNotes...)
			for _, note := range req.OutOfScopeNotes {
				if t := strings.TrimSpace(note); t != "" {
					mergedNotes = append(mergedNotes, t)
				}
			}
			st.mu.Lock()
			propCopy := req.SandboxProposal
			vpCopy := vp
			st.lastProposal = &propCopy
			st.lastValidated = &vpCopy
			st.outOfScopeNotes = mergedNotes
			st.mu.Unlock()
			payload = vp
		default:
			recordStatus("forbidden_role")
			return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "tool not available for role"}}
		}

	case RoleConversationRanker:
		switch name {
		case "search_conversations":
			payload = st.handleSearchConversations(rawArgs)
		case "get_conversation_turns":
			p, rpcErr := st.handleGetConversationTurns(ctx, rawArgs)
			if rpcErr != nil {
				recordStatus("error")
				return &rpcResponse{JSONRPC: "2.0", ID: id, Error: rpcErr}
			}
			payload = p
		case "select_conversations":
			var req struct {
				Matches []ConversationMatch `json:"matches"`
			}
			if err := json.Unmarshal(rawArgs, &req); err != nil {
				recordStatus("invalid_args")
				return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32602, Message: "invalid select_conversations arguments"}}
			}
			valid := st.filterKnownMatches(req.Matches)
			st.mu.Lock()
			st.matches = valid
			st.mu.Unlock()
			payload = map[string]any{"recorded": len(valid)}
		default:
			recordStatus("forbidden_role")
			return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "tool not available for role"}}
		}

	default:
		recordStatus("forbidden_role")
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32601, Message: "unknown role"}}
	}

	raw, err := json.Marshal(payload)
	if err != nil {
		recordStatus("marshal_error")
		return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: -32603, Message: "marshal error"}}
	}
	text := transcript.ScrubText(string(raw), exactSecrets)
	if len(text) > MaxMCPResponseBytes {
		text = text[:MaxMCPResponseBytes]
	}
	recordStatus("ok")
	return &rpcResponse{
		JSONRPC: "2.0",
		ID:      id,
		Result: map[string]any{
			"content": []map[string]any{
				{"type": "text", "text": text},
			},
		},
	}
}

const readBudgetNearlyReachedNote = "Read budget nearly reached — call select_conversations next with your ranked matches."

type conversationSearchHit struct {
	Harness          string `json:"harness"`
	SessionID        string `json:"session_id"`
	Workspace        string `json:"workspace"`
	Title            string `json:"title"`
	FirstUserSnippet string `json:"first_user_snippet,omitempty"`
	LastTurnSnippet  string `json:"last_turn_snippet,omitempty"`
	MatchExcerpt     string `json:"match_excerpt,omitempty"`
	UpdatedAt        string `json:"updated_at,omitempty"`
}

func formatSearchHit(sc transcript.ScoredSession, exactSecrets []string) conversationSearchHit {
	s := sc.Entry
	ts := ""
	if !s.UpdatedAt.IsZero() {
		ts = s.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z")
	}
	return conversationSearchHit{
		Harness:          transcript.ScrubText(s.Harness, exactSecrets),
		SessionID:        transcript.ScrubText(s.SessionID, exactSecrets),
		Workspace:        transcript.ScrubText(s.Workspace, exactSecrets),
		Title:            transcript.ScrubText(s.Title, exactSecrets),
		FirstUserSnippet: transcript.ScrubText(s.FirstUserSnippet, exactSecrets),
		LastTurnSnippet:  transcript.ScrubText(s.LastTurnSnippet, exactSecrets),
		MatchExcerpt:     transcript.ScrubText(sc.MatchExcerpt, exactSecrets),
		UpdatedAt:        ts,
	}
}

type conversationSearchResponse struct {
	Matches              []conversationSearchHit `json:"matches"`
	RemainingSearchCalls int                     `json:"remaining_search_calls"`
	Note                 string                  `json:"note,omitempty"`
}

func (st *mcpServerState) handleSearchConversations(rawArgs json.RawMessage) any {
	var args struct {
		Query         string `json:"query"`
		Harness       string `json:"harness"`
		ProjectFilter string `json:"project_filter"`
		Limit         int    `json:"limit"`
	}
	_ = json.Unmarshal(rawArgs, &args)
	limit := args.Limit
	if limit <= 0 || limit > 25 {
		limit = 25
	}

	st.mu.Lock()
	cfg := st.cfg
	exactSecrets := append([]string(nil), st.exactSecrets...)
	readCap := maxReadCallsForRole(cfg.Role)
	remaining := max(readCap-st.toolCalls, 0)
	st.mu.Unlock()

	hFilter := strings.ToLower(strings.TrimSpace(args.Harness))
	pFilter := strings.ToLower(strings.TrimSpace(args.ProjectFilter))
	pool := make([]transcript.SessionEntry, 0, len(cfg.Sessions))
	for _, s := range cfg.Sessions {
		if hFilter != "" && strings.ToLower(s.Harness) != hFilter {
			continue
		}
		if pFilter != "" && !strings.Contains(strings.ToLower(s.Workspace), pFilter) {
			continue
		}
		pool = append(pool, s)
	}

	scored := transcript.ScoreSessions(pool, args.Query)
	if len(scored) > limit {
		scored = scored[:limit]
	}
	hits := make([]conversationSearchHit, len(scored))
	for i, sc := range scored {
		hits[i] = formatSearchHit(sc, exactSecrets)
	}
	var note string
	if remaining <= 1 {
		note = readBudgetNearlyReachedNote
	}
	return conversationSearchResponse{
		Matches:              hits,
		RemainingSearchCalls: remaining,
		Note:                 note,
	}
}

type scrubbedTurn struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type conversationTurnsResponse struct {
	Turns              []scrubbedTurn `json:"turns"`
	RemainingReadCalls int            `json:"remaining_read_calls"`
	Note               string         `json:"note,omitempty"`
}

func (st *mcpServerState) handleGetConversationTurns(ctx context.Context, rawArgs json.RawMessage) (any, *rpcError) {
	var args struct {
		Harness   string `json:"harness"`
		SessionID string `json:"session_id"`
		MaxTurns  int    `json:"max_turns"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, &rpcError{Code: -32602, Message: "invalid arguments"}
	}
	// Only permit reading conversations that belong to the active profile's scanned set.
	st.mu.Lock()
	cfg := st.cfg
	exactSecrets := append([]string(nil), st.exactSecrets...)
	readCap := maxReadCallsForRole(cfg.Role)
	remaining := max(readCap-st.toolCalls, 0)
	st.mu.Unlock()
	allowed := false
	for _, s := range cfg.Sessions {
		if s.Harness == args.Harness && s.SessionID == args.SessionID {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, &rpcError{Code: -32602, Message: "conversation not found in active profile"}
	}
	maxTurns := args.MaxTurns
	if maxTurns <= 0 {
		maxTurns = 12
	}
	if maxTurns > 30 {
		maxTurns = 30
	}
	txEnv := cfg.TranscriptEnv
	if cfg.TranscriptEnvForHarness != nil {
		txEnv = cfg.TranscriptEnvForHarness(args.Harness)
	}
	turns, err := transcript.ExtractTurns(ctx, transcript.ExtractRequest{
		Harness:        args.Harness,
		SessionID:      args.SessionID,
		Env:            txEnv,
		OpencodeBinary: cfg.OpencodeBinary,
	})
	if err != nil {
		return nil, &rpcError{Code: -32603, Message: "failed to read conversation turns"}
	}
	if len(turns) > maxTurns {
		turns = turns[len(turns)-maxTurns:]
	}
	out := make([]scrubbedTurn, 0, len(turns))
	budget := MaxMCPResponseBytes - 1024
	for _, t := range turns {
		clean := transcript.ScrubText(t.Text, exactSecrets)
		if len(clean) > budget && budget > 0 {
			clean = clean[:budget]
		}
		budget -= len(clean)
		out = append(out, scrubbedTurn{Role: t.Role, Text: clean})
		if budget <= 0 {
			break
		}
	}
	var note string
	if remaining <= 1 {
		note = readBudgetNearlyReachedNote
	}
	return conversationTurnsResponse{
		Turns:              out,
		RemainingReadCalls: remaining,
		Note:               note,
	}, nil
}

func (st *mcpServerState) filterKnownMatches(matches []ConversationMatch) []ConversationMatch {
	cfg, exactSecrets := st.snapshotCfg()
	known := make(map[string]bool, len(cfg.Sessions))
	for _, s := range cfg.Sessions {
		known[s.Harness+"\x00"+s.SessionID] = true
	}
	out := make([]ConversationMatch, 0, len(matches))
	for _, m := range matches {
		if !known[m.Harness+"\x00"+m.SessionID] {
			continue
		}
		out = append(out, ConversationMatch{
			Harness:   m.Harness,
			SessionID: m.SessionID,
			Reason:    transcript.SanitizeTitle(transcript.ScrubText(m.Reason, exactSecrets)),
		})
	}
	return out
}

// RunStdioBridge is the entrypoint for hidden `aide __mcp-bridge --socket <path>`.
// It authenticates to the host Unix socket using AIDE_MCP_BRIDGE_TOKEN and
// relays MCP JSON-RPC 2.0 frames between stdio (supporting both newline-delimited
// and Content-Length framing) and the host socket.
func RunStdioBridge(ctx context.Context, socketPath string, stdin io.Reader, stdout io.Writer) error {
	if socketPath == "" {
		return errors.New("mcp-bridge: --socket is required")
	}
	info, err := os.Lstat(socketPath)
	if err != nil {
		return fmt.Errorf("mcp-bridge: stat socket: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		return errors.New("mcp-bridge: target path is not a unix socket")
	}
	token := os.Getenv(BridgeTokenEnvKey)
	if token == "" {
		return errors.New("mcp-bridge: missing " + BridgeTokenEnvKey)
	}

	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return fmt.Errorf("mcp-bridge: dial socket: %w", err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := io.WriteString(conn, "AUTH "+token+"\n"); err != nil {
		return err
	}
	sockReader := bufio.NewReaderSize(conn, 64*1024)
	ack, err := sockReader.ReadString('\n')
	if err != nil || strings.TrimSpace(ack) != "OK" {
		return errors.New("mcp-bridge: authentication rejected")
	}

	var outMu sync.Mutex
	var useContentLength bool
	var framingMu sync.Mutex

	errCh := make(chan error, 2)
	// Socket -> stdout
	go func() {
		for {
			line, rerr := sockReader.ReadBytes('\n')
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				framingMu.Lock()
				cl := useContentLength
				framingMu.Unlock()
				outMu.Lock()
				var werr error
				if cl {
					_, werr = fmt.Fprintf(stdout, "Content-Length: %d\r\n\r\n%s", len(trimmed), trimmed)
				} else {
					_, werr = stdout.Write(append(trimmed, '\n'))
				}
				outMu.Unlock()
				if werr != nil {
					errCh <- werr
					return
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					errCh <- nil
				} else {
					errCh <- rerr
				}
				return
			}
		}
	}()

	// Stdin -> socket (half-close write side on stdin EOF so pending responses drain)
	go func() {
		br := bufio.NewReaderSize(stdin, 64*1024)
		for {
			msg, isCL, rerr := readStdioJSONRPC(br)
			if len(msg) > 0 {
				if isCL {
					framingMu.Lock()
					useContentLength = true
					framingMu.Unlock()
				}
				oneLine := bytes.ReplaceAll(bytes.TrimSpace(msg), []byte{'\n'}, []byte{' '})
				oneLine = append(oneLine, '\n')
				if _, werr := conn.Write(oneLine); werr != nil {
					errCh <- werr
					return
				}
			}
			if rerr != nil {
				if errors.Is(rerr, io.EOF) {
					if uc, ok := conn.(*net.UnixConn); ok {
						_ = uc.CloseWrite()
					}
					return
				}
				errCh <- rerr
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-errCh:
		return err
	}
}

func readStdioJSONRPC(br *bufio.Reader) (payload []byte, isContentLength bool, err error) {
	for {
		line, rerr := br.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if rerr != nil {
				return nil, false, rerr
			}
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
			valStr := strings.TrimSpace(trimmed[len("content-length:"):])
			n, perr := strconv.Atoi(valStr)
			if perr != nil || n < 0 || n > 4*1024*1024 {
				return nil, true, fmt.Errorf("invalid Content-Length %q", valStr)
			}
			// Drain remaining headers until blank line.
			for {
				hline, herr := br.ReadString('\n')
				if herr != nil {
					return nil, true, herr
				}
				if strings.TrimSpace(hline) == "" {
					break
				}
			}
			buf := make([]byte, n)
			if _, rerr := io.ReadFull(br, buf); rerr != nil {
				return nil, true, rerr
			}
			return buf, true, nil
		}
		return []byte(trimmed), false, rerr
	}
}
