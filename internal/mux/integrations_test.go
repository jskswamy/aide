package mux

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/sessionctl"
)

func isolatedOpts(t *testing.T) (Options, map[string]string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	cfgHome := filepath.Join(root, "xdg-config")
	stateHome := filepath.Join(root, "xdg-state")
	for _, d := range []string{home, cfgHome, stateHome} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	envMap := map[string]string{
		"HOME":                   home,
		"XDG_CONFIG_HOME":        cfgHome,
		"XDG_STATE_HOME":         stateHome,
		"REX_CONFIG":             filepath.Join(root, "custom-rex.lua"),
		"HERDR_CONFIG_PATH":      filepath.Join(root, "custom-herdr.toml"),
		"WEZTERM_CONFIG_DIR":     filepath.Join(root, "custom-wezterm"),
		"ZELLIJ_CONFIG_DIR":      filepath.Join(root, "custom-zellij"),
		"KITTY_CONFIG_DIRECTORY": filepath.Join(root, "custom-kitty"),
	}
	opts := Options{
		ConfigHome: cfgHome,
		StateDir:   filepath.Join(stateHome, "aide"),
		HomeDir:    home,
		Getenv:     func(k string) string { return envMap[k] },
	}
	return opts, envMap
}

func scanAideMarkers(t *testing.T, roots ...string) []string {
	t.Helper()
	var hits []string
	seen := make(map[string]bool)
	for _, root := range roots {
		if root == "" {
			continue
		}
		info, err := os.Stat(root)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			if seen[root] {
				continue
			}
			seen[root] = true
			raw, rerr := os.ReadFile(root)
			if rerr == nil && (strings.Contains(strings.ToLower(string(raw)), "aide") || strings.HasPrefix(strings.ToLower(filepath.Base(root)), "aide")) {
				hits = append(hits, root)
			}
			continue
		}
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil || d.IsDir() || seen[p] {
				return nil
			}
			seen[p] = true
			raw, rerr := os.ReadFile(p)
			if rerr == nil && (strings.Contains(strings.ToLower(string(raw)), "aide") || strings.HasPrefix(strings.ToLower(d.Name()), "aide")) {
				hits = append(hits, p)
			}
			return nil
		})
	}
	return hits
}

func TestMux_UnknownNameRejected(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)
	if _, err := Install("bogus", opts); err == nil {
		t.Error("Install(bogus) succeeded")
	}
	if _, err := Remove("bogus", opts); err == nil {
		t.Error("Remove(bogus) succeeded")
	}
	if _, err := Status("bogus", opts); err == nil {
		t.Error("Status(bogus) succeeded")
	}
	if len(ValidMuxNames()) != 6 {
		t.Errorf("ValidMuxNames() = %v, want 6", ValidMuxNames())
	}
}

func TestMux_AllSixInstallStatusRemoveIdempotentAndZeroMarkers(t *testing.T) {
	t.Parallel()
	opts, envMap := isolatedOpts(t)

	for _, name := range ValidMuxNames() {
		t.Run(name, func(t *testing.T) {
			// Remove when absent is a safe no-op.
			if _, err := Remove(name, opts); err != nil {
				t.Fatalf("clean Remove(%s): %v", name, err)
			}
			st0, err := Status(name, opts)
			if err != nil || st0.Installed {
				t.Fatalf("initial Status(%s) = (%+v, %v), want Installed=false", name, st0, err)
			}

			// Idempotent Install twice.
			var installRes ActionResult
			for range 2 {
				res, ierr := Install(name, opts)
				if ierr != nil {
					t.Fatalf("Install(%s): %v", name, ierr)
				}
				if !res.Installed {
					t.Errorf("Install(%s) Installed=false", name)
				}
				installRes = res
			}
			if name != MuxRex && len(installRes.Files) > 0 {
				raw, rerr := os.ReadFile(installRes.Files[0])
				if rerr != nil {
					t.Fatalf("read %s: %v", installRes.Files[0], rerr)
				}
				if strings.Contains(string(raw), "aide ui") {
					t.Errorf("Install(%s) contains deprecated aide ui in %s:\n%s", name, installRes.Files[0], string(raw))
				}
			}

			st1, err := Status(name, opts)
			if err != nil || !st1.Installed {
				t.Fatalf("post-install Status(%s) = (%+v, %v), want Installed=true", name, st1, err)
			}

			roots := []string{
				filepath.Join(opts.ConfigHome, name),
				envMap["REX_CONFIG"],
				envMap["HERDR_CONFIG_PATH"],
				filepath.Dir(envMap["HERDR_CONFIG_PATH"]),
				filepath.Join(opts.HomeDir, ".tmux.conf"),
				envMap["WEZTERM_CONFIG_DIR"],
				filepath.Join(opts.HomeDir, ".wezterm.lua"),
				envMap["ZELLIJ_CONFIG_DIR"],
				envMap["KITTY_CONFIG_DIRECTORY"],
			}
			if markers := scanAideMarkers(t, roots...); len(markers) == 0 {
				t.Errorf("Install(%s) produced zero aide markers", name)
			}

			// Idempotent Remove twice.
			for range 2 {
				res, rerr := Remove(name, opts)
				if rerr != nil {
					t.Fatalf("Remove(%s): %v", name, rerr)
				}
				if res.Installed {
					t.Errorf("Remove(%s) Installed=true", name)
				}
			}
			if markers := scanAideMarkers(t, roots...); len(markers) != 0 {
				t.Errorf("Remove(%s) left markers behind: %v", name, markers)
			}
			st2, err := Status(name, opts)
			if err != nil || st2.Installed {
				t.Fatalf("post-remove Status(%s) = (%+v, %v), want Installed=false", name, st2, err)
			}
		})
	}
}

func TestMux_RexBridgeKeyAndLuaContract(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)

	// Pre-seed custom init.lua to verify Install never clobbers it and Remove preserves it.
	rexDir := filepath.Join(opts.ConfigHome, "rex")
	if err := os.MkdirAll(rexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initLua := filepath.Join(rexDir, "init.lua")
	userContent := "-- user-custom-rex-config-keep\n"
	if err := os.WriteFile(initLua, []byte(userContent), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Install(MuxRex, opts); err != nil {
		t.Fatalf("Install(rex): %v", err)
	}

	keyPath := sessionctl.UIBridgeKeyPath(opts.StateDir)
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat ui-bridge.key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("ui-bridge.key mode = %o, want 0600", info.Mode().Perm())
	}
	key1, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}

	// Second Install must preserve the existing key.
	if _, err := Install(MuxRex, opts); err != nil {
		t.Fatalf("second Install(rex): %v", err)
	}
	key2, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(key1) != string(key2) {
		t.Errorf("second Install(rex) overwrote ui-bridge.key")
	}

	// aide.lua must be at XDG_CONFIG_HOME/rex/aide.lua even when REX_CONFIG is set elsewhere.
	luaPath := filepath.Join(rexDir, "aide.lua")
	rawLua, err := os.ReadFile(luaPath)
	if err != nil {
		t.Fatalf("read aide.lua: %v", err)
	}
	lua := string(rawLua)
	for _, tok := range []string{
		"resume.trust.aide", "rex.match.uuid",
		"--with", "--without", "--variant", "--profile",
		"--agent", "--gateway", "--auto-approve", "--no-auto-approve",
		"--clean-env", "--unrestricted-network",
		"-N", "--ignore-project-config",
		"aide_capabilities", "aide_sandbox", "aide_gateway", "aide_diagnostics", "aide_reload",
		"aide_permissions", "aide_allow_path", "aide_runtime", "aide_restart",
		"rex.ui.pick", "rex.ui.input", "ui-bridge.key", "--ui-bridge-stdin", "--quiet",
		"title =", "multiple = true", "selected = true", "id =",
		"M.confirm", "opts.keys", "rex.bind",
		"local default_keys = {}",
		"apply_session(target_args, {})",
		"run = fn",
		"function(ctx)",
		`{ id = "session", title = "This session only (Default)"`,
	} {
		if !strings.Contains(lua, tok) {
			t.Errorf("aide.lua missing token %q", tok)
		}
	}
	for _, forbidden := range []string{
		"ctrl+a>ctrl+r", "ctrl+a>e", "ctrl+a>ctrl+e", "ctrl+a>ctrl+d", "ctrl+a>ctrl+g",
		"alt+cmd+r", "alt+cmd+e", "alt+cmd+d", "alt+cmd+g", "--credential",
		"--context", "--auth", "--yolo", "--no-yolo",
	} {
		if strings.Contains(lua, forbidden) {
			t.Errorf("default aide.lua must not contain %q", forbidden)
		}
	}

	// Verify init.lua wasn't overwritten.
	gotInit, err := os.ReadFile(initLua)
	if err != nil || string(gotInit) != userContent {
		t.Errorf("init.lua modified by default Install: got %q, want %q", string(gotInit), userContent)
	}

	if _, err := Remove(MuxRex, opts); err != nil {
		t.Fatalf("Remove(rex): %v", err)
	}
	if _, err := os.Stat(luaPath); !os.IsNotExist(err) {
		t.Errorf("aide.lua still exists after Remove")
	}
	gotInitAfter, err := os.ReadFile(initLua)
	if err != nil || string(gotInitAfter) != userContent {
		t.Errorf("init.lua clobbered by Remove: got %q", string(gotInitAfter))
	}
}

func TestMux_PreservesUserConfigsAcrossOtherMuxes(t *testing.T) {
	t.Parallel()
	opts, envMap := isolatedOpts(t)

	// Seed user configs for herdr, tmux, wezterm, zellij, kitty.
	userFiles := map[string]string{
		envMap["HERDR_CONFIG_PATH"]:                                   "# user-herdr-keep\n[ui]\nfont_size = 14\n",
		filepath.Join(opts.ConfigHome, "tmux", "tmux.conf"):           "# user-tmux-keep\nset -g mouse on\n",
		filepath.Join(envMap["WEZTERM_CONFIG_DIR"], "wezterm.lua"):    "-- user-wezterm-keep\n" + luaBeginMarker + "\n-- aide stale\n" + luaEndMarker + "\n",
		filepath.Join(envMap["ZELLIJ_CONFIG_DIR"], "config.kdl"):      "// user-zellij-keep\ntheme \"default\"\n",
		filepath.Join(envMap["KITTY_CONFIG_DIRECTORY"], "kitty.conf"): "# user-kitty-keep\nfont_size 13.0\n",
	}
	for p, body := range userFiles {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{MuxHerdr, MuxTmux, MuxWezterm, MuxZellij, MuxKitty} {
		if _, err := Install(name, opts); err != nil {
			t.Fatalf("Install(%s): %v", name, err)
		}
		if _, err := Remove(name, opts); err != nil {
			t.Fatalf("Remove(%s): %v", name, err)
		}
	}

	for p, orig := range userFiles {
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("reading %q after Remove: %v", p, err)
		}
		markerLine := strings.Split(orig, "\n")[0]
		if !strings.Contains(string(got), markerLine) {
			t.Errorf("%q lost user line %q:\n%s", p, markerLine, string(got))
		}
		if strings.Contains(strings.ToLower(string(got)), "aide") {
			t.Errorf("%q still contains 'aide' after Remove:\n%s", p, string(got))
		}
	}
}

func TestMux_TmuxHomeFallbackWhenXDGUnset(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	homeTmux := filepath.Join(home, ".tmux.conf")
	if err := os.WriteFile(homeTmux, []byte("# home-tmux-keep\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		HomeDir: home,
		Getenv:  func(k string) string { return map[string]string{"HOME": home}[k] },
	}
	if _, err := Install(MuxTmux, opts); err != nil {
		t.Fatalf("Install(tmux): %v", err)
	}
	raw, err := os.ReadFile(homeTmux)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "source-file") || !strings.Contains(string(raw), "# home-tmux-keep") {
		t.Errorf("unexpected ~/.tmux.conf:\n%s", string(raw))
	}
	if _, err := Remove(MuxTmux, opts); err != nil {
		t.Fatalf("Remove(tmux): %v", err)
	}
	rawAfter, err := os.ReadFile(homeTmux)
	if err != nil || strings.Contains(strings.ToLower(string(rawAfter)), "aide") || !strings.Contains(string(rawAfter), "# home-tmux-keep") {
		t.Errorf("unexpected ~/.tmux.conf after Remove:\n%s", string(rawAfter))
	}
}

func TestMux_LiveToolsCheckIfInstalled(t *testing.T) {
	t.Parallel()
	opts, envMap := isolatedOpts(t)

	if rexBin, err := exec.LookPath("rex"); err == nil {
		t.Run("rex_config_check", func(t *testing.T) {
			if _, err := Install(MuxRex, opts); err != nil {
				t.Fatalf("Install(rex): %v", err)
			}
			rexDir := filepath.Join(opts.ConfigHome, "rex")
			initLua := filepath.Join(rexDir, "init.lua")
			body := "package.path = " + `"` + filepath.Join(rexDir, "?.lua") + `"` + " .. ';' .. package.path\nrequire('aide').setup()\n"
			if err := os.WriteFile(initLua, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			runRexConfigCheck(t, rexBin, opts, initLua, nil)
		})
	}

	if herdrBin, err := exec.LookPath("herdr"); err == nil {
		t.Run("herdr_config_check", func(t *testing.T) {
			if _, err := Install(MuxHerdr, opts); err != nil {
				t.Fatalf("Install(herdr): %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, herdrBin, "config", "check")
			cmd.Env = []string{
				"PATH=" + os.Getenv("PATH"),
				"HOME=" + opts.HomeDir,
				"XDG_CONFIG_HOME=" + opts.ConfigHome,
				"HERDR_CONFIG_PATH=" + envMap["HERDR_CONFIG_PATH"],
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("herdr config check failed: %v\n%s", err, out)
			}
		})
	}

	if tmuxBin, err := exec.LookPath("tmux"); err == nil {
		t.Run("tmux_source_check", func(t *testing.T) {
			tmuxOpts := opts
			tmuxOpts.MuxConfig = &config.MuxIntegrationConfig{
				Prefix: "prefix",
				Keys:   config.KeyBindings{Menu: "A"},
			}
			if _, err := Install(MuxTmux, tmuxOpts); err != nil {
				t.Fatalf("Install(tmux): %v", err)
			}
			sockDir, err := os.MkdirTemp("", "tmux-mux-*")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
			sock := filepath.Join(sockDir, "t.sock")
			tmuxConf := filepath.Join(opts.ConfigHome, "tmux", "tmux.conf")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			start := exec.CommandContext(ctx, tmuxBin, "-S", sock, "-f", tmuxConf, "new-session", "-d")
			if out, err := start.CombinedOutput(); err != nil {
				t.Fatalf("tmux new-session failed: %v\n%s", err, out)
			}
			t.Cleanup(func() { _ = exec.Command(tmuxBin, "-S", sock, "kill-server").Run() })
			keys, err := exec.CommandContext(ctx, tmuxBin, "-S", sock, "list-keys", "-T", "prefix").CombinedOutput()
			if err != nil {
				t.Fatalf("tmux list-keys failed: %v\n%s", err, keys)
			}
			if !strings.Contains(string(keys), "aide session open") {
				t.Errorf("tmux prefix keymap missing aide binding:\n%s", string(keys))
			}
		})
	}
}

func TestMux_RexInstallWireRespectsREXConfigAndRemoves(t *testing.T) {
	t.Parallel()
	opts, envMap := isolatedOpts(t)
	opts.WireInit = true

	customInit := envMap["REX_CONFIG"]
	userContent := "-- user-custom-rex-keep\n"
	if err := os.WriteFile(customInit, []byte(userContent), 0o600); err != nil {
		t.Fatal(err)
	}
	xdgInit := filepath.Join(opts.ConfigHome, "rex", "init.lua")
	if err := os.MkdirAll(filepath.Dir(xdgInit), 0o700); err != nil {
		t.Fatal(err)
	}
	xdgUserContent := "-- xdg-init-should-stay-untouched\n"
	if err := os.WriteFile(xdgInit, []byte(xdgUserContent), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Install(MuxRex, opts)
	if err != nil {
		t.Fatalf("Install(rex --wire): %v", err)
	}
	if !strings.Contains(res.Instructions, customInit) {
		t.Errorf("Instructions = %q, want path %q", res.Instructions, customInit)
	}

	rawCustom, err := os.ReadFile(customInit)
	if err != nil {
		t.Fatalf("read REX_CONFIG: %v", err)
	}
	gotCustom := string(rawCustom)
	for _, want := range []string{
		userContent,
		`os.getenv("XDG_CONFIG_HOME")`,
		`cfg_home:sub(1, 1) ~= "/"`,
		`cfg_home .. "/rex"`,
		`loadfile(dir .. "/aide.lua")`,
		`pcall(aide.setup)`,
	} {
		if !strings.Contains(gotCustom, want) {
			t.Errorf("REX_CONFIG missing %q:\n%s", want, gotCustom)
		}
	}
	for _, forbidden := range []string{opts.HomeDir, opts.ConfigHome, "package.path", `require("aide")`} {
		if strings.Contains(gotCustom, forbidden) {
			t.Errorf("REX_CONFIG must not contain %q:\n%s", forbidden, gotCustom)
		}
	}
	rawXDG, err := os.ReadFile(xdgInit)
	if err != nil || string(rawXDG) != xdgUserContent {
		t.Errorf("xdg init.lua unexpectedly modified: %q", string(rawXDG))
	}

	if _, err := Remove(MuxRex, opts); err != nil {
		t.Fatalf("Remove(rex): %v", err)
	}
	rawCustomAfter, err := os.ReadFile(customInit)
	if err != nil {
		t.Fatalf("read REX_CONFIG after Remove: %v", err)
	}
	if string(rawCustomAfter) != userContent {
		t.Errorf("REX_CONFIG after Remove = %q, want %q", string(rawCustomAfter), userContent)
	}
	if markers := scanAideMarkers(t, customInit, filepath.Join(opts.ConfigHome, "rex")); len(markers) != 0 {
		t.Errorf("Remove left aide markers behind: %v", markers)
	}
}

func runRexConfigCheck(t *testing.T, rexBin string, opts Options, initPath string, envOverrides map[string]string) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, rexBin, "config", "check", "--autostart=false", "--json", initPath)
	env := map[string]string{
		"PATH":            os.Getenv("PATH"),
		"HOME":            opts.HomeDir,
		"XDG_CONFIG_HOME": opts.ConfigHome,
		"XDG_STATE_HOME":  filepath.Dir(opts.StateDir),
		"REX_AUTOSTART":   "0",
	}
	for k, v := range envOverrides {
		env[k] = v
	}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("rex config check failed: %v\n%s", err, out)
	}
	var doc map[string]any
	if jerr := json.Unmarshal(out, &doc); jerr != nil {
		t.Fatalf("invalid JSON: %v\n%s", jerr, out)
	}
	if diags, ok := doc["diagnostics"].([]any); !ok || len(diags) != 0 {
		t.Errorf("rex diagnostics = %v, want empty", doc["diagnostics"])
	}
	return doc
}

func TestMux_RexSafeLoader(t *testing.T) {
	t.Parallel()

	t.Run("default_uses_loadfile_without_package_path_and_upgrades_legacy_block", func(t *testing.T) {
		opts, envMap := isolatedOpts(t)
		delete(envMap, "REX_CONFIG")
		opts.WireInit = true

		rexDir := filepath.Join(opts.ConfigHome, "rex")
		if err := os.MkdirAll(rexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		initLua := filepath.Join(rexDir, "init.lua")
		legacy := "-- user-keep\n" +
			luaBeginMarker + "\n" +
			`package.path = "/Users/example/.config/rex/?.lua" .. ';' .. package.path` + "\n" +
			`require("aide").setup()` + "\n" +
			luaEndMarker + "\n"
		if err := os.WriteFile(initLua, []byte(legacy), 0o600); err != nil {
			t.Fatal(err)
		}

		res, err := Install(MuxRex, opts)
		if err != nil {
			t.Fatalf("Install(rex --wire): %v", err)
		}

		raw, err := os.ReadFile(initLua)
		if err != nil {
			t.Fatalf("read init.lua: %v", err)
		}
		got := string(raw)
		for _, want := range []string{
			"-- user-keep",
			"do\n",
			`cfg_home .. "/rex"`,
			`loadfile(dir .. "/aide.lua")`,
			`if type(chunk) == "function" then`,
			`local ok, aide = pcall(chunk)`,
			`if ok and type(aide) == "table" and type(aide.setup) == "function" then`,
			`pcall(aide.setup)`,
			"\nend\n",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("init.lua missing %q:\n%s", want, got)
			}
		}
		for _, forbidden := range []string{
			"package.path",
			`require("aide")`,
			opts.HomeDir,
			opts.ConfigHome,
			"/Users/example",
		} {
			if strings.Contains(got, forbidden) {
				t.Errorf("init.lua must not contain %q:\n%s", forbidden, got)
			}
		}
		if strings.Count(got, luaBeginMarker) != 1 || strings.Count(got, luaEndMarker) != 1 {
			t.Errorf("expected single fenced block after upgrade:\n%s", got)
		}
		for _, want := range []string{luaBeginMarker, `loadfile(dir .. "/aide.lua")`, luaEndMarker} {
			if !strings.Contains(res.Instructions, want) {
				t.Errorf("Instructions missing %q:\n%s", want, res.Instructions)
			}
		}
		if strings.Contains(res.Instructions, "package.path") {
			t.Errorf("Instructions must not contain package.path:\n%s", res.Instructions)
		}
	})

	rexBin, err := exec.LookPath("rex")
	if err != nil {
		return
	}

	hasAction := func(doc map[string]any, name string) bool {
		actions, _ := doc["actions"].([]any)
		for _, a := range actions {
			if m, ok := a.(map[string]any); ok && m["name"] == name {
				return true
			}
			if s, ok := a.(string); ok && s == name {
				return true
			}
		}
		return false
	}

	t.Run("rex_config_check_present_absent_and_broken_aide_lua", func(t *testing.T) {
		opts, envMap := isolatedOpts(t)
		delete(envMap, "REX_CONFIG")
		opts.WireInit = true

		if _, err := Install(MuxRex, opts); err != nil {
			t.Fatalf("Install(rex --wire): %v", err)
		}
		rexDir := filepath.Join(opts.ConfigHome, "rex")
		initLua := filepath.Join(rexDir, "init.lua")
		aideLua := filepath.Join(rexDir, "aide.lua")

		// 1. aide.lua present: setup runs and registers aide actions.
		doc := runRexConfigCheck(t, rexBin, opts, initLua, nil)
		if !hasAction(doc, "aide_capabilities") {
			t.Errorf("expected aide_capabilities action when aide.lua is present; actions=%v", doc["actions"])
		}

		// 2. aide.lua absent: init.lua loads cleanly with zero diagnostics.
		if err := os.Remove(aideLua); err != nil {
			t.Fatal(err)
		}
		docAbsent := runRexConfigCheck(t, rexBin, opts, initLua, nil)
		if hasAction(docAbsent, "aide_capabilities") {
			t.Errorf("unexpected aide_capabilities action when aide.lua is absent")
		}

		// 3. aide.lua with syntax error: init.lua still loads cleanly.
		if err := os.WriteFile(aideLua, []byte("this is not valid lua (((\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runRexConfigCheck(t, rexBin, opts, initLua, nil)

		// 4. aide.lua whose setup() throws: init.lua still loads cleanly.
		if err := os.WriteFile(aideLua, []byte("return { setup = function() error('boom') end }\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runRexConfigCheck(t, rexBin, opts, initLua, nil)
	})

	t.Run("rex_config_check_custom_rex_config_and_env_fallbacks", func(t *testing.T) {
		opts, envMap := isolatedOpts(t)
		opts.WireInit = true

		if _, err := Install(MuxRex, opts); err != nil {
			t.Fatalf("Install(rex --wire): %v", err)
		}
		customInit := envMap["REX_CONFIG"]

		// 1. Valid absolute XDG_CONFIG_HOME loads aide.lua.
		doc := runRexConfigCheck(t, rexBin, opts, customInit, nil)
		if !hasAction(doc, "aide_capabilities") {
			t.Errorf("expected aide_capabilities action with custom REX_CONFIG; actions=%v", doc["actions"])
		}

		// 2. Empty XDG_CONFIG_HOME falls back to $HOME/.config/rex/aide.lua.
		homeOpts := opts
		homeOpts.ConfigHome = filepath.Join(opts.HomeDir, ".config")
		if _, err := Install(MuxRex, homeOpts); err != nil {
			t.Fatalf("Install(rex into HOME/.config): %v", err)
		}
		docHome := runRexConfigCheck(t, rexBin, opts, customInit, map[string]string{"XDG_CONFIG_HOME": ""})
		if !hasAction(docHome, "aide_capabilities") {
			t.Errorf("expected HOME/.config fallback when XDG_CONFIG_HOME is empty; actions=%v", docHome["actions"])
		}

		// 3. Relative XDG_CONFIG_HOME is ignored and falls back to $HOME/.config.
		docRel := runRexConfigCheck(t, rexBin, opts, customInit, map[string]string{"XDG_CONFIG_HOME": "."})
		if !hasAction(docRel, "aide_capabilities") {
			t.Errorf("expected relative XDG_CONFIG_HOME to fall back to HOME/.config; actions=%v", docRel["actions"])
		}

		// 4. Both XDG_CONFIG_HOME and HOME empty: clean no-op with zero diagnostics.
		docEmpty := runRexConfigCheck(t, rexBin, opts, customInit, map[string]string{
			"XDG_CONFIG_HOME": "",
			"HOME":            "",
		})
		if hasAction(docEmpty, "aide_capabilities") {
			t.Errorf("unexpected aide_capabilities when both XDG_CONFIG_HOME and HOME are empty")
		}
	})
}

func TestMux_RexZeroDefaultBindingsAndLuaOptsOverride(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)

	// Nil and empty MuxConfig both yield empty default_keys.
	for _, cfg := range []*config.MuxIntegrationConfig{nil, {}} {
		lua := RexAideLuaWithConfig(cfg)
		if !strings.Contains(lua, "local default_keys = {}") {
			t.Errorf("expected empty default_keys in Lua:\n%s", lua)
		}
		if !strings.Contains(lua, "rex.bind(binding, action_name)") {
			t.Errorf("expected opts.keys binding loop to remain intact")
		}
	}

	if rexBin, err := exec.LookPath("rex"); err == nil {
		if _, err := Install(MuxRex, opts); err != nil {
			t.Fatalf("Install(rex): %v", err)
		}
		rexDir := filepath.Join(opts.ConfigHome, "rex")
		initLua := filepath.Join(rexDir, "init.lua")
		body := "package.path = " + `"` + filepath.Join(rexDir, "?.lua") + `"` + " .. ';' .. package.path\n" +
			"require('aide').setup({ keys = { aide_capabilities = 'alt+c', aide_reload = 'alt+r' } })\n"
		if err := os.WriteFile(initLua, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		runRexConfigCheck(t, rexBin, opts, initLua, nil)
	}
}

func TestMux_ResolveMuxKeyBindingsAndSubTablePrefix(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)

	cfg := &config.MuxIntegrationConfig{
		Prefix: "ctrl+a>a",
		Keys: config.KeyBindings{
			Capabilities: "c",
			Reload:       "r",
			Gateway:      "alt+cmd+g",
		},
	}
	bindings, err := ResolveMuxKeyBindings(MuxRex, cfg)
	if err != nil {
		t.Fatalf("ResolveMuxKeyBindings: %v", err)
	}
	if bindings["capabilities"] != "ctrl+a>a>c" {
		t.Errorf("capabilities = %q, want ctrl+a>a>c", bindings["capabilities"])
	}
	if bindings["reload"] != "ctrl+a>a>r" {
		t.Errorf("reload = %q, want ctrl+a>a>r", bindings["reload"])
	}
	if bindings["gateway"] != "alt+cmd+g" {
		t.Errorf("gateway = %q, want alt+cmd+g", bindings["gateway"])
	}

	opts.MuxConfig = cfg
	if _, err := Install(MuxRex, opts); err != nil {
		t.Fatalf("Install(rex) with sub-table prefix: %v", err)
	}
	luaRaw, err := os.ReadFile(filepath.Join(opts.ConfigHome, "rex", "aide.lua"))
	if err != nil {
		t.Fatal(err)
	}
	lua := string(luaRaw)
	for _, want := range []string{
		`aide_capabilities = "ctrl+a>a>c"`,
		`aide_reload = "ctrl+a>a>r"`,
		`aide_gateway = "alt+cmd+g"`,
	} {
		if !strings.Contains(lua, want) {
			t.Errorf("aide.lua missing resolved default_keys entry %q", want)
		}
	}

	// Standalone chord without prefix works; bare key without prefix fails.
	standalone, err := ResolveMuxKeyBindings(MuxRex, &config.MuxIntegrationConfig{
		Keys: config.KeyBindings{Reload: "ctrl+r"},
	})
	if err != nil || standalone["reload"] != "ctrl+r" {
		t.Errorf("standalone ResolveMuxKeyBindings = (%v, %v), want reload=ctrl+r", standalone, err)
	}
	if _, err := ResolveMuxKeyBindings(MuxRex, &config.MuxIntegrationConfig{
		Keys: config.KeyBindings{Capabilities: "c"},
	}); err == nil {
		t.Error("expected error for bare key without prefix or modifier")
	}

	// Harness keybinding is supported on Rex and rejected on non-Rex multiplexers.
	rexHarness, err := ResolveMuxKeyBindings(MuxRex, &config.MuxIntegrationConfig{
		Prefix: "ctrl+a>a",
		Keys:   config.KeyBindings{Harness: "h"},
	})
	if err != nil || rexHarness["harness"] != "ctrl+a>a>h" {
		t.Errorf("Rex ResolveMuxKeyBindings(harness) = (%v, %v), want ctrl+a>a>h", rexHarness, err)
	}
	if _, err := ResolveMuxKeyBindings(MuxTmux, &config.MuxIntegrationConfig{
		Prefix: "prefix>a",
		Keys:   config.KeyBindings{Harness: "h"},
	}); err == nil {
		t.Error("expected error for unsupported mux.tmux.keys.harness")
	}

	for _, bad := range []string{"ctrl+a\n", "ctrl+a b", `a"b`, `a'b`, "a#b", "a;b", "a\x7fb"} {
		if _, err := ResolveMuxKeyBindings(MuxTmux, &config.MuxIntegrationConfig{
			Prefix: bad,
			Keys:   config.KeyBindings{Menu: "m"},
		}); err == nil {
			t.Errorf("expected error for forbidden prefix %q", bad)
		}
		if _, err := ResolveMuxKeyBindings(MuxTmux, &config.MuxIntegrationConfig{
			Prefix: "ctrl+a",
			Keys:   config.KeyBindings{Menu: bad},
		}); err == nil {
			t.Errorf("expected error for forbidden key %q", bad)
		}
	}
}

func TestMux_RexKeyConflictDetection(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)

	// Built-in ctrl+a>r conflict.
	conflictCfg := &config.MuxIntegrationConfig{
		Prefix: "ctrl+a",
		Keys:   config.KeyBindings{Reload: "r"},
	}
	bindings, err := ResolveMuxKeyBindings(MuxRex, conflictCfg)
	if err != nil {
		t.Fatalf("ResolveMuxKeyBindings: %v", err)
	}
	if err := CheckRexKeyConflicts(opts.HomeDir, bindings); err == nil {
		t.Fatal("expected CheckRexKeyConflicts error for ctrl+a>r")
	}
	opts.MuxConfig = conflictCfg
	if _, err := Install(MuxRex, opts); err == nil {
		t.Fatal("expected Install(rex) to fail on ctrl+a>r conflict")
	}

	// Non-conflicting ctrl+a>e and ctrl+a>ctrl+r succeed.
	okCfg := &config.MuxIntegrationConfig{
		Prefix: "ctrl+a",
		Keys: config.KeyBindings{
			Capabilities: "e",
			Reload:       "ctrl+r",
		},
	}
	okBindings, err := ResolveMuxKeyBindings(MuxRex, okCfg)
	if err != nil {
		t.Fatalf("ResolveMuxKeyBindings(okCfg): %v", err)
	}
	if err := CheckRexKeyConflicts(opts.HomeDir, okBindings); err != nil {
		t.Fatalf("unexpected conflict for ctrl+a>e / ctrl+a>ctrl+r: %v", err)
	}
	opts.MuxConfig = okCfg
	if _, err := Install(MuxRex, opts); err != nil {
		t.Fatalf("Install(rex) with ctrl+a>e / ctrl+a>ctrl+r: %v", err)
	}

	// Conflict with existing rex.bind in ~/.config/rex/init.lua.
	homeRexDir := filepath.Join(opts.HomeDir, ".config", "rex")
	if err := os.MkdirAll(homeRexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	initContent := "-- commented rex.bind(\"ctrl+a>a>x\", \"ignored\")\nrex.bind(\"ctrl+r\", \"custom_reload\")\n"
	if err := os.WriteFile(filepath.Join(homeRexDir, "init.lua"), []byte(initContent), 0o600); err != nil {
		t.Fatal(err)
	}
	userBindings := map[string]string{"reload": "ctrl+r"}
	if err := CheckRexKeyConflicts(opts.HomeDir, userBindings); err == nil {
		t.Fatal("expected conflict error against ~/.config/rex/init.lua rex.bind")
	}
}

func TestMux_EnabledFalseSkipsInstall(t *testing.T) {
	t.Parallel()
	opts, _ := isolatedOpts(t)
	disabled := false
	opts.MuxConfig = &config.MuxIntegrationConfig{Enabled: &disabled}

	res, err := Install(MuxRex, opts)
	if err != nil {
		t.Fatalf("Install(rex, enabled=false): %v", err)
	}
	if res.Installed {
		t.Errorf("Installed = true, want false when disabled")
	}
	if !strings.Contains(res.Instructions, "mux.rex.enabled: false") {
		t.Errorf("Instructions = %q, want disabled message", res.Instructions)
	}
	if len(res.Files) != 0 {
		t.Errorf("Files = %v, want empty when disabled", res.Files)
	}
	if _, err := os.Stat(filepath.Join(opts.ConfigHome, "rex", "aide.lua")); !os.IsNotExist(err) {
		t.Errorf("aide.lua should not exist when disabled")
	}

	// Force overrides enabled: false.
	opts.Force = true
	resForce, err := Install(MuxRex, opts)
	if err != nil || !resForce.Installed {
		t.Fatalf("Install(rex, force=true) = (%+v, %v), want Installed=true", resForce, err)
	}
}

func TestMux_RexScopeOrderAndResumeActionsFlags(t *testing.T) {
	t.Parallel()

	defaultLua := RexAideLua()
	sessIdx := strings.Index(defaultLua, `id = "session"`)
	projIdx := strings.Index(defaultLua, `id = "project"`)
	globIdx := strings.Index(defaultLua, `id = "global"`)
	if sessIdx < 0 || projIdx < 0 || globIdx < 0 || sessIdx >= projIdx || projIdx >= globIdx {
		t.Errorf("pick_scope() order invalid: session=%d project=%d global=%d", sessIdx, projIdx, globIdx)
	}

	no := false
	noResumeLua := RexAideLuaWithConfig(&config.MuxIntegrationConfig{Resume: &no})
	if strings.Contains(noResumeLua, "resume.trust.aide") {
		t.Errorf("expected resume.trust.aide to be omitted when Resume=false")
	}
	if !strings.Contains(noResumeLua, "aide_capabilities") {
		t.Errorf("expected actions to remain when only Resume=false")
	}

	noActionsLua := RexAideLuaWithConfig(&config.MuxIntegrationConfig{Actions: &no})
	if !strings.Contains(noActionsLua, "resume.trust.aide") {
		t.Errorf("expected resume.trust.aide to remain when only Actions=false")
	}
	if strings.Contains(noActionsLua, "rex.action(") {
		t.Errorf("expected rex.action( registrations to be omitted when Actions=false")
	}
}

func TestMux_NonRexInstallersZeroDefaultBindingsAndHonorConfiguredKeys(t *testing.T) {
	t.Parallel()

	cases := []struct {
		muxName      string
		readPath     func(opts Options, env map[string]string) string
		forbiddenDef string
		cfg          config.MuxIntegrationConfig
		wantSubstr   []string
	}{
		{
			muxName:      MuxHerdr,
			readPath:     func(_ Options, env map[string]string) string { return env["HERDR_CONFIG_PATH"] },
			forbiddenDef: "[[keys.command]]",
			cfg: config.MuxIntegrationConfig{
				Prefix: "ctrl+a>a",
				Keys:   config.KeyBindings{Capabilities: "c", Reload: "r"},
			},
			wantSubstr: []string{"[[keys.command]]", `key = "ctrl+a>a>c"`, `key = "ctrl+a>a>r"`, "aide restart --pane"},
		},
		{
			muxName:      MuxTmux,
			readPath:     func(opts Options, _ map[string]string) string { return filepath.Join(opts.ConfigHome, "tmux", "aide.conf") },
			forbiddenDef: "bind-key",
			cfg: config.MuxIntegrationConfig{
				Prefix: "prefix",
				Keys:   config.KeyBindings{Menu: "m", Reload: "r"},
			},
			wantSubstr: []string{"bind-key m display-popup", "bind-key r display-popup", "aide restart --pane"},
		},
		{
			muxName:      MuxWezterm,
			readPath:     func(_ Options, env map[string]string) string { return filepath.Join(env["WEZTERM_CONFIG_DIR"], "aide.lua") },
			forbiddenDef: "table.insert(config.keys",
			cfg: config.MuxIntegrationConfig{
				Keys: config.KeyBindings{Menu: "ctrl+shift+m"},
			},
			wantSubstr: []string{"table.insert(config.keys", `key = "m"`, `mods = "CTRL|SHIFT"`},
		},
		{
			muxName:      MuxZellij,
			readPath:     func(_ Options, env map[string]string) string { return filepath.Join(env["ZELLIJ_CONFIG_DIR"], "config.kdl") },
			forbiddenDef: `bind "`,
			cfg: config.MuxIntegrationConfig{
				Keys: config.KeyBindings{Menu: "alt+m"},
			},
			wantSubstr: []string{`bind "Alt m"`, "floating true"},
		},
		{
			muxName:      MuxKitty,
			readPath:     func(_ Options, env map[string]string) string { return filepath.Join(env["KITTY_CONFIG_DIRECTORY"], "aide.conf") },
			forbiddenDef: "map ",
			cfg: config.MuxIntegrationConfig{
				Prefix: "ctrl+a>a",
				Keys:   config.KeyBindings{Capabilities: "c"},
			},
			wantSubstr: []string{"map ctrl+a>a>c launch --type=overlay"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.muxName, func(t *testing.T) {
			t.Parallel()
			opts, env := isolatedOpts(t)

			// 1. Default install MUST bind zero keys.
			if _, err := Install(tc.muxName, opts); err != nil {
				t.Fatalf("default Install(%s): %v", tc.muxName, err)
			}
			rawDef, err := os.ReadFile(tc.readPath(opts, env))
			if err != nil {
				t.Fatalf("read default %s output: %v", tc.muxName, err)
			}
			if strings.Contains(string(rawDef), tc.forbiddenDef) {
				t.Fatalf("default Install(%s) unexpectedly emitted %q:\n%s", tc.muxName, tc.forbiddenDef, string(rawDef))
			}

			// 2. Configured install MUST emit native bindings from MuxConfig.
			cfg := tc.cfg
			opts.MuxConfig = &cfg
			if _, err := Install(tc.muxName, opts); err != nil {
				t.Fatalf("configured Install(%s): %v", tc.muxName, err)
			}
			rawCfg, err := os.ReadFile(tc.readPath(opts, env))
			if err != nil {
				t.Fatalf("read configured %s output: %v", tc.muxName, err)
			}
			for _, want := range tc.wantSubstr {
				if !strings.Contains(string(rawCfg), want) {
					t.Errorf("configured Install(%s) missing %q:\n%s", tc.muxName, want, string(rawCfg))
				}
			}
		})
	}

	t.Run("tmux distinct prefixes do not share key table", func(t *testing.T) {
		t.Parallel()
		opts, _ := isolatedOpts(t)
		opts.MuxConfig = &config.MuxIntegrationConfig{
			Keys: config.KeyBindings{
				Capabilities: "ctrl+a>c",
				Reload:       "ctrl+b>c",
			},
		}
		if _, err := Install(MuxTmux, opts); err != nil {
			t.Fatalf("Install(tmux): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(opts.ConfigHome, "tmux", "aide.conf"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		tA := muxKeyTableName("aide-", "-", []string{"ctrl+a"})
		tB := muxKeyTableName("aide-", "-", []string{"ctrl+b"})
		if tA == tB {
			t.Fatalf("distinct prefixes produced identical table name %q", tA)
		}
		for _, want := range []string{
			"bind-key -T root C-a switch-client -T " + tA,
			"bind-key -T " + tA + " c display-popup",
			"bind-key -T root C-b switch-client -T " + tB,
			"bind-key -T " + tB + " c display-popup",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("tmux aide.conf missing %q:\n%s", want, text)
			}
		}
	})

	t.Run("wezterm preserves multi-key prefix via key_tables without binding Ctrl+C", func(t *testing.T) {
		t.Parallel()
		opts, env := isolatedOpts(t)
		opts.MuxConfig = &config.MuxIntegrationConfig{
			Prefix: "ctrl+a",
			Keys:   config.KeyBindings{Capabilities: "c", Reload: "r"},
		}
		if _, err := Install(MuxWezterm, opts); err != nil {
			t.Fatalf("Install(wezterm): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(env["WEZTERM_CONFIG_DIR"], "aide.lua"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		tbl := muxKeyTableName("aide_", "_", []string{"ctrl+a"})
		for _, want := range []string{
			"config.key_tables = config.key_tables or {}",
			`key = "a"`,
			`mods = "CTRL"`,
			`ActivateKeyTable`,
			tbl,
			`key = "c"`,
			`mods = "NONE"`,
			`key = "r"`,
		} {
			if !strings.Contains(text, want) {
				t.Errorf("wezterm aide.lua missing %q:\n%s", want, text)
			}
		}
		if strings.Contains(text, "key = \"c\",\n    mods = \"CTRL\"") {
			t.Fatalf("wezterm aide.lua dropped prefix and bound Ctrl+C:\n%s", text)
		}
	})

	t.Run("zellij rejects unsupported multi-key chords before writing file", func(t *testing.T) {
		t.Parallel()
		opts, env := isolatedOpts(t)
		opts.MuxConfig = &config.MuxIntegrationConfig{
			Prefix: "ctrl+a",
			Keys:   config.KeyBindings{Capabilities: "c"},
		}
		if _, err := Install(MuxZellij, opts); err == nil {
			t.Fatal("expected Zellij Install to reject multi-key chord")
		}
		if _, statErr := os.Stat(filepath.Join(env["ZELLIJ_CONFIG_DIR"], "config.kdl")); !os.IsNotExist(statErr) {
			t.Errorf("zellij config.kdl should not have been written on rejected chord")
		}
	})

	t.Run("tmux preserves case in prefix tables and shares canonical modifier aliases", func(t *testing.T) {
		t.Parallel()
		opts, _ := isolatedOpts(t)
		opts.MuxConfig = &config.MuxIntegrationConfig{
			Keys: config.KeyBindings{
				Capabilities: "prefix>a>c",
				Sandbox:      "prefix>A>c",
				Gateway:      "ctrl+a>g",
				Reload:       "control+a>r",
			},
		}
		if _, err := Install(MuxTmux, opts); err != nil {
			t.Fatalf("Install(tmux): %v", err)
		}
		raw, err := os.ReadFile(filepath.Join(opts.ConfigHome, "tmux", "aide.conf"))
		if err != nil {
			t.Fatal(err)
		}
		text := string(raw)
		tLower := muxKeyTableName("aide-", "-", []string{"prefix", "a"})
		tUpper := muxKeyTableName("aide-", "-", []string{"prefix", "A"})
		if tLower == tUpper {
			t.Fatalf("prefix>a and prefix>A collided on table %q", tLower)
		}
		tCtrlA := muxKeyTableName("aide-", "-", []string{"ctrl+a"})
		if got := strings.Count(text, "bind-key -T root C-a switch-client -T "+tCtrlA); got != 1 {
			t.Errorf("expected exactly 1 root C-a switch-client binding, got %d:\n%s", got, text)
		}
		for _, want := range []string{
			"bind-key -T prefix a switch-client -T " + tLower,
			"bind-key -T " + tLower + " c display-popup",
			"bind-key -T prefix A switch-client -T " + tUpper,
			"bind-key -T " + tUpper + " c display-popup",
			"bind-key -T " + tCtrlA + " g display-popup",
			"bind-key -T " + tCtrlA + " r display-popup",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("tmux aide.conf missing %q:\n%s", want, text)
			}
		}

		// Prefix-vs-leaf collision must be rejected.
		if _, err := ResolveMuxKeyBindings(MuxTmux, &config.MuxIntegrationConfig{
			Keys: config.KeyBindings{Menu: "ctrl+a", Reload: "ctrl+a>r"},
		}); err == nil {
			t.Fatal("expected prefix-vs-leaf conflict error for ctrl+a vs ctrl+a>r")
		}
	})
}

func TestMux_WeztermSafeInstructions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cfg  *config.MuxIntegrationConfig
	}{
		{name: "default_zero_bindings", cfg: nil},
		{
			name: "configured_binding",
			cfg:  &config.MuxIntegrationConfig{Keys: config.KeyBindings{Menu: "alt+a"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, _ := isolatedOpts(t)
			opts.MuxConfig = tc.cfg
			res, err := Install(MuxWezterm, opts)
			if err != nil {
				t.Fatalf("Install(wezterm): %v", err)
			}
			for _, want := range []string{
				luaBeginMarker,
				"do\n",
				`os.getenv("WEZTERM_CONFIG_DIR")`,
				`os.getenv("XDG_CONFIG_HOME")`,
				`loadfile(dir .. "/aide.lua")`,
				`if type(chunk) == "function" then`,
				`local ok, aide = pcall(chunk)`,
				`if ok and type(aide) == "table" and type(aide.apply_to_config) == "function" then`,
				`pcall(aide.apply_to_config, config)`,
				"end\n",
				luaEndMarker,
			} {
				if !strings.Contains(res.Instructions, want) {
					t.Errorf("WezTerm instructions missing %q:\n%s", want, res.Instructions)
				}
			}
			for _, forbidden := range []string{`require("aide")`, "package.path"} {
				if strings.Contains(res.Instructions, forbidden) {
					t.Errorf("WezTerm instructions must not contain %q:\n%s", forbidden, res.Instructions)
				}
			}
		})
	}

	t.Run("wezterm_loader_lua_behavior", func(t *testing.T) {
		var runner []string
		for _, bin := range []string{"lua", "luajit"} {
			if p, err := exec.LookPath(bin); err == nil {
				runner = []string{p}
				break
			}
		}
		if len(runner) == 0 {
			if rexBin, err := exec.LookPath("rex"); err == nil {
				runner = []string{rexBin, "config", "check", "--autostart=false", "--json"}
			}
		}
		if len(runner) == 0 {
			t.Skip("no lua, luajit, or rex binary on PATH")
		}

		root := t.TempDir()
		overrideDir := filepath.Join(root, "override-wezterm")
		xdgConfig := filepath.Join(root, "xdg-config")
		xdgWezterm := filepath.Join(xdgConfig, "wezterm")
		homeDir := filepath.Join(root, "home")
		homeWezterm := filepath.Join(homeDir, ".config", "wezterm")
		for _, d := range []string{overrideDir, xdgWezterm, homeWezterm} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		writeStub := func(dir, marker string) {
			t.Helper()
			src := fmt.Sprintf("return { apply_to_config = function(c) c.applied_from = %q end }\n", marker)
			if err := os.WriteFile(filepath.Join(dir, "aide.lua"), []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		writeStub(overrideDir, "override")
		writeStub(xdgWezterm, "xdg")
		writeStub(homeWezterm, "home")

		loader := luaSafeLoaderBlock("WEZTERM_CONFIG_DIR", "wezterm", "apply_to_config", "config")

		cases := []struct {
			name string
			env  []string
			want string
		}{
			{
				name: "absolute_wezterm_config_dir_wins",
				env: []string{
					"WEZTERM_CONFIG_DIR=" + overrideDir,
					"XDG_CONFIG_HOME=" + xdgConfig,
					"HOME=" + homeDir,
				},
				want: "override",
			},
			{
				name: "empty_wezterm_config_dir_falls_back_to_xdg",
				env: []string{
					"WEZTERM_CONFIG_DIR=",
					"XDG_CONFIG_HOME=" + xdgConfig,
					"HOME=" + homeDir,
				},
				want: "xdg",
			},
			{
				name: "relative_wezterm_config_dir_falls_back_to_xdg",
				env: []string{
					"WEZTERM_CONFIG_DIR=.",
					"XDG_CONFIG_HOME=" + xdgConfig,
					"HOME=" + homeDir,
				},
				want: "xdg",
			},
			{
				name: "empty_wezterm_and_xdg_falls_back_to_home",
				env: []string{
					"WEZTERM_CONFIG_DIR=",
					"XDG_CONFIG_HOME=",
					"HOME=" + homeDir,
				},
				want: "home",
			},
			{
				name: "all_env_empty_is_clean_noop",
				env: []string{
					"WEZTERM_CONFIG_DIR=",
					"XDG_CONFIG_HOME=",
					"HOME=",
				},
				want: "none",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				scriptPath := filepath.Join(t.TempDir(), "wezterm.lua")
				script := fmt.Sprintf(
					"local config = { tag = 'user' }\n%s\nassert(config.tag == 'user')\nassert((config.applied_from or 'none') == %q, 'got=' .. tostring(config.applied_from))\n",
					loader, tc.want,
				)
				if err := os.WriteFile(scriptPath, []byte(script), 0o600); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				args := append(append([]string{}, runner[1:]...), scriptPath)
				cmd := exec.CommandContext(ctx, runner[0], args...)
				cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "REX_AUTOSTART=0"}, tc.env...)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("wezterm loader lua check failed: %v\n%s", err, out)
				}
			})
		}
	})
}

func TestMux_ActionBindingsTrySessionOpenWithConfigFallback(t *testing.T) {
	t.Parallel()

	cfg := &config.MuxIntegrationConfig{
		Prefix: "ctrl+a>a",
		Keys: config.KeyBindings{
			Capabilities: "c",
			Sandbox:      "s",
			Gateway:      "g",
			Diagnostics:  "d",
			Menu:         "m",
			Info:         "i",
		},
	}
	bindings, err := ResolveMuxKeyBindings(MuxTmux, cfg)
	if err != nil {
		t.Fatalf("ResolveMuxKeyBindings(tmux): %v", err)
	}
	if bindings["info"] != "ctrl+a>a>i" || bindings["menu"] != "ctrl+a>a>m" {
		t.Fatalf("ResolveMuxKeyBindings missing info/menu: %+v", bindings)
	}

	opts, env := isolatedOpts(t)
	opts.MuxConfig = cfg
	for _, name := range []string{MuxTmux, MuxHerdr, MuxKitty} {
		if _, err := Install(name, opts); err != nil {
			t.Fatalf("Install(%s): %v", name, err)
		}
	}
	// Zellij only accepts single-key bindings (no '>').
	zOpts := opts
	zOpts.MuxConfig = &config.MuxIntegrationConfig{
		Keys: config.KeyBindings{
			Capabilities: "alt+c",
			Info:         "alt+i",
			Menu:         "alt+m",
		},
	}
	if _, err := Install(MuxZellij, zOpts); err != nil {
		t.Fatalf("Install(zellij): %v", err)
	}
	if _, err := Install(MuxWezterm, opts); err != nil {
		t.Fatalf("Install(wezterm): %v", err)
	}

	tmuxRaw, _ := os.ReadFile(filepath.Join(opts.ConfigHome, "tmux", "aide.conf"))
	herdrRaw, _ := os.ReadFile(env["HERDR_CONFIG_PATH"])
	kittyRaw, _ := os.ReadFile(filepath.Join(env["KITTY_CONFIG_DIRECTORY"], "aide.conf"))
	zellijRaw, _ := os.ReadFile(filepath.Join(env["ZELLIJ_CONFIG_DIR"], "config.kdl"))
	wezRaw, _ := os.ReadFile(filepath.Join(env["WEZTERM_CONFIG_DIR"], "aide.lua"))

	for name, content := range map[string]string{
		MuxTmux:   string(tmuxRaw),
		MuxHerdr:  string(herdrRaw),
		MuxKitty:  string(kittyRaw),
		MuxZellij: string(zellijRaw),
	} {
		for _, want := range []string{
			"aide session open --pane",
			"--tab permissions --section capabilities || aide config capabilities",
			"--tab status || aide status",
			"--tab permissions || aide config",
		} {
			if !strings.Contains(content, want) {
				t.Errorf("%s config missing %q:\n%s", name, want, content)
			}
		}
	}

	for _, want := range []string{
		"aide session open --pane",
		"--tab permissions --section capabilities || aide config capabilities",
		"--tab status || aide status",
		"--tab permissions || aide config",
	} {
		if !strings.Contains(string(wezRaw), want) {
			t.Errorf("wezterm aide.lua missing %q:\n%s", want, string(wezRaw))
		}
	}

	t.Run("harness_action", func(t *testing.T) {
		for muxName, paneExpr := range map[string]string{
			MuxTmux:   `'#{pane_id}'`,
			MuxHerdr:  `"${HERDR_PANE_ID:-$HERDR_PANE}"`,
			MuxZellij: `"$ZELLIJ_PANE_ID"`,
			MuxKitty:  `"$KITTY_WINDOW_ID"`,
		} {
			got := muxActionShellCommand("harness", paneExpr)
			want := "aide session open --pane " + paneExpr + " --tab runtime --section harnesses || aide config agents"
			if got != want {
				t.Errorf("%s muxActionShellCommand(harness) = %q, want %q", muxName, got, want)
			}
		}
		gotWez := weztermActionLuaExpr("harness")
		wantWez := `string.format("WEZTERM_PANE=%q aide session open --pane %q --tab runtime --section harnesses || aide config agents", pane_id, pane_id)`
		if gotWez != wantWez {
			t.Errorf("weztermActionLuaExpr(harness) = %q, want %q", gotWez, wantWez)
		}
	})
}

func TestMux_FailsClosedOnRelativeHomeAndUnsetOrRelativeXDG(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)

	absCfg := t.TempDir()
	absState := t.TempDir()

	cases := []struct {
		name    string
		env     map[string]string
		wantSub string
	}{
		{
			name:    "unset XDG",
			env:     nil,
			wantSub: "XDG_CONFIG_HOME",
		},
		{
			name:    "relative XDG",
			env:     map[string]string{"XDG_CONFIG_HOME": "rel/cfg", "XDG_STATE_HOME": "rel/state"},
			wantSub: "XDG_CONFIG_HOME",
		},
		{
			name:    "relative XDG_STATE_HOME with abs XDG_CONFIG_HOME",
			env:     map[string]string{"XDG_CONFIG_HOME": absCfg, "XDG_STATE_HOME": "rel/state"},
			wantSub: "XDG_STATE_HOME",
		},
		{
			name:    "unset XDG_STATE_HOME with abs XDG_CONFIG_HOME",
			env:     map[string]string{"XDG_CONFIG_HOME": absCfg},
			wantSub: "XDG_STATE_HOME",
		},
		{
			name:    "relative XDG_CONFIG_HOME with abs XDG_STATE_HOME",
			env:     map[string]string{"XDG_CONFIG_HOME": "rel/cfg", "XDG_STATE_HOME": absState},
			wantSub: "XDG_CONFIG_HOME",
		},
		{
			name:    "abs XDG_CONFIG_HOME and XDG_STATE_HOME with relative HomeDir",
			env:     map[string]string{"XDG_CONFIG_HOME": absCfg, "XDG_STATE_HOME": absState},
			wantSub: "HOME",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{
				HomeDir: "rel/home",
				Getenv:  func(k string) string { return tc.env[k] },
			}
			for _, op := range []struct {
				name string
				fn   func(string, Options) (ActionResult, error)
			}{
				{"Install", Install},
				{"Remove", Remove},
				{"Status", Status},
			} {
				if _, err := op.fn(MuxTmux, opts); err == nil {
					t.Errorf("%s(%s) succeeded with relative HomeDir, want error", op.name, MuxTmux)
				} else if !strings.Contains(err.Error(), tc.wantSub) && !strings.Contains(err.Error(), "HOME") {
					t.Errorf("%s(%s) error = %v, want mention of HOME or %s", op.name, MuxTmux, err, tc.wantSub)
				}
			}
		})
	}

	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("expected zero files created in CWD, found %d entries", len(entries))
	}
}
