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
	// Wait deterministically for Gen 1 to emit VISIBLE_LINE_BEFORE_EXIT into shadowVT.
	waitUntil(t, 3*time.Second, "shadowVT did not capture VISIBLE_LINE_BEFORE_EXIT", func() bool {
		plain, _ := h.vt.SnapshotPlain()
		return strings.Contains(plain, "VISIBLE_LINE_BEFORE_EXIT")
	})

	// 1. Same-harness apply with TransferMode set must NOT fail validation or ValidateRestart.
	if err := h.ValidateRestart(context.Background(), &session.ChangeSet{
		Harness:      "claude",
		TransferMode: "fresh",
	}); err != nil {
		t.Fatalf("ValidateRestart for same-harness --transfer failed: %v", err)
	}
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

func TestHost_AgyProcessTrackingOverridesStaleIDOnRestartAndSwitch(t *testing.T) {
	home := t.TempDir()
	rtDir := t.TempDir()
	logDir := filepath.Join(home, ".gemini", "antigravity-cli", "log")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		t.Fatal(err)
	}

	agyDesc, ok := harness.Lookup("agy")
	if !ok {
		t.Fatal("agy descriptor missing")
	}

	const (
		staleID   = "97a14e90-40d2-498d-84a2-53c04c759f7e"
		resumedID = "f67e61ce-44ef-4afc-b55e-5f999bc16a27"
		thirdID   = "d1c12a68-eb8c-4af1-8e82-165b5b4fabd2"
	)

	makeAgySpec := func(convToLog string, st session.State) *GenerationSpec {
		logFile := filepath.Join(logDir, "cli-20261202_065500.log")
		if convToLog == thirdID {
			logFile = filepath.Join(logDir, "cli-20261202_065505.log")
		}
		script := "printf 'I1202 06:55:00.000000 1 server.go:2812] Starting language server process with pid %s\\nI1202 06:55:00.001000 1 conversation_manager.go:1282] Streaming conversation %s\\n' \"$$\" '" + convToLog + "' > '" + logFile + "'; sleep 30"
		env := append(os.Environ(), "HOME="+home)
		return &GenerationSpec{
			Binary:         "/bin/sh",
			Args:           []string{"/bin/sh", "-c", script},
			Env:            env,
			State:          st,
			HarnessDesc:    agyDesc,
			HasHarnessDesc: true,
		}
	}

	var mu sync.Mutex
	var gotRestartID string
	var gotSwitchReq SwitchRequest

	initState := session.State{
		Version:          session.CurrentVersion,
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440021",
		CWD:              home,
		Profile:          "default",
		Harness:          "agy",
		HarnessSessionID: staleID,
		NetworkMode:      "outbound",
	}

	inR, inW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_ = inW.Close()
	defer func() { _ = inR.Close() }()
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = outR.Close()
		_ = outW.Close()
	}()
	go func() {
		buf := make([]byte, 4096)
		for {
			if _, rerr := outR.Read(buf); rerr != nil {
				return
			}
		}
	}()

	host, err := NewHost(Config{
		OuterStdin:   inR,
		OuterStdout:  outW,
		Stderr:       &strings.Builder{},
		IsTerminal:   func(int) bool { return false },
		RuntimeDir:   rtDir,
		HomeDir:      home,
		GraceTimeout: 500 * time.Millisecond,
		Initial:      makeAgySpec(resumedID, initState),
		PrepareGeneration: func(_ context.Context, cand session.State, cs *session.ChangeSet, _ int) (*GenerationSpec, error) {
			mu.Lock()
			if cs == nil || cs.Harness == "" || cs.Harness == "agy" {
				gotRestartID = cand.HarnessSessionID
			}
			mu.Unlock()
			if cs != nil && cs.Harness == "claude" {
				cand.Harness = "claude"
				return &GenerationSpec{
					Binary: "/bin/sh",
					Args:   []string{"/bin/sh", "-c", "sleep 30"},
					Env:    append(os.Environ(), "HOME="+home),
					State:  cand,
				}, nil
			}
			return makeAgySpec(thirdID, cand), nil
		},
		PrepareSwitch: func(_ context.Context, req SwitchRequest) (*GenerationSpec, string, error) {
			mu.Lock()
			gotSwitchReq = req
			mu.Unlock()
			return req.NextSpec, "", nil
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, cancelRun := context.WithCancel(context.Background())
	defer cancelRun()
	ready := make(chan struct{})
	host.cfg.OnReady = func(_ *Host) { close(ready) }
	doneCh := make(chan error, 1)
	go func() {
		doneCh <- host.Run(runCtx)
	}()
	<-ready

	// Wait deterministically for Gen 1 shell to write its PID-matched cli-*.log.
	waitForLogContains(t, filepath.Join(logDir, "cli-20261202_065500.log"), resumedID, 3*time.Second)

	// 1. Same-harness restart must pick resumedID from PID log, overriding staleID.
	if err := host.RequestRestart(context.Background(), &session.ChangeSet{
		WithCaps: []string{"github"},
		Quiet:    true,
	}); err != nil {
		t.Fatalf("same-harness restart failed: %v", err)
	}
	mu.Lock()
	restartID := gotRestartID
	mu.Unlock()
	if restartID != resumedID {
		t.Fatalf("same-harness restart HarnessSessionID = %q, want %q (stale %q was not overridden)", restartID, resumedID, staleID)
	}

	// Wait deterministically for Gen 2 shell to write its PID-matched log with thirdID.
	waitForLogContains(t, filepath.Join(logDir, "cli-20261202_065505.log"), thirdID, 3*time.Second)

	// 2. Harness switch agy -> claude must pass thirdID (not resumedID) as SourceSessionID.
	if err := host.RequestRestart(context.Background(), &session.ChangeSet{
		Harness:      "claude",
		TransferMode: "transfer",
		Quiet:        true,
	}); err != nil {
		t.Fatalf("switch agy -> claude failed: %v", err)
	}
	mu.Lock()
	swReq := gotSwitchReq
	mu.Unlock()
	if swReq.SourceSessionID != thirdID {
		t.Fatalf("PrepareSwitch SourceSessionID = %q, want %q", swReq.SourceSessionID, thirdID)
	}

	host.stateMu.Lock()
	cur := host.curGen
	host.hostExiting = true
	host.stateMu.Unlock()
	cancelRun()
	if cur != nil {
		host.terminateGen(cur, 9)
	}
	select {
	case runErr := <-doneCh:
		_ = runErr
	case <-time.After(3 * time.Second):
		t.Fatal("host did not exit")
	}
}

func waitUntil(t *testing.T, timeout time.Duration, msg string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-ticker.C:
			if cond() {
				return
			}
		case <-timer.C:
			t.Fatal(msg)
		}
	}
}

func waitForLogContains(t *testing.T, path, substr string, timeout time.Duration) {
	t.Helper()
	waitUntil(t, timeout, "timed out waiting for "+path+" to contain "+substr, func() bool {
		raw, err := os.ReadFile(path)
		return err == nil && strings.Contains(string(raw), substr)
	})
}

func TestHost_DiskHarnessEditTriggersPrepareSwitchAndHandoff(t *testing.T) {
	rtDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("claude-disk-edit-sid\n"), 0o600)

	var mu sync.Mutex
	var gotSwitchReq SwitchRequest
	var switchCalls int

	makeSleepSpec := func(harnessName, marker string, st session.State) *GenerationSpec {
		st.Harness = harnessName
		return &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf '" + marker + "\\n'; sleep 30"},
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
	st.Agent = "claude"

	readyCh := make(chan *Host, 1)
	doneCh := make(chan error, 1)

	cfg := Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       &strings.Builder{},
		RuntimeDir:   rtDir,
		GraceTimeout: 500 * time.Millisecond,
		IsTerminal:   func(int) bool { return false },
		Initial:      makeSleepSpec("claude", "DISK_EDIT_SRC_LINE", st),
		OnReady:      func(h *Host) { readyCh <- h },
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			// Simulate dashboard disk edit changing profile agent from claude -> codex while ChangeSet is nil.
			next := cand.Clone()
			next.Agent = "codex"
			next.Harness = "codex"
			next.HarnessSessionID = ""
			return makeSleepSpec("codex", "DISK_EDIT_FRESH_CODEX", next), nil
		},
		PrepareSwitch: func(_ context.Context, req SwitchRequest) (*GenerationSpec, string, error) {
			mu.Lock()
			switchCalls++
			gotSwitchReq = req
			mu.Unlock()
			rebuilt := makeSleepSpec("codex", "DISK_EDIT_TRANSFERRED_CODEX", req.NextSpec.State)
			return rebuilt, "aide: transferred conversation to codex", nil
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
	waitUntil(t, 3*time.Second, "shadowVT did not capture DISK_EDIT_SRC_LINE", func() bool {
		plain, _ := h.vt.SnapshotPlain()
		return strings.Contains(plain, "DISK_EDIT_SRC_LINE")
	})

	// Restart with nil ChangeSet (confirming "Config updated — restart session to apply").
	if err := h.RequestRestart(context.Background(), nil); err != nil {
		t.Fatalf("RequestRestart(nil) after disk harness change failed: %v", err)
	}

	mu.Lock()
	calls := switchCalls
	captured := gotSwitchReq
	mu.Unlock()
	if calls != 1 {
		t.Fatalf("PrepareSwitch calls = %d, want 1", calls)
	}
	if captured.PrevSpec == nil || captured.PrevSpec.State.Harness != "claude" {
		t.Fatalf("PrevSpec.State.Harness = %v, want claude", captured.PrevSpec)
	}
	if captured.NextSpec == nil || captured.NextSpec.State.Harness != "codex" {
		t.Fatalf("NextSpec.State.Harness = %v, want codex", captured.NextSpec)
	}
	if captured.SourceSessionID != "claude-disk-edit-sid" {
		t.Fatalf("SourceSessionID = %q, want claude-disk-edit-sid", captured.SourceSessionID)
	}
	if !strings.Contains(captured.VTFallback, "DISK_EDIT_SRC_LINE") {
		t.Fatalf("VTFallback missing pre-kill VT content: %q", captured.VTFallback)
	}
	if _, statErr := os.Stat(filepath.Join(rtDir, "session_id")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("stale runtime session_id should be removed after disk-driven switch: err=%v", statErr)
	}

	h.stateMu.Lock()
	gotHarness := h.sessionState.Harness
	cur := h.curGen
	h.hostExiting = true
	h.stateMu.Unlock()
	if gotHarness != "codex" {
		t.Fatalf("sessionState.Harness = %q, want codex", gotHarness)
	}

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
