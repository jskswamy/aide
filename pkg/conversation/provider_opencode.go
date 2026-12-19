package conversation

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	opencodeSQLBatchSize       = 100
	opencodeListBatchSize      = 64
	opencodeListHeadTailMsgs   = 16
	opencodeListMaxPartsPerMsg = 16
	opencodeListMaxDataBytes   = 8 << 10
)

type opencodeProvider struct{}

func (opencodeProvider) Name() string { return "opencode" }

type opencodeSessionRow struct {
	id          string
	directory   string
	worktree    string
	title       string
	timeUpdated int64
}

type opencodeMessageRow struct {
	sessionID string
	messageID string
	msgType   string
	seq       int64
	data      string
}

type opencodePartRow struct {
	sessionID string
	messageID string
	partType  string
	ordinal   int64
	data      string
}

func (opencodeProvider) List(ctx context.Context, store Store, opts ProviderListOptions) (ProviderListResult, error) {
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

	for _, dbPath := range store.DBPaths {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if strings.TrimSpace(dbPath) == "" {
			continue
		}
		rootDir := filepath.Dir(dbPath)
		baseName := filepath.Base(dbPath)

		var dbTruncated bool
		var missingV2 bool
		done := false

		err := withReadOnlySQLite(ctx, rootDir, baseName, func(qctx context.Context, db *sql.DB) error {
			hasV2, herr := opencodeHasSessionV2(qctx, db)
			if herr != nil {
				return herr
			}
			if !hasV2 {
				missingV2 = true
				return nil
			}

			rows, qtrunc, qerr := opencodeQuerySessions(qctx, db, maxRaw)
			if qerr != nil {
				return qerr
			}
			dbTruncated = qtrunc
			if len(rows) == 0 {
				return nil
			}

			for start := 0; start < len(rows) && !done; start += opencodeListBatchSize {
				if qctx.Err() != nil {
					return qctx.Err()
				}
				end := min(start+opencodeListBatchSize, len(rows))
				batch := rows[start:end]

				validIDs := make([]string, 0, len(batch))
				for _, row := range batch {
					if IsValidSessionID(row.id) {
						validIDs = append(validIDs, row.id)
					}
				}
				var locs map[string]opencodeMessageRow
				if len(validIDs) > 0 {
					locs, qerr = opencodeQueryListLocations(qctx, db, validIDs)
					if qerr != nil {
						return qerr
					}
				}

				candidateIDs := make([]string, 0, len(validIDs))
				candidateSet := make(map[string]struct{}, len(validIDs))
				for _, row := range batch {
					if !IsValidSessionID(row.id) {
						continue
					}
					if opts.WorkspaceFilter != nil {
						effWS := SanitizePath(cmp.Or(strings.TrimSpace(row.directory), strings.TrimSpace(row.worktree)))
						if loc, hasLoc := locs[row.id]; hasLoc {
							if switched := opencodeParseLocationDir(loc.data); switched != "" {
								effWS = switched
							}
						}
						if effWS != "" && !opts.WorkspaceFilter(effWS) {
							continue
						}
					}
					candidateIDs = append(candidateIDs, row.id)
					candidateSet[row.id] = struct{}{}
				}

				var msgs map[string][]opencodeMessageRow
				var parts map[string][]opencodePartRow
				if len(candidateIDs) > 0 {
					msgs, qerr = opencodeQueryListMessages(qctx, db, candidateIDs, opts.ExactSecrets)
					if qerr != nil {
						return qerr
					}
					for _, id := range candidateIDs {
						if loc, hasLoc := locs[id]; hasLoc {
							msgs[id] = append(msgs[id], loc)
						}
					}
					msgIDs := opencodeCollectMessageIDs(msgs)
					if len(msgIDs) > 0 {
						parts, qerr = opencodeQueryListTextParts(qctx, db, msgIDs, opts.ExactSecrets)
						if qerr != nil {
							return qerr
						}
					}
				}

				for i, row := range batch {
					if qctx.Err() != nil {
						return qctx.Err()
					}
					res.ScannedRecords++

					if _, ok := candidateSet[row.id]; !ok {
						continue
					}
					sess, ok := opencodeBuildSession(row, msgs[row.id], parts[row.id], opts.ExactSecrets)
					if !ok {
						continue
					}
					if !wsFilter(sess.Workspace) {
						continue
					}
					if len(res.Sessions) >= maxSessions {
						res.Truncated = true
						done = true
						break
					}
					res.Sessions = append(res.Sessions, sess)
					if len(res.Sessions) == maxSessions && start+i+1 < len(rows) {
						res.Truncated = true
						done = true
						break
					}
				}
			}
			return nil
		})
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return res, err
			}
			res.Warnings = append(res.Warnings, fmt.Sprintf("opencode db %q: %s", baseName, err.Error()))
			continue
		}
		if missingV2 {
			res.Warnings = append(res.Warnings, fmt.Sprintf("opencode db %q missing session_v2 table", baseName))
			continue
		}
		if dbTruncated {
			res.Truncated = true
		}
	}

	return res, nil
}

func (opencodeProvider) ReadTurns(ctx context.Context, store Store, id string, opts ReadOptions) ([]Turn, error) {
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

	var lastErr error
	for _, dbPath := range store.DBPaths {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if strings.TrimSpace(dbPath) == "" {
			continue
		}
		var found bool
		var turns []Turn

		err := withReadOnlySQLite(ctx, filepath.Dir(dbPath), filepath.Base(dbPath), func(qctx context.Context, db *sql.DB) error {
			hasV2, herr := opencodeHasSessionV2(qctx, db)
			if herr != nil || !hasV2 {
				return herr
			}
			var check string
			if qerr := db.QueryRowContext(qctx, `SELECT id FROM session_v2 WHERE id = ? LIMIT 1`, id).Scan(&check); qerr != nil {
				if errors.Is(qerr, sql.ErrNoRows) {
					return nil
				}
				return qerr
			}
			found = true

			var qerr error
			turns, qerr = opencodeReadTurnsBounded(qctx, db, id, maxBytes, opts.RejectOversized, opts.ExactSecrets)
			return qerr
		})
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if opts.RejectOversized && errors.Is(err, errOversizedSession) {
				return nil, err
			}
			lastErr = err
			continue
		}
		if !found {
			continue
		}
		return turns, nil
	}
	return nil, lastErr
}

func opencodeHasSessionV2(ctx context.Context, db *sql.DB) (bool, error) {
	var one int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type='table' AND name='session_v2' LIMIT 1`).Scan(&one)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func opencodeQuerySessions(ctx context.Context, db *sql.DB, maxRaw int) ([]opencodeSessionRow, bool, error) {
	const q = `SELECT s.id, COALESCE(s.directory, ''), COALESCE(p.worktree, ''), COALESCE(s.title, ''), COALESCE(s.time_updated, 0)
FROM session_v2 s
LEFT JOIN project p ON s.project_id = p.id
WHERE (s.parent_id IS NULL OR s.parent_id = '')
  AND s.time_archived IS NULL
ORDER BY s.time_updated DESC, s.id ASC
LIMIT ?`
	rows, err := db.QueryContext(ctx, q, maxRaw+1)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = rows.Close() }()

	var out []opencodeSessionRow
	for rows.Next() {
		var r opencodeSessionRow
		if serr := rows.Scan(&r.id, &r.directory, &r.worktree, &r.title, &r.timeUpdated); serr != nil {
			return nil, false, serr
		}
		r.id = strings.TrimSpace(r.id)
		if r.id != "" {
			out = append(out, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	truncated := len(out) > maxRaw
	if truncated {
		out = out[:maxRaw]
	}
	return out, truncated, nil
}

func opencodeQueryListLocations(ctx context.Context, db *sql.DB, ids []string) (map[string]opencodeMessageRow, error) {
	out := make(map[string]opencodeMessageRow, len(ids))
	for start := 0; start < len(ids); start += opencodeSQLBatchSize {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		end := min(start+opencodeSQLBatchSize, len(ids))
		batch := ids[start:end]
		placeholders, args := opencodePlaceholders(batch)
		// Fetch only the latest location-switched event per session so workspace
		// filtering evaluates the effective workspace before loading messages/parts.
		// #nosec G202 -- placeholders are strictly static "?" markers
		locQuery := `SELECT session_id, id, type, seq, COALESCE(data, '')
FROM (
	SELECT session_id, id, type, seq, data,
		ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY seq DESC, id DESC) AS rn_desc
	FROM session_message
	WHERE session_id IN (` + placeholders + `)
	  AND type = 'location-switched'
)
WHERE rn_desc = 1
ORDER BY session_id ASC, seq ASC, id ASC`
		locRows, err := db.QueryContext(ctx, locQuery, args...)
		if err != nil {
			return nil, err
		}
		for locRows.Next() {
			var r opencodeMessageRow
			if serr := locRows.Scan(&r.sessionID, &r.messageID, &r.msgType, &r.seq, &r.data); serr != nil {
				_ = locRows.Close()
				return nil, serr
			}
			out[r.sessionID] = r
		}
		if err := locRows.Err(); err != nil {
			_ = locRows.Close()
			return nil, err
		}
		_ = locRows.Close()
	}
	return out, nil
}

func opencodeQueryListMessages(ctx context.Context, db *sql.DB, ids []string, exactSecrets []string) (map[string][]opencodeMessageRow, error) {
	out := make(map[string][]opencodeMessageRow, len(ids))
	for start := 0; start < len(ids); start += opencodeSQLBatchSize {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		end := min(start+opencodeSQLBatchSize, len(ids))
		batch := ids[start:end]
		placeholders, args := opencodePlaceholders(batch)
		// Bound retained user/assistant rows to head + tail per session so List never
		// loads full unbounded histories; ReadTurns still fetches every message.
		msgArgs := append(slices.Clone(args), opencodeListHeadTailMsgs, opencodeListHeadTailMsgs)
		// #nosec G202 -- placeholders are strictly static "?" markers
		query := `SELECT session_id, id, type, seq, COALESCE(data, '')
FROM (
	SELECT session_id, id, type, seq, data,
		ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY seq ASC, id ASC) AS rn_asc,
		ROW_NUMBER() OVER (PARTITION BY session_id ORDER BY seq DESC, id DESC) AS rn_desc
	FROM session_message
	WHERE session_id IN (` + placeholders + `)
	  AND type IN ('user', 'assistant')
)
WHERE rn_asc <= ? OR rn_desc <= ?
ORDER BY session_id ASC, seq ASC, id ASC`
		rows, err := db.QueryContext(ctx, query, msgArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var r opencodeMessageRow
			if serr := rows.Scan(&r.sessionID, &r.messageID, &r.msgType, &r.seq, &r.data); serr != nil {
				_ = rows.Close()
				return nil, serr
			}
			if len(r.data) > opencodeListMaxDataBytes {
				r.data = opencodeCompactListMessageData(r.data, opencodeListMaxDataBytes, exactSecrets)
			}
			out[r.sessionID] = append(out[r.sessionID], r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func opencodeCollectMessageIDs(msgs map[string][]opencodeMessageRow) []string {
	var ids []string
	seen := make(map[string]struct{})
	for _, list := range msgs {
		for _, m := range list {
			if m.msgType != "user" && m.msgType != "assistant" {
				continue
			}
			if _, ok := seen[m.messageID]; ok {
				continue
			}
			seen[m.messageID] = struct{}{}
			ids = append(ids, m.messageID)
		}
	}
	return ids
}

func opencodeQueryListTextParts(ctx context.Context, db *sql.DB, msgIDs []string, exactSecrets []string) (map[string][]opencodePartRow, error) {
	out := make(map[string][]opencodePartRow)
	for start := 0; start < len(msgIDs); start += opencodeSQLBatchSize {
		if ctx.Err() != nil {
			return out, ctx.Err()
		}
		end := min(start+opencodeSQLBatchSize, len(msgIDs))
		batch := msgIDs[start:end]
		placeholders, args := opencodePlaceholders(batch)
		partArgs := append(slices.Clone(args), opencodeListMaxPartsPerMsg)
		// #nosec G202 -- placeholders are strictly static "?" markers
		query := `SELECT session_id, message_id, ordinal, COALESCE(data, '')
FROM (
	SELECT session_id, message_id, ordinal, data,
		ROW_NUMBER() OVER (PARTITION BY session_id, message_id ORDER BY ordinal ASC) AS rn
	FROM session_part
	WHERE message_id IN (` + placeholders + `)
	  AND type = 'text'
)
WHERE rn <= ?
ORDER BY session_id ASC, message_id ASC, ordinal ASC`
		rows, err := db.QueryContext(ctx, query, partArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var r opencodePartRow
			r.partType = "text"
			if serr := rows.Scan(&r.sessionID, &r.messageID, &r.ordinal, &r.data); serr != nil {
				_ = rows.Close()
				return nil, serr
			}
			if len(r.data) > opencodeListMaxDataBytes {
				r.data = opencodeCompactListPartData(r.data, opencodeListMaxDataBytes, exactSecrets)
			}
			out[r.sessionID] = append(out[r.sessionID], r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()
	}
	return out, nil
}

func opencodeCompactListMessageData(raw string, maxBytes int, exactSecrets []string) string {
	var md struct {
		Text    string `json:"text,omitempty"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text,omitempty"`
		} `json:"content,omitempty"`
	}
	if json.Unmarshal([]byte(raw), &md) != nil {
		return ""
	}
	if md.Text != "" {
		md.Text = opencodeTruncateListText(md.Text, maxBytes, exactSecrets)
	}
	if len(md.Content) > 0 {
		remaining := maxBytes
		kept := md.Content[:0]
		for _, item := range md.Content {
			if item.Type != "text" || item.Text == "" || remaining <= 0 {
				continue
			}
			item.Text = opencodeTruncateListText(item.Text, remaining, exactSecrets)
			remaining -= len(item.Text)
			kept = append(kept, item)
		}
		md.Content = kept
	}
	b, err := json.Marshal(md)
	if err != nil {
		return ""
	}
	return string(b)
}

func opencodeCompactListPartData(raw string, maxBytes int, exactSecrets []string) string {
	var pd struct {
		Text string `json:"text"`
	}
	if json.Unmarshal([]byte(raw), &pd) != nil {
		return ""
	}
	pd.Text = opencodeTruncateListText(pd.Text, maxBytes, exactSecrets)
	b, err := json.Marshal(pd)
	if err != nil {
		return ""
	}
	return string(b)
}

func opencodeTruncateListText(s string, maxBytes int, exactSecrets []string) string {
	s = ScrubText(s, exactSecrets)
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

const (
	opencodeReadPageSize      = 64
	opencodeReadPartsPageSize = 256
)

var errOversizedSession = errors.New("conversation: session exceeds max input bytes")

// opencodeReadTurnsBounded streams OpenCode session messages in reverse
// (newest first) in bounded pages of opencodeReadPageSize, fetching parts only
// for the current page and stopping as soon as a compaction boundary is hit or
// maxBytes is reached.
func opencodeReadTurnsBounded(ctx context.Context, db *sql.DB, sessionID string, maxBytes int64, rejectOversized bool, exactSecrets []string) ([]Turn, error) {
	var revTurns []Turn
	var totalBytes int64
	var hasCursor bool
	var lastSeq int64
	var lastID string

	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		page, err := opencodeQueryReadMessagesPage(ctx, db, sessionID, hasCursor, lastSeq, lastID, opencodeReadPageSize)
		if err != nil {
			return nil, err
		}
		if len(page) == 0 {
			break
		}

		stop := false
		for _, msg := range page {
			switch msg.msgType {
			case "compaction":
				if summary := opencodeParseCompactionSummary(msg.data); summary != "" {
					text := sanitizeTurnText(ScrubText(cleanTurnText(summary), exactSecrets))
					if text != "" {
						nextTotal := totalBytes + int64(len(text))
						if maxBytes > 0 && nextTotal > maxBytes && len(revTurns) > 0 {
							if rejectOversized {
								return nil, fmt.Errorf("%w (%d)", errOversizedSession, maxBytes)
							}
							stop = true
							break
						}
						revTurns = append(revTurns, Turn{Role: RoleSummary, Text: text})
						totalBytes = nextTotal
					}
				}
				stop = true
			case "user", "assistant":
				text, tools, perr := opencodeResolveMessageContentPaged(ctx, db, sessionID, msg, maxBytes, rejectOversized, exactSecrets)
				if perr != nil {
					return nil, perr
				}
				if text == "" && len(tools) == 0 {
					continue
				}
				nextTotal := totalBytes + int64(len(text))
				if maxBytes > 0 && nextTotal > maxBytes {
					if rejectOversized {
						return nil, fmt.Errorf("%w (%d)", errOversizedSession, maxBytes)
					}
					if len(revTurns) > 0 {
						stop = true
						break
					}
				}
				revTurns = append(revTurns, Turn{
					Role:      msg.msgType,
					Text:      text,
					ToolNames: tools,
				})
				totalBytes = nextTotal
			}
			if stop {
				break
			}
		}
		if stop || len(page) < opencodeReadPageSize {
			break
		}
		tail := page[len(page)-1]
		hasCursor = true
		lastSeq = tail.seq
		lastID = tail.messageID
	}

	slices.Reverse(revTurns)
	return revTurns, nil
}

func opencodeQueryReadMessagesPage(ctx context.Context, db *sql.DB, sessionID string, hasCursor bool, lastSeq int64, lastID string, limit int) ([]opencodeMessageRow, error) {
	var rows *sql.Rows
	var err error
	if !hasCursor {
		const q = `SELECT session_id, id, type, seq, COALESCE(data, '')
FROM session_message
WHERE session_id = ?
  AND type IN ('user', 'assistant', 'compaction')
ORDER BY seq DESC, id DESC
LIMIT ?`
		rows, err = db.QueryContext(ctx, q, sessionID, limit)
	} else {
		const q = `SELECT session_id, id, type, seq, COALESCE(data, '')
FROM session_message
WHERE session_id = ?
  AND type IN ('user', 'assistant', 'compaction')
  AND (seq < ? OR (seq = ? AND id < ?))
ORDER BY seq DESC, id DESC
LIMIT ?`
		rows, err = db.QueryContext(ctx, q, sessionID, lastSeq, lastSeq, lastID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []opencodeMessageRow
	for rows.Next() {
		var r opencodeMessageRow
		if serr := rows.Scan(&r.sessionID, &r.messageID, &r.msgType, &r.seq, &r.data); serr != nil {
			return nil, serr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// opencodeResolveMessageContentPaged streams session_part rows in bounded
// pages and reduces each page in place (extracting deduplicated tool names and
// cleaned text while enforcing maxBytes) so long messages never accumulate
// unbounded raw part rows in memory and never drop their trailing answer.
func opencodeResolveMessageContentPaged(ctx context.Context, db *sql.DB, sessionID string, msg opencodeMessageRow, maxBytes int64, rejectOversized bool, exactSecrets []string) (string, []string, error) {
	var partTexts []string
	var partTextBytes int64
	var sawPartText bool
	var tools []string
	addTool := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(tools, name) {
			tools = append(tools, name)
		}
	}

	var hasCursor bool
	var lastOrdinal int64
	for {
		if ctx.Err() != nil {
			return "", nil, ctx.Err()
		}
		var rows *sql.Rows
		var err error
		if !hasCursor {
			const q = `SELECT type, ordinal, COALESCE(data, '')
FROM session_part
WHERE session_id = ?
  AND message_id = ?
  AND type IN ('text', 'tool')
ORDER BY ordinal ASC
LIMIT ?`
			rows, err = db.QueryContext(ctx, q, sessionID, msg.messageID, opencodeReadPartsPageSize)
		} else {
			const q = `SELECT type, ordinal, COALESCE(data, '')
FROM session_part
WHERE session_id = ?
  AND message_id = ?
  AND type IN ('text', 'tool')
  AND ordinal > ?
ORDER BY ordinal ASC
LIMIT ?`
			rows, err = db.QueryContext(ctx, q, sessionID, msg.messageID, lastOrdinal, opencodeReadPartsPageSize)
		}
		if err != nil {
			return "", nil, err
		}
		pageCount := 0
		for rows.Next() {
			var partType, data string
			var ordinal int64
			if serr := rows.Scan(&partType, &ordinal, &data); serr != nil {
				_ = rows.Close()
				return "", nil, serr
			}
			lastOrdinal = ordinal
			pageCount++
			switch partType {
			case "text":
				var pd struct {
					Text string `json:"text"`
				}
				if json.Unmarshal([]byte(data), &pd) == nil {
					cleaned := sanitizeTurnText(ScrubText(cleanTurnText(pd.Text), exactSecrets))
					if cleaned != "" {
						sawPartText = true
						partTexts = append(partTexts, cleaned)
						partTextBytes += int64(len(cleaned))
						if maxBytes > 0 && partTextBytes > maxBytes {
							if rejectOversized {
								_ = rows.Close()
								return "", nil, fmt.Errorf("%w (%d)", errOversizedSession, maxBytes)
							}
							partTexts, partTextBytes = trimOldestRaw(partTexts, partTextBytes, maxBytes, func(s string) int64 {
								return int64(len(s))
							})
						}
					}
				}
			case "tool":
				var pd struct {
					Name string `json:"name"`
					Tool string `json:"tool"`
				}
				if json.Unmarshal([]byte(data), &pd) == nil {
					addTool(cmp.Or(pd.Name, pd.Tool))
				}
			}
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return "", nil, err
		}
		_ = rows.Close()
		if pageCount < opencodeReadPartsPageSize {
			break
		}
		hasCursor = true
	}

	var inlineTextParts []string
	if strings.TrimSpace(msg.data) != "" {
		var md struct {
			Text    string `json:"text"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Name string `json:"name"`
				Tool string `json:"tool"`
			} `json:"content"`
		}
		if json.Unmarshal([]byte(msg.data), &md) == nil {
			if !sawPartText {
				if cleaned := sanitizeTurnText(ScrubText(cleanTurnText(md.Text), exactSecrets)); cleaned != "" {
					inlineTextParts = append(inlineTextParts, cleaned)
				}
			}
			for _, c := range md.Content {
				switch c.Type {
				case "text", "input_text", "output_text", "":
					if !sawPartText {
						if cleaned := sanitizeTurnText(ScrubText(cleanTurnText(c.Text), exactSecrets)); cleaned != "" {
							inlineTextParts = append(inlineTextParts, cleaned)
						}
					}
				case "tool", "tool_use", "tool-invocation", "tool_call":
					addTool(cmp.Or(c.Name, c.Tool))
				}
			}
		}
	}

	if sawPartText {
		return strings.Join(partTexts, "\n"), tools, nil
	}
	return strings.Join(inlineTextParts, "\n"), tools, nil
}

func opencodeBuildSession(row opencodeSessionRow, msgs []opencodeMessageRow, parts []opencodePartRow, exactSecrets []string) (Session, bool) {
	partsByMsg := make(map[string][]opencodePartRow)
	for _, p := range parts {
		partsByMsg[p.messageID] = append(partsByMsg[p.messageID], p)
	}

	workspace := SanitizePath(cmp.Or(strings.TrimSpace(row.directory), strings.TrimSpace(row.worktree)))

	var firstPrompt, lastSnippet, lastRole string
	var stats sessionTurnStats
	var body searchBodyBuilder
	var sawFirstUser bool

	for _, msg := range msgs {
		switch msg.msgType {
		case "location-switched":
			if dir := opencodeParseLocationDir(msg.data); dir != "" {
				workspace = dir
			}
		case "user", "assistant":
			rawText, _ := opencodeResolveMessageContent(msg.data, partsByMsg[msg.messageID])
			clean := cleanTurnText(rawText)
			if clean == "" {
				continue
			}
			if msg.msgType == "user" && !sawFirstUser {
				sawFirstUser = true
				if isSubagentPrompt(clean) {
					return Session{}, false
				}
			}
			snippet := CleanSnippet(ScrubText(clean, exactSecrets), MaxSnippetRunes)
			if snippet == "" {
				continue
			}
			if msg.msgType == "user" {
				recordUserTurn(&stats, snippet)
				if shouldReplaceFirstPrompt(firstPrompt, snippet) {
					firstPrompt = snippet
				}
			} else {
				recordAssistantTurn(&stats, snippet)
			}
			updateLastTurn(&lastSnippet, &lastRole, snippet, msg.msgType)
			body.appendTurn(snippet, firstPrompt, MaxSearchBodyRunes)
		}
	}

	title := SanitizeTitle(ScrubText(cleanTurnText(row.title), exactSecrets))
	if title == "" {
		title = SanitizeTitle(firstPrompt)
	}

	var updatedAt time.Time
	if row.timeUpdated > 0 {
		updatedAt = time.UnixMilli(row.timeUpdated).UTC()
	}

	sess := Session{
		Harness:          "opencode",
		SessionID:        row.id,
		Workspace:        workspace,
		Title:            title,
		ExplicitTitle:    false, // OpenCode titles are auto/AI-generated.
		FirstUserSnippet: firstPrompt,
		LastTurnRole:     lastRole,
		LastTurnSnippet:  lastSnippet,
		SearchBody:       body.string(),
		UpdatedAt:        updatedAt,
	}
	if isExcludedSession(sess, stats) {
		return Session{}, false
	}
	return sess, true
}

// opencodeResolveMessageContent enforces exclusive session_part text precedence:
// when a message has non-empty session_part (type='text') rows, inline
// session_message.data text is skipped so dual-populated messages never duplicate prose.
// Tool names are deduplicated across both inline content[] and session_part (type='tool').
func opencodeResolveMessageContent(msgData string, parts []opencodePartRow) (string, []string) {
	var partTexts []string
	var tools []string
	addTool := func(name string) {
		name = strings.TrimSpace(name)
		if name != "" && !slices.Contains(tools, name) {
			tools = append(tools, name)
		}
	}

	for _, p := range parts {
		switch p.partType {
		case "text":
			var pd struct {
				Text string `json:"text"`
			}
			if json.Unmarshal([]byte(p.data), &pd) == nil {
				if t := strings.TrimSpace(pd.Text); t != "" {
					partTexts = append(partTexts, t)
				}
			}
		case "tool":
			var pd struct {
				Name string `json:"name"`
				Tool string `json:"tool"`
			}
			if json.Unmarshal([]byte(p.data), &pd) == nil {
				addTool(cmp.Or(pd.Name, pd.Tool))
			}
		}
	}

	var inlineTextParts []string
	if strings.TrimSpace(msgData) != "" {
		var md struct {
			Text    string `json:"text"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Name string `json:"name"`
				Tool string `json:"tool"`
			} `json:"content"`
		}
		if json.Unmarshal([]byte(msgData), &md) == nil {
			if len(partTexts) == 0 {
				if t := strings.TrimSpace(md.Text); t != "" {
					inlineTextParts = append(inlineTextParts, t)
				}
			}
			for _, item := range md.Content {
				switch item.Type {
				case "text":
					if len(partTexts) == 0 {
						if t := strings.TrimSpace(item.Text); t != "" {
							inlineTextParts = append(inlineTextParts, t)
						}
					}
				case "tool":
					addTool(cmp.Or(item.Name, item.Tool))
				}
			}
		}
	}

	if len(partTexts) > 0 {
		return strings.Join(partTexts, "\n"), tools
	}
	return strings.Join(inlineTextParts, "\n"), tools
}

func opencodeParseLocationDir(rawData string) string {
	var payload struct {
		Location struct {
			Directory string `json:"directory"`
		} `json:"location"`
	}
	if json.Unmarshal([]byte(rawData), &payload) != nil {
		return ""
	}
	return SanitizePath(payload.Location.Directory)
}

func opencodeParseCompactionSummary(rawData string) string {
	var payload struct {
		Summary string `json:"summary"`
	}
	if json.Unmarshal([]byte(rawData), &payload) != nil {
		return ""
	}
	return strings.TrimSpace(payload.Summary)
}

func opencodePlaceholders(ids []string) (string, []any) {
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "?"
		args[i] = id
	}
	return strings.Join(placeholders, ","), args
}
