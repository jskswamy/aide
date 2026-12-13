// Opt-in Nix environment guard for macOS Seatbelt and Linux Landlock/bwrap.
//
// Activated by the built-in "nix" capability (EnableGuard: ["nix"]). Grants:
//   - nix-daemon Unix socket access (macOS Seatbelt + Linux Landlock/bwrap)
//   - Non-overlapping Linux read-only system Nix paths (/etc/nix, /etc/static/nix,
//     /nix/var/nix/{db,profiles,gcroots,temproots}) so bwrap never overmounts
//     the writable daemon socket
//   - XDG-aware Nix and nixpkgs user config reads (with under-$HOME symlink
//     widening for home-manager / nix-darwin setups)
//   - Unified (literal ...)-only APFS ancestor directory traversal for
//     ProjectRoot, MainWorktree, and active config bases without exposing
//     sibling directories or files.

package guards

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

type nixGuard struct{}

// NixGuard returns an opt-in guard for Nix, devenv, and devbox workflows.
func NixGuard() seatbelt.Guard { return &nixGuard{} }

func (g *nixGuard) Name() string { return "nix" }
func (g *nixGuard) Type() string { return "opt-in" }
func (g *nixGuard) Description() string {
	return "Nix daemon socket, workspace ancestor traversal, and Nix/nixpkgs config access"
}

func (g *nixGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}

	var result seatbelt.GuardResult

	// 1. Nix daemon Unix socket (macOS Seatbelt + Linux Landlock/bwrap).
	if expr := unixSocketPathLiterals(nixDaemonSocket); expr != "" {
		result.Rules = append(result.Rules,
			seatbelt.SectionAllow("Nix daemon socket"),
			seatbelt.AllowRule(fmt.Sprintf("(allow network-outbound\n%s\n)", expr)),
		)
	}
	result.Writable = append(result.Writable, nixDaemonSocket)

	// 2. Linux read-only system Nix paths. Subdirectories of /nix/var/nix are
	// listed individually (never /nix/var/nix itself) because applyBwrap emits
	// writable --bind-try before readable --ro-bind-try and would otherwise
	// overmount /nix/var/nix/daemon-socket/socket.
	result.Readable = append(result.Readable,
		"/etc/nix",
		"/etc/static/nix",
		"/nix/var/nix/db",
		"/nix/var/nix/profiles",
		"/nix/var/nix/gcroots",
		"/nix/var/nix/temproots",
	)

	// 3. XDG-aware Nix & nixpkgs user config (gated on absolute path so an
	// empty HomeDir with unset XDG_CONFIG_HOME never emits relative ".config").
	var ancestorTargets []string
	if ctx.ProjectRoot != "" {
		ancestorTargets = append(ancestorTargets, ctx.ProjectRoot)
	}
	if ctx.MainWorktree != "" {
		ancestorTargets = append(ancestorTargets, ctx.MainWorktree)
	}

	var cfgBases []string
	cfgBase := xdgBase(ctx, "XDG_CONFIG_HOME", ".config")
	if filepath.IsAbs(cfgBase) {
		cfgBases = append(cfgBases, cfgBase)
	}
	if ctx.HomeDir != "" {
		defaultCfg := ctx.HomePath(".config")
		if filepath.IsAbs(defaultCfg) && !slices.Contains(cfgBases, defaultCfg) {
			cfgBases = append(cfgBases, defaultCfg)
		}
	}

	var configSubpaths []string
	addReadableDir := func(dir string) {
		result.Readable = append(result.Readable, dir)
		if q, ok := seatbelt.QuoteSBPL(dir); ok {
			configSubpaths = append(configSubpaths, fmt.Sprintf("    (subpath %s)", q))
		}
		if resolved, ok := safeResolvedWidening(dir, ctx.HomeDir); ok {
			if q, ok := seatbelt.QuoteSBPL(resolved); ok {
				configSubpaths = append(configSubpaths, fmt.Sprintf("    (subpath %s)", q))
			}
		}
	}

	for _, cb := range cfgBases {
		for _, sub := range []string{"nix", "nixpkgs"} {
			dir := filepath.Join(cb, sub)
			addReadableDir(dir)
			ancestorTargets = append(ancestorTargets, dir)
		}
	}
	if ctx.HomeDir != "" {
		addReadableDir(ctx.HomePath(".nix-defexpr"))
	}

	if len(configSubpaths) > 0 {
		result.Rules = append(result.Rules,
			seatbelt.SectionAllow("Nix and nixpkgs user config (read-only)"),
			seatbelt.AllowRule(fmt.Sprintf("(allow file-read*\n%s\n)", strings.Join(configSubpaths, "\n"))),
		)
	}

	// 4. Unified strict-ancestor (literal ...)-only traversal for macOS APFS
	// path canonicalization (works for any user, HomeDir, ProjectRoot,
	// MainWorktree, external volume, symlink, or custom XDG_CONFIG_HOME).
	if ancestors := collectStrictAncestors(ancestorTargets, ctx.HomeDir); len(ancestors) > 0 {
		var litLines []string
		for _, a := range ancestors {
			if q, ok := seatbelt.QuoteSBPL(a); ok {
				litLines = append(litLines, fmt.Sprintf("    (literal %s)", q))
			}
		}
		if len(litLines) > 0 {
			result.Rules = append(result.Rules,
				seatbelt.SectionAllow("Nix APFS ancestor traversal (literal only)"),
				seatbelt.AllowRule(fmt.Sprintf("(allow file-read-metadata file-read-data\n%s\n)", strings.Join(litLines, "\n"))),
			)
		}
	}

	return result
}

// collectStrictAncestors returns the sorted, deduplicated strict ancestor
// directories of every path in targets (including symlink variants via
// pathVariants), excluding "/", "/Users", and cleanHome (which are already
// granted by system-runtime and filesystem guards).
func collectStrictAncestors(targets []string, homeDir string) []string {
	cleanHome := ""
	if homeDir != "" {
		cleanHome = filepath.Clean(homeDir)
	}
	seen := make(map[string]bool)
	for _, t := range targets {
		if t == "" {
			continue
		}
		for _, variant := range pathVariants(t) {
			if !filepath.IsAbs(variant) {
				continue
			}
			cur := filepath.Dir(variant)
			for cur != "/" && cur != "." {
				if cur != "/Users" && (cleanHome == "" || cur != cleanHome) {
					seen[cur] = true
				}
				next := filepath.Dir(cur)
				if next == cur {
					break
				}
				cur = next
			}
		}
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}
