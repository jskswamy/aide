package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestIsNeutralProjectDir(t *testing.T) {
	home := t.TempDir()
	homeParent := filepath.Dir(home)
	normalRepo := filepath.Join(home, "repo")
	if err := os.MkdirAll(normalRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	linkToHome := filepath.Join(normalRepo, "home-link")
	if err := os.Symlink(home, linkToHome); err != nil {
		t.Fatal(err)
	}
	linkToTmp := filepath.Join(normalRepo, "tmp-link")
	if err := os.Symlink("/tmp", linkToTmp); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		dir  string
		want bool
	}{
		{"empty", "", false},
		{"whitespace", "   ", false},
		{"root", "/", true},
		{"home", home, true},
		{"home-parent", homeParent, true},
		{"os-tempdir", os.TempDir(), true},
		{"slash-tmp", "/tmp", true},
		{"symlink-to-home", linkToHome, true},
		{"symlink-to-tmp", linkToTmp, true},
		{"normal-repo-in-home", normalRepo, false},
		{"normal-subdir-in-tempdir", t.TempDir(), false},
	}
	if runtime.GOOS == "darwin" {
		cases = append(cases, struct {
			name string
			dir  string
			want bool
		}{"private-tmp", "/private/tmp", true})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsNeutralProjectDir(tc.dir, home); got != tc.want {
				t.Errorf("IsNeutralProjectDir(%q, %q) = %v, want %v", tc.dir, home, got, tc.want)
			}
		})
	}
}
