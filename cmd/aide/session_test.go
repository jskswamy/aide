package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/launcher"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui/convsearch"
	"github.com/spf13/cobra"
)

type mockCtlController struct {
	mu           sync.Mutex
	inspectResp  sessionctl.InspectResponse
	inspectErr   error
	stageCalls   []sessionctl.StageRequest
	stageErr     error
	applyCalls   []applyCallRecord
	applyErr     error
	openCalls    []sessionctl.OpenModalRequest
	openErr      error
	openResp     *sessionctl.OpenModalResponse
	discardCount int
	discardResp  bool
	discardErr   error
}

type applyCallRecord struct {
	ChangeSet          *session.ChangeSet
	ExpectedHash       string
	ExpectedStagedHash string
}

func (m *mockCtlController) Inspect(_ context.Context) (sessionctl.InspectResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.inspectErr != nil {
		return sessionctl.InspectResponse{}, m.inspectErr
	}
	return m.inspectResp, nil
}

func (m *mockCtlController) Stage(_ context.Context, req sessionctl.StageRequest) (sessionctl.StageResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stageErr != nil {
		return sessionctl.StageResponse{}, m.stageErr
	}
	m.stageCalls = append(m.stageCalls, req)
	cp := req.ChangeSet
	m.inspectResp.Staged = &cp
	m.inspectResp.StagedHash = cp.Hash()
	return sessionctl.StageResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Staged:        req.ChangeSet,
		ChangeSetHash: cp.Hash(),
		ModalOpened:   req.OpenModal,
	}, nil
}

func (m *mockCtlController) Apply(ctx context.Context, cs *session.ChangeSet, expectedHash string, verifyHMAC func(effective session.ChangeSet) error) (sessionctl.ApplyResponse, error) {
	m.mu.Lock()
	var target session.ChangeSet
	if cs != nil {
		target = *cs
	} else if m.inspectResp.Staged != nil {
		target = *m.inspectResp.Staged
	}
	m.mu.Unlock()

	if verifyHMAC != nil {
		if err := verifyHMAC(target); err != nil {
			return sessionctl.ApplyResponse{}, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.applyErr != nil {
		return sessionctl.ApplyResponse{}, m.applyErr
	}
	var cp *session.ChangeSet
	if cs != nil {
		c := *cs
		cp = &c
	}
	m.applyCalls = append(m.applyCalls, applyCallRecord{
		ChangeSet:          cp,
		ExpectedHash:       expectedHash,
		ExpectedStagedHash: sessionctl.ExpectedStagedHashFromContext(ctx),
	})
	m.inspectResp.Generation++
	return sessionctl.ApplyResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Generation:    m.inspectResp.Generation,
		ChildPID:      m.inspectResp.ChildPID + 1,
		ChangeSetHash: target.Hash(),
		State:         m.inspectResp.State,
	}, nil
}

func (m *mockCtlController) Discard(_ context.Context) (sessionctl.DiscardResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.discardErr != nil {
		return sessionctl.DiscardResponse{}, m.discardErr
	}
	m.discardCount++
	was := m.discardResp || m.inspectResp.Staged != nil
	m.inspectResp.Staged = nil
	m.inspectResp.StagedHash = ""
	return sessionctl.DiscardResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Discarded:     was,
	}, nil
}

func setupIsolatedSessionCtlEnv(t *testing.T) (home, stateDir, repoDir string) {
	t.Helper()
	// Use shortTempDir-style root for Unix sun_path <= 103 bytes on macOS.
	shortRoot, err := os.MkdirTemp("", "aide-cmd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(shortRoot) })

	home = filepath.Join(shortRoot, "h")
	cfgHome := filepath.Join(shortRoot, "c")
	stateHome := filepath.Join(shortRoot, "s")
	repoDir = filepath.Join(shortRoot, "r")
	for _, d := range []string{home, cfgHome, stateHome, repoDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_STATE_HOME", stateHome)
	t.Chdir(repoDir)
	return home, filepath.Join(stateHome, "aide"), repoDir
}

func startMockSessionServer(t *testing.T, stateDir, repoDir, ttyName string, panes sessionctl.Panes) (*sessionctl.Server, *mockCtlController, []byte) {
	t.Helper()
	key, err := sessionctl.EnsureUIBridgeKey(stateDir)
	if err != nil {
		t.Fatalf("EnsureUIBridgeKey: %v", err)
	}
	// Use a dedicated live subprocess PID so sessionctl.Server treats the
	// in-process test runner (os.Getpid()) as an external sibling client rather
	// than aidePID itself.
	sleepCmd := exec.Command("sleep", "60")
	if err := sleepCmd.Start(); err != nil {
		t.Fatalf("start sleep host pid: %v", err)
	}
	t.Cleanup(func() {
		if sleepCmd.Process != nil {
			_ = sleepCmd.Process.Kill()
			_, _ = sleepCmd.Process.Wait()
		}
	})
	pid := sleepCmd.Process.Pid
	st, err := sessionctl.ProcessStartTime(pid)
	if err != nil {
		t.Fatalf("ProcessStartTime: %v", err)
	}
	meta := sessionctl.Meta{
		SchemaVersion:    sessionctl.SchemaVersion,
		PID:              pid,
		StartTime:        st,
		AideSessionID:    "550e8400-e29b-41d4-a716-446655440000",
		Socket:           sessionctl.SocketPath(stateDir, pid),
		CWD:              repoDir,
		ProjectRoot:      repoDir,
		Profile:          "default",
		Harness:          "claude",
		HarnessSessionID: "harness-123",
		TTY:              ttyName,
		Panes:            panes,
	}
	ctrl := &mockCtlController{
		inspectResp: sessionctl.InspectResponse{
			SchemaVersion: sessionctl.SchemaVersion,
			Meta:          meta,
			Generation:    1,
			ChildPID:      pid + 100,
			HostState:     "passthrough",
			State: session.State{
				Version:       1,
				AideSessionID: meta.AideSessionID,
				CWD:           repoDir,
				ProjectRoot:   repoDir,
				Harness:       "claude",
			},
			Effective: sessionctl.InspectPolicy{
				Harness:     "claude",
				NetworkMode: "outbound",
			},
		},
	}
	srv, err := sessionctl.NewServer(sessionctl.ServerConfig{
		StateDir:    stateDir,
		PID:         pid,
		InitialMeta: meta,
		Controller:  ctrl,
		CredFromConn: func(net.Conn) (sessionctl.PeerCred, error) {
			return sessionctl.PeerCred{PID: os.Getpid(), UID: os.Getuid()}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("srv.Start: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv, ctrl, key
}

func TestSessionList_EmptyAndPopulated(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)

	// Empty JSON must be [] not null.
	root := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"session", "list", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("empty session list json: %v (%s)", err, errBuf.String())
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Errorf("empty session list JSON = %q, want []", out.String())
	}

	// Empty human output.
	out.Reset()
	root = buildRootCmd(nil)
	root.SetOut(&out)
	root.SetArgs([]string{"session", "list"})
	if err := root.Execute(); err != nil {
		t.Fatalf("empty session list human: %v", err)
	}
	if !strings.Contains(out.String(), "No active aide sessions") {
		t.Errorf("empty human output = %q", out.String())
	}

	// Populated JSON & human.
	srv, _, _ := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{TmuxPane: "%55"})
	hostPID := srv.Meta().PID
	out.Reset()
	root = buildRootCmd(nil)
	root.SetOut(&out)
	root.SetArgs([]string{"session", "list", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("populated session list json: %v", err)
	}
	var metas []sessionctl.Meta
	if err := json.Unmarshal(out.Bytes(), &metas); err != nil || len(metas) != 1 || metas[0].PID != hostPID {
		t.Errorf("populated list JSON = %q (err=%v)", out.String(), err)
	}

	out.Reset()
	root = buildRootCmd(nil)
	root.SetOut(&out)
	root.SetArgs([]string{"session", "list"})
	if err := root.Execute(); err != nil {
		t.Fatalf("populated session list human: %v", err)
	}
	if !strings.Contains(out.String(), strconv.Itoa(hostPID)) || !strings.Contains(out.String(), "%55") {
		t.Errorf("populated list human = %q", out.String())
	}
}

func TestSessionInspectStageDiscard_WithMockServer(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{
		RexBlock: "block:rex-9",
		TmuxPane: "%9",
	})
	hostPID := srv.Meta().PID

	// Inspect by --rex-block, --pane, --pid, and implicit CWD.
	for _, args := range [][]string{
		{"session", "inspect", "--rex-block", "block:rex-9", "--format", "json"},
		{"session", "inspect", "--pane", "%9", "--format", "json"},
		{"session", "inspect", "--pid", strconv.Itoa(hostPID), "--format", "json"},
		{"session", "inspect", "--format", "json"},
	} {
		root := buildRootCmd(nil)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Fatalf("Execute(%v): %v", args, err)
		}
		var resp sessionctl.InspectResponse
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal inspect %v: %v", args, err)
		}
		if resp.SchemaVersion != 1 || resp.Meta.PID != hostPID {
			t.Errorf("unexpected inspect response for %v: %+v", args, resp)
		}
	}

	// Stage with rich flags.
	root := buildRootCmd(nil)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{
		"session", "stage",
		"--pane", "%9",
		"--with", "k8s",
		"--without", "aws",
		"--variant", "python=uv",
		"--allow-read", "/tmp/ro",
		"--allow-write", "/tmp/rw",
		"--allow-deny", "/tmp/no",
		"--network", "none",
		"--allow-port", "5432",
		"--port", "6379",
		"--unguard", "multiplexer",
		"--gateway", "gw1",
		"--agent", "codex",
		"--auto-approve=true",
		"--scope", "session",
		"--open-tui",
		"--format", "json",
	})
	if err := root.Execute(); err != nil {
		t.Fatalf("session stage: %v", err)
	}
	var stageResp sessionctl.StageResponse
	if err := json.Unmarshal(out.Bytes(), &stageResp); err != nil {
		t.Fatalf("unmarshal stage: %v", err)
	}
	if !stageResp.ModalOpened || len(ctrl.stageCalls) != 1 {
		t.Fatalf("unexpected stage state: resp=%+v calls=%d", stageResp, len(ctrl.stageCalls))
	}
	gotCS := ctrl.stageCalls[0].ChangeSet
	if gotCS.AutoApprove == nil || !*gotCS.AutoApprove || gotCS.Harness != "codex" || len(gotCS.AllowPorts) != 2 {
		t.Errorf("unexpected staged ChangeSet: %+v", gotCS)
	}

	// Invalid --scope / --pid rejected.
	for _, badArgs := range [][]string{
		{"session", "inspect", "--pid", "-1"},
		{"session", "inspect", "--pid", "0"},
		{"session", "stage", "--scope", "bogus", "--with", "k8s"},
		{"session", "stage", "--variant", "badformat", "--with", "k8s"},
		{"session", "stage", "--harness", "codex"},
	} {
		root := buildRootCmd(nil)
		root.SetArgs(badArgs)
		if err := root.Execute(); err == nil {
			t.Errorf("expected error for %v", badArgs)
		}
	}

	// Control-plane paths rejected on session stage and session apply before mutating state.
	for _, cpArgs := range [][]string{
		{"session", "stage", "--pid", strconv.Itoa(hostPID), "--allow-write", "~/.config/aide/config.yaml"},
		{"session", "stage", "--pid", strconv.Itoa(hostPID), "--allow-read", "~/.local/state/aide"},
		{"session", "apply", "--pid", strconv.Itoa(hostPID), "--allow-write", "~/.config/aide/config.yaml"},
	} {
		root := buildRootCmd(nil)
		root.SetArgs(cpArgs)
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), "aide-control") {
			t.Errorf("%v: err = %v, want aide-control error", cpArgs, err)
		}
	}
	if len(ctrl.stageCalls) != 1 || len(ctrl.applyCalls) != 0 {
		t.Fatalf("rejected control-plane commands mutated calls: stage=%d apply=%d", len(ctrl.stageCalls), len(ctrl.applyCalls))
	}

	// Discard clears staged changes; second discard is idempotent.
	for i := range 2 {
		out.Reset()
		root = buildRootCmd(nil)
		root.SetOut(&out)
		root.SetArgs([]string{"session", "discard", "--pid", strconv.Itoa(hostPID), "--format", "json"})
		if err := root.Execute(); err != nil {
			t.Fatalf("discard #%d: %v", i+1, err)
		}
		var dResp sessionctl.DiscardResponse
		if err := json.Unmarshal(out.Bytes(), &dResp); err != nil {
			t.Fatal(err)
		}
		wantDiscarded := i == 0
		if dResp.Discarded != wantDiscarded {
			t.Errorf("discard #%d Discarded=%t, want %t", i+1, dResp.Discarded, wantDiscarded)
		}
	}
}

func TestSessionApply_ProofAndExit78(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{TmuxPane: "%10"})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// 1. Non-TTY without --ui-bridge-stdin -> ExitCode 78, hint to use 'aide session stage', no Apply call.
	root := buildRootCmd(nil)
	var out, errBuf bytes.Buffer
	root.SetIn(strings.NewReader(""))
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s"})
	if code := runMain(root); code != 78 {
		t.Fatalf("non-TTY apply runMain = %d, want 78 (stderr=%q)", code, errBuf.String())
	}
	if !strings.Contains(errBuf.String(), "aide session stage") {
		t.Errorf("exit 78 stderr missing 'aide session stage' hint: %q", errBuf.String())
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("non-TTY apply unexpectedly called Apply")
	}

	// 2. --ui-bridge-stdin rejects empty and short keys without reading key from disk.
	for _, badStdin := range []string{"", "   \n", "short-key\n"} {
		root = buildRootCmd(nil)
		root.SetIn(strings.NewReader(badStdin))
		root.SetOut(&out)
		root.SetErr(&errBuf)
		root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin"})
		if err := root.Execute(); err == nil {
			t.Errorf("expected error for bad --ui-bridge-stdin %q", badStdin)
		}
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("bad --ui-bridge-stdin unexpectedly called Apply")
	}

	// 3. Valid --ui-bridge-stdin with trailing newline succeeds.
	out.Reset()
	root = buildRootCmd(nil)
	root.SetIn(strings.NewReader(string(key) + "\n"))
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("valid --ui-bridge-stdin failed: %v (%s)", err, errBuf.String())
	}
	if len(ctrl.applyCalls) != 1 || ctrl.applyCalls[0].ChangeSet == nil {
		t.Fatalf("expected 1 apply call with non-nil ChangeSet, got %+v", ctrl.applyCalls)
	}

	// 4. Empty change flags on apply passes nil ChangeSet so host applies staged changes.
	out.Reset()
	root = buildRootCmd(nil)
	root.SetIn(strings.NewReader(string(key)))
	root.SetOut(&out)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--ui-bridge-stdin"})
	if err := root.Execute(); err != nil {
		t.Fatalf("apply with nil changeset failed: %v", err)
	}
	if len(ctrl.applyCalls) != 2 || ctrl.applyCalls[1].ChangeSet != nil {
		t.Fatalf("expected second apply call with nil ChangeSet, got %+v", ctrl.applyCalls[1])
	}
}

func TestSessionApply_InspectCalledBeforePromptOn403(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	ctrl.inspectErr = &sessionctl.APIError{
		StatusCode: http.StatusForbidden,
		Code:       "forbidden",
		Message:    "descendant rejected",
	}

	// Even with a real PTY on stdin/stdout, 403 from Inspect must fail fast without hanging on [y/N].
	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()

	root := buildRootCmd(nil)
	root.SetIn(pts)
	root.SetOut(pts)
	var errBuf bytes.Buffer
	root.SetErr(&errBuf)
	root.SetArgs([]string{"session", "apply", "--pid", strconv.Itoa(srv.Meta().PID), "--with", "k8s"})

	done := make(chan error, 1)
	go func() { done <- root.Execute() }()
	select {
	case rerr := <-done:
		if rerr == nil || !strings.Contains(rerr.Error(), "403") {
			t.Fatalf("expected 403 error, got %v", rerr)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("apply hung instead of failing fast on 403 Inspect")
	}
}

func TestSessionApply_SameTTYRejectedAndSeparateTTYPromptsYN(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)

	ptmx, pts, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	defer func() { _ = ptmx.Close(); _ = pts.Close() }()
	ttyPath := sessionctl.TTYName(pts)
	if ttyPath == "" {
		t.Skip("TTYName empty for pts")
	}

	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, ttyPath, sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// Same TTY must exit 78 without prompting.
	root := buildRootCmd(nil)
	root.SetIn(pts)
	root.SetOut(pts)
	var errBuf bytes.Buffer
	root.SetErr(&errBuf)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s"})
	if code := runMain(root); code != 78 {
		t.Fatalf("same-TTY apply exited %d, want 78 (err=%q)", code, errBuf.String())
	}

	// Update server meta TTY to a different TTY for separate-TTY test.
	if err := srv.UpdateMeta(func(m *sessionctl.Meta) {
		m.TTY = "/dev/ttys99999"
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.mu.Lock()
	ctrl.inspectResp.Meta.TTY = "/dev/ttys99999"
	ctrl.mu.Unlock()

	// Separate TTY answering 'n' aborts without restarting.
	ptmx2, pts2, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open 2: %v", err)
	}
	defer func() { _ = ptmx2.Close(); _ = pts2.Close() }()
	_, _ = ptmx2.Write([]byte("n\n"))

	rootNo := buildRootCmd(nil)
	rootNo.SetIn(pts2)
	rootNo.SetOut(pts2)
	var errNo bytes.Buffer
	rootNo.SetErr(&errNo)
	rootNo.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s"})
	if err := rootNo.Execute(); err == nil {
		t.Fatal("expected error when answering 'n'")
	}
	if !strings.Contains(errNo.String(), "[y/N]") || !strings.Contains(errNo.String(), "aide --resume") {
		t.Errorf("prompt missing [y/N] or resume command: %q", errNo.String())
	}
	if len(ctrl.applyCalls) != 0 {
		t.Errorf("answering 'n' unexpectedly called Apply")
	}

	// Separate TTY answering 'y' restarts.
	_, _ = ptmx2.Write([]byte("y\n"))
	rootYes := buildRootCmd(nil)
	rootYes.SetIn(pts2)
	rootYes.SetOut(pts2)
	var errYes bytes.Buffer
	rootYes.SetErr(&errYes)
	rootYes.SetArgs([]string{"session", "apply", "--pid", pidStr, "--with", "k8s"})
	if err := rootYes.Execute(); err != nil {
		t.Fatalf("separate-TTY 'y' failed: %v (err=%q)", err, errYes.String())
	}
	if len(ctrl.applyCalls) != 1 {
		t.Errorf("expected 1 Apply call after 'y', got %d", len(ctrl.applyCalls))
	}
}

func TestFormatChangeSetSummary_HarnessSwitchNotice(t *testing.T) {
	t.Parallel()
	cs := &session.ChangeSet{Harness: "codex"}
	gotTransfer := formatChangeSetSummary(cs, "claude", "transfer", "")
	if !strings.Contains(gotTransfer, "codex") || !strings.Contains(gotTransfer, "transfers conversation") {
		t.Errorf("summary missing transfer notice: %q", gotTransfer)
	}
	gotFreshDef := formatChangeSetSummary(cs, "claude", "fresh", "")
	if !strings.Contains(gotFreshDef, "fresh conversation") {
		t.Errorf("summary missing fresh default notice: %q", gotFreshDef)
	}
	csFresh := &session.ChangeSet{Harness: "codex", TransferMode: "fresh"}
	gotFreshOverride := formatChangeSetSummary(csFresh, "claude", "transfer", "")
	if !strings.Contains(gotFreshOverride, "fresh conversation") {
		t.Errorf("summary missing fresh override notice: %q", gotFreshOverride)
	}
	_ = fmt.Sprint(gotTransfer)
}

func TestSessionStage_TransferFlag(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// --transfer without --agent must fail validation.
	rootBad := buildRootCmd(nil)
	rootBad.SetOut(&bytes.Buffer{})
	rootBad.SetErr(&bytes.Buffer{})
	rootBad.SetArgs([]string{"session", "stage", "--pid", pidStr, "--transfer", "fresh"})
	if err := rootBad.Execute(); err == nil {
		t.Fatal("expected error when --transfer is passed without --agent")
	}

	// --agent codex --transfer fresh stages TransferMode: "fresh".
	rootOK := buildRootCmd(nil)
	rootOK.SetOut(&bytes.Buffer{})
	rootOK.SetErr(&bytes.Buffer{})
	rootOK.SetArgs([]string{"session", "stage", "--pid", pidStr, "--agent", "codex", "--transfer", "fresh"})
	if err := rootOK.Execute(); err != nil {
		t.Fatalf("session stage --agent codex --transfer fresh failed: %v", err)
	}
	if len(ctrl.stageCalls) != 1 || ctrl.stageCalls[0].ChangeSet.TransferMode != "fresh" {
		t.Fatalf("unexpected stage calls: %+v", ctrl.stageCalls)
	}
}

func TestSessionApplyAndRestart_QuietFlag(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	// 1. session apply --quiet (without other flags) sends Quiet: true.
	root := buildRootCmd(nil)
	root.SetIn(strings.NewReader(string(key) + "\n"))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--ui-bridge-stdin", "--quiet"})
	if err := root.Execute(); err != nil {
		t.Fatalf("session apply --quiet failed: %v", err)
	}

	// 2. restart -q --with k8s sends WithCaps:["k8s"] and Quiet: true.
	root2 := buildRootCmd(nil)
	root2.SetIn(strings.NewReader(string(key)))
	out.Reset()
	root2.SetOut(&out)
	root2.SetArgs([]string{"restart", "--pid", pidStr, "--with", "k8s", "--ui-bridge-stdin", "-q"})
	if err := root2.Execute(); err != nil {
		t.Fatalf("restart -q failed: %v", err)
	}

	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if len(ctrl.applyCalls) != 2 {
		t.Fatalf("applyCalls = %d, want 2", len(ctrl.applyCalls))
	}
	if ctrl.applyCalls[0].ChangeSet == nil || !ctrl.applyCalls[0].ChangeSet.Quiet || !ctrl.applyCalls[0].ChangeSet.IsEmpty() {
		t.Errorf("call[0] ChangeSet = %+v, want Quiet=true and IsEmpty=true", ctrl.applyCalls[0].ChangeSet)
	}
	if ctrl.applyCalls[1].ChangeSet == nil || !ctrl.applyCalls[1].ChangeSet.Quiet || len(ctrl.applyCalls[1].ChangeSet.WithCaps) != 1 || ctrl.applyCalls[1].ChangeSet.WithCaps[0] != "k8s" {
		t.Errorf("call[1] ChangeSet = %+v, want Quiet=true and WithCaps=[k8s]", ctrl.applyCalls[1].ChangeSet)
	}
}

func TestSessionApply_SendsReviewedStagedChangeSetAndHash(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	staged := session.ChangeSet{WithCaps: []string{"go"}}
	ctrl.mu.Lock()
	ctrl.inspectResp.Staged = &staged
	ctrl.inspectResp.StagedHash = staged.Hash()
	ctrl.mu.Unlock()

	root := buildRootCmd(nil)
	root.SetIn(strings.NewReader(string(key) + "\n"))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--ui-bridge-stdin"})
	if err := root.Execute(); err != nil {
		t.Fatalf("session apply failed: %v", err)
	}

	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if len(ctrl.applyCalls) != 1 {
		t.Fatalf("applyCalls = %d, want 1", len(ctrl.applyCalls))
	}
	got := ctrl.applyCalls[0]
	if got.ChangeSet == nil || len(got.ChangeSet.WithCaps) != 1 || got.ChangeSet.WithCaps[0] != "go" {
		t.Fatalf("apply ChangeSet = %+v, want WithCaps=[go]", got.ChangeSet)
	}
	if got.ExpectedHash != staged.Hash() {
		t.Fatalf("apply ExpectedHash = %q, want %q", got.ExpectedHash, staged.Hash())
	}
	if got.ExpectedStagedHash != staged.Hash() {
		t.Fatalf("apply ExpectedStagedHash = %q, want %q", got.ExpectedStagedHash, staged.Hash())
	}
}

func TestSessionApply_QuietPreservesStagedChangeSetAndHashes(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	srv, ctrl, key := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{})
	pidStr := strconv.Itoa(srv.Meta().PID)

	staged := session.ChangeSet{WithCaps: []string{"go"}}
	ctrl.mu.Lock()
	ctrl.inspectResp.Staged = &staged
	ctrl.inspectResp.StagedHash = staged.Hash()
	ctrl.mu.Unlock()

	root := buildRootCmd(nil)
	root.SetIn(strings.NewReader(string(key) + "\n"))
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"session", "apply", "--pid", pidStr, "--ui-bridge-stdin", "--quiet"})
	if err := root.Execute(); err != nil {
		t.Fatalf("session apply --quiet with staged changes failed: %v", err)
	}

	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if len(ctrl.applyCalls) != 1 {
		t.Fatalf("applyCalls = %d, want 1", len(ctrl.applyCalls))
	}
	got := ctrl.applyCalls[0]
	if got.ChangeSet == nil || !got.ChangeSet.Quiet || len(got.ChangeSet.WithCaps) != 1 || got.ChangeSet.WithCaps[0] != "go" {
		t.Fatalf("apply --quiet ChangeSet = %+v, want Quiet=true and WithCaps=[go]", got.ChangeSet)
	}
	if got.ExpectedHash != staged.Hash() {
		t.Fatalf("apply --quiet ExpectedHash = %q, want %q", got.ExpectedHash, staged.Hash())
	}
	if got.ExpectedStagedHash != staged.Hash() {
		t.Fatalf("apply --quiet ExpectedStagedHash = %q, want %q", got.ExpectedStagedHash, staged.Hash())
	}
}

func (m *mockCtlController) OpenModal(_ context.Context, req sessionctl.OpenModalRequest) (sessionctl.OpenModalResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.openErr != nil {
		return sessionctl.OpenModalResponse{}, m.openErr
	}
	m.openCalls = append(m.openCalls, req)
	if m.openResp != nil {
		return *m.openResp, nil
	}
	return sessionctl.OpenModalResponse{
		SchemaVersion: sessionctl.SchemaVersion,
		PID:           m.inspectResp.Meta.PID,
		Opened:        true,
		State:         "modal_open",
		Tab:           req.Tab,
		Section:       req.Section,
	}, nil
}

func TestSessionOpenCmd_TargetsByPaneAndTabSection(t *testing.T) {
	_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
	panes := sessionctl.Panes{TmuxPane: "%99"}
	srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "", panes)

	root := buildRootCmd(nil)
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"session", "open", "--pane", "%99", "--tab", "status", "--section", "health", "--format", "json"})
	if err := root.Execute(); err != nil {
		t.Fatalf("session open failed: %v", err)
	}

	var resp sessionctl.OpenModalResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("decode session open JSON: %v\n%s", err, out.String())
	}
	if !resp.Opened || resp.PID != srv.Meta().PID || resp.Tab != "status" || resp.Section != "health" {
		t.Fatalf("session open resp = %+v, want opened=true pid=%d status/health", resp, srv.Meta().PID)
	}
	ctrl.mu.Lock()
	defer ctrl.mu.Unlock()
	if len(ctrl.openCalls) != 1 || ctrl.openCalls[0].Tab != "status" || ctrl.openCalls[0].Section != "health" {
		t.Fatalf("openCalls = %+v", ctrl.openCalls)
	}

	// Non-matching pane must return non-zero error so mux fallback triggers.
	rootMiss := buildRootCmd(nil)
	rootMiss.SetArgs([]string{"session", "open", "--pane", "%does-not-exist", "--tab", "status"})
	if err := rootMiss.Execute(); err == nil {
		t.Fatal("expected error when no session owns target pane")
	}
}

func TestSessionListAndInspect_SanitizesControlSequences(t *testing.T) {
	oscTitle := "\x1b]0;pwned\x07"
	sgrRed := "\x1b[31m"
	sgrReset := "\x1b[0m"

	t.Run("printInspectHuman strips escape sequences", func(t *testing.T) {
		var buf bytes.Buffer
		resp := sessionctl.InspectResponse{
			Meta: sessionctl.Meta{
				PID:              1234,
				AideSessionID:    "sess" + oscTitle,
				HarnessSessionID: "hsess" + sgrRed,
				CWD:              "/tmp/" + oscTitle + "evil" + sgrRed,
			},
			ChildPID:   5678,
			Generation: 2,
			HostState: "running" + oscTitle,
			Effective: sessionctl.InspectPolicy{
				Harness:      "claude" + sgrRed,
				Profile:      "work" + oscTitle,
				Gateway:      "corp" + sgrRed,
				NetworkMode:  "outbound" + sgrReset,
				ActiveCaps:   []sessionctl.CapabilitySummary{{Name: "go" + oscTitle}},
				ActiveGuards: []string{"base" + sgrRed},
			},
			Staged:     &session.ChangeSet{WithCaps: []string{"docker" + oscTitle}},
			StagedHash: "hash" + sgrRed,
		}

		printInspectHuman(&buf, resp)
		got := buf.String()
		if strings.ContainsAny(got, "\x1b\x07\r") {
			t.Fatalf("printInspectHuman output contains raw control bytes: %q", got)
		}
		for _, want := range []string{"/tmp/]0;pwnedevil[31m", "claude[31m", "work]0;pwned", "go]0;pwned", "base[31m", "corp[31m", "outbound[0m", "docker]0;pwned"} {
			if !strings.Contains(got, want) {
				t.Errorf("printInspectHuman output missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("session list strips escape sequences from metadata", func(t *testing.T) {
		_, stateDir, repoDir := setupIsolatedSessionCtlEnv(t)
		srv, ctrl, _ := startMockSessionServer(t, stateDir, repoDir, "", sessionctl.Panes{
			TmuxPane: "%55" + oscTitle,
		})
		_ = ctrl

		// Rewrite the session metadata file on disk with control sequences in
		// ProjectRoot, Harness, Profile, and Panes, preserving socket/PID.
		meta := srv.Meta()
		meta.Harness = "claude" + sgrRed
		meta.Profile = "work" + oscTitle
		meta.ProjectRoot = "/tmp/proj" + oscTitle + sgrRed
		meta.CWD = "/tmp/cwd" + oscTitle
		meta.Panes.TmuxPane = "%55" + sgrRed
		raw, err := json.Marshal(meta)
		if err != nil {
			t.Fatal(err)
		}
		metaPath := sessionctl.MetaPath(stateDir, meta.PID)
		if err := os.WriteFile(metaPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		root := buildRootCmd(nil)
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs([]string{"session", "list"})
		if err := root.Execute(); err != nil {
			t.Fatalf("session list failed: %v", err)
		}
		got := out.String()
		if strings.ContainsAny(got, "\x1b\x07\r") {
			t.Fatalf("session list output contains raw control bytes: %q", got)
		}
		for _, want := range []string{"claude[31m", "work]0;pwned", "/tmp/proj]0;pwned[31m", "%55[31m"} {
			if !strings.Contains(got, want) {
				t.Errorf("session list output missing %q:\n%s", want, got)
			}
		}
	})
}

func TestSessionCommands_FailClosedWithoutHomeOrXDGStateHome(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_STATE_HOME", "")

	root := buildRootCmd(nil)
	root.SetArgs([]string{"session", "list"})
	if err := root.Execute(); err == nil {
		t.Fatal("expected session list to fail when HOME and XDG_STATE_HOME are unset")
	}

	var tf sessionTargetFlags
	if _, _, err := tf.resolve(nil); err == nil {
		t.Fatal("expected sessionTargetFlags.resolve to fail when HOME and XDG_STATE_HOME are unset")
	}
}

func TestChangeSetFlags_EnvAllowAndFormatSummary(t *testing.T) {
	var cf changeSetFlags
	cmd := &cobra.Command{Use: "test"}
	cf.register(cmd)
	if err := cmd.ParseFlags([]string{"--env-allow", "FOO_VAR,BAR_*", "--unset-env-allow", "OLD_VAR"}); err != nil {
		t.Fatalf("ParseFlags: %v", err)
	}
	cs, err := cf.build(cmd)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(cs.EnvAllow) != 2 || cs.EnvAllow[0] != "FOO_VAR" || cs.EnvAllow[1] != "BAR_*" {
		t.Fatalf("unexpected EnvAllow: %+v", cs.EnvAllow)
	}
	if len(cs.UnsetEnvAllow) != 1 || cs.UnsetEnvAllow[0] != "OLD_VAR" {
		t.Fatalf("unexpected UnsetEnvAllow: %+v", cs.UnsetEnvAllow)
	}
	cs.ResumeTarget = &session.ResumeTarget{Harness: "codex", HarnessSessionID: "sess-123"}
	summary := formatChangeSetSummary(&cs, "claude", "transfer", "")
	for _, want := range []string{"+env=[FOO_VAR,BAR_*]", "-env=[OLD_VAR]", "resume=codex:sess-123"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q missing %q", summary, want)
		}
	}
}

func TestSessionHistoryCmd_ReanchorsAndLaunchesSelectedHarness(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: work\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte("agent: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	targetDir := filepath.Join(home, "repo-b")
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	origPicker := runSessionHistoryPicker
	origLaunch := runSessionHistoryLaunch
	t.Cleanup(func() {
		runSessionHistoryPicker = origPicker
		runSessionHistoryLaunch = origLaunch
	})

	var pickedProfile string
	runSessionHistoryPicker = func(_ *cobra.Command, _ *config.Config, _, _, _, profileName string, _ config.Context) (convsearch.LaunchAction, bool, error) {
		pickedProfile = profileName
		return convsearch.LaunchAction{
			Kind:          convsearch.LaunchResume,
			TargetHarness: "codex",
			SourceHarness: "codex",
			SessionID:     "sess-codex-99",
			Workspace:     targetDir,
		}, true, nil
	}

	var gotLauncher *launcher.Launcher
	var gotCWD, gotAgent string
	runSessionHistoryLaunch = func(l *launcher.Launcher, cwd, agentOverride string) error {
		gotLauncher = l
		gotCWD = cwd
		gotAgent = agentOverride
		return nil
	}

	cmd := sessionHistoryCmd()
	var errBuf bytes.Buffer
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"--profile", "work"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sessionHistoryCmd failed: %v", err)
	}
	if pickedProfile != "work" {
		t.Fatalf("pickedProfile = %q, want work", pickedProfile)
	}
	if gotAgent != "codex" {
		t.Fatalf("agentOverride = %q, want codex", gotAgent)
	}
	if !samePathForTest(gotCWD, targetDir) {
		t.Fatalf("cwd = %q, want %q", gotCWD, targetDir)
	}
	if gotLauncher == nil || !gotLauncher.ResumeSet || gotLauncher.Resume != "sess-codex-99" || gotLauncher.Profile != "work" {
		t.Fatalf("unexpected Launcher: %+v", gotLauncher)
	}
	if gotLauncher.Execer == nil || gotLauncher.ConsentStore == nil {
		t.Fatalf("expected non-nil Execer and ConsentStore on Launcher, got Execer=%v ConsentStore=%v", gotLauncher.Execer, gotLauncher.ConsentStore)
	}
	if !strings.Contains(errBuf.String(), "your shell is still in") {
		t.Fatalf("expected post-exit shell CWD reminder, got: %q", errBuf.String())
	}
}

func TestSessionHistoryCmd_RejectsCrossProfileAndHomeWorkspace(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	corpDir := filepath.Join(home, "corp", "payments")
	if err := os.MkdirAll(corpDir, 0o755); err != nil {
		t.Fatal(err)
	}
	corpYAML := fmt.Sprintf("agent: claude\nmatch:\n  - path: %q\n", filepath.Join(home, "corp")+"/**")
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "corp.yaml"), []byte(corpYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	startDir := filepath.Join(home, "personal-repo")
	if err := os.MkdirAll(startDir, 0o755); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(startDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	origPicker := runSessionHistoryPicker
	origLaunch := runSessionHistoryLaunch
	t.Cleanup(func() {
		runSessionHistoryPicker = origPicker
		runSessionHistoryLaunch = origLaunch
	})
	runSessionHistoryLaunch = func(*launcher.Launcher, string, string) error {
		t.Fatal("runSessionHistoryLaunch must not be called when workspace validation fails")
		return nil
	}

	symlinkToCorp := filepath.Join(startDir, "sneaky-link")
	if err := os.Symlink(corpDir, symlinkToCorp); err != nil {
		t.Fatal(err)
	}
	symlinkToRoot := filepath.Join(startDir, "root-link")
	if err := os.Symlink("/", symlinkToRoot); err != nil {
		t.Fatal(err)
	}

	for _, badWS := range []string{home, filepath.Dir(home), cfgDir, corpDir, symlinkToCorp, symlinkToRoot} {
		runSessionHistoryPicker = func(*cobra.Command, *config.Config, string, string, string, string, config.Context) (convsearch.LaunchAction, bool, error) {
			return convsearch.LaunchAction{
				Kind:          convsearch.LaunchResume,
				TargetHarness: "claude",
				SourceHarness: "claude",
				SessionID:     "sess-claude-1",
				Workspace:     badWS,
			}, true, nil
		}
		cmd := sessionHistoryCmd()
		cmd.SetArgs([]string{"--profile", "default"})
		if err := cmd.Execute(); err == nil {
			t.Fatalf("expected sessionHistoryCmd to reject workspace %q for profile default", badWS)
		}
		curWD, _ := os.Getwd()
		if !samePathForTest(curWD, startDir) {
			t.Fatalf("os.Chdir occurred despite rejected workspace %q: cwd=%q want %q", badWS, curWD, startDir)
		}
	}
}

func samePathForTest(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA == nil && errB == nil {
		return filepath.Clean(ra) == filepath.Clean(rb)
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

func TestSessionHistoryCmd_ResolvesIncludedGitRemoteSameAsLaunch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found on PATH")
	}
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	workYAML := "agent: claude\nmatch:\n  - remote: github.com/work-org/*\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "work.yaml"), []byte(workYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	repoDir := filepath.Join(home, "work-repo")
	initCmd := exec.Command("git", "init", repoDir)
	initCmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	incPath := filepath.Join(repoDir, ".git", "work-remote.inc")
	if err := os.WriteFile(incPath, []byte("[remote \"origin\"]\n\turl = git@github.com:work-org/api.git\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCfg := "[core]\n\trepositoryformatversion = 0\n[include]\n\tpath = work-remote.inc\n"
	if err := os.WriteFile(filepath.Join(repoDir, ".git", "config"), []byte(gitCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	origPicker := runSessionHistoryPicker
	t.Cleanup(func() { runSessionHistoryPicker = origPicker })

	var pickedProfile string
	runSessionHistoryPicker = func(_ *cobra.Command, _ *config.Config, _, _, _, profileName string, _ config.Context) (convsearch.LaunchAction, bool, error) {
		pickedProfile = profileName
		return convsearch.LaunchAction{}, false, nil
	}

	cmd := sessionHistoryCmd()
	if err := cmd.Execute(); err != nil {
		t.Fatalf("sessionHistoryCmd: %v", err)
	}
	if pickedProfile != "work" {
		t.Fatalf("pickedProfile = %q, want work (must resolve included git remote identically to launch)", pickedProfile)
	}
}

func TestSessionHistoryCmd_PreservesHandoffAndSettings(t *testing.T) {
	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	cfgDir := filepath.Join(xdg, "aide")
	if err := os.MkdirAll(filepath.Join(cfgDir, "profiles"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("default_profile: default\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "profiles", "default.yaml"), []byte("agent: claude\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })
	if err := os.Chdir(repoDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)

	origLaunchpad := runLaunchpadPicker
	origSettings := runLaunchpadSettings
	origLaunch := runSessionHistoryLaunch
	t.Cleanup(func() {
		runLaunchpadPicker = origLaunchpad
		runLaunchpadSettings = origSettings
		runSessionHistoryLaunch = origLaunch
	})

	t.Run("preserves LaunchHandoff across harnesses", func(t *testing.T) {
		runLaunchpadPicker = func(_ *cobra.Command, opts launchpadOptions) (convsearch.LaunchAction, bool, error) {
			if !opts.PinTargetHarness || opts.DefaultHarness != "codex" {
				t.Fatalf("unexpected opts: PinTargetHarness=%v DefaultHarness=%q", opts.PinTargetHarness, opts.DefaultHarness)
			}
			return convsearch.LaunchAction{
				Kind:          convsearch.LaunchHandoff,
				TargetHarness: "codex",
				SourceHarness: "claude",
				SessionID:     "sess-claude-42",
				Workspace:     repoDir,
			}, true, nil
		}

		var gotL *launcher.Launcher
		var gotAgent string
		runSessionHistoryLaunch = func(l *launcher.Launcher, _ string, agentOverride string) error {
			gotL = l
			gotAgent = agentOverride
			return nil
		}

		cmd := sessionHistoryCmd()
		cmd.SetArgs([]string{"--agent", "codex"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("sessionHistoryCmd handoff failed: %v", err)
		}
		if gotAgent != "codex" {
			t.Fatalf("agentOverride = %q, want codex", gotAgent)
		}
		if gotL == nil || gotL.ResumeSet || gotL.HandoffSource == nil {
			t.Fatalf("expected HandoffSource and ResumeSet=false, got launcher=%+v", gotL)
		}
		if gotL.HandoffSource.Harness != "claude" || gotL.HandoffSource.SessionID != "sess-claude-42" {
			t.Fatalf("unexpected HandoffSource: %+v", gotL.HandoffSource)
		}
	})

	t.Run("handles LaunchSettings without failing on empty session ID", func(t *testing.T) {
		pickerCalls := 0
		settingsCalls := 0
		runLaunchpadPicker = func(_ *cobra.Command, _ launchpadOptions) (convsearch.LaunchAction, bool, error) {
			pickerCalls++
			if pickerCalls == 1 {
				return convsearch.LaunchAction{Kind: convsearch.LaunchSettings}, true, nil
			}
			return convsearch.LaunchAction{}, false, nil
		}
		runLaunchpadSettings = func(_ *cobra.Command, profileName, agentOverride string) error {
			settingsCalls++
			if profileName != "default" || agentOverride != "codex" {
				t.Errorf("settings args = (%q, %q), want (default, codex)", profileName, agentOverride)
			}
			return nil
		}
		runSessionHistoryLaunch = func(*launcher.Launcher, string, string) error {
			t.Fatal("runSessionHistoryLaunch must not run when LaunchSettings is followed by cancel")
			return nil
		}

		cmd := sessionHistoryCmd()
		cmd.SetArgs([]string{"--agent", "codex"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("sessionHistoryCmd settings failed: %v", err)
		}
		if settingsCalls != 1 || pickerCalls != 2 {
			t.Fatalf("settingsCalls=%d pickerCalls=%d, want 1 and 2", settingsCalls, pickerCalls)
		}
	})
}

func TestNewInteractiveLauncher_SetsSharedRuntimeDeps(t *testing.T) {
	l := newInteractiveLauncher(false)
	if l.Execer == nil {
		t.Fatal("expected Execer to be non-nil")
	}
	if l.ConsentStore == nil {
		t.Fatal("expected ConsentStore to be non-nil")
	}
	if l.ForceNonTTYSecrets {
		t.Fatal("expected ForceNonTTYSecrets=false")
	}
	if l.Version != version || l.Commit != commit || l.BuildDate != date {
		t.Fatalf("build metadata mismatch: got (%q, %q, %q), want (%q, %q, %q)", l.Version, l.Commit, l.BuildDate, version, commit, date)
	}

	lJSON := newInteractiveLauncher(true)
	if lJSON.Interactive || !lJSON.ForceNonTTYSecrets {
		t.Fatalf("expected Interactive=false, ForceNonTTYSecrets=true when forceNonTTY=true; got (%v, %v)", lJSON.Interactive, lJSON.ForceNonTTYSecrets)
	}
}
