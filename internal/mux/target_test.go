package mux

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/sessionctl"
)

func seedLiveSessionMeta(t *testing.T, stateDir string, m sessionctl.Meta) {
	t.Helper()
	st, err := sessionctl.ProcessStartTime(m.PID)
	if err != nil {
		t.Fatalf("ProcessStartTime(%d): %v", m.PID, err)
	}
	m.SchemaVersion = sessionctl.SchemaVersion
	m.StartTime = st
	if m.Socket == "" {
		m.Socket = sessionctl.SocketPath(stateDir, m.PID)
	}
	dir := sessionctl.InstanceDir(stateDir, m.PID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal meta: %v", err)
	}
	if err := os.WriteFile(sessionctl.MetaPath(stateDir, m.PID), raw, 0o600); err != nil {
		t.Fatalf("write meta.json: %v", err)
	}
}

func startSleepProc(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start sleep: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})
	return cmd.Process.Pid
}

func TestResolveTarget_PrecedenceAndAllPaneFields(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repoA := t.TempDir()
	repoB := t.TempDir()

	pid1 := startSleepProc(t)
	pid2 := startSleepProc(t)

	seedLiveSessionMeta(t, stateDir, sessionctl.Meta{
		PID:           pid1,
		AideSessionID: "sess-1",
		CWD:           repoA,
		ProjectRoot:   repoA,
		Harness:       "claude",
		Panes: sessionctl.Panes{
			RexBlock:    "block:rex-1",
			HerdrPane:   "hp-1",
			TmuxPane:    "%101",
			WeztermPane: "wz-1",
			ZellijPane:  "zj-1",
			KittyWindow: "kt-1",
		},
	})
	seedLiveSessionMeta(t, stateDir, sessionctl.Meta{
		PID:           pid2,
		AideSessionID: "sess-2",
		CWD:           repoB,
		ProjectRoot:   repoB,
		Harness:       "codex",
		Panes: sessionctl.Panes{
			RexBlock: "block:rex-2",
			TmuxPane: "%102",
		},
	})

	// 1. PID wins over conflicting RexBlock/Pane/CWD.
	got, err := ResolveTarget(stateDir, repoB, TargetQuery{
		PID:      pid1,
		RexBlock: "block:rex-2",
		Pane:     "%102",
		CWD:      repoB,
	})
	if err != nil || got.PID != pid1 {
		t.Fatalf("PID precedence got (%+v, %v), want pid=%d", got, err, pid1)
	}

	// 2. RexBlock wins over Pane/CWD.
	got, err = ResolveTarget(stateDir, repoA, TargetQuery{
		RexBlock: "block:rex-2",
		Pane:     "%101",
		CWD:      repoA,
	})
	if err != nil || got.PID != pid2 {
		t.Fatalf("RexBlock precedence got (%+v, %v), want pid=%d", got, err, pid2)
	}

	// 3. --pane matches every one of the 6 mux fields.
	for _, pane := range []string{"block:rex-1", "hp-1", "%101", "wz-1", "zj-1", "kt-1"} {
		m, perr := ResolveTarget(stateDir, "", TargetQuery{Pane: pane})
		if perr != nil || m.PID != pid1 {
			t.Errorf("--pane %q got (%+v, %v), want pid=%d", pane, m, perr, pid1)
		}
	}

	// 4. --cwd and callerCWD fallback match project_root.
	if m, derr := ResolveTarget(stateDir, "", TargetQuery{CWD: repoB}); derr != nil || m.PID != pid2 {
		t.Errorf("--cwd repoB got (%+v, %v), want pid=%d", m, derr, pid2)
	}
	if m, derr := ResolveTarget(stateDir, repoA, TargetQuery{}); derr != nil || m.PID != pid1 {
		t.Errorf("callerCWD repoA got (%+v, %v), want pid=%d", m, derr, pid1)
	}
}

func TestResolveTarget_SymlinkAndGitProjectRootAutoMatch(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	root := t.TempDir()
	repo := filepath.Join(root, "real-repo")
	sub := filepath.Join(repo, "sub", "pkg")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	gitInit := exec.Command("git", "init", repo)
	if out, err := gitInit.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	linkRepo := filepath.Join(root, "link-repo")
	if err := os.Symlink(repo, linkRepo); err != nil {
		t.Fatal(err)
	}

	pid := startSleepProc(t)
	seedLiveSessionMeta(t, stateDir, sessionctl.Meta{
		PID:           pid,
		AideSessionID: "sess-git",
		CWD:           repo,
		ProjectRoot:   repo,
		Harness:       "claude",
	})

	// Caller in symlinked subdirectory should resolve to the session's project_root.
	got, err := ResolveTarget(stateDir, filepath.Join(linkRepo, "sub", "pkg"), TargetQuery{})
	if err != nil || got.PID != pid {
		t.Fatalf("symlink subdir match got (%+v, %v), want pid=%d", got, err, pid)
	}
}

func TestResolveTarget_ErrorsAndAmbiguityListsPIDsAndAllPanes(t *testing.T) {
	t.Parallel()
	stateDir := t.TempDir()
	repo := t.TempDir()

	if _, err := ResolveTarget(stateDir, repo, TargetQuery{PID: -1}); err == nil {
		t.Error("expected error for negative PID")
	}
	if _, err := ResolveTarget(stateDir, repo, TargetQuery{PID: 999998}); err == nil {
		t.Error("expected error for missing PID")
	}
	if _, err := ResolveTarget(stateDir, repo, TargetQuery{Pane: "%missing"}); err == nil {
		t.Error("expected error for missing pane")
	}
	if _, err := ResolveTarget(stateDir, repo, TargetQuery{}); err == nil {
		t.Error("expected error for 0 sessions")
	}

	pid1 := startSleepProc(t)
	pid2 := startSleepProc(t)
	seedLiveSessionMeta(t, stateDir, sessionctl.Meta{
		PID:           pid1,
		AideSessionID: "amb-1",
		CWD:           repo,
		ProjectRoot:   repo,
		Harness:       "claude",
		Panes: sessionctl.Panes{
			TmuxPane:    "%101",
			RexBlock:    "block:amb1",
			KittyWindow: "kt-11",
		},
	})
	seedLiveSessionMeta(t, stateDir, sessionctl.Meta{
		PID:           pid2,
		AideSessionID: "amb-2",
		CWD:           repo,
		ProjectRoot:   repo,
		Harness:       "codex",
		Panes: sessionctl.Panes{
			TmuxPane:    "%102",
			HerdrPane:   "hp-22",
			WeztermPane: "wz-22",
			ZellijPane:  "zj-22",
		},
	})

	_, err := ResolveTarget(stateDir, repo, TargetQuery{})
	if err == nil {
		t.Fatal("expected ambiguity error, got nil")
	}
	msg := err.Error()
	for _, want := range []string{
		strconv.Itoa(pid1),
		strconv.Itoa(pid2),
		"claude",
		"codex",
		"%101",
		"%102",
		"block:amb1",
		"kt-11",
		"hp-22",
		"wz-22",
		"zj-22",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("ambiguity error missing %q:\n%s", want, msg)
		}
	}
}
