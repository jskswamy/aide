package e2e_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type guardJSONEntry struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Active      bool   `json:"active"`
	Description string `json:"description"`
}

type sandboxShowJSON struct {
	Context  string   `json:"context"`
	Disabled bool     `json:"disabled"`
	Backend  string   `json:"backend"`
	Guards   []string `json:"guards"`
	Writable []struct {
		Path   string `json:"path"`
		Origin string `json:"origin"`
	} `json:"writable"`
	Readable []struct {
		Path   string `json:"path"`
		Origin string `json:"origin"`
	} `json:"readable"`
	Denied []struct {
		Path   string `json:"path"`
		Origin string `json:"origin"`
	} `json:"denied"`
}

func sandboxShowData(t *testing.T, env *e2eEnv, dir string, extraArgs ...string) sandboxShowJSON {
	t.Helper()
	args := append([]string{"sandbox", "show", "--format", "json"}, extraArgs...)
	out, stderr, code := env.runAide(t, dir, args...)
	if code != 0 {
		t.Fatalf("sandbox show %v failed (%d): %s", extraArgs, code, stderr)
	}
	var show sandboxShowJSON
	if err := json.Unmarshal([]byte(out), &show); err != nil {
		t.Fatalf("unmarshal sandbox show JSON: %v\nraw=%s", err, out)
	}
	return show
}

func sandboxBackend(t *testing.T, env *e2eEnv, dir string) string {
	t.Helper()
	return sandboxShowData(t, env, dir).Backend
}

func assertPathDeniedInShow(t *testing.T, show sandboxShowJSON, want string) {
	t.Helper()
	for _, d := range show.Denied {
		if d.Path == want || strings.HasPrefix(want, strings.TrimSuffix(d.Path, "/")+"/") {
			return
		}
	}
	t.Errorf("sandbox show Denied missing %q (or ancestor); got %+v", want, show.Denied)
}

func assertPathWritableInShow(t *testing.T, show sandboxShowJSON, want string) {
	t.Helper()
	for _, w := range show.Writable {
		if w.Path == want {
			return
		}
	}
	t.Errorf("sandbox show Writable missing %q; got %+v", want, show.Writable)
}

func parseGuardsJSON(t *testing.T, raw string) []guardJSONEntry {
	t.Helper()
	var entries []guardJSONEntry
	if err := json.Unmarshal([]byte(raw), &entries); err != nil {
		t.Fatalf("unmarshal guards JSON: %v\nraw=%s", err, raw)
	}
	return entries
}

func findGuardEntry(entries []guardJSONEntry, name string) (guardJSONEntry, bool) {
	for _, e := range entries {
		if e.Name == name {
			return e, true
		}
	}
	return guardJSONEntry{}, false
}

// ============================================================================
// F17: aide-control always-guard
// ============================================================================

func TestTier1_F17_AideControlGuardIsAlwaysActiveAndReported(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	stdout, stderr, code := env.runAide(t, env.Root, "sandbox", "guards", "--format", "json")
	if code != 0 {
		t.Fatalf("aide sandbox guards failed (%d): %s", code, stderr)
	}
	entries := parseGuardsJSON(t, stdout)
	g, ok := findGuardEntry(entries, "aide-control")
	if !ok {
		t.Fatalf("aide-control missing from guards list: %+v", entries)
	}
	if g.Type != "always" || !g.Active {
		t.Errorf("aide-control guard = %+v, want type=always active=true", g)
	}

	showOut, showErr, showCode := env.runAide(t, env.Root, "sandbox", "show", "--format", "json")
	if showCode != 0 {
		t.Fatalf("aide sandbox show failed (%d): %s", showCode, showErr)
	}
	var show sandboxShowJSON
	if err := json.Unmarshal([]byte(showOut), &show); err != nil {
		t.Fatalf("unmarshal sandbox show: %v", err)
	}
	if !slices.Contains(show.Guards, "aide-control") {
		t.Errorf("sandbox show guards %v missing aide-control", show.Guards)
	}
}

func TestTier1_F17_AideControlCannotBeUnguardedViaCLIOrConfig(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox:\n  unguard:\n    - aide-control\n")

	_, stderr, code := env.runAide(t, env.Root, "sandbox", "unguard", "aide-control")
	if code == 0 {
		t.Errorf("aide sandbox unguard aide-control unexpectedly succeeded (stderr=%q)", stderr)
	}

	// Even when unguard: [aide-control] is configured in profile YAML, aide-control remains enforced or errors.
	guardOut, _, gcode := env.runAide(t, env.Root, "sandbox", "guards", "--format", "json")
	if gcode == 0 {
		g, ok := findGuardEntry(parseGuardsJSON(t, guardOut), "aide-control")
		if !ok || !g.Active {
			t.Errorf("aide-control must stay active despite sandbox.unguard config; got %+v (ok=%v)", g, ok)
		}
	}
}

func TestTier1_F17_SandboxBlocksReadWriteOnStateAndSecretsDirs(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	if err := os.MkdirAll(env.stateDir(), 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	keyPath := filepath.Join(env.stateDir(), "ui-bridge.key")
	if err := os.WriteFile(keyPath, []byte("bridge-probe-key"), 0o600); err != nil {
		t.Fatalf("write keyPath: %v", err)
	}
	secDir := filepath.Join(env.configDir(), "secrets")
	if err := os.MkdirAll(secDir, 0o700); err != nil {
		t.Fatalf("mkdir secDir: %v", err)
	}
	secPath := filepath.Join(secDir, "work.enc.yaml")
	if err := os.WriteFile(secPath, []byte("secret: test"), 0o600); err != nil {
		t.Fatalf("write secPath: %v", err)
	}

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeReadPaths:  []string{keyPath, secPath},
		ProbeWritePaths: []string{keyPath, secPath},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe launch failed (%d): stdout=%q stderr=%q", code, stdout, stderr)
	}
	for _, want := range []string{
		"READ_ERR:" + keyPath,
		"READ_ERR:" + secPath,
		"WRITE_ERR:" + keyPath,
		"WRITE_ERR:" + secPath,
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("sandbox failed to block %q; stdout:\n%s", want, stdout)
		}
	}
}

func TestTier1_F17_SandboxBlocksWriteOnDataAndConfigDirs(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	if err := os.MkdirAll(env.dataDir(), 0o700); err != nil {
		t.Fatalf("mkdir dataDir: %v", err)
	}
	dataProbe := filepath.Join(env.dataDir(), "approval-tamper")
	cfgProbe := filepath.Join(env.configDir(), "config.yaml")

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeWritePaths: []string{dataProbe, cfgProbe},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe launch failed (%d): stderr=%q", code, stderr)
	}
	for _, want := range []string{"WRITE_ERR:" + dataProbe, "WRITE_ERR:" + cfgProbe} {
		if !strings.Contains(stdout, want) {
			t.Errorf("sandbox failed to block %q; stdout:\n%s", want, stdout)
		}
	}

	// Also verify sandbox show never lists ~/.local/share/aide or $XDG_DATA_HOME/aide in Writable.
	showOut, _, _ := env.runAide(t, proj, "sandbox", "show", "--format", "json")
	var show sandboxShowJSON
	if err := json.Unmarshal([]byte(showOut), &show); err == nil {
		for _, w := range show.Writable {
			if strings.Contains(w.Path, ".local/share/aide") || w.Path == env.dataDir() {
				t.Errorf("aide data dir %q must not be writable (origin=%q)", w.Path, w.Origin)
			}
		}
	}
}

func TestTier1_F17_SandboxBlocksWriteOnProjectAndMainWorktreeAideYAML(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	mainRepo := env.initGitRepo(t, filepath.Join(env.Root, "main"))
	wtRepo := env.addGitWorktree(t, mainRepo, filepath.Join(env.Root, "wt"), "feat-e2e")
	mainAide := env.writeProjectConfig(t, mainRepo, "capabilities: []\n")
	wtAide := env.writeProjectConfig(t, wtRepo, "capabilities: []\n")
	env.trustProject(t, mainRepo, mainAide)
	env.trustProject(t, wtRepo, wtAide)

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeWritePaths: []string{wtAide, mainAide},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	testOut, testErr, tcode := env.runAide(t, wtRepo, "sandbox", "test")
	if tcode != 0 {
		t.Fatalf("aide sandbox test failed (%d): %s", tcode, testErr)
	}
	if !strings.Contains(testOut, ".aide.yaml") {
		t.Errorf("sandbox test profile missing .aide.yaml protection:\n%s", testOut)
	}

	backend := sandboxBackend(t, env, wtRepo)
	stdout, stderr, code := env.runAide(t, wtRepo, "--agent", "claude")
	if code != 0 {
		t.Fatalf("worktree probe launch failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "WRITE_ERR:"+mainAide) {
		t.Errorf("sandbox failed to block main worktree .aide.yaml (%q); stdout:\n%s", mainAide, stdout)
	}
	if backend != "landlock" {
		if !strings.Contains(stdout, "WRITE_ERR:"+wtAide) {
			t.Errorf("sandbox failed to block worktree .aide.yaml (%q); stdout:\n%s", wtAide, stdout)
		}
	} else {
		// Under Landlock, .aide.yaml inside writable wtRepo is protected by SHA-256 trust verification.
		_, _, tamperCode := env.runAide(t, wtRepo, "--agent", "claude")
		if tamperCode == 0 {
			t.Errorf("tampered wtRepo .aide.yaml was not rejected by trust verification")
		}
	}
}

// ============================================================================
// F18: multiplexer default guard & /run narrowing
// ============================================================================

func TestTier1_F18_MultiplexerGuardActiveByDefault(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	stdout, stderr, code := env.runAide(t, env.Root, "sandbox", "guards", "--format", "json")
	if code != 0 {
		t.Fatalf("aide sandbox guards failed (%d): %s", code, stderr)
	}
	g, ok := findGuardEntry(parseGuardsJSON(t, stdout), "multiplexer")
	if !ok {
		t.Fatalf("multiplexer missing from guards JSON: %s", stdout)
	}
	if g.Type != "default" || !g.Active {
		t.Errorf("multiplexer guard = %+v, want type=default active=true", g)
	}
}

func TestTier1_F18_MultiplexerGuardBlocksRexAndHerdrSocketsAndState(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	_, herdrSock, rexSock := muxIsolationPaths(t, env)
	createUnixListener(t, herdrSock)
	createUnixListener(t, rexSock)

	rexState := filepath.Join(env.StateHome, "rex", "state.db")
	herdrState := filepath.Join(env.StateHome, "herdr", "state.db")
	_ = os.MkdirAll(filepath.Dir(rexState), 0o700)
	_ = os.MkdirAll(filepath.Dir(herdrState), 0o700)
	_ = os.WriteFile(rexState, []byte("rex"), 0o600)
	_ = os.WriteFile(herdrState, []byte("herdr"), 0o600)

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeSockets:    []string{rexSock, herdrSock},
		ProbeWritePaths: []string{rexState, herdrState},
		ProbeDeniedDirs: []string{filepath.Dir(rexState), filepath.Dir(herdrState)},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe launch failed (%d): stderr=%q", code, stderr)
	}
	wants := []string{
		"WRITE_ERR:" + rexState,
		"WRITE_ERR:" + herdrState,
		"DIR_ERR:" + filepath.Dir(rexState),
		"DIR_ERR:" + filepath.Dir(herdrState),
	}
	if show.Backend != "landlock" {
		wants = append(wants, "SOCK_ERR:"+rexSock, "SOCK_ERR:"+herdrSock)
	} else {
		assertPathDeniedInShow(t, show, rexSock)
		assertPathDeniedInShow(t, show, herdrSock)
	}
	for _, want := range wants {
		if !strings.Contains(stdout, want) {
			t.Errorf("multiplexer guard failed to block %q; stdout:\n%s", want, stdout)
		}
	}
}

func TestTier1_F18_MultiplexerGuardBlocksTmuxSocket(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	tmuxDir, _, _ := muxIsolationPaths(t, env)
	tmuxSubdir := filepath.Join(tmuxDir, fmt.Sprintf("tmux-%d", os.Getuid()))
	tmuxSock := filepath.Join(tmuxSubdir, "default")
	createUnixListener(t, tmuxSock)

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeSockets:    []string{tmuxSock},
		ProbeDeniedDirs: []string{tmuxSubdir},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe launch failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "DIR_ERR:"+tmuxSubdir) {
		t.Errorf("multiplexer guard failed to block tmux socket dir %q; stdout:\n%s", tmuxSubdir, stdout)
	}
	if show.Backend != "landlock" {
		if !strings.Contains(stdout, "SOCK_ERR:"+tmuxSock) {
			t.Errorf("multiplexer guard failed to block tmux socket %q; stdout:\n%s", tmuxSock, stdout)
		}
	} else {
		assertPathDeniedInShow(t, show, tmuxSock)
	}
}

func TestTier1_F18_MultiplexerGuardBlocksWezTermZellijKittyPaths(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	sockRoot := shortTempDir(t)
	wezSock := filepath.Join(sockRoot, "wezterm", "sock")
	zellijSock := filepath.Join(sockRoot, "zellij", "s.sock")
	kittySock := filepath.Join(sockRoot, "kitty", "k.sock")
	env.ExtraEnv["WEZTERM_UNIX_SOCKET"] = wezSock
	env.ExtraEnv["ZELLIJ_SOCKET_DIR"] = filepath.Dir(zellijSock)
	env.ExtraEnv["KITTY_LISTEN_ON"] = "unix:" + kittySock
	createUnixListener(t, wezSock)
	createUnixListener(t, zellijSock)
	createUnixListener(t, kittySock)

	env.installStub(t, stubSpec{
		Name:            "claude",
		ProbeSockets:    []string{wezSock, zellijSock, kittySock},
		ProbeDeniedDirs: []string{filepath.Dir(zellijSock)},
	})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))

	show := sandboxShowData(t, env, proj)
	stdout, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("probe launch failed (%d): stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "DIR_ERR:"+filepath.Dir(zellijSock)) {
		t.Errorf("multiplexer guard failed to block zellij socket dir; stdout:\n%s", stdout)
	}
	for _, s := range []string{wezSock, zellijSock, kittySock} {
		if show.Backend != "landlock" {
			if !strings.Contains(stdout, "SOCK_ERR:"+s) {
				t.Errorf("multiplexer guard failed to block %q; stdout:\n%s", s, stdout)
			}
		} else {
			assertPathDeniedInShow(t, show, s)
		}
	}
}

func TestTier1_F18_LinuxRunNarrowedNoBlanketRunMountOrGrant(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	showOut, stderr, code := env.runAide(t, env.Root, "sandbox", "show", "--format", "json")
	if code != 0 {
		t.Fatalf("sandbox show failed (%d): %s", code, stderr)
	}
	var show sandboxShowJSON
	if err := json.Unmarshal([]byte(showOut), &show); err != nil {
		t.Fatalf("unmarshal sandbox show: %v", err)
	}
	for _, w := range show.Writable {
		if w.Path == "/run" || strings.HasPrefix(w.Path, "/run/user") {
			t.Errorf("blanket /run writable path %q must be narrowed", w.Path)
		}
	}
	for _, r := range show.Readable {
		if r.Path == "/run" || strings.HasPrefix(r.Path, "/run/user") {
			t.Errorf("blanket /run readable path %q must be narrowed", r.Path)
		}
	}
}

func TestTier1_F18_MultiplexerGuardCanBeUnguardedAsDefaultGuard(t *testing.T) {
	t.Parallel()
	env := newE2EEnv(t)
	env.installStub(t, stubSpec{Name: "claude"})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\nsandbox:\n  unguard:\n    - multiplexer\n")

	stdout, stderr, code := env.runAide(t, env.Root, "sandbox", "guards", "--format", "json")
	if code != 0 {
		t.Fatalf("sandbox guards failed (%d): %s", code, stderr)
	}
	g, ok := findGuardEntry(parseGuardsJSON(t, stdout), "multiplexer")
	if !ok {
		t.Fatalf("multiplexer guard missing")
	}
	if g.Active {
		t.Errorf("multiplexer guard should be inactive when unguarded in profile")
	}
}

// ============================================================================
// F19: Mux env scrub & 6 opt-in capabilities
// ============================================================================

func setAllMuxEnvVars(env *e2eEnv) {
	env.ExtraEnv["REX_BLOCK"] = "block:rex-1"
	env.ExtraEnv["REX_SERVER"] = "unix:///tmp/rex-test.sock"
	env.ExtraEnv["HERDR_PANE_ID"] = "herdr-pane-1"
	env.ExtraEnv["HERDR_PANE"] = "herdr-pane-1"
	env.ExtraEnv["HERDR_SOCKET_PATH"] = "/tmp/herdr-test.sock"
	env.ExtraEnv["TMUX"] = "/tmp/tmux-1000/default,123,0"
	env.ExtraEnv["TMUX_PANE"] = "%3"
	env.ExtraEnv["WEZTERM_PANE"] = "7"
	env.ExtraEnv["WEZTERM_UNIX_SOCKET"] = "/tmp/wezterm-test.sock"
	env.ExtraEnv["ZELLIJ"] = "0"
	env.ExtraEnv["ZELLIJ_SESSION_NAME"] = "z-sess"
	env.ExtraEnv["ZELLIJ_PANE_ID"] = "terminal_1"
	env.ExtraEnv["KITTY_LISTEN_ON"] = "unix:/tmp/kitty-test"
	env.ExtraEnv["KITTY_WINDOW_ID"] = "11"
}

func TestTier1_F19_AllSixMuxEnvVarsScrubbedByDefault(t *testing.T) {
	t.Parallel()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	_, stderr, code := env.runAide(t, proj, "--agent", "claude")
	if code != 0 {
		t.Fatalf("launch failed (%d): %s", code, stderr)
	}
	log := parseStubLog(t, logFile)
	for _, k := range []string{
		"REX_BLOCK", "REX_SERVER",
		"HERDR_PANE_ID", "HERDR_PANE", "HERDR_SOCKET_PATH",
		"TMUX", "TMUX_PANE",
		"WEZTERM_PANE", "WEZTERM_UNIX_SOCKET",
		"ZELLIJ", "ZELLIJ_SESSION_NAME", "ZELLIJ_PANE_ID",
		"KITTY_LISTEN_ON", "KITTY_WINDOW_ID",
	} {
		if val, ok := log.Env[k]; ok {
			t.Errorf("multiplexer env var %s=%q leaked into default sandboxed child", k, val)
		}
	}
}

func assertMuxCapBehavior(t *testing.T, capName string, wantEnvKey, wantEnvVal, sockPath string) {
	t.Helper()
	requireLiveSandbox(t)
	env := newE2EEnv(t)
	setAllMuxEnvVars(env)
	if sockPath != "" {
		createUnixListener(t, sockPath)
		switch capName {
		case "rex":
			env.ExtraEnv["REX_SERVER"] = "unix://" + sockPath
		case "herdr":
			env.ExtraEnv["HERDR_SOCKET_PATH"] = sockPath
		case "tmux":
			env.ExtraEnv["TMUX_TMPDIR"] = filepath.Dir(filepath.Dir(sockPath))
			env.ExtraEnv["TMUX"] = sockPath + ",1,0"
		case "wezterm":
			env.ExtraEnv["WEZTERM_UNIX_SOCKET"] = sockPath
		case "zellij":
			env.ExtraEnv["ZELLIJ_SOCKET_DIR"] = filepath.Dir(sockPath)
		case "kitty":
			env.ExtraEnv["KITTY_LISTEN_ON"] = "unix:" + sockPath
		default:
		}
	}

	proj := env.initGitRepo(t, filepath.Join(env.Root, "repo"))
	logFile := filepath.Join(env.TmpDir, "claude.log")
	var probes []string
	if sockPath != "" {
		probes = []string{sockPath}
	}
	env.installStub(t, stubSpec{Name: "claude", LogFile: logFile, ProbeSockets: probes})
	env.writeGlobalConfig(t, "default_profile: default\nagents:\n  claude:\n    binary: claude\n")
	env.writeProfile(t, "default", "agent: claude\n")

	stdout, stderr, code := env.runAide(t, proj, "--with", capName, "--agent", "claude")
	if code != 0 {
		t.Fatalf("--with %s launch failed (%d): stderr=%q", capName, code, stderr)
	}
	log := parseStubLog(t, logFile)
	if log.Env[wantEnvKey] != wantEnvVal {
		t.Errorf("--with %s: child env %s = %q, want %q", capName, wantEnvKey, log.Env[wantEnvKey], wantEnvVal)
	}
	if sockPath != "" && !strings.Contains(stdout, "SOCK_OK:"+sockPath) {
		t.Errorf("--with %s should unlock socket %q; stdout:\n%s", capName, sockPath, stdout)
	}
	if !strings.Contains(strings.ToLower(stderr), capName) {
		t.Errorf("--with %s should emit composition warning on stderr; got:\n%s", capName, stderr)
	}
}

func TestTier1_F19_WithRexCapabilityUnlocksRexEnvAndWarns(t *testing.T) {
	t.Parallel()
	sockRoot := shortTempDir(t)
	assertMuxCapBehavior(t, "rex", "REX_BLOCK", "block:rex-1", filepath.Join(sockRoot, "r.sock"))
}

func TestTier1_F19_WithHerdrCapabilityUnlocksHerdrEnvAndWarns(t *testing.T) {
	t.Parallel()
	sockRoot := shortTempDir(t)
	assertMuxCapBehavior(t, "herdr", "HERDR_PANE_ID", "herdr-pane-1", filepath.Join(sockRoot, "h.sock"))
}

func TestTier1_F19_WithTmuxCapabilityUnlocksTmuxEnvAndWarns(t *testing.T) {
	t.Parallel()
	sockRoot := shortTempDir(t)
	tmuxSock := filepath.Join(sockRoot, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
	assertMuxCapBehavior(t, "tmux", "TMUX_PANE", "%3", tmuxSock)
}

func TestTier1_F19_WithWeztermAndZellijCapabilitiesUnlockRespectiveEnvsAndWarn(t *testing.T) {
	t.Parallel()
	sockRoot1 := shortTempDir(t)
	assertMuxCapBehavior(t, "wezterm", "WEZTERM_PANE", "7", filepath.Join(sockRoot1, "wezterm", "sock"))
	sockRoot2 := shortTempDir(t)
	assertMuxCapBehavior(t, "zellij", "ZELLIJ_PANE_ID", "terminal_1", filepath.Join(sockRoot2, "zellij", "z.sock"))
}

func TestTier1_F19_WithKittyCapabilityUnlocksKittyEnvAndWarns(t *testing.T) {
	t.Parallel()
	sockRoot := shortTempDir(t)
	assertMuxCapBehavior(t, "kitty", "KITTY_WINDOW_ID", "11", filepath.Join(sockRoot, "kitty", "k.sock"))
}
