package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestResolveTangledGrants_DefaultXDGSkipped(t *testing.T) {
	home := t.TempDir()
	defCfg := filepath.Join(home, ".config", "tangled")
	defState := filepath.Join(home, ".local", "state", "tangled")
	defCache := filepath.Join(home, ".cache", "tangled")
	for _, d := range []string{defCfg, defState, defCache} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	noEnv := func(string) string { return "" }
	g := resolveTangledGrants(nil, home, noEnv, "darwin")
	if len(g.Readable) != 0 || len(g.Writable) != 0 {
		t.Errorf("expected empty grants for default XDG dirs, got %+v", g)
	}

	// Explicit env vars pointing to the exact same default paths must also be skipped.
	defaultEnv := func(k string) string {
		switch k {
		case "TANGLED_CONFIG_DIR":
			return defCfg + string(filepath.Separator)
		case "TANGLED_STATE_DIR":
			return defState
		case "TANGLED_CACHE_DIR":
			return defCache
		}
		return ""
	}
	gExplicit := resolveTangledGrants(nil, home, defaultEnv, "darwin")
	if len(gExplicit.Readable) != 0 || len(gExplicit.Writable) != 0 {
		t.Errorf("expected empty grants when overrides match defaults, got %+v", gExplicit)
	}

	// Symlinked $HOME whose override points to the canonical default path must also skip.
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	linkHome := filepath.Join(base, "link-home")
	for _, rel := range []string{".config/tangled", ".local/state/tangled", ".cache/tangled"} {
		if err := os.MkdirAll(filepath.Join(realHome, filepath.FromSlash(rel)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}
	realEnv := func(k string) string {
		switch k {
		case "TANGLED_CONFIG_DIR":
			return filepath.Join(realHome, ".config", "tangled")
		case "TANGLED_STATE_DIR":
			return filepath.Join(realHome, ".local", "state", "tangled")
		case "TANGLED_CACHE_DIR":
			return filepath.Join(realHome, ".cache", "tangled")
		}
		return ""
	}
	gSymHome := resolveTangledGrants(nil, linkHome, realEnv, "darwin")
	if len(gSymHome.Readable) != 0 || len(gSymHome.Writable) != 0 {
		t.Errorf("expected empty grants for symlinked $HOME default match, got %+v", gSymHome)
	}
}

func TestResolveTangledGrants_CustomXDG(t *testing.T) {
	home := t.TempDir()
	xdgCfgRoot := filepath.Join(home, "xdg-cfg")
	xdgStateRoot := filepath.Join(home, "xdg-state")
	xdgCacheRoot := filepath.Join(home, "xdg-cache")

	cfgDir := filepath.Join(xdgCfgRoot, "tangled")
	stateDir := filepath.Join(xdgStateRoot, "tangled")
	cacheDir := filepath.Join(xdgCacheRoot, "tangled")
	for _, d := range []string{cfgDir, stateDir, cacheDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	env := func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME":
			return xdgCfgRoot
		case "XDG_STATE_HOME":
			return xdgStateRoot
		case "XDG_CACHE_HOME":
			return xdgCacheRoot
		}
		return ""
	}
	g := resolveTangledGrants(nil, home, env, "darwin")

	rCfg, _ := filepath.EvalSymlinks(cfgDir)
	rState, _ := filepath.EvalSymlinks(stateDir)
	rCache, _ := filepath.EvalSymlinks(cacheDir)

	if !slices.Contains(g.Readable, rCfg) {
		t.Errorf("Readable missing %q; got %v", rCfg, g.Readable)
	}
	if slices.Contains(g.Writable, rCfg) {
		t.Errorf("config dir %q must be Readable only, not Writable: %v", rCfg, g.Writable)
	}
	for _, w := range []string{rState, rCache} {
		if !slices.Contains(g.Writable, w) {
			t.Errorf("Writable missing %q; got %v", w, g.Writable)
		}
		if slices.Contains(g.Readable, w) {
			t.Errorf("state/cache dir %q must not be in Readable: %v", w, g.Readable)
		}
	}
}

func TestResolveTangledGrants_TangledDirAndConfigFileOverrides(t *testing.T) {
	home := t.TempDir()
	xdgCfg := filepath.Join(home, "xdg-cfg", "tangled")
	xdgState := filepath.Join(home, "xdg-state", "tangled")
	xdgCache := filepath.Join(home, "xdg-cache", "tangled")

	overrideCfgDir := filepath.Join(home, "override-cfg")
	overrideStateDir := filepath.Join(home, "override-state")
	overrideCacheDir := filepath.Join(home, "override-cache")
	overrideCfgFileDir := filepath.Join(home, "override-file-dir")
	for _, d := range []string{xdgCfg, xdgState, xdgCache, overrideCfgDir, overrideStateDir, overrideCacheDir, overrideCfgFileDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	overrideCfgFile := filepath.Join(overrideCfgFileDir, "tangled.toml")
	if err := os.WriteFile(overrideCfgFile, []byte("user = \"alice\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME":
			return filepath.Dir(xdgCfg)
		case "XDG_STATE_HOME":
			return filepath.Dir(xdgState)
		case "XDG_CACHE_HOME":
			return filepath.Dir(xdgCache)
		case "TANGLED_CONFIG_DIR":
			return overrideCfgDir
		case "TANGLED_CONFIG":
			return overrideCfgFile
		case "TANGLED_STATE_DIR":
			return overrideStateDir
		case "TANGLED_CACHE_DIR":
			return overrideCacheDir
		}
		return ""
	}
	g := resolveTangledGrants(nil, home, env, "darwin")

	rCfgDir, _ := filepath.EvalSymlinks(overrideCfgDir)
	rCfgFile, _ := filepath.EvalSymlinks(overrideCfgFile)
	rState, _ := filepath.EvalSymlinks(overrideStateDir)
	rCache, _ := filepath.EvalSymlinks(overrideCacheDir)

	if !slices.Contains(g.Readable, rCfgDir) {
		t.Errorf("Readable missing TANGLED_CONFIG_DIR %q; got %v", rCfgDir, g.Readable)
	}
	if !slices.Contains(g.Readable, rCfgFile) {
		t.Errorf("Readable missing TANGLED_CONFIG %q; got %v", rCfgFile, g.Readable)
	}
	if slices.Contains(g.Writable, rCfgDir) || slices.Contains(g.Writable, rCfgFile) {
		t.Errorf("TANGLED_CONFIG_DIR/TANGLED_CONFIG must not be Writable: %v", g.Writable)
	}
	for _, w := range []string{rState, rCache} {
		if !slices.Contains(g.Writable, w) {
			t.Errorf("Writable missing %q; got %v", w, g.Writable)
		}
	}

	// XDG dirs must NOT be granted when TANGLED_*_DIR overrides are set.
	for _, suppressed := range []string{xdgCfg, xdgState, xdgCache} {
		rSup, _ := filepath.EvalSymlinks(suppressed)
		if slices.Contains(g.Readable, rSup) || slices.Contains(g.Writable, rSup) {
			t.Errorf("XDG dir %q must be shadowed by TANGLED_*_DIR override; got %+v", rSup, g)
		}
	}
}

func TestResolveTangledGrants_SafetyRejections(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	ghDir := filepath.Join(home, ".config", "gh")
	awsDir := filepath.Join(home, ".aws")
	tangledStateDefault := filepath.Join(home, ".local", "state", "tangled")
	validXDGState := filepath.Join(home, "valid-xdg-state")
	for _, d := range []string{
		sshDir,
		ghDir,
		awsDir,
		tangledStateDefault,
		filepath.Join(validXDGState, "tangled"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	sshKey := filepath.Join(sshDir, "id_ed25519")
	awsCreds := filepath.Join(awsDir, "credentials")
	tangledSecrets := filepath.Join(tangledStateDefault, "secrets.json")
	for _, f := range []string{sshKey, awsCreds, tangledSecrets} {
		if err := os.WriteFile(f, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	linkToSSH := filepath.Join(home, "link-ssh")
	linkToGH := filepath.Join(home, "link-gh")
	linkToTangledState := filepath.Join(home, "link-tangled-state")
	linkToTangledSecrets := filepath.Join(home, "link-tangled-secrets")
	for _, pair := range [][2]string{
		{sshDir, linkToSSH},
		{ghDir, linkToGH},
		{tangledStateDefault, linkToTangledState},
		{tangledSecrets, linkToTangledSecrets},
	} {
		if err := os.Symlink(pair[0], pair[1]); err != nil {
			t.Fatal(err)
		}
	}

	quoteDir := filepath.Join(home, `tangled"inject`)
	parenDir := filepath.Join(home, `tangled(inject)`)
	for _, d := range []string{quoteDir, parenDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	quoteFile := filepath.Join(quoteDir, "config.toml")
	if err := os.WriteFile(quoteFile, []byte("k = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		env  map[string]string
	}{
		{
			name: "relative TANGLED_*_DIR and TANGLED_CONFIG",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": "rel/cfg",
				"TANGLED_STATE_DIR":  "rel/state",
				"TANGLED_CACHE_DIR":  "rel/cache",
				"TANGLED_CONFIG":     "rel/config.toml",
				// Even with valid XDG_STATE_HOME, relative TANGLED_STATE_DIR must not fall back.
				"XDG_STATE_HOME": validXDGState,
			},
		},
		{
			name: "relative XDG_STATE_HOME",
			env: map[string]string{
				"XDG_STATE_HOME": "rel/xdg-state",
			},
		},
		{
			name: "symlinks into ~/.ssh, ~/.config/gh, ~/.local/state/tangled",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": linkToGH,
				"TANGLED_STATE_DIR":  linkToSSH,
				"TANGLED_CACHE_DIR":  linkToTangledState,
				"TANGLED_CONFIG":     linkToTangledSecrets,
			},
		},
		{
			name: "TANGLED_CONFIG pointing to directory",
			env:  map[string]string{"TANGLED_CONFIG": validXDGState},
		},
		{
			name: "TANGLED_CONFIG pointing to /dev/null",
			env:  map[string]string{"TANGLED_CONFIG": "/dev/null"},
		},
		{
			name: "TANGLED_CONFIG pointing to ~/.aws/credentials",
			env:  map[string]string{"TANGLED_CONFIG": awsCreds},
		},
		{
			name: "TANGLED_CONFIG pointing to /etc/hosts",
			env:  map[string]string{"TANGLED_CONFIG": "/etc/hosts"},
		},
		{
			name: "system roots /etc and /tmp in state and cache dirs",
			env: map[string]string{
				"TANGLED_STATE_DIR": "/etc",
				"TANGLED_CACHE_DIR": "/tmp",
			},
		},
		{
			name: "seatbelt-unsafe quote on darwin",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": quoteDir,
				"TANGLED_STATE_DIR":  quoteDir,
				"TANGLED_CACHE_DIR":  quoteDir,
				"TANGLED_CONFIG":     quoteFile,
			},
		},
		{
			name: "seatbelt-unsafe parens on darwin",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": parenDir,
				"TANGLED_STATE_DIR":  parenDir,
				"TANGLED_CACHE_DIR":  parenDir,
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			g := resolveTangledGrants(nil, home, getenv, "darwin")
			if len(g.Readable) != 0 || len(g.Writable) != 0 {
				t.Errorf("expected empty grants for %s, got %+v", tc.name, g)
			}
		})
	}
}

func TestResolveTangledGrants_Linux(t *testing.T) {
	home := t.TempDir()
	xdgCfg := filepath.Join(home, "xdg-cfg", "tangled")
	xdgState := filepath.Join(home, "xdg-state", "tangled")
	xdgCache := filepath.Join(home, "xdg-cache", "tangled")
	parenDir := filepath.Join(home, "dir(linux)")
	globStarDir := filepath.Join(home, "**")
	neverAllowDir := filepath.Join(home, "work", "blocked")
	for _, d := range []string{xdgCfg, xdgState, xdgCache, parenDir, globStarDir, neverAllowDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cfgFile := filepath.Join(parenDir, "tangled.toml")
	if err := os.WriteFile(cfgFile, []byte("k = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Valid custom XDG + paren path (allowed on Linux since Seatbelt quoting is darwin-only).
	env := map[string]string{
		"XDG_CONFIG_HOME": filepath.Dir(xdgCfg),
		"XDG_STATE_HOME":  filepath.Dir(xdgState),
		"XDG_CACHE_HOME":  filepath.Dir(xdgCache),
		"TANGLED_CONFIG":  cfgFile,
	}
	g := resolveTangledGrants(nil, home, func(k string) string { return env[k] }, "linux")
	for _, want := range []string{xdgCfg, cfgFile} {
		resolved, _ := filepath.EvalSymlinks(want)
		if !slices.Contains(g.Readable, resolved) {
			t.Errorf("linux Readable missing %q; got %v", resolved, g.Readable)
		}
	}
	for _, want := range []string{xdgState, xdgCache} {
		resolved, _ := filepath.EvalSymlinks(want)
		if !slices.Contains(g.Writable, resolved) {
			t.Errorf("linux Writable missing %q; got %v", resolved, g.Writable)
		}
	}

	// Safety rejections on Linux: glob metacharacters, never_allow, arbitrary host dir.
	cfg := &config.Config{NeverAllow: []string{"~/work/blocked"}}
	for _, bad := range []map[string]string{
		{"TANGLED_CONFIG_DIR": globStarDir, "TANGLED_STATE_DIR": globStarDir},
		{"TANGLED_STATE_DIR": filepath.Join(home, "work")},
		{"TANGLED_CONFIG_DIR": "/var/log"},
	} {
		gBad := resolveTangledGrants(cfg, home, func(k string) string { return bad[k] }, "linux")
		if len(gBad.Readable) != 0 || len(gBad.Writable) != 0 {
			t.Errorf("linux expected empty grants for %v, got %+v", bad, gBad)
		}
	}
}

func TestResolveTangledGrants_HardenedSafetyRegressions(t *testing.T) {
	home := t.TempDir()
	projectRoot := filepath.Join(home, "src", "repo")
	glabDir := filepath.Join(home, ".config", "glab-cli")
	cargoDir := filepath.Join(home, ".cargo")
	aideStateDir := filepath.Join(home, ".local", "state", "aide")
	aideShareDir := filepath.Join(home, ".local", "share", "aide")
	customGuardDir := filepath.Join(home, "corp-secrets")
	for _, d := range []string{projectRoot, glabDir, cargoDir, aideStateDir, aideShareDir, customGuardDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	envFile := filepath.Join(projectRoot, ".env")
	envLocal := filepath.Join(projectRoot, ".env.local")
	envrc := filepath.Join(projectRoot, ".envrc")
	pypirc := filepath.Join(home, ".pypirc")
	cargoCreds := filepath.Join(cargoDir, "credentials.toml")
	npmrc := filepath.Join(home, ".npmrc")
	vaultToken := filepath.Join(home, ".vault-token")
	customSecret := filepath.Join(customGuardDir, "tangled.toml")
	for _, f := range []string{envFile, envLocal, envrc, pypirc, cargoCreds, npmrc, vaultToken, customSecret} {
		if err := os.WriteFile(f, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkToEnv := filepath.Join(home, "tangled-alias.toml")
	if err := os.Symlink(envFile, linkToEnv); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		CustomGuards: map[string]config.CustomGuard{
			"corp": {Paths: []string{"~/corp-secrets/**"}},
		},
	}

	cases := []struct {
		name string
		env  map[string]string
	}{
		{name: "TANGLED_CONFIG=.env", env: map[string]string{"TANGLED_CONFIG": envFile}},
		{name: "TANGLED_CONFIG=.env.local", env: map[string]string{"TANGLED_CONFIG": envLocal}},
		{name: "TANGLED_CONFIG=.envrc", env: map[string]string{"TANGLED_CONFIG": envrc}},
		{name: "TANGLED_CONFIG=symlink->.env", env: map[string]string{"TANGLED_CONFIG": linkToEnv}},
		{name: "TANGLED_CONFIG=~/.pypirc", env: map[string]string{"TANGLED_CONFIG": pypirc}},
		{name: "TANGLED_CONFIG=~/.cargo/credentials.toml", env: map[string]string{"TANGLED_CONFIG": cargoCreds}},
		{name: "TANGLED_CONFIG=~/.npmrc", env: map[string]string{"TANGLED_CONFIG": npmrc}},
		{name: "TANGLED_CONFIG=~/.vault-token", env: map[string]string{"TANGLED_CONFIG": vaultToken}},
		{name: "TANGLED_STATE_DIR=~/.config/glab-cli", env: map[string]string{"TANGLED_STATE_DIR": glabDir}},
		{name: "TANGLED_STATE_DIR=$HOME/.local/share", env: map[string]string{"TANGLED_STATE_DIR": filepath.Join(home, ".local", "share")}},
		{name: "TANGLED_STATE_DIR=$HOME/.local/state", env: map[string]string{"TANGLED_STATE_DIR": filepath.Join(home, ".local", "state")}},
		{name: "TANGLED_CONFIG=custom_guard_file", env: map[string]string{"TANGLED_CONFIG": customSecret}},
		{name: "TANGLED_STATE_DIR=custom_guard_dir", env: map[string]string{"TANGLED_STATE_DIR": customGuardDir}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			g := resolveTangledGrants(cfg, home, getenv, "darwin")
			if len(g.Readable) != 0 || len(g.Writable) != 0 {
				t.Errorf("expected empty grants for %s, got %+v", tc.name, g)
			}
		})
	}

	// Non-$HOME host files outside writableRoots and /nix/store must be rejected.
	for _, hostFile := range []string{"/usr/bin/true", "/var/log/system.log", "/System/Library/CoreServices/SystemVersion.plist"} {
		if info, err := os.Stat(hostFile); err == nil && info.Mode().IsRegular() {
			g := resolveTangledGrants(cfg, home, func(k string) string {
				if k == "TANGLED_CONFIG" {
					return hostFile
				}
				return ""
			}, "darwin")
			if len(g.Readable) != 0 || len(g.Writable) != 0 {
				t.Errorf("expected empty grants for host file %q, got %+v", hostFile, g)
			}
		}
	}
}

func TestAddDynamicPathsWithEnv_TangledInheritsViaExtendsAndProfileEnv(t *testing.T) {
	home := t.TempDir()
	hostState := filepath.Join(home, "host-tangled-state")
	profileState := filepath.Join(home, "profile-tangled-state")
	profileCache := filepath.Join(home, "profile-tangled-cache")
	profileCfgDir := filepath.Join(home, "profile-tangled-cfg")
	for _, d := range []string{hostState, profileState, profileCache, profileCfgDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	profileCfgFile := filepath.Join(profileCfgDir, "tangled.toml")
	if err := os.WriteFile(profileCfgFile, []byte("user = \"alice\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HOME", home)
	t.Setenv("TANGLED_STATE_DIR", hostState)
	t.Setenv("TANGLED_CACHE_DIR", "")
	t.Setenv("TANGLED_CONFIG_DIR", "")
	t.Setenv("TANGLED_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")

	profileEnv := func(k string) string {
		switch k {
		case "TANGLED_STATE_DIR":
			return profileState
		case "TANGLED_CACHE_DIR":
			return profileCache
		case "TANGLED_CONFIG":
			return profileCfgFile
		}
		return ""
	}

	cfg := &config.Config{
		Capabilities: map[string]config.CapabilityDef{
			"my-tangled": {
				Extends: "tangled",
			},
		},
		NeverAllowEnv: []string{"TANGLED_PASSWORD"},
	}

	_, overrides, _, err := ResolveCapabilitiesWithVariants(
		[]string{"my-tangled"},
		cfg,
		VariantSelectionOptions{EnvLookup: profileEnv},
	)
	if err != nil {
		t.Fatalf("ResolveCapabilitiesWithVariants: %v", err)
	}

	rHostState, _ := filepath.EvalSymlinks(hostState)
	rProfileState, _ := filepath.EvalSymlinks(profileState)
	rProfileCache, _ := filepath.EvalSymlinks(profileCache)
	rProfileCfgFile, _ := filepath.EvalSymlinks(profileCfgFile)

	if slices.Contains(overrides.WritableExtra, rHostState) {
		t.Errorf("host TANGLED_STATE_DIR %q leaked into WritableExtra: %v", rHostState, overrides.WritableExtra)
	}
	if !slices.Contains(overrides.WritableExtra, rProfileState) {
		t.Errorf("profile TANGLED_STATE_DIR %q missing from WritableExtra: %v", rProfileState, overrides.WritableExtra)
	}
	if !slices.Contains(overrides.WritableExtra, rProfileCache) {
		t.Errorf("profile TANGLED_CACHE_DIR %q missing from WritableExtra: %v", rProfileCache, overrides.WritableExtra)
	}
	if !slices.Contains(overrides.ReadableExtra, rProfileCfgFile) {
		t.Errorf("profile TANGLED_CONFIG %q missing from ReadableExtra: %v", rProfileCfgFile, overrides.ReadableExtra)
	}

	// FilterEnv with CleanEnv: true preserves XDG_STATE_HOME, XDG_CACHE_HOME, and TANGLED_USER
	// while stripping TANGLED_PASSWORD when listed in never_allow_env.
	env := []string{
		"PATH=/usr/bin",
		"XDG_STATE_HOME=" + filepath.Join(home, "xdg-state"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "xdg-cache"),
		"TANGLED_USER=alice",
		"TANGLED_PASSWORD=super-secret",
		"UNRELATED_SECRET=drop-me",
	}
	filtered := FilterEnv(env, Policy{
		CleanEnv: true,
		EnvAllow: overrides.EnvAllow,
		EnvDeny:  cfg.NeverAllowEnv,
	})
	gotEnv := map[string]string{}
	for _, entry := range filtered {
		k, v, _ := strings.Cut(entry, "=")
		gotEnv[k] = v
	}
	for _, keep := range []string{"XDG_STATE_HOME", "XDG_CACHE_HOME", "TANGLED_USER"} {
		if gotEnv[keep] == "" {
			t.Errorf("expected %s to survive FilterEnv, got %v", keep, filtered)
		}
	}
	for _, drop := range []string{"TANGLED_PASSWORD", "UNRELATED_SECRET"} {
		if _, ok := gotEnv[drop]; ok {
			t.Errorf("expected %s to be stripped by FilterEnv, got %v", drop, filtered)
		}
	}
}
