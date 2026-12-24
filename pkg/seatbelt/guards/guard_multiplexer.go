// Multiplexer isolation guard for macOS Seatbelt and Linux sandbox enforcement.
//
// Blocks Unix domain control sockets and state directories across Rex, Herdr,
// tmux, WezTerm, Zellij, and Kitty by default so sandboxed agents cannot inject
// keystrokes or execute unsandboxed host commands via multiplexer RPC. Individual
// multiplexers can be opted in via capabilities (rex, herdr, tmux, wezterm,
// zellij, kitty), which populate ctx.AllowedMultiplexers.

package guards

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jskswamy/aide/pkg/seatbelt"
)

var currentUID = os.Getuid

type multiplexerGuard struct{}

// MultiplexerGuard returns a "default" Guard that blocks access to terminal
// multiplexer control sockets and state directories.
func MultiplexerGuard() seatbelt.Guard { return &multiplexerGuard{} }

func (g *multiplexerGuard) Name() string { return "multiplexer" }
func (g *multiplexerGuard) Type() string { return "default" }
func (g *multiplexerGuard) Description() string {
	return "Blocks terminal multiplexer control sockets and state directories (Rex, Herdr, tmux, WezTerm, Zellij, Kitty)"
}

func (g *multiplexerGuard) Rules(ctx *seatbelt.Context) seatbelt.GuardResult {
	if ctx == nil {
		return seatbelt.GuardResult{}
	}

	allowed := make(map[string]bool, len(ctx.AllowedMultiplexers))
	for _, m := range ctx.AllowedMultiplexers {
		allowed[m] = true
	}

	var result seatbelt.GuardResult
	result.Rules = append(result.Rules, seatbelt.SectionDeny("terminal multiplexers"))

	protectedSeen := make(map[string]bool)
	dirRuleSeen := make(map[string]bool)
	fileRuleSeen := make(map[string]bool)
	prefixRuleSeen := make(map[string]bool)

	addProtected := func(p string) {
		if p == "" || protectedSeen[p] {
			return
		}
		protectedSeen[p] = true
		result.Protected = append(result.Protected, p)
	}

	denyDirAndSocket := func(p string) {
		for _, v := range pathVariants(p) {
			addProtected(v)
			if dirRuleSeen[v] {
				continue
			}
			dirRuleSeen[v] = true
			result.Rules = append(result.Rules, DenyDir(v)...)
			result.Rules = append(result.Rules,
				seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (subpath %q)))`, v)),
				seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (subpath %q)))`, v)),
			)
		}
	}

	denyFileAndSocket := func(p string) {
		for _, v := range pathVariants(p) {
			addProtected(v)
			if fileRuleSeen[v] {
				continue
			}
			fileRuleSeen[v] = true
			result.Rules = append(result.Rules, DenyFile(v)...)
			result.Rules = append(result.Rules,
				seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (path-literal %q)))`, v)),
				seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (path-literal %q)))`, v)),
			)
		}
	}

	denyPrefixAndSocket := func(base string) {
		if base == "" {
			return
		}
		variants := []string{filepath.Clean(base)}
		dir := filepath.Dir(base)
		if resolvedDir := seatbelt.ResolveNearest(dir); resolvedDir != dir {
			variants = append(variants, filepath.Join(resolvedDir, filepath.Base(base)))
		}
		for _, b := range variants {
			if !prefixRuleSeen[b] {
				prefixRuleSeen[b] = true
				result.Rules = append(result.Rules,
					seatbelt.DenyRule(fmt.Sprintf(`(deny file-read-data (prefix %q))`, b)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny file-write* (prefix %q))`, b)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (prefix %q)))`, b)),
					seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (prefix %q)))`, b)),
				)
			}
			for _, match := range seatbelt.ExpandGlobs([]string{b + "*"}) {
				if match == b+"*" {
					continue
				}
				if dirExists(match) {
					denyDirAndSocket(match)
				} else {
					denyFileAndSocket(match)
				}
			}
		}
	}

	uid := currentUID()
	xdgRT, hasXDGRT := ctx.EnvLookup("XDG_RUNTIME_DIR")
	if hasXDGRT && !filepath.IsAbs(xdgRT) {
		hasXDGRT = false
	}

	// 1. Rex
	if !allowed["rex"] {
		if ctx.HomeDir != "" {
			denyDirAndSocket(ctx.HomePath("Library/Application Support/rex"))
			denyDirAndSocket(filepath.Join(xdgBase(ctx, "XDG_STATE_HOME", ".local/state"), "rex"))
			denyDirAndSocket(ctx.HomePath(".local/state/rex"))
		}
		if hasXDGRT {
			denyPrefixAndSocket(filepath.Join(xdgRT, "rex"))
		}
		if rexSrv, ok := ctx.EnvLookup("REX_SERVER"); ok && rexSrv != "" {
			if sock := ParseRexServerPath(rexSrv); sock != "" && !IsBroadMuxDir(sock, ctx.HomeDir) {
				if dirExists(sock) {
					denyDirAndSocket(sock)
				} else {
					denyFileAndSocket(sock)
				}
			}
		}
	}

	// 2. Herdr (with bivouac ~/.local/state/herdr/client reconciliation)
	if !allowed["herdr"] {
		if ctx.HomeDir != "" {
			herdrDirs := []string{
				filepath.Join(xdgBase(ctx, "XDG_STATE_HOME", ".local/state"), "herdr"),
				ctx.HomePath(".local/state/herdr"),
			}
			wpSeen := make(map[string]bool)
			clientSockSeen := make(map[string]bool)
			for _, hd := range herdrDirs {
				clientDir := filepath.Join(hd, "client")
				// Never opt out a leaf symlink (matches project-secrets,
				// dev-credentials, and custom_guards): keep herdr and the
				// symlink target denied.
				if isLeafSymlink(clientDir) {
					denyDirAndSocket(hd)
					if resolved := seatbelt.ResolveOrSelf(clientDir); resolved != clientDir && !IsBroadMuxDir(resolved, ctx.HomeDir) {
						if dirExists(resolved) {
							denyDirAndSocket(resolved)
						} else {
							denyFileAndSocket(resolved)
						}
					}
					continue
				}
				switch hasGrantInContext(ctx, clientDir) {
				case optOutReadWrite:
					denyHerdrExceptClient(hd, clientDir, &result, dirRuleSeen, addProtected)
				case optOutReadOnly:
					denyHerdrExceptClient(hd, clientDir, &result, dirRuleSeen, addProtected)
					addWriteProtected(&result, wpSeen, clientDir, true)
					for _, v := range pathVariants(clientDir) {
						if clientSockSeen[v] {
							continue
						}
						clientSockSeen[v] = true
						result.Rules = append(result.Rules,
							seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket (subpath %q)))`, v)),
							seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket (subpath %q)))`, v)),
						)
					}
				case optOutNone:
					denyDirAndSocket(hd)
				}
			}
		}
		if hasXDGRT {
			denyPrefixAndSocket(filepath.Join(xdgRT, "herdr"))
		}
		if herdrSock, ok := ctx.EnvLookup("HERDR_SOCKET_PATH"); ok && filepath.IsAbs(herdrSock) && !IsBroadMuxDir(herdrSock, ctx.HomeDir) {
			if dirExists(herdrSock) {
				denyDirAndSocket(herdrSock)
			} else {
				denyFileAndSocket(herdrSock)
			}
		}
	}

	// 3. tmux
	if !allowed["tmux"] {
		denyDirAndSocket(fmt.Sprintf("/tmp/tmux-%d", uid))
		denyDirAndSocket(fmt.Sprintf("/private/tmp/tmux-%d", uid))
		if tmuxTmp, ok := ctx.EnvLookup("TMUX_TMPDIR"); ok && filepath.IsAbs(tmuxTmp) {
			denyDirAndSocket(filepath.Join(tmuxTmp, fmt.Sprintf("tmux-%d", uid)))
		}
		if tmuxEnv, ok := ctx.EnvLookup("TMUX"); ok && tmuxEnv != "" {
			if sock := ParseTmuxSocketPath(tmuxEnv); filepath.IsAbs(sock) && !IsBroadMuxDir(sock, ctx.HomeDir) {
				denyFileAndSocket(sock)
			}
		}
	}

	// 4. WezTerm
	if !allowed["wezterm"] {
		if ctx.HomeDir != "" {
			denyDirAndSocket(filepath.Join(xdgBase(ctx, "XDG_DATA_HOME", ".local/share"), "wezterm"))
			denyDirAndSocket(ctx.HomePath(".local/share/wezterm"))
		}
		if hasXDGRT {
			denyPrefixAndSocket(filepath.Join(xdgRT, "wezterm"))
		}
		if wezSock, ok := ctx.EnvLookup("WEZTERM_UNIX_SOCKET"); ok && filepath.IsAbs(wezSock) && !IsBroadMuxDir(wezSock, ctx.HomeDir) {
			if dirExists(wezSock) {
				denyDirAndSocket(wezSock)
			} else {
				denyFileAndSocket(wezSock)
			}
		}
	}

	// 5. Zellij
	if !allowed["zellij"] {
		denyDirAndSocket(fmt.Sprintf("/tmp/zellij-%d", uid))
		denyDirAndSocket(fmt.Sprintf("/private/tmp/zellij-%d", uid))
		if tmpDir, ok := ctx.EnvLookup("TMPDIR"); ok && filepath.IsAbs(tmpDir) {
			denyDirAndSocket(filepath.Join(tmpDir, fmt.Sprintf("zellij-%d", uid)))
		}
		if hasXDGRT {
			denyPrefixAndSocket(filepath.Join(xdgRT, "zellij"))
		}
		if zDir, ok := ctx.EnvLookup("ZELLIJ_SOCKET_DIR"); ok && filepath.IsAbs(zDir) && !IsBroadMuxDir(zDir, ctx.HomeDir) {
			denyDirAndSocket(zDir)
		}
	}

	// 6. Kitty
	// Note: abstract Unix sockets (KITTY_LISTEN_ON=unix:@...) live in the kernel
	// network namespace rather than the filesystem; filesystem guards cannot
	// block them when outbound networking is allowed (use network: none).
	if !allowed["kitty"] {
		denyPrefixAndSocket("/tmp/kitty")
		// Always expose a representative Kitty socket prefix in Protected so
		// Linux sandbox profiles and `aide sandbox test` list all 6 multiplexers
		// consistently even when no /tmp/kitty* socket exists on disk yet.
		addProtected("/tmp/kitty")
		denyPrefixAndSocket("/private/tmp/kitty")
		if hasXDGRT {
			xdgKitty := filepath.Join(xdgRT, "kitty")
			denyPrefixAndSocket(xdgKitty)
			addProtected(xdgKitty)
		}
		if kittyListen, ok := ctx.EnvLookup("KITTY_LISTEN_ON"); ok && kittyListen != "" {
			if sock := ParseKittySocketPath(kittyListen); sock != "" && filepath.IsAbs(sock) && !IsBroadMuxDir(sock, ctx.HomeDir) {
				denyFileAndSocket(sock)
			}
		}
	}

	// Pre-scrub custom multiplexer socket paths forwarded from Launcher before envscrub.
	for _, p := range ctx.MuxDenied {
		if !filepath.IsAbs(p) || IsBroadMuxDir(p, ctx.HomeDir) {
			continue
		}
		if dirExists(p) {
			denyDirAndSocket(p)
		} else {
			denyFileAndSocket(p)
		}
	}

	return result
}

// ParseRexServerPath extracts a filesystem socket path from REX_SERVER
// (handling "unix:///path/with%20spaces" URLs, "unix:/path", and raw paths).
func ParseRexServerPath(val string) string {
	val = strings.TrimSpace(val)
	if val == "" {
		return ""
	}
	if strings.HasPrefix(val, "unix://") {
		if u, err := url.Parse(val); err == nil && u.Path != "" {
			return filepath.Clean(u.Path)
		}
		rest := strings.TrimPrefix(val, "unix://")
		if decoded, err := url.PathUnescape(rest); err == nil {
			rest = decoded
		}
		if filepath.IsAbs(rest) {
			return filepath.Clean(rest)
		}
		return ""
	}
	if rest, ok := strings.CutPrefix(val, "unix:"); ok {
		if decoded, err := url.PathUnescape(rest); err == nil {
			rest = decoded
		}
		if filepath.IsAbs(rest) {
			return filepath.Clean(rest)
		}
		return ""
	}
	if filepath.IsAbs(val) {
		return filepath.Clean(val)
	}
	return ""
}

// ParseTmuxSocketPath extracts the socket path from "$TMUX" ("socket,pid,pane").
func ParseTmuxSocketPath(val string) string {
	sock, _, _ := strings.Cut(strings.TrimSpace(val), ",")
	if filepath.IsAbs(sock) {
		return filepath.Clean(sock)
	}
	return ""
}

// ParseKittySocketPath extracts a filesystem socket path from "$KITTY_LISTEN_ON"
// (stripping "unix:" and returning "" for abstract "@..." sockets or TCP).
func ParseKittySocketPath(val string) string {
	val = strings.TrimSpace(val)
	rest, ok := strings.CutPrefix(val, "unix:")
	if !ok || rest == "" || strings.HasPrefix(rest, "@") {
		return ""
	}
	if filepath.IsAbs(rest) {
		return filepath.Clean(rest)
	}
	return ""
}

func hasGrantInContext(ctx *seatbelt.Context, target string) optOutLevel {
	return newOptOutMatcher(ctx).match(target, true)
}

func denyHerdrExceptClient(herdrDir, clientDir string, result *seatbelt.GuardResult, dirRuleSeen map[string]bool, addProtected func(string)) {
	clientVariants := pathVariants(clientDir)
	clientExpr := fmt.Sprintf(`(subpath %q)`, clientVariants[0])
	if len(clientVariants) > 1 {
		parts := make([]string, len(clientVariants))
		for i, cv := range clientVariants {
			parts[i] = fmt.Sprintf(`(subpath %q)`, cv)
		}
		clientExpr = fmt.Sprintf(`(require-any %s)`, strings.Join(parts, " "))
	}

	for _, hd := range pathVariants(herdrDir) {
		if dirRuleSeen[hd] {
			continue
		}
		dirRuleSeen[hd] = true
		filter := fmt.Sprintf(`(require-all (subpath %q) (require-not %s))`, hd, clientExpr)
		result.Rules = append(result.Rules,
			seatbelt.DenyRule(fmt.Sprintf(`(deny file-read-data %s)`, filter)),
			seatbelt.DenyRule(fmt.Sprintf(`(deny file-write* %s)`, filter)),
			seatbelt.DenyRule(fmt.Sprintf(`(deny network-outbound (remote unix-socket %s))`, filter)),
			seatbelt.DenyRule(fmt.Sprintf(`(deny network-bind (local unix-socket %s))`, filter)),
		)
		// For Linux (which uses result.Protected without negative subpaths), enumerate
		// existing non-client entries inside herdrDir instead of denying herdrDir itself.
		if entries, err := os.ReadDir(hd); err == nil {
			for _, e := range entries {
				if e.Name() == "client" {
					continue
				}
				entryPath := filepath.Join(hd, e.Name())
				resolvedEntry := seatbelt.ResolveOrSelf(entryPath)
				if slices.Contains(clientVariants, entryPath) || slices.Contains(clientVariants, resolvedEntry) {
					continue
				}
				addProtected(entryPath)
				if resolvedEntry != entryPath {
					addProtected(resolvedEntry)
				}
			}
		}
	}
	if !slices.Contains(result.Allowed, clientDir) {
		result.Allowed = append(result.Allowed, clientDir)
	}
}

// IsBroadMuxDir reports whether p (or its resolved equivalent) names a broad
// system or home directory that must never be denied as a multiplexer socket dir.
func IsBroadMuxDir(p, home string) bool {
	c := filepath.Clean(p)
	r := seatbelt.ResolveNearest(c)
	broad := []string{"/", "/tmp", "/private/tmp", "/var", "/private/var", "/run", "/var/run", "/private/var/run"}
	for _, b := range []string{"/tmp", "/var", "/run", "/var/run"} {
		if rb := seatbelt.ResolveNearest(b); rb != "" && !slices.Contains(broad, rb) {
			broad = append(broad, rb)
		}
	}
	if home != "" {
		broad = append(broad, filepath.Clean(home), seatbelt.ResolveNearest(home))
	}
	return slices.Contains(broad, c) || slices.Contains(broad, r)
}
