package usage

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/conversation"
)

const (
	maxMetaFilesScanned = 2000
	maxMetaEnrichTime   = 2 * time.Second
)

type sessionMetaDirs struct {
	claudeDirs     []string
	codexDirs      []string
	piSessionsDirs []string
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
	return harness.IsValidSessionToken(id)
}

// sanitizeSessionTitle strips ANSI escapes and control characters, collapses
// whitespace to a single line, and truncates to conversation.MaxTitleRunes runes.
func sanitizeSessionTitle(raw string) string {
	return conversation.SanitizeTitle(raw)
}

// sanitizeControlChars strips ANSI escape sequences and non-printable/control
// runes (including ESC, BEL, CR, LF, C1 controls) from untrusted usage data.
func sanitizeControlChars(raw string) string {
	return conversation.SanitizeControlChars(raw)
}

func sanitizeStringSlice(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if clean := sanitizeControlChars(item); clean != "" {
			out = append(out, clean)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sanitizeSessionPath strips ANSI escape sequences and non-printable/control
// runes (including CR/LF/BEL) from an untrusted session folder path while
// preserving legitimate spaces, then normalizes with filepath.Clean.
func sanitizeSessionPath(raw string) string {
	return conversation.SanitizePath(raw)
}

func normalizePiStoreRoots(piSessionsDirs []string) []string {
	if len(piSessionsDirs) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(piSessionsDirs))
	out := make([]string, 0, len(piSessionsDirs))
	for _, raw := range piSessionsDirs {
		d := filepath.Clean(raw)
		if filepath.Base(d) == "sessions" {
			d = filepath.Dir(d)
		}
		if d == "" || d == "." || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, d)
	}
	return out
}

// enrichSessions fills missing Project and Title fields on sessions in place
// using conversation.DefaultCatalog().LookupMeta, bounded by ctx, a shared
// 2000-file budget, and a 2s deadline so large histories never stall refresh.lock.
func enrichSessions(ctx context.Context, sessions []Session, dirs sessionMetaDirs) {
	if len(sessions) == 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return
	}
	enrichCtx, cancel := context.WithTimeout(ctx, maxMetaEnrichTime)
	defer cancel()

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

	cat := conversation.DefaultCatalog()
	remaining := maxMetaFilesScanned

	lookupAndApply := func(agent string, roots []string) {
		agentNeed := need[agent]
		if len(agentNeed) == 0 || len(roots) == 0 || remaining <= 0 || enrichCtx.Err() != nil {
			return
		}
		ids := make(map[string]struct{}, len(agentNeed))
		for id := range agentNeed {
			ids[id] = struct{}{}
		}
		resolved, scanned, _ := cat.LookupMeta(enrichCtx, agent, conversation.Store{Roots: roots}, ids, conversation.MetaOptions{
			MaxFilesScanned: remaining,
		})
		remaining -= scanned
		for id, meta := range resolved {
			cleanProj := sanitizeSessionPath(meta.Workspace)
			cleanTitle := sanitizeSessionTitle(meta.Title)
			for _, idx := range agentNeed[id] {
				if sessions[idx].Project == "" && cleanProj != "" {
					sessions[idx].Project = cleanProj
				}
				if sessions[idx].Title == "" && cleanTitle != "" {
					sessions[idx].Title = cleanTitle
				}
			}
		}
	}

	lookupAndApply("claude", dirs.claudeDirs)
	lookupAndApply("pi", normalizePiStoreRoots(dirs.piSessionsDirs))
	lookupAndApply("codex", dirs.codexDirs)
}
