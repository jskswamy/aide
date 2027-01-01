package pathguard

import (
	"os"
	"path/filepath"
	"testing"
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
