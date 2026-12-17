package guards

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// GitConfigResult holds all file paths discovered from git configuration.
type GitConfigResult struct {
	ConfigFiles    []string
	ExcludesFile   string
	AttributesFile string
	GPGSign        bool   // commit.gpgsign = true found in any config
	GPGProgram     string // gpg.program override (empty = default gpg)
	GPGFormat      string // gpg.format: "openpgp" (default), "ssh", or "x509"
	SigningKey     string // user.signingkey: key identifier, file path, or literal pubkey
	Err            error
	Warnings       []string
}

// AllPaths returns a deduplicated list of all file paths from git configuration.
func (r *GitConfigResult) AllPaths() []string {
	seen := make(map[string]bool)
	var out []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, f := range r.ConfigFiles {
		add(f)
	}
	add(r.ExcludesFile)
	add(r.AttributesFile)
	return out
}

const (
	maxIncludeDepth   = 10
	maxTotalIncludes  = 64
	maxGitConfigBytes = 1 << 20 // 1 MiB
)

type includeState struct {
	inStack     map[string]bool
	total       int
	totalWarned bool
	depthWarned bool
}

// ParseGitConfigWithEnv parses git configuration files, honouring GIT_CONFIG_GLOBAL
// and GIT_CONFIG_SYSTEM environment variables when provided via envLookup.
func ParseGitConfigWithEnv(homeDir, projectRoot string, envLookup func(string) (string, bool)) *GitConfigResult {
	if envLookup == nil {
		envLookup = func(_ string) (string, bool) { return "", false }
	}
	result := &GitConfigResult{}
	globalConfig := ResolveSymlink(filepath.Join(homeDir, ".gitconfig"))
	xdgConfig := ResolveSymlink(xdgGitConfigPath(homeDir, envLookup))
	systemConfig := ResolveSymlink("/etc/gitconfig")

	if val, ok := envLookup("GIT_CONFIG_GLOBAL"); ok && val != "" {
		globalConfig = ResolveSymlink(seatbelt.ExpandHome(val, homeDir))
	}
	if val, ok := envLookup("GIT_CONFIG_SYSTEM"); ok && val != "" {
		systemConfig = ResolveSymlink(seatbelt.ExpandHome(val, homeDir))
	}

	result.ConfigFiles = []string{
		globalConfig, xdgConfig, systemConfig,
		ResolveSymlink(filepath.Join(homeDir, ".config", "git", "ignore")),
		ResolveSymlink(filepath.Join(homeDir, ".config", "git", "attributes")),
	}

	result.ExcludesFile = ResolveSymlink(filepath.Join(homeDir, ".gitignore"))
	result.AttributesFile = ResolveSymlink(filepath.Join(homeDir, ".config", "git", "attributes"))

	rootPath := globalConfig
	parsed := parseConfigFile(globalConfig)
	if parsed == nil {
		rootPath = xdgConfig
		parsed = parseConfigFile(xdgConfig)
	}
	if parsed == nil {
		result.Warnings = append(result.Warnings, "no global gitconfig found, using defaults")
		return result
	}

	state := &includeState{
		inStack: map[string]bool{rootPath: true},
	}
	applyGitConfig(parsed, filepath.Dir(rootPath), homeDir, projectRoot, result, 0, state)
	return result
}

func parseConfigFile(path string) *gitConfig {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxGitConfigBytes {
		return nil
	}

	f, err := os.Open(path) // #nosec G304 -- git config path resolved and validated by caller
	if err != nil {
		return nil
	}
	defer func() { _ = f.Close() }()

	info, err = f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxGitConfigBytes {
		return nil
	}

	data, err := io.ReadAll(io.LimitReader(f, maxGitConfigBytes+1))
	if err != nil || len(data) > maxGitConfigBytes {
		return nil
	}
	cfg, err := parseGitConfigINI(data)
	if err != nil {
		return nil
	}
	return cfg
}

// safeResolveGitPath expands ~ and resolves relative paths against baseDir,
// rejecting empty, control-character, ..-escaping, symlink-escaping, or
// outside-$HOME paths.
func safeResolveGitPath(rawPath, baseDir, homeDir string) (string, bool) {
	if rawPath == "" || strings.ContainsAny(rawPath, "\x00\r\n") {
		return "", false
	}
	p := seatbelt.ExpandHome(rawPath, homeDir)
	isRel := !filepath.IsAbs(p)
	var cleanBase string
	if isRel {
		if baseDir == "" {
			return "", false
		}
		cleanBase = filepath.Clean(baseDir)
		joined := filepath.Clean(filepath.Join(cleanBase, p))
		if !isWithinBase(cleanBase, joined) {
			return "", false
		}
		p = joined
	} else {
		p = filepath.Clean(p)
	}
	if isBrokenSymlink(p) {
		return "", false
	}
	resolved := ResolveSymlink(p)
	nearest := seatbelt.ResolveNearest(p)
	if isRel {
		if !isWithinBase(ResolveSymlink(cleanBase), resolved) || !isWithinBase(seatbelt.ResolveNearest(cleanBase), nearest) {
			return "", false
		}
	}
	if !pathUnderHome(nearest, homeDir) {
		return "", false
	}
	return resolved, true
}

func applyGitConfig(cfg *gitConfig, fileDir, homeDir, projectRoot string, result *GitConfigResult, depth int, state *includeState) {
	for _, e := range cfg.Entries {
		switch {
		case !e.HasSubsection && e.Section == "core" && e.Key == "excludesfile" && e.HasValue && e.Value != "":
			if p, ok := safeResolveGitPath(e.Value, fileDir, homeDir); ok {
				result.ExcludesFile = p
			}
		case !e.HasSubsection && e.Section == "core" && e.Key == "attributesfile" && e.HasValue && e.Value != "":
			if p, ok := safeResolveGitPath(e.Value, fileDir, homeDir); ok {
				result.AttributesFile = p
			}
		case !e.HasSubsection && e.Section == "commit" && e.Key == "gpgsign":
			switch {
			case !e.HasValue:
				result.GPGSign = true
			case strings.EqualFold(e.Value, "true"), e.Value == "1", strings.EqualFold(e.Value, "yes"), strings.EqualFold(e.Value, "on"):
				result.GPGSign = true
			case strings.EqualFold(e.Value, "false"), e.Value == "0", strings.EqualFold(e.Value, "no"), strings.EqualFold(e.Value, "off"), e.Value == "":
				result.GPGSign = false
			}
		case !e.HasSubsection && e.Section == "gpg" && e.Key == "program" && e.HasValue && e.Value != "":
			result.GPGProgram = e.Value
		case !e.HasSubsection && e.Section == "gpg" && e.Key == "format" && e.HasValue && e.Value != "":
			result.GPGFormat = e.Value
		case !e.HasSubsection && e.Section == "user" && e.Key == "signingkey" && e.HasValue && e.Value != "":
			result.SigningKey = e.Value
		case !e.HasSubsection && e.Section == "include" && e.Key == "path" && e.HasValue && e.Value != "":
			processInclude(e.Value, fileDir, homeDir, projectRoot, result, depth, state)
		case e.HasSubsection && e.Section == "includeif" && e.Key == "path" && e.HasValue && e.Value != "":
			if evaluateIncludeCondition(e.Subsection, projectRoot, homeDir) {
				processInclude(e.Value, fileDir, homeDir, projectRoot, result, depth, state)
			}
		}
	}
}

func processInclude(rawPath, fileDir, homeDir, projectRoot string, result *GitConfigResult, depth int, state *includeState) {
	resolved, ok := safeResolveGitPath(rawPath, fileDir, homeDir)
	if !ok {
		return
	}
	if state.inStack[resolved] {
		result.Warnings = append(result.Warnings, fmt.Sprintf("include cycle detected: %s", resolved))
		return
	}
	if state.total >= maxTotalIncludes {
		if !state.totalWarned {
			result.Warnings = append(result.Warnings, "max total includes reached")
			state.totalWarned = true
		}
		return
	}
	if depth >= maxIncludeDepth {
		if !state.depthWarned {
			result.Warnings = append(result.Warnings, "max include depth reached")
			state.depthWarned = true
		}
		return
	}
	state.total++
	incCfg := parseConfigFile(resolved)
	if incCfg == nil {
		return
	}
	result.ConfigFiles = append(result.ConfigFiles, resolved)
	state.inStack[resolved] = true
	applyGitConfig(incCfg, filepath.Dir(resolved), homeDir, projectRoot, result, depth+1, state)
	delete(state.inStack, resolved)
}

func evaluateIncludeCondition(condition, projectRoot, homeDir string) bool {
	if projectRoot == "" {
		return false
	}
	if pattern, ok := strings.CutPrefix(condition, "gitdir:"); ok {
		return matchGitDir(pattern, projectRoot, homeDir, false)
	}
	if pattern, ok := strings.CutPrefix(condition, "gitdir/i:"); ok {
		return matchGitDir(pattern, projectRoot, homeDir, true)
	}
	return false
}

func matchGitDir(pattern, projectRoot, homeDir string, caseInsensitive bool) bool {
	gitDir := filepath.Join(projectRoot, ".git")
	pattern = seatbelt.ExpandHome(pattern, homeDir)

	// Trailing / in gitdir: patterns means "match as prefix" (any repo
	// under this directory). expandTilde uses string concatenation
	// instead of filepath.Join to preserve the trailing slash.
	if strings.HasSuffix(pattern, "/") {
		prefix := pattern
		target := gitDir + "/"
		if caseInsensitive {
			prefix = strings.ToLower(prefix)
			target = strings.ToLower(target)
		}
		return strings.HasPrefix(target, prefix)
	}

	if caseInsensitive {
		return strings.EqualFold(gitDir, pattern)
	}
	return gitDir == pattern
}

func xdgGitConfigPath(homeDir string, envLookup func(string) (string, bool)) string {
	if envLookup != nil {
		if xdg, ok := envLookup("XDG_CONFIG_HOME"); ok && xdg != "" {
			return filepath.Join(xdg, "git", "config")
		}
	}
	return filepath.Join(homeDir, ".config", "git", "config")
}
