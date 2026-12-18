package context

import (
	"sort"
	"strings"

	"github.com/jskswamy/aide/internal/config"
)

// ExistingBind describes a colliding match rule already owned by another profile.
type ExistingBind struct {
	Profile string
	Rule    config.MatchRule
}

// EffectiveRemoteName returns r.RemoteName or DefaultRemoteName when unset.
func EffectiveRemoteName(r config.MatchRule) string {
	if r.RemoteName == "" {
		return DefaultRemoteName
	}
	return r.RemoteName
}

// RulesCollide reports whether two match rules refer to the same repo or path.
// Remote URLs are normalized via CanonicalizeRemotePattern so http/ssh/git variants
// match; remotes without a host (local paths) are compared verbatim.
func RulesCollide(a, b config.MatchRule) bool {
	if a.Path != "" && b.Path != "" {
		return a.Path == b.Path
	}
	if a.Remote != "" && b.Remote != "" {
		return EffectiveRemoteName(a) == EffectiveRemoteName(b) &&
			CanonicalizeRemotePattern(a.Remote) == CanonicalizeRemotePattern(b.Remote)
	}
	return false
}

// RemoteRuleCovers reports whether broad is a remote prefix glob ("<prefix>/*")
// that strictly covers narrow on the same effective remote_name.
func RemoteRuleCovers(broad, narrow config.MatchRule) bool {
	if broad.Remote == "" || narrow.Remote == "" {
		return false
	}
	if EffectiveRemoteName(broad) != EffectiveRemoteName(narrow) {
		return false
	}
	canonBroad := CanonicalizeRemotePattern(broad.Remote)
	if !strings.HasSuffix(canonBroad, "/*") {
		return false
	}
	canonNarrow := CanonicalizeRemotePattern(narrow.Remote)
	if canonNarrow == canonBroad {
		return false
	}
	prefix := strings.TrimSuffix(canonBroad, "*") // ends with "/"
	return strings.HasPrefix(canonNarrow, prefix)
}

// PruneSubsumedRemoteRules partitions rules into those kept and those pruned because
// broad strictly covers them via RemoteRuleCovers.
func PruneSubsumedRemoteRules(rules []config.MatchRule, broad config.MatchRule) (kept, pruned []config.MatchRule) {
	for _, r := range rules {
		if RemoteRuleCovers(broad, r) {
			pruned = append(pruned, r)
			continue
		}
		kept = append(kept, r)
	}
	return kept, pruned
}

// FindExistingBind returns the first profile (other than skipProfile) whose match
// rules collide with or cover/are covered by newRule, or nil if none match.
func FindExistingBind(cfg *config.Config, skipProfile string, newRule config.MatchRule) *ExistingBind {
	if cfg == nil {
		return nil
	}
	names := make([]string, 0, len(cfg.Contexts))
	for ctxName := range cfg.Contexts {
		if ctxName != skipProfile {
			names = append(names, ctxName)
		}
	}
	sort.Strings(names)
	for _, ctxName := range names {
		ctx := cfg.Contexts[ctxName]
		for _, r := range ctx.Match {
			if RulesCollide(r, newRule) {
				return &ExistingBind{Profile: ctxName, Rule: r}
			}
		}
	}
	return nil
}

// FindOverlappingProfile returns the first profile (other than skipProfile) whose
// match rules collide with or have a remote-prefix coverage overlap with newRule.
func FindOverlappingProfile(cfg *config.Config, skipProfile string, newRule config.MatchRule) *ExistingBind {
	if existing := FindExistingBind(cfg, skipProfile, newRule); existing != nil {
		return existing
	}
	if cfg == nil || newRule.Remote == "" {
		return nil
	}
	names := make([]string, 0, len(cfg.Contexts))
	for ctxName := range cfg.Contexts {
		if ctxName != skipProfile {
			names = append(names, ctxName)
		}
	}
	sort.Strings(names)
	for _, ctxName := range names {
		ctx := cfg.Contexts[ctxName]
		for _, r := range ctx.Match {
			if RemoteRuleCovers(r, newRule) || RemoteRuleCovers(newRule, r) {
				return &ExistingBind{Profile: ctxName, Rule: r}
			}
		}
	}
	return nil
}

// RemoveMatchRule returns rules with all entries that collide with target removed.
func RemoveMatchRule(rules []config.MatchRule, target config.MatchRule) []config.MatchRule {
	out := rules[:0:0]
	for _, r := range rules {
		if !RulesCollide(r, target) {
			out = append(out, r)
		}
	}
	return out
}
