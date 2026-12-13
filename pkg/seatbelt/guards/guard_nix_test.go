package guards_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func TestGuard_Nix_Metadata(t *testing.T) {
	g := guards.NixGuard()
	if g.Name() != "nix" {
		t.Errorf("Name() = %q, want %q", g.Name(), "nix")
	}
	if g.Type() != "opt-in" {
		t.Errorf("Type() = %q, want %q", g.Type(), "opt-in")
	}
	if g.Description() == "" {
		t.Error("Description() must be non-empty")
	}
}

func TestGuard_Nix_DaemonSocketAndLinuxPaths(t *testing.T) {
	g := guards.NixGuard()
	res := g.Rules(&seatbelt.Context{
		HomeDir:     "/Users/alice",
		ProjectRoot: "/Users/alice/source/org/repo",
	})

	if !slices.Contains(res.Writable, "/nix/var/nix/daemon-socket/socket") {
		t.Errorf("expected daemon socket in Writable, got %v", res.Writable)
	}
	for _, want := range []string{
		"/etc/nix",
		"/etc/static/nix",
		"/nix/var/nix/db",
		"/nix/var/nix/profiles",
		"/nix/var/nix/gcroots",
		"/nix/var/nix/temproots",
		"/Users/alice/.config/nix",
		"/Users/alice/.config/nixpkgs",
		"/Users/alice/.nix-defexpr",
	} {
		if !slices.Contains(res.Readable, want) {
			t.Errorf("expected %q in Readable, got %v", want, res.Readable)
		}
	}
	// /nix/var/nix itself MUST NOT be in Readable (would overmount daemon socket in bwrap).
	if slices.Contains(res.Readable, "/nix/var/nix") {
		t.Errorf("/nix/var/nix must not be in Readable (bwrap overmount hazard): %v", res.Readable)
	}

	out := renderTestRules(res.Rules)
	if !strings.Contains(out, `(allow network-outbound`) || !strings.Contains(out, `(remote unix-socket (path-literal "/nix/var/nix/daemon-socket/socket"))`) {
		t.Errorf("expected Seatbelt daemon socket allow rule; got:\n%s", out)
	}
}

func TestGuard_Nix_AncestorsAndXDG(t *testing.T) {
	tests := []struct {
		name           string
		ctx            *seatbelt.Context
		wantLiterals   []string
		forbidLiterals []string
		forbidSubpaths []string
		wantSubpaths   []string
	}{
		{
			name: "deep workspace under home",
			ctx: &seatbelt.Context{
				HomeDir:     "/Users/alice",
				ProjectRoot: "/Users/alice/source/github.com/org/repo",
			},
			wantLiterals: []string{
				`(literal "/Users/alice/.config")`,
				`(literal "/Users/alice/source")`,
				`(literal "/Users/alice/source/github.com")`,
				`(literal "/Users/alice/source/github.com/org")`,
			},
			forbidLiterals: []string{
				`(literal "/")`,
				`(literal "/Users")`,
				`(literal "/Users/alice")`,
				`(literal "/Users/alice/source/github.com/org/repo")`,
			},
			forbidSubpaths: []string{
				`(subpath "/Users/alice/.config")`,
				`(subpath "/Users/alice/source")`,
				`(subpath "/Users/alice/source/github.com/org")`,
			},
			wantSubpaths: []string{
				`(subpath "/Users/alice/.config/nix")`,
				`(subpath "/Users/alice/.config/nixpkgs")`,
				`(subpath "/Users/alice/.nix-defexpr")`,
			},
		},
		{
			name: "external volume workspace and linked worktree",
			ctx: &seatbelt.Context{
				HomeDir:      "/Users/alice",
				ProjectRoot:  "/Volumes/Work/org/wt-feat",
				MainWorktree: "/Volumes/Work/org/main-repo",
			},
			wantLiterals: []string{
				`(literal "/Volumes")`,
				`(literal "/Volumes/Work")`,
				`(literal "/Volumes/Work/org")`,
			},
			forbidSubpaths: []string{
				`(subpath "/Volumes")`,
				`(subpath "/Volumes/Work/org")`,
			},
		},
		{
			name: "custom XDG_CONFIG_HOME outside home",
			ctx: &seatbelt.Context{
				HomeDir:     "/Users/alice",
				ProjectRoot: "/Users/alice/repo",
				Env:         []string{"XDG_CONFIG_HOME=/Volumes/Dotfiles/xdg/cfg"},
			},
			wantLiterals: []string{
				`(literal "/Volumes")`,
				`(literal "/Volumes/Dotfiles")`,
				`(literal "/Volumes/Dotfiles/xdg")`,
				`(literal "/Volumes/Dotfiles/xdg/cfg")`,
				`(literal "/Users/alice/.config")`,
			},
			wantSubpaths: []string{
				`(subpath "/Volumes/Dotfiles/xdg/cfg/nix")`,
				`(subpath "/Volumes/Dotfiles/xdg/cfg/nixpkgs")`,
				`(subpath "/Users/alice/.config/nix")`,
				`(subpath "/Users/alice/.config/nixpkgs")`,
			},
			forbidSubpaths: []string{
				`(subpath "/Volumes/Dotfiles/xdg/cfg")`,
				`(subpath "/Users/alice/.config")`,
			},
		},
		{
			name: "empty HomeDir does not emit relative .config",
			ctx: &seatbelt.Context{
				HomeDir:     "",
				ProjectRoot: "/opt/work/proj",
			},
			wantLiterals: []string{
				`(literal "/opt")`,
				`(literal "/opt/work")`,
			},
			forbidLiterals: []string{
				`(literal ".config")`,
			},
			forbidSubpaths: []string{
				`(subpath ".config/nix")`,
				`(subpath ".config/nixpkgs")`,
			},
		},
	}

	g := guards.NixGuard()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			res := g.Rules(tc.ctx)
			out := renderTestRules(res.Rules)

			for _, lit := range tc.wantLiterals {
				if !strings.Contains(out, lit) {
					t.Errorf("expected %s in rules:\n%s", lit, out)
				}
			}
			for _, lit := range tc.forbidLiterals {
				if strings.Contains(out, lit) {
					t.Errorf("unexpected %s in rules:\n%s", lit, out)
				}
			}
			for _, sub := range tc.wantSubpaths {
				if !strings.Contains(out, sub) {
					t.Errorf("expected %s in rules:\n%s", sub, out)
				}
			}
			for _, sub := range tc.forbidSubpaths {
				if strings.Contains(out, sub) {
					t.Errorf("unexpected %s in rules:\n%s", sub, out)
				}
			}
		})
	}
}

func TestGuard_Nix_SymlinkedProjectAndNixpkgs(t *testing.T) {
	base := t.TempDir()
	realBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}

	home := filepath.Join(realBase, "home")
	realRepo := filepath.Join(realBase, "real-root", "org", "repo")
	linkParent := filepath.Join(home, "links")
	linkRepo := filepath.Join(linkParent, "repo")
	realNixpkgs := filepath.Join(home, "dotfiles", "nixpkgs")
	cfgNixpkgs := filepath.Join(home, ".config", "nixpkgs")

	for _, d := range []string{realRepo, linkParent, realNixpkgs, filepath.Dir(cfgNixpkgs)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatalf("symlink repo: %v", err)
	}
	if err := os.Symlink(realNixpkgs, cfgNixpkgs); err != nil {
		t.Fatalf("symlink nixpkgs: %v", err)
	}

	g := guards.NixGuard()
	res := g.Rules(&seatbelt.Context{
		HomeDir:     home,
		ProjectRoot: linkRepo,
	})
	out := renderTestRules(res.Rules)

	// Both logical and resolved ancestors must appear as literals.
	for _, want := range []string{
		`(literal "` + linkParent + `")`,
		`(literal "` + filepath.Dir(realRepo) + `")`,
		`(subpath "` + cfgNixpkgs + `")`,
		`(subpath "` + realNixpkgs + `")`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %s in rules:\n%s", want, out)
		}
	}
}
