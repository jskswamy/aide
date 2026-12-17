package config

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestDirFrom(t *testing.T) {
	base := t.TempDir()
	got := DirFrom(base)
	want := filepath.Join(base, "aide")
	if got != want {
		t.Errorf("DirFrom(%q) = %q, want %q", base, got, want)
	}
}

func TestDir_Default(t *testing.T) {
	dir := Dir()
	if !filepath.IsAbs(dir) {
		t.Errorf("Dir() returned non-absolute path: %q", dir)
	}
	if filepath.Base(dir) != "aide" {
		t.Errorf("Dir() should end with 'aide', got %q", dir)
	}
}

func TestSecretsDirFrom(t *testing.T) {
	base := t.TempDir()
	got := SecretsDirFrom(base)
	want := filepath.Join(base, "aide", "secrets")
	if got != want {
		t.Errorf("SecretsDirFrom(%q) = %q, want %q", base, got, want)
	}
}

func TestFilePathFrom(t *testing.T) {
	base := t.TempDir()
	got := FilePathFrom(base)
	want := filepath.Join(base, "aide", "config.yaml")
	if got != want {
		t.Errorf("FilePathFrom(%q) = %q, want %q", base, got, want)
	}
}

func TestResolveSecretPathFrom_Relative(t *testing.T) {
	base := t.TempDir()
	got := ResolveSecretPathFrom(base, "personal.enc.yaml")
	want := filepath.Join(base, "aide", "secrets", "personal.enc.yaml")
	if got != want {
		t.Errorf("ResolveSecretPathFrom(%q, 'personal.enc.yaml') = %q, want %q", base, got, want)
	}
}

func TestResolveSecretPathFrom_BareName(t *testing.T) {
	base := t.TempDir()
	got := ResolveSecretPathFrom(base, "personal")
	want := filepath.Join(base, "aide", "secrets", "personal.enc.yaml")
	if got != want {
		t.Errorf("ResolveSecretPathFrom(%q, 'personal') = %q, want %q", base, got, want)
	}
}

func TestResolveSecretPathFrom_Absolute(t *testing.T) {
	got := ResolveSecretPathFrom("/tmp/xdg", "/custom/path/keys.yaml")
	want := "/custom/path/keys.yaml"
	if got != want {
		t.Errorf("ResolveSecretPathFrom should return absolute path as-is, got %q, want %q", got, want)
	}
}

func TestConfigHome(t *testing.T) {
	t.Run("with XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/custom/config")
		got := configHome()
		if got != "/custom/config" {
			t.Errorf("configHome() = %q, want /custom/config", got)
		}
	})

	t.Run("without XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "")
		got := configHome()
		if got == "" {
			t.Error("configHome() returned empty string")
		}
	})
}

func TestConvenienceWrappers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/custom/config")

	t.Run("SecretsDir", func(t *testing.T) {
		got := SecretsDir()
		if got == "" {
			t.Error("SecretsDir() returned empty string")
		}
	})

	t.Run("FilePath", func(t *testing.T) {
		got := FilePath()
		if got == "" {
			t.Error("FilePath() returned empty string")
		}
	})

	t.Run("ResolveSecretPath absolute", func(t *testing.T) {
		got := ResolveSecretPath("/abs/path.enc.yaml")
		if got != "/abs/path.enc.yaml" {
			t.Errorf("got %q, want /abs/path.enc.yaml", got)
		}
	})

	t.Run("ResolveSecretPath bare name", func(t *testing.T) {
		got := ResolveSecretPath("work")
		if !strings.HasSuffix(got, "work.enc.yaml") {
			t.Errorf("got %q, want suffix work.enc.yaml", got)
		}
	})
}

func TestConfigHome_IgnoresRelativeXDGConfigHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "relative/config")
	if got, want := configHome(), filepath.Join(home, ".config"); got != want {
		t.Errorf("configHome() = %q, want %q", got, want)
	}
}

func TestDirFrom_RejectsNonAbs(t *testing.T) {
	for _, base := range []string{"", "relative/path", "."} {
		if got := DirFrom(base); got != "" {
			t.Errorf("DirFrom(%q) = %q, want empty", base, got)
		}
		if got := SecretsDirFrom(base); got != "" {
			t.Errorf("SecretsDirFrom(%q) = %q, want empty", base, got)
		}
		if got := FilePathFrom(base); got != "" {
			t.Errorf("FilePathFrom(%q) = %q, want empty", base, got)
		}
		if got := ResolveSecretPathFrom(base, "work"); got != "" {
			t.Errorf("ResolveSecretPathFrom(%q, \"work\") = %q, want empty", base, got)
		}
	}
	if got := ResolveSecretPathFrom("", "/abs/work.enc.yaml"); got != "/abs/work.enc.yaml" {
		t.Errorf("ResolveSecretPathFrom(\"\", \"/abs/work.enc.yaml\") = %q, want /abs/work.enc.yaml", got)
	}
}

func TestConfigHome_FailClosed(t *testing.T) {
	errNoHome := errors.New("no home")
	errFn := func() (string, error) { return "", errNoHome }
	relFn := func() (string, error) { return "relative/home", nil }

	t.Run("absolute XDG_CONFIG_HOME wins when HOME unset", func(t *testing.T) {
		t.Setenv("HOME", "")
		t.Setenv("XDG_CONFIG_HOME", "/custom/xdg")
		if got := configHome(); got != "/custom/xdg" {
			t.Errorf("configHome() = %q, want /custom/xdg", got)
		}
	})

	t.Run("relative XDG_CONFIG_HOME falls back to home/.config even when HOME env unset if homeFn succeeds", func(t *testing.T) {
		t.Setenv("HOME", "")
		home := t.TempDir()
		got := configHomeFrom("relative/xdg", func() (string, error) { return home, nil }, errFn)
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("configHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to absolute HOME env when homeFn fails", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		got := configHomeFrom("", errFn, errFn)
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("configHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to passwdHomeFn when homeFn and HOME fail", func(t *testing.T) {
		t.Setenv("HOME", "")
		home := t.TempDir()
		got := configHomeFrom("", errFn, func() (string, error) { return home, nil })
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("configHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("returns empty when all resolvers fail or return non-absolute paths", func(t *testing.T) {
		t.Setenv("HOME", "")
		if got := configHomeFrom("", errFn, errFn); got != "" {
			t.Errorf("configHomeFrom(all error) = %q, want empty", got)
		}
		t.Setenv("HOME", "relative/env")
		if got := configHomeFrom("relative/xdg", relFn, relFn); got != "" {
			t.Errorf("configHomeFrom(all relative) = %q, want empty", got)
		}
	})
}

func TestLoad_RejectsNonAbs(t *testing.T) {
	for _, dir := range []string{"", "relative/dir", "."} {
		if _, err := Load(dir, ""); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("Load(%q, \"\") = %v, want error mentioning absolute", dir, err)
		}
		if _, err := LoadQuiet(dir, ""); err == nil || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("LoadQuiet(%q, \"\") = %v, want error mentioning absolute", dir, err)
		}
	}
}
