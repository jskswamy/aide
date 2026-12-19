package handoff

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/transcript"
)

// ValidateSessionID reports whether id is a safe single path-segment session token.
func ValidateSessionID(id string) bool {
	return harness.IsValidSessionToken(id)
}

// openSafeRegular opens relPath strictly confined within rootDir using
// transcript.OpenRegularInRoot and enforces MaxInputBytes.
func openSafeRegular(rootDir, relPath string) (*os.File, os.FileInfo, error) {
	if rootDir == "" || relPath == "" {
		return nil, nil, errors.New("handoff: empty transcript path")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	f, info, err := transcript.OpenRegularInRoot(root, relPath)
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > MaxInputBytes {
		_ = f.Close()
		return nil, nil, fmt.Errorf("handoff: transcript %q exceeds %d bytes", relPath, MaxInputBytes)
	}
	return f, info, nil
}

// extractTurns delegates transcript extraction to internal/transcript.
// For JSONL harnesses, RejectOversized is false so transcripts larger than
// MaxInputBytes stream their trailing window via openJSONLWindow instead of
// failing handoff.
func extractTurns(ctx context.Context, req Request) ([]Turn, error) {
	rawTurns, err := transcript.ExtractTurns(ctx, transcript.ExtractRequest{
		Harness:         req.SourceHarness,
		SessionID:       req.SourceSessionID,
		Env:             req.SourceEnv,
		SourceArgs:      req.SourceArgs,
		ProjectRoot:     req.ProjectRoot,
		PrevStarted:     req.PrevStarted,
		OpencodeBinary:  req.OpencodeBinary,
		MaxInputBytes:   MaxInputBytes,
		RejectOversized: false,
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

func findJSONLBySessionID(ctx context.Context, rootDir, sessionID string) (string, error) {
	return transcript.FindJSONLBySessionID(ctx, rootDir, sessionID)
}

func jsonlHeaderHasSessionID(ctx context.Context, r io.Reader, sessionID string) bool {
	return transcript.JSONLHeaderHasSessionID(ctx, r, sessionID)
}
