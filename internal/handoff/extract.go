package handoff

import (
	"context"
	"strings"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/conversation"
)

// ValidateSessionID reports whether id is a safe single path-segment session token.
func ValidateSessionID(id string) bool {
	return harness.IsValidSessionToken(id)
}

// extractTurns delegates transcript extraction to pkg/conversation.
// RejectOversized is false for JSONL/SQLite streaming providers (gemini always
// enforces MaxInputBytes unconditionally on whole JSON files).
func extractTurns(ctx context.Context, req Request) ([]Turn, error) {
	h := strings.TrimSpace(req.SourceHarness)
	sid := strings.TrimSpace(req.SourceSessionID)
	if h == "" {
		return nil, nil
	}
	if h == "aider" && sid == "" {
		sid = "aider"
	}
	if sid == "" {
		return nil, nil
	}
	rawTurns, err := conversation.DefaultCatalog().ReadTurns(ctx, h, req.SourceStore, sid, conversation.ReadOptions{
		MaxInputBytes:   MaxInputBytes,
		RejectOversized: false,
		Since:           req.PrevStarted,
		ExactSecrets:    req.SecretValues,
	})
	if err != nil || len(rawTurns) == 0 {
		return nil, err
	}
	out := make([]Turn, len(rawTurns))
	for i, t := range rawTurns {
		out[i] = Turn{
			Role:      t.Role,
			Text:      t.Text,
			ToolNames: t.ToolNames,
		}
	}
	return out, nil
}
