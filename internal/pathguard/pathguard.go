// Package pathguard validates candidate filesystem paths for dynamic
// capability resolvers against sensitive, harness, aide, and system
// directories, and validates Seatbelt path strings against S-expression
// injection.
package pathguard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

// hostSystemRoots are host/system directories that env-derived grants must
// never target or overlap (outside $HOME and /run/user/<uid>).
var hostSystemRoots = []string{
	"/etc",
	"/var/run",
	"/private/var/run",
	"/usr",
	"/System",
	"/Library",
}

// sharedTempRoots are world-writable shared temp roots that env-derived grants
// must never target directly, and that GrantDir/GrantFile must not treat as
// per-user writable or file roots.
var sharedTempRoots = []string{
	"/tmp",
	"/private/tmp",
}

// Checker validates candidate filesystem paths before a dynamic capability
// resolver grants read, write, or Seatbelt socket access to them.
type Checker struct {
	home            string   // resolved $HOME
	runUser         string   // resolved /run/user/<uid>
	protected       []string // resolved protected dirs
	writableRoots   []string // resolved strict parent roots for env-derived writable dirs
	hostSystemRoots []string // resolved host/system roots (excluding /tmp)
	systemRoots     []string // resolved host/system + shared temp roots
}

// NewChecker builds a Checker for home using cfg and getenv to discover
// protected directories (sensitive home dirs, harness default/profile config
// dirs, aide's config dir) and permitted per-user writable roots.
func NewChecker(cfg *config.Config, home string, getenv func(string) string) Checker {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	var resolvedHome string
	if home != "" && filepath.IsAbs(home) {
		resolvedHome = fsutil.ResolveNearest(home)
	}
	c := Checker{
		home:      resolvedHome,
		runUser:   fsutil.ResolveNearest(fmt.Sprintf("/run/user/%d", os.Getuid())),
		protected: protectedDirs(cfg, home, getenv),
	}
	addRoot := func(dst *[]string, sr string) {
		r := fsutil.ResolveNearest(sr)
		if !slices.Contains(*dst, r) {
			*dst = append(*dst, r)
		}
		if !slices.Contains(*dst, sr) {
			*dst = append(*dst, sr)
		}
	}
	for _, sr := range hostSystemRoots {
		addRoot(&c.hostSystemRoots, sr)
		addRoot(&c.systemRoots, sr)
	}
	for _, sr := range sharedTempRoots {
		addRoot(&c.systemRoots, sr)
	}
	c.writableRoots = c.buildWritableRoots(resolvedHome)
	return c
}

// Grant returns literal's resolved path (and literal, when it differs) if it
// exists and may be granted, else nothing. underHome requires the resolved
// path to lie strictly inside $HOME; otherwise both literal and resolved paths
// must stay outside protected directories and host system roots (/etc, /usr,
// /var/run outside /run/user/<uid>, /System, /Library) and must not be a
// shared temp root (/tmp, /private/tmp) itself.
func (c Checker) Grant(literal string, underHome bool) []string {
	resolved, clean, ok := c.resolve(literal)
	if !ok || !c.allowed(resolved, underHome) || !c.allowedCleanNotProtected(clean) {
		return nil
	}
	cleanParent := fsutil.ResolveNearest(filepath.Dir(clean))
	canonClean := filepath.Join(cleanParent, filepath.Base(clean))
	if c.isHostSystemPath(clean) || c.isHostSystemPath(canonClean) {
		return nil
	}
	if !underHome {
		if c.isHostSystemPath(resolved) || c.isSharedTempRoot(resolved) ||
			c.isSharedTempRoot(clean) || c.isSharedTempRoot(canonClean) {
			return nil
		}
	}
	if resolved == clean {
		return []string{resolved}
	}
	return []string{resolved, clean}
}

// GrantDir is like Grant but additionally requires the resolved target to be
// an existing directory. Both the literal path (and its parent) and the
// resolved target must stay outside protected directories and inside allowed
// roots: per-user writable roots when requireWritableRoot is true, or
// $HOME / per-user writable roots / /nix/store when read-only.
func (c Checker) GrantDir(literal string, requireWritableRoot bool) []string {
	resolved, clean, ok := c.resolve(literal)
	if !ok {
		return nil
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return nil
	}
	if !c.allowed(resolved, false) || !c.allowedCleanPath(clean) {
		return nil
	}
	if requireWritableRoot {
		if !c.allowedWritableRoot(resolved) {
			return nil
		}
	} else {
		if !c.allowedFileRoot(resolved) {
			return nil
		}
	}
	if resolved == clean {
		return []string{resolved}
	}
	return []string{resolved, clean}
}

// GrantFile is like GrantDir but requires the resolved target to be an
// existing regular file outside protected directories, env files (.env, .env.*,
// .envrc), and arbitrary host paths (must live strictly inside $HOME, a
// per-user writable root, or /nix/store).
func (c Checker) GrantFile(literal string) []string {
	resolved, clean, ok := c.resolve(literal)
	if !ok {
		return nil
	}
	if isEnvFile(filepath.Base(clean)) || isEnvFile(filepath.Base(resolved)) {
		return nil
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if !c.allowed(resolved, false) || !c.allowedCleanPath(clean) {
		return nil
	}
	if !c.allowedFileRoot(resolved) {
		return nil
	}
	if resolved == clean {
		return []string{resolved}
	}
	return []string{resolved, clean}
}

func (c Checker) allowedCleanNotProtected(clean string) bool {
	if !c.allowed(clean, false) {
		return false
	}
	cleanParent := fsutil.ResolveNearest(filepath.Dir(clean))
	// Check canonicalized parent + base so a leaf symlink under a symlinked
	// $HOME at a protected path (e.g. <link-home>/.npmrc -> safe) is rejected.
	canonClean := filepath.Join(cleanParent, filepath.Base(clean))
	if !c.allowed(canonClean, false) {
		return false
	}
	for _, d := range c.protected {
		if fsutil.IsUnderDir(cleanParent, d) {
			return false
		}
	}
	return true
}

func (c Checker) allowedCleanPath(clean string) bool {
	if !c.allowedCleanNotProtected(clean) {
		return false
	}
	cleanParent := fsutil.ResolveNearest(filepath.Dir(clean))
	return c.allowedFileDirRoot(cleanParent)
}

func isEnvFile(name string) bool {
	lower := strings.ToLower(name)
	return lower == ".envrc" || lower == ".env" || strings.HasPrefix(lower, ".env.")
}

// SafeSeatbeltPath reports whether p is safe to interpolate inside a quoted
// Seatbelt S-expression string literal (e.g. (subpath "<p>")). It rejects
// empty strings, quotes, backslashes, parentheses, newlines, NUL, and any
// ASCII control characters.
func SafeSeatbeltPath(p string) bool {
	if p == "" {
		return false
	}
	for i := 0; i < len(p); i++ {
		b := p[i]
		if b < 0x20 || b == 0x7f || b == '"' || b == '\\' || b == '(' || b == ')' {
			return false
		}
	}
	return true
}

func (c Checker) resolve(literal string) (resolved, clean string, ok bool) {
	if !filepath.IsAbs(literal) || strings.Contains(literal, "{{") || strings.ContainsAny(literal, "*?[") {
		return "", "", false
	}
	clean = filepath.Clean(literal)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", "", false // missing, or a broken or looping link
	}
	if strings.Contains(resolved, "{{") || strings.ContainsAny(resolved, "*?[") {
		return "", "", false
	}
	return resolved, clean, true
}

func (c Checker) allowed(p string, underHome bool) bool {
	if p == string(filepath.Separator) || (c.home != "" && p == c.home) {
		return false
	}
	if underHome && (c.home == "" || !fsutil.IsUnderDir(p, c.home)) {
		return false
	}
	for _, d := range c.protected {
		if fsutil.IsUnderDir(p, d) || fsutil.IsUnderDir(d, p) {
			return false
		}
	}
	return true
}

func (c Checker) isHostSystemPath(p string) bool {
	if c.home != "" && p != c.home && fsutil.IsUnderDir(p, c.home) {
		return false
	}
	if c.runUser != "" {
		if p == c.runUser {
			return true
		}
		if fsutil.IsUnderDir(p, c.runUser) {
			return false
		}
	}
	for _, sr := range c.hostSystemRoots {
		if fsutil.IsUnderDir(p, sr) || fsutil.IsUnderDir(sr, p) {
			return true
		}
	}
	return false
}

func (c Checker) isSharedTempRoot(p string) bool {
	return p == "/tmp" || p == "/private/tmp"
}

func (c Checker) isSystemRoot(p string) bool {
	for _, sr := range c.systemRoots {
		if fsutil.IsUnderDir(p, sr) || fsutil.IsUnderDir(sr, p) {
			return true
		}
	}
	return false
}

func (c Checker) allowedWritableRoot(p string) bool {
	if c.home != "" && p != c.home && fsutil.IsUnderDir(p, c.home) {
		return true
	}
	for _, root := range c.writableRoots {
		if p != root && fsutil.IsUnderDir(p, root) {
			return true
		}
	}
	return false
}

func (c Checker) allowedFileRoot(p string) bool {
	if c.allowedWritableRoot(p) {
		return true
	}
	return c.isUnderNixStore(p)
}

func (c Checker) allowedFileDirRoot(dir string) bool {
	if c.home != "" && fsutil.IsUnderDir(dir, c.home) {
		return true
	}
	for _, root := range c.writableRoots {
		if fsutil.IsUnderDir(dir, root) {
			return true
		}
	}
	if c.isSystemRoot(dir) {
		return false
	}
	nixStore := fsutil.ResolveNearest("/nix/store")
	if fsutil.IsUnderDir(dir, nixStore) {
		return true
	}
	if nixStore != "/nix/store" && fsutil.IsUnderDir(dir, "/nix/store") {
		return true
	}
	return false
}

func (c Checker) isUnderNixStore(p string) bool {
	nixStore := fsutil.ResolveNearest("/nix/store")
	if p != nixStore && fsutil.IsUnderDir(p, nixStore) {
		return true
	}
	if nixStore != "/nix/store" && p != "/nix/store" && fsutil.IsUnderDir(p, "/nix/store") {
		return true
	}
	return false
}

func (c Checker) buildWritableRoots(resolvedHome string) []string {
	var roots []string
	add := func(d string, checkSystemRoot bool) {
		if d == "" || !filepath.IsAbs(d) {
			return
		}
		r := fsutil.ResolveNearest(d)
		if r == string(filepath.Separator) || r == "/tmp" || r == "/private/tmp" {
			return
		}
		if checkSystemRoot && c.isSystemRoot(r) {
			return
		}
		if !slices.Contains(roots, r) {
			roots = append(roots, r)
		}
	}
	add(resolvedHome, false)
	// /run/user/<uid> is an explicitly vetted per-user runtime root even on
	// Linux systems where /var/run symlinks to /run (putting /run in systemRoots).
	add(fmt.Sprintf("/run/user/%d", os.Getuid()), false)
	// Filter os.TempDir() against systemRoots so an attacker-controlled TMPDIR
	// (e.g. /etc, /run, or /tmp/sub) cannot widen writableRoots.
	add(os.TempDir(), true)
	return roots
}

// protectedDirs are the dirs no dynamic capability grant may overlap,
// resolved: the sensitive home dirs, dev-credentials and capability-gated
// credential paths, SOPS age private key locations, aide-control dirs (default
// $HOME and XDG-resolved), every harness's default config dir, every profile's
// config dirs (and dirs its env: points a harness at), never_allow paths, and
// user-defined custom guard paths.
func protectedDirs(cfg *config.Config, home string, getenv func(string) string) []string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	var dirs []string
	add := func(d string) {
		if !filepath.IsAbs(d) {
			return
		}
		clean := filepath.Clean(d)
		// Preserve parent-canonicalized path alongside the symlink target so a
		// dotfiles symlink (e.g. ~/.cargo/credentials.toml -> ~/dotfiles/...)
		// keeps both its parent dir (~/.cargo) and its target protected.
		if parentCanon := filepath.Join(fsutil.ResolveNearest(filepath.Dir(clean)), filepath.Base(clean)); !slices.Contains(dirs, parentCanon) {
			dirs = append(dirs, parentCanon)
		}
		if r := fsutil.ResolveNearest(clean); !slices.Contains(dirs, r) {
			dirs = append(dirs, r)
		}
	}
	xdgConfigBase := fsutil.XDG(getenv("XDG_CONFIG_HOME"), home, ".config")
	aideConfigDir := config.DirFrom(xdgConfigBase)
	tmplReplacer := strings.NewReplacer(
		"{{ .home }}", home,
		"{{.home}}", home,
		"{{ .config_dir }}", aideConfigDir,
		"{{.config_dir}}", aideConfigDir,
	)
	addProtectedPattern := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		p = tmplReplacer.Replace(p)
		if strings.Contains(p, "{{") {
			return
		}
		p = fsutil.ExpandHome(p, home)
		if !filepath.IsAbs(p) {
			return
		}
		if base, isSubtree := seatbelt.SplitSubtreePath(p); isSubtree {
			p = base
		}
		if strings.ContainsAny(p, "*?[{") {
			if matches, err := filepath.Glob(p); err == nil {
				for _, m := range matches {
					add(m)
				}
			}
		}
		add(p)
	}

	for _, rel := range modules.SensitiveHomeDirs() {
		add(filepath.Join(home, filepath.FromSlash(rel)))
	}
	for _, rel := range guards.DevCredentialRelPaths() {
		add(filepath.Join(home, filepath.FromSlash(rel)))
	}
	for _, rel := range modules.AllCapabilityCredentialRelPaths() {
		add(filepath.Join(home, filepath.FromSlash(rel)))
	}

	// SOPS age private keys (DD-4 / DD-13).
	add(filepath.Join(home, ".config", "sops"))
	if xdgConfigBase != "" {
		add(filepath.Join(xdgConfigBase, "sops"))
	}
	add(filepath.Join(home, "Library", "Application Support", "sops"))
	for _, rawKeyFile := range []string{getenv("SOPS_AGE_KEY_FILE"), os.Getenv("SOPS_AGE_KEY_FILE")} {
		if keyFile := strings.TrimSpace(rawKeyFile); keyFile != "" {
			add(fsutil.ExpandHome(keyFile, home))
		}
	}

	// aide-control directories (both default $HOME and XDG-resolved).
	add(filepath.Join(home, ".config", "aide"))
	add(aideConfigDir)
	add(filepath.Join(home, ".local", "state", "aide"))
	if stateBase := fsutil.XDG(getenv("XDG_STATE_HOME"), home, ".local/state"); stateBase != "" {
		add(filepath.Join(stateBase, "aide"))
	}
	add(filepath.Join(home, ".local", "share", "aide"))
	if dataBase := fsutil.XDG(getenv("XDG_DATA_HOME"), home, ".local/share"); dataBase != "" {
		add(filepath.Join(dataBase, "aide"))
	}
	add(filepath.Join(home, ".local", "run", "aide"))

	all := harness.All()
	for _, d := range all {
		add(d.DefaultDir(home))
	}
	if cfg == nil {
		return dirs
	}
	for _, p := range cfg.NeverAllow {
		addProtectedPattern(p)
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.CustomGuards)) {
		cg := cfg.CustomGuards[name]
		for _, p := range cg.Paths {
			addProtectedPattern(p)
		}
		if cg.EnvOverride != "" {
			if v := getenv(cg.EnvOverride); v != "" {
				parts := guards.SplitColonPaths(v)
				if len(parts) == 1 {
					addProtectedPattern(parts[0])
				}
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
		ctx := cfg.Contexts[name]
		for _, d := range all {
			if ctx.SelectsConfigDir() && d.SupportsProfiles() {
				add(ctx.NativeConfigDir(d.Name, home))
			}
			for _, key := range d.ConfigEnvKeys {
				if v := ctx.Env[key]; v != "" && !strings.Contains(v, "{{") {
					add(fsutil.ExpandHome(v, home))
				}
			}
		}
	}
	return dirs
}
