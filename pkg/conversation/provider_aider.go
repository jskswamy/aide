package conversation

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	aiderDefaultHistoryFile = ".aider.chat.history.md"
	aiderHeaderPrefix       = "# aider chat started at "
	aiderSinceTolerance     = 2 * time.Second
)

type aiderProvider struct{}

func (aiderProvider) Name() string { return "aider" }

func (aiderProvider) ReadTurns(ctx context.Context, store Store, _ string, opts ReadOptions) ([]Turn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(store.Roots) == 0 {
		return nil, nil
	}
	maxBytes := opts.MaxInputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}

	rel := strings.TrimSpace(store.HistoryFile)
	if rel == "" {
		rel = aiderDefaultHistoryFile
	}
	cleanRel, err := validateRelPath(rel)
	if err != nil {
		return nil, err
	}
	if isAiderForbiddenEnvFile(filepath.Base(cleanRel)) {
		return nil, fmt.Errorf("conversation: aider history file cannot be an env file")
	}

	root, err := openStoreRoot(store.Roots[0])
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = root.Close() }()

	f, info, err := openRegularInRoot(root, cleanRel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if opts.RejectOversized && info.Size() > maxBytes {
		return nil, fmt.Errorf("conversation: aider history exceeds max input bytes (%d > %d)", info.Size(), maxBytes)
	}
	if info.Size() > maxBytes {
		if _, serr := f.Seek(info.Size()-maxBytes, io.SeekStart); serr != nil {
			return nil, serr
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
	if err != nil {
		return nil, err
	}

	section := sliceAiderHistory(string(data), opts.Since)
	if strings.TrimSpace(section) == "" {
		return nil, nil
	}
	scrubbed := sanitizeTurnText(ScrubText(section, opts.ExactSecrets))
	if scrubbed == "" {
		return nil, nil
	}
	return []Turn{{Role: RoleTranscript, Text: scrubbed}}, nil
}

func isAiderForbiddenEnvFile(base string) bool {
	lower := strings.ToLower(strings.TrimSpace(base))
	return lower == ".env" || strings.HasPrefix(lower, ".env.") || lower == ".envrc"
}

func sliceAiderHistory(raw string, since time.Time) string {
	lines := strings.Split(raw, "\n")
	var headerIdxs []int
	var headerTimes []time.Time
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), aiderHeaderPrefix); ok {
			headerIdxs = append(headerIdxs, i)
			t, _ := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(rest), time.Local)
			headerTimes = append(headerTimes, t)
		}
	}
	// Spec §5.8: headerless files return nil, nil.
	if len(headerIdxs) == 0 {
		return ""
	}
	if since.IsZero() {
		return strings.Join(lines[headerIdxs[len(headerIdxs)-1]:], "\n")
	}
	cutoff := since.Add(-aiderSinceTolerance)
	for i, t := range headerTimes {
		if !t.IsZero() && !t.Before(cutoff) {
			return strings.Join(lines[headerIdxs[i]:], "\n")
		}
	}
	return ""
}
