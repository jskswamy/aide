package usage

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jskswamy/aide/internal/config"
)

const (
	maxMetaJSONLBytes   = 64 * 1024
	maxIndexFileBytes   = 8 * 1024 * 1024
	maxSessionTitleRune = 120
)

var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

type sessionMetaDirs struct {
	claudeDirs     []string
	codexDirs      []string
	piSessionsDirs []string
}

type sessionMeta struct {
	project string
	title   string
}

// resolveSessionMetaDirs collects the profile-authorized directories for local
// session metadata enrichment. ScopeProfile reads strictly from scopeEnv;
// ScopeAll also includes default home directories when absent from scopeEnv
// and all configured Pi profile session dirs (excluded from AllEnv).
func resolveSessionMetaDirs(cfg *config.Config, scope Scope, scopeEnv []string, homeDir string) sessionMetaDirs {
	var out sessionMetaDirs
	scope = normalizeScope(scope)

	collectVar := func(varName string) []string {
		seen := map[string]bool{}
		var dirs []string
		for _, entry := range scopeEnv {
			if val, ok := strings.CutPrefix(entry, varName+"="); ok {
				for _, part := range strings.Split(val, ",") {
					addMetaDir(&dirs, seen, part)
				}
			}
		}
		slices.Sort(dirs)
		return dirs
	}

	seenClaude := map[string]bool{}
	for _, d := range collectClaudeConfigDirs(scopeEnv, homeDir, scope.Kind == ScopeAll) {
		addMetaDir(&out.claudeDirs, seenClaude, d)
	}
	slices.Sort(out.claudeDirs)
	out.codexDirs = collectVar("CODEX_HOME")
	out.piSessionsDirs = collectVar("PI_AGENT_DIR")

	if scope.Kind == ScopeAll {
		if len(out.codexDirs) == 0 && homeDir != "" {
			seen := map[string]bool{}
			addMetaDir(&out.codexDirs, seen, filepath.Join(homeDir, ".codex"))
		}
		seenPi := map[string]bool{}
		for _, d := range out.piSessionsDirs {
			seenPi[d] = true
		}
		if cfg != nil && len(cfg.Contexts) > 0 {
			for _, ctx := range cfg.Contexts {
				addMetaDir(&out.piSessionsDirs, seenPi, ctx.NativeConfigDir("pi", homeDir)+"/sessions")
			}
		} else if homeDir != "" {
			addMetaDir(&out.piSessionsDirs, seenPi, filepath.Join(homeDir, ".pi", "agent", "sessions"))
		}
		slices.Sort(out.piSessionsDirs)
	}

	return out
}

func addMetaDir(dst *[]string, seen map[string]bool, raw string) {
	d := strings.TrimSpace(raw)
	if d == "" || strings.HasPrefix(d, "/dev/null") {
		return
	}
	d = filepath.Clean(d)
	if seen[d] {
		return
	}
	info, err := os.Lstat(d)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return
	}
	seen[d] = true
	*dst = append(*dst, d)
}

// validateSessionID reports whether id is a safe single path-segment token.
func validateSessionID(id string) bool {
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

// sanitizeSessionTitle strips ANSI escapes and control characters, collapses
// whitespace to a single line, and truncates to maxSessionTitleRune runes.
func sanitizeSessionTitle(raw string) string {
	s := ansiEscapeRe.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(min(len(s), maxSessionTitleRune*2))
	prevSpace := true
	runes := 0
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !prevSpace && runes < maxSessionTitleRune {
				b.WriteByte(' ')
				runes++
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			continue
		}
		if runes >= maxSessionTitleRune {
			break
		}
		b.WriteRune(r)
		runes++
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

// sanitizeSessionPath strips ANSI escape sequences and non-printable/control
// runes (including CR/LF/BEL) from an untrusted session folder path while
// preserving legitimate spaces, then normalizes with filepath.Clean.
func sanitizeSessionPath(raw string) string {
	s := ansiEscapeRe.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	cleaned := strings.TrimSpace(b.String())
	if cleaned == "" {
		return ""
	}
	return filepath.Clean(cleaned)
}

// enrichSessions fills missing Project and Title fields on sessions in place
// using scoped local agent metadata stores.
func enrichSessions(sessions []Session, dirs sessionMetaDirs) {
	if len(sessions) == 0 {
		return
	}
	need := map[string]map[string][]int{}
	for i := range sessions {
		s := &sessions[i]
		if s.Project != "" && s.Title != "" {
			continue
		}
		if !validateSessionID(s.SessionID) {
			continue
		}
		ag := strings.ToLower(strings.TrimSpace(s.Agent))
		if ag == "" {
			continue
		}
		if need[ag] == nil {
			need[ag] = map[string][]int{}
		}
		need[ag][s.SessionID] = append(need[ag][s.SessionID], i)
	}

	applyMeta := func(idxs []int, m sessionMeta) {
		cleanProj := sanitizeSessionPath(m.project)
		for _, idx := range idxs {
			if sessions[idx].Project == "" && cleanProj != "" {
				sessions[idx].Project = cleanProj
			}
			if sessions[idx].Title == "" && m.title != "" {
				sessions[idx].Title = m.title
			}
		}
	}

	if claudeNeed := need["claude"]; len(claudeNeed) > 0 && len(dirs.claudeDirs) > 0 {
		resolved := enrichClaudeSessions(claudeNeed, dirs.claudeDirs)
		for id, m := range resolved {
			applyMeta(claudeNeed[id], m)
		}
	}
	if piNeed := need["pi"]; len(piNeed) > 0 && len(dirs.piSessionsDirs) > 0 {
		resolved := enrichPiSessions(piNeed, dirs.piSessionsDirs)
		for id, m := range resolved {
			applyMeta(piNeed[id], m)
		}
	}
	if codexNeed := need["codex"]; len(codexNeed) > 0 && len(dirs.codexDirs) > 0 {
		resolved := enrichCodexSessions(codexNeed, dirs.codexDirs)
		for id, m := range resolved {
			applyMeta(codexNeed[id], m)
		}
	}
}

func readSafeRegularBounded(root *os.Root, relPath string, maxBytes int64) ([]byte, error) {
	info, err := root.Lstat(relPath)
	if err != nil || !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	f, err := root.OpenFile(relPath, openReadNonBlockFlags, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	finfo, err := f.Stat()
	if err != nil || !finfo.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func enrichClaudeSessions(need map[string][]int, claudeDirs []string) map[string]sessionMeta {
	resolved := make(map[string]sessionMeta, len(need))
	for _, claudeDir := range claudeDirs {
		baseRoot, err := os.OpenRoot(claudeDir)
		if err != nil {
			continue
		}
		root, err := baseRoot.OpenRoot("projects")
		_ = baseRoot.Close()
		if err != nil {
			continue
		}
		projEntries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			_ = root.Close()
			continue
		}
		// Pass 1: fast O(1) lookup via sessions-index.json per project dir.
		for _, pe := range projEntries {
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			raw, rErr := readSafeRegularBounded(root, path.Join(pe.Name(), "sessions-index.json"), maxIndexFileBytes)
			if rErr != nil {
				continue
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
				continue
			}
			for _, e := range idx.Entries {
				if _, wanted := need[e.SessionID]; !wanted {
					continue
				}
				m := resolved[e.SessionID]
				if m.project == "" && strings.TrimSpace(e.ProjectPath) != "" {
					m.project = strings.TrimSpace(e.ProjectPath)
				}
				if m.title == "" {
					m.title = firstNonEmptyTitle(e.CustomTitle, e.Summary, e.FirstPrompt)
				}
				resolved[e.SessionID] = m
			}
		}

		// Pass 2: JSONL head scan for any still-missing project or title.
		for _, pe := range projEntries {
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			subEntries, err := fs.ReadDir(root.FS(), pe.Name())
			if err != nil {
				continue
			}
			for _, fe := range subEntries {
				if !fe.Type().IsRegular() {
					continue
				}
				name := fe.Name()
				if !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				id := strings.TrimSuffix(name, ".jsonl")
				if _, wanted := need[id]; !wanted {
					continue
				}
				if cur := resolved[id]; cur.project != "" && cur.title != "" {
					continue
				}
				raw, rErr := readSafeRegularBounded(root, path.Join(pe.Name(), name), maxMetaJSONLBytes)
				if rErr != nil {
					continue
				}
				m := mergeSessionMeta(resolved[id], parseClaudeJSONLMeta(raw))
				if m.project != "" || m.title != "" {
					resolved[id] = m
				}
			}
		}
		_ = root.Close()
	}
	return resolved
}

func parseClaudeJSONLMeta(raw []byte) sessionMeta {
	var project, customTitle, summary, firstPrompt, slug string
	scanJSONLLines(raw, func(line []byte) bool {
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
		if project == "" && strings.TrimSpace(rec.CWD) != "" {
			project = strings.TrimSpace(rec.CWD)
		}
		if customTitle == "" {
			customTitle = sanitizeSessionTitle(rec.CustomTitle)
		}
		if summary == "" {
			summary = sanitizeSessionTitle(rec.Summary)
		}
		if slug == "" {
			slug = sanitizeSessionTitle(rec.Slug)
		}
		if firstPrompt == "" && (rec.Type == "user" || rec.Message.Role == "user") {
			firstPrompt = extractContentText(rec.Message.Content)
		}
		return project == "" || customTitle == ""
	})
	return sessionMeta{
		project: project,
		title:   firstNonEmptyTitle(customTitle, summary, firstPrompt, slug),
	}
}

func enrichPiSessions(need map[string][]int, piDirs []string) map[string]sessionMeta {
	resolved := make(map[string]sessionMeta, len(need))
	for _, piDir := range piDirs {
		root, err := os.OpenRoot(piDir)
		if err != nil {
			continue
		}
		projEntries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			_ = root.Close()
			continue
		}
		for _, pe := range projEntries {
			if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
				continue
			}
			subEntries, err := fs.ReadDir(root.FS(), pe.Name())
			if err != nil {
				continue
			}
			for _, fe := range subEntries {
				if !fe.Type().IsRegular() {
					continue
				}
				name := fe.Name()
				if !strings.HasSuffix(name, ".jsonl") {
					continue
				}
				id := matchSessionIDFromFilename(name, need)
				if id == "" {
					continue
				}
				if cur := resolved[id]; cur.project != "" && cur.title != "" {
					continue
				}
				raw, rErr := readSafeRegularBounded(root, path.Join(pe.Name(), name), maxMetaJSONLBytes)
				if rErr != nil {
					continue
				}
				m := mergeSessionMeta(resolved[id], parsePiJSONLMeta(raw))
				if m.project != "" || m.title != "" {
					resolved[id] = m
				}
			}
		}
		_ = root.Close()
	}
	return resolved
}

func parsePiJSONLMeta(raw []byte) sessionMeta {
	var project, infoName, firstPrompt string
	scanJSONLLines(raw, func(line []byte) bool {
		var rec struct {
			Type    string `json:"type"`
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
			if project == "" && strings.TrimSpace(rec.CWD) != "" {
				project = strings.TrimSpace(rec.CWD)
			}
		case "session_info":
			if infoName == "" {
				infoName = sanitizeSessionTitle(rec.Name)
			}
		case "message":
			if firstPrompt == "" && rec.Message.Role == "user" {
				firstPrompt = extractContentText(rec.Message.Content)
			}
		}
		return project == "" || infoName == ""
	})
	return sessionMeta{
		project: project,
		title:   firstNonEmptyTitle(infoName, firstPrompt),
	}
}

func enrichCodexSessions(need map[string][]int, codexDirs []string) map[string]sessionMeta {
	resolved := make(map[string]sessionMeta, len(need))
	for _, codexDir := range codexDirs {
		baseRoot, err := os.OpenRoot(codexDir)
		if err != nil {
			continue
		}
		root, err := baseRoot.OpenRoot("sessions")
		_ = baseRoot.Close()
		if err != nil {
			continue
		}
		// Bounded depth-3 walk: YYYY/MM/DD/*.jsonl confined to root.FS().
		walkCodexLevel(root, ".", 0, func(relPath, fileName string) {
			id := matchSessionIDFromFilename(fileName, need)
			if id == "" {
				return
			}
			if cur := resolved[id]; cur.project != "" && cur.title != "" {
				return
			}
			raw, rErr := readSafeRegularBounded(root, relPath, maxMetaJSONLBytes)
			if rErr != nil {
				return
			}
			m := mergeSessionMeta(resolved[id], parseCodexJSONLMeta(raw))
			if m.project != "" || m.title != "" {
				resolved[id] = m
			}
		})
		_ = root.Close()
	}
	return resolved
}

func walkCodexLevel(root *os.Root, relDir string, depth int, onFile func(relPath, name string)) {
	if depth > 3 {
		return
	}
	entries, err := fs.ReadDir(root.FS(), relDir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.Type()&os.ModeSymlink != 0 {
			continue
		}
		childRel := e.Name()
		if relDir != "." && relDir != "" {
			childRel = path.Join(relDir, e.Name())
		}
		if e.IsDir() {
			walkCodexLevel(root, childRel, depth+1, onFile)
			continue
		}
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jsonl") {
			onFile(childRel, e.Name())
		}
	}
}

func parseCodexJSONLMeta(raw []byte) sessionMeta {
	var project, firstPrompt string
	scanJSONLLines(raw, func(line []byte) bool {
		var rec struct {
			Type    string `json:"type"`
			Payload struct {
				Type    string          `json:"type"`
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
			if project == "" && strings.TrimSpace(rec.Payload.CWD) != "" {
				project = strings.TrimSpace(rec.Payload.CWD)
			}
		case "event_msg":
			if firstPrompt == "" && rec.Payload.Type == "user_message" {
				firstPrompt = sanitizeSessionTitle(rec.Payload.Message)
			}
		case "response_item":
			if firstPrompt == "" && rec.Payload.Role == "user" {
				firstPrompt = extractContentText(rec.Payload.Content)
			}
		}
		return project == "" || firstPrompt == ""
	})
	return sessionMeta{
		project: project,
		title:   firstPrompt,
	}
}

func matchSessionIDFromFilename(fileName string, need map[string][]int) string {
	stem := strings.TrimSuffix(fileName, ".jsonl")
	if _, ok := need[stem]; ok {
		return stem
	}
	for id := range need {
		if strings.HasSuffix(stem, "_"+id) || strings.HasSuffix(stem, "-"+id) {
			return id
		}
	}
	return ""
}

func scanJSONLLines(raw []byte, fn func(line []byte) bool) {
	sc := bufio.NewScanner(bytes.NewReader(raw))
	sc.Buffer(make([]byte, 0, 8*1024), maxMetaJSONLBytes)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !fn(line) {
			return
		}
	}
}

func extractContentText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return sanitizeSessionTitle(s)
		}
		return ""
	}
	if trimmed[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			for _, p := range parts {
				if p.Type == "text" || p.Type == "input_text" || p.Type == "" {
					if clean := sanitizeSessionTitle(p.Text); clean != "" {
						return clean
					}
				}
			}
		}
	}
	return ""
}

func firstNonEmptyTitle(candidates ...string) string {
	for _, c := range candidates {
		if clean := sanitizeSessionTitle(c); clean != "" && utf8.ValidString(clean) {
			return clean
		}
	}
	return ""
}

func mergeSessionMeta(base, next sessionMeta) sessionMeta {
	if base.project == "" {
		base.project = next.project
	}
	if base.title == "" {
		base.title = next.title
	}
	return base
}
