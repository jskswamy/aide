package conversation

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

type piProvider struct{}

func (piProvider) Name() string { return "pi" }

func (piProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
	return piOMPList(ctx, "pi", false, store, opts)
}

func (piProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
	return piOMPReadTurns(ctx, false, store, id, opts)
}

func (piProvider) LookupMeta(ctx context.Context, store Store, ids map[string]struct{}, opts MetaOptions) (map[string]SessionMeta, int, error) {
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

	candidates := collectPiOMPCandidates(ctx, store.Roots)
	filesScanned := 0
	for _, cand := range candidates {
		if ctx.Err() != nil || len(remaining) == 0 || filesScanned >= budget {
			break
		}
		var matchedID string
		for id := range remaining {
			if piOMPFilenameMatchesID(cand.fileName, id) {
				matchedID = id
				break
			}
		}
		if matchedID == "" {
			continue
		}
		filesScanned++
		s, _, ok := readPiOMPListEntry(ctx, cand, "pi", false, opts.ExactSecrets, false)
		if !ok {
			continue
		}
		resolved[matchedID] = SessionMeta{
			Workspace: s.Workspace,
			Title:     s.Title,
		}
		delete(remaining, matchedID)
	}
	return resolved, filesScanned, nil
}

type piOMPCandidate struct {
	rootDir   string
	relPath   string
	fileName  string
	sessionID string
	modTime   time.Time
}

type piOMPRawRecord struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	CWD     string `json:"cwd"`
	Name    string `json:"name"`
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Message struct {
		Role       string          `json:"role"`
		StopReason string          `json:"stopReason"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

func piOMPList(ctx context.Context, harnessName string, isOMP bool, store Store, opts ProviderListOptions) (ProviderListResult, error) {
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

	candidates := collectPiOMPCandidates(ctx, store.Roots)
	slices.SortFunc(candidates, func(a, b piOMPCandidate) int {
		if c := b.modTime.Compare(a.modTime); c != 0 {
			return c
		}
		if c := cmp.Compare(a.rootDir, b.rootDir); c != 0 {
			return c
		}
		return cmp.Compare(a.relPath, b.relPath)
	})
	if len(candidates) > maxRaw {
		res.Truncated = true
		candidates = candidates[:maxRaw]
	}

	// For OMP, keep stats for any session lacking an in-file title so history.db
	// fallback can resolve explicit titles before applying exclusion rules.
	type pendingItem struct {
		session Session
		stats   sessionTurnStats
		rootDir string
	}
	var pending []pendingItem
	var warnings []string

	accepted := make([]Session, 0, min(len(candidates), maxSessions))
	for _, cand := range candidates {
		if ctx.Err() != nil {
			break
		}
		if !isOMP && len(accepted) >= maxSessions {
			res.Truncated = true
			break
		}
		res.ScannedRecords++
		s, stats, ok := readPiOMPListEntry(ctx, cand, harnessName, isOMP, opts.ExactSecrets, !isOMP)
		if !ok {
			continue
		}
		if !wsFilter(s.Workspace) {
			continue
		}
		if isOMP {
			pending = append(pending, pendingItem{session: s, stats: stats, rootDir: cand.rootDir})
			continue
		}
		accepted = append(accepted, s)
	}

	if isOMP && len(pending) > 0 {
		// Group missing-title session IDs by OMP root dir to query history.db once per root.
		missingByRoot := make(map[string]map[string]struct{})
		for _, item := range pending {
			if !item.session.ExplicitTitle {
				set := missingByRoot[item.rootDir]
				if set == nil {
					set = make(map[string]struct{})
					missingByRoot[item.rootDir] = set
				}
				set[item.session.SessionID] = struct{}{}
			}
		}
		dbTitlesByRoot := make(map[string]map[string]string, len(missingByRoot))
		for rootDir, ids := range missingByRoot {
			titles, w := loadOMPHistoryTitles(ctx, rootDir, ids)
			if w != "" {
				warnings = append(warnings, w)
			}
			if len(titles) > 0 {
				dbTitlesByRoot[rootDir] = titles
			}
		}
		for _, item := range pending {
			s := item.session
			if !s.ExplicitTitle {
				if rawTitle, ok := dbTitlesByRoot[item.rootDir][s.SessionID]; ok {
					if t := SanitizeTitle(ScrubText(rawTitle, opts.ExactSecrets)); t != "" {
						s.Title = t
						s.ExplicitTitle = true
					}
				}
			}
			if isExcludedSession(s, item.stats) {
				continue
			}
			if len(accepted) >= maxSessions {
				res.Truncated = true
				break
			}
			accepted = append(accepted, s)
		}
	}

	res.Sessions = accepted
	if len(warnings) > 0 {
		res.Warnings = warnings
	}
	return res, nil
}

func collectPiOMPCandidates(ctx context.Context, roots []string) []piOMPCandidate {
	var out []piOMPCandidate
	seen := make(map[string]struct{})
	for _, rootDir := range roots {
		if ctx.Err() != nil {
			break
		}
		root, err := openStoreSubRoot(rootDir, "sessions")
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
			// Depth-2 regular files only: ignores <session>/<run>/run-0/session.jsonl
			// and subagent-artifacts/*.jsonl.
			if pe.Name() == "subagent-artifacts" {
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
				if !fe.Type().IsRegular() || !strings.HasSuffix(fe.Name(), ".jsonl") {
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
				stem := strings.TrimSuffix(fe.Name(), ".jsonl")
				out = append(out, piOMPCandidate{
					rootDir:   rootDir,
					relPath:   rel,
					fileName:  fe.Name(),
					sessionID: stem,
					modTime:   info.ModTime(),
				})
			}
		}
		_ = root.Close()
	}
	return out
}

func piOMPFilenameMatchesID(fileName, id string) bool {
	if !strings.HasSuffix(fileName, ".jsonl") || id == "" {
		return false
	}
	stem := strings.TrimSuffix(fileName, ".jsonl")
	return stem == id || strings.HasSuffix(stem, "_"+id) || strings.HasSuffix(stem, "-"+id)
}

func isPiOMPWhitelistedKind(kind []byte, isOMP bool) bool {
	switch string(kind) {
	case "session", "message":
		return true
	case "session_info":
		return !isOMP
	case "title", "title_change":
		return isOMP
	default:
		return false
	}
}

func isPiOMPTitleKeywordLine(line []byte, isOMP bool) bool {
	if isOMP {
		return bytes.Contains(line, []byte("title_change")) || bytes.Contains(line, []byte(`"title"`))
	}
	return bytes.Contains(line, []byte("session_info"))
}

func piOMPIsSkillOnly(rawText string) bool {
	trimmed := strings.TrimSpace(rawText)
	if trimmed == "" || !strings.ContainsRune(trimmed, '<') {
		return false
	}
	stripped := piSkillBlockRE.ReplaceAllString(trimmed, "")
	return strings.TrimSpace(stripped) == "" && piSkillBlockRE.MatchString(trimmed)
}

func readPiOMPListEntry(ctx context.Context, cand piOMPCandidate, harnessName string, isOMP bool, exactSecrets []string, applyExclusions bool) (Session, sessionTurnStats, bool) {
	root, err := openStoreSubRoot(cand.rootDir, "sessions")
	if err != nil {
		return Session{}, sessionTurnStats{}, false
	}
	defer func() { _ = root.Close() }()
	f, info, err := openRegularInRoot(root, cand.relPath)
	if err != nil {
		return Session{}, sessionTurnStats{}, false
	}
	defer func() { _ = f.Close() }()

	s, stats, ok := parsePiOMPMetaStream(ctx, f, info.Size(), harnessName, cand.sessionID, isOMP, exactSecrets, applyExclusions)
	if !ok {
		return Session{}, sessionTurnStats{}, false
	}
	s.UpdatedAt = cand.modTime
	return s, stats, true
}

func parsePiOMPMetaStream(ctx context.Context, r io.ReadSeeker, fileSize int64, harnessName, fallbackID string, isOMP bool, exactSecrets []string, applyExclusions bool) (Session, sessionTurnStats, bool) {
	if ctx != nil && ctx.Err() != nil {
		return Session{}, sessionTurnStats{}, false
	}
	var (
		sessionID, workspace                string
		headInfoName, tailInfoName          string
		line0Title, headTitleChange         string
		tailTitleChange                     string
		firstPrompt, lastSnippet, lastRole  string
		stats                               sessionTurnStats
		headBody                            searchBodyBuilder
		tailTurns                           []string
		lineNum                             int
		pendingSkillUser                    *struct {
			raw   string
			clean string
		}
	)

	hasTail := fileSize > jsonlHeadScanBytes
	headCap := searchBodyHeadCap(hasTail)
	tailCap := MaxSearchBodyRunes - headCap

	flushPendingSkill := func() {
		if pendingSkillUser == nil {
			return
		}
		recordUserTurn(&stats, pendingSkillUser.raw)
		if shouldReplaceFirstPrompt(firstPrompt, pendingSkillUser.clean) {
			firstPrompt = pendingSkillUser.clean
		}
		updateLastTurn(&lastSnippet, &lastRole, pendingSkillUser.clean, RoleUser)
		headBody.appendTurn(pendingSkillUser.clean, firstPrompt, headCap)
		pendingSkillUser = nil
	}

	handleTitle := func(rec *piOMPRawRecord, isTail bool, isLine0 bool) bool {
		if isOMP {
			switch rec.Type {
			case "title_change":
				if t := SanitizeTitle(ScrubText(strings.TrimSpace(cmp.Or(rec.Title, rec.Name)), exactSecrets)); t != "" {
					if isTail {
						if tailTitleChange == "" {
							tailTitleChange = t
							return true
						}
					} else {
						headTitleChange = t
					}
				}
			case "title":
				if isLine0 {
					if t := SanitizeTitle(ScrubText(strings.TrimSpace(cmp.Or(rec.Title, rec.Name)), exactSecrets)); t != "" {
						line0Title = t
					}
				}
			}
			return false
		}
		if rec.Type == "session_info" {
			if t := SanitizeTitle(ScrubText(strings.TrimSpace(rec.Name), exactSecrets)); t != "" {
				if isTail {
					if tailInfoName == "" {
						tailInfoName = t
						return true
					}
				} else {
					headInfoName = t
				}
			}
		}
		return false
	}

	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return Session{}, sessionTurnStats{}, false
	}
	headEnd, herr := scanJSONLForwardCtx(ctx, r, jsonlHeadScanBytes, func(line []byte) bool {
		curLine := lineNum
		lineNum++
		kind, ok := peekRecordKind(line)
		if !ok || !isPiOMPWhitelistedKind(kind, isOMP) {
			return true
		}
		var rec piOMPRawRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		switch rec.Type {
		case "session":
			if sessionID == "" && strings.TrimSpace(rec.ID) != "" {
				sessionID = strings.TrimSpace(rec.ID)
			}
			if workspace == "" && strings.TrimSpace(rec.CWD) != "" {
				workspace = strings.TrimSpace(rec.CWD)
			}
		case "session_info", "title", "title_change":
			handleTitle(&rec, false, curLine == 0)
		case "message":
			role := rec.Message.Role
			if role != RoleUser && role != RoleAssistant {
				return true
			}
			rawText, _, _ := jsonlParseContentBlocks(rec.Message.Content)
			unwrapped := cleanTurnText(rawText)
			// Check aborted <skill> bump rule.
			if role == RoleAssistant && pendingSkillUser != nil && rec.Message.StopReason == "aborted" && unwrapped == "" {
				pendingSkillUser = nil
				return true
			}
			flushPendingSkill()
			if unwrapped == "" {
				return true
			}
			clean := CleanSnippet(ScrubText(unwrapped, exactSecrets), MaxSnippetRunes)
			if clean == "" {
				return true
			}
			if role == RoleUser && piOMPIsSkillOnly(rawText) {
				pendingSkillUser = &struct {
					raw   string
					clean string
				}{raw: unwrapped, clean: clean}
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
		}
		return true
	})
	if herr != nil && ctx != nil && ctx.Err() != nil {
		return Session{}, sessionTurnStats{}, false
	}
	flushPendingSkill()

	if fileSize > headEnd {
		var (
			tailLastRole, tailLastSnippet string
			tailRunes                     int
			sawAbortedEmptyAssistant      bool
		)
		tailPos, terr := scanJSONLBackwardCtx(ctx, r, fileSize, headEnd, jsonlTailScanBytes, func(line []byte) bool {
			kind, ok := peekRecordKind(line)
			if !ok || !isPiOMPWhitelistedKind(kind, isOMP) {
				return true
			}
			var rec piOMPRawRecord
			if json.Unmarshal(line, &rec) != nil {
				return true
			}
			switch rec.Type {
			case "session":
				if sessionID == "" && strings.TrimSpace(rec.ID) != "" {
					sessionID = strings.TrimSpace(rec.ID)
				}
				if workspace == "" && strings.TrimSpace(rec.CWD) != "" {
					workspace = strings.TrimSpace(rec.CWD)
				}
			case "session_info", "title", "title_change":
				handleTitle(&rec, true, false)
			case "message":
				role := rec.Message.Role
				if role != RoleUser && role != RoleAssistant {
					return true
				}
				rawText, _, _ := jsonlParseContentBlocks(rec.Message.Content)
				unwrapped := cleanTurnText(rawText)
				if role == RoleAssistant && unwrapped == "" {
					sawAbortedEmptyAssistant = rec.Message.StopReason == "aborted"
					return true
				}
				if role == RoleUser && sawAbortedEmptyAssistant && piOMPIsSkillOnly(rawText) {
					sawAbortedEmptyAssistant = false
					return true
				}
				sawAbortedEmptyAssistant = false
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
			}
			return true
		})
		if terr != nil && ctx != nil && ctx.Err() != nil {
			return Session{}, sessionTurnStats{}, false
		}
		if tailLastSnippet != "" {
			lastSnippet = tailLastSnippet
			lastRole = tailLastRole
		}

		// Phase 2 gap sweep [headEnd, tailPos): bounded by jsonlTitleGapScanBytes,
		// stopping early ONLY on user-authored rename records or context cancellation.
		needGap := (!isOMP && tailInfoName == "") || (isOMP && tailTitleChange == "")
		if tailPos > headEnd && needGap {
			_, gerr := scanJSONLBackwardCtx(ctx, r, tailPos, headEnd, jsonlTitleGapScanBytes, func(line []byte) bool {
				if !isPiOMPTitleKeywordLine(line, isOMP) {
					return true
				}
				kind, ok := peekRecordKind(line)
				if !ok || !isPiOMPWhitelistedKind(kind, isOMP) {
					return true
				}
				var rec piOMPRawRecord
				if json.Unmarshal(line, &rec) != nil {
					return true
				}
				return !handleTitle(&rec, true, false)
			})
			if gerr != nil && ctx != nil && ctx.Err() != nil {
				return Session{}, sessionTurnStats{}, false
			}
		}
	}

	if !IsValidSessionID(sessionID) {
		sessionID = fallbackID
	}
	if !IsValidSessionID(sessionID) {
		return Session{}, sessionTurnStats{}, false
	}

	var title string
	var explicitTitle bool
	if isOMP {
		explicit := jsonlFirstNonEmpty(tailTitleChange, headTitleChange, line0Title)
		if explicit != "" {
			title = explicit
			explicitTitle = true
		} else {
			title = firstPrompt
		}
	} else {
		explicit := jsonlFirstNonEmpty(tailInfoName, headInfoName)
		if explicit != "" {
			title = explicit
			explicitTitle = true
		} else {
			title = firstPrompt
		}
	}

	var body searchBodyBuilder
	if hs := headBody.string(); hs != "" {
		body.appendTurn(hs, "", headCap)
	}
	for i := len(tailTurns) - 1; i >= 0; i-- {
		body.appendTurn(tailTurns[i], firstPrompt, MaxSearchBodyRunes)
	}

	s := Session{
		Harness:          harnessName,
		SessionID:        sessionID,
		Workspace:        SanitizePath(workspace),
		Title:            title,
		ExplicitTitle:    explicitTitle,
		FirstUserSnippet: firstPrompt,
		LastTurnRole:     lastRole,
		LastTurnSnippet:  lastSnippet,
		SearchBody:       body.string(),
	}
	if applyExclusions && isExcludedSession(s, stats) {
		return Session{}, stats, false
	}
	return s, stats, true
}

func piOMPReadTurns(ctx context.Context, isOMP bool, store Store, id string, opts ReadOptions) ([]Turn, error) {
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

	candidates := collectPiOMPCandidates(ctx, store.Roots)
	var matched *piOMPCandidate
	for i := range candidates {
		c := &candidates[i]
		if piOMPFilenameMatchesID(c.fileName, id) {
			matched = c
			break
		}
	}
	if matched == nil {
		// Fall back to checking session header id inside candidates.
		for i := range candidates {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			c := &candidates[i]
			if piOMPHeaderMatchesID(ctx, c.rootDir, c.relPath, id) {
				matched = c
				break
			}
		}
	}
	if matched == nil {
		return nil, nil
	}

	root, err := openStoreSubRoot(matched.rootDir, "sessions")
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, info, err := openRegularInRoot(root, matched.relPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	if opts.RejectOversized && info.Size() > maxBytes {
		return nil, fmt.Errorf("conversation: transcript exceeds max input bytes (%d > %d)", info.Size(), maxBytes)
	}
	return parsePiOMPTurns(ctx, f, info.Size(), maxBytes, isOMP, opts.ExactSecrets)
}

func piOMPHeaderMatchesID(ctx context.Context, rootDir, relPath, id string) bool {
	root, err := openStoreSubRoot(rootDir, "sessions")
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	f, _, err := openRegularInRoot(root, relPath)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var matched bool
	linesChecked := 0
	_, _ = scanJSONLForwardCtx(ctx, f, jsonlChunkBytes, func(line []byte) bool {
		linesChecked++
		kind, ok := peekRecordKind(line)
		if !ok {
			return false
		}
		switch string(kind) {
		case "title", "title_change":
			return linesChecked < 4
		case "session":
			var hdr struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(line, &hdr) == nil && strings.TrimSpace(hdr.ID) == id {
				matched = true
			}
			return false
		default:
			return false
		}
	})
	return matched
}

func parsePiOMPTurns(ctx context.Context, r io.ReadSeeker, fileSize, maxBytes int64, isOMP bool, exactSecrets []string) ([]Turn, error) {
	if _, err := seekJSONLTail(r, fileSize, jsonlMaxTailSeek); err != nil {
		return nil, err
	}
	var retained []Turn
	var retainedBytes int64
	var pendingSkill *Turn
	appendTurn := func(t Turn) {
		if t.Text == "" && len(t.ToolNames) == 0 {
			return
		}
		retained = append(retained, t)
		retainedBytes += int64(len(t.Text))
		retained, retainedBytes = trimOldestRaw(retained, retainedBytes, maxBytes, func(cur Turn) int64 {
			return int64(len(cur.Text))
		})
	}
	flushPendingSkill := func() {
		if pendingSkill == nil {
			return
		}
		t := *pendingSkill
		pendingSkill = nil
		appendTurn(t)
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
		case "compaction", "branch_summary", "message":
		default:
			return true
		}
		var rec piOMPRawRecord
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if rec.Type == "compaction" || (isOMP && rec.Type == "branch_summary") {
			pendingSkill = nil
			retained = retained[:0]
			retainedBytes = 0
			if s := strings.TrimSpace(rec.Summary); s != "" {
				scrubbed := sanitizeTurnText(ScrubText(cleanTurnText(s), exactSecrets))
				appendTurn(Turn{Role: RoleSummary, Text: scrubbed})
			}
			return true
		}
		if rec.Type != "message" {
			return true
		}
		role := rec.Message.Role
		if role != RoleUser && role != RoleAssistant {
			return true
		}
		rawText, tools, _ := jsonlParseContentBlocks(rec.Message.Content)
		unwrapped := cleanTurnText(rawText)
		if role == RoleAssistant && rec.Message.StopReason == "aborted" && unwrapped == "" && len(tools) == 0 {
			pendingSkill = nil
			return true
		}
		flushPendingSkill()
		scrubbed := sanitizeTurnText(ScrubText(unwrapped, exactSecrets))
		if scrubbed == "" && len(tools) == 0 {
			return true
		}
		t := Turn{Role: role, Text: scrubbed, ToolNames: tools}
		if role == RoleUser && piOMPIsSkillOnly(rawText) {
			pendingSkill = &t
			return true
		}
		appendTurn(t)
		return true
	})
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	flushPendingSkill()

	return jsonlTrimOldestTurns(retained, maxBytes), nil
}
