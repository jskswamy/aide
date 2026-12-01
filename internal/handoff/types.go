// Package handoff builds secret-scrubbed, symlink-safe conversation handoff
// files when switching between coding-agent harnesses mid-session.
//
// It imports only internal/harness and the Go standard library so it remains
// a small, testable leaf package with no dependency on config, launcher, or
// sessionhost.
package handoff

import "time"

const (
	// MaxFileBytes caps the rendered handoff file size (~40k tokens) so even
	// 128k-context target models ingest turn 1 cleanly and compact natively.
	MaxFileBytes = 160 * 1024

	// MaxInputBytes caps any single source transcript read to bound host memory.
	MaxInputBytes = 32 * 1024 * 1024

	// maxJSONLLineBytes skips pathological single JSONL lines (e.g. giant
	// base64 payloads) without aborting the rest of the transcript.
	maxJSONLLineBytes = 8 * 1024 * 1024

	// MinExactSecretLen is the minimum length of runtime secret values used
	// for exact-substring scrubbing.
	MinExactSecretLen = 8

	// RedactedPlaceholder replaces scrubbed credential values.
	RedactedPlaceholder = "[REDACTED]"

	// HandoffPrefix is the filename prefix created inside $AIDE_RUNTIME_DIR.
	HandoffPrefix = "handoff-"
	// HandoffSuffix is the filename suffix created inside $AIDE_RUNTIME_DIR.
	HandoffSuffix = ".md"
)

// Turn represents one normalized conversation turn extracted from a source
// harness transcript. Raw tool-output blobs are intentionally omitted.
type Turn struct {
	Role      string
	Text      string
	ToolNames []string
}

// Request describes one cross-harness conversation handoff build.
type Request struct {
	SourceHarness   string
	TargetHarness   string
	SourceSessionID string
	RuntimeDir      string
	ProjectRoot     string
	SourceEnv       map[string]string
	SourceArgs      []string
	PrevStarted     time.Time
	VTFallback      string
	PriorBlock      string
	SecretValues    []string
	Now             func() time.Time
	// OpencodeBinary overrides the "opencode" binary name in tests.
	OpencodeBinary string
}

// Result describes a completed handoff build.
type Result struct {
	HandoffFile string
	// PriorBlock holds the already-scrubbed inner <prior_conversation> body
	// so the caller can retain it in host memory for multi-hop switches.
	PriorBlock string
	SourceKind string // "transcript", "vt", "prior", or ""
	TurnCount  int
	Truncated  bool
	Empty      bool
}
