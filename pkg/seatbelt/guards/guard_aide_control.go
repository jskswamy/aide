// Aide control-plane guard for macOS Seatbelt and Linux sandbox enforcement.
//
// Protects aide's own control state, confirmation key, session store,
// secrets store, approval/trust stores, configuration, and project
// .aide.yaml files from tampering by sandboxed agents. This is an
// "always" guard and cannot be unguarded.

package guards

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type aideControlGuard struct{}

// AideControlGuard returns an "always" Guard that protects aide's control
// plane, secrets, approval/trust stores, config, and .aide.yaml files.
func AideControlGuard() seatbelt.Guard { return &aideControlGuard{} }

func (g *aideControlGuard) Name() string { return "aide-control" }
func (g *aideControlGuard) Type() string { return "always" }
func (g *aideControlGuard) Description() string {
	return "Protects aide control state, secrets, config, approval store, and .aide.yaml from tampering"
}

func (g *aideControlGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}

	var result seatbelt.GuardResult
	rwSeen := make(map[string]bool)
	woSeen := make(map[string]bool)

	addRWDir := func(p string, denySockets bool) {
		for _, v := range pathVariants(p) {
			if rwSeen[v] {
				continue
			}
			rwSeen[v] = true
			result.Rules = append(result.Rules, DenyDir(v)...)
			if denySockets {
				if q, ok := seatbelt.QuoteSBPL(v); ok {
					result.Rules = append(result.Rules,
						seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (subpath %s)))`, q)),
						seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (subpath %s)))`, q)),
					)
				}
			}
			result.Protected = append(result.Protected, v)
		}
	}

	addWODir := func(p string) {
		for _, v := range pathVariants(p) {
			if woSeen[v] {
				continue
			}
			woSeen[v] = true
			result.Rules = append(result.Rules, seatbelt.DenySubpath(v, "file-write*"))
			result.WriteProtected = append(result.WriteProtected, v)
		}
	}

	addWOConfigFile := func(root string) {
		if root == "" {
			return
		}
		literal := filepath.Join(root, ".aide.yaml")
		nearest := filepath.Join(seatbelt.ResolveNearest(root), ".aide.yaml")
		resolved := seatbelt.ResolveOrSelf(literal)
		for _, v := range []string{literal, nearest, resolved} {
			if v == "" || woSeen[v] {
				continue
			}
			woSeen[v] = true
			result.Rules = append(result.Rules, seatbelt.DenyLiteral(v, "file-write*"))
			result.WriteProtected = append(result.WriteProtected, v)
		}
	}

	if ctx.HomeDir != "" {
		stateHome := xdgBase(ctx, "XDG_STATE_HOME", ".local/state")
		dataHome := xdgBase(ctx, "XDG_DATA_HOME", ".local/share")
		configHome := xdgBase(ctx, "XDG_CONFIG_HOME", ".config")

		result.Rules = append(result.Rules, seatbelt.SectionDeny("aide control plane (read+write deny)"))
		// Full read+write+socket deny: $XDG_STATE_HOME/aide and legacy ~/.local/state/aide
		// (blocks ctl/<pid>/api.sock connects and binds at the OS Seatbelt layer too).
		addRWDir(filepath.Join(stateHome, "aide"), true)
		addRWDir(ctx.HomePath(".local/state/aide"), true)

		// Full read+write+socket deny: ~/.local/run/aide (headless query scratch/socket dir).
		// When ctx.ScratchDir is set (ReadOnlyQuery) and every resolved variant is a strict
		// descendant of ~/.local/run/aide, exempt only ctx.ScratchDir while keeping
		// readdir/file-write* on the parent dir and all sibling hq-* subpaths/sockets denied.
		runDir := ctx.HomePath(".local/run/aide")
		runVariants := pathVariants(runDir)
		scratchVariants := strictScratchDescendants(ctx.ScratchDir, runVariants)
		var notScratchParts []string
		for _, sv := range scratchVariants {
			if q, ok := seatbelt.QuoteSBPL(sv); ok {
				notScratchParts = append(notScratchParts, fmt.Sprintf("(require-not (subpath %s))", q))
			}
		}
		if len(notScratchParts) == 0 {
			addRWDir(runDir, true)
		} else {
			notClause := strings.Join(notScratchParts, " ")
			for _, v := range runVariants {
				if rwSeen[v] {
					continue
				}
				rwSeen[v] = true
				qv, ok := seatbelt.QuoteSBPL(v)
				if !ok {
					continue
				}
				result.Rules = append(result.Rules,
					seatbelt.DenyRule(fmt.Sprintf(`(deny file-write* (literal %s))`, qv)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny file-read-data (require-all (subpath %s) %s))`, qv, notClause)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny file-write* (require-all (subpath %s) %s))`, qv, notClause)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (require-all (subpath %s) %s)))`, qv, notClause)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (require-all (subpath %s) %s)))`, qv, notClause)),
				)
				result.Protected = append(result.Protected, v)
			}
			result.Allowed = append(result.Allowed, scratchVariants...)
		}

		// Full read+write deny: $XDG_CONFIG_HOME/aide/secrets and ~/.config/aide/secrets.
		addRWDir(filepath.Join(configHome, "aide", "secrets"), false)
		addRWDir(ctx.HomePath(".config/aide/secrets"), false)

		result.Rules = append(result.Rules, seatbelt.SectionDeny("aide control plane (write deny)"))
		// Write-deny: $XDG_DATA_HOME/aide and ~/.local/share/aide (trust/consent approval stores).
		addWODir(filepath.Join(dataHome, "aide"))
		addWODir(ctx.HomePath(".local/share/aide"))

		// Write-deny: $XDG_CONFIG_HOME/aide and ~/.config/aide (config.yaml & profiles).
		addWODir(filepath.Join(configHome, "aide"))
		addWODir(ctx.HomePath(".config/aide"))
	}

	if ctx.ProjectRoot != "" || ctx.MainWorktree != "" {
		if ctx.HomeDir == "" {
			result.Rules = append(result.Rules, seatbelt.SectionDeny("aide control plane (write deny)"))
		}
		addWOConfigFile(ctx.ProjectRoot)
		addWOConfigFile(ctx.MainWorktree)
	}

	return result
}

func xdgBase(ctx *seatbelt.Context, envKey, relDefault string) string {
	if val, ok := ctx.EnvLookup(envKey); ok && !strings.ContainsAny(val, "\x00\r\n") {
		if trimmed := strings.TrimSpace(val); filepath.IsAbs(trimmed) {
			return filepath.Clean(trimmed)
		}
	}
	return ctx.HomePath(relDefault)
}

func pathVariants(p string) []string {
	if p == "" {
		return nil
	}
	clean := filepath.Clean(p)
	nearest := seatbelt.ResolveNearest(clean)
	resolved := seatbelt.ResolveOrSelf(clean)
	out := []string{clean}
	if nearest != clean {
		out = append(out, nearest)
	}
	if resolved != clean && resolved != nearest {
		out = append(out, resolved)
	}
	return out
}

// strictScratchDescendants returns pathVariants(scratchDir) only when every
// variant is a strict descendant of at least one runDir variant. Returns nil
// otherwise so a malformed or escaping ScratchDir cannot neutralize the
// ~/.local/run/aide deny.
func strictScratchDescendants(scratchDir string, runVariants []string) []string {
	if scratchDir == "" || len(runVariants) == 0 {
		return nil
	}
	variants := pathVariants(scratchDir)
	if len(variants) == 0 {
		return nil
	}
	sep := string(filepath.Separator)
	for _, sv := range variants {
		ok := false
		for _, rv := range runVariants {
			if sv != rv && strings.HasPrefix(sv, rv+sep) {
				ok = true
				break
			}
		}
		if !ok {
			return nil
		}
	}
	return variants
}
