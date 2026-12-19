package sessionhost

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/session"
)

func TestRelaunchTarget_ValidateFreshAndHandoffSource(t *testing.T) {
	validCases := []RelaunchTarget{
		{
			TargetCWD:    "/tmp/repo-b",
			Profile:      "work",
			Harness:      "claude",
			FreshSession: true,
		},
		{
			TargetCWD:    "/tmp/repo-b",
			Profile:      "work",
			Harness:      "codex",
			HandoffSource: &HandoffSource{
				Harness:   "claude",
				SessionID: "sess-claude-1",
				Workspace: "/tmp/repo-a",
			},
		},
		{
			TargetCWD: "/tmp/repo-b",
			Profile:   "default",
			Harness:   "claude",
			HandoffSource: &HandoffSource{
				Harness:   "agy",
				SessionID: "550e8400-e29b-41d4-a716-446655440000",
			},
		},
	}
	for _, rt := range validCases {
		if err := rt.Validate(); err != nil {
			t.Errorf("expected valid RelaunchTarget %+v, got error: %v", rt, err)
		}
	}

	invalidCases := []RelaunchTarget{
		{
			TargetCWD:    "/tmp/repo-b",
			Profile:      "work",
			Harness:      "claude",
			FreshSession: false,
		},
		{
			TargetCWD:    "/tmp/repo-b",
			Profile:      "work",
			Harness:      "claude",
			FreshSession: true,
			HandoffSource: &HandoffSource{
				Harness:   "codex",
				SessionID: "sess-1",
			},
		},
		{
			TargetCWD: "/tmp/repo-b",
			Profile:   "work",
			Harness:   "claude",
			HandoffSource: &HandoffSource{
				Harness:   "",
				SessionID: "sess-1",
			},
		},
		{
			TargetCWD: "/tmp/repo-b",
			Profile:   "work",
			Harness:   "claude",
			HandoffSource: &HandoffSource{
				Harness:   "codex",
				SessionID: "../bad",
			},
		},
		{
			TargetCWD: "/tmp/repo-b",
			Profile:   "work",
			Harness:   "claude",
			HandoffSource: &HandoffSource{
				Harness:   "codex",
				SessionID: "sess-1",
				Workspace: "relative/dir",
			},
		},
		{
			TargetCWD: "/tmp/repo-b",
			Profile:   "work",
			Harness:   "claude",
			HandoffSource: &HandoffSource{
				Harness:   "agy",
				SessionID: "550e8400-e29b-41d4-a716-446655440000",
			},
		},
		{
			TargetCWD:        "/tmp/repo-b",
			Profile:          "work",
			Harness:          "claude",
			HarnessSessionID: "--bad-flag",
			FreshSession:     true,
		},
	}
	for _, rt := range invalidCases {
		if err := rt.Validate(); err == nil {
			t.Errorf("expected Validate() error for %+v", rt)
		}
	}
}

func TestHost_ResumeModeHandoffSameHarnessAndPreLaunchIDsResnapshot(t *testing.T) {
	codexHome := t.TempDir()
	sessDir := filepath.Join(codexHome, "sessions", "2026", "12")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Seed an initial session file so SnapshotSessionIDs returns a distinct list.
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-2026-12-01T00-00-00-00000000-0000-0000-0000-000000000001.jsonl"), []byte(`{"type":"session_meta","payload":{"id":"00000000-0000-0000-0000-000000000001"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	codexDesc, ok := harness.Lookup("codex")
	if !ok {
		t.Fatal("codex descriptor missing")
	}

	makeSpec := func(st session.State) *GenerationSpec {
		return &GenerationSpec{
			Binary:         "/bin/sh",
			Args:           []string{"/bin/sh", "-c", "sleep 30"},
			Env:            append(os.Environ(), "CODEX_HOME="+codexHome),
			State:          st,
			HarnessDesc:    codexDesc,
			HasHarnessDesc: true,
		}
	}

	st, err := session.NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = t.TempDir()
	st.Harness = "codex"
	st.Agent = "codex"

	var mu sync.Mutex
	var switchCalls int
	var lastSwitchReq SwitchRequest

	readyCh := make(chan *Host, 1)
	doneCh := make(chan error, 1)
	h, err := NewHost(Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       &strings.Builder{},
		RuntimeDir:   t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		IsTerminal:   func(int) bool { return false },
		Initial:      makeSpec(st),
		OnReady:      func(h *Host) { readyCh <- h },
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return makeSpec(cand), nil
		},
		PrepareSwitch: func(_ context.Context, req SwitchRequest) (*GenerationSpec, string, error) {
			mu.Lock()
			switchCalls++
			lastSwitchReq = req
			mu.Unlock()
			return makeSpec(req.Candidate), "aide: transferred", nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	go func() { doneCh <- h.Run(runCtx) }()

	select {
	case <-readyCh:
	case <-time.After(3 * time.Second):
		t.Fatal("host did not become ready")
	}

	// Add a second session file before ResumeModeCrossHarnessHandoff on the SAME harness (codex -> codex).
	sid2 := "00000000-0000-0000-0000-000000000002"
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-2026-12-01T00-01-00-"+sid2+".jsonl"), []byte(`{"type":"session_meta","payload":{"id":"`+sid2+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := h.RequestRestart(context.Background(), &session.ChangeSet{
		ResumeTarget: &session.ResumeTarget{
			Mode:             session.ResumeModeCrossHarnessHandoff,
			Harness:          "codex",
			SourceHarness:    "claude",
			HarnessSessionID: "claude-src-99",
		},
		Quiet: true,
	}); err != nil {
		t.Fatalf("handoff same-harness restart failed: %v", err)
	}

	mu.Lock()
	calls := switchCalls
	gotReq := lastSwitchReq
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("PrepareSwitch calls = %d, want 1 even when target harness == prevState.Harness", calls)
	}
	if gotReq.ChangeSet == nil || gotReq.ChangeSet.ResumeTarget == nil || gotReq.ChangeSet.ResumeTarget.SourceHarness != "claude" {
		t.Fatalf("unexpected SwitchRequest.ChangeSet: %+v", gotReq.ChangeSet)
	}
	h.stateMu.Lock()
	idsAfterHandoff := append([]string(nil), h.preLaunchIDs...)
	h.stateMu.Unlock()
	if !strings.Contains(strings.Join(idsAfterHandoff, ","), sid2) {
		t.Fatalf("preLaunchIDs after handoff = %v, want %s included", idsAfterHandoff, sid2)
	}

	// Add a third session file before ResumeModeFresh and verify preLaunchIDs re-snapshots
	// without calling PrepareSwitch.
	sid3 := "00000000-0000-0000-0000-000000000003"
	if err := os.WriteFile(filepath.Join(sessDir, "rollout-2026-12-01T00-02-00-"+sid3+".jsonl"), []byte(`{"type":"session_meta","payload":{"id":"`+sid3+`"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{
		ResumeTarget: &session.ResumeTarget{
			Mode:    session.ResumeModeFresh,
			Harness: "codex",
		},
		Quiet: true,
	}); err != nil {
		t.Fatalf("fresh restart failed: %v", err)
	}
	mu.Lock()
	callsAfterFresh := switchCalls
	mu.Unlock()
	if callsAfterFresh != 1 {
		t.Fatalf("PrepareSwitch should not run on ResumeModeFresh; calls = %d", callsAfterFresh)
	}
	h.stateMu.Lock()
	idsAfterFresh := append([]string(nil), h.preLaunchIDs...)
	h.stateMu.Unlock()
	if !strings.Contains(strings.Join(idsAfterFresh, ","), sid3) {
		t.Fatalf("preLaunchIDs after fresh = %v, want %s included", idsAfterFresh, sid3)
	}

	cancelRun()
	select {
	case err := <-doneCh:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected Run error on cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("host did not shut down")
	}
}

type staticModalRunner struct {
	res ModalResult
}

func (s staticModalRunner) Run(context.Context, ModalRequest) (ModalResult, error) {
	return s.res, nil
}

func TestHost_RunSyncsTrackedSessionIDBeforeReturningRelaunchErr(t *testing.T) {
	rtDir := t.TempDir()
	stateDir, err := os.MkdirTemp("/tmp", "aide-sh-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	store := session.NewStore(stateDir)

	st, err := session.NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = t.TempDir()
	st.Harness = "claude"
	st.Agent = "claude"
	st.Profile = "work"
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}

	trackedID := "550e8400-e29b-41d4-a716-446655440077"
	if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte(trackedID+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	relaunch := &RelaunchTarget{
		TargetCWD:    t.TempDir(),
		Profile:      "work",
		Harness:      "codex",
		FreshSession: true,
	}

	h, err := NewHost(Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       &strings.Builder{},
		RuntimeDir:   rtDir,
		StateDir:     stateDir,
		SessionStore: store,
		GraceTimeout: 500 * time.Millisecond,
		IsTerminal:   func(int) bool { return false },
		ModalRunner: staticModalRunner{res: ModalResult{
			Outcome:        ModalOutcomeRelaunchTarget,
			RelaunchTarget: relaunch,
		}},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "sleep 30"},
			Env:    os.Environ(),
			State:  st,
		},
		OnReady: func(h *Host) {
			go func() {
				h.openModal(context.Background(), HotkeyModal)
			}()
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	err = h.Run(context.Background())
	var relErr *RelaunchTargetError
	if !errors.As(err, &relErr) {
		t.Fatalf("Host.Run() err = %v, want *RelaunchTargetError", err)
	}
	loaded, lerr := store.Load(st.AideSessionID)
	if lerr != nil {
		t.Fatalf("store.Load(%s) error: %v", st.AideSessionID, lerr)
	}
	if loaded.HarnessSessionID != trackedID {
		t.Fatalf("origin session HarnessSessionID = %q, want %q synced before returning relErr", loaded.HarnessSessionID, trackedID)
	}
}
