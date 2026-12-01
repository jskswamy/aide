package mux

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/homepath"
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
	cfgHome := opts.ConfigHome
	if cfgHome == "" {
		cfgHome = homepath.XDG(getenv("XDG_CONFIG_HOME"), home, ".config")
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		stateHome := homepath.XDG(getenv("XDG_STATE_HOME"), home, ".local/state")
		stateDir = filepath.Join(stateHome, "aide")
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
	"diagnostics",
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
		{"diagnostics", cfg.Keys.Diagnostics},
		{"reload", cfg.Keys.Reload},
		{"menu", cfg.Keys.Menu},
		{"config", cfg.Keys.Config},
	}
	seen := make(map[string]string)
	for _, entry := range entries {
		key := strings.TrimSpace(entry.val)
		if key == "" {
			continue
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
		norm := strings.ToLower(seq)
		if prev, dup := seen[norm]; dup {
			return nil, fmt.Errorf("mux.%s key conflict: actions %q and %q both resolve to %q", muxName, prev, entry.action, seq)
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
	if ro.wireInit {
		block := fmt.Sprintf("package.path = %q .. ';' .. package.path\nrequire(\"aide\").setup()",
			filepath.Join(ro.configHome, "rex", "?.lua"))
		if err := upsertFencedBlock(initPath, luaBeginMarker, luaEndMarker, block); err != nil {
			return ActionResult{}, fmt.Errorf("wiring %s: %w", initPath, err)
		}
		files = append(files, initPath)
	}

	instructions := fmt.Sprintf("Add to %s:\n  package.path = %q .. ';' .. package.path\n  require(\"aide\").setup()",
		initPath,
		filepath.Join(ro.configHome, "rex", "?.lua"))

	return ActionResult{
		Mux:          MuxRex,
		Action:       "install",
		Installed:    true,
		Files:        files,
		Instructions: instructions,
	}, nil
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
	cfgPath := herdrConfigPath(ro)
	block := strings.Join([]string{
		"[[keys.command]]",
		`key = "prefix+a"`,
		`type = "popup"`,
		`width = "85%"`,
		`height = "85%"`,
		`command = "sh -c 'aide session inspect --pane \"${HERDR_PANE_ID:-$HERDR_PANE}\" || aide config'"`,
	}, "\n")
	if err := upsertFencedBlock(cfgPath, hashBeginMarker, hashEndMarker, block); err != nil {
		return ActionResult{}, fmt.Errorf("installing herdr integration in %s: %w", cfgPath, err)
	}
	return ActionResult{
		Mux:          MuxHerdr,
		Action:       "install",
		Installed:    true,
		Files:        []string{cfgPath},
		Instructions: fmt.Sprintf("Installed Herdr popup binding (prefix+a) in %s", cfgPath),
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
	aideConf := tmuxAideConfPath(ro)
	aideConfBody := "# Managed by aide mux tmux install\n" +
		`bind-key A display-popup -E -w 85% -h 85% "aide session inspect --pane '#{pane_id}' || aide config"` + "\n"
	if err := writeMuxFile(aideConf, aideConfBody); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", aideConf, err)
	}

	tmuxConf := tmuxConfTarget(ro)
	sourceLine := fmt.Sprintf("source-file %q", aideConf)
	if err := upsertFencedBlock(tmuxConf, hashBeginMarker, hashEndMarker, sourceLine); err != nil {
		return ActionResult{}, fmt.Errorf("updating %s: %w", tmuxConf, err)
	}

	return ActionResult{
		Mux:          MuxTmux,
		Action:       "install",
		Installed:    true,
		Files:        []string{aideConf, tmuxConf},
		Instructions: fmt.Sprintf("Installed tmux binding (<prefix> A) via %s (reload with: tmux source-file %q)", aideConf, tmuxConf),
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

func weztermAideLua() string {
	return `-- Managed by aide mux wezterm install. Load from wezterm.lua via:
--   require("aide").apply_to_config(config)

local wezterm = require("wezterm")

local M = {}

function M.apply_to_config(config)
  config.keys = config.keys or {}
  table.insert(config.keys, {
    key = "A",
    mods = "CTRL|SHIFT",
    action = wezterm.action_callback(function(window, pane)
      local pane_id = tostring(pane:pane_id())
      window:perform_action(
        wezterm.action.SpawnCommandInNewTab({
          args = {
            "sh",
            "-c",
            string.format("WEZTERM_PANE=%q aide session inspect --pane %q || aide config", pane_id, pane_id),
          },
        }),
        pane
      )
    end),
  })
end

M.setup = M.apply_to_config

return M
`
}

func installWezterm(ro resolvedOpts) (ActionResult, error) {
	luaPath := weztermAideLuaPath(ro)
	if err := writeMuxFile(luaPath, weztermAideLua()); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", luaPath, err)
	}
	return ActionResult{
		Mux:          MuxWezterm,
		Action:       "install",
		Installed:    true,
		Files:        []string{luaPath},
		Instructions: fmt.Sprintf("Add to your WezTerm config:\n  require(\"aide\").apply_to_config(config)\nModule written to %s", luaPath),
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
	cfgPath := zellijConfigPath(ro)
	block := strings.Join([]string{
		"keybinds {",
		`    shared_except "locked" {`,
		`        bind "Alt a" {`,
		`            Run "sh" "-c" "aide session inspect --pane \"$ZELLIJ_PANE_ID\" || aide config" {`,
		`                floating true`,
		`            }`,
		`        }`,
		`    }`,
		"}",
	}, "\n")
	if err := upsertFencedBlock(cfgPath, slashBeginMarker, slashEndMarker, block); err != nil {
		return ActionResult{}, fmt.Errorf("installing zellij integration in %s: %w", cfgPath, err)
	}
	return ActionResult{
		Mux:          MuxZellij,
		Action:       "install",
		Installed:    true,
		Files:        []string{cfgPath},
		Instructions: fmt.Sprintf("Installed Zellij keybind (Alt+a) in %s", cfgPath),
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
	aideConf := kittyAideConfPath(ro)
	aideBody := "# Managed by aide mux kitty install\n" +
		`map ctrl+shift+a launch --type=overlay sh -c 'aide session inspect --pane "$KITTY_WINDOW_ID" || aide config'` + "\n"
	if err := writeMuxFile(aideConf, aideBody); err != nil {
		return ActionResult{}, fmt.Errorf("writing %s: %w", aideConf, err)
	}
	kittyConf := kittyConfPath(ro)
	if err := upsertFencedBlock(kittyConf, hashBeginMarker, hashEndMarker, "include aide.conf"); err != nil {
		return ActionResult{}, fmt.Errorf("updating %s: %w", kittyConf, err)
	}
	return ActionResult{
		Mux:          MuxKitty,
		Action:       "install",
		Installed:    true,
		Files:        []string{aideConf, kittyConf},
		Instructions: fmt.Sprintf("Installed Kitty overlay mapping (ctrl+shift+a) in %s and included from %s", aideConf, kittyConf),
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
