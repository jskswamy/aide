package config

import (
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

func TestConvenienceWrappers(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "/custom/config")

	t.Run("Dir", func(t *testing.T) {
		if got := Dir(); got != "/custom/config/aide" {
			t.Errorf("Dir() = %q, want /custom/config/aide", got)
		}
	})

	t.Run("SecretsDir", func(t *testing.T) {
		got := SecretsDir()
		if got != "/custom/config/aide/secrets" {
			t.Errorf("SecretsDir() = %q, want /custom/config/aide/secrets", got)
		}
	})

	t.Run("FilePath", func(t *testing.T) {
		got := FilePath()
		if got != "/custom/config/aide/config.yaml" {
			t.Errorf("FilePath() = %q, want /custom/config/aide/config.yaml", got)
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
