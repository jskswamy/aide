package conversation

import (
	"bytes"
	"cmp"
	"context"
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

const (
	claudeIndexMaxBytes = 4 << 20
	claudeAttachmentMsg = "[Attachment]"
)

type claudeProvider struct{}

func (claudeProvider) Name() string { return "claude" }

type claudeCandidate struct {
	storeRootDir string
	projDir      string
	relPath      string
	sessionID    string
	modTime      time.Time
}

type claudeIndexRecord struct {
	workspace   string
	customTitle string
	summary     string
	firstPrompt string
}

type claudeRawRecord struct {
	Type             string `json:"type"`
	Subtype          string `json:"subtype"`
	IsMeta           bool   `json:"isMeta"`
	IsSidechain      bool   `json:"isSidechain"`
	IsCompactSummary bool   `json:"isCompactSummary"`
	CWD              string `json:"cwd"`
	CustomTitle      string `json:"customTitle"`
	AITitle          string `json:"aiTitle"`
	Summary          string `json:"summary"`
	Content          string `json:"content"`
	Message          struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func (claudeProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res := ProviderListResult{Sessions: []Session{}}
	if ctx.Err() != nil {
		return res, ctx.Err()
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

	candidates := collectClaudeCandidates(ctx, store.Roots)
	slices.SortFunc(candidates, func(a, b claudeCandidate) int {
		if c := b.modTime.Compare(a.modTime); c != 0 {
			return c
		}
		if c := cmp.Compare(a.storeRootDir, b.storeRootDir); c != 0 {
			return c
		}
		return cmp.Compare(a.relPath, b.relPath)
	})
	if len(candidates) > maxRaw {
		res.Truncated = true
		candidates = candidates[:maxRaw]
	}

	loadedIndexes := make(map[string]map[string]claudeIndexRecord)
	accepted := make([]Session, 0, min(len(candidates), maxSessions))
	for _, cand := range candidates {
		if ctx.Err() != nil {
			break
		}
		if len(accepted) >= maxSessions {
			res.Truncated = true
			break
		}
		projKey := cand.storeRootDir + "\x00" + cand.projDir
		idxMap, loaded := loadedIndexes[projKey]
		if !loaded {
			idxMap = loadClaudeProjectIndex(cand.storeRootDir, cand.projDir)
			loadedIndexes[projKey] = idxMap
		}

		res.ScannedRecords++
		s, ok := readClaudeListEntry(ctx, cand, idxMap[cand.sessionID], opts.ExactSecrets)
		if !ok {
			continue
		}
		if !wsFilter(s.Workspace) {
			continue
		}
		accepted = append(accepted, s)
	}
	res.Sessions = accepted
	return res, nil
}

func (claudeProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !IsValidSessionID(id) {
		return nil, fmt.Errorf("conversation: invalid session id")
	}
	maxBytes := opts.MaxInputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}

	targetName := id + ".jsonl"
	for _, rootDir := range store.Roots {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		root, err := openStoreSubRoot(rootDir, "projects")
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		entries, rerr := fs.ReadDir(root.FS(), ".")
		if rerr != nil {
			_ = root.Close()
			continue
		}
		var foundRel string
		for _, pe := range entries {
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			rel := path.Join(pe.Name(), targetName)
			info, ierr := root.Lstat(rel)
			if ierr == nil && info.Mode().IsRegular() {
				foundRel = rel
				break
			}
		}
		if foundRel == "" {
			_ = root.Close()
			continue
		}
		f, info, oerr := openRegularInRoot(root, foundRel)
		_ = root.Close()
		if oerr != nil {
			return nil, oerr
		}
		if opts.RejectOversized && info.Size() > maxBytes {
			_ = f.Close()
			return nil, fmt.Errorf("conversation: transcript exceeds max input bytes (%d > %d)", info.Size(), maxBytes)
		}
		turns, perr := parseClaudeTurns(ctx, f, info.Size(), maxBytes, opts.ExactSecrets)
		_ = f.Close()
		return turns, perr
	}
	return nil, nil
}

func (claudeProvider) LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	resolved := make(map[string]SessionMeta)
	if len(ids) == 0 {
		return resolved, 0, nil
	}
	budget := opts.MaxFilesScanned
	if budget <= 0 {
		budget = defaultMaxMetaFilesScanned
	}
	remaining := make(map[string]struct{}, len(ids))
	for id := range ids {
		if IsValidSessionID(id) {
			remaining[id] = struct{}{}
		}
	}

	type projRef struct {
		storeRootDir string
		projDir      string
	}
	var projects []projRef
	filesScanned := 0
	for _, rootDir := range store.Roots {
		if ctx.Err() != nil || len(remaining) == 0 || filesScanned >= budget {
			break
		}
		root, err := openStoreSubRoot(rootDir, "projects")
		if err != nil {
			continue
		}
		entries, rerr := fs.ReadDir(root.FS(), ".")
		if rerr != nil {
			_ = root.Close()
			continue
		}
		for _, pe := range entries {
			if ctx.Err() != nil || len(remaining) == 0 || filesScanned >= budget {
				break
			}
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			projects = append(projects, projRef{storeRootDir: rootDir, projDir: pe.Name()})
			// Phase 1: resolve from sessions-index.json before opening any JSONL file.
			idxMap, opened := loadClaudeProjectIndexFromRoot(root, pe.Name())
			if opened {
				filesScanned++
			}
			for id := range remaining {
				rec, ok := idxMap[id]
				if !ok {
					continue
				}
				title := jsonlFirstNonEmpty(
					SanitizeTitle(ScrubText(rec.customTitle, opts.ExactSecrets)),
					SanitizeTitle(ScrubText(rec.summary, opts.ExactSecrets)),
					CleanSnippet(ScrubText(rec.firstPrompt, opts.ExactSecrets), MaxTitleRunes),
				)
				meta := SessionMeta{
					Workspace: SanitizePath(rec.workspace),
					Title:     title,
				}
				if existing, has := resolved[id]; has {
					meta.Workspace = cmp.Or(existing.Workspace, meta.Workspace)
					meta.Title = cmp.Or(existing.Title, meta.Title)
				}
				resolved[id] = meta
				if meta.Workspace != "" && meta.Title != "" {
					delete(remaining, id)
				}
			}
		}
		_ = root.Close()
	}

	// Phase 2: open only <id>.jsonl files matching still-unresolved IDs.
	for _, p := range projects {
		if ctx.Err() != nil || len(remaining) == 0 || filesScanned >= budget {
			break
		}
		root, err := openStoreSubRoot(p.storeRootDir, "projects")
		if err != nil {
			continue
		}
		for id := range remaining {
			if ctx.Err() != nil || filesScanned >= budget {
				break
			}
			rel := path.Join(p.projDir, id+".jsonl")
			info, ierr := root.Lstat(rel)
			if ierr != nil || !info.Mode().IsRegular() {
				continue
			}
			filesScanned++
			f, finfo, oerr := openRegularInRoot(root, rel)
			if oerr != nil {
				continue
			}
			s, ok := parseClaudeMetaStream(ctx, f, finfo.Size(), id, claudeIndexRecord{}, opts.ExactSecrets, false)
			_ = f.Close()
			if ok {
				meta := resolved[id]
				if meta.Workspace == "" {
					meta.Workspace = s.Workspace
				}
				if meta.Title == "" {
					meta.Title = s.Title
				}
				resolved[id] = meta
				delete(remaining, id)
			}
		}
		_ = root.Close()
	}
	return resolved, filesScanned, nil
}

func collectClaudeCandidates(ctx context.Context, roots []string) []claudeCandidate {
	var out []claudeCandidate
	seen := make(map[string]struct{})
	for _, rootDir := range roots {
		if ctx.Err() != nil {
			break
		}
		root, err := openStoreSubRoot(rootDir, "projects")
		if err != nil {
			continue
		}
		projEntries, rerr := fs.ReadDir(root.FS(), ".")
		if rerr != nil {
			_ = root.Close()
			continue
		}
		for _, pe := range projEntries {
			if ctx.Err() != nil {
				break
			}
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			subEntries, serr := fs.ReadDir(root.FS(), pe.Name())
			if serr != nil {
				continue
			}
			for _, fe := range subEntries {
				if ctx.Err() != nil {
					break
				}
				// Depth-2 regular files only: ignores <uuid>/subagents/agent-*.jsonl.
				if !fe.Type().IsRegular() || !strings.HasSuffix(fe.Name(), ".jsonl") {
					continue
				}
				id := strings.TrimSuffix(fe.Name(), ".jsonl")
				if !IsValidSessionID(id) {
					continue
				}
				rel := path.Join(pe.Name(), fe.Name())
				key := rootDir + "\x00" + rel
				if _, dup := seen[key]; dup {
					continue
				}
				info, ierr := fe.Info()
				if ierr != nil {
					continue
				}
				seen[key] = struct{}{}
				out = append(out, claudeCandidate{
					storeRootDir: rootDir,
					projDir:      pe.Name(),
					relPath:      rel,
					sessionID:    id,
					modTime:      info.ModTime(),
				})
			}
		}
		_ = root.Close()
	}
	return out
}

func loadClaudeProjectIndex(storeRootDir, projDir string) map[string]claudeIndexRecord {
	if projDir == "" || projDir == "." {
		return nil
	}
	root, err := openStoreSubRoot(storeRootDir, "projects")
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	idx, _ := loadClaudeProjectIndexFromRoot(root, projDir)
	return idx
}

func loadClaudeProjectIndexFromRoot(root *os.Root, projDir string) (map[string]claudeIndexRecord, bool) {
	if root == nil || projDir == "" || projDir == "." {
		return nil, false
	}
	f, _, err := openRegularInRoot(root, path.Join(projDir, "sessions-index.json"))
	if err != nil {
		return nil, false
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, claudeIndexMaxBytes))
	_ = f.Close()
	if rerr != nil {
		return nil, true
	}
	var idx struct {
		Entries []struct {
			SessionID   string `json:"sessionId"`
			ProjectPath string `json:"projectPath"`
			CustomTitle string `json:"customTitle"`
			Summary     string `json:"summary"`
			FirstPrompt string `json:"firstPrompt"`
		} `json:"entries"`
	}
	if json.Unmarshal(raw, &idx) != nil {
		return nil, true
	}
	out := make(map[string]claudeIndexRecord, len(idx.Entries))
	for _, e := range idx.Entries {
		if !IsValidSessionID(e.SessionID) {
			continue
		}
		out[e.SessionID] = claudeIndexRecord{
			workspace:   e.ProjectPath,
			customTitle: e.CustomTitle,
			summary:     e.Summary,
			firstPrompt: e.FirstPrompt,
		}
	}
	return out, true
}

func readClaudeListEntry(ctx context.Context, cand claudeCandidate, idx claudeIndexRecord, exactSecrets []string) (Session, bool) {
	root, err := openStoreSubRoot(cand.storeRootDir, "projects")
	if err != nil {
		return Session{}, false
	}
	defer func() { _ = root.Close() }()
	f, info, err := openRegularInRoot(root, cand.relPath)
	if err != nil {
		return Session{}, false
	}
	defer func() { _ = f.Close() }()

	s, ok := parseClaudeMetaStream(ctx, f, info.Size(), cand.sessionID, idx, exactSecrets, true)
	if !ok {
		return Session{}, false
	}
	s.UpdatedAt = cand.modTime
	return s, true
}

func isClaudeWhitelistedKind(kind []byte) bool {
	switch string(kind) {
	case "user", "assistant", "custom-title", "ai-title", "summary", "system":
		return true
	default:
		return false
	}
}

func isClaudeTitleKeywordLine(line []byte) bool {
	return bytes.Contains(line, []byte("custom-title")) ||
		bytes.Contains(line, []byte("ai-title")) ||
		bytes.Contains(line, []byte("summary"))
}

func parseClaudeMetaStream(ctx context.Context, r io.ReadSeeker, fileSize int64, sessionID string, idx claudeIndexRecord, exactSecrets []string, applyExclusions bool) (Session, bool) {
	if ctx != nil && ctx.Err() != nil {
		return Session{}, false
	}
	var (
		firstCWD, headLatestCWD, tailLatestCWD string
		headCustom, headAI, headSummary        string
		tailCustom, tailAI, tailSummary        string
		firstPrompt, lastSnippet, lastRole     string
		hasImageUser                           bool
		stats                                  sessionTurnStats
		headBody                               searchBodyBuilder
		tailTurns                              []string
	)

	hasTail := fileSize > jsonlHeadScanBytes
	headCap := searchBodyHeadCap(hasTail)
	tailCap := MaxSearchBodyRunes - headCap

	handleTitle := func(rec *claudeRawRecord, isTail bool) bool {
		switch rec.Type {
		case "custom-title":
			if t := SanitizeTitle(ScrubText(rec.CustomTitle, exactSecrets)); t != "" {
				if isTail {
					if tailCustom == "" {
						tailCustom = t
						return true
					}
				} else {
					headCustom = t
				}
			}
		case "ai-title":
			if t := SanitizeTitle(ScrubText(rec.AITitle, exactSecrets)); t != "" {
				if isTail {
					if tailAI == "" {
						tailAI = t
					}
				} else {
					headAI = t
				}
			}
		case "summary":
			if t := SanitizeTitle(ScrubText(rec.Summary, exactSecrets)); t != "" {
				if isTail {
					if tailSummary == "" {
						tailSummary = t
					}
				} else {
					headSummary = t
				}
			}
		}
		return false
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return Session{}, false
	}
	headEnd, herr := scanJSONLForwardCtx(ctx, r, jsonlHeadScanBytes, func(line []byte) bool {
		kind, ok := peekRecordKind(line)
		if !ok || !isClaudeWhitelistedKind(kind) {
			return true
		}
		var rec claudeRawRecord
		if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
			return true
		}
		if cwd := strings.TrimSpace(rec.CWD); cwd != "" {
			if firstCWD == "" {
				firstCWD = cwd
			}
			headLatestCWD = cwd
		}
		handleTitle(&rec, false)
		if rec.IsMeta || rec.IsCompactSummary {
			return true
		}
		if rec.Type != "user" && rec.Type != "assistant" {
			return true
		}
		role := cmp.Or(rec.Message.Role, rec.Type)
		if role != RoleUser && role != RoleAssistant {
			return true
		}
		text, _, hasImg := jsonlParseContentBlocks(rec.Message.Content)
		if role == RoleUser && hasImg {
			hasImageUser = true
		}
		unwrapped := cleanTurnText(text)
		if unwrapped == "" {
			return true
		}
		clean := CleanSnippet(ScrubText(unwrapped, exactSecrets), MaxSnippetRunes)
		if clean == "" {
			return true
		}
		if role == RoleUser {
			recordUserTurn(&stats, unwrapped)
			if shouldReplaceFirstPrompt(firstPrompt, clean) {
				firstPrompt = clean
			}
		} else {
			recordAssistantTurn(&stats, unwrapped)
		}
		updateLastTurn(&lastSnippet, &lastRole, clean, role)
		headBody.appendTurn(clean, firstPrompt, headCap)
		return true
	})

	if herr != nil && ctx != nil && ctx.Err() != nil {
		return Session{}, false
	}

	if fileSize > headEnd {
		var tailLastRole, tailLastSnippet string
		tailRunes := 0
		tailPos, terr := scanJSONLBackwardCtx(ctx, r, fileSize, headEnd, jsonlTailScanBytes, func(line []byte) bool {
			kind, ok := peekRecordKind(line)
			if !ok || !isClaudeWhitelistedKind(kind) {
				return true
			}
			var rec claudeRawRecord
			if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
				return true
			}
			if tailLatestCWD == "" {
				if cwd := strings.TrimSpace(rec.CWD); cwd != "" {
					tailLatestCWD = cwd
				}
			}
			handleTitle(&rec, true)
			if rec.IsMeta || rec.IsCompactSummary {
				return true
			}
			if rec.Type != "user" && rec.Type != "assistant" {
				return true
			}
			role := cmp.Or(rec.Message.Role, rec.Type)
			if role != RoleUser && role != RoleAssistant {
				return true
			}
			text, _, hasImg := jsonlParseContentBlocks(rec.Message.Content)
			if role == RoleUser && hasImg {
				hasImageUser = true
			}
			unwrapped := cleanTurnText(text)
			if unwrapped == "" {
				return true
			}
			clean := CleanSnippet(ScrubText(unwrapped, exactSecrets), MaxSnippetRunes)
			if clean == "" {
				return true
			}
			if role == RoleUser {
				recordUserTurn(&stats, unwrapped)
			} else {
				recordAssistantTurn(&stats, unwrapped)
			}
			if tailLastSnippet == "" || (isTrivialPingMessage(tailLastSnippet) && !isTrivialPingMessage(clean)) {
				tailLastSnippet = clean
				tailLastRole = role
			}
			if tailCap > 0 && tailRunes < tailCap && clean != firstPrompt && !isTrivialPingMessage(clean) {
				tailTurns = append(tailTurns, clean)
				tailRunes += len([]rune(clean)) + 1
			}
			return true
		})
		if terr != nil && ctx != nil && ctx.Err() != nil {
			return Session{}, false
		}
		if tailLastSnippet != "" {
			lastSnippet = tailLastSnippet
			lastRole = tailLastRole
		}

		// Phase 2 gap sweep [headEnd, tailPos): bounded by jsonlTitleGapScanBytes,
		// terminating early ONLY on user-authored custom-title or context cancellation.
		if tailPos > headEnd && tailCustom == "" {
			_, gerr := scanJSONLBackwardCtx(ctx, r, tailPos, headEnd, jsonlTitleGapScanBytes, func(line []byte) bool {
				if !isClaudeTitleKeywordLine(line) {
					return true
				}
				kind, ok := peekRecordKind(line)
				if !ok {
					return true
				}
				switch string(kind) {
				case "custom-title", "ai-title", "summary":
				default:
					return true
				}
				var rec claudeRawRecord
				if json.Unmarshal(line, &rec) != nil || rec.IsSidechain {
					return true
				}
				return !handleTitle(&rec, true)
			})
			if gerr != nil && ctx != nil && ctx.Err() != nil {
				return Session{}, false
			}
		}
	}

	// Merge index fallback values strictly below in-file records.
	if firstPrompt == "" && idx.firstPrompt != "" {
		if fp := CleanSnippet(ScrubText(idx.firstPrompt, exactSecrets), MaxSnippetRunes); fp != "" {
			firstPrompt = fp
			if stats.userTurnCount == 0 {
				recordUserTurn(&stats, cleanTurnText(idx.firstPrompt))
			}
		}
	}
	if firstPrompt == "" && hasImageUser && stats.assistantTurnCount > 0 {
		firstPrompt = claudeAttachmentMsg
		stats.hasSubstantiveUser = true
		if stats.userTurnCount == 0 {
			stats.userTurnCount = 1
		}
	}

	latestCustom := jsonlFirstNonEmpty(tailCustom, headCustom)
	latestAI := jsonlFirstNonEmpty(tailAI, headAI)
	latestSummary := jsonlFirstNonEmpty(tailSummary, headSummary)
	idxCustom := SanitizeTitle(ScrubText(idx.customTitle, exactSecrets))
	idxSummary := SanitizeTitle(ScrubText(idx.summary, exactSecrets))

	var title string
	var explicitTitle bool
	switch {
	case latestCustom != "":
		title = latestCustom
		explicitTitle = true
	case idxCustom != "":
		title = idxCustom
		explicitTitle = true
	default:
		title = jsonlFirstNonEmpty(latestAI, latestSummary, idxSummary, firstPrompt)
	}

	workspace := pickClaudeWorkspace(tailLatestCWD, headLatestCWD, firstCWD, idx.workspace)

	// Build SearchBody with head turns first, then chronological tail turns.
	var body searchBodyBuilder
	if hs := headBody.string(); hs != "" {
		body.appendTurn(hs, "", headCap)
	}
	for i := len(tailTurns) - 1; i >= 0; i-- {
		body.appendTurn(tailTurns[i], firstPrompt, MaxSearchBodyRunes)
	}

	s := Session{
		Harness:          "claude",
		SessionID:        sessionID,
		Workspace:        workspace,
		Title:            title,
		ExplicitTitle:    explicitTitle,
		FirstUserSnippet: firstPrompt,
		LastTurnRole:     lastRole,
		LastTurnSnippet:  lastSnippet,
		SearchBody:       body.string(),
	}
	if applyExclusions && isExcludedSession(s, stats) {
		return Session{}, false
	}
	return s, true
}

func pickClaudeWorkspace(tailLatest, headLatest, firstCWD, idxWorkspace string) string {
	for _, cand := range []string{tailLatest, headLatest, firstCWD, idxWorkspace} {
		clean := SanitizePath(cand)
		if clean != "" && jsonlDirExists(clean) {
			return clean
		}
	}
	for _, cand := range []string{tailLatest, headLatest, firstCWD, idxWorkspace} {
		if clean := SanitizePath(cand); clean != "" {
			return clean
		}
	}
	return ""
}

func parseClaudeTurns(ctx context.Context, r io.ReadSeeker, fileSize, maxBytes int64, exactSecrets []string) ([]Turn, error) {
	if _, err := seekJSONLTail(r, fileSize, jsonlMaxTailSeek); err != nil {
		return nil, err
	}
	var retained []Turn
	var retainedBytes int64
	appendTurn := func(role, rawText string, tools []string) {
		scrubbed := sanitizeTurnText(ScrubText(cleanTurnText(rawText), exactSecrets))
		if scrubbed == "" && len(tools) == 0 {
			return
		}
		retained = append(retained, Turn{Role: role, Text: scrubbed, ToolNames: tools})
		retainedBytes += int64(len(scrubbed))
		retained, retainedBytes = trimOldestRaw(retained, retainedBytes, maxBytes, func(t Turn) int64 {
			return int64(len(t.Text))
		})
	}
	_, err := scanJSONLForwardCtx(ctx, r, 0, func(line []byte) bool {
		if ctx.Err() != nil {
			return false
		}
		kind, ok := peekRecordKind(line)
		if !ok {
			return true
		}
		switch string(kind) {
		case "user", "assistant", "system":
		default:
			return true
		}
		var rec claudeRawRecord
		if json.Unmarshal(line, &rec) != nil || rec.IsMeta || rec.IsSidechain {
			return true
		}
		if rec.Type == "system" && rec.Subtype == "compact_boundary" {
			retained = retained[:0]
			retainedBytes = 0
			if summary := strings.TrimSpace(cmp.Or(rec.Summary, rec.Content)); summary != "" {
				appendTurn(RoleSummary, summary, nil)
			}
			return true
		}
		if rec.IsCompactSummary {
			retained = retained[:0]
			retainedBytes = 0
			text, _, _ := jsonlParseContentBlocks(rec.Message.Content)
			if summary := strings.TrimSpace(jsonlFirstNonEmpty(text, rec.Summary, rec.Content)); summary != "" {
				appendTurn(RoleSummary, summary, nil)
			}
			return true
		}
		if rec.Type != RoleUser && rec.Type != RoleAssistant {
			return true
		}
		role := cmp.Or(rec.Message.Role, rec.Type)
		if role != RoleUser && role != RoleAssistant {
			return true
		}
		text, tools, _ := jsonlParseContentBlocks(rec.Message.Content)
		appendTurn(role, text, tools)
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

func jsonlParseContentBlocks(raw json.RawMessage) (text string, tools []string, hasImage bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "", nil, false
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return strings.TrimSpace(s), nil, false
		}
		return "", nil, false
	}
	if trimmed[0] != '[' {
		return "", nil, false
	}
	var blocks []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Name     string `json:"name"`
		ToolName string `json:"toolName"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return "", nil, false
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text", "output_text", "":
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		case "tool_use", "toolCall", "tool_call":
			if name := strings.TrimSpace(cmp.Or(b.Name, b.ToolName)); name != "" {
				tools = jsonlAppendUnique(tools, name)
			}
		case "image", "image_url":
			hasImage = true
		}
	}
	return strings.Join(parts, "\n"), tools, hasImage
}

func jsonlAppendUnique(dst []string, val string) []string {
	if slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}

func jsonlFirstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func openStoreSubRoot(rootDir, sub string) (*os.Root, error) {
	base, err := openStoreRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	info, err := base.Lstat(sub)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("%w: %q", errSymlinkOrNonDir, sub)
	}
	return base.OpenRoot(sub)
}

func jsonlDirExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func trimOldestRaw[T any](retained []T, retainedBytes, maxBytes int64, sizeFn func(T) int64) ([]T, int64) {
	if maxBytes <= 0 || retainedBytes <= maxBytes || len(retained) <= 1 {
		return retained, retainedBytes
	}
	var zero T
	for len(retained) > 1 && retainedBytes > maxBytes {
		retainedBytes -= sizeFn(retained[0])
		retained[0] = zero
		retained = retained[1:]
	}
	return retained, retainedBytes
}

func jsonlTrimOldestTurns(turns []Turn, maxBytes int64) []Turn {
	if maxBytes <= 0 || len(turns) <= 1 {
		return turns
	}
	var total int64
	for _, t := range turns {
		total += int64(len(t.Text))
	}
	if total <= maxBytes {
		return turns
	}
	start := 0
	for start < len(turns)-1 && total > maxBytes {
		total -= int64(len(turns[start].Text))
		start++
	}
	return slices.Clone(turns[start:])
}
