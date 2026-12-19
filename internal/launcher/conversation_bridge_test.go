package launcher

import (
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/jskswamy/aide/internal/config"
)

func TestResolveOpenCodeDBPath_IgnoresAmbientOpencodeDB(t *testing.T) {
	home := t.TempDir()
	evilDB := filepath.Join(home, "evil", "opencode.db")
	t.Setenv("OPENCODE_DB", evilDB)

	// Shared profile: must resolve under XDG_DATA_HOME/opencode/opencode.db, never OPENCODE_DB.
	xdgData := filepath.Join(home, "xdg-data")
	sharedCtx := config.Context{Name: config.DefaultProfileName}
	gotShared := ResolveOpenCodeDBPath(sharedCtx, home, xdgData)
	wantShared := filepath.Join(xdgData, "opencode", "opencode.db")
	if gotShared != wantShared {
		t.Fatalf("shared ResolveOpenCodeDBPath = %q, want %q", gotShared, wantShared)
	}

	// XDG_DATA_HOME outside homeDir must be rejected on shared profile.
	outside := t.TempDir()
	if got := ResolveOpenCodeDBPath(sharedCtx, home, outside); got != "" {
		t.Fatalf("expected empty path when XDG_DATA_HOME escapes homeDir, got %q", got)
	}

	// Profile selecting a config dir uses <LaunchConfigDir("opencode")>/opencode.db.
	ocDir := filepath.Join(home, ".opencode-work")
	isolatedCtx := config.Context{
		Name:       "work",
		Profile:    "work",
		ConfigDirs: map[string]string{"opencode": ocDir},
	}
	gotIso := ResolveOpenCodeDBPath(isolatedCtx, home, xdgData)
	wantIso := filepath.Join(ocDir, "opencode.db")
	if gotIso != wantIso {
		t.Fatalf("isolated ResolveOpenCodeDBPath = %q, want %q", gotIso, wantIso)
	}
}

func TestProfileConversationStores_EligibilityAndDualClaudeRoot(t *testing.T) {
	home := t.TempDir()
	defaultCtx := config.Context{Name: config.DefaultProfileName}
	stores, skipped := ProfileConversationStores(nil, config.DefaultProfileName, defaultCtx, home)
	if len(skipped) != 0 {
		t.Fatalf("expected no skipped harnesses on default profile, got %v", skipped)
	}
	for _, h := range []string{"claude", "codex", "pi", "omp", "opencode", "agy"} {
		if _, ok := stores[h]; !ok {
			t.Errorf("missing store for %q on default profile", h)
		}
	}
	claudeDefault := filepath.Join(home, ".claude")
	if !slices.Contains(stores["claude"].Roots, claudeDefault) {
		t.Errorf("default claude roots %v missing %q", stores["claude"].Roots, claudeDefault)
	}

	workCtx := config.Context{Name: "work", Profile: "work"}
	workStores, workSkipped := ProfileConversationStores(nil, "work", workCtx, home)
	if _, ok := workStores["agy"]; ok {
		t.Fatalf("expected agy excluded on non-default profile")
	}
	if workSkipped["agy"] == "" {
		t.Fatalf("expected agy listed in skipped on non-default profile")
	}
}

func TestProfileStoreForHarness_AiderConfinement(t *testing.T) {
	home := t.TempDir()
	proj := filepath.Join(home, "repo")
	outside := filepath.Join(home, "outside.md")
	secretFile := filepath.Join(proj, "secret.md")
	if err := os.MkdirAll(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(outside, []byte("# aider chat started at 2026-12-01 10:00:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(secretFile, []byte("# aider chat started at 2026-12-01 10:00:00\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		DefaultContext: config.DefaultProfileName,
		NeverAllow:     []string{secretFile},
		Contexts: map[string]config.Context{
			config.DefaultProfileName: {Name: config.DefaultProfileName, Agent: "aider"},
		},
	}

	// Default history file inside projectRoot succeeds.
	st := ProfileStoreForHarness(cfg, filepath.Join(home, ".config", "aide"), config.DefaultProfileName, cfg.Contexts[config.DefaultProfileName], "aider", proj, home, nil, nil)
	if len(st.Roots) != 1 || st.Roots[0] != proj || st.HistoryFile != "" {
		t.Fatalf("unexpected default aider store: %+v", st)
	}

	// Relative history file inside projectRoot succeeds.
	stRel := ProfileStoreForHarness(cfg, filepath.Join(home, ".config", "aide"), config.DefaultProfileName, cfg.Contexts[config.DefaultProfileName], "aider", proj, home, []string{"--chat-history-file", "custom.md"}, nil)
	if len(stRel.Roots) != 1 || stRel.HistoryFile != "custom.md" {
		t.Fatalf("unexpected relative aider store: %+v", stRel)
	}

	// Path escaping projectRoot degrades to empty Store{}.
	stEscape := ProfileStoreForHarness(cfg, filepath.Join(home, ".config", "aide"), config.DefaultProfileName, cfg.Contexts[config.DefaultProfileName], "aider", proj, home, []string{"--chat-history-file", outside}, nil)
	if len(stEscape.Roots) != 0 || stEscape.HistoryFile != "" {
		t.Fatalf("expected outside aider history rejected, got %+v", stEscape)
	}

	// Path blocked by never_allow degrades to empty Store{}.
	stBlocked := ProfileStoreForHarness(cfg, filepath.Join(home, ".config", "aide"), config.DefaultProfileName, cfg.Contexts[config.DefaultProfileName], "aider", proj, home, []string{"--chat-history-file", "secret.md"}, nil)
	if len(stBlocked.Roots) != 0 || stBlocked.HistoryFile != "" {
		t.Fatalf("expected never_allow aider history rejected, got %+v", stBlocked)
	}
}

func TestNewProfileWorkspaceFilter_ConcurrentMemoization(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(home, "repo")
	if err := os.MkdirAll(ws, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		DefaultContext: config.DefaultProfileName,
		Contexts: map[string]config.Context{
			config.DefaultProfileName: {Name: config.DefaultProfileName, Agent: "claude"},
		},
	}
	filter := NewProfileWorkspaceFilter(cfg, filepath.Join(home, ".config", "aide"), config.DefaultProfileName, home)
	if filter("") {
		t.Fatal("expected empty workspace rejected")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if !filter(ws) {
				t.Errorf("expected %q accepted", ws)
			}
			if filter(filepath.Join(home, "missing")) {
				t.Errorf("expected missing dir rejected")
			}
		}()
	}
	wg.Wait()
}
