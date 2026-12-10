package dashboard

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt"
)

const defaultAutocompleteMaxItems = 6

var secretEnvKeyRE = regexp.MustCompile(`(?i)(TOKEN|KEY|SECRET|PASSWORD|PASS|CREDENTIAL)`)

// RulePolarity specifies whether autocomplete is configuring an Allow rule
// (granting access) or a Block rule (denying access).
type RulePolarity int

const (
	// PolarityAllow configures an allow rule (readable/writable path or env_allow).
	PolarityAllow RulePolarity = iota
	// PolarityBlock configures a block rule (denied path, never_allow, env_deny, never_allow_env).
	PolarityBlock
)

// HostEnvKeySource suggests host environment variable key names while never
// storing, returning, or rendering environment variable values.
type HostEnvKeySource struct {
	Polarity      RulePolarity
	NeverAllowEnv []string
	ScrubEnv      []string
	Environ       func() []string
	MaxItems      int
}

// Suggest splits host environment entries on the first '=' and returns matching
// sanitized key names classified against envscrub, never_allow_env, and scrub_env.
func (h HostEnvKeySource) Suggest(query string) []tui.SuggestionItem {
	maxItems := h.MaxItems
	if maxItems <= 0 {
		maxItems = defaultAutocompleteMaxItems
	}

	rawQuery := strings.TrimSpace(query)
	if rawQuery == "*" {
		return nil
	}
	matchQuery := strings.TrimSuffix(rawQuery, "*")
	lowerQuery := strings.ToLower(matchQuery)

	keys := extractSanitizedEnvKeys(h.Environ)
	if len(keys) == 0 {
		return nil
	}

	var prefixMatches, substrMatches []string
	for _, k := range keys {
		if lowerQuery == "" {
			prefixMatches = append(prefixMatches, k)
			if len(prefixMatches) >= maxItems {
				break
			}
			continue
		}
		lk := strings.ToLower(k)
		switch {
		case strings.HasPrefix(lk, lowerQuery):
			prefixMatches = append(prefixMatches, k)
		case strings.Contains(lk, lowerQuery):
			substrMatches = append(substrMatches, k)
		}
	}

	matched := make([]string, 0, min(len(prefixMatches)+len(substrMatches), maxItems))
	for _, k := range prefixMatches {
		matched = append(matched, k)
		if len(matched) >= maxItems {
			break
		}
	}
	for _, k := range substrMatches {
		if len(matched) >= maxItems {
			break
		}
		matched = append(matched, k)
	}
	if len(matched) == 0 {
		return nil
	}

	credReg := envscrub.Credentials()
	redirects := envscrub.ConfigDirRedirects()

	items := make([]tui.SuggestionItem, 0, len(matched))
	for _, k := range matched {
		items = append(items, classifyEnvKey(k, h.Polarity, h.NeverAllowEnv, h.ScrubEnv, credReg, redirects))
	}
	return items
}

func extractSanitizedEnvKeys(environFn func() []string) []string {
	if environFn == nil {
		environFn = os.Environ
	}
	raw := environFn()
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	keys := make([]string, 0, len(raw))
	for _, entry := range raw {
		// Split on first '=' and immediately discard the value so secrets are
		// never retained in memory beyond os.Environ()'s ephemeral slice.
		rawKey, _, hasEq := strings.Cut(entry, "=")
		if !hasEq || rawKey == "" {
			continue
		}
		cleanKey := tui.SanitizeText(rawKey)
		if cleanKey == "" || seen[cleanKey] {
			continue
		}
		seen[cleanKey] = true
		keys = append(keys, cleanKey)
	}
	slices.Sort(keys)
	return keys
}

func classifyEnvKey(
	key string,
	polarity RulePolarity,
	neverAllowEnv, scrubEnv []string,
	credReg envscrub.Registry,
	redirects []string,
) tui.SuggestionItem {
	isSecretName := secretEnvKeyRE.MatchString(key)
	isRedirect := slices.Contains(redirects, key)
	isPinned := isRedirect || envscrub.IsPinnedEnvKey(key)
	isNeverAllow := envscrub.MatchAnyEnvPattern(neverAllowEnv, key)
	isScrub := envscrub.MatchAnyEnvPattern(scrubEnv, key)
	isCred := credReg.Matches(key)

	item := tui.SuggestionItem{
		Text: tui.SanitizeText(key),
	}

	if polarity == PolarityAllow {
		switch {
		case isRedirect:
			item.Blocked = true
			item.BlockReason = "pinned harness config-dir redirect (always scrubbed)"
		case isPinned:
			item.Blocked = true
			switch {
			case envscrub.IsProviderSecretName(key):
				item.BlockReason = "pinned provider credential (configure via AI Providers & Keys)"
			case envscrub.IsSecretMaterialName(key) || envscrub.IsProtocolSecretName(key) || strings.HasPrefix(key, "AIDE_GW_"):
				item.BlockReason = "pinned aide internal secret (always scrubbed)"
			default:
				item.BlockReason = "pinned provider variable (always scrubbed)"
			}
		case isNeverAllow:
			item.Blocked = true
			item.BlockReason = "blocked across all profiles (never_allow_env)"
		case isScrub:
			item.Blocked = true
			item.BlockReason = "always scrubbed by scrub_env policy"
		}
	}

	switch {
	case isSecretName:
		item.Badge = "secret key"
	case polarity == PolarityBlock && (isPinned || isNeverAllow || isScrub):
		item.Badge = "already blocked"
	case isNeverAllow:
		item.Badge = "always blocked"
	case isPinned:
		item.Badge = "pinned"
	case isScrub:
		item.Badge = "scrubbed"
	case isCred:
		item.Badge = "cloud"
	}

	item.Badge = tui.SanitizeText(item.Badge)
	item.BlockReason = tui.SanitizeText(item.BlockReason)
	return item
}

// PathSegmentSource provides segment-by-segment filesystem path suggestions
// with bounded directory reads and aide-control / never_allow polarity checks.
type PathSegmentSource struct {
	Polarity     RulePolarity
	Write        bool // true for Read & Write Allow rules; false for Read-Only Allow rules
	HomeDir      string
	CWD          string
	ConfigDir    string
	ProjectRoot  string
	RuntimeDir   string
	NeverAllow   []string
	IncludeFiles bool
	MaxItems     int
}

// Suggest expands ~ and / segment-by-segment using bounded File.ReadDir(256)
// lookups and classifies each candidate against seatbelt.ResolveNearest,
// session.CheckControlPlanePath, and NeverAllow.
func (p PathSegmentSource) Suggest(query string) []tui.SuggestionItem {
	maxItems := p.MaxItems
	if maxItems <= 0 {
		maxItems = defaultAutocompleteMaxItems
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		// On an empty prompt, offer clean directory starters (~/.config/, ~/, and CWD subdirs)
		// rather than dumping regular markdown/config files from CWD.
		var items []tui.SuggestionItem
		seen := map[string]bool{}
		addStarter := func(cand string) {
			if len(items) >= maxItems || seen[cand] {
				return
			}
			seen[cand] = true
			items = append(items, p.classifySuggestion(cand, true))
		}
		addStarter("~/")
		if p.HomeDir != "" {
			if info, err := os.Stat(filepath.Join(p.HomeDir, ".config")); err == nil && info.IsDir() {
				addStarter("~/.config/")
			}
		}
		cands, _ := tui.SuggestPathEntries("", p.HomeDir, p.CWD, maxItems, false)
		for _, c := range cands {
			addStarter(c.Text)
		}
		return items
	}
	cands, _ := tui.SuggestPathEntries(query, p.HomeDir, p.CWD, maxItems, p.IncludeFiles)
	if len(cands) == 0 {
		return nil
	}
	items := make([]tui.SuggestionItem, 0, len(cands))
	for _, c := range cands {
		items = append(items, p.classifySuggestion(c.Text, c.IsDir))
	}
	return items
}

func (p PathSegmentSource) pathContext() (home, cwd string, vars session.PathVars) {
	home = p.HomeDir
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	cwd = p.CWD
	if cwd == "" {
		cwd = "."
	}
	vars = session.PathVars{
		Home:        home,
		ConfigDir:   p.ConfigDir,
		ProjectRoot: p.ProjectRoot,
		RuntimeDir:  p.RuntimeDir,
	}
	return home, cwd, vars
}

func (p PathSegmentSource) classifyPath(rawPath string) tui.SuggestionItem {
	return p.classifyPathMode(rawPath, false)
}

func (p PathSegmentSource) classifySuggestion(rawPath string, isDir bool) tui.SuggestionItem {
	return p.classifyPathMode(rawPath, isDir)
}

func (p PathSegmentSource) classifyPathMode(rawPath string, allowAncestorNav bool) tui.SuggestionItem {
	home, cwd, vars := p.pathContext()
	checkTarget := strings.TrimSpace(rawPath)
	if base, ok := seatbelt.SplitSubtreePath(checkTarget); ok {
		checkTarget = base
	}
	expanded := homepath.Expand(checkTarget, home)
	if expanded != "" && !filepath.IsAbs(expanded) {
		expanded = filepath.Join(cwd, expanded)
	}
	resolved := seatbelt.ResolveNearest(expanded)

	probeTarget, probeResolved := checkTarget, resolved
	if allowAncestorNav && expanded != "" {
		// Probe a hypothetical child so strict ancestor directories (like "~/" or
		// "~/.config/") remain Tab-navigable for drill-down while directories at
		// or inside a protected subtree stay blocked.
		probeTarget = filepath.Join(expanded, "__aide_nav_probe__")
		if resolved != "" {
			probeResolved = filepath.Join(resolved, "__aide_nav_probe__")
		}
	}

	rwBlocked := session.CheckControlPlanePath(probeTarget, false, vars) != nil ||
		(probeResolved != "" && session.CheckControlPlanePath(probeResolved, false, vars) != nil)
	anyWriteBlocked := rwBlocked ||
		session.CheckControlPlanePath(probeTarget, true, vars) != nil ||
		(probeResolved != "" && session.CheckControlPlanePath(probeResolved, true, vars) != nil)
	woOnlyBlocked := !rwBlocked && anyWriteBlocked
	neverBlocked := matchesNeverAllowPaths(probeTarget, probeResolved, p.NeverAllow, vars)

	item := tui.SuggestionItem{
		Text: tui.SanitizeText(rawPath),
	}

	if p.Polarity == PolarityAllow {
		switch {
		case rwBlocked:
			item.Blocked = true
			item.Badge = "aide-control"
			item.BlockReason = "aide-control: read & write always blocked"
		case woOnlyBlocked && p.Write:
			item.Blocked = true
			item.Badge = "aide-control"
			item.BlockReason = "aide-control: writes always blocked"
		case neverBlocked:
			item.Blocked = true
			item.Badge = "always blocked"
			item.BlockReason = "blocked across all profiles (never_allow)"
		case woOnlyBlocked && !p.Write:
			item.Badge = "writes blocked"
		}
	} else {
		switch {
		case rwBlocked:
			item.Badge = "already blocked (read+write)"
		case woOnlyBlocked:
			item.Badge = "already blocked (write-only)"
		case neverBlocked:
			item.Badge = "already blocked"
		}
	}

	item.Badge = tui.SanitizeText(item.Badge)
	item.BlockReason = tui.SanitizeText(item.BlockReason)
	return item
}

func matchesNeverAllowPaths(rawTarget, resolvedTarget string, neverAllow []string, vars session.PathVars) bool {
	if len(neverAllow) == 0 {
		return false
	}
	normalized := normalizeNeverAllowPaths(neverAllow)
	if session.MatchesNeverAllowWithVars(rawTarget, normalized, vars) {
		return true
	}
	return resolvedTarget != "" && session.MatchesNeverAllowWithVars(resolvedTarget, normalized, vars)
}
