// Guard registry for the seatbelt modules package.
//
// Provides lookup, filtering, and expansion for all built-in guards.

package guards

import (
	"slices"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

// builtinGuards holds all registered guards in canonical order.
var builtinGuards []seatbelt.Guard

func init() {
	// always guards first
	builtinGuards = append(builtinGuards,
		BaseGuard(),
		SystemRuntimeGuard(),
		NetworkGuard(),
		AideControlGuard(),
		FilesystemGuard(),
		GitIntegrationGuard(), // git config parsing (read-only)
		KeychainGuard(),
		NodeToolchainGuard(),
		NixToolchainGuard(),
	)
	// default guards
	builtinGuards = append(builtinGuards,
		ProjectSecretsGuard(),
		DevCredentialsGuard(),
		AideSecretsGuard(),
		MultiplexerGuard(),
	)
	// opt-in guards (activated via capability EnableGuard)
	builtinGuards = append(builtinGuards,
		SSHGuard(),
		NixGuard(),
	)
}

// AllGuards returns the built-in guards in registration order, then the
// custom guards (see SetCustomGuards) sorted by name.
func AllGuards() []seatbelt.Guard { return all() }

func all() []seatbelt.Guard {
	customMu.RLock()
	defer customMu.RUnlock()
	return slices.Concat(builtinGuards, customGuards)
}

// GuardByName returns the guard with the given name, or (nil, false) if not found.
func GuardByName(name string) (seatbelt.Guard, bool) {
	for _, g := range all() {
		if g.Name() == name {
			return g, true
		}
	}
	return nil, false
}

// ByType returns all guards whose Type() equals typ.
func ByType(typ string) []seatbelt.Guard {
	var out []seatbelt.Guard
	for _, g := range all() {
		if g.Type() == typ {
			out = append(out, g)
		}
	}
	return out
}

// RetiredGuardGitRemote named a guard that only re-allowed outbound
// HTTPS; configs that still list it load and get nothing.
const RetiredGuardGitRemote = "git-remote"

// ExpandGuardName expands meta-guard names:
//   - "all-default" → all guards with type "default"
//   - a retired guard → nothing
//   - anything else → []string{name}
func ExpandGuardName(name string) []string {
	switch name {
	case RetiredGuardGitRemote:
		return nil
	case "all-default":
		var names []string
		for _, g := range all() {
			if g.Type() == "default" {
				names = append(names, g.Name())
			}
		}
		return names
	default:
		return []string{name}
	}
}

// DefaultGuardNames returns the names of all "always" and "default" guards.
func DefaultGuardNames() []string {
	var names []string
	for _, g := range all() {
		if g.Type() == "always" || g.Type() == "default" {
			names = append(names, g.Name())
		}
	}
	return names
}

// typeOrder assigns a stable sort key to guard types.
func typeOrder(typ string) int {
	switch typ {
	case "always":
		return 0
	case "default":
		return 1
	case "opt-in":
		return 2
	default:
		return 3
	}
}

// ResolveActiveGuards looks up guards by name and returns them ordered by type
// (always → default → opt-in). Unknown names are silently skipped — callers
// should validate names before calling this function.
// Within each type bucket the original order of names is preserved (stable
// insertion sort).
func ResolveActiveGuards(names []string) []seatbelt.Guard {
	// buckets indexed by typeOrder value
	buckets := make([][]seatbelt.Guard, 4)

	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if seen[name] {
			continue
		}
		g, ok := GuardByName(name)
		if !ok {
			continue
		}
		seen[name] = true
		idx := typeOrder(g.Type())
		buckets[idx] = append(buckets[idx], g)
	}

	var out []seatbelt.Guard
	for _, bucket := range buckets {
		out = append(out, bucket...)
	}
	return out
}
