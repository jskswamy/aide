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

// ListProfileSessions scans eligible local file-based transcript stores for
// the active profile (reading at most 64 KiB head + 64 KiB tail per file,
// capped at MaxFiles newest files), scrubs secrets, and on the built-in
// default profile filters out workspaces matched by named profiles.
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
	claudeIndex := map[string]SessionEntry{}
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

	var wsFilter *defaultWorkspaceFilter
	if isDefault {
		wsFilter = newDefaultWorkspaceFilter(opts.Config, opts.HomeDir)
	}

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
		if wsFilter != nil && !wsFilter.allow(entry.Workspace) {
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
	// On Linux default profile, Claude may have sessions in both
	// ~/.config/aide/claude (sandbox redirect) and ~/.claude.
	if isDefault && h == "claude" && home != "" {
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

func loadClaudeProjectIndex(projectsDir, projName string, index map[string]SessionEntry, exactSecrets []string) {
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
		index[e.SessionID] = SessionEntry{
			Harness:   "claude",
			SessionID: e.SessionID,
			Workspace: SanitizePath(e.ProjectPath),
			Title: firstNonEmptyTitle(
				ScrubText(e.CustomTitle, exactSecrets),
				ScrubText(e.Summary, exactSecrets),
				ScrubText(e.FirstPrompt, exactSecrets),
			),
			FirstUserSnippet: SanitizeSnippet(ScrubText(e.FirstPrompt, exactSecrets), MaxSnippetRunes),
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
					Title:     SanitizeTitle(ScrubText(rec.Title, exactSecrets)),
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
	claudeIndex map[string]SessionEntry,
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
	switch cand.harness {
	case "claude":
		entry = ParseClaudeJSONLMeta(head, tail, exactSecrets)
		entry.SessionID = cand.sessionID
		if idx, ok := claudeIndex[cand.sessionID]; ok {
			entry.Workspace = cmp.Or(idx.Workspace, entry.Workspace)
			entry.Title = cmp.Or(idx.Title, entry.Title)
			entry.FirstUserSnippet = cmp.Or(idx.FirstUserSnippet, entry.FirstUserSnippet)
		}
	case "codex":
		entry = ParseCodexJSONLMeta(head, tail, exactSecrets)
		entry.SessionID = cmp.Or(entry.SessionID, cand.sessionID)
	case "pi", "omp":
		entry = ParsePiJSONLMeta(cand.harness, head, tail, exactSecrets)
		entry.SessionID = cmp.Or(entry.SessionID, cand.sessionID)
	case "agy":
		entry = ParseAgyTranscriptMeta(head, tail, exactSecrets)
		entry.SessionID = cand.sessionID
		if hist, ok := agyHistory[cand.sessionID]; ok {
			entry.Workspace = cmp.Or(hist.Workspace, entry.Workspace)
			entry.Title = cmp.Or(hist.Title, entry.Title)
		}
	default:
		return SessionEntry{}, false
	}

	if !harness.IsValidSessionToken(entry.SessionID) {
		return SessionEntry{}, false
	}
	entry.Harness = cand.harness
	entry.UpdatedAt = cand.modTime
	return entry, true
}

// FilterProfileSessions applies the built-in default profile's workspace
// ownership filter to externally discovered entries (e.g. async OpenCode DB
// hydration) so named-profile repositories never leak into `default` search.
func FilterProfileSessions(cfg *config.Config, profileName, homeDir string, entries []SessionEntry) []SessionEntry {
	if len(entries) == 0 || (profileName != "" && profileName != config.DefaultProfileName) {
		return entries
	}
	wsFilter := newDefaultWorkspaceFilter(cfg, homeDir)
	out := make([]SessionEntry, 0, len(entries))
	for _, e := range entries {
		if wsFilter.allow(e.Workspace) {
			out = append(out, e)
		}
	}
	return out
}

// defaultWorkspaceFilter memoizes workspace ownership checks for the built-in
// default profile using EffectiveGitRemotes + 3-arg aidectx.Resolve.
type defaultWorkspaceFilter struct {
	cleanCfg            *config.Config
	homeDir             string
	hasNamedRemoteRules bool
	ambientDynamic      bool
	memo                map[string]bool
}

func newDefaultWorkspaceFilter(cfg *config.Config, homeDir string) *defaultWorkspaceFilter {
	f := &defaultWorkspaceFilter{
		homeDir: homeDir,
		memo:    map[string]bool{},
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
	for name, c := range cp.Contexts {
		if config.IsDefaultProfile(name) {
			continue
		}
		for _, r := range c.Match {
			if strings.TrimSpace(r.Remote) != "" {
				f.hasNamedRemoteRules = true
				break
			}
		}
		if f.hasNamedRemoteRules {
			break
		}
	}
	if f.hasNamedRemoteRules {
		f.ambientDynamic = aidectx.HasDynamicAmbientGitConfig(homeDir)
	}
	return f
}

func (f *defaultWorkspaceFilter) allow(workspace string) bool {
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

func (f *defaultWorkspaceFilter) evaluate(workspace string) bool {
	if f.cleanCfg == nil {
		return true
	}
	remotes := aidectx.RemoteLookup(func(string) string { return "" })
	if f.hasNamedRemoteRules {
		resolved, _, err := aidectx.EffectiveGitRemotes(workspace, f.homeDir, f.ambientDynamic)
		if err != nil {
			// Fail closed on deleted directories, invalid/spoofed worktrees, or
			// unresolvable dynamic git configs when named profiles use match.remote.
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
	if rc != nil && rc.Source == aidectx.SourceMatch && !config.IsDefaultProfile(rc.Name) {
		return false
	}
	return true
}

// FilterSessions ranks sessions by case-insensitive multi-token substring match
// across Title (3x), Workspace (2x), and FirstUserSnippet/LastTurnSnippet (1x),
// breaking ties by UpdatedAt descending.
func FilterSessions(sessions []SessionEntry, query string) []SessionEntry {
	tokens := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	if len(tokens) == 0 {
		return slices.Clone(sessions)
	}
	type scored struct {
		entry SessionEntry
		score int
	}
	var matches []scored
	for _, s := range sessions {
		title := strings.ToLower(s.Title)
		ws := strings.ToLower(s.Workspace)
		snip := strings.ToLower(s.FirstUserSnippet + " " + s.LastTurnSnippet)
		h := strings.ToLower(s.Harness)

		total := 0
		allMatched := true
		for _, tok := range tokens {
			tokScore := 0
			if strings.Contains(title, tok) {
				tokScore += 3
			}
			if strings.Contains(ws, tok) {
				tokScore += 2
			}
			if strings.Contains(snip, tok) {
				tokScore++
			}
			if tokScore == 0 && strings.Contains(h, tok) {
				tokScore = 1
			}
			if tokScore == 0 {
				allMatched = false
				break
			}
			total += tokScore
		}
		if allMatched {
			matches = append(matches, scored{entry: s, score: total})
		}
	}
	slices.SortFunc(matches, func(a, b scored) int {
		if c := cmp.Compare(b.score, a.score); c != 0 {
			return c
		}
		if c := b.entry.UpdatedAt.Compare(a.entry.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.entry.SessionID, b.entry.SessionID)
	})
	out := make([]SessionEntry, len(matches))
	for i, m := range matches {
		out[i] = m.entry
	}
	return out
}
