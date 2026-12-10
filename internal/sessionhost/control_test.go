package sessionhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
)

func shortCtlDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sh-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func TestHost_OpenModal_RequestRestart_ConcurrentRace(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		signaled := false
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if !signaled && strings.Contains(outBuf.String(), "RACE_READY") {
					signaled = true
					close(ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	var genCount atomic.Int32
	modalRunner := &fakeModalRunner{
		run: func(ctx context.Context, _ ModalRequest) (ModalResult, error) {
			select {
			case <-ctx.Done():
			case <-time.After(5 * time.Millisecond):
			}
			return ModalResult{Outcome: ModalOutcomeClose}, nil
		},
	}

	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		ModalRunner:  modalRunner,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			genCount.Store(int32(gen))
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", "printf 'RACE_READY\\n'; IFS= read -r _; exit 0"},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'RACE_READY\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	if err != nil {
		closeTestPTY(ptmx, tty, drainDone)
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	runFinished := make(chan struct{})
	var closePTYOnce sync.Once
	cleanupPTY := func() {
		closePTYOnce.Do(func() {
			closeTestPTY(ptmx, tty, drainDone)
		})
	}
	defer func() {
		runCancel()
		select {
		case <-runFinished:
		case rerr := <-errCh:
			_ = rerr
			close(runFinished)
		case <-time.After(5 * time.Second):
			t.Errorf("timeout waiting for Host.Run exit during cleanup")
		}
		cleanupPTY()
	}()
	go func() {
		errCh <- h.Run(runCtx)
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for RACE_READY")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}

	gotHost := hostRef.Load()
	if gotHost == nil {
		t.Fatal("OnReady did not capture host")
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 12 {
			_ = gotHost.OpenModal()
			time.Sleep(2 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for range 4 {
			_ = gotHost.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}})
			time.Sleep(3 * time.Millisecond)
		}
	}()
	wg.Wait()

	gotHost.closeActiveModal()
	if got := HostState(gotHost.state.Load()); got != StatePassThrough {
		t.Errorf("final HostState = %v, want StatePassThrough", got)
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case runErr := <-errCh:
		close(runFinished)
		if runErr != nil {
			t.Fatalf("Run err: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanupPTY()
	if genCount.Load() < 2 {
		t.Errorf("expected at least 2 generations, got %d", genCount.Load())
	}
}

func TestHost_Control_StageOpenModalApplyInvalidDiscardAndTrackedSID(t *testing.T) {
	t.Parallel()

	stateDir := shortCtlDir(t)
	rtDir := t.TempDir()
	sessDir := t.TempDir()
	store := session.NewStore(sessDir)

	st := testSessionState(t)
	if err := store.Save(st); err != nil {
		t.Fatalf("store.Save: %v", err)
	}

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	modalOpened := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var r1, r2, r3 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !r1 && strings.Contains(snap, "CTL_GEN1") {
					r1 = true
					close(ready)
				}
				if !r2 && strings.Contains(snap, "\x1b[?1049h") {
					r2 = true
					close(modalOpened)
				}
				if !r3 && strings.Contains(snap, "CTL_GEN2") {
					r3 = true
					close(gen2Ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	var persistCalled atomic.Bool
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		StateDir:     stateDir,
		RuntimeDir:   rtDir,
		SessionStore: store,
		GraceTimeout: 500 * time.Millisecond,
		Panes: sessionctl.Panes{
			RexBlock:  "block:test-1",
			TmuxPane:  "%5",
			HerdrPane: "hp-1",
		},
		ModalRunner: &fakeModalRunner{
			run: func(ctx context.Context, _ ModalRequest) (ModalResult, error) {
				<-ctx.Done()
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			},
		},
		ValidateChangeSet: func(_ context.Context, _ string, cs session.ChangeSet) error {
			for _, c := range cs.WithCaps {
				if c == "bad-cap" {
					return errors.New("unknown capability bad-cap")
				}
			}
			return nil
		},
		PersistScope: func(_ context.Context, _, _ session.State, cs *session.ChangeSet) error {
			if cs != nil && cs.Scope == session.ScopeProject {
				persistCalled.Store(true)
			}
			return nil
		},
		PrepareGeneration: func(_ context.Context, cand session.State, cs *session.ChangeSet, gen int) (*GenerationSpec, error) {
			if cs != nil {
				for _, c := range cs.WithCaps {
					if c == "bad-cap" {
						return nil, errors.New("unknown capability bad-cap")
					}
				}
			}
			marker := fmt.Sprintf("CTL_GEN%d", gen)
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("printf '%s\\n'; IFS= read -r _; exit 0", marker)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'CTL_GEN1\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	if err != nil {
		closeTestPTY(ptmx, tty, drainDone)
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	runFinished := make(chan struct{})
	var closePTYOnce sync.Once
	cleanupPTY := func() {
		closePTYOnce.Do(func() {
			closeTestPTY(ptmx, tty, drainDone)
		})
	}
	defer func() {
		runCancel()
		select {
		case <-runFinished:
		case rerr := <-errCh:
			_ = rerr
			close(runFinished)
		case <-time.After(5 * time.Second):
			t.Errorf("timeout waiting for Host.Run exit during cleanup")
		}
		cleanupPTY()
	}()
	go func() {
		errCh <- h.Run(runCtx)
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for CTL_GEN1")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}

	gotHost := hostRef.Load()
	if gotHost == nil {
		t.Fatal("OnReady not called")
	}

	// 1. runtimeTrackLoop syncs $AIDE_RUNTIME_DIR/session_id live to meta.json.
	if err := os.WriteFile(filepath.Join(rtDir, "session_id"), []byte("tracked-sid-live-777\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		insp, ierr := gotHost.InspectControl(context.Background())
		if ierr == nil && insp.Meta.HarnessSessionID == "tracked-sid-live-777" && insp.Meta.Panes.RexBlock == "block:test-1" {
			synced = true
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if !synced {
		t.Fatalf("runtimeTrackLoop did not sync tracked session_id into InspectControl/meta.json")
	}

	// 2. Stage with invalid cap -> 422 without opening modal or emitting blocked.
	if _, serr := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"bad-cap"}},
	}); serr == nil {
		t.Fatal("expected StageControl error for bad-cap")
	}

	// 3. Stage with open_modal=true using a cancelled-after-return request context -> modal stays open!
	reqCtx, reqCancel := context.WithCancel(context.Background())
	stageResp, err := gotHost.StageControl(reqCtx, sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}, Scope: session.ScopeProject},
		OpenModal: true,
	})
	reqCancel()
	if err != nil {
		t.Fatalf("StageControl: %v", err)
	}
	if !stageResp.ModalOpened {
		t.Error("expected StageControl ModalOpened=true")
	}
	select {
	case <-modalOpened:
	case <-time.After(3 * time.Second):
		t.Fatalf("modal did not enter alt-screen; out=%q", outBuf.String())
	}
	// Modal must still be open even though reqCtx was cancelled.
	time.Sleep(50 * time.Millisecond)
	if got := HostState(gotHost.state.Load()); got != StateModalOpen {
		t.Errorf("expected modal to remain open on host runCtx, got state=%v", got)
	}
	if !strings.Contains(outBuf.String(), "\x1b]7501;state=blocked:kind=permission:id=aide-stage") {
		t.Errorf("missing OSC 7501 blocked event in output")
	}

	// 4. Discard clears staged state and emits OSC 7501 clear.
	discResp, err := gotHost.DiscardControl(context.Background())
	if err != nil || !discResp.Discarded {
		t.Fatalf("DiscardControl = (%+v, %v)", discResp, err)
	}
	clearDeadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(clearDeadline) {
		if strings.Contains(outBuf.String(), "\x1b]7501;state=clear:id=aide-stage") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(outBuf.String(), "\x1b]7501;state=clear:id=aide-stage") {
		t.Errorf("missing OSC 7501 clear event in output: %q", outBuf.String())
	}

	// 5. Apply invalid ChangeSet returns 422 and keeps Gen 1 alive.
	if _, aerr := gotHost.ApplyControl(context.Background(), &session.ChangeSet{WithCaps: []string{"bad-cap"}}, "", nil); aerr == nil {
		t.Fatal("expected ApplyControl error for bad-cap")
	} else {
		var apiErr *sessionctl.APIError
		if !errors.As(aerr, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("ApplyControl error = %v, want 422", aerr)
		}
	}
	if gotHost.CurrentGeneration() != 1 {
		t.Errorf("CurrentGeneration = %d after failed apply, want 1", gotHost.CurrentGeneration())
	}

	// 6. Valid Apply restarts to Gen 2, calls PersistScope, updates meta.json, and exits modal.
	applyResp, err := gotHost.ApplyControl(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}, Scope: session.ScopeProject}, "", nil)
	if err != nil {
		t.Fatalf("ApplyControl valid: %v", err)
	}
	if applyResp.Generation != 2 || !persistCalled.Load() {
		t.Errorf("applyResp=%+v persistCalled=%v", applyResp, persistCalled.Load())
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for CTL_GEN2")
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case runErr := <-errCh:
		close(runFinished)
		if runErr != nil {
			t.Fatalf("Run err: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanupPTY()

	// ctl/<pid>/ must be cleaned up on exit.
	if _, statErr := os.Stat(sessionctl.InstanceDir(stateDir, os.Getpid())); !os.IsNotExist(statErr) {
		t.Errorf("ctl/%d dir still exists after Host.Run exit", os.Getpid())
	}
}

func TestHost_Control_RealSubprocessPeerPIDAndCleanup(t *testing.T) {
	if os.Getenv("AIDE_TEST_HOST_SUBPROCESS") == "1" {
		runSubprocessHostHelper()
		return
	}

	stateDir := shortCtlDir(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(exe, "-test.run=^TestHost_Control_RealSubprocessPeerPIDAndCleanup$")
	cmd.Env = append(os.Environ(),
		"AIDE_TEST_HOST_SUBPROCESS=1",
		"AIDE_TEST_STATE_DIR="+stateDir,
	)

	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("pty.StartWithSize: %v", err)
	}
	defer func() { _ = ptmx.Close() }()

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	childProbeDone := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var g1, g2, p1 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !g1 && strings.Contains(snap, "SUBHOST_GEN1") {
					g1 = true
					close(gen1Ready)
				}
				if !p1 && strings.Contains(snap, "CHILD_DIAL_403_OK") {
					p1 = true
					close(childProbeDone)
				}
				if !g2 && strings.Contains(snap, "SUBHOST_GEN2") {
					g2 = true
					close(gen2Ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	select {
	case <-gen1Ready:
	case <-time.After(10 * time.Second):
		t.Fatalf("timeout waiting for SUBHOST_GEN1; out=%q", outBuf.String())
	}

	hostPID := cmd.Process.Pid
	var meta sessionctl.Meta
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		metas, derr := sessionctl.Discover(stateDir)
		if derr == nil && len(metas) == 1 && metas[0].PID == hostPID {
			meta = metas[0]
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if meta.PID != hostPID || meta.Socket == "" {
		t.Fatalf("Discover did not find host PID %d in %q", hostPID, stateDir)
	}

	// Sibling (test runner parent) GET /v1/inspect -> 200 OK.
	cli := sessionctl.NewClient(meta.Socket)
	insp, err := cli.Inspect(context.Background())
	if err != nil {
		t.Fatalf("sibling Inspect: %v", err)
	}
	if insp.Meta.PID != hostPID || insp.Generation != 1 {
		t.Errorf("unexpected inspect: %+v", insp)
	}

	// Child inside the sessionhost PTY dialing api.sock -> 403 Forbidden.
	_, _ = ptmx.Write([]byte("PROBE:" + meta.Socket + "\n"))
	select {
	case <-childProbeDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("child probe inside PTY did not report 403; out=%q", outBuf.String())
	}

	// Bad HMAC -> 403 without restart.
	wrongKey := []byte(strings.Repeat("z", 32))
	if _, aerr := cli.Apply(context.Background(), wrongKey, hostPID, &session.ChangeSet{WithCaps: []string{"k8s"}}); aerr == nil {
		t.Fatal("expected 403 on wrong HMAC")
	} else {
		var apiErr *sessionctl.APIError
		if !errors.As(aerr, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
			t.Errorf("wrong HMAC err = %v, want 403", aerr)
		}
	}

	// Forged wrapped ApplyRequest with wrong change_set_hash or unknown_field -> 403 (never 409/400 oracle).
	rawClient := &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", meta.Socket)
			},
		},
	}
	for _, tc := range []struct {
		name string
		body string
	}{
		{
			name: "forged_hash_mismatch",
			body: fmt.Sprintf(`{"change_set":{"with_caps":["k8s"]},"change_set_hash":"deadbeef","hmac":%q}`, strings.Repeat("0", 64)),
		},
		{
			name: "forged_unknown_field",
			body: fmt.Sprintf(`{"change_set":{"with_caps":["k8s"]},"unknown_field":1,"hmac":%q}`, strings.Repeat("0", 64)),
		},
	} {
		req, rerr := http.NewRequestWithContext(context.Background(), http.MethodPost, "http://aide.local/v1/apply", strings.NewReader(tc.body))
		if rerr != nil {
			t.Fatal(rerr)
		}
		resp, derr := rawClient.Do(req)
		if derr != nil {
			t.Fatalf("%s request failed: %v", tc.name, derr)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s status = %d, want 403", tc.name, resp.StatusCode)
		}
	}

	// Valid ui-bridge.key HMAC -> 200 and Gen 2 spawns.
	key, err := sessionctl.ReadUIBridgeKey(stateDir)
	if err != nil {
		t.Fatalf("ReadUIBridgeKey: %v", err)
	}
	applyResp, err := cli.Apply(context.Background(), key, hostPID, &session.ChangeSet{WithCaps: []string{"k8s"}})
	if err != nil {
		t.Fatalf("valid Apply: %v", err)
	}
	if applyResp.Generation != 2 {
		t.Errorf("applyResp.Generation = %d, want 2", applyResp.Generation)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for SUBHOST_GEN2; out=%q", outBuf.String())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	if werr := cmd.Wait(); werr != nil {
		t.Fatalf("subprocess host exit err: %v\nout=%q", werr, outBuf.String())
	}
	<-drainDone

	if metas, _ := sessionctl.Discover(stateDir); len(metas) != 0 {
		t.Errorf("expected 0 sessions after exit, got %+v", metas)
	}
}

func runSubprocessHostHelper() {
	if sock := os.Getenv("AIDE_CHILD_PROBE_SOCK"); sock != "" {
		cli := &http.Client{
			Timeout: 3 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "unix", sock)
				},
			},
		}
		resp, err := cli.Get("http://aide.local/v1/inspect")
		if err != nil {
			os.Exit(2)
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden {
			fmt.Println("CHILD_DIAL_403_OK")
			os.Exit(0)
		}
		fmt.Printf("CHILD_DIAL_UNEXPECTED=%d\n", resp.StatusCode)
		os.Exit(1)
	}

	if err := runSubprocessHostBody(); err != nil {
		b, _ := json.Marshal(err.Error())
		_, _ = fmt.Fprintf(os.Stderr, "host err: %s\n", string(b))
		os.Exit(1)
	}
}

func runSubprocessHostBody() error {
	stateDir := os.Getenv("AIDE_TEST_STATE_DIR")
	exe, _ := os.Executable()
	tmpDir, _ := os.MkdirTemp("", "shh-")
	defer func() { _ = os.RemoveAll(tmpDir) }()

	st, _ := session.NewState(time.Now())
	st.CWD = tmpDir
	st.ProjectRoot = tmpDir
	st.Profile = "default"
	st.Harness = "claude"

	childScript := fmt.Sprintf(`
printf 'SUBHOST_GEN%%s\n' "$GEN_NUM"
while IFS= read -r line; do
  case "$line" in
    PROBE:*)
      sock="${line#PROBE:}"
      TERM=dumb NO_COLOR=1 CI=1 AIDE_TEST_HOST_SUBPROCESS=1 AIDE_CHILD_PROBE_SOCK="$sock" %q -test.run='^TestHost_Control_RealSubprocessPeerPIDAndCleanup$' </dev/null
      ;;
    QUIT)
      exit 0
      ;;
  esac
done
`, exe)

	makeSpec := func(cand session.State, gen int) *GenerationSpec {
		return &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", childScript},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color", fmt.Sprintf("GEN_NUM=%d", gen)},
			State:  cand,
		}
	}

	return Run(Config{
		OuterStdin:   os.Stdin,
		OuterStdout:  os.Stdout,
		Stderr:       io.Discard,
		HomeDir:      tmpDir,
		StateDir:     stateDir,
		GraceTimeout: 500 * time.Millisecond,
		Initial:      makeSpec(st, 1),
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			return makeSpec(cand, gen), nil
		},
	})
}

func TestHost_Control_ApplyControl_AuthBeforeOracle(t *testing.T) {
	t.Parallel()

	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:  os.Stdin,
		OuterStdout: os.Stdout,
		Stderr:      io.Discard,
		HomeDir:     t.TempDir(),
		Initial: &GenerationSpec{
			Binary: "/bin/true",
			Args:   []string{"/bin/true"},
			State:  st,
		},
	})
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	h.stateMu.Lock()
	h.hostExiting = true
	h.stagedChangeSet = &session.ChangeSet{WithCaps: []string{"k8s"}}
	h.stateMu.Unlock()

	authErr := &sessionctl.APIError{
		StatusCode: http.StatusForbidden,
		Code:       "invalid_hmac",
		Message:    "invalid hmac",
	}

	// Even when hostExiting=true AND expectedHash mismatches, verifyHMAC MUST run first -> 403.
	_, err = h.ApplyControl(context.Background(), nil, "deadbeef", func(_ session.ChangeSet) error {
		return authErr
	})
	var apiErr *sessionctl.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		t.Fatalf("ApplyControl with failing verifyHMAC = %v, want 403", err)
	}

	// Once verifyHMAC succeeds, hostExiting -> 409 host_exiting.
	_, err = h.ApplyControl(context.Background(), nil, "deadbeef", func(_ session.ChangeSet) error {
		return nil
	})
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "host_exiting" {
		t.Fatalf("ApplyControl with valid verifyHMAC and hostExiting = %v, want 409 host_exiting", err)
	}

	// When not exiting and verifyHMAC succeeds, mismatched hash -> 409 hash_mismatch.
	h.stateMu.Lock()
	h.hostExiting = false
	h.stateMu.Unlock()
	_, err = h.ApplyControl(context.Background(), nil, "deadbeef", func(_ session.ChangeSet) error {
		return nil
	})
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "hash_mismatch" {
		t.Fatalf("ApplyControl with valid verifyHMAC and wrong hash = %v, want 409 hash_mismatch", err)
	}
}

func TestHost_StaleModalCannotClobberSubsequentModal(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var g1, g2 bool
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if !g1 && strings.Contains(snap, "STALE_GEN1") {
					g1 = true
					close(ready)
				}
				if !g2 && strings.Contains(snap, "STALE_GEN2") {
					g2 = true
					close(gen2Ready)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var runCount atomic.Int32
	modal1Started := make(chan struct{})
	modal2Started := make(chan struct{})
	releaseModal2 := make(chan struct{})

	modalRunner := &fakeModalRunner{
		run: func(ctx context.Context, _ ModalRequest) (ModalResult, error) {
			n := runCount.Add(1)
			if n == 1 {
				close(modal1Started)
				<-ctx.Done()
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			}
			close(modal2Started)
			select {
			case <-ctx.Done():
			case <-releaseModal2:
			}
			return ModalResult{Outcome: ModalOutcomeClose}, nil
		},
	}

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		ModalRunner:  modalRunner,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("printf 'STALE_GEN%d\\n'; IFS= read -r _; exit 0", gen)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'STALE_GEN1\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	if err != nil {
		closeTestPTY(ptmx, tty, drainDone)
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	runFinished := make(chan struct{})
	var closePTYOnce sync.Once
	cleanupPTY := func() {
		closePTYOnce.Do(func() {
			closeTestPTY(ptmx, tty, drainDone)
		})
	}
	defer func() {
		runCancel()
		select {
		case <-runFinished:
		case rerr := <-errCh:
			_ = rerr
			close(runFinished)
		case <-time.After(5 * time.Second):
			t.Errorf("timeout waiting for Host.Run exit during cleanup")
		}
		cleanupPTY()
	}()
	go func() {
		errCh <- h.Run(runCtx)
	}()

	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for STALE_GEN1")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}
	gotHost := hostRef.Load()
	if gotHost == nil {
		t.Fatal("OnReady did not capture host")
	}

	// Open Modal #1.
	if !gotHost.OpenModal() {
		t.Fatal("OpenModal #1 failed")
	}
	select {
	case <-modal1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for modal #1")
	}
	gotHost.modalMu.Lock()
	ms1 := gotHost.activeModal
	gotHost.modalMu.Unlock()
	if ms1 == nil {
		t.Fatal("expected activeModal ms1")
	}

	// RequestRestart MUST cancel ms1, wait for <-ms1.done (alt-screen exit) before restarting.
	if err := gotHost.RequestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}); err != nil {
		t.Fatalf("RequestRestart: %v", err)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for STALE_GEN2")
	}

	// Verify \x1b[?1049l appeared before "↻ Restarting".
	outSnap := outBuf.String()
	exitAltIdx := strings.LastIndex(outSnap, "\x1b[?1049l")
	restartIdx := strings.Index(outSnap, "Restarting")
	if exitAltIdx < 0 || restartIdx < 0 || exitAltIdx > restartIdx {
		t.Errorf("expected \\x1b[?1049l (%d) before Restarting (%d)", exitAltIdx, restartIdx)
	}

	// Open Modal #2 and verify stale restoreVTFromModal(ms1) cannot clobber Modal #2.
	if !gotHost.OpenModal() {
		t.Fatal("OpenModal #2 failed")
	}
	select {
	case <-modal2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for modal #2")
	}
	if gotHost.restoreVTFromModal(ms1) {
		t.Fatal("stale restoreVTFromModal(ms1) should return false")
	}
	if got := HostState(gotHost.state.Load()); got != StateModalOpen {
		t.Errorf("HostState after stale restore = %v, want StateModalOpen", got)
	}
	gotHost.modalMu.Lock()
	curActive := gotHost.activeModal
	gotHost.modalMu.Unlock()
	if curActive == nil || curActive == ms1 {
		t.Errorf("activeModal was clobbered by stale ms1: %v", curActive)
	}

	close(releaseModal2)
	<-curActive.done
	if got := HostState(gotHost.state.Load()); got != StatePassThrough {
		t.Errorf("final HostState after Modal #2 close = %v, want StatePassThrough", got)
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case runErr := <-errCh:
		close(runFinished)
		if runErr != nil {
			t.Fatalf("Run err: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanupPTY()
}

func TestHost_StageControl_RejectsDuringStateRestarting_ConcurrentRace(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	var gen1Once, gen2Once sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if strings.Contains(snap, "TRAP_GEN1_READY") {
					gen1Once.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(snap, "TRAP_GEN2_READY") {
					gen2Once.Do(func() { close(gen2Ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	stateDir := shortCtlDir(t)

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once

	st := testSessionState(t)
	// Gen 1 traps SIGTERM for 300ms so StateRestarting is held open deterministically.
	gen1Script := "trap 'sleep 0.3; exit 0' TERM; printf 'TRAP_GEN1_READY\\n'; while true; do sleep 0.05; done"
	gen2Script := "printf 'TRAP_GEN2_READY\\n'; IFS= read -r _; exit 0"

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		StateDir:     stateDir,
		GraceTimeout: 2 * time.Second,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", gen2Script},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", gen1Script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	defer cleanup()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for TRAP_GEN1_READY")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}
	gotHost := hostRef.Load()
	if gotHost == nil {
		t.Fatal("OnReady did not capture host")
	}

	// Exercise hostController Inspect -> Stage -> Discard round-trip before restart.
	hc := &hostController{host: gotHost}
	if _, err := hc.Inspect(context.Background()); err != nil {
		t.Fatalf("hc.Inspect: %v", err)
	}
	if _, err := hc.Stage(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"docker"}},
	}); err != nil {
		t.Fatalf("hc.Stage pre-restart: %v", err)
	}
	if _, err := hc.Discard(context.Background()); err != nil {
		t.Fatalf("hc.Discard pre-restart: %v", err)
	}

	// Trigger Apply via hostController in a goroutine so Gen 1 enters StateRestarting.
	applyErrCh := make(chan error, 1)
	go func() {
		_, aerr := hc.Apply(context.Background(), &session.ChangeSet{WithCaps: []string{"aws"}}, "", nil)
		applyErrCh <- aerr
	}()

	// Wait until Host enters StateRestarting.
	deadline := time.Now().Add(3 * time.Second)
	enteredRestarting := false
	for time.Now().Before(deadline) {
		insp, ierr := hc.Inspect(context.Background())
		if ierr == nil && insp.HostState == "restarting" {
			enteredRestarting = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !enteredRestarting {
		t.Fatal("host did not enter restarting state while Gen 1 trapped SIGTERM")
	}

	// Both hostController.Stage and StageControl MUST reject with 409 Conflict during StateRestarting.
	_, stageCtrlErr := hc.Stage(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
	})
	var apiErr *sessionctl.APIError
	if !errors.As(stageCtrlErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("hc.Stage during restarting = (%v), want 409 code=restarting", stageCtrlErr)
	}
	_, stageDirectErr := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
	})
	if !errors.As(stageDirectErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("StageControl during restarting = (%v), want 409 code=restarting", stageDirectErr)
	}

	select {
	case aerr := <-applyErrCh:
		if aerr != nil {
			t.Fatalf("hc.Apply failed: %v", aerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for hc.Apply")
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for TRAP_GEN2_READY")
	}

	inspAfter, err := gotHost.InspectControl(context.Background())
	if err != nil {
		t.Fatalf("InspectControl after restart: %v", err)
	}
	if inspAfter.Generation != 2 || inspAfter.Staged != nil {
		t.Errorf("after Gen 2 restart: Generation=%d Staged=%+v, want Gen=2 Staged=nil", inspAfter.Generation, inspAfter.Staged)
	}

	// Verify no OSC 7501 blocked frame appears after the restart's OSC 7501 clear.
	outSnap := outBuf.String()
	clearIdx := strings.LastIndex(outSnap, "7501;state=clear:id=aide-stage")
	blockedAfterClear := -1
	if clearIdx >= 0 {
		blockedAfterClear = strings.Index(outSnap[clearIdx:], "7501;state=blocked")
	}
	if clearIdx < 0 || blockedAfterClear >= 0 {
		t.Errorf("unexpected OSC 7501 ordering (clearIdx=%d, blockedAfterClear=%d)", clearIdx, blockedAfterClear)
	}

	_, _ = ptmx.Write([]byte("bye\n"))
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanup()
}

func TestHost_Control_ConcurrentApplyAndStageDuringPrepareGenerationAndFailureRecovery(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	gen3Started := atomic.Bool{}
	var gen1Once, gen2Once sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if strings.Contains(snap, "PREP_GEN1_READY") {
					gen1Once.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(snap, "PREP_GEN2_READY") {
					gen2Once.Do(func() { close(gen2Ready) })
				}
				if strings.Contains(snap, "PREP_GEN3_READY") {
					gen3Started.Store(true)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once

	prepEntered := make(chan struct{})
	releasePrep := make(chan struct{})
	var prepCalls atomic.Int32
	var failNextPrep atomic.Bool
	failNextPrep.Store(true)

	st := testSessionState(t)
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 1 * time.Second,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			call := prepCalls.Add(1)
			if failNextPrep.Load() {
				return nil, errors.New("simulated prepare failure")
			}
			if call == 2 {
				close(prepEntered)
				<-releasePrep
			}
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("printf 'PREP_GEN%d_READY\\n'; IFS= read -r _; exit 0", gen)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'PREP_GEN1_READY\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	defer cleanup()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PREP_GEN1_READY")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}
	gotHost := hostRef.Load()

	// (c) Failed PrepareGeneration must clear restartPreparing so subsequent StageControl/ApplyControl work.
	if _, err := gotHost.ApplyControl(context.Background(), &session.ChangeSet{WithCaps: []string{"aws"}}, "", nil); err == nil {
		t.Fatal("expected ApplyControl error on failing PrepareGeneration")
	}
	failNextPrep.Store(false)

	// Stage a valid ChangeSet to test concurrent staged ApplyControl + StageControl during PrepareGeneration.
	stageResp, err := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
	})
	if err != nil {
		t.Fatalf("StageControl after failed prep: %v", err)
	}

	type applyRes struct {
		resp sessionctl.ApplyResponse
		err  error
	}
	apply1Ch := make(chan applyRes, 1)
	go func() {
		resp, aerr := gotHost.ApplyControl(context.Background(), nil, stageResp.ChangeSetHash, nil)
		apply1Ch <- applyRes{resp: resp, err: aerr}
	}()

	select {
	case <-prepEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PrepareGeneration entry")
	}

	// (a) Concurrent StageControl while PrepareGeneration is blocked -> 409 restarting, no OSC 7501 blocked.
	outBeforeStage := outBuf.String()
	_, stageErr := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"docker"}},
	})
	var apiErr *sessionctl.APIError
	if !errors.As(stageErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("StageControl during PrepareGeneration = %v, want 409 code=restarting", stageErr)
	}
	if strings.Contains(outBuf.String()[len(outBeforeStage):], "7501;state=blocked") {
		t.Errorf("StageControl during PrepareGeneration unexpectedly emitted OSC 7501 blocked")
	}

	// (b) Concurrent ApplyControl (both staged-hash and explicit) while PrepareGeneration is blocked -> 409 restarting.
	_, concurrentStagedErr := gotHost.ApplyControl(context.Background(), nil, stageResp.ChangeSetHash, nil)
	if !errors.As(concurrentStagedErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("concurrent staged ApplyControl during PrepareGeneration = %v, want 409 code=restarting", concurrentStagedErr)
	}
	_, concurrentExplicitErr := gotHost.ApplyControl(context.Background(), &session.ChangeSet{WithCaps: []string{"docker"}}, "", nil)
	if !errors.As(concurrentExplicitErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("concurrent explicit ApplyControl during PrepareGeneration = %v, want 409 code=restarting", concurrentExplicitErr)
	}

	// Release PrepareGeneration -> first ApplyControl completes Gen 2 restart.
	close(releasePrep)
	r1 := <-apply1Ch
	if r1.err != nil || r1.resp.Generation != 2 {
		t.Fatalf("first ApplyControl = (%+v, %v), want generation=2", r1.resp, r1.err)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PREP_GEN2_READY")
	}

	if prepCalls.Load() != 2 {
		t.Errorf("PrepareGeneration call count = %d, want 2 (1 failed + 1 succeeded)", prepCalls.Load())
	}
	if gen3Started.Load() {
		t.Errorf("unexpected Gen 3 spawned from concurrent ApplyControl")
	}
	inspAfter, err := gotHost.InspectControl(context.Background())
	if err != nil {
		t.Fatalf("InspectControl: %v", err)
	}
	if inspAfter.Generation != 2 || inspAfter.Staged != nil {
		t.Errorf("after Gen 2: Generation=%d Staged=%+v, want Gen=2 Staged=nil", inspAfter.Generation, inspAfter.Staged)
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanup()
}

func TestHost_Control_ConcurrentApplyDuringGraceTimeout(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	var gen1Once, gen2Once sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if strings.Contains(snap, "GRACE_GEN1_READY") {
					gen1Once.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(snap, "GRACE_GEN2_READY") {
					gen2Once.Do(func() { close(gen2Ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	var prepCalls atomic.Int32

	st := testSessionState(t)
	gen1Script := "trap 'sleep 0.3; exit 0' TERM; printf 'GRACE_GEN1_READY\\n'; while true; do sleep 0.05; done"
	gen2Script := "printf 'GRACE_GEN2_READY\\n'; IFS= read -r _; exit 0"

	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 2 * time.Second,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, _ int) (*GenerationSpec, error) {
			prepCalls.Add(1)
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", gen2Script},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", gen1Script},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	defer cleanup()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for GRACE_GEN1_READY")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}
	gotHost := hostRef.Load()

	stageResp, err := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
	})
	if err != nil {
		t.Fatalf("StageControl: %v", err)
	}

	type applyOut struct {
		resp sessionctl.ApplyResponse
		err  error
	}
	r1Ch := make(chan applyOut, 1)
	go func() {
		resp, aerr := gotHost.ApplyControl(context.Background(), nil, stageResp.ChangeSetHash, nil)
		r1Ch <- applyOut{resp: resp, err: aerr}
	}()

	// Wait for StateRestarting (GraceTimeout window).
	deadline := time.Now().Add(3 * time.Second)
	entered := false
	for time.Now().Before(deadline) {
		if HostState(gotHost.state.Load()) == StateRestarting {
			entered = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !entered {
		t.Fatal("host did not enter StateRestarting during GraceTimeout")
	}

	// Concurrent ApplyControl with same staged hash during GraceTimeout -> 409 restarting.
	_, err2 := gotHost.ApplyControl(context.Background(), nil, stageResp.ChangeSetHash, nil)
	var apiErr *sessionctl.APIError
	if !errors.As(err2, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("concurrent ApplyControl during GraceTimeout = %v, want 409 code=restarting", err2)
	}

	r1 := <-r1Ch
	if r1.err != nil || r1.resp.Generation != 2 {
		t.Fatalf("first ApplyControl = (%+v, %v), want generation=2", r1.resp, r1.err)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for GRACE_GEN2_READY")
	}
	if prepCalls.Load() != 1 {
		t.Errorf("PrepareGeneration called %d times, want 1", prepCalls.Load())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanup()
}

func TestHost_Control_StaleExpectedGenDoesNotClearActiveRestartPreparing(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	var gen1Once, gen2Once sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				snap := outBuf.String()
				if strings.Contains(snap, "OWN_GEN1_READY") {
					gen1Once.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(snap, "OWN_GEN2_READY") {
					gen2Once.Do(func() { close(gen2Ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once

	prepEntered := make(chan struct{})
	releasePrep := make(chan struct{})
	var pauseAndFailGen3 atomic.Bool

	st := testSessionState(t)
	errCh, cleanup := startTestHost(t, ptmx, tty, drainDone, Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 1 * time.Second,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			if pauseAndFailGen3.Load() {
				close(prepEntered)
				<-releasePrep
				return nil, errors.New("simulated gen3 prepare failure")
			}
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("printf 'OWN_GEN%d_READY\\n'; IFS= read -r _; exit 0", gen)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'OWN_GEN1_READY\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:  st,
		},
	})
	defer cleanup()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OWN_GEN1_READY")
	}
	select {
	case <-onReadyCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OnReady")
	}
	gotHost := hostRef.Load()

	// Advance to Gen 2 so expectedGen=1 is stale.
	resp, err := gotHost.ApplyControl(context.Background(), &session.ChangeSet{WithCaps: []string{"k8s"}}, "", nil)
	if err != nil || resp.Generation != 2 {
		t.Fatalf("ApplyControl Gen 1->2 = (%+v, %v), want gen=2", resp, err)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OWN_GEN2_READY")
	}

	// Simulate an active alreadyClaimed=true owner waiting on restartMu while a stale
	// expectedGen=1 (alreadyClaimed=false) caller acquires restartMu first and returns early.
	gotHost.restartMu.Lock()
	gotHost.stateMu.Lock()
	gotHost.restartPreparing = true
	gotHost.stateMu.Unlock()

	staleDone := make(chan struct{})
	var staleFlag bool
	var staleErr error
	reachedLock1 := make(chan struct{})
	var once1 sync.Once
	hook1 := func() { once1.Do(func() { close(reachedLock1) }) }
	gotHost.beforeRestartLock.Store(&hook1)
	go func() {
		defer close(staleDone)
		staleFlag, staleErr = gotHost.requestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"docker"}}, 1, nil, false)
	}()
	select {
	case <-reachedLock1:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for stale requestRestart to reach restartMu")
	}
	gotHost.beforeRestartLock.Store(nil)
	gotHost.restartMu.Unlock()
	<-staleDone
	if !staleFlag || staleErr != nil {
		t.Fatalf("stale requestRestart = (%v, %v), want (true, nil)", staleFlag, staleErr)
	}

	// Non-stale alreadyClaimed=false call must observe errHostRestarting and leave restartPreparing intact.
	if _, reErr := gotHost.requestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"docker"}}, 2, nil, false); !errors.Is(reErr, errHostRestarting) {
		t.Fatalf("expected errHostRestarting, got %v", reErr)
	}

	gotHost.stateMu.Lock()
	stillPrep := gotHost.restartPreparing
	gotHost.stateMu.Unlock()
	if !stillPrep {
		t.Fatal("stale or non-owning requestRestart cleared h.restartPreparing owned by active caller")
	}

	_, stageErr := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"aws"}},
	})
	var apiErr *sessionctl.APIError
	if !errors.As(stageErr, &apiErr) || apiErr.StatusCode != http.StatusConflict || apiErr.Code != "restarting" {
		t.Fatalf("StageControl during active restartPreparing = %v, want 409 restarting", stageErr)
	}

	// Now let the active alreadyClaimed=true owner run PrepareGeneration while another
	// stale expectedGen=1 (alreadyClaimed=false) call contends on restartMu.
	pauseAndFailGen3.Store(true)
	type reqOut struct {
		stale bool
		err   error
	}
	ownerCh := make(chan reqOut, 1)
	go func() {
		s, rerr := gotHost.requestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"aws"}}, 2, nil, true)
		ownerCh <- reqOut{stale: s, err: rerr}
	}()

	select {
	case <-prepEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for PrepareGeneration entry")
	}

	stale2Ch := make(chan reqOut, 1)
	reachedLock2 := make(chan struct{})
	var once2 sync.Once
	hook2 := func() { once2.Do(func() { close(reachedLock2) }) }
	gotHost.beforeRestartLock.Store(&hook2)
	go func() {
		s, rerr := gotHost.requestRestart(context.Background(), &session.ChangeSet{WithCaps: []string{"docker"}}, 1, nil, false)
		stale2Ch <- reqOut{stale: s, err: rerr}
	}()
	select {
	case <-reachedLock2:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for stale2 requestRestart to reach restartMu")
	}
	gotHost.beforeRestartLock.Store(nil)

	gotHost.stateMu.Lock()
	prepWhilePaused := gotHost.restartPreparing
	gotHost.stateMu.Unlock()
	if !prepWhilePaused {
		t.Fatal("h.restartPreparing unexpectedly false while owner is in PrepareGeneration")
	}

	close(releasePrep)
	ownerRes := <-ownerCh
	if ownerRes.stale || ownerRes.err == nil {
		t.Fatalf("owner requestRestart = (%+v), want (false, err)", ownerRes)
	}
	stale2Res := <-stale2Ch
	if !stale2Res.stale || stale2Res.err != nil {
		t.Fatalf("stale2 requestRestart = (%+v), want (true, nil)", stale2Res)
	}

	gotHost.stateMu.Lock()
	finalPrep := gotHost.restartPreparing
	gotHost.stateMu.Unlock()
	if finalPrep {
		t.Fatal("h.restartPreparing remained true after active owner failed")
	}
	if _, err := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"aws"}},
	}); err != nil {
		t.Fatalf("StageControl after owner failure = %v, want nil", err)
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case rerr := <-errCh:
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
	cleanup()
}

func TestHost_QuietRestartAndInPaneReloadKey(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	gen1Ready := make(chan struct{})
	gen2Ready := make(chan struct{})
	gen3Ready := make(chan struct{})
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		var once1, once2, once3 sync.Once
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				s := outBuf.String()
				if strings.Contains(s, "GEN_1") {
					once1.Do(func() { close(gen1Ready) })
				}
				if strings.Contains(s, "GEN_2") {
					once2.Do(func() { close(gen2Ready) })
				}
				if strings.Contains(s, "GEN_3") {
					once3.Do(func() { close(gen3Ready) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var hostRef atomic.Pointer[Host]
	onReadyCh := make(chan struct{})
	var onReadyOnce sync.Once
	st := testSessionState(t)
	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		PrepareGeneration: func(_ context.Context, cand session.State, _ *session.ChangeSet, gen int) (*GenerationSpec, error) {
			return &GenerationSpec{
				Binary: "/bin/sh",
				Args:   []string{"/bin/sh", "-c", fmt.Sprintf("printf 'GEN_%d\\n'; IFS= read -r _; exit 0", gen)},
				Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
				State:  cand,
			}, nil
		},
		Initial: &GenerationSpec{
			Binary:    "/bin/sh",
			Args:      []string{"/bin/sh", "-c", "printf 'GEN_1\\n'; IFS= read -r _; exit 0"},
			Env:       []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State:     st,
			TUIKey:    0x1D,
			ReloadKey: []byte{0x1D, 'r'},
		},
	})
	if err != nil {
		closeTestPTY(ptmx, tty, drainDone)
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var exited bool
	go func() { errCh <- h.Run(runCtx) }()
	defer func() {
		runCancel()
		if !exited {
			if rerr := <-errCh; rerr != nil && !errors.Is(rerr, context.Canceled) {
				t.Errorf("Host.Run cleanup err: %v", rerr)
			}
		}
		closeTestPTY(ptmx, tty, drainDone)
	}()

	select {
	case <-gen1Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for GEN_1")
	}
	<-onReadyCh
	gotHost := hostRef.Load()

	// Stage a changeset, then apply with Quiet: true via ApplyControl.
	if _, serr := gotHost.StageControl(context.Background(), sessionctl.StageRequest{
		ChangeSet: session.ChangeSet{WithCaps: []string{"k8s"}},
	}); serr != nil {
		t.Fatalf("StageControl: %v", serr)
	}
	stagedHash := session.ChangeSet{WithCaps: []string{"k8s"}}.Hash()
	applyResp, aerr := gotHost.ApplyControl(context.Background(), &session.ChangeSet{Quiet: true}, "", func(eff session.ChangeSet) error {
		if eff.Hash() != stagedHash {
			return fmt.Errorf("verifyHMAC got hash %s, want staged %s", eff.Hash(), stagedHash)
		}
		return nil
	})
	if aerr != nil {
		t.Fatalf("ApplyControl(Quiet): %v", aerr)
	}
	if applyResp.Generation != 2 || len(applyResp.State.WithCaps) != 1 || applyResp.State.WithCaps[0] != "k8s" {
		t.Fatalf("ApplyControl(Quiet) resp = %+v", applyResp)
	}
	select {
	case <-gen2Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for GEN_2")
	}
	if strings.Contains(outBuf.String(), "Restarting") {
		t.Fatalf("Quiet ApplyControl printed restarting banner:\n%s", outBuf.String())
	}

	// Now trigger in-pane reload chord ctrl+]>r.
	if _, werr := ptmx.Write([]byte{0x1D, 'r'}); werr != nil {
		t.Fatalf("write chord: %v", werr)
	}
	select {
	case <-gen3Ready:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for GEN_3 after reload chord")
	}
	if strings.Contains(outBuf.String(), "Restarting") {
		t.Fatalf("In-pane silent reload printed restarting banner:\n%s", outBuf.String())
	}

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case rerr := <-errCh:
		exited = true
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
}

func TestHost_Control_OpenModalTargetAndConflict(t *testing.T) {
	t.Parallel()

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Fatalf("pty.Open: %v", err)
	}
	_ = pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 80})

	var outBuf syncBuffer
	genReady := make(chan struct{})
	var genOnce sync.Once
	drainDone := make(chan struct{})
	go func() {
		defer close(drainDone)
		tmp := make([]byte, 4096)
		for {
			n, rerr := ptmx.Read(tmp)
			if n > 0 {
				_, _ = outBuf.Write(tmp[:n])
				if strings.Contains(outBuf.String(), "OPEN_MODAL_READY") {
					genOnce.Do(func() { close(genReady) })
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	var (
		hostRef     atomic.Pointer[Host]
		onReadyOnce sync.Once
		onReadyCh   = make(chan struct{})
		modalMu     sync.Mutex
		modalReqs   []ModalRequest
		modalGate   chan struct{}
	)

	h, err := NewHost(Config{
		OuterStdin:   tty,
		OuterStdout:  tty,
		Stderr:       io.Discard,
		HomeDir:      t.TempDir(),
		GraceTimeout: 500 * time.Millisecond,
		OnReady: func(h *Host) {
			hostRef.Store(h)
			onReadyOnce.Do(func() { close(onReadyCh) })
		},
		ModalRunner: &fakeModalRunner{
			run: func(ctx context.Context, req ModalRequest) (ModalResult, error) {
				modalMu.Lock()
				modalReqs = append(modalReqs, req)
				gate := modalGate
				modalMu.Unlock()
				if gate != nil {
					select {
					case <-gate:
					case <-ctx.Done():
					}
				}
				return ModalResult{Outcome: ModalOutcomeClose}, nil
			},
		},
		Initial: &GenerationSpec{
			Binary: "/bin/sh",
			Args:   []string{"/bin/sh", "-c", "printf 'OPEN_MODAL_READY\\n'; IFS= read -r _; exit 0"},
			Env:    []string{"PATH=" + os.Getenv("PATH"), "TERM=xterm-256color"},
			State: session.State{
				Version:       1,
				AideSessionID: "550e8400-e29b-41d4-a716-446655440099",
				Harness:       "claude",
			},
			TUIKey: 0x1D,
		},
	})
	if err != nil {
		closeTestPTY(ptmx, tty, drainDone)
		t.Fatalf("NewHost: %v", err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var exited bool
	go func() { errCh <- h.Run(runCtx) }()
	defer func() {
		runCancel()
		if !exited {
			if rerr := <-errCh; rerr != nil && !errors.Is(rerr, context.Canceled) {
				t.Errorf("Host.Run cleanup err: %v", rerr)
			}
		}
		closeTestPTY(ptmx, tty, drainDone)
	}()

	select {
	case <-genReady:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for OPEN_MODAL_READY")
	}
	<-onReadyCh
	gotHost := hostRef.Load()

	// Invalid tab fails with 400 Bad Request.
	_, badErr := gotHost.OpenModalControl(context.Background(), sessionctl.OpenModalRequest{Tab: "invalid_tab"})
	var apiErr *sessionctl.APIError
	if !errors.As(badErr, &apiErr) || apiErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("OpenModalControl(invalid_tab) = %v, want 400 APIError", badErr)
	}

	// Open modal targeting status/health without any staged ChangeSet.
	gate1 := make(chan struct{})
	modalMu.Lock()
	modalGate = gate1
	modalMu.Unlock()

	resp, err := gotHost.OpenModalControl(context.Background(), sessionctl.OpenModalRequest{
		Tab:     "doctor",
		Section: "",
	})
	if err != nil {
		t.Fatalf("OpenModalControl(doctor): %v", err)
	}
	if !resp.Opened || resp.State != "modal_open" || resp.Tab != "status" || resp.Section != "health" {
		t.Fatalf("OpenModalControl resp = %+v", resp)
	}

	// While already StateModalOpen, a second OpenModalControl returns Opened=false cleanly.
	resp2, err := gotHost.OpenModalControl(context.Background(), sessionctl.OpenModalRequest{Tab: "runtime"})
	if err != nil {
		t.Fatalf("OpenModalControl while open: %v", err)
	}
	if resp2.Opened || resp2.State != "modal_open" {
		t.Fatalf("second OpenModalControl = %+v, want Opened=false State=modal_open", resp2)
	}

	close(gate1)

	// Wait until host returns to StatePassThrough.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if HostState(gotHost.state.Load()) == StatePassThrough {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if HostState(gotHost.state.Load()) != StatePassThrough {
		t.Fatalf("host did not return to StatePassThrough")
	}

	// Verify captured ModalRequest received InitialTab/InitialSection.
	modalMu.Lock()
	if len(modalReqs) != 1 || modalReqs[0].InitialTab != "status" || modalReqs[0].InitialSection != "health" {
		modalMu.Unlock()
		t.Fatalf("modalReqs = %+v, want 1 req with InitialTab=status InitialSection=health", modalReqs)
	}
	modalMu.Unlock()

	_, _ = ptmx.Write([]byte("QUIT\n"))
	select {
	case rerr := <-errCh:
		exited = true
		if rerr != nil {
			t.Fatalf("Host.Run err: %v", rerr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for Host.Run exit")
	}
}
