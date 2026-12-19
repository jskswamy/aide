package conversation

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	agySummariesDBName     = "conversation_summaries.db"
	agyHistoryFileName     = "history.jsonl"
	agyMaxHistoryFileBytes = 8 << 20
	agySQLBatchSize        = 100
)

var (
	agyCmdWorkingDirRE = regexp.MustCompile(`(?m)^Command Working Directory:\s*(.+?)\s*$`)
	agyActiveWSRE      = regexp.MustCompile(`(?m)^Active Workspaces:\s*\n((?:[ \t]*-\s*.+\n?)+)`)
	agyTimeLayouts     = []string{
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
		time.RFC3339Nano,
		time.RFC3339,
	}
)

type agyProvider struct{}

func (agyProvider) Name() string { return "agy" }

type agyHistoryEntry struct {
	workspace string
	title     string
}

type agySummaryRow struct {
	id            string
	title         string
	workspaceURIs string
	lastModified  time.Time
}

type agyStepKey struct {
	stepIndex int
	recType   string
}

type agyTranscriptRecord struct {
	Type            string   `json:"type"`
	Source          string   `json:"source"`
	Content         string   `json:"content"`
	StepIndex       int      `json:"step_index"`
	TruncatedFields []string `json:"truncated_fields"`
	Workspace       string   `json:"workspace"`
	CWD             string   `json:"cwd"`
	ToolCalls       []struct {
		Name string `json:"name"`
	} `json:"tool_calls"`
}

type agyCandidate struct {
	rootDir   string
	sessionID string
	dbRow     *agySummaryRow
	modTime   time.Time
	hasDB     bool
}

func (agyProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	maxSessions := opts.MaxSessions
	if maxSessions <= 0 {
		maxSessions = DefaultMaxSessions
	}
	maxRaw := opts.MaxRawCandidates
	if maxRaw <= 0 {
		maxRaw = DefaultMaxRawCandidates
	}
	wsFilter := opts.WorkspaceFilter
	if wsFilter == nil {
		wsFilter = defaultWorkspaceFilter
	}

	var res ProviderListResult
	res.Sessions = []Session{}

	var candidates []agyCandidate
	histories := make(map[string]map[string]agyHistoryEntry)

	for _, rootDir := range store.Roots {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		root, err := openStoreRoot(rootDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("agy root %q: %s", rootDir, err.Error()))
			continue
		}

		history := agyLoadHistory(ctx, root, opts.ExactSecrets)
		histories[rootDir] = history

		brainRoot, brainExists := agyOpenBrainRoot(root)
		dbRows, dbTruncated, dbErr := agyQuerySummaries(ctx, rootDir, maxRaw)
		if dbTruncated {
			res.Truncated = true
		}

		if dbErr == nil {
			for i := range dbRows {
				row := &dbRows[i]
				if !IsValidSessionID(row.id) {
					continue
				}
				var modTime time.Time
				if brainExists {
					if info, ierr := agyStatBrainFile(brainRoot, row.id, "transcript.jsonl"); ierr == nil {
						modTime = info.ModTime()
					}
				}
				effTime := row.lastModified
				if effTime.Year() <= 1 {
					effTime = modTime
				}
				row.lastModified = effTime
				candidates = append(candidates, agyCandidate{
					rootDir:   rootDir,
					sessionID: row.id,
					dbRow:     row,
					modTime:   modTime,
					hasDB:     true,
				})
			}
		} else {
			brainEntries := agyListBrainDirs(brainRoot, brainExists)
			hasAnyFallbackData := len(history) > 0 || len(brainEntries) > 0
			if hasAnyFallbackData {
				if errors.Is(dbErr, os.ErrNotExist) {
					res.Warnings = append(res.Warnings, "agy conversation_summaries.db missing; falling back to history.jsonl and brain/")
				} else {
					res.Warnings = append(res.Warnings, fmt.Sprintf("agy conversation_summaries.db unavailable (%s); falling back to history.jsonl and brain/", dbErr.Error()))
				}
			}
			for _, id := range brainEntries {
				info, ierr := agyStatBrainFile(brainRoot, id, "transcript.jsonl")
				if ierr != nil {
					continue
				}
				candidates = append(candidates, agyCandidate{
					rootDir:   rootDir,
					sessionID: id,
					modTime:   info.ModTime(),
					hasDB:     false,
				})
			}
		}

		if brainRoot != nil {
			_ = brainRoot.Close()
		}
		_ = root.Close()
	}

	if len(candidates) == 0 {
		return res, nil
	}

	slices.SortFunc(candidates, func(a, b agyCandidate) int {
		at := a.modTime
		if a.hasDB && a.dbRow != nil && a.dbRow.lastModified.Year() > 1 {
			at = a.dbRow.lastModified
		}
		bt := b.modTime
		if b.hasDB && b.dbRow != nil && b.dbRow.lastModified.Year() > 1 {
			bt = b.dbRow.lastModified
		}
		if c := bt.Compare(at); c != 0 {
			return c
		}
		return cmp.Compare(a.sessionID, b.sessionID)
	})

	if len(candidates) > maxRaw {
		candidates = candidates[:maxRaw]
		res.Truncated = true
	}

	for i, cand := range candidates {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		res.ScannedRecords++

		sess, ok := agyBuildSession(ctx, cand, histories[cand.rootDir], opts.ExactSecrets)
		if !ok {
			continue
		}
		if !wsFilter(sess.Workspace) {
			continue
		}
		if len(res.Sessions) >= maxSessions {
			res.Truncated = true
			break
		}
		res.Sessions = append(res.Sessions, sess)
		if len(res.Sessions) == maxSessions && i+1 < len(candidates) {
			res.Truncated = true
			break
		}
	}

	return res, nil
}

func (agyProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !IsValidSessionID(id) {
		return nil, fmt.Errorf("conversation: invalid session id")
	}
	maxBytes := opts.MaxInputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}

	for _, rootDir := range store.Roots {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		root, err := openStoreRoot(rootDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		brainRoot, brainExists := agyOpenBrainRoot(root)
		if !brainExists {
			_ = root.Close()
			continue
		}
		turns, found, rerr := agyReadTurnsFromBrain(ctx, brainRoot, id, maxBytes, opts)
		_ = brainRoot.Close()
		_ = root.Close()
		if rerr != nil {
			return nil, rerr
		}
		if found {
			return turns, nil
		}
	}
	return nil, nil
}

func agyReadTurnsFromBrain(ctx context.Context, brainRoot *os.Root, id string, maxBytes int64, opts ReadOptions) ([]Turn, bool, error) {
	f, info, err := agyOpenBrainFile(brainRoot, id, "transcript.jsonl")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer func() { _ = f.Close() }()

	if opts.RejectOversized && info.Size() > maxBytes {
		return nil, true, fmt.Errorf("conversation: transcript exceeds max input bytes (%d > %d)", info.Size(), maxBytes)
	}

	if _, err := seekJSONLTail(f, info.Size(), jsonlMaxTailSeek); err != nil {
		return nil, true, err
	}

	type rawTurn struct {
		role      string
		stepIndex int
		recType   string
		content   string
		toolNames []string
		truncated bool
	}
	var retained []rawTurn
	var retainedBytes int64

	_, err = scanJSONLForwardCtx(ctx, f, 0, func(line []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		kind, ok := peekRecordKind(line)
		if !ok || !agyIsConversationalKind(kind) {
			return true
		}
		var rec agyTranscriptRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		trunc := slices.Contains(rec.TruncatedFields, "content")
		switch rec.Type {
		case "CHECKPOINT":
			retained = retained[:0]
			retainedBytes = 0
			retained = append(retained, rawTurn{
				role:      RoleSummary,
				stepIndex: rec.StepIndex,
				recType:   rec.Type,
				content:   rec.Content,
				truncated: trunc,
			})
			retainedBytes += int64(len(rec.Content))
		case "USER_INPUT":
			if rec.Source != "" && rec.Source != "USER_EXPLICIT" {
				return true
			}
			cleaned := sanitizeTurnText(ScrubText(cleanTurnText(rec.Content), opts.ExactSecrets))
			if !trunc && cleaned == "" {
				return true
			}
			retained = append(retained, rawTurn{
				role:      RoleUser,
				stepIndex: rec.StepIndex,
				recType:   rec.Type,
				content:   cleaned,
				truncated: trunc,
			})
			retainedBytes += int64(len(cleaned))
			retained, retainedBytes = trimOldestRaw(retained, retainedBytes, maxBytes, func(rt rawTurn) int64 {
				return int64(len(rt.content))
			})
		case "PLANNER_RESPONSE":
			var tools []string
			for _, tc := range rec.ToolCalls {
				if name := strings.TrimSpace(tc.Name); name != "" && !slices.Contains(tools, name) {
					tools = append(tools, name)
				}
			}
			cleaned := sanitizeTurnText(ScrubText(cleanTurnText(rec.Content), opts.ExactSecrets))
			if !trunc && cleaned == "" && len(tools) == 0 {
				return true
			}
			retained = append(retained, rawTurn{
				role:      RoleAssistant,
				stepIndex: rec.StepIndex,
				recType:   rec.Type,
				content:   cleaned,
				toolNames: tools,
				truncated: trunc,
			})
			retainedBytes += int64(len(cleaned))
			retained, retainedBytes = trimOldestRaw(retained, retainedBytes, maxBytes, func(rt rawTurn) int64 {
				return int64(len(rt.content))
			})
		}
		return true
	})
	if err != nil {
		return nil, true, err
	}
	if ctx.Err() != nil {
		return nil, true, ctx.Err()
	}

	// Collect post-CHECKPOINT truncated content keys and recover from transcript_full.jsonl.
	needed := make(map[agyStepKey]struct{})
	for _, rt := range retained {
		if rt.truncated {
			needed[agyStepKey{stepIndex: rt.stepIndex, recType: rt.recType}] = struct{}{}
		}
	}
	if len(needed) > 0 {
		resolved := agyResolveTruncatedContent(ctx, brainRoot, id, needed)
		for i := range retained {
			if !retained[i].truncated {
				continue
			}
			key := agyStepKey{stepIndex: retained[i].stepIndex, recType: retained[i].recType}
			if full, ok := resolved[key]; ok {
				retained[i].content = full
			}
		}
	}

	// Deferred cleaning, scrubbing, and budget trimming strictly on retained turns.
	turns := make([]Turn, 0, len(retained))
	for _, rt := range retained {
		text := sanitizeTurnText(ScrubText(cleanTurnText(rt.content), opts.ExactSecrets))
		if text == "" && len(rt.toolNames) == 0 {
			continue
		}
		turns = append(turns, Turn{
			Role:      rt.role,
			Text:      text,
			ToolNames: rt.toolNames,
		})
	}
	return jsonlTrimOldestTurns(turns, maxBytes), true, nil
}

func agyResolveTruncatedContent(ctx context.Context, brainRoot *os.Root, id string, needed map[agyStepKey]struct{}) map[agyStepKey]string {
	resolved := make(map[agyStepKey]string, len(needed))
	if len(needed) == 0 {
		return resolved
	}
	f, info, err := agyOpenBrainFile(brainRoot, id, "transcript_full.jsonl")
	if err != nil {
		return resolved
	}
	defer func() { _ = f.Close() }()

	if _, err := seekJSONLTail(f, info.Size(), jsonlMaxTailSeek); err != nil {
		return resolved
	}

	_, _ = scanJSONLForwardCtx(ctx, f, 0, func(line []byte) bool {
		if ctx.Err() != nil || len(resolved) >= len(needed) {
			return false
		}
		kind, ok := peekRecordKind(line)
		if !ok || !agyIsConversationalKind(kind) {
			return true
		}
		var rec agyTranscriptRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		key := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
		if _, want := needed[key]; want {
			resolved[key] = rec.Content
			if len(resolved) >= len(needed) {
				return false
			}
		}
		return true
	})
	return resolved
}

func agyIsConversationalKind(kind []byte) bool {
	switch string(kind) {
	case "USER_INPUT", "PLANNER_RESPONSE", "CHECKPOINT":
		return true
	default:
		return false
	}
}

func agyBuildSession(ctx context.Context, cand agyCandidate, history map[string]agyHistoryEntry, exactSecrets []string) (Session, bool) {
	root, err := openStoreRoot(cand.rootDir)
	if err != nil {
		return Session{}, false
	}
	defer func() { _ = root.Close() }()

	brainRoot, brainExists := agyOpenBrainRoot(root)
	if !brainExists {
		return Session{}, false
	}
	defer func() { _ = brainRoot.Close() }()

	f, info, err := agyOpenBrainFile(brainRoot, cand.sessionID, "transcript.jsonl")
	if err != nil {
		return Session{}, false
	}
	defer func() { _ = f.Close() }()

	meta, stats, ok := agyScanTranscriptMeta(ctx, brainRoot, cand.sessionID, f, info.Size(), exactSecrets)
	if !ok {
		return Session{}, false
	}

	hist := history[cand.sessionID]

	var workspace string
	if cand.hasDB && cand.dbRow != nil {
		workspace = agyPickWorkspaceFromURIs(cand.dbRow.workspaceURIs)
	}
	if workspace == "" {
		workspace = hist.workspace
	}
	if workspace == "" {
		workspace = meta.workspace
	}
	workspace = SanitizePath(workspace)

	var title string
	if cand.hasDB && cand.dbRow != nil && cand.dbRow.title != "" {
		title = SanitizeTitle(ScrubText(cleanTurnText(cand.dbRow.title), exactSecrets))
	}
	if title == "" && hist.title != "" {
		title = hist.title
	}
	if title == "" {
		title = SanitizeTitle(meta.firstPrompt)
	}

	updatedAt := cand.modTime
	if cand.hasDB && cand.dbRow != nil && cand.dbRow.lastModified.Year() > 1 {
		updatedAt = cand.dbRow.lastModified
	}
	if updatedAt.IsZero() {
		updatedAt = info.ModTime()
	}

	sess := Session{
		Harness:          "agy",
		SessionID:        cand.sessionID,
		Workspace:        workspace,
		Title:            title,
		ExplicitTitle:    false, // agy titles are AI/auto-generated, never user-authored renames.
		FirstUserSnippet: meta.firstPrompt,
		LastTurnRole:     meta.lastRole,
		LastTurnSnippet:  meta.lastSnippet,
		SearchBody:       meta.searchBody,
		UpdatedAt:        updatedAt,
	}
	if isExcludedSession(sess, stats) {
		return Session{}, false
	}
	return sess, true
}

type agyTranscriptMeta struct {
	workspace   string
	firstPrompt string
	lastSnippet string
	lastRole    string
	searchBody  string
}

func agyScanTranscriptMeta(ctx context.Context, brainRoot *os.Root, sessionID string, f *os.File, fileSize int64, exactSecrets []string) (agyTranscriptMeta, sessionTurnStats, bool) {
	var meta agyTranscriptMeta
	var stats sessionTurnStats
	var body searchBodyBuilder
	var firstKey, lastKey *agyStepKey
	var firstRawContent, lastRawContent string

	smallFile := fileSize <= jsonlHeadScanBytes
	headCap := searchBodyHeadCap(!smallFile)

	handleLine := func(line []byte, isTail bool) bool {
		kind, ok := peekRecordKind(line)
		if !ok {
			return true
		}
		kstr := string(kind)
		switch kstr {
		case "USER_INPUT", "PLANNER_RESPONSE":
		case "SYSTEM_MESSAGE":
			if meta.workspace != "" {
				return true
			}
		default:
			return true
		}
		var rec agyTranscriptRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if meta.workspace == "" {
			if ws := agyExtractWorkspaceHint(rec); ws != "" {
				meta.workspace = ws
			}
		}
		capRunes := headCap
		if isTail {
			capRunes = MaxSearchBodyRunes
		}
		trunc := slices.Contains(rec.TruncatedFields, "content")

		switch rec.Type {
		case "USER_INPUT":
			if rec.Source != "" && rec.Source != "USER_EXPLICIT" {
				return true
			}
			clean := cleanTurnText(rec.Content)
			if clean == "" {
				return true
			}
			msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes)
			if msg == "" {
				return true
			}
			recordUserTurn(&stats, msg)
			if !isTail && shouldReplaceFirstPrompt(meta.firstPrompt, msg) {
				meta.firstPrompt = msg
				firstRawContent = rec.Content
				if trunc {
					k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
					firstKey = &k
				} else {
					firstKey = nil
				}
			}
			if !isTail || meta.lastSnippet == "" {
				if isTail {
					if meta.lastSnippet == "" || !isTrivialPingMessage(msg) {
						meta.lastSnippet = msg
						meta.lastRole = RoleUser
						lastRawContent = rec.Content
						if trunc {
							k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
							lastKey = &k
						} else {
							lastKey = nil
						}
					}
				} else {
					prev := meta.lastSnippet
					updateLastTurn(&meta.lastSnippet, &meta.lastRole, msg, RoleUser)
					if meta.lastSnippet != prev {
						lastRawContent = rec.Content
						if trunc {
							k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
							lastKey = &k
						} else {
							lastKey = nil
						}
					}
				}
			}
			body.appendTurn(msg, meta.firstPrompt, capRunes)
		case "PLANNER_RESPONSE":
			clean := cleanTurnText(rec.Content)
			if clean == "" {
				return true
			}
			msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes)
			if msg == "" {
				return true
			}
			recordAssistantTurn(&stats, msg)
			if isTail {
				if meta.lastSnippet == "" || !isTrivialPingMessage(msg) {
					meta.lastSnippet = msg
					meta.lastRole = RoleAssistant
					lastRawContent = rec.Content
					if trunc {
						k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
						lastKey = &k
					} else {
						lastKey = nil
					}
				}
			} else {
				prev := meta.lastSnippet
				updateLastTurn(&meta.lastSnippet, &meta.lastRole, msg, RoleAssistant)
				if meta.lastSnippet != prev {
					lastRawContent = rec.Content
					if trunc {
						k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
						lastKey = &k
					} else {
						lastKey = nil
					}
				}
			}
			body.appendTurn(msg, meta.firstPrompt, capRunes)
		}
		return true
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return meta, stats, false
	}
	headEnd, err := scanJSONLForwardCtx(ctx, f, jsonlHeadScanBytes, func(line []byte) bool {
		return handleLine(line, false)
	})
	if err != nil {
		return meta, stats, false
	}

	if !smallFile && headEnd < fileSize {
		// Capture tail turns newest-to-oldest so we retain the true last prose turn.
		var tailLastSnippet, tailLastRole string
		var tailLastKey *agyStepKey
		var tailLastRaw string
		var tailBodyLines []string
		_, err = scanJSONLBackwardCtx(ctx, f, fileSize, headEnd, jsonlTailScanBytes, func(line []byte) bool {
			kind, ok := peekRecordKind(line)
			if !ok {
				return true
			}
			kstr := string(kind)
			if kstr != "USER_INPUT" && kstr != "PLANNER_RESPONSE" {
				return true
			}
			var rec agyTranscriptRecord
			if json.Unmarshal(line, &rec) != nil {
				return true
			}
			if rec.Type == "USER_INPUT" && rec.Source != "" && rec.Source != "USER_EXPLICIT" {
				return true
			}
			clean := cleanTurnText(rec.Content)
			if clean == "" {
				return true
			}
			msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes)
			if msg == "" {
				return true
			}
			role := RoleAssistant
			if rec.Type == "USER_INPUT" {
				role = RoleUser
				recordUserTurn(&stats, msg)
			} else {
				recordAssistantTurn(&stats, msg)
			}
			if tailLastSnippet == "" || (isTrivialPingMessage(tailLastSnippet) && !isTrivialPingMessage(msg)) {
				tailLastSnippet = msg
				tailLastRole = role
				tailLastRaw = rec.Content
				if slices.Contains(rec.TruncatedFields, "content") {
					k := agyStepKey{stepIndex: rec.StepIndex, recType: rec.Type}
					tailLastKey = &k
				} else {
					tailLastKey = nil
				}
			}
			if len(tailBodyLines) < 8 {
				tailBodyLines = append(tailBodyLines, msg)
			}
			return tailLastSnippet == "" || isTrivialPingMessage(tailLastSnippet) || len(tailBodyLines) < 8
		})
		if err != nil {
			return meta, stats, false
		}
		if tailLastSnippet != "" && (meta.lastSnippet == "" || !isTrivialPingMessage(tailLastSnippet)) {
			meta.lastSnippet = tailLastSnippet
			meta.lastRole = tailLastRole
			lastKey = tailLastKey
			lastRawContent = tailLastRaw
		}
		for i := len(tailBodyLines) - 1; i >= 0; i-- {
			body.appendTurn(tailBodyLines[i], meta.firstPrompt, MaxSearchBodyRunes)
		}
	}

	// Recover truncated snippet content from transcript_full.jsonl if needed.
	needed := make(map[agyStepKey]struct{})
	if firstKey != nil {
		needed[*firstKey] = struct{}{}
	}
	if lastKey != nil {
		needed[*lastKey] = struct{}{}
	}
	if len(needed) > 0 {
		resolved := agyResolveTruncatedContent(ctx, brainRoot, sessionID, needed)
		if firstKey != nil {
			if full, ok := resolved[*firstKey]; ok && full != firstRawContent {
				if msg := CleanSnippet(ScrubText(cleanTurnText(full), exactSecrets), MaxSnippetRunes); msg != "" {
					meta.firstPrompt = msg
				}
			}
		}
		if lastKey != nil {
			if full, ok := resolved[*lastKey]; ok && full != lastRawContent {
				if msg := CleanSnippet(ScrubText(cleanTurnText(full), exactSecrets), MaxSnippetRunes); msg != "" {
					meta.lastSnippet = msg
				}
			}
		}
	}

	meta.searchBody = body.string()
	return meta, stats, true
}

func agyQuerySummaries(ctx context.Context, rootDir string, maxRaw int) ([]agySummaryRow, bool, error) {
	if maxRaw <= 0 {
		maxRaw = DefaultMaxRawCandidates
	}
	var rows []agySummaryRow
	var truncated bool
	err := withReadOnlySQLite(ctx, rootDir, agySummariesDBName, func(qctx context.Context, db *sql.DB) error {
		scanRows := func(q string) ([]agySummaryRow, bool, error) {
			sqlRows, qerr := db.QueryContext(qctx, q, maxRaw+1)
			if qerr != nil {
				return nil, false, qerr
			}
			defer func() { _ = sqlRows.Close() }()

			var out []agySummaryRow
			for sqlRows.Next() {
				var id, title, uris, rawTime string
				if serr := sqlRows.Scan(&id, &title, &uris, &rawTime); serr != nil {
					return nil, false, serr
				}
				id = strings.TrimSpace(id)
				if id == "" {
					continue
				}
				out = append(out, agySummaryRow{
					id:            id,
					title:         strings.TrimSpace(title),
					workspaceURIs: uris,
					lastModified:  agyParseTimestamp(rawTime),
				})
			}
			if rerr := sqlRows.Err(); rerr != nil {
				return nil, false, rerr
			}
			trunc := len(out) > maxRaw
			if trunc {
				out = out[:maxRaw]
			}
			return out, trunc, nil
		}

		// Query dated rows newest-first and separately preserve undated / year-one
		// rows so List can apply transcript file-time fallback before sorting.
		const datedQ = `SELECT conversation_id, COALESCE(title, ''), COALESCE(workspace_uris, ''), COALESCE(CAST(last_modified_time AS TEXT), '')
FROM conversation_summaries
WHERE parent_conversation_id = '' AND agent_name = '' AND nesting_depth = 0
  AND last_modified_time IS NOT NULL
  AND TRIM(CAST(last_modified_time AS TEXT)) != ''
  AND CAST(last_modified_time AS TEXT) NOT LIKE '0001-%'
ORDER BY last_modified_time DESC, conversation_id ASC
LIMIT ?`
		datedRows, datedTrunc, qerr := scanRows(datedQ)
		if qerr != nil {
			return qerr
		}

		const undatedQ = `SELECT conversation_id, COALESCE(title, ''), COALESCE(workspace_uris, ''), COALESCE(CAST(last_modified_time AS TEXT), '')
FROM conversation_summaries
WHERE parent_conversation_id = '' AND agent_name = '' AND nesting_depth = 0
  AND (
    last_modified_time IS NULL
    OR TRIM(CAST(last_modified_time AS TEXT)) = ''
    OR CAST(last_modified_time AS TEXT) LIKE '0001-%'
  )
ORDER BY conversation_id ASC
LIMIT ?`
		undatedRows, undatedTrunc, qerr := scanRows(undatedQ)
		if qerr != nil {
			return qerr
		}

		truncated = datedTrunc || undatedTrunc
		rows = make([]agySummaryRow, 0, len(datedRows)+len(undatedRows))
		rows = append(rows, datedRows...)
		rows = append(rows, undatedRows...)

		var needFTSTitle []string
		for _, row := range rows {
			if row.title == "" {
				needFTSTitle = append(needFTSTitle, row.id)
			}
		}

		if len(needFTSTitle) > 0 {
			ftsTitles := agyQueryFTSTitles(qctx, db, needFTSTitle)
			for i := range rows {
				if rows[i].title == "" {
					if ft, ok := ftsTitles[rows[i].id]; ok {
						rows[i].title = ft
					}
				}
			}
		}
		return nil
	})
	return rows, truncated, err
}

func agyQueryFTSTitles(ctx context.Context, db *sql.DB, ids []string) map[string]string {
	out := make(map[string]string, len(ids))
	for start := 0; start < len(ids); start += agySQLBatchSize {
		if ctx.Err() != nil {
			break
		}
		end := min(start+agySQLBatchSize, len(ids))
		batch := ids[start:end]
		placeholders := make([]string, len(batch))
		args := make([]any, len(batch))
		for i, id := range batch {
			placeholders[i] = "?"
			args[i] = id
		}
		// #nosec G202 -- placeholders are strictly static "?" markers
		query := "SELECT conversation_id, COALESCE(title, '') FROM conversations_fts WHERE conversation_id IN (" + strings.Join(placeholders, ",") + ") AND title != ''"
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return out
		}
		for rows.Next() {
			var id, title string
			if rows.Scan(&id, &title) == nil {
				id = strings.TrimSpace(id)
				title = strings.TrimSpace(title)
				if id != "" && title != "" && out[id] == "" {
					out[id] = title
				}
			}
		}
		_ = rows.Close()
	}
	return out
}

func agyLoadHistory(ctx context.Context, root *os.Root, exactSecrets []string) map[string]agyHistoryEntry {
	out := make(map[string]agyHistoryEntry)
	f, _, err := openRegularInRoot(root, agyHistoryFileName)
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()

	_, _ = scanJSONLForwardCtx(ctx, f, agyMaxHistoryFileBytes, func(line []byte) bool {
		var rec struct {
			ConversationID      string `json:"conversationId"`
			ConversationIDSnake string `json:"conversation_id"`
			ID                  string `json:"id"`
			Title               string `json:"title"`
			Workspace           string `json:"workspace"`
			CWD                 string `json:"cwd"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		id := strings.TrimSpace(cmp.Or(rec.ConversationID, rec.ConversationIDSnake, rec.ID))
		if !IsValidSessionID(id) {
			return true
		}
		prev := out[id]
		if ws := SanitizePath(cmp.Or(rec.Workspace, rec.CWD)); ws != "" {
			prev.workspace = ws
		}
		if title := SanitizeTitle(ScrubText(cleanTurnText(rec.Title), exactSecrets)); title != "" {
			prev.title = title
		}
		out[id] = prev
		return true
	})
	return out
}

func agyOpenBrainRoot(dataRoot *os.Root) (*os.Root, bool) {
	info, err := dataRoot.Lstat("brain")
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, false
	}
	br, err := dataRoot.OpenRoot("brain")
	if err != nil {
		return nil, false
	}
	return br, true
}

func agyListBrainDirs(brainRoot *os.Root, exists bool) []string {
	if !exists || brainRoot == nil {
		return nil
	}
	entries, err := fs.ReadDir(brainRoot.FS(), ".")
	if err != nil {
		return nil
	}
	var ids []string
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || !IsValidSessionID(e.Name()) {
			continue
		}
		ids = append(ids, e.Name())
	}
	return ids
}

func agyCheckBrainSegments(brainRoot *os.Root, id string) error {
	for _, seg := range []string{
		id,
		path.Join(id, ".system_generated"),
		path.Join(id, ".system_generated", "logs"),
	} {
		info, err := brainRoot.Lstat(filepath.FromSlash(seg))
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%w: %q", errNonRegularFile, seg)
		}
	}
	return nil
}

func agyStatBrainFile(brainRoot *os.Root, id, fileName string) (os.FileInfo, error) {
	if !IsValidSessionID(id) {
		return nil, errInvalidRelPath
	}
	if err := agyCheckBrainSegments(brainRoot, id); err != nil {
		return nil, err
	}
	rel := filepath.Join(id, ".system_generated", "logs", fileName)
	info, err := brainRoot.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q", errNonRegularFile, rel)
	}
	return info, nil
}

func agyOpenBrainFile(brainRoot *os.Root, id, fileName string) (*os.File, os.FileInfo, error) {
	if !IsValidSessionID(id) {
		return nil, nil, errInvalidRelPath
	}
	if err := agyCheckBrainSegments(brainRoot, id); err != nil {
		return nil, nil, err
	}
	rel := filepath.Join(id, ".system_generated", "logs", fileName)
	return openRegularInRoot(brainRoot, rel)
}

func agyParseTimestamp(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range agyTimeLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func agyPickWorkspaceFromURIs(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var uris []string
	if json.Unmarshal([]byte(s), &uris) != nil {
		return ""
	}
	var first string
	for _, rawURI := range uris {
		u, err := url.Parse(strings.TrimSpace(rawURI))
		if err != nil || u.Scheme != "file" {
			continue
		}
		p := SanitizePath(u.Path)
		if p == "" {
			continue
		}
		if first == "" {
			first = p
		}
		if info, serr := os.Stat(p); serr == nil && info.IsDir() {
			return p
		}
	}
	return first
}

func agyExtractWorkspaceHint(rec agyTranscriptRecord) string {
	if ws := SanitizePath(cmp.Or(rec.Workspace, rec.CWD)); ws != "" {
		return ws
	}
	if rec.Content == "" {
		return ""
	}
	if m := agyCmdWorkingDirRE.FindStringSubmatch(rec.Content); len(m) >= 2 {
		if ws := SanitizePath(m[1]); ws != "" && filepath.IsAbs(ws) {
			return ws
		}
	}
	if m := agyActiveWSRE.FindStringSubmatch(rec.Content); len(m) >= 2 {
		for _, line := range strings.Split(m[1], "\n") {
			trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "-"))
			if ws := SanitizePath(trimmed); ws != "" && filepath.IsAbs(ws) {
				return ws
			}
		}
	}
	return ""
}
