package conversation

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

const codexSQLBatchSize = 100

type codexProvider struct{}

func (codexProvider) Name() string { return "codex" }

type codexThreadRow struct {
	id               string
	cwd              string
	name             string
	title            string
	firstUserMessage string
	updatedAt        time.Time
	archived         bool
	parentID         string
}

type codexCandidate struct {
	rootDir   string
	relPath   string
	stemID    string
	modTime   time.Time
	threadMap map[string]codexThreadRow
}

type codexJSONLRecord struct {
	Type    string `json:"type"`
	Summary string `json:"summary"`
	Payload struct {
		Type    string          `json:"type"`
		ID      string          `json:"id"`
		CWD     string          `json:"cwd"`
		Role    string          `json:"role"`
		Name    string          `json:"name"`
		Message string          `json:"message"`
		Summary string          `json:"summary"`
		Content json.RawMessage `json:"content"`
	} `json:"payload"`
}

func (codexProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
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
	var candidates []codexCandidate
	warnedRoots := make(map[string]bool, len(store.Roots))

	for _, rootDir := range store.Roots {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		root, err := openStoreRoot(rootDir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("codex root %q: %s", rootDir, err.Error()))
			continue
		}

		// Preload only thread IDs and timestamps (no prompts/titles) so candidates
		// sort by effective UpdatedAt without loading full metadata for rejected rows.
		recentTimes, dbWarn := codexLoadRecentThreadTimes(ctx, root, rootDir, maxRaw)
		if dbWarn != "" && !warnedRoots[rootDir] {
			warnedRoots[rootDir] = true
			res.Warnings = append(res.Warnings, dbWarn)
		}

		sessionsRoot, sok := codexOpenSessionsRoot(root)
		if sok {
			codexWalkSessions(ctx, sessionsRoot, ".", 0, func(relPath, fileName string, info fs.FileInfo) bool {
				stemID := strings.TrimSuffix(fileName, ".jsonl")
				effTime := info.ModTime()
				if updatedAt, ok := codexLookupThreadTime(recentTimes, stemID); ok && updatedAt.After(effTime) {
					effTime = updatedAt
				}
				candidates = append(candidates, codexCandidate{
					rootDir: rootDir,
					relPath: relPath,
					stemID:  stemID,
					modTime: effTime,
				})
				return true
			})
			_ = sessionsRoot.Close()
		}
		_ = root.Close()
	}

	if len(candidates) == 0 {
		return res, nil
	}

	slices.SortFunc(candidates, func(a, b codexCandidate) int {
		if c := b.modTime.Compare(a.modTime); c != 0 {
			return c
		}
		return cmp.Compare(a.stemID, b.stemID)
	})

	if len(candidates) > maxRaw {
		candidates = candidates[:maxRaw]
		res.Truncated = true
	}

	batchSize := min(64, max(maxSessions*2, 8))
	type scannedCand struct {
		cand      codexCandidate
		meta      codexTranscriptMeta
		stats     sessionTurnStats
		sessionID string
	}

	for start := 0; start < len(candidates); start += batchSize {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		end := min(start+batchSize, len(candidates))
		batch := candidates[start:end]

		scanned := make([]scannedCand, 0, len(batch))
		idsByRoot := make(map[string]map[string]struct{})
		for _, cand := range batch {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.ScannedRecords++

			meta, stats, sessionID, ok := codexScanCandidate(ctx, cand, opts.ExactSecrets)
			if !ok {
				continue
			}
			scanned = append(scanned, scannedCand{
				cand:      cand,
				meta:      meta,
				stats:     stats,
				sessionID: sessionID,
			})
			idSet := idsByRoot[cand.rootDir]
			if idSet == nil {
				idSet = make(map[string]struct{})
				idsByRoot[cand.rootDir] = idSet
			}
			idSet[sessionID] = struct{}{}
			if IsValidSessionID(cand.stemID) {
				idSet[cand.stemID] = struct{}{}
			}
			for i := range len(cand.stemID) {
				if cand.stemID[i] == '_' || cand.stemID[i] == '-' {
					if suffix := cand.stemID[i+1:]; IsValidSessionID(suffix) {
						idSet[suffix] = struct{}{}
					}
				}
			}
		}

		// Query full thread rows only for the current small batch.
		threadsByRoot := make(map[string]map[string]codexThreadRow, len(idsByRoot))
		for rootDir, idSet := range idsByRoot {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			if len(idSet) == 0 {
				continue
			}
			filterIDs := make([]string, 0, len(idSet))
			for id := range idSet {
				filterIDs = append(filterIDs, id)
			}
			root, err := openStoreRoot(rootDir)
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) && !warnedRoots[rootDir] {
					warnedRoots[rootDir] = true
					res.Warnings = append(res.Warnings, fmt.Sprintf("codex root %q: %s", rootDir, err.Error()))
				}
				continue
			}
			threads, dbWarn := codexLoadThreads(ctx, root, rootDir, filterIDs)
			_ = root.Close()
			if dbWarn != "" && !warnedRoots[rootDir] {
				warnedRoots[rootDir] = true
				res.Warnings = append(res.Warnings, dbWarn)
			}
			threadsByRoot[rootDir] = threads
		}

		for i, sc := range scanned {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			sc.cand.threadMap = threadsByRoot[sc.cand.rootDir]
			sess, ok := codexFinalizeSession(sc.cand, sc.meta, sc.stats, sc.sessionID, opts.ExactSecrets)
			if !ok {
				continue
			}
			if !wsFilter(sess.Workspace) {
				continue
			}
			if len(res.Sessions) >= maxSessions {
				res.Truncated = true
				return res, nil
			}
			res.Sessions = append(res.Sessions, sess)
			if len(res.Sessions) == maxSessions && (i+1 < len(scanned) || end < len(candidates)) {
				res.Truncated = true
				return res, nil
			}
		}
	}

	return res, nil
}

func (codexProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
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
		sessionsRoot, sok := codexOpenSessionsRoot(root)
		if !sok {
			_ = root.Close()
			continue
		}
		rel, err := codexFindSessionRelPath(ctx, sessionsRoot, id)
		if err != nil || rel == "" {
			_ = sessionsRoot.Close()
			_ = root.Close()
			if err != nil {
				return nil, err
			}
			continue
		}
		turns, rerr := codexReadTurnsFromFile(ctx, sessionsRoot, rel, maxBytes, opts)
		_ = sessionsRoot.Close()
		_ = root.Close()
		return turns, rerr
	}
	return nil, nil
}

func (codexProvider) LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	resolved := make(map[string]SessionMeta, len(ids))
	if len(ids) == 0 {
		return resolved, 0, nil
	}
	maxFiles := opts.MaxFilesScanned
	if maxFiles <= 0 {
		maxFiles = defaultMaxMetaFilesScanned
	}
	remaining := make(map[string]struct{}, len(ids))
	for id := range ids {
		if IsValidSessionID(id) {
			remaining[id] = struct{}{}
		}
	}
	filesScanned := 0

	for _, rootDir := range store.Roots {
		if ctx.Err() != nil || len(remaining) == 0 {
			break
		}
		root, err := openStoreRoot(rootDir)
		if err != nil {
			continue
		}

		// Step 1: Query threads in state_5.sqlite (or newest state_*.sqlite) first.
		wantIDs := make([]string, 0, len(remaining))
		for id := range remaining {
			wantIDs = append(wantIDs, id)
		}
		threads, _ := codexLoadThreads(ctx, root, rootDir, wantIDs)
		for id, th := range threads {
			if _, want := remaining[id]; !want {
				continue
			}
			m := resolved[id]
			if m.Workspace == "" && th.cwd != "" {
				m.Workspace = SanitizePath(th.cwd)
			}
			if m.Title == "" {
				rawTitle := cmp.Or(th.name, th.title, th.firstUserMessage)
				m.Title = SanitizeTitle(ScrubText(cleanTurnText(rawTitle), opts.ExactSecrets))
			}
			if m.Workspace != "" || m.Title != "" {
				resolved[id] = m
			}
			if m.Workspace != "" && m.Title != "" {
				delete(remaining, id)
			}
		}

		// Step 2: Filename-matched .jsonl scan for any still-unresolved IDs.
		if len(remaining) > 0 && filesScanned < maxFiles {
			sessionsRoot, sok := codexOpenSessionsRoot(root)
			if sok {
				codexWalkSessions(ctx, sessionsRoot, ".", 0, func(relPath, fileName string, _ fs.FileInfo) bool {
					if len(remaining) == 0 || filesScanned >= maxFiles || ctx.Err() != nil {
						return false
					}
					id := codexMatchIDFromFilename(fileName, remaining)
					if id == "" {
						return true
					}
					filesScanned++
					f, _, ferr := openRegularInRoot(sessionsRoot, relPath)
					if ferr != nil {
						return true
					}
					ws, title := codexScanMetaHead(ctx, f, opts.ExactSecrets)
					_ = f.Close()
					m := resolved[id]
					if m.Workspace == "" && ws != "" {
						m.Workspace = ws
					}
					if m.Title == "" && title != "" {
						m.Title = title
					}
					if m.Workspace != "" || m.Title != "" {
						resolved[id] = m
					}
					if m.Workspace != "" && m.Title != "" {
						delete(remaining, id)
					}
					return len(remaining) > 0 && filesScanned < maxFiles
				})
				_ = sessionsRoot.Close()
			}
		}
		_ = root.Close()
	}

	return resolved, filesScanned, nil
}

func codexScanCandidate(ctx context.Context, cand codexCandidate, exactSecrets []string) (codexTranscriptMeta, sessionTurnStats, string, bool) {
	root, err := openStoreRoot(cand.rootDir)
	if err != nil {
		return codexTranscriptMeta{}, sessionTurnStats{}, "", false
	}
	defer func() { _ = root.Close() }()

	sessionsRoot, sok := codexOpenSessionsRoot(root)
	if !sok {
		return codexTranscriptMeta{}, sessionTurnStats{}, "", false
	}
	defer func() { _ = sessionsRoot.Close() }()

	f, info, err := openRegularInRoot(sessionsRoot, cand.relPath)
	if err != nil {
		return codexTranscriptMeta{}, sessionTurnStats{}, "", false
	}
	defer func() { _ = f.Close() }()

	meta, stats, ok := codexScanTranscriptMeta(ctx, f, info.Size(), exactSecrets)
	if !ok {
		return codexTranscriptMeta{}, sessionTurnStats{}, "", false
	}

	sessionID := meta.sessionID
	if !IsValidSessionID(sessionID) {
		sessionID = cand.stemID
	}
	if !IsValidSessionID(sessionID) {
		return codexTranscriptMeta{}, sessionTurnStats{}, "", false
	}
	return meta, stats, sessionID, true
}

func codexFinalizeSession(cand codexCandidate, meta codexTranscriptMeta, stats sessionTurnStats, sessionID string, exactSecrets []string) (Session, bool) {

	th, hasThread := codexLookupThread(cand.threadMap, sessionID, cand.stemID)
	if hasThread && (th.archived || th.parentID != "") {
		return Session{}, false
	}

	workspace := meta.workspace
	if workspace == "" && hasThread {
		workspace = SanitizePath(th.cwd)
	}

	var title string
	var explicitTitle bool
	if hasThread && th.name != "" {
		if t := SanitizeTitle(ScrubText(cleanTurnText(th.name), exactSecrets)); t != "" {
			title = t
			explicitTitle = true
		}
	}
	if title == "" && hasThread && th.title != "" {
		title = SanitizeTitle(ScrubText(cleanTurnText(th.title), exactSecrets))
	}
	if title == "" {
		title = SanitizeTitle(meta.firstPrompt)
	}

	updatedAt := cand.modTime
	if hasThread && th.updatedAt.After(updatedAt) {
		updatedAt = th.updatedAt
	}

	sess := Session{
		Harness:          "codex",
		SessionID:        sessionID,
		Workspace:        workspace,
		Title:            title,
		ExplicitTitle:    explicitTitle,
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

type codexTranscriptMeta struct {
	sessionID   string
	workspace   string
	firstPrompt string
	lastSnippet string
	lastRole    string
	searchBody  string
}

func codexScanTranscriptMeta(ctx context.Context, f *os.File, fileSize int64, exactSecrets []string) (codexTranscriptMeta, sessionTurnStats, bool) {
	var meta codexTranscriptMeta
	var stats sessionTurnStats
	var body searchBodyBuilder

	smallFile := fileSize <= jsonlHeadScanBytes
	headCap := searchBodyHeadCap(!smallFile)

	handleRecord := func(rec *codexJSONLRecord, isTail bool) {
		capRunes := headCap
		if isTail {
			capRunes = MaxSearchBodyRunes
		}
		switch rec.Type {
		case "session_meta":
			if meta.sessionID == "" {
				if id := strings.TrimSpace(rec.Payload.ID); IsValidSessionID(id) {
					meta.sessionID = id
				}
			}
			if ws := SanitizePath(rec.Payload.CWD); ws != "" && (!isTail || meta.workspace == "") {
				meta.workspace = ws
			}
		case "turn_context":
			if ws := SanitizePath(rec.Payload.CWD); ws != "" && !isTail {
				meta.workspace = ws
			}
		case "event_msg":
			switch rec.Payload.Type {
			case "user_message":
				clean := cleanTurnText(rec.Payload.Message)
				if msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes); msg != "" {
					recordUserTurn(&stats, msg)
					if !isTail && shouldReplaceFirstPrompt(meta.firstPrompt, msg) {
						meta.firstPrompt = msg
					}
					if !isTail {
						updateLastTurn(&meta.lastSnippet, &meta.lastRole, msg, RoleUser)
					}
					body.appendTurn(msg, meta.firstPrompt, capRunes)
				}
			case "agent_message":
				clean := cleanTurnText(rec.Payload.Message)
				if msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes); msg != "" {
					recordAssistantTurn(&stats, msg)
					if !isTail {
						updateLastTurn(&meta.lastSnippet, &meta.lastRole, msg, RoleAssistant)
					}
					body.appendTurn(msg, meta.firstPrompt, capRunes)
				}
			}
		case "response_item":
			if rec.Payload.Type != "" && rec.Payload.Type != "message" {
				return
			}
			if rec.Payload.Role != RoleUser && rec.Payload.Role != RoleAssistant {
				return
			}
			rawText, _ := codexParseContentBlocks(rec.Payload.Content)
			clean := cleanTurnText(rawText)
			if msg := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes); msg != "" {
				if rec.Payload.Role == RoleUser {
					recordUserTurn(&stats, msg)
					if !isTail && shouldReplaceFirstPrompt(meta.firstPrompt, msg) {
						meta.firstPrompt = msg
					}
				} else {
					recordAssistantTurn(&stats, msg)
				}
				if !isTail {
					updateLastTurn(&meta.lastSnippet, &meta.lastRole, msg, rec.Payload.Role)
				}
				body.appendTurn(msg, meta.firstPrompt, capRunes)
			}
		}
	}

	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return meta, stats, false
	}
	headEnd, err := scanJSONLForwardCtx(ctx, f, jsonlHeadScanBytes, func(line []byte) bool {
		kind, ok := peekRecordKind(line)
		if !ok || !codexIsListKind(kind) {
			return true
		}
		var rec codexJSONLRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		handleRecord(&rec, false)
		return true
	})
	if err != nil {
		return meta, stats, false
	}

	if !smallFile && headEnd < fileSize {
		var tailCWD, tailLastSnippet, tailLastRole string
		var tailBodyLines []string
		_, err = scanJSONLBackwardCtx(ctx, f, fileSize, headEnd, jsonlTailScanBytes, func(line []byte) bool {
			kind, ok := peekRecordKind(line)
			if !ok || !codexIsListKind(kind) {
				return true
			}
			var rec codexJSONLRecord
			if json.Unmarshal(line, &rec) != nil {
				return true
			}
			switch rec.Type {
			case "turn_context", "session_meta":
				if tailCWD == "" {
					if ws := SanitizePath(rec.Payload.CWD); ws != "" {
						tailCWD = ws
					}
				}
				if rec.Type == "session_meta" && meta.sessionID == "" {
					if id := strings.TrimSpace(rec.Payload.ID); IsValidSessionID(id) {
						meta.sessionID = id
					}
				}
			case "event_msg":
				var role, raw string
				switch rec.Payload.Type {
				case "user_message":
					role, raw = RoleUser, rec.Payload.Message
				case "agent_message":
					role, raw = RoleAssistant, rec.Payload.Message
				default:
					return true
				}
				msg := CleanSnippet(ScrubText(cleanTurnText(raw), exactSecrets), MaxSnippetRunes)
				if msg == "" {
					return true
				}
				if role == RoleUser {
					recordUserTurn(&stats, msg)
				} else {
					recordAssistantTurn(&stats, msg)
				}
				if tailLastSnippet == "" || (isTrivialPingMessage(tailLastSnippet) && !isTrivialPingMessage(msg)) {
					tailLastSnippet = msg
					tailLastRole = role
				}
				if len(tailBodyLines) < 8 {
					tailBodyLines = append(tailBodyLines, msg)
				}
			case "response_item":
				if rec.Payload.Type != "" && rec.Payload.Type != "message" {
					return true
				}
				if rec.Payload.Role != RoleUser && rec.Payload.Role != RoleAssistant {
					return true
				}
				rawText, _ := codexParseContentBlocks(rec.Payload.Content)
				msg := CleanSnippet(ScrubText(cleanTurnText(rawText), exactSecrets), MaxSnippetRunes)
				if msg == "" {
					return true
				}
				if rec.Payload.Role == RoleUser {
					recordUserTurn(&stats, msg)
				} else {
					recordAssistantTurn(&stats, msg)
				}
				if tailLastSnippet == "" || (isTrivialPingMessage(tailLastSnippet) && !isTrivialPingMessage(msg)) {
					tailLastSnippet = msg
					tailLastRole = rec.Payload.Role
				}
				if len(tailBodyLines) < 8 {
					tailBodyLines = append(tailBodyLines, msg)
				}
			}
			return tailCWD == "" || tailLastSnippet == "" || isTrivialPingMessage(tailLastSnippet) || len(tailBodyLines) < 8
		})
		if err != nil {
			return meta, stats, false
		}
		if tailCWD != "" {
			meta.workspace = tailCWD
		}
		if tailLastSnippet != "" && (meta.lastSnippet == "" || !isTrivialPingMessage(tailLastSnippet)) {
			meta.lastSnippet = tailLastSnippet
			meta.lastRole = tailLastRole
		}
		for i := len(tailBodyLines) - 1; i >= 0; i-- {
			body.appendTurn(tailBodyLines[i], meta.firstPrompt, MaxSearchBodyRunes)
		}
	}

	meta.searchBody = body.string()
	return meta, stats, true
}

func codexScanMetaHead(ctx context.Context, f *os.File, exactSecrets []string) (workspace, title string) {
	var firstPrompt string
	_, _ = scanJSONLForwardCtx(ctx, f, jsonlHeadScanBytes, func(line []byte) bool {
		kind, ok := peekRecordKind(line)
		if !ok || !codexIsListKind(kind) {
			return true
		}
		var rec codexJSONLRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		switch rec.Type {
		case "session_meta", "turn_context":
			if workspace == "" {
				workspace = SanitizePath(rec.Payload.CWD)
			}
		case "event_msg":
			if rec.Payload.Type == "user_message" && firstPrompt == "" {
				if msg := CleanSnippet(ScrubText(cleanTurnText(rec.Payload.Message), exactSecrets), MaxSnippetRunes); msg != "" && !isTrivialPingMessage(msg) {
					firstPrompt = msg
				}
			}
		case "response_item":
			if (rec.Payload.Type == "" || rec.Payload.Type == "message") && rec.Payload.Role == RoleUser && firstPrompt == "" {
				rawText, _ := codexParseContentBlocks(rec.Payload.Content)
				if msg := CleanSnippet(ScrubText(cleanTurnText(rawText), exactSecrets), MaxSnippetRunes); msg != "" && !isTrivialPingMessage(msg) {
					firstPrompt = msg
				}
			}
		}
		return workspace == "" || firstPrompt == ""
	})
	return workspace, SanitizeTitle(firstPrompt)
}

func codexReadTurnsFromFile(ctx context.Context, sessionsRoot *os.Root, rel string, maxBytes int64, opts ReadOptions) ([]Turn, error) {
	f, info, err := openRegularInRoot(sessionsRoot, rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if opts.RejectOversized && info.Size() > maxBytes {
		return nil, fmt.Errorf("conversation: transcript exceeds max input bytes (%d > %d)", info.Size(), maxBytes)
	}
	if _, err := seekJSONLTail(f, info.Size(), jsonlMaxTailSeek); err != nil {
		return nil, err
	}

	var retained []Turn
	var retainedBytes int64
	appendTurn := func(role, rawText string, tools []string) {
		text := sanitizeTurnText(ScrubText(cleanTurnText(rawText), opts.ExactSecrets))
		if text == "" && len(tools) == 0 {
			return
		}
		retained = append(retained, Turn{Role: role, Text: text, ToolNames: tools})
		retainedBytes += int64(len(text))
		retained, retainedBytes = trimOldestRaw(retained, retainedBytes, maxBytes, func(t Turn) int64 {
			return int64(len(t.Text))
		})
	}
	appendTool := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		for i := len(retained) - 1; i >= 0; i-- {
			if retained[i].Role == RoleAssistant {
				if !slices.Contains(retained[i].ToolNames, name) {
					retained[i].ToolNames = append(retained[i].ToolNames, name)
				}
				return
			}
		}
		retained = append(retained, Turn{Role: RoleAssistant, ToolNames: []string{name}})
	}

	_, err = scanJSONLForwardCtx(ctx, f, 0, func(line []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		kind, ok := peekRecordKind(line)
		if !ok || !codexIsReadKind(kind) {
			return true
		}
		var rec codexJSONLRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if rec.Type == "compacted" || rec.Payload.Type == "compaction" {
			retained = retained[:0]
			retainedBytes = 0
			if s := strings.TrimSpace(cmp.Or(rec.Payload.Summary, rec.Summary, rec.Payload.Message)); s != "" {
				appendTurn(RoleSummary, s, nil)
			}
			return true
		}
		switch rec.Type {
		case "response_item":
			switch rec.Payload.Type {
			case "message":
				if rec.Payload.Role != RoleUser && rec.Payload.Role != RoleAssistant {
					return true
				}
				text, tools := codexParseContentBlocks(rec.Payload.Content)
				appendTurn(rec.Payload.Role, text, tools)
			case "function_call", "custom_tool_call":
				appendTool(rec.Payload.Name)
			}
		case "event_msg":
			switch rec.Payload.Type {
			case "user_message":
				if msg := strings.TrimSpace(rec.Payload.Message); msg != "" {
					appendTurn(RoleUser, msg, nil)
				}
			case "agent_message":
				if msg := strings.TrimSpace(rec.Payload.Message); msg != "" {
					appendTurn(RoleAssistant, msg, nil)
				}
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	return jsonlTrimOldestTurns(retained, maxBytes), nil
}

func codexIsListKind(kind []byte) bool {
	switch string(kind) {
	case "session_meta", "turn_context", "event_msg", "response_item":
		return true
	default:
		return false
	}
}

func codexIsReadKind(kind []byte) bool {
	switch string(kind) {
	case "compacted", "event_msg", "response_item":
		return true
	default:
		return false
	}
}

func codexParseContentBlocks(raw json.RawMessage) (string, []string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s), nil
		}
		return "", nil
	}
	if trimmed[0] != '[' {
		return "", nil
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
		Name string `json:"name"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return "", nil
	}
	var texts []string
	var tools []string
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text", "output_text":
			if t := strings.TrimSpace(b.Text); t != "" {
				texts = append(texts, t)
			}
		case "tool_use", "function_call", "custom_tool_call":
			if n := strings.TrimSpace(b.Name); n != "" && !slices.Contains(tools, n) {
				tools = append(tools, n)
			}
		}
	}
	return strings.Join(texts, "\n"), tools
}

func codexOpenSessionsRoot(root *os.Root) (*os.Root, bool) {
	info, err := root.Lstat("sessions")
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, false
	}
	sr, err := root.OpenRoot("sessions")
	if err != nil {
		return nil, false
	}
	return sr, true
}

func codexWalkSessions(ctx context.Context, sessionsRoot *os.Root, relDir string, depth int, onFile func(relPath, fileName string, info fs.FileInfo) bool) bool {
	if depth > 3 || ctx.Err() != nil {
		return false
	}
	entries, err := fs.ReadDir(sessionsRoot.FS(), relDir)
	if err != nil {
		return true
	}
	for _, e := range entries {
		if ctx.Err() != nil {
			return false
		}
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		childRel := e.Name()
		if relDir != "." && relDir != "" {
			childRel = path.Join(relDir, e.Name())
		}
		if e.IsDir() {
			if !codexWalkSessions(ctx, sessionsRoot, childRel, depth+1, onFile) {
				return false
			}
			continue
		}
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if !onFile(childRel, e.Name(), info) {
			return false
		}
	}
	return true
}

func codexFindSessionRelPath(ctx context.Context, sessionsRoot *os.Root, sessionID string) (string, error) {
	var found string
	want := map[string]struct{}{sessionID: {}}
	codexWalkSessions(ctx, sessionsRoot, ".", 0, func(relPath, fileName string, _ fs.FileInfo) bool {
		if codexMatchIDFromFilename(fileName, want) != "" {
			found = relPath
			return false
		}
		return true
	})
	if found != "" {
		return found, nil
	}
	// Fallback: inspect session_meta.payload.id on JSONL headers.
	codexWalkSessions(ctx, sessionsRoot, ".", 0, func(relPath, _ string, _ fs.FileInfo) bool {
		f, _, err := openRegularInRoot(sessionsRoot, relPath)
		if err != nil {
			return true
		}
		matched := false
		_, _ = scanJSONLForwardCtx(ctx, f, 64<<10, func(line []byte) bool {
			kind, ok := peekRecordKind(line)
			if !ok || string(kind) != "session_meta" {
				return false
			}
			var rec codexJSONLRecord
			if json.Unmarshal(line, &rec) == nil && strings.TrimSpace(rec.Payload.ID) == sessionID {
				matched = true
			}
			return false
		})
		_ = f.Close()
		if matched {
			found = relPath
			return false
		}
		return true
	})
	return found, nil
}

func codexMatchIDFromFilename(fileName string, remaining map[string]struct{}) string {
	stem := strings.TrimSuffix(fileName, ".jsonl")
	if _, ok := remaining[stem]; ok {
		return stem
	}
	for i := range len(stem) {
		if stem[i] == '_' || stem[i] == '-' {
			cand := stem[i+1:]
			if _, ok := remaining[cand]; ok {
				return cand
			}
		}
	}
	return ""
}

func codexFindStateDB(root *os.Root) string {
	if info, err := root.Lstat("state_5.sqlite"); err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular() {
		return "state_5.sqlite"
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return ""
	}
	var bestName string
	var bestTime time.Time
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, "state_") || !strings.HasSuffix(name, ".sqlite") {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 || !e.Type().IsRegular() {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		if bestName == "" || info.ModTime().After(bestTime) || (info.ModTime().Equal(bestTime) && name > bestName) {
			bestName = name
			bestTime = info.ModTime()
		}
	}
	return bestName
}

func codexLookupThreadTime(times map[string]time.Time, stemID string) (time.Time, bool) {
	if len(times) == 0 || stemID == "" {
		return time.Time{}, false
	}
	if t, ok := times[stemID]; ok {
		return t, true
	}
	for i := range len(stemID) {
		if stemID[i] == '_' || stemID[i] == '-' {
			if t, ok := times[stemID[i+1:]]; ok {
				return t, true
			}
		}
	}
	return time.Time{}, false
}

// codexLoadRecentThreadTimes fetches only thread IDs and updated_at timestamps
// (up to limit rows) so List can sort candidates by effective UpdatedAt without
// loading prompts, titles, or cwd for rows that will never be scanned.
func codexLoadRecentThreadTimes(ctx context.Context, root *os.Root, rootDir string, limit int) (map[string]time.Time, string) {
	dbName := codexFindStateDB(root)
	if dbName == "" || limit <= 0 {
		return nil, ""
	}
	out := make(map[string]time.Time)
	err := withReadOnlySQLite(ctx, rootDir, dbName, func(qctx context.Context, db *sql.DB) error {
		cols, cerr := codexTableColumns(qctx, db, "threads")
		if cerr != nil {
			return cerr
		}
		if len(cols) == 0 || !cols["id"] {
			return fmt.Errorf("missing threads table or id column")
		}
		msCol := "0"
		secCol := "0"
		var orderParts []string
		if cols["updated_at_ms"] {
			msCol = "COALESCE(updated_at_ms, 0)"
			orderParts = append(orderParts, "COALESCE(updated_at_ms, 0) DESC")
		}
		if cols["updated_at"] {
			secCol = "COALESCE(updated_at, 0)"
			orderParts = append(orderParts, "COALESCE(updated_at, 0) DESC")
		}
		orderParts = append(orderParts, "id ASC")
		// #nosec G202 -- column names and order clauses are hardcoded; limit is bound as an arg.
		q := "SELECT id, " + msCol + ", " + secCol + " FROM threads ORDER BY " + strings.Join(orderParts, ", ") + " LIMIT ?"
		rows, qerr := db.QueryContext(qctx, q, limit)
		if qerr != nil {
			return qerr
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id string
			var updatedMS, updatedSec int64
			if serr := rows.Scan(&id, &updatedMS, &updatedSec); serr != nil {
				return serr
			}
			id = strings.TrimSpace(id)
			if !IsValidSessionID(id) {
				continue
			}
			if updatedMS > 0 {
				out[id] = time.UnixMilli(updatedMS).UTC()
			} else if updatedSec > 0 {
				out[id] = time.Unix(updatedSec, 0).UTC()
			}
		}
		return rows.Err()
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, fmt.Sprintf("codex %s: %s", dbName, err.Error())
	}
	return out, ""
}

func codexLoadThreads(ctx context.Context, root *os.Root, rootDir string, filterIDs []string) (map[string]codexThreadRow, string) {
	dbName := codexFindStateDB(root)
	if dbName == "" {
		return nil, ""
	}
	out := make(map[string]codexThreadRow)
	err := withReadOnlySQLite(ctx, rootDir, dbName, func(qctx context.Context, db *sql.DB) error {
		cols, cerr := codexTableColumns(qctx, db, "threads")
		if cerr != nil {
			return cerr
		}
		if len(cols) == 0 || !cols["id"] {
			return fmt.Errorf("missing threads table or id column")
		}
		colOrEmpty := func(name string) string {
			if cols[name] {
				return "COALESCE(" + name + ", '')"
			}
			return "''"
		}
		intColOrZero := func(name string) string {
			if cols[name] {
				return "COALESCE(" + name + ", 0)"
			}
			return "0"
		}
		selectExpr := strings.Join([]string{
			"id",
			colOrEmpty("cwd"),
			colOrEmpty("name"),
			colOrEmpty("title"),
			colOrEmpty("first_user_message"),
			intColOrZero("updated_at_ms"),
			intColOrZero("updated_at"),
			intColOrZero("archived"),
			colOrEmpty("attached_thread_parent_id"),
		}, ", ")

		scanRows := func(query string, args ...any) error {
			rows, qerr := db.QueryContext(qctx, query, args...)
			if qerr != nil {
				return qerr
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var r codexThreadRow
				var updatedMS, updatedSec, archived int64
				if serr := rows.Scan(&r.id, &r.cwd, &r.name, &r.title, &r.firstUserMessage, &updatedMS, &updatedSec, &archived, &r.parentID); serr != nil {
					return serr
				}
				r.id = strings.TrimSpace(r.id)
				if !IsValidSessionID(r.id) {
					continue
				}
				r.cwd = strings.TrimSpace(r.cwd)
				r.name = strings.TrimSpace(r.name)
				r.title = strings.TrimSpace(r.title)
				r.firstUserMessage = strings.TrimSpace(r.firstUserMessage)
				r.parentID = strings.TrimSpace(r.parentID)
				r.archived = archived != 0
				if updatedMS > 0 {
					r.updatedAt = time.UnixMilli(updatedMS).UTC()
				} else if updatedSec > 0 {
					r.updatedAt = time.Unix(updatedSec, 0).UTC()
				}
				out[r.id] = r
			}
			return rows.Err()
		}

		if len(filterIDs) == 0 {
			return scanRows("SELECT " + selectExpr + " FROM threads")
		}
		for start := 0; start < len(filterIDs); start += codexSQLBatchSize {
			end := min(start+codexSQLBatchSize, len(filterIDs))
			batch := filterIDs[start:end]
			placeholders := make([]string, len(batch))
			args := make([]any, len(batch))
			for i, id := range batch {
				placeholders[i] = "?"
				args[i] = id
			}
			// #nosec G202 -- selectExpr and placeholders contain only hardcoded column names and "?" markers; values are bound as args.
			if err := scanRows("SELECT "+selectExpr+" FROM threads WHERE id IN ("+strings.Join(placeholders, ",")+")", args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ""
		}
		return nil, fmt.Sprintf("codex %s: %s", dbName, err.Error())
	}
	return out, ""
}

func codexTableColumns(ctx context.Context, db *sql.DB, table string) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	cols := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if serr := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); serr != nil {
			return nil, serr
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func codexLookupThread(threads map[string]codexThreadRow, sessionID, stemID string) (codexThreadRow, bool) {
	if len(threads) == 0 {
		return codexThreadRow{}, false
	}
	if th, ok := threads[sessionID]; ok {
		return th, true
	}
	if stemID != sessionID {
		if th, ok := threads[stemID]; ok {
			return th, true
		}
	}
	for i := range len(stemID) {
		if stemID[i] == '_' || stemID[i] == '-' {
			if th, ok := threads[stemID[i+1:]]; ok {
				return th, true
			}
		}
	}
	return codexThreadRow{}, false
}
