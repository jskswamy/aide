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

func TestAideControlGuard_Metadata(t *testing.T) {
	g := guards.AideControlGuard()
	if g.Name() != "aide-control" {
		t.Errorf("Name() = %q, want aide-control", g.Name())
	}
	if g.Type() != "always" {
		t.Errorf("Type() = %q, want always", g.Type())
	}
	if g.Description() == "" {
		t.Error("expected non-empty Description()")
	}
}

func TestAideControlGuard_NilContext(t *testing.T) {
	res := guards.AideControlGuard().Rules(nil)
	if len(res.Rules) != 0 || len(res.Protected) != 0 || len(res.WriteProtected) != 0 {
		t.Errorf("expected empty GuardResult for nil ctx, got %+v", res)
	}
}

func TestAideControlGuard_EmptyHomeDirStillProtectsAideYAML(t *testing.T) {
	res := guards.AideControlGuard().Rules(&seatbelt.Context{
		ProjectRoot:  "/repo/wt",
		MainWorktree: "/repo/main",
	})
	if len(res.Protected) != 0 {
		t.Errorf("expected no Protected paths without HomeDir, got %v", res.Protected)
	}
	for _, want := range []string{"/repo/wt/.aide.yaml", "/repo/main/.aide.yaml"} {
		if !slices.Contains(res.WriteProtected, want) {
			t.Errorf("WriteProtected = %v, missing %q", res.WriteProtected, want)
		}
	}
	out := renderTestRules(res.Rules)
	if !strings.Contains(out, `(deny file-write* (literal "/repo/wt/.aide.yaml"))`) {
		t.Errorf("missing literal write-deny for ProjectRoot .aide.yaml:\n%s", out)
	}
	if !strings.Contains(out, `(deny file-write* (literal "/repo/main/.aide.yaml"))`) {
		t.Errorf("missing literal write-deny for MainWorktree .aide.yaml:\n%s", out)
	}
}

func TestAideControlGuard_DefaultPathsAndXDGOverrides(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	xdgState := filepath.Join(t.TempDir(), "xdg-state")
	xdgData := filepath.Join(t.TempDir(), "xdg-data")
	xdgConfig := filepath.Join(t.TempDir(), "xdg-config")

	ctx := &seatbelt.Context{
		HomeDir:     home,
		ProjectRoot: "/proj",
		Env: []string{
			"XDG_STATE_HOME=" + xdgState,
			"XDG_DATA_HOME=" + xdgData,
			"XDG_CONFIG_HOME=" + xdgConfig,
		},
	}
	res := guards.AideControlGuard().Rules(ctx)
	out := renderTestRules(res.Rules)

	// Full R/W denies: both XDG and legacy/default paths even when absent on disk.
	for _, rw := range []string{
		filepath.Join(xdgState, "aide"),
		filepath.Join(home, ".local/state/aide"),
		filepath.Join(xdgConfig, "aide/secrets"),
		filepath.Join(home, ".config/aide/secrets"),
	} {
		if !slices.Contains(res.Protected, rw) {
			t.Errorf("Protected missing %q (got %v)", rw, res.Protected)
		}
		if !strings.Contains(out, `(deny file-read-data (subpath "`+rw+`"))`) {
			t.Errorf("missing file-read-data deny for %q:\n%s", rw, out)
		}
		if !strings.Contains(out, `(deny file-write* (subpath "`+rw+`"))`) {
			t.Errorf("missing file-write* deny for %q:\n%s", rw, out)
		}
	}

	// Unix-socket outbound & bind denies on aide state dirs (blocks ctl/<pid>/api.sock at Seatbelt layer).
	for _, stateDir := range []string{
		filepath.Join(xdgState, "aide"),
		filepath.Join(home, ".local/state/aide"),
	} {
		if !strings.Contains(out, `(deny network-outbound (remote unix-socket (subpath "`+stateDir+`")))`) {
			t.Errorf("missing unix-socket outbound deny for %q:\n%s", stateDir, out)
		}
		if !strings.Contains(out, `(deny network-bind (local unix-socket (subpath "`+stateDir+`")))`) {
			t.Errorf("missing unix-socket bind deny for %q:\n%s", stateDir, out)
		}
	}

	// Write-only denies: XDG + default data/config dirs + .aide.yaml.
	for _, wo := range []string{
		filepath.Join(xdgData, "aide"),
		filepath.Join(home, ".local/share/aide"),
		filepath.Join(xdgConfig, "aide"),
		filepath.Join(home, ".config/aide"),
	} {
		if !slices.Contains(res.WriteProtected, wo) {
			t.Errorf("WriteProtected missing %q (got %v)", wo, res.WriteProtected)
		}
		if !strings.Contains(out, `(deny file-write* (subpath "`+wo+`"))`) {
			t.Errorf("missing file-write* deny for %q:\n%s", wo, out)
		}
		if strings.Contains(out, `(deny file-read-data (subpath "`+wo+`"))`) {
			t.Errorf("write-only path %q should NOT be in file-read-data deny:\n%s", wo, out)
		}
	}
}

func TestAideControlGuard_SymlinkedRepoAndAideYAML(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	realRepo := filepath.Join(base, "real-repo")
	realMain := filepath.Join(base, "real-main")
	linkRepo := filepath.Join(base, "link-repo")
	linkMain := filepath.Join(base, "link-main")
	extYAML := filepath.Join(base, "outside.yaml")
	for _, d := range []string{realRepo, realMain} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(extYAML, []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realRepo, linkRepo); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realMain, linkMain); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(extYAML, filepath.Join(realRepo, ".aide.yaml")); err != nil {
		t.Fatal(err)
	}

	// Absent .aide.yaml under symlinked MainWorktree + symlinked .aide.yaml under symlinked ProjectRoot.
	res := guards.AideControlGuard().Rules(&seatbelt.Context{
		HomeDir:      filepath.Join(base, "home"),
		ProjectRoot:  linkRepo,
		MainWorktree: linkMain,
	})

	for _, want := range []string{
		filepath.Join(linkRepo, ".aide.yaml"),
		filepath.Join(realRepo, ".aide.yaml"),
		extYAML,
		filepath.Join(linkMain, ".aide.yaml"),
		filepath.Join(realMain, ".aide.yaml"),
	} {
		if !slices.Contains(res.WriteProtected, want) {
			t.Errorf("WriteProtected = %v, missing %q", res.WriteProtected, want)
		}
	}
}

func TestAideControlGuard_TrimsWhitespaceInXDGEnv(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	xdgState := filepath.Join(t.TempDir(), "xdg-state")
	xdgData := filepath.Join(t.TempDir(), "xdg-data")
	xdgConfig := filepath.Join(t.TempDir(), "xdg-config")

	ctx := &seatbelt.Context{
		HomeDir:     home,
		ProjectRoot: "/proj",
		Env: []string{
			"XDG_STATE_HOME= " + xdgState + " ",
			"XDG_DATA_HOME=\t" + xdgData + "\t",
			"XDG_CONFIG_HOME=  " + xdgConfig + "  ",
		},
	}
	res := guards.AideControlGuard().Rules(ctx)

	for _, rw := range []string{
		filepath.Join(xdgState, "aide"),
		filepath.Join(xdgConfig, "aide", "secrets"),
	} {
		if !slices.Contains(res.Protected, rw) {
			t.Errorf("Protected missing trimmed XDG path %q (got %v)", rw, res.Protected)
		}
	}
	for _, wo := range []string{
		filepath.Join(xdgData, "aide"),
		filepath.Join(xdgConfig, "aide"),
	} {
		if !slices.Contains(res.WriteProtected, wo) {
			t.Errorf("WriteProtected missing trimmed XDG path %q (got %v)", wo, res.WriteProtected)
		}
	}
}

func TestAideControlGuard_RejectsControlCharsInXDGEnv(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")

	for _, tc := range []struct {
		name   string
		suffix string
	}{
		{"newline", "\n(allow default)"},
		{"carriage return", "\r(allow default)"},
		{"nul", "\x00(allow default)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			badState := "/tmp/bad-state" + tc.suffix
			badData := "/tmp/bad-data" + tc.suffix
			badConfig := "/tmp/bad-config" + tc.suffix
			ctx := &seatbelt.Context{
				HomeDir:     home,
				ProjectRoot: "/proj",
				Env: []string{
					"XDG_STATE_HOME=" + badState,
					"XDG_DATA_HOME=" + badData,
					"XDG_CONFIG_HOME=" + badConfig,
				},
			}
			res := guards.AideControlGuard().Rules(ctx)
			out := renderTestRules(res.Rules)

			for _, bad := range []string{badState, badData, badConfig, "bad-state", "bad-data", "bad-config", "(allow default)"} {
				if strings.Contains(out, bad) {
					t.Errorf("rendered rules must not contain rejected XDG value %q:\n%s", bad, out)
				}
			}
			for _, rw := range []string{
				filepath.Join(home, ".local/state/aide"),
				filepath.Join(home, ".config/aide/secrets"),
			} {
				if !slices.Contains(res.Protected, rw) {
					t.Errorf("Protected missing fallback %q (got %v)", rw, res.Protected)
				}
			}
			for _, wo := range []string{
				filepath.Join(home, ".local/share/aide"),
				filepath.Join(home, ".config/aide"),
			} {
				if !slices.Contains(res.WriteProtected, wo) {
					t.Errorf("WriteProtected missing fallback %q (got %v)", wo, res.WriteProtected)
				}
			}
		})
	}
}

func TestAideControlGuard_LocalRunAideAndScratchExemption(t *testing.T) {
	home := t.TempDir()
	runDir := filepath.Join(home, ".local", "run", "aide")
	scratch := filepath.Join(runDir, "hq-123-deadbeef")

	// Normal session: ~/.local/run/aide is fully read+write+socket denied.
	normal := guards.AideControlGuard().Rules(&seatbelt.Context{HomeDir: home})
	normalOut := renderTestRules(normal.Rules)
	if !slices.Contains(normal.Protected, runDir) {
		t.Errorf("expected %q in Protected, got %v", runDir, normal.Protected)
	}
	if !strings.Contains(normalOut, `(deny network-outbound (remote unix-socket (subpath "`+runDir+`")))`) {
		t.Errorf("expected unix-socket deny for %q in normal session:\n%s", runDir, normalOut)
	}

	// ReadOnlyQuery session: ScratchDir is exempted while parent write and sibling subpaths stay denied.
	ro := guards.AideControlGuard().Rules(&seatbelt.Context{HomeDir: home, ScratchDir: scratch})
	roOut := renderTestRules(ro.Rules)
	if !slices.Contains(ro.Allowed, scratch) {
		t.Errorf("expected %q in Allowed, got %v", scratch, ro.Allowed)
	}
	if !strings.Contains(roOut, `(require-not (subpath "`+scratch+`"))`) {
		t.Errorf("expected require-not scratch exemption:\n%s", roOut)
	}
	if !strings.Contains(roOut, `(deny file-write* (literal "`+runDir+`"))`) {
		t.Errorf("expected parent runDir literal write deny:\n%s", roOut)
	}

	// Negative cases: ScratchDir equal to runDir, sibling prefix, outside runDir,
	// or symlink escaping runDir must fall back to full deny with no Allowed entry.
	escapeTarget := filepath.Join(home, "outside")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(escapeTarget, 0o700); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(runDir, "hq-escape")
	if err := os.Symlink(escapeTarget, escapeLink); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		name string
		path string
	}{
		{"equal-rundir", runDir},
		{"sibling-prefix", filepath.Join(home, ".local", "run", "aide-evil")},
		{"outside-rundir", escapeTarget},
		{"escaping-symlink", escapeLink},
	} {
		t.Run(bad.name, func(t *testing.T) {
			res := guards.AideControlGuard().Rules(&seatbelt.Context{HomeDir: home, ScratchDir: bad.path})
			if len(res.Allowed) != 0 {
				t.Errorf("%s: expected empty Allowed, got %v", bad.name, res.Allowed)
			}
			out := renderTestRules(res.Rules)
			if strings.Contains(out, "require-not") {
				t.Errorf("%s: expected no require-not carve-out:\n%s", bad.name, out)
			}
		})
	}
}
