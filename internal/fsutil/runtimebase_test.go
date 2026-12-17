package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestRuntimeBaseDir(t *testing.T) {
	tmp := os.TempDir()

	t.Run("unset returns TempDir", func(t *testing.T) {
		if got := runtimeBaseDir(""); got != tmp {
			t.Errorf("runtimeBaseDir(\"\") = %q, want %q", got, tmp)
		}
		if got := runtimeBaseDir("   "); got != tmp {
			t.Errorf("runtimeBaseDir(whitespace) = %q, want %q", got, tmp)
		}
	})

	t.Run("relative path returns TempDir", func(t *testing.T) {
		if got := runtimeBaseDir("relative/runtime"); got != tmp {
			t.Errorf("runtimeBaseDir(relative) = %q, want %q", got, tmp)
		}
	})

	t.Run("nonexistent path returns TempDir", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		if got := runtimeBaseDir(missing); got != tmp {
			t.Errorf("runtimeBaseDir(nonexistent) = %q, want %q", got, tmp)
		}
	})

	t.Run("regular file path returns TempDir", func(t *testing.T) {
		filePath := filepath.Join(t.TempDir(), "regular-file")
		if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := runtimeBaseDir(filePath); got != tmp {
			t.Errorf("runtimeBaseDir(file) = %q, want %q", got, tmp)
		}
	})

	t.Run("valid directory returns cleaned path", func(t *testing.T) {
		dir := t.TempDir()
		if got := runtimeBaseDir("  " + dir + "/  "); got != filepath.Clean(dir) {
			t.Errorf("runtimeBaseDir(valid) = %q, want %q", got, filepath.Clean(dir))
		}
	})

	t.Run("valid symlinked directory returns resolved path", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink test")
		}
		target := t.TempDir()
		link := filepath.Join(t.TempDir(), "sym-runtime")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		want, err := filepath.EvalSymlinks(target)
		if err != nil {
			t.Fatal(err)
		}
		if got := runtimeBaseDir(link); got != want {
			t.Errorf("runtimeBaseDir(symlink) = %q, want %q", got, want)
		}
		if got := runtimeBaseDir(link + "/"); got != want {
			t.Errorf("runtimeBaseDir(symlink with slash) = %q, want %q", got, want)
		}
	})

	t.Run("broken symlink returns TempDir", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix symlink test")
		}
		missingTarget := filepath.Join(t.TempDir(), "missing-target")
		brokenLink := filepath.Join(t.TempDir(), "broken-runtime")
		if err := os.Symlink(missingTarget, brokenLink); err != nil {
			t.Fatal(err)
		}
		if got := runtimeBaseDir(brokenLink); got != tmp {
			t.Errorf("runtimeBaseDir(broken symlink) = %q, want %q", got, tmp)
		}
	})

	t.Run("RuntimeBaseDir reads XDG_RUNTIME_DIR", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("XDG_RUNTIME_DIR", dir)
		if got := RuntimeBaseDir(); got != filepath.Clean(dir) {
			t.Errorf("RuntimeBaseDir() = %q, want %q", got, filepath.Clean(dir))
		}
		t.Setenv("XDG_RUNTIME_DIR", "")
		if got := RuntimeBaseDir(); got != os.TempDir() {
			t.Errorf("RuntimeBaseDir() = %q, want %q", got, os.TempDir())
		}
	})
}
