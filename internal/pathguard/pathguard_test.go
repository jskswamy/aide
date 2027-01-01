package pathguard

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	"github.com/jskswamy/aide/pkg/seatbelt/modules"
)

func noEnv(string) string { return "" }

func TestSafeSeatbeltPath(t *testing.T) {
	valid := []string{
		"/Users/alice/.local/state/terminal-browser-58a67c5b",
		"/run/user/1000/terminal-browser-dev-abcdef01",
		"/tmp/my dir/sub-1",
	}
	for _, p := range valid {
		if !SafeSeatbeltPath(p) {
			t.Errorf("SafeSeatbeltPath(%q) = false, want true", p)
		}
	}

	invalid := []string{
		"",
		`/Users/alice/foo"bar`,
		`/Users/alice/foo\bar`,
		`/Users/alice/foo(bar)`,
		"/Users/alice/foo\nbar",
		"/Users/alice/foo\rbar",
		"/Users/alice/foo\x00bar",
		"/Users/alice/foo\x1fbar",
		"/Users/alice/foo\x7fbar",
	}
	for _, p := range invalid {
		if SafeSeatbeltPath(p) {
			t.Errorf("SafeSeatbeltPath(%q) = true, want false", p)
		}
	}
}

func TestChecker_GrantDir(t *testing.T) {
	home := t.TempDir()
	c := NewChecker(nil, home, noEnv)

	okDir := filepath.Join(home, ".local", "state", "terminal-browser-58a67c5b")
	if err := os.MkdirAll(okDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantDir(okDir, true); len(got) == 0 {
		t.Errorf("GrantDir(%q, true) = nil, want non-empty", okDir)
	}

	// Regular file must be rejected by GrantDir.
	regFile := filepath.Join(home, ".local", "state", "not-a-dir")
	if err := os.WriteFile(regFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantDir(regFile, true); len(got) != 0 {
		t.Errorf("GrantDir(file) = %v, want nil", got)
	}

	// $HOME itself must be rejected.
	if got := c.GrantDir(home, true); len(got) != 0 {
		t.Errorf("GrantDir(home) = %v, want nil", got)
	}

	// Sensitive dir (~/.ssh) must be rejected.
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantDir(sshDir, true); len(got) != 0 {
		t.Errorf("GrantDir(~/.ssh) = %v, want nil", got)
	}

	// Symlink into ~/.ssh must be rejected.
	evilLink := filepath.Join(home, ".local", "state", "evil-link")
	if err := os.Symlink(sshDir, evilLink); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantDir(evilLink, true); len(got) != 0 {
		t.Errorf("GrantDir(symlink -> ~/.ssh) = %v, want nil", got)
	}

	// System root (/etc) must be rejected when requireWritableRoot is true.
	if got := c.GrantDir("/etc", true); len(got) != 0 {
		t.Errorf("GrantDir(/etc, true) = %v, want nil", got)
	}

	// Writable root itself (os.TempDir()) must be rejected (strict containment).
	if got := c.GrantDir(os.TempDir(), true); len(got) != 0 {
		t.Errorf("GrantDir(os.TempDir(), true) = %v, want nil", got)
	}

	// Subdirectory of os.TempDir() is allowed when not a system root.
	tmpSub := filepath.Join(t.TempDir(), "tb-interop")
	if err := os.MkdirAll(tmpSub, 0o755); err != nil {
		t.Fatal(err)
	}
	// On macOS t.TempDir() is under /var/folders/...; on Linux /tmp is excluded
	// by systemRoots. Only assert non-empty when tmpSub is outside /tmp.
	if resolved, err := filepath.EvalSymlinks(tmpSub); err == nil {
		if filepath.Dir(resolved) != "/tmp" && filepath.Dir(resolved) != "/private/tmp" {
			if c.allowedWritableRoot(resolved) {
				if got := c.GrantDir(tmpSub, true); len(got) == 0 {
					t.Errorf("GrantDir(%q, true) = nil, want non-empty", tmpSub)
				}
			}
		}
	}
}

func TestChecker_GrantFile(t *testing.T) {
	home := t.TempDir()
	c := NewChecker(nil, home, noEnv)

	// Regular file under $HOME is granted.
	cfgDir := filepath.Join(home, "custom-tangled")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(cfgDir, "config.toml")
	if err := os.WriteFile(regFile, []byte("key = \"val\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolvedReg, err := filepath.EvalSymlinks(regFile)
	if err != nil {
		t.Fatal(err)
	}
	got := c.GrantFile(regFile)
	if len(got) == 0 || got[0] != resolvedReg {
		t.Errorf("GrantFile(%q) = %v, want [%q ...]", regFile, got, resolvedReg)
	}

	// Symlink to regular file under $HOME is granted with both resolved and clean when distinct.
	linkFile := filepath.Join(home, "tangled-link.toml")
	if err := os.Symlink(regFile, linkFile); err != nil {
		t.Fatal(err)
	}
	cleanLink := filepath.Clean(linkFile)
	gotLink := c.GrantFile(linkFile)
	if len(gotLink) != 2 || gotLink[0] != resolvedReg || gotLink[1] != cleanLink {
		t.Errorf("GrantFile(symlink) = %v, want [%q %q]", gotLink, resolvedReg, cleanLink)
	}

	// Directory must be rejected.
	if got := c.GrantFile(cfgDir); len(got) != 0 {
		t.Errorf("GrantFile(dir) = %v, want nil", got)
	}

	// Non-existent file must be rejected.
	if got := c.GrantFile(filepath.Join(cfgDir, "missing.toml")); len(got) != 0 {
		t.Errorf("GrantFile(non-existent) = %v, want nil", got)
	}

	// Relative path must be rejected.
	if got := c.GrantFile("custom-tangled/config.toml"); len(got) != 0 {
		t.Errorf("GrantFile(relative) = %v, want nil", got)
	}

	// /dev/null (character device) must be rejected.
	if got := c.GrantFile("/dev/null"); len(got) != 0 {
		t.Errorf("GrantFile(/dev/null) = %v, want nil", got)
	}

	// Files inside protected dirs (~/.ssh, ~/.local/state/tangled) must be rejected.
	sshKey := filepath.Join(home, ".ssh", "id_ed25519")
	if err := os.MkdirAll(filepath.Dir(sshKey), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sshKey, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantFile(sshKey); len(got) != 0 {
		t.Errorf("GrantFile(~/.ssh/id_ed25519) = %v, want nil", got)
	}

	tangledSecrets := filepath.Join(home, ".local", "state", "tangled", "secrets.json")
	if err := os.MkdirAll(filepath.Dir(tangledSecrets), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tangledSecrets, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.GrantFile(tangledSecrets); len(got) != 0 {
		t.Errorf("GrantFile(~/.local/state/tangled/secrets.json) = %v, want nil", got)
	}

	// System-root file (/etc/hosts) must be rejected.
	if _, err := os.Stat("/etc/hosts"); err == nil {
		if got := c.GrantFile("/etc/hosts"); len(got) != 0 {
			t.Errorf("GrantFile(/etc/hosts) = %v, want nil", got)
		}
	}
}

func TestChecker_HardenedProtectedDirsAndGrantFile(t *testing.T) {
	home := t.TempDir()
	xdgCfg := filepath.Join(home, "xdg-cfg")
	xdgState := filepath.Join(home, "xdg-state")
	xdgData := filepath.Join(home, "xdg-data")
	customGuardDir := filepath.Join(home, "corp-secrets")
	customGuardGlobDir := filepath.Join(home, "glob-secrets")
	customGuardOverrideDir := filepath.Join(home, "env-guarded")
	projectRoot := filepath.Join(home, "src", "app")

	for _, d := range []string{
		xdgCfg, xdgState, xdgData,
		customGuardDir, customGuardGlobDir, customGuardOverrideDir,
		projectRoot,
		filepath.Join(home, ".local", "state", "aide"),
		filepath.Join(home, ".local", "share", "aide"),
		filepath.Join(home, ".local", "run", "aide"),
		filepath.Join(home, ".config", "aide"),
		filepath.Join(home, ".config", "doctl"),
		filepath.Join(home, ".oci"),
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	// Create all dev-credentials files/dirs and capability credential files.
	for _, rel := range append(guards.DevCredentialRelPaths(), modules.AllCapabilityCredentialRelPaths()...) {
		target := filepath.Join(home, filepath.FromSlash(rel))
		if rel == ".config/gh" || rel == ".config/glab-cli" || rel == ".local/state/tangled" || rel == ".config/doctl" || rel == ".oci" {
			if err := os.MkdirAll(target, 0o700); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte("secret"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	customSecret := filepath.Join(customGuardDir, "api.key")
	customGlobSecret := filepath.Join(customGuardGlobDir, "prod.pem")
	customGlobOther := filepath.Join(customGuardGlobDir, "public.toml")
	customOverrideSecret := filepath.Join(customGuardOverrideDir, "token.txt")
	okConfig := filepath.Join(home, "safe-config.toml")
	for _, f := range []string{customSecret, customGlobSecret, customGlobOther, customOverrideSecret, okConfig} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Project .env variants and symlinks to/from .env.
	envFile := filepath.Join(projectRoot, ".env")
	envLocal := filepath.Join(projectRoot, ".env.local")
	envUpper := filepath.Join(projectRoot, ".ENV")
	envrc := filepath.Join(projectRoot, ".envrc")
	for _, f := range []string{envFile, envLocal, envUpper, envrc} {
		if err := os.WriteFile(f, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	linkToEnv := filepath.Join(home, "tangled.toml")
	if err := os.Symlink(envFile, linkToEnv); err != nil {
		t.Fatal(err)
	}
	envLinkToSafe := filepath.Join(projectRoot, ".env.prod")
	if err := os.Symlink(okConfig, envLinkToSafe); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		CustomGuards: map[string]config.CustomGuard{
			"corp": {
				Paths: []string{"~/corp-secrets/**"},
			},
			"glob": {
				Paths: []string{"~/glob-secrets/*.pem"},
			},
			"overridden": {
				Paths:       []string{"~/unused-default"},
				EnvOverride: "CORP_GUARD_DIR",
			},
		},
	}
	getenv := func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME":
			return xdgCfg
		case "XDG_STATE_HOME":
			return xdgState
		case "XDG_DATA_HOME":
			return xdgData
		case "CORP_GUARD_DIR":
			return customGuardOverrideDir
		}
		return ""
	}
	c := NewChecker(cfg, home, getenv)

	// 1. All dev-credentials and capability credentials must be rejected.
	for _, rel := range append(guards.DevCredentialRelPaths(), modules.AllCapabilityCredentialRelPaths()...) {
		target := filepath.Join(home, filepath.FromSlash(rel))
		if got := c.GrantDir(target, true); len(got) != 0 {
			t.Errorf("GrantDir(%q) = %v, want nil", rel, got)
		}
		if got := c.GrantFile(target); len(got) != 0 {
			t.Errorf("GrantFile(%q) = %v, want nil", rel, got)
		}
	}
	// Parent dir of a protected credential file (e.g. ~/.cargo) must also be rejected.
	if got := c.GrantDir(filepath.Join(home, ".cargo"), true); len(got) != 0 {
		t.Errorf("GrantDir(~/.cargo) = %v, want nil (contains .cargo/credentials.toml)", got)
	}

	// 2. Aide-control default & XDG dirs and their ancestors ($HOME/.local/share, .local/state, .config) must be rejected.
	for _, dir := range []string{
		filepath.Join(home, ".local", "share"),
		filepath.Join(home, ".local", "state"),
		filepath.Join(home, ".config"),
		filepath.Join(home, ".local", "run", "aide"),
		xdgCfg,
		xdgState,
		xdgData,
	} {
		if got := c.GrantDir(dir, true); len(got) != 0 {
			t.Errorf("GrantDir(%q) = %v, want nil", dir, got)
		}
	}

	// 3. CustomGuards paths (subtree, glob match, glob parent dir, EnvOverride) must be rejected.
	if got := c.GrantDir(customGuardDir, true); len(got) != 0 {
		t.Errorf("GrantDir(customGuardDir) = %v, want nil", got)
	}
	if got := c.GrantFile(customSecret); len(got) != 0 {
		t.Errorf("GrantFile(customSecret) = %v, want nil", got)
	}
	if got := c.GrantFile(customGlobSecret); len(got) != 0 {
		t.Errorf("GrantFile(customGlobSecret) = %v, want nil", got)
	}
	if got := c.GrantDir(customGuardGlobDir, true); len(got) != 0 {
		t.Errorf("GrantDir(customGuardGlobDir) = %v, want nil", got)
	}
	if got := c.GrantDir(customGuardOverrideDir, true); len(got) != 0 {
		t.Errorf("GrantDir(customGuardOverrideDir) = %v, want nil", got)
	}
	if got := c.GrantFile(customOverrideSecret); len(got) != 0 {
		t.Errorf("GrantFile(customOverrideSecret) = %v, want nil", got)
	}
	// Non-matching sibling file in glob dir remains grantable.
	if got := c.GrantFile(customGlobOther); len(got) == 0 {
		t.Errorf("GrantFile(customGlobOther) = nil, want non-empty")
	}

	// 4. Env files (.env, .env.*, .envrc, and symlinks to/from .env) must be rejected by GrantFile.
	for _, f := range []string{envFile, envLocal, envUpper, envrc, linkToEnv, envLinkToSafe} {
		if got := c.GrantFile(f); len(got) != 0 {
			t.Errorf("GrantFile(%q) = %v, want nil", f, got)
		}
	}

	// 5. Non-$HOME host files outside writableRoots and /nix/store must be rejected.
	for _, candidate := range []string{
		"/var/log/system.log",
		"/var/log/install.log",
		"/usr/bin/true",
		"/System/Library/CoreServices/SystemVersion.plist",
		"/etc/hosts",
	} {
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			if got := c.GrantFile(candidate); len(got) != 0 {
				t.Errorf("GrantFile(%q) = %v, want nil (outside $HOME/writableRoots/nix-store)", candidate, got)
			}
		}
	}

	// Files strictly inside os.TempDir() (outside $HOME when home != TempDir) are allowed when not in /tmp.
	otherTmpDir := t.TempDir()
	otherTmpFile := filepath.Join(otherTmpDir, "tangled.toml")
	if err := os.WriteFile(otherTmpFile, []byte("k = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(otherTmpFile); err == nil {
		if !c.isSystemRoot(resolved) && c.allowedWritableRoot(resolved) {
			if got := c.GrantFile(otherTmpFile); len(got) == 0 {
				t.Errorf("GrantFile(%q) = nil, want non-empty (under writableRoot)", otherTmpFile)
			}
		}
	}

	// /nix/store scope helper check (synthetic path check; does not require /nix/store to exist).
	if !c.allowedFileRoot("/nix/store/0123456789abcdef-tangled/config.toml") {
		t.Error("allowedFileRoot(/nix/store/...) = false, want true")
	}
	if !c.allowedFileRoot("/nix/store/0123456789abcdef-tangled.toml") {
		t.Error("allowedFileRoot(/nix/store/<hash>-tangled.toml) = false, want true")
	}
	if !c.allowedFileDirRoot("/nix/store") {
		t.Error("allowedFileDirRoot(/nix/store) = false, want true (required for pkgs.writeText direct files)")
	}
	if c.allowedFileRoot("/nix/store") {
		t.Error("allowedFileRoot(/nix/store) = true, want false")
	}
	if c.allowedFileRoot("/opt/homebrew/etc/tangled.toml") {
		t.Error("allowedFileRoot(/opt/...) = true, want false")
	}
	if c.allowedFileRoot("/Volumes/External/secret.toml") {
		t.Error("allowedFileRoot(/Volumes/...) = true, want false")
	}
	if c.allowedFileRoot("/Users/otheruser/.config/tangled/config.toml") {
		t.Error("allowedFileRoot(/Users/otheruser/...) = true, want false")
	}
}

func TestChecker_GlobMetacharactersAndReadOnlyHostDirAndNeverAllow(t *testing.T) {
	realBase := t.TempDir()
	realHome := filepath.Join(realBase, "real-home")
	linkHome := filepath.Join(realBase, "link-home")
	if err := os.MkdirAll(realHome, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHome, linkHome); err != nil {
		t.Fatal(err)
	}

	// Literal glob-named dirs/files inside $HOME: $HOME/** and $HOME/.s*
	globStarDir := filepath.Join(realHome, "**")
	globPatternDir := filepath.Join(realHome, ".s*")
	globPatternFile := filepath.Join(realHome, "cfg[0].toml")
	neverAllowDir := filepath.Join(realHome, "work", "tangled", "secrets")
	neverAllowFile := filepath.Join(realHome, "private.toml")
	safeDir := filepath.Join(realHome, "safe-dir")
	safeFile := filepath.Join(safeDir, "ok.toml")
	sshDir := filepath.Join(realHome, ".ssh")
	for _, d := range []string{globStarDir, globPatternDir, neverAllowDir, safeDir, sshDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{globPatternFile, neverAllowFile, safeFile} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink inside protected dir pointing to safe target.
	linkInsideSSH := filepath.Join(sshDir, "safe-link")
	if err := os.Symlink(safeDir, linkInsideSSH); err != nil {
		t.Fatal(err)
	}
	// Symlink under symlinked $HOME at protected leaf (.npmrc) pointing to safe file.
	linkAtProtectedLeaf := filepath.Join(linkHome, ".npmrc")
	if err := os.Symlink(safeFile, linkAtProtectedLeaf); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		NeverAllow: []string{
			"~/work/tangled/secrets",
			"~/private.toml",
		},
	}
	c := NewChecker(cfg, linkHome, noEnv)

	// 1. Glob / subtree metacharacters (*, ?, [) must be rejected across Grant, GrantDir, GrantFile.
	for _, p := range []string{globStarDir, globPatternDir, globPatternFile} {
		if got := c.Grant(p, false); len(got) != 0 {
			t.Errorf("Grant(%q) = %v, want nil", p, got)
		}
		if got := c.GrantDir(p, false); len(got) != 0 {
			t.Errorf("GrantDir(%q, false) = %v, want nil", p, got)
		}
		if got := c.GrantDir(p, true); len(got) != 0 {
			t.Errorf("GrantDir(%q, true) = %v, want nil", p, got)
		}
		if got := c.GrantFile(p); len(got) != 0 {
			t.Errorf("GrantFile(%q) = %v, want nil", p, got)
		}
	}

	// 2. GrantDir(..., false) must reject arbitrary host directories outside $HOME/writableRoots/nix-store.
	for _, hostDir := range []string{"/var/log", "/opt", "/Volumes", "/sys"} {
		if info, err := os.Stat(hostDir); err == nil && info.IsDir() {
			if got := c.GrantDir(hostDir, false); len(got) != 0 {
				t.Errorf("GrantDir(%q, false) = %v, want nil", hostDir, got)
			}
		}
	}

	// 3. GrantDir and GrantFile must reject symlinks whose clean path sits inside a protected dir or at a protected leaf.
	if got := c.GrantDir(linkInsideSSH, false); len(got) != 0 {
		t.Errorf("GrantDir(~/.ssh/safe-link, false) = %v, want nil", got)
	}
	if got := c.GrantDir(linkInsideSSH, true); len(got) != 0 {
		t.Errorf("GrantDir(~/.ssh/safe-link, true) = %v, want nil", got)
	}
	if got := c.GrantFile(linkAtProtectedLeaf); len(got) != 0 {
		t.Errorf("GrantFile(<link-home>/.npmrc -> safe) = %v, want nil", got)
	}

	// 4. cfg.NeverAllow entries (and their parent dirs) must be rejected.
	if got := c.GrantDir(filepath.Join(realHome, "work", "tangled"), true); len(got) != 0 {
		t.Errorf("GrantDir(ancestor of never_allow) = %v, want nil", got)
	}
	if got := c.GrantDir(neverAllowDir, false); len(got) != 0 {
		t.Errorf("GrantDir(never_allow dir) = %v, want nil", got)
	}
	if got := c.GrantFile(neverAllowFile); len(got) != 0 {
		t.Errorf("GrantFile(never_allow file) = %v, want nil", got)
	}
}

func TestChecker_RunUserRootAllowedWhenVarRunResolvesToRun(t *testing.T) {
	home := t.TempDir()
	// Simulate Linux FHS 3.0 / systemd where /var/run -> /run adds "/run" to
	// systemRoots while /run/user/<uid> is an explicitly vetted writableRoot.
	c := NewChecker(nil, home, noEnv)
	runUser := "/run/user/1000"
	c.writableRoots = append(c.writableRoots, runUser)
	if !c.isSystemRoot("/run") {
		c.systemRoots = append(c.systemRoots, "/run")
	}

	if !c.allowedWritableRoot(filepath.Join(runUser, "tangled")) {
		t.Errorf("allowedWritableRoot(%q/tangled) = false, want true even when /run is in systemRoots", runUser)
	}
	if !c.allowedFileRoot(filepath.Join(runUser, "tangled.toml")) {
		t.Errorf("allowedFileRoot(%q/tangled.toml) = false, want true even when /run is in systemRoots", runUser)
	}
	if !c.allowedFileDirRoot(runUser) {
		t.Errorf("allowedFileDirRoot(%q) = false, want true even when /run is in systemRoots", runUser)
	}
	if c.allowedWritableRoot(runUser) {
		t.Errorf("allowedWritableRoot(%q) = true, want false (strict containment)", runUser)
	}
	// Also verify NewChecker's own resolved /run/user/<uid> entry works when
	// its parent (/run or /private/var/run) is in systemRoots.
	actualRunUser := fmt.Sprintf("/run/user/%d", os.Getuid())
	resolvedRunUser := fsutil.ResolveNearest(actualRunUser)
	if !c.allowedWritableRoot(filepath.Join(resolvedRunUser, "tangled")) {
		t.Errorf("allowedWritableRoot(%q/tangled) = false, want true", resolvedRunUser)
	}
	// Sibling paths under /run outside /run/user/<uid> must stay rejected.
	otherUID := 0
	if os.Getuid() == 0 {
		otherUID = 1001
	}
	for _, bad := range []string{"/run", "/run/systemd", fmt.Sprintf("/run/user/%d/secret", otherUID)} {
		if c.allowedWritableRoot(bad) {
			t.Errorf("allowedWritableRoot(%q) = true, want false", bad)
		}
		if c.allowedFileRoot(bad) {
			t.Errorf("allowedFileRoot(%q) = true, want false", bad)
		}
		if c.allowedFileDirRoot(bad) {
			t.Errorf("allowedFileDirRoot(%q) = true, want false", bad)
		}
	}

	// Attacker-controlled TMPDIR pointing at /etc or /tmp/sub must not enter writableRoots.
	t.Setenv("TMPDIR", "/etc")
	cBadTmp := NewChecker(nil, home, noEnv)
	if cBadTmp.allowedWritableRoot("/etc/passwd") {
		t.Error("TMPDIR=/etc must not widen writableRoots")
	}
}

func TestChecker_SymlinkedProtectedParent_SOPS_GrantParity_NeverAllowTemplates(t *testing.T) {
	home := t.TempDir()
	dotfilesDir := filepath.Join(home, "dotfiles")
	cargoDir := filepath.Join(home, ".cargo")
	sopsDefaultDir := filepath.Join(home, ".config", "sops", "age")
	sopsDarwinDir := filepath.Join(home, "Library", "Application Support", "sops", "age")
	sopsCustomDir := filepath.Join(home, "vault-keys")
	xdgCfg := filepath.Join(home, "xdg-cfg")
	sopsXDGDir := filepath.Join(xdgCfg, "sops", "age")
	corpSecrets := filepath.Join(home, "corp", "secrets")
	sshDir := filepath.Join(home, ".ssh")
	safeDir := filepath.Join(home, "safe")

	for _, d := range []string{
		dotfilesDir, cargoDir, sopsDefaultDir, sopsDarwinDir,
		sopsCustomDir, sopsXDGDir, corpSecrets, sshDir, safeDir,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	dotCargoCreds := filepath.Join(dotfilesDir, "cargo-creds.toml")
	sopsDefaultKey := filepath.Join(sopsDefaultDir, "keys.txt")
	sopsDarwinKey := filepath.Join(sopsDarwinDir, "keys.txt")
	sopsXDGKey := filepath.Join(sopsXDGDir, "keys.txt")
	sopsEnvKey := filepath.Join(sopsCustomDir, "age.key")
	corpSecretFile := filepath.Join(corpSecrets, "db.toml")
	safeFile := filepath.Join(safeDir, "ok.sock")
	for _, f := range []string{
		dotCargoCreds, sopsDefaultKey, sopsDarwinKey,
		sopsXDGKey, sopsEnvKey, corpSecretFile, safeFile,
	} {
		if err := os.WriteFile(f, []byte("secret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Dotfiles symlink: ~/.cargo/credentials.toml -> ~/dotfiles/cargo-creds.toml.
	if err := os.Symlink(dotCargoCreds, filepath.Join(cargoDir, "credentials.toml")); err != nil {
		t.Fatal(err)
	}
	// Symlink inside ~/.ssh pointing to safe file.
	sshSockLink := filepath.Join(sshDir, "sock")
	if err := os.Symlink(safeFile, sshSockLink); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		NeverAllow: []string{
			"{{ .home }}/corp/secrets",
			"{{ .config_dir }}/extra",
		},
	}
	getenv := func(k string) string {
		switch k {
		case "XDG_CONFIG_HOME":
			return xdgCfg
		case "SOPS_AGE_KEY_FILE":
			return sopsEnvKey
		}
		return ""
	}
	c := NewChecker(cfg, home, getenv)

	// 1. Symlinked protected credential file keeps BOTH its parent dir (~/.cargo) and target protected.
	if got := c.GrantDir(cargoDir, true); len(got) != 0 {
		t.Errorf("GrantDir(~/.cargo) with symlinked credentials.toml = %v, want nil", got)
	}
	if got := c.GrantDir(dotfilesDir, true); len(got) != 0 {
		t.Errorf("GrantDir(~/dotfiles) containing symlink target = %v, want nil", got)
	}

	// 2. SOPS age key locations (default, macOS, XDG, SOPS_AGE_KEY_FILE) are protected.
	for _, p := range []string{sopsDefaultKey, sopsDarwinKey, sopsXDGKey, sopsEnvKey} {
		if got := c.GrantFile(p); len(got) != 0 {
			t.Errorf("GrantFile(%q) = %v, want nil", p, got)
		}
	}
	for _, d := range []string{sopsDefaultDir, sopsDarwinDir, sopsXDGDir, sopsCustomDir} {
		if got := c.GrantDir(d, false); len(got) != 0 {
			t.Errorf("GrantDir(%q, false) = %v, want nil", d, got)
		}
	}

	// 3. Checker.Grant enforces protected/host-system boundaries while permitting
	// non-system external paths (e.g. isolated mux sockets or XDG dirs under /tmp/sub).
	if _, err := os.Stat("/etc/hosts"); err == nil {
		if got := c.Grant("/etc/hosts", false); len(got) != 0 {
			t.Errorf("Grant(/etc/hosts, false) = %v, want nil", got)
		}
	}
	if got := c.Grant("/tmp", false); len(got) != 0 {
		t.Errorf("Grant(/tmp, false) = %v, want nil", got)
	}
	if got := c.Grant(sshSockLink, false); len(got) != 0 {
		t.Errorf("Grant(~/.ssh/sock -> safe, false) = %v, want nil", got)
	}
	if got := c.Grant(safeFile, false); len(got) == 0 {
		t.Errorf("Grant(safeFile, false) = nil, want non-empty")
	}
	// External socket/dir outside $HOME and os.TempDir() (e.g. sibling temp dir or /tmp sub).
	extDir, err := os.MkdirTemp("/tmp", "aide-pg-ext-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(extDir) })
	extSock := filepath.Join(extDir, "hr.sock")
	if err := os.WriteFile(extSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := c.Grant(extSock, false); len(got) == 0 {
		t.Errorf("Grant(%q, false) = nil, want non-empty", extSock)
	}
	// Verify /run/user/<uid> child allowed and /run/user/<uid> root or /run/docker.sock rejected.
	cRun := NewChecker(nil, home, noEnv)
	cRun.runUser = "/run/user/1000"
	cRun.hostSystemRoots = append(cRun.hostSystemRoots, "/run")
	if cRun.isHostSystemPath("/run/user/1000/rex.sock") {
		t.Error("isHostSystemPath(/run/user/1000/rex.sock) = true, want false")
	}
	for _, bad := range []string{"/run/user/1000", "/run/docker.sock", "/run/user/0/secret"} {
		if !cRun.isHostSystemPath(bad) {
			t.Errorf("isHostSystemPath(%q) = false, want true", bad)
		}
	}

	// 4. Template-based never_allow ({{ .home }}/corp/secrets) protects ~/corp and ~/corp/secrets/db.toml.
	if got := c.GrantDir(filepath.Join(home, "corp"), true); len(got) != 0 {
		t.Errorf("GrantDir(~/corp) enclosing {{ .home }} never_allow = %v, want nil", got)
	}
	if got := c.GrantFile(corpSecretFile); len(got) != 0 {
		t.Errorf("GrantFile(~/corp/secrets/db.toml) = %v, want nil", got)
	}
}
