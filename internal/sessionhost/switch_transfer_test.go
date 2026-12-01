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

	"github.com/jskswamy/aide/internal/session"
)

func TestHost_SwitchPrepareSwitchSuccessFallbackAndCleanup(t *testing.T) {
	rtDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("src-claude-sid\n"), 0o600)

	var mu sync.Mutex
	var gotReq SwitchRequest
	var spawnedArgs [][]string
	failSwitch := false

	makeSleepSpec := func(harnessName string, extraArg string, st session.State) *GenerationSpec {
		args := []string{"/bin/sh", "-c", "printf 'VISIBLE_LINE_BEFORE_EXIT\\n'; sleep 30"}
		if extraArg != "" {
			args = []string{"/bin/sh", "-c", "printf '" + extraArg + "\\n'; sleep 30"}
		}
		st.Harness = harnessName
		return &GenerationSpec{
			Binary: "/bin/sh",
			Args:   args,
			Env:    os.Environ(),
			State:  st,
		}
	}

	st, err := session.NewState(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	st.CWD = t.TempDir()
	st.Harness = "claude"

	readyCh := make(chan *Host, 1)
	doneCh := make(chan error, 1)

	cfg := Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       &strings.Builder{},
		RuntimeDir:   rtDir,
		GraceTimeout: 500 * time.Millisecond,
		IsTerminal:   func(int) bool { return false },
		Initial:      makeSleepSpec("claude", "", st),
		OnReady:      func(h *Host) { readyCh <- h },
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return makeSleepSpec(cand.Harness, "FRESH_FALLBACK", cand), nil
		},
		PrepareSwitch: func(_ context.Context, req SwitchRequest) (*GenerationSpec, string, error) {
			mu.Lock()
			gotReq = req
			shouldFail := failSwitch
			mu.Unlock()
			if shouldFail {
				return nil, "", errors.New("synthetic transfer error")
			}
			rebuilt := makeSleepSpec(req.Candidate.Harness, "TRANSFERRED_OK", req.Candidate)
			mu.Lock()
			spawnedArgs = append(spawnedArgs, rebuilt.Args)
			mu.Unlock()
			return rebuilt, "aide: transferred conversation", nil
		},
	}

	h, err := NewHost(cfg)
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
	// Give Gen 1 a moment to emit VISIBLE_LINE_BEFORE_EXIT into shadowVT.
	time.Sleep(150 * time.Millisecond)

	// 1. Same-harness apply with TransferMode set must NOT fail validation.
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{
		Harness:      "claude",
		TransferMode: "fresh",
		Quiet:        true,
	}); err != nil {
		t.Fatalf("same-harness --transfer failed: %v", err)
	}

	// Plant stale handoff file and verify non-switching restart cleans it.
	staleHandoff := filepath.Join(rtDir, "handoff-old.md")
	_ = os.WriteFile(staleHandoff, []byte("stale"), 0o600)
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{Quiet: true}); err != nil {
		t.Fatalf("non-switching restart failed: %v", err)
	}
	if _, err := os.Stat(staleHandoff); !os.IsNotExist(err) {
		t.Fatalf("stale handoff file was not removed on non-switching restart")
	}

	// 2. Successful switch claude -> agy invokes PrepareSwitch with SourceSessionID and pre-kill VTFallback.
	_ = os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("src-claude-sid\n"), 0o600)
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{
		Harness:      "agy",
		TransferMode: "transfer",
		Quiet:        true,
	}); err != nil {
		t.Fatalf("switch claude -> agy failed: %v", err)
	}
	mu.Lock()
	captured := gotReq
	mu.Unlock()
	if captured.SourceSessionID != "src-claude-sid" {
		t.Errorf("SourceSessionID = %q, want src-claude-sid", captured.SourceSessionID)
	}
	if !strings.Contains(captured.VTFallback, "VISIBLE_LINE_BEFORE_EXIT") && !strings.Contains(captured.VTFallback, "FRESH_FALLBACK") {
		t.Errorf("expected pre-kill VTFallback to capture terminal output, got %q", captured.VTFallback)
	}

	// 3. Transfer failure degrades non-fatally to pre-validated NextSpec without stranding host.
	mu.Lock()
	failSwitch = true
	mu.Unlock()
	if err := h.RequestRestart(context.Background(), &session.ChangeSet{
		Harness:      "codex",
		TransferMode: "transfer",
		Quiet:        true,
	}); err != nil {
		t.Fatalf("switch with PrepareSwitch error should degrade non-fatally, got: %v", err)
	}
	h.stateMu.Lock()
	gotHarness := h.sessionState.Harness
	h.stateMu.Unlock()
	if gotHarness != "codex" {
		t.Errorf("expected fallback harness codex, got %q", gotHarness)
	}

	// Shut down cleanly.
	h.stateMu.Lock()
	cur := h.curGen
	h.hostExiting = true
	h.stateMu.Unlock()
	cancelRun()
	if cur != nil {
		h.terminateGen(cur, 9)
	}
	select {
	case runErr := <-doneCh:
		_ = runErr
	case <-time.After(3 * time.Second):
		t.Fatal("host did not exit")
	}
}
