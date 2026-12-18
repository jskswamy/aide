package guards_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestParseGitConfig_BasicConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[user]\n\tname = Test User\n\temail = test@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}
	assertContains(t, result.ConfigFiles, gitconfig)
}

func TestParseGitConfig_CustomExcludesAndAttributes(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[core]\n\texcludesFile = ~/my-ignores\n\tattributesFile = ~/my-attributes\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}

	expectedExcludes := filepath.Join(home, "my-ignores")
	if result.ExcludesFile != expectedExcludes {
		t.Errorf("expected excludesFile %q, got %q", expectedExcludes, result.ExcludesFile)
	}

	expectedAttributes := filepath.Join(home, "my-attributes")
	if result.AttributesFile != expectedAttributes {
		t.Errorf("expected attributesFile %q, got %q", expectedAttributes, result.AttributesFile)
	}
}

func TestParseGitConfig_IncludeResolution(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	workConfig := filepath.Join(home, ".gitconfig-work")
	if err := os.WriteFile(workConfig, []byte("[user]\n\temail = work@company.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[include]\n\tpath = ~/.gitconfig-work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("unexpected error: %v", result.Err)
	}
	assertContains(t, result.ConfigFiles, workConfig)
}

func TestParseGitConfig_IncludeIfGitdir(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "work", "myproject")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	workConfig := filepath.Join(home, ".gitconfig-work")
	if err := os.WriteFile(workConfig, []byte("[user]\n\temail = work@company.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	gitconfig := filepath.Join(home, ".gitconfig")
	content := "[includeIf \"gitdir:" + filepath.Join(tmp, "work") + "/\"]\n\tpath = ~/.gitconfig-work\n"
	if err := os.WriteFile(gitconfig, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	assertContains(t, result.ConfigFiles, workConfig)

	otherProject := filepath.Join(tmp, "personal", "myproject")
	if err := os.MkdirAll(filepath.Join(otherProject, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	result2 := guards.ParseGitConfigWithEnv(home, otherProject, nil)
	assertNotContains(t, result2.ConfigFiles, workConfig)
}

func TestParseGitConfig_IncludedConfigOverridesExcludesFile(t *testing.T) {
	// Regression test: core.excludesFile set in an included config (via
	// includeIf) was ignored because resolveIncludes didn't extract core
	// values from included files. Git uses last-one-wins semantics, so
	// a value in an included file overrides the top-level config.
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "source", "org", "myrepo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Top-level config sets one excludesFile
	topExcludes := filepath.Join(home, "global-gitignore")
	if err := os.WriteFile(topExcludes, []byte("*.log\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Included config overrides with a different excludesFile
	orgExcludes := filepath.Join(home, "source", "org", ".gitignore")
	if err := os.MkdirAll(filepath.Dir(orgExcludes), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orgExcludes, []byte("*.tmp\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create the included config that sets core.excludesFile
	orgConfig := filepath.Join(home, "org-gitconfig")
	if err := os.WriteFile(orgConfig, []byte("[core]\n\texcludesFile = "+orgExcludes+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Main gitconfig: sets top-level excludesFile + includeIf
	gitconfig := filepath.Join(home, ".gitconfig")
	content := "[core]\n\texcludesFile = " + topExcludes + "\n" +
		"[includeIf \"gitdir:~/source/org/\"]\n\tpath = " + orgConfig + "\n"
	if err := os.WriteFile(gitconfig, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)

	// The included config's excludesFile should win (last-one-wins)
	// resolveSymlink resolves /var → /private/var on macOS
	resolvedOrgExcludes := resolvedPath(orgExcludes)
	if result.ExcludesFile != resolvedOrgExcludes {
		t.Errorf("expected ExcludesFile %q (from included config), got %q",
			resolvedOrgExcludes, result.ExcludesFile)
	}

	// Both excludes files should be discoverable in AllPaths
	allPaths := result.AllPaths()
	assertContains(t, allPaths, resolvedOrgExcludes)
}

func TestParseGitConfig_IncludeIfGitdirTildeTrailingSlash(t *testing.T) {
	// Regression test: gitdir patterns like "gitdir:~/work/" use tilde +
	// trailing slash. expandTilde used filepath.Join which strips trailing
	// slashes, causing the prefix match to fall through to exact match
	// and silently fail. This is the most common real-world includeIf
	// pattern (e.g., [includeIf "gitdir:~/source/github.com/org/"]).
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "source", "org", "myrepo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	workConfig := filepath.Join(home, "dot-files", "work-gitconfig")
	if err := os.MkdirAll(filepath.Dir(workConfig), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workConfig, []byte("[user]\n\temail = work@company.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Use ~/source/org/ with tilde — this is the exact pattern that broke
	gitconfig := filepath.Join(home, ".gitconfig")
	content := "[includeIf \"gitdir:~/source/org/\"]\n\tpath = ~/dot-files/work-gitconfig\n"
	if err := os.WriteFile(gitconfig, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	assertContains(t, result.ConfigFiles, workConfig)

	// Non-matching org should NOT include the file
	otherProject := filepath.Join(home, "source", "other-org", "repo")
	if err := os.MkdirAll(filepath.Join(otherProject, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	result2 := guards.ParseGitConfigWithEnv(home, otherProject, nil)
	assertNotContains(t, result2.ConfigFiles, workConfig)
}

func TestParseGitConfig_SymlinkResolution(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	realDir := filepath.Join(home, "real")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}

	realConfig := filepath.Join(realDir, "gitconfig-work")
	if err := os.WriteFile(realConfig, []byte("[user]\n\temail = work@company.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	symlink := filepath.Join(home, ".gitconfig-work")
	if err := os.Symlink(realConfig, symlink); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[include]\n\tpath = ~/.gitconfig-work\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	assertContains(t, result.ConfigFiles, realConfig)
}

func TestParseGitConfigWithEnv_GlobalOverride(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	customConfig := filepath.Join(home, "custom-gitconfig")
	if err := os.WriteFile(customConfig, []byte("[core]\n\texcludesFile = ~/custom-ignores\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	envLookup := func(key string) (string, bool) {
		if key == "GIT_CONFIG_GLOBAL" {
			return customConfig, true
		}
		return "", false
	}

	result := guards.ParseGitConfigWithEnv(home, "", envLookup)
	assertContains(t, result.ConfigFiles, customConfig)

	// The replacement: default ~/.gitconfig must NOT be in results when overridden.
	assertNotContains(t, result.ConfigFiles, filepath.Join(home, ".gitconfig"))

	expectedExcludes := filepath.Join(home, "custom-ignores")
	if result.ExcludesFile != expectedExcludes {
		t.Errorf("expected excludesFile %q, got %q", expectedExcludes, result.ExcludesFile)
	}
}

func TestParseGitConfigWithEnv_SystemOverride(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	customSystem := filepath.Join(home, "system-gitconfig")
	envLookup := func(key string) (string, bool) {
		if key == "GIT_CONFIG_SYSTEM" {
			return customSystem, true
		}
		return "", false
	}

	result := guards.ParseGitConfigWithEnv(home, "", envLookup)
	assertContains(t, result.ConfigFiles, customSystem)

	// The replacement: default /etc/gitconfig must NOT be in results when overridden.
	assertNotContains(t, result.ConfigFiles, "/etc/gitconfig")
}

func TestParseGitConfig_GPGSignDetection(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Config with commit.gpgsign = true
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n[user]\n\tsigningkey = ABC123\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if !result.GPGSign {
		t.Error("expected GPGSign = true when commit.gpgsign is set")
	}
}

func TestParseGitConfig_GPGSignFromIncludedConfig(t *testing.T) {
	// GPG signing can be set in an included config (e.g., org-specific)
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "source", "org", "repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	orgConfig := filepath.Join(home, "org-gitconfig")
	if err := os.WriteFile(orgConfig, []byte(
		"[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[includeIf \"gitdir:~/source/org/\"]\n\tpath = "+orgConfig+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	if !result.GPGSign {
		t.Error("expected GPGSign = true from included config")
	}

	// Different project should NOT have GPGSign
	otherProject := filepath.Join(home, "source", "other", "repo")
	if err := os.MkdirAll(filepath.Join(otherProject, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	result2 := guards.ParseGitConfigWithEnv(home, otherProject, nil)
	if result2.GPGSign {
		t.Error("expected GPGSign = false for non-matching project")
	}
}

func TestParseGitConfig_NoGPGSign(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[user]\n\tname = Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.GPGSign {
		t.Error("expected GPGSign = false when not configured")
	}
}

func TestParseGitConfig_SSHFormatDetection(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	keyPath := filepath.Join(home, ".ssh", "id_ed25519_signing")
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n"+
			"[gpg]\n\tformat = ssh\n"+
			"[user]\n\tsigningkey = "+keyPath+".pub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.GPGFormat != "ssh" {
		t.Errorf("expected GPGFormat=ssh, got %q", result.GPGFormat)
	}
	if result.SigningKey != keyPath+".pub" {
		t.Errorf("expected SigningKey=%q, got %q", keyPath+".pub", result.SigningKey)
	}
}

func TestParseGitConfig_SSHFormatFromIncludedConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "source", "org", "repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	orgConfig := filepath.Join(home, "org-gitconfig")
	if err := os.WriteFile(orgConfig, []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = ~/.ssh/work-signing.pub\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[commit]\n\tgpgsign = true\n[includeIf \"gitdir:~/source/org/\"]\n\tpath = "+orgConfig+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	if result.GPGFormat != "ssh" {
		t.Errorf("expected GPGFormat=ssh from included config, got %q", result.GPGFormat)
	}
	if result.SigningKey != "~/.ssh/work-signing.pub" {
		t.Errorf("expected SigningKey from included config, got %q", result.SigningKey)
	}
}

func TestParseGitConfig_RepoLocalGitconfigIgnored(t *testing.T) {
	// T3 regression: a malicious <project>/.git/config must NOT influence
	// user.signingkey (which the guard later turns into a file-read grant).
	// ParseGitConfigWithEnv reads global + [includeIf] only.
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(tmp, "evil-repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Empty global config — no signingkey configured by the user.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
		"[user]\n\tname = Test\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Hostile repo-local config tries to set signingkey to a sensitive file.
	if err := os.WriteFile(filepath.Join(projectRoot, ".git", "config"), []byte(
		"[gpg]\n\tformat = ssh\n[user]\n\tsigningkey = /etc/shadow.pub\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	if result.SigningKey != "" {
		t.Errorf("repo-local .git/config must not influence signingkey, got %q", result.SigningKey)
	}
	if result.GPGFormat != "" {
		t.Errorf("repo-local .git/config must not influence gpg.format, got %q", result.GPGFormat)
	}
}

func TestParseGitConfig_MissingConfig(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "empty-home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("should not error on missing config: %v", result.Err)
	}
	if result.ExcludesFile != filepath.Join(home, ".gitignore") {
		t.Errorf("expected default excludesFile, got %q", result.ExcludesFile)
	}
	if len(result.Warnings) == 0 {
		t.Error("expected warning about missing config")
	}
}

func TestParseGitConfig_MaxIncludeDepth(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Build a 12-file chain: c0 (.gitconfig) -> c1 -> ... -> c11.
	// maxIncludeDepth = 10 stops before opening c11.
	c11 := filepath.Join(home, "c11")
	if err := os.WriteFile(c11, []byte("[user]\n\tname = Eleven\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for i := 10; i >= 1; i-- {
		next := filepath.Join(home, fmt.Sprintf("c%d", i+1))
		p := filepath.Join(home, fmt.Sprintf("c%d", i))
		if err := os.WriteFile(p, []byte("[include]\n\tpath = "+next+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("[include]\n\tpath = "+filepath.Join(home, "c1")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("should not error: %v", result.Err)
	}

	assertContains(t, result.ConfigFiles, filepath.Join(home, "c10"))
	assertNotContains(t, result.ConfigFiles, c11)

	hasDepthWarning := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "max include depth") {
			hasDepthWarning = true
			break
		}
	}
	if !hasDepthWarning {
		t.Errorf("expected max include depth warning, got %v", result.Warnings)
	}
}

func TestParseGitConfig_IncludeCycleAndFanOut(t *testing.T) {
	t.Run("self include cycle detected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		gitconfig := filepath.Join(home, ".gitconfig")
		if err := os.WriteFile(gitconfig, []byte("[include]\n\tpath = ~/.gitconfig\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		result := guards.ParseGitConfigWithEnv(home, "", nil)
		hasCycleWarning := false
		for _, w := range result.Warnings {
			if strings.Contains(w, "include cycle") {
				hasCycleWarning = true
				break
			}
		}
		if !hasCycleWarning {
			t.Errorf("expected include cycle warning, got %v", result.Warnings)
		}
	})

	t.Run("fan-out budget stops at 64 total includes", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString("[include]\n")
		for i := 0; i < 70; i++ {
			incPath := filepath.Join(home, fmt.Sprintf("inc-%02d", i))
			if err := os.WriteFile(incPath, []byte("[user]\n\tname = X\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			sb.WriteString("\tpath = " + incPath + "\n")
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		result := guards.ParseGitConfigWithEnv(home, "", nil)
		hasBudgetWarning := false
		for _, w := range result.Warnings {
			if strings.Contains(w, "max total includes") {
				hasBudgetWarning = true
				break
			}
		}
		if !hasBudgetWarning {
			t.Errorf("expected max total includes warning, got %v", result.Warnings)
		}
		assertNotContains(t, result.ConfigFiles, filepath.Join(home, "inc-69"))
	})

	t.Run("oversized config (>1 MiB) fails closed", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		oversized := "[commit]\n\tgpgsign = true\n# " + strings.Repeat("a", (1<<20)+100) + "\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(oversized), 0o644); err != nil {
			t.Fatal(err)
		}
		result := guards.ParseGitConfigWithEnv(home, "", nil)
		if result.GPGSign {
			t.Error("expected oversized gitconfig to fail closed without enabling GPGSign")
		}
		if len(result.Warnings) == 0 {
			t.Error("expected warning on oversized gitconfig")
		}
	})

	t.Run("FIFO config path skipped before open without blocking", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		fifoPath := filepath.Join(home, "fifo.conf")
		if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
			"[include]\n\tpath = "+fifoPath+"\n[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		result := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, result.ConfigFiles, fifoPath)
		if !result.GPGSign {
			t.Error("expected settings after FIFO include to still be applied")
		}
	})

	t.Run("settings after depth-limited include are still applied", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		c11 := filepath.Join(home, "c11")
		if err := os.WriteFile(c11, []byte("[gpg]\n\tformat = ssh\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		// c10 sits at maxIncludeDepth (10): its [include] to c11 is skipped,
		// but the [commit] setting after that [include] must still apply.
		c10 := filepath.Join(home, "c10")
		if err := os.WriteFile(c10, []byte("[include]\n\tpath = "+c11+"\n[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for i := 9; i >= 1; i-- {
			next := filepath.Join(home, fmt.Sprintf("c%d", i+1))
			p := filepath.Join(home, fmt.Sprintf("c%d", i))
			if err := os.WriteFile(p, []byte("[include]\n\tpath = "+next+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(
			"[include]\n\tpath = "+filepath.Join(home, "c1")+"\n[gpg]\n\tprogram = gpg-after\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		result := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, result.ConfigFiles, c11)
		if !result.GPGSign {
			t.Error("expected gpgsign=true after depth-limited include in c10 to be applied")
		}
		if result.GPGProgram != "gpg-after" {
			t.Errorf("expected GPGProgram=gpg-after in root config, got %q", result.GPGProgram)
		}
	})

	t.Run("settings after fan-out-limited include are still applied", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		var sb strings.Builder
		sb.WriteString("[include]\n")
		for i := 0; i < 66; i++ {
			incPath := filepath.Join(home, fmt.Sprintf("inc-%02d", i))
			if err := os.WriteFile(incPath, []byte("[user]\n\tname = X\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			sb.WriteString("\tpath = " + incPath + "\n")
		}
		sb.WriteString("[commit]\n\tgpgsign = true\n[core]\n\texcludesFile = ~/after-fanout\n")
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(sb.String()), 0o644); err != nil {
			t.Fatal(err)
		}

		result := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, result.ConfigFiles, filepath.Join(home, "inc-65"))
		if !result.GPGSign {
			t.Error("expected gpgsign=true after fan-out-limited include to be applied")
		}
		wantExcludes := resolvedPath(filepath.Join(home, "after-fanout"))
		if result.ExcludesFile != wantExcludes {
			t.Errorf("expected ExcludesFile=%q after fan-out-limited include, got %q", wantExcludes, result.ExcludesFile)
		}
	})
}

func TestParseGitConfig_CorruptedConfigFallback(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Write garbage bytes to .gitconfig.
	gitconfig := filepath.Join(home, ".gitconfig")
	if err := os.WriteFile(gitconfig, []byte("\x00\xff\xfe garbage [[[ not valid git config"), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if result.Err != nil {
		t.Fatalf("should not return error on corrupted config: %v", result.Err)
	}
	// Well-known defaults must still be returned.
	if result.ExcludesFile == "" {
		t.Error("expected default ExcludesFile even with corrupted config")
	}
	if len(result.ConfigFiles) == 0 {
		t.Error("expected well-known config file paths even with corrupted config")
	}
	// A warning must be emitted.
	if len(result.Warnings) == 0 {
		t.Error("expected warning when config cannot be parsed")
	}
}

func TestParseGitConfigWithEnv_XDGConfigHome(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	xdgDir := filepath.Join(home, "xdg")
	if err := os.MkdirAll(filepath.Join(xdgDir, "git"), 0o755); err != nil {
		t.Fatal(err)
	}

	xdgConfig := filepath.Join(xdgDir, "git", "config")
	if err := os.WriteFile(xdgConfig, []byte("[user]\n\tname = XDG User\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	envLookup := func(key string) (string, bool) {
		if key == "XDG_CONFIG_HOME" {
			return xdgDir, true
		}
		return "", false
	}

	result := guards.ParseGitConfigWithEnv(home, "", envLookup)
	assertContains(t, result.ConfigFiles, xdgConfig)

	// The default XDG path under home must NOT appear when XDG_CONFIG_HOME overrides it.
	defaultXDG := filepath.Join(home, ".config", "git", "config")
	assertNotContains(t, result.ConfigFiles, defaultXDG)
}

func TestParseGitConfig_ValuelessIncludePathIgnored(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Value-less [include]\n\tpath must NOT grant $HOME/true.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[include]\n\tpath\n[includeIf \"gitdir:~/work/\"]\n\tpath\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	projectRoot := filepath.Join(home, "work", "repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	assertNotContains(t, result.ConfigFiles, filepath.Join(home, "true"))
}

func TestParseGitConfig_GPGSignValuelessAndReset(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}

	// Value-less commit.gpgsign implies true.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := guards.ParseGitConfigWithEnv(home, "", nil); !res.GPGSign {
		t.Fatal("expected GPGSign=true for value-less commit.gpgsign")
	}

	// Later gpgsign = false in same file resets earlier true.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign = yes\n\tgpgsign = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := guards.ParseGitConfigWithEnv(home, "", nil); res.GPGSign {
		t.Fatal("expected GPGSign=false when reset in same file")
	}

	// Included file can also reset gpgsign = false after top-level true.
	inc := filepath.Join(home, ".gitconfig-disable")
	if err := os.WriteFile(inc, []byte("[commit]\n\tgpgsign = off\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[commit]\n\tgpgsign = on\n[include]\n\tpath = ~/.gitconfig-disable\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := guards.ParseGitConfigWithEnv(home, "", nil); res.GPGSign {
		t.Fatal("expected GPGSign=false when reset in included config")
	}
}

func TestParseGitConfig_InterleavedIncludesAndMultiPathIncludeIf(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "work", "repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	incA := filepath.Join(home, ".gitconfig-a")
	incB := filepath.Join(home, ".gitconfig-b")
	incC := filepath.Join(home, ".gitconfig-c")
	if err := os.WriteFile(incA, []byte("[gpg]\n\tprogram = gpg-a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incB, []byte("[gpg]\n\tprogram = gpg-b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(incC, []byte("[gpg]\n\tprogram = gpg-c\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// [include] comes after [includeIf] with two path entries; incC must win last-one-wins.
	content := "[includeIf \"gitdir:~/work/\"]\n\tpath = " + incA + "\n\tpath = " + incB + "\n[include]\n\tpath = " + incC + "\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	assertContains(t, result.ConfigFiles, incA)
	assertContains(t, result.ConfigFiles, incB)
	assertContains(t, result.ConfigFiles, incC)
	if result.GPGProgram != "gpg-c" {
		t.Fatalf("expected interleaved [include] after [includeIf] to win, got GPGProgram=%q", result.GPGProgram)
	}
}

func TestParseGitConfig_LegacyDotSubsectionBOMLineContAndEscapes(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	projectRoot := filepath.Join(home, "work", "repo")
	if err := os.MkdirAll(filepath.Join(projectRoot, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}

	workCfg := filepath.Join(home, ".gitconfig-work")
	if err := os.WriteFile(workCfg, []byte("[core]\n\texcludesFile = \"~/my \\\nignores\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// UTF-8 BOM + legacy [remote.Origin] dot header + [includeIf "gitdir:~/work/"] + quoted escapes.
	mainCfg := "\xEF\xBB\xBF[remote.Origin]\n\turl = git@example.com:org/repo.git\n[includeIf \"gitdir:~/work/\"]\n\tpath = \"" + workCfg + "\"\n[user]\n\tsigningkey = \"key\\t1\"\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(mainCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, projectRoot, nil)
	assertContains(t, result.ConfigFiles, workCfg)
	wantExcludes := resolvedPath(filepath.Join(home, "my ignores"))
	if result.ExcludesFile != wantExcludes {
		t.Fatalf("expected ExcludesFile=%q, got %q", wantExcludes, result.ExcludesFile)
	}
	if result.SigningKey != "key\t1" {
		t.Fatalf("expected SigningKey=%q, got %q", "key\t1", result.SigningKey)
	}
}

func TestParseGitConfig_CompactSectionHeaderInlineSetting(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	extraPath := filepath.Join(home, ".gitconfig.local")
	if err := os.WriteFile(extraPath, []byte("[gpg] format = ssh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	content := strings.Join([]string{
		"[commit] gpgsign = true",
		"[user] signingkey = ~/.ssh/id_ed25519",
		"[include] path = ~/.gitconfig.local",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	result := guards.ParseGitConfigWithEnv(home, "", nil)
	if !result.GPGSign {
		t.Error("expected GPGSign=true from compact `[commit] gpgsign = true` header")
	}
	if result.SigningKey != "~/.ssh/id_ed25519" {
		t.Errorf("expected SigningKey=%q, got %q", "~/.ssh/id_ed25519", result.SigningKey)
	}
	if result.GPGFormat != "ssh" {
		t.Errorf("expected GPGFormat=%q from included compact header, got %q", "ssh", result.GPGFormat)
	}
}

func TestParseGitConfig_MalformedSyntaxFailsClosed(t *testing.T) {
	malformed := []struct {
		name string
		data string
	}{
		{"key before section", "excludesFile = /etc/passwd\n[core]\n\texcludesFile = ~/.gitignore\n"},
		{"unclosed section", "[core\n\texcludesFile = /etc/passwd\n"},
		{"trailing garbage after section", "[core] 123garbage\n\texcludesFile = /etc/passwd\n"},
		{"raw newline in subsection", "[includeIf \"gitdir:~/work/\n\"]\n\tpath = /etc/passwd\n"},
		{"unclosed quote in value", "[core]\n\texcludesFile = \"/etc/passwd\n"},
		{"unknown escape in value", "[core]\n\texcludesFile = \\z\n"},
	}

	for _, tc := range malformed {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			home := filepath.Join(tmp, "home")
			if err := os.MkdirAll(home, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(tc.data), 0o644); err != nil {
				t.Fatal(err)
			}
			result := guards.ParseGitConfigWithEnv(home, "", nil)
			if result.ExcludesFile != filepath.Join(home, ".gitignore") {
				t.Fatalf("expected default ExcludesFile on malformed config, got %q", result.ExcludesFile)
			}
			if len(result.Warnings) == 0 {
				t.Fatal("expected warning when malformed config fails closed")
			}
		})
	}
}

func TestParseGitConfig_InOrderEvaluationAndSubsectionIsolation(t *testing.T) {
	t.Run("top-level setting after include overrides included value", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		inc := filepath.Join(home, ".gitconfig-enable")
		if err := os.WriteFile(inc, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		mainCfg := "[include]\n\tpath = ~/.gitconfig-enable\n[commit]\n\tgpgsign = false\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(mainCfg), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		if res.GPGSign {
			t.Fatal("expected top-level gpgsign=false after [include] to override included true")
		}
	})

	t.Run("empty subsections do not collide with section-only keys", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		trap := filepath.Join(home, ".gitconfig-trap")
		if err := os.WriteFile(trap, []byte("[user]\n\tname = Trap\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg := "[include \"\"]\n\tpath = " + trap + "\n[include.]\n\tpath = " + trap + "\n[commit \"\"]\n\tgpgsign = true\n[core \"\"]\n\texcludesFile = /etc/passwd\n"
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, res.ConfigFiles, trap)
		if res.GPGSign {
			t.Error("[commit \"\"] must not enable GPGSign")
		}
		if res.ExcludesFile != filepath.Join(home, ".gitignore") {
			t.Errorf("[core \"\"] must not override ExcludesFile, got %q", res.ExcludesFile)
		}
	})
}

func TestParseGitConfig_RelativePathValidationAndIncludeVerification(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cfgDir := filepath.Join(home, ".config", "git")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	validRel := filepath.Join(cfgDir, "work.conf")
	if err := os.WriteFile(validRel, []byte("[user]\n\tname = Work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(tmp, "outside.conf")
	if err := os.WriteFile(outsideFile, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nonGitConfig := filepath.Join(home, "not-a-gitconfig")
	if err := os.WriteFile(nonGitConfig, []byte("root:x:0:0:root:/root:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Relative include within cfgDir is allowed; .. escape and non-gitconfig targets are rejected.
	mainCfg := "[include]\n\tpath = work.conf\n\tpath = ../../../outside.conf\n\tpath = ~/not-a-gitconfig\n\tpath = ~/does-not-exist\n[core]\n\texcludesFile = ../../escaped-ignore\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "config"), []byte(mainCfg), 0o644); err != nil {
		t.Fatal(err)
	}

	res := guards.ParseGitConfigWithEnv(home, "", nil)
	assertContains(t, res.ConfigFiles, validRel)
	assertNotContains(t, res.ConfigFiles, outsideFile)
	assertNotContains(t, res.ConfigFiles, nonGitConfig)
	assertNotContains(t, res.ConfigFiles, filepath.Join(home, "does-not-exist"))
	if res.GPGSign {
		t.Error("escaped relative include must not be parsed")
	}
	if res.ExcludesFile != filepath.Join(home, ".gitignore") {
		t.Errorf("escaped relative excludesFile must be rejected, got %q", res.ExcludesFile)
	}
}

func TestParseGitConfig_SecurityContainmentAndSymlinkEscapes(t *testing.T) {
	t.Run("core.excludesfile tilde traversal ~/../../etc/passwd rejected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\texcludesfile = ~/../../etc/passwd\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		wantDefault := filepath.Join(home, ".gitignore")
		if res.ExcludesFile != wantDefault {
			t.Fatalf("expected default ExcludesFile %q, got %q", wantDefault, res.ExcludesFile)
		}
		for _, p := range res.AllPaths() {
			if strings.Contains(p, "passwd") {
				t.Fatalf("escaped path leaked into AllPaths(): %v", res.AllPaths())
			}
		}
	})

	t.Run("core.attributesfile absolute outside HOME /etc/passwd rejected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\tattributesfile = /etc/passwd\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		wantDefault := filepath.Join(home, ".config", "git", "attributes")
		if res.AttributesFile != wantDefault {
			t.Fatalf("expected default AttributesFile %q, got %q", wantDefault, res.AttributesFile)
		}
		assertNotContains(t, res.AllPaths(), "/etc/passwd")
	})

	t.Run("relative symlink inside ~/.config/git/link pointing outside HOME rejected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		cfgDir := filepath.Join(home, ".config", "git")
		if err := os.MkdirAll(cfgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		outsideSecret := filepath.Join(tmp, "outside-secret")
		if err := os.WriteFile(outsideSecret, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkPath := filepath.Join(cfgDir, "link")
		if err := os.Symlink(outsideSecret, linkPath); err != nil {
			t.Fatal(err)
		}
		mainCfg := "[include]\n\tpath = link\n[core]\n\texcludesfile = link\n"
		if err := os.WriteFile(filepath.Join(cfgDir, "config"), []byte(mainCfg), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, res.AllPaths(), outsideSecret)
		assertNotContains(t, res.AllPaths(), linkPath)
		if res.GPGSign {
			t.Fatal("symlinked outside include must not be parsed")
		}
		if res.ExcludesFile != filepath.Join(home, ".gitignore") {
			t.Fatalf("symlinked outside excludesfile must be rejected, got %q", res.ExcludesFile)
		}
	})

	t.Run("tilde symlink ~/my-ignore -> outside secret rejected", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		outsideDir := filepath.Join(tmp, "outside")
		if err := os.MkdirAll(outsideDir, 0o755); err != nil {
			t.Fatal(err)
		}
		outsideSecret := filepath.Join(outsideDir, "secret")
		if err := os.WriteFile(outsideSecret, []byte("secret\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		myIgnore := filepath.Join(home, "my-ignore")
		if err := os.Symlink(outsideSecret, myIgnore); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[core]\n\texcludesfile = ~/my-ignore\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res := guards.ParseGitConfigWithEnv(home, "", nil)
		assertNotContains(t, res.AllPaths(), outsideSecret)
		assertNotContains(t, res.AllPaths(), myIgnore)
		if res.ExcludesFile != filepath.Join(home, ".gitignore") {
			t.Fatalf("tilde symlink escaping HOME must be rejected, got %q", res.ExcludesFile)
		}
	})
}

func TestParseGitConfigWithEnv_EnvValidation(t *testing.T) {
	assertHasWarning := func(t *testing.T, warnings []string, substr string) {
		t.Helper()
		for _, w := range warnings {
			if strings.Contains(w, substr) {
				return
			}
		}
		t.Errorf("expected warning containing %q, got %v", substr, warnings)
	}

	t.Run("relative XDG_CONFIG_HOME ignored and never parses CWD git/config", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		cwd := filepath.Join(tmp, "cwd")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(cwd, "rel", "xdg", "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, "git", "config"), []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cwd, "rel", "xdg", "git", "config"), []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(cwd)

		for _, val := range []string{".", "rel/xdg", "   ", "/abs\nnewline"} {
			res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
				if k == "XDG_CONFIG_HOME" {
					return val, true
				}
				return "", false
			})
			if res.GPGSign {
				t.Fatalf("XDG_CONFIG_HOME=%q must not parse CWD/relative config", val)
			}
			assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
			assertHasWarning(t, res.Warnings, "XDG_CONFIG_HOME")
		}
	})

	t.Run("XDG_CONFIG_HOME pointing inside projectRoot ignored", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		projectRoot := filepath.Join(tmp, "repo")
		evilXDG := filepath.Join(projectRoot, ".evil-xdg")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(evilXDG, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		evilCfg := filepath.Join(evilXDG, "git", "config")
		if err := os.WriteFile(evilCfg, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.ParseGitConfigWithEnv(home, projectRoot, func(k string) (string, bool) {
			if k == "XDG_CONFIG_HOME" {
				return evilXDG, true
			}
			return "", false
		})
		if res.GPGSign {
			t.Fatal("XDG_CONFIG_HOME inside projectRoot must not be parsed")
		}
		assertNotContains(t, res.ConfigFiles, evilCfg)
		assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
		assertHasWarning(t, res.Warnings, "XDG_CONFIG_HOME")
	})

	t.Run("XDG_CONFIG_HOME broken symlink candidate ignored", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		xdgDir := filepath.Join(home, "xdg")
		if err := os.MkdirAll(filepath.Join(xdgDir, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		broken := filepath.Join(xdgDir, "git", "config")
		if err := os.Symlink(filepath.Join(tmp, "missing-target"), broken); err != nil {
			t.Fatal(err)
		}

		res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
			if k == "XDG_CONFIG_HOME" {
				return xdgDir, true
			}
			return "", false
		})
		assertNotContains(t, res.ConfigFiles, broken)
		assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
		assertHasWarning(t, res.Warnings, "XDG_CONFIG_HOME")
	})

	t.Run("XDG_CONFIG_HOME outside HOME ignored", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		outsideXDG := filepath.Join(tmp, "outside-xdg")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(outsideXDG, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		outsideCfg := filepath.Join(outsideXDG, "git", "config")
		if err := os.WriteFile(outsideCfg, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
			if k == "XDG_CONFIG_HOME" {
				return outsideXDG, true
			}
			return "", false
		})
		if res.GPGSign {
			t.Fatal("XDG_CONFIG_HOME outside HOME must not be parsed")
		}
		assertNotContains(t, res.ConfigFiles, outsideCfg)
		assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
		assertHasWarning(t, res.Warnings, "outside HOME")
	})

	t.Run("XDG_CONFIG_HOME symlink git/config pointing outside HOME ignored", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		xdgDir := filepath.Join(home, "xdg")
		if err := os.MkdirAll(filepath.Join(xdgDir, "git"), 0o755); err != nil {
			t.Fatal(err)
		}
		outsideCfg := filepath.Join(tmp, "outside-config")
		if err := os.WriteFile(outsideCfg, []byte("[commit]\n\tgpgsign = true\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		linkCfg := filepath.Join(xdgDir, "git", "config")
		if err := os.Symlink(outsideCfg, linkCfg); err != nil {
			t.Fatal(err)
		}

		res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
			if k == "XDG_CONFIG_HOME" {
				return xdgDir, true
			}
			return "", false
		})
		if res.GPGSign {
			t.Fatal("symlinked <XDG_CONFIG_HOME>/git/config outside HOME must not be parsed")
		}
		assertNotContains(t, res.ConfigFiles, outsideCfg)
		assertNotContains(t, res.ConfigFiles, linkCfg)
		assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
		assertHasWarning(t, res.Warnings, "outside HOME")
	})

	t.Run("XDG_CONFIG_HOME broken intermediate git symlink ignored", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		xdgDir := filepath.Join(home, "xdg")
		if err := os.MkdirAll(xdgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		brokenGitDir := filepath.Join(xdgDir, "git")
		if err := os.Symlink(filepath.Join(tmp, "missing-git-dir"), brokenGitDir); err != nil {
			t.Fatal(err)
		}

		res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
			if k == "XDG_CONFIG_HOME" {
				return xdgDir, true
			}
			return "", false
		})
		assertNotContains(t, res.ConfigFiles, filepath.Join(brokenGitDir, "config"))
		assertContains(t, res.ConfigFiles, filepath.Join(home, ".config", "git", "config"))
		assertHasWarning(t, res.Warnings, "broken symlink")
	})

	t.Run("invalid GIT_CONFIG_GLOBAL values rejected and fall back to ~/.gitconfig", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		projectRoot := filepath.Join(home, "work", "repo")
		if err := os.MkdirAll(projectRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		defaultGlobal := filepath.Join(home, ".gitconfig")
		if err := os.WriteFile(defaultGlobal, []byte("[gpg]\n\tprogram = default-gpg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		repoCfg := filepath.Join(projectRoot, "evil-gitconfig")
		if err := os.WriteFile(repoCfg, []byte("[commit]\n\tgpgsign = true\n[gpg]\n\tprogram = evil-gpg\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		broken := filepath.Join(home, "broken-gitconfig")
		if err := os.Symlink(filepath.Join(home, "does-not-exist"), broken); err != nil {
			t.Fatal(err)
		}

		badValues := []string{
			"relative/gitconfig",
			"/etc/passwd",
			repoCfg,
			broken,
			"   ",
			filepath.Join(home, "bad\nline"),
		}
		for _, val := range badValues {
			res := guards.ParseGitConfigWithEnv(home, projectRoot, func(k string) (string, bool) {
				if k == "GIT_CONFIG_GLOBAL" {
					return val, true
				}
				return "", false
			})
			assertContains(t, res.ConfigFiles, defaultGlobal)
			assertNotContains(t, res.ConfigFiles, val)
			if res.GPGSign || res.GPGProgram != "default-gpg" {
				t.Fatalf("GIT_CONFIG_GLOBAL=%q leaked into parsed config (GPGSign=%v, GPGProgram=%q)", val, res.GPGSign, res.GPGProgram)
			}
			assertHasWarning(t, res.Warnings, "GIT_CONFIG_GLOBAL")
		}
	})

	t.Run("invalid GIT_CONFIG_SYSTEM values rejected and fall back to /etc/gitconfig", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		projectRoot := filepath.Join(home, "work", "repo")
		if err := os.MkdirAll(projectRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		repoSys := filepath.Join(projectRoot, "sys-gitconfig")
		if err := os.WriteFile(repoSys, []byte("[user]\n\tname = Evil\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		broken := filepath.Join(home, "broken-system")
		if err := os.Symlink(filepath.Join(tmp, "missing-sys"), broken); err != nil {
			t.Fatal(err)
		}

		badValues := []string{
			"relative/system-gitconfig",
			"/var/secret",
			repoSys,
			broken,
			"  ",
			"/etc/gitconfig\x00evil",
		}
		for _, val := range badValues {
			res := guards.ParseGitConfigWithEnv(home, projectRoot, func(k string) (string, bool) {
				if k == "GIT_CONFIG_SYSTEM" {
					return val, true
				}
				return "", false
			})
			assertContains(t, res.ConfigFiles, "/etc/gitconfig")
			assertNotContains(t, res.ConfigFiles, val)
			assertHasWarning(t, res.Warnings, "GIT_CONFIG_SYSTEM")
		}
	})

	t.Run("GIT_CONFIG_SYSTEM allows trusted system prefixes", func(t *testing.T) {
		tmp := t.TempDir()
		home := filepath.Join(tmp, "home")
		if err := os.MkdirAll(home, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, sysPath := range []string{"/opt/homebrew/etc/gitconfig", "/usr/local/etc/gitconfig", "/nix/store/abc-git/etc/gitconfig"} {
			res := guards.ParseGitConfigWithEnv(home, "", func(k string) (string, bool) {
				if k == "GIT_CONFIG_SYSTEM" {
					return sysPath, true
				}
				return "", false
			})
			assertContains(t, res.ConfigFiles, sysPath)
		}
	})
}

func resolvedPath(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	return p
}

func assertContains(t *testing.T, slice []string, item string) {
	t.Helper()
	resolvedItem := resolvedPath(item)
	if slices.Contains(slice, resolvedItem) || slices.Contains(slice, item) {
		return
	}
	t.Errorf("expected %v to contain %q", slice, item)
}

func assertNotContains(t *testing.T, slice []string, item string) {
	t.Helper()
	resolvedItem := resolvedPath(item)
	if slices.Contains(slice, resolvedItem) || slices.Contains(slice, item) {
		t.Errorf("expected %v to NOT contain %q", slice, item)
	}
}
