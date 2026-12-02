package handoff

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/harness"
)

const opencodeExportTimeout = 5 * time.Second

// opencodeAllowlistEnvKeys is the strict 7-key allowlist copied from
// prevSpec.Env when running `opencode session export`.
var opencodeAllowlistEnvKeys = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"XDG_DATA_HOME",
	"XDG_CONFIG_HOME",
	"OPENCODE_CONFIG_DIR",
	"OPENCODE_DB",
}

// ValidateSessionID reports whether id is a safe single path-segment session token.
func ValidateSessionID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 256 || strings.HasPrefix(id, "-") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if c < 0x20 || c == 0x7f || c == '/' || c == '\\' {
			return false
		}
	}
	return true
}

// openSafeRegular opens relPath strictly confined within rootDir using
// os.OpenRoot + O_NONBLOCK and verifies via fstat that the opened FD refers
// to a regular file not exceeding MaxInputBytes.
func openSafeRegular(rootDir, relPath string) (*os.File, os.FileInfo, error) {
	if rootDir == "" || relPath == "" {
		return nil, nil, errors.New("handoff: empty transcript path")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	f, err := root.OpenFile(relPath, openReadNonBlockFlags, 0)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, fmt.Errorf("handoff: refusing non-regular transcript %q", relPath)
	}
	if info.Size() > MaxInputBytes {
		_ = f.Close()
		return nil, nil, fmt.Errorf("handoff: transcript %q exceeds %d bytes", relPath, MaxInputBytes)
	}
	return f, info, nil
}

// readJSONLLines streams lines from r via bufio.Reader, skipping single lines
// exceeding maxJSONLLineBytes without aborting and stopping at MaxInputBytes.
func readJSONLLines(r io.Reader, handle func(line []byte)) error {
	return readJSONLLinesUntil(context.Background(), r, func(line []byte) bool {
		handle(line)
		return true
	})
}

// readJSONLLinesUntil streams lines from r until EOF, ctx cancellation,
// MaxInputBytes, or handle returning false.
func readJSONLLinesUntil(ctx context.Context, r io.Reader, handle func(line []byte) bool) error {
	br := bufio.NewReaderSize(io.LimitReader(r, MaxInputBytes), 64*1024)
	var buf []byte
	for {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		buf = buf[:0]
		oversized := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !oversized {
					if len(buf)+len(chunk) > maxJSONLLineBytes {
						oversized = true
						buf = buf[:0]
					} else {
						buf = append(buf, chunk...)
					}
				}
				continue
			}
			if !oversized {
				if len(buf)+len(chunk) > maxJSONLLineBytes {
					oversized = true
					buf = buf[:0]
				} else {
					buf = append(buf, chunk...)
				}
			}
			if !oversized {
				trimmed := bytes.TrimSpace(buf)
				if len(trimmed) > 0 && !handle(trimmed) {
					return nil
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					return nil
				}
				return err
			}
			break
		}
	}
}

// extractTurns attempts to extract normalized turns from the source harness's
// local transcript store. Returns (nil, nil) when no local transcript exists
// so the caller can fall back to VTFallback.
func extractTurns(ctx context.Context, req Request) ([]Turn, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	src := strings.ToLower(strings.TrimSpace(req.SourceHarness))
	if src == "aider" {
		return extractAider(req)
	}
	if req.SourceSessionID == "" {
		return nil, nil
	}
	if !ValidateSessionID(req.SourceSessionID) {
		return nil, fmt.Errorf("handoff: invalid source session ID")
	}

	switch src {
	case "claude":
		return extractClaude(req)
	case "pi":
		return extractPiOrOMP(ctx, harness.PiSessionsDir(req.SourceEnv), req.SourceSessionID)
	case "omp":
		return extractPiOrOMP(ctx, harness.OMPSessionsDir(req.SourceEnv), req.SourceSessionID)
	case "codex":
		return extractCodex(ctx, req)
	case "agy", "antigravity":
		return extractAgy(req)
	case "gemini":
		return extractGemini(req)
	case "opencode":
		return extractOpencode(ctx, req)
	default:
		// Cloud/opaque harnesses (amp, cursor-agent, copilot, goose) fall back to VTFallback.
		return nil, nil
	}
}

func extractClaude(req Request) ([]Turn, error) {
	cfgDir := harness.ClaudeConfigDir(req.SourceEnv)
	if cfgDir == "" {
		return nil, nil
	}
	projectsDir := filepath.Join(cfgDir, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	targetName := req.SourceSessionID + ".jsonl"
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		rel := filepath.Join(entry.Name(), targetName)
		f, _, err := openSafeRegular(projectsDir, rel)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		turns, perr := parseClaudeJSONL(f)
		_ = f.Close()
		return turns, perr
	}
	return nil, nil
}

func parseClaudeJSONL(r io.Reader) ([]Turn, error) {
	var turns []Turn
	err := readJSONLLines(r, func(line []byte) {
		var rec struct {
			Type             string `json:"type"`
			Subtype          string `json:"subtype"`
			IsCompactSummary bool   `json:"isCompactSummary"`
			Content          string `json:"content"`
			Summary          string `json:"summary"`
			Message          struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		// Reset at native compaction boundary, preserving summary text.
		if rec.Type == "system" && rec.Subtype == "compact_boundary" {
			turns = turns[:0]
			if summary := strings.TrimSpace(cmp.Or(rec.Summary, rec.Content)); summary != "" {
				turns = append(turns, Turn{Role: "summary", Text: summary})
			}
			return
		}
		if rec.IsCompactSummary {
			turns = turns[:0]
			text, _ := parseContentBlocks(rec.Message.Content)
			if summary := strings.TrimSpace(cmp.Or(text, rec.Summary, rec.Content)); summary != "" {
				turns = append(turns, Turn{Role: "summary", Text: summary})
			}
			return
		}
		if rec.Type != "user" && rec.Type != "assistant" {
			return
		}
		role := cmp.Or(rec.Message.Role, rec.Type)
		if role != "user" && role != "assistant" {
			return
		}
		text, tools := parseContentBlocks(rec.Message.Content)
		if text == "" && len(tools) == 0 {
			return
		}
		turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
	})
	return turns, err
}

// parseContentBlocks extracts plain text and tool call names from either a JSON
// string or an array of typed content blocks, omitting tool_result and thinking.
func parseContentBlocks(raw json.RawMessage) (string, []string) {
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
		Type     string `json:"type"`
		Text     string `json:"text"`
		Name     string `json:"name"`
		ToolName string `json:"toolName"`
	}
	if json.Unmarshal(trimmed, &blocks) != nil {
		return "", nil
	}
	var parts []string
	var tools []string
	for _, b := range blocks {
		switch b.Type {
		case "text", "input_text", "output_text":
			if t := strings.TrimSpace(b.Text); t != "" {
				parts = append(parts, t)
			}
		case "tool_use", "toolCall", "tool_call":
			if name := strings.TrimSpace(cmp.Or(b.Name, b.ToolName)); name != "" {
				tools = appendUnique(tools, name)
			}
		}
	}
	return strings.Join(parts, "\n"), tools
}

func extractPiOrOMP(ctx context.Context, rootDir, sessionID string) ([]Turn, error) {
	if rootDir == "" {
		return nil, nil
	}
	rel, err := findJSONLBySessionID(ctx, rootDir, sessionID)
	if err != nil || rel == "" {
		return nil, err
	}
	f, _, err := openSafeRegular(rootDir, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = readJSONLLines(f, func(line []byte) {
		var rec struct {
			Type    string `json:"type"`
			Summary string `json:"summary"`
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		if rec.Type == "compaction" {
			turns = turns[:0]
			if s := strings.TrimSpace(rec.Summary); s != "" {
				turns = append(turns, Turn{Role: "summary", Text: s})
			}
			return
		}
		if rec.Type != "message" {
			return
		}
		role := rec.Message.Role
		if role != "user" && role != "assistant" {
			return
		}
		text, tools := parseContentBlocks(rec.Message.Content)
		if text == "" && len(tools) == 0 {
			return
		}
		turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
	})
	return turns, err
}

func extractCodex(ctx context.Context, req Request) ([]Turn, error) {
	rootDir := harness.CodexSessionsDir(req.SourceEnv)
	if rootDir == "" {
		return nil, nil
	}
	rel, err := findJSONLBySessionID(ctx, rootDir, req.SourceSessionID)
	if err != nil || rel == "" {
		return nil, err
	}
	f, _, err := openSafeRegular(rootDir, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = readJSONLLines(f, func(line []byte) {
		var rec struct {
			Type    string `json:"type"`
			Summary string `json:"summary"`
			Payload struct {
				Type    string          `json:"type"`
				Role    string          `json:"role"`
				Name    string          `json:"name"`
				Message string          `json:"message"`
				Summary string          `json:"summary"`
				Content json.RawMessage `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		if rec.Type == "compacted" || rec.Payload.Type == "compaction" {
			turns = turns[:0]
			if s := strings.TrimSpace(cmp.Or(rec.Payload.Summary, rec.Summary, rec.Payload.Message)); s != "" {
				turns = append(turns, Turn{Role: "summary", Text: s})
			}
			return
		}
		switch rec.Type {
		case "response_item":
			switch rec.Payload.Type {
			case "message":
				if rec.Payload.Role != "user" && rec.Payload.Role != "assistant" {
					return
				}
				text, tools := parseContentBlocks(rec.Payload.Content)
				if text != "" || len(tools) > 0 {
					turns = append(turns, Turn{Role: rec.Payload.Role, Text: text, ToolNames: tools})
				}
			case "function_call", "custom_tool_call":
				if name := strings.TrimSpace(rec.Payload.Name); name != "" {
					appendToolToLastAssistant(&turns, name)
				}
			}
		case "event_msg":
			switch rec.Payload.Type {
			case "user_message":
				if msg := strings.TrimSpace(rec.Payload.Message); msg != "" {
					turns = append(turns, Turn{Role: "user", Text: msg})
				}
			case "agent_message":
				if msg := strings.TrimSpace(rec.Payload.Message); msg != "" {
					turns = append(turns, Turn{Role: "assistant", Text: msg})
				}
			}
		}
	})
	return turns, err
}

func extractAgy(req Request) ([]Turn, error) {
	brainDir := harness.AgyBrainDir(req.SourceEnv)
	if brainDir == "" {
		return nil, nil
	}
	rel := filepath.Join(req.SourceSessionID, ".system_generated", "logs", "transcript.jsonl")
	f, _, err := openSafeRegular(brainDir, rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = readJSONLLines(f, func(line []byte) {
		var rec struct {
			Type      string `json:"type"`
			Content   string `json:"content"`
			ToolCalls []struct {
				Name string `json:"name"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		switch rec.Type {
		case "USER_INPUT":
			if text := strings.TrimSpace(rec.Content); text != "" {
				turns = append(turns, Turn{Role: "user", Text: text})
			}
		case "PLANNER_RESPONSE":
			text := strings.TrimSpace(rec.Content)
			var tools []string
			for _, tc := range rec.ToolCalls {
				if name := strings.TrimSpace(tc.Name); name != "" {
					tools = appendUnique(tools, name)
				}
			}
			if text != "" || len(tools) > 0 {
				turns = append(turns, Turn{Role: "assistant", Text: text, ToolNames: tools})
			}
		}
	})
	return turns, err
}

func extractGemini(req Request) ([]Turn, error) {
	rootDir := harness.GeminiTmpDir(req.SourceEnv)
	if rootDir == "" {
		return nil, nil
	}
	var matchRel string
	walkErr := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".json") {
			return nil
		}
		rel, rerr := filepath.Rel(rootDir, path)
		if rerr != nil {
			return nil
		}
		f, _, ferr := openSafeRegular(rootDir, rel)
		if ferr != nil {
			return nil
		}
		data, rerr := io.ReadAll(io.LimitReader(f, MaxInputBytes))
		_ = f.Close()
		if rerr != nil {
			return nil
		}
		var meta struct {
			SessionID string `json:"sessionId"`
			ID        string `json:"id"`
		}
		if json.Unmarshal(data, &meta) != nil {
			return nil
		}
		if strings.TrimSpace(meta.SessionID) == req.SourceSessionID || strings.TrimSpace(meta.ID) == req.SourceSessionID {
			matchRel = rel
			return filepath.SkipAll
		}
		return nil
	})
	if walkErr != nil && !errors.Is(walkErr, filepath.SkipAll) {
		if os.IsNotExist(walkErr) {
			return nil, nil
		}
		return nil, walkErr
	}
	if matchRel == "" {
		return nil, nil
	}
	f, _, err := openSafeRegular(rootDir, matchRel)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxInputBytes))
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	var doc struct {
		Messages []struct {
			Type      string          `json:"type"`
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ToolCalls []struct {
				Name string `json:"name"`
			} `json:"toolCalls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var turns []Turn
	for _, m := range doc.Messages {
		role := strings.ToLower(cmp.Or(m.Type, m.Role))
		switch role {
		case "user":
		case "gemini", "model", "assistant":
			role = "assistant"
		default:
			continue
		}
		text, tools := parseContentBlocks(m.Content)
		for _, tc := range m.ToolCalls {
			if name := strings.TrimSpace(tc.Name); name != "" {
				tools = appendUnique(tools, name)
			}
		}
		if text != "" || len(tools) > 0 {
			turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
		}
	}
	return turns, nil
}

func extractOpencode(ctx context.Context, req Request) ([]Turn, error) {
	bin := cmp.Or(req.OpencodeBinary, "opencode")
	if !filepath.IsAbs(bin) {
		resolved, err := exec.LookPath(bin)
		if err != nil {
			return nil, nil
		}
		bin = resolved
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithTimeout(ctx, opencodeExportTimeout)
	defer cancel()

	// #nosec G204 -- bin is resolved opencode executable; session ID is validated by ValidateSessionID.
	cmd := exec.CommandContext(runCtx, bin, "session", "export", "--standalone", "--sanitize", req.SourceSessionID)
	cmd.Env = buildOpencodeAllowlistEnv(req.SourceEnv)
	var stdout bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: MaxInputBytes}
	if err := cmd.Run(); err != nil {
		// Degrade cleanly to VTFallback if opencode export fails or lacks flags.
		return nil, nil
	}

	var doc struct {
		Messages []struct {
			Info struct {
				Role string `json:"role"`
			} `json:"info"`
			Role  string `json:"role"`
			Parts []struct {
				Type string `json:"type"`
				Text string `json:"text"`
				Tool string `json:"tool"`
				Name string `json:"name"`
			} `json:"parts"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &doc); err != nil {
		return nil, nil
	}
	var turns []Turn
	for _, m := range doc.Messages {
		role := strings.ToLower(cmp.Or(m.Info.Role, m.Role))
		if role != "user" && role != "assistant" {
			continue
		}
		var parts []string
		var tools []string
		for _, p := range m.Parts {
			switch p.Type {
			case "text":
				if t := strings.TrimSpace(p.Text); t != "" {
					parts = append(parts, t)
				}
			case "tool", "tool-invocation", "tool_use":
				if name := strings.TrimSpace(cmp.Or(p.Tool, p.Name)); name != "" {
					tools = appendUnique(tools, name)
				}
			}
		}
		text := strings.Join(parts, "\n")
		if text != "" || len(tools) > 0 {
			turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
		}
	}
	return turns, nil
}

func buildOpencodeAllowlistEnv(srcEnv map[string]string) []string {
	out := make([]string, 0, len(opencodeAllowlistEnvKeys))
	for _, k := range opencodeAllowlistEnvKeys {
		if v, ok := srcEnv[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func extractAider(req Request) ([]Turn, error) {
	histPath := aiderChatHistoryPath(req.SourceArgs, req.ProjectRoot)
	if histPath == "" {
		return nil, nil
	}
	rootDir := filepath.Dir(histPath)
	rel := filepath.Base(histPath)
	f, _, err := openSafeRegular(rootDir, rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxInputBytes))
	_ = f.Close()
	if err != nil {
		return nil, err
	}
	section := sliceAiderSection(string(data), req.PrevStarted)
	if strings.TrimSpace(section) == "" {
		return nil, nil
	}
	return []Turn{{Role: "transcript", Text: strings.TrimSpace(section)}}, nil
}

func aiderChatHistoryPath(args []string, projectRoot string) string {
	for i := 0; i < len(args); i++ {
		if name, val, hasEq := strings.Cut(args[i], "="); name == "--chat-history-file" {
			if hasEq && val != "" {
				if filepath.IsAbs(val) {
					return val
				}
				if projectRoot != "" {
					return filepath.Join(projectRoot, val)
				}
				return val
			}
			if !hasEq && i+1 < len(args) && args[i+1] != "" {
				v := args[i+1]
				if filepath.IsAbs(v) {
					return v
				}
				if projectRoot != "" {
					return filepath.Join(projectRoot, v)
				}
				return v
			}
		}
	}
	if projectRoot == "" {
		return ""
	}
	return filepath.Join(projectRoot, ".aider.chat.history.md")
}

// sliceAiderSection returns the chat section starting at the earliest
// `# aider chat started at YYYY-MM-DD HH:MM:SS` header at/after prevStarted
// (with a 2s clock tolerance), or the final header when prevStarted is zero.
func sliceAiderSection(raw string, prevStarted time.Time) string {
	const prefix = "# aider chat started at "
	lines := strings.Split(raw, "\n")
	var headerIdxs []int
	var headerTimes []time.Time
	for i, line := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), prefix); ok {
			headerIdxs = append(headerIdxs, i)
			t, _ := time.ParseInLocation("2006-01-02 15:04:05", strings.TrimSpace(rest), time.Local)
			headerTimes = append(headerTimes, t)
		}
	}
	if len(headerIdxs) == 0 {
		return raw
	}
	if prevStarted.IsZero() {
		return strings.Join(lines[headerIdxs[len(headerIdxs)-1]:], "\n")
	}
	cutoff := prevStarted.Add(-2 * time.Second)
	for i, t := range headerTimes {
		if !t.IsZero() && !t.Before(cutoff) {
			return strings.Join(lines[headerIdxs[i]:], "\n")
		}
	}
	return ""
}

func findJSONLBySessionID(ctx context.Context, rootDir, sessionID string) (string, error) {
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if _, err := os.Stat(rootDir); err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	var matched string
	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, walkErr error) error {
		if ctx != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if walkErr != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		rel, rerr := filepath.Rel(rootDir, path)
		if rerr != nil {
			return nil
		}
		// Fast filename match (e.g. rollout-...-<id>.jsonl or <ts>_<id>.jsonl or <id>.jsonl).
		if strings.Contains(d.Name(), sessionID) {
			matched = rel
			return filepath.SkipAll
		}
		// Fallback: inspect first 4 JSONL records safely for id/sessionId/payload.id.
		f, _, ferr := openSafeRegular(rootDir, rel)
		if ferr != nil {
			return nil
		}
		found := jsonlHeaderHasSessionID(ctx, f, sessionID)
		_ = f.Close()
		if found {
			matched = rel
			return filepath.SkipAll
		}
		return nil
	})
	if err != nil && !errors.Is(err, filepath.SkipAll) {
		return "", err
	}
	return matched, nil
}

func jsonlHeaderHasSessionID(ctx context.Context, r io.Reader, sessionID string) bool {
	seen := 0
	matched := false
	_ = readJSONLLinesUntil(ctx, r, func(line []byte) bool {
		seen++
		var meta struct {
			ID        string `json:"id"`
			SessionID string `json:"sessionId"`
			Payload   struct {
				ID string `json:"id"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &meta) == nil {
			if strings.TrimSpace(meta.ID) == sessionID ||
				strings.TrimSpace(meta.SessionID) == sessionID ||
				strings.TrimSpace(meta.Payload.ID) == sessionID {
				matched = true
				return false
			}
		}
		return seen < 4
	})
	return matched
}

func appendUnique(dst []string, val string) []string {
	if slices.Contains(dst, val) {
		return dst
	}
	return append(dst, val)
}

func appendToolToLastAssistant(turns *[]Turn, name string) {
	if n := len(*turns); n > 0 && (*turns)[n-1].Role == "assistant" {
		(*turns)[n-1].ToolNames = appendUnique((*turns)[n-1].ToolNames, name)
		return
	}
	*turns = append(*turns, Turn{Role: "assistant", ToolNames: []string{name}})
}

type limitedWriter struct {
	w         *bytes.Buffer
	remaining int
}

func (lw *limitedWriter) Write(p []byte) (int, error) {
	if lw.remaining <= 0 {
		return len(p), nil
	}
	if len(p) > lw.remaining {
		_, _ = lw.w.Write(p[:lw.remaining])
		lw.remaining = 0
		return len(p), nil
	}
	n, err := lw.w.Write(p)
	lw.remaining -= n
	return n, err
}
