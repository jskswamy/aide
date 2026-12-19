package launcher

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/pkg/conversation"
)

var listableConversationHarnesses = []string{"claude", "codex", "pi", "omp", "opencode", "agy"}

// ProfileConversationsOptions configures a profile-scoped conversation listing.
type ProfileConversationsOptions struct {
	Config           *config.Config
	ConfigDir        string
	ProfileName      string
	Context          config.Context
	HomeDir          string
	ExactSecrets     []string
	MaxSessions      int
	MaxRawCandidates int
}

// ProfileConversationStores builds explicit per-harness conversation.Store
// paths for listable harnesses eligible for profileName, verifying every
// resolved root/database resides under homeDir.
func ProfileConversationStores(
	cfg *config.Config,
	profileName string,
	profileCtx config.Context,
	homeDir string,
) (map[string]conversation.Store, map[string]string) {
	stores := make(map[string]conversation.Store, len(listableConversationHarnesses))
	skipped := make(map[string]string)
	for _, h := range listableConversationHarnesses {
		d, ok := harness.Lookup(h)
		if !ok || !d.EligibleForProfile(profileName) {
			skipped[h] = fmt.Sprintf("not eligible for profile %q", profileName)
			continue
		}
		store := profileStoreForListable(profileCtx, h, homeDir, nil)
		if len(store.Roots) == 0 && len(store.DBPaths) == 0 {
			continue
		}
		stores[h] = store
	}
	_ = cfg
	if len(skipped) == 0 {
		skipped = nil
	}
	return stores, skipped
}

func profileStoreForListable(profileCtx config.Context, h, homeDir string, envLookup func(string) string) conversation.Store {
	underHome := func(p string) bool {
		return p != "" && filepath.IsAbs(p) && (homeDir == "" || fsutil.IsUnderDir(p, homeDir))
	}
	switch h {
	case "claude":
		var roots []string
		addRoot := func(cand string) {
			if !underHome(cand) {
				return
			}
			clean := filepath.Clean(cand)
			for _, existing := range roots {
				if fsutil.SameDir(existing, clean) {
					return
				}
			}
			roots = append(roots, clean)
		}
		if envLookup != nil {
			if v := strings.TrimSpace(envLookup("CLAUDE_CONFIG_DIR")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{Roots: []string{filepath.Clean(v)}}
			}
		}
		addRoot(profileCtx.LaunchConfigDir("claude", homeDir, nil))
		// On Linux, sandboxed shared-profile Claude redirects state to
		// ~/.config/aide/claude while pre-sandbox history lives in ~/.claude.
		if !profileCtx.SelectsConfigDir() && strings.TrimSpace(profileCtx.Env["CLAUDE_CONFIG_DIR"]) == "" && homeDir != "" {
			addRoot(filepath.Join(homeDir, ".claude"))
		}
		if len(roots) == 0 {
			return conversation.Store{}
		}
		return conversation.Store{Roots: roots}
	case "codex":
		if envLookup != nil {
			if v := strings.TrimSpace(envLookup("CODEX_HOME")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{Roots: []string{filepath.Clean(v)}}
			}
		}
		dir := profileCtx.LaunchConfigDir("codex", homeDir, nil)
		if !underHome(dir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{filepath.Clean(dir)}}
	case "pi":
		if envLookup != nil {
			if v := strings.TrimSpace(envLookup("PI_CODING_AGENT_DIR")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{Roots: []string{filepath.Clean(v)}}
			}
		}
		dir := profileCtx.LaunchConfigDir("pi", homeDir, nil)
		if !underHome(dir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{filepath.Clean(dir)}}
	case "omp":
		if envLookup != nil {
			if v := cmp.Or(strings.TrimSpace(envLookup("OMP_CONFIG_DIR")), strings.TrimSpace(envLookup("PI_CODING_AGENT_DIR"))); v != "" && filepath.IsAbs(v) {
				return conversation.Store{Roots: []string{filepath.Clean(v)}}
			}
		}
		dir := profileCtx.LaunchConfigDir("omp", homeDir, nil)
		if !underHome(dir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{filepath.Clean(dir)}}
	case "agy":
		if homeDir == "" {
			return conversation.Store{}
		}
		dir := filepath.Join(homeDir, ".gemini", "antigravity-cli")
		if !underHome(dir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{filepath.Clean(dir)}}
	case "opencode":
		if profileCtx.SelectsConfigDir() && envLookup != nil {
			if v := strings.TrimSpace(envLookup("OPENCODE_DB")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{DBPaths: []string{filepath.Clean(v)}}
			}
			if v := strings.TrimSpace(envLookup("OPENCODE_CONFIG_DIR")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{DBPaths: []string{filepath.Join(filepath.Clean(v), "opencode.db")}}
			}
		}
		xdgData := ""
		if envLookup != nil {
			xdgData = envLookup("XDG_DATA_HOME")
		}
		if xdgData == "" {
			xdgData = os.Getenv("XDG_DATA_HOME")
		}
		dbPath := ResolveOpenCodeDBPath(profileCtx, homeDir, xdgData)
		if !underHome(dbPath) {
			return conversation.Store{}
		}
		return conversation.Store{DBPaths: []string{dbPath}}
	default:
		return conversation.Store{}
	}
}

// ProfileStoreForHarness resolves a single provider Store (including gemini and
// aider), honoring envLookup overrides from an active session's PrevSpec.Env.
// For aider, any --chat-history-file argument is confined inside projectRoot
// and validated against ControlPlaneChecker, never_allow, and active-profile
// sandbox/guard denies; blocked paths degrade to an empty Store{}.
func ProfileStoreForHarness(
	cfg *config.Config,
	configDir, profileName string,
	profileCtx config.Context,
	harnessName, projectRoot, homeDir string,
	sourceArgs []string,
	envLookup func(string) string,
) conversation.Store {
	h := strings.ToLower(strings.TrimSpace(harnessName))
	if cfg != nil && h != "" {
		h = strings.ToLower(strings.TrimSpace(cfg.HarnessOf(h)))
	}
	switch h {
	case "claude", "codex", "pi", "omp", "agy", "opencode":
		return profileStoreForListable(profileCtx, h, homeDir, envLookup)
	case "gemini":
		if envLookup != nil {
			if v := strings.TrimSpace(envLookup("GEMINI_HOME")); v != "" && filepath.IsAbs(v) {
				return conversation.Store{Roots: []string{filepath.Clean(v)}}
			}
		}
		dir := profileCtx.LaunchConfigDir("gemini", homeDir, nil)
		if dir == "" || !filepath.IsAbs(dir) {
			if homeDir == "" {
				return conversation.Store{}
			}
			dir = filepath.Join(homeDir, ".gemini")
		}
		if homeDir != "" && !fsutil.IsUnderDir(dir, homeDir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{filepath.Clean(dir)}}
	case "aider":
		if strings.TrimSpace(projectRoot) == "" || !filepath.IsAbs(projectRoot) {
			return conversation.Store{}
		}
		cleanRoot := filepath.Clean(projectRoot)
		histArg := parseAiderHistoryArg(sourceArgs)
		if histArg == "" {
			return conversation.Store{Roots: []string{cleanRoot}}
		}
		absHist := histArg
		if !filepath.IsAbs(absHist) {
			absHist = filepath.Join(cleanRoot, absHist)
		}
		absHist = filepath.Clean(absHist)
		if !fsutil.IsUnderDir(absHist, cleanRoot) {
			return conversation.Store{}
		}
		rel, err := filepath.Rel(cleanRoot, absHist)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return conversation.Store{}
		}
		if !isAiderHistoryPathAllowed(cfg, configDir, profileName, cleanRoot, absHist, homeDir) {
			return conversation.Store{}
		}
		return conversation.Store{Roots: []string{cleanRoot}, HistoryFile: rel}
	default:
		return conversation.Store{}
	}
}

func parseAiderHistoryArg(args []string) string {
	var found string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--chat-history-file" && i+1 < len(args) {
			found = strings.TrimSpace(args[i+1])
			i++
			continue
		}
		if after, ok := strings.CutPrefix(arg, "--chat-history-file="); ok {
			found = strings.TrimSpace(after)
		}
	}
	return found
}

func isAiderHistoryPathAllowed(cfg *config.Config, configDir, profileName, projectRoot, targetPath, homeDir string) bool {
	resolvedHome := homeDir
	if resolvedHome != "" {
		if rh, err := filepath.EvalSymlinks(resolvedHome); err == nil && rh != "" {
			resolvedHome = filepath.Clean(rh)
		}
	}
	pathVars := session.PathVars{
		Home:        cmp.Or(resolvedHome, homeDir),
		ConfigDir:   cmp.Or(configDir, xdgConfigDir(cmp.Or(resolvedHome, homeDir))),
		ProjectRoot: projectRoot,
	}
	if err := session.NewControlPlaneChecker(pathVars).Check(targetPath, false); err != nil {
		return false
	}
	if cfg == nil {
		return true
	}
	if len(cfg.NeverAllow) > 0 && session.MatchesNeverAllowWithVars(targetPath, cfg.NeverAllow, pathVars) {
		return false
	}
	cleanCfg := *cfg
	cleanCfg.ProjectOverride = nil
	remotes := aidectx.RemoteLookup(func(string) string { return "" })
	targetRC, err := aidectx.ResolveSelected(&cleanCfg, projectRoot, remotes, profileName)
	if err != nil {
		return false
	}
	envLookup := PreviewGetenv(targetRC.Context.Env, pathVars.Home)
	sbRes, err := ResolveSandbox(&cleanCfg, targetRC, SandboxInputs{
		ProjectRoot: projectRoot,
		HomeDir:     pathVars.Home,
		Getenv:      envLookup,
		Variants:    sandbox.VariantSelectionOptions{EnvLookup: envLookup},
	})
	if err != nil {
		return false
	}
	if sbRes.Disabled {
		return true
	}
	var sbCfg *config.SandboxPolicy
	if sbRes.Config != nil {
		cp := sbRes.Config.Clone()
		sbCfg = &cp
	} else {
		sbCfg = &config.SandboxPolicy{}
	}
	customDefs, err := config.CustomGuardDefs(&cleanCfg)
	if err != nil {
		return false
	}
	placeholderRuntimeDir := filepath.Join(os.TempDir(), "aide-workspace-check")
	policy, _, err := sandbox.PolicyFromConfigWithCustomGuards(sbCfg, sandbox.Paths{
		ProjectRoot: projectRoot,
		RuntimeDir:  placeholderRuntimeDir,
		HomeDir:     pathVars.Home,
		TempDir:     os.TempDir(),
		Env:         previewEnvSlice(targetRC.Context.Env, pathVars.Home),
	}, customDefs)
	if err != nil {
		return false
	}
	guardVars := pathVars
	guardVars.RuntimeDir = placeholderRuntimeDir
	if len(policy.ExtraDenied) > 0 && session.MatchesPathContainedWithVars(targetPath, policy.ExtraDenied, guardVars) {
		return false
	}
	for _, gr := range sandbox.EvaluateGuardsWithCustomGuards(policy, customDefs) {
		if len(gr.Protected) > 0 && session.MatchesPathContainedWithVars(targetPath, gr.Protected, guardVars) && !isAllowedByGuard(targetPath, gr.Allowed) {
			return false
		}
	}
	return true
}

// NewProfileWorkspaceFilter returns a goroutine-safe WorkspaceFilter that
// memoizes ValidateContinuationWorkspace results by cleaned workspace path.
func NewProfileWorkspaceFilter(cfg *config.Config, configDir, profileName, homeDir string) conversation.WorkspaceFilter {
	var (
		mu    sync.RWMutex
		cache = make(map[string]bool)
	)
	return func(workspace string) bool {
		ws := strings.TrimSpace(workspace)
		if ws == "" {
			return false
		}
		clean := filepath.Clean(ws)
		mu.RLock()
		if ok, hit := cache[clean]; hit {
			mu.RUnlock()
			return ok
		}
		mu.RUnlock()

		_, err := ValidateContinuationWorkspace(cfg, configDir, profileName, clean, homeDir)
		allowed := err == nil

		mu.Lock()
		cache[clean] = allowed
		mu.Unlock()
		return allowed
	}
}

// ListProfileConversations combines ProfileConversationStores,
// NewProfileWorkspaceFilter, and conversation.DefaultCatalog().List as the
// single profile-scoped listing entry point.
func ListProfileConversations(ctx context.Context, opts ProfileConversationsOptions) conversation.ListResult {
	stores, skipped := ProfileConversationStores(opts.Config, opts.ProfileName, opts.Context, opts.HomeDir)
	return conversation.DefaultCatalog().List(ctx, conversation.ListRequest{
		Stores:           stores,
		Skipped:          skipped,
		MaxSessions:      opts.MaxSessions,
		MaxRawCandidates: opts.MaxRawCandidates,
		ExactSecrets:     opts.ExactSecrets,
		WorkspaceFilter:  NewProfileWorkspaceFilter(opts.Config, opts.ConfigDir, opts.ProfileName, opts.HomeDir),
	})
}
