package transcript

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
)

// DefaultMaxFiles caps the number of newest transcript files scanned per call.
const DefaultMaxFiles = 2000

// ListOptions configures profile-scoped Gear 0 local transcript discovery.
type ListOptions struct {
	Config       *config.Config
	ProfileName  string
	Context      config.Context
	HomeDir      string
	MaxFiles     int
	ExactSecrets []string
}

// ListResult reports discovered sessions and scan provenance badges.
type ListResult struct {
	Sessions         []SessionEntry
	ScannedHarnesses int
	SkippedHarnesses map[string]string
	Truncated        bool
	ScannedFiles     int
}

type scanCandidate struct {
	harness   string
	rootDir   string
	relPath   string
	sessionID string
	modTime   time.Time
}

type claudeIndexEntry struct {
	entry         SessionEntry
	explicitTitle string
}

// ListProfileSessions scans eligible local file-based transcript stores for
// the active profile (reading at most 256 KiB head + 64 KiB tail per file,
// capped at MaxFiles newest files), scrubs secrets, filters empty ghost and
// trivial 1-turn ping sessions, and enforces profile workspace ownership so
// default and named profiles remain strictly isolated even on shared stores.
func ListProfileSessions(ctx context.Context, opts ListOptions) ListResult {
	res := ListResult{
		SkippedHarnesses: map[string]string{},
	}
	if ctx != nil && ctx.Err() != nil {
		return res
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	isDefault := opts.ProfileName == "" || config.IsDefaultProfile(opts.ProfileName)

	var candidates []scanCandidate
	claudeIndex := map[string]claudeIndexEntry{}
	agyHistory := map[string]SessionEntry{}

	for _, d := range harness.All() {
		if ctx != nil && ctx.Err() != nil {
			return res
		}
		if !d.EligibleForProfile(opts.ProfileName) {
			if d.Name == "agy" {
				res.SkippedHarnesses["agy"] = "default profile only"
			}
			continue
		}
		if d.Name == "opencode" {
			// OpenCode sessions are hydrated asynchronously via ListOpenCodeSessions.
			continue
		}
		dirs := profileHarnessDirs(d.Name, opts.Context, opts.HomeDir, isDefault)
		if len(dirs) == 0 {
			continue
		}
		res.ScannedHarnesses++
		switch d.Name {
		case "claude":
			for _, dir := range dirs {
				collectClaudeCandidates(ctx, dir, &candidates)
			}
		case "codex":
			for _, dir := range dirs {
				collectCodexCandidates(ctx, dir, &candidates)
			}
		case "pi", "omp":
			for _, dir := range dirs {
				collectPiCandidates(ctx, d.Name, dir, &candidates)
			}
		case "agy":
			for _, dir := range dirs {
				collectAgyCandidates(ctx, dir, &candidates, agyHistory, opts.ExactSecrets)
			}
		}
	}

	// Sort newest-first and cap at maxFiles before reading file contents.
	slices.SortFunc(candidates, func(a, b scanCandidate) int {
		if c := b.modTime.Compare(a.modTime); c != 0 {
			return c
		}
		if c := cmp.Compare(a.harness, b.harness); c != 0 {
			return c
		}
		return cmp.Compare(a.relPath, b.relPath)
	})
	if len(candidates) > maxFiles {
		res.Truncated = true
		candidates = candidates[:maxFiles]
	}

	wsFilter := newProfileWorkspaceFilter(opts.Config, opts.ProfileName, opts.HomeDir)

	loadedClaudeProjects := map[string]bool{}
	dedup := map[string]SessionEntry{}
	for _, cand := range candidates {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if cand.harness == "claude" {
			projDir := path.Dir(cand.relPath)
			projKey := cand.rootDir + "\x00" + projDir
			if !loadedClaudeProjects[projKey] {
				loadedClaudeProjects[projKey] = true
				loadClaudeProjectIndex(cand.rootDir, projDir, claudeIndex, opts.ExactSecrets)
			}
		}
		entry, ok := readCandidateEntry(cand, claudeIndex, agyHistory, opts.ExactSecrets)
		if !ok {
			continue
		}
		res.ScannedFiles++
		if !wsFilter.allow(entry.Workspace) {
			continue
		}
		key := entry.Harness + "\x00" + entry.SessionID
		if prev, exists := dedup[key]; exists && !entry.UpdatedAt.After(prev.UpdatedAt) {
			continue
		}
		dedup[key] = entry
	}

	sessions := make([]SessionEntry, 0, len(dedup))
	for _, e := range dedup {
		sessions = append(sessions, e)
	}
	slices.SortFunc(sessions, func(a, b SessionEntry) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.Harness, b.Harness); c != 0 {
			return c
		}
		return cmp.Compare(a.SessionID, b.SessionID)
	})
	res.Sessions = sessions
	return res
}

func profileHarnessDirs(h string, c config.Context, home string, isDefault bool) []string {
	if h == "agy" {
		if !isDefault {
			return nil
		}
		if d := harness.AgyDataDir(home); d != "" {
			return []string{d}
		}
		return nil
	}
	primary := c.LaunchConfigDir(h, home, nil)
	var dirs []string
	addDir := func(d string) {
		if d == "" {
			return
		}
		clean := filepath.Clean(d)
		for _, existing := range dirs {
			if fsutil.SameDir(existing, clean) {
				return
			}
		}
		dirs = append(dirs, clean)
	}
	addDir(primary)
	// On Linux, any profile sharing global Claude state (no isolated config_dir
	// and no explicit CLAUDE_CONFIG_DIR) may have sessions in both
	// ~/.config/aide/claude (sandbox redirect) and ~/.claude.
	if !c.SelectsConfigDir() && c.Env["CLAUDE_CONFIG_DIR"] == "" && h == "claude" && home != "" {
		addDir(filepath.Join(home, ".claude"))
	}
	return dirs
}

func collectClaudeCandidates(ctx context.Context, claudeDir string, dst *[]scanCandidate) {
	projectsDir := harness.ClaudeProjectsDirForRoot(claudeDir)
	root, err := os.OpenRoot(projectsDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	projEntries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, pe := range projEntries {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
			continue
		}
		subEntries, err := fs.ReadDir(root.FS(), pe.Name())
		if err != nil {
			continue
		}
		for _, fe := range subEntries {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if !fe.Type().IsRegular() || !strings.HasSuffix(fe.Name(), ".jsonl") {
				continue
			}
			id := strings.TrimSuffix(fe.Name(), ".jsonl")
			if !harness.IsValidSessionToken(id) {
				continue
			}
			info, ierr := fe.Info()
			if ierr != nil {
				continue
			}
			*dst = append(*dst, scanCandidate{
				harness:   "claude",
				rootDir:   projectsDir,
				relPath:   path.Join(pe.Name(), fe.Name()),
				sessionID: id,
				modTime:   info.ModTime(),
			})
		}
	}
}

func loadClaudeProjectIndex(projectsDir, projName string, index map[string]claudeIndexEntry, exactSecrets []string) {
	if projName == "" || projName == "." {
		return
	}
	root, err := os.OpenRoot(projectsDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	f, _, ierr := OpenRegularInRoot(root, path.Join(projName, "sessions-index.json"))
	if ierr != nil {
		return
	}
	raw, rerr := io.ReadAll(io.LimitReader(f, MaxIndexFileBytes))
	_ = f.Close()
	if rerr != nil {
		return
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
		return
	}
	for _, e := range idx.Entries {
		if !harness.IsValidSessionToken(e.SessionID) {
			continue
		}
		explicitTitle := firstNonEmptyTitle(
			ScrubText(e.CustomTitle, exactSecrets),
			ScrubText(e.Summary, exactSecrets),
		)
		firstSnip := SanitizeSnippet(ScrubText(cleanTurnText(e.FirstPrompt), exactSecrets), MaxSnippetRunes)
		index[e.SessionID] = claudeIndexEntry{
			entry: SessionEntry{
				Harness:          "claude",
				SessionID:        e.SessionID,
				Workspace:        SanitizePath(e.ProjectPath),
				Title:            firstNonEmptyTitle(explicitTitle, firstSnip),
				FirstUserSnippet: firstSnip,
			},
			explicitTitle: explicitTitle,
		}
	}
}

func collectCodexCandidates(ctx context.Context, codexDir string, dst *[]scanCandidate) {
	sessionsDir := harness.CodexSessionsDirForRoot(codexDir)
	root, err := os.OpenRoot(sessionsDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	var walk func(relDir string, depth int)
	walk = func(relDir string, depth int) {
		if depth > 3 || (ctx != nil && ctx.Err() != nil) {
			return
		}
		entries, err := fs.ReadDir(root.FS(), relDir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if ctx != nil && ctx.Err() != nil {
				return
			}
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			child := e.Name()
			if relDir != "." && relDir != "" {
				child = path.Join(relDir, e.Name())
			}
			if e.IsDir() {
				walk(child, depth+1)
				continue
			}
			if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".jsonl") {
				continue
			}
			info, ierr := e.Info()
			if ierr != nil {
				continue
			}
			*dst = append(*dst, scanCandidate{
				harness:   "codex",
				rootDir:   sessionsDir,
				relPath:   child,
				sessionID: strings.TrimSuffix(e.Name(), ".jsonl"),
				modTime:   info.ModTime(),
			})
		}
	}
	walk(".", 0)
}

func collectPiCandidates(ctx context.Context, harnessName, baseDir string, dst *[]scanCandidate) {
	sessionsDir := harness.PiSessionsDirForRoot(baseDir)
	root, err := os.OpenRoot(sessionsDir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()

	projEntries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, pe := range projEntries {
		if ctx != nil && ctx.Err() != nil {
			return
		}
		if !pe.IsDir() || pe.Type()&os.ModeSymlink != 0 {
			continue
		}
		subEntries, err := fs.ReadDir(root.FS(), pe.Name())
		if err != nil {
			continue
		}
		for _, fe := range subEntries {
			if !fe.Type().IsRegular() || !strings.HasSuffix(fe.Name(), ".jsonl") {
				continue
			}
			info, ierr := fe.Info()
			if ierr != nil {
				continue
			}
			*dst = append(*dst, scanCandidate{
				harness:   harnessName,
				rootDir:   sessionsDir,
				relPath:   path.Join(pe.Name(), fe.Name()),
				sessionID: strings.TrimSuffix(fe.Name(), ".jsonl"),
				modTime:   info.ModTime(),
			})
		}
	}
}

func collectAgyCandidates(ctx context.Context, agyDataDir string, dst *[]scanCandidate, history map[string]SessionEntry, exactSecrets []string) {
	if ctx != nil && ctx.Err() != nil {
		return
	}
	dataRoot, err := os.OpenRoot(agyDataDir)
	if err != nil {
		return
	}
	defer func() { _ = dataRoot.Close() }()

	if f, _, herr := OpenRegularInRoot(dataRoot, "history.jsonl"); herr == nil {
		raw, rerr := io.ReadAll(io.LimitReader(f, MaxIndexFileBytes))
		_ = f.Close()
		if rerr == nil {
			scanBoundedJSONLLines(raw, func(line []byte) bool {
				var rec struct {
					ConversationID string `json:"conversation_id"`
					ID             string `json:"id"`
					Title          string `json:"title"`
					Workspace      string `json:"workspace"`
					CWD            string `json:"cwd"`
				}
				if json.Unmarshal(line, &rec) != nil {
					return true
				}
				id := strings.TrimSpace(cmp.Or(rec.ConversationID, rec.ID))
				if !harness.IsValidSessionToken(id) {
					return true
				}
				history[id] = SessionEntry{
					Harness:   "agy",
					SessionID: id,
					Workspace: SanitizePath(cmp.Or(rec.Workspace, rec.CWD)),
					Title:     SanitizeTitle(ScrubText(cleanTurnText(rec.Title), exactSecrets)),
				}
				return true
			})
		}
	}

	brainDir := filepath.Join(agyDataDir, "brain")
	brainRoot, err := os.OpenRoot(brainDir)
	if err != nil {
		return
	}
	defer func() { _ = brainRoot.Close() }()

	entries, err := fs.ReadDir(brainRoot.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || e.Type()&os.ModeSymlink != 0 || !harness.IsValidSessionToken(e.Name()) {
			continue
		}
		rel := path.Join(e.Name(), ".system_generated", "logs", "transcript.jsonl")
		info, ierr := brainRoot.Lstat(rel)
		if ierr != nil || !info.Mode().IsRegular() {
			continue
		}
		*dst = append(*dst, scanCandidate{
			harness:   "agy",
			rootDir:   brainDir,
			relPath:   rel,
			sessionID: e.Name(),
			modTime:   info.ModTime(),
		})
	}
}

func readCandidateEntry(
	cand scanCandidate,
	claudeIndex map[string]claudeIndexEntry,
	agyHistory map[string]SessionEntry,
	exactSecrets []string,
) (SessionEntry, bool) {
	root, err := os.OpenRoot(cand.rootDir)
	if err != nil {
		return SessionEntry{}, false
	}
	defer func() { _ = root.Close() }()

	f, info, err := OpenRegularInRoot(root, cand.relPath)
	if err != nil {
		return SessionEntry{}, false
	}
	head, tail, rerr := ReadHeadTail(f, info.Size())
	_ = f.Close()
	if rerr != nil {
		return SessionEntry{}, false
	}

	var entry SessionEntry
	var stats sessionTurnStats
	switch cand.harness {
	case "claude":
		entry, stats = parseClaudeJSONLMetaWithStats(head, tail, exactSecrets)
		entry.SessionID = cand.sessionID
		if idx, ok := claudeIndex[cand.sessionID]; ok {
			entry.Workspace = cmp.Or(idx.entry.Workspace, entry.Workspace)
			if idx.explicitTitle != "" {
				entry.Title = idx.explicitTitle
				stats.hasExplicitTitle = true
			} else if entry.Title == "" {
				entry.Title = idx.entry.Title
			}
			if entry.FirstUserSnippet == "" && idx.entry.FirstUserSnippet != "" {
				entry.FirstUserSnippet = idx.entry.FirstUserSnippet
				if stats.userTurnCount == 0 {
					recordUserTurn(&stats, idx.entry.FirstUserSnippet)
				}
			}
		}
	case "codex":
		entry, stats = parseCodexJSONLMetaWithStats(head, tail, exactSecrets)
		entry.SessionID = cmp.Or(entry.SessionID, cand.sessionID)
	case "pi", "omp":
		entry, stats = parsePiJSONLMetaWithStats(cand.harness, head, tail, exactSecrets)
		entry.SessionID = cmp.Or(entry.SessionID, cand.sessionID)
	case "agy":
		entry, stats = parseAgyTranscriptMetaWithStats(head, tail, exactSecrets)
		entry.SessionID = cand.sessionID
		if hist, ok := agyHistory[cand.sessionID]; ok {
			entry.Workspace = cmp.Or(hist.Workspace, entry.Workspace)
			if hist.Title != "" {
				entry.Title = hist.Title
				if !isTrivialPingMessage(hist.Title) {
					stats.hasExplicitTitle = true
				}
			}
		}
	default:
		return SessionEntry{}, false
	}

	if !harness.IsValidSessionToken(entry.SessionID) {
		return SessionEntry{}, false
	}
	if isEmptyGhostSession(entry, stats.hasExplicitTitle) {
		return SessionEntry{}, false
	}
	if isTrivialPingSession(entry, stats) {
		return SessionEntry{}, false
	}
	entry.Harness = cand.harness
	entry.UpdatedAt = cand.modTime
	return entry, true
}

func isTrivialPingSession(e SessionEntry, stats sessionTurnStats) bool {
	if stats.hasExplicitTitle {
		t := strings.TrimSpace(e.Title)
		if t != "" && t != e.SessionID && !isUUIDLike(t) {
			return false
		}
	}
	return stats.userTurnCount > 0 && stats.userTurnCount <= 2 && !stats.hasSubstantiveUser
}

func isEmptyGhostSession(e SessionEntry, hasExplicitTitle bool) bool {
	if e.FirstUserSnippet != "" || e.LastTurnSnippet != "" {
		return false
	}
	if !hasExplicitTitle {
		return true
	}
	t := strings.TrimSpace(e.Title)
	return t == "" || t == e.SessionID || isUUIDLike(t)
}

func isUUIDLike(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// FilterProfileSessions enforces profile workspace ownership on externally
// discovered entries (e.g. async OpenCode DB hydration) across both default and
// named profiles so shared stores never leak workspaces across profile boundaries.
func FilterProfileSessions(cfg *config.Config, profileName, homeDir string, entries []SessionEntry) []SessionEntry {
	if len(entries) == 0 {
		return entries
	}
	wsFilter := newProfileWorkspaceFilter(cfg, profileName, homeDir)
	out := make([]SessionEntry, 0, len(entries))
	for _, e := range entries {
		if wsFilter.allow(e.Workspace) {
			out = append(out, e)
		}
	}
	return out
}

// profileWorkspaceFilter memoizes workspace ownership checks for default and
// named profiles using EffectiveGitRemotes + 3-arg aidectx.Resolve.
type profileWorkspaceFilter struct {
	cleanCfg       *config.Config
	profileName    string
	isDefault      bool
	homeDir        string
	hasRemoteRules bool
	ambientDynamic bool
	memo           map[string]bool
}

func newProfileWorkspaceFilter(cfg *config.Config, profileName, homeDir string) *profileWorkspaceFilter {
	trimmedProfile := strings.TrimSpace(profileName)
	isDefault := trimmedProfile == "" || config.IsDefaultProfile(trimmedProfile)
	f := &profileWorkspaceFilter{
		profileName: trimmedProfile,
		isDefault:   isDefault,
		homeDir:     homeDir,
		memo:        map[string]bool{},
	}
	if cfg == nil {
		return f
	}
	cp := *cfg
	cp.ProjectOverride = nil
	if _, hasDefault := cp.Contexts[config.DefaultProfileName]; !hasDefault {
		cloned := maps.Clone(cp.Contexts)
		if cloned == nil {
			cloned = map[string]config.Context{}
		}
		cloned[config.DefaultProfileName] = config.Context{Name: config.DefaultProfileName}
		cp.Contexts = cloned
	}
	f.cleanCfg = &cp
	for _, c := range cp.Contexts {
		for _, r := range c.Match {
			if strings.TrimSpace(r.Remote) != "" {
				f.hasRemoteRules = true
				break
			}
		}
		if f.hasRemoteRules {
			break
		}
	}
	if f.hasRemoteRules {
		f.ambientDynamic = aidectx.HasDynamicAmbientGitConfig(homeDir)
	}
	return f
}

func (f *profileWorkspaceFilter) allow(workspace string) bool {
	ws := strings.TrimSpace(workspace)
	if ws == "" {
		return false
	}
	clean := filepath.Clean(ws)
	if allowed, ok := f.memo[clean]; ok {
		return allowed
	}
	allowed := f.evaluate(clean)
	f.memo[clean] = allowed
	return allowed
}

func (f *profileWorkspaceFilter) evaluate(workspace string) bool {
	if f.cleanCfg == nil {
		return true
	}
	remotes := aidectx.RemoteLookup(func(string) string { return "" })
	if f.hasRemoteRules {
		resolved, _, err := aidectx.EffectiveGitRemotes(workspace, f.homeDir, f.ambientDynamic)
		if err != nil {
			// Fail closed on deleted directories, invalid/spoofed worktrees, or
			// unresolvable dynamic git configs when profiles use match.remote.
			return false
		}
		if resolved != nil {
			remotes = resolved
		}
	}
	rc, rerr := aidectx.Resolve(f.cleanCfg, workspace, remotes)
	if rerr != nil {
		return false
	}
	if f.isDefault {
		if rc != nil && rc.Source == aidectx.SourceMatch && !config.IsDefaultProfile(rc.Name) {
			return false
		}
		return true
	}
	targetCtx, exists := f.cleanCfg.Contexts[f.profileName]
	if exists && len(targetCtx.Match) > 0 {
		return rc != nil && rc.Source == aidectx.SourceMatch && rc.Name == f.profileName
	}
	if rc != nil && rc.Source == aidectx.SourceMatch && rc.Name != f.profileName {
		return false
	}
	return true
}

// MaxMatchExcerptRunes bounds the SearchBody context snippet returned when a
// query token matches in middle turns rather than Title or head/tail snippets.
const MaxMatchExcerptRunes = 120

// ScoredSession pairs a matched SessionEntry with its relevance score and an
// optional SearchBody match excerpt (~120 runes around the matching token).
type ScoredSession struct {
	Entry        SessionEntry
	Score        int
	MatchExcerpt string
}

// ScoreSessions ranks sessions by case-insensitive multi-token substring and
// 1-edit typo tolerance across Title, Workspace, FirstUserSnippet/LastTurnSnippet,
// SearchBody, and Harness, populating MatchExcerpt when a token matched only in
// middle-turn SearchBody.
func ScoreSessions(sessions []SessionEntry, query string) []ScoredSession {
	q, tokens := tokenizeSearchQuery(query)
	if len(tokens) == 0 {
		out := make([]ScoredSession, len(sessions))
		for i, s := range sessions {
			out[i] = ScoredSession{Entry: s}
		}
		return out
	}

	qJoin := strings.Join(tokens, " ")
	type rankedItem struct {
		scored  ScoredSession
		origIdx int
	}
	matches := make([]rankedItem, 0, len(sessions))
	for idx, s := range sessions {
		title := strings.ToLower(s.Title)
		ws := strings.ToLower(s.Workspace)
		snip := strings.ToLower(s.FirstUserSnippet) + "\n" + strings.ToLower(s.LastTurnSnippet)
		body := strings.ToLower(s.SearchBody)
		h := strings.ToLower(s.Harness)

		fieldScore := 0
		matchedTokens := 0
		excerptTok := ""
		for _, tok := range tokens {
			tokScore := 0
			allowTypo := utf8.RuneCountInString(tok) >= 5

			inTitle := false
			if strings.Contains(title, tok) {
				tokScore += 4
				inTitle = true
			} else if allowTypo && containsWordWithinOneEdit(title, tok) {
				tokScore += 2
				inTitle = true
			}

			if strings.Contains(ws, tok) {
				tokScore += 3
			} else if allowTypo && containsWordWithinOneEdit(ws, tok) {
				tokScore += 2
			}

			inSnip := false
			if strings.Contains(snip, tok) {
				tokScore += 2
				inSnip = true
			} else if allowTypo && containsWordWithinOneEdit(snip, tok) {
				tokScore++
				inSnip = true
			}

			inBody := false
			if body != "" {
				if strings.Contains(body, tok) {
					tokScore++
					inBody = true
				} else if allowTypo && containsWordWithinOneEdit(body, tok) {
					tokScore++
					inBody = true
				}
			}
			if inBody && !inTitle && !inSnip && excerptTok == "" {
				excerptTok = tok
			}

			if strings.Contains(h, tok) || (allowTypo && withinOneEdit(h, tok)) {
				tokScore++
			}

			if tokScore > 0 {
				matchedTokens++
				fieldScore += tokScore
			}
		}

		allMatched := matchedTokens == len(tokens)
		if !allMatched && (len(tokens) < 2 || matchedTokens == 0 || fieldScore < 2) {
			continue
		}

		if len(tokens) >= 2 {
			if strings.Contains(title, q) || (qJoin != q && strings.Contains(title, qJoin)) {
				fieldScore += 10
			} else if strings.Contains(ws, q) || (qJoin != q && strings.Contains(ws, qJoin)) {
				fieldScore += 6
			}
		}

		total := fieldScore + matchedTokens*12
		if allMatched {
			total += 6
		}

		var excerpt string
		if excerptTok != "" {
			excerpt = extractSearchBodyExcerpt(s.SearchBody, excerptTok, MaxMatchExcerptRunes)
		}
		matches = append(matches, rankedItem{
			scored: ScoredSession{
				Entry:        s,
				Score:        total,
				MatchExcerpt: excerpt,
			},
			origIdx: idx,
		})
	}

	slices.SortFunc(matches, func(a, b rankedItem) int {
		if c := cmp.Compare(b.scored.Score, a.scored.Score); c != 0 {
			return c
		}
		if c := b.scored.Entry.UpdatedAt.Compare(a.scored.Entry.UpdatedAt); c != 0 {
			return c
		}
		if c := cmp.Compare(a.origIdx, b.origIdx); c != 0 {
			return c
		}
		return cmp.Compare(a.scored.Entry.SessionID, b.scored.Entry.SessionID)
	})

	out := make([]ScoredSession, len(matches))
	for i, m := range matches {
		out[i] = m.scored
	}
	return out
}

// FilterSessions ranks sessions using ScoreSessions and returns the matched
// SessionEntry slice in ranked order.
func FilterSessions(sessions []SessionEntry, query string) []SessionEntry {
	scored := ScoreSessions(sessions, query)
	out := make([]SessionEntry, len(scored))
	for i, s := range scored {
		out[i] = s.Entry
	}
	return out
}

func tokenizeSearchQuery(query string) (string, []string) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return "", nil
	}
	rawFields := strings.Fields(q)
	if len(rawFields) == 0 {
		return "", nil
	}
	minRunes := 2
	if len(rawFields) == 1 {
		minRunes = 1
	}
	tokens := make([]string, 0, len(rawFields))
	for _, rawTok := range rawFields {
		tok := strings.Trim(rawTok, ",.;:!?\"'()[]{}")
		if utf8.RuneCountInString(tok) < minRunes {
			continue
		}
		if !slices.Contains(tokens, tok) {
			tokens = append(tokens, tok)
		}
	}
	if len(tokens) == 0 {
		for _, rawTok := range rawFields {
			tok := strings.Trim(rawTok, ",.;:!?\"'()[]{}")
			if tok == "" {
				tok = rawTok
			}
			if tok != "" && !slices.Contains(tokens, tok) {
				tokens = append(tokens, tok)
			}
		}
	}
	return q, tokens
}

func isTokenWordRune(r rune, allowSep bool) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	return allowSep && (r == '-' || r == '_' || r == '.')
}

func containsWordWithinOneEdit(textLower, tok string) bool {
	if textLower == "" {
		return false
	}
	allowSep := strings.ContainsAny(tok, "-_.")
	tokBytes := len(tok)
	start := -1
	for i, r := range textLower {
		if isTokenWordRune(r, allowSep) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			word := textLower[start:i]
			start = -1
			if d := len(word) - tokBytes; d >= -4 && d <= 4 && withinOneEdit(word, tok) {
				return true
			}
		}
	}
	if start >= 0 {
		word := textLower[start:]
		if d := len(word) - tokBytes; d >= -4 && d <= 4 && withinOneEdit(word, tok) {
			return true
		}
	}
	return false
}

// withinOneEdit reports whether lowercase words a and b (each >= 4 runes) are
// within restricted Damerau-Levenshtein distance <= 1 (1 insertion, deletion,
// substitution, or adjacent transposition).
func withinOneEdit(a, b string) bool {
	if isASCIIString(a) && isASCIIString(b) {
		la, lb := len(a), len(b)
		if la < 4 || lb < 4 {
			return false
		}
		diff := la - lb
		if diff < -1 || diff > 1 {
			return false
		}
		if la == lb {
			for i := range la {
				if a[i] != b[i] {
					if a[i+1:] == b[i+1:] {
						return true
					}
					return i+1 < la && a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
				}
			}
			return true
		}
		short, long := a, b
		if la > lb {
			short, long = b, a
		}
		for i := range len(short) {
			if short[i] != long[i] {
				return short[i:] == long[i+1:]
			}
		}
		return true
	}

	if len(a) > 256 || len(b) > 256 {
		return false
	}
	var ra, rb [128]rune
	la := decodeBoundedRunes(a, &ra)
	lb := decodeBoundedRunes(b, &rb)
	if la < 4 || lb < 4 {
		return false
	}
	diff := la - lb
	if diff < -1 || diff > 1 {
		return false
	}
	if la == lb {
		for i := range la {
			if ra[i] != rb[i] {
				if equalRunes(ra[i+1:la], rb[i+1:lb]) {
					return true
				}
				return i+1 < la && ra[i] == rb[i+1] && ra[i+1] == rb[i] && equalRunes(ra[i+2:la], rb[i+2:lb])
			}
		}
		return true
	}
	short, ls, long, ll := &ra, la, &rb, lb
	if la > lb {
		short, ls, long, ll = &rb, lb, &ra, la
	}
	for i := range ls {
		if short[i] != long[i] {
			return equalRunes(short[i:ls], long[i+1:ll])
		}
	}
	return true
}

func isASCIIString(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func decodeBoundedRunes(s string, dst *[128]rune) int {
	n := 0
	for _, r := range s {
		if n >= len(dst) {
			return -1
		}
		dst[n] = r
		n++
	}
	return n
}

func equalRunes(a, b []rune) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func extractSearchBodyExcerpt(searchBody, tok string, maxRunes int) string {
	if searchBody == "" || tok == "" || maxRunes <= 0 {
		return ""
	}
	runes := []rune(searchBody)
	if len(runes) <= maxRunes {
		return searchBody
	}
	matchStart, matchLen := findTokenSpanInRunes(runes, tok)
	if matchLen == 0 {
		return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
	}
	budget := max(maxRunes-2, 1)
	before := max((budget-matchLen)/2, 0)
	winStart := max(matchStart-before, 0)
	winEnd := min(winStart+budget, len(runes))
	if winEnd == len(runes) {
		winStart = max(winEnd-budget, 0)
	}
	slice := strings.TrimSpace(string(runes[winStart:winEnd]))
	if winStart > 0 {
		slice = "…" + slice
	}
	if winEnd < len(runes) {
		slice += "…"
	}
	return slice
}

func findTokenSpanInRunes(runes []rune, tok string) (int, int) {
	tokRunes := []rune(tok)
	tLen := len(tokRunes)
	if tLen == 0 {
		return 0, 0
	}
	for i := 0; i+tLen <= len(runes); i++ {
		matched := true
		for j := range tLen {
			if unicode.ToLower(runes[i+j]) != tokRunes[j] {
				matched = false
				break
			}
		}
		if matched {
			return i, tLen
		}
	}
	allowSep := strings.ContainsAny(tok, "-_.")
	start := -1
	for i, r := range runes {
		if isTokenWordRune(r, allowSep) {
			if start < 0 {
				start = i
			}
			continue
		}
		if start >= 0 {
			word := strings.ToLower(string(runes[start:i]))
			if withinOneEdit(word, tok) {
				return start, i - start
			}
			start = -1
		}
	}
	if start >= 0 {
		word := strings.ToLower(string(runes[start:]))
		if withinOneEdit(word, tok) {
			return start, len(runes) - start
		}
	}
	return 0, 0
}
