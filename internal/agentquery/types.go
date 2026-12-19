// Package agentquery runs short-lived, OS-sandboxed headless agent queries
// over a host-backed ephemeral Unix-socket MCP server (<scratch>/s).
package agentquery

import (
	"context"
	"os/exec"
	"sync"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/transcript"
)

const (
	// BridgeTokenEnvKey carries the 256-bit per-Ask() authentication token
	// between the host MCP server and `aide __mcp-bridge`.
	BridgeTokenEnvKey = "AIDE_MCP_BRIDGE_TOKEN"

	// MaxToolCallsPerTurn caps read/search MCP tool invocations within a single Ask() turn
	// for RolePermissionAdvisor.
	MaxToolCallsPerTurn = 16

	// MaxRankerReadCalls caps read/search MCP tool invocations (search_conversations,
	// get_conversation_turns) within a single Ask() turn for RoleConversationRanker.
	MaxRankerReadCalls = 5

	// MaxCommitCallsGrace allows terminal commit tools (select_conversations,
	// propose_sandbox_permissions) extra invocations after the role's read budget
	// so a helper that exhausted its search budget can still commit its result.
	MaxCommitCallsGrace = 2

	// MaxMCPResponseBytes caps any single MCP tool response payload (32 KiB).
	MaxMCPResponseBytes = 32 * 1024

	// MaxDialogueTurns caps in-memory multi-turn exchanges replayed across Ask() turns.
	MaxDialogueTurns = 6

	// MaxDialogueBytes caps total in-memory dialogue history bytes (32 KiB).
	MaxDialogueBytes = 32 * 1024

	// DefaultAskTimeout bounds a single headless Ask() turn (cancellable anytime via Esc).
	DefaultAskTimeout = 120 * time.Second

	// DefaultIdleTTL tears down an idle persistent helper after 5 minutes.
	DefaultIdleTTL = 5 * time.Minute

	// MaxWorkerTurns recycles a persistent worker after 20 turns to bound context growth.
	MaxWorkerTurns = 20

	// MaxMCPFrameBytes caps any single JSON-RPC frame on the MCP Unix socket (4 MiB).
	MaxMCPFrameBytes = 4 * 1024 * 1024

	// MaxDiagStderrBytes caps the scrubbed stderr tail captured in HelperDiag.
	MaxDiagStderrBytes = 4 * 1024
)

// WarmState describes the lifecycle state of a persistent helper worker.
type WarmState string

// WarmState lifecycle values for Session.WarmState.
const (
	WarmIdle    WarmState = "idle"
	WarmWarming WarmState = "warming"
	WarmReady   WarmState = "ready"
)

// WarmResult reports the outcome of Session.Warm.
type WarmResult struct {
	State              WarmState
	NeedsAirGapConsent bool
	AirGapTarget       string
}

// Role selects which disjoint MCP toolset and workspace permissions an Ask()
// helper receives.
type Role string

const (
	// RolePermissionAdvisor mounts ProjectRoot read-only and exposes
	// get_aide_posture + propose_sandbox_permissions.
	RolePermissionAdvisor Role = "permission_advisor"

	// RoleConversationRanker mounts no workspace and exposes
	// search_conversations + get_conversation_turns + select_conversations.
	RoleConversationRanker Role = "conversation_ranker"
)

func maxReadCallsForRole(role Role) int {
	if role == RoleConversationRanker {
		return MaxRankerReadCalls
	}
	return MaxToolCallsPerTurn
}

// PostureSnapshot is the secret-free, never_allow-free sandbox posture returned
// by Role A's get_aide_posture MCP tool.
type PostureSnapshot struct {
	Profile           string   `json:"profile"`
	Harness           string   `json:"harness"`
	ProjectRoot       string   `json:"project_root,omitempty"`
	SandboxPreset     string   `json:"sandbox_preset,omitempty"`
	EffectiveCaps     []string `json:"effective_capabilities,omitempty"`
	Readable          []string `json:"readable,omitempty"`
	Writable          []string `json:"writable,omitempty"`
	Deny              []string `json:"deny,omitempty"`
	EnvAllow          []string `json:"env_allow,omitempty"`
	ActiveGuards      []string `json:"active_guards,omitempty"`
	NetworkMode       string   `json:"network_mode,omitempty"`
	AllowPorts        []int    `json:"allow_ports,omitempty"`
	DetectedMarkers   []string `json:"detected_markers,omitempty"`
	ObservedEPERMs    []string `json:"observed_eperms,omitempty"`
	AvailableCaps     []string `json:"available_capabilities,omitempty"`
	UnguardableGuards []string `json:"unguardable_guards,omitempty"`
	MatchRules        []string `json:"match_rules,omitempty"`
	DefaultAgent      string   `json:"default_agent,omitempty"`
	AvailableAgents   []string `json:"available_agents,omitempty"`
}

// Trimmed returns a bounded copy of PostureSnapshot so JSON marshaling stays
// well under MaxMCPResponseBytes without mid-JSON truncation.
func (p PostureSnapshot) Trimmed() PostureSnapshot {
	const maxItems = 40
	const maxStrLen = 256
	trimSlice := func(in []string) []string {
		if len(in) == 0 {
			return nil
		}
		n := min(len(in), maxItems)
		out := make([]string, n)
		for i := range n {
			s := in[i]
			if len(s) > maxStrLen {
				s = s[:maxStrLen]
			}
			out[i] = s
		}
		return out
	}
	out := p
	out.EffectiveCaps = trimSlice(p.EffectiveCaps)
	out.Readable = trimSlice(p.Readable)
	out.Writable = trimSlice(p.Writable)
	out.Deny = trimSlice(p.Deny)
	out.EnvAllow = trimSlice(p.EnvAllow)
	out.ActiveGuards = trimSlice(p.ActiveGuards)
	out.DetectedMarkers = trimSlice(p.DetectedMarkers)
	out.ObservedEPERMs = trimSlice(p.ObservedEPERMs)
	out.AvailableCaps = trimSlice(p.AvailableCaps)
	out.UnguardableGuards = trimSlice(p.UnguardableGuards)
	out.MatchRules = trimSlice(p.MatchRules)
	out.AvailableAgents = trimSlice(p.AvailableAgents)
	if len(p.AllowPorts) > maxItems {
		out.AllowPorts = append([]int(nil), p.AllowPorts[:maxItems]...)
	}
	return out
}

// ConversationMatch is one ranked conversation selected by Role B's
// select_conversations MCP tool.
type ConversationMatch struct {
	Harness   string `json:"harness"`
	SessionID string `json:"session_id"`
	Reason    string `json:"reason"`
}

// ToolCallDiag records one MCP tool invocation in HelperDiag.
type ToolCallDiag struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// HelperDiag holds redacted diagnostic details for the most recent Ask() turn,
// surfaced via the TUI d:details error drawer.
type HelperDiag struct {
	Harness    string         `json:"harness"`
	BinaryPath string         `json:"binary_path"`
	Argv       []string       `json:"argv,omitempty"`
	EnvKeys    []string       `json:"env_keys,omitempty"`
	Duration   time.Duration  `json:"duration"`
	ToolCalls  []ToolCallDiag `json:"tool_calls,omitempty"`
	ExitCode   int            `json:"exit_code"`
	StderrTail string         `json:"stderr_tail,omitempty"`
}

// DialogueTurn stores one scrubbed user/assistant exchange in host memory.
type DialogueTurn struct {
	User      string
	Assistant string
}

// SpawnRequest carries per-Ask() parameters from Session.Ask to ReadOnlySpawner.
type SpawnRequest struct {
	Role           Role
	Harness        string
	ProfileName    string
	ProjectRoot    string
	ScratchDir     string
	SocketPath     string
	BridgeToken    string
	AideBinary     string
	Prompt         string
	AirGapConsented bool
}

// SpawnSpec is the prepared, sandboxed exec.Cmd and cleanup handles returned
// by ReadOnlySpawner.
type SpawnSpec struct {
	Harness      string
	BinaryPath   string
	Cmd          *exec.Cmd
	ApplyRes     sandbox.ApplyResult
	CleanupPaths []string
	// UseACP is true for default-profile `agy acp` single-turn JSON-RPC stdio runs.
	UseACP bool
	// NeedsAirGapConsent is set when effective network.mode == "none" requires
	// explicit user confirmation before spawning the helper.
	NeedsAirGapConsent bool
	AirGapTarget       string
	// ExactSecrets holds live decrypted secret values for dynamic MCP scrubbing.
	ExactSecrets []string
}

// ReadOnlySpawner prepares an OS-sandboxed headless helper command for a single Ask().
type ReadOnlySpawner interface {
	Prepare(ctx context.Context, req SpawnRequest) (*SpawnSpec, error)
}

// SessionConfig configures an in-memory multi-turn agentquery.Session.
type SessionConfig struct {
	Role            Role
	Harness         string
	ProfileName     string
	ProjectRoot     string
	Scope           session.Scope
	Config          *config.Config
	PathVars        session.PathVars
	ValidateOpts    session.ValidateOptions
	Posture         PostureSnapshot
	Sessions                []transcript.SessionEntry
	TranscriptEnv           map[string]string
	TranscriptEnvForHarness func(harness string) map[string]string
	OpencodeBinary          string
	ExactSecrets    []string
	AideBinary      string
	ScratchBaseDir  string
	AskTimeout      time.Duration
	IdleTTL         time.Duration
	Spawner         ReadOnlySpawner
	AirGapConsented bool
}

// AskResult holds the structured output of one Ask() turn.
type AskResult struct {
	Text               string
	Proposal           *session.SandboxProposal
	Validated          *session.ValidatedProposal
	OutOfScopeNotes    []string
	Matches            []ConversationMatch
	NeedsAirGapConsent bool
	AirGapTarget       string
	Diag               *HelperDiag
}

// LiveToolEvent records an in-flight or completed tool call during Ask().
type LiveToolEvent struct {
	Name   string
	Status string // "running", "ok", or "error"
}

// LiveSnapshot captures the real-time streaming state of an active Ask() turn.
type LiveSnapshot struct {
	Stage string
	Text  string
	Tools []LiveToolEvent
}

// Session manages sequential, self-contained or persistent ACP Ask() turns
// with bounded in-memory dialogue history and last-turn diagnostics.
type Session struct {
	cfg        SessionConfig
	mu         sync.Mutex
	inFlight   bool
	warming    bool
	warmDone   chan struct{}
	warmCancel context.CancelFunc
	worker       persistentWorker
	idleTimer    *time.Timer
	idleTimerGen uint64
	progress     string
	liveText         string
	liveExactSecrets []string
	liveTools        []LiveToolEvent
	history    []DialogueTurn
	lastDiag   *HelperDiag
}

// NewSession creates a new agentquery.Session.
func NewSession(cfg SessionConfig) *Session {
	if cfg.AskTimeout <= 0 {
		cfg.AskTimeout = DefaultAskTimeout
	}
	if cfg.IdleTTL <= 0 {
		cfg.IdleTTL = DefaultIdleTTL
	}
	return &Session{cfg: cfg}
}

// Harness returns the bound harness identifier for this session.
func (s *Session) Harness() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg.Harness
}

// WarmState returns the current lifecycle state of the persistent helper worker.
func (s *Session) WarmState() WarmState {
	if s == nil {
		return WarmIdle
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.worker != nil {
		return WarmReady
	}
	if s.warming {
		return WarmWarming
	}
	return WarmIdle
}

// UpdateLiveContext refreshes Config, Scope, Posture, and ValidateOpts used by
// subsequent Ask() turns (including on a live persistent worker).
func (s *Session) UpdateLiveContext(cfg *config.Config, scope session.Scope, posture PostureSnapshot, opts session.ValidateOptions) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if cfg != nil {
		s.cfg.Config = cfg
	}
	if scope != "" {
		s.cfg.Scope = scope
	}
	s.cfg.Posture = posture
	s.cfg.ValidateOpts = opts
	s.mu.Unlock()
}

// LastDiag returns a copy of the most recent turn's redacted diagnostics.
func (s *Session) LastDiag() *HelperDiag {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastDiag == nil {
		return nil
	}
	cp := *s.lastDiag
	return &cp
}

// History returns a copy of the bounded in-memory dialogue turns.
func (s *Session) History() []DialogueTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]DialogueTurn, len(s.history))
	copy(out, s.history)
	return out
}

// SetAirGapConsented updates whether the user has consented to one-shot
// outbound queries under network.mode: none.
func (s *Session) SetAirGapConsented(v bool) {
	s.mu.Lock()
	s.cfg.AirGapConsented = v
	s.mu.Unlock()
}

// SetScope updates the target scope used when validating Role A proposals.
func (s *Session) SetScope(scope session.Scope) {
	s.mu.Lock()
	s.cfg.Scope = scope
	s.mu.Unlock()
}

// SetSessions updates the in-memory profile session list queried by Role B's
// search_conversations and get_conversation_turns MCP tools.
func (s *Session) SetSessions(entries []transcript.SessionEntry) {
	s.mu.Lock()
	cp := make([]transcript.SessionEntry, len(entries))
	copy(cp, entries)
	s.cfg.Sessions = cp
	s.mu.Unlock()
}

// Progress returns the latest human-readable phase description for an in-flight
// Ask() turn (empty when idle).
func (s *Session) Progress() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.progress
}

func (s *Session) setProgress(stage string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.progress = stage
	s.mu.Unlock()
}

// Live returns a point-in-time copy of the streaming stage, assistant text,
// and tool calls for the currently executing Ask() turn.
func (s *Session) Live() LiveSnapshot {
	if s == nil {
		return LiveSnapshot{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tools := make([]LiveToolEvent, len(s.liveTools))
	copy(tools, s.liveTools)
	return LiveSnapshot{
		Stage: s.progress,
		Text:  transcript.ScrubText(s.liveText, s.liveExactSecrets),
		Tools: tools,
	}
}

func (s *Session) appendLiveText(chunk string, exactSecrets []string) {
	if s == nil || chunk == "" {
		return
	}
	s.mu.Lock()
	if len(exactSecrets) > 0 && len(s.liveExactSecrets) == 0 {
		s.liveExactSecrets = append([]string(nil), exactSecrets...)
	}
	if len(s.liveText)+len(chunk) <= MaxDialogueBytes {
		s.liveText += chunk
	}
	s.mu.Unlock()
}

func (s *Session) recordLiveTool(name, status string) {
	if s == nil || name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Update last matching running entry in place if transitioning to ok/error.
	if status != "running" {
		for i := len(s.liveTools) - 1; i >= 0; i-- {
			if s.liveTools[i].Name == name && s.liveTools[i].Status == "running" {
				s.liveTools[i].Status = status
				return
			}
		}
	}
	s.liveTools = append(s.liveTools, LiveToolEvent{Name: name, Status: status})
}
