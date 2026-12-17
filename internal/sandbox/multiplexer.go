package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/pathguard"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

var muxCurrentUID = os.Getuid

var knownMultiplexers = []string{"rex", "herdr", "tmux", "wezterm", "zellij", "kitty"}

type multiplexerGrants struct {
	Writable []string
	Allow    []string
}

// resolveMultiplexerGrants computes validated writable paths and macOS Seatbelt
// Unix-socket Allow rules for a single opted-in multiplexer capability.
func resolveMultiplexerGrants(mux string, cfg *config.Config, home string, getenv func(string) string, goos string) multiplexerGrants {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	checker := pathguard.NewChecker(cfg, home, getenv)
	uid := muxCurrentUID()
	var out multiplexerGrants

	addUnique := func(dst *[]string, items ...string) {
		for _, p := range items {
			if p != "" && !slices.Contains(*dst, p) {
				*dst = append(*dst, p)
			}
		}
	}

	seatbeltSafe := func(paths []string) bool {
		if goos != "darwin" {
			return true
		}
		for _, p := range paths {
			if !pathguard.SafeSeatbeltPath(p) {
				return false
			}
		}
		return true
	}

	addDir := func(dir string) {
		granted := checker.GrantDir(dir, true)
		if len(granted) == 0 {
			granted = grantTempMuxPath(dir, uid, true)
		}
		if len(granted) == 0 || !seatbeltSafe(granted) {
			return
		}
		addUnique(&out.Writable, granted...)
		if goos == "darwin" {
			for _, g := range granted {
				addUnique(&out.Allow,
					fmt.Sprintf(`network-outbound (remote unix-socket (subpath %q))`, g),
					fmt.Sprintf(`network-bind (local unix-socket (subpath %q))`, g),
				)
			}
		}
	}

	addSocket := func(sock string) {
		if sock == "" || !filepath.IsAbs(sock) {
			return
		}
		granted := checker.Grant(sock, false)
		if len(granted) == 0 {
			granted = grantTempMuxPath(sock, uid, false)
		}
		if len(granted) == 0 || !seatbeltSafe(granted) {
			return
		}
		addUnique(&out.Writable, granted...)
		if goos == "darwin" {
			for _, g := range granted {
				addUnique(&out.Allow,
					fmt.Sprintf(`network-outbound (remote unix-socket (path-literal %q))`, g),
					fmt.Sprintf(`network-bind (local unix-socket (path-literal %q))`, g),
				)
			}
		}
	}

	addRuntimeGlobs := func(prefix string) {
		xdgRT := getenv("XDG_RUNTIME_DIR")
		if xdgRT == "" || !filepath.IsAbs(xdgRT) {
			return
		}
		for _, match := range seatbelt.ExpandGlobs([]string{filepath.Join(xdgRT, prefix+"*")}) {
			if strings.HasSuffix(match, "*") {
				continue
			}
			if info, err := os.Stat(match); err == nil {
				if info.IsDir() {
					addDir(match)
				} else {
					addSocket(match)
				}
			}
		}
	}

	switch mux {
	case "rex":
		addDir(filepath.Join(home, "Library", "Application Support", "rex"))
		if base := fsutil.XDG(getenv("XDG_STATE_HOME"), home, ".local/state"); base != "" {
			addDir(filepath.Join(base, "rex"))
		}
		addDir(filepath.Join(home, ".local", "state", "rex"))
		addRuntimeGlobs("rex")
		if rexSrv := getenv("REX_SERVER"); rexSrv != "" {
			if sock := guards.ParseRexServerPath(rexSrv); sock != "" {
				if info, err := os.Stat(sock); err == nil && info.IsDir() {
					addDir(sock)
				} else {
					addSocket(sock)
					if filepath.Base(filepath.Dir(sock)) == "rex" {
						addDir(filepath.Dir(sock))
					}
				}
			}
		}

	case "herdr":
		if base := fsutil.XDG(getenv("XDG_STATE_HOME"), home, ".local/state"); base != "" {
			addDir(filepath.Join(base, "herdr"))
		}
		addDir(filepath.Join(home, ".local", "state", "herdr"))
		addRuntimeGlobs("herdr")
		if herdrSock := getenv("HERDR_SOCKET_PATH"); herdrSock != "" {
			if info, err := os.Stat(herdrSock); err == nil && info.IsDir() {
				addDir(herdrSock)
			} else {
				addSocket(herdrSock)
				if filepath.Base(filepath.Dir(herdrSock)) == "herdr" {
					addDir(filepath.Dir(herdrSock))
				}
			}
		}

	case "tmux":
		tmuxDirName := fmt.Sprintf("tmux-%d", uid)
		addDir(filepath.Join("/tmp", tmuxDirName))
		addDir(filepath.Join("/private/tmp", tmuxDirName))
		if tmuxTmp := getenv("TMUX_TMPDIR"); tmuxTmp != "" && filepath.IsAbs(tmuxTmp) {
			addDir(filepath.Join(tmuxTmp, tmuxDirName))
		}
		if tmuxEnv := getenv("TMUX"); tmuxEnv != "" {
			if sock := guards.ParseTmuxSocketPath(tmuxEnv); sock != "" {
				addSocket(sock)
				if filepath.Base(filepath.Dir(sock)) == tmuxDirName {
					addDir(filepath.Dir(sock))
				}
			}
		}

	case "wezterm":
		if base := fsutil.XDG(getenv("XDG_DATA_HOME"), home, ".local/share"); base != "" {
			addDir(filepath.Join(base, "wezterm"))
		}
		addDir(filepath.Join(home, ".local", "share", "wezterm"))
		addRuntimeGlobs("wezterm")
		if wezSock := getenv("WEZTERM_UNIX_SOCKET"); wezSock != "" {
			if info, err := os.Stat(wezSock); err == nil && info.IsDir() {
				addDir(wezSock)
			} else {
				addSocket(wezSock)
			}
		}

	case "zellij":
		zellijDirName := fmt.Sprintf("zellij-%d", uid)
		addDir(filepath.Join("/tmp", zellijDirName))
		addDir(filepath.Join("/private/tmp", zellijDirName))
		if tmpDir := getenv("TMPDIR"); tmpDir != "" && filepath.IsAbs(tmpDir) {
			addDir(filepath.Join(tmpDir, zellijDirName))
		}
		addRuntimeGlobs("zellij")
		if zDir := getenv("ZELLIJ_SOCKET_DIR"); zDir != "" && filepath.IsAbs(zDir) {
			addDir(zDir)
		}

	case "kitty":
		for _, base := range []string{"/tmp", "/private/tmp"} {
			for _, match := range seatbelt.ExpandGlobs([]string{filepath.Join(base, "kitty*")}) {
				if strings.HasSuffix(match, "*") {
					continue
				}
				if info, err := os.Stat(match); err == nil {
					if info.IsDir() {
						addDir(match)
					} else {
						addSocket(match)
					}
				}
			}
		}
		addRuntimeGlobs("kitty")
		if kittyListen := getenv("KITTY_LISTEN_ON"); kittyListen != "" {
			if sock := guards.ParseKittySocketPath(kittyListen); sock != "" {
				addSocket(sock)
			}
		}
	}

	return out
}

// grantTempMuxPath validates and returns [resolved, clean] (or [resolved]) for
// a multiplexer path strictly inside /tmp, /private/tmp, or os.TempDir(),
// owned by uid. Never grants the temp root itself.
func grantTempMuxPath(literal string, uid int, wantDir bool) []string {
	if !filepath.IsAbs(literal) || strings.Contains(literal, "{{") {
		return nil
	}
	clean := filepath.Clean(literal)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return nil
	}
	tempRoots := []string{"/tmp", "/private/tmp"}
	if sysTmp := filepath.Clean(os.TempDir()); sysTmp != "" {
		tempRoots = append(tempRoots, sysTmp, seatbelt.ResolveNearest(sysTmp))
	}
	underSafeTemp := false
	for _, root := range tempRoots {
		if root == "" || root == string(filepath.Separator) {
			continue
		}
		if resolved != root && seatbelt.IsUnderDir(resolved, root) {
			underSafeTemp = true
			break
		}
	}
	if !underSafeTemp {
		return nil
	}
	info, err := os.Stat(resolved)
	if err != nil || info.IsDir() != wantDir {
		return nil
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && uid >= 0 {
		if int(st.Uid) != uid {
			return nil
		}
	}
	if resolved == clean {
		return []string{resolved}
	}
	return []string{resolved, clean}
}

// CollectPreScrubMuxDenied captures custom multiplexer socket paths from the
// pre-scrub session environment for any multiplexer NOT present in allowed,
// so the multiplexer guard still blocks custom socket overrides after envscrub
// removes the env vars.
func CollectPreScrubMuxDenied(getenv func(string) string, allowed []string) []string {
	if getenv == nil {
		return nil
	}
	allowedSet := make(map[string]bool, len(allowed))
	for _, m := range allowed {
		allowedSet[m] = true
	}

	home := getenv("HOME")
	if home == "" {
		home, _ = os.UserHomeDir()
	}

	var out []string
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		c := filepath.Clean(p)
		if guards.IsBroadMuxDir(c, home) {
			return
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}

	if !allowedSet["rex"] {
		if v := getenv("REX_SERVER"); v != "" {
			add(guards.ParseRexServerPath(v))
		}
	}
	if !allowedSet["herdr"] {
		if v := getenv("HERDR_SOCKET_PATH"); v != "" {
			add(v)
		}
	}
	if !allowedSet["tmux"] {
		if v := getenv("TMUX"); v != "" {
			add(guards.ParseTmuxSocketPath(v))
		}
		if v := getenv("TMUX_TMPDIR"); v != "" && filepath.IsAbs(v) {
			add(filepath.Join(v, fmt.Sprintf("tmux-%d", muxCurrentUID())))
		}
	}
	if !allowedSet["wezterm"] {
		if v := getenv("WEZTERM_UNIX_SOCKET"); v != "" {
			add(v)
		}
	}
	if !allowedSet["zellij"] {
		if v := getenv("ZELLIJ_SOCKET_DIR"); v != "" && filepath.IsAbs(v) {
			add(v)
		}
	}
	if !allowedSet["kitty"] {
		if v := getenv("KITTY_LISTEN_ON"); v != "" {
			add(guards.ParseKittySocketPath(v))
		}
	}
	return out
}
