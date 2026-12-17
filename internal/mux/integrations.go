package mux

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sessionctl"
)

const (
	// MuxRex is the Rex terminal multiplexer integration name.
	MuxRex = "rex"
	// MuxHerdr is the Herdr terminal multiplexer integration name.
	MuxHerdr = "herdr"
	// MuxTmux is the tmux terminal multiplexer integration name.
	MuxTmux = "tmux"
	// MuxWezterm is the WezTerm terminal multiplexer integration name.
	MuxWezterm = "wezterm"
	// MuxZellij is the Zellij terminal multiplexer integration name.
	MuxZellij = "zellij"
	// MuxKitty is the Kitty terminal multiplexer integration name.
	MuxKitty = "kitty"
)

const (
	hashBeginMarker  = "# BEGIN aide-mux-integration"
	hashEndMarker    = "# END aide-mux-integration"
	luaBeginMarker   = "-- BEGIN aide-mux-integration"
	luaEndMarker     = "-- END aide-mux-integration"
	slashBeginMarker = "// BEGIN aide-mux-integration"
	slashEndMarker   = "// END aide-mux-integration"
)

var validMuxOrder = []string{
	MuxRex,
	MuxHerdr,
	MuxTmux,
	MuxWezterm,
	MuxZellij,
	MuxKitty,
}

// ValidMuxNames returns all supported multiplexer integration names in stable order.
func ValidMuxNames() []string {
	return slices.Clone(validMuxOrder)
}

// IsValidMux reports whether name is a supported multiplexer integration.
func IsValidMux(name string) bool {
	return slices.Contains(validMuxOrder, name)
}

// Options configures paths and environment lookups for mux integrations.
// Zero-value fields default to standard XDG / HOME environment lookup.
type Options struct {
	ConfigHome string
	StateDir   string
	HomeDir    string
	Getenv     func(string) string
	WireInit   bool
	MuxConfig  *config.MuxIntegrationConfig
	Force      bool
}

// ActionResult describes the outcome of Install, Remove, or Status.
type ActionResult struct {
	Mux          string   `json:"mux"`
	Action       string   `json:"action"`
	Installed    bool     `json:"installed"`
	Files        []string `json:"files,omitempty"`
	Instructions string   `json:"instructions,omitempty"`
}

type resolvedOpts struct {
	configHome string
	stateDir   string
	homeDir    string
	getenv     func(string) string
	wireInit   bool
	muxConfig  *config.MuxIntegrationConfig
	force      bool
}

func resolveOptions(opts Options) (resolvedOpts, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	home := opts.HomeDir
	if home == "" {
		home = getenv("HOME")
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return resolvedOpts{}, fmt.Errorf("mux: resolving home directory: %w", err)
		}
	}
	if strings.TrimSpace(home) == "" || !filepath.IsAbs(home) || strings.ContainsAny(home, "\x00\r\n") {
		return resolvedOpts{}, fmt.Errorf("mux: home directory is unset or relative (set HOME)")
	}
	cfgHome := opts.ConfigHome
	if cfgHome == "" {
		cfgHome = fsutil.XDG(getenv("XDG_CONFIG_HOME"), home, ".config")
	}
	if cfgHome == "" || !filepath.IsAbs(cfgHome) {
		return resolvedOpts{}, fmt.Errorf("mux: config directory is unset or relative (set HOME or XDG_CONFIG_HOME)")
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		stateHome := fsutil.XDG(getenv("XDG_STATE_HOME"), home, ".local/state")
		if stateHome == "" || !filepath.IsAbs(stateHome) {
			return resolvedOpts{}, fmt.Errorf("mux: state directory is unset or relative (set HOME or XDG_STATE_HOME)")
		}
		stateDir = filepath.Join(stateHome, "aide")
	} else if !filepath.IsAbs(stateDir) {
		return resolvedOpts{}, fmt.Errorf("mux: state directory is unset or relative (set HOME or XDG_STATE_HOME)")
	}
	return resolvedOpts{
		configHome: cfgHome,
		stateDir:   stateDir,
		homeDir:    home,
		getenv:     getenv,
		wireInit:   opts.WireInit,
		muxConfig:  opts.MuxConfig,
		force:      opts.Force,
	}, nil
}

// Install installs the native integration for the named multiplexer.
func Install(name string, opts Options) (ActionResult, error) {
	if !IsValidMux(name) {
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q (supported: %s)", name, strings.Join(validMuxOrder, ", "))
	}
	if opts.MuxConfig != nil && opts.MuxConfig.Enabled != nil && !*opts.MuxConfig.Enabled && !opts.Force {
		return ActionResult{
			Mux:          name,
			Action:       "install",
			Instructions: fmt.Sprintf("%s integration is disabled in config.yaml (mux.%s.enabled: false); skipping", name, name),
		}, nil
	}
	ro, err := resolveOptions(opts)
	if err != nil {
		return ActionResult{}, err
	}

	switch name {
	case MuxRex:
		return installRex(ro)
	case MuxHerdr:
		return installHerdr(ro)
	case MuxTmux:
		return installTmux(ro)
	case MuxWezterm:
		return installWezterm(ro)
	case MuxZellij:
		return installZellij(ro)
	case MuxKitty:
		return installKitty(ro)
	default:
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q", name)
	}
}

// Remove cleanly removes the integration for the named multiplexer while
// preserving all pre-existing user configuration.
func Remove(name string, opts Options) (ActionResult, error) {
	if !IsValidMux(name) {
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q (supported: %s)", name, strings.Join(validMuxOrder, ", "))
	}
	ro, err := resolveOptions(opts)
	if err != nil {
		return ActionResult{}, err
	}

	switch name {
	case MuxRex:
		return removeRex(ro)
	case MuxHerdr:
		return removeHerdr(ro)
	case MuxTmux:
		return removeTmux(ro)
	case MuxWezterm:
		return removeWezterm(ro)
	case MuxZellij:
		return removeZellij(ro)
	case MuxKitty:
		return removeKitty(ro)
	default:
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q", name)
	}
}

// Status reports whether the integration for the named multiplexer is installed.
func Status(name string, opts Options) (ActionResult, error) {
	if !IsValidMux(name) {
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q (supported: %s)", name, strings.Join(validMuxOrder, ", "))
	}
	ro, err := resolveOptions(opts)
	if err != nil {
		return ActionResult{}, err
	}

	switch name {
	case MuxRex:
		return statusRex(ro)
	case MuxHerdr:
		return statusHerdr(ro)
	case MuxTmux:
		return statusTmux(ro)
	case MuxWezterm:
		return statusWezterm(ro)
	case MuxZellij:
		return statusZellij(ro)
	case MuxKitty:
		return statusKitty(ro)
	default:
		return ActionResult{}, fmt.Errorf("unknown multiplexer %q", name)
	}
}

// --- Rex ---

func rexAideLuaPath(ro resolvedOpts) string {
	return filepath.Join(ro.configHome, "rex", "aide.lua")
}

func rexInitPath(ro resolvedOpts) string {
	if p := ro.getenv("REX_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(ro.configHome, "rex", "init.lua")
}

func rexInitCandidates(ro resolvedOpts) []string {
	var paths []string
	xdgInit := filepath.Join(ro.configHome, "rex", "init.lua")
	paths = append(paths, xdgInit)
	if p := ro.getenv("REX_CONFIG"); p != "" && filepath.Clean(p) != filepath.Clean(xdgInit) {
		paths = append(paths, p)
	}
	return paths
}

var rexBuiltinCtrlABindings = map[string]bool{
	"ctrl+a>c": true,
	"ctrl+a>r": true,
	"ctrl+a>d": true,
	"ctrl+a>s": true,
	"ctrl+a>n": true,
	"ctrl+a>p": true,
	"ctrl+a>x": true,
	"ctrl+a>z": true,
	"ctrl+a>[": true,
	"ctrl+a>?": true,
	"ctrl+a>:": true,
}

var rexBindCallRE = regexp.MustCompile(`rex\.bind\s*\(\s*(?:"([^"]+)"|'([^']+)')`)

var muxActionOrder = []string{
	"capabilities",
	"sandbox",
	"gateway",
	"harness",
	"diagnostics",
	"info",
	"reload",
	"menu",
	"config",
}

// ResolveMuxKeyBindings resolves effective key sequences for a multiplexer
// integration config by joining mux.<name>.prefix with each non-empty key
// unless the key is already a chord or standalone modifier sequence.
func ResolveMuxKeyBindings(muxName string, cfg *config.MuxIntegrationConfig) (map[string]string, error) {
	out := make(map[string]string)
	if cfg == nil {
		return out, nil
	}
	if err := config.ValidateMuxKeyToken(fmt.Sprintf("mux.%s.prefix", muxName), cfg.Prefix); err != nil {
		return nil, err
	}
	prefix := strings.TrimSpace(cfg.Prefix)
	if strings.EqualFold(prefix, "none") {
		prefix = ""
	}
	entries := []struct {
		action string
		val    string
	}{
		{"capabilities", cfg.Keys.Capabilities},
		{"sandbox", cfg.Keys.Sandbox},
		{"gateway", cfg.Keys.Gateway},
		{"harness", cfg.Keys.Harness},
		{"diagnostics", cfg.Keys.Diagnostics},
		{"info", cfg.Keys.Info},
		{"reload", cfg.Keys.Reload},
		{"menu", cfg.Keys.Menu},
		{"config", cfg.Keys.Config},
	}
	seen := make(map[string]string)
	for _, entry := range entries {
		if err := config.ValidateMuxKeyToken(fmt.Sprintf("mux.%s.keys.%s", muxName, entry.action), entry.val); err != nil {
			return nil, err
		}
		key := strings.TrimSpace(entry.val)
		if key == "" {
			continue
		}
		if entry.action == "harness" && muxName != "rex" {
			return nil, fmt.Errorf("mux.%s.keys.harness is only supported for rex (use preferences.bindings.harness for in-session switching)", muxName)
		}
		var seq string
		switch {
		case prefix == "":
			if strings.Contains(key, ">") || hasAnyKeyModifier(key, "ctrl+", "alt+", "cmd+", "super+", "shift+") {
				seq = key
			} else {
				return nil, fmt.Errorf("mux.%s.keys.%s %q requires mux.%s.prefix or a modifier (e.g. ctrl+, alt+)", muxName, entry.action, key, muxName)
			}
		case strings.Contains(key, ">") || hasAnyKeyModifier(key, "alt+", "cmd+", "super+"):
			seq = key
		default:
			seq = prefix + ">" + key
		}
		norm := canonicalMuxSequence(seq)
		if prev, dup := seen[norm]; dup {
			return nil, fmt.Errorf("mux.%s key conflict: actions %q and %q both resolve to %q", muxName, prev, entry.action, seq)
		}
		for prevNorm, prevAction := range seen {
			if strings.HasPrefix(norm, prevNorm+">") || strings.HasPrefix(prevNorm, norm+">") {
				return nil, fmt.Errorf("mux.%s key conflict: action %q (%q) is a prefix of action %q (%q)", muxName, prevAction, prevNorm, entry.action, norm)
			}
		}
		seen[norm] = entry.action
		out[entry.action] = seq
	}
	return out, nil
}

func hasAnyKeyModifier(key string, mods ...string) bool {
	lower := strings.ToLower(key)
	for _, m := range mods {
		if strings.HasPrefix(lower, m) {
			return true
		}
	}
	return false
}

// CheckRexKeyConflicts verifies that none of bindings collide with Rex's
// built-in ctrl+a bindings or existing rex.bind(...) calls in ~/.config/rex/init.lua.
func CheckRexKeyConflicts(homeDir string, bindings map[string]string) error {
	var initPaths []string
	if homeDir != "" {
		initPaths = append(initPaths, filepath.Join(homeDir, ".config", "rex", "init.lua"))
	}
	return checkRexKeyConflicts(bindings, initPaths...)
}

func checkRexKeyConflicts(bindings map[string]string, initPaths ...string) error {
	if len(bindings) == 0 {
		return nil
	}
	// Check in deterministic action order.
	var actions []string
	for _, a := range muxActionOrder {
		if _, ok := bindings[a]; ok {
			actions = append(actions, a)
		}
	}
	for a := range bindings {
		if !slices.Contains(actions, a) {
			actions = append(actions, a)
		}
	}
	for _, action := range actions {
		seq := bindings[action]
		if rexBuiltinCtrlABindings[strings.ToLower(seq)] {
			return fmt.Errorf("mux.rex key conflict on %q (action %s): already used by Rex; pick a free key (e.g. \"ctrl+r\") or use a 2-level sub-table prefix like prefix: \"ctrl+a>a\"", seq, action)
		}
	}
	seenFiles := make(map[string]bool)
	for _, p := range initPaths {
		if p == "" {
			continue
		}
		clean := filepath.Clean(p)
		if seenFiles[clean] {
			continue
		}
		seenFiles[clean] = true
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		bound := scanRexInitBindings(string(raw))
		for _, action := range actions {
			seq := bindings[action]
			if bound[strings.ToLower(seq)] {
				return fmt.Errorf("mux.rex key conflict on %q (action %s): already bound in %s; pick a free key (e.g. \"ctrl+r\") or use a 2-level sub-table prefix like prefix: \"ctrl+a>a\"", seq, action, p)
			}
		}
	}
	return nil
}

func scanRexInitBindings(content string) map[string]bool {
	bound := make(map[string]bool)
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "--") {
			continue
		}
		for _, m := range rexBindCallRE.FindAllStringSubmatch(line, -1) {
			seq := m[1]
			if seq == "" {
				seq = m[2]
			}
			if seq != "" {
				bound[strings.ToLower(seq)] = true
			}
		}
	}
	return bound
}

func installRex(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxRex, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	if !ro.force {
		paths := append([]string{filepath.Join(ro.homeDir, ".config", "rex", "init.lua")}, rexInitCandidates(ro)...)
		if err := checkRexKeyConflicts(bindings, paths...); err != nil {
			return ActionResult{}, err
		}
	}
	if _, err := sessionctl.EnsureUIBridgeKey(ro.stateDir); err != nil {
		return ActionResult{}, fmt.Errorf("ensuring ui-bridge.key: %w", err)
	}
	luaPath := rexAideLuaPath(ro)
	if err := writeMuxFile(luaPath, RexAideLuaWithConfig(ro.muxConfig)); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", luaPath, err)
	}
	files := []string{sessionctl.UIBridgeKeyPath(ro.stateDir), luaPath}

	initPath := rexInitPath(ro)
	block := luaSafeLoaderBlock("", "rex", "setup", "")
	if ro.wireInit {
		if err := upsertFencedBlock(initPath, luaBeginMarker, luaEndMarker, block); err != nil {
			return ActionResult{}, fmt.Errorf("wiring %s: %w", initPath, err)
		}
		files = append(files, initPath)
	}

	fenced := luaBeginMarker + "\n" + block + "\n" + luaEndMarker
	instructions := fmt.Sprintf("Add to %s:\n  %s", initPath, strings.ReplaceAll(fenced, "\n", "\n  "))

	return ActionResult{
		Mux:          MuxRex,
		Action:       "install",
		Installed:    true,
		Files:        files,
		Instructions: instructions,
	}, nil
}

func luaSafeLoaderBlock(envDirVar, subdir, fnName, callArgs string) string {
	lines := []string{"do"}
	indent := "  "
	if envDirVar != "" {
		lines = append(lines,
			fmt.Sprintf(`  local dir = os.getenv(%q)`, envDirVar),
			`  if type(dir) ~= "string" or dir:sub(1, 1) ~= "/" then`,
		)
		indent = "    "
	}
	lines = append(lines,
		indent+`local cfg_home = os.getenv("XDG_CONFIG_HOME")`,
		indent+`if type(cfg_home) ~= "string" or cfg_home:sub(1, 1) ~= "/" then`,
		indent+`  local home = os.getenv("HOME")`,
		indent+`  if type(home) == "string" and home:sub(1, 1) == "/" then`,
		indent+`    cfg_home = home .. "/.config"`,
		indent+`  else`,
		indent+`    cfg_home = nil`,
		indent+`  end`,
		indent+`end`,
	)
	if envDirVar != "" {
		lines = append(lines,
			fmt.Sprintf(`    dir = cfg_home and (cfg_home .. "/%s") or nil`, subdir),
			"  end",
		)
	} else {
		lines = append(lines, fmt.Sprintf(`  local dir = cfg_home and (cfg_home .. "/%s") or nil`, subdir))
	}
	pcallExpr := fmt.Sprintf("pcall(aide.%s)", fnName)
	if callArgs != "" {
		pcallExpr = fmt.Sprintf("pcall(aide.%s, %s)", fnName, callArgs)
	}
	lines = append(lines,
		"  if dir then",
		`    local chunk = loadfile(dir .. "/aide.lua")`,
		`    if type(chunk) == "function" then`,
		"      local ok, aide = pcall(chunk)",
		fmt.Sprintf(`      if ok and type(aide) == "table" and type(aide.%s) == "function" then`, fnName),
		"        "+pcallExpr,
		"      end",
		"    end",
		"  end",
		"end",
	)
	return strings.Join(lines, "\n")
}

func removeRex(ro resolvedOpts) (ActionResult, error) {
	var removed []string
	luaPath := rexAideLuaPath(ro)
	if ok, err := removeIfExists(luaPath); err != nil {
		return ActionResult{}, err
	} else if ok {
		removed = append(removed, luaPath)
	}

	for _, initPath := range rexInitCandidates(ro) {
		changed, err := stripFencedBlocksFromFile(initPath, []markerPair{
			{luaBeginMarker, luaEndMarker},
			{hashBeginMarker, hashEndMarker},
		})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			removed = append(removed, initPath)
		}
	}

	return ActionResult{
		Mux:       MuxRex,
		Action:    "remove",
		Installed: false,
		Files:     removed,
	}, nil
}

func statusRex(ro resolvedOpts) (ActionResult, error) {
	luaPath := rexAideLuaPath(ro)
	hasLua := fileExists(luaPath)
	_, keyErr := sessionctl.ReadUIBridgeKey(ro.stateDir)
	var files []string
	if hasLua {
		files = append(files, luaPath)
	}
	if keyErr == nil {
		files = append(files, sessionctl.UIBridgeKeyPath(ro.stateDir))
	}
	return ActionResult{
		Mux:       MuxRex,
		Action:    "status",
		Installed: hasLua && keyErr == nil,
		Files:     files,
	}, nil
}

// --- Herdr ---

func herdrConfigPath(ro resolvedOpts) string {
	if p := ro.getenv("HERDR_CONFIG_PATH"); p != "" {
		return p
	}
	return filepath.Join(ro.configHome, "herdr", "config.toml")
}

func herdrConfigCandidates(ro resolvedOpts) []string {
	primary := herdrConfigPath(ro)
	xdgDefault := filepath.Join(ro.configHome, "herdr", "config.toml")
	if filepath.Clean(primary) == filepath.Clean(xdgDefault) {
		return []string{primary}
	}
	return []string{primary, xdgDefault}
}

func installHerdr(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxHerdr, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	cfgPath := herdrConfigPath(ro)
	ordered := muxOrderedBindings(bindings)
	var block string
	var instructions string
	if len(ordered) == 0 {
		block = "# No keybindings bound by default; configure mux.herdr.prefix and mux.herdr.keys in ~/.config/aide/config.yaml"
		instructions = fmt.Sprintf("Installed Herdr integration in %s (zero default keybindings; configure mux.herdr.keys to bind shortcuts)", cfgPath)
	} else {
		var sections []string
		for _, b := range ordered {
			cmd := muxActionShellCommand(b.action, `"${HERDR_PANE_ID:-$HERDR_PANE}"`)
			sections = append(sections, strings.Join([]string{
				"[[keys.command]]",
				fmt.Sprintf("key = %q", b.seq),
				`type = "popup"`,
				`width = "85%"`,
				`height = "85%"`,
				fmt.Sprintf("command = %q", "sh -c '"+strings.ReplaceAll(cmd, "'", "'\"'\"'")+"'"),
			}, "\n"))
		}
		block = strings.Join(sections, "\n\n")
		instructions = fmt.Sprintf("Installed %d Herdr popup binding(s) in %s", len(ordered), cfgPath)
	}
	if err := upsertFencedBlock(cfgPath, hashBeginMarker, hashEndMarker, block); err != nil {
		return ActionResult{}, fmt.Errorf("installing herdr integration in %s: %w", cfgPath, err)
	}
	return ActionResult{
		Mux:          MuxHerdr,
		Action:       "install",
		Installed:    true,
		Files:        []string{cfgPath},
		Instructions: instructions,
	}, nil
}

func removeHerdr(ro resolvedOpts) (ActionResult, error) {
	var cleaned []string
	for _, cfgPath := range herdrConfigCandidates(ro) {
		changed, err := stripFencedBlocksFromFile(cfgPath, []markerPair{{hashBeginMarker, hashEndMarker}})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			cleaned = append(cleaned, cfgPath)
		}
	}
	return ActionResult{
		Mux:       MuxHerdr,
		Action:    "remove",
		Installed: false,
		Files:     cleaned,
	}, nil
}

func statusHerdr(ro resolvedOpts) (ActionResult, error) {
	cfgPath := herdrConfigPath(ro)
	installed := fileHasMarker(cfgPath, hashBeginMarker)
	var files []string
	if installed {
		files = []string{cfgPath}
	}
	return ActionResult{
		Mux:       MuxHerdr,
		Action:    "status",
		Installed: installed,
		Files:     files,
	}, nil
}

// --- tmux ---

func tmuxAideConfPath(ro resolvedOpts) string {
	return filepath.Join(ro.configHome, "tmux", "aide.conf")
}

func tmuxConfTarget(ro resolvedOpts) string {
	xdgConf := filepath.Join(ro.configHome, "tmux", "tmux.conf")
	homeConf := filepath.Join(ro.homeDir, ".tmux.conf")
	if ro.getenv("XDG_CONFIG_HOME") == "" && !fileExists(xdgConf) && fileExists(homeConf) {
		return homeConf
	}
	return xdgConf
}

func tmuxConfCandidates(ro resolvedOpts) []string {
	xdgConf := filepath.Join(ro.configHome, "tmux", "tmux.conf")
	homeConf := filepath.Join(ro.homeDir, ".tmux.conf")
	if filepath.Clean(xdgConf) == filepath.Clean(homeConf) {
		return []string{xdgConf}
	}
	return []string{xdgConf, homeConf}
}

func installTmux(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxTmux, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	aideConf := tmuxAideConfPath(ro)
	ordered := muxOrderedBindings(bindings)
	var sb strings.Builder
	sb.WriteString("# Managed by aide mux tmux install\n")
	if len(ordered) == 0 {
		sb.WriteString("# No keybindings bound by default; configure mux.tmux.prefix and mux.tmux.keys in ~/.config/aide/config.yaml\n")
	} else {
		sb.WriteString(renderTmuxBindings(ordered))
	}
	if err := writeMuxFile(aideConf, sb.String()); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", aideConf, err)
	}

	tmuxConf := tmuxConfTarget(ro)
	sourceLine := fmt.Sprintf("source-file %q", aideConf)
	if err := upsertFencedBlock(tmuxConf, hashBeginMarker, hashEndMarker, sourceLine); err != nil {
		return ActionResult{}, fmt.Errorf("updating %s: %w", tmuxConf, err)
	}

	instructions := fmt.Sprintf("Installed tmux integration via %s (zero default keybindings; configure mux.tmux.keys to bind shortcuts, then reload with: tmux source-file %q)", aideConf, tmuxConf)
	if len(ordered) > 0 {
		instructions = fmt.Sprintf("Installed %d tmux binding(s) via %s (reload with: tmux source-file %q)", len(ordered), aideConf, tmuxConf)
	}
	return ActionResult{
		Mux:          MuxTmux,
		Action:       "install",
		Installed:    true,
		Files:        []string{aideConf, tmuxConf},
		Instructions: instructions,
	}, nil
}

func removeTmux(ro resolvedOpts) (ActionResult, error) {
	var cleaned []string
	aideConf := tmuxAideConfPath(ro)
	if ok, err := removeIfExists(aideConf); err != nil {
		return ActionResult{}, err
	} else if ok {
		cleaned = append(cleaned, aideConf)
	}
	for _, conf := range tmuxConfCandidates(ro) {
		changed, err := stripFencedBlocksFromFile(conf, []markerPair{{hashBeginMarker, hashEndMarker}})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			cleaned = append(cleaned, conf)
		}
	}
	return ActionResult{
		Mux:       MuxTmux,
		Action:    "remove",
		Installed: false,
		Files:     cleaned,
	}, nil
}

func statusTmux(ro resolvedOpts) (ActionResult, error) {
	aideConf := tmuxAideConfPath(ro)
	hasConf := fileExists(aideConf)
	var files []string
	if hasConf {
		files = append(files, aideConf)
	}
	wired := false
	for _, conf := range tmuxConfCandidates(ro) {
		if fileHasMarker(conf, hashBeginMarker) {
			wired = true
			files = append(files, conf)
		}
	}
	return ActionResult{
		Mux:       MuxTmux,
		Action:    "status",
		Installed: hasConf && wired,
		Files:     files,
	}, nil
}

// --- WezTerm ---

func weztermDir(ro resolvedOpts) string {
	if p := ro.getenv("WEZTERM_CONFIG_DIR"); p != "" {
		return p
	}
	return filepath.Join(ro.configHome, "wezterm")
}

func weztermAideLuaPath(ro resolvedOpts) string {
	return filepath.Join(weztermDir(ro), "aide.lua")
}

func weztermAideLua(bindings []muxKeyBinding) string {
	var sb strings.Builder
	sb.WriteString(`-- Managed by aide mux wezterm install.
-- Run ` + "`aide mux wezterm install`" + ` for the guarded loadfile snippet to add to wezterm.lua.

local wezterm = require("wezterm")

local M = {}

function M.apply_to_config(config)
  config.keys = config.keys or {}
`)
	if len(bindings) == 0 {
		sb.WriteString("  -- No keybindings bound by default; configure mux.wezterm.keys in ~/.config/aide/config.yaml\n")
	} else {
		hasTables := false
		for _, b := range bindings {
			if strings.Contains(b.seq, ">") {
				hasTables = true
				break
			}
		}
		if hasTables {
			sb.WriteString("  config.key_tables = config.key_tables or {}\n")
		}
		emittedSwitches := make(map[string]bool)
		createdTables := make(map[string]bool)
		ensureTable := func(name string) {
			if createdTables[name] {
				return
			}
			createdTables[name] = true
			fmt.Fprintf(&sb, "  config.key_tables[%q] = config.key_tables[%q] or {}\n", name, name)
		}
		for _, b := range bindings {
			parts := strings.Split(b.seq, ">")
			if len(parts) == 1 {
				key, mods := formatWeztermSingleKey(parts[0])
				cmdFmt := weztermActionLuaExpr(b.action)
				fmt.Fprintf(&sb, `  table.insert(config.keys, {
    key = %q,
    mods = %q,
    action = wezterm.action_callback(function(window, pane)
      local pane_id = tostring(pane:pane_id())
      window:perform_action(
        wezterm.action.SpawnCommandInNewTab({
          args = {
            "sh",
            "-c",
            %s,
          },
        }),
        pane
      )
    end),
  })
`, key, mods, cmdFmt)
				continue
			}

			// Multi-key chord: chain ActivateKeyTable transitions using tables named
			// from the full preceding sequence so prefixes are never dropped or shared.
			parentTable := ""
			for idx := 0; idx < len(parts)-1; idx++ {
				key, mods := formatWeztermSingleKey(parts[idx])
				nextTable := muxKeyTableName("aide_", "_", parts[:idx+1])
				ensureTable(nextTable)
				switchID := parentTable + "|" + mods + "+" + key + "|" + nextTable
				if !emittedSwitches[switchID] {
					emittedSwitches[switchID] = true
					targetExpr := "config.keys"
					if parentTable != "" {
						targetExpr = fmt.Sprintf("config.key_tables[%q]", parentTable)
					}
					fmt.Fprintf(&sb, `  table.insert(%s, {
    key = %q,
    mods = %q,
    action = wezterm.action.ActivateKeyTable({
      name = %q,
      one_shot = true,
    }),
  })
`, targetExpr, key, mods, nextTable)
				}
				parentTable = nextTable
			}
			leafKey, leafMods := formatWeztermSingleKey(parts[len(parts)-1])
			cmdFmt := weztermActionLuaExpr(b.action)
			fmt.Fprintf(&sb, `  table.insert(config.key_tables[%q], {
    key = %q,
    mods = %q,
    action = wezterm.action_callback(function(window, pane)
      local pane_id = tostring(pane:pane_id())
      window:perform_action(
        wezterm.action.SpawnCommandInNewTab({
          args = {
            "sh",
            "-c",
            %s,
          },
        }),
        pane
      )
    end),
  })
`, parentTable, leafKey, leafMods, cmdFmt)
		}
	}
	sb.WriteString(`end

M.setup = M.apply_to_config

return M
`)
	return sb.String()
}

func installWezterm(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxWezterm, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	ordered := muxOrderedBindings(bindings)
	luaPath := weztermAideLuaPath(ro)
	if err := writeMuxFile(luaPath, weztermAideLua(ordered)); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", luaPath, err)
	}
	snippet := luaBeginMarker + "\n" + luaSafeLoaderBlock("WEZTERM_CONFIG_DIR", "wezterm", "apply_to_config", "config") + "\n" + luaEndMarker
	summary := fmt.Sprintf("Module written to %s (zero default keybindings; configure mux.wezterm.keys to bind shortcuts)", luaPath)
	if len(ordered) > 0 {
		summary = fmt.Sprintf("Module written to %s (%d binding(s) configured)", luaPath, len(ordered))
	}
	instructions := fmt.Sprintf("Add to your WezTerm config (before `return config`):\n  %s\n%s",
		strings.ReplaceAll(snippet, "\n", "\n  "), summary)
	return ActionResult{
		Mux:          MuxWezterm,
		Action:       "install",
		Installed:    true,
		Files:        []string{luaPath},
		Instructions: instructions,
	}, nil
}

func removeWezterm(ro resolvedOpts) (ActionResult, error) {
	var cleaned []string
	candidates := []string{
		weztermAideLuaPath(ro),
		filepath.Join(ro.configHome, "wezterm", "aide.lua"),
	}
	seen := make(map[string]bool)
	for _, p := range candidates {
		c := filepath.Clean(p)
		if seen[c] {
			continue
		}
		seen[c] = true
		if ok, err := removeIfExists(p); err != nil {
			return ActionResult{}, err
		} else if ok {
			cleaned = append(cleaned, p)
		}
	}

	luaConfigs := []string{
		filepath.Join(weztermDir(ro), "wezterm.lua"),
		filepath.Join(ro.configHome, "wezterm", "wezterm.lua"),
		filepath.Join(ro.homeDir, ".wezterm.lua"),
	}
	for _, cfg := range luaConfigs {
		c := filepath.Clean(cfg)
		if seen[c] {
			continue
		}
		seen[c] = true
		changed, err := stripFencedBlocksFromFile(cfg, []markerPair{{luaBeginMarker, luaEndMarker}})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			cleaned = append(cleaned, cfg)
		}
	}

	return ActionResult{
		Mux:       MuxWezterm,
		Action:    "remove",
		Installed: false,
		Files:     cleaned,
	}, nil
}

func statusWezterm(ro resolvedOpts) (ActionResult, error) {
	luaPath := weztermAideLuaPath(ro)
	installed := fileExists(luaPath)
	var files []string
	if installed {
		files = []string{luaPath}
	}
	return ActionResult{
		Mux:       MuxWezterm,
		Action:    "status",
		Installed: installed,
		Files:     files,
	}, nil
}

// --- Zellij ---

func zellijDir(ro resolvedOpts) string {
	if p := ro.getenv("ZELLIJ_CONFIG_DIR"); p != "" {
		return p
	}
	return filepath.Join(ro.configHome, "zellij")
}

func zellijConfigPath(ro resolvedOpts) string {
	return filepath.Join(zellijDir(ro), "config.kdl")
}

func installZellij(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxZellij, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	ordered := muxOrderedBindings(bindings)
	for _, b := range ordered {
		if strings.Contains(b.seq, ">") {
			return ActionResult{}, fmt.Errorf("mux.zellij.keys.%s %q uses a multi-key chord; Zellij config.kdl only supports single-key bindings (set mux.zellij.prefix: \"none\" and use e.g. \"alt+a\" or \"ctrl+shift+a\")", b.action, b.seq)
		}
	}
	cfgPath := zellijConfigPath(ro)
	var block string
	var instructions string
	if len(ordered) == 0 {
		block = "// No keybindings bound by default; configure mux.zellij.keys in ~/.config/aide/config.yaml"
		instructions = fmt.Sprintf("Installed Zellij integration in %s (zero default keybindings; configure mux.zellij.keys to bind shortcuts)", cfgPath)
	} else {
		var lines []string
		lines = append(lines, "keybinds {", `    shared_except "locked" {`)
		for _, b := range ordered {
			cmd := muxActionShellCommand(b.action, `"$ZELLIJ_PANE_ID"`)
			lines = append(lines,
				fmt.Sprintf("        bind %q {", formatZellijKey(b.seq)),
				fmt.Sprintf("            Run \"sh\" \"-c\" %q {", cmd),
				"                floating true",
				"            }",
				"        }",
			)
		}
		lines = append(lines, "    }", "}")
		block = strings.Join(lines, "\n")
		instructions = fmt.Sprintf("Installed %d Zellij keybind(s) in %s", len(ordered), cfgPath)
	}
	if err := upsertFencedBlock(cfgPath, slashBeginMarker, slashEndMarker, block); err != nil {
		return ActionResult{}, fmt.Errorf("installing zellij integration in %s: %w", cfgPath, err)
	}
	return ActionResult{
		Mux:          MuxZellij,
		Action:       "install",
		Installed:    true,
		Files:        []string{cfgPath},
		Instructions: instructions,
	}, nil
}

func removeZellij(ro resolvedOpts) (ActionResult, error) {
	var cleaned []string
	candidates := []string{
		zellijConfigPath(ro),
		filepath.Join(ro.configHome, "zellij", "config.kdl"),
	}
	seen := make(map[string]bool)
	for _, p := range candidates {
		c := filepath.Clean(p)
		if seen[c] {
			continue
		}
		seen[c] = true
		changed, err := stripFencedBlocksFromFile(p, []markerPair{{slashBeginMarker, slashEndMarker}})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			cleaned = append(cleaned, p)
		}
	}
	for _, kdl := range []string{
		filepath.Join(zellijDir(ro), "aide.kdl"),
		filepath.Join(ro.configHome, "zellij", "aide.kdl"),
	} {
		if ok, err := removeIfExists(kdl); err != nil {
			return ActionResult{}, err
		} else if ok {
			cleaned = append(cleaned, kdl)
		}
	}
	return ActionResult{
		Mux:       MuxZellij,
		Action:    "remove",
		Installed: false,
		Files:     cleaned,
	}, nil
}

func statusZellij(ro resolvedOpts) (ActionResult, error) {
	cfgPath := zellijConfigPath(ro)
	installed := fileHasMarker(cfgPath, slashBeginMarker)
	var files []string
	if installed {
		files = []string{cfgPath}
	}
	return ActionResult{
		Mux:       MuxZellij,
		Action:    "status",
		Installed: installed,
		Files:     files,
	}, nil
}

// --- Kitty ---

func kittyDir(ro resolvedOpts) string {
	if p := ro.getenv("KITTY_CONFIG_DIRECTORY"); p != "" {
		return p
	}
	return filepath.Join(ro.configHome, "kitty")
}

func kittyAideConfPath(ro resolvedOpts) string {
	return filepath.Join(kittyDir(ro), "aide.conf")
}

func kittyConfPath(ro resolvedOpts) string {
	return filepath.Join(kittyDir(ro), "kitty.conf")
}

func installKitty(ro resolvedOpts) (ActionResult, error) {
	bindings, err := ResolveMuxKeyBindings(MuxKitty, ro.muxConfig)
	if err != nil {
		return ActionResult{}, err
	}
	ordered := muxOrderedBindings(bindings)
	aideConf := kittyAideConfPath(ro)
	var sb strings.Builder
	sb.WriteString("# Managed by aide mux kitty install\n")
	if len(ordered) == 0 {
		sb.WriteString("# No keybindings bound by default; configure mux.kitty.prefix and mux.kitty.keys in ~/.config/aide/config.yaml\n")
	} else {
		for _, b := range ordered {
			cmd := muxActionShellCommand(b.action, `"$KITTY_WINDOW_ID"`)
			fmt.Fprintf(&sb, "map %s launch --type=overlay sh -c '%s'\n", b.seq, strings.ReplaceAll(cmd, "'", "'\"'\"'"))
		}
	}
	if err := writeMuxFile(aideConf, sb.String()); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", aideConf, err)
	}
	kittyConf := kittyConfPath(ro)
	if err := upsertFencedBlock(kittyConf, hashBeginMarker, hashEndMarker, "include aide.conf"); err != nil {
		return ActionResult{}, fmt.Errorf("updating %s: %w", kittyConf, err)
	}
	instructions := fmt.Sprintf("Installed Kitty integration in %s and included from %s (zero default keybindings; configure mux.kitty.keys to bind shortcuts)", aideConf, kittyConf)
	if len(ordered) > 0 {
		instructions = fmt.Sprintf("Installed %d Kitty overlay mapping(s) in %s and included from %s", len(ordered), aideConf, kittyConf)
	}
	return ActionResult{
		Mux:          MuxKitty,
		Action:       "install",
		Installed:    true,
		Files:        []string{aideConf, kittyConf},
		Instructions: instructions,
	}, nil
}

func removeKitty(ro resolvedOpts) (ActionResult, error) {
	var cleaned []string
	seen := make(map[string]bool)
	for _, p := range []string{
		kittyAideConfPath(ro),
		filepath.Join(ro.configHome, "kitty", "aide.conf"),
	} {
		c := filepath.Clean(p)
		if seen[c] {
			continue
		}
		seen[c] = true
		if ok, err := removeIfExists(p); err != nil {
			return ActionResult{}, err
		} else if ok {
			cleaned = append(cleaned, p)
		}
	}
	for _, cfg := range []string{
		kittyConfPath(ro),
		filepath.Join(ro.configHome, "kitty", "kitty.conf"),
	} {
		c := filepath.Clean(cfg)
		if seen[c] {
			continue
		}
		seen[c] = true
		changed, err := stripFencedBlocksFromFile(cfg, []markerPair{{hashBeginMarker, hashEndMarker}})
		if err != nil {
			return ActionResult{}, err
		}
		if changed {
			cleaned = append(cleaned, cfg)
		}
	}
	return ActionResult{
		Mux:       MuxKitty,
		Action:    "remove",
		Installed: false,
		Files:     cleaned,
	}, nil
}

func statusKitty(ro resolvedOpts) (ActionResult, error) {
	aideConf := kittyAideConfPath(ro)
	kittyConf := kittyConfPath(ro)
	hasAide := fileExists(aideConf)
	hasInclude := fileHasMarker(kittyConf, hashBeginMarker)
	var files []string
	if hasAide {
		files = append(files, aideConf)
	}
	if hasInclude {
		files = append(files, kittyConf)
	}
	return ActionResult{
		Mux:       MuxKitty,
		Action:    "status",
		Installed: hasAide && hasInclude,
		Files:     files,
	}, nil
}

type muxKeyBinding struct {
	action string
	seq    string
}

func muxOrderedBindings(bindings map[string]string) []muxKeyBinding {
	var out []muxKeyBinding
	for _, action := range muxActionOrder {
		if seq, ok := bindings[action]; ok && seq != "" {
			out = append(out, muxKeyBinding{action: action, seq: seq})
		}
	}
	return out
}

func muxActionShellCommand(action, paneExpr string) string {
	switch action {
	case "reload":
		return fmt.Sprintf("aide restart --pane %s", paneExpr)
	case "config":
		return "aide config"
	case "capabilities":
		return fmt.Sprintf("aide session open --pane %s --tab permissions --section capabilities || aide config capabilities", paneExpr)
	case "sandbox":
		return fmt.Sprintf("aide session open --pane %s --tab permissions --section paths || aide config sandbox", paneExpr)
	case "gateway":
		return fmt.Sprintf("aide session open --pane %s --tab runtime --section gateways || aide config gateways", paneExpr)
	case "harness":
		return fmt.Sprintf("aide session open --pane %s --tab runtime --section harnesses || aide config agents", paneExpr)
	case "diagnostics":
		return fmt.Sprintf("aide session open --pane %s --tab status --section health || aide config doctor", paneExpr)
	case "info":
		return fmt.Sprintf("aide session open --pane %s --tab status || aide status", paneExpr)
	default:
		return fmt.Sprintf("aide session open --pane %s --tab permissions || aide config", paneExpr)
	}
}

func weztermActionLuaExpr(action string) string {
	switch action {
	case "reload":
		return `string.format("WEZTERM_PANE=%q aide restart --pane %q", pane_id, pane_id)`
	case "config":
		return `"aide config"`
	case "capabilities":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab permissions --section capabilities || aide config capabilities", pane_id, pane_id)`
	case "sandbox":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab permissions --section paths || aide config sandbox", pane_id, pane_id)`
	case "gateway":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab runtime --section gateways || aide config gateways", pane_id, pane_id)`
	case "harness":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab runtime --section harnesses || aide config agents", pane_id, pane_id)`
	case "diagnostics":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab status --section health || aide config doctor", pane_id, pane_id)`
	case "info":
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab status || aide status", pane_id, pane_id)`
	default:
		return `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab permissions || aide config", pane_id, pane_id)`
	}
}

// canonicalMuxSegment normalizes modifier aliases (control->ctrl, meta/opt->alt,
// cmd->super) and modifier order while preserving the case of the key token
// (e.g. "a" vs "A" remain distinct).
func canonicalMuxSegment(tok string) string {
	trimmed := strings.TrimSpace(tok)
	if strings.EqualFold(trimmed, "prefix") {
		return "prefix"
	}
	parts := strings.Split(trimmed, "+")
	if len(parts) == 1 {
		return trimmed
	}
	var hasCtrl, hasAlt, hasShift, hasSuper bool
	for _, mod := range parts[:len(parts)-1] {
		switch strings.ToLower(strings.TrimSpace(mod)) {
		case "ctrl", "control":
			hasCtrl = true
		case "alt", "meta", "opt":
			hasAlt = true
		case "shift":
			hasShift = true
		case "cmd", "super":
			hasSuper = true
		}
	}
	var out []string
	if hasCtrl {
		out = append(out, "ctrl")
	}
	if hasAlt {
		out = append(out, "alt")
	}
	if hasShift {
		out = append(out, "shift")
	}
	if hasSuper {
		out = append(out, "super")
	}
	out = append(out, strings.TrimSpace(parts[len(parts)-1]))
	return strings.Join(out, "+")
}

func canonicalMuxSequence(seq string) string {
	parts := strings.Split(seq, ">")
	norm := make([]string, len(parts))
	for i, p := range parts {
		norm[i] = canonicalMuxSegment(p)
	}
	return strings.Join(norm, ">")
}

func muxKeyTableName(prefix, sep string, seqParts []string) string {
	normParts := make([]string, len(seqParts))
	var slug strings.Builder
	for i, p := range seqParts {
		norm := canonicalMuxSegment(p)
		normParts[i] = norm
		if i > 0 {
			slug.WriteString(sep)
		}
		for _, r := range strings.ToLower(norm) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				slug.WriteRune(r)
			} else {
				slug.WriteString(sep)
			}
		}
	}
	sum := sha256.Sum256([]byte(strings.Join(normParts, ">")))
	tag := hex.EncodeToString(sum[:4])
	clean := strings.Trim(slug.String(), sep)
	if clean == "" {
		return prefix + tag
	}
	return prefix + clean + sep + tag
}

func renderTmuxBindings(bindings []muxKeyBinding) string {
	var sb strings.Builder
	emittedSwitches := make(map[string]bool)
	for _, b := range bindings {
		cmd := muxActionShellCommand(b.action, `'#{pane_id}'`)
		parts := strings.Split(b.seq, ">")
		switch len(parts) {
		case 1:
			fmt.Fprintf(&sb, "bind-key -n %s display-popup -E -w 85%% -h 85%% %q\n", formatTmuxKey(parts[0]), cmd)
		default:
			// Support 2-level ("prefix>a", "ctrl+a>c") and deeper chords ("ctrl+a>a>c")
			// via key tables named from the full preceding sequence so distinct
			// prefixes never collide on shared leaf keys.
			curTable := "root"
			for idx := 0; idx < len(parts)-1; idx++ {
				seg := strings.TrimSpace(parts[idx])
				if idx == 0 && strings.EqualFold(seg, "prefix") {
					curTable = "prefix"
					continue
				}
				nextTable := muxKeyTableName("aide-", "-", parts[:idx+1])
				keyTok := formatTmuxKey(seg)
				switchKey := curTable + "|" + keyTok + "|" + nextTable
				if !emittedSwitches[switchKey] {
					emittedSwitches[switchKey] = true
					fmt.Fprintf(&sb, "bind-key -T %s %s switch-client -T %s\n", curTable, keyTok, nextTable)
				}
				curTable = nextTable
			}
			leaf := formatTmuxKey(strings.TrimSpace(parts[len(parts)-1]))
			if curTable == "prefix" {
				fmt.Fprintf(&sb, "bind-key %s display-popup -E -w 85%% -h 85%% %q\n", leaf, cmd)
			} else {
				fmt.Fprintf(&sb, "bind-key -T %s %s display-popup -E -w 85%% -h 85%% %q\n", curTable, leaf, cmd)
			}
		}
	}
	return sb.String()
}

func formatTmuxKey(tok string) string {
	parts := strings.Split(strings.TrimSpace(tok), "+")
	if len(parts) == 1 {
		return parts[0]
	}
	var prefix strings.Builder
	for _, mod := range parts[:len(parts)-1] {
		switch strings.ToLower(strings.TrimSpace(mod)) {
		case "ctrl", "control":
			prefix.WriteString("C-")
		case "alt", "meta", "opt":
			prefix.WriteString("M-")
		case "shift":
			prefix.WriteString("S-")
		}
	}
	return prefix.String() + strings.TrimSpace(parts[len(parts)-1])
}

func formatWeztermSingleKey(tok string) (key, mods string) {
	segs := strings.Split(strings.TrimSpace(tok), "+")
	var modList []string
	for _, mod := range segs[:len(segs)-1] {
		switch strings.ToLower(strings.TrimSpace(mod)) {
		case "ctrl", "control":
			modList = append(modList, "CTRL")
		case "alt", "meta", "opt":
			modList = append(modList, "ALT")
		case "shift":
			modList = append(modList, "SHIFT")
		case "cmd", "super":
			modList = append(modList, "SUPER")
		}
	}
	mods = "NONE"
	if len(modList) > 0 {
		mods = strings.Join(modList, "|")
	}
	return strings.TrimSpace(segs[len(segs)-1]), mods
}

func formatZellijKey(seq string) string {
	segs := strings.Split(strings.TrimSpace(seq), "+")
	var out []string
	for _, mod := range segs[:len(segs)-1] {
		switch strings.ToLower(strings.TrimSpace(mod)) {
		case "ctrl", "control":
			out = append(out, "Ctrl")
		case "alt", "meta", "opt":
			out = append(out, "Alt")
		case "shift":
			out = append(out, "Shift")
		case "cmd", "super":
			out = append(out, "Super")
		}
	}
	out = append(out, strings.TrimSpace(segs[len(segs)-1]))
	return strings.Join(out, " ")
}

// --- File & Fenced-Block Helpers ---

type markerPair struct {
	begin string
	end   string
}

func writeMuxFile(path, content string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating directory %q: %w", dir, err)
	}
	return fsutil.AtomicWrite(path, []byte(content))
}

func upsertFencedBlock(path, beginMarker, endMarker, body string) error {
	existing := ""
	if raw, err := os.ReadFile(path); err == nil {
		existing = string(raw)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	stripped, _ := stripFencedBlock(existing, beginMarker, endMarker)
	trimmed := strings.TrimRight(stripped, "\r\n")

	block := beginMarker + "\n" + strings.Trim(body, "\r\n") + "\n" + endMarker + "\n"
	var next string
	if trimmed == "" {
		next = block
	} else {
		next = trimmed + "\n\n" + block
	}
	return writeMuxFile(path, next)
}

func stripFencedBlocksFromFile(path string, pairs []markerPair) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	content := string(raw)
	changed := false
	for _, pair := range pairs {
		var c bool
		content, c = stripFencedBlock(content, pair.begin, pair.end)
		if c {
			changed = true
		}
	}
	if !changed {
		return false, nil
	}
	if strings.TrimSpace(content) == "" {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
		return true, nil
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if err := writeMuxFile(path, content); err != nil {
		return false, err
	}
	return true, nil
}

func stripFencedBlock(content, beginMarker, endMarker string) (string, bool) {
	if content == "" {
		return "", false
	}
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out []string
	inBlock := false
	changed := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !inBlock && trimmed == beginMarker {
			inBlock = true
			changed = true
			continue
		}
		if inBlock {
			if trimmed == endMarker {
				inBlock = false
			}
			continue
		}
		out = append(out, line)
	}
	if !changed {
		return content, false
	}
	res := strings.Join(out, "\n")
	res = strings.TrimRight(res, "\n")
	if res != "" {
		res += "\n"
	}
	return res, true
}

func removeIfExists(path string) (bool, error) {
	err := os.Remove(path)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func fileHasMarker(path, marker string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), marker)
}
