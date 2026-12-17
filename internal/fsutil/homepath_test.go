package fsutil_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/jskswamy/aide/internal/fsutil"
)

func TestExpandHomeWithExplicitHome(t *testing.T) {
	cases := []struct {
		name string
		in   string
		home string
		want string
	}{
		{"tilde slash prefix", "~/Documents", "/Users/alice", "/Users/alice/Documents"},
		{"trailing slash preserved", "~/work/", "/Users/alice", "/Users/alice/work/"},
		{"lone tilde", "~", "/Users/alice", "/Users/alice"},
		{"absolute path passthrough", "/usr/local/bin", "/Users/alice", "/usr/local/bin"},
		{"relative path passthrough", "relative/path", "/Users/alice", "relative/path"},
		{"tilde mid-path is not expanded", "/foo/~/bar", "/Users/alice", "/foo/~/bar"},
		{"empty path passthrough", "", "/Users/alice", ""},
		{"tilde no slash with name passthrough", "~user", "/Users/alice", "~user"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fsutil.ExpandHome(tc.in, tc.home)
			if got != tc.want {
				t.Errorf("ExpandHome(%q, %q) = %q, want %q", tc.in, tc.home, got, tc.want)
			}
		})
	}
}

func TestExpandHomeFallsBackToUserHomeDir(t *testing.T) {
	want, err := os.UserHomeDir()
	if err != nil {
		t.Skip("os.UserHomeDir unavailable")
	}
	got := fsutil.ExpandHome("~/foo", "")
	if got != want+"/foo" {
		t.Errorf("ExpandHome(~/foo, \"\") = %q, want %q", got, want+"/foo")
	}
	got = fsutil.ExpandHome("~", "")
	if got != want {
		t.Errorf("ExpandHome(~, \"\") = %q, want %q", got, want)
	}
}

func TestCollapseHome(t *testing.T) {
	cases := []struct {
		name string
		in   string
		home string
		want string
	}{
		{"replaces home with tilde", "/Users/alice/work", "/Users/alice", "~/work"},
		{"replaces all occurrences", "see /Users/alice and /Users/alice/x", "/Users/alice", "see ~ and ~/x"},
		{"empty home is passthrough", "/Users/alice/x", "", "/Users/alice/x"},
		{"no occurrence is unchanged", "/var/log", "/Users/alice", "/var/log"},
		{"empty string", "", "/Users/alice", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fsutil.CollapseHome(tc.in, tc.home)
			if got != tc.want {
				t.Errorf("CollapseHome(%q, %q) = %q, want %q", tc.in, tc.home, got, tc.want)
			}
		})
	}
}

func TestTilde(t *testing.T) {
	cases := []struct {
		name, path, home, want string
	}{
		{"under home", "/Users/alice/.claude-work", "/Users/alice", "~/.claude-work"},
		{"nested", "/Users/alice/.pi/agent", "/Users/alice", "~/.pi/agent"},
		{"home itself is unchanged", "/Users/alice", "/Users/alice", "/Users/alice"},
		{"sibling prefix is not under home", "/Users/alice-other/x", "/Users/alice", "/Users/alice-other/x"},
		{"outside home", "/opt/x", "/Users/alice", "/opt/x"},
		{"empty home", "/Users/alice/x", "", "/Users/alice/x"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsutil.Tilde(tc.path, tc.home); got != tc.want {
				t.Errorf("Tilde(%q, %q) = %q, want %q", tc.path, tc.home, got, tc.want)
			}
		})
	}
}

func TestXDG(t *testing.T) {
	cases := []struct {
		name, value, home, want string
	}{
		{"absolute value wins", "/xdg/state", "/home/u", "/xdg/state"},
		{"whitespace-padded absolute value is trimmed and cleaned", "  /xdg/state/  ", "/home/u", "/xdg/state"},
		{"unset falls back under home", "", "/home/u", "/home/u/.local/state"},
		{"whitespace-padded home is trimmed and cleaned", "", "  /home/u/  ", "/home/u/.local/state"},
		{"relative value is ignored", "rel/state", "/home/u", "/home/u/.local/state"},
		{"unset value with empty home returns empty", "", "", ""},
		{"relative value with empty home returns empty", "rel/state", "", ""},
		{"unset value with relative home returns empty", "", "rel/home", ""},
		{"relative value with relative home returns empty", "rel/state", "rel/home", ""},
		{"value with newline falls back to home", "/xdg/state\n(allow default)", "/home/u", "/home/u/.local/state"},
		{"value with carriage return falls back to home", "/xdg/state\rfoo", "/home/u", "/home/u/.local/state"},
		{"value with NUL falls back to home", "/xdg/state\x00foo", "/home/u", "/home/u/.local/state"},
		{"home with newline returns empty", "", "/home/u\nfoo", ""},
		{"home with carriage return returns empty", "", "/home/u\rfoo", ""},
		{"home with NUL returns empty", "", "/home/u\x00foo", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := fsutil.XDG(tc.value, tc.home, ".local/state"); got != tc.want {
				t.Errorf("XDG(%q, %q) = %q, want %q", tc.value, tc.home, got, tc.want)
			}
		})
	}
}

func TestConfigHome(t *testing.T) {
	t.Run("with XDG_CONFIG_HOME", func(t *testing.T) {
		t.Setenv("XDG_CONFIG_HOME", "/custom/config")
		if got := fsutil.ConfigHome(); got != "/custom/config" {
			t.Errorf("ConfigHome() = %q, want /custom/config", got)
		}
	})

	t.Run("ignores relative XDG_CONFIG_HOME", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_CONFIG_HOME", "relative/config")
		if got, want := fsutil.ConfigHome(), filepath.Join(home, ".config"); got != want {
			t.Errorf("ConfigHome() = %q, want %q", got, want)
		}
	})
}

func TestConfigHomeFrom(t *testing.T) {
	errNoHome := errors.New("no home")
	errFn := func() (string, error) { return "", errNoHome }
	relFn := func() (string, error) { return "relative/home", nil }

	t.Run("trims whitespace around absolute XDG_CONFIG_HOME", func(t *testing.T) {
		if got := fsutil.ConfigHomeFrom("  /custom/xdg/  ", "", errFn, errFn); got != "/custom/xdg" {
			t.Errorf("ConfigHomeFrom() = %q, want /custom/xdg", got)
		}
	})

	t.Run("relative XDG falls back to trimmed homeFn", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.ConfigHomeFrom("relative/xdg", "", func() (string, error) { return " " + home + " ", nil }, errFn)
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("ConfigHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to explicit envHome when homeFn fails", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.ConfigHomeFrom("", " "+home+" ", errFn, errFn)
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("ConfigHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to passwdHomeFn when homeFn and envHome fail", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.ConfigHomeFrom("", "", errFn, func() (string, error) { return " " + home + " ", nil })
		want := filepath.Join(home, ".config")
		if got != want {
			t.Errorf("ConfigHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("returns empty when all resolvers fail or return non-absolute paths", func(t *testing.T) {
		if got := fsutil.ConfigHomeFrom("", "", errFn, errFn); got != "" {
			t.Errorf("ConfigHomeFrom(all error) = %q, want empty", got)
		}
		if got := fsutil.ConfigHomeFrom("relative/xdg", "relative/env", relFn, relFn); got != "" {
			t.Errorf("ConfigHomeFrom(all relative) = %q, want empty", got)
		}
	})
}

func TestDataHome(t *testing.T) {
	t.Run("with XDG_DATA_HOME", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", "/custom/data")
		if got := fsutil.DataHome(); got != "/custom/data" {
			t.Errorf("DataHome() = %q, want /custom/data", got)
		}
	})

	t.Run("ignores relative XDG_DATA_HOME", func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("XDG_DATA_HOME", "relative/data")
		if got, want := fsutil.DataHome(), filepath.Join(home, ".local", "share"); got != want {
			t.Errorf("DataHome() = %q, want %q", got, want)
		}
	})
}

func TestDataHomeFrom(t *testing.T) {
	errNoHome := errors.New("no home")
	errFn := func() (string, error) { return "", errNoHome }
	relFn := func() (string, error) { return "relative/home", nil }

	t.Run("trims whitespace around absolute XDG_DATA_HOME", func(t *testing.T) {
		if got := fsutil.DataHomeFrom("  /custom/xdg/  ", "", errFn, errFn); got != "/custom/xdg" {
			t.Errorf("DataHomeFrom() = %q, want /custom/xdg", got)
		}
	})

	t.Run("relative XDG falls back to trimmed homeFn", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.DataHomeFrom("relative/xdg", "", func() (string, error) { return " " + home + " ", nil }, errFn)
		want := filepath.Join(home, ".local", "share")
		if got != want {
			t.Errorf("DataHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to explicit envHome when homeFn fails", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.DataHomeFrom("", " "+home+" ", errFn, errFn)
		want := filepath.Join(home, ".local", "share")
		if got != want {
			t.Errorf("DataHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("falls back to passwdHomeFn when homeFn and envHome fail", func(t *testing.T) {
		home := t.TempDir()
		got := fsutil.DataHomeFrom("", "", errFn, func() (string, error) { return " " + home + " ", nil })
		want := filepath.Join(home, ".local", "share")
		if got != want {
			t.Errorf("DataHomeFrom() = %q, want %q", got, want)
		}
	})

	t.Run("returns empty when all resolvers fail or return non-absolute paths", func(t *testing.T) {
		if got := fsutil.DataHomeFrom("", "", errFn, errFn); got != "" {
			t.Errorf("DataHomeFrom(all error) = %q, want empty", got)
		}
		if got := fsutil.DataHomeFrom("relative/xdg", "relative/env", relFn, relFn); got != "" {
			t.Errorf("DataHomeFrom(all relative) = %q, want empty", got)
		}
	})
}
