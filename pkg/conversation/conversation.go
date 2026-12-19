// Package conversation provides pure-Go, read-only, secret-scrubbed discovery,
// transcript reading, metadata enrichment, sanitization, and lexical scoring
// across local coding-assistant conversation stores.
package conversation

import (
	"context"
	"time"
)

const (
	// DefaultMaxSessions caps post-filter accepted sessions returned by List.
	DefaultMaxSessions = 400
	// DefaultMaxRawCandidates caps per-provider raw files or rows scanned before filtering.
	DefaultMaxRawCandidates = 5000
	// DefaultMaxInputBytes caps retained post-compaction prose for ReadTurns.
	DefaultMaxInputBytes = 32 << 20
	// MaxJSONLLineBytes caps the size of a single buffered JSONL line.
	MaxJSONLLineBytes = 16 << 20
	// MaxTitleRunes caps sanitized single-line session titles.
	MaxTitleRunes = 160
	// MaxSnippetRunes caps sanitized single-line user/assistant snippets.
	MaxSnippetRunes = 360
	// MaxSearchBodyRunes caps in-memory middle-turn search excerpts.
	MaxSearchBodyRunes = 1200
	// MaxMatchExcerptRunes caps context excerpts returned for SearchBody matches.
	MaxMatchExcerptRunes = 120
	// MinExactSecretLen is the minimum byte length for literal ExactSecrets redaction.
	MinExactSecretLen = 8
	// RedactedPlaceholder replaces scrubbed credentials and runtime secrets.
	RedactedPlaceholder = "[REDACTED]"

	// RoleUser identifies a user conversational turn.
	RoleUser = "user"
	// RoleAssistant identifies an assistant conversational turn.
	RoleAssistant = "assistant"
	// RoleSummary identifies a compaction summary boundary for handoff.
	RoleSummary = "summary"
	// RoleTranscript identifies a raw markdown section for aider handoff.
	RoleTranscript = "transcript"
)

// Store describes the on-disk directory roots and/or SQLite databases for one
// harness within a single resolved profile scope. Zero ambient env vars are read.
type Store struct {
	// Roots are directory roots owned by this harness for the target profile
	// (e.g. ["~/.claude"], ["~/.pi/agent"], ["~/.omp/agent"], ["~/.codex"],
	// ["~/.gemini/antigravity-cli"], ["~/.gemini"], or [projectRoot] for aider).
	Roots []string
	// DBPaths are explicit SQLite file paths located outside Roots
	// (e.g. ["~/.local/share/opencode/opencode.db"] or ["~/.opencode-firmus/opencode.db"]).
	DBPaths []string
	// HistoryFile is an optional relative history file path inside Roots[0] (used by aider;
	// defaults to ".aider.chat.history.md" when empty).
	HistoryFile string
}

// WorkspaceFilter reports whether a discovered conversation workspace belongs
// to the caller's profile and satisfies continuation safety policies.
// Implementations MUST be safe for concurrent invocation across goroutines.
// Nil accepts any non-empty clean absolute path.
type WorkspaceFilter func(workspace string) bool

// Session is one top-level, user-resumable conversation.
type Session struct {
	Harness          string    `json:"harness"`
	SessionID        string    `json:"session_id"`
	Workspace        string    `json:"workspace"`
	Title            string    `json:"title"`
	ExplicitTitle    bool      `json:"explicit_title,omitempty"` // True strictly for user-authored renames
	FirstUserSnippet string    `json:"first_user_snippet,omitempty"`
	LastTurnRole     string    `json:"last_turn_role,omitempty"` // "user" | "assistant"
	LastTurnSnippet  string    `json:"last_turn_snippet,omitempty"`
	SearchBody       string    `json:"-"` // In-memory middle-turn excerpt for Score() only
	UpdatedAt        time.Time `json:"updated_at"`
}

// SessionMeta holds workspace and title metadata for usage enrichment,
// including non-resumable 1-turn pings, helper queries, or index-only records.
type SessionMeta struct {
	Workspace string
	Title     string
}

// Turn is one chronological exchange or compaction summary extracted by ReadTurns.
type Turn struct {
	Role      string   `json:"role"` // RoleUser | RoleAssistant | RoleSummary | RoleTranscript
	Text      string   `json:"text"`
	ToolNames []string `json:"tool_names,omitempty"`
}

// ProviderListOptions configures a single ListProvider.List invocation.
type ProviderListOptions struct {
	MaxSessions      int // Post-filter accepted session limit (default DefaultMaxSessions)
	MaxRawCandidates int // Raw file/row scan safety cap (default DefaultMaxRawCandidates)
	ExactSecrets     []string
	WorkspaceFilter  WorkspaceFilter
}

// ProviderListResult carries accepted sessions and scan diagnostics from one ListProvider.
type ProviderListResult struct {
	Sessions       []Session
	ScannedRecords int
	Truncated      bool
	Warnings       []string
}

// ReadOptions configures a single Provider.ReadTurns invocation.
type ReadOptions struct {
	MaxInputBytes   int64     // Defaults to DefaultMaxInputBytes when <= 0
	RejectOversized bool      // Rejects files > MaxInputBytes when true; gemini always enforces MaxInputBytes on whole JSON files
	Since           time.Time // Optional session start cutoff (slices append-only aider history with 2s clock tolerance)
	ExactSecrets    []string
}

// MetaOptions configures a bounded LookupMeta enrichment pass (used by aide usage).
type MetaOptions struct {
	MaxFilesScanned int // Remaining file-scan budget (defaults to 2000 when <= 0)
	ExactSecrets    []string
}

// Provider is implemented by all 8 harness adapters.
type Provider interface {
	Name() string
	ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error)
}

// ListProvider is implemented by the 6 listable harness adapters
// (claude, agy, opencode, pi, omp, codex).
type ListProvider interface {
	Provider
	List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error)
}

// MetaProvider is implemented by the 3 usage-enriched harness adapters
// (claude, pi, codex) for ID-targeted metadata lookup without ghost/ping filtering.
type MetaProvider interface {
	Provider
	LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (resolved map[string]SessionMeta, filesScanned int, err error)
}

// ListRequest configures a multi-provider Catalog.List fan-out.
type ListRequest struct {
	Stores           map[string]Store
	Skipped          map[string]string
	MaxSessions      int
	MaxRawCandidates int
	ExactSecrets     []string
	WorkspaceFilter  WorkspaceFilter
}

// ListResult is the deterministic output of Catalog.List.
type ListResult struct {
	Sessions         []Session         `json:"sessions"`
	ScannedProviders int               `json:"scanned_providers"`
	ScannedRecords   int               `json:"scanned_records"`
	Truncated        bool              `json:"truncated,omitempty"`
	SkippedProviders map[string]string `json:"skipped_providers,omitempty"`
	Warnings         map[string]string `json:"warnings,omitempty"`
}

// ScoredSession pairs a matched Session with its relevance score and match excerpt.
type ScoredSession struct {
	Session      Session
	Score        int
	MatchExcerpt string
}
