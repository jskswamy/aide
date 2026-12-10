package context

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestResolve_SingleRemoteMatch(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "claude",
			},
		},
		DefaultContext: "work",
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context name 'work', got %q", rc.Name)
	}
	if rc.Context.Agent != "claude" {
		t.Errorf("expected agent 'claude', got %q", rc.Context.Agent)
	}
	if rc.MatchReason == "" {
		t.Error("expected non-empty MatchReason")
	}
}

func TestResolve_SpecificRemoteBeatsWildcard(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"broad": {
				Match: []config.MatchRule{
					{Remote: "github.com/*"},
				},
				Agent: "broad-agent",
			},
			"specific": {
				Match: []config.MatchRule{
					{Remote: "github.com/jskswamy/*"},
				},
				Agent: "specific-agent",
			},
		},
		DefaultContext: "broad",
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/jskswamy/aide"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "specific" {
		t.Errorf("expected context 'specific', got %q", rc.Name)
	}
}

func TestResolve_PathMatchBeatsRemoteMatch(t *testing.T) {
	cwd := t.TempDir()
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"remote-ctx": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "remote-agent",
			},
			"path-ctx": {
				Match: []config.MatchRule{
					{Path: cwd},
				},
				Agent: "path-agent",
			},
		},
		DefaultContext: "remote-ctx",
	}

	rc, err := Resolve(cfg, cwd, originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "path-ctx" {
		t.Errorf("expected context 'path-ctx', got %q", rc.Name)
	}
}

func TestResolve_LongerPatternBeatsShort(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home directory")
	}
	// Use a cwd under home that would match both patterns
	cwd := filepath.Join(home, "work", "org", "project")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"short": {
				Match: []config.MatchRule{
					{Path: "~/work/*"},
				},
				Agent: "short-agent",
			},
			"long": {
				Match: []config.MatchRule{
					{Path: "~/work/org/*"},
				},
				Agent: "long-agent",
			},
		},
		DefaultContext: "short",
	}

	rc, err := Resolve(cfg, cwd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "long" {
		t.Errorf("expected context 'long' (longer pattern), got %q", rc.Name)
	}
}

func TestResolve_FallbackToDefault(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/other-org/*"},
				},
				Agent: "work-agent",
			},
			"personal": {
				Agent: "personal-agent",
				Env:   map[string]string{"KEY": "val"},
			},
		},
		DefaultContext: "personal",
	}

	rc, err := Resolve(cfg, "/tmp/unmatched", originRemote("github.com/unmatched/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "personal" {
		t.Errorf("expected default context 'personal', got %q", rc.Name)
	}
	if rc.Context.Agent != "personal-agent" {
		t.Errorf("expected agent 'personal-agent', got %q", rc.Context.Agent)
	}
}

func TestResolve_ProjectOverrideMergesEnvAdditively(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "base-agent",
				Env:   map[string]string{"A": "1", "SHARED": "global"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Env: map[string]string{"B": "2", "SHARED": "override"},
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Context.Env["A"] != "1" {
		t.Errorf("expected env A=1 from context, got %q", rc.Context.Env["A"])
	}
	if rc.Context.Env["B"] != "2" {
		t.Errorf("expected env B=2 from override, got %q", rc.Context.Env["B"])
	}
	if rc.Context.Env["SHARED"] != "override" {
		t.Errorf("expected env SHARED=override (override wins), got %q", rc.Context.Env["SHARED"])
	}
}

func TestResolve_ProjectOverrideReplacesAgent(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "original-agent",
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Agent: "overridden-agent",
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Context.Agent != "overridden-agent" {
		t.Errorf("expected agent 'overridden-agent', got %q", rc.Context.Agent)
	}
}

func TestResolve_NoProjectOverride(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent:  "work-agent",
				Secret: "work",
			},
		},
		DefaultContext: "work",
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Context.Agent != "work-agent" {
		t.Errorf("expected agent 'work-agent', got %q", rc.Context.Agent)
	}
	if rc.Context.Secret != "work" {
		t.Errorf("expected secret 'work', got %q", rc.Context.Secret)
	}
}

func TestResolve_NoMatchNoDefault(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Remote: "github.com/specific-org/*"},
				},
				Agent: "work-agent",
			},
		},
		// No DefaultContext set
	}

	_, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/other-org/repo"))
	if err == nil {
		t.Fatal("expected error when no match and no default, got nil")
	}
}

func TestResolve_ExactPathBeatsGlobPath(t *testing.T) {
	cwd := t.TempDir()
	parent := filepath.Dir(cwd)

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"glob-ctx": {
				Match: []config.MatchRule{
					{Path: parent + "/*"},
				},
				Agent: "glob-agent",
			},
			"exact-ctx": {
				Match: []config.MatchRule{
					{Path: cwd},
				},
				Agent: "exact-agent",
			},
		},
		DefaultContext: "glob-ctx",
	}

	rc, err := Resolve(cfg, cwd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "exact-ctx" {
		t.Errorf("expected exact path context 'exact-ctx', got %q", rc.Name)
	}
}

func TestResolve_RemoteExactBeatsRemoteGlob(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"glob-ctx": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "glob-agent",
			},
			"exact-ctx": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/repo"},
				},
				Agent: "exact-agent",
			},
		},
		DefaultContext: "glob-ctx",
	}

	rc, err := Resolve(cfg, "/tmp/somedir", originRemote("github.com/org/repo"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "exact-ctx" {
		t.Errorf("expected exact remote context 'exact-ctx', got %q", rc.Name)
	}
}

// TestResolve_ExactRemoteBeatsRecursivePathGlob locks in the AIDE-30b fix:
// an exact remote URL is a stronger identity signal than a recursive '**'
// path glob, so it must outrank the path glob. Without this, a context bound
// to a unique repo URL is silently overridden by any catch-all path glob
// covering the checkout directory.
func TestResolve_ExactRemoteBeatsRecursivePathGlob(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home directory")
	}
	cwd := filepath.Join(home, "src-AIDE-30b", "acme", "widget-sim")
	remote := "ssh://git@github.com/acme/widget-sim.git"

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"acme": {
				Match: []config.MatchRule{
					{Remote: remote},
				},
				Agent: "acme-agent",
			},
			"work": {
				Match: []config.MatchRule{
					{Path: filepath.Join(home, "src-AIDE-30b", "acme", "**")},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, cwd, originRemote(remote))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "acme" {
		t.Errorf("expected 'acme' (exact remote URL more specific than recursive path glob), got %q", rc.Name)
	}
}

func TestResolve_RemoteURLForms_AllMatchSameCanonicalPattern(t *testing.T) {
	// A single canonical pattern should match all three interchangeable git
	// remote URL forms for the same repo.
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"acme": {
				Match: []config.MatchRule{
					{Remote: "github.com/acme/widget-sim"},
				},
				Agent: "claude",
			},
		},
	}

	cases := []struct {
		name      string
		remoteURL string
	}{
		{"ssh-scheme", "ssh://git@github.com/acme/widget-sim.git"},
		{"scp-style", "git@github.com:acme/widget-sim.git"},
		{"https", "https://github.com/acme/widget-sim.git"},
		{"https-no-suffix", "https://github.com/acme/widget-sim"},
		{"already-canonical", "github.com/acme/widget-sim"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := Resolve(cfg, "/tmp/somedir", originRemote(tc.remoteURL))
			if err != nil {
				t.Fatalf("unexpected error for %q: %v", tc.remoteURL, err)
			}
			if rc.Name != "acme" {
				t.Errorf("expected context 'acme' for remote %q, got %q", tc.remoteURL, rc.Name)
			}
		})
	}
}

func TestResolve_RemotePatternURLForms_AllMatchCanonicalRemote(t *testing.T) {
	// A pattern written in any URL form should match a remote in any URL form
	// for the same repo (both sides get canonicalized).
	patterns := []string{
		"ssh://git@github.com/acme/widget-sim.git",
		"git@github.com:acme/widget-sim.git",
		"https://github.com/acme/widget-sim.git",
		"github.com/acme/widget-sim",
	}

	for _, pattern := range patterns {
		t.Run("pattern="+pattern, func(t *testing.T) {
			cfg := &config.Config{
				Contexts: map[string]config.Context{
					"acme": {
						Match: []config.MatchRule{{Remote: pattern}},
						Agent: "claude",
					},
				},
			}
			rc, err := Resolve(cfg, "/tmp/somedir", originRemote("git@github.com:acme/widget-sim.git"))
			if err != nil {
				t.Fatalf("unexpected error for pattern %q: %v", pattern, err)
			}
			if rc.Name != "acme" {
				t.Errorf("expected context 'acme' for pattern %q, got %q", pattern, rc.Name)
			}
		})
	}
}

func TestResolve_RemoteGlobPattern_MatchesURLForms(t *testing.T) {
	// Glob patterns in canonical form should still work against any URL form.
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{{Remote: "github.com/acme/*"}},
				Agent: "claude",
			},
		},
	}

	cases := []string{
		"ssh://git@github.com/acme/widget-sim.git",
		"git@github.com:acme/widget-sim.git",
		"https://github.com/acme/widget-sim.git",
		"github.com/acme/widget-sim",
	}
	for _, remoteURL := range cases {
		t.Run(remoteURL, func(t *testing.T) {
			rc, err := Resolve(cfg, "/tmp/somedir", originRemote(remoteURL))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rc.Name != "work" {
				t.Errorf("expected context 'work' for %q, got %q", remoteURL, rc.Name)
			}
		})
	}
}

func TestResolve_TildeExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("cannot determine home directory")
	}
	cwd := filepath.Join(home, "projects", "foo")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"tilde-ctx": {
				Match: []config.MatchRule{
					{Path: "~/projects/*"},
				},
				Agent: "tilde-agent",
			},
		},
		DefaultContext: "tilde-ctx",
	}

	rc, err := Resolve(cfg, cwd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "tilde-ctx" {
		t.Errorf("expected context 'tilde-ctx', got %q", rc.Name)
	}
}

func TestResolve_EmptyRemoteGraceful(t *testing.T) {
	cwd := t.TempDir()
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"remote-ctx": {
				Match: []config.MatchRule{
					{Remote: "github.com/org/*"},
				},
				Agent: "remote-agent",
			},
			"path-ctx": {
				Match: []config.MatchRule{
					{Path: cwd},
				},
				Agent: "path-agent",
			},
		},
		DefaultContext: "remote-ctx",
	}

	rc, err := Resolve(cfg, cwd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "path-ctx" {
		t.Errorf("expected path context when remote is empty, got %q", rc.Name)
	}
}

func TestResolve_ProjectOverrideReplacesMCPServers(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:      "work-agent",
				MCPServers: []string{"git", "context7"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			MCPServers: []string{"custom-server"},
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(rc.Context.MCPServers) != 1 || rc.Context.MCPServers[0] != "custom-server" {
		t.Errorf("expected MCPServers to be replaced with [custom-server], got %v", rc.Context.MCPServers)
	}
}

func TestResolve_ParentWalk_GlobMatchesFromSubdir(t *testing.T) {
	// Pattern acme/* should match when cwd is acme/repo/src/pkg
	// because the resolver walks up: src/pkg -> src -> repo (matches acme/*)
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	deep := filepath.Join(repo, "src", "pkg")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: parent + "/*"},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, deep, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context 'work' via parent walk, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_DoubleStarMatchesDeep(t *testing.T) {
	// Pattern parent/** should match cwd at any depth
	parent := t.TempDir()
	deep := filepath.Join(parent, "org", "repo", "src", "main")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: parent + "/**"},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, deep, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context 'work' via ** glob, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_ExactChildMatchFromSubdir(t *testing.T) {
	// Exact path match on a parent directory should work from a subdirectory
	parent := t.TempDir()
	repo := filepath.Join(parent, "repo")
	subdir := filepath.Join(repo, "src")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"exact": {
				Match: []config.MatchRule{
					{Path: repo},
				},
				Agent: "exact-agent",
			},
		},
	}

	rc, err := Resolve(cfg, subdir, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "exact" {
		t.Errorf("expected context 'exact' via parent walk, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_BaseOfGlobMatches(t *testing.T) {
	// When cwd IS the base directory of a glob pattern (e.g., cwd=/work
	// and pattern=/work/*), it should match. The user is at the root
	// of the context's scope.
	parent := t.TempDir()

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: parent + "/*"},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, parent, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context 'work' when cwd is glob base, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_BaseOfDoubleStarMatches(t *testing.T) {
	// cwd=/work with pattern=/work/** should also match
	parent := t.TempDir()

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: parent + "/**"},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, parent, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context 'work' when cwd is ** glob base, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_DoesNotMatchUnrelatedDir(t *testing.T) {
	// Pattern /foo/* should NOT match /bar/baz even with parent walking
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: "/foo/*"},
				},
				Agent: "work-agent",
			},
		},
	}

	_, err := Resolve(cfg, "/bar/baz/deep", nil)
	if err == nil {
		t.Fatal("expected error for unmatched path, got nil")
	}
}

func TestResolve_ParentWalk_DirectMatchStillWorks(t *testing.T) {
	// Existing behavior: cwd directly matches glob without needing parent walk
	parent := t.TempDir()
	child := filepath.Join(parent, "repo")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Match: []config.MatchRule{
					{Path: parent + "/*"},
				},
				Agent: "work-agent",
			},
		},
	}

	rc, err := Resolve(cfg, child, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("expected context 'work' via direct glob match, got %q", rc.Name)
	}
}

func TestResolve_ParentWalk_ExactMatchBeatsParentGlob(t *testing.T) {
	// If cwd has an exact match, it should beat a glob that matches a parent
	parent := t.TempDir()
	child := filepath.Join(parent, "repo")

	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"glob-ctx": {
				Match: []config.MatchRule{
					{Path: parent + "/*"},
				},
				Agent: "glob-agent",
			},
			"exact-ctx": {
				Match: []config.MatchRule{
					{Path: child},
				},
				Agent: "exact-agent",
			},
		},
	}

	// From a subdir of child, both could match:
	// - exact-ctx matches child (via parent walk)
	// - glob-ctx matches child (directly)
	// Exact should win due to higher specificity tier
	subdir := filepath.Join(child, "src")
	rc, err := Resolve(cfg, subdir, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "exact-ctx" {
		t.Errorf("expected exact match to beat glob via parent walk, got %q", rc.Name)
	}
}

func TestResolve_PreferencesFromGlobal(t *testing.T) {
	style := "boxed"
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "work-agent",
			},
		},
		DefaultContext: "work",
		Preferences:    &config.Preferences{InfoStyle: style},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Preferences.InfoStyle != "boxed" {
		t.Errorf("expected InfoStyle %q, got %q", "boxed", rc.Preferences.InfoStyle)
	}
}

func TestResolve_PreferencesProjectOverride(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "work-agent",
			},
		},
		DefaultContext: "work",
		Preferences:    &config.Preferences{InfoStyle: "boxed"},
		ProjectOverride: &config.ProjectOverride{
			Preferences: &config.Preferences{InfoStyle: "clean"},
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Preferences.InfoStyle != "clean" {
		t.Errorf("expected InfoStyle %q after project override, got %q", "clean", rc.Preferences.InfoStyle)
	}
}

func TestResolve_PreferencesDefaults(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "work-agent",
			},
		},
		DefaultContext: "work",
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Preferences.ShowInfo == nil || *rc.Preferences.ShowInfo != config.ShowInfoAlways {
		t.Errorf("expected ShowInfo=%q by default, got %v", config.ShowInfoAlways, rc.Preferences.ShowInfo)
	}
	if rc.Preferences.InfoStyle != "compact" {
		t.Errorf("expected InfoStyle %q by default, got %q", "compact", rc.Preferences.InfoStyle)
	}
	if rc.Preferences.InfoDetail != "normal" {
		t.Errorf("expected InfoDetail %q by default, got %q", "normal", rc.Preferences.InfoDetail)
	}
}

func TestResolve_ProjectOverrideYolo(t *testing.T) {
	f := false
	tr := true
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Yolo:  &tr,
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Yolo: &f,
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Context.Yolo == nil || *rc.Context.Yolo {
		t.Errorf("expected Yolo=false from project override, got %v", rc.Context.Yolo)
	}
}

func TestResolve_ProjectOverrideYoloNil_PreservesContext(t *testing.T) {
	tr := true
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Yolo:  &tr,
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Agent: "codex",
			// Yolo not set
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Context.Yolo == nil || !*rc.Context.Yolo {
		t.Errorf("expected Yolo=true preserved from context, got %v", rc.Context.Yolo)
	}
}

func TestResolve_ProjectOverrideCapabilities(t *testing.T) {
	cwd := t.TempDir()
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"docker"},
				Match:        []config.MatchRule{{Path: cwd}},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Capabilities: []string{"k8s", "aws"},
		},
	}
	rc, err := Resolve(cfg, cwd, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Additive merge: docker + k8s + aws
	if len(rc.Context.Capabilities) != 3 {
		t.Errorf("expected 3 capabilities from additive merge, got %d: %v",
			len(rc.Context.Capabilities), rc.Context.Capabilities)
	}
}

func TestResolve_ProjectOverrideCapabilities_Additive(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"docker"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Capabilities: []string{"k8s", "aws"},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	caps := rc.Context.Capabilities
	if len(caps) != 3 {
		t.Fatalf("expected 3 capabilities, got %d: %v", len(caps), caps)
	}
	want := map[string]bool{"docker": true, "k8s": true, "aws": true}
	for _, c := range caps {
		if !want[c] {
			t.Errorf("unexpected capability %q in %v", c, caps)
		}
	}
}

func TestResolve_ProjectOverrideCapabilities_Dedup(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"docker", "k8s"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Capabilities: []string{"k8s", "aws"},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	caps := rc.Context.Capabilities
	if len(caps) != 3 {
		t.Fatalf("expected 3 capabilities (deduped), got %d: %v", len(caps), caps)
	}
}

func TestResolve_ProjectOverrideDisabledCapabilities(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:        "claude",
				Capabilities: []string{"docker", "k8s"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Capabilities:         []string{"aws"},
			DisabledCapabilities: []string{"docker"},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	caps := rc.Context.Capabilities
	if len(caps) != 2 {
		t.Fatalf("expected 2 capabilities after disable, got %d: %v", len(caps), caps)
	}
	for _, c := range caps {
		if c == "docker" {
			t.Errorf("docker should be disabled, but found in %v", caps)
		}
	}
}

func TestResolve_ProjectOverrideSandbox_AdditiveExtra(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{Inline: &config.SandboxPolicy{
					DeniedExtra:   []string{"/etc/passwd"},
					ReadableExtra: []string{"/opt/tools"},
				}},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Sandbox: &config.SandboxPolicy{
				DeniedExtra:   []string{"/etc/shadow"},
				ReadableExtra: []string{"/opt/data"},
			},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inline := rc.Context.Sandbox.Inline
	if len(inline.DeniedExtra) != 2 {
		t.Errorf("expected 2 denied_extra (additive), got %v", inline.DeniedExtra)
	}
	if len(inline.ReadableExtra) != 2 {
		t.Errorf("expected 2 readable_extra (additive), got %v", inline.ReadableExtra)
	}
}

func TestResolve_ProjectOverrideSandbox_ReplaceBase(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{Inline: &config.SandboxPolicy{
					Writable: []string{"/tmp"},
					Network:  &config.NetworkPolicy{Mode: "none"},
				}},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Sandbox: &config.SandboxPolicy{
				Writable: []string{"/var/data"},
				Network:  &config.NetworkPolicy{Mode: "outbound"},
			},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inline := rc.Context.Sandbox.Inline
	if len(inline.Writable) != 1 || inline.Writable[0] != "/var/data" {
		t.Errorf("expected writable replaced to [/var/data], got %v", inline.Writable)
	}
	if inline.Network.Mode != "outbound" {
		t.Errorf("expected network mode 'outbound', got %q", inline.Network.Mode)
	}
}

func TestResolve_ProjectOverrideSandbox_ProfileExpanded(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent:   "claude",
				Sandbox: &config.SandboxRef{ProfileName: "strict"},
			},
		},
		Sandboxes: map[string]config.SandboxPolicy{
			"strict": {
				Writable: []string{"/tmp"},
				Readable: []string{"/usr"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Sandbox: &config.SandboxPolicy{
				ReadableExtra: []string{"/opt/data"},
			},
		},
	}
	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inline := rc.Context.Sandbox.Inline
	if inline == nil {
		t.Fatal("expected inline sandbox after profile expansion")
		return
	}
	if len(inline.Readable) != 1 || inline.Readable[0] != "/usr" {
		t.Errorf("expected base readable from profile, got %v", inline.Readable)
	}
	if len(inline.ReadableExtra) != 1 || inline.ReadableExtra[0] != "/opt/data" {
		t.Errorf("expected readable_extra merged, got %v", inline.ReadableExtra)
	}
}

func TestResolve_EqualScoresPickLexicallyFirstName(t *testing.T) {
	// Two contexts with identical rules score equally; the winner must not
	// depend on map iteration order.
	rule := []config.MatchRule{{Remote: "github.com/org/repo"}}
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"zeta":  {Match: rule, Agent: "z"},
			"alpha": {Match: rule, Agent: "a"},
			"mid":   {Match: rule, Agent: "m"},
			"beta":  {Match: rule, Agent: "b"},
		},
	}
	for i := 0; i < 50; i++ {
		rc, err := Resolve(cfg, "/tmp/somedir", originRemote("git@github.com:org/repo.git"))
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if rc.Name != "alpha" {
			t.Fatalf("iteration %d: tie resolved to %q, want lexically first %q", i, rc.Name, "alpha")
		}
	}
}

func TestResolve_RemoteRuleNormalization(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		remote  string
	}{
		{"uppercase host in rule", "GitHub.com/org/repo", "git@github.com:org/repo.git"},
		{"uppercase host in remote", "github.com/org/repo", "https://GitHub.com/org/repo.git"},
		{"trailing slash in rule", "github.com/org/repo/", "git@github.com:org/repo.git"},
		{"trailing slash in remote", "github.com/org/repo", "https://github.com/org/repo/"},
		{"uppercase host glob", "GitHub.com/org/*", "https://github.com/org/repo.git"},
		{"port rule in URL form", "ssh://git@git.example.com:2222/org/repo.git", "ssh://git@git.example.com:2222/org/repo.git"},
		{"port rule in normalized form", "git.example.com:2222/org/repo", "ssh://git@git.example.com:2222/org/repo.git"},
		{"credentials in remote", "github.com/org/repo", "https://user:s3cret@github.com/org/repo.git"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Contexts: map[string]config.Context{
					"work": {Match: []config.MatchRule{{Remote: tc.pattern}}},
				},
			}
			rc, err := Resolve(cfg, "/tmp/somedir", originRemote(tc.remote))
			if err != nil {
				t.Fatalf("rule %q did not match remote %q: %v", tc.pattern, tc.remote, err)
			}
			if rc.Name != "work" {
				t.Errorf("got %q, want work", rc.Name)
			}
		})
	}
}

func TestResolve_PortDistinguishesRepositories(t *testing.T) {
	// A host-only rule no longer matches the same path served on another port.
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Match: []config.MatchRule{{Remote: "git.example.com/org/repo"}}},
		},
	}
	if rc, err := Resolve(cfg, "/tmp/somedir", originRemote("ssh://git@git.example.com:2222/org/repo.git")); err == nil {
		t.Errorf("expected no match across ports, got %q", rc.Name)
	}
}

func TestResolve_NoMatchErrorOmitsCredentials(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Match: []config.MatchRule{{Remote: "github.com/other/*"}}},
		},
	}
	_, err := Resolve(cfg, "/tmp/somedir", originRemote("https://user:s3cret@github.com/org/repo.git"))
	if err == nil {
		t.Fatal("expected no-match error")
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error leaks credentials: %v", err)
	}
	if !strings.Contains(err.Error(), "github.com/org/repo") {
		t.Errorf("error should name the normalized remote: %v", err)
	}
}

// originRemote returns a RemoteLookup whose only remote is the default one.
func originRemote(url string) RemoteLookup {
	return staticRemotes(map[string]string{DefaultRemoteName: url})
}

// staticRemotes returns a RemoteLookup backed by a fixed name→URL map.
func staticRemotes(urls map[string]string) RemoteLookup {
	return func(name string) string {
		if name == "" {
			name = DefaultRemoteName
		}
		return urls[name]
	}
}

func TestResolve_RemoteNameSelectsRemote(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"upstream-work": {Match: []config.MatchRule{
				{Remote: "github.com/upstream/repo", RemoteName: "upstream"},
			}},
		},
		DefaultContext: "fallback",
	}
	cfg.Contexts["fallback"] = config.Context{}

	cases := []struct {
		name    string
		remotes map[string]string
		want    string
	}{
		{"matches upstream remote", map[string]string{
			"origin":   "git@github.com:me/repo.git",
			"upstream": "https://github.com/upstream/repo.git",
		}, "upstream-work"},
		{"ignores origin with the same URL", map[string]string{
			"origin": "https://github.com/upstream/repo.git",
		}, "fallback"},
		{"ignores other remotes", map[string]string{
			"origin":   "https://github.com/upstream/repo.git",
			"upstream": "https://github.com/someone-else/repo.git",
		}, "fallback"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rc, err := Resolve(cfg, "/tmp/somedir", staticRemotes(tc.remotes))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rc.Name != tc.want {
				t.Errorf("got %q, want %q", rc.Name, tc.want)
			}
		})
	}
}

func TestResolve_RulesWithoutRemoteNameUseOrigin(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Match: []config.MatchRule{{Remote: "github.com/org/repo"}}},
		},
	}
	var asked []string
	lookup := func(name string) string {
		asked = append(asked, name)
		if name == DefaultRemoteName {
			return "git@github.com:org/repo.git"
		}
		return ""
	}
	rc, err := Resolve(cfg, "/tmp/somedir", lookup)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "work" {
		t.Errorf("got %q, want work", rc.Name)
	}
	for _, name := range asked {
		if name != DefaultRemoteName {
			t.Errorf("looked up remote %q, want only %q", name, DefaultRemoteName)
		}
	}
}

func TestResolve_PathRulesDoNotQueryRemotes(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Match: []config.MatchRule{{Path: "/tmp/somedir"}}},
		},
	}
	lookup := func(name string) string {
		t.Errorf("unexpected remote lookup %q for a path-only config", name)
		return ""
	}
	if _, err := Resolve(cfg, "/tmp/somedir", lookup); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestResolve_MatchReasonOmitsCredentials(t *testing.T) {
	cases := []struct {
		name    string
		pattern string
		remote  string
		want    string
	}{
		{"exact https rule with token", "https://ghp_TOKEN@github.com/org/repo.git",
			"git@github.com:org/repo.git", "exact remote match: github.com/org/repo"},
		{"exact scp rule with password", "user:s3cret@github.com:org/repo.git",
			"git@github.com:org/repo.git", "exact remote match: github.com/org/repo"},
		{"glob rule with token", "https://ghp_TOKEN@github.com/org/*",
			"https://ghp_TOKEN@github.com/org/repo", "remote match: https://github.com/org/*"},
		{"plain glob unchanged", "github.com/org/*",
			"git@github.com:org/repo.git", "remote match: github.com/org/*"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{
				Contexts: map[string]config.Context{
					"work": {Match: []config.MatchRule{{Remote: tc.pattern}}},
				},
			}
			rc, err := Resolve(cfg, "/tmp/somedir", originRemote(tc.remote))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if rc.MatchReason != tc.want {
				t.Errorf("MatchReason = %q, want %q", rc.MatchReason, tc.want)
			}
			for _, secret := range []string{"ghp_TOKEN", "s3cret"} {
				if strings.Contains(rc.MatchReason, secret) {
					t.Errorf("MatchReason leaks %q: %q", secret, rc.MatchReason)
				}
			}
		})
	}
}

func TestResolve_HostGlobDoesNotMatchOtherPort(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {Match: []config.MatchRule{{Remote: "git.example.com/*"}}},
		},
	}
	if rc, err := Resolve(cfg, "/tmp/somedir", originRemote("ssh://git@git.example.com:2222/org/repo.git")); err == nil {
		t.Errorf("host glob matched a non-default port, got %q", rc.Name)
	}
	cfg.Contexts["work"] = config.Context{Match: []config.MatchRule{{Remote: "git.example.com:2222/*"}}}
	if _, err := Resolve(cfg, "/tmp/somedir", originRemote("ssh://git@git.example.com:2222/org/repo.git")); err != nil {
		t.Errorf("host:port glob should match: %v", err)
	}
}

func TestScoreRule_Tiers(t *testing.T) {
	cwd := "/Users/dev/source/github.com/acme/payments"
	remotes := func(name string) string {
		if name == "origin" {
			return "github.com/acme/payments"
		}
		return ""
	}

	pathExact := config.MatchRule{Path: cwd}
	remoteExact := config.MatchRule{Remote: "github.com/acme/payments"}
	pathGlob := config.MatchRule{Path: "/Users/dev/source/*"}
	remoteGlob := config.MatchRule{Remote: "github.com/acme/*"}
	nonMatch := config.MatchRule{Remote: "github.com/other/*"}

	sPathExact := ScoreRule(&pathExact, cwd, remotes)
	sRemoteExact := ScoreRule(&remoteExact, cwd, remotes)
	sPathGlob := ScoreRule(&pathGlob, cwd, remotes)
	sRemoteGlob := ScoreRule(&remoteGlob, cwd, remotes)
	sNonMatch := ScoreRule(&nonMatch, cwd, remotes)

	if sPathExact <= sRemoteExact || sRemoteExact <= sPathGlob || sPathGlob <= sRemoteGlob || sRemoteGlob <= 0 {
		t.Fatalf("expected tier ordering pathExact(%d) > remoteExact(%d) > pathGlob(%d) > remoteGlob(%d) > 0",
			sPathExact, sRemoteExact, sPathGlob, sRemoteGlob)
	}
	if sNonMatch != 0 {
		t.Fatalf("expected non-matching rule score 0, got %d", sNonMatch)
	}
}

func TestCanonicalizeRemotePattern(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"git@github.com:Acme/Repo.git", "github.com/Acme/Repo"},
		{"https://token@GitHub.com/acme/repo.git/", "github.com/acme/repo"},
		{"GitHub.com/acme/*/", "github.com/acme/*"},
		{"GitHub.com/acme/team/*", "github.com/acme/team/*"},
	}
	for _, tc := range cases {
		if got := CanonicalizeRemotePattern(tc.in); got != tc.want {
			t.Errorf("CanonicalizeRemotePattern(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestResolve_FallbackToBuiltinDefaultWhenDefaultContextUnset(t *testing.T) {
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"default": {Agent: "claude"},
			"work": {
				Agent: "codex",
				Match: []config.MatchRule{{Path: "/work/only"}},
			},
		},
	}

	rc, err := Resolve(cfg, "/unmatched/dir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc.Name != "default" || rc.Source != SourceDefault || rc.Context.Agent != "claude" {
		t.Errorf("got Name=%q Source=%q Agent=%q, want default / SourceDefault / claude", rc.Name, rc.Source, rc.Context.Agent)
	}

	cfg.DefaultContext = "work"
	rc2, err := Resolve(cfg, "/unmatched/dir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rc2.Name != "work" || rc2.Source != SourceDefault || rc2.Context.Agent != "codex" {
		t.Errorf("got Name=%q Source=%q Agent=%q, want work / SourceDefault / codex", rc2.Name, rc2.Source, rc2.Context.Agent)
	}
}

func TestResolve_ProjectOverrideSandbox_CleanEnvLockAndEnvSanitization(t *testing.T) {
	yes, no := true, false
	cfg := &config.Config{
		Contexts: map[string]config.Context{
			"work": {
				Agent: "claude",
				Sandbox: &config.SandboxRef{
					ProfileName: "strict",
				},
			},
		},
		Sandboxes: map[string]config.SandboxPolicy{
			"strict": {
				CleanEnv: &yes,
				EnvAllow: []string{"PROFILE_ONLY", "HERDR_*"},
				EnvDeny:  []string{"PROFILE_DENY"},
			},
		},
		DefaultContext: "work",
		ProjectOverride: &config.ProjectOverride{
			Sandbox: &config.SandboxPolicy{
				CleanEnv: &no, // must NOT weaken true -> false
				EnvAllow: []string{"REPO_SAFE", "SOPS_*", "ANTHROPIC_*", "AWS_PROFILE", "TMUX", "*"},
				EnvDeny:  []string{"REPO_DENY_*"},
			},
		},
	}

	rc, err := Resolve(cfg, "/tmp/somedir", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	inline := rc.Context.Sandbox.Inline
	if inline.CleanEnv == nil || !*inline.CleanEnv {
		t.Fatalf("CleanEnv = %v, want true (project override cannot weaken true -> false)", inline.CleanEnv)
	}
	wantAllow := []string{"PROFILE_ONLY", "HERDR_*", "REPO_SAFE"}
	if !slices.Equal(inline.EnvAllow, wantAllow) {
		t.Errorf("EnvAllow = %v, want %v", inline.EnvAllow, wantAllow)
	}
	wantDeny := []string{"PROFILE_DENY", "REPO_DENY_*"}
	if !slices.Equal(inline.EnvDeny, wantDeny) {
		t.Errorf("EnvDeny = %v, want %v", inline.EnvDeny, wantDeny)
	}
	// Mutating resolved sandbox must not mutate Config.Sandboxes["strict"].
	inline.EnvAllow[0] = "MUTATED"
	if cfg.Sandboxes["strict"].EnvAllow[0] != "PROFILE_ONLY" {
		t.Errorf("Config.Sandboxes[strict] mutated in place: %v", cfg.Sandboxes["strict"].EnvAllow)
	}
}

func TestResolve_ProjectOverrideSandbox_Disabled(t *testing.T) {
	t.Run("project override sandbox false disables active profile sandbox", func(t *testing.T) {
		cfg := &config.Config{
			Contexts: map[string]config.Context{
				"work": {
					Agent:   "claude",
					Sandbox: &config.SandboxRef{ProfileName: "strict"},
				},
			},
			Sandboxes: map[string]config.SandboxPolicy{
				"strict": {Readable: []string{"/usr"}},
			},
			DefaultContext: "work",
			ProjectOverride: &config.ProjectOverride{
				Sandbox: &config.SandboxPolicy{Disabled: true},
			},
		}
		rc, err := Resolve(cfg, "/tmp/somedir", nil)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if rc.Context.Sandbox == nil || !rc.Context.Sandbox.Disabled || rc.Context.Sandbox.Inline != nil {
			t.Fatalf("Sandbox = %+v, want Disabled=true and Inline=nil", rc.Context.Sandbox)
		}
	})

	t.Run("base sandbox Disabled stays disabled when project override sets fields", func(t *testing.T) {
		cfg := &config.Config{
			Contexts: map[string]config.Context{
				"work": {
					Agent:   "claude",
					Sandbox: &config.SandboxRef{Disabled: true},
				},
			},
			DefaultContext: "work",
			ProjectOverride: &config.ProjectOverride{
				Sandbox: &config.SandboxPolicy{ReadableExtra: []string{"/opt/data"}},
			},
		}
		rc, err := Resolve(cfg, "/tmp/somedir", nil)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if rc.Context.Sandbox == nil || !rc.Context.Sandbox.Disabled || rc.Context.Sandbox.Inline != nil {
			t.Fatalf("Sandbox = %+v, want Disabled=true and Inline=nil", rc.Context.Sandbox)
		}
	})

	t.Run("base sandbox profile none stays disabled when project override sets fields", func(t *testing.T) {
		cfg := &config.Config{
			Contexts: map[string]config.Context{
				"work": {
					Agent:   "claude",
					Sandbox: &config.SandboxRef{ProfileName: "none"},
				},
			},
			DefaultContext: "work",
			ProjectOverride: &config.ProjectOverride{
				Sandbox: &config.SandboxPolicy{ReadableExtra: []string{"/opt/data"}},
			},
		}
		rc, err := Resolve(cfg, "/tmp/somedir", nil)
		if err != nil {
			t.Fatalf("Resolve() error = %v", err)
		}
		if rc.Context.Sandbox == nil || rc.Context.Sandbox.ProfileName != "none" || rc.Context.Sandbox.Inline != nil {
			t.Fatalf("Sandbox = %+v, want ProfileName=none and Inline=nil", rc.Context.Sandbox)
		}
	})
}
