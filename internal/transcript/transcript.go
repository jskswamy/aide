package transcript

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
	"unicode/utf8"

	"github.com/jskswamy/aide/internal/harness"
)

const (
	// DefaultMaxInputBytes is the trailing window size (32 MiB) used by
	// ExtractTurns for large .jsonl transcripts.
	DefaultMaxInputBytes int64 = 32 * 1024 * 1024
	// MetaHeadTailBytes bounds each of the head and tail metadata reads (64 KiB).
	MetaHeadTailBytes int64 = 64 * 1024
	// MaxIndexFileBytes caps Claude sessions-index.json and Agy history.jsonl reads.
	MaxIndexFileBytes int64 = 8 * 1024 * 1024
	// MaxSnippetRunes caps FirstUserSnippet and LastTurnSnippet lengths.
	MaxSnippetRunes = 240

	maxJSONLLineBytes       = 1024 * 1024
	defaultOpencodeListWait = 1500 * time.Millisecond
	opencodeExportTimeout   = 5 * time.Second
)

// Turn is a normalized prose-only conversation turn.
type Turn struct {
	Role      string
	Text      string
	ToolNames []string
}

// SessionEntry holds scrubbed, single-line metadata for a local session.
type SessionEntry struct {
	Harness          string
	SessionID        string
	Workspace        string
	Title            string
	FirstUserSnippet string
	LastTurnSnippet  string
	UpdatedAt        time.Time
}

// ExtractRequest configures ExtractTurns for one harness session.
type ExtractRequest struct {
	Harness        string
	SessionID      string
	Env            map[string]string
	SourceArgs     []string
	ProjectRoot    string
	PrevStarted    time.Time
	OpencodeBinary string
	// MaxInputBytes overrides DefaultMaxInputBytes when > 0.
	MaxInputBytes int64
	// RejectOversized mirrors handoff's strict whole-file cap when true;
	// when false, JSONL files > MaxInputBytes stream their trailing window.
	RejectOversized bool
}

// OpenCodeListOptions configures ListOpenCodeSessions.
type OpenCodeListOptions struct {
	Binary           string
	Env              map[string]string
	SelectsConfigDir bool
	Timeout          time.Duration
	ExactSecrets     []string
}

var opencodeBaseAllowlistEnvKeys = []string{
	"PATH",
	"HOME",
	"TMPDIR",
	"XDG_DATA_HOME",
	"XDG_CONFIG_HOME",
	"OPENCODE_CONFIG_DIR",
}

// ExtractTurns extracts normalized prose turns from the source harness's local
// transcript store. For JSONL files larger than MaxInputBytes (default 32 MiB)
// when RejectOversized is false, it reads the trailing MaxInputBytes window so
// recent compaction summaries and turns near EOF are preserved.
func ExtractTurns(ctx context.Context, req ExtractRequest) ([]Turn, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	maxBytes := req.MaxInputBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}
	src := strings.ToLower(strings.TrimSpace(req.Harness))
	if src == "aider" {
		return extractAider(req, maxBytes)
	}
	if req.SessionID == "" {
		return nil, nil
	}
	if !harness.IsValidSessionToken(req.SessionID) {
		return nil, fmt.Errorf("transcript: invalid session ID")
	}

	switch src {
	case "claude":
		return extractClaude(ctx, req, maxBytes)
	case "pi":
		return extractPiOrOMP(ctx, harness.PiSessionsDir(req.Env), req.SessionID, maxBytes, req.RejectOversized)
	case "omp":
		return extractPiOrOMP(ctx, harness.OMPSessionsDir(req.Env), req.SessionID, maxBytes, req.RejectOversized)
	case "codex":
		return extractCodex(ctx, req, maxBytes)
	case "agy", "antigravity":
		return extractAgy(ctx, req, maxBytes)
	case "gemini":
		return extractGemini(req, maxBytes)
	case "opencode":
		return extractOpencode(ctx, req, maxBytes)
	default:
		return nil, nil
	}
}

// OpenRegularInRoot opens rel strictly inside root, refusing symlinks and
// non-regular files (FIFOs, devices, directories). It does not enforce a
// whole-file size cap so callers can stream bounded head/tail windows on large
// transcripts.
func OpenRegularInRoot(root *os.Root, rel string) (*os.File, os.FileInfo, error) {
	if root == nil || rel == "" {
		return nil, nil, fmt.Errorf("transcript: empty root or relative path")
	}
	linfo, err := root.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("transcript: refusing non-regular file %q", rel)
	}
	f, err := root.OpenFile(rel, OpenReadNonBlockFlags, 0)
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
		return nil, nil, fmt.Errorf("transcript: refusing non-regular file %q", rel)
	}
	return f, info, nil
}

func openTranscriptFile(rootDir, rel string, maxBytes int64, rejectOversized bool) (*os.File, os.FileInfo, error) {
	if rootDir == "" || rel == "" {
		return nil, nil, errors.New("transcript: empty transcript path")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()

	f, info, err := OpenRegularInRoot(root, rel)
	if err != nil {
		return nil, nil, err
	}
	if rejectOversized && info.Size() > maxBytes {
		_ = f.Close()
		return nil, nil, fmt.Errorf("transcript: %q exceeds %d bytes", rel, maxBytes)
	}
	return f, info, nil
}

// openJSONLWindow returns a reader over f capped at maxBytes. When f is larger
// than maxBytes, it reads the trailing maxBytes window and discards the first
// partial line so JSONL parsing starts on a clean record boundary.
func openJSONLWindow(f *os.File, size, maxBytes int64) io.Reader {
	if size <= maxBytes {
		return io.LimitReader(f, maxBytes)
	}
	sr := io.NewSectionReader(f, size-maxBytes, maxBytes)
	br := bufio.NewReaderSize(sr, 64*1024)
	// Skip partial first line when starting mid-file.
	_, _ = br.ReadBytes('\n')
	return br
}

// ReadHeadTail reads up to MetaHeadTailBytes from the start and (when the file
// exceeds 2*MetaHeadTailBytes) from the end of f, skipping any partial leading
// line in tail.
func ReadHeadTail(f *os.File, size int64) (head, tail []byte, err error) {
	if size <= 0 {
		return nil, nil, nil
	}
	if size <= MetaHeadTailBytes*2 {
		head, err = io.ReadAll(io.LimitReader(f, MetaHeadTailBytes*2))
		return head, nil, err
	}
	head, err = io.ReadAll(io.LimitReader(f, MetaHeadTailBytes))
	if err != nil {
		return nil, nil, err
	}
	sr := io.NewSectionReader(f, size-MetaHeadTailBytes, MetaHeadTailBytes)
	tail, err = io.ReadAll(sr)
	if err != nil {
		return head, nil, err
	}
	if nl := bytes.IndexByte(tail, '\n'); nl >= 0 && nl+1 < len(tail) {
		tail = tail[nl+1:]
	}
	return head, tail, nil
}

// ReadJSONLLinesUntil streams lines from r until EOF, ctx cancellation,
// maxBytes, or handle returning false. Oversized single lines (> 1 MiB) are
// skipped without aborting the stream.
func ReadJSONLLinesUntil(ctx context.Context, r io.Reader, maxBytes int64, handle func(line []byte) bool) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxInputBytes
	}
	br := bufio.NewReaderSize(io.LimitReader(r, maxBytes), 64*1024)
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

func scanBoundedJSONLLines(raw []byte, fn func(line []byte) bool) {
	if len(raw) == 0 {
		return
	}
	_ = ReadJSONLLinesUntil(context.Background(), bytes.NewReader(raw), int64(len(raw))+1, fn)
}

func extractClaude(ctx context.Context, req ExtractRequest, maxBytes int64) ([]Turn, error) {
	var roots []string
	if cfgDir := harness.ClaudeConfigDir(req.Env); cfgDir != "" {
		roots = append(roots, cfgDir)
	}
	// On default profile (no explicit CLAUDE_CONFIG_DIR), discovery checks both
	// ~/.claude and ~/.config/aide/claude (Linux sandbox redirect). Mirror that
	// dual-root search during extraction so discovered sessions always resolve.
	if strings.TrimSpace(req.Env["CLAUDE_CONFIG_DIR"]) == "" {
		if home := strings.TrimSpace(req.Env["HOME"]); home != "" {
			redirect := filepath.Join(home, ".config", "aide", "claude")
			if !slices.Contains(roots, redirect) {
				roots = append(roots, redirect)
			}
		}
	}
	targetName := req.SessionID + ".jsonl"
	for _, cfgDir := range roots {
		projectsDir := harness.ClaudeProjectsDirForRoot(cfgDir)
		entries, err := os.ReadDir(projectsDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			rel := filepath.Join(entry.Name(), targetName)
			f, info, err := openTranscriptFile(projectsDir, rel, maxBytes, req.RejectOversized)
			if err != nil {
				if os.IsNotExist(err) {
					continue
				}
				return nil, err
			}
			turns, perr := parseClaudeJSONL(ctx, openJSONLWindow(f, info.Size(), maxBytes), maxBytes)
			_ = f.Close()
			return turns, perr
		}
	}
	return nil, nil
}

func parseClaudeJSONL(ctx context.Context, r io.Reader, maxBytes int64) ([]Turn, error) {
	var turns []Turn
	err := ReadJSONLLinesUntil(ctx, r, maxBytes, func(line []byte) bool {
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
			return true
		}
		if rec.Type == "system" && rec.Subtype == "compact_boundary" {
			turns = turns[:0]
			if summary := strings.TrimSpace(cmp.Or(rec.Summary, rec.Content)); summary != "" {
				turns = append(turns, Turn{Role: "summary", Text: summary})
			}
			return true
		}
		if rec.IsCompactSummary {
			turns = turns[:0]
			text, _ := parseContentBlocks(rec.Message.Content)
			if summary := strings.TrimSpace(cmp.Or(text, rec.Summary, rec.Content)); summary != "" {
				turns = append(turns, Turn{Role: "summary", Text: summary})
			}
			return true
		}
		if rec.Type != "user" && rec.Type != "assistant" {
			return true
		}
		role := cmp.Or(rec.Message.Role, rec.Type)
		if role != "user" && role != "assistant" {
			return true
		}
		text, tools := parseContentBlocks(rec.Message.Content)
		if text == "" && len(tools) == 0 {
			return true
		}
		turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
		return true
	})
	return turns, err
}

func extractPiOrOMP(ctx context.Context, rootDir, sessionID string, maxBytes int64, rejectOversized bool) ([]Turn, error) {
	if rootDir == "" {
		return nil, nil
	}
	rel, err := FindJSONLBySessionID(ctx, rootDir, sessionID)
	if err != nil || rel == "" {
		return nil, err
	}
	f, info, err := openTranscriptFile(rootDir, rel, maxBytes, rejectOversized)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = ReadJSONLLinesUntil(ctx, openJSONLWindow(f, info.Size(), maxBytes), maxBytes, func(line []byte) bool {
		var rec struct {
			Type    string `json:"type"`
			Summary string `json:"summary"`
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if rec.Type == "compaction" {
			turns = turns[:0]
			if s := strings.TrimSpace(rec.Summary); s != "" {
				turns = append(turns, Turn{Role: "summary", Text: s})
			}
			return true
		}
		if rec.Type != "message" {
			return true
		}
		role := rec.Message.Role
		if role != "user" && role != "assistant" {
			return true
		}
		text, tools := parseContentBlocks(rec.Message.Content)
		if text == "" && len(tools) == 0 {
			return true
		}
		turns = append(turns, Turn{Role: role, Text: text, ToolNames: tools})
		return true
	})
	return turns, err
}

func extractCodex(ctx context.Context, req ExtractRequest, maxBytes int64) ([]Turn, error) {
	rootDir := harness.CodexSessionsDir(req.Env)
	if rootDir == "" {
		return nil, nil
	}
	rel, err := FindJSONLBySessionID(ctx, rootDir, req.SessionID)
	if err != nil || rel == "" {
		return nil, err
	}
	f, info, err := openTranscriptFile(rootDir, rel, maxBytes, req.RejectOversized)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = ReadJSONLLinesUntil(ctx, openJSONLWindow(f, info.Size(), maxBytes), maxBytes, func(line []byte) bool {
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
			return true
		}
		if rec.Type == "compacted" || rec.Payload.Type == "compaction" {
			turns = turns[:0]
			if s := strings.TrimSpace(cmp.Or(rec.Payload.Summary, rec.Summary, rec.Payload.Message)); s != "" {
				turns = append(turns, Turn{Role: "summary", Text: s})
			}
			return true
		}
		switch rec.Type {
		case "response_item":
			switch rec.Payload.Type {
			case "message":
				if rec.Payload.Role != "user" && rec.Payload.Role != "assistant" {
					return true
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
		return true
	})
	return turns, err
}

func extractAgy(ctx context.Context, req ExtractRequest, maxBytes int64) ([]Turn, error) {
	brainDir := harness.AgyBrainDir(req.Env)
	if brainDir == "" {
		return nil, nil
	}
	rel := filepath.Join(req.SessionID, ".system_generated", "logs", "transcript.jsonl")
	f, info, err := openTranscriptFile(brainDir, rel, maxBytes, req.RejectOversized)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()

	var turns []Turn
	err = ReadJSONLLinesUntil(ctx, openJSONLWindow(f, info.Size(), maxBytes), maxBytes, func(line []byte) bool {
		var rec struct {
			Type      string `json:"type"`
			Content   string `json:"content"`
			ToolCalls []struct {
				Name string `json:"name"`
			} `json:"tool_calls"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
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
		return true
	})
	return turns, err
}

func extractGemini(req ExtractRequest, maxBytes int64) ([]Turn, error) {
	rootDir := harness.GeminiTmpDir(req.Env)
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
		f, _, ferr := openTranscriptFile(rootDir, rel, maxBytes, true)
		if ferr != nil {
			return nil
		}
		data, rerr := io.ReadAll(io.LimitReader(f, maxBytes))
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
		if strings.TrimSpace(meta.SessionID) == req.SessionID || strings.TrimSpace(meta.ID) == req.SessionID {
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
	f, _, err := openTranscriptFile(rootDir, matchRel, maxBytes, true)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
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

func extractOpencode(ctx context.Context, req ExtractRequest, maxBytes int64) ([]Turn, error) {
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

	cleanDir, cleanUp, dirErr := PrepareIsolatedOpenCodeHostDir()
	if dirErr != nil {
		return nil, nil
	}
	defer cleanUp()

	// #nosec G204 -- bin is resolved opencode executable; session ID is validated by IsValidSessionToken.
	cmd := exec.CommandContext(runCtx, bin, "session", "export", "--standalone", "--sanitize", req.SessionID)
	cmd.Dir = cleanDir
	cmd.Env = BuildIsolatedOpenCodeHostEnv(req.Env, true, cleanDir)
	var stdout bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: int(maxBytes)}
	if err := RunInProcessGroup(cmd); err != nil {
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

// BuildOpenCodeAllowlistEnv builds the strict 7-key allowlisted environment
// for opencode session commands, omitting OPENCODE_DB when includeDB is false.
func BuildOpenCodeAllowlistEnv(srcEnv map[string]string, includeDB bool) []string {
	out := make([]string, 0, len(opencodeBaseAllowlistEnvKeys)+1)
	for _, k := range opencodeBaseAllowlistEnvKeys {
		if v, ok := srcEnv[k]; ok && v != "" {
			out = append(out, k+"="+v)
		}
	}
	if includeDB {
		if v, ok := srcEnv["OPENCODE_DB"]; ok && v != "" {
			out = append(out, "OPENCODE_DB="+v)
		}
	}
	return out
}

// PrepareIsolatedOpenCodeHostDir creates a clean 0700 temp directory outside
// ProjectRoot and $HOME populated with a minimal 0600 opencode.jsonc disabling
// plugins and MCP servers so unsandboxed host `opencode ... --standalone`
// commands never execute untrusted repo or agent-writable config hooks.
func PrepareIsolatedOpenCodeHostDir() (string, func(), error) {
	dir, err := os.MkdirTemp("", "aide-oc-host-*")
	if err != nil {
		return "", nil, err
	}
	if realDir, rerr := filepath.EvalSymlinks(dir); rerr == nil && realDir != "" {
		dir = filepath.Clean(realDir)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	xdgOC := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(xdgOC, 0o700); err != nil {
		cleanup()
		return "", nil, err
	}
	const inertCfg = "{\"plugin\":[],\"mcp\":{}}\n"
	for _, p := range []string{filepath.Join(dir, "opencode.jsonc"), filepath.Join(xdgOC, "opencode.jsonc")} {
		if err := os.WriteFile(p, []byte(inertCfg), 0o600); err != nil {
			cleanup()
			return "", nil, err
		}
	}
	return dir, cleanup, nil
}

// BuildIsolatedOpenCodeHostEnv builds the allowlisted host environment for
// unsandboxed `opencode ... --standalone` commands with OPENCODE_CONFIG_DIR and
// XDG_CONFIG_HOME pinned to cleanDir.
func BuildIsolatedOpenCodeHostEnv(srcEnv map[string]string, includeDB bool, cleanDir string) []string {
	isolated := make(map[string]string, len(srcEnv)+2)
	for k, v := range srcEnv {
		isolated[k] = v
	}
	if cleanDir != "" {
		isolated["OPENCODE_CONFIG_DIR"] = cleanDir
		isolated["XDG_CONFIG_HOME"] = cleanDir
	}
	return BuildOpenCodeAllowlistEnv(isolated, includeDB)
}

// ListOpenCodeSessions runs `opencode session list --standalone --format json`
// with a bounded timeout (default 1.5s) and allowlisted environment.
func ListOpenCodeSessions(ctx context.Context, opts OpenCodeListOptions) ([]SessionEntry, error) {
	bin := cmp.Or(opts.Binary, "opencode")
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
	wait := opts.Timeout
	if wait <= 0 {
		wait = defaultOpencodeListWait
	}
	runCtx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()

	cleanDir, cleanUp, dirErr := PrepareIsolatedOpenCodeHostDir()
	if dirErr != nil {
		return nil, dirErr
	}
	defer cleanUp()

	// #nosec G204 -- bin is resolved opencode executable with fixed read-only flags.
	cmd := exec.CommandContext(runCtx, bin, "session", "list", "--standalone", "--format", "json")
	cmd.Dir = cleanDir
	cmd.Env = BuildIsolatedOpenCodeHostEnv(opts.Env, opts.SelectsConfigDir, cleanDir)
	var stdout bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &stdout, remaining: int(MaxIndexFileBytes)}
	if err := RunInProcessGroup(cmd); err != nil {
		return nil, err
	}

	var rows []struct {
		ID        string `json:"id"`
		Title     string `json:"title"`
		Directory string `json:"directory"`
		CWD       string `json:"cwd"`
		Updated   int64  `json:"updated"`
		UpdatedAt string `json:"updated_at"`
		Time      struct {
			Updated int64 `json:"updated"`
		} `json:"time"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		return nil, err
	}
	out := make([]SessionEntry, 0, len(rows))
	for _, r := range rows {
		id := strings.TrimSpace(r.ID)
		if !harness.IsValidSessionToken(id) {
			continue
		}
		var updatedAt time.Time
		if ts := cmp.Or(r.Updated, r.Time.Updated); ts > 0 {
			if ts > 1_000_000_000_000 {
				updatedAt = time.UnixMilli(ts)
			} else {
				updatedAt = time.Unix(ts, 0)
			}
		} else if r.UpdatedAt != "" {
			if t, err := time.Parse(time.RFC3339, r.UpdatedAt); err == nil {
				updatedAt = t
			}
		}
		out = append(out, SessionEntry{
			Harness:   "opencode",
			SessionID: id,
			Workspace: SanitizePath(cmp.Or(r.Directory, r.CWD)),
			Title:     SanitizeTitle(ScrubText(r.Title, opts.ExactSecrets)),
			UpdatedAt: updatedAt,
		})
	}
	return out, nil
}

func extractAider(req ExtractRequest, maxBytes int64) ([]Turn, error) {
	histPath := aiderChatHistoryPath(req.SourceArgs, req.ProjectRoot)
	if histPath == "" {
		return nil, nil
	}
	f, _, err := openTranscriptFile(filepath.Dir(histPath), filepath.Base(histPath), maxBytes, true)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes))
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
			v := val
			if !hasEq && i+1 < len(args) {
				v = args[i+1]
			}
			if v != "" {
				if filepath.IsAbs(v) || projectRoot == "" {
					return v
				}
				return filepath.Join(projectRoot, v)
			}
		}
	}
	if projectRoot == "" {
		return ""
	}
	return filepath.Join(projectRoot, ".aider.chat.history.md")
}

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

// FindJSONLBySessionID locates a .jsonl transcript matching sessionID under rootDir.
func FindJSONLBySessionID(ctx context.Context, rootDir, sessionID string) (string, error) {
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
		if strings.Contains(d.Name(), sessionID) {
			matched = rel
			return filepath.SkipAll
		}
		f, _, ferr := openTranscriptFile(rootDir, rel, DefaultMaxInputBytes, false)
		if ferr != nil {
			return nil
		}
		found := JSONLHeaderHasSessionID(ctx, f, sessionID)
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

// JSONLHeaderHasSessionID inspects the first 4 JSONL records of r for sessionID.
func JSONLHeaderHasSessionID(ctx context.Context, r io.Reader, sessionID string) bool {
	seen := 0
	matched := false
	_ = ReadJSONLLinesUntil(ctx, r, MetaHeadTailBytes, func(line []byte) bool {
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

// ParseClaudeJSONLMeta extracts workspace, title, and head/tail snippets from
// bounded head and tail chunks of a Claude JSONL transcript, scrubbing secrets
// before truncating to title/snippet rune limits.
func ParseClaudeJSONLMeta(head, tail []byte, exactSecrets []string) SessionEntry {
	var workspace, customTitle, summary, firstPrompt, slug, lastSnippet string
	parseLine := func(line []byte, isTail bool) bool {
		var rec struct {
			Type        string `json:"type"`
			CWD         string `json:"cwd"`
			CustomTitle string `json:"customTitle"`
			Summary     string `json:"summary"`
			Slug        string `json:"slug"`
			Message     struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if workspace == "" && strings.TrimSpace(rec.CWD) != "" {
			workspace = strings.TrimSpace(rec.CWD)
		}
		if customTitle == "" && rec.CustomTitle != "" {
			customTitle = SanitizeTitle(ScrubText(rec.CustomTitle, exactSecrets))
		}
		if summary == "" && rec.Summary != "" {
			summary = SanitizeTitle(ScrubText(rec.Summary, exactSecrets))
		}
		if slug == "" && rec.Slug != "" {
			slug = SanitizeTitle(ScrubText(rec.Slug, exactSecrets))
		}
		if rec.Type == "user" || rec.Message.Role == "user" {
			text, _ := parseContentBlocks(rec.Message.Content)
			if text != "" {
				clean := SanitizeSnippet(ScrubText(text, exactSecrets), MaxSnippetRunes)
				if !isTail && firstPrompt == "" {
					firstPrompt = clean
				}
				lastSnippet = clean
			}
		} else if rec.Type == "assistant" || rec.Message.Role == "assistant" {
			text, _ := parseContentBlocks(rec.Message.Content)
			if text != "" {
				lastSnippet = SanitizeSnippet(ScrubText(text, exactSecrets), MaxSnippetRunes)
			}
		}
		return true
	}
	scanBoundedJSONLLines(head, func(line []byte) bool { return parseLine(line, false) })
	scanBoundedJSONLLines(tail, func(line []byte) bool { return parseLine(line, true) })
	return SessionEntry{
		Harness:          "claude",
		Workspace:        SanitizePath(workspace),
		Title:            firstNonEmptyTitle(customTitle, summary, firstPrompt, slug),
		FirstUserSnippet: firstPrompt,
		LastTurnSnippet:  lastSnippet,
	}
}

// ParsePiJSONLMeta extracts workspace, title, and head/tail snippets from
// bounded head and tail chunks of a Pi or OMP JSONL transcript, scrubbing
// secrets before truncating.
func ParsePiJSONLMeta(harnessName string, head, tail []byte, exactSecrets []string) SessionEntry {
	var sessionID, workspace, infoName, firstPrompt, lastSnippet string
	parseLine := func(line []byte, isTail bool) bool {
		var rec struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			CWD     string `json:"cwd"`
			Name    string `json:"name"`
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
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
		case "session_info":
			if infoName == "" && rec.Name != "" {
				infoName = SanitizeTitle(ScrubText(rec.Name, exactSecrets))
			}
		case "message":
			text, _ := parseContentBlocks(rec.Message.Content)
			if text != "" && (rec.Message.Role == "user" || rec.Message.Role == "assistant") {
				clean := SanitizeSnippet(ScrubText(text, exactSecrets), MaxSnippetRunes)
				if !isTail && firstPrompt == "" && rec.Message.Role == "user" {
					firstPrompt = clean
				}
				lastSnippet = clean
			}
		}
		return true
	}
	scanBoundedJSONLLines(head, func(line []byte) bool { return parseLine(line, false) })
	scanBoundedJSONLLines(tail, func(line []byte) bool { return parseLine(line, true) })
	return SessionEntry{
		Harness:          harnessName,
		SessionID:        sessionID,
		Workspace:        SanitizePath(workspace),
		Title:            firstNonEmptyTitle(infoName, firstPrompt),
		FirstUserSnippet: firstPrompt,
		LastTurnSnippet:  lastSnippet,
	}
}

// ParseCodexJSONLMeta extracts workspace, title, and head/tail snippets from
// bounded head and tail chunks of a Codex JSONL transcript, scrubbing secrets
// before truncating.
func ParseCodexJSONLMeta(head, tail []byte, exactSecrets []string) SessionEntry {
	var sessionID, workspace, firstPrompt, lastSnippet string
	parseLine := func(line []byte, isTail bool) bool {
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string          `json:"type"`
				ID      string          `json:"id"`
				CWD     string          `json:"cwd"`
				Role    string          `json:"role"`
				Message string          `json:"message"`
				Content json.RawMessage `json:"content"`
			} `json:"payload"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		switch rec.Type {
		case "session_meta":
			if sessionID == "" && strings.TrimSpace(rec.Payload.ID) != "" {
				sessionID = strings.TrimSpace(rec.Payload.ID)
			}
			if workspace == "" && strings.TrimSpace(rec.Payload.CWD) != "" {
				workspace = strings.TrimSpace(rec.Payload.CWD)
			}
		case "event_msg":
			switch rec.Payload.Type {
			case "user_message":
				if msg := SanitizeSnippet(ScrubText(rec.Payload.Message, exactSecrets), MaxSnippetRunes); msg != "" {
					if !isTail && firstPrompt == "" {
						firstPrompt = msg
					}
					lastSnippet = msg
				}
			case "agent_message":
				if msg := SanitizeSnippet(ScrubText(rec.Payload.Message, exactSecrets), MaxSnippetRunes); msg != "" {
					lastSnippet = msg
				}
			}
		case "response_item":
			if rec.Payload.Role == "user" || rec.Payload.Role == "assistant" {
				text, _ := parseContentBlocks(rec.Payload.Content)
				if msg := SanitizeSnippet(ScrubText(text, exactSecrets), MaxSnippetRunes); msg != "" {
					if !isTail && firstPrompt == "" && rec.Payload.Role == "user" {
						firstPrompt = msg
					}
					lastSnippet = msg
				}
			}
		}
		return true
	}
	scanBoundedJSONLLines(head, func(line []byte) bool { return parseLine(line, false) })
	scanBoundedJSONLLines(tail, func(line []byte) bool { return parseLine(line, true) })
	return SessionEntry{
		Harness:          "codex",
		SessionID:        sessionID,
		Workspace:        SanitizePath(workspace),
		Title:            firstNonEmptyTitle(firstPrompt),
		FirstUserSnippet: firstPrompt,
		LastTurnSnippet:  lastSnippet,
	}
}

// ParseAgyTranscriptMeta extracts head/tail snippets and workspace hints from an
// Antigravity brain/<uuid>/.system_generated/logs/transcript.jsonl file,
// scrubbing secrets before truncating.
func ParseAgyTranscriptMeta(head, tail []byte, exactSecrets []string) SessionEntry {
	var workspace, firstPrompt, lastSnippet string
	parseLine := func(line []byte, isTail bool) bool {
		var rec struct {
			Type      string `json:"type"`
			Content   string `json:"content"`
			Workspace string `json:"workspace"`
			CWD       string `json:"cwd"`
		}
		if json.Unmarshal(line, &rec) != nil {
			return true
		}
		if workspace == "" {
			workspace = strings.TrimSpace(cmp.Or(rec.Workspace, rec.CWD))
		}
		switch rec.Type {
		case "USER_INPUT":
			if msg := SanitizeSnippet(ScrubText(rec.Content, exactSecrets), MaxSnippetRunes); msg != "" {
				if !isTail && firstPrompt == "" {
					firstPrompt = msg
				}
				lastSnippet = msg
			}
		case "PLANNER_RESPONSE":
			if msg := SanitizeSnippet(ScrubText(rec.Content, exactSecrets), MaxSnippetRunes); msg != "" {
				lastSnippet = msg
			}
		}
		return true
	}
	scanBoundedJSONLLines(head, func(line []byte) bool { return parseLine(line, false) })
	scanBoundedJSONLLines(tail, func(line []byte) bool { return parseLine(line, true) })
	return SessionEntry{
		Harness:          "agy",
		Workspace:        SanitizePath(workspace),
		Title:            firstNonEmptyTitle(firstPrompt),
		FirstUserSnippet: firstPrompt,
		LastTurnSnippet:  lastSnippet,
	}
}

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
		case "text", "input_text", "output_text", "":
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

func firstNonEmptyTitle(candidates ...string) string {
	for _, c := range candidates {
		if clean := SanitizeTitle(c); clean != "" && utf8.ValidString(clean) {
			return clean
		}
	}
	return ""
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
