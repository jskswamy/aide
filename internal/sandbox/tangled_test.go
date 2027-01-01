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
		goos string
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
			goos: "darwin",
		},
		{
			name: "relative XDG_STATE_HOME",
			env: map[string]string{
				"XDG_STATE_HOME": "rel/xdg-state",
			},
			goos: "darwin",
		},
		{
			name: "symlinks into ~/.ssh, ~/.config/gh, ~/.local/state/tangled",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": linkToGH,
				"TANGLED_STATE_DIR":  linkToSSH,
				"TANGLED_CACHE_DIR":  linkToTangledState,
				"TANGLED_CONFIG":     linkToTangledSecrets,
			},
			goos: "darwin",
		},
		{
			name: "TANGLED_CONFIG pointing to directory",
			env:  map[string]string{"TANGLED_CONFIG": validXDGState},
			goos: "darwin",
		},
		{
			name: "TANGLED_CONFIG pointing to /dev/null",
			env:  map[string]string{"TANGLED_CONFIG": "/dev/null"},
			goos: "darwin",
		},
		{
			name: "TANGLED_CONFIG pointing to ~/.aws/credentials",
			env:  map[string]string{"TANGLED_CONFIG": awsCreds},
			goos: "darwin",
		},
		{
			name: "TANGLED_CONFIG pointing to /etc/hosts",
			env:  map[string]string{"TANGLED_CONFIG": "/etc/hosts"},
			goos: "darwin",
		},
		{
			name: "system roots /etc and /tmp in state and cache dirs",
			env: map[string]string{
				"TANGLED_STATE_DIR": "/etc",
				"TANGLED_CACHE_DIR": "/tmp",
			},
			goos: "darwin",
		},
		{
			name: "seatbelt-unsafe quote on darwin",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": quoteDir,
				"TANGLED_STATE_DIR":  quoteDir,
				"TANGLED_CACHE_DIR":  quoteDir,
				"TANGLED_CONFIG":     quoteFile,
			},
			goos: "darwin",
		},
		{
			name: "seatbelt-unsafe parens on darwin",
			env: map[string]string{
				"TANGLED_CONFIG_DIR": parenDir,
				"TANGLED_STATE_DIR":  parenDir,
				"TANGLED_CACHE_DIR":  parenDir,
			},
			goos: "darwin",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(k string) string { return tc.env[k] }
			g := resolveTangledGrants(nil, home, getenv, tc.goos)
			if len(g.Readable) != 0 || len(g.Writable) != 0 {
				t.Errorf("expected empty grants for %s, got %+v", tc.name, g)
			}
		})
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
